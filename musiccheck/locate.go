package musiccheck

// Locate finds an album's files under a music folder by names and tags.
// HolyArrs 1.3.6 gave plugins no file paths and no sizes; from 1.3.18 it
// names the linked file of each track in a granted folder, and
// LocateLinked (linked.go) uses that instead. Locate stays for tracks
// HolyArrs gives no path for and for older HolyArrs. It uses the artist
// and album names, the year, disc and track numbers, recording ids, sizes
// when known, and whether HolyArrs has a file for each track.
//
// Order: artist folder by folded name, then album folder by name, then
// tags inside the album folder (recording id + disc + track, then
// recording id, then title, then disc + track), then recording ids across the artist
// folder when no album folder matched, then related artist folders ("The
// X", "X & Friends"). A size, when one is known, is used first. A track
// whose file can't be pinned to exactly one candidate is reported as not
// found: it is never guessed.

import (
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dhowden/tag"
	"golang.org/x/text/unicode/norm"
)

// Track is one expected track, and what HolyArrs says about its file.
type Track struct {
	Disc        int    `json:"disc"`
	Number      int    `json:"number"`
	Name        string `json:"name,omitempty"`
	LengthMS    int64  `json:"length_ms,omitempty"`
	RecordingID string `json:"recording_id,omitempty"`
	// Size of the file if known (0 = unknown): HolyArrs gives a plugin the
	// size of a linked file inside its granted folders (1.3.18+).
	Size int64 `json:"size,omitempty"`
	// HasFile: HolyArrs has a file for the track (the slot has a file id).
	HasFile bool  `json:"has_file,omitempty"`
	FileID  int64 `json:"file_id,omitempty"`
	// Linked is where HolyArrs says the track's file is, relative to the
	// folder being searched (its plugin_file path, 1.3.18+); "" when it
	// didn't say. Only LocateLinked reads it.
	Linked string `json:"linked,omitempty"`
}

// How a file was found (Located.By).
const (
	BySize              = "size"
	BySizeAlbum         = "size+album"
	BySizeTags          = "size+tags"
	ByRecordingPosition = "recording+position"
	ByRecording         = "recording_id"
	ByTitle             = "title" // title tag, remaster suffix aside
	ByPosition          = "disc+track"
	ByFileName          = "file_name" // disc+track from the name; tags had none
	ByLinked            = "holyarrs"  // the file HolyArrs linked to the track
	NotFound            = "not_found"
	NoFile              = "no_file" // HolyArrs has no file for the track
)

// Located is one track's file, relative to the folder root.
type Located struct {
	Track Track  `json:"track"`
	Path  string `json:"path,omitempty"`
	By    string `json:"by"`
	Note  string `json:"note,omitempty"`
	// Tagged is the file's title tag when it names another recording than
	// the track ("Scum (Frenetic Mix)" for "Scum"); set by the contested-
	// position pass and when a file is placed by position alone under
	// another title, so a wrong length can say what the file is.
	Tagged string `json:"tagged,omitempty"`
}

// LocateResult is the album's outcome.
type LocateResult struct {
	ArtistDir string    `json:"artist_dir,omitempty"`
	AlbumDir  string    `json:"album_dir,omitempty"`
	Tracks    []Located `json:"tracks"`
	// AlbumFiles counts the audio files in the album folder (0 if none
	// was found), so a caller can tell extra or missing files.
	AlbumFiles int    `json:"album_files"`
	Reason     string `json:"reason,omitempty"`
	// ReadErr is set when the music folder or the artist folder could not
	// be listed (a network share dropping out): nothing found then says
	// nothing about the album, so the caller should try again later.
	ReadErr string `json:"read_error,omitempty"`
	// ReleaseIDs counts the album folder's audio files by their release id
	// tag (MUSICBRAINZ_ALBUMID, lower case): which pressing the files say
	// they are, however many HolyArrs linked.
	ReleaseIDs map[string]int `json:"release_ids,omitempty"`
}

// Fold reduces a name to lower-case letters and digits without accents, so
// "S:t Frances", "S_t Frances" and "St Frances" compare equal.
func Fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

type cand struct {
	path string
	size int64
	tags *Tags
}

