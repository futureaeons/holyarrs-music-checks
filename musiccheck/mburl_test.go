package musiccheck

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsOfficialMB(t *testing.T) {
	for in, want := range map[string]bool{
		"": true, "https://musicbrainz.org/ws/2": true, "https://beta.musicbrainz.org/ws/2": true,
		"https://mb.example.lan/ws/2": false, "https://notmusicbrainz.org/ws/2": false,
	} {
		if got := IsOfficialMB(in); got != want {
			t.Errorf("%q: %v want %v", in, got, want)
		}
	}
}

// The 1 request a second rule belongs to musicbrainz.org; an owner's own
// server is not slowed to it, and the official one still is.
func TestCustomServerIsNotRateLimited(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write([]byte(`{"id":"x","release-group":{"id":"g"}}`))
	}))
	defer srv.Close()
	m := &MusicBrainz{BaseURL: srv.URL + "/ws/2", UserAgent: "t/1 ( x )"}
	start := time.Now()
	for i := 0; i < 4; i++ {
		if _, err := m.ReleaseGroupOf(context.Background(), "r"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 900*time.Millisecond || n.Load() != 4 {
		t.Fatalf("4 calls took %v (%d hits): a custom server was rate limited", d, n.Load())
	}
	if m.lim.interval != 0 {
		t.Fatalf("interval %v on a custom server", m.lim.interval)
	}
	// Official: no network here, a canned answer through the transport.
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "musicbrainz.org" {
			t.Errorf("official default went to %s", r.URL.Host)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"x","release-group":{"id":"g"}}`)), Header: http.Header{}}, nil
	})
	off := &MusicBrainz{HTTP: &http.Client{Transport: rt}}
	if _, err := off.ReleaseGroupOf(context.Background(), "r"); err != nil {
		t.Fatal(err)
	}
	if off.lim.interval != 1100*time.Millisecond {
		t.Fatalf("official interval %v", off.lim.interval)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
