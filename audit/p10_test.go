package audit

// Package 10 (findings page actions): what the auditor keeps for the
// page's buttons, and the page's Re-check.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

const title42 = "GET /api/v1/titles/42"

// Re-check checks an album whose files are unchanged (an event or the sweep
// would skip it), records reason recheck, and never messages its fail.
func TestRecheckChecksUnchangedFilesAgain(t *testing.T) {
	r := newRig(t, Config{})
	r.cfg.Check = func(ctx context.Context, tg Target) (musiccheck.Verdict, error) {
		r.mu.Lock()
		r.checks = append(r.checks, check{tg.Album.ID, tg.Reason})
		r.mu.Unlock()
		return musiccheck.Verdict{Result: musiccheck.Fail}, nil
	}
	r.a = New(r.st, r.c, r.cfg)
	r.start()
	r.feed("import_done.jsonl")
	r.waitChecks(1)
	r.quiet()
	// The same import again: same files, no check.
	r.feedBytes(lineWithID(t, "import_done.jsonl", 99001))
	if got := r.quiet(); len(got) != 1 {
		t.Fatalf("unchanged files checked again without Re-check: %v", got)
	}
	ok, err := r.a.Recheck(9001)
	if err != nil || !ok {
		t.Fatalf("recheck: %v %v", ok, err)
	}
	got := r.waitChecks(2)
	if got[1] != (check{9001, state.ReasonRecheck}) {
		t.Fatalf("%+v", got)
	}
	if got := r.quiet(); len(got) != 2 {
		t.Fatalf("one Re-check, one check: %v", got)
	}
	a := r.st.Snapshot().Albums[9001]
	if a.Checks != 2 || a.Reason != state.ReasonRecheck || a.Tell {
		t.Fatalf("%+v", a)
	}
}

// An album the plugin never recorded can't be re-checked: nothing queued.
func TestRecheckUnknownAlbum(t *testing.T) {
	r := newRig(t, Config{})
	ok, err := r.a.Recheck(424242)
	if err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	if n := r.st.Pending(); n != 0 {
		t.Fatalf("queued %d", n)
	}
}

// The record keeps what the page's buttons need: whether HolyArrs may
// replace the files (the artist's folder isn't look-only) and the other
// pressing's id and label.
func TestRecordKeepsWritableAndPressing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		title    []byte // nil: 404
		swap     bool
		writable bool
		lookOnly bool // the folder was read and is look-only; false is "not known" when writable is false too
	}{
		{name: "writable", writable: true},
		{name: "look-only", swap: true, lookOnly: true, title: []byte(`{"id":42,"kind":"artist","name":"Lab Lanterns","versions":[{"id":420,"main":true,"look_only":true}]}`)},
		{name: "unreadable", swap: true},
		{name: "no versions", swap: true, title: []byte(`{"id":42,"kind":"artist","name":"Lab Lanterns","versions":[]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := engineRig(t, smallHours(t))
			if tc.swap {
				r.f.Set(title42, tc.title)
			}
			r.start()
			r.feed("import_done.jsonl")
			a := r.waitAlbum(9001, 10*time.Second)
			if a.Result != "unsure" || a.Writable != tc.writable || a.LookOnly != tc.lookOnly {
				t.Fatalf("%+v", a)
			}
			if a.PressingID != 19002 || a.PressingLabel != "Small Hours (2025, XW, Digital Media, 3 tracks)" {
				t.Fatalf("pressing: %d %q", a.PressingID, a.PressingLabel)
			}
			if !strings.HasPrefix(a.Why, "files fit another pressing: ") {
				t.Fatalf("why: %q", a.Why)
			}
		})
	}
}

// A fit taken from the tags carries the pressing's id too.
func TestTaggedFitCarriesID(t *testing.T) {
	f := taggedFit(holyarrs.Pressing{ID: 7, Name: "X", Status: "official"}, 2, 3)
	if f.ID != 7 {
		t.Fatalf("%+v", f)
	}
}