// Tags are the file tags the engine uses.
type Tags struct {
	Disc        int    `json:"disc,omitempty"`
	Track       int    `json:"track,omitempty"`
	Title       string `json:"title,omitempty"`
	RecordingID string `json:"recording_id,omitempty"`
	ReleaseID   string `json:"release_id,omitempty"` // MUSICBRAINZ_ALBUMID
	Err         bool   `json:"err,omitempty"`        // unreadable: no tags or a parse error
}

// Locate searches fsys (rooted at the music folder) for an album.
func Locate(fsys fs.FS, artist, album string, year int, tracks []Track) LocateResult {
	res := LocateResult{}
	readTags := tagReader(fsys)
	artistDir, err := findArtistDir(fsys, artist)
	if err != nil {
		res.ReadErr = "music folder could not be read: " + err.Error()
	}
	if artistDir == "" {
		res.Reason = "artist folder not found"
		if res.ReadErr != "" {
			res.Reason = res.ReadErr
		}
		for _, t := range tracks {
			by := NotFound
			if t.Size == 0 && !t.HasFile {
				by = NoFile
			}
			res.Tracks = append(res.Tracks, Located{Track: t, By: by})
		}
		used := map[*cand]bool{}
		locateRelated(fsys, artist, "", res.Tracks, used)
		// no folder with the artist's name: recording ids in related folders
		var rel []*cand
		for _, d := range relatedArtistDirs(fsys, artist, "") {
			rel = append(rel, walkAudio(fsys, d)...)
		}
		recordingPass(rel, res.Tracks, used, readTags, "found by recording id in another artist folder")
		return res
	}
	res.ArtistDir = artistDir

	files, err := walkAudioErr(fsys, artistDir)
	if err != nil {
		res.ReadErr = "artist folder could not be read: " + err.Error()
	}
	albumDir := findAlbumDir(files, artistDir, album, year)
	res.AlbumDir = albumDir
	used := map[*cand]bool{}
	res.Tracks = matchTracks(files, albumDir, tracks, used, readTags)
	res.AlbumFiles = countIn(files, albumDir)
	res.ReleaseIDs = releaseIDs(files, albumDir, readTags)
	// no album folder matched the name (another pressing's name on disk,
	// e.g. "CDR" filed as "2010 - †‡†"): recording ids across the whole
	// artist folder. Positions mean nothing across albums, so only
	// recording id + position, or a recording id unique in the folder.
	if albumDir == "" {
		recordingPass(files, res.Tracks, used, readTags, "found by recording id outside a matching album folder")
	}
	// files filed under a related artist folder ("The Pentangle" for
	// "Pentangle"): exact size, unique across those folders, only.
	locateRelated(fsys, artist, artistDir, res.Tracks, used)
	return res
}

// LocateInFolder matches tracks to the audio files under dir (an album
// folder: a download, or one given on the command line). Every track is
// expected to have a file there.
func LocateInFolder(fsys fs.FS, dir string, tracks []Track) LocateResult {
	files := walkAudio(fsys, dir)
	ts := make([]Track, len(tracks))
	for i, t := range tracks {
		t.HasFile = true
		ts[i] = t
	}
	res := LocateResult{AlbumDir: dir, AlbumFiles: len(files)}
	res.Tracks = matchTracks(files, dir, ts, map[*cand]bool{}, tagReader(fsys))
	return res
}

// ListAudio returns the audio files under dir, sorted.
func ListAudio(fsys fs.FS, dir string) []string {
	var o []string
	for _, c := range walkAudio(fsys, dir) {
		o = append(o, c.path)
	}
	sort.Strings(o)
	return o
}

func inDir(p, dir string) bool {
	return dir != "" && (dir == "." || strings.HasPrefix(p, dir+"/"))
}

func countIn(files []*cand, dir string) int {
	n := 0
	for _, c := range files {
		if inDir(c.path, dir) {
			n++
		}
	}
	return n
}

