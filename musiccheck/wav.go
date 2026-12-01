package musiccheck

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
)

// WAV has no checksums, so this is a container check plus a full read:
// RIFF/WAVE header, a sane fmt chunk, a data chunk whose declared size
// fits the file (truncation), a chunk walk with no garbage before the
// audio, and every sample read through. Bytes flipped inside the samples
// can't be detected. PCM (8/16/24/32-bit) and IEEE float are read and
// fingerprinted; other codecs in a WAV get the container check only.

const (
	wavPCM        = 1
	wavFloat      = 3
	wavExtensible = 0xFFFE
)

type wavFmt struct {
	tag, channels, blockAlign, bits int
	rate, byteRate                  int
}

func checkWAV(f file, size int64, r *FileResult, sink PCMSink) {
	var hdr [12]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		r.fail("wav header: %v", err)
		return
	}
	switch string(hdr[:4]) {
	case "RIFF":
	case "RF64":
		r.Integrity = Unknown
		r.note("RF64 (> 4 GiB) WAV: not verified")
		return
	default:
		r.fail("not a RIFF file (starts %q)", hdr[:4])
		return
	}
	if string(hdr[8:12]) != "WAVE" {
		r.fail("RIFF file is not WAVE (%q)", hdr[8:12])
		return
	}
	riff := int64(binary.LittleEndian.Uint32(hdr[4:]))
	streamed := riff == 0 || riff == 0xFFFFFFFF
	switch {
	case streamed:
		r.note("RIFF size not filled in (streamed writer)")
	case riff+8 > size:
		r.note("RIFF header says %d bytes, file has %d", riff+8, size)
	case riff+8 < size-1:
		r.note("%d bytes after the RIFF chunk", size-(riff+8))
	}

	var (
		fm               *wavFmt
		dataOff, dataLen int64 = -1, 0
		dataWant         int64
	)
	var ch [8]byte
	for off := int64(12); off+8 <= size; {
		if _, err := f.ReadAt(ch[:], off); err != nil {
			r.fail("reading chunk at %d: %v", off, err)
			return
		}
		id := string(ch[:4])
		n := int64(binary.LittleEndian.Uint32(ch[4:]))
		if !chunkID(ch[:4]) {
			if dataOff < 0 {
				r.fail("damaged chunk header at byte %d before the audio", off)
				return
			}
			r.note("%d bytes of non-chunk data after the audio", size-off)
			break
		}
		body := off + 8
		switch id {
		case "fmt ":
			if fm != nil {
				r.note("second fmt chunk ignored")
				break
			}
			var err error
			if fm, err = readWavFmt(f, body, n); err != nil {
				r.fail("fmt chunk: %v", err)
				return
			}
		case "data":
			if dataOff >= 0 {
				r.note("second data chunk ignored")
				break
			}
			if fm == nil {
				r.fail("data chunk before the fmt chunk")
				return
			}
			dataOff, dataWant = body, n
			avail := size - body
			if (n == 0 || n == 0xFFFFFFFF) && avail > 0 && (streamed || n == 0xFFFFFFFF) {
				r.note("data size not filled in (streamed writer): using the rest of the file")
				dataWant = avail
			}
			dataLen = min(dataWant, avail)
			n = dataLen
		}
		if body+n > size && id != "data" {
			if dataOff < 0 {
				r.fail("%q chunk cut short before the audio (%d of %d bytes)", id, size-body, n)
				return
			}
			r.note("%q chunk after the audio cut short (%d of %d bytes)", id, size-body, n)
			break
		}
		off = body + n + n&1 // chunks are padded to even length
	}
	if fm == nil {
		r.fail("no fmt chunk")
		return
	}
	if dataOff < 0 {
		r.fail("no data chunk")
		return
	}
	ba := int64(fm.blockAlign)
	frames := dataLen / ba
	r.Seconds = float64(frames) / float64(fm.rate)
	clean := true
	if dataLen < dataWant {
		r.fail("data chunk cut short: %d of %d bytes (%.1fs missing)", dataLen, dataWant, float64((dataWant-dataLen)/ba)/float64(fm.rate))
		clean = false
	} else if rem := dataLen % ba; rem != 0 {
		r.note("data size isn't a whole number of sample frames (%d spare bytes)", rem)
	}
	if frames == 0 {
		r.fail("no audio in the data chunk")
		return
	}
	if fm.byteRate != fm.rate*fm.blockAlign {
		r.note("fmt byte rate %d doesn't match %d Hz × %d (ignored)", fm.byteRate, fm.rate, fm.blockAlign)
	}

	readable := fm.tag == wavPCM || fm.tag == wavFloat
	if !readable {
		if r.Integrity == Pass {
			r.Integrity = Unknown
		}
		r.note("WAV holding codec 0x%04x: container checked, audio not verified", fm.tag)
		return
	}
	if sink != nil && sink.Start(fm.rate, fm.channels) != nil {
		sink = nil
	}
	bytesPer := fm.bits / 8
	buf := make([]byte, int(ba)*4096)
	var pcm []int16
	sec := io.NewSectionReader(f, dataOff, frames*ba)
	var done int64
	for {
		k, err := io.ReadFull(sec, buf)
		k -= k % int(ba)
		if k > 0 && sink != nil && !sink.Full() {
			ns := k / bytesPer
			if cap(pcm) < ns {
				pcm = make([]int16, ns)
			}
			pcm = pcm[:ns]
			for i := 0; i < ns; i++ {
				pcm[i] = wavSample(buf[i*bytesPer:], fm.tag, fm.bits)
			}
			_ = sink.Feed(pcm)
		}
		done += int64(k)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			r.fail("read error after %.1fs: %v", float64(done/ba)/float64(fm.rate), err)
			return
		}
	}
	if done != frames*ba {
		r.fail("read %d of %d audio bytes", done, frames*ba)
		clean = false
	}
	r.Decoded = clean
}

