package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/futureaeons/holyarrs-music-checks/audit"
	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

const (
	notifyKey = "POST /api/v1/plugin-hooks/notify"
	widgetKey = "PUT /api/v1/plugin-hooks/home-widget"
	pagesGet  = "GET /api/v1/plugin-hooks/pages"
	pagesPost = "POST /api/v1/plugin-hooks/pages"
)

var apiDir = filepath.Join("..", "holyarrs", "testdata", "api")

// clock is a settable time for the reporter.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type rig struct {
	t   *testing.T
	f   *holyarrstest.Server
	st  *state.Store
	clk *clock
	r   *Reporter
	dir string
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	g := &rig{t: t, f: holyarrstest.New(t, apiDir), dir: t.TempDir(), clk: &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}}
	g.f.Answer(pagesGet, http.StatusNoContent, nil)
	c := holyarrs.New(g.f.URL, holyarrstest.Token)
	c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	st, err := state.Open(g.dir, g.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.st = st
	cfg.Store, cfg.Client, cfg.Now = st, c, g.clk.Now
	g.r = New(cfg)
	return g
}

// finish records a verdict the way the auditor does (Current, then Finish).
func (g *rig) finish(id int64, result, reason, why string) {
	g.t.Helper()
	j := state.Job{ArtistID: 42, AlbumID: id, Reason: reason, Added: g.clk.Now(), Due: g.clk.Now()}
	if reason == state.ReasonSweep {
		// Sweep jobs come from the cursor; a queued job records the same.
		j.Reason = state.ReasonImport
	}
	if _, err := g.st.AddEvent(id, j, g.clk.Now()); err != nil {
		g.t.Fatal(err)
	}
	if _, ok, err := g.st.Take(g.clk.Now()); err != nil || !ok {
		g.t.Fatalf("take: %v %v", ok, err)
	}
	rec := state.AlbumRecord{ArtistID: 42, Artist: "Lab Lanterns", Name: fmt.Sprintf("Album %d", id), FilesKey: fmt.Sprint(id),
		Result: result, Why: why, Reason: reason, CheckedAt: g.clk.Now(),
		Tell: result == "fail" && reason != state.ReasonSweep}
	if err := g.st.Finish(rec); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) messages() []map[string]string {
	var out []map[string]string
	for _, b := range g.f.Bodies(notifyKey) {
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// checkMessage is the host's rule (holyarrs.CheckMessage mirrors
// plugins/hooks/more_hooks.go at 1.3.6).
func checkMessage(t *testing.T, subject, text string) {
	t.Helper()
	if err := holyarrs.CheckMessage(subject, text); err != nil {
		t.Fatalf("%v\nsubject %q\ntext %q", err, subject, text)
	}
}

var moreRe = regexp.MustCompile(`… and (\d+) more`)

func TestImportMessageOneAlbum(t *testing.T) {
	a := state.Album{ID: 9001, AlbumRecord: state.AlbumRecord{ArtistID: 42, Artist: "Lab <Lanterns>", Name: "Small Hours",
		Result: "fail", Why: "shape: 1 of 3 tracks have the wrong length, track 1-02 0:30, expected 4:01", Reason: state.ReasonByHand}}
	s, text, told := ImportMessage([]state.Album{a})
	checkMessage(t, s, text)
	if s != "Failed check: Lab ‹Lanterns› – Small Hours" || !strings.Contains(text, "track 1-02 0:30, expected 4:01 (imported by hand)") {
		t.Fatalf("%q / %q", s, text)
	}
	if len(told) != 1 || told[0] != 9001 {
		t.Fatal(told)
	}
}

// The 1000-character budget, over random batches: every message passes the
// host's rules, every album is told, and the "and N more" count plus the
// lines shown add up to the batch.
func TestMessagesAlwaysFitTheBudget(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	word := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString([]string{"Ünïcødé ", "<b> ", "x", "track 1-02 0:30, ", "日本語 ", "\n"}[rng.IntN(6)])
		}
		return b.String()
	}
	for round := range 500 {
		n := 1 + rng.IntN(60)
		var ob []state.Album
		for i := range n {
			ob = append(ob, state.Album{ID: int64(i + 1), AlbumRecord: state.AlbumRecord{ArtistID: 1, Artist: word(rng.IntN(150)),
				Name: word(rng.IntN(150)), Result: "fail", Why: word(rng.IntN(audit.WhyMax + 200)), Reason: state.ReasonImport}})
		}
		s, text, told := ImportMessage(ob)
		checkMessage(t, s, text)
		if len(told) != n {
			t.Fatalf("round %d: told %d of %d", round, len(told), n)
		}
		if n > 1 {
			shown := strings.Count(text, "• ")
			more := 0
			if m := moreRe.FindStringSubmatch(text); m != nil {
				fmt.Sscan(m[1], &more)
			}
			if shown+more != n || shown == 0 {
				t.Fatalf("round %d: %d shown + %d more != %d\n%s", round, shown, more, n, text)
			}
		}
		sum, stext := SummaryMessage(ob, state.Sweep{Pass: 1, Artists: []int64{1, 2}, ArtistPos: 1}, time.Time{})
		checkMessage(t, sum, stext)
		if !strings.HasPrefix(stext, fmt.Sprintf("0 pass, %d fail", n)) {
			t.Fatalf("summary head: %q", stext[:40])
		}
	}
}

