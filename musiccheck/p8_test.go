package musiccheck

import (
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// Package 8 cases from the live sweep, as synthetic shapes.

func discTitled(disc, track int, title, release string, pad int) *fstest.MapFile {
	kv := map[string]string{"DISCNUMBER": strconv.Itoa(disc), "TRACKNUMBER": strconv.Itoa(track), "TITLE": title}
	if release != "" {
		kv["MUSICBRAINZ_ALBUMID"] = release
	}
	return taggedFLAC(kv, pad)
}

// A deluxe edition filed under the album's name: every file is a 2022
// remaster (other recording ids) in the deluxe running order. The album's
// track 1 is the deluxe's 1-12; position 1-01 holds another song. The title
// tag must win over the position (Terror Twilight, PLAN §7.2 package 8.1).
func TestLocateTitleBeatsPosition(t *testing.T) {
	const dir = "Band/1999 - Dusk_ Farewell Horizontal/"
	const rel = "00000000-0000-4000-8000-0000000d1e01"
	deluxe := []string{"Platform Song", "The Hex", "A Light", "Gold Cream", "Ann Cries", "Billie", "Jam",
		"Leagues", "Rope", "Shag", "Speak, Remember", "Spit at Strangers"}
	m := fstest.MapFS{}
	for i, n := range deluxe {
		m[dir+"1-"+pad2(i+1)+" - "+n+" (2022 Remaster).flac"] = discTitled(1, i+1, n+" (2022 Remaster)", rel, i+1)
	}
	m[dir+"2-05 - Leagues (Demo Version - 2022 Remaster).flac"] = discTitled(2, 5, "Leagues (Demo Version - 2022 Remaster)", rel, 205)
	m[dir+"2-14 - Spit at Strangers (SM Demo).flac"] = discTitled(2, 14, "Spit at Strangers (SM Demo)", rel, 214)
	tracks := []Track{
		{Disc: 1, Number: 1, Name: "Spit at Strangers", RecordingID: "00000000-0000-4000-8000-00000000aa01", HasFile: true},
		{Disc: 1, Number: 2, Name: "Jam"},
		{Disc: 1, Number: 3, Name: "A Light", RecordingID: "00000000-0000-4000-8000-00000000aa03", HasFile: true},
		{Disc: 1, Number: 5, Name: "Leagues", HasFile: true},
	}
	r := Locate(m, "Band", "Dusk", 1999, tracks)
	want := map[int]string{
		1: dir + "1-12 - Spit at Strangers (2022 Remaster).flac",
		3: dir + "1-03 - A Light (2022 Remaster).flac",
		5: dir + "1-08 - Leagues (2022 Remaster).flac", // not the demo
	}
	for _, l := range r.Tracks {
		w, ok := want[l.Track.Number]
		if !ok {
			continue
		}
		by := ByTitle
		if l.Track.Number == 3 {
			by = ByPosition // its own position, and the title agrees
		}
		if l.Path != w || l.By != by {
			t.Errorf("track %d: %q by %s, want %q by %s", l.Track.Number, l.Path, l.By, w, by)
		}
	}
}

// A dub after the track: file 08 has the track's title, file 09 (tagged
// track 9, the track's own number) is "[secret dub]" (too oh won nein).
func TestLocateTitleBeatsPositionDub(t *testing.T) {
	const dir = "aya/2020 - too oh/"
	m := fstest.MapFS{
		dir + "08 - think i'm gonna make a move.flac":              discTitled(1, 8, "think i'm gonna make a move", "", 8),
		dir + "09 - think i'm gonna make a move [secret dub].flac": discTitled(1, 9, "think i'm gonna make a move [secret dub]", "", 9),
	}
	r := Locate(m, "aya", "too oh", 2020, []Track{{Disc: 1, Number: 9, Name: "Think I'm Gonna Make a Move", HasFile: true}})
	if l := r.Tracks[0]; l.Path != dir+"08 - think i'm gonna make a move.flac" || l.By != ByTitle {
		t.Fatalf("%+v", l)
	}
}

// No file has the title: the position still places it, and the file's title
// tag is kept so a wrong length can name it.
func TestLocatePositionWithOtherTitleIsTagged(t *testing.T) {
	m := fstest.MapFS{
		"A/B/01 - x.flac": discTitled(1, 1, "Platform Song (2022 Remaster)", "", 1),
		"A/B/02 - y.flac": discTitled(1, 2, "Second (2022 Remaster)", "", 2),
	}
	r := Locate(m, "A", "B", 0, []Track{
		{Disc: 1, Number: 1, Name: "Spit at Strangers", HasFile: true},
		{Disc: 1, Number: 2, Name: "Second", HasFile: true},
	})
	if l := r.Tracks[0]; l.Path != "A/B/01 - x.flac" || l.By != ByPosition || l.Tagged != "Platform Song (2022 Remaster)" {
		t.Fatalf("%+v", l)
	}
	if l := r.Tracks[1]; l.Path != "A/B/02 - y.flac" || l.Tagged != "" {
		t.Fatalf("title agrees, nothing to name: %+v", l)
	}
}

// Two files with the track's title (an intro on each disc): the position
// decides, as before.
func TestLocateSameTitleTwiceFallsBackToPosition(t *testing.T) {
	m := fstest.MapFS{
		"A/B/a.flac": discTitled(1, 1, "Intro", "", 1),
		"A/B/b.flac": discTitled(2, 1, "Intro", "", 2),
	}
	r := Locate(m, "A", "B", 0, []Track{{Disc: 2, Number: 1, Name: "Intro", HasFile: true}})
	if l := r.Tracks[0]; l.Path != "A/B/b.flac" {
		t.Fatalf("%+v", l)
	}
}

func TestTitleKey(t *testing.T) {
	same := [][2]string{
		{"Spit on a Stranger (2022 Remaster)", "Spit on a Stranger"},
		{"Song - 2011 Remaster", "Song"},
		{"Song (Remastered)", "song"},
		{"Song [Remastered 2009]", "Song"},
		{"Song (2015 Remastered Version)", "Song"},
		{"Ann Don’t Cry (2022 Remaster)", "Ann Don't Cry"},
	}
	for _, c := range same {
		if titleKey(c[0]) != titleKey(c[1]) {
			t.Errorf("%q vs %q: %q, %q", c[0], c[1], titleKey(c[0]), titleKey(c[1]))
		}
	}
	differ := [][2]string{
		{"Major Leagues (Demo Version - 2022 Remaster)", "Major Leagues"},
		{"think i'm gonna make a move [secret dub]", "Think I'm Gonna Make a Move"},
		{"Fantas II - Electric Boogaloo", "Fantas II"},
		{"Scum (Frenetic Mix)", "Scum"},
	}
	for _, c := range differ {
		if titleKey(c[0]) == titleKey(c[1]) {
			t.Errorf("%q and %q should differ", c[0], c[1])
		}
	}
}

// Locate counts the album folder's release-id tags, so the caller can see
// which pressing the files say they are.
func TestLocateCountsReleaseIDs(t *testing.T) {
	m := fstest.MapFS{
		"A/B/01.flac": discTitled(1, 1, "One", "REL-A", 1),
		"A/B/02.flac": discTitled(1, 2, "Two", "rel-a", 2),
		"A/B/03.flac": discTitled(1, 3, "Three", "REL-B", 3),
		"A/B/04.flac": discTitled(1, 4, "Four", "", 4),
		"A/C/01.flac": discTitled(1, 1, "Elsewhere", "REL-C", 5),
	}
	r := Locate(m, "A", "B", 0, []Track{{Disc: 1, Number: 1, Name: "One", HasFile: true}})
	if r.AlbumFiles != 4 || len(r.ReleaseIDs) != 2 || r.ReleaseIDs["rel-a"] != 2 || r.ReleaseIDs["rel-b"] != 1 {
		t.Fatalf("%d files, %v", r.AlbumFiles, r.ReleaseIDs)
	}
}

func shapeRun(exp, act []float64) ShapeResult {
	var ls []Located
	sec := map[string]float64{}
	for i := range exp {
		p := "A/B/" + strconv.Itoa(i+1)
		ls = append(ls, at(i+1, int64(exp[i]*1000), p))
		sec[p] = act[i]
	}
	return Shape(loc(len(exp), ls...), sec, false)
}

// Watery, Domestic: tracks 2 and 3 off by +12.2 s and -11.1 s, together
// within 1.1 s, the rest fine. The split point moved; no audio is missing.
func TestShapeBoundaryMoved(t *testing.T) {
	r := shapeRun([]float64{188.466, 184.173, 120.8, 195.56}, []float64{188.6, 196.33, 109.67, 195.33})
	if r.Status != Unsure {
		t.Fatalf("%+v", r)
	}
	if len(r.Reasons) != 1 || !strings.HasPrefix(r.Reasons[0], "boundary between tracks 1-02 and 1-03 moved 12.2s") {
		t.Fatalf("reasons %q", r.Reasons)
	}
	for i, st := range r.Tracks {
		if want := map[bool]Status{true: Unsure, false: Pass}[i == 1 || i == 2]; st.Status != want {
			t.Fatalf("track %d: %+v", i+1, st)
		}
	}
}

func TestShapeBoundaryNotMoved(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exp, act []float64
	}{
		{"both longer", []float64{140.3, 156.5}, []float64{147.1, 165.7}},
		{"sum off by more than 2 s", []float64{184.2, 120.8}, []float64{196.3, 105.0}},
		{"not adjacent", []float64{184.2, 200, 120.8}, []float64{196.3, 200, 109.7}},
		{"a preview is no boundary", []float64{240, 30}, []float64{30.5, 239.6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := shapeRun(tc.exp, tc.act); r.Status != Fail {
				t.Fatalf("%+v", r)
			}
		})
	}
	// a moved boundary beside a real fail: the album still fails, on the
	// other track only
	r := shapeRun([]float64{184.2, 120.8, 200}, []float64{196.3, 109.7, 150})
	if r.Status != Fail || len(r.Reasons) != 2 || !strings.HasPrefix(r.Reasons[0], "1 of 3 tracks has the wrong length") {
		t.Fatalf("%+v", r)
	}
}

