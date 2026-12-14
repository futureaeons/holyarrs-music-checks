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
	// PUT /albums/{id} {"pressing_id"}, then Rescan and re-check (0.11.2: one press)
	ActPressing = "pressing"
	// GET /titles/{id}/releases?album_id, POST /releases/{id}/turn-down
	// (downloads.releases.change), then POST /titles/{id}/search
	// {"choose": false, "album_id"} (library.change): finds, never grabs
	ActTurnDown = "turndown"
	// POST /titles/{id}/rescan (library.change), then the plugin's page file
	// rescanned/<album>.svg: a Re-check that waits for the files' links
	ActRescan = "rescan"
	// the plugin's own page file recheck/<album>.svg (no permission)
	ActRecheck = "recheck"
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
//   - Files that fit (or are tagged as) another pressing: one press chooses
//     it, rescans so HolyArrs links the files to it, and re-checks once they
//     are linked. Turning the release down or searching would replace files
//     that are fine.
//   - Any other finding whose next step is Turn down and search (StepOf: a
//     fail, or recordings from another album, when HolyArrs may replace the
//     files): one press turns the grabbed release down and searches for
//     another (no grab: the owner picks). It removes no files and a new
//     release only fills tracks with no file, so the note under the buttons
//     says to delete the bad files, rescan, then pick a release.
//   - Always: Rescan and re-check (HolyArrs looks at the folder again, e.g.
//     after the files were replaced elsewhere, then the plugin checks it
//     once the files are linked), and Re-check alone.
func Recommend(a state.Album) []Action {
	if a.Result != "fail" && a.Result != "unsure" && !tagNoteOnly(a) {
		return nil
	}
	var out []Action
	switch {
	case a.PressingID > 0:
		out = append(out, Action{Kind: ActPressing, Label: "Use pressing: " + clip(a.PressingLabel, pressingLabelMax), Confirm: true})
	case StepOf(a) == StepReplace:
		out = append(out, Action{Kind: ActTurnDown, Label: "Turn down and search", Confirm: true})
	}
	return append(out,
		Action{Kind: ActRescan, Label: "Rescan and re-check"},
		Action{Kind: ActRecheck, Label: "Re-check"})
}

// turnDownNote says what Turn down and search does and doesn't do. HolyArrs
// only fills tracks that have no file, so replacing files starts with
// deleting them.
const turnDownNote = "Turn down and search keeps your files and grabs nothing. To replace them: delete them, Rescan and re-check, then pick a release (HolyArrs only fills tracks with no file)."

// Advice is a note shown under the buttons, "" for none: what the Turn down
// and search button will and won't do, or, for files that want replacing
// (a fail, or recordings from another album), why HolyArrs can't do it.
func Advice(a state.Album) string {
	if a.PressingID > 0 {
		return ""
	}
	switch StepOf(a) {
	case StepReplace:
		return turnDownNote
	case StepSource:
		return "HolyArrs can't replace these files (look-only folder): fix them where they come from, then Rescan and Re-check."
	}
	if a.Result == "fail" || otherAlbum(a) {
		return "The folder wasn't checked when this result was recorded: Re-check to find out whether HolyArrs can replace these files."
	}
	return ""
}

// folderNote is what the card's meta line says about the folder: nothing
// when HolyArrs may replace the files.
func folderNote(a state.Album) string {
	switch {
	case a.Writable:
		return ""
	case a.LookOnly:
		return "look-only folder"
	}
	return "folder not checked yet"
}

// The page files that ask for a Re-check: recheck/<album id>.svg, and
// rescanned/<album id>.svg sent straight after a rescan (it waits for the
// files to be linked).
const recheckPrefix, rescannedPrefix, recheckSuffix = "recheck/", "rescanned/", ".svg"

// recheckFile reads the album id from a Re-check file path (0 if it isn't
// one) and whether it follows a rescan.
func recheckFile(p string) (id int64, afterRescan bool) {
	if s, ok := strings.CutPrefix(p, rescannedPrefix); ok {
		return recheckID(s), true
	}
	if s, ok := strings.CutPrefix(p, recheckPrefix); ok {
		return recheckID(s), false
	}
	return 0, false
}

// recheckID reads the album id from "<id>.svg" (0 if it isn't one).
func recheckID(s string) int64 {
	s, ok := strings.CutSuffix(s, recheckSuffix)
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
