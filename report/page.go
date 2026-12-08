package report

import (
	"bytes"
	"cmp"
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

// findings is every fail and unsure album (give-ups left out), with the
// counts of every result.
func findings(d state.Data) (out []state.Album, n map[string]int) {
	n = map[string]int{}
	for id, a := range d.Albums {
		if a.GaveUp {
			continue
		}
		n[a.Result]++
		if a.Result == "fail" || a.Result == "unsure" {
			out = append(out, state.Album{ID: id, AlbumRecord: a})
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
	if len(fs) == 0 {
		return holyarrs.Card{Title: "Music checks", Rows: []holyarrs.CardRow{{
			Text: fmt.Sprintf("All %s checked look right", albums(total)), Link: pageLink,
		}}}
	}
	rows := []holyarrs.CardRow{{
		Text: fmt.Sprintf("%s to look at: %s unsure, %s failed", num(len(fs)), num(n["unsure"]), num(n["fail"])),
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

// pageMax caps the rows on the page; HolyArrs takes up to 16 MiB a file.
const pageMax = 5000

// Page is the findings page: every fail and unsure album as a card, quick
// fixes first, with filters by result, problem and next step and a search
// by name, all run by the page's own script (it has no network). Every
// library string is escaped. Its look follows HolyArrs' own (tokens.css at
// 1.3.17): the frame can't read the app's theme, so it follows the
// system's light or dark.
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

	if len(fs) == 0 {
		b.WriteString(`<div class="none"><h2>Nothing to look at</h2><p>Every album checked so far passed, or could not be checked at all.</p></div>`)
	} else {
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
			`<select class="sort" aria-label="Order"><option value="suggested">Quick fixes first</option><option value="newest">Newest first</option><option value="artist">Artist A to Z</option></select></div>`)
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
		shown := min(len(fs), pageMax)
		fmt.Fprintf(&b, `<p class="showing" aria-live="polite"><span class="shown">%d</span> of %d shown <button type="button" class="clear" data-filter="clear" hidden>Clear filters</button></p>`, shown, shown)

		// The findings.
		b.WriteString(`<div class="list">`)
		for _, a := range fs[:min(len(fs), pageMax)] {
			row(&b, a, pend[a.ID])
		}
		b.WriteString(`</div><div class="none empty" hidden><h2>No matches</h2><p>No album fits these filters. <button type="button" class="clear" data-filter="clear">Clear filters</button></p></div>`)
		if len(fs) > pageMax {
			fmt.Fprintf(&b, `<p class="note">%d more not shown.</p>`, len(fs)-pageMax)
		}
	}
	gateSection(&b, d)
	b.WriteString(`<footer class="notes"><p>Unsure albums are never messaged. Identity is not checked for M4A, Opus and APE files (no decoder in the sandbox).</p>` +
		`<p>The buttons act in HolyArrs through the plugin and need your own permission too; nothing happens until you press one. ` +
		`The buttons that change what HolyArrs picks ask for a second press, and the search never grabs. While a re-check is pending the page updates itself every 30 seconds, for up to 9 minutes after it was opened.</p></footer>`)
	b.WriteString("<script>" + pageScript + "</script></body></html>")
	return b.Bytes()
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

// row writes one finding's card.
// pending is "" or why its fix buttons are held back (see pendingOf).
func row(b *bytes.Buffer, a state.Album, pending string) {
	tags := ProblemsOf(a)
	step := StepOf(a)
	artist, name := a.Artist, a.Name
	if artist == "" {
		artist = fmt.Sprintf("Artist %d", a.ArtistID)
	}
	if name == "" {
		name = fmt.Sprintf("Album %d", a.ID)
	}
	tone := "wait"
	if a.Result == "fail" {
		tone = "fail"
	}
	pc, pa := "", ""
	if pending != "" {
		pc, pa = " pending", ` data-pending="1"`
	}
	fmt.Fprintf(b, `<article class="row %s%s" data-album="%d" data-result="%s" data-tags="%s" data-step="%s" data-when="%d" data-name="%s"%s>`,
		tone, pc, a.ID, html.EscapeString(a.Result), strings.Join(tags, " "), step, a.CheckedAt.Unix(),
		html.EscapeString(strings.ToLower(artist+" – "+name)), pa)
	fmt.Fprintf(b, `<div class="body"><div class="head"><span class="pill %s"><span class="dot"></span>%s</span><h3><span class="album">%s</span> <span class="by">%s</span></h3></div>`,
		tone, resultWord(a.Result), html.EscapeString(name), html.EscapeString(artist))
	b.WriteString(`<ul class="tags">`)
	for _, t := range tags {
		fmt.Fprintf(b, `<li class="tag t-%s">%s</li>`, t, html.EscapeString(problemLabel(t)))
	}
	b.WriteString(`</ul>`)
	if parts := splitWhy(a.Why); len(parts) > 0 {
		b.WriteString(`<dl class="why">`)
		for _, p := range parts {
			fmt.Fprintf(b, `<div><dt>%s</dt><dd>%s</dd></div>`, html.EscapeString(p.Label), html.EscapeString(p.Text))
		}
		b.WriteString(`</dl>`)
	}
	meta := []string{reasonLabel(a.Reason), "checked " + a.CheckedAt.Format("2 Jan 15:04")}
	if n := folderNote(a); n != "" {
		meta = append(meta, n)
	}
	fmt.Fprintf(b, `<p class="meta">%s</p></div>`, html.EscapeString(strings.Join(meta, " · ")))
	b.WriteString(actionsCell(a, pending))
	b.WriteString(`</article>`)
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

// actionsCell is a finding's actions: its recommended steps as buttons in
// order (a one-press pressing fix stands out), the data the script needs,
// and a status line. A pending card shows why instead of buttons.
func actionsCell(a state.Album, pending string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="act" data-album="%d" data-artist="%d"`, a.ID, a.ArtistID)
	if a.PressingID > 0 {
		fmt.Fprintf(&b, ` data-pressing="%d"`, a.PressingID)
	}
	fmt.Fprintf(&b, ` data-why="%s">`, html.EscapeString(why(a)))
	if as := Recommend(a); len(as) > 0 && pending == "" {
		b.WriteString(`<div class="btns">`)
		for _, x := range as {
			cls := "btn"
			switch x.Kind {
			case ActPressing, ActTurnDown:
				cls += " primary"
			case ActRecheck:
				cls += " plain"
			}
			confirm := ""
			if x.Confirm {
				confirm = ` data-confirm="1"`
			}
			// The pressing's label is on the "Fits another pressing" line
			// beside the button; on the button it wrapped to three lines.
			label, title := x.Label, ""
			if x.Kind == ActPressing {
				label, title = "Use this pressing", fmt.Sprintf(` title="%s"`, html.EscapeString(x.Label))
			}
			fmt.Fprintf(&b, `<button type="button" class="%s" data-act="%s"%s%s>%s</button>`, cls, x.Kind, confirm, title, html.EscapeString(label))
		}
		b.WriteString(`</div>`)
	}
	if s := Advice(a); s != "" {
		fmt.Fprintf(&b, `<p class="advice">%s</p>`, html.EscapeString(s))
	}
	if pending != "" {
		fmt.Fprintf(&b, `<p class="queued">%s</p>`, html.EscapeString(pending))
	}
	b.WriteString(`<span class="st" role="status"></span></div>`)
	return b.String()
}

// pageCSS is HolyArrs' look (app/frontend/src/lib/core/tokens.css and the
// Chip, StatusPill, Badge, Button and SegmentedControl parts at 1.3.17),
// copied: the page can't load the app's styles or fonts.
const pageCSS = `:root{--font-ui:'Geist Variable','Geist',-apple-system,BlinkMacSystemFont,'SF Pro Text',ui-sans-serif,system-ui,'Segoe UI',sans-serif;--font-display:'Geist Variable','Geist',-apple-system,BlinkMacSystemFont,'SF Pro Display',ui-sans-serif,system-ui,sans-serif;` +
	`--surface-1:#fff;--surface-2:#f2f2f4;--surface-3:#e9e9ec;--bg:#fff;--line:rgb(0 0 0/8%);--line-strong:rgb(0 0 0/16%);--text:#1d1d1f;--text-muted:#6e6e73;--text-faint:#8e8e93;` +
	`--accent:#e5352b;--accent-fill:#d42d24;--accent-fill-hover:#c42a21;--ok:#248a3d;--wait:#b25000;--fail:#d70015;--info:#0071e3;--ok-text:#1a6e2e;--wait-text:#8f4000;--fail-text:#b3000f;--info-text:#0068d1;` +
	`--seg-thumb:#fff;--shadow-card:0 1px 2px rgb(0 0 0/6%),0 4px 12px rgb(0 0 0/6%);--disabled-opacity:.6;color-scheme:light}` +
	`@media (prefers-color-scheme:dark){:root{--surface-1:#161618;--surface-2:#1e1e21;--surface-3:#2a2a2e;--bg:#0b0b0c;--line:rgb(255 255 255/9%);--line-strong:rgb(255 255 255/18%);--text:#f5f5f7;--text-muted:#a1a1a6;--text-faint:#7c7c80;` +
	`--accent:#ff453a;--ok:#30d158;--wait:#ffb340;--fail:#ff6961;--info:#409cff;--ok-text:#30d158;--wait-text:#ffb340;--fail-text:#ff6961;--info-text:#409cff;--seg-thumb:#5a5a5f;` +
	`--shadow-card:0 1px 2px rgb(0 0 0/30%),0 4px 12px rgb(0 0 0/28%),0 0 0 1px var(--line);--disabled-opacity:.55;color-scheme:dark}}` +
	`*{box-sizing:border-box}[hidden]{display:none!important}` +
	`body{margin:0;padding:20px 16px 32px;background:var(--surface-1);color:var(--text);font:400 15px/1.5 var(--font-ui);letter-spacing:-.006em;font-variant-numeric:tabular-nums;-webkit-font-smoothing:antialiased}` +
	`h1,h2,h3,p,ul,dl,dd{margin:0;padding:0}ul{list-style:none}button,input,select{font:inherit;color:inherit}button{background:none;border:0;padding:0;cursor:pointer}` +
	`:focus-visible{outline:none;box-shadow:0 0 0 2px var(--surface-1),0 0 0 4px var(--accent)}` +
	`h1{font:700 28px/1.15 var(--font-display);letter-spacing:-.02em}.sub{margin-top:4px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.stats{display:grid;grid-template-columns:repeat(auto-fit,minmax(140px,1fr));gap:12px;margin:20px 0 8px}` +
	`.stat{display:flex;flex-direction:column;align-items:flex-start;gap:2px;padding:14px 16px;border-radius:12px;background:var(--surface-2);text-align:left;transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`button.stat:hover{background:var(--surface-3)}.stat[aria-pressed=true]{box-shadow:inset 0 0 0 2px var(--text)}` +
	`.big{font:700 22px/1.2 var(--font-display);letter-spacing:-.018em}.lbl{display:flex;align-items:center;gap:6px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.dot{width:7px;height:7px;border-radius:50%;background:var(--text-faint);flex:none}.dot.ok{background:var(--ok)}.dot.wait,.pill.wait .dot{background:var(--wait)}.dot.fail,.pill.fail .dot{background:var(--fail)}` +
	`.bar{position:sticky;top:0;z-index:2;display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;margin:0 -16px;padding:12px 16px;background:var(--surface-1);border-bottom:1px solid var(--line)}` +
	`.seg{display:inline-flex;padding:2px;border-radius:10px;background:var(--surface-2)}` +
	`.seg button{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:0 14px;border-radius:8px;color:var(--text-muted);font:500 14px/1.15 var(--font-ui)}` +
	`.seg button[aria-checked=true]{background:var(--seg-thumb);color:var(--text);font-weight:600;box-shadow:0 1px 2px rgb(0 0 0/12%),0 0 0 .5px rgb(0 0 0/4%)}` +
	`.n{color:var(--text-muted);font-variant-numeric:tabular-nums}.chip[aria-pressed=true] .n,.seg [aria-checked=true] .n{color:inherit;opacity:.75}` +
	`.search{position:relative;flex:1 1 220px;display:flex;align-items:center;color:var(--text-muted)}.search svg{position:absolute;left:11px;pointer-events:none}` +
	`.q{width:100%;min-height:36px;padding:0 12px 0 34px;border:0;border-radius:10px;background:var(--surface-2);color:var(--text)}.q::placeholder{color:var(--text-muted);opacity:1}` +
	`.sort{min-height:36px;padding:0 10px;border:0;border-radius:10px;background:var(--surface-2);font:500 14px/1.2 var(--font-ui)}` +
	`.facet{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;margin-top:12px}` +
	`.fl{min-width:76px;color:var(--text-muted);font:600 11px/1.25 var(--font-ui);letter-spacing:.04em;text-transform:uppercase}.chips{display:flex;flex-wrap:wrap;gap:8px}` +
	`.chip{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:0 14px;border-radius:999px;background:var(--surface-2);font:500 14px/1.35 var(--font-ui);transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`.chip:hover{background:var(--surface-3)}.chip[aria-pressed=true]{background:var(--text);color:var(--bg)}.chip.zero{opacity:.45}` +
	`.showing{margin:16px 0 8px;color:var(--text-muted);font:500 13px/1.35 var(--font-ui)}` +
	`.clear{margin-left:8px;color:var(--text);text-decoration:underline;text-underline-offset:2px;font-weight:600}` +
	`.list{display:flex;flex-direction:column;gap:12px}` +
	`.row{display:grid;grid-template-columns:minmax(0,1fr) minmax(200px,280px);gap:12px 24px;padding:16px 16px 16px 19px;border-radius:16px;background:var(--surface-1);box-shadow:inset 3px 0 0 var(--wait),var(--shadow-card)}` +
	`.row.fail{box-shadow:inset 3px 0 0 var(--fail),var(--shadow-card)}.row.actioned{box-shadow:inset 3px 0 0 var(--ok),var(--shadow-card)}.row.actioned .body{opacity:.7}` +
	`.head{display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px}` +
	`.pill{display:inline-flex;align-items:center;gap:6px;height:24px;padding:0 10px 0 8px;border-radius:999px;background:var(--surface-2);font:500 13px/1.35 var(--font-ui);white-space:nowrap}.pill.fail{color:var(--fail-text)}` +
	`h3{min-width:0;font:600 16px/1.35 var(--font-ui);overflow-wrap:anywhere}.by{color:var(--text-muted);font-weight:500}` +
	`.tags{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}` +
	`.tag{display:inline-flex;align-items:center;height:20px;padding:0 6px;border-radius:5px;border:1px solid var(--line-strong);color:var(--text-muted);font:600 11px/1.25 var(--font-ui);letter-spacing:.01em;white-space:nowrap}` +
	`.tag.t-pressing{border-color:transparent;background:color-mix(in srgb,var(--info) 14%,transparent);color:var(--info-text)}` +
	`.tag.t-damaged,.tag.t-recording{border-color:transparent;background:color-mix(in srgb,var(--fail) 12%,transparent);color:var(--fail-text)}` +
	`.why{display:grid;gap:4px;margin-top:10px}.why div{display:grid;grid-template-columns:minmax(90px,170px) minmax(0,1fr);gap:2px 12px}` +
	`dt{color:var(--text-muted);font:500 13px/1.45 var(--font-ui)}dd{font:400 14px/1.45 var(--font-ui);overflow-wrap:anywhere}` +
	`.meta{margin-top:10px;color:var(--text-muted);font:500 12px/1.3 var(--font-ui)}` +
	`.act{display:flex;flex-direction:column;gap:8px}.btns{display:flex;flex-direction:column;gap:6px}` +
	`.btn{display:flex;align-items:center;justify-content:center;min-height:32px;padding:5px 12px;border-radius:8px;background:var(--surface-2);font:600 13px/1.3 var(--font-ui);text-align:center;overflow-wrap:anywhere;transition:background .15s cubic-bezier(.22,1,.36,1)}` +
	`.btn:hover:not(:disabled){background:var(--surface-3)}.btn.primary{background:var(--accent-fill);color:#fff}.btn.primary:hover:not(:disabled){background:var(--accent-fill-hover)}` +
	`.btn.plain{background:transparent;box-shadow:inset 0 0 0 1px var(--line-strong)}.btn.plain:hover:not(:disabled){background:var(--surface-2)}` +
	`.btn[data-armed="1"]{background:color-mix(in srgb,var(--wait) 22%,transparent);color:var(--wait-text)}` +
	`.btn:disabled{opacity:var(--disabled-opacity);cursor:not-allowed}.btn.done{opacity:.6;cursor:default}` +
	`.advice,.queued{color:var(--text-muted);font:500 12px/1.35 var(--font-ui)}.queued{color:var(--info-text)}` +
	`.pending-n,.since{margin:6px 0 0;font:500 13px/1.4 var(--font-ui);color:var(--info-text)}.row.pending .tags{opacity:.6}.row.rechecked{box-shadow:inset 0 0 0 2px var(--info-text)}` +
	`.st{display:block;color:var(--text-muted);font:500 12px/1.35 var(--font-ui)}.st:empty{display:none}.st.err{color:var(--fail-text)}.st.ok{color:var(--ok-text)}` +
	`.none{margin-top:24px;padding:32px 16px;border-radius:16px;background:var(--surface-2);text-align:center}.none h2{font:600 19px/1.25 var(--font-display)}.none p{margin-top:6px;color:var(--text-muted)}` +
	`.note,.notes p{color:var(--text-muted);font:500 12px/1.4 var(--font-ui)}.notes{display:grid;gap:6px;margin-top:24px;padding-top:16px;border-top:1px solid var(--line)}` +
	`.gate{margin-top:32px}.gate h2{font:600 19px/1.25 var(--font-display)}.gl{display:flex;flex-direction:column;gap:8px;margin-top:12px}` +
	`.gi{padding:12px 16px 12px 19px;border-radius:12px;background:var(--surface-2);box-shadow:inset 3px 0 0 var(--line-strong)}.gi.ok{box-shadow:inset 3px 0 0 var(--ok)}.gi.wait{box-shadow:inset 3px 0 0 var(--wait)}.gi.fail{box-shadow:inset 3px 0 0 var(--fail)}` +
	`.gi .pill{background:var(--surface-1)}.pill.ok{color:var(--ok-text)}.pill.ok .dot{background:var(--ok)}.gw{margin-top:6px;font:400 14px/1.45 var(--font-ui);overflow-wrap:anywhere}.would{margin-top:6px;color:var(--wait-text);font:500 13px/1.4 var(--font-ui)}` +
	`.gi .act{margin-top:10px}.gi .btns{flex-direction:row;flex-wrap:wrap}.gi .btn{flex:0 1 auto}.gi.actioned{box-shadow:inset 3px 0 0 var(--ok)}` +
	`@media (max-width:720px){.row{grid-template-columns:minmax(0,1fr)}.why div{grid-template-columns:minmax(0,1fr)}.btns{flex-direction:row;flex-wrap:wrap}.btns .btn{flex:1 1 auto}.facet{flex-wrap:nowrap;gap:8px}.fl{min-width:0;flex:none;width:auto}.chips{min-width:0;flex-wrap:nowrap;overflow-x:auto;scrollbar-width:none;margin-right:-16px;padding-right:16px}.chips::-webkit-scrollbar{display:none}.chip{flex:none}}` +
	`@media (pointer:coarse){.chip,.seg button,.btn{min-height:44px}}` +
	`@media (prefers-reduced-motion:reduce){*{transition:none!important}}` +
	`@media (forced-colors:active){.row,.stat,.chip{border:1px solid CanvasText}}`