// Neighbours in the list but not on the album (track 2 has no file in
// HolyArrs): no boundary between 1 and 3.
func TestShapeBoundaryNeedsConsecutiveTracks(t *testing.T) {
	ls := []Located{at(1, 184200, "A/B/1"), {Track: Track{Disc: 1, Number: 2, LengthMS: 200000}, By: NoFile}, at(3, 120800, "A/B/3")}
	r := Shape(loc(2, ls...), map[string]float64{"A/B/1": 196.3, "A/B/3": 109.7}, false)
	if r.Status != Fail {
		t.Fatalf("%+v", r)
	}
}

func TestShapeSingularVerb(t *testing.T) {
	r := shapeRun([]float64{200, 200, 200}, []float64{200, 150, 200})
	if r.Reasons[0] != "1 of 3 tracks has the wrong length" {
		t.Fatalf("%q", r.Reasons)
	}
	ls := []Located{at(1, 200000, "A/B/1"), {Track: Track{Disc: 1, Number: 2, LengthMS: 200000}, By: NoFile}}
	r = Shape(loc(1, ls...), map[string]float64{"A/B/1": 200}, false)
	if len(r.Notes) != 1 || r.Notes[0] != "1 track has no file in HolyArrs: not checked" {
		t.Fatalf("%q", r.Notes)
	}
}

// FitsEach is all or nothing, and nothing to fit explains nothing: a shape
// fail on the album total alone has no failing file, so it never moves.
func TestFitsEach(t *testing.T) {
	tracks := []Track{{Disc: 1, Number: 1, Name: "A", LengthMS: 100000}, {Disc: 1, Number: 2, Name: "B", LengthMS: 200000}}
	for _, tc := range []struct {
		files []SiblingFile
		want  bool
	}{
		{nil, false},
		{[]SiblingFile{{Disc: 1, Number: 2, Title: "B", Seconds: 201}}, true},
		{[]SiblingFile{{Disc: 1, Number: 1, Title: "A", Seconds: 100}, {Disc: 1, Number: 2, Title: "B", Seconds: 150}}, false},
		{[]SiblingFile{{Disc: 1, Number: 1, Title: "Other", Seconds: 100}}, false},
		{[]SiblingFile{{Disc: 1, Number: 3, Seconds: 100}}, false},
	} {
		if got := FitsEach(tc.files, tracks); got != tc.want {
			t.Errorf("%+v: %v", tc.files, got)
		}
	}
}
