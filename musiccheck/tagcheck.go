package musiccheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dhowden/tag"
)

// The recording-tag check (0.18.0, HolyArrs #1076): each file's MusicBrainz
// recording tag against the recording HolyArrs expects for its track. It
// reads tags only (no decoder, no AcoustID), so it covers every format the
// tag reader knows, M4A and Opus included.

// Per-track outcomes (TagTrack.Status).
const (
	TagMatch     = "match"
	TagMissing   = "missing"   // no recording id in the file
	TagDifferent = "different" // another recording (or not an id at all)
	// TagMerged: the tag names a recording MusicBrainz has since merged
	// into the expected one. The right song with a stale tag: retag.
	TagMerged = "merged"
	// TagOld: the other way round: HolyArrs expects a recording MusicBrainz
	// merged into the tagged one. The file is right; HolyArrs' data is old.
	TagOld        = "old"
	TagUnreadable = "unreadable" // the file or its tags couldn't be read
)

// What ReadRecordingTag found (its second result).
const (
	TagRead       = "read"       // tags read; the id may still be ""
	TagNone       = "none"       // the file has no tags the reader knows
	TagReadFailed = "read_error" // the file couldn't be opened or its tags parsed
)

// TagTrack is one compared track that didn't match.
type TagTrack struct {
	Disc     int    `json:"disc"`
	Number   int    `json:"number"`
	Path     string `json:"path,omitempty"`
	Status   string `json:"status"`
	Expected string `json:"expected,omitempty"`
	Tagged   string `json:"tagged,omitempty"`
	// TaggedRelease is the release the file's tags name (MusicBrainz
	// album id), when they name one.
	TaggedRelease string `json:"tagged_release,omitempty"`
	// Other is the track of this release the tag names ("1-05"): the
	// files are swapped or mis-tagged within the album.
	Other string `json:"other,omitempty"`
	Note  string `json:"note,omitempty"`
	// Unconfirmed: different, but MusicBrainz couldn't be asked whether
	// the id was merged.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// TagSummary counts an album's recording-tag outcomes. The plugin stores
// it with each album's result.
type TagSummary struct {
	Checked     int `json:"checked"` // tracks with a file and an expected recording
	Match       int `json:"match,omitempty"`
	Missing     int `json:"missing,omitempty"`
	Different   int `json:"different,omitempty"`
	Merged      int `json:"merged,omitempty"`
	Old         int `json:"old,omitempty"`
	Unreadable  int `json:"unreadable,omitempty"`
	Unconfirmed int `json:"unconfirmed,omitempty"` // of Different
	// First names the first different track ("1-03 is tagged as track
	// 1-05"), for the one-line text.
	First string `json:"first,omitempty"`
	// From names the release most different files are tagged as coming
	// from ("Title (2026, XW, Digital Media)"), FromRelease its MusicBrainz
	// id, FromTracks how many different files name it. FromKind says
	// whether it is another pressing of this album (FromPressing) or
	// another album (FromAlbum); "" when that couldn't be told.
	From        string `json:"from,omitempty"`
	FromRelease string `json:"from_release,omitempty"`
	FromTracks  int    `json:"from_tracks,omitempty"`
	FromKind    string `json:"from_kind,omitempty"`
	// At is when the tags were read.
	At time.Time `json:"at,omitzero"`
}

// TagSummary.FromKind values.
const (
	FromPressing = "pressing" // the same release group: another pressing
	FromAlbum    = "album"    // another release group: other music
)

// Issues counts the tracks that aren't a plain match.
func (s TagSummary) Issues() int {
	return s.Missing + s.Different + s.Merged + s.Old + s.Unreadable
}

// Text is the summary in one line ("" when every tag matched): different
// first, then merged, HolyArrs-side merges, missing, unreadable. The first
// part says out of how many tracks. It goes into a result's Why, whose
// parts are joined by "; ", so a release title carrying that is spelled
// with ", " (whySafe).
func (s TagSummary) Text() string {
	var parts []string
	lead := func(n int) string {
		if len(parts) == 0 {
			return fmt.Sprintf("%d of %d %s", n, s.Checked, verb(s.Checked, "track", "tracks"))
		}
		return fmt.Sprint(n)
	}
	if n := s.Different; n > 0 {
		p := lead(n) + " " + verb(n, "is", "are") + " tagged as another recording"
		if s.First != "" {
			p += " (" + whySafe(s.First) + ")"
		}
		if s.Unconfirmed > 0 {
			p += fmt.Sprintf(" (MusicBrainz not reached for %d)", s.Unconfirmed)
		}
		if s.From != "" {
			p += ", from " + whySafe(s.From)
			switch s.FromKind {
			case FromAlbum:
				p += ": another album"
			case FromPressing:
				p += ": another pressing of this album"
			}
		}
		parts = append(parts, p)
	}
	if n := s.Merged; n > 0 {
		parts = append(parts, lead(n)+" "+verb(n, "is", "are")+" tagged with a recording ID MusicBrainz has merged: retag")
	}
	if n := s.Old; n > 0 {
		parts = append(parts, "HolyArrs holds a merged recording ID for "+lead(n)+": refresh the artist")
	}
	if n := s.Missing; n > 0 {
		parts = append(parts, lead(n)+" "+verb(n, "has", "have")+" no recording ID")
	}
	if n := s.Unreadable; n > 0 {
		p := lead(n)
		if len(parts) == 0 {
			p += ": tags couldn't be read"
		} else {
			p += " " + verb(n, "tag", "tags") + " couldn't be read"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

// whySafe keeps the Why separator out of a name.
func whySafe(s string) string { return strings.ReplaceAll(s, "; ", ", ") }

// TagResult is the album's recording-tag outcome.
type TagResult struct {
	// Status: unsure when a file is tagged as another recording; pass when
	// at least one tag matched and none differs; unknown when nothing could
	// be compared. Missing, merged and unreadable tags are notes.
	Status  Status     `json:"status"`
	Tracks  []TagTrack `json:"tracks,omitempty"` // the tracks that didn't match
	Summary TagSummary `json:"summary"`
	findings
	// mbDown: a lookup failed without an answer; nameFrom doesn't ask.
	mbDown bool
}

// RecordingResolver says which recording an id stands for now (MusicBrainz
// follows merges): ErrNoRecording when it names none.
type RecordingResolver interface {
	RecordingNow(ctx context.Context, id string) (string, error)
}

// ReleaseNamer looks a release up (title, date, country, media, release
// group). A RecordingResolver that is also a ReleaseNamer lets the tag
// check say where different recordings come from.
type ReleaseNamer interface {
	ReleaseOf(ctx context.Context, id string) (MBRelease, error)
}

// ErrNoRecording: MusicBrainz has no recording with that id.
var ErrNoRecording = errors.New("musicbrainz: no such recording")

var mbidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsMBID says whether s is shaped like a MusicBrainz id.
func IsMBID(s string) bool { return mbidRe.MatchString(s) }

// ReadRecordingTag reads one file's recording id, and whether its tags
// could be read at all (TagRead, TagNone, TagReadFailed).
func ReadRecordingTag(fsys fs.FS, name string) (string, string) {
	rec, _, kind := readTagIDs(fsys, name)
	return rec, kind
}

// readTagIDs reads one file's recording and release ids.
func readTagIDs(fsys fs.FS, name string) (rec, rel, kind string) {
	f, err := fsys.Open(name)
	if err != nil {
		return "", "", TagReadFailed
	}
	defer f.Close()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		return "", "", TagReadFailed
	}
	m, err := tag.ReadFrom(rs)
	switch {
	case errors.Is(err, tag.ErrNoTagsFound):
		return "", "", TagNone
	case err != nil:
		return "", "", TagReadFailed
	}
	raw := m.Raw()
	return recordingID(raw), releaseID(raw), TagRead
}

// CheckAlbumRecordingTags is CheckRecordingTags for an album HolyArrs
// knows the pressing of: when files are tagged as other recordings, it
// also names the release they come from (mb a ReleaseNamer) and whether
// that is another pressing of this album or another album.
func CheckAlbumRecordingTags(ctx context.Context, fsys fs.FS, loc LocateResult, album Album, mb RecordingResolver) TagResult {
	res := checkRecordingTags(ctx, fsys, loc, album.Tracks, mb)
	nameFrom(ctx, &res, album, mb)
	res.finish()
	return res
}

// DropFrom forgets which release the different files come from (the
// caller found it is the album's own pressing) and words the result
// again.
func (r *TagResult) DropFrom() {
	s := &r.Summary
	s.From, s.FromRelease, s.FromTracks, s.FromKind = "", "", 0, ""
	r.finish()
}

// SetFromKind says, from what the caller knows, whether the release named
// is another pressing of this album or another album, and words the result
// again.
func (r *TagResult) SetFromKind(kind string) {
	r.Summary.FromKind = kind
	r.finish()
}

// SetFrom is SetFromKind that also names the release when MusicBrainz
// didn't (label as PressingLabel spells it).
func (r *TagResult) SetFrom(label, kind string) {
	if r.Summary.From == "" {
		r.Summary.From = label
	}
	r.SetFromKind(kind)
}

// PressingLabel spells a release out from its parts: "Title (2026, XW,
// 2×CD + DVD)".
func PressingLabel(title, date, country string, formats []string) string {
	if title == "" {
		return ""
	}
	var bits []string
	if len(date) >= 4 {
		bits = append(bits, date[:4])
	}
	if country != "" {
		bits = append(bits, country)
	}
	var order []string
	n := map[string]int{}
	for _, f := range formats {
		if f == "" {
			continue
		}
		if n[f] == 0 {
			order = append(order, f)
		}
		n[f]++
	}
	var media []string
	for _, f := range order {
		if n[f] > 1 {
			media = append(media, fmt.Sprintf("%d×%s", n[f], f))
		} else {
			media = append(media, f)
		}
	}
	if len(media) > 0 {
		bits = append(bits, strings.Join(media, " + "))
	}
	if len(bits) == 0 {
		return title
	}
	return title + " (" + strings.Join(bits, ", ") + ")"
}

// nameFrom fills the summary's From fields: the release named by the
// release tags of most different files (ties: the lower id). Files
// swapped within the album, files tagged with this very release and junk
// release tags don't count. Lookup failures leave the name out, and so does
// MusicBrainz being down for the recording lookups (no release lookup is
// tried); nothing else changes.
func nameFrom(ctx context.Context, res *TagResult, album Album, mb RecordingResolver) {
	count := map[string]int{}
	for _, tt := range res.Tracks {
		rel := strings.ToLower(tt.TaggedRelease)
		if tt.Status != TagDifferent || tt.Other != "" || !IsMBID(rel) || strings.EqualFold(rel, album.ReleaseMBID) {
			continue
		}
		count[rel]++
	}
	if len(count) == 0 {
		return
	}
	ids := make([]string, 0, len(count))
	for id := range count {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if count[ids[i]] != count[ids[j]] {
			return count[ids[i]] > count[ids[j]]
		}
		return ids[i] < ids[j]
	})
	s := &res.Summary
	s.FromRelease, s.FromTracks = ids[0], count[ids[0]]
	n, ok := mb.(ReleaseNamer)
	if !ok || mb == nil || res.mbDown {
		return
	}
	rel, err := n.ReleaseOf(ctx, s.FromRelease)
	if err != nil {
		return
	}
	s.From = releaseLabel(rel)
	group := album.ReleaseGroupMBID
	if group == "" && IsMBID(album.ReleaseMBID) {
		if ours, err := n.ReleaseOf(ctx, album.ReleaseMBID); err == nil && ours.ReleaseGroup != nil {
			group = ours.ReleaseGroup.ID
		}
	}
	if group == "" || rel.ReleaseGroup == nil || rel.ReleaseGroup.ID == "" {
		return
	}
	if strings.EqualFold(group, rel.ReleaseGroup.ID) {
		s.FromKind = FromPressing
	} else {
		s.FromKind = FromAlbum
	}
}

// releaseLabel spells a MusicBrainz release out (PressingLabel).
func releaseLabel(r MBRelease) string {
	formats := make([]string, 0, len(r.Media))
	for _, m := range r.Media {
		formats = append(formats, m.Format)
	}
	return PressingLabel(r.Title, r.Date, r.Country, formats)
}

// CheckRecordingTags compares the recording tag of each located file with
// its track's expected recording. release is every track of the chosen
// pressing (to name a swap). mb, when set, is asked about a mismatch: an id
// MusicBrainz merged into the other is not another recording. Tracks with
// no file or no expected recording are left out.
func CheckRecordingTags(ctx context.Context, fsys fs.FS, loc LocateResult, release []Track, mb RecordingResolver) TagResult {
	res := checkRecordingTags(ctx, fsys, loc, release, mb)
	res.finish()
	return res
}

// checkRecordingTags is CheckRecordingTags without the status and wording.
func checkRecordingTags(ctx context.Context, fsys fs.FS, loc LocateResult, release []Track, mb RecordingResolver) TagResult {
	res := TagResult{Status: Unknown}
	s := &res.Summary
	onRelease := map[string]Track{}
	for _, t := range release {
		if t.RecordingID != "" {
			if _, dup := onRelease[strings.ToLower(t.RecordingID)]; !dup {
				onRelease[strings.ToLower(t.RecordingID)] = t
			}
		}
	}
	nowOf := map[string]string{} // resolver answers, once per id per album
	// down is the first failed lookup that wasn't an answer: MusicBrainz
	// (or the mirror) can't be reached, so the rest of the album isn't
	// asked either (each would wait on its own timeout and retries). Those
	// tracks are unconfirmed, and the tag pass reads them again later.
	var down error
	resolve := func(id string) (string, error) {
		k := strings.ToLower(id)
		if v, ok := nowOf[k]; ok {
			return v, nil
		}
		if down != nil {
			return "", down
		}
		v, err := mb.RecordingNow(ctx, id)
		if err != nil {
			if !errors.Is(err, ErrNoRecording) {
				down = err
			}
			return "", err
		}
		nowOf[k] = strings.ToLower(v)
		return nowOf[k], nil
	}
	for _, l := range loc.Tracks {
		t := l.Track
		if l.Path == "" || t.RecordingID == "" {
			continue
		}
		s.Checked++
		tt := TagTrack{Disc: max(t.Disc, 1), Number: t.Number, Path: l.Path, Expected: t.RecordingID}
		id, rel, kind := readTagIDs(fsys, l.Path)
		tt.Tagged, tt.TaggedRelease = id, rel
		switch {
		case kind == TagReadFailed:
			tt.Status = TagUnreadable
		case id == "":
			tt.Status = TagMissing
		case strings.EqualFold(id, t.RecordingID):
			s.Match++
			continue
		case !IsMBID(id):
			tt.Status, tt.Note = TagDifferent, "not a MusicBrainz id"
		default:
			if o, ok := onRelease[strings.ToLower(id)]; ok {
				tt.Status, tt.Other = TagDifferent, fmt.Sprintf("%d-%02d", max(o.Disc, 1), o.Number)
				break
			}
			tt.Status = TagDifferent
			if mb == nil {
				tt.Unconfirmed = true
				break
			}
			nowTag, err := resolve(id)
			if errors.Is(err, ErrNoRecording) {
				tt.Note = "not on MusicBrainz"
				break
			}
			var nowExp string
			if err == nil {
				nowExp, err = resolve(t.RecordingID)
			}
			switch {
			case errors.Is(err, ErrNoRecording):
				// HolyArrs' id is gone and the tag names a real recording:
				// another recording as far as can be told
			case err != nil:
				tt.Unconfirmed = true
			case nowTag == nowExp && !strings.EqualFold(nowTag, id):
				tt.Status = TagMerged
			case nowTag == nowExp:
				tt.Status = TagOld
			}
		}
		switch tt.Status {
		case TagMissing:
			s.Missing++
		case TagUnreadable:
			s.Unreadable++
		case TagMerged:
			s.Merged++
		case TagOld:
			s.Old++
		case TagDifferent:
			s.Different++
			if tt.Unconfirmed {
				s.Unconfirmed++
			}
			if s.First == "" {
				s.First = fmt.Sprintf("%d-%02d", tt.Disc, tt.Number)
				if tt.Other != "" {
					s.First += " is tagged as track " + tt.Other
				}
			}
		}
		res.Tracks = append(res.Tracks, tt)
	}
	res.mbDown = down != nil
	return res
}

// finish sets the status from the counts and words the result.
func (r *TagResult) finish() {
	s := &r.Summary
	r.findings = findings{}
	switch {
	case s.Different > 0:
		r.Status = Unsure
		r.reason("%s", s.Text())
	case s.Match > 0:
		r.Status = Pass
		if txt := s.Text(); txt != "" {
			r.note("%s", txt)
		}
	default:
		r.Status = Unknown
		if txt := s.Text(); txt != "" {
			r.note("%s", txt)
		}
	}
}

// RecordingNow is the recording an id stands for now: MusicBrainz answers a
// merged id with the recording it was merged into. ErrNoRecording when it
// has none.
func (m *MusicBrainz) RecordingNow(ctx context.Context, id string) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	err := m.get(ctx, "/recording/"+url.PathEscape(id), url.Values{}, &r)
	switch {
	case errors.Is(err, errMBNotFound):
		return "", ErrNoRecording
	case err != nil:
		return "", err
	case r.ID == "":
		return "", fmt.Errorf("musicbrainz: recording %s: answer has no id", id)
	}
	return r.ID, nil
}

// ReleaseOf looks a release up with its release group and media formats.
func (m *MusicBrainz) ReleaseOf(ctx context.Context, id string) (MBRelease, error) {
	var r MBRelease
	err := m.get(ctx, "/release/"+url.PathEscape(id), url.Values{"inc": {"release-groups media"}}, &r)
	return r, err
}
