package audit

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
	"github.com/futureaeons/holyarrs-music-checks/sched"
)

// With the engine shared and no import check asking, a library check runs
// once and is recorded (release must not make it look stopped).
func TestSharedEngineCheckRunsOnce(t *testing.T) {
	r := newRig(t, Config{Engine: &sched.Lock{}})
	r.start()
	r.feed("import_done.jsonl")
	r.waitChecks(1)
	if got := r.quiet(); len(got) != 1 {
		t.Fatalf("one import, one check: %v", got)
	}
	if rec := r.st.Snapshot().Albums[9001]; rec.Result != "pass" || rec.Checks != 1 {
		t.Fatalf("%+v", rec)
	}
}

// An import check taking the engine stops the library check, which goes
// back in the queue and is checked again once the engine is free: one
// verdict, no try used up.
func TestImportCheckPreemptsLibraryCheck(t *testing.T) {
	eng := &sched.Lock{}
	started := make(chan struct{}, 4)
	var runs atomic.Int32
	r := newRig(t, Config{Engine: eng, Check: func(ctx context.Context, tg Target) (musiccheck.Verdict, error) {
		n := runs.Add(1)
		started <- struct{}{}
		if n == 1 {
			<-ctx.Done() // a long decode, cut short
			return musiccheck.Verdict{Result: musiccheck.Unsure}, nil
		}
		return musiccheck.Verdict{Result: musiccheck.Pass}, nil
	}})
	r.start()
	r.feed("import_done.jsonl")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("library check never started")
	}
	rel, err := eng.High(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("library check ran again while the import check held the engine: %d", runs.Load())
	}
	if rec, ok := r.st.Snapshot().Albums[9001]; ok {
		t.Fatalf("a stopped check left a verdict: %+v", rec)
	}
	rel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec, ok := r.st.Snapshot().Albums[9001]
		if ok {
			if rec.Result != "pass" || rec.Checks != 1 || rec.Reason != state.ReasonImport {
				t.Fatalf("%+v", rec)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stopped check never ran again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := runs.Load(); n != 2 {
		t.Fatalf("runs %d, want 2", n)
	}
	if c := r.st.Snapshot().Current; c != nil {
		t.Fatalf("current left: %+v", c)
	}
}
