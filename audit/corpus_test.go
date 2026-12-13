package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// TestCorpusRegression (PLAN §7.2 package 6) runs a private corpus through
// the plugin's own path: each case becomes an artist + album + tracks on the
// fake HolyArrs, a library.adopted line per artist goes through Intake, and
// the worker expands, finds, locates and checks every album with the real
// engine over a real music root. Nothing here is library data: the corpus,
// the root and the output all come from env vars, and the test skips
// without them.
//
//	MCHECK_CORPUS    cases.jsonl (mcheck audit's case lines)
//	MCHECK_ROOT      the music folder the cases' paths are under
//	MCHECK_OUT       where to write one JSON line per finished album
//	MCHECK_BASELINE  optional: per-album baseline.jsonl; differences fail
//	MCHECK_SHARD     optional "i/n": only cases whose position % n == i
//	MCHECK_ALBUMS    optional: folder of album_<id>.json (GET /albums/{id}
//	                 answers, corpus/pressings.py) so the other-pressing
//	                 check sees the albums' real pressings; without it the
//	                 album read is a 404 and shape fails stand
//	MCHECK_TAGS      optional "1": recording-tag check on (0.18.0), with
//	                 MusicBrainz lookups for different ids ("offline":
//	                 no lookups, a different id stays unconfirmed)
//	MCHECK_WANT      optional: want.json (the files HolyArrs linked, per
//	                 track, relative to MCHECK_ROOT): each slot then carries
//	                 plugin_file and the file's size as HolyArrs 1.3.18+
//	                 sends them, so the audit checks the linked files
//	                 instead of locating them by name
//
// Run it with -timeout 0: the corpus takes hours to decode.
func TestCorpusRegression(t *testing.T) {
	corpus, root, out := os.Getenv("MCHECK_CORPUS"), os.Getenv("MCHECK_ROOT"), os.Getenv("MCHECK_OUT")
	if corpus == "" || root == "" || out == "" {
		t.Skip("set MCHECK_CORPUS, MCHECK_ROOT and MCHECK_OUT to run the corpus regression")
	}
	cases := readCases(t, corpus)
	if s := os.Getenv("MCHECK_SHARD"); s != "" {
		cases = shard(t, cases, s)
	}
	api := t.TempDir()
	var links map[string][]*string
	if p := os.Getenv("MCHECK_WANT"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &links); err != nil {
			t.Fatal(err)
		}
	}
	events := writeCorpusAPI(t, api, cases, root, links)
	if dir := os.Getenv("MCHECK_ALBUMS"); dir != "" {
		n := 0
		for _, cs := range cases {
			b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("album_%d.json", cs.ID)))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(api, fmt.Sprintf("album_%d.json", cs.ID)), b, 0o644); err != nil {
				t.Fatal(err)
			}
			n++
		}
		t.Logf("pressings for %d of %d albums", n, len(cases))
	}

	f := holyarrstest.New(t, api)
	c := holyarrs.New(f.URL, holyarrstest.Token)
	w, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	start := time.Now()
	r := &rig{t: t, dir: t.TempDir(), f: f, c: c}
	r.cfg = Config{
		Settle:     time.Millisecond,
		RetryAfter: time.Second,
		SweepStep:  time.Millisecond,
		Roots:      []Root{{Name: "music", FS: os.DirFS(root)}},
		Options:    corpusOptions(os.Getenv("MCHECK_TAGS")),
		OnVerdict: func(fd Finding) {
			mu.Lock()
			defer mu.Unlock()
			_ = enc.Encode(map[string]any{"id": fd.Target.Album.ID, "artist": fd.Target.Artist, "album": fd.Target.Album.Name,
				"verdict": fd.Verdict, "why": fd.Record.Why, "reason": fd.Record.Reason, "tags": fd.Record.Tags,
				"at_s": int(time.Since(start).Seconds())})
		},
	}
	r.open()
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feedBytes(events)

	for {
		d := r.st.Snapshot()
		if len(d.Albums) >= len(cases) {
			break
		}
		if r.st.Pending() == 0 && d.Current == nil && len(d.Albums) > 0 && time.Since(start) > time.Minute {
			// Queue empty but albums short: some were skipped (no album
			// found, no files). Report them below rather than hang.
			time.Sleep(5 * time.Second)
			if r.st.Pending() == 0 && r.st.Snapshot().Current == nil {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	r.stop()

	got := map[int64]string{}
	tally := map[string]int{}
	for id, a := range r.st.Snapshot().Albums {
		got[id] = a.Result
		tally[a.Result]++
	}
	t.Logf("%d cases, %d checked in %s: %v", len(cases), len(got), time.Since(start).Round(time.Second), tally)
	for _, cs := range cases {
		if _, ok := got[cs.ID]; !ok {
			t.Errorf("album %d (%s / %s) never got a verdict", cs.ID, cs.Artist, cs.Album)
		}
	}
	if b := os.Getenv("MCHECK_BASELINE"); b != "" {
		want := readBaseline(t, b)
		var diffs []string
		for _, cs := range cases {
			w, g := want[cs.ID], got[cs.ID]
			if w != g {
				diffs = append(diffs, fmt.Sprintf("%d %s / %s: baseline %s, now %s", cs.ID, cs.Artist, cs.Album, w, g))
			}
		}
		sort.Strings(diffs)
		for _, d := range diffs {
			t.Error(d)
		}
	}
}

type corpusCase struct {
	ID        int64  `json:"id"`
	Artist    string `json:"artist"`
	Album     string `json:"album"`
	Year      int    `json:"year"`
	AlbumInfo struct {
		ReleaseGroupMBID string `json:"release_group_mbid"`
		Tracks           []struct {
			Disc        int    `json:"disc"`
			Number      int    `json:"number"`
			Name        string `json:"name"`
			LengthMS    int64  `json:"length_ms"`
			RecordingID string `json:"recording_id"`
			HasFile     bool   `json:"has_file"`
			FileID      int64  `json:"file_id"`
		} `json:"tracks"`
	} `json:"album_info"`
}

func readCases(t *testing.T, path string) []corpusCase {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []corpusCase
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var c corpusCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("case line: %v", err)
		}
		out = append(out, c)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func shard(t *testing.T, cases []corpusCase, s string) []corpusCase {
	t.Helper()
	is, ns, ok := strings.Cut(s, "/")
	i, err1 := strconv.Atoi(is)
	n, err2 := strconv.Atoi(ns)
	if !ok || err1 != nil || err2 != nil || n < 1 || i < 0 || i >= n {
		t.Fatalf("MCHECK_SHARD %q: want i/n", s)
	}
	var out []corpusCase
	for k, c := range cases {
		if k%n == i {
			out = append(out, c)
		}
	}
	return out
}

// writeCorpusAPI writes the fake's answers in the 1.3.6 shapes (one artist
// per distinct name, album id = case id) and returns one adopt line per
// artist. With links (want.json), a track's slot also gets plugin_file and
// its file's size, when that file is under root, as 1.3.18+ sends them.
func writeCorpusAPI(t *testing.T, dir string, cases []corpusCase, root string, links map[string][]*string) []byte {
	t.Helper()
	artistID := map[string]int64{}
	albums := map[int64][]holyarrs.AlbumSummary{}
	var titles []holyarrs.TitleBrief
	for _, cs := range cases {
		aid, ok := artistID[cs.Artist]
		if !ok {
			aid = int64(len(artistID) + 1)
			artistID[cs.Artist] = aid
			titles = append(titles, holyarrs.TitleBrief{ID: aid, Kind: "artist", Name: cs.Artist})
		}
		var tracks []holyarrs.Track
		have := 0
		for i, tr := range cs.AlbumInfo.Tracks {
			id := cs.ID*1000 + int64(i) + 1
			ht := holyarrs.Track{ID: id, Disc: tr.Disc, Number: tr.Number, Name: tr.Name, RecordingID: tr.RecordingID, KeepUpToDate: true}
			if tr.LengthMS > 0 {
				n := int(tr.LengthMS)
				ht.LengthMS = &n
			}
			sl := holyarrs.Slot{ID: id, Version: "Main", VersionID: 1, State: "missing"}
			if tr.HasFile {
				fid := tr.FileID
				if fid == 0 {
					fid = id
				}
				sl.FileID, sl.State = &fid, "in_library"
				have++
				if ps := links[strconv.FormatInt(cs.ID, 10)]; i < len(ps) && ps[i] != nil {
					// HolyArrs sends plugin_file only for a file that is there
					if fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(*ps[i]))); err == nil {
						sl.PluginFile = &holyarrs.PluginFile{Folder: "music", Path: *ps[i]}
						sl.File = &holyarrs.SlotFile{Size: fi.Size()}
					}
				}
			}
			ht.Slots = []holyarrs.Slot{sl}
			tracks = append(tracks, ht)
		}
		writeJSON(t, filepath.Join(dir, fmt.Sprintf("tracks_%d.json", cs.ID)), holyarrs.AlbumTracks{AlbumID: cs.ID, Tracks: tracks})
		s := holyarrs.AlbumSummary{ID: cs.ID, MBID: cs.AlbumInfo.ReleaseGroupMBID, Name: cs.Album, Type: "Album", Included: true,
			Tracks: len(tracks), InLibrary: have, Missing: len(tracks) - have, State: "complete"}
		if cs.Year > 0 {
			d := time.Date(cs.Year, 1, 1, 0, 0, 0, 0, time.UTC)
			s.ReleaseDate = &d
		}
		albums[aid] = append(albums[aid], s)
	}
	writeJSON(t, filepath.Join(dir, "titles_brief.json"), map[string]any{"titles": titles})
	var lines strings.Builder
	eid := int64(1)
	for _, tb := range titles {
		writeJSON(t, filepath.Join(dir, fmt.Sprintf("albums_%d.json", tb.ID)), map[string]any{"albums": albums[tb.ID]})
		line, _ := json.Marshal(map[string]any{"event": "library.adopted", "id": eid, "delivery": "corpus", "at": time.Now().UTC(),
			"payload": map[string]any{"moment": "library.adopted", "event_kind": "adopted", "text": "corpus",
				"artist": map[string]any{"id": tb.ID, "name": tb.Name}, "data": map[string]any{"folder": tb.Name}}})
		lines.Write(line)
		lines.WriteByte('\n')
		eid++
	}
	return []byte(lines.String())
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readBaseline(t *testing.T, path string) map[int64]string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	out := map[int64]string{}
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var l struct {
			ID      int64 `json:"id"`
			Verdict struct {
				Result string `json:"result"`
			} `json:"verdict"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("baseline line: %v", err)
		}
		out[l.ID] = l.Verdict.Result
	}
	return out
}

// corpusOptions: the engine options for a corpus run, the recording-tag
// check per MCHECK_TAGS.
func corpusOptions(tags string) musiccheck.Options {
	o := musiccheck.Options{Level: musiccheck.LevelAll}
	switch tags {
	case "1":
		o.RecordingTags = true
		o.MusicBrainz = &musiccheck.MusicBrainz{UserAgent: "music-checks-corpus/0.18.0 ( https://github.com/futureaeons/holyarrs-music-checks )"}
	case "offline":
		o.RecordingTags = true
	}
	return o
}
