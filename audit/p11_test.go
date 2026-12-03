package audit

// 0.11.2: Use pressing chains a rescan and a Re-check. The Re-check is
// sent straight after the rescan is queued, so it holds until HolyArrs has
// linked the files to the album's tracks (seen live: choosing a pressing
// leaves its tracks unlinked until the rescan runs, and a rescan that only
// relinks sends no event).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

// tracksAs is album 9001's track list as another pressing: new track and
// slot ids, files linked or not.
func tracksAs(t *testing.T, linked bool) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	for _, x := range d["tracks"].([]any) {
		tr := x.(map[string]any)
		tr["id"] = tr["id"].(float64) + 100
		for _, y := range tr["slots"].([]any) {
			sl := y.(map[string]any)
			sl["id"] = sl["id"].(float64) + 100
			if !linked {
				delete(sl, "file_id")
				sl["state"] = "wanted"
			}
		}
	}
	out, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func waitRig(t *testing.T, wait time.Duration) *rig {
	r := newRig(t, Config{RescanSettle: 10 * time.Millisecond, LinkStep: 20 * time.Millisecond, LinkWait: wait})
	r.start()
	r.feed("import_done.jsonl")
	r.waitChecks(1)
	r.quiet()
	return r
}

func TestRecheckAfterRescanWaitsForTheLinks(t *testing.T) {
	r := waitRig(t, 10*time.Second)
	defer r.stop()
	// The pressing is chosen: its tracks have no files yet.
	r.f.Set(tracks9001, tracksAs(t, false))
	ok, err := r.a.RecheckAfterRescan(9001)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := r.got(); len(got) != 1 {
		t.Fatalf("checked before the files were linked: %v", got)
	}
	d := r.st.Snapshot()
	q := d.Queue
	if d.Current != nil {
		q = append(q, *d.Current) // caught mid-look
	}
	if len(q) != 1 || q[0].AlbumID != 9001 || q[0].Tries > 1 {
		t.Fatalf("not held: %+v current %+v", d.Queue, d.Current)
	}
	if r.f.Calls(tracks9001) < 3 {
		t.Fatalf("looked %d times", r.f.Calls(tracks9001))
	}
	// The rescan ran: the files are linked to the new pressing's tracks.
	r.f.Set(tracks9001, tracksAs(t, true))
	got := r.waitChecks(2)
	if got[1] != (check{9001, state.ReasonRecheck}) {
		t.Fatalf("%+v", got)
	}
	r.quiet()
	a := r.st.Snapshot().Albums[9001]
	if a.Reason != state.ReasonRecheck || a.Checks != 2 || a.Tell {
		t.Fatalf("%+v", a)
	}
}

// Links that are already there (a rescan that changed nothing): no wait
// beyond the settle.
func TestRecheckAfterRescanLinkedAlready(t *testing.T) {
	r := waitRig(t, 10*time.Second)
	defer r.stop()
	if ok, err := r.a.RecheckAfterRescan(9001); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	start := time.Now()
	r.waitChecks(2)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
}

// The rescan never links them (it failed, or the files don't fit): after
// the limit the Re-check gives up waiting; an album with no files has
// nothing to check, and its old verdict stays.
func TestRecheckAfterRescanStopsWaiting(t *testing.T) {
	r := waitRig(t, 200*time.Millisecond)
	defer r.stop()
	before := r.st.Snapshot().Albums[9001]
	r.f.Set(tracks9001, tracksAs(t, false))
	if ok, err := r.a.RecheckAfterRescan(9001); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	time.Sleep(500 * time.Millisecond)
	r.quiet()
	if got := r.got(); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if a := r.st.Snapshot().Albums[9001]; a.CheckedAt != before.CheckedAt || a.Result != before.Result {
		t.Fatalf("verdict changed: %+v", a)
	}
}
