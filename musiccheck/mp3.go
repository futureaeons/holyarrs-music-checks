package musiccheck

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/hajimehoshi/go-mp3"
)

// MPEG audio Layer III frame headers.
var mp3Bitrates = [2][16]int{ // kbps; [0] MPEG-1, [1] MPEG-2/2.5
	{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, -1},
	{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, -1},
}
var mp3Rates = [4][3]int{{11025, 12000, 8000}, {0, 0, 0}, {22050, 24000, 16000}, {44100, 48000, 32000}} // by version bits

type mp3Header struct {
	version, rate, bitrate, channels, size, samples int
	crc                                             bool // protection bit 0: a CRC follows the header
}

func parseMP3Header(b []byte) (h mp3Header, ok bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return h, false
	}
	ver := int(b[1]>>3) & 3
	layer := int(b[1]>>1) & 3
	if ver == 1 || layer != 1 { // reserved version, or not Layer III
		return h, false
	}
	bi, si := int(b[2]>>4), int(b[2]>>2)&3
	if bi == 0 || bi == 15 || si == 3 { // free format, bad bitrate, reserved rate
		return h, false
	}
	h.version = ver
	h.crc = b[1]&1 == 0
	tab := 1
	h.samples = 576
	if ver == 3 {
		tab, h.samples = 0, 1152
	}
	h.bitrate = mp3Bitrates[tab][bi] * 1000
	h.rate = mp3Rates[ver][si]
	h.channels = 2
	if b[3]>>6 == 3 {
		h.channels = 1
	}
	h.size = h.samples/8*h.bitrate/h.rate + int(b[2]>>1)&1
	return h, true
}

func mp3SideInfoLen(h mp3Header) int {
	switch {
	case h.version == 3 && h.channels == 1:
		return 17
	case h.version == 3:
		return 32
	case h.channels == 1:
		return 9
	}
	return 17
}

func mp3CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		for i := 7; i >= 0; i-- {
			bit := uint16(b>>uint(i)) & 1
			top := crc >> 15
			crc <<= 1
			if top^bit != 0 {
				crc ^= 0x8005
			}
		}
	}
	return crc
}

// mp3Lead returns where the leading ID3v2 tags end and how many there are.
// The first tag is taken as found (the decoder has always done so); every
// further one must have a version of 2 to 4, synchsafe size bytes and end
// inside the file, or it is left as data before the first frame.
func mp3Lead(f io.ReaderAt, size int64) (start int64, n int) {
	var hb [10]byte
	for {
		if got, _ := f.ReadAt(hb[:], start); got != 10 || string(hb[:3]) != "ID3" {
			break
		}
		if n > 0 && (hb[3] < 2 || hb[3] > 4 || hb[6]|hb[7]|hb[8]|hb[9] >= 0x80) {
			break
		}
		sz := int64(hb[6]&0x7f)<<21 | int64(hb[7]&0x7f)<<14 | int64(hb[8]&0x7f)<<7 | int64(hb[9]&0x7f)
		next := start + 10 + sz
		if hb[5]&0x10 != 0 { // footer present
			next += 10
		}
		if n > 0 && next > size {
			break
		}
		start, n = next, n+1
		if start >= size {
			break
		}
	}
	if start > size {
		start = size
	}
	return start, n
}

// mp3Bounds returns where the audio frames start and end: after the
// leading ID3v2 tags, before the trailing tags (ID3v1, APEv2, Lyrics3
// v1/v2, in any stacking order). tail names the trailing tags found, ""
// if none. A tagger that writes a new ID3v2 tag in front of the old one
// leaves two (or more) back to back; each one after the first must be a
// well-formed header whose tag ends inside the file (id3s counts them).
func mp3Bounds(f io.ReaderAt, size int64) (start, end int64, tail string) {
	start, _ = mp3Lead(f, size)
	end = size
	var tags []string
	var t [3]byte
	if end-start >= 128 {
		if n, _ := f.ReadAt(t[:], end-128); n == 3 && string(t[:]) == "TAG" {
			end -= 128
			tags = append(tags, "ID3v1")
		}
	}
	for strip := true; strip; {
		strip = false
		if n := tailTagLen(f, start, end); n.len > 0 {
			end -= n.len
			tags = append(tags, n.name)
			strip = true
		}
	}
	if end < start {
		end = start
	}
	for i, j := 0, len(tags)-1; i < j; i, j = i+1, j-1 {
		tags[i], tags[j] = tags[j], tags[i]
	}
	return start, end, strings.Join(tags, "+")
}

type tailTag struct {
	name string
	len  int64
}

