package musiccheck

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/dhowden/tag"
)

// Recording ids for the tag tests (made up, MusicBrainz-shaped).
const (
	recA   = "6f1b2a3c-0d4e-4f5a-8b6c-7d8e9f0a1b2c" // the fixtures' id (testdata/tags)
	recB   = "11111111-2222-4333-8444-555555555555"
	recC   = "22222222-3333-4444-8555-666666666666"
	recOld = "99999999-8888-4777-8666-555555555555" // merged into another
)

// ufidMP3 is an ID3v2.3 tag as Picard writes one for an MP3: the
// recording id in a UFID frame owned by musicbrainz.org, the release
// track id in a TXXX frame (which must not be read as the recording).
func ufidMP3(rec, releaseTrack string) *fstest.MapFile {
	var frames bytes.Buffer
	frame := func(id string, body []byte) {
		frames.WriteString(id)
		_ = binary.Write(&frames, binary.BigEndian, uint32(len(body)))
		frames.Write([]byte{0, 0})
		frames.Write(body)
	}
	if rec != "" {
		frame("UFID", append([]byte("http://musicbrainz.org\x00"), rec...))
	}
	if releaseTrack != "" {
		frame("TXXX", append([]byte("\x00MusicBrainz Release Track Id\x00"), releaseTrack...))
	}
	frame("TIT2", []byte("\x00A song"))
	n := frames.Len()
	var b bytes.Buffer
	b.WriteString("ID3\x03\x00\x00")
	b.Write([]byte{byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)})
	b.Write(frames.Bytes())
	b.Write(make([]byte, 64)) // where the audio would be
	return &fstest.MapFile{Data: b.Bytes()}
}

// twoUFIDMP3 is an MP3 as found in the library (Mogwai, Government
// Commissions): the recording id in a UFID owned by musicbrainz.org plus a
// second UFID whose owner is "MusicBrainz Release Track Id" holding the
// release track id. bogusFirst puts the stray frame first.
func twoUFIDMP3(rec, releaseTrack string, bogusFirst bool) *fstest.MapFile {
	var frames bytes.Buffer
	frame := func(id string, body []byte) {
		frames.WriteString(id)
		_ = binary.Write(&frames, binary.BigEndian, uint32(len(body)))
		frames.Write([]byte{0, 0})
		frames.Write(body)
	}
	good := func() {
		if rec != "" {
			frame("UFID", append([]byte("http://musicbrainz.org\x00"), rec...))
		}
	}
	bogus := func() { frame("UFID", append([]byte("MusicBrainz Release Track Id\x00"), releaseTrack...)) }
	if bogusFirst {
		bogus()
		good()
	} else {
		good()
		bogus()
	}
	frame("TIT2", []byte("\x00A song"))
	n := frames.Len()
	var b bytes.Buffer
	b.WriteString("ID3\x03\x00\x00")
	b.Write([]byte{byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)})
	b.Write(frames.Bytes())
	b.Write(make([]byte, 64))
	return &fstest.MapFile{Data: b.Bytes()}
}

// A second UFID whose owner merely mentions MusicBrainz is not the
// recording id, whatever order the frames (or the tag reader's map) come
// in. Before 0.18.0 the first UFID met in map order won, so such files read
// as another recording at random.
func TestRecordingTagTwoUFIDs(t *testing.T) {
	for _, bogusFirst := range []bool{false, true} {
		fsys := fstest.MapFS{"a.mp3": twoUFIDMP3(recA, recB, bogusFirst)}
		for i := 0; i < 50; i++ {
			if got, kind := ReadRecordingTag(fsys, "a.mp3"); kind != TagRead || got != recA {
				t.Fatalf("bogusFirst=%v read %d: got %q (%s), want %s", bogusFirst, i, got, kind, recA)
			}
		}
	}
	// only the stray UFID: no recording id
	fsys := fstest.MapFS{"b.mp3": twoUFIDMP3("", recB, false)}
	if got, kind := ReadRecordingTag(fsys, "b.mp3"); kind != TagRead || got != "" {
		t.Errorf("stray UFID only: got %q (%s), want none", got, kind)
	}
}

