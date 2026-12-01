package musiccheck

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"testing/fstest"
)

// mkWAV builds a WAV of secs seconds of a two-tone signal. tag is the
// format (1 PCM, 3 float); ext wraps it as WAVE_FORMAT_EXTENSIBLE; extra
// chunks go after the data chunk.
func mkWAV(rate, ch, bits, tag int, secs float64, ext bool, after ...[]byte) []byte {
	frames := int(float64(rate) * secs)
	ba := ch * bits / 8
	var data bytes.Buffer
	for i := 0; i < frames; i++ {
		x := 0.4*math.Sin(2*math.Pi*440*float64(i)/float64(rate)) + 0.2*math.Sin(2*math.Pi*1234*float64(i)/float64(rate))
		for c := 0; c < ch; c++ {
			switch {
			case tag == 3 && bits == 32:
				_ = binary.Write(&data, binary.LittleEndian, float32(x))
			case tag == 3:
				_ = binary.Write(&data, binary.LittleEndian, x)
			case bits == 8:
				data.WriteByte(byte(int(x*127) + 128))
			case bits == 16:
				_ = binary.Write(&data, binary.LittleEndian, int16(x*32767))
			case bits == 24:
				v := int32(x * 8388607)
				data.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16)})
			default:
				_ = binary.Write(&data, binary.LittleEndian, int32(x*2147483647))
			}
		}
	}
	var fmtc bytes.Buffer
	le := func(v any) { _ = binary.Write(&fmtc, binary.LittleEndian, v) }
	ft := uint16(tag)
	if ext {
		ft = 0xFFFE
	}
	le(ft)
	le(uint16(ch))
	le(uint32(rate))
	le(uint32(rate * ba))
	le(uint16(ba))
	le(uint16(bits))
	if ext {
		le(uint16(22))
		le(uint16(bits))
		le(uint32(3))
		le(uint16(tag))
		fmtc.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71})
	}
	var body bytes.Buffer
	body.WriteString("WAVE")
	chunk(&body, "fmt ", fmtc.Bytes())
	chunk(&body, "data", data.Bytes())
	for _, a := range after {
		body.Write(a)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func chunk(w *bytes.Buffer, id string, b []byte) {
	w.WriteString(id)
	_ = binary.Write(w, binary.LittleEndian, uint32(len(b)))
	w.Write(b)
	if len(b)%2 == 1 {
		w.WriteByte(0)
	}
}

func checkWAVBytes(t *testing.T, b []byte, fp int) FileResult {
	t.Helper()
	return CheckFile(fstest.MapFS{"x.wav": {Data: b}}, "x.wav", FileOptions{FingerprintSeconds: fp})
}

func TestWAVClean(t *testing.T) {
	for _, c := range []struct {
		name          string
		bits, tag, ch int
		ext           bool
	}{{"16-bit stereo", 16, 1, 2, false}, {"24-bit stereo", 24, 1, 2, false}, {"8-bit mono", 8, 1, 1, false}, {"32-bit int", 32, 1, 2, false},
		{"float32", 32, 3, 2, false}, {"float64", 64, 3, 2, false}, {"extensible 24-bit", 24, 1, 2, true}} {
		r := checkWAVBytes(t, mkWAV(44100, c.ch, c.bits, c.tag, 2, c.ext), 0)
		if r.Integrity != Pass || !r.Decoded || math.Abs(r.Seconds-2) > 0.001 {
			t.Errorf("%s: %s decoded=%v %.3fs (%s)", c.name, r.Integrity, r.Decoded, r.Seconds, joined(r))
		}
	}
}

func TestWAVFingerprint(t *testing.T) {
	r := checkWAVBytes(t, mkWAV(44100, 2, 16, 1, 12, false), 10)
	if r.Integrity != Pass || r.Fingerprint == "" {
		t.Fatalf("no fingerprint: %s (%s)", r.Integrity, joined(r))
	}
	// same audio at 24-bit: the fingerprint must match the 16-bit one
	r24 := checkWAVBytes(t, mkWAV(44100, 2, 24, 1, 12, false), 10)
	if ber, err := FingerprintBER(r.Fingerprint, r24.Fingerprint); err != nil || ber > 0.05 {
		t.Errorf("16 vs 24-bit fingerprint BER %.3f %v", ber, err)
	}
}

func TestWAVDamage(t *testing.T) {
	clean := mkWAV(44100, 2, 16, 1, 2, false)
	cases := []struct {
		name string
		b    []byte
		want Status
		has  string
	}{
		{"truncated", clean[:len(clean)/2], Fail, "data chunk cut short"},
		{"truncated mid-frame", clean[:len(clean)-1], Fail, "cut short"},
		{"not RIFF", append([]byte("JUNK"), clean[4:]...), Fail, "not a RIFF"},
		{"zeroed fmt", func() []byte { b := append([]byte{}, clean...); copy(b[20:36], make([]byte, 16)); return b }(), Fail, "fmt chunk"},
		{"bad block align", func() []byte { b := append([]byte{}, clean...); b[32] = 3; return b }(), Fail, "block align"},
		{"garbage before data", func() []byte {
			b := append([]byte{}, clean...)
			copy(b[36:40], []byte{0xff, 0x00, 0x13, 0x88})
			return b
		}(), Fail, "damaged chunk header"},
	}
	for _, c := range cases {
		r := checkWAVBytes(t, c.b, 0)
		if r.Integrity != c.want || !strings.Contains(joined(r), c.has) {
			t.Errorf("%s: %s (%s), want %s with %q", c.name, r.Integrity, joined(r), c.want, c.has)
		}
		if c.want == Fail && r.Decoded {
			t.Errorf("%s: fail but decoded", c.name)
		}
	}
}

func TestWAVHarmless(t *testing.T) {
	var list bytes.Buffer
	chunk(&list, "LIST", []byte("INFOINAM\x05\x00\x00\x00Side\x00\x00"))
	cases := []struct {
		name string
		b    []byte
		has  string
	}{
		{"LIST after data", mkWAV(44100, 2, 16, 1, 1, false, list.Bytes()), ""},
		{"junk after data", mkWAV(44100, 2, 16, 1, 1, false, bytes.Repeat([]byte{0xff}, 100)), "non-chunk data after the audio"},
		{"streamed sizes", func() []byte {
			b := mkWAV(44100, 2, 16, 1, 1, false)
			copy(b[4:8], []byte{0xff, 0xff, 0xff, 0xff})
			copy(b[40:44], []byte{0xff, 0xff, 0xff, 0xff})
			return b
		}(), "streamed"},
		{"odd data size", func() []byte { // mono 8-bit, odd frame count: pad byte
			return mkWAV(44101, 1, 8, 1, 1, false, list.Bytes())
		}(), ""},
	}
	for _, c := range cases {
		r := checkWAVBytes(t, c.b, 0)
		if r.Integrity != Pass || !r.Decoded || !strings.Contains(joined(r), c.has) {
			t.Errorf("%s: %s decoded=%v (%s)", c.name, r.Integrity, r.Decoded, joined(r))
		}
	}
	// a codec we can't read: container checked, unknown
	b := mkWAV(44100, 2, 16, 1, 1, false)
	b[20] = 0x55 // MPEG layer 3 in WAV
	if r := checkWAVBytes(t, b, 0); r.Integrity != Unknown || r.Decoded {
		t.Errorf("mp3-in-wav: %s (%s), want unknown", r.Integrity, joined(r))
	}
}
