package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
)

// Fails an older checker gave for reasons this one clears (FLAC leftovers
// after the last frame, MP3 stacked ID3v2 tags; from 2, MP3 padding or a
// MusicMatch tag after the last frame) are re-checked once at
// start: their files are unchanged, so nothing else would. Everything
// else is left alone, and a verdict from this checker is never re-queued.
func TestRecheckOutdated(t *testing.T) {
	r := newRig(t, Config{})
	now := time.Now()
	d := r.st.Snapshot()
	d.Albums = map[int64]state.AlbumRecord{
		1: {Result: "fail", Why: "files: 6 of 6 files damaged, 01 - x.flac: damaged frame after 211.8s: frame.Frame.parseHeader: invalid sync-code", CheckedAt: now},
		2: {Result: "fail", Why: "files: 4 of 4 files damaged, 01 - y.mp3: 631 bytes of non-audio data before the first frame", CheckedAt: now},
		3: {Result: "fail", Why: "files: 1 of 9 files damaged, 01 - z.flac: damaged frame after 4.5s: frame.Frame.Parse: CRC-16 checksum mismatch", CheckedAt: now},
		4: {Result: "fail", Why: "files: 1 of 6 files damaged, 01 - x.flac: damaged frame after 21.0s: frame.Frame.parseHeader: invalid sync-code", CheckedAt: now, Checker: CheckerRev},
		5: {Result: "unsure", Why: "files: 1 of 2 files damaged, 01 - y.mp3: 30 bytes of non-audio data before the first frame", CheckedAt: now},
		6: {Result: "pass", CheckedAt: now},
		7: {Result: "fail", Why: "files: 12 of 12 files damaged, 01 - x.mp3: 712 bytes of non-audio data between frames", CheckedAt: now, Checker: 1},
		8: {Result: "fail", Why: "files: 1 of 7 files damaged, 03 - y.mp3: 705 bytes of non-audio data between frames", CheckedAt: now, Checker: CheckerRev},
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, state.FileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.open()
	n, err := r.a.RecheckOutdated()
	if err != nil || n != 3 {
		t.Fatalf("queued %d (%v), want 3", n, err)
	}
	var got []int64
	for _, j := range r.st.Snapshot().Queue {
		if !j.Force {
			t.Errorf("album %d queued without force", j.AlbumID)
		}
		got = append(got, j.AlbumID)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int64{1, 2, 7}) {
		t.Fatalf("queued %v, want [1 2 7]", got)
	}
	// a second start while they are still queued doesn't add more
	if _, err := r.a.RecheckOutdated(); err != nil || len(r.st.Snapshot().Queue) != 3 {
		t.Errorf("second call: queue %d (%v), want 3", len(r.st.Snapshot().Queue), err)
	}
}
