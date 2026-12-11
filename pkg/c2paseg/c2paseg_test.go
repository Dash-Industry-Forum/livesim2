// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The unsigned input is the raw testpic_2s segments of the VSI package's fixtures.
const rawDir = "../c2pavsi/testdata"

type rawTrack struct {
	init  []byte
	segs  [][]byte
	seqNr []uint64
}

func readRaw(t *testing.T, rep string) rawTrack {
	t.Helper()
	dir := filepath.Join(rawDir, rep, "raw")
	init, err := os.ReadFile(filepath.Join(dir, "init.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	tr := rawTrack{init: init}
	for _, f := range files {
		seg, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.ParseUint(strings.TrimSuffix(filepath.Base(f), ".m4s"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		tr.segs = append(tr.segs, seg)
		tr.seqNr = append(tr.seqNr, n)
	}
	return tr
}

// testCA is a root CA that issues test signing certificates.
type testCA struct {
	cert *x509.Certificate
	key  crypto.Signer
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "c2paseg test root", Organization: []string{"livesim2 test"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// issue returns a certificate for pub, issued by parent (the CA itself if nil).
func (ca *testCA) issue(t *testing.T, pub crypto.PublicKey, cn string, isCA bool, parent *x509.Certificate,
	parentKey crypto.Signer) *x509.Certificate {
	t.Helper()
	if parent == nil {
		parent, parentKey = ca.cert, ca.key
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"livesim2 test"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
	}
	if isCA {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		tmpl.KeyUsage = x509.KeyUsageCertSign
		tmpl.ExtKeyUsage = nil
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func generateKey(t *testing.T, alg string) crypto.Signer {
	t.Helper()
	var key crypto.Signer
	var err error
	switch alg {
	case "ed25519":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case "es256":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ps256":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("unknown algorithm %s", alg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newTestSigner returns a signer for alg with a certificate from ca, through an
// intermediate CA if withIntermediate is set.
func newTestSigner(t *testing.T, ca *testCA, alg string, withIntermediate bool) *Signer {
	t.Helper()
	key := generateKey(t, alg)
	var chain []*x509.Certificate
	if withIntermediate {
		interKey := generateKey(t, "es256")
		inter := ca.issue(t, interKey.Public(), "c2paseg test intermediate", true, nil, nil)
		chain = []*x509.Certificate{ca.issue(t, key.Public(), "c2paseg test signer", false, inter, interKey), inter}
	} else {
		chain = []*x509.Certificate{ca.issue(t, key.Public(), "c2paseg test signer", false, nil, nil)}
	}
	s, err := NewSigner(key, chain)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newTestStream(t *testing.T, s *Signer, streamID string) *Stream {
	t.Helper()
	st, err := NewStream(StreamConfig{
		Signer:            s,
		Secret:            []byte("c2paseg test secret"),
		StreamID:          streamID,
		Generator:         GeneratorInfo{Name: "livesim2 c2paseg test", Version: "0"},
		DigitalSourceType: "http://cv.iptc.org/newscodes/digitalsourcetype/algorithmicMedia",
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func validationCode(err error) string {
	ve, ok := errors.AsType[*ValidationError](err)
	if !ok {
		return ""
	}
	return ve.Code
}

func TestSignAndVerify(t *testing.T) {
	ca := newTestCA(t)
	cases := []struct {
		alg              string
		intermediate     bool
		deterministic    bool
		wantAlgorithmStr string
	}{
		{"ed25519", false, true, "EdDSA"},
		{"ed25519", true, true, "EdDSA"},
		{"es256", false, true, "ES256"},
		{"ps256", false, false, "PS256"},
	}
	for _, c := range cases {
		name := c.alg
		if c.intermediate {
			name += "-intermediate"
		}
		t.Run(name, func(t *testing.T) {
			st := newTestStream(t, newTestSigner(t, ca, c.alg, c.intermediate), "test-stream")
			opts := VerifyOptions{Roots: ca.pool}
			for _, rep := range []string{"V300", "A48"} {
				tr := readRaw(t, rep)
				signedInit, err := st.SignInit(rep, tr.init)
				if err != nil {
					t.Fatal(err)
				}
				m, err := Verify(signedInit, opts)
				if err != nil {
					t.Fatalf("init: %v", err)
				}
				if m.ID != st.InitManifestID(rep) || m.Segment != nil {
					t.Errorf("init manifest %s, segment %v", m.ID, m.Segment)
				}
				if got := m.Algorithm.String(); !strings.Contains(got, c.wantAlgorithmStr) {
					t.Errorf("algorithm %s, want %s", got, c.wantAlgorithmStr)
				}
				var v StreamValidator
				v.Options = opts
				for i, seg := range tr.segs {
					n := tr.seqNr[i]
					signed, err := st.SignSegment(rep, seg, n, i == 0)
					if err != nil {
						t.Fatal(err)
					}
					m, err := v.Validate(signed)
					if err != nil {
						t.Fatalf("%s segment %d: %v", rep, n, err)
					}
					if m.ID != st.ManifestID(rep, n) || m.Segment.SequenceNumber != n ||
						m.Segment.StreamID != "test-stream" || m.Segment.ContinuityMethod != ContinuityManifestID {
						t.Errorf("segment %d: manifest %+v, live %+v", n, m, m.Segment)
					}
					wantPrev := ""
					if i > 0 {
						wantPrev = st.ManifestID(rep, n-1)
					}
					if m.Segment.PreviousManifestID != wantPrev {
						t.Errorf("segment %d: previousManifestId %q, want %q", n, m.Segment.PreviousManifestID, wantPrev)
					}
					// The box goes in right after styp, and the rest is unchanged.
					box := m.BoxSize
					if !bytes.Equal(signed[:24], seg[:24]) || !bytes.Equal(signed[24+box:], seg[24:]) {
						t.Errorf("segment %d: C2PA box not inserted after styp", n)
					}
					again, err := st.SignSegment(rep, seg, n, i == 0)
					if err != nil {
						t.Fatal(err)
					}
					if c.deterministic != bytes.Equal(signed, again) {
						t.Errorf("segment %d: deterministic = %v, want %v", n, bytes.Equal(signed, again), c.deterministic)
					}
				}
			}
		})
	}
}

func TestBoxSize(t *testing.T) {
	ca := newTestCA(t)
	st := newTestStream(t, newTestSigner(t, ca, "ed25519", false), "test-stream")
	tr := readRaw(t, "A48")
	signed, err := st.SignSegment("A48", tr.segs[1], tr.seqNr[1], false)
	if err != nil {
		t.Fatal(err)
	}
	// One Ed25519 leaf certificate (about 0.4 kB) and no padding keep the box near 1.7 kB.
	added := len(signed) - len(tr.segs[1])
	if added > 2000 {
		t.Errorf("C2PA box adds %d bytes", added)
	}
	t.Logf("Ed25519, one certificate: %d bytes per segment", added)
}

func TestTamper(t *testing.T) {
	ca := newTestCA(t)
	st := newTestStream(t, newTestSigner(t, ca, "ed25519", false), "tamper-stream")
	tr := readRaw(t, "A48")
	signed, err := st.SignSegment("A48", tr.segs[1], tr.seqNr[1], false)
	if err != nil {
		t.Fatal(err)
	}
	flip := func(at int) []byte {
		out := bytes.Clone(signed)
		out[at] ^= 0x01
		return out
	}
	cases := []struct {
		desc     string
		data     []byte
		wantCode string
	}{
		{"media sample", flip(len(signed) - 1), "assertion.bmffHash.mismatch"},
		{"styp brand", flip(8), "assertion.bmffHash.mismatch"},
		{"live segment assertion", flip(bytes.Index(signed, []byte("tamper-stream"))), "assertion.hashedURI.mismatch"},
		{"claim", flip(bytes.Index(signed, []byte("instanceID")) + 2), "claimSignature.mismatch"},
		{"missing", tr.segs[1], "livevideo.segment.invalid"},
	}
	for _, c := range cases {
		_, err := Verify(c.data, VerifyOptions{Roots: ca.pool})
		if got := validationCode(err); got != c.wantCode {
			t.Errorf("%s: got %q (%v), want %q", c.desc, got, err, c.wantCode)
		}
	}
	other := newTestCA(t)
	if _, err := Verify(signed, VerifyOptions{Roots: other.pool}); validationCode(err) != "signingCredential.untrusted" {
		t.Errorf("other trust anchor: %v", err)
	}
}

func TestStreamValidator(t *testing.T) {
	ca := newTestCA(t)
	signer := newTestSigner(t, ca, "ed25519", false)
	st := newTestStream(t, signer, "stream-a")
	stB := newTestStream(t, signer, "stream-b")
	seg := readRaw(t, "A48").segs[0]
	const base = 1000
	sign := func(st *Stream, n uint64) []byte {
		out, err := st.SignSegment("A48", seg, n, n == base)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	cases := []struct {
		desc  string
		segs  [][]byte
		codes []string // per segment, "" for valid
	}{
		{"chain from the start", [][]byte{sign(st, base), sign(st, base+1), sign(st, base+2)}, []string{"", "", ""}},
		{"join mid-stream", [][]byte{sign(st, base+5), sign(st, base+6)}, []string{"", ""}},
		{"lost segment, then recovery", [][]byte{sign(st, base+1), sign(st, base+3), sign(st, base+4)},
			[]string{"", "livevideo.segment.invalid", ""}},
		{"replay", [][]byte{sign(st, base+1), sign(st, base+1)}, []string{"", "livevideo.assertion.invalid"}},
		{"out of order", [][]byte{sign(st, base+2), sign(st, base+1)}, []string{"", "livevideo.assertion.invalid"}},
		{"stream switch", [][]byte{sign(st, base+1), sign(stB, base+2)}, []string{"", "livevideo.assertion.invalid"}},
		{"chain start after a predecessor", [][]byte{sign(st, base-1), sign(st, base)},
			[]string{"", "livevideo.continuityMethod.invalid"}},
	}
	for _, c := range cases {
		var v StreamValidator
		v.Options = VerifyOptions{Roots: ca.pool}
		for i, s := range c.segs {
			_, err := v.Validate(s)
			if got := validationCode(err); got != c.codes[i] {
				t.Errorf("%s, segment %d: got %q (%v), want %q", c.desc, i, got, err, c.codes[i])
			}
		}
	}

	if _, err := st.SignSegment("A48", seg, 0, false); err == nil {
		t.Error("segment 0 without chain start: no error")
	}
}

func TestManifestIDs(t *testing.T) {
	ca := newTestCA(t)
	signer := newTestSigner(t, ca, "ed25519", false)
	st := newTestStream(t, signer, "ids")
	uuidV4URN := regexp.MustCompile(`^urn:c2pa:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	ids := map[string]bool{}
	for _, id := range []string{
		st.ManifestID("V300", 1), st.ManifestID("V300", 2), st.ManifestID("A48", 1),
		st.InitManifestID("V300"), st.InitManifestID("A48"),
		newTestStream(t, signer, "other").ManifestID("V300", 1),
	} {
		if !uuidV4URN.MatchString(id) {
			t.Errorf("%s is not a urn:c2pa: UUID v4", id)
		}
		if ids[id] {
			t.Errorf("duplicate manifest ID %s", id)
		}
		ids[id] = true
	}
	if st.ManifestID("V300", 1) != newTestStream(t, signer, "ids").ManifestID("V300", 1) {
		t.Error("manifest ID differs between streams with the same secret and ID")
	}
	other, err := NewStream(StreamConfig{Signer: signer, Secret: []byte("another test secret"), StreamID: "ids",
		Generator: GeneratorInfo{Name: "x"}, DigitalSourceType: DigitalSourceTypeEmpty})
	if err != nil {
		t.Fatal(err)
	}
	if other.ManifestID("V300", 1) == st.ManifestID("V300", 1) {
		t.Error("manifest ID does not depend on the secret")
	}
}

func TestSignRejects(t *testing.T) {
	ca := newTestCA(t)
	st := newTestStream(t, newTestSigner(t, ca, "ed25519", false), "rejects")
	tr := readRaw(t, "A48")
	signed, err := st.SignSegment("A48", tr.segs[0], tr.seqNr[0], true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SignSegment("A48", signed, tr.seqNr[0], true); err == nil {
		t.Error("signing a signed segment: no error")
	}
	if _, err := st.SignInit("A48", tr.segs[0]); err == nil {
		t.Error("signing a media segment as init: no error")
	}
	// Set base-data-offset-present in the tfhd flags.
	abs := bytes.Clone(tr.segs[0])
	i := bytes.Index(abs, []byte("tfhd"))
	abs[i+7] |= 0x01
	if _, err := st.SignSegment("A48", abs, tr.seqNr[0], true); err == nil ||
		!strings.Contains(err.Error(), "base_data_offset") {
		t.Errorf("absolute base_data_offset: %v", err)
	}
}

// TestC2patoolFixtures verifies segments signed by c2patool (c2pa-rs), the reference
// implementation. See testdata/README.md.
func TestC2patoolFixtures(t *testing.T) {
	for _, alg := range []string{"ed25519", "ps256"} {
		dir := filepath.Join("testdata", "c2patool", alg, "A48")
		init, err := os.ReadFile(filepath.Join(dir, "init.mp4"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Verify(init, VerifyOptions{}); err != nil {
			t.Errorf("%s init: %v", alg, err)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*.m4s"))
		slices.Sort(files)
		if len(files) != 3 {
			t.Fatalf("%s: %d segments", alg, len(files))
		}
		var v StreamValidator
		for i, f := range files {
			seg, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			m, err := v.Validate(seg)
			if err != nil {
				t.Errorf("%s %s: %v", alg, filepath.Base(f), err)
				continue
			}
			if (m.Segment.PreviousManifestID == "") != (i == 0) {
				t.Errorf("%s %s: previousManifestId %q", alg, filepath.Base(f), m.Segment.PreviousManifestID)
			}
		}
	}
}

func TestBMFFHashExclusions(t *testing.T) {
	full := func(boxType string, version byte, flags [3]byte, body ...byte) []byte {
		return appendBox(nil, boxType, []byte{version, flags[0], flags[1], flags[2]}, body)
	}
	ftyp := appendBox(nil, "ftyp", []byte("isom"))
	mfhd := full("mfhd", 0, [3]byte{}, 0, 0, 0, 7)
	tfhd := full("tfhd", 0, [3]byte{0x02, 0, 0}, 0, 0, 0, 1)
	traf := appendBox(nil, "traf", tfhd)
	moof := appendBox(nil, "moof", mfhd, traf)
	mdat := appendBox(nil, "mdat", []byte("0123456789"))
	file := slices.Concat(ftyp, moof, mdat)
	offFtyp, offMoof, offMdat := 0, len(ftyp), len(ftyp)+len(moof)

	expected := func(parts ...any) []byte {
		h, _ := newHash("sha256")
		for _, p := range parts {
			switch v := p.(type) {
			case int:
				h.Write([]byte{0, 0, 0, 0, byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
			case []byte:
				h.Write(v)
			}
		}
		return h.Sum(nil)
	}
	u64 := func(v uint64) *uint64 { return &v }
	i64 := func(v int64) *int64 { return &v }
	moofHdr := moof[:8]
	cases := []struct {
		desc       string
		exclusions []Exclusion
		want       []byte
	}{
		{"nothing matches", []Exclusion{{XPath: "/mfra"}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, mdat)},
		{"whole root box", []Exclusion{{XPath: "/moof"}},
			expected(offFtyp, ftyp, offMdat, mdat)},
		{"nested box", []Exclusion{{XPath: "/moof/traf/tfhd"}},
			expected(offFtyp, ftyp, offMoof, slices.Concat(moofHdr, mfhd, traf[:8]), offMdat, mdat)},
		{"indexed node", []Exclusion{{XPath: "/moof[1]/mfhd[2]"}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, mdat)},
		{"subset", []Exclusion{{XPath: "/mdat", Subset: []Subset{{Offset: 8, Length: 4}, {Offset: 14, Length: 0}}}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, slices.Concat(mdat[:8], mdat[12:14]))},
		{"length mismatch", []Exclusion{{XPath: "/mdat", Length: u64(5)}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, mdat)},
		{"version and flags", []Exclusion{{XPath: "/moof/traf/tfhd", Version: i64(0), Flags: []byte{0x02, 0, 0}}},
			expected(offFtyp, ftyp, offMoof, slices.Concat(moofHdr, mfhd, traf[:8]), offMdat, mdat)},
		{"flags not exact", []Exclusion{{XPath: "/moof/traf/tfhd", Flags: []byte{0x02, 0, 0}, Exact: new(false)}},
			expected(offFtyp, ftyp, offMoof, slices.Concat(moofHdr, mfhd, traf[:8]), offMdat, mdat)},
		{"flags mismatch", []Exclusion{{XPath: "/moof/traf/tfhd", Flags: []byte{0x03, 0, 0}}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, mdat)},
		{"data match", []Exclusion{{XPath: "/mdat", Data: []DataMap{{Offset: 8, Value: []byte("0123")}}}},
			expected(offFtyp, ftyp, offMoof, moof)},
		{"data mismatch", []Exclusion{{XPath: "/mdat", Data: []DataMap{{Offset: 8, Value: []byte("x")}}}},
			expected(offFtyp, ftyp, offMoof, moof, offMdat, mdat)},
	}
	for _, c := range cases {
		got, err := bmffHash(file, c.exclusions, "sha256")
		if err != nil {
			t.Fatalf("%s: %v", c.desc, err)
		}
		if !bytes.Equal(got, c.want) {
			t.Errorf("%s: hash mismatch", c.desc)
		}
	}
}

// TestInteropOutput writes signed streams for checks with c2patool when C2PASEG_OUT names a
// directory. See testdata/README.md.
func TestInteropOutput(t *testing.T) {
	out := os.Getenv("C2PASEG_OUT")
	if out == "" {
		t.Skip("C2PASEG_OUT not set")
	}
	ca := newTestCA(t)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
	if err := os.WriteFile(filepath.Join(out, "c2pa-trust-list.pem"), root, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, alg := range []string{"ed25519", "es256", "ps256"} {
		st := newTestStream(t, newTestSigner(t, ca, alg, false), "interop-"+alg)
		for _, rep := range []string{"V300", "A48"} {
			tr := readRaw(t, rep)
			dir := filepath.Join(out, alg, rep)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			signedInit, err := st.SignInit(rep, tr.init)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "init.mp4"), signedInit, 0o644); err != nil {
				t.Fatal(err)
			}
			for i, seg := range tr.segs {
				signed, err := st.SignSegment(rep, seg, tr.seqNr[i], i == 0)
				if err != nil {
					t.Fatal(err)
				}
				name := strconv.FormatUint(tr.seqNr[i], 10) + ".m4s"
				if err := os.WriteFile(filepath.Join(dir, name), signed, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// TestExternalSegments verifies other signers' per-segment streams when C2PASEG_EXTERNAL
// names a directory: each file on its own, without trust anchors.
func TestExternalSegments(t *testing.T) {
	dir := os.Getenv("C2PASEG_EXTERNAL")
	if dir == "" {
		t.Skip("C2PASEG_EXTERNAL not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.m4s"))
	inits, _ := filepath.Glob(filepath.Join(dir, "*.mp4"))
	files = append(files, inits...)
	slices.Sort(files)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Verify(data, VerifyOptions{})
		if err != nil {
			t.Logf("%s: %v", filepath.Base(f), err)
			continue
		}
		seg := ""
		if m.Segment != nil {
			seg = m.Segment.StreamID + " " + strconv.FormatUint(m.Segment.SequenceNumber, 10) + " " + m.Segment.ContinuityMethod
		}
		t.Logf("%s: %v, %d-byte box, time-stamped %v, %s", filepath.Base(f), m.Algorithm, m.BoxSize, m.TimeStamped, seg)
	}
}

// TestSegmentSigner checks the manifest box after the last mdat: written in pieces of any
// size, the segment hashes as bmffHash hashes it, and the signed segment verifies and chains
// with segments signed by SignSegment.
func TestSegmentSigner(t *testing.T) {
	ca := newTestCA(t)
	st := newTestStream(t, newTestSigner(t, ca, "ed25519", false), "trailing")
	tr := readRaw(t, "V300")
	validator := StreamValidator{Options: VerifyOptions{Roots: ca.pool}}
	for i, seg := range tr.segs {
		var signed []byte
		if i == 1 { // the middle segment has its box at the front, the others at the end
			var err error
			signed, err = st.SignSegment("V300", seg, tr.seqNr[i], false)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			w, err := st.NewSegmentSigner("V300", tr.seqNr[i], false)
			if err != nil {
				t.Fatal(err)
			}
			for rest, size := seg, 1; len(rest) > 0; size = size*3 + 1 { // pieces of 1, 4, 13, ... bytes
				n := min(size, len(rest))
				if _, err := w.Write(rest[:n]); err != nil {
					t.Fatal(err)
				}
				rest = rest[n:]
			}
			box, err := w.ManifestBox()
			if err != nil {
				t.Fatal(err)
			}
			signed = append(slices.Clone(seg), box...)
			want, err := bmffHash(signed, requiredExclusions(), "sha256")
			if err != nil {
				t.Fatal(err)
			}
			if got := w.h.Sum(nil); !bytes.Equal(got, want) {
				t.Errorf("segment %d: streamed hash differs from bmffHash", tr.seqNr[i])
			}
		}
		m, err := validator.Validate(signed)
		if err != nil {
			t.Fatalf("segment %d: %v", tr.seqNr[i], err)
		}
		if m.ID != st.ManifestID("V300", tr.seqNr[i]) {
			t.Errorf("segment %d: manifest ID %s", tr.seqNr[i], m.ID)
		}
	}
}

func TestSegmentSignerRejects(t *testing.T) {
	ca := newTestCA(t)
	st := newTestStream(t, newTestSigner(t, ca, "ed25519", false), "trailing")
	seg := readRaw(t, "V300").segs[0]
	if _, err := st.NewSegmentSigner("V300", 0, false); err == nil {
		t.Error("segment 0 without chain start")
	}
	w, _ := st.NewSegmentSigner("V300", 5, false)
	if _, err := w.ManifestBox(); err == nil {
		t.Error("nothing written")
	}
	if _, err := w.Write(seg[:len(seg)-1]); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ManifestBox(); err == nil {
		t.Error("the segment ends inside a box")
	}
	w, _ = st.NewSegmentSigner("V300", 5, false)
	if _, err := w.Write([]byte{0, 0, 0, 0, 'f', 'r', 'e', 'e'}); err == nil {
		t.Error("a box of size 0")
	}
	w, _ = st.NewSegmentSigner("V300", 5, false)
	if _, err := w.Write([]byte{0, 0, 0, 4, 'f', 'r', 'e', 'e'}); err == nil {
		t.Error("a box smaller than its header")
	}
}
