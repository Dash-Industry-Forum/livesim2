package app

import (
	"bytes"
	"io"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memFile is an io.Writer and io.WriterAt in memory.
type memFile []byte

func (m *memFile) Write(p []byte) (int, error) {
	*m = append(*m, p...)
	return len(p), nil
}

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || int(off)+len(p) > len(*m) {
		return 0, io.ErrShortWrite
	}
	return copy((*m)[off:], p), nil
}

// TestSidxSizes checks a segment with a sidx box that refers to a second sidx box and to media, and in which
// boxes of both chunks grow. The prft boxes stand for the media.
func TestSidxSizes(t *testing.T) {
	const prftGrowth = 4 // from version 0 to version 1
	const sidxGrowth = 8
	prft := func() *mp4.PrftBox { return mp4.CreatePrftBox(0, 0, 1, 0, 0) }
	grow := func(boxes ...*mp4.PrftBox) {
		for _, box := range boxes {
			box.Version = 1
		}
	}
	prftSize := uint32(prft().Size())
	child := &mp4.SidxBox{Version: 0, SidxRefs: []mp4.SidxRef{
		{ReferencedSize: 2 * prftSize},
		{ReferencedSize: prftSize},
		{ReferencedSize: 0},
	}}
	parent := &mp4.SidxBox{Version: 1, FirstOffset: uint64(prftSize), SidxRefs: []mp4.SidxRef{
		{ReferenceType: 1, ReferencedSize: uint32(child.Size()) + 3*prftSize},
		{ReferencedSize: prftSize},
	}}
	before, gap, c1, c2, c3, last, after := prft(), prft(), prft(), prft(), prft(), prft(), prft()

	var sizes sidxSizes
	var file memFile
	add := func(change func(), boxes ...mp4.Box) {
		inSizes := boxSizes(boxes)
		change()
		require.NoError(t, sizes.addChunk(boxes, inSizes))
		require.NoError(t, sizes.rewrite(&file))
		for _, box := range boxes {
			require.NoError(t, box.Encode(&file))
		}
	}
	readSidxs := func() []*mp4.SidxBox {
		f, err := mp4.DecodeFile(bytes.NewReader(file))
		require.NoError(t, err)
		var sidxs []*mp4.SidxBox
		for _, box := range f.Children {
			if sidx, ok := box.(*mp4.SidxBox); ok {
				sidxs = append(sidxs, sidx)
			}
		}
		require.Len(t, sidxs, 2)
		return sidxs
	}
	refSizes := func(sidx *mp4.SidxBox) []uint32 {
		var refs []uint32
		for _, ref := range sidx.SidxRefs {
			refs = append(refs, ref.ReferencedSize)
		}
		return refs
	}
	childSize := uint32(child.Size())

	add(func() { grow(before, gap, c1); child.Version = 1 }, mp4.NewFreeBox(make([]byte, 3)), before, parent, gap, child, c1)
	got := readSidxs()
	assert.Equal(t, uint64(prftSize+prftGrowth), got[0].FirstOffset, "a box before the first reference grew")
	assert.Equal(t, []uint32{childSize + 3*prftSize + sidxGrowth + prftGrowth, prftSize}, refSizes(got[0]))
	assert.Equal(t, []uint32{2*prftSize + prftGrowth, prftSize, 0}, refSizes(got[1]))

	add(func() {}, c2)
	assert.Equal(t, got, readSidxs(), "nothing grew")

	add(func() { grow(c3, last, after) }, c3, last, after)
	got = readSidxs()
	assert.Equal(t, uint64(prftSize+prftGrowth), got[0].FirstOffset)
	assert.Equal(t, []uint32{childSize + 3*prftSize + sidxGrowth + 2*prftGrowth, prftSize + prftGrowth}, refSizes(got[0]))
	assert.Equal(t, []uint32{2*prftSize + prftGrowth, prftSize + prftGrowth, 0}, refSizes(got[1]))
	assert.Len(t, file, int(sizes.outPos))
}

// TestSidxSizesShrunkBox checks that a box that has shrunk is an error.
func TestSidxSizesShrunkBox(t *testing.T) {
	prft := mp4.CreatePrftBox(1, 0, 1, 0, 0)
	inSizes := boxSizes([]mp4.Box{prft})
	prft.Version = 0
	var sizes sidxSizes
	assert.EqualError(t, sizes.addChunk([]mp4.Box{prft}, inSizes), "prft box has shrunk from 32 to 28 bytes")
}