// tailTagLen recognises an APEv2 or Lyrics3 tag ending at end; zero if none.
func tailTagLen(f io.ReaderAt, start, end int64) (t tailTag) {
	if end-start >= 32 {
		var ape [32]byte
		if n, _ := f.ReadAt(ape[:], end-32); n == 32 && string(ape[:8]) == "APETAGEX" {
			l := int64(binary.LittleEndian.Uint32(ape[12:]))
			if binary.LittleEndian.Uint32(ape[20:])&(1<<31) != 0 { // header present too
				l += 32
			}
			if l > 0 && l <= end-start {
				return tailTag{"APEv2", l}
			}
		}
	}
	if end-start < 20 {
		return t
	}
	var lt [15]byte
	if n, _ := f.ReadAt(lt[:], end-15); n != 15 {
		return t
	}
	switch {
	case string(lt[6:]) == "LYRICS200": // 6-digit size, from LYRICSBEGIN to the size field
		if !isDigits(string(lt[:6])) {
			return t
		}
		sz, _ := strconv.ParseInt(string(lt[:6]), 10, 64)
		l := sz + 15
		var b [11]byte
		if l <= end-start {
			if n, _ := f.ReadAt(b[:], end-l); n == 11 && string(b[:]) == "LYRICSBEGIN" {
				return tailTag{"Lyrics3v2", l}
			}
		}
	case string(lt[6:]) == "LYRICSEND": // v1: no size; lyrics are at most 5100 bytes
		from := max(start, end-9-5100-11)
		buf := make([]byte, end-from)
		if n, _ := f.ReadAt(buf, from); n == len(buf) {
			if i := bytes.LastIndex(buf, []byte("LYRICSBEGIN")); i >= 0 {
				return tailTag{"Lyrics3v1", int64(len(buf) - i)}
			}
		}
	}
	return t
}

// mp3Trailer names the data between the last MP3 frame and the trailing
// tags when it is known not to be audio: zero padding (taggers that pad
// before ID3v1) or a MusicMatch Jukebox tag. "" means unknown data.
func mp3Trailer(f io.ReaderAt, off int64, n int) string {
	if n > 1<<20 {
		return ""
	}
	b := make([]byte, n)
	if got, _ := f.ReadAt(b, off); got != n {
		return ""
	}
	switch {
	case len(bytes.Trim(b, "\x00")) == 0:
		return "zero padding"
	case bytes.Contains(b, []byte("Brava Software Inc.")) && bytes.Contains(b, []byte("18273645")):
		return "MusicMatch tag"
	}
	return ""
}

