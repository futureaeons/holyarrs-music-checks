package report

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

// pageLink is the findings page inside HolyArrs (routes/plugins/[plugin]/
// [page]); widget rows open it.
const pageLink = "/plugins/music-checks/" + pageID

// albumLink is an album's page in HolyArrs' Library
// (routes/library/[id]/albums/[album]).
func albumLink(a state.Album) string {
	if a.ArtistID <= 0 || a.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("/library/%d/albums/%d", a.ArtistID, a.ID)
}

// findings is every fail and unsure album, and every pass with
// recording-tag issues (give-ups left out), with the counts of every
// result.
func findings(d state.Data) (out []state.Album, n map[string]int) {
	n = map[string]int{}
	for id, a := range d.Albums {
		if a.GaveUp {
			continue
		}
		n[a.Result]++
		s := state.Album{ID: id, AlbumRecord: a}
		if a.Result == "fail" || a.Result == "unsure" || tagNoteOnly(s) {
			out = append(out, s)
		}
	}
	return out, n
}

func newestFirst(a, b state.Album) int {
	return cmp.Or(b.CheckedAt.Compare(a.CheckedAt), cmp.Compare(a.ID, b.ID))
}

// suggested is the page's first order: one-press fixes, then the other
// unsure albums, then fails; newest first within each.
func suggested(a, b state.Album) int {
	return cmp.Or(cmp.Compare(rank(a), rank(b)), newestFirst(a, b))
}

func rank(a state.Album) int {
	switch {
	case StepOf(a) == StepPressing:
		return 0
	case a.Result == "unsure":
		return 1
	case a.Result == "pass": // listed for its tags only
		return 3
	}
	return 2
}

// problemCounts counts findings per problem id.
func problemCounts(fs []state.Album) map[string]int {
	c := map[string]int{}
	for _, a := range fs {
		for _, p := range ProblemsOf(a) {
			c[p]++
		}
	}
	return c
}

// Widget is the Home card: headline numbers only, both rows opening the
// findings page (the page has the detail; a long card crowded Home).
// sweepOn is kept for the caller; the sweep's place is on the page.
func Widget(d state.Data, sweepOn bool) holyarrs.Card {
	_ = sweepOn
	fs, n := findings(d)
	total := n["pass"] + n["fail"] + n["unsure"] + n["unknown"]
	look := n["fail"] + n["unsure"] // tag notes on a pass are the page's, not Home's
	if look == 0 {
		return holyarrs.Card{Title: "Music checks", Rows: []holyarrs.CardRow{{
			Text: fmt.Sprintf("All %s checked look right", albums(total)), Link: pageLink,
		}}}
	}
	rows := []holyarrs.CardRow{{
		Text: fmt.Sprintf("%s to look at: %s unsure, %s failed", num(look), num(n["unsure"]), num(n["fail"])),
		Sub:  fmt.Sprintf("%s checked, %s pass", albums(total), num(n["pass"])),
		Link: pageLink,
	}}
	q := 0
	for _, a := range fs {
		if StepOf(a) == StepPressing {
			q++
		}
	}
	if q > 0 {
		rows = append(rows, holyarrs.CardRow{
			Text: fmt.Sprintf("%s quick %s", num(q), plural(q, "fix", "fixes")),
			Sub:  "The files fit another pressing: one press each",
			Link: pageLink,
		})
	}
	return holyarrs.Card{Title: "Music checks", Rows: rows}
}

