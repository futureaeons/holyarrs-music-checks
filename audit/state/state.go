// Package state is the auditor's durable state: one JSON file in the
// plugin's data folder, rewritten whole after every change by tmp + fsync +
// rename + folder fsync, so a SIGKILL at any point leaves the old file or
// the new one, never a mix (HolyArrs stops a plugin with SIGKILL of its
// process group and no notice, PLAN §5.1).
//
// The rules that keep work from being lost or repeated:
//   - An event is in the queue (and its id in Seen) before anything acts on
//     it; a repeated id is dropped.
//   - A check is recorded as Current before it starts. Finishing records the
//     verdict, clears Current and advances the sweep cursor in ONE save.
//   - On start, a Current left behind means the last run was killed during
//     that check: it goes back to the front of the queue, untouched, and is
//     tried again (at most MaxTries starts, then recorded as unsure).
//   - An album whose files (FilesKey) were already checked is not checked
//     again, whoever asks (event, repack, sweep).
package state

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// File names in the data folder.
const (
	FileName = "state.json"
	tmpName  = "state.json.tmp"
)

// Version is the state file's format; a newer file is refused rather than
// half-read.
const Version = 1

// MaxTries is how many starts a check may be killed in before it is given
// up and recorded as unsure.
const MaxTries = 3

// seenMax bounds the remembered event ids; ids grow, so the window only
// has to cover HolyArrs' catch-up (1000) plus the live feed's reordering.
const seenMax = 4096

// Reasons a job exists.
const (
	ReasonImport  = "import"
	ReasonPartly  = "partly"
	ReasonUpgrade = "upgrade"
	ReasonByHand  = "by_hand"
	ReasonAdopted = "adopted"
	ReasonSweep   = "sweep"
	// ReasonRecheck: the owner pressed Re-check on the findings page. The
	// files are checked even if unchanged (Job.Force); a fail is not
	// messaged (they are looking at the page).
	ReasonRecheck = "recheck"
)

// TellAtOnce says whether a fail found for this reason is messaged as soon
// as its batch is due. Only imports are: the owner just changed something.
// Adopted and sweep fails go in the daily summary (an adopt after a rescan
// can queue hundreds of albums), and a Re-check's result is on the page the
// owner pressed it on.
func TellAtOnce(reason string) bool {
	return reason != ReasonSweep && reason != ReasonRecheck && reason != ReasonAdopted
}

// Job is one album (or, before it is resolved, one event's album) to check.
type Job struct {
	Key      string  `json:"key"`
	ArtistID int64   `json:"artist_id"`
	Artist   string  `json:"artist,omitempty"`   // artist name from the event (Locate needs it)
	AlbumID  int64   `json:"album_id,omitempty"` // 0 until resolved
	SlotIDs  []int64 `json:"slot_ids,omitempty"`
	FileIDs  []int64 `json:"file_ids,omitempty"`
	Hint     string  `json:"hint,omitempty"` // album name from the event
	Year     int     `json:"year,omitempty"`
	Reason   string  `json:"reason"`
	// LeftOut is how many audio files of the download the import did not
	// place (the most any merged event said).
	LeftOut  int       `json:"left_out,omitempty"`
	EventIDs []int64   `json:"event_ids,omitempty"`
	Added    time.Time `json:"added"`
	Due      time.Time `json:"due"` // settle: not before
	Tries    int       `json:"tries,omitempty"`
	// Force: check even when the files already have a verdict (Re-check).
	Force bool `json:"force,omitempty"`
	// WaitLinks: a Re-check sent straight after a rescan (the page's
	// chained buttons). Until this time the check holds while HolyArrs has
	// not linked the album's files yet; after it, it runs as it is.
	WaitLinks time.Time `json:"wait_links,omitzero"`
}

