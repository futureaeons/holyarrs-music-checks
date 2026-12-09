package audit

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

const album9001 = "GET /api/v1/albums/9001"

func goldenFile(t *testing.T, src string) *fstest.MapFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", "golden", src))
	if err != nil {
		t.Fatal(err)
	}
	return &fstest.MapFile{Data: b}
}

// smallHours is album 9001 as three clean 8 s clips: they decode, but the
// chosen pressing expects 3-5 minute tracks, so shape fails.
func smallHours(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac": goldenFile(t, "clean.flac"),
		"Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac":  goldenFile(t, "clean.flac"),
		"Lab Lanterns/2025 - Small Hours/03 - Small Hours.flac":  goldenFile(t, "clean.flac"),
	}
}

// engineRig runs the real engine at the shape level over fsys.
func engineRig(t *testing.T, fsys fs.FS) *rig {
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: fsys}}, Options: musiccheck.Options{Level: musiccheck.LevelShape}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	return r
}

func (r *rig) waitAlbum(id int64, within time.Duration) state.AlbumRecord {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		if a, ok := r.st.Snapshot().Albums[id]; ok {
			return a
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("album %d: no verdict; queue %+v", id, r.st.Snapshot().Queue)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A fail on lengths alone, with every file decoding, that another of the
// album's pressings fits is unsure (never messaged) and says which.
func TestShapeFailThatFitsAnotherPressingIsUnsure(t *testing.T) {
	r := engineRig(t, smallHours(t))
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || a.Tell {
		t.Fatalf("%+v", a)
	}
	const lead = "files fit another pressing: Small Hours (2025, XW, Digital Media, 3 tracks); choose it on the album page"
	if !strings.HasPrefix(a.Why, lead) || !strings.Contains(a.Why, "shape: 3 of 3 tracks have the wrong length") {
		t.Fatalf("why: %q", a.Why)
	}
	if n := r.f.Calls(album9001); n != 1 {
		t.Fatalf("album read %d times", n)
	}
	// the pressing explains every length: the files are whole
	if s := a.Score; s == nil || s.Length != 0 || s.Tracks != 3 {
		t.Fatalf("score %+v", s)
	} else if as, _ := s.AlbumScore(); as != 100 {
		t.Fatalf("album score %d, want 100 (%+v)", as, *s)
	}
}

// The fail stands, and is told, when no other pressing fits, when the
// album can't be read (404), and when the files are damaged (no pressing
// is asked about then).
func TestShapeFailStandsWithoutAFittingPressing(t *testing.T) {
	onlyChosen := func(t *testing.T, r *rig) {
		b, err := os.ReadFile(filepath.Join(apiDir, "album_9001.json"))
		if err != nil {
			t.Fatal(err)
		}
		// drop the digital pressing; the deluxe one fits 2 of 3 lengths only
		s := string(b)
		i := strings.Index(s, `"id": 19002`)
		j := strings.Index(s, `"id": 19004`)
		if i < 0 || j < 0 {
			t.Fatal("fixture changed")
		}
		i = strings.LastIndex(s[:i], "{")
		j = strings.LastIndex(s[:j], "{")
		r.f.Set(album9001, []byte(s[:i]+s[j:]))
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *rig)
		fsys  func(*testing.T) fstest.MapFS
		calls int
		why   string
		files int // files score; the album's is 0 (8 s clips where minutes are expected)
	}{
		{"no other pressing fits", onlyChosen, smallHours, 1, "shape: 3 of 3 tracks have the wrong length", 100},
		{"album gone", func(t *testing.T, r *rig) { r.f.Set(album9001, nil) }, smallHours, 1, "shape: 3 of 3", 100},
		{"damaged file", nil, func(t *testing.T) fstest.MapFS {
			m := smallHours(t)
			m["Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac"] = goldenFile(t, "trunc50.flac")
			return m
		}, 0, "files: 1 of 3 files damaged", 66},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := engineRig(t, tc.fsys(t))
			if tc.setup != nil {
				tc.setup(t, r)
			}
			r.start()
			r.feed("import_done.jsonl")
			a := r.waitAlbum(9001, 10*time.Second)
			if a.Result != "fail" || !a.Tell || strings.Contains(a.Why, "another pressing") || !strings.Contains(a.Why, tc.why) {
				t.Fatalf("%+v", a)
			}
			if s := a.Score; s == nil {
				t.Fatal("no score")
			} else if as, _ := s.AlbumScore(); as != 0 {
				t.Fatalf("album score %d, want 0 (%+v)", as, *s)
			} else if fs, _ := s.FilesScore(); fs != tc.files {
				t.Fatalf("files score %d, want %d (%+v)", fs, tc.files, *s)
			}
			if n := r.f.Calls(album9001); n != tc.calls {
				t.Fatalf("album read %d times, want %d", n, tc.calls)
			}
		})
	}
}

