package report

// 0.18.0: recording tags (HolyArrs #1076). A pass album whose files carry
// missing, merged or unreadable recording tags keeps its pass but is listed
// on the page under "Recording tags", with a "Retag the files" step; the
// Home card still counts only fails and unsure. The daily summary counts
// the library's albums with tag issues.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

func tagged(id int64, result, why string, tags *musiccheck.TagSummary) state.Album {
	return state.Album{ID: id, AlbumRecord: state.AlbumRecord{ArtistID: 1, Artist: "Lab Lanterns", Name: "Small Hours",
		Result: result, Why: why, Tags: tags, FilesKey: "k", Checks: 1, CheckedAt: time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)}}
}

var (
	tagsMissing = &musiccheck.TagSummary{Checked: 10, Match: 7, Missing: 3}
	tagsDiff    = &musiccheck.TagSummary{Checked: 10, Match: 9, Different: 1, First: "1-02 is tagged as track 1-03"}
	tagsOldOnly = &musiccheck.TagSummary{Checked: 10, Match: 9, Old: 1}
	tagsClean   = &musiccheck.TagSummary{Checked: 10, Match: 10}
	tagsDiffWhy = "tags: 1 of 10 tracks is tagged as another recording (1-02 is tagged as track 1-03)"
)

func TestTagProblems(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    state.Album
		prob []string
		step string
	}{
		{"pass, tags missing", tagged(1, "pass", "", tagsMissing), []string{"tags"}, StepRetag},
		{"pass, clean tags", tagged(2, "pass", "", tagsClean), nil, StepRescan},
		{"pass, never read", tagged(3, "pass", "", nil), nil, StepRescan},
		{"pass, HolyArrs holds the merged id", tagged(4, "pass", "", tagsOldOnly), []string{"tags"}, StepRescan},
		{"unsure by tags", tagged(5, "unsure", tagsDiffWhy, tagsDiff), []string{"tags"}, StepRetag},
		{"unsure by length, tags missing too", tagged(6, "unsure", "shape: 1 track(s) the wrong length", tagsMissing), []string{"length", "tags"}, StepRescan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.a
			if tc.name == "unsure by tags" {
				a.TagsMade = true
			}
			if got := ProblemsOf(a); !slices.Equal(got, tc.prob) {
				t.Errorf("problems %v, want %v", got, tc.prob)
			}
			if got := StepOf(a); got != tc.step {
				t.Errorf("step %q, want %q", got, tc.step)
			}
		})
	}
	// recordings from another album: retagging won't help, the files want
	// replacing (or fixing where they come from)
	other := &musiccheck.TagSummary{Checked: 2, Different: 2, First: "1-01", From: "Under Wraps (2026, XW)", FromKind: musiccheck.FromAlbum, FromTracks: 2}
	pressing := &musiccheck.TagSummary{Checked: 2, Match: 1, Different: 1, First: "1-01", From: "X (1982, GB)", FromKind: musiccheck.FromPressing, FromTracks: 1}
	for _, tc := range []struct {
		name               string
		tags               *musiccheck.TagSummary
		writable, lookOnly bool
		step               string
	}{
		{"other album, writable", other, true, false, StepReplace},
		{"other album, look-only", other, false, true, StepSource},
		{"other album, neither", other, false, false, StepRescan},
		{"other pressing", pressing, true, false, StepRetag},
	} {
		a := tagged(7, "unsure", "tags: "+tc.tags.Text(), tc.tags)
		a.TagsMade, a.Writable, a.LookOnly = true, tc.writable, tc.lookOnly
		if got := StepOf(a); got != tc.step {
			t.Errorf("%s: step %q, want %q", tc.name, got, tc.step)
		}
	}
	ps := splitWhy("shape: 1 track(s) the wrong length; " + tagsDiffWhy)
	if len(ps) != 2 || ps[1].Label != "Recording tags" || !slices.Contains(ps[1].Tags, "tags") || strings.HasPrefix(ps[1].Text, "tags:") {
		t.Errorf("split %+v", ps)
	}
	if problemLabel("tags") != "Recording tags" {
		t.Errorf("label %q", problemLabel("tags"))
	}
	if stepLabel := Steps[slices.IndexFunc(Steps, func(p Problem) bool { return p.ID == StepRetag })].Label; stepLabel != "Retag the files" {
		t.Errorf("step label %q", stepLabel)
	}
}

