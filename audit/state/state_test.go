package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string, now time.Time) *Store {
	t.Helper()
	s, err := Open(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFreshCleanReopen(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	if s.WasKilled || s.Snapshot().Starts != 1 {
		t.Fatal("fresh start")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, t0)
	if s.WasKilled || s.Snapshot().Starts != 2 || s.Snapshot().Killed != 0 {
		t.Fatalf("clean reopen: %+v", s.Snapshot())
	}
	// No Close: the next Open sees a kill.
	s = open(t, dir, t0)
	if !s.WasKilled || s.Snapshot().Killed != 1 {
		t.Fatal("kill not seen")
	}
}

func TestStaleTmpAndBadFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, tmpName), []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	open(t, dir, t0)
	if _, err := os.Stat(filepath.Join(dir, tmpName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale tmp kept")
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := open(t, dir, t0)
	if s.Snapshot().Starts != 1 {
		t.Fatal("bad file: fresh start")
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "state.bad-*.json")); len(m) != 1 {
		t.Fatal("bad file kept aside for the owner")
	}
	b, _ := json.Marshal(Data{Version: Version + 1})
	_ = os.WriteFile(filepath.Join(dir, FileName), b, 0o600)
	if _, err := Open(dir, t0); !errors.Is(err, ErrNewer) {
		t.Fatalf("newer file: %v", err)
	}
}

func TestAddEventDedupeAndMerge(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	j := Job{ArtistID: 42, Hint: "Small Hours", Year: 2025, Reason: ReasonByHand, Added: t0}
	for i, slot := range []int64{501, 502, 503} {
		j.SlotIDs = []int64{slot}
		ok, err := s.AddEvent(int64(100+i), j, t0.Add(time.Duration(i)*time.Second+time.Minute))
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if ok, _ := s.AddEvent(101, j, t0); ok {
		t.Fatal("repeated id taken")
	}
	q := s.Snapshot().Queue
	if len(q) != 1 || !slices.Equal(q[0].SlotIDs, []int64{501, 502, 503}) || !slices.Equal(q[0].EventIDs, []int64{100, 101, 102}) {
		t.Fatalf("by-hand events coalesce into one job: %+v", q)
	}
	if !q[0].Due.Equal(t0.Add(2*time.Second + time.Minute)) {
		t.Fatalf("settle moves to the last event: %v", q[0].Due)
	}
	// A partial import of the same album outranks by hand.
	ok, _ := s.AddEvent(103, Job{ArtistID: 42, Hint: "Small Hours", Year: 2025, Reason: ReasonPartly, SlotIDs: []int64{504}}, t0)
	if !ok || s.Snapshot().Queue[0].Reason != ReasonPartly || len(s.Snapshot().Queue) != 1 {
		t.Fatalf("%+v", s.Snapshot().Queue)
	}
	// Survives a reopen.
	s2 := open(t, s.dir, t0)
	if ok, _ := s2.AddEvent(102, j, t0); ok {
		t.Fatal("seen ids are kept across starts")
	}
}

func TestTakeDueOnly(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonImport}, t0.Add(time.Minute))
	_, _ = s.AddEvent(2, Job{ArtistID: 2, AlbumID: 20, Reason: ReasonImport}, t0)
	j, ok, err := s.Take(t0)
	if !ok || err != nil || j.AlbumID != 20 || j.Tries != 1 {
		t.Fatalf("%+v %v %v", j, ok, err)
	}
	if _, _, err := s.Take(t0); err == nil {
		t.Fatal("one check at a time")
	}
	if err := s.Finish(AlbumRecord{FilesKey: "k20", Result: "pass", CheckedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Take(t0); ok {
		t.Fatal("album 10 is not due yet")
	}
	if !s.NextDue().Equal(t0.Add(time.Minute)) || s.Pending() != 1 {
		t.Fatal("next due")
	}
	if _, ok, _ := s.Take(t0.Add(time.Minute)); !ok {
		t.Fatal("due now")
	}
}

func TestKilledCheckRequeuedThenGivenUp(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonImport}, t0)
	_, _ = s.AddEvent(2, Job{ArtistID: 2, AlbumID: 20, Reason: ReasonImport}, t0)
	for start := 1; start <= MaxTries; start++ {
		j, ok, _ := s.Take(t0)
		if !ok || j.AlbumID != 10 || j.Tries != start {
			t.Fatalf("start %d: %+v", start, j)
		}
		s = open(t, dir, t0) // killed mid-check
		if start < MaxTries && (s.Requeued == nil || s.Requeued.AlbumID != 10 || s.Snapshot().Queue[0].AlbumID != 10) {
			t.Fatalf("start %d: back at the front: %+v", start, s.Snapshot().Queue)
		}
	}
	if s.GaveUp == nil || s.GaveUp.AlbumID != 10 {
		t.Fatal("given up after MaxTries")
	}
	r := s.Snapshot().Albums[10]
	if r.Result != "unsure" || !r.GaveUp || r.Checks != 0 || r.FilesKey != "" {
		t.Fatalf("a give-up is not a verdict: %+v", r)
	}
	if _, ok := s.Checked(10, ""); ok {
		t.Fatal("a given-up album is checked again when asked")
	}
	if q := s.Snapshot().Queue; len(q) != 1 || q[0].AlbumID != 20 {
		t.Fatalf("the rest stays: %+v", q)
	}
}