// The ids are read in a fixed order of preference, never in map order:
// one raw map holding two candidates gives the same answer every time.
func TestTagIDsDeterministic(t *testing.T) {
	rec := map[string]interface{}{
		"UFID":                 &tag.UFID{Provider: "http://musicbrainz.org", Identifier: []byte(recA)},
		"UFID_0":               &tag.UFID{Provider: "MusicBrainz Release Track Id", Identifier: []byte(recB)},
		"musicbrainz_trackid":  recC,
		"TXXX":                 &tag.Comm{Description: "MusicBrainz Track Id", Text: recC},
		"musicbrainz track id": recC,
	}
	rel := map[string]interface{}{
		"musicbrainz_albumid":  recB,
		"MUSICBRAINZ_ALBUMID":  recC,
		"TXXX":                 &tag.Comm{Description: "MusicBrainz Album Id", Text: recA},
		"musicbrainz album id": recA,
	}
	wantRec, wantRel := recordingID(rec), releaseID(rel)
	if wantRec != recA {
		t.Fatalf("recordingID = %q, want the musicbrainz.org UFID %s", wantRec, recA)
	}
	// no UFID: two Vorbis-style keys that disagree (a file tagged twice)
	rec2 := map[string]interface{}{"musicbrainz_trackid": recB, "MUSICBRAINZ_TRACKID": recC}
	wantRec2 := recordingID(rec2)
	for i := 0; i < 200; i++ {
		if got := recordingID(rec2); got != wantRec2 {
			t.Fatalf("recordingID (two keys) read %d: %q, first read %q", i, got, wantRec2)
		}
		if got := recordingID(rec); got != wantRec {
			t.Fatalf("recordingID read %d: %q, first read %q", i, got, wantRec)
		}
		if got := releaseID(rel); got != wantRel {
			t.Fatalf("releaseID read %d: %q, first read %q", i, got, wantRel)
		}
	}
}

// freeformM4A is an MP4 header carrying the recording id the way Picard
// writes it: an iTunes freeform atom (----, mean com.apple.iTunes, name
// "MusicBrainz Track Id") whose data atom holds type 1 (UTF-8), a 4-byte
// locale, then the text.
func freeformM4A(rec string) *fstest.MapFile {
	atom := func(name string, body ...[]byte) []byte {
		n := 8
		for _, x := range body {
			n += len(x)
		}
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(n))
		b.WriteString(name)
		for _, x := range body {
			b.Write(x)
		}
		return b.Bytes()
	}
	full := func(rest string) []byte { return append([]byte{0, 0, 0, 0}, rest...) } // version + flags
	ff := atom("----",
		atom("mean", full("com.apple.iTunes")),
		atom("name", full("MusicBrainz Track Id")),
		atom("data", []byte{0, 0, 0, 1}, []byte{0, 0, 0, 0}, []byte(rec)))
	title := atom("\xa9nam", atom("data", []byte{0, 0, 0, 1}, []byte{0, 0, 0, 0}, []byte("A song")))
	meta := atom("meta", []byte{0, 0, 0, 0}, atom("hdlr", make([]byte, 25)), atom("ilst", title, ff))
	var b bytes.Buffer
	b.Write(atom("ftyp", []byte("M4A "), []byte{0, 0, 2, 0}, []byte("M4A mp42isom")))
	b.Write(atom("moov", atom("udta", meta)))
	return &fstest.MapFile{Data: b.Bytes()}
}

