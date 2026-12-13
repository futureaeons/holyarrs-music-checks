// Package audit is step 1 of the plugin: it reads HolyArrs' Library events
// from stdin, turns each into an album check, and sweeps the existing
// library slowly in the background (PLAN §5, §7.2 package 3).
//
// One worker does every check. Jobs from events always go before the sweep,
// and the sweep runs only inside its hours. Everything durable lives in
// audit/state; this package holds no state of its own that a SIGKILL could
// lose (the sweep's pace and the artist names are rebuilt on start).
package audit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
	"github.com/futureaeons/holyarrs-music-checks/sched"
)

// Defaults for Config.
const (
	DefaultSettle       = 2 * time.Minute // a by-hand import sends ~12 events over a minute or so
	DefaultSweepPerHour = 30
	DefaultPassGap      = 24 * time.Hour
	DefaultRetryAfter   = 5 * time.Minute
	// A Re-check sent after a rescan (the page's chained buttons) starts
	// DefaultRescanSettle later, then looks every DefaultLinkStep for the
	// files to be linked, for at most DefaultLinkWait.
	DefaultRescanSettle = 20 * time.Second
	DefaultLinkStep     = 30 * time.Second
	DefaultLinkWait     = 15 * time.Minute
	maxWait             = time.Minute // the loop looks again at least this often (window edges)
)

// Root is one music folder the plugin may read (a folder grant).
type Root struct {
	Name string
	FS   fs.FS
}

// Target is what one check is about.
type Target struct {
	ArtistID int64
	Artist   string
	Album    holyarrs.AlbumSummary
	Tracks   []holyarrs.Track
	Reason   string
}

// CheckFunc runs the checks on one album. The default locates the files in
// Config.Roots and runs musiccheck.CheckAlbum. An error means no verdict:
// the check is tried again later (see Auditor.failed).
type CheckFunc func(ctx context.Context, t Target) (musiccheck.Verdict, error)

// ErrUnreadable: a music folder could not be listed and the album was
// found nowhere else, so there is no verdict to give; tried again later.
var ErrUnreadable = errors.New("music folder could not be read")

// errPreempted: an import check took the engine; the library check goes
// back in its queue untouched and runs again once the engine is free.
var errPreempted = errors.New("stopped for an import check")

// Finding is one finished check, handed to Config.OnVerdict (output,
// package 4).
type Finding struct {
	Target  Target
	Verdict musiccheck.Verdict
	Record  state.AlbumRecord
}

// Config is the auditor's settings.
type Config struct {
	// Settle is how long after an album's last event its check waits, so the
	// events of one import (by hand: one per file) become one check.
	Settle time.Duration
	// SweepPerHour caps sweep checks an hour; 0 turns the sweep off.
	SweepPerHour int
	SweepHours   Window
	// PassGap is the rest between the end of one sweep pass and the next.
	PassGap time.Duration
	// RetryAfter is the wait before a check that could not reach HolyArrs
	// is tried again.
	RetryAfter time.Duration
	// SweepStep is the least time between sweep steps that only call
	// HolyArrs (default DefaultSweepStep).
	SweepStep time.Duration
	// RescanSettle, LinkStep, LinkWait: a Re-check after a rescan (see the
	// Default* constants).
	RescanSettle, LinkStep, LinkWait time.Duration

	Roots   []Root
	Options musiccheck.Options // engine options for the default CheckFunc
	Check   CheckFunc          // nil: the engine
	// Engine, when set, is shared with the import check: a library check
	// takes it at low priority and stops when an import check asks for
	// it, going back in its queue (errPreempted).
	Engine *sched.Lock

	OnVerdict func(Finding) // optional; called on the worker goroutine
	// TagPass reads the recording tags of every album checked before they
	// were read (0.18.0), once, in the sweep hours, between sweep checks,
	// TagStep apart (default DefaultTagStep). Needs Options.RecordingTags
	// and the sweep on.
	TagPass bool
	TagStep time.Duration
	// OnTags is called after the tag pass stored an album's tags.
	OnTags func(albumID int64)
	// Record, when set, is given every non-blank stdin line exactly as it
	// arrived, before it is parsed (package 0 recordings). It must not
	// block for long: it runs on the intake goroutine.
	Record func(line []byte)
	Now    func() time.Time
	Log    *slog.Logger
}

// Auditor runs the intake and the worker over one state store.
type Auditor struct {
	cfg  Config
	st   *state.Store
	c    *holyarrs.Client
	log  *slog.Logger
	wake chan struct{}

	mu        sync.Mutex
	names     map[int64]string // artist names for the sweep (rebuilt from /titles)
	nextSweep time.Time        // pace: no sweep step before this
	albums    albumCache       // the last artist's album list
	writable  map[int64]writableAt
	tags      tagPass // the recording-tag pass (tags.go)
}

// writableAt is whether an artist's folder could be written, as read at.
type writableAt struct {
	ok, known bool
	at        time.Time
}

// writableFor is how long an artist's look-only answer is kept.
const writableFor = time.Hour