func TestGiveUpKeepsRealVerdict(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonImport}, t0)
	_, _, _ = s.Take(t0)
	_ = s.Finish(AlbumRecord{FilesKey: "k10", Result: "fail", Why: "track 3 cut", CheckedAt: t0})
	_, _ = s.AddEvent(2, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonUpgrade}, t0)
	for i := 0; i < MaxTries; i++ {
		_, _, _ = s.Take(t0)
		s = open(t, dir, t0) // killed every time
	}
	if s.GaveUp == nil {
		t.Fatal("given up")
	}
	r := s.Snapshot().Albums[10]
	if r.GaveUp || r.FilesKey != "k10" || r.Result != "fail" || r.Checks != 1 {
		t.Fatalf("the real verdict stays: %+v", r)
	}
}

func TestResolveFoldsSameAlbum(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, SlotIDs: []int64{5}, Reason: ReasonImport}, t0)
	_, _ = s.AddEvent(2, Job{ArtistID: 1, AlbumID: 10, FileIDs: []int64{77}, Reason: ReasonUpgrade}, t0.Add(time.Hour))
	j, ok, _ := s.Take(t0)
	if !ok || j.AlbumID != 0 {
		t.Fatal(j)
	}
	if err := s.Resolve(10); err != nil {
		t.Fatal(err)
	}
	d := s.Snapshot()
	if len(d.Queue) != 0 || d.Current.AlbumID != 10 || !slices.Equal(d.Current.EventIDs, []int64{1, 2}) || !slices.Equal(d.Current.FileIDs, []int64{77}) {
		t.Fatalf("%+v", d)
	}
}

