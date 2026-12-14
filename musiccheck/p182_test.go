package musiccheck

// 0.18.2 (catalogue review of 0.18.1).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

// A release title holding the Why separator ("; ") must not split the tag
// part of a Why: the summary text never carries it.
func TestTagTextKeepsSeparatorOut(t *testing.T) {
	s := TagSummary{Checked: 2, Different: 2, First: "1-01", From: "Live; Loud (2026, XW)", FromKind: FromAlbum, FromTracks: 2}
	got := s.Text()
	if strings.Contains(got, "; ") {
		t.Fatalf("text holds the separator: %q", got)
	}
	if !strings.Contains(got, "from Live, Loud (2026, XW): another album") {
		t.Errorf("text %q", got)
	}
}

// MusicBrainz down: the first failed lookup stands for the album. Every
// other differing id is marked unconfirmed without waiting on its own
// timeout, and the release isn't looked up either.
func TestTagCheckStopsAskingWhenMusicBrainzIsDown(t *testing.T) {
	ids := []string{recB, recC, recOld, "99999999-7777-4666-8555-444444444444"}
	fsys := fstest.MapFS{}
	var tracks []Track
	var loc []Located
	for i, id := range ids {
		name := []string{"01.flac", "02.flac", "03.flac", "04.flac"}[i]
		fsys[name] = relFLAC(id, relOther, i+1)
		tracks = append(tracks, Track{Disc: 1, Number: i + 1, RecordingID: recA})
		loc = append(loc, trackAt(i+1, name, recA))
	}
	mb := &namer{resolver: resolver{err: errors.New("musicbrainz: Get: context deadline exceeded")}}
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(loc...), ourAlbum(tracks...), mb)
	if mb.calls != 1 {
		t.Errorf("recording lookups %d, want 1 (MusicBrainz is down)", mb.calls)
	}
	if r.Summary.Different != 4 || r.Summary.Unconfirmed != 4 || r.Status != Unsure {
		t.Errorf("summary %+v status %s, want 4 different, all unconfirmed", r.Summary, r.Status)
	}
	if len(mb.asked) != 0 {
		t.Errorf("release looked up while MusicBrainz is down: %v", mb.asked)
	}
	if r.Summary.FromRelease != relOther || r.Summary.FromTracks != 4 {
		t.Errorf("from release %q tracks %d: the tags still say where they come from", r.Summary.FromRelease, r.Summary.FromTracks)
	}

	// "Not on MusicBrainz" is an answer, not an outage: keep asking.
	nf := &resolver{now: map[string]string{recB: "", recC: ""}}
	r = CheckRecordingTags(context.Background(), fsys, loc1(loc[:2]...), tracks, nf)
	if nf.calls != 2 || r.Summary.Unconfirmed != 0 {
		t.Errorf("not-found answers: calls %d unconfirmed %d, want 2 and 0", nf.calls, r.Summary.Unconfirmed)
	}
}