// New makes an auditor. The store must be open; the client may be nil only
// in tests that never reach HolyArrs.
func New(st *state.Store, c *holyarrs.Client, cfg Config) *Auditor {
	if cfg.Settle <= 0 {
		cfg.Settle = DefaultSettle
	}
	if cfg.PassGap <= 0 {
		cfg.PassGap = DefaultPassGap
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = DefaultRetryAfter
	}
	if cfg.RescanSettle == 0 {
		cfg.RescanSettle = DefaultRescanSettle
	}
	if cfg.LinkStep == 0 {
		cfg.LinkStep = DefaultLinkStep
	}
	if cfg.LinkWait == 0 {
		cfg.LinkWait = DefaultLinkWait
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	a := &Auditor{cfg: cfg, st: st, c: c, log: cfg.Log, wake: make(chan struct{}, 1), names: map[int64]string{},
		writable: map[int64]writableAt{}}
	if a.cfg.Check == nil {
		a.cfg.Check = a.engineCheck
	}
	return a
}

// Wake makes the worker look at the queue now.
func (a *Auditor) Wake() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Recheck queues a forced check of a recorded album and wakes the worker
// (the findings page's Re-check). ok false: the album has no record.
func (a *Auditor) Recheck(albumID int64) (bool, error) {
	ok, err := a.st.Recheck(albumID, a.cfg.Now())
	if ok && err == nil {
		a.log.Info("re-check asked from the findings page", "album_id", albumID)
		a.Wake()
	}
	return ok, err
}

// RecheckAfterRescan is Recheck sent straight after the page queued a
// rescan: the check waits until HolyArrs has linked the album's files (or
// LinkWait passes), so it doesn't read the links from before the rescan.
func (a *Auditor) RecheckAfterRescan(albumID int64) (bool, error) {
	ok, err := a.st.RecheckAfter(albumID, a.cfg.Now(), a.cfg.RescanSettle, a.cfg.LinkWait)
	if ok && err == nil {
		a.log.Info("re-check after a rescan asked from the findings page", "album_id", albumID)
		a.Wake()
	}
	return ok, err
}

// Run is the worker. It returns nil when ctx ends and holyarrs.ErrRevoked
// when HolyArrs no longer takes the token (the host restarts the plugin
// with a new one).
func (a *Auditor) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		now := a.cfg.Now()
		j, ok, err := a.st.Take(now)
		if err != nil {
			return err
		}
		if ok {
			if err := a.handle(ctx, j); err != nil {
				return err
			}
			continue
		}
		worked, until, err := a.sweepStep(ctx, now)
		if err != nil {
			return err
		}
		if worked {
			continue
		}
		// the recording-tag pass fills the gaps between sweep checks
		worked, tagUntil, err := a.tagStep(ctx, now)
		if err != nil {
			return err
		}
		if worked {
			continue
		}
		if !tagUntil.IsZero() && (until.IsZero() || tagUntil.Before(until)) {
			until = tagUntil
		}
		a.sleep(ctx, now, until)
	}
	return nil
}

// sleep waits until the next queued job is due, until (sweep), a wake, or
// maxWait, whichever comes first.
func (a *Auditor) sleep(ctx context.Context, now, until time.Time) {
	d := maxWait
	if t := a.st.NextDue(); !t.IsZero() {
		d = min(d, t.Sub(now))
	}
	if !until.IsZero() {
		d = min(d, until.Sub(now))
	}
	d = max(d, 5*time.Millisecond)
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
	case <-a.wake:
	case <-tm.C:
	}
}

// handle runs one job taken from the queue or the sweep. Only a revoked
// token (or a broken state file) comes back as an error.
func (a *Auditor) handle(ctx context.Context, j state.Job) error {
	var err error
	if j.Reason == state.ReasonAdopted && j.AlbumID == 0 {
		err = a.expandArtist(ctx, j)
	} else {
		err = a.checkJob(ctx, j)
	}
	if err == nil {
		return nil
	}
	return a.failed(ctx, j, err)
}

// failed decides what a job that could not finish becomes.
func (a *Auditor) failed(ctx context.Context, j state.Job, err error) error {
	l := a.log.With("job", j.Key, "reason", j.Reason)
	switch {
	case ctx.Err() != nil:
		// A clean stop (rare: HolyArrs kills): not a kill, try again later.
		return a.st.Requeue(a.cfg.Now())
	case errors.Is(err, errPreempted):
		l.Info("stopped for an import check; it runs again after", "album_id", j.AlbumID)
		if j.Reason == state.ReasonSweep {
			// the sweep cursor still points at it
			return a.st.Requeue(a.cfg.Now())
		}
		return a.st.Hold(a.cfg.Now())
	case errors.Is(err, holyarrs.ErrRevoked):
		l.Error("HolyArrs no longer accepts the plugin token; stopping until it restarts the plugin")
		if rerr := a.st.Requeue(a.cfg.Now()); rerr != nil {
			return rerr
		}
		return holyarrs.ErrRevoked
	case errors.Is(err, holyarrs.ErrNotFound):
		l.Info("artist or album is gone; nothing to check", "err", err)
		return a.st.Skip()
	case errors.Is(err, holyarrs.ErrNoAlbum):
		l.Warn("no album of the artist holds the event's tracks; skipped", "artist_id", j.ArtistID)
		return a.st.Skip()
	case errors.Is(err, holyarrs.ErrForbidden):
		l.Error("a permission is missing; skipped", "err", err)
		return a.st.Skip()
	case errors.Is(err, ErrUnreadable):
		l.Warn("a music folder could not be read; will try again", "err", err, "in", a.cfg.RetryAfter)
		if j.Reason == state.ReasonSweep {
			a.pace(a.cfg.Now().Add(a.cfg.RetryAfter))
		}
		return a.st.Requeue(a.cfg.Now().Add(a.cfg.RetryAfter))
	}
	l.Warn("HolyArrs could not be reached; will try again", "err", err, "in", a.cfg.RetryAfter)
	if j.Reason == state.ReasonSweep {
		a.pace(a.cfg.Now().Add(a.cfg.RetryAfter))
	}
	return a.st.Requeue(a.cfg.Now().Add(a.cfg.RetryAfter))
}

