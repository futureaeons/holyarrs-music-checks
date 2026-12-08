// Package gate is step 2 of the plugin: it checks a finished music download
// before HolyArrs imports it, through HolyArrs' import check hook
// (sources.import-check, HolyArrs 1.3.18+), and answers pass, review or
// reject (PLAN §6).
//
// HolyArrs hands each finished download to every live checker and waits up
// to 10 minutes. A checker that hasn't polled for 90 seconds isn't asked,
// so Run keeps polling while a check runs. Checks run one at a time on the
// engine shared with the library checks, and go first (sched.Lock).
//
// Nothing here has to survive a kill: HolyArrs drops the plugin's jobs when
// it stops and imports those downloads unchecked (or holds them, if the
// owner chose that). Each answered check is recorded for the page and the
// reject cap.
package gate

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

	"github.com/futureaeons/holyarrs-music-checks/audit"
	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
	"github.com/futureaeons/holyarrs-music-checks/sched"
)

// Mode is what the gate does with a verdict.
type Mode string

const (
	// ModeAct answers what the check found: pass, review or reject.
	ModeAct Mode = "act"
	// ModeCheckOnly checks and records, but always answers pass.
	ModeCheckOnly Mode = "check"
	// ModeOff doesn't offer to check imports at all.
	ModeOff Mode = "off"
)

// Defaults for Config.
const (
	// DefaultBudget is how long after HolyArrs handed over a download the
	// answer must be sent: it waits 10 minutes, then imports unchecked.
	DefaultBudget = 9 * time.Minute
	// DefaultRejectCap rejects of one album within DefaultCapWindow, after
	// which a bad download is held for review instead of turned down, so a
	// run of bad releases can't keep HolyArrs searching.
	DefaultRejectCap = 2
	DefaultCapWindow = 7 * 24 * time.Hour
	// minLeft: a download that would start with less than this left is not
	// started; HolyArrs is told it couldn't be checked.
	minLeft  = 45 * time.Second
	queueMax = 32
)

// Root is one granted download folder, by its manifest name.
type Root struct {
	Name string
	FS   fs.FS
}

// Config is the gate's settings.
type Config struct {
	Mode  Mode
	Roots []Root
	// Options are the engine's (identity, level); Download is set here.
	Options musiccheck.Options
	// Engine is shared with the library checks; nil = no sharing (tests).
	Engine *sched.Lock
	// Lookup finds the download's album in HolyArrs (downloads.read): the
	// tracks with recording ids and exact lengths, the slots this download
	// fills, and the other pressings. Without it (or when it fails) the
	// check runs on the tracks HolyArrs sent with the job.
	Lookup    bool
	Budget    time.Duration
	RejectCap int
	CapWindow time.Duration
	// OnAnswer is told about every recorded answer (the page).
	OnAnswer func(state.GateRecord)
	Now      func() time.Time
	Log      *slog.Logger
	// Retry is the wait after a failed poll (default 2 s doubling to 1 min).
	Retry func(n int) time.Duration
}

// Gate answers HolyArrs' import checks.
type Gate struct {
	cfg  Config
	st   *state.Store
	c    *holyarrs.Client
	log  *slog.Logger
	once sync.Once // the "lookup not allowed" warning
	noLk bool      // lookup refused (403): don't ask again this run
	mu   sync.Mutex
}