func tagData(as ...state.Album) state.Data {
	d := state.Data{Albums: map[int64]state.AlbumRecord{}}
	for _, a := range as {
		d.Albums[a.ID] = a.AlbumRecord
	}
	return d
}

func TestTagPage(t *testing.T) {
	d := tagData(
		tagged(1, "pass", "", tagsMissing),
		tagged(2, "pass", "", tagsClean),
		tagged(3, "unsure", tagsDiffWhy, tagsDiff),
		tagged(4, "fail", "files: 1 of 10 files damaged", nil),
	)
	// The Home card counts fails and unsure only.
	w := Widget(d, true)
	if got := w.Rows[0].Text; got != "2 to look at: 1 unsure, 1 failed" {
		t.Errorf("widget %q", got)
	}
	p := readPage(t, Page(d, time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)))
	byID := map[int64]cardView{}
	for _, c := range p.Cards {
		byID[c.ID] = c
	}
	if len(p.Cards) != 3 {
		t.Fatalf("%d cards, want 3 (the clean pass left out)", len(p.Cards))
	}
	c, ok := byID[1]
	if !ok {
		t.Fatal("the pass album with missing tags is not listed")
	}
	if c.Result != "pass" || !slices.Equal(c.Tags, []string{"tags"}) || c.Step != StepRetag {
		t.Errorf("card 1: %+v", c)
	}
	if len(c.Parts) != 1 || c.Parts[0][0] != "Recording tags" || c.Parts[0][1] != "3 of 10 tracks have no recording ID" {
		t.Errorf("card 1 parts %v", c.Parts)
	}
	if len(c.Acts) == 0 || c.Acts[len(c.Acts)-1].Kind != ActRecheck {
		t.Errorf("card 1 should offer Re-check after a retag: %+v", c.Acts)
	}
	if c3 := byID[3]; len(c3.Parts) != 1 || c3.Parts[0][0] != "Recording tags" {
		t.Errorf("card 3 parts %v (the tag part once, not twice)", c3.Parts)
	}
	if p.Words["pass"] != "Pass" {
		t.Errorf("words %v", p.Words)
	}
	if p.Labels["tags"] != "Recording tags" {
		t.Errorf("labels %v", p.Labels)
	}
	// pass cards after every unsure and fail
	if p.Cards[len(p.Cards)-1].ID != 1 {
		t.Errorf("order: %v", []int64{p.Cards[0].ID, p.Cards[1].ID, p.Cards[2].ID})
	}
}

func TestTagSummaryLine(t *testing.T) {
	rows := []state.Album{tagged(1, "pass", "", tagsMissing), tagged(3, "unsure", tagsDiffWhy, tagsDiff)}
	tot := TagTotals(tagData(rows[0], rows[1], tagged(2, "pass", "", tagsClean), tagged(5, "pass", "", nil)))
	if tot.Albums != 2 || tot.Read != 3 || tot.Different != 1 || tot.Missing != 3 {
		t.Fatalf("totals %+v", tot)
	}
	_, text := SummaryMessageTags(rows, state.Sweep{}, time.Time{}, tot)
	const want = "Recording tags: 2 of 3 albums read have tag issues (1 track tagged as another recording, 3 with no recording ID)."
	if !strings.Contains(text, want) {
		t.Errorf("text %q lacks %q", text, want)
	}
	_, plain := SummaryMessage(rows, state.Sweep{}, time.Time{})
	if strings.Contains(plain, "Recording tags") {
		t.Errorf("no totals, no line: %q", plain)
	}
	_, none := SummaryMessageTags(rows, state.Sweep{}, time.Time{}, TagCounts{Read: 3})
	if strings.Contains(none, "Recording tags") {
		t.Errorf("no issues, no line: %q", none)
	}
}
