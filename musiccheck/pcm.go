package musiccheck

import (
	"errors"
	"fmt"
	"math"

	"github.com/alexgorbatchev/gochromaprint"
)

// PCMSink receives interleaved 16-bit PCM from a decode pass.
type PCMSink interface {
	Start(rate, channels int) error
	Feed(samples []int16) error
	// Full says the sink wants no more audio, so the decoder can skip
	// converting samples for it.
	Full() bool
}

// Fingerprinter computes a Chromaprint fingerprint over the first N
// seconds fed to it (AcoustID's own clients use 120 s).
type Fingerprinter struct {
	ctx      *gochromaprint.Context
	seconds  int
	limit    int // frames
	fed      int // frames
	channels int
	err      error
}

// NewFingerprinter returns a sink that fingerprints the first seconds of audio.
func NewFingerprinter(seconds int) *Fingerprinter { return &Fingerprinter{seconds: seconds} }

// MaxSampleRate is the highest rate the fingerprinter takes. A header can
// claim any rate, and Chromaprint sizes its buffers from it: a broken WAV
// header once asked for 3.8 GB. 768 kHz is above any real audio.
const MaxSampleRate = 768000

func (f *Fingerprinter) Start(rate, channels int) error {
	if rate <= 0 || channels <= 0 {
		f.err = errors.New("bad sample rate or channel count")
		return f.err
	}
	if rate > MaxSampleRate {
		f.err = fmt.Errorf("sample rate %d is not credible", rate)
		return f.err
	}
	f.ctx = gochromaprint.New(gochromaprint.AlgorithmDefault)
	if err := f.ctx.Start(rate, channels); err != nil {
		f.err = err
		return err
	}
	f.channels, f.limit = channels, rate*f.seconds
	return nil
}

func (f *Fingerprinter) Full() bool { return f.ctx == nil || f.err != nil || f.fed >= f.limit }

func (f *Fingerprinter) Feed(s []int16) error {
	if f.Full() {
		return nil
	}
	frames := len(s) / f.channels
	if f.fed+frames > f.limit {
		frames = f.limit - f.fed
	}
	if err := f.ctx.Feed(s[:frames*f.channels]); err != nil {
		f.err = err
		return err
	}
	f.fed += frames
	return nil
}

// Result finishes the fingerprint and returns it compressed and base64
// encoded, the form AcoustID takes.
func (f *Fingerprinter) Result() (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if f.ctx == nil || f.fed == 0 {
		return "", errors.New("no audio fed")
	}
	if err := f.ctx.Finish(); err != nil {
		return "", err
	}
	return f.ctx.Fingerprint()
}

// toInt16 scales a sample of bps bits to 16 bits.
func toInt16(v int32, bps int) int16 {
	switch {
	case bps > 16:
		v >>= uint(bps - 16)
	case bps < 16:
		v <<= uint(16 - bps)
	}
	return int16(v)
}

// floatToInt16 converts a [-1, 1] float sample, clipping.
func floatToInt16(x float32) int16 {
	v := math.Round(float64(x) * 32767)
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}

// FingerprintBER is the bit error rate between two compressed fingerprints
// (0 = identical). Compare fingerprints this way, never as strings.
func FingerprintBER(a, b string) (float64, error) {
	fa, _, err := gochromaprint.DecodeFingerprint([]byte(a), true)
	if err != nil {
		return 0, err
	}
	fb, _, err := gochromaprint.DecodeFingerprint([]byte(b), true)
	if err != nil {
		return 0, err
	}
	n := min(len(fa), len(fb))
	if n == 0 {
		return 1, nil
	}
	diff := 0
	for i := 0; i < n; i++ {
		diff += gochromaprint.HammingDistance(fa[i], fb[i])
	}
	return float64(diff) / float64(n*32), nil
}
