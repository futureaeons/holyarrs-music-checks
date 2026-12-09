package musiccheck

import (
	"bytes"
	"math/rand"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func goldenFLAC(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/golden/clean.flac")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Seen on whole albums in a Lidarr library: every file decodes to its
// last STREAMINFO sample and then carries leftover bytes, often a stale
// copy of frames from a few KB earlier (an in-place tag rewrite that didn't
// cut the file). The audio is complete and its MD5 matches: a note, not
// damage. ffmpeg reports a decode error on the leftovers.
func TestFLACDataAfterLastFrame(t *testing.T) {
	clean := goldenFLAC(t)
	stale := append(append([]byte{}, clean...), clean[len(clean)/2:len(clean)/2+3000]...)
	junk := make([]byte, 500)
	rand.New(rand.NewSource(7)).Read(junk)
	for name, data := range map[string][]byte{
		"stale frames": stale,
		"random bytes": append(append([]byte{}, clean...), junk...),
	} {
		r := CheckFile(fstest.MapFS{"x.flac": {Data: data}}, "x.flac", FileOptions{})
		if r.Integrity != Pass || !r.Decoded {
			t.Errorf("%s: %s decoded=%t, want pass (%s)", name, r.Integrity, r.Decoded, joined(r))
		}
		if !strings.Contains(joined(r), "leftover data after the last frame") {
			t.Errorf("%s: leftovers not noted (%s)", name, joined(r))
		}
	}
	// the leftover count is the bytes after the last frame
	if r := CheckFile(fstest.MapFS{"x.flac": {Data: stale}}, "x.flac", FileOptions{}); !strings.Contains(joined(r), "3000 bytes of leftover") {
		t.Errorf("leftover size: %s", joined(r))
	}
	// 64 KiB after the end (golden tail64k.flac) is more than leftovers
	// the same leftovers after a file cut short are still damage
	cut := append(append([]byte{}, clean[:len(clean)-400]...), clean[len(clean)/2:len(clean)/2+3000]...)
	if r := CheckFile(fstest.MapFS{"x.flac": {Data: cut}}, "x.flac", FileOptions{}); r.Integrity != Fail {
		t.Errorf("cut short then leftovers: %s, want fail (%s)", r.Integrity, joined(r))
	}
	// and so is a damaged frame in the middle, even with all the length there
	mid := append([]byte{}, clean...)
	copy(mid[len(mid)/2:], bytes.Repeat([]byte{0x55}, 200))
	if r := CheckFile(fstest.MapFS{"x.flac": {Data: mid}}, "x.flac", FileOptions{}); r.Integrity != Fail {
		t.Errorf("damaged middle: %s, want fail (%s)", r.Integrity, joined(r))
	}
}
