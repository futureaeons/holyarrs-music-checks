package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// Event lines and API answers are package 1's synthetic fixtures in the
// HolyArrs 1.3.6 shapes (holyarrs/testdata/README.md): artist 42 "Lab
// Lanterns" has albums 9001 Small Hours (3 files), 9002 First Light (2
// files) and 9003 (no files); artist 40 has no album list.
var (
	eventsDir = filepath.Join("..", "holyarrs", "testdata", "events")
	apiDir    = filepath.Join("..", "holyarrs", "testdata", "api")
)

const tracks9001 = "GET /api/v1/albums/9001/tracks"

type check struct {
	album  int64
	reason string
}

// checkAt is when the recorder saw each check, in order.
type checkAt = time.Time

type rig struct {
	t      *testing.T
	dir    string
	f      *holyarrstest.Server
	c      *holyarrs.Client
	st     *state.Store
	a      *Auditor
	cfg    Config
	mu     sync.Mutex
	checks []check
	at     []checkAt
	cancel context.CancelFunc
	done   chan error
}

// newRig opens a fresh state in a temp folder and an auditor over the
// fake. Unless cfg.Check is set, checks are recorded and pass.
func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), f: holyarrstest.New(t, apiDir)}
	r.c = holyarrs.New(r.f.URL, holyarrstest.Token)
	r.c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	if cfg.Settle == 0 {
		cfg.Settle = 20 * time.Millisecond
	}
	if cfg.RetryAfter == 0 {
		cfg.RetryAfter = 20 * time.Millisecond
	}
	if cfg.SweepStep == 0 {
		cfg.SweepStep = time.Millisecond
	}
	r.cfg = cfg
	r.open()
	return r
}

// open (re)opens the state and makes a new auditor, as a plugin start does.
func (r *rig) open() {
	r.t.Helper()
	st, err := state.Open(r.dir, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	r.st = st
	cfg := r.cfg
	if cfg.Check == nil {
		cfg.Check = func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
			r.mu.Lock()
			r.checks = append(r.checks, check{t.Album.ID, t.Reason})
			r.at = append(r.at, time.Now())
			r.mu.Unlock()
			return musiccheck.Verdict{Result: musiccheck.Pass}, nil
		}
	}
	r.a = New(st, r.c, cfg)
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan error, 1)
	go func() { r.done <- r.a.Run(ctx) }()
	r.t.Cleanup(r.stop)
}

func (r *rig) stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	if err := <-r.done; err != nil {
		r.t.Errorf("run: %v", err)
	}
	r.cancel = nil
}

// feed sends recorded event files through Intake, as stdin would.
func (r *rig) feed(files ...string) {
	r.t.Helper()
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(eventsDir, f))
		if err != nil {
			r.t.Fatal(err)
		}
		r.feedBytes(b)
	}
}

func (r *rig) feedBytes(b []byte) {
	r.t.Helper()
	if err := r.a.Intake(bytes.NewReader(b)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) got() []check {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.checks)
}

func (r *rig) waitChecks(n int) []check {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.got()) < n {
		if time.Now().After(deadline) {
			r.t.Fatalf("waited for %d checks, have %v", n, r.got())
		}
		time.Sleep(2 * time.Millisecond)
	}
	return r.got()
}

// quiet waits for the queue to drain and then a few settle times more, and
// returns the checks: nothing further may happen.
func (r *rig) quiet() []check {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.st.Pending() > 0 || r.st.Snapshot().Current != nil {
		if time.Now().After(deadline) {
			r.t.Fatalf("queue never drained: %d pending", r.st.Pending())
		}
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(5 * r.cfg.Settle)
	return r.got()
}

// lineWithID is the first line of an event file with its id replaced (a
// later event of the same shape).
func lineWithID(t *testing.T, file string, id int64) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(eventsDir, file))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(bytes.SplitN(b, []byte("\n"), 2)[0], &m); err != nil {
		t.Fatal(err)
	}
	m["id"], _ = json.Marshal(id)
	out, _ := json.Marshal(m)
	return append(out, '\n')
}