// AlbumRecord is the last verdict for one album.
type AlbumRecord struct {
	ArtistID  int64     `json:"artist_id"`
	Name      string    `json:"name,omitempty"`
	FilesKey  string    `json:"files_key"`
	Result    string    `json:"result"` // pass, fail, unsure, unknown
	Why       string    `json:"why,omitempty"`
	Reason    string    `json:"reason"`
	CheckedAt time.Time `json:"checked_at"`
	Checks    int       `json:"checks"` // real verdicts recorded for this album, ever
	Artist    string    `json:"artist,omitempty"`
	// Tell: this verdict still has to go out as a message (an import that
	// failed). Cleared by Told in the same save that counts the message, so
	// a kill can repeat a message at most once and never lose one.
	Tell bool `json:"tell,omitempty"`
	// GaveUp: the check was killed MaxTries times and never finished. Not a
	// verdict: no FilesKey, not counted in Checks, so the next event or
	// sweep pass checks the album for real.
	GaveUp bool `json:"gave_up,omitempty"`
	// Writable: the artist's Library folder is not look-only, so HolyArrs
	// may replace the files (the page offers Search and Turn down). False
	// also when it could not be read.
	Writable bool `json:"writable,omitempty"`
	// LookOnly: the folder was read and is look-only, so HolyArrs may not
	// replace the files. Neither Writable nor LookOnly: not known (a result
	// recorded before 0.10.0, or the folder could not be read), which the
	// page must not call look-only.
	LookOnly bool `json:"look_only,omitempty"`
	// PressingID and PressingLabel: the other pressing the files fit or are
	// tagged as (the page offers to choose it).
	PressingID    int64  `json:"pressing_id,omitempty"`
	PressingLabel string `json:"pressing_label,omitempty"`
	// Score is how intact the files are (0.16.0+). Verdicts from before
	// have none; the page estimates one from Why.
	Score *musiccheck.Score `json:"score,omitempty"`
	// Checker is the checker revision that gave this verdict (see
	// audit.CheckerRev); 0 for verdicts from before 0.16.2.
	Checker int `json:"checker,omitempty"`
	// Tags counts the files' MusicBrainz recording tags against the
	// recordings HolyArrs expects (0.18.0); nil when they were never read
	// (a verdict from before, or the check level was "Files only").
	Tags *musiccheck.TagSummary `json:"tags,omitempty"`
	// TagsMade: the tags alone turned a pass unsure (a file tagged as
	// another recording), so a later read that clears them gives the pass
	// back.
	TagsMade bool `json:"tags_made,omitempty"`
}

// Sweep is the slow pass over the whole library.
type Sweep struct {
	Pass      int       `json:"pass"`
	Artists   []int64   `json:"artists,omitempty"` // this pass's order, newest first
	ArtistPos int       `json:"artist_pos"`
	Albums    []int64   `json:"albums,omitempty"` // the current artist's albums with files
	AlbumsFor int64     `json:"albums_for,omitempty"`
	AlbumPos  int       `json:"album_pos"`
	Started   time.Time `json:"started,omitzero"`
	Finished  time.Time `json:"finished,omitzero"`
}

// Data is everything in the state file.
type Data struct {
	Version  int                   `json:"version"`
	Stage    string                `json:"stage"` // running while a process is up
	Started  time.Time             `json:"started"`
	Starts   int                   `json:"starts"`
	Killed   int                   `json:"killed"` // starts that found the last run killed
	MaxEvent int64                 `json:"max_event"`
	Seen     []int64               `json:"seen,omitempty"`
	Missed   int64                 `json:"missed,omitempty"` // last "missed" line's after
	Queue    []Job                 `json:"queue"`
	Current  *Job                  `json:"current,omitempty"`
	Albums   map[int64]AlbumRecord `json:"albums"`
	Sweep    Sweep                 `json:"sweep"`
	Sent     []time.Time           `json:"sent,omitempty"` // our notify times, last hour
	// Summary is when the last daily sweep summary went out; it covers the
	// sweep verdicts checked after the one before.
	Summary time.Time `json:"summary,omitzero"`
	// Gate is the import checks answered, oldest first, at most GateMax.
	Gate []GateRecord `json:"gate,omitempty"`
}

// GateMax is how many import checks are remembered (the page lists them;
// the reject cap reads the last week).
const GateMax = 300

