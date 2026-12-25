package app

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Eyevinn/mp4ff/mp4"
)

// sidxSizes corrects the sizes in the sidx boxes of a segment when other boxes of the segment
// grow, as a tfdt box does when its new time needs 64 bits. The chunks of a segment are stored
// as they arrive, so a chunk may grow after the sidx box that refers to it has been stored.
type sidxSizes struct {
	boxes  []*sidxRange
	inPos  uint64 // position of the next chunk in the received segment
	outPos uint64 // position of the next chunk in the stored segment
}

// sidxRange is a sidx box with the parts of the received segment that it refers to.
type sidxRange struct {
	box      *mp4.SidxBox
	outPos   uint64   // position of the box in the stored segment
	inEnd    uint64   // end of the box in the received segment
	refEnds  []uint64 // ends of the references in the received segment
	refStart uint64   // start of the first reference in the received segment
	isStored bool     // the box belongs to an earlier chunk
	isDirty  bool     // the stored box must be rewritten
}

// boxSizes returns the size of each box.
func boxSizes(boxes []mp4.Box) []uint64 {
	sizes := make([]uint64, len(boxes))
	for i, box := range boxes {
		sizes[i] = box.Size()
	}
	return sizes
}

// addChunk corrects the sidx boxes for the next chunk of the segment, which has the given boxes
// and had the sizes inSizes when it was received. It must be called when the boxes have their final
// sizes, and before the chunk is encoded. Boxes may grow, but it is an error if one has shrunk.
func (s *sidxSizes) addChunk(boxes []mp4.Box, inSizes []uint64) error {
	outSizes := boxSizes(boxes)
	for i, box := range boxes {
		if outSizes[i] < inSizes[i] {
			return fmt.Errorf("%s box has shrunk from %d to %d bytes", box.Type(), inSizes[i], outSizes[i])
		}
	}
	for _, r := range s.boxes {
		r.isStored = true
	}
	chunkInPos := s.inPos
	for i, box := range boxes {
		if sidx, ok := box.(*mp4.SidxBox); ok {
			s.boxes = append(s.boxes, newSidxRange(sidx, s.inPos+inSizes[i], s.outPos))
		}
		s.inPos += inSizes[i]
		s.outPos += outSizes[i]
	}
	pos := chunkInPos
	for i := range boxes {
		if growth := outSizes[i] - inSizes[i]; growth > 0 {
			for _, r := range s.boxes {
				r.grow(pos, growth)
			}
		}
		pos += inSizes[i]
	}
	return nil
}

// rewrite writes the changed sidx boxes of earlier chunks to the stored segment.
func (s *sidxSizes) rewrite(w io.WriterAt) error {
	for _, r := range s.boxes {
		if !r.isDirty {
			continue
		}
		var buf bytes.Buffer
		if err := r.box.Encode(&buf); err != nil {
			return fmt.Errorf("encode sidx: %w", err)
		}
		if _, err := w.WriteAt(buf.Bytes(), int64(r.outPos)); err != nil {
			return fmt.Errorf("rewrite sidx: %w", err)
		}
		r.isDirty = false
	}
	return nil
}

// newSidxRange returns the range of a sidx box that ends at inEnd in the received segment.
func newSidxRange(sidx *mp4.SidxBox, inEnd, outPos uint64) *sidxRange {
	r := &sidxRange{box: sidx, outPos: outPos, inEnd: inEnd, refStart: inEnd + sidx.FirstOffset}
	end := r.refStart
	for _, ref := range sidx.SidxRefs {
		end += uint64(ref.ReferencedSize)
		r.refEnds = append(r.refEnds, end)
	}
	return r
}

// grow increases the size of the reference that includes the box at pos in the received segment, or
// the offset of the first reference if the box is before it.
func (r *sidxRange) grow(pos, growth uint64) {
	if pos < r.inEnd {
		return
	}
	if pos < r.refStart {
		r.box.FirstOffset += growth
		r.isDirty = r.isStored
		return
	}
	for i, end := range r.refEnds {
		if pos < end {
			r.box.SidxRefs[i].ReferencedSize += uint32(growth)
			r.isDirty = r.isStored
			return
		}
	}
}
