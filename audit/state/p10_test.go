package state

import (
	"testing"
	"time"
)

// recordAlbum gives album id a verdict through the normal path.
func recordAlbum(t *testing.T, s *Store, id int64, now time.Time) {
	t.Helper()
	if _, err := s.AddEvent(id, Job{ArtistID: 42, AlbumID: id, Reason: ReasonImport}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Take(now); err != nil || !ok {
		t.Fatalf("take %v %v", ok, err)
	}
	if err := s.Finish(AlbumRecord{ArtistID: 42, Artist: "Lab Lanterns", Name: "Small Hours", FilesKey: "k", Result: "fail", Reason: ReasonImport, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func TestRecheckQueuesAForcedJob(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Recheck(9001, now); ok || err != nil {
		t.Fatalf("no record yet: %v %v", ok, err)
	}
	recordAlbum(t, s, 9001, now)
	for range 2 { // twice: still one job
		if ok, err := s.Recheck(9001, now); !ok || err != nil {
			t.Fatalf("%v %v", ok, err)
		}
	}
	q := s.Snapshot().Queue
	if len(q) != 1 {
		t.Fatalf("%+v", q)
	}
	j := q[0]
	if !j.Force || j.Reason != ReasonRecheck || j.AlbumID != 9001 || j.ArtistID != 42 || j.Artist != "Lab Lanterns" || j.Due.After(now) || j.Key != "album:9001" {
		t.Fatalf("%+v", j)
	}
	// Survives a restart.
	s2, err := Open(s.dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if q := s2.Snapshot().Queue; len(q) != 1 || !q[0].Force {
		t.Fatalf("%+v", q)
	}
}

// A job already queued for the album (an import settling) is forced in
// place: its reason and settle time stay.
func TestRecheckMergesIntoQueuedJob(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	recordAlbum(t, s, 9001, now)
	due := now.Add(2 * time.Minute)
	if _, err := s.AddEvent(77, Job{ArtistID: 42, AlbumID: 9001, Reason: ReasonImport}, due); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	q := s.Snapshot().Queue
	if len(q) != 1 || !q[0].Force || q[0].Reason != ReasonImport || !q[0].Due.Equal(due) {
		t.Fatalf("%+v", q)
	}
}

// A forced job folded into the running check (Resolve) or merged with a
// later event keeps Force.
func TestForceSurvivesMerges(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	recordAlbum(t, s, 9001, now)
	// An unresolved import event is running; a Re-check for 9001 waits.
	if _, err := s.AddEvent(80, Job{ArtistID: 42, Hint: "Small Hours", Reason: ReasonImport}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Take(now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := s.Resolve(9001); err != nil {
		t.Fatal(err)
	}
	d := s.Snapshot()
	if len(d.Queue) != 0 || d.Current == nil || !d.Current.Force {
		t.Fatalf("queue %+v current %+v", d.Queue, d.Current)
	}
	if err := s.Skip(); err != nil {
		t.Fatal(err)
	}
	// Queued Re-check, then an event for the same album: still forced.
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := s.AddEvent(81, Job{ArtistID: 42, AlbumID: 9001, Reason: ReasonUpgrade}, now); err != nil {
		t.Fatal(err)
	}
	if q := s.Snapshot().Queue; len(q) != 1 || !q[0].Force || q[0].Reason != ReasonUpgrade {
		t.Fatalf("%+v", q)
	}
}

// A second press while that album's forced check is running adds nothing:
// the running check already reads the files fresh (seen live: 56856 was
// checked twice in a row).
func TestRecheckWhileItsForcedCheckRuns(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	recordAlbum(t, s, 9001, now)
	recordAlbum(t, s, 9002, now)
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if j, ok, err := s.Take(now); err != nil || !ok || !j.Force || j.AlbumID != 9001 {
		t.Fatal(j, ok, err)
	}
	if ok, err := s.Recheck(9001, now); !ok || err != nil {
		t.Fatalf("second press: %v %v", ok, err)
	}
	if q := s.Snapshot().Queue; len(q) != 0 {
		t.Fatalf("queued again: %+v", q)
	}
	// Another album still queues.
	if ok, err := s.Recheck(9002, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if q := s.Snapshot().Queue; len(q) != 1 || q[0].AlbumID != 9002 {
		t.Fatalf("%+v", q)
	}
}
