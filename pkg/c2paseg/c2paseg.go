// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

// Package c2paseg signs and verifies live media segments with per-segment C2PA Manifest
// Boxes, as defined in the Live Media chapter (15.4) of the C2PA 2.5 specification.
//
// Each media segment gets a C2PA Manifest Store in a uuid box right after its styp box. Its
// active manifest has:
//
//   - c2pa.hash.bmff.v3 over the segment, without a Merkle tree, excluding the C2PA uuid box;
//   - c2pa.livevideo.segment with the sequence number, the stream ID and, with the
//     c2pa.manifestId continuity method, the previous segment's manifest ID;
//   - c2pa.actions.v2 with one c2pa.created action.
//
// An init segment gets a manifest whose c2pa.hash.bmff.v3 covers its moov box, in a uuid box
// right after ftyp.
//
// For chunked delivery, a [SegmentSigner] hashes a media segment while it is sent and makes a
// manifest box to send after the segment's last mdat. That placement is experimental.
//
// A live segment can be built at any time, in any order and on any server instance, so
// [Stream] derives everything that would otherwise need state or randomness from a secret
// with HMAC-SHA256: the manifest IDs (UUID v4, as C2PA 2.5, 9.1 requires, which a keyed hash
// gives without the key being known), so that a segment's previousManifestId is computed from
// the previous sequence number without building that segment; the instance IDs; and the
// assertion salts. With a deterministic signature algorithm, the same segment signs to the
// same bytes on every request and every instance that shares the secret.
//
// The manifests have no padding and no time-stamp. [Verify] and [StreamValidator] check
// signed segments, including those of other signers.
package c2paseg

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/fxamacker/cbor/v2"
)

// Labels and values of the C2PA 2.5 structures written here.
const (
	LabelBMFFHash    = "c2pa.hash.bmff.v3"
	LabelLiveSegment = "c2pa.livevideo.segment"
	LabelActions     = "c2pa.actions.v2"
	labelClaim       = "c2pa.claim.v2"
	labelClaimV1     = "c2pa.claim"
	labelAssertions  = "c2pa.assertions"
	labelSignature   = "c2pa.signature"

	// ContinuityManifestID is the continuity method in which each segment names the previous
	// segment's manifest ID (C2PA 2.5, 15.4.2).
	ContinuityManifestID = "c2pa.manifestId"

	// DigitalSourceTypeEmpty is the digitalSourceType of an asset created with no digital
	// content, such as an init segment.
	DigitalSourceTypeEmpty = "http://c2pa.org/digitalsourcetype/empty"

	specVersion = "2.5.0"
	hashAlg     = "sha256"
)

// GeneratorInfo names the claim generator (C2PA 2.5, 10.2.3).
type GeneratorInfo struct {
	Name    string
	Version string
}

// StreamConfig configures a Stream.
type StreamConfig struct {
	// Signer signs the claims.
	Signer *Signer
	// Secret keys the derivation of manifest IDs, instance IDs and salts. All instances
	// serving a stream need the same secret to produce the same segments. At least 16 bytes.
	Secret []byte
	// StreamID is the streamId of the c2pa.livevideo.segment assertions, shared by all
	// representations of the stream.
	StreamID string
	// Generator is the claim generator.
	Generator GeneratorInfo
	// DigitalSourceType is the digitalSourceType of the media segments' c2pa.created action.
	DigitalSourceType string
}

// Stream signs the init and media segments of one live stream. It keeps no state between
// segments, so it is cheap to make one per request.
type Stream struct {
	cfg StreamConfig
	enc cbor.EncMode
}

// coreDetEnc encodes claims and assertions with the Core Deterministic Encoding of RFC 8949,
// 4.2.1, which C2PA 2.5, 10.1 requires.
var coreDetEnc = func() cbor.EncMode {
	enc, err := cbor.CoreDetEncOptions().EncMode()
	if err != nil {
		panic(err) // the options are fixed, so this cannot happen
	}
	return enc
}()

// NewStream returns a Stream for cfg.
func NewStream(cfg StreamConfig) (*Stream, error) {
	switch {
	case cfg.Signer == nil:
		return nil, errors.New("signer is required")
	case len(cfg.Secret) < 16:
		return nil, errors.New("secret must be at least 16 bytes")
	case cfg.StreamID == "":
		return nil, errors.New("stream ID is required")
	case cfg.Generator.Name == "":
		return nil, errors.New("claim generator name is required")
	case cfg.DigitalSourceType == "":
		return nil, errors.New("digitalSourceType is required")
	}
	return &Stream{cfg: cfg, enc: coreDetEnc}, nil
}

