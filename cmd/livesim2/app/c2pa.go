// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"slices"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/internal"
	"github.com/Dash-Industry-Forum/livesim2/pkg/c2pavsi"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/richardwooding/c2pa"
)

// C2PA Verifiable Segment Info (c2pa_vsi option). Experimental.
//
// The feature is off unless the server runs with the c2pa option. Then, when livesim2 loads
// an asset, it signs the init segment of each clear audio and video representation with a
// C2PA manifest (github.com/richardwooding/c2pa) whose c2pa.session-keys assertion announces
// a new Ed25519 session key. With c2pa_vsi, livesim2 serves that init segment and signs each
// media segment with the session key.
//
// The claim-signing certificate and key come from the c2pacert and c2pakey options. Without
// them, livesim2 creates a test CA and end-entity certificate at startup (c2paTestCA), which
// validators report as untrusted.
//
// Session keys and manifest IDs are created at startup, so they change when the server
// restarts and differ between server instances. Serve a stream from a single instance, and
// have players fetch the init segment again after a restart: segments signed after a restart
// don't validate against an init segment from before it.

// errC2PADisabled is returned when c2pa_vsi or c2pa_seg is requested from a server without
// the c2pa option.
var errC2PADisabled = errors.New("c2pa: C2PA is not enabled on this server (c2pa option)")

// errC2PAUnavailable is returned when c2pa_vsi is requested for a representation without a
// signed init segment and session key.
var errC2PAUnavailable = errors.New(
	"c2pa_vsi: no C2PA-signed init segment and session key for this representation")

// c2paValidityAfterStart is how long after server start the session keys and the generated
// test certificate stay valid. Session keys are not rotated, so it covers a long-running
// server.
const c2paValidityAfterStart = 365 * 24 * time.Hour

// c2paKeyCreatedAt is the createdAt of the session keys: the Unix epoch, the earliest media
// time livesim2 can serve (availabilityStartTime defaults to 0, and nowMS, nowDate and
// publishTime can ask for any time since). A validator that checks the key against a
// segment's presentation time (c2pa-org/specs-core#2620) then accepts every segment,
// including those from before a restart in a time-shift buffer of up to 48 hours.
var c2paKeyCreatedAt = time.Unix(0, 0).UTC()

// c2paCredentials are the claim signer for init segments and its end-entity certificate.
type c2paCredentials struct {
	signer *c2pa.Signer
	leaf   *x509.Certificate
}

// c2paRep holds a representation's signed init segment and its session key signer.
type c2paRep struct {
	init   []byte
	signer *c2pavsi.Signer
}

// loadC2PAKeyPair loads a claim-signing certificate chain and private key from PEM files. It
// returns no key if both paths are empty.
func loadC2PAKeyPair(certPath, keyPath string) (crypto.Signer, []*x509.Certificate, error) {
	switch {
	case certPath == "" && keyPath == "":
		return nil, nil, nil
	case certPath == "" || keyPath == "":
		return nil, nil, errors.New("c2pacert and c2pakey must be set together")
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("c2pa credentials: %w", err)
	}
	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, nil, errors.New("c2pa credentials: private key cannot sign")
	}
	var chain []*x509.Certificate
	for _, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, fmt.Errorf("c2pa credentials: %w", err)
		}
		chain = append(chain, cert)
	}
	return key, chain, nil
}

// newC2PACredentials returns the claim signer of c2pa_vsi's init segments: key and chain if
// key is set, otherwise a new ES256 key with a certificate from the test CA.
func newC2PACredentials(logger *slog.Logger, key crypto.Signer, chain []*x509.Certificate, ca *c2paTestCA) (*c2paCredentials, error) {
	if key == nil {
		var err error
		if key, chain, err = ca.es256Credentials(); err != nil {
			return nil, fmt.Errorf("c2pa test credentials: %w", err)
		}
		logger.Info("C2PA: signing init segments with a generated test certificate")
	}
	signer, err := c2pa.NewSigner(key, chain, c2pa.WithClaimGenerator("livesim2", internal.Version()))
	if err != nil {
		return nil, fmt.Errorf("c2pa signer: %w", err)
	}
	return &c2paCredentials{signer: signer, leaf: chain[0]}, nil
}

// c2paTestCAPath serves the test CA, for validators to use as a trust anchor.
const c2paTestCAPath = "/c2pa/testca.pem"

// c2paTestCAHandlerFunc serves the test CA as PEM. Validators that have it as a trust anchor
// report the test-signed manifests of c2pa_vsi and c2pa_seg as trusted.
func (s *Server) c2paTestCAHandlerFunc(w http.ResponseWriter, _ *http.Request) {
	if s.assetMgr.c2paCA == nil {
		http.Error(w, errC2PADisabled.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	if err := pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: s.assetMgr.c2paCA.cert.Raw}); err != nil {
		slog.Default().Error("c2pa test CA", "err", err)
	}
}

// c2paTestCA is the ES256 test CA that livesim2 creates at startup when C2PA is enabled. It
// issues the test claim-signing certificates of both c2pa_vsi and c2pa_seg, which validators
// report as untrusted unless they have the CA as a trust anchor.
type c2paTestCA struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

func newC2PATestCA() (*c2paTestCA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		Subject:               pkix.Name{Organization: []string{"livesim2"}, CommonName: "livesim2 C2PA test CA"},
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	ca := &c2paTestCA{key: key}
	if ca.cert, err = ca.create(tmpl, tmpl, &key.PublicKey); err != nil {
		return nil, err
	}
	return ca, nil
}