// matchTracks: sizes first (when known), then tags inside the album folder.
func matchTracks(files []*cand, albumDir string, tracks []Track, used map[*cand]bool, readTags func(*cand) *Tags) []Located {
	bySize := map[int64][]*cand{}
	var albumFiles []*cand
	for _, c := range files {
		bySize[c.size] = append(bySize[c.size], c)
		if inDir(c.path, albumDir) {
			albumFiles = append(albumFiles, c)
		}
	}
	out := make([]Located, len(tracks))
	var pending []int
	// pass 1: size
	for i, t := range tracks {
		out[i] = Located{Track: t}
		if t.Size == 0 {
			if t.HasFile {
				pending = append(pending, i) // size unknown: tags in the album folder
			} else {
				out[i].By = NoFile
			}
			continue
		}
		cs := unused(bySize[t.Size], used)
		if len(cs) > 1 {
			var a []*cand
			for _, c := range cs {
				if inDir(c.path, albumDir) {
					a = append(a, c)
				}
			}
			if len(a) == 1 {
				out[i].Path, out[i].By = a[0].path, BySizeAlbum
				used[a[0]] = true
				continue
			}
			if len(a) > 1 {
				cs = a
			}
			// still ambiguous: let tags decide among the same-size files
			if c := byTags(cs, t, readTags, false); c != nil {
				out[i].Path, out[i].By = c.path, BySizeTags
				used[c] = true
				continue
			}
			pending = append(pending, i)
			continue
		}
		if len(cs) == 1 {
			out[i].Path, out[i].By = cs[0].path, BySize
			used[cs[0]] = true
			continue
		}
		pending = append(pending, i)
	}
	// pass 2: tags, album folder only. Full matches first, so a recording
	// that appears twice on the album can't take the other track's file.
	var rest []int
	for _, i := range pending {
		t := tracks[i]
		if c := byTags(unused(albumFiles, used), t, readTags, true); c != nil {
			out[i].Path, out[i].By = c.path, ByRecordingPosition
			used[c] = true
			continue
		}
		rest = append(rest, i)
	}
	for _, i := range rest {
		t := tracks[i]
		if c := byTags(unused(albumFiles, used), t, readTags, false); c != nil {
			by := ByPosition
			if t.RecordingID != "" && strings.EqualFold(readTags(c).RecordingID, t.RecordingID) {
				by = ByRecording
			}
			if by == ByPosition {
				ft := readTags(c)
				switch {
				case t.Number == 0 || ft.Track != t.Number || max(ft.Disc, 1) != max(t.Disc, 1):
					by = ByTitle // not its position: the title pass placed it
				case !titleAgrees(ft.Title, t.Name):
					out[i].Tagged = ft.Title // placed by position, the file says it's another song
				}
			}
			out[i].Path, out[i].By = c.path, by
			if t.Size > 0 {
				out[i].Note = "size differs from HolyArrs' record"
			}
			used[c] = true
			continue
		}
		out[i].By = NotFound
	}
	// pass 3: disc + track from the file name, for files whose tags give no
	// position (APE, WAV, untagged M4A). The name's title must agree with
	// the track's when both are known, and the match must be unique.
	for _, i := range rest {
		if out[i].By != NotFound {
			continue
		}
		t := tracks[i]
		var hit []*cand
		for _, c := range unused(albumFiles, used) {
			if ft := readTags(c); !ft.Err && ft.Track > 0 {
				continue // tags have a position and it didn't match
			}
			d, n, title, ok := nameOrder(c.path, albumDir)
			if !ok || n != t.Number || d != max(t.Disc, 1) || !titleAgrees(title, t.Name) {
				continue
			}
			hit = append(hit, c)
		}
		if len(hit) == 1 {
			out[i].Path, out[i].By = hit[0].path, ByFileName
			out[i].Note = "no position in the tags: disc and track from the file name"
			used[hit[0]] = true
		}
	}
	// pass 4: positions two files claim. Deluxe bonus-disc files filed as
	// album tracks keep their own tags ("04 - Scum.flac" tagged track 2,
	// "Scum (Frenetic Mix)"), so the tags put two files at 2 and none at 4.
	// Such a file is placed by its file name, when that is unique and the
	// name's title agrees; the length and AcoustID checks then judge it.
	claims := map[[2]int]int{}
	for _, c := range albumFiles {
		if ft := readTags(c); !ft.Err && ft.Track > 0 {
			claims[[2]int{max(ft.Disc, 1), ft.Track}]++
		}
	}
	for _, i := range rest {
		if out[i].By != NotFound {
			continue
		}
		t := tracks[i]
		var hit []*cand
		for _, c := range unused(albumFiles, used) {
			ft := readTags(c)
			if ft.Err || ft.Track == 0 || claims[[2]int{max(ft.Disc, 1), ft.Track}] < 2 {
				continue
			}
			d, n, title, ok := nameOrder(c.path, albumDir)
			if !ok || n != t.Number || d != max(t.Disc, 1) || !titleAgrees(title, t.Name) {
				continue
			}
			hit = append(hit, c)
		}
		if len(hit) == 1 {
			ft := readTags(hit[0])
			out[i].Path, out[i].By = hit[0].path, ByFileName
			out[i].Note = "tags give track " + strconv.Itoa(ft.Track) + ", which another file also has: position from the file name"
			if ft.Title != "" && t.Name != "" && Fold(ft.Title) != Fold(t.Name) {
				out[i].Tagged = ft.Title
			}
			used[hit[0]] = true
		}
	}
	return out
}

