package holyarrs

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
)

const testToken = holyarrstest.Token

// newFake starts the shared HolyArrs stand-in over testdata/api.
func newFake(t *testing.T) (*holyarrstest.Server, *Client) {
	t.Helper()
	f := holyarrstest.New(t, filepath.Join("testdata", "api"))
	c := New(f.URL, testToken)
	c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	return f, c
}

func TestAlbumsAndTracks(t *testing.T) {
	_, c := newFake(t)
	ctx := context.Background()
	as, err := c.Albums(ctx, 42)
	if err != nil || len(as) != 3 || as[1].Name != "Small Hours" || as[1].Year() != 2025 || as[1].InLibrary != 3 {
		t.Fatalf("%v %+v", err, as)
	}
	if got := WithFiles(as); len(got) != 2 {
		t.Fatalf("with files %d", len(got))
	}
	tr, err := c.Tracks(ctx, 9001)
	if err != nil || len(tr.Tracks) != 3 || tr.Tracks[0].Slots[0].ID != 501 || *tr.Tracks[0].Slots[0].FileID != 70001 {
		t.Fatalf("%v %+v", err, tr)
	}
	if FileCount(tr.Tracks) != 3 {
		t.Fatal("file count")
	}
	if _, err := c.Tracks(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing album: %v", err)
	}
}

