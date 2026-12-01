package musiccheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

func goldenFS(t *testing.T, files map[string]string) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	for dst, src := range files {
		b, err := os.ReadFile(filepath.Join("../testdata/golden", src))
		if err != nil {
			t.Fatal(err)
		}
		m[dst] = &fstest.MapFile{Data: b}
	}
	return m
}

func located(paths ...string) LocateResult {
	l := LocateResult{ArtistDir: "A", AlbumDir: "A/B"}
	for i, p := range paths {
		by := ByPosition
		if p == "" {
			by = NotFound
		}
		l.Tracks = append(l.Tracks, Located{Track: Track{Disc: 1, Number: i + 1, LengthMS: 8050, RecordingID: "r" + string(rune('1'+i)), HasFile: true}, Path: p, By: by})
		if p != "" {
			l.AlbumFiles++
		}
	}
	return l
}

func albumOf(l LocateResult) *Album {
	a := &Album{ReleaseMBID: "rel-sel", ReleaseGroupMBID: "rg-1"}
	for _, x := range l.Tracks {
		a.Tracks = append(a.Tracks, x.Track)
	}
	return a
}

func TestCheckAlbum(t *testing.T) {
	ctx := context.Background()
	fsys := goldenFS(t, map[string]string{
		"A/B/01.flac": "clean.flac", "A/B/02.mp3": "clean.mp3", "A/B/03.ogg": "clean.ogg",
		"A/B/bad.flac": "trunc50.flac", "A/B/prev.mp3": "preview30.mp3", "A/B/x.opus": "clean.opus",
		"O/x.wv":   "clean.flac", // a format with no checker: content doesn't matter
		"P/x.opus": "clean.opus", "P/bad.opus": "droppage.opus",
	})
	shape := Options{Level: LevelShape}

	l := located("A/B/01.flac", "A/B/02.mp3", "A/B/03.ogg")
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), shape); v.Result != Pass {
		t.Errorf("good album: %s %v %v", v.Result, v.Reasons, v.Shape)
	}

	l = located("A/B/01.flac", "A/B/bad.flac")
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), shape); v.Result != Fail || !strings.Contains(strings.Join(v.Reasons, ";"), "damaged") {
		t.Errorf("damaged: %s %v", v.Result, v.Reasons)
	}

	// a preview passes integrity and fails shape
	l = located("A/B/01.flac", "A/B/prev.mp3")
	l.Tracks[1].Track.LengthMS = 245000
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), shape); v.Result != Fail || v.Shape.Status != Fail {
		t.Errorf("preview: %s %+v", v.Result, v.Shape)
	}
	// ...and passes at the integrity level
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), Options{Level: LevelIntegrity}); v.Result != Pass {
		t.Errorf("preview, integrity only: %s %v", v.Result, v.Reasons)
	}

	l = located("A/B/01.flac", "")
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), shape); v.Result != Unsure {
		t.Errorf("unlocated: %s %v", v.Result, v.Reasons)
	}
	if v := CheckAlbum(ctx, fsys, LocateResult{Reason: "artist folder not found"}, albumOf(l), shape); v.Result != Unsure || !strings.Contains(v.Reasons[0], "artist folder") {
		t.Errorf("nothing found: %s %v", v.Result, v.Reasons)
	}

	// no album: every audio file in the folder, integrity only
	v := CheckAlbum(ctx, fsys, LocateResult{AlbumDir: "A/B"}, nil, Options{})
	if v.Result != Fail || len(v.Files) != 6 {
		t.Errorf("folder scan: %s, %d files", v.Result, len(v.Files))
	}
	if v := CheckAlbum(ctx, fsys, LocateResult{AlbumDir: "O"}, nil, Options{}); v.Result != Unsure {
		t.Errorf("unverifiable formats only should be unsure: %s %v", v.Result, v.Reasons)
	}
	// Opus is container-checked: a clean file passes, a dropped page fails
	l = located("P/x.opus")
	if v := CheckAlbum(ctx, fsys, l, albumOf(l), Options{Level: LevelIntegrity}); v.Result != Pass {
		t.Errorf("clean opus: %s %v", v.Result, v.Reasons)
	}
	if v := CheckAlbum(ctx, fsys, LocateResult{AlbumDir: "P"}, nil, Options{}); v.Result != Fail {
		t.Errorf("opus with a dropped page: %s %v", v.Result, v.Reasons)
	}

	// identity: a fake AcoustID that knows every fingerprint as its track's recording
	byFP := map[string]string{}
	for _, p := range []string{"A/B/01.flac", "A/B/02.mp3"} {
		r := CheckFile(fsys, p, FileOptions{FingerprintSeconds: FingerprintSeconds})
		byFP[r.Fingerprint] = map[string]string{"A/B/01.flac": "r1", "A/B/02.mp3": "r2"}[p]
	}
	if len(byFP) != 2 {
		t.Fatal("the two files should fingerprint differently")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		_, _ = w.Write([]byte(ok(byFP[r.Form.Get("fingerprint")], "0.95")))
	}))
	defer srv.Close()
	l = located("A/B/01.flac", "A/B/02.mp3")
	v = CheckAlbum(ctx, fsys, l, albumOf(l), Options{AcoustID: &AcoustID{AppKey: "k", BaseURL: srv.URL}})
	if v.Result != Pass || v.Identity == nil || v.Identity.Status != Pass {
		t.Errorf("identity: %s %+v", v.Result, v.Identity)
	}
	// no key: identity is "not checked" and the other checks still decide
	v = CheckAlbum(ctx, fsys, l, albumOf(l), Options{})
	if v.Result != Pass || v.Identity.Status != Unknown {
		t.Errorf("no key: %s %+v", v.Result, v.Identity)
	}
}

