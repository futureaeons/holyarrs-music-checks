package musiccheck

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"io"

	"github.com/mewkiz/flac"
)

// checkFLAC fully decodes the file: every frame's CRC (checked by the
// decoder), the total sample count against STREAMINFO, and the audio MD5
// against STREAMINFO's.
func checkFLAC(f file, r *FileResult, sink PCMSink) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		r.fail("seek: %v", err)
		return
	}
	s, err := flac.New(bufio.NewReaderSize(f, 256<<10))
	if err != nil {
		r.fail("flac header: %v", err)
		return
	}
	info := s.Info
	ch, bps, rate := int(info.NChannels), int(info.BitsPerSample), int(info.SampleRate)
	if rate == 0 {
		r.fail("flac header: sample rate 0")
		return
	}
	if sink != nil && sink.Start(rate, ch) != nil {
		sink = nil
	}
	h := md5.New()
	var n uint64
	var pcm []int16
	clean := true
	for {
		fr, err := s.ParseNext()
		if err == io.EOF {
			break
		}
		if err != nil {
			r.fail("damaged frame after %.1fs: %v", float64(n)/float64(rate), err)
			clean = false
			break
		}
		fr.Hash(h)
		bs := int(fr.BlockSize)
		if sink != nil && !sink.Full() && len(fr.Subframes) == ch {
			if cap(pcm) < bs*ch {
				pcm = make([]int16, bs*ch)
			}
			pcm = pcm[:bs*ch]
			for c := 0; c < ch; c++ {
				smp := fr.Subframes[c].Samples
				for i := 0; i < bs && i < len(smp); i++ {
					pcm[i*ch+c] = toInt16(smp[i], bps)
				}
			}
			_ = sink.Feed(pcm)
		}
		n += uint64(bs)
	}
	r.Seconds = float64(n) / float64(rate)
	if info.NSamples != 0 && n != info.NSamples {
		r.fail("decoded %d of %d samples (%.1fs of %.1fs)", n, info.NSamples, r.Seconds, float64(info.NSamples)/float64(rate))
		clean = false
	}
	var zero [16]byte
	switch {
	case info.MD5sum == zero:
		r.note("no audio MD5 in STREAMINFO (encoder left it blank)")
	case clean && !bytes.Equal(h.Sum(nil), info.MD5sum[:]):
		r.fail("audio MD5 doesn't match STREAMINFO")
		clean = false
	}
	r.Decoded = clean
}
