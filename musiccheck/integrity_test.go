package musiccheck

import (
	"os"
	"strings"
	"testing"
)

// golden is the corpus made by testdata/gen.py.
var golden = os.DirFS("../testdata/golden")

// TestGoldenIntegrity pins the verdict for every crafted case. The misses
// are the documented ones (PLAN §4.1): MP3 has no check that catches one
// flipped byte without frame CRCs, and M4A is container-only, so damage
// inside the samples passes.
func TestGoldenIntegrity(t *testing.T) {
	want := map[string]Status{
		"clean.flac": Pass, "trunc50.flac": Fail, "trunc05.flac": Fail, "rand3x64.flac": Fail,
		"flip1.flac": Fail, "tail64k.flac": Fail, "zero.flac": Fail,

		"clean.mp3": Pass, "trunc50.mp3": Fail, "trunc05.mp3": Fail, "rand3x64.mp3": Fail,
		"flip1.mp3":   Pass, // documented miss
		"tail64k.mp3": Fail, "zero.mp3": Fail,
		"preview30.mp3":    Pass, // integrity is fine; shape catches previews
		"clean.mpeg25.mp3": Pass, // frames only, go-mp3 can't decode MPEG-2.5

		"clean.ogg": Pass, "trunc50.ogg": Fail, "trunc05.ogg": Fail, "rand3x64.ogg": Fail,
		"flip1.ogg": Fail, "tail64k.ogg": Fail, "zero.ogg": Fail,

		"clean.m4a": Pass, "trunc50.m4a": Fail, "trunc05.m4a": Fail,
		"rand3x64.m4a": Pass, "flip1.m4a": Pass, // documented misses: container only
		"tail64k.m4a": Fail, "zero.m4a": Fail,

		"clean.frag.m4a": Pass, "trunc50.frag.m4a": Fail, "trunc05.frag.m4a": Fail,
		"rand3x64.frag.m4a": Pass, "flip1.frag.m4a": Pass, // documented misses
		"tail64k.frag.m4a": Fail, "zero.frag.m4a": Fail,
		"dropfrag.frag.m4a": Fail, // tfdt continuity

		"clean.alac.m4a": Pass,

		// Opus: container only (pages, packet framing, granules), not decoded
		"clean.opus": Pass, "trunc50.opus": Fail, "trunc05.opus": Fail, "rand3x64.opus": Fail,
		"flip1.opus": Fail, "tail64k.opus": Fail, "zero.opus": Fail,
		"droppage.opus":  Fail, // sequence gap
		"dropeos.opus":   Fail, // no end-of-stream page
		"clean.opus.ogg": Pass, // Opus under a .ogg name
	}
	ents, err := os.ReadDir("../testdata/golden")
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != len(want) {
		t.Errorf("corpus has %d files, table has %d: regenerate or update the table", len(ents), len(want))
	}
	for _, e := range ents {
		w, ok := want[e.Name()]
		if !ok {
			t.Errorf("%s: not in the table", e.Name())
			continue
		}
		r := CheckFile(golden, e.Name(), FileOptions{})
		if r.Integrity != w {
			t.Errorf("%s: %s, want %s (reasons %v, notes %v)", e.Name(), r.Integrity, w, r.Reasons, r.Notes)
		}
		if w == Fail && len(r.Reasons) == 0 {
			t.Errorf("%s: fail without a reason", e.Name())
		}
	}
}

func TestGoldenDetails(t *testing.T) {
	r := CheckFile(golden, "dropfrag.frag.m4a", FileOptions{})
	if !strings.Contains(strings.Join(r.Reasons, ";"), "gap") {
		t.Errorf("dropped fragment should report a gap: %v", r.Reasons)
	}
	for _, n := range []string{"clean.flac", "clean.mp3", "clean.ogg"} {
		r := CheckFile(golden, n, FileOptions{})
		if !r.Decoded || r.Seconds < 7.9 || r.Seconds > 8.2 {
			t.Errorf("%s: decoded=%v seconds=%.2f", n, r.Decoded, r.Seconds)
		}
	}
	for _, n := range []string{"clean.m4a", "clean.frag.m4a", "clean.alac.m4a"} {
		r := CheckFile(golden, n, FileOptions{})
		if r.Decoded || r.Seconds < 7.9 || r.Seconds > 8.2 {
			t.Errorf("%s: decoded=%v seconds=%.2f (container only)", n, r.Decoded, r.Seconds)
		}
	}
	for _, n := range []string{"clean.opus", "clean.opus.ogg"} {
		r := CheckFile(golden, n, FileOptions{})
		if r.Decoded || r.Seconds < 7.9 || r.Seconds > 8.1 {
			t.Errorf("%s: decoded=%v seconds=%.3f (container only, granule length)", n, r.Decoded, r.Seconds)
		}
	}
	if r := CheckFile(golden, "clean.opus.ogg", FileOptions{}); r.Format != "ogg/opus" {
		t.Errorf("opus in .ogg not sniffed: %s", r.Format)
	}
	// each Opus case fails for its own reason, not only the size floor
	for n, want := range map[string]string{
		"trunc50.opus": "truncated", "trunc05.opus": "truncated", "rand3x64.opus": "CRC",
		"flip1.opus": "CRC", "tail64k.opus": "junk after the end", "droppage.opus": "pages missing",
		"dropeos.opus": "no end-of-stream",
	} {
		r := CheckFile(golden, n, FileOptions{})
		if !strings.Contains(strings.Join(r.Reasons, ";"), want) {
			t.Errorf("%s: want a reason with %q, got %v", n, want, r.Reasons)
		}
	}
	if r := CheckFile(golden, "clean.frag.m4a", FileOptions{}); !strings.Contains(r.Format, "fragmented") {
		t.Errorf("fragmented not detected: %s", r.Format)
	}
	if r := CheckFile(golden, "clean.flac", FileOptions{MinBytes: 1 << 20}); r.Integrity != Fail {
		t.Errorf("MinBytes not applied: %s", r.Integrity)
	}
	if r := CheckFile(golden, "nope.flac", FileOptions{}); r.Integrity != Fail {
		t.Errorf("missing file: %s", r.Integrity)
	}
}

func TestFingerprint(t *testing.T) {
	fps := map[string]string{}
	for _, n := range []string{"clean.flac", "clean.mp3", "clean.ogg"} {
		r := CheckFile(golden, n, FileOptions{FingerprintSeconds: FingerprintSeconds})
		if r.Fingerprint == "" {
			t.Fatalf("%s: no fingerprint (%v %v)", n, r.Reasons, r.Notes)
		}
		fps[n] = r.Fingerprint
	}
	// same audio through three codecs: fingerprints close, not equal
	for _, n := range []string{"clean.mp3", "clean.ogg"} {
		ber, err := FingerprintBER(fps["clean.flac"], fps[n])
		if err != nil || ber > 0.15 {
			t.Errorf("flac vs %s: BER %.3f err %v", n, ber, err)
		}
	}
	// no fingerprint for a damaged file or a container-only format
	if r := CheckFile(golden, "trunc50.flac", FileOptions{FingerprintSeconds: 120}); r.Fingerprint != "" {
		t.Error("damaged file got a fingerprint")
	}
	for _, n := range []string{"clean.m4a", "clean.opus"} {
		if r := CheckFile(golden, n, FileOptions{FingerprintSeconds: 120}); r.Fingerprint != "" {
			t.Errorf("%s got a fingerprint (container only)", n)
		}
	}
}