// tracksWith is an album's recorded tracks with the file of some track ids
// taken away (nil) or replaced.
func tracksWith(t *testing.T, album int64, files map[int64]*int64) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apiDir, "tracks_"+strconv.FormatInt(album, 10)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var at holyarrs.AlbumTracks
	if err := json.Unmarshal(b, &at); err != nil {
		t.Fatal(err)
	}
	for i, tr := range at.Tracks {
		if f, ok := files[tr.ID]; ok {
			at.Tracks[i].Slots[0].FileID = f
		}
	}
	out, _ := json.Marshal(at)
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ptr(n int64) *int64 { return &n }

func TestImportChecksOnceAfterSettle(t *testing.T) {
	r := newRig(t, Config{Settle: 150 * time.Millisecond})
	r.start()
	r.feed("import_done.jsonl")
	time.Sleep(50 * time.Millisecond)
	if n := len(r.got()); n != 0 {
		t.Fatalf("checked before the settle delay: %d", n)
	}
	got := r.waitChecks(1)
	if got[0] != (check{9001, state.ReasonImport}) {
		t.Fatalf("%+v", got)
	}
	if got := r.quiet(); len(got) != 1 {
		t.Fatalf("one import, one check: %v", got)
	}
	rec := r.st.Snapshot().Albums[9001]
	if rec.Result != "pass" || rec.Checks != 1 || rec.Name != "Small Hours" || rec.FilesKey == "" {
		t.Fatalf("%+v", rec)
	}
}

func TestByHandEventsBecomeOneCheck(t *testing.T) {
	// Wide margins: a sleep that overshoots under CPU load must not outrun
	// the settle delay (gap 150 ms vs settle 300 ms; a 100/70 pair failed
	// at 6 busy cores).
	const settle = 300 * time.Millisecond
	r := newRig(t, Config{Settle: settle})
	r.start()
	b, _ := os.ReadFile(filepath.Join(eventsDir, "by_hand.jsonl"))
	// One event per file, arriving over longer than the settle delay: each
	// one moves the settle time on, so the album is checked once, a settle
	// delay after the last (not after the first, with later files missing).
	var last time.Time
	for _, l := range bytes.SplitAfter(b, []byte("\n")) {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		// Stamp before feeding: under load feedBytes can return after the
		// settle timer has already fired, which made a late stamp look like
		// a check that ran before the last event.
		last = time.Now()
		r.feedBytes(l)
		time.Sleep(150 * time.Millisecond)
	}
	got := r.quiet()
	if len(got) != 1 || got[0] != (check{9001, state.ReasonByHand}) {
		t.Fatalf("%+v", got)
	}
	r.mu.Lock()
	at := r.at[0]
	r.mu.Unlock()
	if at.Before(last.Add(settle * 9 / 10)) {
		t.Fatalf("checked %v after the last event; settle is %v", at.Sub(last), settle)
	}
	d := r.st.Snapshot()
	if d.MaxEvent != 25002 || d.Albums[9001].Checks != 1 {
		t.Fatalf("max event %d, %+v", d.MaxEvent, d.Albums[9001])
	}
}

func TestPartlyDoneThenRepack(t *testing.T) {
	r := newRig(t, Config{})
	// Partly done: track 3 has no file yet.
	r.f.Set(tracks9001, tracksWith(t, 9001, map[int64]*int64{503: nil}))
	r.start()
	r.feed("import_partly_done.jsonl")
	if got := r.waitChecks(1); got[0] != (check{9001, state.ReasonPartly}) {
		t.Fatalf("%+v", got)
	}
	first := r.st.Snapshot().Albums[9001].FilesKey
	// The repack lands the last track: new files, a second check.
	r.f.Set(tracks9001, must(os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))))
	r.feed("import_done.jsonl")
	if got := r.waitChecks(2); got[1] != (check{9001, state.ReasonImport}) {
		t.Fatalf("%+v", got)
	}
	// The same event again (catch-up), and new events for the same files:
	// neither checks again.
	r.feed("import_done.jsonl", "by_hand.jsonl")
	if got := r.quiet(); len(got) != 2 {
		t.Fatalf("same files checked twice: %v", got)
	}
	rec := r.st.Snapshot().Albums[9001]
	if rec.Checks != 2 || rec.FilesKey == first {
		t.Fatalf("%+v (first key %s)", rec, first)
	}
}

