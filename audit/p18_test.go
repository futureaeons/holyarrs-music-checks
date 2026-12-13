package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// 0.18.0: the recording-tag check (HolyArrs #1076). Album 9001's tracks
// expect recordings ...0501, ...0502 and ...0503.

const (
	rec501 = "00000000-0000-4000-8000-000000000501"
	rec503 = "00000000-0000-4000-8000-000000000503"
)

// recTagged is album 9001's three clean clips: track 1 tagged with its own
// recording, track 2 with track 3's, track 3 with none.
func recTagged(t *testing.T) fstest.MapFS {
	m := smallHours(t)
	for p, f := range m {
		kv := map[string]string{"TRACKNUMBER": strings.TrimPrefix(filepath.Base(p), "0")[:1], "DISCNUMBER": "1"}
		switch {
		case strings.Contains(p, "/01 - "):
			kv["MUSICBRAINZ_TRACKID"] = rec501
		case strings.Contains(p, "/02 - "):
			kv["MUSICBRAINZ_TRACKID"] = rec503
		}
		m[p] = retag(t, f, kv)
	}
	return m
}

// eightSeconds makes album 9001's tracks 8 s long, as the clips are, so
// only the tags can move the result.
func eightSeconds(t *testing.T, r *rig) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))
	if err != nil {
		t.Fatal(err)
	}
	var at holyarrs.AlbumTracks
	if err := json.Unmarshal(b, &at); err != nil {
		t.Fatal(err)
	}
	for i := range at.Tracks {
		n := 8000
		at.Tracks[i].LengthMS = &n
	}
	b, _ = json.Marshal(at)
	r.f.Set(tracks9001, b)
}

func tagsRig(t *testing.T, tags bool) *rig {
	t.Helper()
	return tagsRigFS(t, tags, recTagged(t))
}

func tagsRigFS(t *testing.T, tags bool, fsys fstest.MapFS) *rig {
	t.Helper()
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: fsys}},
		Options: musiccheck.Options{Level: musiccheck.LevelShape, RecordingTags: tags}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	eightSeconds(t, r)
	return r
}

// A check stores the tag counts with the verdict; a file tagged as another
// track of the album makes it unsure (never messaged), and says which.
func TestCheckRecordsRecordingTags(t *testing.T) {
	r := tagsRig(t, true)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || a.Tell {
		t.Fatalf("%+v", a)
	}
	if a.Tags == nil || a.Tags.Checked != 3 || a.Tags.Match != 1 || a.Tags.Different != 1 || a.Tags.Missing != 1 || a.Tags.At.IsZero() {
		t.Fatalf("tags %+v", a.Tags)
	}
	const want = "tags: 1 of 3 tracks is tagged as another recording (1-02 is tagged as track 1-03), 1 has no recording ID"
	if !strings.Contains(a.Why, want) {
		t.Fatalf("why %q lacks %q", a.Why, want)
	}
	if !a.TagsMade {
		t.Errorf("the tags alone made it unsure: TagsMade should be set")
	}
}

// Tags off: no counts, the files pass.
func TestCheckWithoutRecordingTags(t *testing.T) {
	r := tagsRig(t, false)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "pass" || a.Tags != nil || strings.Contains(a.Why, "tags:") {
		t.Fatalf("%+v", a)
	}
}