// "01 - Title", "01. Title", "1-01 - Title", "2.03 Title"
var nameOrderRE = regexp.MustCompile(`^(?:(\d{1,2})[-.](\d{1,3})|(\d{1,3}))(?:\s*[-._)]\s*|\s+)(.*)$`)

// discDirRE: a disc subfolder ("CD2", "Disc 2", "disk02").
var discDirRE = regexp.MustCompile(`^(?:cd|disc|disk)(\d{1,2})$`)

// nameOrder reads disc, track and title from a file name. The disc comes
// from a "1-01" prefix, else a disc subfolder, else 1.
func nameOrder(p, albumDir string) (disc, track int, title string, ok bool) {
	base := path.Base(p)
	base = strings.TrimSuffix(base, path.Ext(base))
	m := nameOrderRE.FindStringSubmatch(base)
	if m == nil {
		return 0, 0, "", false
	}
	disc = 1
	if m[1] != "" {
		disc, _ = strconv.Atoi(m[1])
		track, _ = strconv.Atoi(m[2])
	} else {
		track, _ = strconv.Atoi(m[3])
		if dir := path.Dir(p); dir != albumDir {
			if dm := discDirRE.FindStringSubmatch(Fold(path.Base(dir))); dm != nil {
				disc, _ = strconv.Atoi(dm[1])
			}
		}
	}
	return disc, track, m[4], track > 0 && disc > 0
}

// titleAgrees: either title holds the other once folded, so "Artist feat.
// X - Title" and names cut short on disk still agree. Unknown agrees.
func titleAgrees(fileTitle, name string) bool {
	a, b := Fold(fileTitle), Fold(name)
	if a == "" || b == "" {
		return true
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

const maxRelated = 12

func locateRelated(fsys fs.FS, artist, primary string, out []Located, used map[*cand]bool) {
	need := false
	for _, l := range out {
		if l.By == NotFound && l.Track.Size > 0 {
			need = true
		}
	}
	if !need {
		return
	}
	dirs := relatedArtistDirs(fsys, artist, primary)
	if len(dirs) == 0 {
		return
	}
	bySize := map[int64][]*cand{}
	for _, d := range dirs {
		for _, c := range walkAudio(fsys, d) {
			bySize[c.size] = append(bySize[c.size], c)
		}
	}
	for i, l := range out {
		if l.By != NotFound || l.Track.Size == 0 {
			continue
		}
		if cs := unused(bySize[l.Track.Size], used); len(cs) == 1 {
			out[i].Path, out[i].By = cs[0].path, BySize
			out[i].Note = "in another artist folder: " + strings.SplitN(cs[0].path, "/", 2)[0]
			used[cs[0]] = true
		}
	}
}

// relatedArtistDirs are top-level folders whose folded name contains the
// artist's, or is contained in it (min 4 chars), other than primary.
func relatedArtistDirs(fsys fs.FS, artist, primary string) []string {
	want := Fold(artist)
	if len(want) < 4 {
		return nil
	}
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil
	}
	var o []string
	for _, e := range ents {
		if !e.IsDir() || e.Name() == primary {
			continue
		}
		f := Fold(e.Name())
		if f == want || (len(f) >= 4 && (strings.Contains(f, want) || strings.Contains(want, f))) {
			o = append(o, e.Name())
			if len(o) >= maxRelated {
				break
			}
		}
	}
	return o
}

// maxDepth: album folders sit at most this many levels below the artist
// folder (artist/album/CD1/file).
const maxDepth = 3

func walkAudio(fsys fs.FS, root string) []*cand {
	files, _ := walkAudioErr(fsys, root)
	return files
}

// walkAudioErr is walkAudio that also returns the error listing root
// itself (unreadable subfolders are skipped, as before).
func walkAudioErr(fsys fs.FS, root string) ([]*cand, error) {
	var files []*cand
	var rootErr error
	_ = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				rootErr = err
			}
			return nil // unreadable subfolder: skip, don't abort
		}
		if d.IsDir() {
			rel := strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
			if root == "." {
				rel = p
			}
			if p != root && strings.Count(rel, "/") >= maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !IsAudio(p) {
			return nil
		}
		if info, err := d.Info(); err == nil {
			files = append(files, &cand{path: p, size: info.Size()})
		}
		return nil
	})
	return files, rootErr
}