// GateRecord is one download checked before its import, and the answer
// HolyArrs was given.
type GateRecord struct {
	At         time.Time `json:"at"`
	DownloadID int64     `json:"download_id"`
	ReleaseID  int64     `json:"release_id,omitempty"`
	ArtistID   int64     `json:"artist_id,omitempty"`
	AlbumID    int64     `json:"album_id,omitempty"`
	Artist     string    `json:"artist,omitempty"`
	Album      string    `json:"album,omitempty"`
	// Key ties the downloads of one album together for the reject cap:
	// the album id when known, else the folded artist and album names.
	Key    string `json:"key,omitempty"`
	Result string `json:"result,omitempty"` // the check's: pass, fail, unsure ("" when it could not run)
	// Answer is what HolyArrs was told: pass, review, reject, or error.
	Answer string `json:"answer"`
	// Would is the answer a check-only setting held back (it told pass).
	Would string `json:"would,omitempty"`
	Why   string `json:"why,omitempty"`
	Files int    `json:"files,omitempty"` // audio files checked
	MS    int64  `json:"ms,omitempty"`
	// PressingID is the album's other pressing the files fit (0 when none):
	// a held download's page buttons can choose it, then import.
	PressingID    int64  `json:"pressing_id,omitempty"`
	PressingLabel string `json:"pressing_label,omitempty"`
}

// AddGate records an answered import check.
func (s *Store) AddGate(r GateRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Gate = append(s.d.Gate, r)
	if n := len(s.d.Gate); n > GateMax {
		s.d.Gate = slices.Clone(s.d.Gate[n-GateMax:])
	}
	return s.saveLocked()
}

// Rejected counts the downloads of the album with key that were turned
// down (answer reject) since t.
func (s *Store) Rejected(key string, since time.Time) int {
	if key == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, g := range s.d.Gate {
		if g.Key == key && g.Answer == "reject" && !g.At.Before(since) {
			n++
		}
	}
	return n
}

// Store is the open state. Safe for concurrent use.
type Store struct {
	dir string
	mu  sync.Mutex
	d   Data
	// WasKilled says the previous run did not stop cleanly.
	WasKilled bool
	// Requeued is the check that was running when the last run was killed.
	Requeued *Job
	// GaveUp is a check given up after MaxTries killed starts (recorded unsure).
	GaveUp *Job
}

// ErrNewer: the state file was written by a newer plugin version.
var ErrNewer = errors.New("state: file is from a newer version")

// Open reads the state in dir (a missing file is a fresh start), deletes a
// stale tmp file, puts a killed check back in the queue and marks the stage
// running. It saves before returning.
func Open(dir string, now time.Time) (*Store, error) {
	s := &Store{dir: dir}
	_ = os.Remove(filepath.Join(dir, tmpName)) // a write the last run never renamed
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.d = Data{Version: Version}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &s.d); err != nil {
			// A torn file cannot happen with rename; a hand-edited one can.
			// Keep it for the owner and start fresh rather than refuse to run.
			_ = os.Rename(filepath.Join(dir, FileName), filepath.Join(dir, fmt.Sprintf("state.bad-%d.json", now.Unix())))
			s.d = Data{Version: Version}
		}
	}
	if s.d.Version > Version {
		return nil, ErrNewer
	}
	s.d.Version = Version
	if s.d.Albums == nil {
		s.d.Albums = map[int64]AlbumRecord{}
	}
	if s.d.Queue == nil {
		s.d.Queue = []Job{}
	}
	for id, r := range s.d.Albums {
		if r.Tell && !TellAtOnce(r.Reason) {
			// Told by an older version (adopted fails were messaged before
			// 0.12.0); the daily summary has them now.
			r.Tell = false
			s.d.Albums[id] = r
		}
	}
	if s.d.Stage == "running" {
		s.WasKilled = true
		s.d.Killed++
	}
	if j := s.d.Current; j != nil {
		s.d.Current = nil
		if j.Tries >= MaxTries {
			s.GaveUp = j
			s.recordLocked(*j, AlbumRecord{ArtistID: j.ArtistID, Result: "unsure", GaveUp: true,
				Why: fmt.Sprintf("the check was stopped %d times before it finished", j.Tries), Reason: j.Reason, CheckedAt: now}, false)
		} else {
			s.Requeued = j
			s.d.Queue = append([]Job{*j}, s.d.Queue...)
		}
	}
	s.d.Stage, s.d.Started = "running", now
	s.d.Starts++
	return s, s.saveLocked()
}

// Close marks a clean stop. A SIGKILL never gets here, which is the point.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Stage = "stopped"
	return s.saveLocked()
}

// Snapshot is a deep-enough copy for reading (widget, page, summary).
func (s *Store) Snapshot() Data {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.d)
	var d Data
	_ = json.Unmarshal(b, &d)
	return d
}