func mbRelease(id string, lengths ...int64) map[string]any {
	var tr []map[string]any
	for i, l := range lengths {
		tr = append(tr, map[string]any{"position": i + 1, "title": "", "length": l, "recording": map[string]string{"id": "x"}})
	}
	return map[string]any{"id": id, "title": "B", "country": "GB", "date": "2020", "barcode": "123",
		"label-info": []any{map[string]any{"catalog-number": "CAT1", "label": map[string]string{"name": "Lbl"}}},
		"media":      []any{map[string]any{"position": 1, "tracks": tr}}}
}

func TestSiblings(t *testing.T) {
	ctx := context.Background()
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		switch {
		case r.URL.Path == "/ws/2/release/rel-sel":
			_, _ = w.Write([]byte(`{"id":"rel-sel","release-group":{"id":"rg-1"}}`))
		case r.URL.Path == "/ws/2/release" && r.URL.Query().Get("release-group") == "rg-1":
			if inc := r.URL.Query().Get("inc"); inc != "recordings labels media" {
				t.Errorf("inc %q", inc)
			}
			b, _ := json.Marshal(map[string]any{"release-count": 3, "releases": []any{
				mbRelease("rel-sel", 8050, 8050, 8000),
				mbRelease("rel-same", 8000, 8100, 8000),         // fits
				mbRelease("rel-long", 8000, 8000, 8000, 200000), // a bonus track: doesn't
			}})
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	files := []SiblingFile{{Disc: 1, Number: 1, Seconds: 8}, {Disc: 1, Number: 2, Seconds: 8.1}, {Disc: 1, Number: 3, Seconds: 8}}
	m := &MusicBrainz{BaseURL: srv.URL + "/ws/2", UserAgent: "test/1 ( x )"}

	r := Siblings(ctx, m, "rel-sel", "", files, true, 10)
	if r.Status != Pass || r.Checked != 2 || len(r.Matches) != 1 || r.Matches[0].ReleaseMBID != "rel-same" || r.Finding != "ambiguous edition" {
		t.Fatalf("siblings: %+v", r)
	}
	if mm := r.Matches[0]; mm.Label != "Lbl" || mm.CatNo != "CAT1" || mm.Barcode != "123" || mm.Score < 0.99 {
		t.Errorf("match details: %+v", mm)
	}
	if gotUA != "test/1 ( x )" {
		t.Errorf("user agent %q", gotUA)
	}
	if r := Siblings(ctx, m, "rel-sel", "rg-1", files, false, 10); !strings.HasPrefix(r.Finding, "possible wrong edition") {
		t.Errorf("failing selection: %+v", r)
	}
	// MusicBrainz unreachable: not checked, never a fail
	dead := &MusicBrainz{BaseURL: "http://127.0.0.1:9"}
	if r := Siblings(ctx, dead, "rel-sel", "rg-1", files, true, 10); r.Status != Unknown {
		t.Errorf("unreachable: %+v", r)
	}
	if s := ScoreRelease(files, []Track{{Number: 1, LengthMS: 8000}, {Number: 2, LengthMS: 8000}}); s > 0.7 {
		t.Errorf("count mismatch should lower the score: %.2f", s)
	}
}

// MusicBrainz's global rate limit answers 503 even to a polite client; the
// corpus run lost 8 of 26 sibling checks to it before retries were added.
func TestMusicBrainzRetries503(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"id":"rel-sel","release-group":{"id":"rg-1"}}`))
	}))
	defer srv.Close()
	m := &MusicBrainz{BaseURL: srv.URL, RetryDelay: time.Millisecond}
	m.once.Do(func() { m.lim.interval = time.Millisecond })
	if rg, err := m.ReleaseGroupOf(context.Background(), "rel-sel"); err != nil || rg != "rg-1" {
		t.Fatalf("after two 503s: %q %v", rg, err)
	}
	if n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
	// always 503: gives up after 4 tries with an error
	atomic.StoreInt32(&n, -100)
	m2 := &MusicBrainz{BaseURL: srv.URL, RetryDelay: time.Millisecond}
	m2.once.Do(func() { m2.lim.interval = time.Millisecond })
	if _, err := m2.ReleaseGroupOf(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "4 tries") {
		t.Errorf("persistent 503: %v", err)
	}
}

func TestCacheAtomic(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "stale.json.tmp"), []byte("{"), 0o600)
	c, err := OpenCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.json.tmp")); !os.IsNotExist(err) {
		t.Error("stale .tmp not removed")
	}
	k := Key("a", "b")
	if k == Key("ab") {
		t.Error("key parts must not run together")
	}
	if err := c.Put(k, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if !c.Get(k, &got) || got["n"] != 1 {
		t.Errorf("get: %v", got)
	}
	var nilc *Cache
	if nilc.Get(k, &got) || nilc.Put(k, 1) != nil {
		t.Error("nil cache should be a no-op")
	}
}
