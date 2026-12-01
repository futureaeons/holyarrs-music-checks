package report

import (
	"strings"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

// Kinds of action a finding's buttons take (PLAN §7.2 package 10). The
// page's script maps each to one HolyArrs call through the page bridge,
// which holds every call to the plugin's permissions AND the signed-in
// person's own; nothing happens until a button is pressed.
const (
	ActPressing = "pressing" // PUT /albums/{id} {"pressing_id"} (library.music.change)
	ActTurnDown = "turndown" // GET /titles/{id}/releases?album_id, then POST /releases/{id}/turn-down (downloads.releases.change)
	ActSearch   = "search"   // POST /titles/{id}/search {"choose": false, "album_id"} (library.change): finds, never grabs
	ActRescan   = "rescan"   // POST /titles/{id}/rescan (library.change)
	ActRecheck  = "recheck"  // the plugin's own page file recheck/<album>.svg (no permission)
)

// Action is one recommended step for a finding, in the order to take them.
type Action struct {
	Kind  string
	Label string
	// Confirm: the button asks for a second press (it changes what
	// HolyArrs wants or will pick).
	Confirm bool
}

// pressingLabelMax keeps a long pressing label from swamping the button.
const pressingLabelMax = 120

// Recommend is the ordered list of actions for a fail or unsure finding;
// nil for anything else.
//
//   - Files that fit (or are tagged as) another pressing: choose it, then
//     Rescan so HolyArrs links the files to it. Turning the release down or
//     searching would replace files that are fine.
//   - Any other fail, when HolyArrs may replace the files (the folder isn't
//     look-only): turn the grabbed release down, then search for another
//     (no grab: the owner picks).
//   - Always: Rescan the artist (HolyArrs looks at the folder again, e.g.
//     after the files were replaced elsewhere), then Re-check.
func Recommend(a state.Album) []Action {
	if a.Result != "fail" && a.Result != "unsure" {
		return nil
	}
	var out []Action
	switch {
	case a.PressingID > 0:
		out = append(out, Action{Kind: ActPressing, Label: "Use pressing: " + clip(a.PressingLabel, pressingLabelMax), Confirm: true})
	case a.Result == "fail" && a.Writable:
		out = append(out,
			Action{Kind: ActTurnDown, Label: "Turn down the release", Confirm: true},
			Action{Kind: ActSearch, Label: "Search for another release (no grab)"})
	}
	return append(out,
		Action{Kind: ActRescan, Label: "Rescan the artist"},
		Action{Kind: ActRecheck, Label: "Re-check"})
}

// Advice is a note shown under the buttons, "" for none: a fail HolyArrs
// can't fix itself because it may not replace the files.
func Advice(a state.Album) string {
	if a.Result != "fail" || a.PressingID > 0 || a.Writable {
		return ""
	}
	return "HolyArrs can't replace these files (look-only folder, or not known yet): fix them where they come from, then Rescan and Re-check."
}

// The page file that asks for a Re-check: recheck/<album id>.svg.
const recheckPrefix, recheckSuffix = "recheck/", ".svg"

// recheckID reads the album id from a Re-check file path (0 if it isn't one).
func recheckID(p string) int64 {
	s, ok := strings.CutPrefix(p, recheckPrefix)
	if !ok {
		return 0
	}
	s, ok = strings.CutSuffix(s, recheckSuffix)
	if !ok || s == "" || len(s) > 18 || s[0] == '0' {
		return 0
	}
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// recheckImage is what a queued Re-check answers: a valid 1×1 image, so the
// page's Image fires onload (any error answer fires onerror).
var recheckImage = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
