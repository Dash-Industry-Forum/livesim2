// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"bytes"
	"crypto"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/veraison/go-cose"
)

// ValidationError is a failed check, with the C2PA status code (C2PA 2.5, 14.3) that a
// validator reports for it.
type ValidationError struct {
	Code string
	Msg  string
	Err  error // the underlying failure, if any
}

func (e *ValidationError) Error() string {
	s := e.Code + ": " + e.Msg
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *ValidationError) Unwrap() error { return e.Err }

func fail(code, format string, args ...any) error {
	return &ValidationError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// LiveSegment is a c2pa.livevideo.segment assertion (C2PA 2.5, 15.4.2). Fields of other
// continuity methods are in Extra.
type LiveSegment struct {
	SequenceNumber     uint64
	StreamID           string
	ContinuityMethod   string
	PreviousManifestID string // empty if absent
	Extra              map[string]any
}

// Manifest describes a verified active manifest.
type Manifest struct {
	// ID is the manifest identifier (its label).
	ID         string
	InstanceID string
	// Algorithm is the claim signature algorithm.
	Algorithm cose.Algorithm
	// Chain is the signer's certificate chain from the x5chain header, end-entity first.
	Chain []*x509.Certificate
	// TimeStamped reports whether the claim signature carries a time-stamp. Time-stamps are
	// not verified.
	TimeStamped bool
	// Assertions lists the labels of the assertions the claim references.
	Assertions []string
	// Segment is the live media segment assertion, or nil if there is none.
	Segment *LiveSegment
	// BoxSize is the size of the C2PA Manifest Box.
	BoxSize int
}

// VerifyOptions configures Verify.
type VerifyOptions struct {
	// Roots are the trust anchors. If set, the signer's chain must verify to one of them;
	// otherwise the signer is not checked against any trust list.
	Roots *x509.CertPool
	// Time is the validation time for the certificate chain; zero means now.
	Time time.Time
}

// claimMap holds the fields of a c2pa.claim.v2 (and the deprecated c2pa.claim) that are
// checked here.
type claimMap struct {
	InstanceID string      `cbor:"instanceID"`
	Signature  string      `cbor:"signature"`
	Created    []hashedURI `cbor:"created_assertions"`
	Gathered   []hashedURI `cbor:"gathered_assertions"`
	Assertions []hashedURI `cbor:"assertions"` // c2pa.claim only
	Alg        string      `cbor:"alg"`
}

type hashedURI struct {
	URL  string `cbor:"url"`
	Alg  string `cbor:"alg"`
	Hash []byte `cbor:"hash"`
}

// Verify verifies the C2PA Manifest Box of a BMFF segment (an init or a media segment):
//
//   - the claim signature against the end-entity certificate of its x5chain, and with
//     opts.Roots, the chain against those trust anchors;
//   - every hashed URI of the claim against the assertion it references;
//   - the c2pa.hash.bmff.v3 hard binding against data, with any exclusions;
//   - that an actions assertion is present.
//
// Checks across segments are StreamValidator's. A failure is a *ValidationError.
func Verify(data []byte, opts VerifyOptions) (*Manifest, error) {
	roots, err := topLevelBoxes(data)
	if err != nil {
		return nil, fail("general.error", "%v", err)
	}
	var c2paBox *box
	hasMoov, hasMdat := false, false
	for i, b := range roots {
		switch {
		case b.boxType == "moov":
			hasMoov = true
		case b.boxType == "mdat":
			hasMdat = true
		case isC2PABox(b):
			if c2paBox != nil {
				return nil, fail("manifest.multipleParents", "more than one C2PA box")
			}
			c2paBox = &roots[i]
		}
	}
	if hasMoov && hasMdat {
		return nil, fail("livevideo.init.invalid", "init segment has an mdat box")
	}
	if c2paBox == nil {
		return nil, fail("livevideo.segment.invalid", "no C2PA Manifest Box")
	}
	storeBytes, err := manifestStore(*c2paBox)
	if err != nil {
		return nil, fail("manifest.malformed", "%v", err)
	}
	stores, err := topLevelBoxes(storeBytes)
	if err != nil || len(stores) != 1 {
		return nil, fail("manifest.malformed", "C2PA Manifest Store is not one JUMBF box")
	}
	store, err := parseSuperbox(stores[0])
	if err != nil || store.contentType != jumbfManifestStore || store.label != "c2pa" {
		return nil, fail("manifest.malformed", "no C2PA Manifest Store")
	}
	manifests, err := store.childSuperboxes()
	if err != nil {
		return nil, fail("manifest.malformed", "%v", err)
	}
	var active *jumbfBox
	for _, m := range manifests {
		switch m.contentType {
		case jumbfManifest, jumbfManifestOld:
			active = m
		case jumbfType("c2um"), jumbfType("c2cm"):
			return nil, fail("manifest.malformed", "update and compressed manifests are not supported")
		}
	}
	if active == nil {
		return nil, fail("claim.missing", "C2PA Manifest Store has no manifest")
	}
	m := &Manifest{ID: active.label, BoxSize: len(c2paBox.data)}

	claimBox, err := active.childOfType(jumbfClaim)
	if err != nil || claimBox == nil {
		return nil, fail("claim.missing", "manifest has no claim")
	}
	claimBytes := claimBox.content("cbor")
	var claim claimMap
	if err := cbor.Unmarshal(claimBytes, &claim); err != nil {
		return nil, fail("claim.malformed", "%v", err)
	}
	m.InstanceID = claim.InstanceID
	uris := slices.Concat(claim.Created, claim.Gathered, claim.Assertions)
	if claimBox.label == labelClaimV1 {
		claim.Created = claim.Assertions // v1 has no created/gathered split
	}
	if err := verifyClaimSignature(m, active, claimBytes, opts); err != nil {
		return nil, err
	}

	assertions := map[string][]byte{} // referenced assertions' CBOR content, by label
	created := map[string]bool{}
	for _, u := range claim.Created {
		created[assertionLabel(u.URL)] = true
	}
	for _, u := range uris {
		target, err := resolveURI(store, active, u.URL)
		if err != nil {
			return nil, fail("assertion.missing", "%s: %v", u.URL, err)
		}
		alg := u.Alg
		if alg == "" {
			alg = claim.Alg
		}
		h, err := newHash(alg)
		if err != nil {
			return nil, fail("algorithm.unsupported", "%v", err)
		}
		h.Write(target.contents)
		if !bytes.Equal(h.Sum(nil), u.Hash) {
			return nil, fail("assertion.hashedURI.mismatch", "%s", u.URL)
		}
		m.Assertions = append(m.Assertions, target.label)
		assertions[target.label] = target.content("cbor")
	}

	if err := verifyHardBinding(data, assertions, created, claim.Alg); err != nil {
		return nil, err
	}
	if assertions[LabelActions] == nil && assertions["c2pa.actions"] == nil {
		return nil, fail("claim.actions.missing", "no actions assertion")
	}
	if live, ok := assertions[LabelLiveSegment]; ok {
		if m.Segment, err = parseLiveSegment(live); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// assertionLabel returns the last path element of a JUMBF URI.
func assertionLabel(uri string) string {
	return uri[strings.LastIndexByte(uri, '/')+1:]
}

// resolveURI finds the superbox a self#jumbf URI points to: from the store if it starts with
// a slash, otherwise from the active manifest (C2PA 2.5, 9.4.2.1). A claim's assertions are
// in its own manifest, so an absolute URI must point into the active manifest.
func resolveURI(store, active *jumbfBox, uri string) (*jumbfBox, error) {
	path, ok := strings.CutPrefix(uri, "self#jumbf=")
	if !ok {
		return nil, errors.New("not a self#jumbf URI")
	}
	path, _, _ = strings.Cut(path, "&") // ignore &cbor= extensions
	if strings.Contains(path, "..") {
		return nil, errors.New("URI contains a .. sequence")
	}
	cur := active
	if rest, abs := strings.CutPrefix(path, "/"); abs {
		prefix := store.label + "/" + active.label + "/"
		after, ok := strings.CutPrefix(rest, prefix)
		if !ok {
			return nil, fmt.Errorf("URI is not in the active manifest /%s", prefix)
		}
		path = after
	}
	for part := range strings.SplitSeq(path, "/") {
		next, err := cur.child(part)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("no box labeled %q", part)
		}
		cur = next
	}
	return cur, nil
}

// verifyClaimSignature checks the claim signature (C2PA 2.5, 12.3 and 13.5) and fills in m's
// algorithm, chain and time-stamp flag.
func verifyClaimSignature(m *Manifest, active *jumbfBox, claim []byte, opts VerifyOptions) error {
	sigBox, err := active.childOfType(jumbfSignature)
	if err != nil || sigBox == nil {
		return fail("claimSignature.missing", "manifest has no claim signature")
	}
	var msg cose.Sign1Message
	if err := msg.UnmarshalCBOR(sigBox.content("cbor")); err != nil {
		return &ValidationError{Code: "claimSignature.mismatch", Msg: "bad COSE_Sign1", Err: err}
	}
	alg, err := msg.Headers.Protected.Algorithm()
	if err != nil {
		return &ValidationError{Code: "algorithm.unsupported", Msg: "no signature algorithm", Err: err}
	}
	m.Algorithm = alg
	chain, err := x5chain(msg.Headers)
	if err != nil {
		return &ValidationError{Code: "signingCredential.invalid", Msg: "x5chain", Err: err}
	}
	m.Chain = chain
	_, m.TimeStamped = msg.Headers.Unprotected["sigTst2"]
	if _, v1 := msg.Headers.Unprotected["sigTst"]; v1 {
		m.TimeStamped = true
	}
	pub, err := publicKey(chain[0])
	if err != nil {
		return &ValidationError{Code: "signingCredential.invalid", Msg: "end-entity key", Err: err}
	}
	msg.Payload = claim // detached content
	if err := msg.Verify(nil, coseVerifier{alg: alg, pub: pub}); err != nil {
		return &ValidationError{Code: "claimSignature.mismatch", Msg: "claim signature", Err: err}
	}
	if opts.Roots != nil {
		inter := x509.NewCertPool()
		for _, c := range chain[1:] {
			inter.AddCert(c)
		}
		_, err := chain[0].Verify(x509.VerifyOptions{Roots: opts.Roots, Intermediates: inter,
			CurrentTime: opts.Time, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
		if err != nil {
			return &ValidationError{Code: "signingCredential.untrusted", Msg: "certificate chain", Err: err}
		}
	}
	return nil
}

// x5chain returns the certificates of the one x5chain header: label 33 or, deprecated,
// "x5chain", in either bucket (C2PA 2.5, 13.5). The same label in both buckets is two
// credentials, which is malformed.
func x5chain(h cose.Headers) ([]*x509.Certificate, error) {
	var value any
	found := 0
	for _, bucket := range []map[any]any{h.Protected, h.Unprotected} {
		v, ok := bucket[cose.HeaderLabelX5Chain]
		if !ok {
			v, ok = bucket["x5chain"]
		}
		if ok {
			value = v
			found++
		}
	}
	switch found {
	case 0:
		return nil, errors.New("no x5chain header")
	case 2:
		return nil, errors.New("x5chain in both header buckets")
	}
	var ders [][]byte
	switch v := value.(type) {
	case []byte:
		ders = [][]byte{v}
	case []any:
		for _, e := range v {
			der, ok := e.([]byte)
			if !ok {
				return nil, errors.New("x5chain element is not a byte string")
			}
			ders = append(ders, der)
		}
	default:
		return nil, fmt.Errorf("x5chain has type %T", value)
	}
	if len(ders) == 0 {
		return nil, errors.New("empty x5chain")
	}
	var chain []*x509.Certificate
	for _, der := range ders {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		chain = append(chain, c)
	}
	return chain, nil
}

// oidRSASSAPSS identifies an RSA key restricted to RSASSA-PSS (RFC 4055), which crypto/x509
// does not parse.
var oidRSASSAPSS = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}

// publicKey returns cert's public key, including an RSA key with the RSASSA-PSS algorithm
// identifier, as in c2pa-rs's PS256 test certificates.
func publicKey(cert *x509.Certificate) (crypto.PublicKey, error) {
	if cert.PublicKey != nil {
		return cert.PublicKey, nil
	}
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		PublicKey asn1.BitString
	}
	if _, err := asn1.Unmarshal(cert.RawSubjectPublicKeyInfo, &spki); err != nil {
		return nil, err
	}
	if !spki.Algorithm.Algorithm.Equal(oidRSASSAPSS) {
		return nil, fmt.Errorf("unsupported public key algorithm %v", spki.Algorithm.Algorithm)
	}
	return x509.ParsePKCS1PublicKey(spki.PublicKey.RightAlign())
}

// verifyHardBinding checks the c2pa.hash.bmff.v3 assertion against data (C2PA 2.5, 14.12.2).
// It must be one of the claim's created assertions.
func verifyHardBinding(data []byte, assertions map[string][]byte, created map[string]bool, claimAlg string) error {
	label := LabelBMFFHash
	raw, ok := assertions[label]
	if !ok {
		label = "c2pa.hash.bmff.v2"
		raw, ok = assertions[label]
	}
	if !ok || !created[label] {
		return fail("claim.hardBindings.missing", "no BMFF hash among the created assertions")
	}
	var h BMFFHash
	if err := cbor.Unmarshal(raw, &h); err != nil {
		return &ValidationError{Code: "assertion.bmffHash.malformed", Msg: "decode", Err: err}
	}
	if len(h.Exclusions) == 0 {
		return fail("assertion.bmffHash.malformed", "no exclusions")
	}
	if h.Merkle != nil {
		return fail("assertion.bmffHash.malformed", "a live media segment's BMFF hash has no merkle field")
	}
	if len(h.Hash) == 0 {
		return fail("assertion.bmffHash.malformed", "no hash")
	}
	alg := h.Alg
	if alg == "" {
		alg = claimAlg
	}
	sum, err := bmffHash(data, h.Exclusions, alg)
	if err != nil {
		return &ValidationError{Code: "assertion.bmffHash.malformed", Msg: "hash", Err: err}
	}
	if !bytes.Equal(sum, h.Hash) {
		return fail("assertion.bmffHash.mismatch", "segment hash does not match")
	}
	return nil
}

func parseLiveSegment(data []byte) (*LiveSegment, error) {
	var fields map[string]any
	if err := cbor.Unmarshal(data, &fields); err != nil {
		return nil, &ValidationError{Code: "livevideo.assertion.invalid", Msg: "decode", Err: err}
	}
	ls := &LiveSegment{Extra: map[string]any{}}
	for k, v := range fields {
		var ok bool
		switch k {
		case "sequenceNumber":
			ls.SequenceNumber, ok = v.(uint64)
		case "streamId":
			ls.StreamID, ok = v.(string)
		case "continuityMethod":
			ls.ContinuityMethod, ok = v.(string)
		case "previousManifestId":
			ls.PreviousManifestID, ok = v.(string)
		default:
			ls.Extra[k], ok = v, true
		}
		if !ok {
			return nil, fail("livevideo.assertion.invalid", "%s has type %T", k, v)
		}
	}
	if _, ok := fields["sequenceNumber"]; !ok {
		return nil, fail("livevideo.assertion.invalid", "no sequenceNumber")
	}
	if ls.StreamID == "" {
		return nil, fail("livevideo.assertion.invalid", "no streamId")
	}
	return ls, nil
}

// ContinuityCheck checks a continuity method other than c2pa.manifestId between the previous
// segment's manifest (nil when there is none) and the current one.
type ContinuityCheck func(prev, cur *Manifest) error

// StreamValidator validates the media segments of one representation in order, with the
// checks of C2PA 2.5, 15.8.2 between consecutive segments. Use one per representation, and
// call Reset at a seek or a representation switch.
type StreamValidator struct {
	Options VerifyOptions
	// Continuity adds checks for implementer-defined continuity methods, by name. Segments
	// with other unknown methods fail with livevideo.continuityMethod.invalid.
	Continuity map[string]ContinuityCheck

	prev *Manifest
}

// Reset forgets the previous segment, so the next one is validated as a first segment.
func (v *StreamValidator) Reset() {
	v.prev = nil
}

// Validate verifies seg and checks it against the previously validated segment. A segment
// that fails resets the validator, so that the segments after it are validated as after a
// join instead of all failing.
//
// The first segment after a reset may lack previousManifestId: that is the chain start, or a
// join whose predecessor the validator never saw. C2PA 2.5 requires previousManifestId in
// every segment that uses c2pa.manifestId, but a stream's first segment has no predecessor to
// name.
func (v *StreamValidator) Validate(seg []byte) (*Manifest, error) {
	m, err := v.validate(seg)
	if err != nil {
		v.prev = nil
		return m, err
	}
	v.prev = m
	return m, nil
}

func (v *StreamValidator) validate(seg []byte) (*Manifest, error) {
	m, err := Verify(seg, v.Options)
	if err != nil {
		code := "livevideo.manifest.invalid"
		if ve, ok := errors.AsType[*ValidationError](err); ok && strings.HasPrefix(ve.Code, "livevideo.") {
			code = ve.Code
		}
		return nil, &ValidationError{Code: code, Msg: "manifest", Err: err}
	}
	ls := m.Segment
	if ls == nil {
		return m, fail("livevideo.segment.invalid", "no %s assertion", LabelLiveSegment)
	}
	prev := v.prev
	if prev != nil && prev.Segment != nil {
		if ls.SequenceNumber <= prev.Segment.SequenceNumber {
			return m, fail("livevideo.assertion.invalid", "sequenceNumber %d does not follow %d",
				ls.SequenceNumber, prev.Segment.SequenceNumber)
		}
		if ls.StreamID != prev.Segment.StreamID {
			return m, fail("livevideo.assertion.invalid", "streamId %q differs from %q", ls.StreamID, prev.Segment.StreamID)
		}
	}
	switch ls.ContinuityMethod {
	case "":
		return m, fail("livevideo.continuityMethod.invalid", "no continuityMethod")
	case ContinuityManifestID:
		if ls.PreviousManifestID == "" {
			if prev != nil {
				return m, fail("livevideo.continuityMethod.invalid", "no previousManifestId")
			}
			return m, nil
		}
		if prev != nil && ls.PreviousManifestID != prev.ID {
			return m, fail("livevideo.segment.invalid", "previousManifestId %s is not the previous manifest %s",
				ls.PreviousManifestID, prev.ID)
		}
	default:
		check, ok := v.Continuity[ls.ContinuityMethod]
		if !ok {
			return m, fail("livevideo.continuityMethod.invalid", "unsupported continuity method %q", ls.ContinuityMethod)
		}
		if err := check(prev, m); err != nil {
			return m, &ValidationError{Code: "livevideo.segment.invalid", Msg: ls.ContinuityMethod, Err: err}
		}
	}
	return m, nil
}