// derive returns HMAC-SHA256(secret, kind, stream ID, representation ID, n), each string
// length-prefixed so that different inputs never collide.
func (s *Stream) derive(kind, repID string, n uint64) []byte {
	mac := hmac.New(sha256.New, s.cfg.Secret)
	for _, str := range []string{kind, s.cfg.StreamID, repID} {
		mac.Write(binary.BigEndian.AppendUint32(nil, uint32(len(str))))
		mac.Write([]byte(str))
	}
	mac.Write(binary.BigEndian.AppendUint64(nil, n))
	return mac.Sum(nil)
}

// uuidV4 formats the first 16 bytes of b as a UUID with the version 4 and variant bits set.
func uuidV4(b []byte) string {
	var u [16]byte
	copy(u[:], b)
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// ManifestID returns the manifest ID of the media segment of representation repID with
// sequence number seqNr.
func (s *Stream) ManifestID(repID string, seqNr uint64) string {
	return "urn:c2pa:" + uuidV4(s.derive("manifest", repID, seqNr))
}

// InitManifestID returns the manifest ID of representation repID's init segment.
func (s *Stream) InitManifestID(repID string) string {
	return "urn:c2pa:" + uuidV4(s.derive("init-manifest", repID, 0))
}

// assertion is an assertion's label and CBOR content.
type assertion struct {
	label string
	data  []byte
}

// manifestSpec is what differs between the manifests of a stream.
type manifestSpec struct {
	label      string // manifest ID
	instanceID string
	saltKind   string // derivation kind for the assertion salts
	repID      string
	n          uint64
	assertions []assertion // all but the BMFF hash
}

// SignInit returns init with a C2PA Manifest Box inserted after its ftyp box. The manifest's
// c2pa.hash.bmff.v3 covers the whole init segment, moov included, and its c2pa.created action
// has the digitalSourceType "empty": an init segment holds no media samples.
func (s *Stream) SignInit(repID string, init []byte) ([]byte, error) {
	roots, err := topLevelBoxes(init)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 || roots[0].boxType != "ftyp" {
		return nil, errors.New("init segment does not start with ftyp")
	}
	for _, b := range roots {
		switch {
		case b.boxType == "mdat":
			return nil, errors.New("init segment has an mdat box")
		case isC2PABox(b):
			return nil, errors.New("init segment already has a C2PA box")
		}
	}
	actions, err := s.actions(DigitalSourceTypeEmpty)
	if err != nil {
		return nil, err
	}
	spec := manifestSpec{
		label:      s.InitManifestID(repID),
		instanceID: "urn:uuid:" + uuidV4(s.derive("init-instance", repID, 0)),
		saltKind:   "init-salt",
		repID:      repID,
		assertions: []assertion{{LabelActions, actions}},
	}
	return s.sign(init, len(roots[0].data), spec)
}

// SignSegment returns seg with a C2PA Manifest Box inserted after its styp box, or at its
// start if it has none. seqNr is the segment's sequence number, normally its mfhd
// sequence_number, which also identifies its manifest ID. chainStart marks the first segment
// of the stream, whose c2pa.livevideo.segment assertion has no previousManifestId.
//
// A segment whose tfhd boxes give an absolute base_data_offset is rejected, since moving its
// moof would break it. A sidx after styp needs no change: it refers to bytes after itself.
func (s *Stream) SignSegment(repID string, seg []byte, seqNr uint64, chainStart bool) ([]byte, error) {
	roots, err := topLevelBoxes(seg)
	if err != nil {
		return nil, err
	}
	insertAt := 0
	if len(roots) > 0 && roots[0].boxType == "styp" {
		insertAt = len(roots[0].data)
	}
	if slices.ContainsFunc(roots, isC2PABox) {
		return nil, errors.New("segment already has a C2PA box")
	}
	if err := checkRelativeOffsets(roots); err != nil {
		return nil, err
	}
	spec, err := s.segmentSpec(repID, seqNr, chainStart)
	if err != nil {
		return nil, err
	}
	return s.sign(seg, insertAt, spec)
}

// segmentSpec returns the manifest of a media segment, without its hash.
func (s *Stream) segmentSpec(repID string, seqNr uint64, chainStart bool) (manifestSpec, error) {
	actions, err := s.actions(s.cfg.DigitalSourceType)
	if err != nil {
		return manifestSpec{}, err
	}
	live := map[string]any{
		"sequenceNumber":   seqNr,
		"streamId":         s.cfg.StreamID,
		"continuityMethod": ContinuityManifestID,
	}
	if !chainStart {
		if seqNr == 0 {
			return manifestSpec{}, errors.New("segment 0 has no previous segment")
		}
		live["previousManifestId"] = s.ManifestID(repID, seqNr-1)
	}
	liveCBOR, err := s.enc.Marshal(live)
	if err != nil {
		return manifestSpec{}, err
	}
	return manifestSpec{
		label:      s.ManifestID(repID, seqNr),
		instanceID: "urn:uuid:" + uuidV4(s.derive("instance", repID, seqNr)),
		saltKind:   "salt",
		repID:      repID,
		n:          seqNr,
		assertions: []assertion{{LabelActions, actions}, {LabelLiveSegment, liveCBOR}},
	}, nil
}

func (s *Stream) actions(digitalSourceType string) ([]byte, error) {
	return s.enc.Marshal(map[string]any{"actions": []any{map[string]any{
		"action":            "c2pa.created",
		"digitalSourceType": digitalSourceType,
	}}})
}

// sign inserts the manifest box for spec into file at insertAt. The BMFF hash includes the
// offsets of the boxes after the manifest box, so its size must be known first: a
// placeholder with a zero hash and a zero signature, both of their final lengths, gives it.
// The file is hashed with the placeholder in place (the uuid box is excluded), and the real
// manifest then overwrites it.
func (s *Stream) sign(file []byte, insertAt int, spec manifestSpec) ([]byte, error) {
	placeholder, err := s.manifestBox(spec, make([]byte, sha256.Size), true)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(file)+len(placeholder))
	out = append(out, file[:insertAt]...)
	out = append(out, placeholder...)
	out = append(out, file[insertAt:]...)
	hash, err := bmffHash(out, requiredExclusions(), hashAlg)
	if err != nil {
		return nil, err
	}
	final, err := s.manifestBox(spec, hash, false)
	if err != nil {
		return nil, err
	}
	if len(final) != len(placeholder) {
		return nil, fmt.Errorf("manifest box is %d bytes, its placeholder %d", len(final), len(placeholder))
	}
	copy(out[insertAt:], final)
	return out, nil
}

