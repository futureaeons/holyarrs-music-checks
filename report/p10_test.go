package report

// Package 10: recommended actions on the findings page and the buttons'
// script (PLAN §7.2).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

func kinds(as []Action) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Kind)
	}
	return out
}

func TestRecommend(t *testing.T) {
	pressing := state.AlbumRecord{Result: "unsure", PressingID: 19002, PressingLabel: "Small Hours (2025, XW, Digital Media, 3 tracks)", Why: "files fit another pressing: ..."}
	for _, tc := range []struct {
		name   string
		rec    state.AlbumRecord
		want   []string
		advice bool
	}{
		{"pass", state.AlbumRecord{Result: "pass"}, nil, false},
		{"unknown", state.AlbumRecord{Result: "unknown"}, nil, false},
		{"fail, writable", state.AlbumRecord{Result: "fail", Writable: true, Why: "files: 1 of 3 damaged"}, []string{ActTurnDown, ActRescan, ActRecheck}, true},
		{"fail, look-only", state.AlbumRecord{Result: "fail", LookOnly: true, Why: "files: 1 of 3 damaged"}, []string{ActRescan, ActRecheck}, true},
		{"fail, folder not known", state.AlbumRecord{Result: "fail", Why: "files: 1 of 3 damaged"}, []string{ActRescan, ActRecheck}, true},
		{"unsure, other pressing", pressing, []string{ActPressing, ActRescan, ActRecheck}, false},
		{"fail, other pressing, writable", func() state.AlbumRecord { r := pressing; r.Result, r.Writable = "fail", true; return r }(), []string{ActPressing, ActRescan, ActRecheck}, false},
		{"unsure, not found", state.AlbumRecord{Result: "unsure", Why: "files: couldn't find the files"}, []string{ActRescan, ActRecheck}, false},
		{"unsure, writable", state.AlbumRecord{Result: "unsure", Writable: true, Why: "shape: boundary between tracks 2 and 3 moved"}, []string{ActRescan, ActRecheck}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := state.Album{ID: 9001, AlbumRecord: tc.rec}
			got := Recommend(a)
			if !slices.Equal(kinds(got), tc.want) {
				t.Fatalf("got %v want %v", kinds(got), tc.want)
			}
			for _, x := range got {
				if x.Label == "" {
					t.Fatalf("no label: %+v", x)
				}
				if x.Confirm != (x.Kind == ActPressing || x.Kind == ActTurnDown) {
					t.Fatalf("confirm wrong: %+v", x)
				}
				if x.Kind == ActPressing && !strings.Contains(x.Label, tc.rec.PressingLabel) {
					t.Fatalf("pressing label: %q", x.Label)
				}
			}
			if (Advice(a) != "") != tc.advice {
				t.Fatalf("advice %q", Advice(a))
			}
		})
	}
}

// pageData: one album per kind of row, library strings with markup in them.
func pageData(now time.Time) state.Data {
	rec := func(r state.AlbumRecord) state.AlbumRecord {
		r.ArtistID, r.Artist, r.CheckedAt = 42, `Lab "Lanterns" <i>`, now
		return r
	}
	return state.Data{
		Albums: map[int64]state.AlbumRecord{
			1: rec(state.AlbumRecord{Name: `<script>alert(1)</script>`, Result: "fail", Writable: true, Reason: state.ReasonImport, Why: `files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s`}),
			2: rec(state.AlbumRecord{Name: "Look Only", Result: "fail", LookOnly: true, Reason: state.ReasonSweep, Why: "shape: 1 of 9 tracks has the wrong length"}),
			3: rec(state.AlbumRecord{Name: "Other Pressing", Result: "unsure", Reason: state.ReasonAdopted, PressingID: 19002, PressingLabel: `Small Hours (2025, XW, "Deluxe" <b>, 3 tracks)`, Why: "files fit another pressing: ..."}),
			4: rec(state.AlbumRecord{Name: "Not Found", Result: "unsure", Reason: state.ReasonSweep, Why: "files: couldn't find the files"}),
			5: rec(state.AlbumRecord{Name: "Fine", Result: "pass", Reason: state.ReasonSweep}),
		},
		Queue: []state.Job{{Key: "album:4", ArtistID: 42, AlbumID: 4, Reason: state.ReasonRecheck, Force: true}},
		Gate: []state.GateRecord{
			{At: now, DownloadID: 73, AlbumID: 11, ArtistID: 42, Artist: "Lab", Album: "Passed", Answer: "pass", Result: "pass"},
			{At: now, DownloadID: 71, AlbumID: 10, ArtistID: 42, Artist: "Lab", Album: "Capped", Answer: "review", Result: "fail", Why: "2 downloads of this album were turned down"},
			{At: now, DownloadID: 70, AlbumID: 9, ArtistID: 42, Artist: "Lab", Album: "Fits Another", Answer: "review", Result: "unsure",
				PressingID: 19005, PressingLabel: "Small Hours (2017 remix)", Why: "files fit another pressing: Small Hours (2017 remix)"},
		},
	}
}

