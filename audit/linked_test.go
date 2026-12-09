package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// HolyArrs 1.3.18+ gives a plugin plugin_file (folder + path) and the size
// of each linked file inside its granted folders. The audit checks those
// files where HolyArrs says they are, in the root the folder names.

// linkTracks9001 answers album 9001's tracks with plugin_file on each slot
// (paths[i] for track i; "" leaves that slot as 1.3.6 sent it).
func linkTracks9001(t *testing.T, r *rig, folder string, paths []string, size int64) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))
	if err != nil {
		t.Fatal(err)
	}
	var at holyarrs.AlbumTracks
	if err := json.Unmarshal(b, &at); err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		if p == "" {
			continue
		}
		at.Tracks[i].Slots[0].PluginFile = &holyarrs.PluginFile{Folder: folder, Path: p}
		at.Tracks[i].Slots[0].File = &holyarrs.SlotFile{Size: size}
	}
	b, _ = json.Marshal(at)
	r.f.Set(tracks9001, b)
}

// oddlyFiled is album 9001's three clean clips in folders Locate can't
// find by name: another artist's folder, an unrelated album name.
func oddlyFiled(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"Various/misc rips/a.flac": goldenFile(t, "clean.flac"),
		"Various/misc rips/b.flac": goldenFile(t, "clean.flac"),
		"Various/misc rips/c.flac": goldenFile(t, "clean.flac"),
	}
}

var oddPaths = []string{"Various/misc rips/a.flac", "Various/misc rips/b.flac", "Various/misc rips/c.flac"}

func linkedRig(t *testing.T, roots []Root) (*rig, func() []Finding) {
	r := newRig(t, Config{Roots: roots, Options: musiccheck.Options{Level: musiccheck.LevelIntegrity}})
	var mu sync.Mutex
	var got []Finding
	r.cfg.Check = nil
	r.cfg.OnVerdict = func(f Finding) {
		mu.Lock()
		got = append(got, f)
		mu.Unlock()
	}
	r.a = New(r.st, r.c, r.cfg)
	// OnVerdict runs just after the record is saved, so a caller that
	// has seen the record waits briefly for it
	return r, func() []Finding {
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			f := append([]Finding(nil), got...)
			mu.Unlock()
			if len(f) > 0 || time.Now().After(end) {
				return f
			}
		}
	}
}

func TestLinkedFilesCheckedWhereHolyArrsSays(t *testing.T) {
	r, findings := linkedRig(t, []Root{{Name: "music", FS: fstest.MapFS{}}, {Name: "more_music", FS: oddlyFiled(t)}})
	linkTracks9001(t, r, "more_music", oddPaths, 1234)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "pass" {
		t.Fatalf("%+v", a)
	}
	f := findings()
	if len(f) != 1 || f[0].Verdict.Locate == nil || f[0].Verdict.Locate.By[musiccheck.ByLinked] != 3 {
		t.Fatalf("locate: %+v", f)
	}
}

// The same files without plugin_file (HolyArrs before 1.3.18): Locate
// can't find them by name, so the album is unsure, as before.
func TestUnlinkedOddlyFiledStaysUnsure(t *testing.T) {
	r, _ := linkedRig(t, []Root{{Name: "music", FS: oddlyFiled(t)}})
	r.start()
	r.feed("import_done.jsonl")
	if a := r.waitAlbum(9001, 10*time.Second); a.Result != "unsure" {
		t.Fatalf("%+v", a)
	}
}

// plugin_file naming a folder the plugin wasn't started with (granted
// after the start) is ignored: Locate as before.
func TestLinkedUnknownFolderIgnored(t *testing.T) {
	r, findings := linkedRig(t, []Root{{Name: "music", FS: smallHours(t)}})
	linkTracks9001(t, r, "elsewhere", oddPaths, 0)
	r.start()
	r.feed("import_done.jsonl")
	if a := r.waitAlbum(9001, 10*time.Second); a.Result != "pass" {
		t.Fatalf("%+v", a)
	}
	if f := findings(); len(f) != 1 || f[0].Verdict.Locate.By[musiccheck.ByLinked] != 0 {
		t.Fatalf("locate: %+v", f)
	}
}

// EngineTracks carries the size HolyArrs sent, and the link only for the
// folder asked for.
func TestEngineTracksLinked(t *testing.T) {
	f := func(n int64) *int64 { return &n }
	ts := []holyarrs.Track{
		{ID: 1, Disc: 1, Number: 1, Slots: []holyarrs.Slot{{FileID: f(10), PluginFile: &holyarrs.PluginFile{Folder: "music", Path: "A/B/1.flac"}, File: &holyarrs.SlotFile{Size: 99}}}},
		{ID: 2, Disc: 1, Number: 2, Dropped: true, Slots: []holyarrs.Slot{{FileID: f(20), PluginFile: &holyarrs.PluginFile{Folder: "music", Path: "A/B/2.flac"}}}},
		{ID: 3, Disc: 1, Number: 3, Slots: []holyarrs.Slot{{FileID: f(30), PluginFile: &holyarrs.PluginFile{Folder: "more_music", Path: "A/B/3.flac"}}}},
		{ID: 4, Disc: 1, Number: 4, Slots: []holyarrs.Slot{{State: "wanted"}}},
		{ID: 5, Disc: 1, Number: 5, Slots: []holyarrs.Slot{{FileID: f(50), PluginFile: &holyarrs.PluginFile{Folder: "music", Path: "A/B/5.flac"}}}},
	}
	if folder, n := LinkedFolder(ts); folder != "music" || n != 2 {
		t.Fatalf("folder %q %d", folder, n)
	}
	got := LinkedTracks(ts, "music")
	if len(got) != 4 || got[0].Linked != "A/B/1.flac" || got[0].Size != 99 || got[1].Linked != "" || !got[1].HasFile || got[2].HasFile || got[3].Linked != "A/B/5.flac" {
		t.Fatalf("%+v", got)
	}
	if e := EngineTracks(ts); e[0].Linked != "" || e[0].Size != 99 {
		t.Fatalf("plain: %+v", e)
	}
}
