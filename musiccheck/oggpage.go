package musiccheck

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Ogg framing (RFC 3533), shared by the container checks. The Vorbis path
// gets page CRCs from its decoder; formats with no pure-Go decoder (Opus)
// walk the pages here instead.

const (
	oggContinued = 0x01
	oggBOS       = 0x02
	oggEOS       = 0x04
)

var oggMagic = []byte("OggS")

// oggPage is one parsed page. Packets holds the packet pieces on the page,
// in order; the last one is unfinished when Open is true.
type oggPage struct {
	Offset  int64
	Flags   byte
	Granule int64
	Serial  uint32
	Seq     uint32
	Packets [][]byte
	Open    bool // the last packet continues on the next page
}

// errOggTrailing marks bytes after the last page that aren't a page.
var errOggTrailing = errors.New("not an Ogg page")

// oggReader reads pages one at a time and checks each page's CRC.
type oggReader struct {
	r    *bufio.Reader
	off  int64 // bytes consumed
	last int64 // where the latest call to next started
	hdr  [27]byte
	seg  [255]byte
}

func newOggReader(r io.Reader) *oggReader {
	return &oggReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// next returns the next page. io.EOF means a clean end at a page boundary;
// io.ErrUnexpectedEOF means the last page is cut short; errOggTrailing means
// the bytes at the current offset don't start a page; any other error is a
// damaged page (bad CRC, bad version).
func (o *oggReader) next() (*oggPage, error) {
	start := o.off
	o.last = start
	n, err := io.ReadFull(o.r, o.hdr[:])
	o.off += int64(n)
	if err == io.EOF {
		return nil, io.EOF
	}
	if !bytes.Equal(o.hdr[:4], oggMagic) {
		return nil, errOggTrailing
	}
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	if o.hdr[4] != 0 {
		return nil, fmt.Errorf("page at byte %d: Ogg version %d", start, o.hdr[4])
	}
	nseg := int(o.hdr[26])
	n, err = io.ReadFull(o.r, o.seg[:nseg])
	o.off += int64(n)
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	size := 0
	for _, s := range o.seg[:nseg] {
		size += int(s)
	}
	body := make([]byte, size)
	n, err = io.ReadFull(o.r, body)
	o.off += int64(n)
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}

	want := binary.LittleEndian.Uint32(o.hdr[22:26])
	h := o.hdr
	h[22], h[23], h[24], h[25] = 0, 0, 0, 0
	crc := oggCRC(0, h[:])
	crc = oggCRC(crc, o.seg[:nseg])
	crc = oggCRC(crc, body)
	if crc != want {
		return nil, fmt.Errorf("page at byte %d: CRC mismatch", start)
	}

	p := &oggPage{
		Offset:  start,
		Flags:   o.hdr[5],
		Granule: int64(binary.LittleEndian.Uint64(o.hdr[6:14])),
		Serial:  binary.LittleEndian.Uint32(o.hdr[14:18]),
		Seq:     binary.LittleEndian.Uint32(o.hdr[18:22]),
	}
	at, piece := 0, 0
	for i, s := range o.seg[:nseg] {
		piece += int(s)
		if s < 255 || i == nseg-1 {
			p.Packets = append(p.Packets, body[at:at+piece])
			at += piece
			piece = 0
		}
	}
	p.Open = nseg > 0 && o.seg[nseg-1] == 255
	return p, nil
}

// trailing counts the bytes from where the latest next call started to the
// end of a file of the given size: the junk after the last good page.
func (o *oggReader) trailing(size int64) int64 { return size - o.last }

// oggCRC is the Ogg page checksum: CRC-32, polynomial 0x04c11db7,
// MSB first, initial value 0, no final xor.
func oggCRC(crc uint32, b []byte) uint32 {
	for _, c := range b {
		crc = crc<<8 ^ oggCRCTable[byte(crc>>24)^c]
	}
	return crc
}

var oggCRCTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// sniffOggCodec reads the first packet of an Ogg file and names its codec
// ("opus", "vorbis", "flac", ...), or "" if it can't tell.
func sniffOggCodec(r io.ReaderAt) string {
	var b [64]byte
	n, _ := r.ReadAt(b[:], 0)
	if n < 28 || !bytes.Equal(b[:4], oggMagic) {
		return ""
	}
	at := 27 + int(b[26])
	if at >= n {
		return ""
	}
	data := b[at:n]
	switch {
	case bytes.HasPrefix(data, []byte("OpusHead")):
		return "opus"
	case bytes.HasPrefix(data, []byte("\x01vorbis")):
		return "vorbis"
	case bytes.HasPrefix(data, []byte("\x7fFLAC")):
		return "flac"
	case bytes.HasPrefix(data, []byte("Speex   ")):
		return "speex"
	}
	return ""
}
