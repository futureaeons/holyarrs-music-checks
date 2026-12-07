package sched

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestHighStopsLow(t *testing.T) {
	var l Lock
	lctx, release, err := l.Low(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		rel, err := l.High(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		got <- time.Since(start)
		rel()
	}()
	select {
	case <-lctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the library check was not stopped when an import check asked")
	}
	select {
	case <-got:
		t.Fatal("the import check ran before the library check let go")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("the import check never got the engine")
	}
}

func TestLowWaitsForHigh(t *testing.T) {
	var l Lock
	rel, err := l.High(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	took := make(chan struct{})
	go func() {
		_, r, err := l.Low(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		close(took)
		r()
	}()
	select {
	case <-took:
		t.Fatal("a library check started while an import check ran")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-took:
	case <-time.After(2 * time.Second):
		t.Fatal("the library check never got the engine back")
	}
}

// A second import check that waits behind the first keeps library checks
// out between the two.
func TestHighQueueKeepsLowOut(t *testing.T) {
	var l Lock
	rel1, _ := l.High(context.Background())
	second := make(chan func(), 1)
	go func() {
		r, err := l.High(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		second <- r
	}()
	time.Sleep(20 * time.Millisecond) // the second is waiting
	var mu sync.Mutex
	order := []string{}
	lowDone := make(chan struct{})
	go func() {
		_, r, err := l.Low(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		order = append(order, "low")
		mu.Unlock()
		r()
		close(lowDone)
	}()
	time.Sleep(20 * time.Millisecond)
	rel1()
	r2 := <-second
	mu.Lock()
	order = append(order, "high2")
	mu.Unlock()
	r2()
	<-lowDone
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "high2" {
		t.Fatalf("order %v, want the waiting import check before the library check", order)
	}
}

func TestWaitersGiveUpWithTheirContext(t *testing.T) {
	var l Lock
	rel, _ := l.High(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := l.Low(ctx); err == nil {
		t.Fatal("Low got the engine while an import check held it")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if _, err := l.High(ctx2); err == nil {
		t.Fatal("a second High got the engine while the first held it")
	}
	rel()
	// the given-up High must not keep library checks out
	ctx3, cancel3 := context.WithTimeout(context.Background(), time.Second)
	defer cancel3()
	_, r, err := l.Low(ctx3)
	if err != nil {
		t.Fatalf("library check kept out after the import check waiter gave up: %v", err)
	}
	r()
}

func TestReleaseTwiceIsHarmless(t *testing.T) {
	var l Lock
	_, r, _ := l.Low(context.Background())
	r()
	r()
	rel, err := l.High(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rel()
	rel()
	_, r2, err := l.Low(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r2()
}
