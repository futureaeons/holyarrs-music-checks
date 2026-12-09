package musiccheck

import (
	"testing"
	"testing/fstest"
)

// scoreCase builds a located album of n tracks (one file each, all in
// HolyArrs) with shape and identity results that pass, for the cases to
// spoil.
func scoreCase(n int) (LocateResult, *Verdict) {
	var loc LocateResult
	v := &Verdict{Shape: &ShapeResult{Status: Pass}, Identity: &IdentityResult{Status: Pass}}
	for i := 1; i <= n; i++ {
		p := "a/" + string(rune('a'+i)) + ".flac"
		loc.Tracks = append(loc.Tracks, Located{Track: Track{Disc: 1, Number: i, LengthMS: 200000, HasFile: true}, Path: p, By: ByLinked})
		v.Files = append(v.Files, FileResult{Path: p, Integrity: Pass, Seconds: 200})
		v.Shape.Tracks = append(v.Shape.Tracks, ShapeTrack{Disc: 1, Number: i, Status: Pass, Expected: 200, Actual: 200})
		v.Identity.Tracks = append(v.Identity.Tracks, IdentityTrack{Disc: 1, Number: i, Status: Pass})
	}
	return loc, v
}

func scores(t *testing.T, s *Score) (album, files int) {
	t.Helper()
	if s == nil {
		t.Fatal("no score")
	}
	a, ok := s.AlbumScore()
	if !ok {
		t.Fatal("no album score")
	}
	f, ok := s.FilesScore()
	if !ok {
		t.Fatal("no files score")
	}
	return a, f
}

func TestScoreWeights(t *testing.T) {
	for _, c := range []struct {
		name         string
		spoil        func(loc *LocateResult, v *Verdict)
		opt          Options
		album, files int
		damaged      int
	}{
		{"clean", func(*LocateResult, *Verdict) {}, Options{}, 100, 100, 0},
		{"one damaged of ten", func(_ *LocateResult, v *Verdict) {
			v.Files[2].Integrity = Fail
		}, Options{}, 90, 90, 1},
		{"damaged and cut short counts once", func(_ *LocateResult, v *Verdict) {
			v.Files[2].Integrity = Fail
			v.Shape.Tracks[2].Status, v.Shape.Tracks[2].Actual = Fail, 60
		}, Options{}, 90, 90, 1},
		{"wrong length is half a track", func(_ *LocateResult, v *Verdict) {
			v.Shape.Tracks[0].Status, v.Shape.Tracks[0].Actual = Fail, 230
		}, Options{}, 95, 100, 0},
		{"cut to under half is a whole track", func(_ *LocateResult, v *Verdict) {
			v.Shape.Tracks[0].Status, v.Shape.Tracks[0].Actual = Fail, 30
		}, Options{}, 90, 100, 0},
		{"moved boundary is a quarter each", func(_ *LocateResult, v *Verdict) {
			v.Shape.Tracks[3].Status, v.Shape.Tracks[4].Status = Unsure, Unsure
		}, Options{}, 95, 100, 0},
		{"not found in the library is half", func(loc *LocateResult, v *Verdict) {
			loc.Tracks[9].Path = ""
			v.Files = v.Files[:9]
			v.Shape.Tracks[9] = ShapeTrack{Disc: 1, Number: 10, Status: Unsure, Reason: "file not found"}
			v.Identity.Tracks = v.Identity.Tracks[:9]
		}, Options{}, 95, 100, 0},
		{"missing from a whole-album folder is whole", func(loc *LocateResult, v *Verdict) {
			loc.Tracks[9].Path = ""
			v.Files = v.Files[:9]
			v.Shape.Tracks[9] = ShapeTrack{Disc: 1, Number: 10, Status: Fail, Reason: "missing"}
			v.Identity.Tracks = v.Identity.Tracks[:9]
		}, Options{ExpectAll: true}, 90, 100, 0},
		{"no file in HolyArrs is not scored", func(loc *LocateResult, v *Verdict) {
			loc.Tracks[9] = Located{Track: Track{Disc: 1, Number: 10}, By: NoFile}
			v.Files = v.Files[:9]
			v.Shape.Tracks = v.Shape.Tracks[:9]
			v.Identity.Tracks = v.Identity.Tracks[:9]
		}, Options{}, 100, 100, 0},
		{"another recording when identity fails is whole", func(_ *LocateResult, v *Verdict) {
			v.Identity.Status = Fail
			for i := range 5 {
				v.Identity.Tracks[i].Status, v.Identity.Tracks[i].Reason = Unsure, reasonForeign
			}
		}, Options{}, 50, 100, 0},
		{"a lone other recording on a passing album is a quarter", func(_ *LocateResult, v *Verdict) {
			v.Identity.Tracks[0].Status, v.Identity.Tracks[0].Reason = Unsure, reasonForeign
		}, Options{}, 97, 100, 0},
		{"sounds like another track is half", func(_ *LocateResult, v *Verdict) {
			v.Identity.Status = Unsure
			v.Identity.Tracks[0].Status, v.Identity.Tracks[1].Status = Unsure, Unsure
		}, Options{}, 90, 100, 0},
		{"album runs long with every track in tolerance", func(_ *LocateResult, v *Verdict) {
			v.Shape.Status = Fail
			for i := range v.Shape.Tracks {
				v.Shape.Tracks[i].Actual = 205 // 2.5 % long
			}
		}, Options{}, 97, 100, 0},
		{"unreadable and unverifiable files are not scored", func(_ *LocateResult, v *Verdict) {
			v.Files[0].Integrity, v.Files[0].Unreadable = Unknown, true
			v.Files[1].Integrity = Unknown
			v.Files[2].Integrity = Fail
		}, Options{}, 90, 87, 1}, // 7 of 8 checkable files intact: 87.5 floors to 87
	} {
		t.Run(c.name, func(t *testing.T) {
			loc, v := scoreCase(10)
			c.spoil(&loc, v)
			s := score(loc, v, c.opt)
			a, f := scores(t, s)
			if a != c.album || f != c.files || s.Damaged != c.damaged {
				t.Errorf("album %d files %d damaged %d, want %d %d %d (%+v)", a, f, s.Damaged, c.album, c.files, c.damaged, *s)
			}
		})
	}
}

