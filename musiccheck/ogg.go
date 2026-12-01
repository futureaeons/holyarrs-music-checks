package musiccheck

import (
	"io"

	"github.com/jfreymuth/oggvorbis"
)

// checkOgg fully decodes an Ogg Vorbis file. The reader checks every page
// CRC; the decoded length is compared with the last page's granule.
func checkOgg(f file, size int64, r *FileResult, sink PCMSink) {
	// a seekable reader lets oggvorbis read the end granule (Length)
	or, err := oggvorbis.NewReader(newBufSeeker(f, 0, size))
	if err != nil {
		r.fail("ogg/vorbis header: %v", err)
		return
	}
	ch, rate := or.Channels(), or.SampleRate()
	if ch <= 0 || rate <= 0 {
		r.fail("ogg/vorbis header: %d channels at %d Hz", ch, rate)
		return
	}
	if sink != nil && sink.Start(rate, ch) != nil {
		sink = nil
	}
	buf := make([]float32, 8192*ch)
	pcm := make([]int16, len(buf))
	var n int64
	clean := true
	for {
		k, err := or.Read(buf)
		if k > 0 && sink != nil && !sink.Full() {
			for i := 0; i < k; i++ {
				pcm[i] = floatToInt16(buf[i])
			}
			_ = sink.Feed(pcm[:k-k%ch])
		}
		n += int64(k)
		if err == io.EOF {
			break
		}
		if err != nil {
			r.fail("decode error after %.1fs: %v", float64(n)/float64(ch)/float64(rate), err)
			clean = false
			break
		}
	}
	r.Seconds = float64(n) / float64(ch) / float64(rate)
	if l := or.Length(); l > 0 {
		if want := float64(l) / float64(rate); r.Seconds+0.5 < want {
			r.fail("decoded %.1fs of %.1fs (end granule)", r.Seconds, want)
			clean = false
		}
	} else {
		r.note("end granule unreadable: length not cross-checked")
	}
	r.Decoded = clean
}
