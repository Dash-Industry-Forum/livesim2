// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
)

// c2paUUID is the extended type of the uuid box holding C2PA data (C2PA 2.5, A.5.1).
var c2paUUID = [16]byte{0xd8, 0xfe, 0xc3, 0xd6, 0x1b, 0x0e, 0x48, 0x3c, 0x92, 0x97, 0x58, 0x28, 0x87, 0x7e, 0xc4, 0x81}

// box is a box in an encoded BMFF byte slice.
type box struct {
	boxType string
	offset  int    // absolute offset in the file
	data    []byte // the whole box, header included
}

// headerSize returns the size of b's header (8, or 16 with a largesize).
func (b box) headerSize() int {
	if binary.BigEndian.Uint32(b.data) == 1 {
		return 16
	}
	return 8
}

// payload returns the box's content after its header. A uuid box's extended type is part of
// the payload.
func (b box) payload() []byte {
	return b.data[b.headerSize():]
}

// topLevelBoxes splits data into boxes. Trailing bytes too short for a box header are an
// error, as is a box that runs past the end of data.
func topLevelBoxes(data []byte) ([]box, error) {
	return boxesAt(data, 0)
}

// boxesAt splits data, which starts at absolute offset base, into boxes.
func boxesAt(data []byte, base int) ([]box, error) {
	var boxes []box
	for pos := 0; pos < len(data); {
		if len(data)-pos < 8 {
			return nil, fmt.Errorf("truncated box header at offset %d", base+pos)
		}
		size := uint64(binary.BigEndian.Uint32(data[pos:]))
		boxType := string(data[pos+4 : pos+8])
		minSize := uint64(8)
		switch size {
		case 0:
			size = uint64(len(data) - pos)
		case 1:
			if len(data)-pos < 16 {
				return nil, fmt.Errorf("truncated largesize at offset %d", base+pos)
			}
			size = binary.BigEndian.Uint64(data[pos+8:])
			minSize = 16
		}
		if size < minSize || size > uint64(len(data)-pos) {
			return nil, fmt.Errorf("box %q at offset %d has bad size %d", boxType, base+pos, size)
		}
		boxes = append(boxes, box{boxType: boxType, offset: base + pos, data: data[pos : pos+int(size)]})
		pos += int(size)
	}
	return boxes, nil
}

// children parses b's payload as a sequence of boxes. It only makes sense for container
// boxes without fields of their own.
func (b box) children() ([]box, error) {
	return boxesAt(b.payload(), b.offset+b.headerSize())
}

// isC2PABox reports whether b is a C2PA uuid box.
func isC2PABox(b box) bool {
	p := b.payload()
	return b.boxType == "uuid" && len(p) >= 16 && bytes.Equal(p[:16], c2paUUID[:])
}

// manifestBox returns a C2PA Manifest Box (C2PA 2.5, A.5.1): a uuid box with version and
// flags 0, box_purpose "manifest", a zero first_merkle_aux_offset and the Manifest Store.
func manifestBox(store []byte) []byte {
	return appendBox(nil, "uuid", c2paUUID[:], []byte{0, 0, 0, 0}, []byte("manifest\x00"),
		make([]byte, 8), store)
}

// manifestStore returns the C2PA Manifest Store bytes in a C2PA uuid box with box_purpose
// manifest: its first box, without any padding after it.
func manifestStore(b box) ([]byte, error) {
	p := b.payload()[16:]
	if len(p) < 4 {
		return nil, errors.New("C2PA box is truncated")
	}
	if p[0] != 0 {
		return nil, fmt.Errorf("C2PA box has version %d, not 0", p[0])
	}
	purpose, rest, ok := bytes.Cut(p[4:], []byte{0})
	if !ok {
		return nil, errors.New("C2PA box purpose is not terminated")
	}
	if string(purpose) != "manifest" {
		return nil, fmt.Errorf("unsupported C2PA box purpose %q", purpose)
	}
	if len(rest) < 8+8 {
		return nil, errors.New("C2PA box is truncated")
	}
	rest = rest[8:] // first_merkle_aux_offset
	size := binary.BigEndian.Uint32(rest)
	if size < 8 || uint64(size) > uint64(len(rest)) {
		return nil, errors.New("C2PA Manifest Store has a bad size")
	}
	return rest[:size], nil
}

