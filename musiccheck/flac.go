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
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		r.fail("seek: %v", err)
		return
	}
	cr := &countReader{r: f}
	br := bufio.NewReaderSize(cr, 256<<10)
	s, err := flac.New(br)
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
	end := cr.n - int64(br.Buffered()) // where the last whole frame ended
	for {
		fr, err := s.ParseNext()
		if err == io.EOF {
			break
		}
		if left := size - end; err != nil && info.NSamples != 0 && n == info.NSamples && left <= leftoverMax(info.FrameSizeMax) {
			// Every sample STREAMINFO promises is decoded and what follows
			// is under a frame or two: leftover data (seen: a stale copy of
			// earlier frames after an in-place tag rewrite), not audio. The
			// MD5 below still has to match for the file to pass. More than
			// that (a whole other file appended, say) stays damage.
			r.note("%d bytes of leftover data after the last frame (all %.1fs of audio decoded)", left, float64(n)/float64(rate))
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
		end = cr.n - int64(br.Buffered())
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

// leftoverMax is how much data after a FLAC file's last frame is taken as
// leftovers rather than damage: two of its largest frames, at least 16 KiB.
func leftoverMax(frameMax uint32) int64 {
	return max(2*int64(frameMax), 16<<10)
}

// countReader counts the bytes read through it.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n += int64(k)
	return k, err
}
