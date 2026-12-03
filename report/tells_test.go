package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit"
	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

// 0.12.0: fails found by an adopt (a rescan of the Library folder can queue
// hundreds of albums; seen live 2026-12-01/02, 35 messages overnight) are
// not messaged one batch at a time; they go in the daily summary with the
// sweep's.

func TestTellAtOnce(t *testing.T) {
	for reason, want := range map[string]bool{
		state.ReasonImport: true, state.ReasonPartly: true, state.ReasonUpgrade: true, state.ReasonByHand: true,
		state.ReasonAdopted: false, state.ReasonSweep: false, state.ReasonRecheck: false,
	} {
		if got := state.TellAtOnce(reason); got != want {
			t.Errorf("TellAtOnce(%q) = %v, want %v", reason, got, want)
		}
	}
}

func TestAdoptedFailsGoInTheDailySummary(t *testing.T) {
	night := audit.Window{Start: 1, End: 7}
	g := newRig(t, Config{Alerts: true, SweepOn: true, Batch: time.Nanosecond, InSweepWindow: night.Contains})
	ctx := context.Background()
	g.clk.t = time.Date(2026, 12, 2, 19, 0, 0, 0, time.UTC)
	g.finish(9001, "fail", state.ReasonAdopted, "shape: 1 of 9 tracks have the wrong length")
	g.finish(9002, "pass", state.ReasonAdopted, "")
	g.finish(9003, "fail", state.ReasonAdopted, "files: 1 of 9 files damaged")
	g.clk.Add(time.Hour)
	// First start of the day: the evening is outside the window, but no
	// summary was ever sent, so it may go now; send it and start the clock.
	g.r.Step(ctx)
	if n := len(g.st.Outbox()); n != 0 {
		t.Fatalf("adopted fails in the import outbox: %d", n)
	}
	ms := g.messages()
	if len(ms) != 1 || ms[0]["subject"] != "Daily checks: 3 albums checked, 2 failed" {
		t.Fatalf("%v", ms)
	}
	g.clk.t = time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	g.finish(9004, "fail", state.ReasonSweep, "files: damaged")
	g.finish(9005, "fail", state.ReasonAdopted, "files: damaged")
	g.finish(9006, "pass", state.ReasonAdopted, "")
	g.r.Step(ctx)
	if len(g.messages()) != 1 {
		t.Fatal("summary sent inside the sweep window")
	}
	g.clk.t = time.Date(2026, 12, 3, 20, 5, 0, 0, time.UTC)
	g.r.Step(ctx)
	ms = g.messages()
	if len(ms) != 2 || ms[1]["subject"] != "Daily checks: 3 albums checked, 2 failed" {
		t.Fatalf("%v", ms)
	}
	text := ms[1]["text"]
	checkMessage(t, ms[1]["subject"], text)
	if !strings.HasPrefix(text, "1 pass, 2 fail, 0 unsure (2 found in the Library folder, 1 by the sweep).") {
		t.Fatalf("head: %q", text)
	}
	for _, name := range []string{"Album 9004", "Album 9005"} {
		if !strings.Contains(text, name) {
			t.Fatalf("%s missing: %q", name, text)
		}
	}
	g.clk.Add(time.Hour)
	g.r.Step(ctx)
	if len(g.messages()) != 2 {
		t.Fatal("two summaries in a day")
	}
}

// With the sweep off there is no window; adopted fails still go out once a
// day.
func TestAdoptedSummaryWithTheSweepOff(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: time.Nanosecond})
	ctx := context.Background()
	g.finish(9001, "fail", state.ReasonAdopted, "files: damaged")
	g.clk.Add(time.Minute)
	g.r.Step(ctx)
	ms := g.messages()
	if len(ms) != 1 || ms[0]["subject"] != "Daily checks: 1 album checked, 1 failed" {
		t.Fatalf("%v", ms)
	}
	if strings.Contains(ms[0]["text"], "Pass ") {
		t.Fatalf("sweep progress with the sweep off: %q", ms[0]["text"])
	}
	g.clk.Add(time.Second)
	g.finish(9002, "fail", state.ReasonAdopted, "files: damaged")
	g.clk.Add(22 * time.Hour)
	g.r.Step(ctx)
	if len(g.messages()) != 1 {
		t.Fatal("second summary within a day")
	}
	g.clk.Add(2 * time.Hour)
	g.r.Step(ctx)
	if ms := g.messages(); len(ms) != 2 || ms[1]["subject"] != "Daily checks: 1 album checked, 1 failed" {
		t.Fatalf("%v", ms)
	}
}