// Exclusion is an exclusions-map entry of a bmff-hash-map (C2PA 2.5, 16.3.2.3).
type Exclusion struct {
	XPath   string    `cbor:"xpath"`
	Length  *uint64   `cbor:"length,omitempty"`
	Data    []DataMap `cbor:"data,omitempty"`
	Subset  []Subset  `cbor:"subset,omitempty"`
	Version *int64    `cbor:"version,omitempty"`
	Flags   []byte    `cbor:"flags,omitempty"`
	Exact   *bool     `cbor:"exact,omitempty"`
}

// DataMap is an exclusion's data match: value at offset from the start of the box.
type DataMap struct {
	Offset uint64 `cbor:"offset"`
	Value  []byte `cbor:"value"`
}

// Subset is a byte range of a box, relative to its start; length 0 runs to its end.
type Subset struct {
	Offset uint64 `cbor:"offset"`
	Length uint64 `cbor:"length"`
}

// BMFFHash is a c2pa.hash.bmff.v3 assertion (bmff-hash-map).
type BMFFHash struct {
	Exclusions []Exclusion `cbor:"exclusions"`
	Alg        string      `cbor:"alg,omitempty"`
	Hash       []byte      `cbor:"hash,omitempty"`
	Merkle     any         `cbor:"merkle,omitempty"`
	Name       string      `cbor:"name,omitempty"`
}

// requiredExclusions are the exclusions C2PA 2.5, A.5.5 requires: the whole C2PA uuid box
// and the mfra box. They are the only ones the builder writes.
func requiredExclusions() []Exclusion {
	return []Exclusion{
		{XPath: "/uuid", Data: []DataMap{{Offset: 8, Value: c2paUUID[:]}}},
		{XPath: "/mfra"},
	}
}

// newHash returns a hash for a C2PA hash algorithm identifier (C2PA 2.5, 12.1).
func newHash(alg string) (hash.Hash, error) {
	switch alg {
	case "sha256":
		return sha256.New(), nil
	case "sha384":
		return sha512.New384(), nil
	case "sha512":
		return sha512.New(), nil
	}
	return nil, fmt.Errorf("unsupported hash algorithm %q", alg)
}

// xpathNode is one step of an exclusion xpath: a box type and a 1-based index, 0 for any.
type xpathNode struct {
	boxType string
	index   int
}

