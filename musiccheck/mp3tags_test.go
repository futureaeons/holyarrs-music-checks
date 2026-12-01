package musiccheck

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// Real-library MP3 layouts the corpus run turned up (PLAN §7.1), built from
// the golden clean.mp3 so no library audio is needed.

func goldenMP3(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/golden/clean.mp3")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func id3v1() []byte {
	b := make([]byte, 128)
	copy(b, "TAG")
	copy(b[3:], "title")
	return b
}

func lyrics3v2() []byte {
	body := "LYRICSBEGIN" + "IND0000210" + "LYR00005hello"
	return []byte(body + fmt.Sprintf("%06d", len(body)) + "LYRICS200")
}

func check1(t *testing.T, data []byte) FileResult {
	t.Helper()
	return CheckFile(fstest.MapFS{"x.mp3": {Data: data}}, "x.mp3", FileOptions{})
}

func joined(r FileResult) string {
	return strings.Join(r.Reasons, "; ") + " | " + strings.Join(r.Notes, "; ")
}

func TestMP3TrailingTags(t *testing.T) {
	clean := goldenMP3(t)
	apev2 := func() []byte { // footer-only APEv2 tag with one empty item area
		b := make([]byte, 32)
		copy(b, "APETAGEX")
		b[8] = 0xD0 // version 2000
		b[9] = 0x07
		b[12] = 32 // tag size: footer only
		return b
	}
	cases := map[string][]byte{
		"lyrics3v2+id3v1":       append(append(append([]byte{}, clean...), lyrics3v2()...), id3v1()...),
		"lyrics3v1+id3v1":       append(append(append([]byte{}, clean...), []byte("LYRICSBEGINla la laLYRICSEND")...), id3v1()...),
		"apev2+lyrics3v2+id3v1": append(append(append(append([]byte{}, clean...), apev2()...), lyrics3v2()...), id3v1()...),
	}
	for name, data := range cases {
		r := check1(t, data)
		if r.Integrity != Pass {
			t.Errorf("%s: %s, want pass (%s)", name, r.Integrity, joined(r))
		}
		if !strings.Contains(joined(r), "trailing tags") {
			t.Errorf("%s: trailing tags not noted (%s)", name, joined(r))
		}
	}
	// junk that only looks like a tag is still junk
	fake := append(append([]byte{}, clean...), []byte("xxxxxxxxxxxxxxxxxxxx000030LYRICS200")...)
	if r := check1(t, fake); r.Integrity != Fail {
		t.Errorf("fake Lyrics3 footer: %s, want fail", r.Integrity)
	}
}

func TestMP3OrphanedInfoFrame(t *testing.T) {
	clean := goldenMP3(t)
	start, _, _ := mp3Bounds(bytes.NewReader(clean), int64(len(clean)))
	i := int(start)
	for i+1 < len(clean) && !(clean[i] == 0xFF && clean[i+1]&0xE0 == 0xE0) {
		i++
	}
	h, ok := parseMP3Header(clean[i:])
	if !ok || !bytes.Contains(clean[i:i+h.size], []byte("Info")) && !bytes.Contains(clean[i:i+h.size], []byte("Xing")) {
		t.Fatal("golden clean.mp3 should start with a Xing/Info frame")
	}
	orphan := append([]byte{}, clean...)
	copy(orphan[i:], []byte{0, 0, 0, 0}) // a tag writer padded over the frame header
	r := check1(t, orphan)
	if r.Integrity != Pass || !strings.Contains(joined(r), "orphaned Xing/Info") {
		t.Errorf("orphaned Info frame: %s (%s), want pass with a note", r.Integrity, joined(r))
	}
	// non-VBR junk before the first frame still fails
	junk := append([]byte{}, clean[:i]...)
	junk = append(junk, bytes.Repeat([]byte{0x55}, 300)...)
	junk = append(junk, clean[i:]...)
	if r := check1(t, junk); r.Integrity != Fail {
		t.Errorf("junk before the first frame: %s, want fail", r.Integrity)
	}
}

func TestMP3CutLastFrameBeforeTag(t *testing.T) {
	clean := goldenMP3(t)
	// a last frame cut short before an intact ID3v1: a rip artefact
	// (< 1 frame lost), so a note, and the file still counts as decoded
	cut := append(append([]byte{}, clean[:len(clean)-100]...), id3v1()...)
	r := check1(t, cut)
	if r.Integrity != Pass || !r.Decoded || !strings.Contains(joined(r), "before the ID3v1 tag") {
		t.Errorf("cut frame before ID3v1: %s decoded=%v (%s), want pass+decoded with a note naming the tag", r.Integrity, r.Decoded, joined(r))
	}
	// the same cut with no tag after it is a truncated file: still a fail
	if r := check1(t, clean[:len(clean)-100]); r.Integrity != Fail || r.Decoded {
		t.Errorf("bare truncation: %s decoded=%v (%s), want fail", r.Integrity, r.Decoded, joined(r))
	}
}