// saveLocked writes the whole state durably. Called with mu held.
func (s *Store) saveLocked() error {
	b, err := json.Marshal(s.d)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, tmpName)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, FileName)); err != nil {
		return err
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// seenLocked says whether event id was taken before.
func (s *Store) seenLocked(id int64) bool { return id > 0 && slices.Contains(s.d.Seen, id) }

func (s *Store) markSeenLocked(id int64) {
	if id <= 0 {
		return
	}
	s.d.Seen = append(s.d.Seen, id)
	if len(s.d.Seen) > seenMax {
		s.d.Seen = s.d.Seen[len(s.d.Seen)-seenMax:]
	}
	s.d.MaxEvent = max(s.d.MaxEvent, id)
}

// AddEvent queues the album check an event asks for, unless the event id
// was already taken. A job for the same album (by album id, or by artist +
// album name before it is resolved) is merged instead: its ids are joined,
// the event is listed and its settle time moves to due. Saved before it
// returns: once AddEvent returns true the event is never lost.
func (s *Store) AddEvent(eventID int64, j Job, due time.Time) (added bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenLocked(eventID) {
		return false, nil
	}
	s.markSeenLocked(eventID)
	if eventID > 0 {
		j.EventIDs = append(j.EventIDs, eventID)
	}
	j.Due = due
	if j.Key == "" {
		j.Key = KeyOf(j, eventID)
	}
	if i := s.findLocked(j); i >= 0 {
		q := &s.d.Queue[i]
		q.SlotIDs = union(q.SlotIDs, j.SlotIDs)
		q.FileIDs = union(q.FileIDs, j.FileIDs)
		q.EventIDs = union(q.EventIDs, j.EventIDs)
		if q.AlbumID == 0 {
			q.AlbumID = j.AlbumID
		}
		q.Due = later(q.Due, due)
		q.Reason = strongerReason(q.Reason, j.Reason)
		q.LeftOut = max(q.LeftOut, j.LeftOut)
		q.Force = q.Force || j.Force
	} else {
		s.d.Queue = append(s.d.Queue, j)
	}
	return true, s.saveLocked()
}

// KeyOf is a job's merge key: the album id when known, else artist + album
// name + year from the event, else the event itself.
func KeyOf(j Job, eventID int64) string {
	switch {
	case j.AlbumID > 0:
		return fmt.Sprintf("album:%d", j.AlbumID)
	case j.Hint != "":
		return fmt.Sprintf("hint:%d:%d:%s", j.ArtistID, j.Year, j.Hint)
	case j.Reason == ReasonAdopted:
		return fmt.Sprintf("artist:%d", j.ArtistID)
	}
	return fmt.Sprintf("event:%d", eventID)
}

func (s *Store) findLocked(j Job) int {
	for i, q := range s.d.Queue {
		if q.Key == j.Key || (j.AlbumID > 0 && q.AlbumID == j.AlbumID) {
			return i
		}
	}
	return -1
}

// Take starts the first job that is due: it leaves the queue and becomes
// Current (Tries counts this start). ok false when nothing is due.
func (s *Store) Take(now time.Time) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.Current != nil {
		return Job{}, false, errors.New("state: a check is already running")
	}
	for i, j := range s.d.Queue {
		if j.Due.After(now) {
			continue
		}
		s.d.Queue = slices.Delete(s.d.Queue, i, i+1)
		j.Tries++
		s.d.Current = &j
		return j, true, s.saveLocked()
	}
	return Job{}, false, nil
}

// NextDue is when the earliest queued job becomes due (zero: queue empty).
func (s *Store) NextDue() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var t time.Time
	for _, j := range s.d.Queue {
		if t.IsZero() || j.Due.Before(t) {
			t = j.Due
		}
	}
	return t
}

// Pending is how many jobs wait in the queue.
func (s *Store) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.d.Queue)
}

// Resolve records the album a running event job turned out to be about, so
// a kill after this point retries the album, not the lookup. If another
// queued job is for the same album it is folded into the running one.
func (s *Store) Resolve(albumID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	c.AlbumID = albumID
	for i := 0; i < len(s.d.Queue); i++ {
		if q := s.d.Queue[i]; q.AlbumID == albumID || q.Key == fmt.Sprintf("album:%d", albumID) {
			c.EventIDs = union(c.EventIDs, q.EventIDs)
			c.SlotIDs, c.FileIDs = union(c.SlotIDs, q.SlotIDs), union(c.FileIDs, q.FileIDs)
			c.Force = c.Force || q.Force
			s.d.Queue = slices.Delete(s.d.Queue, i, i+1)
			i--
		}
	}
	return s.saveLocked()
}