func parseXPath(xpath string) ([]xpathNode, error) {
	if !strings.HasPrefix(xpath, "/") || strings.HasPrefix(xpath, "//") {
		return nil, fmt.Errorf("unsupported xpath %q", xpath)
	}
	var nodes []xpathNode
	for part := range strings.SplitSeq(xpath[1:], "/") {
		n := xpathNode{boxType: part}
		if i := strings.IndexByte(part, '['); i >= 0 {
			if !strings.HasSuffix(part, "]") {
				return nil, fmt.Errorf("bad xpath node %q", part)
			}
			idx, err := strconv.Atoi(part[i+1 : len(part)-1])
			if err != nil || idx < 1 {
				return nil, fmt.Errorf("bad xpath index in %q", part)
			}
			n.boxType, n.index = part[:i], idx
		}
		if len(n.boxType) != 4 {
			return nil, fmt.Errorf("xpath node %q is not a box 4cc", part)
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

// byteRange is a half-open range of absolute file offsets.
type byteRange struct{ start, end int }

// matchingBoxes returns the boxes among siblings that xpath nodes select, descending into
// container boxes for all but the last node.
func matchingBoxes(siblings []box, nodes []xpathNode) []box {
	var out []box
	counts := map[string]int{}
	for _, b := range siblings {
		counts[b.boxType]++
		n := nodes[0]
		if b.boxType != n.boxType || (n.index != 0 && counts[b.boxType] != n.index) {
			continue
		}
		if len(nodes) == 1 {
			out = append(out, b)
			continue
		}
		children, err := b.children()
		if err != nil {
			continue // not a container: nothing below it matches
		}
		out = append(out, matchingBoxes(children, nodes[1:])...)
	}
	return out
}

// excludedRanges returns the byte ranges that exclusions remove from the hash of the file
// made of roots, and the root boxes they exclude in their entirety.
func excludedRanges(roots []box, exclusions []Exclusion) ([]byteRange, map[int]bool, error) {
	var ranges []byteRange
	whole := map[int]bool{} // root box offsets excluded entirely
	for _, e := range exclusions {
		nodes, err := parseXPath(e.XPath)
		if err != nil {
			return nil, nil, err
		}
		for _, b := range matchingBoxes(roots, nodes) {
			if !exclusionMatches(b, e) {
				continue
			}
			end := b.offset + len(b.data)
			if len(e.Subset) == 0 {
				ranges = append(ranges, byteRange{b.offset, end})
				if len(nodes) == 1 {
					whole[b.offset] = true
				}
				continue
			}
			for _, s := range e.Subset {
				start := b.offset + int(min(s.Offset, uint64(len(b.data))))
				stop := end
				if s.Length != 0 {
					stop = b.offset + int(min(s.Offset+s.Length, uint64(len(b.data))))
				}
				if start < stop {
					ranges = append(ranges, byteRange{start, stop})
				}
			}
		}
	}
	return ranges, whole, nil
}

// exclusionMatches checks e's length, version, flags and data conditions against b.
func exclusionMatches(b box, e Exclusion) bool {
	if e.Length != nil && uint64(len(b.data)) != *e.Length {
		return false
	}
	p := b.payload()
	if e.Version != nil && (len(p) < 4 || int64(p[0]) != *e.Version) {
		return false
	}
	if len(e.Flags) > 0 {
		if len(e.Flags) != 3 || len(p) < 4 {
			return false
		}
		exact := e.Exact == nil || *e.Exact
		for i, f := range e.Flags {
			if (exact && p[1+i] != f) || (!exact && p[1+i]&f != f) {
				return false
			}
		}
	}
	for _, d := range e.Data {
		if d.Offset+uint64(len(d.Value)) > uint64(len(b.data)) ||
			!bytes.Equal(b.data[d.Offset:d.Offset+uint64(len(d.Value))], d.Value) {
			return false
		}
	}
	return true
}

// bmffHash computes a c2pa.hash.bmff.v3 hash of file (C2PA 2.5, 16.3.2.2): for each root box
// not excluded in its entirety, its 8-byte big-endian absolute offset followed by its bytes
// minus the excluded ranges.
func bmffHash(file []byte, exclusions []Exclusion, alg string) ([]byte, error) {
	roots, err := topLevelBoxes(file)
	if err != nil {
		return nil, err
	}
	ranges, whole, err := excludedRanges(roots, exclusions)
	if err != nil {
		return nil, err
	}
	h, err := newHash(alg)
	if err != nil {
		return nil, err
	}
	for _, b := range roots {
		if whole[b.offset] {
			continue
		}
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(b.offset)))
		writeExcept(h, b, ranges)
	}
	return h.Sum(nil), nil
}

// writeExcept writes b's bytes to h, leaving out the parts inside ranges.
func writeExcept(h hash.Hash, b box, ranges []byteRange) {
	start, end := b.offset, b.offset+len(b.data)
	var inside []byteRange
	for _, r := range ranges {
		if r.end > start && r.start < end {
			inside = append(inside, byteRange{max(r.start, start), min(r.end, end)})
		}
	}
	pos := start
	for pos < end {
		next := end // the start of the nearest range at or after pos
		skipTo := -1
		for _, r := range inside {
			if r.start <= pos && r.end > pos {
				skipTo = max(skipTo, r.end)
			} else if r.start > pos && r.start < next {
				next = r.start
			}
		}
		if skipTo >= 0 {
			pos = skipTo
			continue
		}
		h.Write(b.data[pos-start : next-start])
		pos = next
	}
}

// checkRelativeOffsets returns an error if a moof has a tfhd with an explicit
// base_data_offset: an absolute file offset that inserting a box before the moof would break.
func checkRelativeOffsets(roots []box) error {
	for _, moof := range roots {
		if moof.boxType != "moof" {
			continue
		}
		trafs, err := moof.children()
		if err != nil {
			return fmt.Errorf("moof: %w", err)
		}
		for _, traf := range trafs {
			if traf.boxType != "traf" {
				continue
			}
			kids, err := traf.children()
			if err != nil {
				return fmt.Errorf("traf: %w", err)
			}
			for _, tfhd := range kids {
				p := tfhd.payload()
				if tfhd.boxType == "tfhd" && len(p) >= 4 && p[3]&0x01 != 0 {
					return errors.New("tfhd has an absolute base_data_offset, which inserting the C2PA box would break")
				}
			}
		}
	}
	return nil
}
