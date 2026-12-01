package report

import (
	"bytes"
	"cmp"
	"fmt"
	"html"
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

// SummaryMessage is the daily sweep message over the sweep verdicts since
// the last one: counts first, then the fails, as many as fit.
func SummaryMessage(rows []state.Album, sw state.Sweep, since time.Time) (subject, text string) {
	n := map[string]int{}
	var fails []state.Album
	for _, a := range rows {
		n[a.Result]++
		if a.Result == "fail" {
			fails = append(fails, a)
		}
	}
	slices.SortFunc(fails, func(a, b state.Album) int {
		return cmp.Or(b.CheckedAt.Compare(a.CheckedAt), cmp.Compare(a.ID, b.ID))
	})
	subject = fmt.Sprintf("Library sweep: %s checked, %d failed", albums(len(rows)), n["fail"])
	head := fmt.Sprintf("%d pass, %d fail, %d unsure", n["pass"], n["fail"], n["unsure"])
	if n["unknown"] > 0 {
		head += fmt.Sprintf(", %d not checkable", n["unknown"])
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
	return fmt.Sprintf("%d albums", n)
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

// widgetFails is how many of the latest fails the widget lists.
const widgetFails = 8

// Widget is the Home card: totals, the sweep's place, then the latest fails
// (each row opens the artist).
func Widget(d state.Data, sweepOn bool) holyarrs.Card {
	n := map[string]int{}
	var fails []state.Album
	for id, a := range d.Albums {
		if a.GaveUp {
			continue
		}
		n[a.Result]++
		if a.Result == "fail" {
			fails = append(fails, state.Album{ID: id, AlbumRecord: a})
		}
	}
	total := n["pass"] + n["fail"] + n["unsure"] + n["unknown"]
	rows := []holyarrs.CardRow{{
		Text: fmt.Sprintf("%s checked: %d pass, %d fail, %d unsure", albums(total), n["pass"], n["fail"], n["unsure"]),
	}}
	switch sw := d.Sweep; {
	case !sweepOn:
		rows = append(rows, holyarrs.CardRow{Text: "Library sweep off"})
	case sw.Pass == 0:
		rows = append(rows, holyarrs.CardRow{Text: "Library sweep not started yet"})
	case sw.ArtistPos >= len(sw.Artists):
		rows = append(rows, holyarrs.CardRow{Text: fmt.Sprintf("Library sweep pass %d done", sw.Pass)})
	default:
		rows = append(rows, holyarrs.CardRow{Text: fmt.Sprintf("Library sweep pass %d: artist %d of %d", sw.Pass, sw.ArtistPos+1, len(sw.Artists))})
	}
	slices.SortFunc(fails, func(a, b state.Album) int {
		return cmp.Or(b.CheckedAt.Compare(a.CheckedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, a := range fails[:min(len(fails), widgetFails)] {
		rows = append(rows, holyarrs.CardRow{Text: clip(albumName(a), 200), Sub: clip(plain(why(a)), 200), TitleID: a.ArtistID})
	}
	return holyarrs.Card{Title: "Music checks", Rows: rows}
}

// pageMax caps each list on the page; HolyArrs takes up to 16 MiB a file.
const pageMax = 3000

// Page is the findings page: every fail and unsure album, newest first.
// It is plain HTML with nothing to load (the page has no network) and every
// library string escaped.
func Page(d state.Data, now time.Time) []byte {
	var fails, unsure []state.Album
	n := map[string]int{}
	for id, a := range d.Albums {
		if a.GaveUp {
			continue
		}
		n[a.Result]++
		switch a.Result {
		case "fail":
			fails = append(fails, state.Album{ID: id, AlbumRecord: a})
		case "unsure":
			unsure = append(unsure, state.Album{ID: id, AlbumRecord: a})
		}
	}
	newest := func(a, b state.Album) int {
		return cmp.Or(b.CheckedAt.Compare(a.CheckedAt), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(fails, newest)
	slices.SortFunc(unsure, newest)
	queued := map[int64]bool{} // a Re-check waits for these
	for _, j := range d.Queue {
		if j.Force {
			queued[j.AlbumID] = true
		}
	}
	if c := d.Current; c != nil && c.Force {
		queued[c.AlbumID] = true
	}
	var b bytes.Buffer
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><title>Music checks</title><style>` +
		`body{font:14px/1.45 system-ui,sans-serif;margin:16px;color:CanvasText;background:Canvas}` +
		`table{border-collapse:collapse;width:100%;margin-bottom:24px}th,td{text-align:left;padding:4px 8px;border-bottom:1px solid GrayText;vertical-align:top}` +
		`th{font-weight:600}td.when{white-space:nowrap}p.note{color:GrayText}` +
		`td.act{min-width:14em}td.act ol{margin:0;padding-left:1.4em}td.act li{margin:2px 0}button{font:inherit;padding:1px 8px;cursor:pointer}` +
		`button.done{opacity:.6;cursor:default}tr.actioned td{opacity:.75}.st{display:block;font-size:13px;color:GrayText}.st.err{color:#b3261e}.st.ok{color:inherit}` +
		`p.advice,p.queued{margin:4px 0 0;font-size:13px;color:GrayText}</style></head><body>`)
	fmt.Fprintf(&b, "<h1>Music checks</h1><p>%d pass, %d fail, %d unsure. Updated %s.</p>",
		n["pass"], n["fail"], n["unsure"], html.EscapeString(now.Format("2 Jan 2006 15:04")))
	table := func(title string, rows []state.Album) {
		fmt.Fprintf(&b, "<h2>%s (%d)</h2>", html.EscapeString(title), len(rows))
		if len(rows) == 0 {
			b.WriteString(`<p class="note">None.</p>`)
			return
		}
		b.WriteString("<table><tr><th>Artist</th><th>Album</th><th>Why</th><th>What to do</th><th>From</th><th>Checked</th></tr>")
		for _, a := range rows[:min(len(rows), pageMax)] {
			fmt.Fprintf(&b, `<tr data-album="%d"><td>%s</td><td>%s</td><td>%s</td>%s<td>%s</td><td class="when">%s</td></tr>`,
				a.ID, html.EscapeString(a.Artist), html.EscapeString(a.Name), html.EscapeString(why(a)), actionsCell(a, queued[a.ID]),
				html.EscapeString(reasonLabel(a.Reason)), html.EscapeString(a.CheckedAt.Format("2 Jan 15:04")))
		}
		b.WriteString("</table>")
		if len(rows) > pageMax {
			fmt.Fprintf(&b, `<p class="note">%d more not shown.</p>`, len(rows)-pageMax)
		}
	}
	// Unsure first: few rows, most with a one-press fix, easy to miss
	// below a long list of fails.
	table("Unsure", unsure)
	table("Failed", fails)
	b.WriteString(`<p class="note">Unsure albums are never messaged. Identity is not checked for M4A, Opus and APE files (no decoder in the sandbox).</p>` +
		`<p class="note">The buttons act in HolyArrs through the plugin and need your own permission too; nothing happens until you press one. ` +
		`Use pressing and Turn down ask for a second press. Search finds releases but never grabs. Re-check works for 10 minutes after this page opens.</p>`)
	b.WriteString("<script>" + pageScript + "</script></body></html>")
	return b.Bytes()
}

// actionsCell is a finding's "What to do" cell: its recommended actions as
// numbered buttons, the data the script needs, and a status line.
func actionsCell(a state.Album, queued bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<td class="act" data-album="%d" data-artist="%d"`, a.ID, a.ArtistID)
	if a.PressingID > 0 {
		fmt.Fprintf(&b, ` data-pressing="%d"`, a.PressingID)
	}
	fmt.Fprintf(&b, ` data-why="%s">`, html.EscapeString(why(a)))
	if as := Recommend(a); len(as) > 0 {
		b.WriteString("<ol>")
		for _, x := range as {
			confirm := ""
			if x.Confirm {
				confirm = ` data-confirm="1"`
			}
			fmt.Fprintf(&b, `<li><button type="button" data-act="%s"%s>%s</button></li>`, x.Kind, confirm, html.EscapeString(x.Label))
		}
		b.WriteString("</ol>")
	}
	if s := Advice(a); s != "" {
		fmt.Fprintf(&b, `<p class="advice">%s</p>`, html.EscapeString(s))
	}
	if queued {
		b.WriteString(`<p class="queued">Re-check queued.</p>`)
	}
	b.WriteString(`<span class="st" role="status"></span></td>`)
	return b.String()
}