// Expand replaces the running job with jobs (an adopt event becomes one job
// per album whose files changed), put at the front of the queue in one
// save. A job whose key is already queued is merged into that one. A kill
// before the save re-runs the adopt job, which lists the same albums again.
func (s *Store) Expand(jobs []Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	s.d.Current = nil
	var front []Job
	for _, j := range jobs {
		if j.Key == "" {
			j.Key = KeyOf(j, 0)
		}
		j.EventIDs = union(j.EventIDs, c.EventIDs)
		j.Tries = 0
		if i := s.findLocked(j); i >= 0 {
			q := &s.d.Queue[i]
			q.EventIDs = union(q.EventIDs, j.EventIDs)
			q.Reason = strongerReason(q.Reason, j.Reason)
			q.LeftOut = max(q.LeftOut, j.LeftOut)
			q.Force = q.Force || j.Force
			continue
		}
		if k := slices.IndexFunc(front, func(f Job) bool { return f.Key == j.Key }); k >= 0 {
			continue
		}
		front = append(front, j)
	}
	s.d.Queue = append(front, s.d.Queue...)
	return s.saveLocked()
}

// Recheck queues a forced check of an album that already has a record
// (the findings page's Re-check), ahead of the sweep and event backlog: the
// owner is waiting for it. A job already queued for the album is forced
// and moved forward instead, keeping its reason and settle time. ok false:
// no such album.
func (s *Store) Recheck(albumID int64, now time.Time) (ok bool, err error) {
	return s.RecheckAfter(albumID, now, 0, 0)
}

// RecheckAfter is Recheck for a Re-check sent straight after a rescan: due
// after settle, and holding for the files to be linked until now+hold (0:
// no hold).
func (s *Store) RecheckAfter(albumID int64, now time.Time, settle, hold time.Duration) (ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, had := s.d.Albums[albumID]
	if !had || albumID <= 0 {
		return false, nil
	}
	if c := s.d.Current; c != nil && c.Force && c.AlbumID == albumID && hold == 0 {
		return true, nil // its forced check is running: it reads the files fresh
	}
	j := Job{Key: fmt.Sprintf("album:%d", albumID), ArtistID: rec.ArtistID, Artist: rec.Artist, AlbumID: albumID,
		Reason: ReasonRecheck, Added: now, Due: now.Add(settle), Force: true}
	if hold > 0 {
		j.WaitLinks = now.Add(hold)
	}
	if i := s.findLocked(j); i >= 0 {
		q := s.d.Queue[i]
		q.Force = true
		q.Due = later(q.Due, j.Due)
		q.WaitLinks = later(q.WaitLinks, j.WaitLinks)
		s.d.Queue = slices.Delete(s.d.Queue, i, i+1)
		j = q
	}
	s.d.Queue = slices.Insert(s.d.Queue, s.frontLocked(), j)
	return true, s.saveLocked()
}

// frontLocked is where a pressed Re-check goes: after the Re-checks already
// pressed (in the order pressed), before everything else.
func (s *Store) frontLocked() int {
	i := 0
	for i < len(s.d.Queue) && s.d.Queue[i].Force {
		i++
	}
	return i
}

// Hold puts the running check back at the front of the queue, due at due,
// without counting the start as a try: a Re-check waiting for HolyArrs to
// link the files after a rescan.
func (s *Store) Hold(due time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	j := *c
	j.Tries--
	j.Due = due
	s.d.Current = nil
	s.d.Queue = slices.Insert(s.d.Queue, 0, j)
	return s.saveLocked()
}

// Checked says whether the album's current files already have a verdict.
func (s *Store) Checked(albumID int64, filesKey string) (AlbumRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.d.Albums[albumID]
	return r, ok && filesKey != "" && r.FilesKey == filesKey
}

// Album is one album's record.
func (s *Store) Album(id int64) (AlbumRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.d.Albums[id]
	return r, ok
}

// PutAlbum writes an album's record as it is, as an earlier run left it
// (tests).
func (s *Store) PutAlbum(id int64, rec AlbumRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Albums[id] = rec
	return s.saveLocked()
}

