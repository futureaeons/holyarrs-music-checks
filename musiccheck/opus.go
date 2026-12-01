package musiccheck

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
)

// checkOpus checks an Ogg Opus file (RFC 7845) without decoding the audio:
// there is no pure-Go Opus decoder fit for this. What it does check:
//
//   - every page's CRC (catches any changed byte inside a page);
//   - page sequence numbers per stream (a dropped or repeated page);
//   - packets carried over page boundaries line up with the continued flag;
//   - the OpusHead / OpusTags headers;
//   - each audio packet's framing (RFC 6716 §3), and that the packets'
//     durations add up to every page's granule position;
//   - an end-of-stream page, and nothing after it (truncation, tail junk).
//
// The length comes from the last granule minus the pre-skip, so the shape
// check works. With no decode there is no fingerprint: identity is unknown.
func checkOpus(f file, size int64, r *FileResult) {
	r.Decoded = false
	r.note("container check only, audio not decoded")
	o := newOggReader(io.NewSectionReader(f, 0, size))

	var (
		serial    uint32
		haveHead  bool
		haveTags  bool
		preSkip   int64
		samples   int64 // 48 kHz samples in the audio packets so far
		offset    int64 // granule minus samples, fixed by the first audio page
		offsetSet bool
		last      int64 = -1 // last audio granule seen
		eos       bool
		pending   []byte // packet carried over from the previous page
		open      bool
		seq       = map[uint32]uint32{}
		others    = map[uint32]bool{}
		packets   int
		badPacket int
		firstBad  string
	)

	for {
		p, err := o.next()
		if err == io.EOF {
			break
		}
		if errors.Is(err, errOggTrailing) {
			if !haveHead {
				r.fail("not an Ogg file")
			} else if eos {
				r.fail("%d bytes of junk after the end of the stream", o.trailing(size))
			} else {
				r.fail("no Ogg page at byte %d (%d bytes to the end): damaged or junk", o.last, o.trailing(size))
			}
			return
		}
		if err == io.ErrUnexpectedEOF {
			r.fail("last page cut short at byte %d: file truncated", o.last)
			return
		}
		if err != nil {
			r.fail("%v", err)
			return
		}

		// sequence numbers, per logical stream
		if s, ok := seq[p.Serial]; ok && p.Seq != s+1 {
			r.fail("stream %08x: page %d follows page %d (pages missing or repeated)", p.Serial, p.Seq, s)
			return
		}
		seq[p.Serial] = p.Seq

		if !haveHead {
			if p.Flags&oggBOS == 0 || len(p.Packets) != 1 || p.Open || !parseOpusHead(p.Packets[0], &preSkip) {
				r.fail("first page isn't a valid OpusHead")
				return
			}
			serial, haveHead = p.Serial, true
			continue
		}
		if p.Serial != serial {
			// another stream: multiplexed (cover art, skeleton) or chained
			// after our EOS. Its pages are CRC- and sequence-checked above;
			// the Opus accounting covers the first stream only.
			if !others[p.Serial] {
				others[p.Serial] = true
				if eos {
					r.note("chained Ogg stream: only the first link's audio framing checked")
				} else {
					r.note("multiplexed Ogg stream %08x: pages checked, contents not", p.Serial)
				}
			}
			continue
		}
		if eos {
			r.fail("stream %08x continues after its end-of-stream page", serial)
			return
		}

		// continued packets must line up across the page boundary
		cont := p.Flags&oggContinued != 0
		if cont != open {
			if open {
				r.fail("page %d at byte %d drops the end of a packet", p.Seq, p.Offset)
			} else {
				r.fail("page %d at byte %d claims a packet carried over that isn't there", p.Seq, p.Offset)
			}
			return
		}

		completed, audio := 0, 0 // packets ending on this page; of those, audio
		for i, piece := range p.Packets {
			pkt := piece
			if i == 0 && open {
				pkt = append(pending, piece...)
			}
			if i == len(p.Packets)-1 && p.Open {
				pending = append([]byte(nil), pkt...)
				break
			}
			completed++
			if !haveTags {
				if !bytes.HasPrefix(pkt, []byte("OpusTags")) {
					r.fail("second packet isn't OpusTags")
					return
				}
				haveTags = true
				continue
			}
			packets++
			audio++
			n, why := opusPacketSamples(pkt)
			if why != "" {
				badPacket++
				if firstBad == "" {
					firstBad = why
				}
				continue
			}
			samples += int64(n)
		}
		open = p.Open
		if !open {
			pending = nil
		}

		if p.Flags&oggEOS != 0 {
			eos = true
		}
		if !haveTags || p.Granule == -1 {
			if audio > 0 && p.Granule == -1 {
				r.fail("page %d ends %d packet(s) but has no granule position", p.Seq, audio)
				return
			}
			continue
		}
		if audio == 0 && completed > 0 {
			continue // header page (granule 0)
		}
		if audio == 0 {
			// RFC 7845 §4: a page with no packet ending must have granule -1
			if p.Granule != last && last != -1 {
				r.fail("page %d ends no packet but moves the granule position", p.Seq)
				return
			}
			continue
		}
		if !offsetSet {
			offset, offsetSet = p.Granule-samples, true
			if offset < 0 && !eos {
				r.fail("first audio page's granule %d is before its packets end (%d samples)", p.Granule, samples)
				return
			}
		}
		want := samples + offset
		switch {
		case eos && p.Granule > want:
			r.fail("final granule %d is past the audio (%d samples)", p.Granule, want)
			return
		case !eos && p.Granule != want:
			r.fail("page %d at byte %d: granule %d, packets add up to %d (audio missing or damaged)", p.Seq, p.Offset, p.Granule, want)
			return
		}
		if last != -1 && p.Granule < last {
			r.fail("granule position goes backwards at page %d", p.Seq)
			return
		}
		last = p.Granule
	}

	switch {
	case !haveHead:
		r.fail("not an Ogg Opus file")
	case !haveTags:
		r.fail("no OpusTags header: file truncated")
	case open:
		r.fail("last packet cut short: file truncated")
	case !eos:
		r.fail("no end-of-stream page: file truncated")
	}
	if badPacket > 0 {
		r.fail("%d of %d Opus packet(s) malformed (first: %s)", badPacket, packets, firstBad)
	}
	if packets == 0 && r.Integrity != Fail {
		r.fail("no audio packets")
	}
	if last > preSkip {
		r.Seconds = float64(last-preSkip-max(offset, 0)) / 48000
	}
}

