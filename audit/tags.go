package audit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// The recording-tag pass (0.18.0): albums checked before the recording-tag
// check existed keep their verdict (same files, so nothing re-checks them),
// so their tags are read once, by themselves: no decoding, a few tag reads
// per album. It runs in the sweep hours only, in the gaps between sweep
// checks, an album every TagStep. Albums whose tags were read while
// MusicBrainz couldn't be reached are read again on the next sweep pass.

// DefaultTagStep is the least time between two albums of the tag pass.
const DefaultTagStep = 2 * time.Second

func (a *Auditor) tagStepEvery() time.Duration {
	if a.cfg.TagStep > 0 {
		return a.cfg.TagStep
	}
	return DefaultTagStep
}

// tagsOn says whether checks read recording tags at all.
func (a *Auditor) tagsOn() bool {
	return a.cfg.Options.RecordingTags && a.cfg.Options.Level != musiccheck.LevelIntegrity
}

// resolver is the MusicBrainz client the tag check asks about merged ids
// (a nil interface when there is none).
func (a *Auditor) resolver() musiccheck.RecordingResolver {
	if a.cfg.Options.MusicBrainz == nil {
		return nil
	}
	return a.cfg.Options.MusicBrainz
}

// tagStep reads one album's tags when the pass has one due. worked false
// means nothing to do until (zero: no particular time).
func (a *Auditor) tagStep(ctx context.Context, now time.Time) (worked bool, until time.Time, err error) {
	if !a.cfg.TagPass || a.cfg.SweepPerHour <= 0 || !a.tagsOn() {
		return false, time.Time{}, nil
	}
	if !a.cfg.SweepHours.Contains(now) {
		return false, a.cfg.SweepHours.NextStart(now), nil
	}
	pass := a.st.SweepState().Pass
	a.mu.Lock()
	plan := !a.tags.planned || (len(a.tags.queue) == 0 && pass != a.tags.pass)
	a.mu.Unlock()
	if plan {
		ids := a.tagsToRead()
		a.mu.Lock()
		a.tags.planned, a.tags.pass, a.tags.queue, a.tags.read, a.tags.issues = true, pass, ids, 0, 0
		a.mu.Unlock()
		if len(ids) > 0 {
			a.log.Info("recording tags: albums to read", "albums", len(ids), "every", a.tagStepEvery())
		}
	}
	a.mu.Lock()
	if len(a.tags.queue) == 0 {
		a.mu.Unlock()
		return false, time.Time{}, nil
	}
	if now.Before(a.tags.next) {
		t := a.tags.next
		a.mu.Unlock()
		return false, t, nil
	}
	id := a.tags.queue[0]
	a.tags.queue = a.tags.queue[1:]
	a.tags.next = now.Add(a.tagStepEvery())
	a.mu.Unlock()

	if err := a.tagOne(ctx, id); err != nil {
		return false, time.Time{}, err
	}
	a.mu.Lock()
	done := len(a.tags.queue) == 0
	read, issues := a.tags.read, a.tags.issues
	a.mu.Unlock()
	if done && read > 0 {
		a.log.Info("recording tags: pass done", "albums", read, "with_issues", issues)
	}
	return true, time.Time{}, nil
}

