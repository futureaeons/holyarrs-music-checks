package musiccheck

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func blob(n int) *fstest.MapFile { return &fstest.MapFile{Data: []byte(strings.Repeat("x", n))} }

// taggedFLAC builds a FLAC header (no audio) carrying Vorbis comments, which
// is all the tag reader looks at. pad makes files of equal tags differ in size.
func taggedFLAC(kv map[string]string, pad int) *fstest.MapFile {
	var b bytes.Buffer
	b.WriteString("fLaC")
	b.Write([]byte{0x00, 0, 0, 34}) // STREAMINFO, not last
	b.Write(make([]byte, 34))
	var vc bytes.Buffer
	le := func(n int) { _ = binary.Write(&vc, binary.LittleEndian, uint32(n)) }
	le(4)
	vc.WriteString("test")
	le(len(kv))
	for k, v := range kv {
		le(len(k) + 1 + len(v))
		vc.WriteString(k + "=" + v)
	}
	n := vc.Len()
	b.Write([]byte{0x84, byte(n >> 16), byte(n >> 8), byte(n)}) // VORBIS_COMMENT, last
	b.Write(vc.Bytes())
	b.Write(make([]byte, pad))
	return &fstest.MapFile{Data: b.Bytes()}
}

func tagged(disc, track int, rec string) *fstest.MapFile {
	kv := map[string]string{"TRACKNUMBER": strconv.Itoa(track), "DISCNUMBER": strconv.Itoa(disc)}
	if rec != "" {
		kv["MUSICBRAINZ_TRACKID"] = rec
	}
	return taggedFLAC(kv, disc*100+track)
}

func TestFold(t *testing.T) {
	for _, c := range [][2]string{{"S:t Frances", "S_t Frances"}, {"Björk", "Bjork"}, {"Bonnie “Prince” Billy", "Bonnie _Prince_ Billy"}, {"AC/DC", "AC_DC"}} {
		if Fold(c[0]) != Fold(c[1]) {
			t.Errorf("%q vs %q: %q != %q", c[0], c[1], Fold(c[0]), Fold(c[1]))
		}
	}
}

func TestReadTags(t *testing.T) {
	fsys := fstest.MapFS{"a.flac": tagged(2, 7, "rec-1"), "b.flac": blob(10)}
	got := ReadTags(fsys, "a.flac")
	if got.Err || got.Disc != 2 || got.Track != 7 || got.RecordingID != "rec-1" {
		t.Fatalf("tags: %+v", got)
	}
	if !ReadTags(fsys, "b.flac").Err {
		t.Fatal("untagged file should report Err")
	}
}

func TestLocateBySize(t *testing.T) {
	fsys := fstest.MapFS{
		"1900/2008 - 1900/01 - 1900.flac":      blob(100),
		"1900/2008 - 1900/02 - Gud.flac":       blob(200),
		"1900/2016 - Tekno/01 - Den.flac":      blob(300),
		"1900/2016 - Tekno/02 - Maskiner.flac": blob(200), // same size as 2008 track 2
		"1900/2016 - Tekno/cover.jpg":          blob(300),
		"Other/2001 - X/01 - a.flac":           blob(100),
	}
	r := Locate(fsys, "1900", "1900", 2008, []Track{{Disc: 1, Number: 1, Size: 100}, {Disc: 1, Number: 2, Size: 200}, {Disc: 1, Number: 3, Size: 999}, {Disc: 1, Number: 4}})
	if r.ArtistDir != "1900" || r.AlbumDir != "1900/2008 - 1900" || r.AlbumFiles != 2 {
		t.Fatalf("dirs: %+v", r)
	}
	want := []struct{ path, by string }{
		{"1900/2008 - 1900/01 - 1900.flac", BySize},
		{"1900/2008 - 1900/02 - Gud.flac", BySizeAlbum},
		{"", NotFound},
		{"", NoFile},
	}
	for i, w := range want {
		if r.Tracks[i].Path != w.path || r.Tracks[i].By != w.by {
			t.Errorf("track %d: got %q/%s want %q/%s", i+1, r.Tracks[i].Path, r.Tracks[i].By, w.path, w.by)
		}
	}
}

