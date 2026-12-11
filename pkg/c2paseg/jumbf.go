// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// JUMBF superbox content types (ISO/IEC 19566-5): a four-character code followed by the
// fixed suffix 0011-0010-8000-00AA00389B71 (C2PA 2.5, Table 2).
var (
	jumbfManifestStore = jumbfType("c2pa")
	jumbfManifest      = jumbfType("c2ma")
	jumbfManifestOld   = jumbfType("c2md") // deprecated standard manifest, read only
	jumbfAssertions    = jumbfType("c2as")
	jumbfClaim         = jumbfType("c2cl")
	jumbfSignature     = jumbfType("c2cs")
	jumbfCBOR          = jumbfType("cbor")
)

func jumbfType(fourCC string) [16]byte {
	var t [16]byte
	copy(t[:4], fourCC)
	copy(t[4:], []byte{0x00, 0x11, 0x00, 0x10, 0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71})
	return t
}

// JUMBF description box toggles (ISO/IEC 19566-5, A.3). C2PA requires Requestable and Label
// on every description box, and Private when it carries a salt (C2PA 2.5, 11.5.3.2).
const (
	toggleRequestable = 0x01
	toggleLabel       = 0x02
	toggleID          = 0x04
	toggleHash        = 0x08
	togglePrivate     = 0x10
)

// appendBox appends a box with the given type and payload.
func appendBox(dst []byte, boxType string, payload ...[]byte) []byte {
	size := 8
	for _, p := range payload {
		size += len(p)
	}
	dst = binary.BigEndian.AppendUint32(dst, uint32(size))
	dst = append(dst, boxType...)
	for _, p := range payload {
		dst = append(dst, p...)
	}
	return dst
}

// descriptionBox returns a JUMBF description box (jumd) with a label, and when salt is not
// empty, a C2PA salt box (c2sh) in its private field (C2PA 2.5, 9.4.2.3).
func descriptionBox(contentType [16]byte, label string, salt []byte) []byte {
	toggles := byte(toggleRequestable | toggleLabel)
	var private []byte
	if len(salt) > 0 {
		toggles |= togglePrivate
		private = appendBox(nil, "c2sh", salt)
	}
	payload := make([]byte, 0, 17+len(label)+1+len(private))
	payload = append(payload, contentType[:]...)
	payload = append(payload, toggles)
	payload = append(payload, label...)
	payload = append(payload, 0)
	payload = append(payload, private...)
	return appendBox(nil, "jumd", payload)
}

// superboxContents returns the contents of a JUMBF superbox: its description box followed
// by its content boxes. Hashed URIs hash exactly these bytes (C2PA 2.5, 9.4.2.3).
func superboxContents(contentType [16]byte, label string, salt []byte, children ...[]byte) []byte {
	contents := descriptionBox(contentType, label, salt)
	for _, c := range children {
		contents = append(contents, c...)
	}
	return contents
}

// superbox wraps superbox contents in a jumb box.
func superbox(contents []byte) []byte {
	return appendBox(nil, "jumb", contents)
}

// cborBox returns a JUMBF CBOR content box.
func cborBox(data []byte) []byte {
	return appendBox(nil, "cbor", data)
}

// jumbfBox is a parsed JUMBF superbox.
type jumbfBox struct {
	contentType [16]byte
	toggles     byte
	label       string
	salt        []byte
	contents    []byte // description box and content boxes: what a hashed URI hashes
	children    []box  // the boxes after the description box
}

// parseSuperbox parses a jumb box.
func parseSuperbox(b box) (*jumbfBox, error) {
	if b.boxType != "jumb" {
		return nil, fmt.Errorf("expected a jumb box, got %q", b.boxType)
	}
	contents := b.payload()
	boxes, err := topLevelBoxes(contents)
	if err != nil {
		return nil, fmt.Errorf("JUMBF superbox: %w", err)
	}
	if len(boxes) == 0 || boxes[0].boxType != "jumd" {
		return nil, errors.New("JUMBF superbox has no description box")
	}
	desc := boxes[0].payload()
	if len(desc) < 17 {
		return nil, errors.New("JUMBF description box is truncated")
	}
	j := &jumbfBox{toggles: desc[16], contents: contents, children: boxes[1:]}
	copy(j.contentType[:], desc[:16])
	rest := desc[17:]
	if j.toggles&toggleLabel != 0 {
		label, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, errors.New("JUMBF label is not terminated")
		}
		j.label, rest = string(label), after
	}
	if j.toggles&toggleID != 0 {
		if len(rest) < 4 {
			return nil, errors.New("JUMBF description box ID is truncated")
		}
		rest = rest[4:]
	}
	if j.toggles&toggleHash != 0 {
		if len(rest) < 32 {
			return nil, errors.New("JUMBF description box hash is truncated")
		}
		rest = rest[32:]
	}
	if j.toggles&togglePrivate != 0 && len(rest) > 0 {
		private, err := topLevelBoxes(rest)
		if err != nil {
			return nil, fmt.Errorf("JUMBF private field: %w", err)
		}
		for _, p := range private {
			if p.boxType == "c2sh" {
				j.salt = p.payload()
			}
		}
	}
	return j, nil
}

// childSuperboxes returns the jumb children of j, parsed.
func (j *jumbfBox) childSuperboxes() ([]*jumbfBox, error) {
	var out []*jumbfBox
	for _, c := range j.children {
		if c.boxType != "jumb" {
			continue
		}
		sb, err := parseSuperbox(c)
		if err != nil {
			return nil, err
		}
		out = append(out, sb)
	}
	return out, nil
}

// child returns j's child superbox with the given label, or nil.
func (j *jumbfBox) child(label string) (*jumbfBox, error) {
	children, err := j.childSuperboxes()
	if err != nil {
		return nil, err
	}
	for _, c := range children {
		if c.label == label {
			return c, nil
		}
	}
	return nil, nil
}

// childOfType returns j's first child superbox with the given content type, or nil.
func (j *jumbfBox) childOfType(contentType [16]byte) (*jumbfBox, error) {
	children, err := j.childSuperboxes()
	if err != nil {
		return nil, err
	}
	for _, c := range children {
		if c.contentType == contentType {
			return c, nil
		}
	}
	return nil, nil
}

// content returns the payload of j's first content box of the given type, or nil.
func (j *jumbfBox) content(boxType string) []byte {
	for _, c := range j.children {
		if c.boxType == boxType {
			return c.payload()
		}
	}
	return nil
}
