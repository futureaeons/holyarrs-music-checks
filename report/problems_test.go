package report

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

// Why lines in the shapes audit.Why writes (synthetic names), and the
// problems and next step each must get.
func TestProblemsOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  state.AlbumRecord
		want []string
		step string
		// parts: the labels the page shows, in order
		parts []string
	}{
		{"wrong length", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "shape: 1 of 9 tracks has the wrong length, track 1-04 3:21, expected 4:10"},
			[]string{"length"}, StepSource, []string{"Tracks"}},
		{"wrong length, folder not known", state.AlbumRecord{Result: "fail", Why: "shape: 1 of 9 tracks has the wrong length, track 1-04 3:21, expected 4:10"},
			[]string{"length"}, StepRescan, []string{"Tracks"}},
		{"wrong length, writable", state.AlbumRecord{Result: "fail", Writable: true, Why: "shape: album runs 2400s where 2700s is expected (-11.1%)"},
			[]string{"length"}, StepReplace, []string{"Tracks"}},
		{"damaged + length", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "files: 1 of 9 files damaged, 03 - Rune.flac: damaged frame after 12.0s: frame.Frame.parseHeader: invalid sync-code; shape: 1 of 9 tracks has the wrong length, track 1-03 1:02, expected 4:11"},
			[]string{"damaged", "length"}, StepSource, []string{"Files", "Tracks"}},
		{"moved split", state.AlbumRecord{Result: "unsure", Why: "shape: boundary between tracks 1-02 and 1-03 moved 12.2s; together they match (+0.1s), track 1-02 3:00, expected 3:12"},
			[]string{"boundary"}, StepRescan, []string{"Tracks"}},
		{"file not found (shape)", state.AlbumRecord{Result: "unsure", Why: "shape: 1 of 9 tracks: file not found, track 1-09 file not found"},
			[]string{"missing"}, StepRescan, []string{"Tracks"}},
		{"tracks missing", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "shape: 2 of 9 tracks missing"},
			[]string{"missing"}, StepSource, []string{"Tracks"}},
		{"files not found", state.AlbumRecord{Result: "unsure", Why: "files: couldn't find the files: artist folder not found"},
			[]string{"notfound"}, StepRescan, []string{"Files"}},
		{"none in folders", state.AlbumRecord{Result: "unsure", Why: "files: none found in the music folders"},
			[]string{"notfound"}, StepRescan, []string{"Files"}},
		{"nothing verified + identity note", state.AlbumRecord{Result: "unsure", Why: "files: nothing could be verified; identity not checked: no track could be looked up"},
			[]string{"unverified"}, StepRescan, []string{"Files", "Note"}},
		{"other recordings", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "identity: 3 of 9 checked tracks are other recordings, not on this release"},
			[]string{"recording"}, StepSource, []string{"Identity"}},
		{"swapped", state.AlbumRecord{Result: "unsure", Why: "identity: 2 track(s) sound like another track of this release"},
			[]string{"recording"}, StepRescan, []string{"Identity"}},
		{"fits another pressing", state.AlbumRecord{Result: "unsure", PressingID: 7, Why: "files fit another pressing: Debut (1993, GB, CD, limited edition, 12 tracks); choose it on the album page if that is the one you have; shape: 2 of 11 tracks have the wrong length, track 1-04 3:21, expected 4:10"},
			[]string{"pressing", "length"}, StepPressing, []string{"Fits another pressing", "Tracks"}},
		{"tagged as another pressing", state.AlbumRecord{Result: "unsure", PressingID: 7, Why: "files are tagged as another pressing: Nature Unveiled (1992, GB, CD, 1999 CD reissue, 9 tracks), 9 of 9 files; choose it on the album page if that is the one you have"},
			[]string{"pressing"}, StepPressing, []string{"Tagged as another pressing"}},
		{"edition", state.AlbumRecord{Result: "unsure", Why: "edition: possible wrong edition: the files fit 2 other release(s) (Label CAT-1 GB 2001)"},
			[]string{"edition"}, StepRescan, []string{"Edition"}},
		{"unknown words", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "stopped: context canceled"},
			[]string{"other"}, StepSource, []string{"Note"}},
		{"empty", state.AlbumRecord{Result: "unsure"}, []string{"other"}, StepRescan, nil},
		{"pass", state.AlbumRecord{Result: "pass", Why: "shape: 1 of 9 tracks has the wrong length"}, nil, StepRescan, []string{"Tracks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := state.Album{ID: 1, AlbumRecord: tc.rec}
			if got := ProblemsOf(a); !slices.Equal(got, tc.want) {
				t.Fatalf("problems %v, want %v", got, tc.want)
			}
			if got := StepOf(a); got != tc.step {
				t.Fatalf("step %q, want %q", got, tc.step)
			}
			var labels []string
			for _, p := range splitWhy(tc.rec.Why) {
				labels = append(labels, p.Label)
				if strings.Contains(p.Text, choosePressing) {
					t.Fatalf("the button says it: %q", p.Text)
				}
			}
			if !slices.Equal(labels, tc.parts) {
				t.Fatalf("parts %v, want %v", labels, tc.parts)
			}
		})
	}
}