// The one-off pass: albums checked before 0.18.0 get their tags read, in
// the sweep hours, without a full check (Checks and CheckedAt stay); a
// file tagged as another recording turns a pass unsure.
func TestTagPassBackfills(t *testing.T) {
	r := tagsRig(t, false)
	r.start()
	r.feed("import_done.jsonl")
	before := r.waitAlbum(9001, 10*time.Second)
	r.stop()
	if before.Tags != nil || before.Result != "pass" {
		t.Fatalf("setup: %+v", before)
	}

	r.cfg.Options.RecordingTags = true
	r.cfg.TagPass, r.cfg.TagStep = true, time.Millisecond
	r.cfg.SweepPerHour, r.cfg.SweepHours = 3600, Window{}
	tags := make(chan int64, 4)
	r.cfg.OnTags = func(id int64) { tags <- id }
	r.open()
	r.start()
	select {
	case id := <-tags:
		if id != 9001 {
			t.Fatalf("tags read for %d", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("tag pass never read album 9001")
	}
	a := r.st.Snapshot().Albums[9001]
	if a.Tags == nil || a.Tags.Different != 1 || a.Tags.Checked != 3 {
		t.Fatalf("tags %+v", a.Tags)
	}
	if a.Checks != before.Checks || !a.CheckedAt.Equal(before.CheckedAt) || a.FilesKey != before.FilesKey {
		t.Errorf("a tag read is not a check: checks %d -> %d, at %v -> %v", before.Checks, a.Checks, before.CheckedAt, a.CheckedAt)
	}
	if a.Result != "unsure" || !a.TagsMade || !strings.Contains(a.Why, "tags: 1 of 3 tracks is tagged as another recording") || a.Tell {
		t.Errorf("%+v", a)
	}
	// once: a second start finds nothing left to read
	r.stop()
	r.open()
	r.start()
	select {
	case id := <-tags:
		t.Fatalf("album %d read again", id)
	case <-time.After(300 * time.Millisecond):
	}
}

// Outside the sweep hours, or with the sweep off, the pass waits.
func TestTagPassKeepsSweepHours(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perHour int
		hours   Window
	}{
		{"outside the hours", 3600, Window{Start: (time.Now().Hour() + 2) % 24, End: (time.Now().Hour() + 3) % 24}},
		{"sweep off", 0, Window{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tagsRig(t, false)
			r.start()
			r.feed("import_done.jsonl")
			r.waitAlbum(9001, 10*time.Second)
			r.stop()
			r.cfg.Options.RecordingTags = true
			r.cfg.TagPass, r.cfg.TagStep = true, time.Millisecond
			r.cfg.SweepPerHour, r.cfg.SweepHours = tc.perHour, tc.hours
			tags := make(chan int64, 4)
			r.cfg.OnTags = func(id int64) { tags <- id }
			r.open()
			r.start()
			select {
			case id := <-tags:
				t.Fatalf("album %d read", id)
			case <-time.After(300 * time.Millisecond):
			}
			if a := r.st.Snapshot().Albums[9001]; a.Tags != nil {
				t.Fatalf("tags %+v", a.Tags)
			}
		})
	}
}

// The pass leaves an album alone whose files changed since its verdict
// (its full check comes from the event or the sweep), and one whose tags
// were read since the pass was planned.
func TestTagOneSkips(t *testing.T) {
	r := tagsRig(t, true)
	rec := state.AlbumRecord{ArtistID: 42, Artist: "Lab Lanterns", Name: "Small Hours", FilesKey: "not the files' key", Result: "pass", Checks: 1}
	seed(t, r, 9001, rec)
	if err := r.a.tagOne(context.Background(), 9001); err != nil {
		t.Fatal(err)
	}
	if a := r.st.Snapshot().Albums[9001]; a.Tags != nil || a.Result != "pass" {
		t.Fatalf("changed files: %+v", a)
	}
}

// seed writes one album record as an earlier run would have left it.
func seed(t *testing.T, r *rig, id int64, rec state.AlbumRecord) {
	t.Helper()
	if err := r.st.PutAlbum(id, rec); err != nil {
		t.Fatal(err)
	}
}

// A re-read that no longer finds another recording (MusicBrainz said the
// id was merged) puts back the pass the tags alone had taken away; a
// result something else made unsure stays unsure.
func TestTagMerge(t *testing.T) {
	diff := &musiccheck.TagResult{Status: musiccheck.Unsure, Summary: musiccheck.TagSummary{Checked: 2, Different: 1, Match: 1}}
	ok := &musiccheck.TagResult{Status: musiccheck.Pass, Summary: musiccheck.TagSummary{Checked: 2, Merged: 1, Match: 1}}
	for _, tc := range []struct {
		name             string
		result, why      string
		made             bool
		tr               *musiccheck.TagResult
		wantRes, wantWhy string
		wantMade         bool
	}{
		{"pass, tags differ", "pass", "identity not checked: no AcoustID key", false, diff,
			"unsure", "identity not checked: no AcoustID key; tags: 1 of 2 tracks is tagged as another recording", true},
		{"made by tags, now merged", "unsure", "tags: 1 of 2 tracks is tagged as another recording (MusicBrainz not reached for 1)", true, ok,
			"pass", "", false},
		{"unsure for its lengths", "unsure", "shape: 1 track(s) the wrong length", false, diff,
			"unsure", "shape: 1 track(s) the wrong length; tags: 1 of 2 tracks is tagged as another recording", false},
		{"fail stays fail", "fail", "files: 1 of 2 files damaged", false, ok,
			"fail", "files: 1 of 2 files damaged", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, why, made := tagMerge(tc.result, tc.why, tc.made, tc.tr)
			if res != tc.wantRes || why != tc.wantWhy || made != tc.wantMade {
				t.Errorf("got %q %q %v, want %q %q %v", res, why, made, tc.wantRes, tc.wantWhy, tc.wantMade)
			}
		})
	}
}

