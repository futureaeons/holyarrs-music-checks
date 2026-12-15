package musiccheck

// 0.18.3 (catalogue review of 0.18.2).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

const recZero = "00000000-0000-0000-0000-000000000000"

// MusicBrainz answers 400 ("Invalid mbid.") for an id it won't take, such
// as the all-zero one. That's an answer (no such recording), not an
// outage: it must not stop the album's other lookups.
func TestMusicBrainzInvalidMBIDIsNotFound(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/recording/" + recZero:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"Invalid mbid."}`))
		case "/recording/" + recOld, "/recording/" + recA:
			_, _ = w.Write([]byte(`{"id":"` + recA + `","title":"A song"}`))
		default:
			http.Error(w, `{"error":"Not Found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	m := &MusicBrainz{BaseURL: srv.URL, UserAgent: "test/1"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := m.RecordingNow(ctx, recZero); !errors.Is(err, ErrNoRecording) {
		t.Fatalf("all-zero id: %v, want ErrNoRecording", err)
	}

	// One file tagged with the all-zero id, then one with a merged id: the
	// second is still asked and comes back merged, nothing unconfirmed.
	calls.Store(0)
	fsys := fstest.MapFS{"01.flac": relFLAC(recZero, relOther, 1), "02.flac": relFLAC(recOld, relOther, 2)}
	tracks := []Track{{Disc: 1, Number: 1, RecordingID: recB}, {Disc: 1, Number: 2, RecordingID: recA}}
	r := CheckRecordingTags(ctx, fsys, loc1(trackAt(1, "01.flac", recB), trackAt(2, "02.flac", recA)), tracks, m)
	if r.Summary.Unconfirmed != 0 || r.mbDown {
		t.Errorf("unconfirmed %d down %v, want 0 and false: %+v", r.Summary.Unconfirmed, r.mbDown, r.Tracks)
	}
	if r.Summary.Merged != 1 || r.Summary.Different != 1 {
		t.Errorf("summary %+v, want 1 merged, 1 different", r.Summary)
	}
	if len(r.Tracks) < 1 || r.Tracks[0].Note != "not on MusicBrainz" {
		t.Errorf("all-zero track %+v, want note \"not on MusicBrainz\"", r.Tracks)
	}
	if n := calls.Load(); n < 2 {
		t.Errorf("lookups %d: the album stopped asking after the 400", n)
	}
}
