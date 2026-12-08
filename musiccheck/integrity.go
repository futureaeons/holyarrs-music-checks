package musiccheck

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"
)

// FileResult is the integrity outcome for one audio file.
type FileResult struct {
	Path      string `json:"path"`
	Format    string `json:"format"`
	Integrity Status `json:"integrity"` // pass | fail | unknown
	// Unreadable: the file couldn't be read (permission, disk or mount
	// error), so nothing is known about it. Integrity is unknown, never fail.
	Unreadable bool    `json:"unreadable,omitempty"`
	Decoded    bool    `json:"decoded"` // audio was decoded end to end (not container-only)
	Seconds    float64 `json:"seconds"` // measured duration, 0 if unknown
	Size       int64   `json:"size"`
	ElapsedMS  int64   `json:"elapsed_ms"`
	findings

	// Fingerprint is the compressed Chromaprint fingerprint of the first
	// FileOptions.FingerprintSeconds, when one was asked for and the format
	// decodes. Kept out of JSON output: it is a few KiB per track.
	Fingerprint string `json:"-"`
}

// unreadable marks the file as one that couldn't be read: integrity
// unknown, the read error the only reason. Whatever the decoder made of the
// bytes it did get is dropped, it is not evidence about the file.
func (r *FileResult) unreadable(err error) {
	r.Integrity, r.Unreadable, r.Decoded = Unknown, true, false
	r.Seconds, r.Fingerprint = 0, ""
	r.findings = findings{}
	r.reason("can't read file: %v", err)
}

// readTracker wraps an open file and keeps the first read error that is not
// the end of the file. Decoders report such an error as a damaged frame or
// box; this is how CheckFile tells a bad disk or mount from a bad file.
type readTracker struct {
	file
	err error
}

func (t *readTracker) note(err error) {
	if err != nil && t.err == nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.err = err
	}
}

func (t *readTracker) Read(p []byte) (int, error) {
	n, err := t.file.Read(p)
	t.note(err)
	return n, err
}

func (t *readTracker) ReadAt(p []byte, off int64) (int, error) {
	n, err := t.file.ReadAt(p, off)
	if off >= 0 { // a negative offset comes from a bad header, not the disk
		t.note(err)
	}
	return n, err
}

func (r *FileResult) fail(format string, a ...any) {
	r.Integrity = Fail
	r.reason(format, a...)
}

// FileOptions tunes CheckFile.
type FileOptions struct {
	// MinBytes: smaller files fail as "tiny". 0 means DefaultMinBytes.
	MinBytes int64
	// FingerprintSeconds > 0 fingerprints that much audio during the decode
	// pass (no second decode). 0 means no fingerprint.
	FingerprintSeconds int
}

// DefaultMinBytes is the size below which an audio file is called tiny.
const DefaultMinBytes = 16 * 1024

// AudioExt lists the extensions treated as audio files.
var AudioExt = map[string]bool{
	".flac": true, ".mp3": true, ".m4a": true, ".mp4": true, ".ogg": true, ".oga": true,
	".opus": true, ".wav": true, ".aiff": true, ".aif": true, ".wv": true, ".ape": true,
	".alac": true, ".aac": true, ".wma": true, ".dsf": true,
}

// IsAudio reports whether name has an audio extension.
func IsAudio(name string) bool { return AudioExt[strings.ToLower(path.Ext(name))] }

// file is what the format checkers need from an open file.
type file interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