// tagsToRead is every album with a verdict whose tags were never read, or
// were read while MusicBrainz couldn't be reached, by id.
func (a *Auditor) tagsToRead() []int64 {
	var ids []int64
	for id, r := range a.st.Snapshot().Albums {
		if r.GaveUp || r.FilesKey == "" {
			continue
		}
		if r.Tags == nil || r.Tags.Unconfirmed > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// tagOne reads one album's recording tags and stores them with the result
// they leave. An album whose files changed since its verdict is left to
// its full check; HolyArrs or a folder that can't be reached skips it for
// this pass. Only a revoked token or a state that can't be saved is an
// error.
func (a *Auditor) tagOne(ctx context.Context, id int64) error {
	rec, ok := a.st.Album(id)
	if !ok || rec.GaveUp || rec.FilesKey == "" || (rec.Tags != nil && rec.Tags.Unconfirmed == 0) {
		return nil
	}
	l := a.log.With("album_id", id, "reason", "tags")
	al, err := a.loadAlbum(ctx, rec.ArtistID, id)
	switch {
	case errors.Is(err, holyarrs.ErrRevoked):
		return err
	case errors.Is(err, holyarrs.ErrNotFound):
		return nil
	case err != nil:
		l.Warn("recording tags not read: HolyArrs could not be reached", "err", err)
		return nil
	}
	key := holyarrs.FilesKey(al.Tracks)
	if key != rec.FilesKey {
		l.Debug("files changed since the verdict; their check reads the tags")
		return nil
	}
	artist := rec.Artist
	if artist == "" {
		if artist, err = a.artistName(ctx, rec.ArtistID); err != nil {
			if errors.Is(err, holyarrs.ErrRevoked) {
				return err
			}
			l.Warn("recording tags not read: no artist name", "err", err)
			return nil
		}
	}
	t := Target{ArtistID: rec.ArtistID, Artist: artist, Album: al.Summary, Tracks: al.Tracks, Reason: "tags"}
	tracks, loc, fsys, err := a.locateAlbum(t)
	if err != nil {
		l.Warn("recording tags not read: a music folder could not be read", "err", err)
		return nil
	}
	tr := musiccheck.TagResult{Status: musiccheck.Unknown}
	var press *holyarrs.Pressing
	if fsys != nil {
		tr = musiccheck.CheckAlbumRecordingTags(ctx, fsys, loc, musiccheck.Album{ReleaseGroupMBID: t.Album.MBID, Tracks: tracks}, a.resolver())
		if press, err = a.fromPressings(ctx, id, &tr); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	sum := tr.Summary
	sum.At = a.cfg.Now()
	result, why, made := tagMerge(rec.Result, rec.Why, rec.TagsMade, &tr)
	// Offer the pressing the whole album is tagged as only where nothing
	// but the tags is wrong: a fail, or lengths that moved, waits for the
	// album's next check, which can compare the lengths with it.
	var offer *musiccheck.PressingFit
	if press != nil && offerOnTags(rec.Result, rec.Why) {
		offer = taggedFit(*press, tr.Summary.Checked, tr.Summary.Checked)
	}
	stored, err := a.st.SetTags(id, key, &sum, made, result, why, offer)
	if err != nil || !stored {
		return err
	}
	a.mu.Lock()
	a.tags.read++
	if sum.Issues() > 0 {
		a.tags.issues++
	}
	a.mu.Unlock()
	l.Info("recording tags read", "result", result, "checked", sum.Checked, "issues", sum.Issues())
	if a.cfg.OnTags != nil {
		a.cfg.OnTags(id)
	}
	return nil
}

// fromPressings checks the release the different files are tagged as
// coming from against the album's pressings in HolyArrs: the chosen one
// is no news (the name is dropped); another is named from HolyArrs and
// called another pressing. When every file is tagged as that other
// pressing (wholeTaggedPressing) it is returned, for the page to offer.
// Only a revoked token is an error; anything else leaves the result as
// MusicBrainz worded it.
func (a *Auditor) fromPressings(ctx context.Context, albumID int64, tr *musiccheck.TagResult) (*holyarrs.Pressing, error) {
	if a.c == nil || tr == nil || tr.Summary.FromRelease == "" {
		return nil, nil
	}
	d, err := a.c.AlbumDetail(ctx, albumID)
	switch {
	case errors.Is(err, holyarrs.ErrRevoked):
		return nil, err
	case err != nil:
		return nil, nil
	}
	for _, p := range d.Pressings {
		if !strings.EqualFold(p.MBID, tr.Summary.FromRelease) {
			continue
		}
		if p.Chosen {
			tr.DropFrom()
			return nil, nil
		}
		tr.SetFrom(musiccheck.PressingLabel(p.Name, p.Date, p.Country, p.Formats), musiccheck.FromPressing)
		if wholeTaggedPressing(*tr, p) {
			return &p, nil
		}
		return nil, nil
	}
	return nil, nil
}

// wholeTaggedPressing says the files are another pressing of the album,
// not mis-tagged: every compared file is tagged as a recording of that
// pressing (as HolyArrs lists its tracks) from that release, and it has as
// many tracks as were compared. Then Use pressing fixes the album; a few
// odd files are a retag.
func wholeTaggedPressing(tr musiccheck.TagResult, p holyarrs.Pressing) bool {
	s := tr.Summary
	if p.Chosen || p.ID <= 0 || s.Checked == 0 || s.Different != s.Checked || s.FromTracks != s.Checked {
		return false
	}
	n := p.TrackCount
	if n == 0 {
		n = len(p.Tracks)
	}
	if n != s.Checked {
		return false
	}
	on := map[string]bool{}
	for _, t := range p.Tracks {
		on[strings.ToLower(t.RecordingID)] = true
	}
	seen := 0
	for _, t := range tr.Tracks {
		if t.Status != musiccheck.TagDifferent {
			continue
		}
		if !on[strings.ToLower(t.Tagged)] {
			return false
		}
		seen++
	}
	return seen == s.Checked
}

// offerOnTags says the back-fill may offer the pressing the tags name for
// an album with this result: not a fail, and no track-count or length
// finding (those wait for the album's next check, which can compare the
// lengths with the pressing).
func offerOnTags(result, why string) bool {
	if result == string(musiccheck.Fail) {
		return false
	}
	for _, p := range strings.Split(why, "; ") {
		if strings.HasPrefix(p, "shape:") {
			return false
		}
	}
	return true
}

// tagsMade says the tags alone took a check's pass away: the other checks
// passed, nothing else (another pressing, a left-out note) made it unsure,
// and a file is tagged as another recording. tagMerge gives the pass back
// when a later read clears them.
func tagsMade(v musiccheck.Verdict, note string) bool {
	return v.Tags != nil && v.Tags.Status == musiccheck.Unsure && v.Result == musiccheck.Unsure &&
		v.BeforeTags == musiccheck.Pass && v.OtherPressing == nil && note == ""
}

// tagPrefix starts the tag check's part of a Why.
const tagPrefix = "tags: "

// checkPart says a piece of a Why starts a check's part (Why builds them;
// the tag part never comes before the identity part, so its notes needn't
// be told apart from a tail).
func checkPart(p string) bool {
	for _, pre := range []string{"files", "shape: ", "identity", "edition: ", tagPrefix} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// tagMerge is the result and Why an album has once its tags are read
// outside a check: the old tag part of the Why is replaced, a file tagged
// as another recording turns a pass unsure, and a pass that only the tags
// had taken away comes back when they no longer differ. made says the tags
// alone made it unsure.
func tagMerge(result, why string, made bool, tr *musiccheck.TagResult) (string, string, bool) {
	base := result
	if made {
		base = string(musiccheck.Pass)
	}
	var keep []string
	inTags := false
	for _, p := range strings.Split(why, "; ") {
		switch {
		case strings.HasPrefix(p, tagPrefix):
			inTags = true
		case inTags && !checkPart(p):
			// the rest of a tag part whose release title held "; "
			// (stored by 0.18.0/0.18.1)
		case p != "":
			inTags = false
			keep = append(keep, p)
		}
	}
	out, made := base, false
	if tr != nil && tr.Status == musiccheck.Unsure {
		keep = append(keep, tagPrefix+tr.Summary.Text())
		if base == string(musiccheck.Pass) {
			out, made = string(musiccheck.Unsure), true
		}
	}
	return out, capWhy(strings.Join(keep, "; ")), made
}

// tagPass is the tag pass's progress, in memory: the records say what is
// left, so a restart plans it again.
type tagPass struct {
	planned      bool
	pass         int // the sweep pass it was planned in
	queue        []int64
	next         time.Time
	read, issues int
}