func readWavFmt(f file, off, n int64) (*wavFmt, error) {
	if n < 16 {
		return nil, errors.New("shorter than 16 bytes")
	}
	b := make([]byte, min(n, 40))
	if _, err := f.ReadAt(b, off); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	fm := &wavFmt{
		tag:        int(le.Uint16(b[0:])),
		channels:   int(le.Uint16(b[2:])),
		rate:       int(le.Uint32(b[4:])),
		byteRate:   int(le.Uint32(b[8:])),
		blockAlign: int(le.Uint16(b[12:])),
		bits:       int(le.Uint16(b[14:])),
	}
	if fm.tag == wavExtensible {
		if len(b) < 40 {
			return nil, errors.New("extensible format without its 40-byte body")
		}
		fm.tag = int(le.Uint16(b[24:])) // first two bytes of the SubFormat GUID
	}
	switch {
	case fm.channels == 0:
		return nil, errors.New("0 channels")
	case fm.rate == 0:
		return nil, errors.New("sample rate 0")
	case fm.blockAlign == 0:
		return nil, errors.New("block align 0")
	}
	if fm.tag == wavPCM || fm.tag == wavFloat {
		ok := fm.tag == wavPCM && (fm.bits == 8 || fm.bits == 16 || fm.bits == 24 || fm.bits == 32) ||
			fm.tag == wavFloat && (fm.bits == 32 || fm.bits == 64)
		if !ok {
			return nil, errors.New("unsupported sample size for its format")
		}
		if fm.blockAlign != fm.channels*fm.bits/8 {
			return nil, errors.New("block align doesn't match channels × sample size")
		}
	}
	return fm, nil
}

// wavSample converts one little-endian sample to 16 bits.
func wavSample(b []byte, tag, bits int) int16 {
	if tag == wavFloat {
		if bits == 64 {
			return floatToInt16(float32(math.Float64frombits(binary.LittleEndian.Uint64(b))))
		}
		return floatToInt16(math.Float32frombits(binary.LittleEndian.Uint32(b)))
	}
	switch bits {
	case 8:
		return int16(int(b[0])-128) << 8 // 8-bit WAV is unsigned
	case 16:
		return int16(binary.LittleEndian.Uint16(b))
	case 24:
		return int16(int32(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16) << 8 >> 16)
	default:
		return int16(int32(binary.LittleEndian.Uint32(b)) >> 16)
	}
}

// chunkID: a RIFF chunk id is four printable ASCII bytes.
func chunkID(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