// CheckFile runs the integrity check for one file of fsys. It never panics:
// a decoder panic is reported as a fail.
func CheckFile(fsys fs.FS, name string, opt FileOptions) (r FileResult) {
	start := time.Now()
	r = FileResult{Path: name, Integrity: Pass}
	var tr *readTracker
	defer func() {
		if p := recover(); p != nil {
			r.fail("decoder crashed: %v", p)
			r.Decoded = false
		}
		if tr != nil && tr.err != nil {
			r.unreadable(tr.err)
		}
		r.ElapsedMS = time.Since(start).Milliseconds()
	}()
	r.Format = strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))

	st, err := fs.Stat(fsys, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.fail("can't read file: %v", err)
		} else {
			r.unreadable(err)
		}
		return r
	}
	r.Size = st.Size()
	min := opt.MinBytes
	if min == 0 {
		min = DefaultMinBytes
	}
	if r.Size == 0 {
		r.fail("empty file (0 bytes)")
		return r
	}
	if r.Size < min {
		r.fail("tiny file: %d bytes", r.Size)
	}

	f, err := fsys.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.fail("can't open file: %v", err)
		} else {
			r.unreadable(err)
		}
		return r
	}
	defer f.Close()
	rf, ok := f.(file)
	if !ok {
		r.fail("filesystem can't seek this file")
		return r
	}
	tr = &readTracker{file: rf}
	var ff file = tr

	var fp *Fingerprinter
	if opt.FingerprintSeconds > 0 {
		fp = NewFingerprinter(opt.FingerprintSeconds)
	}
	var sink PCMSink
	if fp != nil {
		sink = fp
	}

	switch r.Format {
	case "flac":
		checkFLAC(ff, &r, sink)
	case "mp3":
		checkMP3(ff, r.Size, &r, sink)
	case "opus":
		checkOpus(ff, r.Size, &r)
	case "ogg", "oga":
		// .ogg can hold Opus (or FLAC, Speex) as well as Vorbis
		switch c := sniffOggCodec(ff); c {
		case "opus":
			r.Format += "/opus"
			checkOpus(ff, r.Size, &r)
		case "vorbis", "":
			checkOgg(ff, r.Size, &r, sink)
		default:
			if r.Integrity == Pass {
				r.Integrity = Unknown
			}
			r.note("Ogg %s: no pure-Go check, not verified", c)
		}
	case "m4a", "mp4", "alac", "aac":
		checkMP4(ff, r.Size, &r)
	case "wav":
		checkWAV(ff, r.Size, &r, sink)
	default:
		if r.Integrity == Pass {
			r.Integrity = Unknown
		}
		r.note("no pure-Go check for .%s: not verified", r.Format)
	}

	if fp != nil && r.Decoded && r.Integrity != Fail {
		if s, err := fp.Result(); err == nil {
			r.Fingerprint = s
		} else {
			r.note("fingerprint: %v", err)
		}
	}
	return r
}

// bufSeeker is a buffered io.ReadSeeker over a section of a file, so
// decoders that make small reads don't turn into one syscall (or one NFS
// round trip) per read, while still being able to seek.
type bufSeeker struct {
	s   *io.SectionReader
	b   *bufio.Reader
	pos int64 // logical position of the next byte Read returns
}

func newBufSeeker(r io.ReaderAt, off, n int64) *bufSeeker {
	s := io.NewSectionReader(r, off, n)
	return &bufSeeker{s: s, b: bufio.NewReaderSize(s, 64<<10)}
}

func (b *bufSeeker) Read(p []byte) (int, error) {
	n, err := b.b.Read(p)
	b.pos += int64(n)
	return n, err
}

func (b *bufSeeker) Seek(off int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = off
	case io.SeekCurrent:
		abs = b.pos + off
	case io.SeekEnd:
		abs = b.s.Size() + off
	default:
		return 0, fmt.Errorf("bad whence %d", whence)
	}
	if abs < 0 {
		return 0, fmt.Errorf("negative position %d", abs)
	}
	// forward within the buffer: just discard
	if d := abs - b.pos; d >= 0 && d <= int64(b.b.Buffered()) {
		_, _ = b.b.Discard(int(d))
		b.pos = abs
		return abs, nil
	}
	if _, err := b.s.Seek(abs, io.SeekStart); err != nil {
		return 0, err
	}
	b.b.Reset(b.s)
	b.pos = abs
	return abs, nil
}
