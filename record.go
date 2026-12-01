package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

// Event recording, for building test fixtures from a real install: while a
// file named recordMarker exists in the data folder, every stdin line is
// appended as it arrived to recordFile, up to recordMax bytes. No setting
// and no manifest change: the owner (or a developer) creates or deletes the
// marker, and it is looked at on every line, so it takes effect at once.
//
// Lines hold library names and ids, never a key or token (those only reach
// the plugin through its environment). The file stays in the plugin's own
// data folder, readable by the owner only.
const (
	recordMarker = "record-events"
	recordFile   = "events.jsonl"
	recordMax    = 2 << 20
)

type recorder struct {
	dir string
	max int64
	log *slog.Logger

	mu   sync.Mutex
	full bool
}

func newRecorder(dir string, log *slog.Logger) *recorder {
	return &recorder{dir: dir, max: recordMax, log: log}
}

// on says whether recording is turned on now.
func (r *recorder) on() bool {
	_, err := os.Stat(filepath.Join(r.dir, recordMarker))
	return err == nil
}

// record appends one line (a newline is added when missing). Errors are
// logged once per state change and never stop the intake.
func (r *recorder) record(line []byte) {
	if !r.on() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := filepath.Join(r.dir, recordFile)
	size := int64(0)
	if fi, err := os.Stat(p); err == nil {
		size = fi.Size()
	}
	n := int64(len(line))
	if !bytes.HasSuffix(line, []byte("\n")) {
		n++
	}
	if size+n > r.max {
		if !r.full {
			r.full = true
			r.log.Warn("event recording is full; delete events.jsonl to record more", "max_bytes", r.max)
		}
		return
	}
	r.full = false
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		r.log.Warn("event recording: could not open the file", "err", err)
		return
	}
	defer f.Close()
	if !bytes.HasSuffix(line, []byte("\n")) {
		line = append(append([]byte(nil), line...), '\n')
	}
	if _, err := f.Write(line); err != nil {
		r.log.Warn("event recording: could not write", "err", err)
	}
}