// New makes a gate.
func New(st *state.Store, c *holyarrs.Client, cfg Config) *Gate {
	if cfg.Mode == "" {
		cfg.Mode = ModeAct
	}
	if cfg.Budget <= 0 {
		cfg.Budget = DefaultBudget
	}
	if cfg.RejectCap <= 0 {
		cfg.RejectCap = DefaultRejectCap
	}
	if cfg.CapWindow <= 0 {
		cfg.CapWindow = DefaultCapWindow
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Retry == nil {
		cfg.Retry = holyarrs.Backoff
	}
	return &Gate{cfg: cfg, st: st, c: c, log: cfg.Log}
}

type received struct {
	job holyarrs.ImportCheckJob
	at  time.Time
}

// Run polls for downloads to check until ctx ends. It returns nil on a
// clean stop and holyarrs.ErrRevoked when the token is no longer taken.
// ModeOff returns at once: the plugin never becomes a checker.
func (g *Gate) Run(ctx context.Context) error {
	if g.cfg.Mode == ModeOff {
		g.log.Info("import checks are off in the settings")
		return nil
	}
	jobs := make(chan received, queueMax)
	var wg sync.WaitGroup
	wg.Go(func() {
		for r := range jobs {
			g.handle(ctx, r)
		}
	})
	defer wg.Wait()
	defer close(jobs)

	fails, forbidden := 0, false
	for ctx.Err() == nil {
		j, ok, err := g.c.NextImportCheck(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, holyarrs.ErrRevoked):
			g.log.Error("HolyArrs no longer accepts the plugin token; import checks stop until it restarts the plugin")
			return holyarrs.ErrRevoked
		case errors.Is(err, holyarrs.ErrForbidden):
			if !forbidden {
				g.log.Warn("HolyArrs doesn't let this plugin check imports yet: approve the update on the Plugins page")
				forbidden = true
			}
			if sleep(ctx, 5*time.Minute) != nil {
				return nil
			}
			continue
		case err != nil:
			fails++
			g.log.Warn("asking HolyArrs for imports to check failed; trying again", "err", err)
			if sleep(ctx, g.cfg.Retry(fails)) != nil {
				return nil
			}
			continue
		}
		if fails > 0 || forbidden {
			g.log.Info("checking imports")
		}
		fails, forbidden = 0, false
		if !ok {
			continue
		}
		select {
		case jobs <- received{j, g.cfg.Now()}:
		default:
			// so many waiting that this one would time out anyway
			g.answerError(ctx, j, "too many downloads waiting to be checked")
		}
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// handle checks one download and answers HolyArrs.
func (g *Gate) handle(ctx context.Context, r received) {
	j := r.job
	l := g.log.With("download_id", j.DownloadID, "release_id", j.ReleaseID)
	if j.Op != "" && j.Op != "check" {
		g.answerError(ctx, j, "this plugin doesn't know the job "+j.Op)
		return
	}
	if j.Kind != "album" {
		// films and shows are not music: let them through, unrecorded
		if err := g.c.AnswerImportCheck(ctx, j.ID, holyarrs.CheckPass, "not music"); err != nil && ctx.Err() == nil {
			l.Warn("could not answer the import check", "err", err)
		}
		return
	}
	start := g.cfg.Now()
	deadline := r.at.Add(g.cfg.Budget)
	rec := state.GateRecord{At: start, DownloadID: j.DownloadID, ReleaseID: j.ReleaseID, Artist: j.Artist, Album: j.Album}
	if j.Artist == "" {
		rec.Artist = j.Title
	}
	rec.Key = nameKey(rec.Artist, rec.Album)

	answer, why := g.check(ctx, j, deadline, &rec)
	rec.MS = g.cfg.Now().Sub(start).Milliseconds()
	if ctx.Err() != nil {
		return // stopping: HolyArrs drops the job and decides itself
	}
	var err error
	rec.Answer, rec.Why = answer, why
	if answer == "error" {
		err = g.c.ImportCheckError(ctx, j.ID, why)
	} else {
		err = g.c.AnswerImportCheck(ctx, j.ID, answer, why)
	}
	switch {
	case errors.Is(err, holyarrs.ErrNotFound):
		l.Warn("HolyArrs had stopped waiting for this import check", "ms", rec.MS)
		rec.Why = clip("not answered in time: " + rec.Why)
		rec.Answer = "late"
	case err != nil && ctx.Err() == nil:
		l.Warn("could not answer the import check", "err", err)
	}
	l.Info("import checked", "album_id", rec.AlbumID, "result", rec.Result, "answer", rec.Answer, "would", rec.Would, "files", rec.Files, "ms", rec.MS)
	if serr := g.st.AddGate(rec); serr != nil {
		l.Error("could not save the import check", "err", serr)
		return
	}
	if g.cfg.OnAnswer != nil {
		g.cfg.OnAnswer(rec)
	}
}

func (g *Gate) answerError(ctx context.Context, j holyarrs.ImportCheckJob, why string) {
	if err := g.c.ImportCheckError(ctx, j.ID, why); err != nil && ctx.Err() == nil {
		g.log.Warn("could not answer the import check", "download_id", j.DownloadID, "err", err)
	}
}

// check runs the checks and decides the answer: pass, review, reject, or
// "error" (could not check; HolyArrs then follows the owner's choice).
func (g *Gate) check(ctx context.Context, j holyarrs.ImportCheckJob, deadline time.Time, rec *state.GateRecord) (answer, why string) {
	if deadline.Sub(g.cfg.Now()) < minLeft {
		return "error", "waited too long behind other downloads to check it in time"
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	if len(j.Files) == 0 {
		return "error", "none of the download's files are in a folder this plugin may read; give it your download folder on the Plugins page"
	}
	fsys, paths, n := g.files(j.Files)
	if fsys == nil {
		return "error", "none of the download's files are in a folder this plugin may read; give it your download folder on the Plugins page"
	}
	if n == 0 {
		return holyarrs.CheckPass, "no audio files in the download"
	}
	dir := commonDir(paths)

	tracks, slots, albumID, artistID := g.expected(ctx, j)
	rec.AlbumID, rec.ArtistID = albumID, artistID
	if albumID > 0 {
		rec.Key = fmt.Sprintf("album:%d", albumID)
	}
	if len(slots) > 0 {
		tracks = only(tracks, slots)
	}

	release := func() {}
	if g.cfg.Engine != nil {
		r, err := g.cfg.Engine.High(ctx)
		if err != nil {
			return "error", "waited too long for the checker to be free"
		}
		release = r
	}
	defer release()

	opt := g.cfg.Options
	opt.Download, opt.ExpectAll = true, false
	loc := musiccheck.LocateInFolder(fsys, dir, tracks)
	var v musiccheck.Verdict
	placed := found(loc)
	if len(tracks) == 0 || placed == 0 {
		// The files couldn't be matched to tracks: check that each one
		// plays to the end. HolyArrs' own import decides what fits.
		v = musiccheck.CheckAlbum(ctx, fsys, musiccheck.LocateResult{AlbumDir: dir, AlbumFiles: n}, nil, opt)
	} else {
		v = musiccheck.CheckAlbum(ctx, fsys, loc, &musiccheck.Album{Tracks: tracks}, opt)
	}
	if ctx.Err() != nil {
		return "error", "the check took longer than HolyArrs waits"
	}
	if n, first := v.Unreadable(); n > 0 && !v.AnyDamaged() {
		// a disk or mount error is not a bad download: no answer, HolyArrs
		// imports or holds it as the owner chose
		rec.Files, rec.Result = len(v.Files), string(musiccheck.Unsure)
		return "error", clip(fmt.Sprintf("couldn't read %d of %d files (%s)", n, len(v.Files), first))
	}
	if v.ShapeOnlyFail() && albumID > 0 && g.c != nil {
		// the files may be another pressing of the album, not bad files
		if d, err := g.c.AlbumDetail(ctx, albumID); err == nil {
			if fit := audit.OtherPressing(musiccheck.FitFiles(fsys, loc, v), tracks, d.Pressings); fit != nil {
				v.OtherPressing, v.Result = fit, musiccheck.Unsure
			}
		} else if ctx.Err() != nil {
			return "error", "the check took longer than HolyArrs waits"
		}
	}
	rec.Files = len(v.Files)
	rec.Result = string(v.Result)
	if p := v.OtherPressing; p != nil && p.ID > 0 && albumID > 0 {
		rec.PressingID, rec.PressingLabel = p.ID, p.Label
	}
	why = audit.Why(v)
	if len(tracks) > 0 && placed == 0 {
		why = join("couldn't match the files to the album's tracks, so lengths weren't checked", why)
	}

	base := holyarrs.CheckPass
	switch {
	case v.Result == musiccheck.Fail:
		base = holyarrs.CheckReject
	case v.Result == musiccheck.Unsure && !unverifiable(v):
		base = holyarrs.CheckReview
	}
	if base == holyarrs.CheckReject {
		if n := g.st.Rejected(rec.Key, g.cfg.Now().Add(-g.cfg.CapWindow)); n >= g.cfg.RejectCap {
			base = holyarrs.CheckReview
			why = join(fmt.Sprintf("%d downloads of this album were turned down this week, so this one is held for you", n), why)
		}
	}
	if base == holyarrs.CheckPass && why == "" {
		why = fmt.Sprintf("%d %s checked", len(v.Files), plural(len(v.Files), "file", "files"))
	}
	why = clip(why)
	if g.cfg.Mode == ModeCheckOnly && base != holyarrs.CheckPass {
		rec.Would = base
		return holyarrs.CheckPass, clip("check only, would " + base + ": " + why)
	}
	return base, why
}

// unverifiable: unsure only because no file's format can be checked (APE,
// WMA...). Holding every such download would be noise; it passes, noted.
func unverifiable(v musiccheck.Verdict) bool {
	if v.OtherPressing != nil || (v.Shape != nil && v.Shape.Status == musiccheck.Unsure) ||
		(v.Identity != nil && v.Identity.Status == musiccheck.Unsure) {
		return false
	}
	for _, r := range v.Reasons {
		if r == "nothing could be verified" {
			return true
		}
	}
	return false
}

// files picks the granted folder holding most of the download's audio and
// returns a view of only its listed files, those files' audio paths and
// their count. fsys is nil when no listed file is in a granted folder.
func (g *Gate) files(list []holyarrs.ImportCheckFile) (fs.FS, []string, int) {
	byFolder := map[string][]string{}
	audio := map[string][]string{}
	for _, f := range list {
		if g.root(f.Folder) == nil {
			continue
		}
		byFolder[f.Folder] = append(byFolder[f.Folder], f.Path)
		if musiccheck.IsAudio(f.Path) {
			audio[f.Folder] = append(audio[f.Folder], path.Clean(f.Path))
		}
	}
	if len(byFolder) == 0 {
		return nil, nil, 0
	}
	best := ""
	for name := range byFolder {
		if best == "" || len(audio[name]) > len(audio[best]) || (len(audio[name]) == len(audio[best]) && name < best) {
			best = name
		}
	}
	return newListFS(g.root(best), byFolder[best]), audio[best], len(audio[best])
}

func (g *Gate) root(name string) fs.FS {
	for _, r := range g.cfg.Roots {
		if r.Name == name {
			return r.FS
		}
	}
	return nil
}

// expected is the tracks the download should hold. With the lookup it is
// the album's tracks from HolyArrs (recording ids, lengths in ms) and the
// slots this download fills; otherwise the tracks HolyArrs sent.
func (g *Gate) expected(ctx context.Context, j holyarrs.ImportCheckJob) (tracks []musiccheck.Track, slots map[int64]bool, albumID, artistID int64) {
	if g.cfg.Lookup && g.c != nil && !g.lookupOff() {
		if t, s, al, ar, err := g.lookup(ctx, j); err == nil {
			return t, s, al, ar
		} else if errors.Is(err, holyarrs.ErrForbidden) {
			g.once.Do(func() {
				g.log.Warn("HolyArrs doesn't let this plugin read downloads; checking with the tracks HolyArrs sends (no recording or pressing checks)")
			})
			g.mu.Lock()
			g.noLk = true
			g.mu.Unlock()
		} else if ctx.Err() == nil {
			g.log.Info("couldn't find the download's album; checking with the tracks HolyArrs sent", "download_id", j.DownloadID, "err", err)
		}
	}
	for _, t := range j.Tracks {
		tracks = append(tracks, musiccheck.Track{Disc: max(t.Disc, 1), Number: t.Number, Name: t.Title, LengthMS: int64(t.Seconds) * 1000})
	}
	return tracks, nil, 0, 0
}

func (g *Gate) lookupOff() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.noLk
}

func (g *Gate) lookup(ctx context.Context, j holyarrs.ImportCheckJob) ([]musiccheck.Track, map[int64]bool, int64, int64, error) {
	row, err := g.c.Download(ctx, j.DownloadID)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	if row.Kind != "artist" || row.TitleID <= 0 || len(row.SlotIDs()) == 0 {
		return nil, nil, 0, 0, fmt.Errorf("download %d: %w", j.DownloadID, holyarrs.ErrNoAlbum)
	}
	year := 0
	if row.Year != nil {
		year = *row.Year
	}
	al, err := holyarrs.FindAlbum(ctx, g.c, row.TitleID, holyarrs.Want{SlotIDs: row.SlotIDs()}, holyarrs.AlbumKey{Name: row.Album, Year: year})
	if err != nil {
		return nil, nil, 0, 0, err
	}
	want := map[int64]bool{}
	for _, s := range row.SlotIDs() {
		want[s] = true
	}
	slots := map[int64]bool{}
	var tracks []musiccheck.Track
	for _, t := range al.Tracks {
		if t.Dropped {
			continue
		}
		e := musiccheck.Track{Disc: max(t.Disc, 1), Number: t.Number, Name: t.Name, RecordingID: t.RecordingID}
		if t.LengthMS != nil {
			e.LengthMS = int64(*t.LengthMS)
		}
		tracks = append(tracks, e)
		if slices.ContainsFunc(t.Slots, func(s holyarrs.Slot) bool { return want[s.ID] }) {
			slots[trackKey(e)] = true
		}
	}
	return tracks, slots, al.Summary.ID, row.TitleID, nil
}

// trackKey stands for a track in the slots set (disc*10000 + number).
func trackKey(t musiccheck.Track) int64 { return int64(t.Disc)*10000 + int64(t.Number) }

// only keeps the tracks this download fills.
func only(tracks []musiccheck.Track, keys map[int64]bool) []musiccheck.Track {
	var out []musiccheck.Track
	for _, t := range tracks {
		if keys[trackKey(t)] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return tracks
	}
	return out
}

// commonDir is the deepest folder holding every path ("." for none).
func commonDir(paths []string) string {
	if len(paths) == 0 {
		return "."
	}
	dir := path.Dir(paths[0])
	for _, p := range paths[1:] {
		for dir != "." && !strings.HasPrefix(p, dir+"/") {
			dir = path.Dir(dir)
		}
	}
	return dir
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

// nameKey ties downloads of one album together when its id isn't known.
func nameKey(artist, album string) string {
	a, b := musiccheck.Fold(artist), musiccheck.Fold(album)
	if a == "" && b == "" {
		return ""
	}
	return "name:" + a + "/" + b
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

func clip(s string) string {
	if r := []rune(s); len(r) > holyarrs.ImportCheckReasonMax {
		return string(r[:holyarrs.ImportCheckReasonMax-1]) + "…"
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