// HolyArrs failing on the album read is no verdict: tried again, then the
// pressing decides.
func TestAlbumReadFailureIsRetried(t *testing.T) {
	r := engineRig(t, smallHours(t))
	r.f.Answer(album9001, 503, []byte(`{"error":"busy"}`))
	r.start()
	r.feed("import_done.jsonl")
	deadline := time.Now().Add(5 * time.Second)
	for r.f.Calls(album9001) < 8 {
		if time.Now().After(deadline) {
			t.Fatalf("album read %d times", r.f.Calls(album9001))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if a, ok := r.st.Snapshot().Albums[9001]; ok {
		t.Fatalf("a verdict while HolyArrs failed: %+v", a)
	}
	r.f.Answer(album9001, 0, nil)
	if a := r.waitAlbum(9001, 10*time.Second); a.Result != "unsure" || a.Checks != 1 {
		t.Fatalf("%+v", a)
	}
}

// flakyFS fails listing its root while fails > 0 (a network share that
// drops out for a moment).
type flakyFS struct {
	fstest.MapFS
	fails atomic.Int32
	reads atomic.Int32
}

func (f *flakyFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "." {
		f.reads.Add(1)
		if f.fails.Add(-1) >= 0 {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("stale file handle")}
		}
	}
	return f.MapFS.ReadDir(name)
}

// A music folder that can't be listed gives no verdict: the check waits
// and runs again, instead of recording "artist folder not found" for good.
func TestUnreadableMusicFolderIsRetried(t *testing.T) {
	f := &flakyFS{MapFS: smallHours(t)}
	f.fails.Store(3)
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: f}}, Options: musiccheck.Options{Level: musiccheck.LevelIntegrity}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "pass" || a.Checks != 1 {
		t.Fatalf("%+v", a)
	}
	if n := f.reads.Load(); n < 4 {
		t.Fatalf("root listed %d times: the failed listings were not retried", n)
	}
}

// Still unreadable: the job waits in the queue (no verdict, not given up).
func TestUnreadableMusicFolderWaits(t *testing.T) {
	f := &flakyFS{MapFS: smallHours(t)}
	f.fails.Store(1 << 30)
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: f}}, Options: musiccheck.Options{Level: musiccheck.LevelIntegrity}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feed("import_done.jsonl")
	time.Sleep(400 * time.Millisecond)
	r.stop()
	d := r.st.Snapshot()
	if len(d.Albums) != 0 || len(d.Queue) != 1 || d.Queue[0].Tries != 0 || f.reads.Load() < 4 {
		t.Fatalf("albums %+v queue %+v reads %d", d.Albums, d.Queue, f.reads.Load())
	}
}

// Of two roots, one unreadable: found in the other, it is checked there;
// found nowhere, it waits.
func TestOneUnreadableRootOfTwo(t *testing.T) {
	bad := &flakyFS{MapFS: fstest.MapFS{"Other/x/01.flac": goldenFile(t, "clean.flac")}}
	bad.fails.Store(1 << 30)
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: bad}, {Name: "more_music", FS: smallHours(t)}},
		Options: musiccheck.Options{Level: musiccheck.LevelIntegrity}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feed("import_done.jsonl")
	if a := r.waitAlbum(9001, 10*time.Second); a.Result != "pass" {
		t.Fatalf("%+v", a)
	}
}

