package report

// Package 10: recommended actions on the findings page and the buttons'
// script (PLAN §7.2).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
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
			// scores: 1 is the worst album (16), 2 has the most damaged files
			// (55), 3 is whole, 4 has none
			1: rec(state.AlbumRecord{Name: `<script>alert(1)</script>`, Result: "fail", Writable: true, Reason: state.ReasonImport, Why: `files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s`,
				Score: &musiccheck.Score{Tracks: 3, Checked: 3, Damaged: 1, Loss: 2.5}}),
			2: rec(state.AlbumRecord{Name: "Look Only", Result: "fail", LookOnly: true, Reason: state.ReasonSweep, Why: "shape: 1 of 9 tracks has the wrong length",
				Score: &musiccheck.Score{Tracks: 9, Checked: 9, Damaged: 4, Loss: 4}}),
			3: rec(state.AlbumRecord{Name: "Other Pressing", Result: "unsure", Reason: state.ReasonAdopted, PressingID: 19002, PressingLabel: `Small Hours (2025, XW, "Deluxe" <b>, 3 tracks)`, Why: "files fit another pressing: ...",
				Score: &musiccheck.Score{Tracks: 3, Checked: 3}}),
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

// The buttons each finding card gets (0.17.0: from the page data; the
// node scenarios check the script builds them as described).
func TestPageActions(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	v := readPage(t, Page(pageData(now), now))
	if len(v.Cards) != 4 {
		t.Fatalf("want 4 cards (fails and unsure), got %d", len(v.Cards))
	}
	acts := func(id int64) []string {
		var out []string
		for _, x := range v.card(t, id).Acts {
			out = append(out, x.Kind)
		}
		return out
	}
	// Buttons in the recommended order; no search button of its own.
	if got := acts(1); !slices.Equal(got, []string{ActTurnDown, ActRescan, ActRecheck}) {
		t.Fatalf("writable fail: %v", got)
	}
	if c := v.card(t, 1); c.ArtistID != 42 || c.Why != `files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s` {
		t.Fatalf("card data: %+v", c)
	}
	if got := acts(2); !slices.Equal(got, []string{ActRescan, ActRecheck}) || v.card(t, 2).Advice == "" {
		t.Fatalf("look-only fail: %v %q", got, v.card(t, 2).Advice)
	}
	if got := acts(3); !slices.Equal(got, []string{ActPressing, ActRescan, ActRecheck}) || v.card(t, 3).Pressing != 19002 || !v.card(t, 3).Acts[0].Confirm ||
		!strings.Contains(v.card(t, 3).Acts[0].Title, `"Deluxe" <b>`) {
		t.Fatalf("pressing: %+v", v.card(t, 3))
	}
	if v.card(t, 4).Pending != "Re-check queued." || len(acts(4)) != 0 || v.card(t, 1).Pending != "" {
		t.Fatalf("queued marker: %+v", v.card(t, 4))
	}
	// The one-press fixes stand out.
	for _, id := range []int64{1, 3} {
		if x := v.card(t, id).Acts[0]; x.Class != "btn primary" || (x.Kind != ActTurnDown && x.Kind != ActPressing) {
			t.Fatalf("not primary: %+v", x)
		}
	}
	for _, id := range []int64{1, 2, 3} {
		c := v.card(t, id)
		for _, x := range c.Acts[1:] {
			if x.Class == "btn primary" || x.Confirm {
				t.Fatalf("%d: only the first may be primary/confirmed: %+v", id, c.Acts)
			}
		}
		if last := c.Acts[len(c.Acts)-1]; last.Kind != ActRecheck || last.Class != "btn plain" {
			t.Fatalf("%d: last %+v", id, last)
		}
	}
	// The page carries the library's strings only as JSON text.
	page := string(Page(pageData(now), now))
	if n := strings.Count(page, "<script>"); n != 1 || strings.Count(page, "</script>") != 1 {
		t.Fatalf("want our one script, got %d", n)
	}
	for _, bad := range []string{"<script>alert", "<b>", "<i>", `"Deluxe"`, `"Lanterns"`} {
		if strings.Contains(page, bad) {
			t.Fatalf("unescaped %q in page", bad)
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
	dir := t.TempDir()
	f := filepath.Join(dir, "index.html")
	if err := os.WriteFile(f, Page(pageData(now), now), 0o600); err != nil {
		t.Fatal(err)
	}
	// scores read from an older Why, and the no-score wordings
	extra := state.Data{Albums: map[int64]state.AlbumRecord{
		1: {Artist: "A", Name: "Estimate", Result: "fail", CheckedAt: now, Why: "shape: 1 of 12 tracks has the wrong length, track 1-03 4:10, expected 3:55"},
		2: {Artist: "A", Name: "Empty", Result: "unsure", CheckedAt: now, Why: "files: nothing could be verified", Score: &musiccheck.Score{}},
		3: {Artist: "A", Name: "Old", Result: "unsure", CheckedAt: now, Why: "shape: boundary between tracks 1-04 and 1-05 moved 3.2s; together they match (+0.4s)"},
		// on the bands' edges: album 90 (ok), files 60 (wait)
		4: {Artist: "A", Name: "Edges", Result: "fail", CheckedAt: now, Why: "files: 4 of 10 files damaged", Score: &musiccheck.Score{Tracks: 10, Checked: 10, Damaged: 4, Loss: 1}},
		// an album figure with no file checked: no files figure
		5: {Artist: "A", Name: "Nothing Read", Result: "fail", CheckedAt: now, Why: "files: 4 of 4 tracks: file not found", Score: &musiccheck.Score{Tracks: 4, Missing: 4, Loss: 2}},
	}}
	f2 := filepath.Join(dir, "extra.html")
	if err := os.WriteFile(f2, Page(extra, now), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "page_bridge.js"), f, f2).CombinedOutput()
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
	if got := readPage(t, Page(d, now)).order(); !slices.Equal(got, []int64{3, 4, 2, 1}) {
		t.Fatalf("order: %v", got)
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