func fixture(t *testing.T, name string) *fstest.MapFile {
	t.Helper()
	b, err := os.ReadFile("testdata/tags/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return &fstest.MapFile{Data: b}
}

// Every format Picard tags carries the recording id where the check reads
// it, and the MP3 release track id is not taken for it.
func TestRecordingTagFormats(t *testing.T) {
	cases := map[string]*fstest.MapFile{
		"a.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recA}, 0),
		"a.mp3":  ufidMP3(recA, recB),
		"a.m4a":  freeformM4A(recA),
		"a.opus": fixture(t, "rec.opus"),
		"a.ogg":  fixture(t, "rec.ogg"),
	}
	for name, f := range cases {
		got, kind := ReadRecordingTag(fstest.MapFS{name: f}, name)
		if kind != TagRead || got != recA {
			t.Errorf("%s: got %q (%s), want %q", name, got, kind, recA)
		}
		if tg := ReadTags(fstest.MapFS{name: f}, name); tg.RecordingID != recA {
			t.Errorf("%s: ReadTags recording %q, want %q", name, tg.RecordingID, recA)
		}
	}
	// Picard's MP3 with only the release track id: no recording id.
	if got, kind := ReadRecordingTag(fstest.MapFS{"b.mp3": ufidMP3("", recB)}, "b.mp3"); kind != TagRead || got != "" {
		t.Errorf("release track id only: got %q (%s), want none", got, kind)
	}
}

// errFS fails to open one name with a permission error.
type errFS struct {
	fstest.MapFS
	bad string
}

func (e errFS) Open(name string) (fs.File, error) {
	if name == e.bad {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return e.MapFS.Open(name)
}

// resolver is a fake MusicBrainz: ids map to what they resolve to now;
// err answers every call; calls counts them.
type resolver struct {
	now   map[string]string
	err   error
	calls int
}

func (r *resolver) RecordingNow(_ context.Context, id string) (string, error) {
	r.calls++
	if r.err != nil {
		return "", r.err
	}
	if v, ok := r.now[id]; ok {
		if v == "" {
			return "", ErrNoRecording
		}
		return v, nil
	}
	return id, nil
}

func loc1(tracks ...Located) LocateResult { return LocateResult{Tracks: tracks} }

func trackAt(n int, path, rec string) Located {
	return Located{Track: Track{Disc: 1, Number: n, RecordingID: rec, HasFile: path != ""}, Path: path, By: ByLinked}
}

func TestRecordingTagOutcomes(t *testing.T) {
	fsys := errFS{MapFS: fstest.MapFS{
		"01.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recA}, 1),
		"02.flac": taggedFLAC(map[string]string{"TITLE": "no id"}, 2),
		"03.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recC}, 3), // track 4's recording
		"04.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": "88888888-7777-4666-8555-444444444444"}, 4),
		"05.mp3":  {Data: []byte("ID3\x03\x00\x00\x00\x00\x01\x00TIT2\x00\x00\x0f\xff\x00\x00abc")}, // a frame past the end
		"06.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recA}, 6),
		"07.wav":  blob(256), // no tag format at all: no id
	}, bad: "06.flac"}
	release := []Track{
		{Disc: 1, Number: 1, RecordingID: recA}, {Disc: 1, Number: 2, RecordingID: recB},
		{Disc: 1, Number: 3, RecordingID: recB}, {Disc: 1, Number: 4, RecordingID: recC},
		{Disc: 1, Number: 5, RecordingID: recB}, {Disc: 1, Number: 6, RecordingID: recA},
		{Disc: 1, Number: 7, RecordingID: recB}, {Disc: 1, Number: 8, RecordingID: recB},
		{Disc: 1, Number: 9},
	}
	loc := loc1(trackAt(1, "01.flac", recA), trackAt(2, "02.flac", recB), trackAt(3, "03.flac", recB), trackAt(4, "04.flac", recC),
		trackAt(5, "05.mp3", recB), trackAt(6, "06.flac", recA), trackAt(7, "07.wav", recB),
		trackAt(8, "", recB), // no file: not compared
		Located{Track: Track{Disc: 1, Number: 9, HasFile: true}, Path: "01.flac", By: ByLinked}) // no expected id
	mb := &resolver{}
	r := CheckRecordingTags(context.Background(), fsys, loc, release, mb)
	s := r.Summary
	want := TagSummary{Checked: 7, Match: 1, Missing: 2, Different: 2, Unreadable: 2}
	if s.Checked != want.Checked || s.Match != want.Match || s.Missing != want.Missing || s.Different != want.Different || s.Unreadable != want.Unreadable || s.Merged != 0 || s.Old != 0 {
		t.Fatalf("summary %+v, want %+v", s, want)
	}
	if r.Status != Unsure {
		t.Errorf("status %s, want unsure (two tracks tagged as other recordings)", r.Status)
	}
	byNo := map[int]TagTrack{}
	for _, tt := range r.Tracks {
		byNo[tt.Number] = tt
	}
	if _, ok := byNo[1]; ok {
		t.Errorf("a matching track is listed: %+v", byNo[1])
	}
	if tt := byNo[3]; tt.Status != TagDifferent || tt.Other != "1-04" || tt.Tagged != recC {
		t.Errorf("track 3 (tagged as track 4): %+v", tt)
	}
	if tt := byNo[4]; tt.Status != TagDifferent || tt.Other != "" || tt.Tagged == "" {
		t.Errorf("track 4: %+v", tt)
	}
	if byNo[2].Status != TagMissing || byNo[7].Status != TagMissing {
		t.Errorf("tracks 2 and 7 should be missing: %+v %+v", byNo[2], byNo[7])
	}
	if byNo[5].Status != TagUnreadable || byNo[6].Status != TagUnreadable {
		t.Errorf("tracks 5 and 6 should be unreadable: %+v %+v", byNo[5], byNo[6])
	}
	// track 3 names a track of this release: a swap, no lookup; track 4
	// needs both ids looked up
	if mb.calls != 2 {
		t.Errorf("MusicBrainz asked %d times, want 2 (track 4's two ids)", mb.calls)
	}
	if s.First != "1-03 is tagged as track 1-04" {
		t.Errorf("first = %q", s.First)
	}
	txt := s.Text()
	for _, w := range []string{"2 of 7 tracks are tagged as another recording (1-03 is tagged as track 1-04)", "2 have no recording ID", "2 tags couldn't be read"} {
		if !strings.Contains(txt, w) {
			t.Errorf("text %q lacks %q", txt, w)
		}
	}
	if s.Issues() != 6 {
		t.Errorf("issues = %d, want 6", s.Issues())
	}
}

