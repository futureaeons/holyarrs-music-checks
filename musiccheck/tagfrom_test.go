package musiccheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// Release ids for the "where are these recordings from" tests.
const (
	relOurs   = "aaaaaaaa-0000-4000-8000-000000000001" // the pressing HolyArrs chose
	relSibA   = "aaaaaaaa-0000-4000-8000-000000000002" // same release group
	relOther  = "bbbbbbbb-0000-4000-8000-000000000003" // another album
	relOther2 = "bbbbbbbb-0000-4000-8000-000000000004"
	rgOurs    = "cccccccc-0000-4000-8000-000000000001"
	rgOther   = "cccccccc-0000-4000-8000-000000000002"
)

// namer is a resolver that also names releases. Releases missing from rel
// answer ErrNoRecording-like not found; err answers every release call.
type namer struct {
	resolver
	rel    map[string]MBRelease
	relErr error
	asked  map[string]int
}

func (n *namer) ReleaseOf(_ context.Context, id string) (MBRelease, error) {
	if n.asked == nil {
		n.asked = map[string]int{}
	}
	n.asked[id]++
	if n.relErr != nil {
		return MBRelease{}, n.relErr
	}
	r, ok := n.rel[id]
	if !ok {
		return MBRelease{}, errMBNotFound
	}
	return r, nil
}

func mbRel(id, title, date, country, group string, formats ...string) MBRelease {
	r := MBRelease{ID: id, Title: title, Date: date, Country: country}
	r.ReleaseGroup = &struct {
		ID string `json:"id"`
	}{ID: group}
	for i, f := range formats {
		r.Media = append(r.Media, struct {
			Position int    `json:"position"`
			Format   string `json:"format,omitempty"`
			Tracks   []struct {
				Position  int    `json:"position"`
				Title     string `json:"title"`
				Length    int64  `json:"length"`
				Recording struct {
					ID string `json:"id"`
				} `json:"recording"`
			} `json:"tracks"`
		}{Position: i + 1, Format: f})
	}
	return r
}

func relFLAC(rec, rel string, n int) *fstest.MapFile {
	m := map[string]string{"MUSICBRAINZ_TRACKID": rec}
	if rel != "" {
		m["MUSICBRAINZ_ALBUMID"] = rel
	}
	return taggedFLAC(m, n)
}

func ourAlbum(tracks ...Track) Album {
	return Album{ReleaseMBID: relOurs, ReleaseGroupMBID: rgOurs, Tracks: tracks}
}