func TestBatchWaitsThenOneMessage(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: 5 * time.Minute})
	ctx := context.Background()
	g.finish(9001, "fail", state.ReasonImport, "files: 1 of 3 files damaged")
	g.clk.Add(time.Minute)
	g.finish(9002, "fail", state.ReasonImport, "shape: 1 of 2 tracks have the wrong length")
	g.finish(9003, "unsure", state.ReasonImport, "couldn't find files")
	g.finish(9004, "pass", state.ReasonImport, "")
	g.r.Step(ctx)
	if n := len(g.messages()); n != 0 {
		t.Fatalf("sent %d before the batch wait", n)
	}
	g.clk.Add(4 * time.Minute)
	g.r.Step(ctx)
	ms := g.messages()
	if len(ms) != 1 || ms[0]["subject"] != "2 imported albums failed checks" {
		t.Fatalf("%v", ms)
	}
	if strings.Contains(ms[0]["text"], "9003") || strings.Contains(ms[0]["text"], "find files") {
		t.Fatalf("unsure was messaged: %q", ms[0]["text"])
	}
	if len(g.st.Outbox()) != 0 {
		t.Fatal("outbox not emptied")
	}
	g.clk.Add(time.Hour)
	g.r.Step(ctx)
	if len(g.messages()) != 1 {
		t.Fatal("told twice")
	}
	// The send count survives a restart (kills: our own count, not the host's).
	st, err := state.Open(g.dir, g.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if d := st.Snapshot(); len(d.Sent) != 1 || len(st.Outbox()) != 0 {
		t.Fatalf("after reopen: sent %v outbox %v", d.Sent, st.Outbox())
	}
}

func TestOwnHourlyCap(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: time.Nanosecond, PerHour: 15})
	ctx := context.Background()
	for i := range 20 {
		g.finish(int64(9100+i), "fail", state.ReasonImport, "files: damaged")
		g.clk.Add(time.Second)
		g.r.Step(ctx)
	}
	if n := len(g.messages()); n != 15 {
		t.Fatalf("sent %d in an hour, want 15", n)
	}
	if n := len(g.st.Outbox()); n != 5 {
		t.Fatalf("outbox %d, want 5 waiting", n)
	}
	g.clk.Add(time.Hour)
	g.r.Step(ctx)
	ms := g.messages()
	if len(ms) != 16 || ms[15]["subject"] != "5 imported albums failed checks" {
		t.Fatalf("after the hour: %d, %v", len(ms), ms[len(ms)-1])
	}
	if New(Config{PerHour: 50}).cfg.PerHour != holyarrs.NotifyPerHour {
		t.Fatal("PerHour must stay under the host's 20")
	}
}

func TestHostLimitPausesAndKeepsTheOutbox(t *testing.T) {
	g := newRig(t, Config{Alerts: true, Batch: time.Nanosecond})
	ctx := context.Background()
	g.finish(9001, "fail", state.ReasonUpgrade, "files: damaged")
	g.f.Answer(notifyKey, http.StatusTooManyRequests, []byte(`{"error":"too many"}`))
	g.clk.Add(time.Second)
	g.r.Step(ctx)
	if g.f.Calls(notifyKey) != 1 || len(g.st.Outbox()) != 1 {
		t.Fatalf("calls %d outbox %d", g.f.Calls(notifyKey), len(g.st.Outbox()))
	}
	g.f.Answer(notifyKey, 0, nil)
	g.clk.Add(time.Minute)
	g.r.Step(ctx)
	if g.f.Calls(notifyKey) != 1 {
		t.Fatal("did not pause after the host's 429")
	}
	g.clk.Add(limitPause)
	g.r.Step(ctx)
	if g.f.Calls(notifyKey) != 2 || len(g.st.Outbox()) != 0 {
		t.Fatalf("calls %d outbox %d", g.f.Calls(notifyKey), len(g.st.Outbox()))
	}
	if d := g.st.Snapshot(); len(d.Sent) != 1 {
		t.Fatalf("a refused message was counted: %v", d.Sent)
	}
}

