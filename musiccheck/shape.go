package musiccheck

import (
	"fmt"
	"math"
)

// ShapeTrack is one expected track's length check.
type ShapeTrack struct {
	Disc     int     `json:"disc"`
	Number   int     `json:"number"`
	Status   Status  `json:"status"`
	Expected float64 `json:"expected_s,omitempty"`
	Actual   float64 `json:"actual_s,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	// Tagged: the file's title tag, when it names another recording.
	Tagged string `json:"tagged,omitempty"`
}

// ShapeResult says whether the files have the album's shape: the tracks
// are there and each is about as long as the pressing says.
type ShapeResult struct {
	Status Status       `json:"status"`
	Tracks []ShapeTrack `json:"tracks,omitempty"`
	findings
}

// Length tolerance: |actual - expected| <= max(3 s, 2 %). A preview rip is
// 25-35 s where more than 60 s is expected.
const (
	lengthSlackSeconds = 3.0
	lengthSlackRatio   = 0.02
	albumSlackRatio    = 0.02
)

func lengthOK(actual, expected float64) bool {
	return math.Abs(actual-expected) <= math.Max(lengthSlackSeconds, lengthSlackRatio*expected)
}

func isPreview(actual, expected float64) bool {
	return actual >= 25 && actual <= 35 && expected > 60
}

// boundarySlack is how far the two lengths of a moved boundary may sum
// from the expected pair.
const boundarySlack = 2.0

// movedBoundaries finds adjacent tracks (same disc, consecutive numbers)
// that both fail on length in opposite directions while the pair's total
// is within boundarySlack of the expected: the split point between them
// moved (another rip's index, a differently indexed disc), and no audio is
// missing. Each pair becomes unsure, not fail; the reasons come back for
// the caller to add.
func movedBoundaries(ts []ShapeTrack) []string {
	var out []string
	for i := 0; i+1 < len(ts); i++ {
		a, b := &ts[i], &ts[i+1]
		if a.Status != Fail || b.Status != Fail || a.Disc != b.Disc || b.Number != a.Number+1 ||
			isPreview(a.Actual, a.Expected) || isPreview(b.Actual, b.Expected) {
			continue
		}
		da, db := a.Actual-a.Expected, b.Actual-b.Expected
		if da*db >= 0 || math.Abs(da+db) > boundarySlack {
			continue
		}
		r := fmt.Sprintf("boundary between tracks %d-%02d and %d-%02d moved %.1fs; together they match (%+.1fs)",
			a.Disc, a.Number, b.Disc, b.Number, math.Abs(da), da+db)
		for _, p := range [][2]*ShapeTrack{{a, b}, {b, a}} {
			t, o := p[0], p[1]
			t.Status, t.Tagged = Unsure, ""
			t.Reason = fmt.Sprintf("%.1fs where %.1fs is expected: the boundary with track %d-%02d moved", t.Actual, t.Expected, o.Disc, o.Number)
		}
		out = append(out, r)
		i++ // a track is in one pair at most
	}
	return out
}

// Shape compares located files with the expected tracks. seconds maps a
// located path to its measured duration (0 = unknown).
//
// expectAll is for a folder that should hold the whole album (a download,
// a folder given on the command line): every track must be there, and a
// folder with fewer audio files than tracks is a fail. Otherwise (the
// library, through HolyArrs) only tracks HolyArrs has a file for count,
// and one Locate couldn't find is unsure, not missing: HolyArrs knows
// about missing tracks already.
func Shape(loc LocateResult, seconds map[string]float64, expectAll bool) ShapeResult {
	return shape(loc, seconds, expectAll, false)
}

// shape is Shape; absentOK (a download HolyArrs is about to import) notes
// tracks with no file in the folder instead of counting them: HolyArrs
// places what it can and searches again for the rest by itself.
func shape(loc LocateResult, seconds map[string]float64, expectAll, absentOK bool) ShapeResult {
	res := ShapeResult{Status: Pass}
	var considered, checked, failed, unlocated, unknown, noFile, absent int
	var sumA, sumE float64
	located := map[string]bool{}
	for _, l := range loc.Tracks {
		t := l.Track
		if !expectAll && !t.HasFile && t.Size == 0 {
			noFile++
			continue
		}
		if l.Path == "" && absentOK {
			absent++
			continue
		}
		considered++
		st := ShapeTrack{Disc: t.Disc, Number: t.Number, Expected: float64(t.LengthMS) / 1000}
		if l.Path == "" {
			st.Status, st.Reason = Unsure, "file not found"
			if expectAll {
				st.Status, st.Reason = Fail, "missing"
			}
			unlocated++
			res.Tracks = append(res.Tracks, st)
			continue
		}
		located[l.Path] = true
		st.Actual = seconds[l.Path]
		switch {
		case st.Expected <= 0:
			st.Status, st.Reason = Unknown, "expected length unknown"
			unknown++
		case st.Actual <= 0:
			st.Status, st.Reason = Unknown, "file length unknown"
			unknown++
		case isPreview(st.Actual, st.Expected):
			st.Status, st.Reason = Fail, fmt.Sprintf("%.0fs where %.0fs is expected: a preview clip", st.Actual, st.Expected)
			failed++
			checked++
		case !lengthOK(st.Actual, st.Expected):
			st.Status, st.Reason = Fail, fmt.Sprintf("%.1fs where %.1fs is expected", st.Actual, st.Expected)
			st.Tagged = l.Tagged
			failed++
			checked++
		default:
			st.Status = Pass
			checked++
		}
		if st.Status == Pass || st.Status == Fail {
			sumA += st.Actual
			sumE += st.Expected
		}
		res.Tracks = append(res.Tracks, st)
	}
	if noFile > 0 {
		res.note("%d %s no file in HolyArrs: not checked", noFile, verb(noFile, "track has", "tracks have"))
	}
	if absent > 0 {
		res.note("%d %s not in the download: not checked", absent, verb(absent, "track is", "tracks are"))
	}
	moved := movedBoundaries(res.Tracks)
	failed -= 2 * len(moved)
	if failed > 0 {
		res.Status = Fail
		res.reason("%d of %d tracks %s the wrong length", failed, considered, verb(failed, "has", "have"))
	}
	for _, m := range moved {
		res.Status = worst(res.Status, Unsure)
		res.reason("%s", m)
	}
	if unlocated > 0 {
		if expectAll {
			res.Status = Fail
			res.reason("%d of %d tracks missing", unlocated, considered)
		} else {
			res.Status = worst(res.Status, Unsure)
			res.reason("%d of %d tracks: file not found", unlocated, considered)
		}
	}
	inAlbum := 0
	for p := range located {
		if inDir(p, loc.AlbumDir) {
			inAlbum++
		}
	}
	if extra := loc.AlbumFiles - inAlbum; loc.AlbumDir != "" && extra > 0 {
		res.note("%d extra audio file(s) in the album folder (bonus tracks or another copy)", extra)
	}
	if failed == 0 && checked > 1 && sumE > 0 && math.Abs(sumA-sumE) > albumSlackRatio*sumE {
		res.Status = Fail
		res.reason("album runs %.0fs where %.0fs is expected (%+.1f%%)", sumA, sumE, 100*(sumA-sumE)/sumE)
	}
	if unknown > 0 {
		res.note("%d track(s): length not compared", unknown)
	}
	if checked == 0 && res.Status == Pass {
		res.Status = Unknown
	}
	return res
}