// The recorded Depeche Mode vinyl imports: HolyArrs placed A1 only and left
// the rest of the download, still calling it import_done. The file there
// passes, but the album is not whole: unsure, with the reason first.
func TestImportThatLeftAudioIsUnsure(t *testing.T) {
	waitAlbum := func(r *rig, id int64, checks int) state.AlbumRecord {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if a, ok := r.st.Snapshot().Albums[id]; ok && a.Checks >= checks {
				return a
			}
			if time.Now().After(deadline) {
				t.Fatalf("album %d not checked %d times: %+v", id, checks, r.st.Snapshot().Albums)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	const note = "import left 2 audio files of the download unplaced; 2 of 3 tracks have no file"
	r := newRig(t, Config{})
	r.f.Set(tracks9001, tracksWith(t, 9001, map[int64]*int64{502: nil, 503: nil}))
	r.start()
	r.feed("import_left_out.jsonl")
	a := waitAlbum(r, 9001, 1)
	if a.Result != "unsure" || a.Why != note || a.Tell || a.Reason != state.ReasonImport {
		t.Fatalf("%+v", a)
	}
	// Fixing the import fills the album: the next import passes, its own
	// skipped .nfo is not audio.
	r.f.Set(tracks9001, must(os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))))
	r.feed("import_done.jsonl")
	if a := waitAlbum(r, 9001, 2); a.Result != "pass" || a.Why != "" {
		t.Fatalf("after the repack: %+v", a)
	}
	r.stop()

	// Audio left beside an album that is complete (bonus tracks, a second
	// rip): nothing is missing, so it stays a pass.
	r2 := newRig(t, Config{})
	r2.start()
	r2.feed("import_left_out.jsonl")
	if a := waitAlbum(r2, 9001, 1); a.Result != "pass" || a.Why != "" {
		t.Fatalf("complete album: %+v", a)
	}
	r2.stop()

	// A second event for the album inside the settle delay merges into the
	// same check and does not wipe what the first said.
	r4 := newRig(t, Config{Settle: 100 * time.Millisecond})
	r4.f.Set(tracks9001, tracksWith(t, 9001, map[int64]*int64{502: nil, 503: nil}))
	r4.start()
	r4.feed("import_done.jsonl", "import_left_out.jsonl")
	if a := waitAlbum(r4, 9001, 1); a.Result != "unsure" || a.Why != note || len(r4.quiet()) != 1 {
		t.Fatalf("merged: %+v", a)
	}
	r4.stop()

	// A fail stays a fail and is still told; the note leads its reason.
	r3 := newRig(t, Config{Check: func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
		v := musiccheck.Verdict{Result: musiccheck.Fail}
		v.Reasons = []string{"x.flac: damaged"}
		return v, nil
	}})
	r3.f.Set(tracks9001, tracksWith(t, 9001, map[int64]*int64{502: nil, 503: nil}))
	r3.start()
	r3.feed("import_left_out.jsonl")
	if a := waitAlbum(r3, 9001, 1); a.Result != "fail" || !a.Tell || a.Why != note+"; files: x.flac: damaged" {
		t.Fatalf("fail: %+v", a)
	}
}

// By hand over an album already held (recorded live as 9 import_done marked
// upgraded + 9 file_replaced within a second): one check, reason upgrade.
func TestByHandUpgradeIsOneCheck(t *testing.T) {
	r := newRig(t, Config{Settle: 100 * time.Millisecond})
	r.start()
	r.feed("by_hand_upgrade.jsonl")
	got := r.quiet()
	if len(got) != 1 || got[0] != (check{9001, state.ReasonUpgrade}) {
		t.Fatalf("%+v", got)
	}
	if d := r.st.Snapshot(); d.MaxEvent != 25107 || d.Albums[9001].Checks != 1 {
		t.Fatalf("max event %d, %+v", d.MaxEvent, d.Albums[9001])
	}
}

