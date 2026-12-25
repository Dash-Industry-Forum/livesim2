package chunkparser

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrChunkTooLarge is returned by Parse when a chunk would be larger than the maximum set
// with SetMaxChunkSize.
var ErrChunkTooLarge = errors.New("chunk too large")

// ErrBoxSize is returned by Parse for a top-level box with a size below 8, which includes the
// special sizes 0 (to the end of the file) and 1 (64-bit size).
var ErrBoxSize = errors.New("box size not supported")

// minGrowth is the smallest number of bytes by which the buffer grows.
const minGrowth = 32 * 1024

// MP4ChunkParser is a parser for fragmented mp4 content.
// The callback is called for an init segment and for each chunk (boxes ending with an mdat).
type MP4ChunkParser struct {
	r          io.Reader
	callBack   func(cd ChunkData) error
	boxCB      func(boxType string, box []byte) error
	buf        []byte
	contentEnd int
	eof        bool // r has returned io.EOF
	maxChunk   int  // maximum chunk size, 0 for no limit
}

// NewMP4ChunkParser creates a new MP4ChunkParser with an initial buffer.
// The buffer is grown as needed and can be retrieved for reuse with GetBuffer().
func NewMP4ChunkParser(r io.Reader, buf []byte, callback func(cd ChunkData) error) *MP4ChunkParser {
	return &MP4ChunkParser{
		r:        r,
		callBack: callback,
		buf:      buf,
	}
}

// SetMaxChunkSize limits the size of a chunk: the boxes up to and including an mdat, or all
// boxes of content without mdat, such as an init segment. Parse returns ErrChunkTooLarge as
// soon as a box header gives a larger size, before the data of the box is read.
// The default 0 means no limit.
func (p *MP4ChunkParser) SetMaxChunkSize(maxSize int) {
	p.maxChunk = maxSize
}

// SetBoxCallback sets a function that Parse calls with the type and bytes of each top-level
// box as soon as the box is complete, before the chunk it belongs to is sent. A receiver can
// use it to see from a styp box that a new segment starts, before the first chunk of that
// segment is complete, and so know that the segment before it is complete.
// The box bytes are only valid during the call.
func (p *MP4ChunkParser) SetBoxCallback(cb func(boxType string, box []byte) error) {
	p.boxCB = cb
}

// Parse parses mp4 content from a reader and sends it in parts via callback:
// init segments, and chunks that end with an mdat box.
// An init segment is detected by its moov box. It ends where the media that follows it
// starts, with a styp, sidx, ssix, prft, emsg or moof box, so that content that carries
// an init segment and media segments, such as a request that sends a whole track, gives
// the init segment on its own. Each media segment starts a new chunk.
// The parsing continues until EOF is reached, or an error occurs.
// The content must end with a complete box. Since the box sizes give the number of
// bytes to expect, content that ends inside a box, such as a segment that was cut
// short, gives io.ErrUnexpectedEOF. Box sizes 0 (to the end of the file) and 1
// (64-bit size) are not supported and give ErrBoxSize.
func (p *MP4ChunkParser) Parse() error {
	boxStart := 0 // start of the next box in buf
	cd := ChunkData{
		Start:         0,
		IsInitSegment: false,
		Data:          nil,
	}
	for {
		err := p.readUntil(boxStart + 8)
		if err == io.EOF {
			if p.contentEnd > boxStart {
				return fmt.Errorf("box header: %w", io.ErrUnexpectedEOF)
			}
			// EOF at the end of a box. Send any boxes after the last mdat.
			if p.contentEnd > 0 {
				cd.Data = p.buf[:p.contentEnd]
				return p.callBack(cd)
			}
			return nil
		}
		if err != nil {
			return err
		}
		size := int(binary.BigEndian.Uint32(p.buf[boxStart : boxStart+4]))
		boxType := string(p.buf[boxStart+4 : boxStart+8])
		if size < 8 {
			return fmt.Errorf("%w: %s box with size %d", ErrBoxSize, boxType, size)
		}
		if cd.IsInitSegment && startsMedia(boxType) {
			// The init segment ends where the media starts.
			err := p.emit(&cd, boxStart)
			if err != nil {
				return err
			}
			boxStart = 0
			continue
		}
		boxEnd := boxStart + size
		err = p.readUntil(boxEnd)
		if err == io.EOF {
			return fmt.Errorf("%s box with %d of %d bytes: %w", boxType, p.contentEnd-boxStart, size, io.ErrUnexpectedEOF)
		}
		if err != nil {
			return err
		}
		if p.boxCB != nil {
			err := p.boxCB(boxType, p.buf[boxStart:boxEnd])
			if err != nil {
				return err
			}
		}
		switch boxType {
		case "moov":
			cd.IsInitSegment = true
		case "mdat":
			// mdat is complete
			err := p.emit(&cd, boxEnd)
			if err != nil {
				return err
			}
			boxEnd = 0
		}
		boxStart = boxEnd
	}
}

// emit sends the first n bytes of the buffer via callback and removes them from the buffer.
func (p *MP4ChunkParser) emit(cd *ChunkData, n int) error {
	cd.Data = p.buf[:n]
	err := p.callBack(*cd)
	if err != nil {
		return err
	}
	cd.Start += uint32(n)
	cd.Data = nil
	cd.IsInitSegment = false
	copy(p.buf, p.buf[n:p.contentEnd])
	p.contentEnd -= n
	return nil
}

// startsMedia tells if a box of type boxType can start a media segment or chunk.
func startsMedia(boxType string) bool {
	switch boxType {
	case "styp", "sidx", "ssix", "prft", "emsg", "moof":
		return true
	default:
		return false
	}
}

// GetBuffer returns the buffer used by the parser.
// The buffer is resized as needed during parsing.
// The intention is to reuse the buffer for subsequent parsing
// of the same stream of segments to avoid unnecessary allocations.
func (p *MP4ChunkParser) GetBuffer() []byte {
	return p.buf
}

// readUntil reads from the reader until the contentEnd is reached.
// It returns io.EOF if the reader ends before that.
// The buffer grows as the data arrives, at most doubling, rather than to the contentEnd
// that a box header gives, so a box size that no data backs cannot allocate much memory.
func (p *MP4ChunkParser) readUntil(contentEnd int) error {
	if p.maxChunk > 0 && contentEnd > p.maxChunk {
		return fmt.Errorf("%w: %d bytes, more than %d", ErrChunkTooLarge, contentEnd, p.maxChunk)
	}
	for p.contentEnd < contentEnd {
		if p.eof {
			return io.EOF
		}
		if p.contentEnd == len(p.buf) {
			newBuf := make([]byte, min(contentEnd, max(2*len(p.buf), len(p.buf)+minGrowth)))
			copy(newBuf, p.buf[:p.contentEnd])
			p.buf = newBuf
		}
		n, err := p.r.Read(p.buf[p.contentEnd:min(contentEnd, len(p.buf))])
		p.contentEnd += n
		if err == io.EOF {
			p.eof = true
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// ChunkData provides a raw fmp4 chunk or an init segment.
// Start provides the offset in bytes of Data in the parsed content.
type ChunkData struct {
	Start         uint32
	IsInitSegment bool
	Data          []byte
}
