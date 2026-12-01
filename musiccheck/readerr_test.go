package musiccheck

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
)

// badDirFS fails listing one folder.
type badDirFS struct {
	fstest.MapFS
	bad string
}

func (f badDirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.bad {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("stale file handle")}
	}
	return f.MapFS.ReadDir(name)
}

func (f badDirFS) Open(name string) (fs.File, error) {
	if name == f.bad {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("stale file handle")}
	}
	return f.MapFS.Open(name)
}

// A folder that can't be listed is reported as ReadErr, the music folder
// and the artist folder alike; a missing artist is not an error.
func TestLocateReadErr(t *testing.T) {
	m := fstest.MapFS{"Artist/2020 - Album/01 - One.flac": {Data: []byte("x")}}
	tracks := []Track{{Disc: 1, Number: 1, Name: "One", HasFile: true}}
	if r := Locate(m, "Nobody", "Album", 2020, tracks); r.ReadErr != "" || r.Reason != "artist folder not found" {
		t.Fatalf("%+v", r)
	}
	if r := Locate(badDirFS{m, "."}, "Artist", "Album", 2020, tracks); r.ReadErr == "" || r.Reason != r.ReadErr {
		t.Fatalf("music folder: %+v", r)
	}
	r := Locate(badDirFS{m, "Artist"}, "Artist", "Album", 2020, tracks)
	if r.ReadErr == "" || r.ArtistDir != "Artist" {
		t.Fatalf("artist folder: %+v", r)
	}
	if v := CheckAlbum(t.Context(), m, r, &Album{Tracks: tracks}, Options{Level: LevelIntegrity}); v.ReadErr != r.ReadErr {
		t.Fatalf("verdict carries it: %q", v.ReadErr)
	}
}

func TestShapeOnlyFail(t *testing.T) {
	base := func() Verdict {
		return Verdict{Result: Fail, Shape: &ShapeResult{Status: Fail}, Files: []FileResult{{Path: "a", Integrity: Pass}, {Path: "b", Integrity: Unknown}}}
	}
	if !base().ShapeOnlyFail() {
		t.Fatal("lengths only")
	}
	v := base()
	v.Identity = &IdentityResult{Status: Unknown}
	if !v.ShapeOnlyFail() {
		t.Fatal("identity not checked still counts")
	}
	for name, mod := range map[string]func(*Verdict){
		"identity failed": func(v *Verdict) { v.Identity = &IdentityResult{Status: Fail} },
		"damaged file":    func(v *Verdict) { v.Files[1].Integrity = Fail },
		"shape passed":    func(v *Verdict) { v.Shape.Status = Pass },
		"no shape":        func(v *Verdict) { v.Shape = nil },
		"not a fail":      func(v *Verdict) { v.Result = Unsure },
	} {
		v := base()
		mod(&v)
		if v.ShapeOnlyFail() {
			t.Fatal(name)
		}
	}
}

func TestVerb(t *testing.T) {
	if Verb(1, "has", "have") != "has" || Verb(0, "has", "have") != "have" || Verb(2, "has", "have") != "have" {
		t.Fatal("verb")
	}
}

// HolyArrs names album folders "Name (Year)". A short album name that is
// also part of a sibling's ("Spirit" / "LiVE SPiRiTS", "Memento Mori" /
// "Memento Mori - Mexico City", "A" / "Aqualung") must still resolve.
func TestAlbumDirTrailingYear(t *testing.T) {
	f := func(p string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(p)} }
	m := fstest.MapFS{
		"DM/Spirit (2017)/01 - Going Backwards.flac":                  f("1"),
		"DM/LiVE SPiRiTS SOUNDTRACK (2020)/01 - Going Backwards.flac": f("2"),
		"DM/Memento Mori (2023)/01 - My Cosmos.flac":                  f("3"),
		"DM/Memento Mori - Mexico City (2025)/01 - My Cosmos.flac":    f("4"),
		"JT/A (1980)/01 - Crossfire.flac":                             f("5"),
		"JT/Aqualung (1971)/01 - Aqualung.flac":                       f("6"),
		"JT/Benefit (1970)/01 - With You There to Help Me.flac":       f("7"),
	}
	for _, tc := range []struct {
		artist, album string
		year          int
		want          string
	}{
		{"DM", "Spirit", 2017, "DM/Spirit (2017)"},
		{"DM", "Spirit", 0, "DM/Spirit (2017)"},
		{"DM", "Memento Mori", 2023, "DM/Memento Mori (2023)"},
		{"DM", "Memento Mori", 1999, "DM/Memento Mori (2023)"}, // wrong year: the name still decides
		{"JT", "A", 1980, "JT/A (1980)"},
		{"JT", "Aqualung", 1971, "JT/Aqualung (1971)"},
	} {
		r := Locate(m, tc.artist, tc.album, tc.year, []Track{{Disc: 1, Number: 1, HasFile: true}})
		if r.AlbumDir != tc.want {
			t.Errorf("%s %d: %q, want %q", tc.album, tc.year, r.AlbumDir, tc.want)
		}
	}
}
