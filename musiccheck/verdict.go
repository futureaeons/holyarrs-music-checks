package musiccheck

import (
	"context"
	"io/fs"
	"path"
	"time"
)

// Level says which checks run.
type Level string

const (
	LevelIntegrity Level = "integrity" // files decode
	LevelShape     Level = "shape"     // + track count and lengths
	LevelAll       Level = "all"       // + AcoustID identity, when a key is set
)

// Album is what is expected: the release HolyArrs picked and its tracks.
type Album struct {
	ReleaseMBID      string  `json:"release_mbid,omitempty"`
	ReleaseGroupMBID string  `json:"release_group_mbid,omitempty"`
	Tracks           []Track `json:"tracks"`
}

// Options tunes CheckAlbum.
type Options struct {
	Level Level // default LevelAll
	// ExpectAll: the folder should hold the whole album (download, folder
	// on the command line). See Shape.
	ExpectAll bool
	// Download: the folder is a download HolyArrs is about to import (the
	// import check). Tracks with no file in it are noted, not unsure:
	// HolyArrs places what it can and searches again for the rest.
	Download bool
	MinBytes int64

	AcoustID *AcoustID // nil = identity not checked
	Identity IdentityOptions

	MusicBrainz  *MusicBrainz // nil = no sibling check
	Siblings     bool
	SiblingLimit int

	// RecordingTags compares each file's MusicBrainz recording tag with
	// the recording HolyArrs expects (library checks; not the import
	// check). MusicBrainz, when set, tells a merged id from another
	// recording. Skipped at LevelIntegrity.
	RecordingTags bool
}

// FingerprintSeconds is how much audio is fingerprinted, as fpcalc does.
const FingerprintSeconds = 120