// checkJob resolves the job's album, skips it when its files already have a
// verdict, else checks it and records the verdict.
func (a *Auditor) checkJob(ctx context.Context, j state.Job) error {
	var al holyarrs.Album
	var err error
	if j.AlbumID == 0 {
		al, err = holyarrs.FindAlbum(ctx, a.c, j.ArtistID, holyarrs.Want{SlotIDs: j.SlotIDs, FileIDs: j.FileIDs}, holyarrs.AlbumKey{Name: j.Hint, Year: j.Year})
		if err != nil {
			return err
		}
		if err := a.st.Resolve(al.Summary.ID); err != nil {
			return err
		}
		j.AlbumID = al.Summary.ID
	} else if al, err = a.loadAlbum(ctx, j.ArtistID, j.AlbumID); err != nil {
		return err
	}
	l := a.log.With("album_id", j.AlbumID, "reason", j.Reason)
	key := holyarrs.FilesKey(al.Tracks)
	if now := a.cfg.Now(); !j.WaitLinks.IsZero() && !a.linked(key, al.Tracks) {
		if now.Before(j.WaitLinks) {
			l.Debug("re-check waits for HolyArrs to link the files")
			return a.st.Hold(now.Add(a.cfg.LinkStep))
		}
		l.Info("re-check: the rescan did not link every file in time; checking as it is", "linked", holyarrs.FileCount(al.Tracks))
	}
	if key == "" {
		l.Info("album has no files; nothing to check")
		return a.st.Skip()
	}
	if rec, done := a.st.Checked(j.AlbumID, key); done && !j.Force && !(j.Reason == state.ReasonSweep && notFound(rec)) {
		l.Debug("files already checked")
		return a.st.Skip()
	}
	artist := j.Artist
	if artist == "" {
		if artist, err = a.artistName(ctx, j.ArtistID); err != nil {
			return err
		}
	}
	t := Target{ArtistID: j.ArtistID, Artist: artist, Album: al.Summary, Tracks: al.Tracks, Reason: j.Reason}
	l.Info("checking", "tracks", holyarrs.FileCount(al.Tracks))
	if j.Reason == state.ReasonSweep && a.cfg.SweepPerHour > 0 {
		// Paced from the start, so N an hour is N an hour: a check longer
		// than 1h/N is followed straight away by the next.
		a.pace(a.cfg.Now().Add(time.Hour / time.Duration(a.cfg.SweepPerHour)))
	}
	cctx, release := ctx, func() {}
	if a.cfg.Engine != nil {
		var lerr error
		if cctx, release, lerr = a.cfg.Engine.Low(ctx); lerr != nil {
			return ctx.Err()
		}
	}
	v, err := a.cfg.Check(cctx, t)
	preempted := cctx.Err() != nil // read before release, which cancels cctx
	release()
	if ctx.Err() != nil {
		return ctx.Err() // cut short: no verdict, try again
	}
	if preempted {
		return errPreempted
	}
	if err != nil {
		return err
	}
	why := Why(v)
	note := leftOut(j.LeftOut, al.Tracks)
	if note != "" {
		// The files there may be fine, but the import left audio behind
		// while tracks are still empty: not a pass. Unsure is never messaged.
		if v.Result == musiccheck.Pass {
			v.Result = musiccheck.Unsure
		}
		why = capWhy(strings.Join(slices.DeleteFunc([]string{note, why}, func(s string) bool { return s == "" }), "; "))
	}
	rec := state.AlbumRecord{ArtistID: j.ArtistID, Artist: artist, Name: al.Summary.Name, FilesKey: key, Result: string(v.Result),
		Why: why, Reason: j.Reason, CheckedAt: a.cfg.Now(),
		// Imports that fail are messaged; adopted and sweep fails go in the
		// daily summary, a Re-check's result is on the page the owner
		// pressed it on, and unsure never alerts (PLAN §5 Tells).
		Tell: v.Result == musiccheck.Fail && state.TellAtOnce(j.Reason)}
	var known bool
	rec.Writable, known = a.folderKind(ctx, j.ArtistID)
	rec.LookOnly = known && !rec.Writable
	if p := v.OtherPressing; p != nil && p.ID > 0 {
		rec.PressingID, rec.PressingLabel = p.ID, p.Label
	}
	rec.Score = v.Score
	rec.Checker = CheckerRev
	if v.Tags != nil {
		sum := v.Tags.Summary
		sum.At = rec.CheckedAt
		rec.Tags = &sum
		rec.TagsMade = tagsMade(v, note)
	} else if a.tagsOn() {
		// no file to read (none found): read, nothing to compare, so the
		// tag pass doesn't come back for it
		rec.Tags = &musiccheck.TagSummary{At: rec.CheckedAt}
	}
	if err := a.st.Finish(rec); err != nil {
		return err
	}
	attrs := []any{"result", v.Result, "ms", v.ElapsedMS}
	if v.Locate != nil {
		// files HolyArrs named (plugin_file) vs found by name and tags
		attrs = append(attrs, "linked", v.Locate.By[musiccheck.ByLinked])
	}
	l.Info("checked", attrs...)
	if a.cfg.OnVerdict != nil {
		a.cfg.OnVerdict(Finding{Target: t, Verdict: v, Record: rec})
	}
	return nil
}

