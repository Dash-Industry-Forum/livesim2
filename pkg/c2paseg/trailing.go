// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
)

// SegmentSigner signs a media segment that is written to it in order, as with chunked
// low-latency delivery, and makes a manifest box to send after the segment's last mdat.
//
// The box is excluded from the hash, and no hashed box comes after it, so its size can't
// change any offset in the hash. Each chunk can then be sent as soon as it is ready, and the
// box when the last one is: nothing waits for the signature but the box itself.
//
// This placement is experimental. C2PA 2.5, A.5.2 puts the box before the first mdat, and CMAF
// has no place for a box after the last fragment of a segment. c2pa-org/specifications#134
// proposes the change.
type SegmentSigner struct {
	s          *Stream
	repID      string
	seqNr      uint64
	chainStart bool
	h          hash.Hash
	pos        uint64 // bytes written
	header     []byte // the start of the current box, until it says whether the box is excluded
	remaining  uint64 // bytes left of the current box after header
	excluded   bool   // the current box is excluded from the hash
	err        error
}

// NewSegmentSigner returns a signer for the media segment of representation repID with
// sequence number seqNr, as SignSegment signs it.
func (s *Stream) NewSegmentSigner(repID string, seqNr uint64, chainStart bool) (*SegmentSigner, error) {
	if seqNr == 0 && !chainStart {
		return nil, errors.New("segment 0 has no previous segment")
	}
	return &SegmentSigner{s: s, repID: repID, seqNr: seqNr, chainStart: chainStart, h: sha256.New()}, nil
}

// Write hashes the next bytes of the segment. The bytes need not end at a box boundary.
func (w *SegmentSigner) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n := len(p)
	for len(p) > 0 {
		if w.remaining == 0 {
			p = w.readHeader(p)
			if w.err != nil {
				return 0, w.err
			}
			continue
		}
		k := min(uint64(len(p)), w.remaining)
		if !w.excluded {
			w.h.Write(p[:k])
		}
		p = p[k:]
		w.remaining -= k
		w.pos += k
	}
	return n, nil
}

// readHeader collects the start of a box from p, until it is long enough to decide whether the
// box is excluded, and returns the rest of p. The required exclusions are the C2PA uuid box,
// matched by its usertype at offset 8, and mfra (C2PA 2.5, A.5.5), which bmffHash matches the
// same way.
func (w *SegmentSigner) readHeader(p []byte) []byte {
	need := 8
	if len(w.header) >= 8 {
		switch {
		case string(w.header[4:8]) == "uuid":
			need = 24
		case binary.BigEndian.Uint32(w.header) == 1:
			need = 16
		}
	}
	k := min(need-len(w.header), len(p))
	w.header = append(w.header, p[:k]...)
	p = p[k:]
	if len(w.header) < need {
		return p
	}
	if need == 8 && (string(w.header[4:8]) == "uuid" || binary.BigEndian.Uint32(w.header) == 1) {
		return p // the header needs more bytes
	}
	size := uint64(binary.BigEndian.Uint32(w.header))
	switch size {
	case 0:
		w.err = errors.New("a box that extends to the end of the segment can't be streamed")
		return nil
	case 1:
		size = binary.BigEndian.Uint64(w.header[8:16])
	}
	if size < uint64(len(w.header)) {
		w.err = fmt.Errorf("box %q at %d is %d bytes, less than its header", w.header[4:8], w.pos, size)
		return nil
	}
	boxType := string(w.header[4:8])
	w.excluded = boxType == "mfra" || (boxType == "uuid" && bytes.Equal(w.header[8:24], c2paUUID[:]))
	if !w.excluded {
		w.h.Write(binary.BigEndian.AppendUint64(nil, w.pos))
		w.h.Write(w.header)
	}
	w.pos += uint64(len(w.header))
	w.remaining = size - uint64(len(w.header))
	w.header = w.header[:0]
	return p
}

// ManifestBox signs the segment written so far and returns the C2PA Manifest Box to send after
// it.
func (w *SegmentSigner) ManifestBox() ([]byte, error) {
	switch {
	case w.err != nil:
		return nil, w.err
	case w.remaining != 0 || len(w.header) != 0:
		return nil, fmt.Errorf("the segment ends inside a box, at byte %d", w.pos)
	case w.pos == 0:
		return nil, errors.New("no segment was written")
	}
	spec, err := w.s.segmentSpec(w.repID, w.seqNr, w.chainStart)
	if err != nil {
		return nil, err
	}
	return w.s.manifestBox(spec, w.h.Sum(nil), false)
}