func TestTagsMade(t *testing.T) {
	diff := &musiccheck.TagResult{Status: musiccheck.Unsure}
	unsure, pass := musiccheck.Unsure, musiccheck.Pass
	for _, tc := range []struct {
		name string
		v    musiccheck.Verdict
		note string
		want bool
	}{
		{"pass until the tags", musiccheck.Verdict{Result: unsure, BeforeTags: pass, Tags: diff}, "", true},
		{"unsure before the tags", musiccheck.Verdict{Result: unsure, BeforeTags: unsure, Tags: diff}, "", false},
		{"another pressing", musiccheck.Verdict{Result: unsure, BeforeTags: pass, Tags: diff, OtherPressing: &musiccheck.PressingFit{}}, "", false},
		{"left-out note", musiccheck.Verdict{Result: unsure, BeforeTags: pass, Tags: diff}, "3 audio files left out", false},
		{"tags fine", musiccheck.Verdict{Result: unsure, BeforeTags: pass, Tags: &musiccheck.TagResult{Status: pass}}, "", false},
		{"no tags read", musiccheck.Verdict{Result: unsure, BeforeTags: pass}, "", false},
	} {
		if got := tagsMade(tc.v, tc.note); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Pressings of album 9001 (holyarrs/testdata/api/album_9001.json).
const (
	pressChosen = "00000000-0000-4000-8000-000000019001" // Small Hours (2025, GB, CD)
	pressDigi   = "00000000-0000-4000-8000-000000019002" // Small Hours (2025, XW, Digital Media)
	rec999      = "00000000-0000-4000-8000-000000000999" // on none of them
)

// recFrom is album 9001 with track 2 tagged as a recording from release
// rel (its MusicBrainz album id); tracks 1 and 3 match.
func recFrom(t *testing.T, rel string) fstest.MapFS {
	m := smallHours(t)
	for p, f := range m {
		kv := map[string]string{"TRACKNUMBER": strings.TrimPrefix(filepath.Base(p), "0")[:1], "DISCNUMBER": "1"}
		switch {
		case strings.Contains(p, "/01 - "):
			kv["MUSICBRAINZ_TRACKID"] = rec501
		case strings.Contains(p, "/02 - "):
			kv["MUSICBRAINZ_TRACKID"], kv["MUSICBRAINZ_ALBUMID"] = rec999, rel
		default:
			kv["MUSICBRAINZ_TRACKID"] = rec503
		}
		m[p] = retag(t, f, kv)
	}
	return m
}

// A file tagged as a recording from another of the album's pressings in
// HolyArrs says which one, named from HolyArrs (no MusicBrainz needed).
func TestCheckNamesOtherPressing(t *testing.T) {
	r := tagsRigFS(t, true, recFrom(t, pressDigi))
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	const want = ", from Small Hours (2025, XW, Digital Media): another pressing of this album"
	if a.Result != "unsure" || !strings.Contains(a.Why, want) {
		t.Fatalf("result %s why %q, want %q", a.Result, a.Why, want)
	}
	if a.Tags == nil || a.Tags.FromRelease != pressDigi || a.Tags.FromKind != musiccheck.FromPressing || a.Tags.FromTracks != 1 {
		t.Errorf("tags %+v", a.Tags)
	}
}

// Tagged with the chosen pressing itself: nothing to point at.
func TestCheckOwnPressingNotNamed(t *testing.T) {
	r := tagsRigFS(t, true, recFrom(t, pressChosen))
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || strings.Contains(a.Why, "from ") || a.Tags == nil || a.Tags.FromRelease != "" || a.Tags.From != "" {
		t.Fatalf("result %s why %q tags %+v", a.Result, a.Why, a.Tags)
	}
	if !strings.Contains(a.Why, "tags: 1 of 3 tracks is tagged as another recording (1-02)") {
		t.Errorf("why %q", a.Why)
	}
}

// The back-fill names the release the same way.
func TestTagPassNamesOtherPressing(t *testing.T) {
	r := tagsRigFS(t, false, recFrom(t, pressDigi))
	r.start()
	r.feed("import_done.jsonl")
	before := r.waitAlbum(9001, 10*time.Second)
	r.stop()
	if before.Tags != nil || before.Result != "pass" {
		t.Fatalf("setup: %+v", before)
	}
	r.cfg.Options.RecordingTags = true
	r.cfg.TagPass, r.cfg.TagStep = true, time.Millisecond
	r.cfg.SweepPerHour, r.cfg.SweepHours = 3600, Window{}
	tags := make(chan int64, 4)
	r.cfg.OnTags = func(id int64) { tags <- id }
	r.open()
	r.start()
	select {
	case <-tags:
	case <-time.After(10 * time.Second):
		t.Fatal("tag pass never read album 9001")
	}
	a := r.st.Snapshot().Albums[9001]
	if a.Tags == nil || a.Tags.FromKind != musiccheck.FromPressing || !strings.Contains(a.Why, "from Small Hours (2025, XW, Digital Media): another pressing of this album") {
		t.Fatalf("why %q tags %+v", a.Why, a.Tags)
	}
}

// recAllFrom is album 9001 with every track tagged as a recording of
// release rel (...0991-...0993): the whole album is another pressing.
func recAllFrom(t *testing.T, rel string) fstest.MapFS {
	m := smallHours(t)
	for p, f := range m {
		n := strings.TrimPrefix(filepath.Base(p), "0")[:1]
		m[p] = retag(t, f, map[string]string{"TRACKNUMBER": n, "DISCNUMBER": "1",
			"MUSICBRAINZ_TRACKID": "00000000-0000-4000-8000-00000000099" + n, "MUSICBRAINZ_ALBUMID": rel})
	}
	return m
}

// digiOwnRecordings gives album 9001's digital pressing (19002) its own
// recordings, ...0991-...0993, as a digital release often has.
func digiOwnRecordings(t *testing.T, r *rig) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(apiDir, "album_9001.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d holyarrs.AlbumDetail
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	for i := range d.Pressings {
		if d.Pressings[i].ID != 19002 {
			continue
		}
		for j := range d.Pressings[i].Tracks {
			d.Pressings[i].Tracks[j].RecordingID = fmt.Sprintf("00000000-0000-4000-8000-00000000099%d", d.Pressings[i].Tracks[j].Number)
		}
	}
	b, _ = json.Marshal(d)
	r.f.Set(album9001, b)
}

const digiLabel = "XW, Digital Media" // in the pressing's Label

// 0.18.0 review: a whole album tagged as one of its other pressings is
// offered that pressing (Use pressing), not Retag.
func TestCheckOffersTaggedPressing(t *testing.T) {
	r := tagsRigFS(t, true, recAllFrom(t, pressDigi))
	digiOwnRecordings(t, r)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || a.Tags == nil || a.Tags.Different != 3 || a.Tags.FromKind != musiccheck.FromPressing {
		t.Fatalf("result %s why %q tags %+v", a.Result, a.Why, a.Tags)
	}
	if a.PressingID != 19002 || !strings.Contains(a.PressingLabel, digiLabel) {
		t.Errorf("pressing %d %q, want 19002 %s", a.PressingID, a.PressingLabel, digiLabel)
	}
}

// Tagged as that release, but with recordings HolyArrs doesn't list on it:
// no switch is offered on the release id alone.
func TestCheckTaggedPressingNeedsItsRecordings(t *testing.T) {
	r := tagsRigFS(t, true, recAllFrom(t, pressDigi))
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Tags == nil || a.Tags.Different != 3 || a.PressingID != 0 {
		t.Fatalf("pressing %d tags %+v", a.PressingID, a.Tags)
	}
}

// One file of three tagged from another pressing is a retag, not a switch.
func TestCheckPartlyTaggedPressingNotOffered(t *testing.T) {
	r := tagsRigFS(t, true, recFrom(t, pressDigi))
	digiOwnRecordings(t, r)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Tags == nil || a.Tags.FromKind != musiccheck.FromPressing || a.PressingID != 0 {
		t.Fatalf("pressing %d tags %+v", a.PressingID, a.Tags)
	}
}

// The back-fill offers the pressing the same way.
func TestTagPassOffersTaggedPressing(t *testing.T) {
	r := tagsRigFS(t, false, recAllFrom(t, pressDigi))
	digiOwnRecordings(t, r)
	r.start()
	r.feed("import_done.jsonl")
	before := r.waitAlbum(9001, 10*time.Second)
	r.stop()
	if before.Tags != nil || before.PressingID != 0 || before.Result != "pass" {
		t.Fatalf("setup: %+v", before)
	}
	r.cfg.Options.RecordingTags = true
	r.cfg.TagPass, r.cfg.TagStep = true, time.Millisecond
	r.cfg.SweepPerHour, r.cfg.SweepHours = 3600, Window{}
	tags := make(chan int64, 4)
	r.cfg.OnTags = func(id int64) { tags <- id }
	r.open()
	r.start()
	select {
	case <-tags:
	case <-time.After(10 * time.Second):
		t.Fatal("tag pass never read album 9001")
	}
	a := r.st.Snapshot().Albums[9001]
	if a.Result != "unsure" || a.PressingID != 19002 || !strings.Contains(a.PressingLabel, digiLabel) {
		t.Fatalf("result %s pressing %d %q why %q", a.Result, a.PressingID, a.PressingLabel, a.Why)
	}
}

func TestWholeAlbumTaggedPressing(t *testing.T) {
	const r1, r2 = "rec-1", "rec-2"
	p := holyarrs.Pressing{ID: 7, TrackCount: 2, Tracks: []holyarrs.PressingTrack{{RecordingID: r1}, {RecordingID: "REC-2"}}}
	diff := func(ids ...string) []musiccheck.TagTrack {
		var out []musiccheck.TagTrack
		for _, id := range ids {
			out = append(out, musiccheck.TagTrack{Status: musiccheck.TagDifferent, Tagged: id})
		}
		return out
	}
	whole := musiccheck.TagResult{Tracks: diff(r1, r2), Summary: musiccheck.TagSummary{Checked: 2, Different: 2, FromTracks: 2}}
	chosen, noID, other := p, p, p
	chosen.Chosen, noID.ID, other.TrackCount = true, 0, 8
	partly := whole
	partly.Summary = musiccheck.TagSummary{Checked: 2, Different: 1, Match: 1, FromTracks: 1}
	split := whole
	split.Summary.FromTracks = 1
	stranger := whole
	stranger.Tracks = diff(r1, "rec-9")
	for _, tc := range []struct {
		name string
		tr   musiccheck.TagResult
		p    holyarrs.Pressing
		want bool
	}{
		{"whole album", whole, p, true},
		{"chosen pressing", whole, chosen, false},
		{"no HolyArrs id", whole, noID, false},
		{"other track count", whole, other, false},
		{"some match", partly, p, false},
		{"split across releases", split, p, false},
		{"a recording not on it", stranger, p, false},
		{"nothing checked", musiccheck.TagResult{}, p, false},
	} {
		if got := wholeTaggedPressing(tc.tr, tc.p); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOfferOnTags(t *testing.T) {
	for _, tc := range []struct {
		result, why string
		want        bool
	}{
		{"pass", "", true},
		{"unsure", "tags: 3 of 3 tracks are tagged as another recording", true},
		{"unsure", "identity not checked: no track could be looked up; tags: 3 of 3", true},
		{"fail", "identity: 3 of 3 checked tracks are other recordings", false},
		{"unsure", "shape: boundary between tracks 1-02 and 1-03 moved 179.9s; tags: 5 of 5", false},
		{"unsure", "tags: x; shape: 1 of 3 tracks has the wrong length", false},
	} {
		if got := offerOnTags(tc.result, tc.why); got != tc.want {
			t.Errorf("%s %q: %v, want %v", tc.result, tc.why, got, tc.want)
		}
	}
}

func TestWholePressingFits(t *testing.T) {
	p := holyarrs.Pressing{ID: 7}
	for _, tc := range []struct {
		name string
		v    musiccheck.Verdict
		want bool
	}{
		{"tags only", musiccheck.Verdict{}, true},
		{"lengths pass", musiccheck.Verdict{Shape: &musiccheck.ShapeResult{Status: musiccheck.Pass}}, true},
		{"a boundary moved", musiccheck.Verdict{Shape: &musiccheck.ShapeResult{Status: musiccheck.Unsure}}, false},
		{"a damaged file", musiccheck.Verdict{Files: []musiccheck.FileResult{{Integrity: musiccheck.Pass}, {Integrity: musiccheck.Fail}}}, false},
		{"lengths fail, nothing fits", musiccheck.Verdict{Shape: &musiccheck.ShapeResult{Status: musiccheck.Fail}}, false},
	} {
		if got := wholePressingFits(nil, musiccheck.LocateResult{}, tc.v, p); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