// expandArtist turns an adopt event into one job per album with files whose
// files changed since its last verdict.
func (a *Auditor) expandArtist(ctx context.Context, j state.Job) error {
	albums, err := a.c.Albums(ctx, j.ArtistID)
	if err != nil {
		return err
	}
	now := a.cfg.Now()
	a.cacheAlbums(j.ArtistID, albums, now)
	var jobs []state.Job
	for _, s := range holyarrs.WithFiles(albums) {
		tr, err := a.c.Tracks(ctx, s.ID)
		if errors.Is(err, holyarrs.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		key := holyarrs.FilesKey(tr.Tracks)
		if _, done := a.st.Checked(s.ID, key); key == "" || done {
			continue
		}
		jobs = append(jobs, state.Job{ArtistID: j.ArtistID, Artist: j.Artist, AlbumID: s.ID, Reason: state.ReasonAdopted, Added: now, Due: now})
	}
	a.log.Info("adopted: albums to check", "artist_id", j.ArtistID, "albums", len(jobs), "with_files", len(holyarrs.WithFiles(albums)))
	return a.st.Expand(jobs)
}

// loadAlbum reads one album's summary and tracks by id.
func (a *Auditor) loadAlbum(ctx context.Context, artistID, albumID int64) (holyarrs.Album, error) {
	now := a.cfg.Now()
	albums, ok := a.cachedAlbums(artistID, now)
	if !ok || !slices.ContainsFunc(albums, func(s holyarrs.AlbumSummary) bool { return s.ID == albumID }) {
		var err error
		if albums, err = a.c.Albums(ctx, artistID); err != nil {
			return holyarrs.Album{}, err
		}
		a.cacheAlbums(artistID, albums, now)
	}
	for _, s := range albums {
		if s.ID == albumID {
			tr, err := a.c.Tracks(ctx, albumID)
			if err != nil {
				return holyarrs.Album{}, err
			}
			return holyarrs.Album{Summary: s, Tracks: tr.Tracks}, nil
		}
	}
	return holyarrs.Album{}, fmt.Errorf("album %d: %w", albumID, holyarrs.ErrNotFound)
}

// folderKind says whether HolyArrs may replace the artist's files (its
// folder isn't look-only) and whether that is known at all, for the
// findings page's Search and Turn down. Any failure to read it (or a title
// with no folder yet) is "not known": the buttons stay hidden, the page
// doesn't claim look-only, and the verdict is never held up.
func (a *Auditor) folderKind(ctx context.Context, artistID int64) (writable, known bool) {
	if a.c == nil {
		return false, false
	}
	now := a.cfg.Now()
	a.mu.Lock()
	w, ok := a.writable[artistID]
	a.mu.Unlock()
	if ok && now.Sub(w.at) < writableFor {
		return w.ok, w.known
	}
	t, err := a.c.Title(ctx, artistID)
	if err != nil {
		a.log.Debug("could not read the artist's folder kind; page actions that write stay hidden", "artist_id", artistID, "err", err)
		return false, false
	}
	writable, known = t.Writable(), len(t.Versions) > 0
	a.mu.Lock()
	a.writable[artistID] = writableAt{writable, known, now}
	a.mu.Unlock()
	return writable, known
}

// artistName finds an artist's name (the sweep's jobs carry only ids).
func (a *Auditor) artistName(ctx context.Context, id int64) (string, error) {
	a.mu.Lock()
	n, ok := a.names[id]
	a.mu.Unlock()
	if ok {
		return n, nil
	}
	as, err := a.c.Artists(ctx)
	if err != nil {
		return "", err
	}
	a.rememberNames(as)
	a.mu.Lock()
	defer a.mu.Unlock()
	if n, ok := a.names[id]; ok {
		return n, nil
	}
	return "", fmt.Errorf("artist %d: %w", id, holyarrs.ErrNotFound)
}

func (a *Auditor) rememberNames(as []holyarrs.TitleBrief) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range as {
		a.names[t.ID] = t.Name
	}
}