func unused(cs []*cand, used map[*cand]bool) []*cand {
	var o []*cand
	for _, c := range cs {
		if !used[c] {
			o = append(o, c)
		}
	}
	return o
}

// byTags picks the one file that fits, nil unless exactly one does:
// recording id + disc + track, else (unless strict) recording id alone,
// else the title tag (remaster suffix aside), else disc + track. Albums can
// carry one recording twice (a mixed and an unmixed disc, a remix), so the
// full match is tried first. The title goes before the position because a
// remaster or deluxe edition filed under the album's name carries other
// recording ids and its own running order: position alone then lands on
// another song while the track's own file sits elsewhere in the folder.
func byTags(cs []*cand, t Track, read func(*cand) *Tags, strict bool) *cand {
	one := func(ok func(*Tags) bool) *cand {
		var hit []*cand
		for _, c := range cs {
			if ok(read(c)) {
				hit = append(hit, c)
			}
		}
		return narrow(hit, t, read)
	}
	td := max(t.Disc, 1)
	pos := func(ft *Tags) bool {
		return t.Number > 0 && ft.Track == t.Number && max(ft.Disc, 1) == td
	}
	rec := func(ft *Tags) bool { return t.RecordingID != "" && strings.EqualFold(ft.RecordingID, t.RecordingID) }
	if c := one(func(ft *Tags) bool { return rec(ft) && pos(ft) }); c != nil {
		return c
	}
	if strict {
		return nil
	}
	if c := one(rec); c != nil {
		return c
	}
	if want := titleKey(t.Name); want != "" {
		if c := one(func(ft *Tags) bool { return titleKey(ft.Title) == want }); c != nil {
			return c
		}
	}
	return one(pos)
}

// remasterRE matches a trailing "(2022 Remaster)", "[Remastered 2009]" or
// " - 2011 Remaster"; group 1 or 2 is the part inside.
var remasterRE = regexp.MustCompile(`(?:\s*[(\[]([^()\[\]]*)[)\]]|\s+-\s+([^-]*))\s*$`)

// remasterWords is what such a suffix may hold, folded: years, "remaster",
// "remastered", "digital(ly)", "version", "edition".
var remasterWords = regexp.MustCompile(`^(?:\d{4})?(?:digital(?:ly)?)?remaster(?:ed)?(?:version|edition)?(?:\d{4})?$`)

// titleKey is a title folded for comparison, without a remaster suffix: a
// remaster is the same song, a demo, dub or live take is not.
func titleKey(s string) string {
	if m := remasterRE.FindStringSubmatchIndex(s); m != nil {
		in := ""
		if m[2] >= 0 {
			in = s[m[2]:m[3]]
		} else if m[4] >= 0 {
			in = s[m[4]:m[5]]
		}
		if remasterWords.MatchString(Fold(in)) {
			s = s[:m[0]]
		}
	}
	return Fold(s)
}

// releaseIDs counts the album folder's audio files by release id tag.
func releaseIDs(files []*cand, albumDir string, read func(*cand) *Tags) map[string]int {
	if albumDir == "" {
		return nil
	}
	var out map[string]int
	for _, c := range files {
		if !inDir(c.path, albumDir) {
			continue
		}
		if id := strings.ToLower(read(c).ReleaseID); id != "" {
			if out == nil {
				out = map[string]int{}
			}
			out[id]++
		}
	}
	return out
}

