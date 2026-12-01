package musiccheck

import (
	"encoding/binary"
	"io"

	mp4 "github.com/abema/go-mp4"
)

// checkMP4 checks an M4A/MP4 container: the top-level boxes must tile the
// file exactly, and every sample's bytes must lie inside an mdat. Both the
// classic sample tables (stco/stsc/stsz) and fragmented MP4 (DASH/CMAF:
// moof/traf/trun, common in real libraries) are walked; for fragments the
// decode times (tfdt) must also run on without a gap, which catches a
// dropped fragment. The audio itself is not decoded (no pure-Go AAC/ALAC
// decoder), so damage inside a sample passes.
func checkMP4(f file, size int64, r *FileResult) {
	var mdats [][2]int64
	for off := int64(0); off < size; {
		var hb [16]byte
		if _, err := f.ReadAt(hb[:8], off); err != nil {
			r.fail("box header at byte %d: %v", off, err)
			return
		}
		bs, hl := int64(binary.BigEndian.Uint32(hb[:4])), int64(8)
		typ := string(hb[4:8])
		switch bs {
		case 1:
			if _, err := f.ReadAt(hb[8:16], off+8); err != nil {
				r.fail("box header at byte %d: %v", off, err)
				return
			}
			bs, hl = int64(binary.BigEndian.Uint64(hb[8:16])), 16
		case 0:
			bs = size - off
		}
		if bs < hl || off+bs > size {
			r.fail("box %q at byte %d claims %d bytes, file ends %d bytes later (truncated)", printable(typ), off, bs, size-off)
			return
		}
		if typ == "mdat" {
			mdats = append(mdats, [2]int64{off + hl, off + bs})
		}
		off += bs
	}
	inMdat := func(a, b int64) bool {
		for _, m := range mdats {
			if a >= m[0] && b <= m[1] {
				return true
			}
		}
		return false
	}

	var (
		// classic sample tables (first audio track)
		stsz            []uint32
		stszConst, nStz uint32
		haveStsz        bool
		stco            []uint64
		stsc            []mp4.StscEntry
		timescale       uint32
		duration        uint64
		codec           string

		// fragments
		trexSize, trexDur uint32
		moofOff, tfBase   int64
		tfSize, tfDur     uint32
		track             uint32
		fragRuns, fragBad int
		fragSamples       int
		fragDur           uint64
		next              = map[uint32]uint64{} // expected tfdt of the next fragment, per track
		seen              = map[uint32]bool{}
		gaps              int
		gapTicks          uint64
		lastSeq, seqJumps uint32
	)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		r.fail("seek: %v", err)
		return
	}
	_, err := mp4.ReadBoxStructure(newBufSeeker(f, 0, size), func(h *mp4.ReadHandle) (any, error) {
		payload := func() (mp4.IBox, error) {
			b, _, err := h.ReadPayload()
			return b, err
		}
		switch h.BoxInfo.Type {
		case mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(),
			mp4.BoxTypeStbl(), mp4.BoxTypeMvex(), mp4.BoxTypeTraf(), mp4.BoxTypeStsd():
			return h.Expand()
		case mp4.StrToBoxType("mp4a"), mp4.StrToBoxType("alac"):
			if codec == "" {
				codec = h.BoxInfo.Type.String()
			}
		case mp4.BoxTypeMdhd():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			if m := b.(*mp4.Mdhd); timescale == 0 {
				timescale = m.Timescale
				if m.GetVersion() == 1 {
					duration = m.DurationV1
				} else {
					duration = uint64(m.DurationV0)
				}
			}
		case mp4.BoxTypeStsz():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			if s := b.(*mp4.Stsz); !haveStsz {
				stsz, stszConst, nStz, haveStsz = s.EntrySize, s.SampleSize, s.SampleCount, true
			}
		case mp4.BoxTypeStco():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			if stco == nil {
				for _, o := range b.(*mp4.Stco).ChunkOffset {
					stco = append(stco, uint64(o))
				}
			}
		case mp4.BoxTypeCo64():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			if stco == nil {
				stco = b.(*mp4.Co64).ChunkOffset
			}
		case mp4.BoxTypeStsc():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			if stsc == nil {
				stsc = b.(*mp4.Stsc).Entries
			}
		case mp4.BoxTypeTrex():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			t := b.(*mp4.Trex)
			trexSize, trexDur = t.DefaultSampleSize, t.DefaultSampleDuration
		case mp4.BoxTypeMoof():
			moofOff = int64(h.BoxInfo.Offset)
			return h.Expand()
		case mp4.BoxTypeMfhd():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			seq := b.(*mp4.Mfhd).SequenceNumber
			if lastSeq != 0 && seq != lastSeq+1 {
				seqJumps++
			}
			lastSeq = seq
		case mp4.BoxTypeTfhd():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			t := b.(*mp4.Tfhd)
			fl := t.GetFlags()
			track = t.TrackID
			tfBase = moofOff // default-base-is-moof, or no base offset (first traf)
			if fl&0x000001 != 0 {
				tfBase = int64(t.BaseDataOffset)
			}
			tfSize, tfDur = trexSize, trexDur
			if fl&0x000010 != 0 {
				tfSize = t.DefaultSampleSize
			}
			if fl&0x000008 != 0 {
				tfDur = t.DefaultSampleDuration
			}
		case mp4.BoxTypeTfdt():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			t := b.(*mp4.Tfdt)
			at := uint64(t.BaseMediaDecodeTimeV0)
			if t.GetVersion() == 1 {
				at = t.BaseMediaDecodeTimeV1
			}
			if seen[track] && at != next[track] {
				gaps++
				if at > next[track] {
					gapTicks += at - next[track]
				}
			}
			seen[track], next[track] = true, at
		case mp4.BoxTypeTrun():
			b, err := payload()
			if err != nil {
				return nil, err
			}
			t := b.(*mp4.Trun)
			fl := t.GetFlags()
			start := tfBase
			if fl&0x000001 != 0 {
				start += int64(t.DataOffset)
			}
			var bytes int64
			var ticks uint64
			for i := uint32(0); i < t.SampleCount; i++ {
				sz, du := tfSize, tfDur
				if int(i) < len(t.Entries) {
					if fl&0x000200 != 0 {
						sz = t.Entries[i].SampleSize
					}
					if fl&0x000100 != 0 {
						du = t.Entries[i].SampleDuration
					}
				}
				bytes += int64(sz)
				ticks += uint64(du)
			}
			fragRuns++
			fragSamples += int(t.SampleCount)
			fragDur += ticks
			next[track] += ticks
			if !inMdat(start, start+bytes) {
				fragBad++
			}
		}
		return nil, nil
	})
	if err != nil {
		r.fail("box structure: %v", err)
		return
	}
	if codec != "" {
		r.Format += "/" + codec
	}
	if timescale > 0 {
		r.Seconds = float64(duration) / float64(timescale)
	}
	r.note("container check only, audio not decoded")

	if len(stco) == 0 && fragSamples > 0 {
		r.Format += "/fragmented"
		if timescale > 0 {
			r.Seconds = float64(fragDur) / float64(timescale)
		}
		if fragBad > 0 {
			r.fail("%d of %d fragments point outside mdat (truncated or damaged)", fragBad, fragRuns)
		}
		if gaps > 0 {
			if timescale > 0 {
				r.fail("%d gap(s) between fragments, %.1fs of audio missing", gaps, float64(gapTicks)/float64(timescale))
			} else {
				r.fail("%d gap(s) between fragments", gaps)
			}
		}
		if seqJumps > 0 {
			r.note("fragment sequence numbers jump %d time(s)", seqJumps)
		}
		if len(seen) == 0 {
			r.note("no tfdt: fragment continuity not checked")
		}
		return
	}
	if len(mdats) == 0 {
		r.fail("no mdat box (no audio data)")
		return
	}
	if len(stco) == 0 || len(stsc) == 0 || !haveStsz || (stsz == nil && stszConst == 0) {
		r.fail("sample tables missing (stco/stsc/stsz)")
		return
	}
	// walk chunks to sample extents
	var si uint32
	var bad, total int
	for ci := range stco {
		chunk := uint32(ci + 1)
		var per uint32
		for k := len(stsc) - 1; k >= 0; k-- {
			if stsc[k].FirstChunk <= chunk {
				per = stsc[k].SamplesPerChunk
				break
			}
		}
		o := int64(stco[ci])
		for j := uint32(0); j < per && si < nStz; j++ {
			sz := stszConst
			if stszConst == 0 {
				if int(si) >= len(stsz) {
					break
				}
				sz = stsz[si]
			}
			total++
			if !inMdat(o, o+int64(sz)) {
				bad++
			}
			o += int64(sz)
			si++
		}
	}
	if si < nStz {
		r.fail("chunk table covers %d of %d samples", si, nStz)
	}
	if bad > 0 {
		r.fail("%d of %d samples lie outside mdat (truncated or damaged)", bad, total)
	}
}

// printable keeps a box type readable in a message when it is garbage.
func printable(s string) string {
	for _, c := range []byte(s) {
		if c < 0x20 || c > 0x7e {
			return "?"
		}
	}
	return s
}
