package state

// 0.11.2: one-press fixes. A Re-check the owner pressed goes ahead of the
// sweep and adopt backlog, and a Re-check sent after a rescan can wait for
// HolyArrs to link the files (Hold puts it back without using a try).

import (
	"testing"
	"time"
)

func keys(q []Job) []string {
	var out []string
	for _, j := range q {
		out = append(out, j.Key)
	}
	return out
}

// Seen live: 24 presses queued behind 96 adopt jobs (over an hour).
func TestRecheckGoesAheadOfTheBacklog(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	recordAlbum(t, s, 9001, now)
	recordAlbum(t, s, 9002, now)
	for i, id := range []int64{12970, 12964} {
		if _, err := s.AddEvent(int64(500+i), Job{ArtistID: 939, AlbumID: id, Reason: ReasonAdopted}, now); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.Recheck(9002, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// Pressed in order, both ahead of the adopt jobs.
	if got := keys(s.Snapshot().Queue); len(got) != 4 || got[0] != "album:9001" || got[1] != "album:9002" {
		t.Fatalf("%v", got)
	}
	if j, ok, err := s.Take(now); err != nil || !ok || j.AlbumID != 9001 || j.Reason != ReasonRecheck {
		t.Fatal(j, ok, err)
	}
}

// A press for an album that is already queued behind the backlog moves it
// to the front, keeping its reason and settle time (as before).
func TestRecheckMovesAQueuedJobForward(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	recordAlbum(t, s, 9001, now)
	if _, err := s.AddEvent(500, Job{ArtistID: 939, AlbumID: 12970, Reason: ReasonAdopted}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvent(501, Job{ArtistID: 42, AlbumID: 9001, Reason: ReasonAdopted}, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	q := s.Snapshot().Queue
	if got := keys(q); len(got) != 2 || q[0].AlbumID != 9001 || !q[0].Force || q[0].Reason != ReasonAdopted {
		t.Fatalf("%+v", q)
	}
}

// RecheckAfter: due after the settle, holding for links until the limit;
// merged into a queued job it keeps the later due and the later limit.
func TestRecheckAfterRescan(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RecheckAfter(9001, now, 20*time.Second, 15*time.Minute); ok || err != nil {
		t.Fatalf("no record yet: %v %v", ok, err)
	}
	recordAlbum(t, s, 9001, now)
	if ok, err := s.RecheckAfter(9001, now, 20*time.Second, 15*time.Minute); !ok || err != nil {
		t.Fatal(ok, err)
	}
	q := s.Snapshot().Queue
	if len(q) != 1 || !q[0].Force || q[0].Reason != ReasonRecheck || !q[0].Due.Equal(now.Add(20*time.Second)) || !q[0].WaitLinks.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("%+v", q)
	}
	// Nothing due yet.
	if _, ok, _ := s.Take(now); ok {
		t.Fatal("taken before the settle")
	}
	// A plain Re-check after it: still one job, the hold kept.
	if ok, err := s.Recheck(9001, now.Add(time.Second)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	q = s.Snapshot().Queue
	if len(q) != 1 || q[0].WaitLinks.IsZero() || !q[0].Due.Equal(now.Add(20*time.Second)) {
		t.Fatalf("%+v", q)
	}
	// Survives a restart.
	s2, err := Open(s.dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if q := s2.Snapshot().Queue; len(q) != 1 || !q[0].WaitLinks.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("%+v", q)
	}
}

// Hold puts the running check back at the front, due later, without
// counting the start as a try (a killed check counts; waiting doesn't).
func TestHold(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Hold(now); err == nil {
		t.Fatal("hold with nothing running")
	}
	recordAlbum(t, s, 9001, now)
	if _, err := s.AddEvent(500, Job{ArtistID: 939, AlbumID: 12970, Reason: ReasonAdopted}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RecheckAfter(9001, now, 0, time.Minute); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for range 3 {
		j, ok, err := s.Take(now)
		if err != nil || !ok || j.AlbumID != 9001 || j.Tries != 1 {
			t.Fatal(j, ok, err)
		}
		if err := s.Hold(now); err != nil {
			t.Fatal(err)
		}
	}
	d := s.Snapshot()
	if d.Current != nil || len(d.Queue) != 2 || d.Queue[0].AlbumID != 9001 || d.Queue[0].Tries != 0 || d.Queue[0].WaitLinks.IsZero() {
		t.Fatalf("%+v %+v", d.Current, d.Queue)
	}
	if err := s.Hold(now.Add(30 * time.Second)); err == nil {
		t.Fatal("hold with nothing running")
	}
}