var cellRe = regexp.MustCompile(`(?s)<div class="act"[^>]*data-album="(\d+)"[^>]*>(.*?)<span class="st" role="status"></span></div>`)

// cells maps album id to its actions cell.
func cells(page string) map[string]string {
	out := map[string]string{}
	for _, m := range cellRe.FindAllStringSubmatch(page, -1) {
		out[m[1]] = m[0]
	}
	return out
}

func TestPageActions(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	page := string(Page(pageData(now), now))
	if n := strings.Count(page, "<script>"); n != 1 || strings.Count(page, "</script>") != 1 {
		t.Fatalf("want our one script, got %d", n)
	}
	for _, bad := range []string{"<script>alert", "<b>", "<i>", `"Deluxe"`, `"Lanterns"`} {
		if strings.Contains(page, bad) {
			t.Fatalf("unescaped %q in page", bad)
		}
	}
	c := cells(page)
	if len(c) != 4 {
		t.Fatalf("want 4 action cells (fails and unsure), got %d", len(c))
	}
	has := func(id, s string) bool { return strings.Contains(c[id], s) }
	if !has("1", `data-act="turndown"`) || has("1", `data-act="search"`) || !has("1", `data-act="rescan"`) || !has("1", `data-act="recheck"`) {
		t.Fatalf("writable fail: %s", c["1"])
	}
	if !has("1", `data-artist="42"`) || !has("1", `data-why="files: 1 of 3 files damaged, 01 - &#34;x&#34; &lt;b&gt;.flac: damaged frame after 4 s"`) {
		t.Fatalf("cell data: %s", c["1"])
	}
	if has("2", `data-act="turndown"`) || has("2", `data-act="search"`) || !has("2", `class="advice"`) {
		t.Fatalf("look-only fail: %s", c["2"])
	}
	if !has("3", `data-act="pressing"`) || !has("3", `data-pressing="19002"`) || !has("3", `data-confirm="1"`) || !has("3", "&lt;b&gt;") {
		t.Fatalf("pressing: %s", c["3"])
	}
	if !has("4", "Re-check queued") || has("1", "Re-check queued") {
		t.Fatalf("queued marker: %s", c["4"])
	}
	// Buttons in the recommended order.
	order := regexp.MustCompile(`data-act="(\w+)"`).FindAllStringSubmatch(c["1"], -1)
	var got []string
	for _, m := range order {
		got = append(got, m[1])
	}
	if !slices.Equal(got, []string{ActTurnDown, ActRescan, ActRecheck}) {
		t.Fatalf("order %v", got)
	}
	// The one-press fixes stand out.
	for _, id := range []string{"1", "3"} {
		if !regexp.MustCompile(`class="btn primary" data-act="(turndown|pressing)"`).MatchString(c[id]) {
			t.Fatalf("not primary: %s", c[id])
		}
	}
}

// The page's Re-check is a file request to the plugin itself: recheck/<id>.svg
// queues a forced check and answers a small image, anything else is a 404.
func TestRecheckFile(t *testing.T) {
	type ask struct {
		id     int64
		rescan bool
	}
	var asked []ask
	known := func(id int64, rescan bool) (bool, error) {
		asked = append(asked, ask{id, rescan})
		return id == 9001, nil
	}
	g := newRig(t, Config{Page: true, Tick: time.Hour, Recheck: known})
	job := func(p string) holyarrs.FileAnswer {
		b, _ := json.Marshal(map[string]string{"path": p})
		return g.r.pageAnswer(holyarrs.HookJob{ID: "j", Op: "file", Payload: b})
	}
	a := job("recheck/9001.svg")
	if a.Status != 200 || a.Type != "image/svg+xml" || !strings.HasPrefix(string(a.Body), "<svg") {
		t.Fatalf("%+v", a)
	}
	// After a rescan (the chained buttons): the same, holding for links.
	if a := job("rescanned/9001.svg"); a.Status != 200 || a.Type != "image/svg+xml" {
		t.Fatalf("%+v", a)
	}
	for _, p := range []string{"recheck/424242.svg", "recheck/abc.svg", "recheck/9001.png", "recheck/-1.svg", "recheck/9001.svg/x", "recheck/.svg", "recheck/09001x.svg", "rescanned/x.svg", "rescanned/9001", "rescan/9001.svg"} {
		if a := job(p); a.Status != 404 {
			t.Fatalf("%s: %d", p, a.Status)
		}
	}
	if !slices.Equal(asked, []ask{{9001, false}, {9001, true}, {424242, false}}) {
		t.Fatalf("asked %v", asked)
	}
	if a := job("index.html"); a.Status != 200 {
		t.Fatalf("index %d", a.Status)
	}
	// No Recheck hook: the file is off.
	g2 := newRig(t, Config{Page: true, Tick: time.Hour})
	b, _ := json.Marshal(map[string]string{"path": "recheck/9001.svg"})
	if a := g2.r.pageAnswer(holyarrs.HookJob{ID: "j", Op: "file", Payload: b}); a.Status != 404 {
		t.Fatalf("%d", a.Status)
	}
}