func (a *Auditor) pace(t time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t.After(a.nextSweep) {
		a.nextSweep = t
	}
}

// engineCheck locates the album in the granted roots and runs the engine
// there. Where HolyArrs says which files it linked (plugin_file, 1.3.18+),
// the root holding most of them is used and those files are checked as
// they are; otherwise the root where most tracks were found by name wins.
// Found nowhere while a root could not be listed is ErrUnreadable, not a
// verdict. A fail on shape alone is checked against the album's other
// pressings.
func (a *Auditor) engineCheck(ctx context.Context, t Target) (musiccheck.Verdict, error) {
	tracks, best, bestFS, err := a.locateAlbum(t)
	if err != nil {
		return musiccheck.Verdict{}, err
	}
	if bestFS == nil {
		return musiccheck.Verdict{Result: musiccheck.Unsure}, nil
	}
	album := &musiccheck.Album{ReleaseGroupMBID: t.Album.MBID, Tracks: tracks}
	v := musiccheck.CheckAlbum(ctx, bestFS, best, album, a.cfg.Options)
	if a.c == nil || ctx.Err() != nil {
		return v, nil
	}
	press, err := a.fromPressings(ctx, t.Album.ID, v.Tags)
	if err != nil {
		return musiccheck.Verdict{}, err
	}
	v, err = a.pressingCheck(ctx, t, tracks, best, bestFS, v)
	if err != nil || v.OtherPressing != nil || press == nil {
		return v, err
	}
	// Every file is tagged as one other pressing: offer it where its
	// lengths don't argue (no damage; lengths fine or fitting it)
	if wholePressingFits(bestFS, best, v, *press) {
		v.OtherPressing = taggedFit(*press, v.Tags.Summary.Checked, best.AlbumFiles)
		v.Result = musiccheck.Unsure
	}
	return v, nil
}

// wholePressingFits says nothing but the pressing is wrong with files the
// tags say are pressing p: no file is damaged, and the lengths pass or the
// failing ones fit p at their positions. Moved boundaries (unsure lengths)
// are left to the owner.
func wholePressingFits(fsys fs.FS, loc musiccheck.LocateResult, v musiccheck.Verdict, p holyarrs.Pressing) bool {
	for _, f := range v.Files {
		if f.Integrity == musiccheck.Fail {
			return false
		}
	}
	switch {
	case v.Shape == nil || v.Shape.Status == musiccheck.Pass:
		return true
	case v.Shape.Status == musiccheck.Fail:
		return musiccheck.FitsEach(musiccheck.FailedFitFiles(fsys, loc, v), PressingTracks(p))
	}
	return false
}

// pressingCheck checks a fail on shape alone, or a pass that leaves files
// over, against the album's other pressings.
func (a *Auditor) pressingCheck(ctx context.Context, t Target, tracks []musiccheck.Track, best musiccheck.LocateResult, bestFS fs.FS, v musiccheck.Verdict) (musiccheck.Verdict, error) {
	// A pass where the folder holds more files tagged as one release than
	// HolyArrs linked: HolyArrs kept a pressing other than the one the files
	// say they are, and wants tracks the folder already has.
	linked := 0
	for _, tr := range tracks {
		if tr.HasFile {
			linked++
		}
	}
	_, nTagged := majorityRelease(best.ReleaseIDs, best.AlbumFiles)
	leftOver := v.Result == musiccheck.Pass && nTagged > linked
	if !v.ShapeOnlyFail() && !leftOver {
		return v, nil
	}
	d, err := a.c.AlbumDetail(ctx, t.Album.ID)
	switch {
	case errors.Is(err, holyarrs.ErrNotFound):
		return v, nil // no pressings to compare: the verdict stands
	case err != nil:
		return musiccheck.Verdict{}, err
	}
	var fit *musiccheck.PressingFit
	tp, n, tagged := TaggedPressing(best.ReleaseIDs, best.AlbumFiles, d.Pressings)
	if leftOver {
		if tagged {
			fit = taggedFit(tp, n, best.AlbumFiles)
		}
	} else {
		files := musiccheck.FitFiles(bestFS, best, v)
		fit = OtherPressing(files, tracks, d.Pressings)
		// none fits by length: the tags may still name one that explains
		// the fail, every failing file fitting it at its tag position
		if fit == nil && tagged && musiccheck.FitsEach(musiccheck.FailedFitFiles(bestFS, best, v), PressingTracks(tp)) {
			fit = taggedFit(tp, n, best.AlbumFiles)
		}
	}
	if fit != nil {
		v.OtherPressing = fit
		v.Result = musiccheck.Unsure
		if !leftOver && v.Score != nil {
			// the pressing explains the lengths: they cost nothing
			v.Score.Explain()
		}
	}
	return v, nil
}

