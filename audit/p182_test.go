package audit

// 0.18.2 (catalogue review of 0.18.1).

import (
	"testing"

	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// A Why stored by 0.18.0/0.18.1 whose tag part named a release with "; "
// in its title was cut in two there. Reading the tags again replaces the
// whole tag part, the stray tail included, and keeps the parts after it.
func TestTagMergeDropsSplitTagPart(t *testing.T) {
	diff := &musiccheck.TagResult{Status: musiccheck.Unsure, Summary: musiccheck.TagSummary{Checked: 2, Different: 1, Match: 1}}
	ok := &musiccheck.TagResult{Status: musiccheck.Pass, Summary: musiccheck.TagSummary{Checked: 2, Match: 2}}
	split := "tags: 2 of 2 tracks are tagged as another recording (1-01), from Live; Loud (2026, XW): another album"
	for _, tc := range []struct {
		name             string
		result, why      string
		made             bool
		tr               *musiccheck.TagResult
		wantRes, wantWhy string
	}{
		{"made by tags, cleared", "unsure", split, true, ok, "pass", ""},
		{"made by tags, still differ", "unsure", split, true, diff,
			"unsure", "tags: 1 of 2 tracks is tagged as another recording"},
		{"parts before and after kept", "unsure", "identity not checked: no AcoustID key; " + split + "; edition: matches another pressing", false, ok,
			"unsure", "identity not checked: no AcoustID key; edition: matches another pressing"},
		{"a pressing's tail before the tags is kept", "unsure",
			"files fit another pressing: X (1982, GB); choose it on the album page if that is the one you have; " + split, false, ok,
			"unsure", "files fit another pressing: X (1982, GB); choose it on the album page if that is the one you have"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, why, _ := tagMerge(tc.result, tc.why, tc.made, tc.tr)
			if res != tc.wantRes || why != tc.wantWhy {
				t.Errorf("got %q %q\nwant %q %q", res, why, tc.wantRes, tc.wantWhy)
			}
		})
	}
}