// Lines recorded off the live plugin's stdin (private corpus, gated):
// every music event turns into a job, none is dropped as unreadable or
// "without slot or file ids".
func TestRecordedEventsAllBecomeJobs(t *testing.T) {
	path := os.Getenv("MCHECK_EVENTS")
	if path == "" {
		t.Skip("MCHECK_EVENTS (recorded events.jsonl) not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Config{})
	kinds := map[string]int{}
	for i, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		l, err := holyarrs.ParseLine(line)
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		j, ok := r.a.jobFor(l)
		if !ok {
			t.Errorf("line %d (id %d, %s): no job", i+1, l.ID, l.Event)
			continue
		}
		kinds[l.Event+"/"+string(j.Reason)]++
	}
	t.Logf("jobs by event/reason: %v", kinds)
}

func TestUpgradeFoundByNewFile(t *testing.T) {
	r := newRig(t, Config{})
	r.start()
	r.feed("upgraded.jsonl")
	got := r.waitChecks(1)
	if got[0] != (check{9001, state.ReasonUpgrade}) {
		t.Fatalf("%+v", got)
	}
}

func TestAdoptedChecksAlbumsWhoseFilesChanged(t *testing.T) {
	r := newRig(t, Config{})
	r.start()
	r.feed("adopted.jsonl") // the new-artist adopt, then a rescan with nothing new
	got := r.quiet()
	slices.SortFunc(got, func(a, b check) int { return int(a.album - b.album) })
	if !slices.Equal(got, []check{{9001, state.ReasonAdopted}, {9002, state.ReasonAdopted}}) {
		t.Fatalf("albums with files, once each (9003 has none): %+v", got)
	}
	// Lidarr replaces First Light's files; the next rescan event checks it
	// and only it.
	r.f.Set("GET /api/v1/albums/9002/tracks", tracksWith(t, 9002, map[int64]*int64{601: ptr(81001), 602: ptr(81002)}))
	r.feedBytes(lineWithID(t, "adopted.jsonl", 26000))
	got = r.quiet()
	if len(got) != 3 || got[2] != (check{9002, state.ReasonAdopted}) {
		t.Fatalf("%+v", got)
	}
}

func TestCatchUpAndMissedLine(t *testing.T) {
	r := newRig(t, Config{})
	r.start()
	// stream.jsonl: an adopt, junk and blank lines, an import sent twice, an
	// event we did not ask for, and the missed line.
	r.feed("stream.jsonl")
	got := r.quiet()
	albums := map[int64]int{}
	for _, c := range got {
		albums[c.album]++
	}
	if len(got) != 2 || albums[9001] != 1 || albums[9002] != 1 {
		t.Fatalf("each album once: %+v", got)
	}
	d := r.st.Snapshot()
	if d.Missed != 24892 || d.MaxEvent != 24892 {
		t.Fatalf("missed %d max %d", d.Missed, d.MaxEvent)
	}
	// Restart (no clean stop), and HolyArrs' catch-up sends it all again.
	r.stop()
	r.open()
	if !r.st.WasKilled {
		t.Fatal("a stop without Close reads as killed")
	}
	r.start()
	r.feed("stream.jsonl")
	if got := r.quiet(); len(got) != 2 {
		t.Fatalf("catch-up checked again: %+v", got)
	}
}

func TestIgnoresFilmsTestsAndJunk(t *testing.T) {
	r := newRig(t, Config{})
	lines := []string{
		`{"event":"library.import","id":1,"delivery":"d","at":"2026-11-28T00:00:00Z","payload":{"moment":"import","event_kind":"import_done","subject":"s","text":"","at":"2026-11-28T00:00:00Z","movie":{"id":7},"data":{"slot_ids":[1]}}}`,
		`{"event":"library.import","id":2,"delivery":"d","at":"2026-11-28T00:00:00Z","payload":{"moment":"import","subject":"s","text":"","at":"2026-11-28T00:00:00Z","test":true,"artist":{"id":42,"name":"x"},"data":{"slot_ids":[501]}}}`,
		`{"event":"library.import","id":3,"delivery":"d","at":"2026-11-28T00:00:00Z","payload":{"moment":"import","subject":"s","text":"","at":"2026-11-28T00:00:00Z","artist":{"id":42,"name":"x"}}}`,
		`{"event":"library.import","id":4,"delivery":"d","at":"2026-11-28T00:00:00Z","payload":null}`,
		`{"event":"library.file_missing","id":5,"delivery":"d","at":"2026-11-28T00:00:00Z","payload":{}}`,
		strings.Repeat("x", maxLine+10), // too long, skipped whole
		`{"event":"library.import","id":6`,
	}
	r.feedBytes([]byte(strings.Join(lines, "\n")))
	if n := r.st.Pending(); n != 0 {
		t.Fatalf("%d jobs from lines that ask for none", n)
	}
	r.feedBytes(lineWithID(t, "import_done.jsonl", 7)) // and a good line still works
	if n := r.st.Pending(); n != 1 {
		t.Fatalf("pending %d", n)
	}
}

func TestEventsGoBeforeTheSweep(t *testing.T) {
	r := newRig(t, Config{Settle: time.Millisecond, SweepPerHour: 1_000_000})
	r.feed("import_done.jsonl")
	time.Sleep(5 * time.Millisecond) // due before the worker starts
	r.start()
	got := r.waitChecks(2)
	if !slices.Equal(got, []check{{9001, state.ReasonImport}, {9002, state.ReasonSweep}}) {
		t.Fatalf("event first, then the sweep (9001 already checked): %+v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.st.SweepState().Finished.IsZero() {
		if time.Now().After(deadline) {
			t.Fatalf("pass never finished: %+v", r.st.SweepState())
		}
		time.Sleep(2 * time.Millisecond)
	}
	sw := r.st.SweepState()
	if sw.Pass != 1 || !slices.Equal(sw.Artists, []int64{42, 40}) {
		t.Fatalf("one pass, newest artist first, films and shows left out: %+v", sw)
	}
	if len(r.quiet()) != 2 {
		t.Fatalf("a finished pass rests for PassGap: %v", r.got())
	}
	if rec := r.st.Snapshot().Albums[9002]; rec.Reason != state.ReasonSweep {
		t.Fatalf("%+v", rec)
	}
}

func TestSweepOnlyInsideItsHours(t *testing.T) {
	h := time.Now().Hour()
	w := Window{Start: (h + 2) % 24, End: (h + 3) % 24}
	r := newRig(t, Config{SweepPerHour: 1_000_000, SweepHours: w})
	r.start()
	r.feed("import_done.jsonl")
	got := r.quiet()
	time.Sleep(50 * time.Millisecond)
	if len(got) != 1 || r.f.Calls("GET /api/v1/titles") != 0 {
		t.Fatalf("outside %v: events only, no sweep: %v, %d title lists", w, got, r.f.Calls("GET /api/v1/titles"))
	}
	r.stop()

	// The same, with the clock inside the window.
	in := time.Now()
	in = time.Date(in.Year(), in.Month(), in.Day(), w.Start, 30, 0, 0, in.Location())
	offset := time.Until(in)
	r2 := newRig(t, Config{SweepPerHour: 1_000_000, SweepHours: w, Now: func() time.Time { return time.Now().Add(offset) }})
	r2.start()
	if got := r2.waitChecks(2); got[0].reason != state.ReasonSweep {
		t.Fatalf("%+v", got)
	}
}

func TestSweepPace(t *testing.T) {
	// 3600 an hour = one check a second: in 300 ms only the first.
	r := newRig(t, Config{SweepPerHour: 3600})
	r.start()
	r.waitChecks(1)
	time.Sleep(300 * time.Millisecond)
	if n := len(r.got()); n != 1 {
		t.Fatalf("paced to one a second: %d", n)
	}
}

// The pace counts from a check's start, so a check's own time does not
// slow the sweep: 3600 an hour with 600 ms checks still starts one a
// second (finish-based pacing gave 1.6 s, i.e. ~17/h live at 30/h).
func TestSweepPaceFromStart(t *testing.T) {
	var mu sync.Mutex
	var starts []time.Time
	r := newRig(t, Config{SweepPerHour: 3600, Check: func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(600 * time.Millisecond):
		}
		return musiccheck.Verdict{Result: musiccheck.Pass}, nil
	}})
	r.start()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(starts)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d checks started", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if gap := starts[1].Sub(starts[0]); gap < 950*time.Millisecond || gap > 1300*time.Millisecond {
		t.Fatalf("second check started %v after the first; want ~1 s", gap)
	}
}

