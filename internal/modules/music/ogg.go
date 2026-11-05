package music

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// oggOpusReader extracts raw Opus packets from an Ogg stream (as produced by `ffmpeg -f ogg -c:a libopus`).
// It handles packets laced across segments and pages, and skips the OpusHead/OpusTags header packets.
type oggOpusReader struct {
	r       *bufio.Reader
	pending [][]byte // complete packets parsed from the current page
	partial []byte   // packet continuing onto the next page
	header  [27]byte
}

func newOggOpusReader(r io.Reader) *oggOpusReader {
	return &oggOpusReader{r: bufio.NewReaderSize(r, 64*1024)}
}

var oggMagic = []byte("OggS")

// Next returns the next Opus audio packet, or io.EOF at end of stream.
func (o *oggOpusReader) Next() ([]byte, error) {
	for {
		for len(o.pending) > 0 {
			pkt := o.pending[0]
			o.pending = o.pending[1:]
			if bytes.HasPrefix(pkt, []byte("OpusHead")) || bytes.HasPrefix(pkt, []byte("OpusTags")) {
				continue
			}
			return pkt, nil
		}
		if err := o.readPage(); err != nil {
			return nil, err
		}
	}
}

func (o *oggOpusReader) readPage() error {
	if _, err := io.ReadFull(o.r, o.header[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return io.EOF
		}
		return err
	}
	if !bytes.Equal(o.header[:4], oggMagic) {
		return fmt.Errorf("ogg: bad capture pattern %q", o.header[:4])
	}
	if o.header[4] != 0 {
		return fmt.Errorf("ogg: unsupported version %d", o.header[4])
	}
	continued := o.header[5]&0x01 != 0
	if !continued {
		o.partial = nil // a previous unfinished packet was abandoned
	}
	nSegments := int(o.header[26])
	segTable := make([]byte, nSegments)
	if _, err := io.ReadFull(o.r, segTable); err != nil {
		return io.EOF
	}
	total := 0
	for _, s := range segTable {
		total += int(s)
	}
	body := make([]byte, total)
	if _, err := io.ReadFull(o.r, body); err != nil {
		return io.EOF
	}

	pkt := o.partial
	o.partial = nil
	offset := 0
	for _, s := range segTable {
		pkt = append(pkt, body[offset:offset+int(s)]...)
		offset += int(s)
		if s < 255 { // a lacing value < 255 terminates the packet
			o.pending = append(o.pending, pkt)
			pkt = nil
		}
	}
	if pkt != nil {
		o.partial = pkt
	}
	return nil
}
