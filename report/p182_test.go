package report

// 0.18.2 (catalogue review of 0.18.1): an album whose tracks are tagged as
// recordings from another album is unsure (the tags alone took its pass),
// and its next step is Turn down and search. The card must carry that
// button and the note under it, not only the step filter.

import (
	"slices"
	"strings"
	"testing"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

func TestOtherAlbumCardMatchesStep(t *testing.T) {
	other := &musiccheck.TagSummary{Checked: 2, Different: 2, First: "1-01", From: "Under Wraps (2026, XW)", FromKind: musiccheck.FromAlbum, FromTracks: 2}
	pressing := &musiccheck.TagSummary{Checked: 2, Match: 1, Different: 1, First: "1-01", From: "X (1982, GB)", FromKind: musiccheck.FromPressing, FromTracks: 1}
	for _, tc := range []struct {
		name               string
		tags               *musiccheck.TagSummary
		writable, lookOnly bool
		want               []string
		advice             string // substring; "" = no note
	}{
		{"other album, writable", other, true, false, []string{ActTurnDown, ActRescan, ActRecheck}, "keeps your files"},
		{"other album, look-only", other, false, true, []string{ActRescan, ActRecheck}, "look-only folder"},
		{"other album, folder not checked", other, false, false, []string{ActRescan, ActRecheck}, "Re-check to find out"},
		{"other pressing, writable", pressing, true, false, []string{ActRescan, ActRecheck}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tagged(7, "unsure", "tags: "+tc.tags.Text(), tc.tags)
			a.TagsMade, a.Writable, a.LookOnly = true, tc.writable, tc.lookOnly
			if got := kinds(Recommend(a)); !slices.Equal(got, tc.want) {
				t.Errorf("actions %v, want %v (step %q)", got, tc.want, StepOf(a))
			}
			adv := Advice(a)
			if (tc.advice == "") != (adv == "") || !strings.Contains(adv, tc.advice) {
				t.Errorf("advice %q, want it to hold %q", adv, tc.advice)
			}
		})
	}
}

// Every finding whose next step is Turn down and search has the button,
// and no other finding does.
func TestTurnDownButtonFollowsStep(t *testing.T) {
	now := tagged(0, "", "", nil).CheckedAt
	d := pageData(now)
	other := &musiccheck.TagSummary{Checked: 2, Different: 2, First: "1-01", From: "Under Wraps (2026, XW)", FromKind: musiccheck.FromAlbum, FromTracks: 2}
	a := tagged(9100, "unsure", "tags: "+other.Text(), other)
	a.TagsMade, a.Writable = true, true
	d.Albums[a.ID] = a.AlbumRecord
	for id, rec := range d.Albums {
		al := state.Album{ID: id, AlbumRecord: rec}
		hasButton := slices.Contains(kinds(Recommend(al)), ActTurnDown)
		if hasButton != (StepOf(al) == StepReplace && al.PressingID == 0) {
			t.Errorf("album %d (%s, step %q): turn-down button %v", al.ID, al.Result, StepOf(al), hasButton)
		}
	}
}