// Files tagged as recordings of another album say which one, and that it
// is another album (not a pressing of this one).
func TestTagsFromAnotherAlbum(t *testing.T) {
	fsys := fstest.MapFS{
		"01.flac": relFLAC(recB, relOther, 1),
		"02.flac": relFLAC(recC, relOther, 2),
	}
	tracks := []Track{{Disc: 1, Number: 1, RecordingID: recA}, {Disc: 1, Number: 2, RecordingID: recOld}}
	mb := &namer{rel: map[string]MBRelease{relOther: mbRel(relOther, "Under Wraps: The Unwrapped Edition", "2026-03-06", "XW", rgOther, "Digital Media", "Digital Media")}}
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA), trackAt(2, "02.flac", recOld)), ourAlbum(tracks...), mb)
	s := r.Summary
	if s.Different != 2 || r.Status != Unsure {
		t.Fatalf("summary %+v status %s", s, r.Status)
	}
	if s.From != "Under Wraps: The Unwrapped Edition (2026, XW, 2×Digital Media)" || s.FromKind != FromAlbum || s.FromRelease != relOther || s.FromTracks != 2 {
		t.Errorf("from = %q kind %q release %q tracks %d", s.From, s.FromKind, s.FromRelease, s.FromTracks)
	}
	want := "2 of 2 tracks are tagged as another recording (1-01), from Under Wraps: The Unwrapped Edition (2026, XW, 2×Digital Media): another album"
	if got := s.Text(); got != want {
		t.Errorf("text\n got %q\nwant %q", got, want)
	}
	if len(r.Reasons) != 1 || r.Reasons[0] != want {
		t.Errorf("reasons %q, want the text with the release", r.Reasons)
	}
	// the caller finds it is the album's own pressing after all
	r.DropFrom()
	if r.Summary.From != "" || r.Summary.FromRelease != "" || r.Summary.FromTracks != 0 || r.Summary.FromKind != "" || r.Status != Unsure ||
		len(r.Reasons) != 1 || r.Reasons[0] != "2 of 2 tracks are tagged as another recording (1-01)" {
		t.Errorf("DropFrom: %+v %q %s", r.Summary, r.Reasons, r.Status)
	}
	// or that it is a pressing HolyArrs lists for this album
	r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA), trackAt(2, "02.flac", recOld)), ourAlbum(tracks...), &namer{rel: mb.rel})
	r.SetFromKind(FromPressing)
	if !strings.HasSuffix(r.Reasons[0], ": another pressing of this album") || len(r.Notes) != 0 {
		t.Errorf("SetFromKind: %q %q", r.Reasons, r.Notes)
	}
	for _, tt := range r.Tracks {
		if tt.TaggedRelease != relOther {
			t.Errorf("track %d tagged release %q", tt.Number, tt.TaggedRelease)
		}
	}
	if mb.asked[relOther] != 1 {
		t.Errorf("release looked up %d times, want once", mb.asked[relOther])
	}
}

// Recordings from another pressing of the same album say so.
func TestTagsFromAnotherPressing(t *testing.T) {
	fsys := fstest.MapFS{"07.flac": relFLAC(recB, relSibA, 7)}
	mb := &namer{rel: map[string]MBRelease{relSibA: mbRel(relSibA, "Force the Hand of Chance", "1982", "GB", rgOurs, "12\" Vinyl")}}
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(7, "07.flac", recA)), ourAlbum(Track{Disc: 1, Number: 7, RecordingID: recA}), mb)
	if r.Summary.FromKind != FromPressing || r.Summary.From != "Force the Hand of Chance (1982, GB, 12\" Vinyl)" {
		t.Errorf("from %q kind %q", r.Summary.From, r.Summary.FromKind)
	}
	if !strings.HasSuffix(r.Summary.Text(), ": another pressing of this album") {
		t.Errorf("text %q", r.Summary.Text())
	}
}

// The release named is the one most different files come from (ties:
// the lower id); files with no release tag, swaps within the album and
// files tagged with this very release don't count.
func TestTagsFromMajority(t *testing.T) {
	fsys := fstest.MapFS{
		"01.flac": relFLAC(recB, relOther2, 1),
		"02.flac": relFLAC(recC, relOther, 2),
		"03.flac": relFLAC(recB, relOther2, 3),
		"04.flac": relFLAC(recC, "", 4),          // no release tag
		"05.flac": relFLAC(recA, relOther, 5),    // swap: track 1's recording
		"06.flac": relFLAC(recOld, relOurs, 6),   // tagged with our own release
		"07.flac": relFLAC(recC, "not-an-id", 7), // junk release tag
	}
	tracks := []Track{{Disc: 1, Number: 1, RecordingID: recA}}
	var loc []Located
	for n := 1; n <= 7; n++ {
		exp := recA
		if n > 1 {
			exp = "dddddddd-0000-4000-8000-00000000000" + string(rune('0'+n))
			tracks = append(tracks, Track{Disc: 1, Number: n, RecordingID: exp})
		}
		loc = append(loc, trackAt(n, "0"+string(rune('0'+n))+".flac", exp))
	}
	mb := &namer{rel: map[string]MBRelease{
		relOther:  mbRel(relOther, "One", "2001", "GB", rgOther, "CD"),
		relOther2: mbRel(relOther2, "Two", "2002", "US", rgOther, "CD"),
	}}
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(loc...), ourAlbum(tracks...), mb)
	if r.Summary.FromRelease != relOther2 || r.Summary.FromTracks != 2 || r.Summary.From != "Two (2002, US, CD)" {
		t.Errorf("from %q (%s, %d tracks)", r.Summary.From, r.Summary.FromRelease, r.Summary.FromTracks)
	}
	if len(mb.asked) != 1 {
		t.Errorf("asked about %v, want only the release named", mb.asked)
	}
	// a tie goes to the lower id
	fsys2 := fstest.MapFS{"01.flac": relFLAC(recB, relOther2, 1), "02.flac": relFLAC(recC, relOther, 2)}
	r = CheckAlbumRecordingTags(context.Background(), fsys2, loc1(loc[0], loc[1]), ourAlbum(tracks[:2]...), mb)
	if r.Summary.FromRelease != relOther {
		t.Errorf("tie: %s, want the lower id %s", r.Summary.FromRelease, relOther)
	}
}