// Verdict is the outcome for one album.
type Verdict struct {
	Result    Status          `json:"result"` // pass | unsure | fail
	ArtistDir string          `json:"artist_dir,omitempty"`
	AlbumDir  string          `json:"album_dir,omitempty"`
	Files     []FileResult    `json:"files"`
	Locate    *LocateSummary  `json:"locate,omitempty"`
	Shape     *ShapeResult    `json:"shape,omitempty"`
	Identity  *IdentityResult `json:"identity,omitempty"`
	// Tags is the recording-tag check (Options.RecordingTags): a file
	// tagged as another recording makes the album unsure, never a fail.
	Tags *TagResult `json:"recording_tags,omitempty"`
	// BeforeTags is the result the other checks gave, before the tags.
	BeforeTags Status `json:"-"`
	// Siblings is advisory and never feeds Result.
	Siblings *SiblingResult `json:"siblings,omitempty"`
	// OtherPressing is set by the caller when the files fail only on shape
	// and fit another pressing of the album (see ShapeOnlyFail).
	OtherPressing *PressingFit `json:"other_pressing,omitempty"`
	// Score is how intact the files are (see Score); nil when no file was
	// found or the check was cut short.
	Score *Score `json:"score,omitempty"`
	// ReadErr: a folder could not be listed (LocateResult.ReadErr).
	ReadErr   string `json:"read_error,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
	findings
}

// LocateSummary counts how the album's files were found.
type LocateSummary struct {
	Found    int            `json:"found"`
	NotFound int            `json:"not_found"`
	NoFile   int            `json:"no_file"`
	By       map[string]int `json:"by,omitempty"`
}

// CheckAlbum runs the checks on files already located (Locate or
// LocateInFolder). With no album, or no tracks, it checks the integrity
// of every audio file in loc.AlbumDir.
func CheckAlbum(ctx context.Context, fsys fs.FS, loc LocateResult, album *Album, opt Options) (v Verdict) {
	start := time.Now()
	if opt.Level == "" {
		opt.Level = LevelAll
	}
	v = Verdict{ArtistDir: loc.ArtistDir, AlbumDir: loc.AlbumDir, ReadErr: loc.ReadErr}
	// named result: the deferred write lands in what the caller gets
	defer func() { v.ElapsedMS = time.Since(start).Milliseconds() }()

	haveAlbum := album != nil && len(album.Tracks) > 0
	identityOn := haveAlbum && opt.Level == LevelAll && opt.AcoustID != nil && opt.AcoustID.Disabled() == nil

	// which files, and which want a fingerprint
	var paths []string
	wantFP := map[string]bool{}
	if haveAlbum {
		ls := &LocateSummary{By: map[string]int{}}
		seen := map[string]bool{}
		for _, l := range loc.Tracks {
			switch {
			case l.By == NoFile:
				ls.NoFile++
				continue
			case l.Path == "":
				ls.NotFound++
				continue
			}
			ls.Found++
			ls.By[l.By]++
			if !seen[l.Path] {
				seen[l.Path] = true
				paths = append(paths, l.Path)
			}
			if identityOn && l.Track.RecordingID != "" {
				wantFP[l.Path] = true
			}
		}
		v.Locate = ls
	} else if loc.AlbumDir != "" {
		paths = ListAudio(fsys, loc.AlbumDir)
	}

	seconds := map[string]float64{}
	fps := map[string]string{}
	var damaged, unverified, unreadable int
	for _, p := range paths {
		if ctx.Err() != nil {
			v.Result = Unsure
			v.reason("stopped: %v", ctx.Err())
			return v
		}
		fo := FileOptions{MinBytes: opt.MinBytes}
		if wantFP[p] {
			fo.FingerprintSeconds = FingerprintSeconds
		}
		fr := CheckFile(fsys, p, fo)
		seconds[p] = fr.Seconds
		if fr.Fingerprint != "" {
			fps[p] = fr.Fingerprint
		}
		switch {
		case fr.Unreadable:
			unreadable++
		case fr.Integrity == Fail:
			damaged++
		case fr.Integrity == Unknown:
			unverified++
		}
		v.Files = append(v.Files, fr)
	}

	var parts []Status
	if damaged > 0 {
		parts = append(parts, Fail)
		v.reason("%d of %d files damaged", damaged, len(v.Files))
	}
	if unreadable > 0 {
		// not a fail: a disk or mount error says nothing about the file
		parts = append(parts, Unsure)
		v.reason("%d of %d files couldn't be read", unreadable, len(v.Files))
	}
	if unverified > 0 {
		v.note("%d file(s) in formats that can't be verified", unverified)
	}
	if len(v.Files) == 0 {
		v.Result = Unsure
		if loc.Reason != "" {
			v.reason("couldn't find the files: %s", loc.Reason)
		} else {
			v.reason("couldn't find the files")
		}
		return v
	}

	if haveAlbum && opt.Level != LevelIntegrity {
		sh := shape(loc, seconds, opt.ExpectAll, opt.Download)
		v.Shape = &sh
		parts = append(parts, sh.Status)
	} else if haveAlbum && v.Locate.NotFound > 0 && !opt.Download {
		parts = append(parts, Unsure)
		v.reason("%d track(s): file not found", v.Locate.NotFound)
	}

	if haveAlbum && opt.Level == LevelAll {
		var files []IdentityFile
		for _, l := range loc.Tracks {
			if l.Path == "" {
				continue
			}
			f := IdentityFile{Track: l.Track, Fingerprint: fps[l.Path], Seconds: seconds[l.Path]}
			if opt.Identity.TrustTags {
				f.TagRecID = ReadTags(fsys, l.Path).RecordingID
			}
			files = append(files, f)
		}
		var id IdentityResult
		if opt.AcoustID == nil {
			id = IdentityResult{Status: Unknown}
			id.note("identity not checked: no AcoustID key")
		} else {
			id = Identify(ctx, opt.AcoustID, files, album.Tracks, opt.Identity)
		}
		v.Identity = &id
		parts = append(parts, id.Status)
	}
	v.Score = score(loc, &v, opt)
	v.Result = worst(parts...)
	if v.Result == Pass && unverified == len(v.Files) && (v.Shape == nil || v.Shape.Status != Pass) && (v.Identity == nil || v.Identity.Status != Pass) {
		v.Result = Unsure
		v.reason("nothing could be verified")
	}
	v.BeforeTags = v.Result
	if haveAlbum && opt.RecordingTags && opt.Level != LevelIntegrity {
		var mb RecordingResolver
		if opt.MusicBrainz != nil {
			mb = opt.MusicBrainz // never a typed nil in the interface
		}
		tr := CheckAlbumRecordingTags(ctx, fsys, loc, *album, mb)
		v.Tags = &tr
		v.Result = worst(v.Result, tr.Status)
	}
	// advisory: other editions in the release group (cases 2 and 3 only:
	// the selected release clearly passed or clearly failed)
	if haveAlbum && opt.Siblings && opt.MusicBrainz != nil && v.Shape != nil && v.Result != Unsure && album.ReleaseMBID != "" {
		sf := siblingFiles(fsys, loc, seconds)
		sr := Siblings(ctx, opt.MusicBrainz, album.ReleaseMBID, album.ReleaseGroupMBID, sf, v.Result == Pass, opt.SiblingLimit)
		if v.Result == Fail || len(sr.Matches) > 0 || sr.Status == Unknown {
			v.Siblings = &sr
		}
	}
	return v
}

// siblingFiles is the located files as the sibling check sees them: the
// position from the file's tags when it has one, else the track's.
func siblingFiles(fsys fs.FS, loc LocateResult, seconds map[string]float64) []SiblingFile {
	var sf []SiblingFile
	for _, l := range loc.Tracks {
		if l.Path == "" {
			continue
		}
		tg := ReadTags(fsys, l.Path)
		f := SiblingFile{Disc: l.Track.Disc, Number: l.Track.Number, Title: tg.Title, Seconds: seconds[l.Path]}
		if !tg.Err && tg.Track > 0 {
			f.Disc, f.Number = max(tg.Disc, 1), tg.Track
		}
		sf = append(sf, f)
	}
	return sf
}

// PressingFit is another pressing of the album that the files fit.
type PressingFit struct {
	// ID is HolyArrs' id for the pressing (PUT /albums/{id} pressing_id).
	ID    int64   `json:"id,omitempty"`
	Label string  `json:"label"`
	MBID  string  `json:"mbid,omitempty"`
	Score float64 `json:"score"`
	// Status is set when the release is not official: its MusicBrainz
	// status ("bootleg", "promotion") or "no status". Such a pressing is
	// offered only when no official one fits.
	Status string `json:"status,omitempty"`
	// TaggedFiles of Files are tagged with this pressing's release id: set
	// when the tags named it, not the lengths.
	TaggedFiles int `json:"tagged_files,omitempty"`
	Files       int `json:"files,omitempty"`
}

// ShapeOnlyFail says the verdict fails on track count or lengths alone:
// every checked file decodes and identity did not fail. Those are the
// verdicts another pressing can explain (a remaster, another country's
// running order).
func (v Verdict) ShapeOnlyFail() bool {
	if v.Result != Fail || v.Shape == nil || v.Shape.Status != Fail {
		return false
	}
	if v.Identity != nil && v.Identity.Status == Fail {
		return false
	}
	for _, f := range v.Files {
		if f.Integrity == Fail {
			return false
		}
	}
	return true
}

// FitFiles is the verdict's located files for ScoreRelease, to score them
// against another pressing's tracks (the share of positions whose length
// fits within the shape tolerance and whose title, when both have one,
// folds equal). Tags are read once here, so score many pressings with one
// call.
func FitFiles(fsys fs.FS, loc LocateResult, v Verdict) []SiblingFile {
	seconds := map[string]float64{}
	for _, f := range v.Files {
		seconds[f.Path] = f.Seconds
	}
	return siblingFiles(fsys, loc, seconds)
}

// FailedFitFiles is FitFiles for the tracks whose length failed only: the
// files a pressing has to fit to explain a shape fail.
func FailedFitFiles(fsys fs.FS, loc LocateResult, v Verdict) []SiblingFile {
	if v.Shape == nil {
		return nil
	}
	failed := map[[2]int]bool{}
	for _, t := range v.Shape.Tracks {
		if t.Status == Fail {
			failed[[2]int{max(t.Disc, 1), t.Number}] = true
		}
	}
	var sub LocateResult
	for _, l := range loc.Tracks {
		if failed[[2]int{max(l.Track.Disc, 1), l.Track.Number}] {
			sub.Tracks = append(sub.Tracks, l)
		}
	}
	return FitFiles(fsys, sub, v)
}

// FitsEach says every file fits the track at its position in tracks (the
// length within the shape tolerance, the title folding equal when both
// have one): ScoreRelease's rule, all or nothing.
func FitsEach(files []SiblingFile, tracks []Track) bool {
	if len(files) == 0 {
		return false
	}
	for _, f := range files {
		if ScoreRelease([]SiblingFile{f}, tracks) == 0 {
			return false
		}
	}
	return true
}

// Unreadable counts the files that couldn't be read and returns the first
// one's read error.
func (v Verdict) Unreadable() (n int, why string) {
	for _, f := range v.Files {
		if f.Unreadable {
			if n == 0 && len(f.Reasons) > 0 {
				why = path.Base(f.Path) + ": " + f.Reasons[0]
			}
			n++
		}
	}
	return n, why
}

// AnyDamaged: some file really fails its own integrity check.
func (v Verdict) AnyDamaged() bool {
	for _, f := range v.Files {
		if f.Integrity == Fail {
			return true
		}
	}
	return false
}