// checkMP3 walks every frame header (sync, alignment, truncation, junk
// between frames, Xing/Info frame count, CRC where present), then decodes
// the whole file with go-mp3. A single flipped bit inside a frame without
// a CRC passes: MP3 has nothing to catch it.
func checkMP3(f file, size int64, r *FileResult, sink PCMSink) {
	start, end, tail := mp3Bounds(f, size)
	if _, id3s := mp3Lead(f, size); id3s > 1 {
		r.note("%d ID3v2 tags before the audio (a tagger added one in front of the old)", id3s)
	}
	br := bufio.NewReaderSize(io.NewSectionReader(f, start, end-start), 64<<10)
	var (
		frames, junk, lead, leadJunk, crcFrames, crcBad int
		trail                                           int   // junk since the last frame
		pos                                             int64 // offset of hb in the file
		xing                                            = -1
		first                                           mp3Header
		truncated, orphanVBR                            bool
		cutHave, cutWant                                int
	)
	pos = start
	for {
		hb, _ := br.Peek(4)
		if len(hb) == 0 {
			break
		}
		h, ok := parseMP3Header(hb)
		var frame []byte
		if ok {
			nb, _ := br.Peek(h.size + 4)
			switch {
			case len(nb) < h.size:
				truncated, cutHave, cutWant = true, len(nb), h.size
			case len(nb) >= h.size+4:
				// the next header must line up, so stray 0xFFE bits in junk
				// don't count as a frame
				// ...unless this is the last frame, followed only by
				// padding or a tag mp3Trailer knows
				if _, ok2 := parseMP3Header(nb[h.size:]); !ok2 {
					last := frames > 0 && h.samples == first.samples && h.rate == first.rate &&
						mp3Trailer(f, pos+int64(h.size), int(end-pos)-h.size) != ""
					ok = last
				}
			}
			if truncated {
				break
			}
			frame = nb[:h.size]
		}
		if !ok {
			switch {
			case frames == 0 && hb[0] == 0:
				// zero padding before the first frame is common after ID3 tags
				lead++
			case frames == 0:
				// a Xing/Info/LAME body whose frame header a tag writer
				// overwrote (seen with oversized ID3v2 padding)
				if s := string(hb); s == "Xing" || s == "Info" {
					orphanVBR = true
				}
				leadJunk++
			default:
				trail++
			}
			_, _ = br.Discard(1)
			pos++
			continue
		}
		if frames == 0 && xing < 0 {
			first = h
			off := 4 + mp3SideInfoLen(h)
			if h.crc {
				off += 2
			}
			if off+12 <= len(frame) {
				if tag := string(frame[off : off+4]); tag == "Xing" || tag == "Info" {
					if binary.BigEndian.Uint32(frame[off+4:])&1 != 0 {
						xing = int(binary.BigEndian.Uint32(frame[off+8:]))
					} else {
						xing = -2 // header without a frame count
					}
					_, _ = br.Discard(h.size) // the Xing frame carries no audio
					pos += int64(h.size)
					continue
				}
			}
		}
		if h.crc {
			crcFrames++
			sil := mp3SideInfoLen(h)
			if 6+sil <= len(frame) {
				buf := append([]byte{frame[2], frame[3]}, frame[6:6+sil]...)
				if mp3CRC16(buf) != binary.BigEndian.Uint16(frame[4:]) {
					crcBad++
				}
			}
		}
		frames++
		junk += trail // junk with a frame after it is between frames
		trail = 0
		_, _ = br.Discard(h.size)
		pos += int64(h.size)
	}
	if frames == 0 {
		r.fail("no MP3 audio frames found")
		return
	}
	spf, rate := first.samples, first.rate
	r.Seconds = float64(frames*spf) / float64(rate)
	clean := true
	if truncated {
		if tail != "" {
			// the tag after it survived, so the file was written this way
			// (an encoder/ripper artefact, or re-tagged after a cut): under
			// one frame (≤ 26 ms) is lost. A note, and the file still
			// counts as decoded so it gets fingerprinted.
			r.note("last frame cut short (%d of %d bytes) before the %s tag", cutHave, cutWant, tail)
		} else {
			r.fail("last frame cut short (file truncated)")
			clean = false
		}
	}
	switch {
	case xing >= 0:
		if d := xing - frames; d > 2 || d < -2 {
			r.fail("Xing header says %d frames, found %d (%.1fs missing)", xing, frames, float64(d*spf)/float64(rate))
			clean = false
		}
	default:
		r.note("no Xing/Info frame count")
	}
	if lead > 0 {
		r.note("%d zero bytes before the first frame", lead)
	}
	if leadJunk > 0 {
		if orphanVBR && leadJunk <= 2048 {
			r.note("orphaned Xing/Info header before the first frame (%d bytes; a tag writer overwrote its frame header)", leadJunk)
		} else {
			r.fail("%d bytes of non-audio data before the first frame", leadJunk)
			clean = false
		}
	}
	if tail != "" {
		r.note("trailing tags: %s", tail)
	}
	if trail > 0 {
		// after the last frame, before the trailing tags (or the end)
		switch what := mp3Trailer(f, end-int64(trail), trail); {
		case what != "":
			r.note("%s after the last frame (%d bytes)", what, trail)
		default:
			r.fail("%d bytes of non-audio data after the last frame", trail)
			clean = false
		}
	}
	if junk > 0 {
		r.fail("%d bytes of non-audio data between frames", junk)
		clean = false
	}
	if crcBad > 0 {
		r.fail("%d of %d frame CRCs bad", crcBad, crcFrames)
		clean = false
	}

	// decode pass: go-mp3 must get through the whole file. It can't decode
	// MPEG-2.5 (8-12 kHz): such files get the frame walk only.
	if first.version == 0 {
		r.note("MPEG-2.5 audio: frames checked, not decoded")
		return
	}
	d, err := mp3.NewDecoder(newBufSeekerReader(f, size))
	if err != nil {
		r.fail("mp3 decoder: %v", err)
		return
	}
	if sink != nil && sink.Start(d.SampleRate(), 2) != nil { // go-mp3 always gives 16-bit stereo
		sink = nil
	}
	buf := make([]byte, 1152*4*4)
	pcm := make([]int16, len(buf)/2)
	var n int64
	for {
		k, err := d.Read(buf)
		k -= k % 4
		if k > 0 && sink != nil && !sink.Full() {
			for i := 0; i < k/2; i++ {
				pcm[i] = int16(binary.LittleEndian.Uint16(buf[2*i:]))
			}
			_ = sink.Feed(pcm[:k/2])
		}
		n += int64(k)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			r.fail("decode error after %.1fs: %v", float64(n)/4/float64(d.SampleRate()), err)
			return
		}
	}
	r.Decoded = clean
}

// newBufSeekerReader hides Seek from go-mp3: given a Seeker it pre-scans
// the whole file before decoding, which costs a second full read.
func newBufSeekerReader(f io.ReaderAt, size int64) io.Reader {
	return bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 64<<10)
}