// Each file that doesn't count, alone: no release is named for it, even
// with nothing to outvote it.
func TestTagsFromIgnoredAlone(t *testing.T) {
	mb := &namer{
		resolver: resolver{now: map[string]string{recOld: recA}}, // recOld merged into recA
		rel: map[string]MBRelease{
			relOurs:  mbRel(relOurs, "Ours", "1998", "", rgOurs, "CD"),
			relOther: mbRel(relOther, "Other", "2001", "", rgOther, "CD"),
		},
	}
	for _, tc := range []struct {
		name string
		file *fstest.MapFile
	}{
		{"tagged with this very release", relFLAC(recB, relOurs, 1)},
		{"junk release tag", relFLAC(recB, "not-an-id", 1)},
		{"merged id (the right song)", relFLAC(recOld, relOther, 1)},
		{"no recording id", relFLAC("", relOther, 1)},
	} {
		fsys := fstest.MapFS{"01.flac": tc.file}
		r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA)), ourAlbum(Track{Disc: 1, Number: 1, RecordingID: recA}), mb)
		if r.Summary.FromRelease != "" || r.Summary.From != "" || strings.Contains(r.Summary.Text(), "from ") {
			t.Errorf("%s: named %q (%s): %q", tc.name, r.Summary.From, r.Summary.FromRelease, r.Summary.Text())
		}
	}
}

// SetFrom names the release only when MusicBrainz didn't: MusicBrainz's
// name (with its media) stays.
func TestSetFromKeepsMusicBrainzName(t *testing.T) {
	fsys := fstest.MapFS{"01.flac": relFLAC(recB, relOther, 1)}
	mb := &namer{rel: map[string]MBRelease{relOther: mbRel(relOther, "Other", "2001", "GB", rgOther, "CD")}}
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA)), ourAlbum(Track{Disc: 1, Number: 1, RecordingID: recA}), mb)
	r.SetFrom("Other (2001)", FromPressing)
	if r.Summary.From != "Other (2001, GB, CD)" || r.Summary.FromKind != FromPressing {
		t.Errorf("from %q kind %q", r.Summary.From, r.Summary.FromKind)
	}
	r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA)), ourAlbum(Track{Disc: 1, Number: 1, RecordingID: recA}), &resolver{})
	r.SetFrom("Other (2001)", FromPressing)
	if r.Summary.From != "Other (2001)" || !strings.HasSuffix(r.Reasons[0], "from Other (2001): another pressing of this album") {
		t.Errorf("unnamed: from %q reasons %q", r.Summary.From, r.Reasons)
	}
}

