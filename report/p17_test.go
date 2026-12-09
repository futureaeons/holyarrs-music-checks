package report

// 0.17.0: the findings page carries every finding. The cards are built by
// the page's script from one compact data object (strings that repeat are
// written once), so a library with thousands of findings still fits the
// 1 MiB HolyArrs takes for a page answer, and the filters and orders cover
// every finding. Only when even that overflows are the last ones (in Quick
// fixes first order) left out, and counted.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// actView is one button as the page data describes it.
type actView struct {
	Kind, Class, Label, Title string
	Confirm                   bool
}

// cardView is one finding as the page data describes it, interned strings
// resolved.
type cardView struct {
	ID, ArtistID            int64
	Result, Name, Artist    string
	Tags                    []string
	Step                    string
	When                    int64
	Reason, Checked, Folder string
	Score                   []int // album, files (-1 none), damaged, checked, exact (1/0); nil = no score
	NoScore                 string
	Parts                   [][2]string
	Acts                    []actView
	Advice, Pending, Why    string
	Pressing                int64
}

type pageView struct {
	Cards   []cardView
	More    int
	Strings []string
	Words   map[string]string
	Labels  map[string]string
	Data    string // the raw JSON
}

// readPage decodes the data the page's script builds its cards from: the
// argument of the one script's function, (function (D) {...})(<data>);
func readPage(t *testing.T, page []byte) pageView {
	t.Helper()
	p := string(page)
	start := strings.Index(p, "<script>"+pageScript+"(")
	if start < 0 {
		t.Fatalf("no page data after the script")
	}
	rest := p[start+len("<script>"+pageScript+"("):]
	end := strings.LastIndex(rest, ");</script>")
	if end < 0 {
		t.Fatal("page data not closed")
	}
	raw := rest[:end]
	var d struct {
		S    []string            `json:"s"`
		A    [][][]any           `json:"a"`
		C    [][]json.RawMessage `json:"c"`
		W    map[string]string   `json:"w"`
		T    map[string]string   `json:"t"`
		More int                 `json:"more"`
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("page data: %v", err)
	}
	if len(d.S) == 0 || d.S[0] != "" {
		t.Fatalf("strings must start with \"\": %q", d.S[:min(3, len(d.S))])
	}
	used := map[int]bool{0: true}
	str := func(m json.RawMessage) string {
		var i int
		if err := json.Unmarshal(m, &i); err != nil || i < 0 || i >= len(d.S) {
			t.Fatalf("string index %s", m)
		}
		used[i] = true
		return d.S[i]
	}
	num := func(m json.RawMessage) int64 {
		var n int64
		if err := json.Unmarshal(m, &n); err != nil {
			t.Fatalf("number %s", m)
		}
		return n
	}
	text := func(m json.RawMessage) string {
		var s string
		if err := json.Unmarshal(m, &s); err != nil {
			t.Fatalf("text %s", m)
		}
		return s
	}
	v := pageView{More: d.More, Strings: d.S, Words: d.W, Labels: d.T, Data: raw}
	usedActs := map[int]bool{0: true}
	for _, c := range d.C {
		if len(c) != 18 {
			t.Fatalf("card has %d fields, want 18: %s", len(c), c)
		}
		cv := cardView{
			ID: num(c[0]), ArtistID: num(c[1]), Result: str(c[2]), Name: text(c[3]), Artist: str(c[4]),
			Tags: strings.Fields(str(c[5])), Step: str(c[6]), When: num(c[7]),
			Reason: str(c[8]), Checked: text(c[9]), Folder: str(c[10]),
			Advice: str(c[14]), Pending: str(c[15]), Pressing: num(c[16]), Why: text(c[17]),
		}
		var sc []int
		if json.Unmarshal(c[11], &sc) == nil && sc != nil {
			if len(sc) != 5 {
				t.Fatalf("score %s", c[11])
			}
			cv.Score = sc
		} else {
			cv.NoScore = str(c[11])
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(c[12], &parts); err != nil || len(parts)%2 != 0 {
			t.Fatalf("parts %s", c[12])
		}
		for i := 0; i < len(parts); i += 2 {
			cv.Parts = append(cv.Parts, [2]string{str(parts[i]), text(parts[i+1])})
		}
		ai := num(c[13])
		if ai < 0 || int(ai) >= len(d.A) {
			t.Fatalf("action list %d of %d", ai, len(d.A))
		}
		usedActs[int(ai)] = true
		for _, x := range d.A[ai] {
			if len(x) != 5 {
				t.Fatalf("action %v", x)
			}
			cv.Acts = append(cv.Acts, actView{Kind: x[0].(string), Class: x[1].(string), Label: x[2].(string), Title: x[3].(string), Confirm: x[4].(float64) == 1})
		}
		v.Cards = append(v.Cards, cv)
	}
	// Nothing in the data that no card uses (a card that didn't fit takes
	// its new strings back out).
	for i := range d.S {
		if !used[i] {
			t.Fatalf("string %d %q used by no card", i, d.S[i])
		}
	}
	for i := range d.A {
		if !usedActs[i] {
			t.Fatalf("button list %d used by no card", i)
		}
	}
	return v
}

func (v pageView) card(t *testing.T, id int64) cardView {
	t.Helper()
	for _, c := range v.Cards {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no card for album %d", id)
	return cardView{}
}

func (v pageView) order() []int64 {
	var out []int64
	for _, c := range v.Cards {
		out = append(out, c.ID)
	}
	return out
}

// bigLibrary is n findings shaped like the live ones (why ~100 bytes,
// artists with several albums each).
func bigLibrary(n int, now time.Time) state.Data {
	d := state.Data{Albums: map[int64]state.AlbumRecord{}}
	for i := int64(1); i <= int64(n); i++ {
		r := state.AlbumRecord{ArtistID: 1000 + i/8, Artist: fmt.Sprintf("Artist Number %d", i/8), Name: fmt.Sprintf("Some Album Title %d", i),
			Result: "fail", LookOnly: true, Reason: state.ReasonSweep, CheckedAt: now.Add(-time.Duration(i) * time.Minute),
			Why:   fmt.Sprintf("files: 1 of 12 files damaged, %02d - Track name here.flac: damaged frame after 1:%02d; shape: 1 of 12 tracks has the wrong length", i%12+1, i%60),
			Score: &musiccheck.Score{Tracks: 12, Checked: 12, Damaged: 1, Loss: 1}}
		if i%9 == 0 {
			r.Result, r.Why, r.Score = "unsure", "files: couldn't find the files", nil
		}
		d.Albums[i] = r
	}
	return d
}

// Every finding goes on the page, a big library too, under HolyArrs' cap.
// (Measured: ~210 bytes a finding beside ~100 KB of fonts, styles and
// script, so about 3,000 findings fit; past that the last are left out.)
func TestPageCarriesEveryFinding(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, n := range []int{534, 2500} {
		page := Page(bigLibrary(n, now), now)
		if len(page) > pageBytesMax {
			t.Fatalf("%d findings: page %d bytes, cap %d", n, len(page), pageBytesMax)
		}
		if enc := base64.StdEncoding.EncodedLen(len(page)) + 512; enc > 1<<20 {
			t.Fatalf("%d findings: answer %d bytes, HolyArrs takes 1 MiB", n, enc)
		}
		v := readPage(t, page)
		if len(v.Cards) != n || v.More != 0 {
			t.Fatalf("%d findings: %d cards, %d more", n, len(v.Cards), v.More)
		}
		p := string(page)
		if strings.Contains(p, "more not shown") {
			t.Fatalf("%d findings: note shown with every finding on the page", n)
		}
		if want := fmt.Sprintf(`<span class="shown">%d</span> of %d shown`, n, n); !strings.Contains(p, want) {
			t.Fatalf("%d findings: page lacks %q", n, want)
		}
		t.Logf("%d findings: %d bytes (%.0f per finding)", n, len(page), float64(len(page))/float64(n))
	}
}

// If even the compact data overflows, the page still fits: the last
// findings in Quick fixes first order are left out and counted.
func TestPageOverflowLeavesTheLastOut(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	d := state.Data{Albums: map[int64]state.AlbumRecord{}}
	long := strings.Repeat("x", 300)
	const n = 3000
	for i := int64(1); i <= n; i++ {
		d.Albums[i] = state.AlbumRecord{ArtistID: i, Artist: fmt.Sprintf("Artist %d %s", i, long), Name: fmt.Sprintf("Album %d %s", i, long), Result: "fail", CheckedAt: now.Add(-time.Duration(i) * time.Second),
			Why: fmt.Sprintf("files: 1 of 10 files damaged, 01 - %d %s.flac: damaged frame after 12.3s; shape: 1 of 10 tracks has the wrong length, track 1-03 1:00, expected 4:00", i, long)}
	}
	page := Page(d, now)
	if len(page) > pageBytesMax {
		t.Fatalf("page %d bytes, cap %d", len(page), pageBytesMax)
	}
	v := readPage(t, page)
	if len(v.Cards) == 0 || len(v.Cards) >= n || len(v.Cards)+v.More != n {
		t.Fatalf("%d cards + %d more, want %d", len(v.Cards), v.More, n)
	}
	// the ones kept are the first in order (newest first here)
	for i, c := range v.Cards {
		if c.ID != int64(i+1) {
			t.Fatalf("card %d is album %d", i, c.ID)
		}
	}
	p := string(page)
	if want := fmt.Sprintf(`%s more not shown`, num(v.More)); !strings.Contains(p, want) {
		t.Errorf("page lacks %q", want)
	}
	if want := fmt.Sprintf(`<span class="shown">%d</span> of %d shown`, len(v.Cards), len(v.Cards)); !strings.Contains(p, want) {
		t.Errorf("page lacks %q", want)
	}
	if !strings.HasSuffix(p, ");</script></body></html>") || !strings.Contains(p, `<footer class="notes">`) {
		t.Error("page cut off: no footer or script")
	}
	// the page with nearly the whole budget used is still well formed data
	if !json.Valid([]byte(v.Data)) {
		t.Error("data not valid JSON")
	}
}

// What each card carries: the same facts the server-rendered cards had.
func TestPageCards(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	v := readPage(t, Page(pageData(now), now))
	if got := v.order(); !slices.Equal(got, []int64{3, 1, 2, 4}) {
		t.Fatalf("order %v (quick fix, fails newest first, pending last)", got)
	}
	c1 := v.card(t, 1)
	if c1.Result != "fail" || c1.Name != `<script>alert(1)</script>` || c1.Artist != `Lab "Lanterns" <i>` || c1.ArtistID != 42 ||
		!slices.Equal(c1.Tags, []string{"damaged"}) || c1.Step != StepReplace || c1.When != now.Unix() ||
		c1.Reason != "imported" || c1.Checked != "1 Dec 12:00" || c1.Folder != "" {
		t.Fatalf("card 1: %+v", c1)
	}
	if !slices.Equal(c1.Score, []int{16, 66, 1, 3, 1}) {
		t.Fatalf("card 1 score %v", c1.Score)
	}
	if len(c1.Parts) != 1 || c1.Parts[0] != [2]string{"Files", `1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s`} {
		t.Fatalf("card 1 parts %v", c1.Parts)
	}
	want1 := []actView{
		{ActTurnDown, "btn primary", "Turn down and search", "", true},
		{ActRescan, "btn", "Rescan and re-check", "", false},
		{ActRecheck, "btn plain", "Re-check", "", false},
	}
	if !slices.Equal(c1.Acts, want1) {
		t.Fatalf("card 1 acts %+v", c1.Acts)
	}
	if c1.Advice != turnDownNote || c1.Why != `files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s` || c1.Pending != "" {
		t.Fatalf("card 1 advice/why %+v", c1)
	}

	c2 := v.card(t, 2)
	if c2.Step != StepSource || c2.Folder != "look-only folder" || c2.Reason != "library sweep" || !slices.Equal(c2.Score, []int{55, 55, 4, 9, 1}) ||
		!strings.Contains(c2.Advice, "look-only folder") || c2.Why != "" || !slices.Equal(c2.Tags, []string{"length"}) {
		t.Fatalf("card 2: %+v", c2)
	}
	if len(c2.Acts) != 2 || c2.Acts[0].Kind != ActRescan || c2.Acts[1].Kind != ActRecheck {
		t.Fatalf("card 2 acts %+v", c2.Acts)
	}

	c3 := v.card(t, 3)
	if c3.Pressing != 19002 || c3.Step != StepPressing || c3.Folder != "folder not checked yet" || c3.Advice != "" || c3.Why != "" {
		t.Fatalf("card 3: %+v", c3)
	}
	if p := c3.Acts[0]; p.Kind != ActPressing || p.Class != "btn primary" || p.Label != "Use this pressing" || !p.Confirm ||
		p.Title != `Use pressing: Small Hours (2025, XW, "Deluxe" <b>, 3 tracks)` {
		t.Fatalf("card 3 pressing button %+v", p)
	}
	if len(c3.Parts) != 1 || c3.Parts[0][0] != "Fits another pressing" {
		t.Fatalf("card 3 parts %v", c3.Parts)
	}

	c4 := v.card(t, 4)
	if c4.Pending != "Re-check queued." || len(c4.Acts) != 0 || c4.Score != nil || c4.NoScore != "none: the files weren't found" ||
		c4.Step != StepRescan || !slices.Equal(c4.Tags, []string{"notfound"}) {
		t.Fatalf("card 4: %+v", c4)
	}
	if v.Words["fail"] != "Failed" || v.Words["unsure"] != "Unsure" || v.Labels["damaged"] != "Damaged files" || v.Labels["notfound"] != "Files not found" {
		t.Fatalf("words %v labels %v", v.Words, v.Labels)
	}
	// nothing from the library reaches the page unescaped
	page := string(Page(pageData(now), now))
	for _, bad := range []string{"<script>alert", "<b>", "<i>", "</"} {
		if strings.Contains(v.Data, bad) {
			t.Fatalf("raw %q in the page data", bad)
		}
		if bad != "</" && strings.Contains(page, bad) {
			t.Fatalf("unescaped %q in page", bad)
		}
	}
	if n := strings.Count(page, "<script>"); n != 1 || strings.Count(page, "</script>") != 1 {
		t.Fatalf("want our one script, got %d", n)
	}
}

// A string that repeats goes in the page once: an artist's name, the
// look-only advice, a button list.
func TestPageInternsRepeats(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	v := readPage(t, Page(bigLibrary(400, now), now))
	if n := strings.Count(v.Data, `"Artist Number 7"`); n != 1 {
		t.Fatalf("artist written %d times", n)
	}
	if n := strings.Count(v.Data, "look-only folder): fix them"); n != 1 {
		t.Fatalf("advice written %d times", n)
	}
	if n := strings.Count(v.Data, "Rescan and re-check"); n != 1 {
		t.Fatalf("button list written %d times", n)
	}
	seen := map[string]bool{}
	for _, s := range v.Strings {
		if seen[s] {
			t.Fatalf("string %q twice", s)
		}
		seen[s] = true
	}
}

// The script builds the cards with text only: library strings never pass
// through an HTML parser.
func TestPageScriptBuildsWithTextOnly(t *testing.T) {
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "</"} {
		if strings.Contains(pageScript, bad) {
			t.Fatalf("page script uses %q", bad)
		}
	}
}

// No findings: the page still hands the script valid (empty) data.
func TestPageDataWithNoFindings(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	v := readPage(t, Page(state.Data{Albums: map[int64]state.AlbumRecord{1: {Result: "pass", CheckedAt: now}}}, now))
	if len(v.Cards) != 0 || v.More != 0 {
		t.Fatalf("%+v", v)
	}
}