// locateAlbum finds the album's files: on the files HolyArrs linked where
// it says (plugin_file, 1.3.18+), else by name and tags in the root where
// most tracks were found. fsys is nil when no root was searched; found
// nowhere while a root could not be listed is ErrUnreadable.
func (a *Auditor) locateAlbum(t Target) ([]musiccheck.Track, musiccheck.LocateResult, fs.FS, error) {
	tracks := EngineTracks(t.Tracks)
	if lt, loc, fsys, ok := a.locateLinked(t.Tracks); ok {
		return lt, loc, fsys, nil
	}
	var best musiccheck.LocateResult
	var bestFS fs.FS
	bestN := -1
	var readErr string
	for _, r := range a.cfg.Roots {
		loc := musiccheck.Locate(r.FS, t.Artist, t.Album.Name, t.Album.Year(), tracks)
		if loc.ReadErr != "" && readErr == "" {
			readErr = r.Name + ": " + loc.ReadErr
		}
		if n := found(loc); n > bestN {
			best, bestFS, bestN = loc, r.FS, n
		}
	}
	if bestN <= 0 && readErr != "" {
		return nil, musiccheck.LocateResult{}, nil, fmt.Errorf("%w (%s)", ErrUnreadable, readErr)
	}
	return tracks, best, bestFS, nil
}

// locateLinked places the album's tracks on the files HolyArrs linked,
// in the granted root holding most of them (root order breaks a tie). ok
// is false when no root the plugin was started with holds a linked file
// that is still there.
func (a *Auditor) locateLinked(ts []holyarrs.Track) ([]musiccheck.Track, musiccheck.LocateResult, fs.FS, bool) {
	counts := linkCounts(ts)
	if len(counts) == 0 {
		return nil, musiccheck.LocateResult{}, nil, false
	}
	roots := slices.Clone(a.cfg.Roots)
	slices.SortStableFunc(roots, func(x, y Root) int { return counts[y.Name] - counts[x.Name] })
	for _, r := range roots {
		if counts[r.Name] == 0 {
			break
		}
		tracks := LinkedTracks(ts, r.Name)
		if loc, ok := musiccheck.LocateLinked(r.FS, tracks); ok {
			return tracks, loc, r.FS, true
		}
	}
	return nil, musiccheck.LocateResult{}, nil, false
}

// majorityRelease is the release id more than half of the album folder's
// audio files carry, and how many do ("", 0 if none).
func majorityRelease(ids map[string]int, files int) (string, int) {
	for id, n := range ids {
		if 2*n > files {
			return id, n
		}
	}
	return "", 0
}

// TaggedPressing is the not-chosen pressing whose release id most of the
// album folder's audio files carry (MUSICBRAINZ_ALBUMID), and how many do.
// Any status: the files say what they are.
func TaggedPressing(ids map[string]int, files int, ps []holyarrs.Pressing) (holyarrs.Pressing, int, bool) {
	folded := map[string]int{}
	for id, n := range ids {
		folded[strings.ToLower(id)] += n
	}
	id, n := majorityRelease(folded, files)
	if id == "" {
		return holyarrs.Pressing{}, 0, false
	}
	for _, p := range ps {
		if strings.EqualFold(p.MBID, id) {
			return p, n, !p.Chosen
		}
	}
	return holyarrs.Pressing{}, 0, false
}

// taggedFit names a pressing the files' tags named.
func taggedFit(p holyarrs.Pressing, n, files int) *musiccheck.PressingFit {
	f := &musiccheck.PressingFit{ID: p.ID, Label: p.Label(), MBID: p.MBID, TaggedFiles: n, Files: files}
	if files > 0 {
		f.Score = float64(int(float64(n)/float64(files)*100+0.5)) / 100
	}
	switch statusRank(p.Status) {
	case 1:
		f.Status = "no status"
	case 2:
		f.Status = p.Status
	}
	return f
}

// OtherPressing is the not-chosen pressing the files fit best, when it
// scores at least musiccheck.SiblingMatchMin and better than the chosen
// pressing's tracks (nil otherwise). Official releases come first: a
// bootleg, promo or pseudo-release is offered only when no official one
// fits. Ties keep HolyArrs' order.
func OtherPressing(files []musiccheck.SiblingFile, chosen []musiccheck.Track, ps []holyarrs.Pressing) *musiccheck.PressingFit {
	bar := max(musiccheck.SiblingMatchMin, musiccheck.ScoreRelease(files, chosen)+0.001)
	var best [3]*musiccheck.PressingFit // by statusRank
	for _, p := range ps {
		if p.Chosen || len(p.Tracks) == 0 {
			continue
		}
		s := musiccheck.ScoreRelease(files, PressingTracks(p))
		if s < bar {
			continue
		}
		r := statusRank(p.Status)
		if best[r] == nil || s > best[r].Score {
			best[r] = &musiccheck.PressingFit{ID: p.ID, Label: p.Label(), MBID: p.MBID, Score: float64(int(s*100+0.5)) / 100}
			switch r {
			case 1:
				best[r].Status = "no status"
			case 2:
				best[r].Status = p.Status
			}
		}
	}
	for _, f := range best {
		if f != nil {
			return f
		}
	}
	return nil
}

// statusRank orders MusicBrainz release statuses for OtherPressing:
// 0 official, 1 none recorded (about 1 % of releases; "Russian bootleg?"
// in the disambiguation is typical), 2 anything else (bootleg, promotion,
// pseudo-release, withdrawn, cancelled).
func statusRank(status string) int {
	switch {
	case strings.EqualFold(status, "official"):
		return 0
	case status == "":
		return 1
	}
	return 2
}