// No release to name: the text stays as it was. MusicBrainz down or the
// release gone: no name, no harm, and the result doesn't change.
func TestTagsFromUnknown(t *testing.T) {
	fsys := fstest.MapFS{"01.flac": relFLAC(recB, "", 1), "02.flac": relFLAC(recB, relOther, 2)}
	al := ourAlbum(Track{Disc: 1, Number: 1, RecordingID: recA}, Track{Disc: 1, Number: 2, RecordingID: recA})
	r := CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(1, "01.flac", recA)), al, &namer{})
	if r.Summary.From != "" || r.Summary.FromKind != "" || r.Summary.Text() != "1 of 1 track is tagged as another recording (1-01)" {
		t.Errorf("no release tag: %+v %q", r.Summary, r.Summary.Text())
	}
	for _, mb := range []*namer{{relErr: errors.New("musicbrainz: HTTP 503")}, {}} {
		r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(2, "02.flac", recA)), al, mb)
		if r.Summary.From != "" || r.Status != Unsure || r.Summary.Different != 1 {
			t.Errorf("lookup failed: %+v status %s", r.Summary, r.Status)
		}
	}
	// a resolver that can't name releases
	r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(2, "02.flac", recA)), al, &resolver{})
	if r.Summary.From != "" || r.Summary.FromRelease != relOther {
		t.Errorf("no namer: %+v", r.Summary)
	}
	// HolyArrs knows no release group: our release is looked up for it
	mb := &namer{rel: map[string]MBRelease{
		relOther: mbRel(relOther, "Sib", "1999", "", rgOurs, "CD"),
		relOurs:  mbRel(relOurs, "Ours", "1998", "", rgOurs, "CD"),
	}}
	al.ReleaseGroupMBID = ""
	r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(2, "02.flac", recA)), al, mb)
	if r.Summary.FromKind != FromPressing || r.Summary.From != "Sib (1999, CD)" {
		t.Errorf("group from our release: %q %q", r.Summary.From, r.Summary.FromKind)
	}
	// neither group known: named, kind left open
	al.ReleaseMBID = ""
	r = CheckAlbumRecordingTags(context.Background(), fsys, loc1(trackAt(2, "02.flac", recA)), al, mb)
	if r.Summary.From != "Sib (1999, CD)" || r.Summary.FromKind != "" || !strings.HasSuffix(r.Summary.Text(), "from Sib (1999, CD)") {
		t.Errorf("kind unknown: %q %q %q", r.Summary.From, r.Summary.FromKind, r.Summary.Text())
	}
}

// ReleaseOf asks MusicBrainz for the release with its group and media.
func TestMusicBrainzReleaseOf(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Path + "?" + r.URL.Query().Get("inc")
		_, _ = w.Write([]byte(`{"id":"` + relOther + `","title":"T","date":"2026","country":"XW","release-group":{"id":"` + rgOther + `"},"media":[{"position":1,"format":"Digital Media"}]}`))
	}))
	defer srv.Close()
	m := &MusicBrainz{BaseURL: srv.URL, UserAgent: "t/1 ( x )"}
	r, err := m.ReleaseOf(context.Background(), relOther)
	if err != nil || r.ReleaseGroup == nil || r.ReleaseGroup.ID != rgOther || len(r.Media) != 1 || r.Media[0].Format != "Digital Media" {
		t.Fatalf("ReleaseOf: %+v %v", r, err)
	}
	if q != "/release/"+relOther+"?release-groups media" {
		t.Errorf("asked %q", q)
	}
}

// releaseLabel spells a release out the way the page shows it.
func TestReleaseLabel(t *testing.T) {
	for _, c := range []struct {
		r    MBRelease
		want string
	}{
		{mbRel("x", "A", "2026-03-06", "XW", "", "Digital Media"), "A (2026, XW, Digital Media)"},
		{mbRel("x", "A", "", "", "", "CD", "CD", "DVD"), "A (2×CD + DVD)"},
		{mbRel("x", "A", "1982", "GB", ""), "A (1982, GB)"},
		{mbRel("x", "A", "", "", "", ""), "A"},
		{mbRel("x", "", "", "", ""), ""},
	} {
		if got := releaseLabel(c.r); got != c.want {
			t.Errorf("releaseLabel(%+v) = %q, want %q", c.r, got, c.want)
		}
	}
}