func TestAlertsOffSendsNothing(t *testing.T) {
	g := newRig(t, Config{Alerts: false, Batch: time.Nanosecond, SweepOn: true})
	g.finish(9001, "fail", state.ReasonImport, "files: damaged")
	g.finish(9002, "fail", state.ReasonSweep, "files: damaged")
	g.clk.Add(time.Hour)
	g.r.Step(context.Background())
	if g.f.Calls(notifyKey) != 0 || len(g.st.Outbox()) != 0 {
		t.Fatalf("calls %d outbox %d", g.f.Calls(notifyKey), len(g.st.Outbox()))
	}
}

func TestDailySummaryAfterTheWindow(t *testing.T) {
	night := audit.Window{Start: 1, End: 7}
	g := newRig(t, Config{Alerts: true, SweepOn: true, InSweepWindow: night.Contains})
	ctx := context.Background()
	g.clk.t = time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	for i := range 30 {
		res := []string{"pass", "pass", "fail", "unsure"}[i%4]
		g.finish(int64(9200+i), res, state.ReasonSweep, "shape: 1 of 9 tracks have the wrong length")
		g.clk.Add(time.Minute)
	}
	g.r.Step(ctx)
	if g.f.Calls(notifyKey) != 0 {
		t.Fatal("summary sent inside the sweep window")
	}
	if len(g.st.Outbox()) != 0 {
		t.Fatal("sweep fails must not be in the import outbox")
	}
	g.clk.t = time.Date(2026, 12, 2, 7, 5, 0, 0, time.UTC)
	g.r.Step(ctx)
	ms := g.messages()
	if len(ms) != 1 || ms[0]["subject"] != "Library sweep: 30 albums checked, 7 failed" || !strings.HasPrefix(ms[0]["text"], "16 pass, 7 fail, 7 unsure.") {
		t.Fatalf("%v", ms)
	}
	checkMessage(t, ms[0]["subject"], ms[0]["text"])
	// Next night: new checks, next summary only after the next window.
	g.clk.t = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	g.r.Step(ctx)
	g.clk.t = time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	g.finish(9300, "fail", state.ReasonSweep, "files: damaged")
	g.r.Step(ctx)
	g.clk.t = time.Date(2026, 12, 3, 7, 1, 0, 0, time.UTC)
	g.r.Step(ctx)
	ms = g.messages()
	if len(ms) != 2 || ms[1]["subject"] != "Library sweep: 1 album checked, 1 failed" {
		t.Fatalf("%v", ms)
	}
	g.clk.Add(time.Hour)
	g.r.Step(ctx)
	if len(g.messages()) != 2 {
		t.Fatal("two summaries in a day")
	}
}

func TestImportsGoBeforeTheSummary(t *testing.T) {
	g := newRig(t, Config{Alerts: true, SweepOn: true, Batch: time.Nanosecond, PerHour: 1})
	g.finish(9001, "fail", state.ReasonSweep, "files: damaged")
	g.finish(9002, "fail", state.ReasonImport, "files: damaged")
	g.clk.Add(time.Second)
	g.r.Step(context.Background())
	if ms := g.messages(); len(ms) != 1 || !strings.HasPrefix(ms[0]["subject"], "Failed check:") {
		t.Fatalf("%v", ms)
	}
}

// cardLinkRe is HolyArrs' widget link rule (validate.go linkRe at 1.3.17).
var cardLinkRe = regexp.MustCompile(`^/[a-z0-9][a-z0-9/_\-?=&.]*$`)

// cardRules are HolyArrs' widget checks (plugins/hooks/validate.go CheckCard
// at 1.3.6, links at 1.3.17).
func cardRules(t *testing.T, c holyarrs.Card) {
	t.Helper()
	text := func(s string, need bool) {
		if (need && strings.TrimSpace(s) == "") || utf8.RuneCountInString(s) > 200 || strings.ContainsAny(s, "<>") {
			t.Fatalf("card text %q breaks the rules", s)
		}
	}
	text(c.Title, true)
	if len(c.Rows) > 20 {
		t.Fatalf("%d rows", len(c.Rows))
	}
	for _, r := range c.Rows {
		text(r.Text, true)
		text(r.Sub, false)
		if r.TitleID < 0 || (r.Link != "" && (!cardLinkRe.MatchString(r.Link) || strings.Contains(r.Link, "..") || strings.HasPrefix(r.Link, "/api"))) {
			t.Fatalf("row %+v", r)
		}
	}
}

