package musiccheck

import (
	"io/fs"
	"path"
)

// LocateLinked places each track on the file HolyArrs linked to it, when
// HolyArrs said where that is (Track.Linked: the slot's plugin_file, given
// to a plugin for files inside its granted folders from 1.3.18). That is
// the file in the Library, so it is checked even where names and tags
// would point elsewhere. Tracks with no usable link (a file outside this
// folder, or gone since HolyArrs looked) are located as Locate does inside
// the album folder.
//
// The album folder is the one holding most linked files, a disc subfolder
// ("CD2") counting as its parent. ok is false when no linked file is
// there: the caller then uses Locate.
func LocateLinked(fsys fs.FS, tracks []Track) (LocateResult, bool) {
	linked := make([]*cand, len(tracks))
	dirs := map[string]int{}
	for i, t := range tracks {
		if t.Linked == "" || !fs.ValidPath(t.Linked) {
			continue
		}
		info, err := fs.Stat(fsys, t.Linked)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		linked[i] = &cand{path: t.Linked, size: info.Size()}
		dirs[albumDirOf(t.Linked)]++
	}
	if len(dirs) == 0 {
		return LocateResult{}, false
	}
	albumDir, top := "", 0
	for d, n := range dirs {
		if n > top || (n == top && d < albumDir) {
			albumDir, top = d, n
		}
	}
	res := LocateResult{AlbumDir: albumDir, ArtistDir: path.Dir(albumDir)}
	files, err := walkAudioErr(fsys, albumDir)
	if err != nil {
		res.ReadErr = "album folder could not be read: " + err.Error()
	}
	// the walked file and the linked one must be the same candidate, so a
	// linked file is never also matched to another track
	walked := map[string]*cand{}
	for _, c := range files {
		walked[c.path] = c
	}
	readTags := tagReader(fsys)
	used := map[*cand]bool{}
	res.Tracks = make([]Located, len(tracks))
	var rest []Track
	var restAt []int
	for i, t := range tracks {
		c := linked[i]
		if c == nil {
			rest, restAt = append(rest, t), append(restAt, i)
			continue
		}
		if w, ok := walked[c.path]; ok {
			c = w
		}
		l := Located{Track: t, Path: c.path, By: ByLinked}
		if used[c] {
			l.Note = "HolyArrs linked the same file to another track"
		}
		used[c] = true
		// the file says it is another song ("Scum (Frenetic Mix)" linked
		// to "Scum"): kept, so a wrong length can say what the file is
		if ft := readTags(c); !ft.Err && ft.Title != "" && t.Name != "" && titleKey(ft.Title) != titleKey(t.Name) {
			l.Tagged = ft.Title
		}
		res.Tracks[i] = l
	}
	if len(rest) > 0 {
		for k, l := range matchTracks(files, albumDir, rest, used, readTags) {
			res.Tracks[restAt[k]] = l
		}
	}
	res.AlbumFiles = countIn(files, albumDir)
	res.ReleaseIDs = releaseIDs(files, albumDir, readTags)
	return res, true
}

// albumDirOf is the album folder of a file: its folder, or the one above
// when that is a disc subfolder ("CD2", "Disc 1").
func albumDirOf(p string) string {
	d := path.Dir(p)
	if up := path.Dir(d); d != "." && up != "." && discDirRE.MatchString(Fold(path.Base(d))) {
		return up
	}
	return d
}
