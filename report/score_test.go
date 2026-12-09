package report

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// Older verdicts have no score: it is estimated from Why, in every
// phrasing audit.Why and musiccheck write.
func TestScoreEstimate(t *testing.T) {
	for _, c := range []struct {
		name         string
		why          string
		pressing     int64
		ok           bool
		album, files int
	}{
		{"one wrong length", "shape: 1 of 12 tracks has the wrong length, track 1-03 4:10, expected 3:55", 0, true, 95, 100},
		{"damaged file cut short counts once",
			"files: 1 of 10 files damaged, 03 - X.flac: damaged frame after 12.3s; shape: 1 of 10 tracks has the wrong length, track 1-03 1:00, expected 4:00", 0, true, 90, 90},
		{"damaged alone", "files: 1 of 12 files damaged, 07 - Y.mp3: 512 bytes of non-audio data", 0, true, 91, 91},
		{"another pressing explains the lengths",
			"files fit another pressing: X (2020, GB, CD, 12 tracks); choose it on the album page if that is the one you have; shape: 4 of 12 tracks have the wrong length, track 1-02 3:00, expected 3:20", 77, true, 100, 100},
		{"not found in the library", "shape: 2 of 9 tracks: file not found, track 1-08 file not found", 0, true, 88, 100},
		{"missing from the folder", "shape: 2 of 10 tracks missing, track 1-09 missing", 0, true, 80, 100},
		{"other recordings", "identity: 6 of 10 checked tracks are other recordings, not on this release", 0, true, 40, 100},
		{"one other recording", "identity: 1 of 2 checked tracks is another recording, not on this release", 0, true, 50, 100},
		{"wrong length and a moved boundary",
			"shape: 2 of 10 tracks have the wrong length, boundary between tracks 1-04 and 1-05 moved 3.2s; together they match (+0.4s), track 1-01 2:00, expected 2:30", 0, true, 85, 100},
		{"wrong length and few matches",
			"shape: 1 of 8 tracks has the wrong length, track 1-02 2:00, expected 2:30; identity: only 3 of 8 checked tracks match the expected recording", 0, true, 78, 100},
		{"unreadable files are not checked",
			"files: 2 of 10 files couldn't be read; shape: 1 of 10 tracks has the wrong length, track 1-01 2:00, expected 2:30", 0, true, 95, 100},
		{"files not found", "files: couldn't find the files: artist folder not found", 0, false, 0, 0},
		{"none found", "files: none found in the music folders", 0, false, 0, 0},
		{"a moved boundary alone has no total", "shape: boundary between tracks 1-04 and 1-05 moved 3.2s; together they match (+0.4s)", 0, false, 0, 0},
		{"empty", "", 0, false, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, exact, ok := ScoreOf(state.Album{AlbumRecord: state.AlbumRecord{Result: "fail", Why: c.why, PressingID: c.pressing}})
			if exact || ok != c.ok {
				t.Fatalf("exact %t ok %t, want false %t (%+v)", exact, ok, c.ok, s)
			}
			if !ok {
				return
			}
			a, _ := s.AlbumScore()
			f, _ := s.FilesScore()
			if a != c.album || f != c.files {
				t.Errorf("album %d files %d, want %d %d (%+v)", a, f, c.album, c.files, s)
			}
		})
	}
}

// A recorded score wins over the Why.
func TestScoreRecorded(t *testing.T) {
	rec := &musiccheck.Score{Tracks: 4, Checked: 4, Damaged: 1, Loss: 1}
	s, exact, ok := ScoreOf(state.Album{AlbumRecord: state.AlbumRecord{Result: "fail", Why: "files: couldn't find the files", Score: rec, PressingID: 9}})
	if a, _ := s.AlbumScore(); !exact || !ok || a != 75 {
		t.Fatalf("exact %t ok %t album %d", exact, ok, a)
	}
}

// Each card carries its two figures (exact or an estimate, ≈ on the page)
// for the page's orders; a card with no score says why and sorts last. The
// node scenarios check how the script draws them.
func TestPageScores(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	page := Page(pageData(now), now)
	v := readPage(t, page)
	for id, want := range map[int64][]int{1: {16, 66, 1, 3, 1}, 2: {55, 55, 4, 9, 1}, 3: {100, 100, 0, 3, 1}} {
		if got := v.card(t, id).Score; !slices.Equal(got, want) {
			t.Errorf("%d: score %v want %v", id, got, want)
		}
	}
	if c := v.card(t, 4); c.Score != nil || c.NoScore != "none: the files weren't found" {
		t.Errorf("4: %v %q", c.Score, c.NoScore)
	}
	for _, want := range []string{`<option value="worst">Worst first</option>`, `<option value="damaged">Most damaged files first</option>`, "a Re-check gives the exact figure"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// an estimate is marked
	d := state.Data{Albums: map[int64]state.AlbumRecord{1: {Artist: "A", Name: "B", Result: "fail", CheckedAt: now,
		Why: "shape: 1 of 12 tracks has the wrong length, track 1-03 4:10, expected 3:55"}}}
	if got := readPage(t, Page(d, now)).card(t, 1).Score; !slices.Equal(got, []int{95, 100, 0, 12, 0}) {
		t.Errorf("estimate %v", got)
	}
	// an older verdict with no total to estimate from
	d.Albums[1] = state.AlbumRecord{Artist: "A", Name: "B", Result: "unsure", CheckedAt: now, Why: "shape: boundary between tracks 1-04 and 1-05 moved 3.2s; together they match (+0.4s)"}
	if c := readPage(t, Page(d, now)).card(t, 1); c.Score != nil || c.NoScore != "none yet: Re-check for one" {
		t.Errorf("no-score text for an old verdict: %q", c.NoScore)
	}
	// a recorded score with nothing checkable
	d.Albums[1] = state.AlbumRecord{Artist: "A", Name: "B", Result: "unsure", CheckedAt: now, Why: "files: nothing could be verified", Score: &musiccheck.Score{}}
	if c := readPage(t, Page(d, now)).card(t, 1); c.Score != nil || c.NoScore != "none: nothing could be checked" {
		t.Errorf("no-score text for a recorded empty score: %q", c.NoScore)
	}
}