func TestWidget(t *testing.T) {
	g := newRig(t, Config{Widget: true, SweepOn: true})
	long := strings.Repeat("<x> ", 200)
	for i := range 30 {
		g.finish(int64(9400+i), []string{"fail", "pass", "unsure"}[i%3], state.ReasonImport, long)
		g.clk.Add(time.Second)
	}
	g.r.Step(context.Background())
	var c holyarrs.Card
	if err := json.Unmarshal(g.f.Body(widgetKey), &c); err != nil {
		t.Fatal(err)
	}
	cardRules(t, c)
	want := []string{"20 albums to look at: 10 unsure, 10 failed", "Other 20", "Library sweep not started yet"}
	if len(c.Rows) != len(want)+widgetLatest {
		t.Fatalf("%d rows: %+v", len(c.Rows), c.Rows)
	}
	for i, w := range want {
		if c.Rows[i].Text != w {
			t.Fatalf("row %d: %+v", i, c.Rows[i])
		}
	}
	if c.Rows[0].Link != "/plugins/music-checks/findings" || c.Rows[0].Sub != "30 albums checked, 10 pass. Open the Music checks page to filter and fix them." {
		t.Fatalf("head row %+v", c.Rows[0])
	}
	// Latest findings, newest first, each opening its album.
	if r := c.Rows[3]; r.Text != "Lab Lanterns – Album 9429" || r.TitleID != 42 || r.Link != "/library/42/albums/9429" || !strings.HasPrefix(r.Sub, "Unsure · ") {
		t.Fatalf("newest finding first: %+v", r)
	}
	if r := c.Rows[4]; r.Text != "Lab Lanterns – Album 9427" || !strings.HasPrefix(r.Sub, "Failed · ") {
		t.Fatalf("then the next: %+v", r)
	}
	// Not re-sent until something changes, and then not more than every gap.
	g.r.Step(context.Background())
	g.r.Changed()
	g.r.Step(context.Background())
	if n := g.f.Calls(widgetKey); n != 1 {
		t.Fatalf("widget sent %d times", n)
	}
	g.clk.Add(DefaultWidgetGap)
	g.r.Step(context.Background())
	if n := g.f.Calls(widgetKey); n != 2 {
		t.Fatalf("widget sent %d times", n)
	}
}

func TestWidgetForbiddenStops(t *testing.T) {
	g := newRig(t, Config{Widget: true})
	g.f.Answer(widgetKey, http.StatusForbidden, []byte(`{"error":"no"}`))
	g.r.Step(context.Background())
	g.r.Changed()
	g.clk.Add(time.Hour)
	g.r.Step(context.Background())
	if n := g.f.Calls(widgetKey); n != 1 {
		t.Fatalf("widget tried %d times after a 403", n)
	}
}