// manifestBox builds the C2PA Manifest Box for spec with the given BMFF hash.
func (s *Stream) manifestBox(spec manifestSpec, hash []byte, placeholder bool) ([]byte, error) {
	exclusions := make([]any, 0, 2)
	for _, e := range requiredExclusions() {
		m := map[string]any{"xpath": e.XPath}
		if len(e.Data) > 0 {
			m["data"] = []any{map[string]any{"offset": e.Data[0].Offset, "value": e.Data[0].Value}}
		}
		exclusions = append(exclusions, m)
	}
	bmff, err := s.enc.Marshal(map[string]any{"exclusions": exclusions, "alg": hashAlg, "hash": hash})
	if err != nil {
		return nil, err
	}
	assertions := append(append([]assertion(nil), spec.assertions...), assertion{LabelBMFFHash, bmff})

	var store []byte
	var uris []any
	for _, a := range assertions {
		salt := s.derive(spec.saltKind+":"+a.label, spec.repID, spec.n)[:16]
		contents := superboxContents(jumbfCBOR, a.label, salt, cborBox(a.data))
		sum := sha256.Sum256(contents)
		uris = append(uris, map[string]any{"url": "self#jumbf=" + labelAssertions + "/" + a.label, "hash": sum[:]})
		store = append(store, superbox(contents)...)
	}
	assertionStore := superbox(superboxContents(jumbfAssertions, labelAssertions, nil, store))

	generator := map[string]any{"name": s.cfg.Generator.Name, "specVersion": specVersion}
	if s.cfg.Generator.Version != "" {
		generator["version"] = s.cfg.Generator.Version
	}
	claim, err := s.enc.Marshal(map[string]any{
		"instanceID":           spec.instanceID,
		"claim_generator_info": generator,
		"signature":            "self#jumbf=/c2pa/" + spec.label + "/" + labelSignature,
		"created_assertions":   uris,
		"alg":                  hashAlg,
	})
	if err != nil {
		return nil, err
	}
	sig, err := s.cfg.Signer.sign1(claim, placeholder)
	if err != nil {
		return nil, err
	}
	manifest := superbox(superboxContents(jumbfManifest, spec.label, nil,
		assertionStore,
		superbox(superboxContents(jumbfClaim, labelClaim, nil, cborBox(claim))),
		superbox(superboxContents(jumbfSignature, labelSignature, nil, cborBox(sig)))))
	return manifestBox(superbox(superboxContents(jumbfManifestStore, "c2pa", nil, manifest))), nil
}
