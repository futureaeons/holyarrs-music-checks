package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

// pageHint ends a message that could not list everything.
const pageHint = " (all on the Music checks page)"

// ImportMessage is one message for a batch of failed imports and the
// albums it tells about. One album gets its whole reason; several get a
// count first and then one line each, as many as fit in the host's 1000
// characters, then "and N more". Every album in the batch counts as told:
// the page keeps the ones the text had no room for.
func ImportMessage(ob []state.Album) (subject, text string, told []int64) {
	told = ids(ob)
	if len(ob) == 1 {
		a := ob[0]
		subject = clip("Failed check: "+albumName(a), holyarrs.NotifySubjectMax)
		text = clip(plain(why(a))+" ("+reasonLabel(a.Reason)+")", holyarrs.NotifyTextMax)
		return subject, text, told
	}
	subject = batchSubject(ob)
	lines := make([]string, len(ob))
	for i, a := range ob {
		lines[i] = "• " + albumName(a) + ": " + plain(why(a))
	}
	return subject, fit(lines, holyarrs.NotifyTextMax), told
}

// batchSubject counts a batch and says where its albums came from: albums
// found by adopting or by the sweep were never imported.
func batchSubject(ob []state.Album) string {
	found, imported := 0, 0
	for _, a := range ob {
		if a.Reason == state.ReasonAdopted || a.Reason == state.ReasonSweep {
			found++
		} else {
			imported++
		}
	}
	switch {
	case found == 0:
		return fmt.Sprintf("%d imported albums failed checks", len(ob))
	case imported == 0:
		return fmt.Sprintf("%d albums found in the Library folder failed checks", len(ob))
	}
	return fmt.Sprintf("%d albums failed checks (imported or found in the Library folder)", len(ob))
}

// SummaryMessage is the daily message over the sweep and adopt verdicts
// since the last one: counts first, then the fails, as many as fit. A day
// of sweep only keeps the "Library sweep" subject.
func SummaryMessage(rows []state.Album, sw state.Sweep, since time.Time) (subject, text string) {
	n := map[string]int{}
	var fails []state.Album
	adopted := 0
	for _, a := range rows {
		n[a.Result]++
		if a.Reason == state.ReasonAdopted {
			adopted++
		}
		if a.Result == "fail" {
			fails = append(fails, a)
		}
	}
	slices.SortFunc(fails, func(a, b state.Album) int {
		return cmp.Or(b.CheckedAt.Compare(a.CheckedAt), cmp.Compare(a.ID, b.ID))
	})
	subject = fmt.Sprintf("Library sweep: %s checked, %d failed", albums(len(rows)), n["fail"])
	if adopted > 0 {
		subject = fmt.Sprintf("Daily checks: %s checked, %d failed", albums(len(rows)), n["fail"])
	}
	head := fmt.Sprintf("%d pass, %d fail, %d unsure", n["pass"], n["fail"], n["unsure"])
	if n["unknown"] > 0 {
		head += fmt.Sprintf(", %d not checkable", n["unknown"])
	}
	if adopted > 0 && adopted < len(rows) {
		head += fmt.Sprintf(" (%d found in the Library folder, %d by the sweep)", adopted, len(rows)-adopted)
	}
	if len(sw.Artists) > 0 {
		head += fmt.Sprintf(". Pass %d: artist %d of %d", sw.Pass, min(sw.ArtistPos+1, len(sw.Artists)), len(sw.Artists))
	}
	head += "."
	lines := []string{head}
	for _, a := range fails {
		lines = append(lines, "• "+albumName(a)+": "+plain(why(a)))
	}
	return subject, fit(lines, holyarrs.NotifyTextMax)
}

// fit joins lines (the first always kept, cut if it must be) until limit
// runes, ending with "… and N more" when some did not fit. A line too long
// for the room left is cut rather than dropped when at least a third of
// the message is still free.
func fit(lines []string, limit int) string {
	var b strings.Builder
	used := 0
	for i, l := range lines {
		rest := len(lines) - i - 1
		tail := ""
		if rest > 0 {
			tail = fmt.Sprintf("\n… and %d more%s", rest, pageHint)
		}
		sep := ""
		if i > 0 {
			sep = "\n"
		}
		room := limit - used - utf8.RuneCountInString(sep) - utf8.RuneCountInString(tail)
		ln := utf8.RuneCountInString(l)
		if ln > room {
			if i == 0 || room >= limit/3 {
				l = clip(l, max(room, 1))
				ln = utf8.RuneCountInString(l)
			} else {
				more := fmt.Sprintf("… and %d more%s", len(lines)-i, pageHint)
				if used+1+utf8.RuneCountInString(more) <= limit {
					b.WriteString("\n" + more)
				}
				return b.String()
			}
		}
		b.WriteString(sep + l)
		used += utf8.RuneCountInString(sep) + ln
	}
	return b.String()
}

func albums(n int) string {
	if n == 1 {
		return "1 album"
	}
	return num(n) + " albums"
}

func why(a state.Album) string {
	if a.Why == "" {
		return a.Result
	}
	return a.Why
}

func reasonLabel(r string) string {
	switch r {
	case state.ReasonByHand:
		return "imported by hand"
	case state.ReasonPartly:
		return "partly imported"
	case state.ReasonUpgrade:
		return "upgraded files"
	case state.ReasonAdopted:
		return "found in the Library folder"
	case state.ReasonSweep:
		return "library sweep"
	case state.ReasonRecheck:
		return "re-checked from this page"
	}
	return "imported"
}