// SetTags stores the recording tags read for an album outside a check (the
// tag pass), with the result and Why they leave, while its files are still
// the ones its verdict is about (filesKey). Checks and CheckedAt stay: it
// is not a check. ok is false when the files changed or the album has no
// record. A pressing the tags show the files are (press, nil for none) is
// stored for the page to offer, unless one is offered already.
func (s *Store) SetTags(id int64, filesKey string, tags *musiccheck.TagSummary, made bool, result, why string, press *musiccheck.PressingFit) (ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, had := s.d.Albums[id]
	if !had || filesKey == "" || r.FilesKey != filesKey {
		return false, nil
	}
	r.Tags, r.TagsMade, r.Result, r.Why = tags, made, result, why
	if press != nil && press.ID > 0 && r.PressingID == 0 {
		r.PressingID, r.PressingLabel = press.ID, press.Label
	}
	s.d.Albums[id] = r
	return true, s.saveLocked()
}

// Finish records the running check's verdict, clears Current and, for a
// sweep check, moves the sweep cursor past the album: one save.
func (s *Store) Finish(rec AlbumRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	s.recordLocked(*c, rec, true)
	return s.saveLocked()
}

// Skip ends the running check without a verdict (nothing to check, or its
// files already have one); a sweep check still moves the cursor.
func (s *Store) Skip() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	s.d.Current = nil
	s.advanceSweepLocked(*c)
	return s.saveLocked()
}

// Requeue puts the running check back at the end of the queue, due at due
// (HolyArrs or the library was not reachable; not a kill, so Tries is
// returned to what it was).
func (s *Store) Requeue(due time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Current
	if c == nil {
		return errors.New("state: no check is running")
	}
	j := *c
	j.Tries--
	j.Due = due
	s.d.Current = nil
	if j.Reason == ReasonSweep {
		// The sweep cursor still points at it; the sweep offers it again.
		return s.saveLocked()
	}
	s.d.Queue = append(s.d.Queue, j)
	return s.saveLocked()
}

func (s *Store) recordLocked(j Job, rec AlbumRecord, clear bool) {
	if clear {
		s.d.Current = nil
	}
	if j.AlbumID > 0 {
		old, had := s.d.Albums[j.AlbumID]
		if rec.GaveUp && had && old.Checks > 0 {
			// Never let a check that kept dying erase a real verdict: keep
			// it (the sweep cursor still moves on below).
			s.advanceSweepLocked(j)
			return
		}
		rec.Checks = old.Checks
		if !rec.GaveUp {
			rec.Checks++
		} else {
			rec.FilesKey = ""
		}
		if rec.Reason == "" {
			rec.Reason = j.Reason
		}
		if rec.ArtistID == 0 {
			rec.ArtistID = j.ArtistID
		}
		s.d.Albums[j.AlbumID] = rec
	}
	s.advanceSweepLocked(j)
}

func (s *Store) advanceSweepLocked(j Job) {
	sw := &s.d.Sweep
	if j.Reason != ReasonSweep || sw.AlbumPos >= len(sw.Albums) || sw.Albums[sw.AlbumPos] != j.AlbumID {
		return
	}
	sw.AlbumPos++
}

// MarkMissed records a "missed" line (more than 1000 events were missed).
func (s *Store) MarkMissed(after int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Missed = after
	return s.saveLocked()
}

// --- sweep ---

// SweepState is a copy of the sweep cursor.
func (s *Store) SweepState() Sweep {
	s.mu.Lock()
	defer s.mu.Unlock()
	sw := s.d.Sweep
	sw.Artists = slices.Clone(sw.Artists)
	sw.Albums = slices.Clone(sw.Albums)
	return sw
}

// StartPass begins a sweep pass over artists (newest first). A pass in
// progress is kept: call it only when SweepState shows no artists left.
func (s *Store) StartPass(artists []int64, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Sweep = Sweep{Pass: s.d.Sweep.Pass + 1, Artists: slices.Clone(artists), Started: now}
	return s.saveLocked()
}

