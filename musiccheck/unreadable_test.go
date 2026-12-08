package musiccheck

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"
)

// flakyFS serves files but every read at or past byte limit fails with err
// (a disk or mount error part way through); open, when set, fails the open.
type flakyFS struct {
	fstest.MapFS
	limit int64
	err   error
	open  error
}

type flakyFile struct {
	fs.File
	fsys *flakyFS
	pos  int64
}

func (f flakyFS) Open(name string) (fs.File, error) {
	if f.open != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: f.open}
	}
	h, err := f.MapFS.Open(name)
	if err != nil {
		return nil, err
	}
	return &flakyFile{File: h, fsys: &f}, nil
}

func (f *flakyFile) Read(p []byte) (int, error) {
	if f.pos >= f.fsys.limit {
		return 0, f.fsys.err
	}
	if rest := f.fsys.limit - f.pos; int64(len(p)) > rest {
		p = p[:rest]
	}
	n, err := f.File.(interface{ Read([]byte) (int, error) }).Read(p)
	f.pos += int64(n)
	return n, err
}

func (f *flakyFile) ReadAt(p []byte, off int64) (int, error) {
	if off >= f.fsys.limit {
		return 0, f.fsys.err
	}
	if rest := f.fsys.limit - off; int64(len(p)) > rest {
		n, _ := f.File.(interface {
			ReadAt([]byte, int64) (int, error)
		}).ReadAt(p[:rest], off)
		return n, f.fsys.err
	}
	return f.File.(interface {
		ReadAt([]byte, int64) (int, error)
	}).ReadAt(p, off)
}

func (f *flakyFile) Seek(off int64, whence int) (int64, error) {
	n, err := f.File.(interface {
		Seek(int64, int) (int64, error)
	}).Seek(off, whence)
	f.pos = n
	return n, err
}

func wantUnreadable(t *testing.T, name string, r FileResult) {
	t.Helper()
	if !r.Unreadable || r.Integrity != Unknown || r.Decoded || r.Fingerprint != "" || len(r.Reasons) != 1 || len(r.Notes) != 0 {
		t.Errorf("%s: %+v", name, r)
	}
}

// A read error part way through a file is not a damaged file, whatever the
// decoder makes of the bytes it got: integrity unknown, the error the only
// reason. Six formats, the error at several depths.
func TestReadErrorIsNotDamage(t *testing.T) {
	boom := errors.New("input/output error")
	for _, name := range []string{"clean.flac", "clean.mp3", "clean.ogg", "clean.opus", "clean.m4a", "clean.frag.m4a"} {
		b, err := os.ReadFile("../testdata/golden/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, quarters := range []int64{1, 2, 3} {
			lim := int64(len(b)) * quarters / 4
			fsys := flakyFS{MapFS: fstest.MapFS{name: {Data: b}}, limit: lim, err: boom}
			r := CheckFile(fsys, name, FileOptions{FingerprintSeconds: 20})
			wantUnreadable(t, name, r)
		}
	}
}

// A file HolyArrs listed but we may not open is unreadable, not damaged; a
// file that is gone still fails.
func TestRefusedOpenIsUnreadable(t *testing.T) {
	b, _ := os.ReadFile("../testdata/golden/clean.flac")
	m := fstest.MapFS{"a.flac": {Data: b}}
	wantUnreadable(t, "a.flac", CheckFile(flakyFS{MapFS: m, open: fs.ErrPermission}, "a.flac", FileOptions{}))
	r := CheckFile(m, "gone.flac", FileOptions{})
	if r.Unreadable || r.Integrity != Fail {
		t.Errorf("gone file: %+v", r)
	}
}

// An album with an unreadable file is unsure, never a fail, and says so.
func TestUnreadableFileMakesAlbumUnsure(t *testing.T) {
	b, _ := os.ReadFile("../testdata/golden/clean.flac")
	m := fstest.MapFS{"A/01.flac": {Data: b}, "A/02.flac": {Data: b}}
	fsys := flakyFS{MapFS: m, limit: int64(len(b)) / 2, err: errors.New("input/output error")}
	v := CheckAlbum(t.Context(), fsys, LocateResult{AlbumDir: "A", AlbumFiles: 2}, nil, Options{Level: LevelIntegrity})
	if v.Result != Unsure {
		t.Fatalf("%s %v", v.Result, v.Reasons)
	}
	if n, why := v.Unreadable(); n != 2 || why == "" || v.AnyDamaged() {
		t.Fatalf("%d %q", n, why)
	}
}

// A WAV header can claim any sample rate; the fingerprinter must refuse
// one no audio has instead of sizing its buffers from it.
func TestAbsurdSampleRateIsRefused(t *testing.T) {
	b := mkWAV(8000, 1, 16, 1, 1, false)
	b[24], b[25], b[26], b[27] = 0x00, 0x5E, 0x0B, 0xFA // 4.2 GHz
	r := checkWAVBytes(t, b, 10)
	if r.Fingerprint != "" {
		t.Fatalf("fingerprinted: %+v", r)
	}
	var fp Fingerprinter
	if err := fp.Start(MaxSampleRate+1, 2); err == nil {
		t.Fatal("rate over the cap accepted")
	}
	if err := fp.Start(MaxSampleRate, 2); err != nil {
		t.Fatal(err)
	}
}
