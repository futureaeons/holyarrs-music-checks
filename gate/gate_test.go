package gate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// Fixtures: holyarrs/testdata (synthetic, 1.3.28 shapes; README there).
// Download 3001 is artist 42's album 9001 "Small Hours", slots 501-503,
// expected lengths 213/242/295 s; pressing 19002 of it is 8 s a track, the
// length of the golden clips.
var (
	apiDir    = filepath.Join("..", "holyarrs", "testdata", "api")
	goldenDir = filepath.Join("..", "testdata", "golden")
)

const answerKey = "POST /api/v1/plugin-hooks/import-check"

type rig struct {
	t   *testing.T
	f   *holyarrstest.Server
	c   *holyarrs.Client
	st  *state.Store
	g   *Gate
	dl  string // the granted download folder
	cfg Config
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	r := &rig{t: t, f: holyarrstest.New(t, apiDir), dl: t.TempDir()}
	r.c = holyarrs.New(r.f.URL, holyarrstest.Token)
	r.c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	st, err := state.Open(t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.st = st
	cfg.Roots = []Root{{Name: "downloads", FS: os.DirFS(r.dl)}}
	cfg.Options.Level = musiccheck.LevelShape
	if cfg.Retry == nil {
		cfg.Retry = func(int) time.Duration { return time.Millisecond }
	}
	r.cfg = cfg
	r.g = New(st, r.c, cfg)
	return r
}

// put copies golden files into the download folder: dst -> golden name.
func (r *rig) put(files map[string]string) {
	r.t.Helper()
	for dst, src := range files {
		b, err := os.ReadFile(filepath.Join(goldenDir, src))
		if err != nil {
			r.t.Fatal(err)
		}
		p := filepath.Join(r.dl, filepath.FromSlash(dst))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
}

const album = "usenet/complete/Lab Lanterns - Small Hours [FLAC]/"

// job is an album job for download 3001 listing files (paths in the
// downloads folder) and tracks of secs seconds each.
func job(secs int, files ...string) []byte {
	j := map[string]any{"download_id": 3001, "release_id": 8801, "protocol": "usenet", "kind": "album",
		"title": "Lab Lanterns", "artist": "Lab Lanterns", "album": "Small Hours"}
	var ts []map[string]any
	for i, n := range []string{"Morning Bell", "Copper Wire", "Small Hours"} {
		ts = append(ts, map[string]any{"disc": 1, "number": i + 1, "title": n, "seconds": secs})
	}
	j["tracks"] = ts
	var fs []map[string]any
	for _, f := range files {
		fs = append(fs, map[string]any{"folder": "downloads", "path": f})
	}
	j["files"] = fs
	b, _ := json.Marshal(j)
	return b
}

var three = []string{album + "01 - Morning Bell.flac", album + "02 - Copper Wire.flac", album + "03 - Small Hours.flac"}

func (r *rig) cleanThree() {
	r.put(map[string]string{three[0]: "clean.flac", three[1]: "clean.flac", three[2]: "clean.flac"})
}

type sent struct {
	Job   string `json:"job"`
	Error string `json:"error"`
	Data  struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
	} `json:"data"`
}

// run starts the gate, pushes the jobs and waits for n answers.
func (r *rig) run(n int, jobs ...[]byte) []sent {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.g.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			r.t.Errorf("run: %v", err)
		}
	}()
	for i, j := range jobs {
		r.f.PushImportCheck("job"+string(rune('a'+i)), j)
	}
	deadline := time.Now().Add(20 * time.Second)
	for len(r.f.Bodies(answerKey)) < n {
		if time.Now().After(deadline) {
			r.t.Fatalf("waited for %d answers, have %d", n, len(r.f.Bodies(answerKey)))
		}
		time.Sleep(5 * time.Millisecond)
	}
	// the record is saved just after the answer
	time.Sleep(30 * time.Millisecond)
	var out []sent
	for _, b := range r.f.Bodies(answerKey) {
		var s sent
		if err := json.Unmarshal(b, &s); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (r *rig) gate() []state.GateRecord { return r.st.Snapshot().Gate }

func TestGoodDownloadPasses(t *testing.T) {
	r := newRig(t, Config{})
	r.cleanThree()
	got := r.run(1, job(8, append(three, album+"cover.jpg")...))
	if got[0].Job != "joba" || got[0].Data.Answer != "pass" || got[0].Error != "" {
		t.Fatalf("%+v", got[0])
	}
	g := r.gate()
	if len(g) != 1 || g[0].Answer != "pass" || g[0].Result != "pass" || g[0].Files != 3 || g[0].DownloadID != 3001 {
		t.Fatalf("%+v", g)
	}
}

func TestDamagedDownloadIsRejected(t *testing.T) {
	r := newRig(t, Config{})
	r.put(map[string]string{three[0]: "clean.flac", three[1]: "trunc50.flac", three[2]: "clean.flac"})
	got := r.run(1, job(8, three...))
	if got[0].Data.Answer != "reject" || !strings.Contains(got[0].Data.Reason, "02 - Copper Wire.flac") {
		t.Fatalf("%+v", got[0])
	}
	if g := r.gate(); g[0].Answer != "reject" || g[0].Result != "fail" || g[0].PressingID != 0 {
		t.Fatalf("%+v", g)
	}
}

func TestWrongLengthsAreRejected(t *testing.T) {
	r := newRig(t, Config{}) // no lookup: the job's own tracks
	r.cleanThree()
	got := r.run(1, job(213, three...))
	if got[0].Data.Answer != "reject" || !strings.Contains(got[0].Data.Reason, "shape:") {
		t.Fatalf("%+v", got[0])
	}
}

// With the lookup, files that fit another pressing of the album are held
// for the owner, naming it, not turned down.
func TestOtherPressingIsHeldForReview(t *testing.T) {
	r := newRig(t, Config{Lookup: true})
	r.cleanThree()
	got := r.run(1, job(213, three...))
	if got[0].Data.Answer != "review" || !strings.Contains(got[0].Data.Reason, "another pressing") {
		t.Fatalf("%+v", got[0])
	}
	g := r.gate()
	if g[0].AlbumID != 9001 || g[0].ArtistID != 42 || g[0].Key != "album:9001" || g[0].Result != "unsure" {
		t.Fatalf("%+v", g[0])
	}
	// the page's Use pressing and import button needs the pressing
	if g[0].PressingID != 19002 || g[0].PressingLabel == "" {
		t.Fatalf("pressing not recorded: %+v", g[0])
	}
	if r.f.Calls("GET /api/v1/downloads/view") != 1 || r.f.Calls("GET /api/v1/albums/9001") != 1 {
		t.Fatalf("lookup calls: view %d, album %d", r.f.Calls("GET /api/v1/downloads/view"), r.f.Calls("GET /api/v1/albums/9001"))
	}
}

// A lookup HolyArrs refuses (scope not approved) falls back to the job's
// tracks and isn't asked again.
func TestLookupRefusedFallsBack(t *testing.T) {
	r := newRig(t, Config{Lookup: true})
	r.f.Answer("GET /api/v1/downloads/view", 403, []byte(`{"error":"no"}`))
	r.cleanThree()
	got := r.run(2, job(8, three...), job(8, three...))
	for _, s := range got {
		if s.Data.Answer != "pass" {
			t.Fatalf("%+v", s)
		}
	}
	if n := r.f.Calls("GET /api/v1/downloads/view"); n != 1 {
		t.Fatalf("lookup asked %d times after a 403", n)
	}
}

func TestRejectCapHoldsForReview(t *testing.T) {
	r := newRig(t, Config{})
	key := nameKey("Lab Lanterns", "Small Hours")
	now := time.Now()
	for _, at := range []time.Time{now.Add(-8 * 24 * time.Hour), now.Add(-2 * 24 * time.Hour)} {
		if err := r.st.AddGate(state.GateRecord{At: at, Key: key, Answer: "reject"}); err != nil {
			t.Fatal(err)
		}
	}
	r.put(map[string]string{three[0]: "trunc50.flac", three[1]: "clean.flac", three[2]: "clean.flac"})
	// one reject inside the week: still under the cap of 2; the gate's
	// own reject then reaches it (one worker: the first is recorded before
	// the second is checked)
	got := r.run(2, job(8, three...), job(8, three...))
	if got[0].Data.Answer != "reject" {
		t.Fatalf("first: %+v", got[0])
	}
	if got[1].Data.Answer != "review" || !strings.Contains(got[1].Data.Reason, "2 downloads of this album were turned down") {
		t.Fatalf("second: %+v", got[1])
	}
}

func TestCheckOnlyAlwaysPasses(t *testing.T) {
	r := newRig(t, Config{Mode: ModeCheckOnly})
	r.put(map[string]string{three[0]: "trunc50.flac", three[1]: "clean.flac", three[2]: "clean.flac"})
	got := r.run(1, job(8, three...))
	if got[0].Data.Answer != "pass" || !strings.HasPrefix(got[0].Data.Reason, "check only, would reject") {
		t.Fatalf("%+v", got[0])
	}
	if g := r.gate(); g[0].Answer != "pass" || g[0].Would != "reject" {
		t.Fatalf("%+v", g)
	}
}

// Check-only rejects never count toward the cap.
func TestCheckOnlyDoesNotCountTowardCap(t *testing.T) {
	r := newRig(t, Config{Mode: ModeCheckOnly})
	r.put(map[string]string{three[0]: "trunc50.flac"})
	r.run(3, job(8, three[0]), job(8, three[0]), job(8, three[0]))
	if n := r.st.Rejected(nameKey("Lab Lanterns", "Small Hours"), time.Time{}); n != 0 {
		t.Fatalf("rejected %d", n)
	}
}

func TestNoGrantedFilesIsAnError(t *testing.T) {
	r := newRig(t, Config{})
	got := r.run(1, job(8)) // HolyArrs listed no file in our folders
	if got[0].Error == "" || got[0].Data.Answer != "" || !strings.Contains(got[0].Error, "download folder") {
		t.Fatalf("%+v", got[0])
	}
	if g := r.gate(); g[0].Answer != "error" {
		t.Fatalf("%+v", g)
	}
}

func TestOtherFolderNameIsNotRead(t *testing.T) {
	r := newRig(t, Config{})
	r.cleanThree()
	b := []byte(strings.ReplaceAll(string(job(8, three...)), `"downloads"`, `"music"`))
	got := r.run(1, b)
	if got[0].Error == "" {
		t.Fatalf("read files from a folder that isn't a download grant: %+v", got[0])
	}
}

// A download holding only some tracks passes: HolyArrs places what it can
// and searches again for the rest by itself.
func TestPartialDownloadPasses(t *testing.T) {
	r := newRig(t, Config{})
	r.put(map[string]string{three[0]: "clean.flac", three[1]: "clean.flac"})
	got := r.run(1, job(8, three[0], three[1]))
	if got[0].Data.Answer != "pass" {
		t.Fatalf("%+v", got[0])
	}
}

func TestFilmsPassUnrecorded(t *testing.T) {
	r := newRig(t, Config{})
	got := r.run(1, []byte(`{"download_id":3002,"kind":"movie","title":"Some Film","files":[{"folder":"downloads","path":"x.mkv"}]}`))
	if got[0].Data.Answer != "pass" {
		t.Fatalf("%+v", got[0])
	}
	if g := r.gate(); len(g) != 0 {
		t.Fatalf("film recorded: %+v", g)
	}
}

func TestNoAudioPasses(t *testing.T) {
	r := newRig(t, Config{})
	r.put(map[string]string{album + "cover.jpg": "clean.flac"})
	got := r.run(1, job(8, album+"cover.jpg"))
	if got[0].Data.Answer != "pass" {
		t.Fatalf("%+v", got[0])
	}
}

// A damaged file of ANOTHER download sitting in the same folder is never
// read: only the files HolyArrs listed count.
func TestOnlyListedFilesAreChecked(t *testing.T) {
	r := newRig(t, Config{})
	r.cleanThree()
	r.put(map[string]string{album + "04 - Bonus.flac": "trunc50.flac", "usenet/complete/Other Album/01 - x.flac": "trunc50.flac"})
	got := r.run(1, job(8, three...))
	if got[0].Data.Answer != "pass" {
		t.Fatalf("an unlisted file was checked: %+v", got[0])
	}
	if g := r.gate(); g[0].Files != 3 {
		t.Fatalf("%+v", g[0])
	}
}

// A download that waited past the budget is answered as not checked at
// once, rather than started and answered after HolyArrs gave up.
func TestTooLateIsAnError(t *testing.T) {
	r := newRig(t, Config{Budget: 10 * time.Millisecond})
	r.cleanThree()
	got := r.run(1, job(8, three...))
	if got[0].Error == "" || !strings.Contains(got[0].Error, "too long") {
		t.Fatalf("%+v", got[0])
	}
}

// HolyArrs answering 404 to the verdict (it stopped waiting) is recorded
// as late.
func TestAnswerAfterHolyArrsGaveUp(t *testing.T) {
	r := newRig(t, Config{})
	r.f.Answer(answerKey, 404, []byte(`{"error":"no such job waiting"}`))
	r.cleanThree()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.g.Run(ctx) }()
	r.f.PushImportCheck("j1", job(8, three...))
	deadline := time.Now().Add(20 * time.Second)
	for len(r.gate()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no record")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if g := r.gate(); g[0].Answer != "late" {
		t.Fatalf("%+v", g)
	}
}