// A night of sweep only keeps its old subject.
func TestSweepOnlySummaryUnchanged(t *testing.T) {
	sub, text := SummaryMessage([]state.Album{
		{ID: 1, AlbumRecord: state.AlbumRecord{Result: "fail", Reason: state.ReasonSweep, Why: "files: damaged"}},
	}, state.Sweep{}, time.Time{})
	if sub != "Library sweep: 1 album checked, 1 failed" || !strings.HasPrefix(text, "0 pass, 1 fail, 0 unsure.") {
		t.Fatalf("%q %q", sub, text)
	}
}

// Imports are still messaged straight away (after the batch wait), and an
// adopted fail waiting for the summary does not ride along.
func TestImportFailsStillMessaged(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: time.Nanosecond})
	g.finish(9001, "fail", state.ReasonImport, "files: damaged")
	g.finish(9002, "fail", state.ReasonAdopted, "files: damaged")
	g.clk.Add(time.Second)
	g.r.Step(context.Background())
	ms := g.messages()
	if len(ms) != 1 || !strings.HasPrefix(ms[0]["subject"], "Failed check: ") || !strings.Contains(ms[0]["subject"], "Album 9001") {
		t.Fatalf("%v", ms)
	}
}

// Adopted fails told before this version (Tell set in an old state file)
// are not messaged on their own: the summary has them.
func TestOldAdoptedTellsDropped(t *testing.T) {
	dir := t.TempDir()
	old := `{"version":1,"stage":"stopped","albums":{
		"9001":{"artist_id":42,"files_key":"a","result":"fail","reason":"import","checked_at":"2026-12-02T19:00:00Z","checks":1,"tell":true},
		"9002":{"artist_id":42,"files_key":"b","result":"fail","reason":"adopted","checked_at":"2026-12-02T19:00:00Z","checks":1,"tell":true}}}`
	if err := os.WriteFile(filepath.Join(dir, state.FileName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(dir, time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	ob := st.Outbox()
	if len(ob) != 1 || ob[0].ID != 9001 {
		t.Fatalf("outbox %+v", ob)
	}
}

// The summary waits while adopts are still queued (a rescan burst goes out
// as one message), but not more than a day.
func TestSummaryWaitsForTheBurst(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: time.Nanosecond})
	ctx := context.Background()
	g.finish(9001, "pass", state.ReasonAdopted, "")
	if _, err := g.st.AddEvent(500, state.Job{ArtistID: 42, AlbumID: 9002, Reason: state.ReasonAdopted, Added: g.clk.Now(), Due: g.clk.Now()}, g.clk.Now()); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(time.Minute)
	g.r.Step(ctx)
	if n := g.f.Calls(notifyKey); n != 0 {
		t.Fatalf("summary sent with adopts still queued: %d", n)
	}
	if _, ok, err := g.st.Take(g.clk.Now()); err != nil || !ok {
		t.Fatalf("take: %v %v", ok, err)
	}
	if err := g.st.Finish(state.AlbumRecord{ArtistID: 42, Artist: "Lab Lanterns", Name: "Album 9002", FilesKey: "k2", Result: "fail",
		Why: "files: damaged", Reason: state.ReasonAdopted, CheckedAt: g.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	g.r.Step(ctx)
	ms := g.messages()
	if len(ms) != 1 || ms[0]["subject"] != "Daily checks: 2 albums checked, 1 failed" {
		t.Fatalf("%v", ms)
	}
	// A queue that never empties holds the next one for a day at most.
	g.clk.Add(time.Hour)
	g.finish(9003, "fail", state.ReasonAdopted, "files: damaged")
	if _, err := g.st.AddEvent(501, state.Job{ArtistID: 42, AlbumID: 9004, Reason: state.ReasonAdopted, Added: g.clk.Now(), Due: g.clk.Now()}, g.clk.Now()); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(23 * time.Hour)
	g.r.Step(ctx)
	if len(g.messages()) != 1 {
		t.Fatal("held summary sent before a day")
	}
	g.clk.Add(time.Hour)
	g.r.Step(ctx)
	if ms := g.messages(); len(ms) != 2 || ms[1]["subject"] != "Daily checks: 1 album checked, 1 failed" {
		t.Fatalf("%v", ms)
	}
}