// create makes a certificate from tmpl, valid from an hour before now until a day after the
// session keys expire, signed by the CA as parent.
func (ca *c2paTestCA) create(tmpl, parent *x509.Certificate, pub crypto.PublicKey) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl.SerialNumber = serial
	tmpl.NotBefore = now.Add(-time.Hour)
	tmpl.NotAfter = now.Add(c2paValidityAfterStart + 24*time.Hour)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, ca.key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// issue returns an end-entity certificate for pub that meets the C2PA certificate profile. It
// has the id-kp-emailProtection EKU, as c2pa-rs's sample certificates do, which validators
// accept for claim signing.
func (ca *c2paTestCA) issue(pub crypto.PublicKey, commonName string) (*x509.Certificate, error) {
	return ca.create(&x509.Certificate{
		Subject:               pkix.Name{Organization: []string{"livesim2"}, CommonName: commonName},
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
		BasicConstraintsValid: true,
	}, ca.cert, pub)
}

// es256Credentials returns a new ES256 key and its certificate chain: the end-entity
// certificate and the CA.
func (ca *c2paTestCA) es256Credentials() (crypto.Signer, []*x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	leaf, err := ca.issue(&key.PublicKey, "livesim2 C2PA test signer")
	if err != nil {
		return nil, nil, err
	}
	return key, []*x509.Certificate{leaf, ca.cert}, nil
}

// signC2PAInit signs the representation's init segment with a new session key, so that
// c2pa_vsi can serve it. Only clear audio and video representations are signed, and only
// when C2PA is enabled (creds is not nil).
func (r *RepData) signC2PAInit(ctx context.Context, logger *slog.Logger, creds *c2paCredentials, assetPath string) error {
	if creds == nil || r.PreEncrypted || (r.ContentType != "audio" && r.ContentType != "video") {
		return nil
	}
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	kid := []byte(assetPath + "/" + r.ID)
	signedInit, signer, err := c2pavsi.SignInit(ctx, r.initBytes, c2pavsi.InitConfig{
		Signer:    creds.signer,
		Leaf:      creds.leaf,
		Seed:      seed,
		Kid:       kid,
		CreatedAt: c2paKeyCreatedAt,
		Validity:  time.Since(c2paKeyCreatedAt) + c2paValidityAfterStart,
		Title:     string(kid),
	})
	if err != nil {
		return err
	}
	r.c2pa = &c2paRep{init: signedInit, signer: signer}
	logger.Debug("C2PA VSI init signed", "rep", r.ID, "kid", string(kid), "manifestId", signer.ManifestID())
	return nil
}

// setC2PAEventIDs gives the VSI emsg boxes of each signed representation of the asset its
// own ids (c2pavsi.Signer.SetEventIDs), so that players don't merge the VSI events of
// different tracks for the same segment. Representations are numbered in ID order.
func (a *asset) setC2PAEventIDs() error {
	var ids []string
	for id, rep := range a.Reps {
		if rep.c2pa != nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for i, id := range ids {
		if err := a.Reps[id].c2pa.signer.SetEventIDs(uint32(i), uint32(len(ids))); err != nil {
			return err
		}
	}
	return nil
}

// signC2PASegment adds a VSI emsg box for the representation's session key to seg and
// returns the encoded segment. The time it took goes into a Server-Timing header.
func signC2PASegment(w http.ResponseWriter, seg *mp4.MediaSegment, meta segMeta) ([]byte, error) {
	if meta.rep.c2pa == nil {
		return nil, errC2PAUnavailable
	}
	start := time.Now()
	signed, err := meta.rep.c2pa.signer.SignSegment(seg, uint64(meta.newNr), meta.timescale, meta.newDur)
	if err != nil {
		return nil, err
	}
	setC2PAServerTiming(w, start)
	return signed, nil
}

// verifyC2PAConfig rejects options c2pa_vsi and c2pa_seg can't be combined with yet.
func verifyC2PAConfig(cfg *ResponseConfig) error {
	switch {
	case cfg.C2PAVSI && cfg.C2PASeg:
		return errors.New("c2pa: choose one method, c2pa_vsi or c2pa_seg")
	case cfg.C2PAAlg != "" && !cfg.C2PASeg:
		return errors.New("c2paalg needs c2pa_seg")
	case cfg.C2PASeg:
		return verifyC2PASegConfig(cfg)
	case !cfg.C2PAVSI:
		return nil
	}
	switch {
	case cfg.ChunkDurS != nil || cfg.SSRFlag:
		// The segment hash is only known once the whole segment exists.
		return errors.New("c2pa_vsi cannot be combined with chunked delivery (chunkdur, ssras)")
	case cfg.DRM != "":
		// Encrypted init segments are generated per request, not signed at load.
		return errors.New("c2pa_vsi cannot be combined with drm or eccp")
	case len(cfg.TimeSubsStpp) > 0 || len(cfg.TimeSubsWvtt) > 0 || cfg.TimeSubsStpc != nil || cfg.TimeSubsWvtc != nil:
		// Generated subtitle tracks have no signed init segment.
		return errors.New("c2pa_vsi cannot be combined with generated time subtitles")
	case cfg.InbandPS:
		// The signed init segments cannot get another sample entry.
		return errors.New("c2pa_vsi cannot be combined with inbandps")
	}
	return nil
}