// parseOpusHead checks an OpusHead packet and returns its pre-skip.
func parseOpusHead(b []byte, preSkip *int64) bool {
	if len(b) < 19 || !bytes.HasPrefix(b, []byte("OpusHead")) {
		return false
	}
	if b[8]&0xF0 != 0 || b[9] == 0 { // major version 0; at least one channel
		return false
	}
	*preSkip = int64(binary.LittleEndian.Uint16(b[10:12]))
	if b[18] != 0 && len(b) < 21+int(b[9]) { // channel mapping table
		return false
	}
	return true
}

// opusFrameSamples is the frame duration, in 48 kHz samples, for each TOC
// config (RFC 6716 §3.1, table 2).
var opusFrameSamples = func() (t [32]int) {
	for c := range t {
		switch {
		case c < 12: // SILK: 10, 20, 40, 60 ms
			t[c] = []int{480, 960, 1920, 2880}[c%4]
		case c < 16: // Hybrid: 10, 20 ms
			t[c] = []int{480, 960}[c%2]
		default: // CELT: 2.5, 5, 10, 20 ms
			t[c] = []int{120, 240, 480, 960}[c%4]
		}
	}
	return t
}()

// opusPacketSamples checks one Opus packet's framing (RFC 6716 §3.2) and
// returns its duration in 48 kHz samples, or a reason it's malformed.
func opusPacketSamples(b []byte) (int, string) {
	if len(b) == 0 {
		return 0, "empty packet"
	}
	fs := opusFrameSamples[b[0]>>3]
	rest := len(b) - 1
	const maxFrame = 1275
	switch b[0] & 3 {
	case 0: // one frame
		if rest > maxFrame {
			return 0, "frame too long"
		}
		return fs, ""
	case 1: // two frames, equal size
		if rest%2 != 0 || rest/2 > maxFrame {
			return 0, "two equal frames of odd total size"
		}
		return 2 * fs, ""
	case 2: // two frames, first size coded
		n, used := opusFrameLen(b[1:])
		if used == 0 || n > rest-used || n > maxFrame || rest-used-n > maxFrame {
			return 0, "frame size past the packet end"
		}
		return 2 * fs, ""
	}
	// code 3: frame count byte, optional padding, CBR or VBR
	if rest < 1 {
		return 0, "code 3 packet without frame count"
	}
	m := int(b[1] & 0x3F)
	if m == 0 || m*fs > 5760 {
		return 0, "frame count out of range"
	}
	p := b[2:]
	if b[1]&0x40 != 0 { // padding
		pad := 0
		for {
			if len(p) == 0 {
				return 0, "padding size past the packet end"
			}
			v := int(p[0])
			p = p[1:]
			if v == 255 {
				pad += 254
				continue
			}
			pad += v
			break
		}
		if pad > len(p) {
			return 0, "padding past the packet end"
		}
		p = p[:len(p)-pad]
	}
	if b[1]&0x80 != 0 { // VBR: sizes of the first m-1 frames
		total := 0
		for i := 0; i < m-1; i++ {
			n, used := opusFrameLen(p)
			if used == 0 || n > maxFrame {
				return 0, "frame size past the packet end"
			}
			p = p[used:]
			total += n
		}
		if total > len(p) || len(p)-total > maxFrame {
			return 0, "frames past the packet end"
		}
	} else if len(p)%m != 0 || len(p)/m > maxFrame {
		return 0, "CBR frames don't divide the packet"
	}
	return m * fs, ""
}

// opusFrameLen decodes a 1- or 2-byte frame length; used is 0 if b is short.
func opusFrameLen(b []byte) (n, used int) {
	if len(b) == 0 {
		return 0, 0
	}
	if b[0] < 252 {
		return int(b[0]), 1
	}
	if len(b) < 2 {
		return 0, 0
	}
	return int(b[0]) + 4*int(b[1]), 2
}
