package musiccheck

import (
	"testing"
	"testing/fstest"
)

// HolyArrs 1.3.18+ tells a plugin where the file linked to each track is
// (plugin_file): LocateLinked takes those paths as they are, even where
// names and tags would have pointed elsewhere.
func TestLocateLinkedTakesHolyArrsPaths(t *testing.T) {
	const dir = "Artist/2020 - Album"
	fsys := fstest.MapFS{
		// tags and names say 01 is track 1, but HolyArrs linked it to 2
		dir + "/01 - One.flac":            taggedFLAC(map[string]string{"TRACKNUMBER": "1", "TITLE": "One", "MUSICBRAINZ_ALBUMID": "REL-A"}, 1),
		dir + "/02 - Two.flac":            taggedFLAC(map[string]string{"TRACKNUMBER": "2", "TITLE": "Two", "MUSICBRAINZ_ALBUMID": "REL-A"}, 2),
		dir + "/03 - Three.flac":          taggedFLAC(map[string]string{"TRACKNUMBER": "3", "TITLE": "Three", "MUSICBRAINZ_ALBUMID": "rel-a"}, 3),
		"Artist/2021 - Other/01 - x.flac": taggedFLAC(map[string]string{"TRACKNUMBER": "1"}, 4),
	}
	tracks := []Track{
		{Disc: 1, Number: 1, Name: "One", HasFile: true, Linked: dir + "/02 - Two.flac"},
		{Disc: 1, Number: 2, Name: "Two", HasFile: true, Linked: dir + "/01 - One.flac"},
		{Disc: 1, Number: 3, Name: "Three", HasFile: true}, // linked outside the granted folders: tags
		{Disc: 1, Number: 4, Name: "Four"},                 // no file
	}
	r, ok := LocateLinked(fsys, tracks)
	if !ok {
		t.Fatal("not used")
	}
	if r.ArtistDir != "Artist" || r.AlbumDir != dir || r.AlbumFiles != 3 || r.ReadErr != "" {
		t.Fatalf("dirs: %+v", r)
	}
	want := []struct{ path, by string }{
		{dir + "/02 - Two.flac", ByLinked},
		{dir + "/01 - One.flac", ByLinked},
		{dir + "/03 - Three.flac", ByPosition},
		{"", NoFile},
	}
	for i, w := range want {
		if g := r.Tracks[i]; g.Path != w.path || g.By != w.by {
			t.Errorf("track %d: %q by %s, want %q by %s", i+1, g.Path, g.By, w.path, w.by)
		}
	}
	// the linked file's title tag names another song: said, so a wrong
	// length can name what the file is
	if r.Tracks[0].Tagged != "Two" || r.Tracks[1].Tagged != "One" || r.Tracks[2].Tagged != "" {
		t.Errorf("tagged: %q %q %q", r.Tracks[0].Tagged, r.Tracks[1].Tagged, r.Tracks[2].Tagged)
	}
	if r.ReleaseIDs["rel-a"] != 3 {
		t.Errorf("release ids: %v", r.ReleaseIDs)
	}
}

// Disc subfolders: the album folder is their parent, so every disc's
// files count.
func TestLocateLinkedDiscFolders(t *testing.T) {
	const dir = "Artist/Album (1999)"
	fsys := fstest.MapFS{
		dir + "/CD1/01.flac": tagged(1, 1, ""),
		dir + "/CD2/01.flac": tagged(2, 1, ""),
		dir + "/CD2/02.flac": tagged(2, 2, ""),
	}
	r, ok := LocateLinked(fsys, []Track{
		{Disc: 1, Number: 1, HasFile: true, Linked: dir + "/CD1/01.flac"},
		{Disc: 2, Number: 1, HasFile: true, Linked: dir + "/CD2/01.flac"},
		{Disc: 2, Number: 2, HasFile: true, Linked: dir + "/CD2/02.flac"},
	})
	if !ok || r.AlbumDir != dir || r.ArtistDir != "Artist" || r.AlbumFiles != 3 {
		t.Fatalf("%v %+v", ok, r)
	}
}

