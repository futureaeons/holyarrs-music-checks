package report

// 0.11.3: an album with a pressed Re-check pending shows that instead of its
// fix buttons (seen live: 8 of 10 pressings pressed again on albums whose
// fix was already in, because the cards still offered it), sorts after the
// fixes still to do, and the page counts what is pending.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

func pendingData(now time.Time) state.Data {
	d := pageData(now)
	// 3 has its pressing fix in (a Re-check after the rescan waits); 1 is
	// being checked now; 4 is queued (pageData).
	d.Queue = append(d.Queue, state.Job{Key: "album:3", ArtistID: 42, AlbumID: 3, Reason: state.ReasonRecheck, Force: true, WaitLinks: now.Add(time.Minute)})
	d.Current = &state.Job{Key: "album:1", ArtistID: 42, AlbumID: 1, Reason: state.ReasonRecheck, Force: true}
	return d
}

func TestPendingCardsOfferNoFix(t *testing.T) {
	now := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	page := Page(pendingData(now), now)
	v := readPage(t, page)
	for id, want := range map[int64]string{3: "Fix sent. Re-check queued: it runs once HolyArrs has linked the files.", 4: "Re-check queued.", 1: "Checking now."} {
		if c := v.card(t, id); len(c.Acts) != 0 || c.Pending != want {
			t.Fatalf("%d: %+v", id, c)
		}
	}
	// Not pending: buttons as before.
	if c := v.card(t, 2); c.Pending != "" || len(c.Acts) == 0 || c.Acts[0].Kind != ActRescan {
		t.Fatalf("2: %+v", c)
	}
	p := string(page)
	if !strings.Contains(p, `<p class="pending-n">3 re-checks pending</p>`) {
		t.Fatal("no pending count in the header")
	}
	if !strings.Contains(p, `<p class="since" role="status" hidden></p>`) {
		t.Fatal("no since line")
	}
	// No pending: no count.
	d := pageData(now)
	d.Queue = nil
	if p := Page(d, now); strings.Contains(string(p), `class="pending-n"`) || slices.ContainsFunc(readPage(t, p).Cards, func(c cardView) bool { return c.Pending != "" }) {
		t.Fatal("pending shown with nothing pending")
	}
	// A Re-check the sweep or an event queued (not forced) is not pending.
	d.Queue = []state.Job{{Key: "album:2", ArtistID: 42, AlbumID: 2, Reason: state.ReasonSweep}}
	if readPage(t, Page(d, now)).card(t, 2).Pending != "" {
		t.Fatal("an unforced job shown as pending")
	}
}

// Pending cards go after the fixes still to do: the pressing fix that is
// already in (3) drops below the look-only fail (2).
func TestPendingCardsSortLast(t *testing.T) {
	now := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	// 2 first; the pending three after it in their own suggested order
	// (pressing fix, unsure, fail).
	if got := readPage(t, Page(pendingData(now), now)).order(); !slices.Equal(got, []int64{2, 3, 4, 1}) {
		t.Fatalf("order %v", got)
	}
}