// Table tests for the library oddities seen in the Phase 0 corpus run.
// Sizes are unknown (what a plugin gets from HolyArrs 1.3.6): only
// HasFile, names, positions and recording ids.
func TestLocateOddities(t *testing.T) {
	type want struct{ path, by string }
	cases := []struct {
		name          string
		fsys          fstest.MapFS
		artist, album string
		year          int
		tracks        []Track
		want          []want
		albumDir      string
	}{
		{
			// DJ-Kicks style: the same recording on the mixed and the
			// unmixed disc. recording + position keeps them apart.
			name: "same recording on two discs",
			fsys: fstest.MapFS{
				"Moodymann/2016 - DJ-Kicks/CD1/01.flac": tagged(1, 1, "rec-a"),
				"Moodymann/2016 - DJ-Kicks/CD2/01.flac": tagged(2, 1, "rec-a"),
				"Moodymann/2016 - DJ-Kicks/CD2/02.flac": tagged(2, 2, "rec-b"),
			},
			artist: "Moodymann", album: "DJ-Kicks", year: 2016,
			tracks: []Track{{Disc: 2, Number: 1, RecordingID: "rec-a", HasFile: true}, {Disc: 1, Number: 1, RecordingID: "rec-a", HasFile: true}, {Disc: 2, Number: 2, RecordingID: "rec-b", HasFile: true}},
			want: []want{
				{"Moodymann/2016 - DJ-Kicks/CD2/01.flac", ByRecordingPosition},
				{"Moodymann/2016 - DJ-Kicks/CD1/01.flac", ByRecordingPosition},
				{"Moodymann/2016 - DJ-Kicks/CD2/02.flac", ByRecordingPosition},
			},
			albumDir: "Moodymann/2016 - DJ-Kicks",
		},
		{
			// an alias with no shared name (Rémi Gallego filed under The
			// Algorithm): not found, never guessed
			name:   "alias folder",
			fsys:   fstest.MapFS{"The Algorithm/2012 - Polymorphic Code/01.flac": tagged(1, 1, "rec-x")},
			artist: "Rémi Gallego", album: "Polymorphic Code", year: 2012,
			tracks: []Track{{Disc: 1, Number: 1, RecordingID: "rec-y", HasFile: true}},
			want:   []want{{"", NotFound}},
		},
		{
			// "The X" for "X", no folder named X: recording id in the
			// related folder
			name:   "The X folder",
			fsys:   fstest.MapFS{"The Pentangle/1969 - Basket of Light/03.flac": tagged(1, 3, "rec-p")},
			artist: "Pentangle", album: "Basket of Light", year: 1969,
			tracks: []Track{{Disc: 1, Number: 3, RecordingID: "rec-p", HasFile: true}},
			want:   []want{{"The Pentangle/1969 - Basket of Light/03.flac", ByRecording}},
		},
		{
			// long album names are cut short on disk
			name: "truncated album folder",
			fsys: fstest.MapFS{
				"Jeffrey Lewis/2020 - 2019 Tapes (Cowardly & Brave & Stupid & Smart & Happy-Ever-After & Doo/01.flac": tagged(1, 1, ""),
			},
			artist: "Jeffrey Lewis", album: "2019 Tapes (Cowardly & Brave & Stupid & Smart & Happy-Ever-After & Doomed)", year: 2020,
			tracks:   []Track{{Disc: 1, Number: 1, HasFile: true}},
			want:     []want{{"Jeffrey Lewis/2020 - 2019 Tapes (Cowardly & Brave & Stupid & Smart & Happy-Ever-After & Doo/01.flac", ByPosition}},
			albumDir: "Jeffrey Lewis/2020 - 2019 Tapes (Cowardly & Brave & Stupid & Smart & Happy-Ever-After & Doo",
		},
		{
			name:   "symbol-only album name",
			fsys:   fstest.MapFS{"Ritualz/2010 - †‡†/02.flac": tagged(1, 2, "")},
			artist: "Ritualz", album: "†‡†", year: 2010,
			tracks:   []Track{{Disc: 1, Number: 2, HasFile: true}},
			want:     []want{{"Ritualz/2010 - †‡†/02.flac", ByPosition}},
			albumDir: "Ritualz/2010 - †‡†",
		},
		{
			// two folders fold to the same artist: refuse
			name:   "ambiguous artist folder",
			fsys:   fstest.MapFS{"AC_DC/a/01.flac": tagged(1, 1, "r"), "AC-DC/a/01.flac": tagged(1, 1, "r")},
			artist: "AC/DC", album: "a",
			tracks: []Track{{Disc: 1, Number: 1, HasFile: true}},
			want:   []want{{"", NotFound}},
		},
		{
			// the album filed under another pressing's name: recording ids
			// across the artist folder
			name:   "album under another name",
			fsys:   fstest.MapFS{"Ritualz/2010 - CDR/01.flac": tagged(1, 1, "rec-c"), "Ritualz/2011 - Other/01.flac": tagged(1, 1, "rec-o")},
			artist: "Ritualz", album: "†‡†", year: 2010,
			tracks: []Track{{Disc: 1, Number: 1, RecordingID: "rec-c", HasFile: true}},
			want:   []want{{"Ritualz/2010 - CDR/01.flac", ByRecording}},
		},
		{
			// untagged duplicates in the album folder: disc+track can't
			// pin one, so not found
			name: "two files claim one position",
			fsys: fstest.MapFS{
				"X Band/2001 - Y/01 a.flac": tagged(1, 1, ""),
				"X Band/2001 - Y/01 b.flac": tagged(1, 1, ""),
			},
			artist: "X Band", album: "Y", year: 2001,
			tracks:   []Track{{Disc: 1, Number: 1, HasFile: true}},
			want:     []want{{"", NotFound}},
			albumDir: "X Band/2001 - Y",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Locate(c.fsys, c.artist, c.album, c.year, c.tracks)
			if c.albumDir != "" && r.AlbumDir != c.albumDir {
				t.Errorf("album dir %q, want %q", r.AlbumDir, c.albumDir)
			}
			for i, w := range c.want {
				if g := r.Tracks[i]; g.Path != w.path || g.By != w.by {
					t.Errorf("track %d: got %q/%s want %q/%s", i+1, g.Path, g.By, w.path, w.by)
				}
			}
		})
	}
}

