package gate

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"time"
)

// listFS shows only the files HolyArrs listed for one download, and the
// folders above them, from base (a granted download folder). Downloads
// often share one folder (a torrent client's save path), so walking the
// real folder would find other downloads' files: Locate must only ever
// see this download's.
type listFS struct {
	base  fs.FS
	files map[string]bool
	dirs  map[string][]string // folder -> its children's names, sorted
}

func newListFS(base fs.FS, paths []string) *listFS {
	l := &listFS{base: base, files: map[string]bool{}, dirs: map[string][]string{".": nil}}
	for _, p := range paths {
		p = path.Clean(p)
		if !fs.ValidPath(p) || p == "." || l.files[p] {
			continue
		}
		l.files[p] = true
		for child, d := p, path.Dir(p); ; child, d = d, path.Dir(d) {
			name := path.Base(child)
			if !slices.Contains(l.dirs[d], name) {
				l.dirs[d] = append(l.dirs[d], name)
				slices.Sort(l.dirs[d])
			}
			if d == "." {
				break
			}
		}
	}
	return l
}

func (l *listFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if l.files[name] {
		return l.base.Open(name)
	}
	if _, ok := l.dirs[name]; ok {
		return &listDir{name: name}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (l *listFS) Stat(name string) (fs.FileInfo, error) {
	if l.files[name] {
		return fs.Stat(l.base, name)
	}
	if _, ok := l.dirs[name]; ok {
		return dirInfo(path.Base(name)), nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

func (l *listFS) ReadDir(name string) ([]fs.DirEntry, error) {
	kids, ok := l.dirs[name]
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	var out []fs.DirEntry
	for _, k := range kids {
		full := path.Join(name, k)
		if l.files[full] {
			info, err := fs.Stat(l.base, full)
			if err != nil {
				continue // gone since HolyArrs listed it
			}
			out = append(out, fs.FileInfoToDirEntry(info))
			continue
		}
		out = append(out, fs.FileInfoToDirEntry(dirInfo(k)))
	}
	return out, nil
}

// listDir is a folder of a listFS; its entries come from listFS.ReadDir.
type listDir struct{ name string }

func (d *listDir) Stat() (fs.FileInfo, error) { return dirInfo(path.Base(d.name)), nil }
func (d *listDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: errors.New("is a directory")}
}
func (d *listDir) Close() error { return nil }

type dirInfo string

func (d dirInfo) Name() string       { return string(d) }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (d dirInfo) ModTime() time.Time { return time.Time{} }
func (d dirInfo) IsDir() bool        { return true }
func (d dirInfo) Sys() any           { return nil }