// Only a failed import goes in the outbox: unsure and pass never, and an
// adopt's or the sweep's fail waits for the daily summary (PLAN §5 Tells).
func TestOnlyFailedImportsAreTold(t *testing.T) {
	verdict := map[int64]musiccheck.Status{9001: musiccheck.Fail, 9002: musiccheck.Unsure}
	r := newRig(t, Config{Check: func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
		return musiccheck.Verdict{Result: verdict[t.Album.ID]}, nil
	}})
	r.start()
	r.feed("adopted.jsonl")
	deadline := time.Now().Add(5 * time.Second)
	for len(r.st.Snapshot().Albums) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", r.st.Snapshot().Albums)
		}
		time.Sleep(2 * time.Millisecond)
	}
	d := r.st.Snapshot()
	if a := d.Albums[9001]; a.Result != "fail" || a.Tell || a.Artist != "Lab Lanterns" {
		t.Fatalf("failed adopt in the outbox: %+v", a)
	}
	if d.Albums[9002].Tell {
		t.Fatal("unsure was told")
	}
	r.stop()

	// The sweep finds the same kind of fail: recorded, not told.
	r2 := newRig(t, Config{SweepPerHour: 1_000_000, Check: func(ctx context.Context, t Target) (musiccheck.Verdict, error) {
		return musiccheck.Verdict{Result: musiccheck.Fail}, nil
	}})
	r2.start()
	deadline = time.Now().Add(5 * time.Second)
	for len(r2.st.Snapshot().Albums) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", r2.st.Snapshot().Albums)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for id, a := range r2.st.Snapshot().Albums {
		if a.Reason != state.ReasonSweep || a.Result != "fail" || a.Tell {
			t.Fatalf("sweep album %d: %+v", id, a)
		}
	}
}