func TestPageServedEscaped(t *testing.T) {
	g := newRig(t, Config{Page: true, Tick: time.Hour})
	g.finish(9001, "fail", state.ReasonImport, `files: 01 - <script>alert(1)</script>.flac: truncated`)
	g.finish(9002, "unsure", state.ReasonSweep, "couldn't find files")
	g.f.Answer(pagesGet, 0, nil) // the fake's job j1 for index.html
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = g.r.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(g.f.Bodies(pagesPost)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("page never answered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	var pages []holyarrs.Page
	if err := json.Unmarshal(g.f.Body("PUT /api/v1/plugin-hooks/pages"), &pages); err != nil || len(pages) != 1 || pages[0].ID != "findings" || pages[0].File != "index.html" {
		t.Fatalf("pages %s", g.f.Body("PUT /api/v1/plugin-hooks/pages"))
	}
	var a struct {
		Job  string              `json:"job"`
		Data holyarrs.FileAnswer `json:"data"`
	}
	if err := json.Unmarshal(g.f.Bodies(pagesPost)[0], &a); err != nil || a.Job != "j1" || a.Data.Status != 200 {
		t.Fatalf("%v %+v", err, a)
	}
	body := string(a.Data.Body)
	// The page's own script is the only <script>; the library's is text.
	if strings.Contains(body, "<script>alert") || strings.Count(body, "<script>") > 1 || !strings.Contains(body, "&lt;script&gt;") || !strings.Contains(body, `data-result="unsure"`) || !strings.Contains(body, `data-result="fail"`) {
		t.Fatalf("page:\n%s", body)
	}
	if !strings.HasPrefix(body, "<!doctype html>") || len(a.Data.Body) > 16<<20 {
		t.Fatal("not a page")
	}
	if r := g.r.pageAnswer(holyarrs.HookJob{ID: "x", Op: "file", Payload: json.RawMessage(`{"path":"../etc/passwd"}`)}); r.Status != 404 {
		t.Fatalf("other file: %d", r.Status)
	}
}

// No key or token ever appears in a log line or in anything sent to
// HolyArrs, over a whole run: events in, the real engine with AcoustID on
// (refusing the key), messages, widget and page out, HolyArrs failing on
// the way.
func TestNoSecretsInLogsOrOutput(t *testing.T) {
	const appKey, userKey = "APPKEY-s3cr3t-0123456789", "USERKEY-s3cr3t-9876543210"
	acoustid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// AcoustID's answer to a bad key, echoing what it was sent.
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"error","error":{"code":4,"message":"invalid API key %s"}}`, r.Header.Get("Acoustid-App-Key"))
	}))
	defer acoustid.Close()

	var logs bytes.Buffer
	var lmu sync.Mutex
	log := slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		lmu.Lock()
		defer lmu.Unlock()
		return logs.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug}))

	f := holyarrstest.New(t, apiDir)
	f.Answer(pagesGet, 0, nil)
	f.Fail("GET /api/v1/titles/42/albums", 500, 503) // retried, logged
	c := holyarrs.New(f.URL, holyarrstest.Token)
	c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	dir := t.TempDir()
	st, err := state.Open(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	golden := func(src string) *fstest.MapFile {
		b, err := os.ReadFile(filepath.Join("..", "testdata", "golden", src))
		if err != nil {
			t.Fatal(err)
		}
		return &fstest.MapFile{Data: b}
	}
	music := fstest.MapFS{
		"Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac": golden("clean.flac"),
		"Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac":  golden("trunc50.flac"),
		"Lab Lanterns/2025 - Small Hours/03 - Small Hours.flac":  golden("clean.flac"),
		"Lab Lanterns/2021 - First Light/01 - Dawn.flac":         golden("clean.flac"),
		"Lab Lanterns/2021 - First Light/02 - Noon.flac":         golden("clean.flac"),
	}
	rep := New(Config{Store: st, Client: c, Alerts: true, Batch: time.Millisecond, Tick: 5 * time.Millisecond,
		Widget: true, WidgetGap: time.Millisecond, Page: true, SweepOn: true, Log: log})
	a := audit.New(st, c, audit.Config{Settle: 10 * time.Millisecond, RetryAfter: 10 * time.Millisecond, Log: log,
		Roots: []audit.Root{{Name: "music", FS: music}},
		Options: musiccheck.Options{Level: musiccheck.LevelAll, AcoustID: &musiccheck.AcoustID{
			AppKey: appKey, UserKey: userKey, BaseURL: acoustid.URL, UserAgent: "test"}},
		OnVerdict: func(audit.Finding) { rep.Changed() }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = a.Run(ctx) }()
	go func() { _ = rep.Run(ctx) }()
	b, err := os.ReadFile(filepath.Join("..", "holyarrs", "testdata", "events", "adopted.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Intake(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for f.Calls(notifyKey) == 0 || len(f.Bodies(pagesPost)) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no message or page: notify %d, albums %+v", f.Calls(notifyKey), st.Snapshot().Albums)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	time.Sleep(20 * time.Millisecond)

	secrets := []string{appKey, userKey, holyarrstest.Token}
	lmu.Lock()
	all := [][]byte{logs.Bytes()}
	lmu.Unlock()
	all = append(all, f.AllBodies()...)
	sf, _ := os.ReadFile(filepath.Join(dir, state.FileName))
	all = append(all, sf)
	for _, b := range all {
		for _, s := range secrets {
			// The page answer's body is base64 in JSON: check it decoded too.
			if bytes.Contains(b, []byte(s)) || strings.Contains(decodeAnswer(b), s) {
				t.Fatalf("secret %q leaked in:\n%.600s", s[:6], b)
			}
		}
	}
	if !bytes.Contains(logs.Bytes(), []byte("message sent")) {
		t.Fatalf("expected the run to log; got:\n%.2000s", logs.String())
	}
	d := st.Snapshot()
	if d.Albums[9001].Result != "fail" || !strings.Contains(d.Albums[9001].Why, "02 - Copper Wire.flac") {
		t.Fatalf("%+v", d.Albums[9001])
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func decodeAnswer(b []byte) string {
	var a struct {
		Data holyarrs.FileAnswer `json:"data"`
	}
	if json.Unmarshal(b, &a) != nil {
		return ""
	}
	return string(a.Data.Body)
}