// PressingTracks turns a Pressing's tracks into the engine's.
func PressingTracks(p holyarrs.Pressing) []musiccheck.Track {
	out := make([]musiccheck.Track, 0, len(p.Tracks))
	for _, t := range p.Tracks {
		out = append(out, musiccheck.Track{Disc: max(t.Disc, 1), Number: t.Number, Name: t.Name, LengthMS: int64(t.LengthMS), RecordingID: t.RecordingID})
	}
	return out
}

// CheckerRev is the checker revision. Raise it with a rule in outdated when a
// checker change clears a class of fail, so albums failed for that reason
// are checked again once (their files are unchanged, so nothing else
// would re-check them).
const CheckerRev = 2

// outdated says a verdict came from an older checker and failed for a
// reason a later one no longer counts as damage:
//   - 1 (0.16.2): FLAC leftovers after the last frame ("invalid sync-code"
//     once every sample was decoded) and MP3 stacked ID3v2 tags ("non-audio
//     data before the first frame").
//   - 2 (0.16.3): MP3 zero padding or a MusicMatch tag after the last frame
//     (counted as "non-audio data between frames").
func outdated(rec state.AlbumRecord) bool {
	if rec.Checker >= CheckerRev || rec.Result != string(musiccheck.Fail) {
		return false
	}
	if rec.Checker < 1 && (strings.Contains(rec.Why, "frame.Frame.parseHeader: invalid sync-code") ||
		strings.Contains(rec.Why, "bytes of non-audio data before the first frame")) {
		return true
	}
	return rec.Checker < 2 && strings.Contains(rec.Why, "bytes of non-audio data between frames")
}