func TestWhyNamesTheFileAndTrack(t *testing.T) {
	v := musiccheck.Verdict{Result: musiccheck.Fail,
		Files: []musiccheck.FileResult{{Path: "A/2020 - B/01 - x.flac", Integrity: musiccheck.Pass},
			{Path: "A/2020 - B/02 - y.flac", Integrity: musiccheck.Fail}}}
	v.Reasons = []string{"1 of 2 files damaged"}
	v.Files[1].Reasons = []string{"truncated: 50% of the samples missing"}
	v.Shape = &musiccheck.ShapeResult{Status: musiccheck.Fail, Tracks: []musiccheck.ShapeTrack{
		{Disc: 1, Number: 1, Status: musiccheck.Pass}, {Disc: 1, Number: 2, Status: musiccheck.Fail, Expected: 241.5, Actual: 30.2}}}
	v.Shape.Reasons = []string{"1 of 2 tracks have the wrong length"}
	v.Identity = &musiccheck.IdentityResult{Status: musiccheck.Unknown}
	v.Identity.Notes = []string{"identity not checked for m4a"}
	want := "files: 1 of 2 files damaged, 02 - y.flac: truncated: 50% of the samples missing; " +
		"shape: 1 of 2 tracks have the wrong length, track 1-02 0:30, expected 4:02; identity not checked for m4a"
	if got := Why(v); got != want {
		t.Fatalf("\ngot  %q\nwant %q", got, want)
	}
	v.Reasons = []string{strings.Repeat("é", 2*WhyMax)}
	if got := Why(v); utf8.RuneCountInString(got) != WhyMax || !strings.HasSuffix(got, "…") {
		t.Fatalf("cap: %d runes", utf8.RuneCountInString(got))
	}
}