func resultWord(r string) string {
	switch r {
	case "fail":
		return "Failed"
	case "unsure":
		return "Unsure"
	case "pass":
		return "Pass"
	}
	return "Not checkable"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// num writes n with thousands separators.
func num(n int) string {
	s := strconv.Itoa(n)
	if n < 0 || len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// pageBytesMax caps the whole page. A page file goes back to HolyArrs as
// base64 inside a JSON answer, and HolyArrs refuses any API request body
// over 1 MiB with 413 (cmd/holyarrs/httpguard.go maxBody at 1.3.32), so
// the page must stay under 3/4 of that with room for the JSON around it.
const pageBytesMax = 760_000

// Page is the findings page: every fail and unsure album as a card, quick
// fixes first, with filters by result, problem and next step and a search
// by name, all run by the page's own script (it has no network). The cards
// are built by that script from one compact data object (pageModel, 0.17.0)
// with text only, so every finding fits the size cap and every library
// string stays text. Its look follows HolyArrs' own (tokens.css at
// 1.4.5), and it wears the person's theme: the tokens read the --ha-*
// variables HolyArrs' theme kit sets (1.4.0+), falling back to the
// system's light or dark on a host without it.
func Page(d state.Data, now time.Time) []byte {
	fs, n := findings(d)
	pend := pendingOf(d)
	// Pending cards (their fix is in, a Re-check waits) go after the fixes
	// still to do, in the same order among themselves.
	slices.SortStableFunc(fs, func(a, b state.Album) int {
		return cmp.Or(cmp.Compare(btoi(pend[a.ID] != ""), btoi(pend[b.ID] != "")), suggested(a, b))
	})
	pc := problemCounts(fs)
	sc := map[string]int{}
	for _, a := range fs {
		sc[StepOf(a)]++
	}
	total := n["pass"] + n["fail"] + n["unsure"] + n["unknown"]

	var b bytes.Buffer
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Music checks</title><style>` + fontCSS() + pageCSS + `</style></head><body>`)

	// Header and totals.
	sub := []string{"Updated " + now.Format("2 Jan 2006 15:04"), albums(total) + " checked"}
	if sw := d.Sweep; sw.Pass > 0 {
		if sw.ArtistPos >= len(sw.Artists) {
			sub = append(sub, fmt.Sprintf("library sweep pass %d done", sw.Pass))
		} else {
			sub = append(sub, fmt.Sprintf("library sweep pass %d, artist %s of %s", sw.Pass, num(sw.ArtistPos+1), num(len(sw.Artists))))
		}
	}
	pn := ""
	if len(pend) > 0 {
		word := "re-checks"
		if len(pend) == 1 {
			word = "re-check"
		}
		pn = fmt.Sprintf(`<p class="pending-n">%d %s pending</p>`, len(pend), word)
	}
	// .since is filled by the script after it reloads itself: what finished
	// since the owner pressed.
	fmt.Fprintf(&b, `<header class="top"><h1>Music checks</h1><p class="sub">%s</p>%s<p class="since" role="status" hidden></p></header>`, html.EscapeString(strings.Join(sub, " · ")), pn)
	b.WriteString(`<div class="stats">`)
	fmt.Fprintf(&b, `<div class="stat"><span class="big">%s</span><span class="lbl"><span class="dot ok"></span>Pass</span></div>`, num(n["pass"]))
	fmt.Fprintf(&b, `<button type="button" class="stat" data-filter="result" data-value="unsure" aria-pressed="false" title="Show only unsure albums"><span class="big">%s</span><span class="lbl"><span class="dot wait"></span>Unsure</span></button>`, num(n["unsure"]))
	fmt.Fprintf(&b, `<button type="button" class="stat" data-filter="result" data-value="fail" aria-pressed="false" title="Show only failed albums"><span class="big">%s</span><span class="lbl"><span class="dot fail"></span>Failed</span></button>`, num(n["fail"]))
	fmt.Fprintf(&b, `<div class="stat"><span class="big">%s</span><span class="lbl"><span class="dot"></span>Not checkable</span></div>`, num(n["unknown"]))
	b.WriteString(`</div>`)

	var tail bytes.Buffer
	gateSection(&tail, d)
	writeNotes(&tail)
	if len(fs) == 0 {
		b.WriteString(`<div class="none"><h2>Nothing to look at</h2><p>Every album checked so far passed, or could not be checked at all.</p></div>`)
		b.Write(tail.Bytes())
		data, _ := pageModel(nil, nil, pageBytesMax)
		writeScript(&b, data)
		return b.Bytes()
	}
	// Filters.
	b.WriteString(`<div class="bar" role="search"><div class="seg" role="radiogroup" aria-label="Result">`)
	for _, s := range []struct{ v, label string }{{"all", "All"}, {"unsure", "Unsure"}, {"fail", "Failed"}} {
		c := len(fs)
		if s.v != "all" {
			c = n[s.v]
		}
		fmt.Fprintf(&b, `<button type="button" role="radio" aria-checked="%t" data-filter="result" data-value="%s">%s <span class="n">%d</span></button>`, s.v == "all", s.v, s.label, c)
	}
	b.WriteString(`</div><label class="search"><svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true"><circle cx="11" cy="11" r="7" fill="none" stroke="currentColor" stroke-width="2"></circle><path d="M20 20l-4-4" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"></path></svg>` +
		`<input type="search" class="q" placeholder="Filter by artist or album" aria-label="Filter by artist or album" autocomplete="off" spellcheck="false"></label>` +
		`<select class="sort" aria-label="Order"><option value="suggested">Quick fixes first</option><option value="worst">Worst first</option><option value="damaged">Most damaged files first</option><option value="newest">Newest first</option><option value="artist">Artist A to Z</option></select></div>`)
	facet := func(label, key string, list []Problem, counts map[string]int) {
		fmt.Fprintf(&b, `<div class="facet"><span class="fl">%s</span><div class="chips">`, label)
		for _, p := range list {
			if counts[p.ID] == 0 {
				continue
			}
			fmt.Fprintf(&b, `<button type="button" class="chip" data-filter="%s" data-value="%s" aria-pressed="false" title="%s">%s <span class="n">%d</span></button>`,
				key, p.ID, html.EscapeString(p.Hint), html.EscapeString(p.Label), counts[p.ID])
		}
		b.WriteString(`</div></div>`)
	}
	facet("Problem", "tag", Problems, pc)
	facet("Next step", "step", Steps, sc)

	// The findings, as data for the script, as many as fit the size cap
	// once everything else is counted: all of them unless the library is
	// huge (TestPageCarriesEveryFinding), else the last in the order above
	// are left out and counted.
	budget := pageBytesMax - b.Len() - tail.Len() - len(pageScript) - 2048
	data, shown := pageModel(fs, pend, budget)
	fmt.Fprintf(&b, `<p class="showing" aria-live="polite"><span class="shown">%d</span> of %d shown <button type="button" class="clear" data-filter="clear" hidden>Clear filters</button></p>`, shown, shown)
	b.WriteString(`<div class="list"></div><div class="none empty" hidden><h2>No matches</h2><p>No album fits these filters. <button type="button" class="clear" data-filter="clear">Clear filters</button></p></div>`)
	if more := len(fs) - shown; more > 0 {
		fmt.Fprintf(&b, `<p class="note">%s more not shown: HolyArrs takes a plugin page of up to 1 MB. They show here as others are fixed; these are the last in Quick fixes first order.</p>`, num(more))
	}
	b.Write(tail.Bytes())
	writeScript(&b, data)
	return b.Bytes()
}

// writeScript ends the page: the script, called with the findings data.
// The data is JSON as Go writes it (<, > and & escaped), so it never holds
// "</" and is a plain JavaScript value.
func writeScript(b *bytes.Buffer, data []byte) {
	b.WriteString("<script>" + pageScript + "(")
	b.Write(data)
	b.WriteString(");</script></body></html>")
}

// interner numbers strings in first-use order; the page writes each once.
// The first entry is the empty string (index 0 = none).
type interner struct {
	list  [][]byte // each entry as JSON
	at    map[string]int
	bytes int // what the list takes in the data, commas included
}

func newInterner(first string, enc []byte) *interner {
	return &interner{list: [][]byte{enc}, at: map[string]int{first: 0}, bytes: len(enc)}
}

// id is s's index, adding it (written as enc) if it is new.
func (in *interner) id(s string, enc []byte) int {
	if i, ok := in.at[s]; ok {
		return i
	}
	in.at[s] = len(in.list)
	in.list = append(in.list, enc)
	in.bytes += len(enc) + 1
	return len(in.list) - 1
}

// undo drops every entry from index n on (a card that didn't fit).
func (in *interner) undo(n int, keys []string) {
	for _, k := range keys {
		if in.at[k] >= n {
			delete(in.at, k)
		}
	}
	for _, e := range in.list[n:] {
		in.bytes -= len(e) + 1
	}
	in.list = in.list[:n]
}

func jsonOf(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // strings, numbers and slices of them only
	}
	return b
}

// pageModel is the findings as the page's script reads them, and how many
// of fs it holds (it stops before the one that would take it past budget
// bytes):
//
//	{"s": [strings, "" first], "a": [button lists], "c": [cards],
//	 "w": {result: word}, "t": {problem: label}, "more": not shown}
//
// A button is [kind, class, label, title, confirm 1/0]; list 0 is none. A
// card is an array, its fields in this order (s = index into "s"):
//
//	0 album id, 1 artist id, 2 result s, 3 album name, 4 artist s,
//	5 problem ids s (space-separated), 6 next step s, 7 checked at (unix),
//	8 reason s, 9 checked at as text, 10 folder note s,
//	11 score [album, files (-1 none), damaged, checked, exact 1/0], or the
//	   no-score text s, 12 details [label s, text, ...], 13 button list,
//	14 advice s, 15 pending s, 16 pressing id (0 none),
//	17 the Why for Turn down's reason ("" when the card has no Turn down)
func pageModel(fs []state.Album, pend map[int64]string, budget int) ([]byte, int) {
	strs := newInterner("", []byte(`""`))
	acts := newInterner("", []byte(`[]`))
	var keys []string // what this card added to strs/acts, for undo
	sid := func(s string) int {
		if _, ok := strs.at[s]; !ok {
			keys = append(keys, s)
		}
		return strs.id(s, jsonOf(s))
	}
	words := map[string]string{"fail": resultWord("fail"), "unsure": resultWord("unsure"), "pass": resultWord("pass")}
	labels := map[string]string{}
	for _, p := range Problems {
		labels[p.ID] = p.Label
	}
	fixed := len(jsonOf(words)) + len(jsonOf(labels)) + 64
	var cards [][]byte
	cardBytes := 0
	for _, a := range fs {
		keys = keys[:0]
		sn, an := len(strs.list), len(acts.list)
		c := card(a, pend[a.ID], sid, func(list [][]any) int {
			if len(list) == 0 {
				return 0
			}
			enc := jsonOf(list)
			if _, ok := acts.at[string(enc)]; !ok {
				keys = append(keys, string(enc))
			}
			return acts.id(string(enc), enc)
		})
		if fixed+strs.bytes+acts.bytes+cardBytes+len(c)+1 > budget {
			strs.undo(sn, keys)
			acts.undo(an, keys)
			break
		}
		cards = append(cards, c)
		cardBytes += len(c) + 1
	}
	var b bytes.Buffer
	b.WriteString(`{"s":[`)
	b.Write(bytes.Join(strs.list, []byte(",")))
	b.WriteString(`],"a":[`)
	b.Write(bytes.Join(acts.list, []byte(",")))
	b.WriteString(`],"c":[`)
	b.Write(bytes.Join(cards, []byte(",")))
	fmt.Fprintf(&b, `],"w":%s,"t":%s,"more":%d}`, jsonOf(words), jsonOf(labels), len(fs)-len(cards))
	return b.Bytes(), len(cards)
}

// card is one finding for pageModel (fields there). sid interns a string,
// aid a button list. pending is "" or why its buttons are held back.
func card(a state.Album, pending string, sid func(string) int, aid func([][]any) int) []byte {
	artist, name := a.Artist, a.Name
	if artist == "" {
		artist = fmt.Sprintf("Artist %d", a.ArtistID)
	}
	if name == "" {
		name = fmt.Sprintf("Album %d", a.ID)
	}
	var score any
	if s, exact, ok := ScoreOf(a); ok {
		as, _ := s.AlbumScore()
		fs := -1
		if n, ok := s.FilesScore(); ok {
			fs = n
		}
		score = []int{as, fs, s.Damaged, s.Checked, btoi(exact)}
	} else {
		score = sid(noScore(a.Why, exact))
	}
	parts := []any{}
	tagPart := false
	for _, p := range splitWhy(a.Why) {
		parts = append(parts, sid(p.Label), p.Text)
		tagPart = tagPart || p.Label == tagsLabel
	}
	if tagIssues(a) && !tagPart {
		// missing, merged or unreadable tags are notes, not in the Why
		parts = append(parts, sid(tagsLabel), a.Tags.Text())
	}
	var buttons [][]any
	turnDown := false
	if pending == "" {
		for _, x := range Recommend(a) {
			cls := "btn"
			switch x.Kind {
			case ActPressing, ActTurnDown:
				cls += " primary"
			case ActRecheck:
				cls += " plain"
			}
			// The pressing's label is on the "Fits another pressing" line
			// beside the button; on the button it wrapped to three lines.
			label, title := x.Label, ""
			if x.Kind == ActPressing {
				label, title = "Use this pressing", x.Label
			}
			turnDown = turnDown || x.Kind == ActTurnDown
			buttons = append(buttons, []any{x.Kind, cls, label, title, btoi(x.Confirm)})
		}
	}
	reason := ""
	if turnDown {
		reason = why(a)
	}
	return jsonOf([]any{
		a.ID, a.ArtistID, sid(a.Result), name, sid(artist),
		sid(strings.Join(ProblemsOf(a), " ")), sid(StepOf(a)), a.CheckedAt.Unix(),
		sid(reasonLabel(a.Reason)), a.CheckedAt.Format("2 Jan 15:04"), sid(folderNote(a)),
		score, parts, aid(buttons),
		sid(Advice(a)), sid(pending), a.PressingID, reason,
	})
}

// noScore is what a card with no score says instead: Re-check for one
// (an older verdict with no total to estimate from), or why there is none.
func noScore(why string, exact bool) string {
	switch {
	case strings.Contains(why, "couldn't find the files") || strings.Contains(why, "none found in the music folders"):
		return "none: the files weren't found"
	case exact:
		return "none: nothing could be checked"
	}
	return "none yet: Re-check for one"
}

// writeNotes is the page's footer notes.
func writeNotes(b *bytes.Buffer) {
	b.WriteString(`<footer class="notes"><p>Unsure albums are never messaged. Identity is not checked for M4A, Opus and APE files (no decoder in the sandbox).</p>` +
		`<p>Album is how much of the album is whole, out of 100: a damaged or cut-short file, a track missing from a download or another recording costs a whole track; a wrong length or a file not found in the library half; a moved boundary a quarter; a length another pressing explains nothing. Files is the share of files that decode cleanly. ≈ marks an estimate from a check before 0.16.0; a Re-check gives the exact figure.</p>` +
		`<p>The buttons act in HolyArrs through the plugin and need your own permission too; nothing happens until you press one. ` +
		`The buttons that change what HolyArrs picks ask for a second press, and the search never grabs. While a re-check is pending the page updates itself every 30 seconds, for up to 9 minutes after it was opened.</p></footer>`)
}

// gateShown is how many import checks the page lists, newest first.
const gateShown = 50

// gateWords is what each answer to HolyArrs means, for the page.
var gateWords = map[string]struct{ label, tone string }{
	"pass":   {"Imported", "ok"},
	"review": {"Held for you", "wait"},
	"reject": {"Turned down", "fail"},
	"error":  {"Not checked", ""},
	"late":   {"Answered too late", ""},
}

// gateSection lists the downloads checked before their import: what
// HolyArrs was told and why. Nothing when none has been checked.
func gateSection(b *bytes.Buffer, d state.Data) {
	if len(d.Gate) == 0 {
		return
	}
	n := map[string]int{}
	for _, g := range d.Gate {
		n[g.Answer]++
	}
	fmt.Fprintf(b, `<section class="gate"><h2>Downloads checked before import</h2><p class="sub">%s</p><ul class="gl">`,
		html.EscapeString(fmt.Sprintf("Last %d: %d imported, %d held for you, %d turned down, %d not checked",
			len(d.Gate), n["pass"], n["review"], n["reject"], n["error"]+n["late"])))
	for i := len(d.Gate) - 1; i >= 0 && i >= len(d.Gate)-gateShown; i-- {
		g := d.Gate[i]
		w, ok := gateWords[g.Answer]
		if !ok {
			w = gateWords["error"]
		}
		artist, album := g.Artist, g.Album
		if artist == "" {
			artist = "Unknown artist"
		}
		if album == "" {
			album = fmt.Sprintf("Download %d", g.DownloadID)
		}
		fmt.Fprintf(b, `<li class="gi %s"><div class="head"><span class="pill %s"><span class="dot %s"></span>%s</span><h3><span class="album">%s</span> <span class="by">%s</span></h3></div>`,
			w.tone, w.tone, w.tone, html.EscapeString(w.label), html.EscapeString(album), html.EscapeString(artist))
		if g.Would != "" {
			fmt.Fprintf(b, `<p class="would">Check only: would have %s it.</p>`, html.EscapeString(map[string]string{"review": "held", "reject": "turned down"}[g.Would]))
		}
		if g.Why != "" {
			fmt.Fprintf(b, `<p class="gw">%s</p>`, html.EscapeString(g.Why))
		}
		meta := []string{g.At.Format("2 Jan 15:04")}
		if g.Files > 0 {
			meta = append(meta, fmt.Sprintf("%d %s", g.Files, plural(g.Files, "file", "files")))
		}
		if g.MS > 0 {
			meta = append(meta, fmt.Sprintf("%.0f s", float64(g.MS)/1000))
		}
		if g.AlbumID > 0 && g.ArtistID > 0 {
			meta = append(meta, fmt.Sprintf("album %d", g.AlbumID))
		}
		if g.Answer == "review" {
			meta = append(meta, "waits in Manage › Downloads › Review")
		}
		fmt.Fprintf(b, `<p class="meta">%s</p>`, html.EscapeString(strings.Join(meta, " · ")))
		if g.Answer == "review" && g.DownloadID > 0 {
			b.WriteString(heldActions(g))
		}
		b.WriteString(`</li>`)
	}
	b.WriteString(`</ul></section>`)
}

// Kinds of action on a download held for review (0.14.0). Both end in
// POST /downloads/{id}/import (downloads.change): Import again, which
// HolyArrs lets past the check for a held download (importer.askCheck at
// 1.3.28), so the files go in unchecked; the library check runs on them
// once they are imported.
const (
	// GET /albums/{id}/tracks (still a slot needing a decision?), PUT
	// /albums/{id} {"pressing_id"}, then the import
	ActHeldPressing = "heldpressing"
	// the import alone
	ActHeldImport = "heldimport"
)

// heldActions is a held download's buttons: choose the pressing the files
// fit and import (when one fits), or import as it is. Turning it down or
// searching again is on HolyArrs' own Review card.
func heldActions(g state.GateRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="act held" data-download="%d"`, g.DownloadID)
	if g.AlbumID > 0 {
		fmt.Fprintf(&b, ` data-album="%d"`, g.AlbumID)
	}
	if g.ArtistID > 0 {
		fmt.Fprintf(&b, ` data-artist="%d"`, g.ArtistID)
	}
	pressing := g.PressingID > 0 && g.AlbumID > 0
	if pressing {
		fmt.Fprintf(&b, ` data-pressing="%d"`, g.PressingID)
	}
	b.WriteString(`><div class="btns">`)
	if pressing {
		fmt.Fprintf(&b, `<button type="button" class="btn primary" data-act="%s" data-confirm="1" title="%s">Use pressing and import</button>`,
			ActHeldPressing, html.EscapeString("Use pressing: "+clip(g.PressingLabel, pressingLabelMax)))
		fmt.Fprintf(&b, `<button type="button" class="btn" data-act="%s" data-confirm="1">Import anyway</button>`, ActHeldImport)
	} else {
		fmt.Fprintf(&b, `<button type="button" class="btn primary" data-act="%s" data-confirm="1">Import anyway</button>`, ActHeldImport)
	}
	b.WriteString(`</div>`)
	fmt.Fprintf(&b, `<p class="advice">%s</p>`, html.EscapeString(heldNote(pressing)))
	b.WriteString(`<span class="st" role="status"></span></div>`)
	return b.String()
}

// heldNote says what the held buttons do. Turn down and Search again stay
// on HolyArrs' Review card.
func heldNote(pressing bool) string {
	s := "Import anyway imports the files as they are, without another check before import; Music Checks checks them once they are in the library."
	if pressing {
		s = "Use pressing and import chooses the pressing the files fit for the album, then imports them. " + s
	}
	return s + " To turn the download down or search again, use its card in Review."
}

// pendingOf maps each album with a Re-check the owner pressed (forced) that
// hasn't run yet to what the card says instead of its buttons: pressing
// a fix again then would only repeat it (seen live: 8 of 10 presses on
// albums whose fix was already in).
func pendingOf(d state.Data) map[int64]string {
	out := map[int64]string{}
	for _, j := range d.Queue {
		if !j.Force || j.AlbumID <= 0 {
			continue
		}
		if !j.WaitLinks.IsZero() {
			out[j.AlbumID] = "Fix sent. Re-check queued: it runs once HolyArrs has linked the files."
		} else {
			out[j.AlbumID] = "Re-check queued."
		}
	}
	if c := d.Current; c != nil && c.Force && c.AlbumID > 0 {
		out[c.AlbumID] = "Checking now."
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// pageCSS is HolyArrs' look (app/frontend/src/lib/core/tokens.css and the
// Chip, StatusPill, Badge, Button and SegmentedControl parts, re-read at
// 1.4.5), copied: the page can't load the app's styles or fonts.
//
// Every token reads the --ha-* variables the host's theme kit sets from
// the person's own theme and mode (hooks/page_theme.go, HolyArrs 1.4.0+:
// it sets them in every theme, the default included), so the page wears
// whatever theme is picked, light or dark. The literal after each
// variable is the stock look for a host without the kit (or before the
// kit has run), which follows prefers-color-scheme as before. The kit's
// own rules sit in a zero-weight layer, so these win; its transparent
// html/body and its pressed-control tint are the one place it wins back.
// Corner sizes derive from --ha-radius (the app's --r-card, 12px at the
// default), so a theme with sharper or rounder corners carries over.
const pageCSS = `:root{--font-ui:var(--ha-font,'Geist Variable','Geist',-apple-system,BlinkMacSystemFont,'SF Pro Text',ui-sans-serif,system-ui,'Segoe UI',sans-serif);--font-display:var(--ha-font-title,var(--ha-font,'Geist Variable','Geist',-apple-system,BlinkMacSystemFont,'SF Pro Display',ui-sans-serif,system-ui,sans-serif));` +
	`--surface-1:var(--ha-surface,#fff);--surface-2:var(--ha-surface-2,#f2f2f4);--surface-3:var(--ha-surface-3,#e9e9ec);--bg:var(--ha-bg,#fff);--line:var(--ha-line,rgb(0 0 0/8%));--line-strong:var(--ha-line-strong,rgb(0 0 0/16%));--text:var(--ha-text,#1d1d1f);--text-muted:var(--ha-text-muted,#6e6e73);` +
	`--accent:var(--ha-accent,#e5352b);--accent-fill:var(--ha-accent-fill,#d42d24);--on-accent:var(--ha-on-accent,#fff);--ok:var(--ha-good,#248a3d);--wait:var(--ha-warn,#b25000);--fail:var(--ha-bad,#d70015);--info:var(--ha-info,#0071e3);` +
	`--text-faint:color-mix(in srgb,var(--text-muted) 65%,var(--surface-1));--accent-fill-hover:color-mix(in srgb,var(--accent-fill) 90%,#000);` +
	`--ok-text:color-mix(in srgb,var(--ok) 72%,var(--text));--wait-text:color-mix(in srgb,var(--wait) 72%,var(--text));--fail-text:color-mix(in srgb,var(--fail) 72%,var(--text));--info-text:color-mix(in srgb,var(--info) 72%,var(--text));` +
	`--seg-thumb:color-mix(in srgb,var(--text) 10%,transparent);--r-card:var(--ha-radius,12px);--r-panel:calc(var(--r-card)*1.3333);--r-btn:calc(var(--r-card)*.8333);--r-sm:calc(var(--r-card)*.6667);--r-badge:calc(var(--r-card)*.4167);` +
	`--shadow-card:0 1px 2px rgb(0 0 0/6%),0 4px 12px rgb(0 0 0/6%);--disabled-opacity:.6;color-scheme:light}` +
	`@media (prefers-color-scheme:dark){:root{--surface-1:var(--ha-surface,#161618);--surface-2:var(--ha-surface-2,#1e1e21);--surface-3:var(--ha-surface-3,#2a2a2e);--bg:var(--ha-bg,#0b0b0c);--line:var(--ha-line,rgb(255 255 255/9%));--line-strong:var(--ha-line-strong,rgb(255 255 255/18%));--text:var(--ha-text,#f5f5f7);--text-muted:var(--ha-text-muted,#a1a1a6);` +
	`--accent:var(--ha-accent,#ff453a);--ok:var(--ha-good,#30d158);--wait:var(--ha-warn,#ffb340);--fail:var(--ha-bad,#ff6961);--info:var(--ha-info,#409cff);` +
	`--shadow-card:0 1px 2px rgb(0 0 0/30%),0 4px 12px rgb(0 0 0/28%),0 0 0 1px var(--line);--disabled-opacity:.55;color-scheme:dark}}` +
	`:root[data-ha-mode=dark]{--shadow-card:0 1px 2px rgb(0 0 0/30%),0 4px 12px rgb(0 0 0/28%),0 0 0 1px var(--line);--disabled-opacity:.55;color-scheme:dark}` +
	`:root[data-ha-mode=light]{--shadow-card:0 1px 2px rgb(0 0 0/6%),0 4px 12px rgb(0 0 0/6%);--disabled-opacity:.6;color-scheme:light}` +
	`*{box-sizing:border-box}[hidden]{display:none!important}` +
	`body{margin:0;padding:20px 16px 32px;background:var(--surface-1);color:var(--text);font:400 15px/1.5 var(--font-ui);letter-spacing:-.006em;font-variant-numeric:tabular-nums;-webkit-font-smoothing:antialiased}` +
	`h1,h2,h3,p,ul,dl,dd{margin:0;padding:0}ul{list-style:none}button,input,select{font:inherit;color:inherit}button{background:none;border:0;padding:0;cursor:pointer}` +
	`:focus-visible{outline:none;box-shadow:0 0 0 2px var(--surface-1),0 0 0 4px var(--accent)}` +
	`h1{font:700 28px/1.15 var(--font-display);letter-spacing:-.02em}.sub{margin-top:4px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.stats{display:grid;grid-template-columns:repeat(auto-fit,minmax(140px,1fr));gap:12px;margin:20px 0 8px}` +
	`.stat{display:flex;flex-direction:column;align-items:flex-start;gap:2px;padding:14px 16px;border:1px solid transparent;border-radius:var(--r-card);background:var(--surface-2);text-align:left;transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`button.stat:hover{background:var(--surface-3)}.stat[aria-pressed=true]{box-shadow:inset 0 0 0 2px var(--text)}` +
	`.big{font:700 22px/1.2 var(--font-display);letter-spacing:-.018em}.lbl{display:flex;align-items:center;gap:6px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.dot{width:7px;height:7px;border-radius:50%;background:var(--text-faint);flex:none}.dot.ok{background:var(--ok)}.dot.wait,.pill.wait .dot{background:var(--wait)}.dot.fail,.pill.fail .dot{background:var(--fail)}` +
	`.bar{position:sticky;top:0;z-index:2;display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;margin:0 -16px;padding:12px 16px;background:var(--surface-1);border-bottom:1px solid var(--line)}` +
	`.seg{display:inline-flex;padding:2px;border-radius:var(--r-btn);background:var(--surface-2)}` +
	`.seg button{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:0 14px;border:1px solid transparent;border-radius:var(--r-sm);color:var(--text-muted);font:500 14px/1.15 var(--font-ui)}` +
	`.seg button[aria-checked=true]{background:var(--seg-thumb);color:var(--text);font-weight:600;box-shadow:0 1px 2px rgb(0 0 0/12%),0 0 0 .5px rgb(0 0 0/4%)}` +
	`.n{color:var(--text-muted);font-variant-numeric:tabular-nums}.chip[aria-pressed=true] .n,.seg [aria-checked=true] .n{color:inherit;opacity:.75}` +
	`.search{position:relative;flex:1 1 220px;display:flex;align-items:center;color:var(--text-muted)}.search svg{position:absolute;left:11px;pointer-events:none}` +
	`.q{width:100%;min-height:36px;padding:0 12px 0 34px;border:0;border-radius:var(--r-btn);background:var(--surface-2);color:var(--text)}.q::placeholder{color:var(--text-muted);opacity:1}` +
	`.sort{min-height:36px;padding:0 10px;border:0;border-radius:var(--r-btn);background:var(--surface-2);font:500 14px/1.2 var(--font-ui)}` +
	`.facet{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;margin-top:12px}` +
	`.fl{min-width:76px;color:var(--text-muted);font:600 11px/1.25 var(--font-ui);letter-spacing:.04em;text-transform:uppercase}.chips{display:flex;flex-wrap:wrap;gap:8px}` +
	`.chip{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:0 14px;border:1px solid transparent;border-radius:var(--r-btn);background:var(--surface-2);font:500 14px/1.35 var(--font-ui);transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`.chip:hover{background:var(--surface-3)}.chip[aria-pressed=true]{border-color:color-mix(in srgb,var(--text) 35%,transparent);background:var(--seg-thumb);color:var(--text)}.chip.zero{opacity:.45}` +
	`.showing{margin:16px 0 8px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.clear{margin-left:8px;color:var(--text);text-decoration:underline;text-underline-offset:2px;font-weight:600}` +
	`.list{display:flex;flex-direction:column;gap:12px}` +
	`.row{display:grid;grid-template-columns:minmax(0,1fr) minmax(200px,280px);gap:12px 24px;padding:16px 16px 16px 19px;border-radius:var(--r-panel);background:var(--surface-1);box-shadow:inset 3px 0 0 var(--wait),var(--shadow-card)}` +
	`.row.fail{box-shadow:inset 3px 0 0 var(--fail),var(--shadow-card)}.row.ok{box-shadow:inset 3px 0 0 var(--ok),var(--shadow-card)}.row.actioned{box-shadow:inset 3px 0 0 var(--ok),var(--shadow-card)}.row.actioned .body{opacity:.7}` +
	`.head{display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px}` +
	`.pill{display:inline-flex;align-items:center;gap:6px;height:24px;padding:0 10px 0 8px;border-radius:999px;background:var(--surface-2);font:500 13px/1.35 var(--font-ui);white-space:nowrap}.pill.fail{color:var(--fail-text)}` +
	`h3{min-width:0;font:600 16px/1.35 var(--font-ui);overflow-wrap:anywhere}.by{color:var(--text-muted);font-weight:500}` +
	`.tags{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}` +
	`.tag{display:inline-flex;align-items:center;height:20px;padding:0 6px;border-radius:var(--r-badge);border:1px solid var(--line-strong);color:var(--text-muted);font:600 11px/1.25 var(--font-ui);letter-spacing:.01em;white-space:nowrap}` +
	`.tag.t-pressing{border-color:transparent;background:color-mix(in srgb,var(--info) 14%,transparent);color:var(--info-text)}` +
	`.tag.t-damaged,.tag.t-recording{border-color:transparent;background:color-mix(in srgb,var(--fail) 12%,transparent);color:var(--fail-text)}` +
	`.scores{display:flex;flex-wrap:wrap;align-items:center;gap:4px 20px}.scores.na{color:var(--text-muted)}.ap{color:var(--text-muted);font-weight:500}` +
	`.sc{display:inline-flex;align-items:center;gap:8px;font:500 14px/1.45 var(--font-ui)}.sl{color:var(--text-muted)}.sd{color:var(--text-muted);font-size:13px}` +
	`.meter{width:72px;height:6px;border-radius:3px;background:var(--surface-3);overflow:hidden;flex:none}.meter i{display:block;height:100%;background:var(--text-faint)}` +
	`.b-ok .meter i{background:var(--ok)}.b-wait .meter i{background:var(--wait)}.b-fail .meter i{background:var(--fail)}.sv{min-width:2.2em;font-weight:700}.b-fail .sv{color:var(--fail-text)}.b-wait .sv{color:var(--wait-text)}` +
	`.why{display:grid;gap:4px;margin-top:10px}.why div{display:grid;grid-template-columns:minmax(90px,170px) minmax(0,1fr);gap:2px 12px}` +
	`dt{color:var(--text-muted);font:500 13px/1.45 var(--font-ui)}dd{font:400 14px/1.45 var(--font-ui);overflow-wrap:anywhere}` +
	`.meta{margin-top:10px;color:var(--text-muted);font:500 12px/1.3 var(--font-ui)}` +
	`.act{display:flex;flex-direction:column;gap:8px}.btns{display:flex;flex-direction:column;gap:6px}` +
	`.btn{display:flex;align-items:center;justify-content:center;min-height:32px;padding:5px 12px;border-radius:var(--r-sm);background:var(--surface-2);font:600 13px/1.3 var(--font-ui);text-align:center;overflow-wrap:anywhere;transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`.btn:hover:not(:disabled){background:var(--surface-3)}.btn.primary{background:var(--accent-fill);color:var(--on-accent)}.btn.primary:hover:not(:disabled){background:var(--accent-fill-hover)}` +
	`.btn.plain{background:transparent;box-shadow:inset 0 0 0 1px var(--line-strong)}.btn.plain:hover:not(:disabled){background:var(--surface-2)}` +
	`.btn[data-armed="1"]{background:color-mix(in srgb,var(--wait) 22%,transparent);color:var(--wait-text)}` +
	`.btn:disabled{opacity:var(--disabled-opacity);cursor:not-allowed}.btn.done{opacity:.6;cursor:default}` +
	`.advice,.queued{color:var(--text-muted);font:500 12px/1.35 var(--font-ui)}.queued{color:var(--info-text)}` +
	`.pending-n,.since{margin:6px 0 0;font:500 13px/1.4 var(--font-ui);color:var(--info-text)}.row.pending .tags{opacity:.6}.row.rechecked{box-shadow:inset 0 0 0 2px var(--info-text)}` +
	`.st{display:block;color:var(--text-muted);font:500 12px/1.35 var(--font-ui)}.st:empty{display:none}.st.err{color:var(--fail-text)}.st.ok{color:var(--ok-text)}` +
	`.none{margin-top:24px;padding:32px 16px;border-radius:var(--r-panel);background:var(--surface-2);text-align:center}.none h2{font:600 19px/1.25 var(--font-display)}.none p{margin-top:6px;color:var(--text-muted)}` +
	`.note,.notes p{color:var(--text-muted);font:500 12px/1.4 var(--font-ui)}.notes{display:grid;gap:6px;margin-top:24px;padding-top:16px;border-top:1px solid var(--line)}` +
	`.gate{margin-top:32px}.gate h2{font:600 19px/1.25 var(--font-display)}.gl{display:flex;flex-direction:column;gap:8px;margin-top:12px}` +
	`.gi{padding:12px 16px 12px 19px;border-radius:var(--r-card);background:var(--surface-2);box-shadow:inset 3px 0 0 var(--line-strong)}.gi.ok{box-shadow:inset 3px 0 0 var(--ok)}.gi.wait{box-shadow:inset 3px 0 0 var(--wait)}.gi.fail{box-shadow:inset 3px 0 0 var(--fail)}` +
	`.gi .pill{background:var(--surface-1)}.pill.ok{color:var(--ok-text)}.pill.ok .dot{background:var(--ok)}.gw{margin-top:6px;font:400 14px/1.45 var(--font-ui);overflow-wrap:anywhere}.would{margin-top:6px;color:var(--wait-text);font:500 13px/1.4 var(--font-ui)}` +
	`.gi .act{margin-top:10px}.gi .btns{flex-direction:row;flex-wrap:wrap}.gi .btn{flex:0 1 auto}.gi.actioned{box-shadow:inset 3px 0 0 var(--ok)}` +
	`@media (max-width:720px){.row{grid-template-columns:minmax(0,1fr)}.why div{grid-template-columns:minmax(0,1fr)}.btns{flex-direction:row;flex-wrap:wrap}.btns .btn{flex:1 1 auto}.facet{flex-wrap:nowrap;gap:8px}.fl{min-width:0;flex:none;width:auto}.chips{min-width:0;flex-wrap:nowrap;overflow-x:auto;scrollbar-width:none;margin-right:-16px;padding-right:16px}.chips::-webkit-scrollbar{display:none}.chip{flex:none}}` +
	`@media (pointer:coarse){.chip,.seg button,.btn{min-height:44px}}` +
	`@media (prefers-reduced-motion:reduce){*{transition:none!important}}` +
	`@media (forced-colors:active){.row,.stat,.chip{border:1px solid CanvasText}}`
