package report

import (
	"testing"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

// Package 8 item 4: a batch says where its albums came from. Albums found
// by adopting (or the sweep) were never imported.
func TestImportMessageSubjectSaysWhere(t *testing.T) {
	al := func(id int64, reason string) state.Album {
		return state.Album{ID: id, AlbumRecord: state.AlbumRecord{Artist: "A", Name: "B", Result: "fail", Why: "x", Reason: reason}}
	}
	for _, tc := range []struct {
		reasons []string
		want    string
	}{
		{[]string{state.ReasonImport, state.ReasonByHand}, "2 imported albums failed checks"},
		{[]string{state.ReasonAdopted, state.ReasonAdopted, state.ReasonAdopted}, "3 albums found in the Library folder failed checks"},
		{[]string{state.ReasonAdopted, state.ReasonSweep}, "2 albums found in the Library folder failed checks"},
		{[]string{state.ReasonAdopted, state.ReasonPartly}, "2 albums failed checks (imported or found in the Library folder)"},
	} {
		var ob []state.Album
		for i, r := range tc.reasons {
			ob = append(ob, al(int64(i+1), r))
		}
		if s, _, _ := ImportMessage(ob); s != tc.want {
			t.Errorf("%v: %q, want %q", tc.reasons, s, tc.want)
		}
	}
}