func TestOffNeverPolls(t *testing.T) {
	r := newRig(t, Config{Mode: ModeOff})
	if err := r.g.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := r.f.Calls("GET /api/v1/plugin-hooks/import-check"); n != 0 {
		t.Fatalf("polled %d times while off", n)
	}
}

func TestForbiddenPollWaitsQuietly(t *testing.T) {
	r := newRig(t, Config{})
	r.f.Answer("GET /api/v1/plugin-hooks/import-check", 403, []byte(`{"error":"scope"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := r.g.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.f.Calls("GET /api/v1/plugin-hooks/import-check"); n != 1 {
		t.Fatalf("polled %d times after a 403 (should wait minutes)", n)
	}
}

func TestRevokedStops(t *testing.T) {
	r := newRig(t, Config{})
	r.f.Answer("GET /api/v1/plugin-hooks/import-check", 401, []byte(`{"error":"gone"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.g.Run(ctx); err != holyarrs.ErrRevoked {
		t.Fatalf("err %v", err)
	}
}

func TestListFS(t *testing.T) {
	r := newRig(t, Config{})
	r.cleanThree()
	r.put(map[string]string{album + "04 - Bonus.flac": "clean.flac"})
	l := newListFS(os.DirFS(r.dl), []string{three[0], three[1], "../escape.flac", "/abs.flac"})
	got := musiccheck.ListAudio(l, ".")
	if len(got) != 2 || got[0] != three[0] || got[1] != three[1] {
		t.Fatalf("%v", got)
	}
	if _, err := l.Open(album + "04 - Bonus.flac"); err == nil {
		t.Fatal("unlisted file opened")
	}
	if _, err := l.Open(three[2]); err == nil {
		t.Fatal("unlisted file opened")
	}
}

func TestCommonDir(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"a/b/1.flac", "a/b/2.flac"}, "a/b"},
		{[]string{"a/b/CD1/1.flac", "a/b/CD2/1.flac"}, "a/b"},
		{[]string{"a/1.flac", "b/1.flac"}, "."},
		{[]string{"a/bc/1.flac", "a/b/1.flac"}, "a"},
		{nil, "."},
	} {
		if got := commonDir(c.in); got != c.want {
			t.Errorf("%v: %q, want %q", c.in, got, c.want)
		}
	}
}

// A download we may not read is not a bad download: the answer is an
// error, HolyArrs decides, nothing is rejected.
func TestUnreadableDownloadIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	r := newRig(t, Config{})
	r.cleanThree()
	if err := os.Chmod(filepath.Join(r.dl, filepath.FromSlash(three[1])), 0); err != nil {
		t.Fatal(err)
	}
	got := r.run(1, job(8, three...))
	if got[0].Data.Answer != "" || got[0].Error == "" || !strings.Contains(got[0].Error, "couldn't read 1 of 3") {
		t.Fatalf("%+v", got[0])
	}
}