// narrow picks one file among several that fit the tags: the one whose
// title tag is the track's, else the one whose file name gives the
// track's number (a recording on an album twice, a remix tagged with the
// album track's position). nil unless exactly one is left.
func narrow(hit []*cand, t Track, read func(*cand) *Tags) *cand {
	if len(hit) <= 1 {
		if len(hit) == 1 {
			return hit[0]
		}
		return nil
	}
	keep := func(ok func(*cand) bool) []*cand {
		var o []*cand
		for _, c := range hit {
			if ok(c) {
				o = append(o, c)
			}
		}
		return o
	}
	if want := Fold(t.Name); want != "" {
		if o := keep(func(c *cand) bool { return Fold(read(c).Title) == want }); len(o) == 1 {
			return o[0]
		} else if len(o) > 1 {
			hit = o
		}
	}
	if t.Number > 0 {
		if o := keep(func(c *cand) bool {
			d, n, _, ok := nameOrder(c.path, path.Dir(c.path))
			return ok && n == t.Number && d == max(t.Disc, 1)
		}); len(o) == 1 {
			return o[0]
		}
	}
	return nil
}

// findArtistDir returns the artist's folder ("" when none or ambiguous)
// and the error listing the music folder, if it could not be read.
func findArtistDir(fsys fs.FS, artist string) (string, error) {
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return "", err
	}
	want := Fold(artist)
	if want == "" {
		return "", nil
	}
	var hits []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if e.Name() == artist {
			return e.Name(), nil
		}
		if Fold(e.Name()) == want {
			hits = append(hits, e.Name())
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	return "", nil // none, or ambiguous: don't guess
}

// findAlbumDir picks the folder (holding audio) whose name matches the
// album, preferring one that also carries the year.
func findAlbumDir(files []*cand, artistDir, album string, year int) string {
	want := Fold(album)
	dirs := map[string]bool{}
	for _, c := range files {
		dirs[path.Dir(c.path)] = true
	}
	y := ""
	if year > 0 {
		y = strconv.Itoa(year)
	}
	var exact, withYear, contains []string
	for d := range dirs {
		// a disc subfolder ("CD1") belongs to its parent album folder
		base := d
		if b := Fold(path.Base(d)); strings.HasPrefix(b, "cd") || strings.HasPrefix(b, "disc") {
			base = path.Dir(d)
		}
		if base == artistDir {
			continue
		}
		f := Fold(path.Base(base))
		fy := f // folder name without a leading year ("2008 - 1900" -> "1900")
		if len(f) > 4 && isDigits(f[:4]) {
			fy = f[4:]
		}
		// or a trailing one, as HolyArrs names folders: "Spirit (2017)"
		if y != "" && f == want+y {
			withYear = append(withYear, base)
			continue
		}
		if len(f) > 4 && isDigits(f[len(f)-4:]) && f[:len(f)-4] == want {
			exact = append(exact, base)
			continue
		}
		switch {
		case want == "":
			// album name with no letters or digits ("†‡†"): compare as written
			if a := strings.TrimSpace(album); a != "" && strings.Contains(strings.ToLower(path.Base(base)), strings.ToLower(a)) {
				contains = append(contains, base)
			}
		case y != "" && f == y+want:
			withYear = append(withYear, base)
		case f == want || fy == want:
			exact = append(exact, base)
		case len(fy) >= 12 && strings.HasPrefix(want, fy):
			// long names are cut short on disk
			contains = append(contains, base)
		case strings.Contains(f, want):
			contains = append(contains, base)
		}
	}
	for _, l := range [][]string{withYear, exact, contains} {
		if l = dedupe(l); len(l) == 1 {
			return l[0]
		}
	}
	return ""
}

