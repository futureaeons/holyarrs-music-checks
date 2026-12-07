package report

import (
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
