package report

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

func TestPageListsImportChecks(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := state.Data{Albums: map[int64]state.AlbumRecord{}, Gate: []state.GateRecord{
		{At: now.Add(-2 * time.Hour), DownloadID: 1, Artist: "A", Album: "Old", Answer: "pass", Files: 3},
		{At: now.Add(-time.Hour), DownloadID: 2, Artist: "B<script>", Album: "Bad</h3>", Answer: "reject", Result: "fail", Why: "files: 02.flac: damaged <b>", Files: 10, MS: 41000},
		{At: now, DownloadID: 3, Artist: "C", Album: "Maybe", Answer: "pass", Would: "review", Why: "check only, would review: x"},
		{At: now, DownloadID: 4, Answer: "error", Why: "no folder"},
	}}
	p := string(Page(d, now))
	for _, want := range []string{"Downloads checked before import", "Last 4: 2 imported, 0 held for you, 1 turned down, 1 not checked",
		"Turned down", "Check only: would have held it.", "Not checked", "Download 4", "41 s", "10 files"} {
		if !strings.Contains(p, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, bad := range []string{"B<script>", "Bad</h3>", "damaged <b>"} {
		if strings.Contains(p, bad) {
			t.Errorf("unescaped %q", bad)
		}
	}
	// newest first
	if strings.Index(p, "Maybe") > strings.Index(p, "Old") {
		t.Error("import checks not newest first")
	}
	if strings.Contains(string(Page(state.Data{Albums: map[int64]state.AlbumRecord{}}, now)), "Downloads checked before import") {
		t.Error("empty section shown with no import checks")
	}
}

var heldRe = regexp.MustCompile(`(?s)<div class="act held" data-download="(\d+)"[^>]*>.*?<span class="st" role="status"></span></div>`)

// A download held for review gets Import anyway, plus Use pressing and
// import when the files fit another pressing; no other answer gets buttons.
func TestHeldDownloadButtons(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	d := state.Data{Albums: map[int64]state.AlbumRecord{}, Gate: []state.GateRecord{
		{At: now, DownloadID: 70, AlbumID: 9, ArtistID: 42, Artist: "A", Album: "Fits", Answer: "review", Result: "unsure",
			PressingID: 19005, PressingLabel: `Small Hours (2017, "Remix" <b>)`, Why: "files fit another pressing: x"},
		{At: now, DownloadID: 71, AlbumID: 10, ArtistID: 42, Artist: "A", Album: "Capped", Answer: "review", Result: "fail", Why: "2 downloads of this album were turned down"},
		{At: now, DownloadID: 72, Answer: "review", Why: "no album known"},
		// a pressing with no album id to put it on: Import anyway only
		{At: now, DownloadID: 76, ArtistID: 42, Answer: "review", PressingID: 7, PressingLabel: "P"},
		{At: now, DownloadID: 73, AlbumID: 11, ArtistID: 42, Answer: "pass", PressingID: 5},
		{At: now, DownloadID: 74, AlbumID: 12, ArtistID: 42, Answer: "pass", Would: "review", PressingID: 6},
		{At: now, DownloadID: 75, AlbumID: 13, ArtistID: 42, Answer: "reject"},
	}}
	p := string(Page(d, now))
	got := map[string]string{}
	for _, m := range heldRe.FindAllStringSubmatch(p, -1) {
		got[m[1]] = m[0]
	}
	if len(got) != 4 || got["70"] == "" || got["71"] == "" || got["72"] == "" || got["76"] == "" {
		t.Fatalf("held cells %v", slices.Sorted(maps.Keys(got)))
	}
	c := got["70"]
	for _, want := range []string{`data-album="9"`, `data-artist="42"`, `data-pressing="19005"`,
		`data-act="heldpressing" data-confirm="1"`, ">Use pressing and import<", `data-act="heldimport" data-confirm="1"`, ">Import anyway<",
		"chooses the pressing the files fit"} {
		if !strings.Contains(c, want) {
			t.Errorf("held 70 lacks %q", want)
		}
	}
	if !strings.Contains(c, "Small Hours (2017, &#34;Remix&#34; &lt;b&gt;)") || strings.Contains(c, "<b>") {
		t.Errorf("pressing label not escaped in the title: %s", c)
	}
	// the pressing fix is the primary button, Import anyway the plain one
	if !strings.Contains(c, `class="btn primary" data-act="heldpressing"`) || !strings.Contains(c, `class="btn" data-act="heldimport"`) {
		t.Errorf("button order/look: %s", c)
	}
	for _, id := range []string{"71", "72", "76"} {
		if strings.Contains(got[id], "heldpressing") || !strings.Contains(got[id], `class="btn primary" data-act="heldimport"`) ||
			strings.Contains(got[id], "chooses the pressing") {
			t.Errorf("held %s: want Import anyway only: %s", id, got[id])
		}
	}
	if strings.Contains(got["72"], "data-album") {
		t.Errorf("held 72 has no album: %s", got["72"])
	}
	if n := strings.Count(p, "waits in Manage › Downloads › Review"); n != 4 {
		t.Errorf("review rows saying where they wait: %d", n)
	}
	if n := strings.Count(p, `data-act="held`); n != 5 {
		t.Errorf("held buttons on the page: %d, want 4", n)
	}
}
