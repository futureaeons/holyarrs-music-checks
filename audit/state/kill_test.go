package state

import (
	"bufio"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The kill harness runs a worker that drains events and sweeps a fake
// library in a child process, SIGKILLs it at random moments (as HolyArrs
// stops a plugin), restarts it, and repeats until a child finishes on its
// own. Then it checks what PLAN §7.2 package 2 asks: no album lost (every
// album has a verdict), none checked twice (one verdict each, and no check
// ever started after its album's verdict was recorded).

const childEnv = "MCHECK_STATE_CHILD"

func TestMain(m *testing.M) {
	if dir := os.Getenv(childEnv); dir != "" {
		os.Exit(child(dir))
	}
	os.Exit(m.Run())
}

// Fake library: artist a (1..artists) has a%4+1 albums, ids a*100+k.
const artists = 60

func albumsOf(a int64) []int64 {
	var out []int64
	for k := int64(1); k <= a%4+1; k++ {
		out = append(out, a*100+k)
	}
	return out
}

func allAlbums() map[int64]bool {
	m := map[int64]bool{}
	for a := int64(1); a <= artists; a++ {
		for _, al := range albumsOf(a) {
			m[al] = true
		}
	}
	return m
}

func filesKey(album int64) string { return "k" + strconv.FormatInt(album, 10) }

// events are replayed in full on every start, as HolyArrs' catch-up may
// resend what the last run already queued. Some point at albums the sweep
// also reaches; three by-hand events share one album.
type fakeEvent struct {
	id     int64
	artist int64
	slot   int64 // slot id == album id in the fake
	hint   string
	reason string
}

func events() []fakeEvent {
	ev := []fakeEvent{
		{1001, 3, 301, "", ReasonImport}, {1002, 7, 701, "", ReasonImport}, {1003, 7, 702, "", ReasonPartly},
		{1004, 7, 702, "", ReasonUpgrade}, {1005, 12, 1201, "", ReasonImport}, {1006, 59, 5902, "", ReasonImport},
		{1007, 20, 2001, "Hand Album", ReasonByHand}, {1008, 20, 2001, "Hand Album", ReasonByHand}, {1009, 20, 2001, "Hand Album", ReasonByHand},
	}
	return append(ev, ev[0], ev[4]) // the same ids again
}

func child(dir string) int {
	log, err := os.OpenFile(filepath.Join(dir, "checks.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 2
	}
	note := func(f string, a ...any) {
		_, _ = fmt.Fprintf(log, f+"\n", a...)
		_ = log.Sync()
	}
	now := func() time.Time { return time.Now().UTC() }
	s, err := Open(dir, now())
	if err != nil {
		note("error open %v", err)
		return 2
	}
	pid := os.Getpid()
	for _, e := range events() {
		j := Job{ArtistID: e.artist, SlotIDs: []int64{e.slot}, Hint: e.hint, Reason: e.reason, Added: now()}
		if _, err := s.AddEvent(e.id, j, now()); err != nil {
			note("error add %v", err)
			return 2
		}
	}
	check := func(j Job) int {
		if j.AlbumID == 0 {
			if err := s.Resolve(j.SlotIDs[0]); err != nil {
				return 2
			}
			j.AlbumID = j.SlotIDs[0]
		}
		if _, done := s.Checked(j.AlbumID, filesKey(j.AlbumID)); done {
			note("skip %d %d", j.AlbumID, pid)
			if s.Skip() != nil {
				return 2
			}
			return 0
		}
		note("start %d %d", j.AlbumID, pid)
		// The "check": a little real work, so kills land inside it too.
		end := time.Now().Add(time.Duration(rand.IntN(3000)) * time.Microsecond)
		for time.Now().Before(end) {
		}
		if s.Finish(AlbumRecord{FilesKey: filesKey(j.AlbumID), Result: "pass", CheckedAt: now()}) != nil {
			return 2
		}
		note("done %d %d", j.AlbumID, pid)
		return 0
	}
	for {
		if j, ok, err := s.Take(now()); err != nil {
			return 2
		} else if ok {
			if rc := check(j); rc != 0 {
				return rc
			}
			continue
		}
		sw := s.SweepState()
		switch {
		case sw.Pass == 0:
			var as []int64
			for a := int64(artists); a >= 1; a-- {
				as = append(as, a)
			}
			if s.StartPass(as, now()) != nil {
				return 2
			}
		case sw.ArtistPos >= len(sw.Artists):
			note("finished %d", pid)
			_ = s.Close()
			return 0
		case sw.AlbumsFor != sw.Artists[sw.ArtistPos]:
			a := sw.Artists[sw.ArtistPos]
			if s.SetArtistAlbums(a, albumsOf(a)) != nil {
				return 2
			}
		default:
			j, ok, err := s.TakeSweep(now())
			if err != nil {
				return 2
			}
			if !ok {
				if s.NextArtist(now()) != nil {
					return 2
				}
				continue
			}
			if rc := check(j); rc != 0 {
				return rc
			}
		}
	}
}

func TestKillHarness(t *testing.T) {
	if testing.Short() {
		t.Skip("kill harness: skipped with -short")
	}
	dir := t.TempDir()
	seed := uint64(time.Now().UnixNano())
	if v := os.Getenv("MCHECK_KILL_SEED"); v != "" {
		seed, _ = strconv.ParseUint(v, 10, 64)
	}
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	t.Logf("seed %d (MCHECK_KILL_SEED to replay)", seed)
	const wantKills = 60
	kills, starts := 0, 0
	late := 320 * time.Millisecond // first late window: 400 ms, as before
	for done := false; !done; {
		if starts > 3000 {
			t.Fatalf("no finish after %d starts (%d kills)", starts, kills)
		}
		starts++
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), childEnv+"="+dir)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waited := make(chan error, 1)
		go func() { waited <- cmd.Wait() }()
		// Short delays early land in Open and the event replay; once enough
		// kills are in, the window grows by a quarter each start (capped at
		// 30 s) so a run finishes on any machine: a fixed 400 ms never let a
		// -race child on a loaded host get past start-up.
		max := 25 * time.Millisecond
		if kills >= wantKills {
			late = min(late+late/4, 30*time.Second)
			max = late
		}
		delay := time.Duration(rng.Int64N(int64(max)))
		select {
		case err := <-waited:
			if err != nil {
				t.Fatalf("child failed: %v (see %s)", err, filepath.Join(dir, "checks.log"))
			}
			done = true
		case <-time.After(delay):
			_ = cmd.Process.Signal(syscall.SIGKILL)
			if err := <-waited; err == nil {
				done = true // it finished just before the kill
			} else {
				kills++
			}
		}
	}
	if kills < wantKills {
		t.Fatalf("only %d kills; the run finished too soon to prove anything", kills)
	}

	// What the log says happened.
	f, err := os.Open(filepath.Join(dir, "checks.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	doneAt := map[int64]int{}
	started := map[int64]int{}
	var midCheck, skips int
	line := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line++
		fs := strings.Fields(sc.Text())
		if len(fs) < 2 {
			continue // a line torn by a kill
		}
		if fs[0] == "error" {
			t.Fatalf("child error: %s", sc.Text())
		}
		al, _ := strconv.ParseInt(fs[1], 10, 64)
		switch fs[0] {
		case "start":
			if _, ok := doneAt[al]; ok {
				t.Fatalf("album %d checked again after its verdict (log line %d)", al, line)
			}
			started[al]++
		case "done":
			if _, ok := doneAt[al]; ok {
				t.Fatalf("album %d finished twice", al)
			}
			doneAt[al] = line
		case "skip":
			skips++
		}
	}
	for _, n := range started {
		if n > 1 {
			midCheck += n - 1
		}
	}

	// What the state says.
	s, err := Open(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d := s.Snapshot()
	want := allAlbums()
	if len(d.Albums) != len(want) {
		t.Fatalf("%d verdicts for %d albums", len(d.Albums), len(want))
	}
	gaveUp := 0
	for al := range want {
		r, ok := d.Albums[al]
		switch {
		case !ok:
			t.Fatalf("album %d lost", al)
		case r.GaveUp:
			// Killed MaxTries times in a row (kills here come every few ms).
			// Allowed, never a verdict, and no check of it may have finished.
			gaveUp++
			if _, done := doneAt[al]; done || r.Checks != 0 || r.FilesKey != "" {
				t.Fatalf("album %d: give-up over a finished check: %+v", al, r)
			}
		case r.Checks != 1:
			t.Fatalf("album %d has %d verdicts", al, r.Checks)
		case r.FilesKey != filesKey(al) || r.Result != "pass":
			t.Fatalf("album %d: %+v", al, r)
		}
	}
	if len(d.Queue) != 0 || d.Current != nil || s.WasKilled {
		t.Fatalf("ends clean: queue %d current %v killed %v", len(d.Queue), d.Current, s.WasKilled)
	}
	for _, e := range events() {
		if !s.seenLocked(e.id) {
			t.Fatalf("event %d never taken", e.id)
		}
	}
	// Which job (event or sweep) checked an album depends on where the kills
	// fell (a given-up event job leaves the album to the sweep), so reasons
	// are not asserted here; coalescing is pinned by TestAddEventDedupeAndMerge.
	t.Logf("%d starts, %d SIGKILLs (%d seen as kills by Open), %d checks cut mid-way and redone, %d skipped as already checked, %d albums: %d with one verdict, %d given up after %d kills",
		starts, kills, d.Killed, midCheck, skips, len(d.Albums), len(d.Albums)-gaveUp, gaveUp, MaxTries)
}
