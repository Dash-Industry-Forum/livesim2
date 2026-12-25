// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/internal"
	"github.com/Dash-Industry-Forum/livesim2/pkg/c2paseg"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/veraison/go-cose"
)

// C2PA per-segment manifests (c2pa_seg option). Experimental.
//
// With c2pa_seg, livesim2 signs each clear audio and video init and media segment with its
// own C2PA Manifest Box, by the per-segment method of C2PA 2.5, 15.4 (pkg/c2paseg). A media
// segment's manifest has a c2pa.hash.bmff.v3 hash of the segment and a c2pa.livevideo.segment
// assertion whose previousManifestId names the manifest of the segment before it. The
// manifest IDs are derived from a secret, the stream, the representation and the segment
// number, so each segment is signed on request, in any order and on any server instance,
// without state. The secret comes from the c2paseed option, or is random at startup.
//
// The claim-signing certificates are issued at startup by the test CA (c2paTestCA), one for
// each algorithm of c2paalg_, unless c2pacert and c2pakey give a key of that algorithm.

// c2paSegAlgs are the signing algorithms of the c2paalg_ URL option. The first is the default.
var c2paSegAlgs = []string{"ed25519", "es256", "ps256"}

// c2paSegDigitalSourceType is the digitalSourceType of the c2pa.created action of the media
// segments. livesim2 can't know how a source was made, and its test content is generated.
const c2paSegDigitalSourceType = "http://cv.iptc.org/newscodes/digitalsourcetype/algorithmicMedia"

// errC2PASegEncrypted is returned when c2pa_seg is requested for pre-encrypted content.
var errC2PASegEncrypted = errors.New("c2pa_seg: encrypted representations are not signed")

// errC2PASegIngest is returned when c2pa_seg is requested for CMAF ingest.
var errC2PASegIngest = errors.New("c2pa_seg cannot be combined with CMAF ingest")

// c2paSegCredentials are the claim signers of c2pa_seg, one per algorithm, and the secret that
// the manifest IDs are derived from.
type c2paSegCredentials struct {
	signers map[string]*c2paseg.Signer
	secret  []byte
}

// newC2PASegCredentials makes a test signer for each algorithm of c2paalg_, and lets key and
// chain, if key is set, sign for their own algorithm instead.
func newC2PASegCredentials(logger *slog.Logger, seed string, key crypto.Signer, chain []*x509.Certificate,
	ca *c2paTestCA) (*c2paSegCredentials, error) {
	creds := &c2paSegCredentials{signers: make(map[string]*c2paseg.Signer, len(c2paSegAlgs))}
	if seed != "" {
		sum := sha256.Sum256([]byte("livesim2 c2pa_seg\x00" + seed))
		creds.secret = sum[:]
	} else {
		creds.secret = make([]byte, 32)
		if _, err := rand.Read(creds.secret); err != nil {
			return nil, err
		}
		logger.Info("C2PA: c2pa_seg manifest IDs use a random secret; set --c2paseed to keep them across restarts")
	}
	for _, alg := range c2paSegAlgs {
		k, err := c2paSegTestKey(alg)
		if err != nil {
			return nil, fmt.Errorf("c2pa_seg %s test key: %w", alg, err)
		}
		leaf, err := ca.issue(k.Public(), "livesim2 C2PA test signer "+alg)
		if err != nil {
			return nil, fmt.Errorf("c2pa_seg %s test certificate: %w", alg, err)
		}
		// The x5chain leaves out the trust anchor.
		if creds.signers[alg], err = c2paseg.NewSigner(k, []*x509.Certificate{leaf}); err != nil {
			return nil, fmt.Errorf("c2pa_seg %s signer: %w", alg, err)
		}
	}
	if key != nil {
		signer, err := c2paseg.NewSigner(key, chain)
		if err != nil {
			return nil, fmt.Errorf("c2pa_seg: %w", err)
		}
		alg, ok := c2paSegAlgName(signer.Algorithm())
		if !ok {
			logger.Warn("C2PA: c2pa_seg can't sign with the c2pakey algorithm, so it uses test certificates",
				"alg", signer.Algorithm().String())
			return creds, nil
		}
		creds.signers[alg] = signer
		logger.Info("C2PA: c2pa_seg signs with the c2pacert certificate", "c2paalg", alg)
	}
	return creds, nil
}

// c2paSegTestKey returns a new private key for alg.
func c2paSegTestKey(alg string) (crypto.Signer, error) {
	switch alg {
	case "ed25519":
		_, key, err := ed25519.GenerateKey(rand.Reader)
		return key, err
	case "es256":
		return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ps256":
		return rsa.GenerateKey(rand.Reader, 2048)
	}
	return nil, fmt.Errorf("unknown algorithm %q", alg)
}

// c2paSegAlgName returns the c2paalg_ name of a COSE algorithm.
func c2paSegAlgName(alg cose.Algorithm) (string, bool) {
	switch alg {
	case cose.AlgorithmEdDSA:
		return "ed25519", true
	case cose.AlgorithmES256:
		return "es256", true
	case cose.AlgorithmPS256:
		return "ps256", true
	}
	return "", false
}