// Every problem and step has an id the page's data-tags can carry, a
// label and a hint; ids are unique.
func TestProblemList(t *testing.T) {
	for _, list := range [][]Problem{Problems, Steps} {
		seen := map[string]bool{}
		for _, p := range list {
			if p.ID == "" || strings.ContainsAny(p.ID, " \"<>&") || p.Label == "" || p.Hint == "" || seen[p.ID] {
				t.Fatalf("%+v", p)
			}
			seen[p.ID] = true
		}
	}
}

// The page carries each finding's problems and step for the filters, one
// chip per problem found (with its count) and none for problems no album
// has.
func TestPageFilters(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	page := Page(pageData(now), now)
	v := readPage(t, page)
	for id, want := range map[int64][3]string{1: {"fail", "damaged", "replace"}, 2: {"fail", "length", "source"}, 3: {"unsure", "pressing", "pressing"}, 4: {"unsure", "notfound", "rescan"}} {
		c := v.card(t, id)
		if got := [3]string{c.Result, strings.Join(c.Tags, " "), c.Step}; got != want {
			t.Fatalf("%d: %v want %v", id, got, want)
		}
	}
	body := string(page)
	for _, s := range []string{
		`data-filter="tag" data-value="damaged" aria-pressed="false" title="A file fails its own integrity check: cut short, broken frames or junk data.">Damaged files <span class="n">1</span>`,
		`data-filter="step" data-value="pressing"`,
		`<span class="shown">4</span> of 4 shown`,
	} {
		if !strings.Contains(body, s) {
			t.Fatalf("page lacks %s", s)
		}
	}
	for _, s := range []string{`data-value="recording"`, `data-value="other"`, `data-value="boundary"`} {
		if strings.Contains(body, s) {
			t.Fatalf("chip for a problem no album has: %s", s)
		}
	}
	// Search works on the names as they are (the script lower-cases them).
	if c := v.card(t, 2); c.Artist != `Lab "Lanterns" <i>` || c.Name != "Look Only" {
		t.Fatalf("names %q %q", c.Artist, c.Name)
	}
}

// With nothing to look at the page says so and has no filters.
func TestPageNothingToDo(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	body := string(Page(state.Data{Albums: map[int64]state.AlbumRecord{1: {Result: "pass", CheckedAt: now}}}, now))
	if !strings.Contains(body, "Nothing to look at") || strings.Contains(body, `class="bar"`) || strings.Count(body, "<script>") != 1 {
		t.Fatalf("%s", body)
	}
}

func TestNum(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1510: "1,510", 1234567: "1,234,567", -5: "-5"} {
		if got := num(n); got != want {
			t.Fatalf("%d: %q", n, got)
		}
	}
}

// The widget is headline numbers only: the quick-fix row comes when a
// finding fits another pressing; all clear is one row. Nothing names an
// album or opens one (the page does that).
func TestWidgetHeadlines(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d := state.Data{Albums: map[int64]state.AlbumRecord{}}
	for i := int64(1); i <= 1200; i++ {
		d.Albums[i] = state.AlbumRecord{Result: "pass", CheckedAt: now}
	}
	d.Albums[2001] = state.AlbumRecord{ArtistID: 5, Result: "unsure", PressingID: 9, Why: "files fit another pressing: P", CheckedAt: now}
	d.Albums[2002] = state.AlbumRecord{ArtistID: 5, Result: "fail", Why: "shape: 1 of 9 tracks has the wrong length", CheckedAt: now}
	c := Widget(d, true)
	want := []holyarrs.CardRow{
		{Text: "2 to look at: 1 unsure, 1 failed", Sub: "1,202 albums checked, 1,200 pass", Link: pageLink},
		{Text: "1 quick fix", Sub: "The files fit another pressing: one press each", Link: pageLink},
	}
	if !slices.Equal(c.Rows, want) {
		t.Fatalf("%+v", c.Rows)
	}
	delete(d.Albums, 2001)
	delete(d.Albums, 2002)
	if c := Widget(d, false); len(c.Rows) != 1 || c.Rows[0].Text != "All 1,200 albums checked look right" {
		t.Fatalf("%+v", c.Rows)
	}
}