func TestRecordingTagMerged(t *testing.T) {
	fsys := fstest.MapFS{
		"01.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recOld}, 1), // tag merged into recA
		"02.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recB}, 2),   // HolyArrs' recOld merged into recB
		"03.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": "not-an-id"}, 3),
		"04.flac": taggedFLAC(map[string]string{"MUSICBRAINZ_TRACKID": recC}, 4), // gone from MusicBrainz
	}
	release := []Track{{Disc: 1, Number: 1, RecordingID: recA}, {Disc: 1, Number: 2, RecordingID: recOld},
		{Disc: 1, Number: 3, RecordingID: recA}, {Disc: 1, Number: 4, RecordingID: recA}}
	loc := loc1(trackAt(1, "01.flac", recA), trackAt(2, "02.flac", recOld), trackAt(3, "03.flac", recA), trackAt(4, "04.flac", recA))
	// recOld resolves differently per run: merged into recA for track 1,
	// into recB for track 2. One fake can't do both, so two runs.
	mb := &resolver{now: map[string]string{recOld: recA, recC: ""}}
	// without track 2, whose expected recOld would make track 1 a swap
	r := CheckRecordingTags(context.Background(), fsys, loc1(loc.Tracks[0], loc.Tracks[2], loc.Tracks[3]), []Track{release[0], release[2], release[3]}, mb)
	by := map[int]TagTrack{}
	for _, tt := range r.Tracks {
		by[tt.Number] = tt
	}
	if tt := by[1]; tt.Status != TagMerged || tt.Tagged != recOld {
		t.Errorf("track 1: %+v, want merged", tt)
	}
	if tt := by[3]; tt.Status != TagDifferent || !strings.Contains(tt.Note, "not a MusicBrainz id") {
		t.Errorf("track 3: %+v, want different, not an id", tt)
	}
	if tt := by[4]; tt.Status != TagDifferent || !strings.Contains(tt.Note, "not on MusicBrainz") {
		t.Errorf("track 4: %+v, want different, not on MusicBrainz", tt)
	}
	if r.Summary.Merged != 1 || r.Summary.Different != 2 || r.Status != Unsure {
		t.Errorf("summary %+v status %s", r.Summary, r.Status)
	}
	if !strings.Contains(r.Summary.Text(), "1 is tagged with a recording ID MusicBrainz has merged: retag") {
		t.Errorf("text %q", r.Summary.Text())
	}

	mb2 := &resolver{now: map[string]string{recOld: recB}}
	r = CheckRecordingTags(context.Background(), fsys, loc1(loc.Tracks[1]), release, mb2)
	if len(r.Tracks) != 1 || r.Tracks[0].Status != TagOld || r.Summary.Old != 1 {
		t.Fatalf("track 2: %+v, want old (HolyArrs holds the merged id)", r.Tracks)
	}
	if r.Status != Pass && r.Status != Unknown {
		t.Errorf("an old id in HolyArrs is not a wrong file: status %s", r.Status)
	}
	if got := r.Summary.Text(); got != "HolyArrs holds a merged recording ID for 1 of 1 track: refresh the artist" {
		t.Errorf("text %q", r.Summary.Text())
	}

	// MusicBrainz down: still different, but marked unconfirmed.
	mb3 := &resolver{err: errors.New("musicbrainz: HTTP 503")}
	r = CheckRecordingTags(context.Background(), fsys, loc1(loc.Tracks[0]), release[:1], mb3)
	if len(r.Tracks) != 1 || r.Tracks[0].Status != TagDifferent || !r.Tracks[0].Unconfirmed || r.Summary.Unconfirmed != 1 {
		t.Fatalf("MusicBrainz down: %+v", r.Tracks)
	}
	if !strings.Contains(r.Summary.Text(), "MusicBrainz not reached") {
		t.Errorf("text %q", r.Summary.Text())
	}
	// No resolver at all: different, unconfirmed.
	r = CheckRecordingTags(context.Background(), fsys, loc1(loc.Tracks[0]), release[:1], nil)
	if r.Tracks[0].Status != TagDifferent || !r.Tracks[0].Unconfirmed {
		t.Errorf("no resolver: %+v", r.Tracks[0])
	}
}

