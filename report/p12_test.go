package report

// 0.11.3: an album with a pressed Re-check pending shows that instead of its
// fix buttons (seen live: 8 of 10 pressings pressed again on albums whose
// fix was already in, because the cards still offered it), sorts after the
// fixes still to do, and the page counts what is pending.

import (
	"regexp"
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
	page := string(Page(pendingData(now), now))
	c := cells(page)
	for id, want := range map[string]string{"3": "Re-check queued", "4": "Re-check queued", "1": "Checking now"} {
		if strings.Contains(c[id], "data-act=") || !strings.Contains(c[id], want) {
			t.Fatalf("%s: %s", id, c[id])
		}
		if !regexp.MustCompile(`<article class="row [a-z]+ pending" data-album="` + id + `"[^>]* data-pending="1"`).MatchString(page) {
			t.Fatalf("%s: article not marked pending", id)
		}
	}
	// Not pending: buttons as before.
	if !strings.Contains(c["2"], `data-act="rescan"`) || strings.Contains(page, `data-album="2" data-pending`) {
		t.Fatalf("2: %s", c["2"])
	}
	if !strings.Contains(page, `<p class="pending-n">3 re-checks pending</p>`) {
		t.Fatal("no pending count in the header")
	}
	if !strings.Contains(page, `<p class="since" role="status" hidden></p>`) {
		t.Fatal("no since line")
	}
	// No pending: no count.
	d := pageData(now)
	d.Queue = nil
	if p := string(Page(d, now)); strings.Contains(p, `class="pending-n"`) || strings.Contains(p, `data-pending="1"`) {
		t.Fatal("pending shown with nothing pending")
	}
	// A Re-check the sweep or an event queued (not forced) is not pending.
	d.Queue = []state.Job{{Key: "album:2", ArtistID: 42, AlbumID: 2, Reason: state.ReasonSweep}}
	if p := string(Page(d, now)); strings.Contains(p, `data-pending="1"`) {
		t.Fatal("an unforced job shown as pending")
	}
}

// Pending cards go after the fixes still to do: the pressing fix that is
// already in (3) drops below the look-only fail (2).
func TestPendingCardsSortLast(t *testing.T) {
	now := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	page := string(Page(pendingData(now), now))
	var order []string
	for _, m := range regexp.MustCompile(`<article class="row[^"]*" data-album="(\d+)"`).FindAllStringSubmatch(page, -1) {
		order = append(order, m[1])
	}
	// 2 first; the pending three after it in their own suggested order
	// (pressing fix, unsure, fail).
	if strings.Join(order, ",") != "2,3,4,1" {
		t.Fatalf("order %v", order)
	}
}