// A score above 0 loss never shows as 100: floor, not round.
func TestScoreNeverRoundsUpToWhole(t *testing.T) {
	loc, v := scoreCase(300)
	v.Shape.Tracks[0].Status, v.Shape.Tracks[1].Status = Unsure, Unsure // a moved boundary: 0.5 of 300
	if a, _ := scores(t, score(loc, v, Options{})); a != 99 {
		t.Errorf("album %d, want 99", a)
	}
}

// Another pressing that explains the lengths takes their loss back; a
// damaged file stays.
func TestScoreExplain(t *testing.T) {
	loc, v := scoreCase(10)
	v.Files[0].Integrity = Fail
	for i := 1; i <= 4; i++ {
		v.Shape.Tracks[i].Status, v.Shape.Tracks[i].Actual = Fail, 240
	}
	s := score(loc, v, Options{})
	if a, _ := scores(t, s); a != 70 || s.Length != 4 {
		t.Fatalf("before: album %d length %d, want 70 4", a, s.Length)
	}
	s.Explain()
	if a, f := scores(t, s); a != 90 || f != 90 || s.Length != 0 {
		t.Errorf("after: album %d files %d length %d, want 90 90 0", a, f, s.Length)
	}
}

// With no expected tracks (a folder checked on its own) the album score is
// the files score; with no checkable file there is no files score.
func TestScoreWithoutTracks(t *testing.T) {
	v := &Verdict{Files: []FileResult{{Path: "a", Integrity: Pass}, {Path: "b", Integrity: Fail}}}
	s := score(LocateResult{}, v, Options{})
	if a, f := scores(t, s); a != 50 || f != 50 {
		t.Errorf("album %d files %d, want 50 50", a, f)
	}
	v = &Verdict{Files: []FileResult{{Path: "a", Integrity: Unknown}}}
	s = score(LocateResult{}, v, Options{})
	if _, ok := s.FilesScore(); ok {
		t.Error("files score with nothing checkable")
	}
	if _, ok := s.AlbumScore(); ok {
		t.Error("album score with nothing checkable")
	}
}

// CheckAlbum fills the score on a real verdict and leaves it off when no
// file was found.
func TestCheckAlbumScores(t *testing.T) {
	v := CheckAlbum(t.Context(), fstest.MapFS{}, LocateResult{}, nil, Options{})
	if v.Score != nil {
		t.Errorf("score with no files: %+v", *v.Score)
	}
	fsys := goldenFS(t, map[string]string{
		"A/B/01.flac": "clean.flac", "A/B/02.mp3": "clean.mp3", "A/B/03.ogg": "clean.ogg",
		"A/B/bad.flac": "trunc50.flac", "A/B/prev.mp3": "preview30.mp3",
	})
	shape := Options{Level: LevelShape}
	for _, c := range []struct {
		name         string
		paths        []string
		long         int // track (1-based) whose expected length is 245 s
		album, files int
	}{
		{"clean", []string{"A/B/01.flac", "A/B/02.mp3", "A/B/03.ogg"}, 0, 100, 100},
		// cut in half: damaged and short, one whole track of four
		{"damaged", []string{"A/B/01.flac", "A/B/02.mp3", "A/B/03.ogg", "A/B/bad.flac"}, 0, 75, 75},
		// a preview where 245 s is expected: a whole track, files intact
		{"preview", []string{"A/B/01.flac", "A/B/prev.mp3"}, 2, 50, 100},
		// not found in the library: half a track
		{"not found", []string{"A/B/01.flac", "A/B/02.mp3", "A/B/03.ogg", ""}, 0, 87, 100},
	} {
		l := located(c.paths...)
		if c.long > 0 {
			l.Tracks[c.long-1].Track.LengthMS = 245000
		}
		v := CheckAlbum(t.Context(), fsys, l, albumOf(l), shape)
		a, f := scores(t, v.Score)
		if a != c.album || f != c.files {
			t.Errorf("%s: album %d files %d, want %d %d (%s %v %+v)", c.name, a, f, c.album, c.files, v.Result, v.Reasons, *v.Score)
		}
	}
}