// stream returns the signer of the stream that cfg and a define.
func (c *c2paSegCredentials) stream(cfg *ResponseConfig, a *asset) (*c2paseg.Stream, error) {
	alg := cfg.C2PAAlg
	if alg == "" {
		alg = c2paSegAlgs[0]
	}
	signer, ok := c.signers[alg]
	if !ok {
		return nil, fmt.Errorf("c2paalg: unknown algorithm %q", alg)
	}
	return c2paseg.NewStream(c2paseg.StreamConfig{
		Signer:            signer,
		Secret:            c.secret,
		StreamID:          c2paStreamID(cfg, a),
		Generator:         c2paseg.GeneratorInfo{Name: "livesim2", Version: internal.Version()},
		DigitalSourceType: c2paSegDigitalSourceType,
	})
}

// c2paStreamID returns the streamId of the stream that cfg and a define, which all its
// representations share: the URL path of the stream's MPD directory, without the options that
// differ between the requests of one stream (cdn_ and sid_ of content steering).
func c2paStreamID(cfg *ResponseConfig, a *asset) string {
	parts := []string{"", cfg.URLParts[1]}
	for _, p := range cfg.URLParts[2:cfg.URLContentIdx] {
		if key, _, _ := strings.Cut(p, "_"); key == "cdn" || key == "sid" {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(append(parts, a.AssetPath), "/")
}

// verifyC2PASegConfig rejects options c2pa_seg can't be combined with yet.
func verifyC2PASegConfig(cfg *ResponseConfig) error {
	switch {
	case cfg.SSRFlag:
		// Each Partial Segment is a response of its own, and none can carry the segment's box.
		return errors.New("c2pa_seg cannot be combined with ssras")
	case cfg.DRM != "":
		// Encrypted content is out of scope.
		return errors.New("c2pa_seg cannot be combined with drm or eccp")
	}
	return nil
}

// c2paSegSigns reports whether c2pa_seg signs the segments of rep in this request: those of
// clear audio and video representations. It refuses pre-encrypted representations.
func c2paSegSigns(cfg *ResponseConfig, rep *RepData) (bool, error) {
	if cfg.c2paStream == nil || (rep.ContentType != "audio" && rep.ContentType != "video") {
		return false, nil
	}
	if rep.PreEncrypted {
		return false, errC2PASegEncrypted
	}
	return true, nil
}

// signC2PASegInit signs the init segment of rep.
func signC2PASegInit(w http.ResponseWriter, cfg *ResponseConfig, rep *RepData, init []byte) ([]byte, error) {
	start := time.Now()
	signed, err := cfg.c2paStream.SignInit(rep.ID, init)
	if err != nil {
		return nil, fmt.Errorf("c2pa_seg: %w", err)
	}
	setC2PAServerTiming(w, start)
	return signed, nil
}

// signC2PASegMedia signs a media segment. The first segment of the stream, which starts at
// the availabilityStartTime, starts the chain and has no previousManifestId.
func signC2PASegMedia(w http.ResponseWriter, cfg *ResponseConfig, seg *mp4.MediaSegment, meta segMeta) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(int(seg.Size()))
	if err := seg.Encode(&buf); err != nil {
		return nil, fmt.Errorf("c2pa_seg: encode segment: %w", err)
	}
	start := time.Now()
	signed, err := cfg.c2paStream.SignSegment(meta.rep.ID, buf.Bytes(), uint64(meta.newNr),
		meta.newNr == cfg.getStartNr())
	if err != nil {
		return nil, fmt.Errorf("c2pa_seg: %w", err)
	}
	setC2PAServerTiming(w, start)
	return signed, nil
}

// setC2PAServerTiming adds the time since start, which signing took, as a Server-Timing
// metric named c2pa.
func setC2PAServerTiming(w http.ResponseWriter, start time.Time) {
	w.Header().Add("Server-Timing", fmt.Sprintf("c2pa;dur=%.3f", float64(time.Since(start).Microseconds())/1000))
}

// writeC2PASegChunks sends the chunks of a media segment as they become available, as
// writeChunksPaced does, and then the segment's manifest box, after its last mdat.
func writeC2PASegChunks(ctx context.Context, w http.ResponseWriter, cfg *ResponseConfig, meta segMeta,
	chunks iter.Seq2[chunk, error], startMediaTime, timescale, startTimeS, nowMS int) error {
	signer, err := cfg.c2paStream.NewSegmentSigner(meta.rep.ID, uint64(meta.newNr), meta.newNr == cfg.getStartNr())
	if err != nil {
		return fmt.Errorf("c2pa_seg: %w", err)
	}
	err = writeChunksPaced(ctx, c2paChunkWriter{ResponseWriter: w, signer: signer}, chunks, startMediaTime, timescale,
		startTimeS, nowMS)
	if err != nil {
		return err
	}
	box, err := signer.ManifestBox()
	if err != nil {
		return fmt.Errorf("c2pa_seg: %w", err)
	}
	if _, err := w.Write(box); err != nil {
		return fmt.Errorf("c2pa_seg: write manifest box: %w", err)
	}
	w.(http.Flusher).Flush()
	return nil
}

// c2paChunkWriter hashes the chunks of a segment as they are sent.
type c2paChunkWriter struct {
	http.ResponseWriter
	signer *c2paseg.SegmentSigner
}

func (c c2paChunkWriter) Write(p []byte) (int, error) {
	if _, err := c.signer.Write(p); err != nil {
		return 0, fmt.Errorf("c2pa_seg: %w", err)
	}
	return c.ResponseWriter.Write(p)
}

func (c c2paChunkWriter) Flush() {
	c.ResponseWriter.(http.Flusher).Flush()
}