// A "couldn't find the files" unsure is checked again by the sweep even
// though the files are unchanged; any other verdict is not.
func TestSweepRechecksNotFound(t *testing.T) {
	if !notFound(state.AlbumRecord{Result: "unsure", Why: "files: couldn't find the files: artist folder not found"}) {
		t.Fatal("not found unsure")
	}
	for _, rec := range []state.AlbumRecord{
		{Result: "unsure", Why: "shape: 1 of 9 tracks: file not found"},
		{Result: "fail", Why: "files: couldn't find the files"},
		{Result: "pass"},
	} {
		if notFound(rec) {
			t.Fatalf("%+v", rec)
		}
	}

	var mu sync.Mutex
	var checked []int64
	r := newRig(t, Config{SweepPerHour: 1_000_000, Check: func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
		mu.Lock()
		checked = append(checked, t.Album.ID)
		mu.Unlock()
		v := musiccheck.Verdict{Result: musiccheck.Unsure}
		if t.Album.ID == 9001 {
			v.Reasons = []string{"couldn't find the files: artist folder not found"}
		}
		return v, nil
	}})
	r.start()
	waitN := func(n int) {
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			k := len(checked)
			mu.Unlock()
			if k >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("checked %v", checked)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	waitN(2) // pass 1: both albums with files
	r.stop()
	d := r.st.Snapshot()
	if !notFound(d.Albums[9001]) || notFound(d.Albums[9002]) {
		t.Fatalf("%+v", d.Albums)
	}
	// pass 2 (no rest between passes): only the not-found one again
	r.cfg.PassGap = time.Millisecond
	r.open()
	r.start()
	waitN(3)
	time.Sleep(100 * time.Millisecond)
	r.stop()
	mu.Lock()
	defer mu.Unlock()
	for _, id := range checked[2:] {
		if id != 9001 {
			t.Fatalf("pass 2 checked %v", checked)
		}
	}
	if a := r.st.Snapshot().Albums[9001]; a.Checks < 2 {
		t.Fatalf("%+v", a)
	}
}

// OtherPressing picks the best fitting not-chosen pressing, and only one
// that beats the chosen pressing and the match bar.
func TestOtherPressing(t *testing.T) {
	files := []musiccheck.SiblingFile{{Disc: 1, Number: 1, Seconds: 200}, {Disc: 1, Number: 2, Seconds: 300}}
	tr := func(a, b int) []holyarrs.PressingTrack {
		return []holyarrs.PressingTrack{{Disc: 1, Number: 1, LengthMS: a}, {Disc: 1, Number: 2, LengthMS: b}}
	}
	chosen := []musiccheck.Track{{Disc: 1, Number: 1, LengthMS: 200000}, {Disc: 1, Number: 2, LengthMS: 250000}}
	ps := []holyarrs.Pressing{
		{Name: "Chosen", Chosen: true, Tracks: tr(200000, 300000)}, // the chosen one never counts
		{Name: "Half", Tracks: tr(200000, 100000)},
		{Name: "Fits", Country: "XW", Tracks: tr(201000, 299000)},
		{Name: "Empty"},
	}
	fit := OtherPressing(files, chosen, ps)
	if fit == nil || fit.Label != "Fits (XW, 2 tracks)" || fit.Score != 1 {
		t.Fatalf("%+v", fit)
	}
	// the chosen pressing fits as well: nothing to point at
	if fit := OtherPressing(files, PressingTracks(ps[2]), ps); fit != nil {
		t.Fatalf("%+v", fit)
	}
	if fit := OtherPressing(files, chosen, ps[:2]); fit != nil {
		t.Fatalf("%+v", fit)
	}
}

// Official pressings come first, then ones with no status recorded, then
// bootlegs and the rest; anything not official says so.
func TestOtherPressingPrefersOfficial(t *testing.T) {
	files := []musiccheck.SiblingFile{{Disc: 1, Number: 1, Seconds: 200}, {Disc: 1, Number: 2, Seconds: 300}}
	fits := []holyarrs.PressingTrack{{Disc: 1, Number: 1, LengthMS: 200000}, {Disc: 1, Number: 2, LengthMS: 300000}}
	chosen := []musiccheck.Track{{Disc: 1, Number: 1, LengthMS: 100000}, {Disc: 1, Number: 2, LengthMS: 100000}}
	boot := holyarrs.Pressing{MBID: "boot", Name: "X", Status: "bootleg", Tracks: fits}
	none := holyarrs.Pressing{MBID: "none", Name: "X", Disambiguation: "Russian bootleg?", Tracks: fits}
	off := holyarrs.Pressing{MBID: "off", Name: "X", Status: "official", Tracks: fits}
	for _, tc := range []struct {
		ps         []holyarrs.Pressing
		mbid, stat string
		why        string
	}{
		{[]holyarrs.Pressing{boot, none, off}, "off", "", ""},
		{[]holyarrs.Pressing{boot, none}, "none", "no status", "no status, no official release fits"},
		{[]holyarrs.Pressing{boot}, "boot", "bootleg", "bootleg, no official release fits"},
	} {
		f := OtherPressing(files, chosen, tc.ps)
		if f == nil || f.MBID != tc.mbid || f.Status != tc.stat {
			t.Fatalf("want %s: %+v", tc.mbid, f)
		}
		w := Why(musiccheck.Verdict{Result: musiccheck.Unsure, OtherPressing: f})
		if tc.why != "" && !strings.Contains(w, tc.why) || tc.why == "" && strings.Contains(w, "official") {
			t.Fatalf("why: %q", w)
		}
	}
}