func TestLocateArtistFolded(t *testing.T) {
	fsys := fstest.MapFS{"Bonnie _Prince_ Billy/1999 - I See a Darkness/01 - a.mp3": blob(5)}
	r := Locate(fsys, "Bonnie “Prince” Billy", "I See a Darkness", 1999, []Track{{Number: 1, Size: 5}})
	if r.Tracks[0].By != BySize {
		t.Fatalf("%+v", r)
	}
}

func TestLocateRelatedFolderBySize(t *testing.T) {
	fsys := fstest.MapFS{
		"The Pentangle/1977 - Pentangling/01 - a.flac": blob(7),
		"Pentangle Tribute/x/01 - b.flac":              blob(8),
	}
	r := Locate(fsys, "Pentangle", "Pentangling", 1977, []Track{{Number: 1, Size: 7}})
	if r.Tracks[0].Path != "The Pentangle/1977 - Pentangling/01 - a.flac" {
		t.Fatalf("%+v", r)
	}
	// same size in two related folders: refuse
	fsys["Pentangle Tribute/x/02 - c.flac"] = blob(7)
	r = Locate(fsys, "Pentangle", "Pentangling", 1977, []Track{{Number: 1, Size: 7}})
	if r.Tracks[0].By != NotFound {
		t.Fatalf("guessed: %+v", r)
	}
}

func TestLocateInFolder(t *testing.T) {
	fsys := fstest.MapFS{
		"dl/01.flac":    tagged(1, 1, "r1"),
		"dl/02.flac":    tagged(1, 2, "r2"),
		"dl/bonus.flac": tagged(1, 9, ""),
	}
	r := LocateInFolder(fsys, "dl", []Track{{Disc: 1, Number: 1, RecordingID: "r1"}, {Disc: 1, Number: 2, RecordingID: "r2"}, {Disc: 1, Number: 3}})
	if r.AlbumFiles != 3 {
		t.Fatalf("album files %d", r.AlbumFiles)
	}
	if r.Tracks[0].Path != "dl/01.flac" || r.Tracks[1].Path != "dl/02.flac" || r.Tracks[2].By != NotFound {
		t.Fatalf("%+v", r.Tracks)
	}
	if got := ListAudio(fstest.MapFS{"d/b.flac": blob(1), "d/a.mp3": blob(1), "d/c.jpg": blob(1)}, "d"); strings.Join(got, ",") != "d/a.mp3,d/b.flac" {
		t.Fatalf("ListAudio %v", got)
	}
}