// SetArtistAlbums stores the albums with files of the sweep's current
// artist. Albums already listed for that artist are kept, so a kill between
// reading the list and checking does not reshuffle the cursor.
func (s *Store) SetArtistAlbums(artistID int64, albums []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sw := &s.d.Sweep
	if sw.ArtistPos >= len(sw.Artists) || sw.Artists[sw.ArtistPos] != artistID {
		return errors.New("state: not the sweep's current artist")
	}
	if sw.AlbumsFor == artistID {
		return nil
	}
	sw.AlbumsFor, sw.Albums, sw.AlbumPos = artistID, slices.Clone(albums), 0
	return s.saveLocked()
}

// NextArtist moves the sweep past an artist whose albums are all done (or
// who is gone). It finishes the pass after the last one.
func (s *Store) NextArtist(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sw := &s.d.Sweep
	if sw.ArtistPos < len(sw.Artists) {
		sw.ArtistPos++
	}
	sw.Albums, sw.AlbumsFor, sw.AlbumPos = nil, 0, 0
	if sw.ArtistPos >= len(sw.Artists) && sw.Finished.IsZero() {
		sw.Finished = now
	}
	return s.saveLocked()
}

// TakeSweep starts a sweep check of the cursor's album as Current. ok false
// when the current artist has no album left (call NextArtist).
func (s *Store) TakeSweep(now time.Time) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.Current != nil {
		return Job{}, false, errors.New("state: a check is already running")
	}
	sw := s.d.Sweep
	if sw.ArtistPos >= len(sw.Artists) || sw.AlbumsFor != sw.Artists[sw.ArtistPos] || sw.AlbumPos >= len(sw.Albums) {
		return Job{}, false, nil
	}
	j := Job{Key: fmt.Sprintf("album:%d", sw.Albums[sw.AlbumPos]), ArtistID: sw.AlbumsFor, AlbumID: sw.Albums[sw.AlbumPos],
		Reason: ReasonSweep, Added: now, Due: now, Tries: 1}
	s.d.Current = &j
	return j, true, s.saveLocked()
}

// --- our own message budget (the host's limit resets when it restarts) ---

// MaySend says whether one more message fits limit an hour, counting our
// own sends; it does not record one.
func (s *Store) MaySend(now time.Time, limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSentLocked(now)
	return len(s.d.Sent) < limit
}

// Sent records a message sent at now.
func (s *Store) Sent(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSentLocked(now)
	s.d.Sent = append(s.d.Sent, now)
	return s.saveLocked()
}

// Outbox is the albums whose verdict still has to go out, oldest first.
func (s *Store) Outbox() []Album {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Album
	for id, r := range s.d.Albums {
		if r.Tell {
			out = append(out, Album{ID: id, AlbumRecord: r})
		}
	}
	slices.SortFunc(out, func(a, b Album) int {
		if c := a.CheckedAt.Compare(b.CheckedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// Album is one album's record with its id.
type Album struct {
	ID int64 `json:"id"`
	AlbumRecord
}

// Told records one message sent at now that told the given albums (their
// Tell is cleared) and, when summary is set, was the daily sweep summary.
// One save, so the budget and the outbox never disagree after a kill.
func (s *Store) Told(now time.Time, albums []int64, summary bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range albums {
		if r, ok := s.d.Albums[id]; ok && r.Tell {
			r.Tell = false
			s.d.Albums[id] = r
		}
	}
	if summary {
		s.d.Summary = now
	}
	s.pruneSentLocked(now)
	s.d.Sent = append(s.d.Sent, now)
	return s.saveLocked()
}

// Untell clears Tell without a message (alerts turned off: nothing is
// owed later).
func (s *Store) Untell(albums []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range albums {
		if r, ok := s.d.Albums[id]; ok && r.Tell {
			r.Tell = false
			s.d.Albums[id] = r
		}
	}
	return s.saveLocked()
}

func (s *Store) pruneSentLocked(now time.Time) {
	keep := s.d.Sent[:0]
	for _, t := range s.d.Sent {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	s.d.Sent = keep
}

// --- helpers ---

func union(a, b []int64) []int64 {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// strongerReason keeps the reason that says the most about why: an upgrade
// or a partial import outranks a plain import, which outranks adopt/sweep.
func strongerReason(a, b string) string {
	// A Re-check ranks with the sweep: any event's reason wins over it.
	rank := map[string]int{ReasonSweep: 0, ReasonRecheck: 0, ReasonAdopted: 1, ReasonByHand: 2, ReasonImport: 3, ReasonPartly: 4, ReasonUpgrade: 5}
	if rank[b] > rank[a] {
		return b
	}
	return a
}