func TestWindow(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 11, 28, h, 15, 0, 0, time.UTC) }
	for _, tc := range []struct {
		s    string
		in   []int
		out  []int
		next string // NextStart from 12:15
	}{
		{"01-07", []int{1, 6}, []int{0, 7, 12}, "2026-11-29T01:00:00Z"},
		{"22-06", []int{22, 23, 0, 5}, []int{6, 12, 21}, "2026-11-28T22:00:00Z"},
		{"", []int{0, 12, 23}, nil, "2026-11-28T12:15:00Z"},
		{"0-24", []int{0, 23}, nil, "2026-11-28T12:15:00Z"},
	} {
		w, err := ParseWindow(tc.s)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range tc.in {
			if !w.Contains(at(h)) {
				t.Fatalf("%q should hold %d", tc.s, h)
			}
		}
		for _, h := range tc.out {
			if w.Contains(at(h)) {
				t.Fatalf("%q should not hold %d", tc.s, h)
			}
		}
		if got := w.NextStart(at(12)).Format(time.RFC3339); got != tc.next {
			t.Fatalf("%q next %s", tc.s, got)
		}
	}
	for _, bad := range []string{"7", "a-b", "25-3", "-1-4"} {
		if _, err := ParseWindow(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestHolyArrsDownIsRetriedNotLost(t *testing.T) {
	r := newRig(t, Config{})
	r.f.Fail("GET /api/v1/titles/42/albums", 503, 503, 503, 503, 503) // one full call's tries
	r.start()
	r.feed("import_done.jsonl")
	if got := r.waitChecks(1); got[0].album != 9001 {
		t.Fatalf("%+v", got)
	}
	r.quiet()
	if n := r.f.Calls("GET /api/v1/titles/42/albums"); n < 6 {
		t.Fatalf("albums called %d times", n)
	}
	if d := r.st.Snapshot(); d.Albums[9001].Checks != 1 || d.Killed != 0 {
		t.Fatalf("%+v", d.Albums[9001])
	}
}

func TestRevokedTokenStopsTheWorker(t *testing.T) {
	r := newRig(t, Config{})
	r.f.Fail("GET /api/v1/titles/42/albums", 401)
	r.feed("import_done.jsonl")
	time.Sleep(30 * time.Millisecond)
	err := r.a.Run(context.Background())
	if !errors.Is(err, holyarrs.ErrRevoked) {
		t.Fatalf("%v", err)
	}
	d := r.st.Snapshot()
	if d.Current != nil || len(d.Queue) != 1 || d.Queue[0].Tries != 0 {
		t.Fatalf("the job waits for the next start, untouched: %+v %+v", d.Current, d.Queue)
	}
}

func TestKilledCheckResumesOnce(t *testing.T) {
	r := newRig(t, Config{})
	r.feed("import_done.jsonl")
	time.Sleep(30 * time.Millisecond)
	// A start takes the job, then dies mid-check (no Finish, no Close).
	if _, ok, err := r.st.Take(time.Now()); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	r.open()
	if r.st.Requeued == nil {
		t.Fatal("the killed check goes back to the queue")
	}
	r.start()
	r.feed("import_done.jsonl") // catch-up resends it
	if got := r.quiet(); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

// The real engine over golden files: two music roots (the album is in the
// second), one clean album and one with a damaged file.
func TestEngineOverGrantedRoots(t *testing.T) {
	golden := func(src string) *fstest.MapFile {
		b, err := os.ReadFile(filepath.Join("..", "testdata", "golden", src))
		if err != nil {
			t.Fatal(err)
		}
		return &fstest.MapFile{Data: b}
	}
	test := fstest.MapFS{
		"Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac": golden("clean.flac"),
		"Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac":  golden("clean.flac"),
		"Lab Lanterns/2025 - Small Hours/03 - Small Hours.flac":  golden("clean.flac"),
		"Lab Lanterns/2021 - First Light/01 - Dawn.flac":         golden("clean.flac"),
		"Lab Lanterns/2021 - First Light/02 - Noon.flac":         golden("trunc50.flac"),
	}
	var mu sync.Mutex
	verdicts := map[int64]musiccheck.Verdict{}
	r := newRig(t, Config{
		Roots:   []Root{{Name: "music", FS: fstest.MapFS{"Other/x/01.flac": golden("clean.flac")}}, {Name: "test_music", FS: test}},
		Options: musiccheck.Options{Level: musiccheck.LevelIntegrity},
		OnVerdict: func(f Finding) {
			mu.Lock()
			verdicts[f.Target.Album.ID] = f.Verdict
			mu.Unlock()
		},
	})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feed("adopted.jsonl")
	deadline := time.Now().Add(10 * time.Second)
	for len(r.st.Snapshot().Albums) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", r.st.Snapshot().Albums)
		}
		time.Sleep(5 * time.Millisecond)
	}
	d := r.st.Snapshot()
	if d.Albums[9001].Result != "pass" || d.Albums[9002].Result != "fail" {
		t.Fatalf("%+v", d.Albums)
	}
	if !strings.Contains(d.Albums[9002].Why, "1 of 2 files damaged") {
		t.Fatalf("why: %q", d.Albums[9002].Why)
	}
	mu.Lock()
	defer mu.Unlock()
	if v := verdicts[9001]; v.Locate == nil || v.Locate.Found != 3 || v.AlbumDir != "Lab Lanterns/2025 - Small Hours" {
		t.Fatalf("%+v", v.Locate)
	}
}
