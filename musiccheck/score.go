package musiccheck

import "math"

// Score is how intact an album's files are, as two figures out of 100 for
// ordering findings by how bad they are (the findings page's "Worst first"
// and "Most damaged files first").
//
// The album figure weighs every scored track by its worst problem and
// takes the share left whole:
//
//   - 1: a damaged file; a track missing from a folder that should hold
//     the whole album; another recording where identity fails; a file cut
//     to under half its length (or a preview clip)
//   - 0.5: the wrong length; sounds like another track of this release; a
//     file HolyArrs has that wasn't found in the library
//   - 0.25: one side of a moved boundary; a lone other recording on an
//     album whose identity passes (often a MusicBrainz duplicate)
//
// plus, when no track fails on its own but the album's total runs off,
// that share of the album (at most half). Tracks HolyArrs has no file
// for are not scored: it knows they are missing.
//
// The files figure is the share of the files that could be checked that
// decode cleanly. Unreadable files and formats with no check count in
// neither figure: nothing is known about them.
type Score struct {
	Tracks    int `json:"tracks"`    // tracks scored
	Checked   int `json:"checked"`   // files whose integrity was checked
	Damaged   int `json:"damaged"`   // of Checked, files that fail it
	Missing   int `json:"missing"`   // scored tracks with no file found
	Length    int `json:"length"`    // tracks of the wrong length, file not damaged
	Recording int `json:"recording"` // tracks heard as another recording
	// Loss is the tracks' summed weights; LengthLoss the part of it the
	// lengths alone cost, which Explain takes back.
	Loss       float64 `json:"loss"`
	LengthLoss float64 `json:"length_loss"`
}

// Track weights.
const (
	lossWhole   = 1.0
	lossHalf    = 0.5
	lossQuarter = 0.25
	runCap      = 0.5 // the most an album's total running off can cost, as a share
)

// AlbumScore is the album figure (0-100); ok is false when nothing was
// scored. With no expected tracks it is the files figure.
func (s Score) AlbumScore() (int, bool) {
	if s.Tracks > 0 {
		return pct(1 - s.Loss/float64(s.Tracks)), true
	}
	return s.FilesScore()
}

// FilesScore is the share of checked files that are intact (0-100); ok is
// false when no file could be checked.
func (s Score) FilesScore() (int, bool) {
	if s.Checked == 0 {
		return 0, false
	}
	return pct(float64(s.Checked-s.Damaged) / float64(s.Checked)), true
}

// Explain takes back what the lengths cost: another pressing of the album
// fits the files, so their lengths are right, just not for the pressing
// HolyArrs chose.
func (s *Score) Explain() {
	s.Loss = max(0, s.Loss-s.LengthLoss)
	s.LengthLoss, s.Length = 0, 0
}

// pct is x as a whole percentage, rounded down so any loss shows (99.9
// is 99, not 100), within 0-100.
func pct(x float64) int {
	return int(math.Floor(min(max(x, 0), 1)*100 + 1e-9))
}

// score scores a verdict on the files loc located. It mirrors shape's
// choice of tracks (opt.ExpectAll, opt.Download) and reads the shape and
// identity results by position: shape has one track per scored track,
// identity one per located file, both in loc's order.
func score(loc LocateResult, v *Verdict, opt Options) *Score {
	s := &Score{}
	damaged := map[string]bool{}
	for _, f := range v.Files {
		if f.Unreadable || (f.Integrity != Pass && f.Integrity != Fail) {
			continue
		}
		s.Checked++
		if f.Integrity == Fail {
			s.Damaged++
			damaged[f.Path] = true
		}
	}
	var idFail bool
	if v.Identity != nil {
		idFail = v.Identity.Status == Fail
	}
	var sumA, sumE float64
	trackFail := false
	si, ii := 0, 0 // next shape and identity track
	for _, l := range loc.Tracks {
		t := l.Track
		var id *IdentityTrack
		if l.Path != "" && v.Identity != nil && ii < len(v.Identity.Tracks) {
			id = &v.Identity.Tracks[ii]
		}
		if l.Path != "" {
			ii++
		}
		if l.By == NoFile || (!opt.ExpectAll && !t.HasFile && t.Size == 0) || (l.Path == "" && opt.Download) {
			continue
		}
		var sh *ShapeTrack
		if v.Shape != nil && si < len(v.Shape.Tracks) {
			sh = &v.Shape.Tracks[si]
			si++
		}
		s.Tracks++
		var other, length float64 // the track's worst weight apart from its length, and its length's
		switch {
		case l.Path == "":
			s.Missing++
			other = lossHalf
			if opt.ExpectAll || (sh != nil && sh.Status == Fail) {
				other = lossWhole
			}
		case damaged[l.Path]:
			other = lossWhole
		}
		if id != nil && id.Status == Unsure {
			w := lossHalf // sounds like another track of this release
			if id.Reason == reasonForeign {
				w = lossQuarter
				if idFail {
					w = lossWhole
					s.Recording++
				}
			}
			other = max(other, w)
		}
		if sh != nil && l.Path != "" {
			switch sh.Status {
			case Fail:
				trackFail = true
				length = lossHalf
				if sh.Expected > 0 && sh.Actual < sh.Expected/2 {
					length = lossWhole // cut short, or a preview clip
				}
				if !damaged[l.Path] {
					s.Length++
				}
			case Unsure: // one side of a moved boundary
				length = lossQuarter
			case Pass:
				sumA += sh.Actual
				sumE += sh.Expected
			}
		}
		w := max(other, length)
		s.Loss += w
		if length > other {
			s.LengthLoss += length - other
		}
	}
	if v.Shape != nil && v.Shape.Status == Fail && !trackFail && sumE > 0 {
		run := min(math.Abs(sumA-sumE)/sumE, runCap) * float64(s.Tracks)
		s.Loss += run
		s.LengthLoss += run
	}
	return s
}