// The buttons' script, run under node against the real page and a fake
// bridge (testdata/page_bridge.js): method, path and body of each call, the
// two-press confirm, 403/409/429 shown inline, busy buttons, foreign
// messages ignored, Re-check by image and refused on a stale page.
func TestPageScriptAgainstFakeBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f := filepath.Join(t.TempDir(), "index.html")
	if err := os.WriteFile(f, Page(pageData(now), now), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "page_bridge.js"), f).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ALL OK") {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// Quick fixes first, then unsure, then fails (0.10.1 put unsure first: a
// dozen albums, most with a one-press fix, were buried under a hundred-odd
// fails, seen live on 1.3.13). Newest first within each.
func TestPageQuickFixesFirst(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d := state.Data{Albums: map[int64]state.AlbumRecord{
		1: {Artist: "A", Name: "Fails", Result: "fail", Why: "x", CheckedAt: now},
		2: {Artist: "A", Name: "Doubts", Result: "unsure", Why: "y", CheckedAt: now.Add(-time.Hour)},
		3: {Artist: "A", Name: "Pressed", Result: "fail", Why: "files fit another pressing: P", PressingID: 7, CheckedAt: now.Add(-2 * time.Hour)},
		4: {Artist: "A", Name: "Newer Doubts", Result: "unsure", Why: "y", CheckedAt: now},
	}}
	body := string(Page(d, now))
	var at []int
	for _, name := range []string{"Pressed", "Newer Doubts", ">Doubts", "Fails"} {
		at = append(at, strings.Index(body, name))
	}
	if !slices.IsSorted(at) || at[0] < 0 {
		t.Fatalf("order: %v", at)
	}
}

// The page names what it knows about the folder: a result recorded before
// the folder was read (or when it couldn't be) isn't called look-only.
func TestFolderWords(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rec          state.AlbumRecord
		note, advice string // substrings
	}{
		{"writable", state.AlbumRecord{Result: "fail", Writable: true}, "", "keeps your files"},
		{"look-only", state.AlbumRecord{Result: "fail", LookOnly: true}, "look-only folder", "look-only folder"},
		{"not known", state.AlbumRecord{Result: "fail"}, "folder not checked yet", "Re-check to find out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := state.Album{ID: 1, AlbumRecord: tc.rec}
			if got := folderNote(a); got != tc.note {
				t.Fatalf("note %q want %q", got, tc.note)
			}
			adv := Advice(a)
			if (tc.advice == "") != (adv == "") || !strings.Contains(adv, tc.advice) {
				t.Fatalf("advice %q want it to hold %q", adv, tc.advice)
			}
			if tc.name == "not known" && strings.Contains(adv, "look-only") {
				t.Fatalf("not known called look-only: %q", adv)
			}
		})
	}
}

// Turn down and search says what it does and doesn't do: it keeps the files
// and grabs nothing, and a new release only fills tracks that have no file,
// so replacing files means deleting them first.
func TestTurnDownWords(t *testing.T) {
	a := state.Album{ID: 1, AlbumRecord: state.AlbumRecord{Result: "fail", Writable: true, Why: "files: 1 of 3 damaged"}}
	adv := Advice(a)
	for _, want := range []string{"keeps your files", "grabs nothing", "delete them", "Rescan and re-check", "only fills tracks with no file"} {
		if !strings.Contains(adv, want) {
			t.Fatalf("advice %q lacks %q", adv, want)
		}
	}
	// The pressing fix doesn't replace anything: no note.
	p := a
	p.PressingID, p.PressingLabel = 19002, "Small Hours (2025, XW, Digital Media, 3 tracks)"
	if s := Advice(p); s != "" {
		t.Fatalf("pressing row has advice %q", s)
	}
	var step Problem
	for _, s := range Steps {
		if s.ID == StepReplace {
			step = s
		}
	}
	if step.Label != "Turn down and search" || !strings.Contains(step.Hint, "no files are removed") || !strings.Contains(step.Hint, "delete") {
		t.Fatalf("step %+v", step)
	}
}
