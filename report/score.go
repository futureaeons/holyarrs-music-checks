package report

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// ScoreOf is a finding's score: the one its check recorded (0.16.0+), or
// for an older verdict an estimate read from its Why (exact false). ok is
// false when there is nothing to score (the files weren't found).
func ScoreOf(a state.Album) (s musiccheck.Score, exact, ok bool) {
	if a.Score != nil {
		_, ok = a.Score.AlbumScore()
		return *a.Score, true, ok
	}
	s, ok = estimate(a.Why)
	if ok && a.PressingID > 0 {
		s.Explain()
	}
	return s, false, ok
}

// The counts audit.Why carries (musiccheck's reason texts).
var (
	reDamaged   = regexp.MustCompile(`(\d+) of (\d+) files damaged`)
	reLength    = regexp.MustCompile(`(\d+) of (\d+) tracks (?:has|have) the wrong length`)
	reMissing   = regexp.MustCompile(`(\d+) of (\d+) tracks missing`)
	reNotFound  = regexp.MustCompile(`(\d+) of (\d+) tracks: file not found`)
	reNotFound2 = regexp.MustCompile(`(\d+) track\(s\): file not found`)
	reForeign   = regexp.MustCompile(`(\d+) of (\d+) checked tracks (?:is another recording|are other recordings)`)
	reSwapped   = regexp.MustCompile(`(\d+) track\(s\) sound like another track`)
	reFewMatch  = regexp.MustCompile(`only (\d+) of (\d+) checked tracks match`)
	reRuns      = regexp.MustCompile(`album runs (\d+)s where (\d+)s is expected`)
	reUnread    = regexp.MustCompile(`(\d+) of (\d+) files couldn't be read`)
)

// estimate reads a score from a Why with musiccheck.Score's weights. Why
// names counts, not tracks, so a damaged file is taken to be one of the
// wrong-length tracks (a file cut short is both), every wrong length is
// half a track, and a check with no damaged count found every file intact.
func estimate(why string) (musiccheck.Score, bool) {
	var s musiccheck.Score
	if why == "" || strings.Contains(why, "couldn't find the files") || strings.Contains(why, "none found in the music folders") {
		return s, false
	}
	pair := func(re *regexp.Regexp) (n, of int) {
		m := re.FindStringSubmatch(why)
		if m == nil {
			return 0, 0
		}
		n, _ = strconv.Atoi(m[1])
		if len(m) > 2 {
			of, _ = strconv.Atoi(m[2])
		}
		return n, of
	}
	tracks := 0
	see := func(of int) { tracks = max(tracks, of) }

	damaged, files := pair(reDamaged)
	unread, files2 := pair(reUnread)
	files = max(files, files2)
	length, of := pair(reLength)
	see(of)
	missing, of := pair(reMissing)
	see(of)
	notFound, of := pair(reNotFound)
	see(of)
	if notFound == 0 {
		notFound, _ = pair(reNotFound2)
	}
	foreign, of := pair(reForeign)
	see(of)
	swapped, _ := pair(reSwapped)
	matched, matchOf := pair(reFewMatch)
	see(matchOf)
	boundaries := strings.Count(why, "boundary between tracks")
	if tracks == 0 {
		tracks = files
	}
	if tracks == 0 {
		return s, false // no total to score against (a moved boundary alone, the album's running time alone)
	}
	if files == 0 {
		files = max(tracks-missing-notFound, 0)
	}
	s.Tracks = max(tracks, damaged, missing+notFound, foreign, 1)
	s.Checked = max(files-unread, damaged)
	s.Damaged = damaged
	s.Missing = missing + notFound
	s.Recording = foreign
	s.Length = max(length-damaged, 0)
	s.LengthLoss = 0.5*float64(s.Length) + 0.25*2*float64(boundaries)
	s.Loss = float64(damaged) + float64(missing) + 0.5*float64(notFound) + float64(foreign) +
		0.5*float64(swapped) + 0.25*float64(max(matchOf-matched, 0)) + s.LengthLoss
	if m := reRuns.FindStringSubmatch(why); m != nil && length == 0 {
		got, _ := strconv.ParseFloat(m[1], 64)
		want, _ := strconv.ParseFloat(m[2], 64)
		if want > 0 {
			run := min(math.Abs(got-want)/want, 0.5) * float64(s.Tracks)
			s.Loss += run
			s.LengthLoss += run
		}
	}
	s.Loss = min(s.Loss, float64(s.Tracks))
	return s, true
}