func TestCheckedAndCounts(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonImport}, t0)
	_, _, _ = s.Take(t0)
	_ = s.Finish(AlbumRecord{FilesKey: "a", Result: "fail", CheckedAt: t0})
	if _, ok := s.Checked(10, "a"); !ok {
		t.Fatal("same files: checked")
	}
	if _, ok := s.Checked(10, "b"); ok {
		t.Fatal("new files: not checked")
	}
	if _, ok := s.Checked(10, ""); ok {
		t.Fatal("no files: never 'checked'")
	}
	_, _ = s.AddEvent(2, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonUpgrade}, t0)
	_, _, _ = s.Take(t0)
	_ = s.Finish(AlbumRecord{FilesKey: "b", Result: "pass", CheckedAt: t0})
	if r := s.Snapshot().Albums[10]; r.Checks != 2 || r.Reason != ReasonUpgrade || r.ArtistID != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestSweepCursor(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	if err := s.StartPass([]int64{3, 2}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetArtistAlbums(2, []int64{1}); err == nil {
		t.Fatal("only the current artist")
	}
	_ = s.SetArtistAlbums(3, []int64{31, 32})
	_ = s.SetArtistAlbums(3, []int64{99}) // a second listing keeps the first
	j, ok, _ := s.TakeSweep(t0)
	if !ok || j.AlbumID != 31 || j.Reason != ReasonSweep {
		t.Fatalf("%+v", j)
	}
	// Killed mid-check: retried from the queue, then the cursor moves once.
	s = open(t, dir, t0)
	j, ok, _ = s.Take(t0)
	if !ok || j.AlbumID != 31 {
		t.Fatalf("%+v", j)
	}
	_ = s.Finish(AlbumRecord{FilesKey: "k31", Result: "pass"})
	j, ok, _ = s.TakeSweep(t0)
	if !ok || j.AlbumID != 32 {
		t.Fatalf("cursor past 31: %+v", j)
	}
	_ = s.Skip()
	if _, ok, _ := s.TakeSweep(t0); ok {
		t.Fatal("artist done")
	}
	_ = s.NextArtist(t0)
	_ = s.SetArtistAlbums(2, nil)
	if _, ok, _ := s.TakeSweep(t0); ok {
		t.Fatal("no albums")
	}
	_ = s.NextArtist(t0.Add(time.Hour))
	sw := s.SweepState()
	if sw.ArtistPos != 2 || !sw.Finished.Equal(t0.Add(time.Hour)) || sw.Pass != 1 {
		t.Fatalf("%+v", sw)
	}
}

func TestRequeueIsNotAKill(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	_, _ = s.AddEvent(1, Job{ArtistID: 1, AlbumID: 10, Reason: ReasonImport}, t0)
	for i := 0; i < MaxTries+2; i++ {
		j, ok, _ := s.Take(t0.Add(time.Duration(i) * time.Hour))
		if !ok || j.Tries != 1 {
			t.Fatalf("try %d: %+v", i, j)
		}
		_ = s.Requeue(t0.Add(time.Duration(i+1) * time.Hour))
	}
	j, _, _ := s.Take(t0.Add(99 * time.Hour))
	_ = s.Finish(AlbumRecord{FilesKey: "k", Result: "pass"})
	if j.AlbumID != 10 || s.Snapshot().Albums[10].Result != "pass" {
		t.Fatal("requeues never count as kills")
	}
	_ = s.StartPass([]int64{1}, t0)
	_ = s.SetArtistAlbums(1, []int64{11})
	_, _, _ = s.TakeSweep(t0)
	_ = s.Requeue(t0)
	if s.Pending() != 0 {
		t.Fatalf("sweep requeue adds no queue job: %d", s.Pending())
	}
	if j, ok, _ := s.TakeSweep(t0); !ok || j.AlbumID != 11 {
		t.Fatal("the sweep offers it again")
	}
}

func TestSentBudget(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	for i := 0; i < 3; i++ {
		if !s.MaySend(t0, 3) {
			t.Fatal(i)
		}
		_ = s.Sent(t0.Add(time.Duration(i) * time.Minute))
	}
	s = open(t, dir, t0.Add(10*time.Minute)) // survives a restart, unlike the host's count
	if s.MaySend(t0.Add(10*time.Minute), 3) {
		t.Fatal("budget spent")
	}
	if !s.MaySend(t0.Add(61*time.Minute), 3) {
		t.Fatal("an hour later one is free")
	}
}

func TestMissed(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	_ = s.MarkMissed(24892)
	if s.Snapshot().Missed != 24892 {
		t.Fatal("missed")
	}
}

func TestSeenWindowBounded(t *testing.T) {
	s := open(t, t.TempDir(), t0)
	for i := int64(1); i <= seenMax+10; i++ {
		s.mu.Lock()
		s.markSeenLocked(i)
		s.mu.Unlock()
	}
	d := s.Snapshot()
	if len(d.Seen) != seenMax || d.MaxEvent != seenMax+10 || d.Seen[0] != 11 {
		t.Fatalf("%d %d %d", len(d.Seen), d.MaxEvent, d.Seen[0])
	}
}

func TestExpandAdoptIntoAlbums(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, t0)
	if _, err := s.AddEvent(900, Job{ArtistID: 42, Reason: ReasonAdopted}, t0); err != nil {
		t.Fatal(err)
	}
	// An import for album 2 is already waiting.
	if _, err := s.AddEvent(901, Job{ArtistID: 42, AlbumID: 2, Reason: ReasonImport}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Take(t0); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if err := s.Expand([]Job{{ArtistID: 42, AlbumID: 1, Reason: ReasonAdopted, Due: t0}, {ArtistID: 42, AlbumID: 2, Reason: ReasonAdopted, Due: t0}, {ArtistID: 42, AlbumID: 1, Reason: ReasonAdopted}}); err != nil {
		t.Fatal(err)
	}
	d := open(t, dir, t0).Snapshot() // survives a kill right after
	if d.Current != nil || len(d.Queue) != 2 {
		t.Fatalf("%+v %+v", d.Current, d.Queue)
	}
	if q := d.Queue[0]; q.Key != "album:1" || q.Tries != 0 || !slices.Equal(q.EventIDs, []int64{900}) {
		t.Fatalf("new album job first, carrying the adopt event: %+v", q)
	}
	if q := d.Queue[1]; q.Key != "album:2" || q.Reason != ReasonImport || !slices.Equal(q.EventIDs, []int64{901, 900}) {
		t.Fatalf("merged into the waiting import: %+v", q)
	}
	if err := open(t, dir, t0).Expand(nil); err == nil {
		t.Fatal("nothing running")
	}
}