// RecheckOutdated queues a re-check for every album whose stored fail an
// older checker gave for a reason this one clears (see outdated). Forced
// re-checks go ahead of the sweep and are never messaged. It returns how
// many were queued.
func (a *Auditor) RecheckOutdated() (int, error) {
	d := a.st.Snapshot()
	ids := make([]int64, 0)
	for id, rec := range d.Albums {
		if outdated(rec) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	n := 0
	for _, id := range ids {
		ok, err := a.st.Recheck(id, a.cfg.Now())
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	if n > 0 {
		a.log.Info("re-checking albums an older checker failed", "albums", n, "checker", CheckerRev)
		a.Wake()
	}
	return n, nil
}

// notFound says a verdict was "couldn't find the files": the sweep checks
// such an album again even though its files are unchanged, since the
// cause (a folder renamed, a share that dropped out) can pass.
func notFound(rec state.AlbumRecord) bool {
	return rec.Result == string(musiccheck.Unsure) && strings.HasPrefix(rec.Why, "files: couldn't find the files")
}

// linked says whether HolyArrs has linked a file to every track of the
// album. Choosing a pressing leaves its tracks unlinked until the rescan
// runs (seen live); an album that really lacks tracks waits LinkWait, then
// is checked as it is.
func (a *Auditor) linked(key string, tracks []holyarrs.Track) bool {
	if key == "" {
		return false
	}
	live := 0
	for _, t := range tracks {
		if !t.Dropped {
			live++
		}
	}
	return holyarrs.FileCount(tracks) == live
}

func found(loc musiccheck.LocateResult) int {
	n := 0
	for _, l := range loc.Tracks {
		if l.Path != "" {
			n++
		}
	}
	return n
}

// EngineTracks turns HolyArrs tracks into the engine's: dropped tracks left
// out, HasFile/FileID/Size from the first slot holding a file.
func EngineTracks(ts []holyarrs.Track) []musiccheck.Track { return LinkedTracks(ts, "") }

// LinkedTracks is EngineTracks with Linked set from each file's plugin_file
// when it is in the granted folder named folder.
func LinkedTracks(ts []holyarrs.Track, folder string) []musiccheck.Track {
	var out []musiccheck.Track
	for _, t := range ts {
		if t.Dropped {
			continue
		}
		e := musiccheck.Track{Disc: max(t.Disc, 1), Number: t.Number, Name: t.Name, RecordingID: t.RecordingID}
		if t.LengthMS != nil {
			e.LengthMS = int64(*t.LengthMS)
		}
		if s := fileSlot(t); s != nil {
			e.HasFile, e.FileID = true, *s.FileID
			if s.File != nil {
				e.Size = s.File.Size
			}
			if pf := s.PluginFile; pf != nil && folder != "" && pf.Folder == folder {
				e.Linked = pf.Path
			}
		}
		out = append(out, e)
	}
	return out
}

// fileSlot is the track's first slot holding a file (nil if none).
func fileSlot(t holyarrs.Track) *holyarrs.Slot {
	for i := range t.Slots {
		if t.Slots[i].FileID != nil {
			return &t.Slots[i]
		}
	}
	return nil
}

// linkCounts counts the album's linked files (non-dropped tracks) by the
// granted folder HolyArrs says they are in.
func linkCounts(ts []holyarrs.Track) map[string]int {
	n := map[string]int{}
	for _, t := range ts {
		if t.Dropped {
			continue
		}
		if s := fileSlot(t); s != nil && s.PluginFile != nil && s.PluginFile.Path != "" {
			n[s.PluginFile.Folder]++
		}
	}
	return n
}

// LinkedFolder is the granted folder holding most of the album's linked
// files, and how many (ties go to the first name; "", 0 if none).
func LinkedFolder(ts []holyarrs.Track) (string, int) {
	folder, top := "", 0
	for f, n := range linkCounts(ts) {
		if n > top || (n == top && f < folder) {
			folder, top = f, n
		}
	}
	return folder, top
}

// WhyMax caps Why: two or three albums still fit one 1000-character message.
const WhyMax = 400

// Why is a verdict's reasons in one line, check by check, with the first
// damaged file and the first track of the wrong length named, the identity
// coverage stated when it was not checked, and a sibling finding when there
// is one. It is what the messages, widget and page show.
func Why(v musiccheck.Verdict) string {
	var parts []string
	if op := v.OtherPressing; op != nil && op.TaggedFiles > 0 {
		lbl := op.Label
		if op.Status != "" {
			lbl += ", " + strings.ToLower(op.Status)
		}
		parts = append(parts, fmt.Sprintf("files are tagged as another pressing: %s, %d of %d files; choose it on the album page if that is the one you have",
			lbl, op.TaggedFiles, op.Files))
	} else if op != nil {
		lbl := op.Label
		if op.Status != "" {
			lbl += ", " + strings.ToLower(op.Status) + ", no official release fits"
		}
		parts = append(parts, "files fit another pressing: "+lbl+"; choose it on the album page if that is the one you have")
	}
	files := slices.Clone(v.Reasons)
	for _, f := range v.Files {
		if f.Integrity == musiccheck.Fail {
			r := "damaged"
			if len(f.Reasons) > 0 {
				r = f.Reasons[0]
			}
			files = append(files, path.Base(f.Path)+": "+r)
			break
		}
	}
	if len(files) > 0 {
		parts = append(parts, "files: "+strings.Join(files, ", "))
	}
	if s := v.Shape; s != nil && len(s.Reasons) > 0 {
		sh := slices.Clone(s.Reasons)
		for _, t := range s.Tracks {
			if t.Status != musiccheck.Fail && t.Status != musiccheck.Unsure {
				continue
			}
			d := fmt.Sprintf("track %d-%02d", t.Disc, t.Number)
			switch {
			case t.Actual > 0 && t.Expected > 0:
				d += fmt.Sprintf(" %s, expected %s", clock(t.Actual), clock(t.Expected))
				if t.Tagged != "" {
					d += fmt.Sprintf(" (the file is %q)", t.Tagged)
				}
			case t.Reason != "":
				d += " " + t.Reason
			}
			sh = append(sh, d)
			break
		}
		parts = append(parts, "shape: "+strings.Join(sh, ", "))
	}
	if id := v.Identity; id != nil {
		switch {
		case len(id.Reasons) > 0:
			parts = append(parts, "identity: "+strings.Join(id.Reasons, ", "))
		case id.Status == musiccheck.Unknown && len(id.Notes) > 0:
			parts = append(parts, strings.Join(id.Notes, ", "))
		}
	}
	if tg := v.Tags; tg != nil && tg.Status == musiccheck.Unsure {
		parts = append(parts, tagPrefix+tg.Summary.Text())
	}
	if sb := v.Siblings; sb != nil && sb.Finding != "" {
		s := "edition: " + sb.Finding
		if len(sb.Matches) > 0 {
			m := sb.Matches[0]
			var bits []string
			for _, b := range []string{m.Label, m.CatNo, m.Country, m.Date} {
				if b != "" {
					bits = append(bits, b)
				}
			}
			if len(bits) > 0 {
				s += " (" + strings.Join(bits, " ") + ")"
			}
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 && v.Locate != nil && v.Locate.Found == 0 {
		parts = append(parts, "files: none found in the music folders")
	}
	return capWhy(strings.Join(parts, "; "))
}

func capWhy(s string) string {
	if r := []rune(s); len(r) > WhyMax {
		s = string(r[:WhyMax-1]) + "…"
	}
	return s
}

// leftOut is the note for an import that left n audio files of its
// download unplaced while the album still has tracks without a file ("" if
// either is not so: a repack that filled the album, or extra files beside a
// complete one).
func leftOut(n int, tracks []holyarrs.Track) string {
	if n == 0 {
		return ""
	}
	empty, all := 0, 0
	for _, t := range tracks {
		if t.Dropped {
			continue
		}
		all++
		if !slices.ContainsFunc(t.Slots, func(s holyarrs.Slot) bool { return s.FileID != nil }) {
			empty++
		}
	}
	if empty == 0 {
		return ""
	}
	return fmt.Sprintf("import left %s of the download unplaced; %d of %d tracks %s no file", plural(n, "audio file"), empty, all, musiccheck.Verb(empty, "has", "have"))
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return fmt.Sprintf("%d %ss", n, s)
}

// clock is m:ss.
func clock(sec float64) string {
	n := int(sec + 0.5)
	return fmt.Sprintf("%d:%02d", n/60, n%60)
}