func isDigits(s string) bool {
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

func dedupe(l []string) []string {
	sort.Strings(l)
	var o []string
	for i, s := range l {
		if i == 0 || s != l[i-1] {
			o = append(o, s)
		}
	}
	return o
}

// recordingID pulls the MusicBrainz recording id from raw tags, in a fixed
// order of preference (never the tag reader's map order): ID3 UFID owned
// by musicbrainz.org, then Vorbis MUSICBRAINZ_TRACKID / MP4 "MusicBrainz
// Track Id", then an ID3 TXXX "MusicBrainz Track Id". Only a UFID whose
// owner IS musicbrainz.org counts: some taggers add a second UFID owned
// by "MusicBrainz Release Track Id" holding the release track id.
func recordingID(raw map[string]interface{}) string {
	keys := sortedKeys(raw)
	for _, k := range keys {
		if x, ok := raw[k].(*tag.UFID); ok && mbOwner(x.Provider) {
			if s := tagText(string(x.Identifier)); s != "" {
				return s
			}
		}
	}
	for _, k := range keys {
		lk := strings.ToLower(k)
		if x, ok := raw[k].(string); ok && (lk == "musicbrainz_trackid" || strings.HasSuffix(lk, "musicbrainz track id")) {
			if s := tagText(x); s != "" {
				return s
			}
		}
	}
	for _, k := range keys {
		if x, ok := raw[k].(*tag.Comm); ok && strings.EqualFold(strings.TrimSpace(x.Description), "MusicBrainz Track Id") {
			if s := tagText(x.Text); s != "" {
				return s
			}
		}
	}
	return ""
}

// mbOwner says a UFID's owner is MusicBrainz itself (Picard writes
// "http://musicbrainz.org").
func mbOwner(p string) bool {
	p = strings.TrimRight(strings.ToLower(strings.TrimSpace(p)), "/")
	p = strings.TrimPrefix(strings.TrimPrefix(p, "https://"), "http://")
	return p == "musicbrainz.org" || p == "www.musicbrainz.org"
}

// sortedKeys gives a raw tag map's keys in a fixed order.
func sortedKeys(raw map[string]interface{}) []string {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// tagText trims a tag value. The tag reader hands an MP4 freeform atom's
// value over with the data atom's 4-byte locale (NULs) still in front, so
// NULs go as well as spaces: before 0.18.0 no M4A recording or release id
// ever matched.
func tagText(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == 0 || unicode.IsSpace(r) })
}

// releaseID pulls the MusicBrainz release id: Vorbis MUSICBRAINZ_ALBUMID /
// MP4 "MusicBrainz Album Id", then ID3 TXXX "MusicBrainz Album Id", in a
// fixed order (see recordingID).
func releaseID(raw map[string]interface{}) string {
	keys := sortedKeys(raw)
	for _, k := range keys {
		lk := strings.ToLower(k)
		if x, ok := raw[k].(string); ok && (lk == "musicbrainz_albumid" || strings.HasSuffix(lk, "musicbrainz album id")) {
			if s := tagText(x); s != "" {
				return s
			}
		}
	}
	for _, k := range keys {
		if x, ok := raw[k].(*tag.Comm); ok && strings.EqualFold(strings.TrimSpace(x.Description), "MusicBrainz Album Id") {
			if s := tagText(x.Text); s != "" {
				return s
			}
		}
	}
	return ""
}

// maxTagScan caps how many files one album's fallback may read tags from.
const maxTagScan = 3000

// ReadTags reads the tags the engine uses from one file.
func ReadTags(fsys fs.FS, name string) Tags {
	t := Tags{Err: true}
	f, err := fsys.Open(name)
	if err != nil {
		return t
	}
	defer f.Close()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		return t
	}
	m, err := tag.ReadFrom(rs)
	if err != nil {
		return t
	}
	t.Err = false
	t.Track, _ = m.Track()
	t.Disc, _ = m.Disc()
	t.Title = m.Title()
	t.RecordingID = recordingID(m.Raw())
	t.ReleaseID = releaseID(m.Raw())
	return t
}

// tagReader reads (once per file) the tags Locate needs.
func tagReader(fsys fs.FS) func(*cand) *Tags {
	return func(c *cand) *Tags {
		if c.tags == nil {
			t := ReadTags(fsys, c.path)
			c.tags = &t
		}
		return c.tags
	}
}

// recordingPass fills not-found tracks by recording id over cs: first
// recording id + disc + track, then a recording id unique among cs.
func recordingPass(cs []*cand, out []Located, used map[*cand]bool, read func(*cand) *Tags, note string) {
	if len(cs) == 0 || len(cs) > maxTagScan {
		return
	}
	need := false
	for _, l := range out {
		if l.By == NotFound && l.Track.RecordingID != "" {
			need = true
		}
	}
	if !need {
		return
	}
	for _, strict := range []bool{true, false} {
		for i, l := range out {
			t := l.Track
			if l.By != NotFound || t.RecordingID == "" {
				continue
			}
			var hit []*cand
			for _, c := range unused(cs, used) {
				ft := read(c)
				if !strings.EqualFold(ft.RecordingID, t.RecordingID) {
					continue
				}
				if strict && (ft.Track != t.Number || max(ft.Disc, 1) != max(t.Disc, 1)) {
					continue
				}
				hit = append(hit, c)
			}
			if len(hit) == 1 {
				out[i].Path, out[i].By, out[i].Note = hit[0].path, ByRecording, note
				used[hit[0]] = true
			}
		}
	}
}