// A single-disc album whose files sit in a "CD1" folder of their own is
// still the folder above it.
func TestLocateLinkedOneDiscFolder(t *testing.T) {
	const dir = "Artist/Album"
	fsys := fstest.MapFS{dir + "/Disc 1/01.flac": tagged(1, 1, "")}
	r, ok := LocateLinked(fsys, []Track{{Disc: 1, Number: 1, HasFile: true, Linked: dir + "/Disc 1/01.flac"}})
	if !ok || r.AlbumDir != dir || r.ArtistDir != "Artist" {
		t.Fatalf("%v %+v", ok, r)
	}
}

// One file linked from another album's folder (a HolyArrs mislink): the
// album folder is where most linked files are, and the stray one is still
// checked where HolyArrs has it.
func TestLocateLinkedStrayFile(t *testing.T) {
	fsys := fstest.MapFS{
		"A/Album/01.flac": tagged(1, 1, ""),
		"A/Album/02.flac": tagged(1, 2, ""),
		"A/Other/07.flac": tagged(1, 7, ""),
	}
	r, ok := LocateLinked(fsys, []Track{
		{Disc: 1, Number: 1, HasFile: true, Linked: "A/Album/01.flac"},
		{Disc: 1, Number: 2, HasFile: true, Linked: "A/Album/02.flac"},
		{Disc: 1, Number: 3, HasFile: true, Linked: "A/Other/07.flac"},
	})
	if !ok || r.AlbumDir != "A/Album" || r.AlbumFiles != 2 {
		t.Fatalf("%v %+v", ok, r)
	}
	if g := r.Tracks[2]; g.Path != "A/Other/07.flac" || g.By != ByLinked {
		t.Fatalf("stray: %+v", g)
	}
}

// A linked path that is gone by the time the plugin looks (moved, share
// dropped) is not trusted: the track is located as before.
func TestLocateLinkedGoneFile(t *testing.T) {
	fsys := fstest.MapFS{
		"A/Album/01.flac": tagged(1, 1, ""),
		"A/Album/02.flac": tagged(1, 2, ""),
	}
	r, ok := LocateLinked(fsys, []Track{
		{Disc: 1, Number: 1, HasFile: true, Linked: "A/Album/01.flac"},
		{Disc: 1, Number: 2, HasFile: true, Linked: "A/Album/02 - renamed.flac"},
	})
	if !ok {
		t.Fatal("not used")
	}
	if g := r.Tracks[1]; g.Path != "A/Album/02.flac" || g.By == ByLinked {
		t.Fatalf("gone: %+v", g)
	}
}

// A linked file is never also matched to a track HolyArrs left without a
// link: here track 2's tags point at the file linked to track 1.
func TestLocateLinkedFileNotReused(t *testing.T) {
	fsys := fstest.MapFS{
		"A/Album/x.flac": tagged(1, 2, ""),
		"A/Album/y.flac": tagged(1, 9, ""),
	}
	r, ok := LocateLinked(fsys, []Track{
		{Disc: 1, Number: 1, HasFile: true, Linked: "A/Album/x.flac"},
		{Disc: 1, Number: 2, HasFile: true},
	})
	if !ok || r.Tracks[0].Path != "A/Album/x.flac" || r.Tracks[1].Path != "" || r.Tracks[1].By != NotFound {
		t.Fatalf("%v %+v", ok, r.Tracks)
	}
}

// Nothing linked (an older HolyArrs, or files outside the granted
// folders): not used, the caller locates by name.
func TestLocateLinkedNothingLinked(t *testing.T) {
	fsys := fstest.MapFS{"A/Album/01.flac": tagged(1, 1, "")}
	if _, ok := LocateLinked(fsys, []Track{{Disc: 1, Number: 1, HasFile: true}}); ok {
		t.Fatal("used with no link")
	}
	if _, ok := LocateLinked(fsys, []Track{{Disc: 1, Number: 1, HasFile: true, Linked: "A/Album/gone.flac"}}); ok {
		t.Fatal("used when every linked file is gone")
	}
}

// Linked paths are never trusted to stay inside the folder: anything that
// isn't a clean relative path is ignored.
func TestLocateLinkedRejectsBadPaths(t *testing.T) {
	fsys := fstest.MapFS{"A/Album/01.flac": tagged(1, 1, "")}
	for _, p := range []string{"../A/Album/01.flac", "/A/Album/01.flac", "A/../A/Album/01.flac", ""} {
		if _, ok := LocateLinked(fsys, []Track{{Disc: 1, Number: 1, HasFile: true, Linked: p}}); ok {
			t.Errorf("%q used", p)
		}
	}
}