// Untagged files are a note, never unsure on their own.
func TestRecordingTagMissingOnly(t *testing.T) {
	fsys := fstest.MapFS{"01.flac": taggedFLAC(map[string]string{"TITLE": "x"}, 1)}
	r := CheckRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA)), []Track{{Disc: 1, Number: 1, RecordingID: recA}}, nil)
	if r.Status == Unsure || r.Status == Fail || r.Summary.Missing != 1 || r.Summary.Issues() != 1 {
		t.Errorf("status %s summary %+v", r.Status, r.Summary)
	}
	if got := r.Summary.Text(); got != "1 of 1 track has no recording ID" {
		t.Errorf("text %q", got)
	}
	var zero TagSummary
	if zero.Issues() != 0 || zero.Text() != "" {
		t.Errorf("empty summary: %d %q", zero.Issues(), zero.Text())
	}
}

// goldenTagged is golden clean.flac with new Vorbis comments, so it decodes
// cleanly and carries the tags given.
func goldenTagged(t *testing.T, kv map[string]string) *fstest.MapFile {
	t.Helper()
	d, err := os.ReadFile("../testdata/golden/clean.flac")
	if err != nil {
		t.Fatal(err)
	}
	var si []byte
	i := 4
	for {
		h := d[i]
		n := int(d[i+1])<<16 | int(d[i+2])<<8 | int(d[i+3])
		if h&0x7f == 0 {
			si = d[i+4 : i+4+n]
		}
		i += 4 + n
		if h&0x80 != 0 {
			break
		}
	}
	f := taggedFLAC(kv, 0)
	var b bytes.Buffer
	b.WriteString("fLaC")
	b.Write([]byte{0, 0, 0, byte(len(si))})
	b.Write(si)
	b.Write(f.Data[4+4+34:])
	b.Write(d[i:])
	return &fstest.MapFile{Data: b.Bytes()}
}

func TestCheckAlbumRecordingTags(t *testing.T) {
	fsys := fstest.MapFS{
		"01.flac": goldenTagged(t, map[string]string{"MUSICBRAINZ_TRACKID": recA}),
		"02.flac": goldenTagged(t, map[string]string{"MUSICBRAINZ_TRACKID": recC}),
	}
	tracks := []Track{{Disc: 1, Number: 1, RecordingID: recA, LengthMS: 8000, HasFile: true}, {Disc: 1, Number: 2, RecordingID: recB, LengthMS: 8000, HasFile: true}}
	loc := loc1(Located{Track: tracks[0], Path: "01.flac", By: ByLinked}, Located{Track: tracks[1], Path: "02.flac", By: ByLinked})
	album := &Album{Tracks: tracks}
	ctx := context.Background()

	v := CheckAlbum(ctx, fsys, loc, album, Options{Level: LevelShape})
	if v.Tags != nil || v.Result != Pass {
		t.Fatalf("tags off: tags %+v result %s (%v)", v.Tags, v.Result, v.Reasons)
	}
	v = CheckAlbum(ctx, fsys, loc, album, Options{Level: LevelShape, RecordingTags: true})
	if v.Tags == nil || v.Tags.Summary.Different != 1 || v.Tags.Summary.Match != 1 {
		t.Fatalf("tags on: %+v", v.Tags)
	}
	if v.Result != Unsure {
		t.Errorf("a file tagged as another recording: result %s, want unsure", v.Result)
	}
	// "Files only" checks nothing but the files.
	if v = CheckAlbum(ctx, fsys, loc, album, Options{Level: LevelIntegrity, RecordingTags: true}); v.Tags != nil {
		t.Errorf("files only: tags %+v", v.Tags)
	}
}

func TestMusicBrainzRecordingNow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/recording/" + recOld:
			_, _ = w.Write([]byte(`{"id":"` + recA + `","title":"A song"}`))
		case "/recording/" + recA:
			_, _ = w.Write([]byte(`{"id":"` + recA + `","title":"A song"}`))
		default:
			http.Error(w, `{"error":"Not Found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	m := &MusicBrainz{BaseURL: srv.URL, UserAgent: "test/1"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if got, err := m.RecordingNow(ctx, recOld); err != nil || got != recA {
		t.Errorf("merged: %q %v, want %q", got, err, recA)
	}
	if _, err := m.RecordingNow(ctx, recC); !errors.Is(err, ErrNoRecording) {
		t.Errorf("gone: %v, want ErrNoRecording", err)
	}
}