func TestLibraryFoldersAndArtists(t *testing.T) {
	_, c := newFake(t)
	fs, err := c.LibraryFolders(context.Background())
	if err != nil || len(fs) != 3 || fs[2].Kind != "music" || fs[2].Path != "/data/test-music" {
		t.Fatalf("%v %+v", err, fs)
	}
	as, err := c.Artists(context.Background())
	if err != nil || len(as) != 2 || as[0].ID != 42 || as[1].ID != 40 {
		t.Fatalf("artists only, newest first: %v %+v", err, as)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	f, c := newFake(t)
	var waits []time.Duration
	c.Sleep = func(ctx context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	f.Fail("GET /api/v1/titles/42/albums", 503, 429, 502)
	as, err := c.Albums(context.Background(), 42)
	if err != nil || len(as) != 3 {
		t.Fatalf("%v", err)
	}
	if f.Calls("GET /api/v1/titles/42/albums") != 4 {
		t.Fatalf("calls %d", f.Calls("GET /api/v1/titles/42/albums"))
	}
	if len(waits) != 3 || waits[0] != 2*time.Second || waits[2] != 8*time.Second {
		t.Fatalf("waits %v", waits)
	}
}

func TestGivesUpAfterTries(t *testing.T) {
	f, c := newFake(t)
	f.Fail("GET /api/v1/titles/42/albums", 503, 503, 503, 503, 503, 503)
	_, err := c.Albums(context.Background(), 42)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 503 || ae.Message != "made to fail" {
		t.Fatalf("%v", err)
	}
	if f.Calls("GET /api/v1/titles/42/albums") != 5 {
		t.Fatalf("calls %d", f.Calls("GET /api/v1/titles/42/albums"))
	}
}

func TestNoRetryOn4xx(t *testing.T) {
	for status, want := range map[int]error{401: ErrRevoked, 403: ErrForbidden, 404: ErrNotFound} {
		f, c := newFake(t)
		f.Fail("GET /api/v1/titles/42/albums", status)
		_, err := c.Albums(context.Background(), 42)
		if !errors.Is(err, want) || f.Calls("GET /api/v1/titles/42/albums") != 1 {
			t.Fatalf("%d: %v after %d calls", status, err, f.Calls("GET /api/v1/titles/42/albums"))
		}
	}
}

func TestWrongTokenIsRevoked(t *testing.T) {
	_, c := newFake(t)
	c.Token = "old"
	if _, err := c.Albums(context.Background(), 42); !errors.Is(err, ErrRevoked) {
		t.Fatalf("%v", err)
	}
}

func TestNotify(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	if err := c.Notify(ctx, "Music Checks: 1 album failed", "Small Hours: track 2 is cut short"); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	_ = json.Unmarshal(f.Body("POST /api/v1/plugin-hooks/notify"), &got)
	if got["subject"] != "Music Checks: 1 album failed" {
		t.Fatalf("%v", got)
	}
	// The host's hourly limit is not retried.
	f.Fail("POST /api/v1/plugin-hooks/notify", 429)
	if err := c.Notify(ctx, "s", "t"); !errors.Is(err, ErrNotifyLimit) || f.Calls("POST /api/v1/plugin-hooks/notify") != 2 {
		t.Fatalf("%v", err)
	}
	// 5xx is.
	f.Fail("POST /api/v1/plugin-hooks/notify", 502)
	if err := c.Notify(ctx, "s", "t"); err != nil || f.Calls("POST /api/v1/plugin-hooks/notify") != 4 {
		t.Fatalf("%v %d", err, f.Calls("POST /api/v1/plugin-hooks/notify"))
	}
}

func TestCheckMessage(t *testing.T) {
	long := strings.Repeat("é", NotifyTextMax) // runes, not bytes
	for _, tc := range []struct {
		subject, text string
		ok            bool
	}{
		{"ok", long, true},
		{"ok", long + "x", false},
		{strings.Repeat("s", NotifySubjectMax), "", true},
		{strings.Repeat("s", NotifySubjectMax+1), "", false},
		{"  ", "t", false},
		{"a <b>", "t", false},
		{"a", "x\x00", false},
	} {
		if err := CheckMessage(tc.subject, tc.text); (err == nil) != tc.ok {
			t.Fatalf("%q/%d: %v", tc.subject[:min(len(tc.subject), 10)], len(tc.text), err)
		}
	}
	_, c := newFake(t)
	if err := c.Notify(context.Background(), "", "x"); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("checked before sending: %v", err)
	}
}

func TestWidgetAndPages(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	if err := c.PutWidget(ctx, Card{Title: "Music checks"}); err != nil {
		t.Fatal(err)
	}
	if string(f.Body("PUT /api/v1/plugin-hooks/home-widget")) != `{"title":"Music checks","rows":[]}` {
		t.Fatalf("rows must be a list: %s", f.Body("PUT /api/v1/plugin-hooks/home-widget"))
	}
	if err := c.PutPages(ctx, []Page{{ID: "findings", Title: "Findings", File: "index.html"}}); err != nil {
		t.Fatal(err)
	}
	j, ok, err := c.NextPageJob(ctx)
	if err != nil || !ok || j.Op != "file" || string(j.Payload) != `{"path":"index.html"}` {
		t.Fatalf("%v %v %+v", err, ok, j)
	}
	if err := c.AnswerPageJob(ctx, j.ID, FileAnswer{Status: 200, Type: "text/html", Body: []byte("<p>hi</p>")}); err != nil {
		t.Fatal(err)
	}
	var a struct {
		Job  string     `json:"job"`
		Data FileAnswer `json:"data"`
	}
	if json.Unmarshal(f.Body("POST /api/v1/plugin-hooks/pages"), &a) != nil || a.Job != "j1" || string(a.Data.Body) != "<p>hi</p>" {
		t.Fatalf("%s", f.Body("POST /api/v1/plugin-hooks/pages"))
	}
}

func TestNoTarget(t *testing.T) {
	t.Setenv("HOLYARRS_PLUGIN_TARGET", "")
	if _, err := FromEnv(); !errors.Is(err, ErrNoTarget) {
		t.Fatal(err)
	}
	var c *Client
	if _, err := c.Albums(context.Background(), 1); !errors.Is(err, ErrNoTarget) {
		t.Fatal(err)
	}
}

func TestErrorsNeverHoldTheToken(t *testing.T) {
	f, c := newFake(t)
	f.Fail("GET /api/v1/titles/42/albums", 500, 500, 500, 500, 500)
	_, err := c.Albums(context.Background(), 42)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("%v", err)
	}
	c.Target = "http://127.0.0.1:9" // discard port: connection refused
	_, err = c.Albums(context.Background(), 42)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("%v", err)
	}
}