// Tags with no position (APE, WAV, untagged M4A): disc and track come from
// the file name, cross-checked against the track title when known.
func TestLocateByFileName(t *testing.T) {
	fsys := fstest.MapFS{
		"Band/2005 - Album/1-01 - Intro.ape":       blob(10),
		"Band/2005 - Album/1-02 - Second Song.ape": blob(11),
		"Band/2005 - Album/2-01 - Intro.ape":       blob(12),
		"Band/2005 - Album/03 - Wrong Title.ape":   blob(13),
		"Duo/2017 - Sides/CD2/01 - Side B.wav":     blob(14),
		"Duo/2017 - Sides/CD1/01 - Side A.wav":     blob(15),
		"Tag/2001 - T/05 - Five.flac":              tagged(1, 9, ""),
	}
	r := Locate(fsys, "Band", "Album", 2005, []Track{
		{Disc: 1, Number: 1, Name: "Intro", HasFile: true},
		{Disc: 1, Number: 2, Name: "Second Song", HasFile: true},
		{Disc: 2, Number: 1, Name: "Intro", HasFile: true},
		{Disc: 1, Number: 3, Name: "Third Song", HasFile: true}, // title disagrees
	})
	want := []string{"Band/2005 - Album/1-01 - Intro.ape", "Band/2005 - Album/1-02 - Second Song.ape", "Band/2005 - Album/2-01 - Intro.ape", ""}
	for i, w := range want {
		if r.Tracks[i].Path != w {
			t.Errorf("track %d: %q (%s), want %q", i, r.Tracks[i].Path, r.Tracks[i].By, w)
		}
		if w != "" && r.Tracks[i].By != ByFileName {
			t.Errorf("track %d by %s", i, r.Tracks[i].By)
		}
	}
	// disc from a CD<n> subfolder
	r = Locate(fsys, "Duo", "Sides", 2017, []Track{{Disc: 1, Number: 1, Name: "Side A", HasFile: true}, {Disc: 2, Number: 1, Name: "Side B", HasFile: true}})
	if r.Tracks[0].Path != "Duo/2017 - Sides/CD1/01 - Side A.wav" || r.Tracks[1].Path != "Duo/2017 - Sides/CD2/01 - Side B.wav" {
		t.Errorf("disc folders: %+v", r.Tracks)
	}
	// readable tags with another position win over the name
	r = Locate(fsys, "Tag", "T", 2001, []Track{{Disc: 1, Number: 5, Name: "Five", HasFile: true}})
	if r.Tracks[0].By != NotFound {
		t.Errorf("name overrode tags: %+v", r.Tracks[0])
	}
	// two files claiming the same position: no guess
	fsys["Band/2005 - Album/1-01 - Intro (alt).ape"] = blob(16)
	r = Locate(fsys, "Band", "Album", 2005, []Track{{Disc: 1, Number: 1, Name: "Intro", HasFile: true}})
	if r.Tracks[0].By != NotFound {
		t.Errorf("ambiguous name guessed: %+v", r.Tracks[0])
	}
	for _, c := range []struct {
		name        string
		disc, track int
		ok          bool
	}{{"a/01 - x.flac", 1, 1, true}, {"a/01. x.flac", 1, 1, true}, {"a/2.03 x.flac", 2, 3, true}, {"a/12 x.flac", 1, 12, true}, {"a/2001 - x.flac", 0, 0, false}, {"a/Intro.flac", 0, 0, false}, {"a/00 - x.flac", 1, 0, false}} {
		d, n, _, ok := nameOrder(c.name, "a")
		if ok != c.ok || (ok && (d != c.disc || n != c.track)) {
			t.Errorf("nameOrder(%q) = %d %d %v", c.name, d, n, ok)
		}
	}
}
