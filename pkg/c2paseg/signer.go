// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package c2paseg

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"math/big"

	"github.com/veraison/go-cose"
)

// Signer signs claims with one key and its certificate chain.
type Signer struct {
	alg    cose.Algorithm
	key    crypto.Signer
	chain  [][]byte // DER: end-entity certificate first, then intermediates
	sigLen int      // signature length, fixed for each algorithm and key
}

// NewSigner returns a Signer for key, whose certificate chain is chain: the end-entity
// certificate first, followed by the intermediate CA certificates and not the root (C2PA
// 2.5, 13.5). The algorithm follows from the key:
//
//   - ed25519.PrivateKey: EdDSA (Ed25519)
//   - *ecdsa.PrivateKey on P-256, P-384 or P-521: ES256, ES384 or ES512
//   - *rsa.PrivateKey of at least 2048 bits: PS256
//
// Ed25519 and ECDSA (RFC 6979) signatures are deterministic, so a segment signs to the same
// bytes every time. RSASSA-PSS has a random salt.
func NewSigner(key crypto.Signer, chain []*x509.Certificate) (*Signer, error) {
	if len(chain) == 0 {
		return nil, errors.New("certificate chain is empty")
	}
	if !publicKeysEqual(key.Public(), chain[0].PublicKey) {
		return nil, errors.New("key does not match the end-entity certificate")
	}
	s := &Signer{key: key}
	for _, c := range chain {
		s.chain = append(s.chain, c.Raw)
	}
	switch k := key.(type) {
	case ed25519.PrivateKey:
		s.alg, s.sigLen = cose.AlgorithmEdDSA, ed25519.SignatureSize
	case *ecdsa.PrivateKey:
		switch k.Curve {
		case elliptic.P256():
			s.alg, s.sigLen = cose.AlgorithmES256, 64
		case elliptic.P384():
			s.alg, s.sigLen = cose.AlgorithmES384, 96
		case elliptic.P521():
			s.alg, s.sigLen = cose.AlgorithmES512, 132
		default:
			return nil, errors.New("unsupported ECDSA curve")
		}
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return nil, errors.New("RSA keys must have at least 2048 bits")
		}
		s.alg, s.sigLen = cose.AlgorithmPS256, k.Size()
	default:
		return nil, fmt.Errorf("unsupported key type %T", key)
	}
	return s, nil
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	ka, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && ka.Equal(b)
}

// Algorithm returns the COSE signature algorithm.
func (s *Signer) Algorithm() cose.Algorithm {
	return s.alg
}

// sign1 returns the COSE_Sign1_Tagged claim signature over payload, detached (C2PA 2.5,
// 10.3.2.4 and 12.3). The certificate chain is in the protected header under label 33: a byte
// string for one certificate, an array for more (RFC 9360). With placeholder set, the
// signature is zero bytes of the right length, which gives the final size without signing.
func (s *Signer) sign1(payload []byte, placeholder bool) ([]byte, error) {
	var x5chain any = s.chain[0]
	if len(s.chain) > 1 {
		x5chain = s.chain
	}
	msg := cose.Sign1Message{
		Headers: cose.Headers{
			Protected: cose.ProtectedHeader{
				cose.HeaderLabelAlgorithm: s.alg,
				cose.HeaderLabelX5Chain:   x5chain,
			},
		},
		Payload: payload,
	}
	if placeholder {
		protected, err := msg.Headers.MarshalProtected()
		if err != nil {
			return nil, err
		}
		msg.Headers.RawProtected = protected
		msg.Signature = make([]byte, s.sigLen)
	} else if err := msg.Sign(nil, nil, coseSigner{s}); err != nil {
		return nil, fmt.Errorf("sign claim: %w", err)
	}
	msg.Payload = nil // detached
	return msg.MarshalCBOR()
}

// coseSigner adapts Signer to cose.Signer.
type coseSigner struct{ s *Signer }

func (c coseSigner) Algorithm() cose.Algorithm { return c.s.alg }

// Sign signs toBeSigned. It ignores rand: ECDSA signs deterministically with a nil random
// source, and RSASSA-PSS gets crypto/rand.
func (c coseSigner) Sign(_ io.Reader, toBeSigned []byte) ([]byte, error) {
	s := c.s
	switch s.alg {
	case cose.AlgorithmEdDSA:
		return s.key.Sign(nil, toBeSigned, crypto.Hash(0))
	case cose.AlgorithmPS256:
		digest := hashed(crypto.SHA256, toBeSigned)
		return s.key.Sign(rand.Reader, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA256})
	case cose.AlgorithmES256, cose.AlgorithmES384, cose.AlgorithmES512:
		h := ecdsaHash(s.alg)
		der, err := s.key.Sign(nil, hashed(h, toBeSigned), h)
		if err != nil {
			return nil, err
		}
		return ecdsaDERToRaw(der, s.sigLen/2)
	}
	return nil, fmt.Errorf("unsupported algorithm %v", s.alg)
}

func hashed(h crypto.Hash, data []byte) []byte {
	hh := h.New()
	hh.Write(data)
	return hh.Sum(nil)
}

func ecdsaHash(alg cose.Algorithm) crypto.Hash {
	switch alg {
	case cose.AlgorithmES384:
		return crypto.SHA384
	case cose.AlgorithmES512:
		return crypto.SHA512
	}
	return crypto.SHA256
}

// ecdsaDERToRaw converts an ASN.1 ECDSA signature to the COSE form r || s, each n bytes.
func ecdsaDERToRaw(der []byte, n int) ([]byte, error) {
	var sig struct{ R, S *big.Int }
	if rest, err := asn1.Unmarshal(der, &sig); err != nil || len(rest) != 0 {
		return nil, errors.New("bad ECDSA signature encoding")
	}
	out := make([]byte, 2*n)
	sig.R.FillBytes(out[:n])
	sig.S.FillBytes(out[n:])
	return out, nil
}

// verifySignature checks a COSE signature by alg over toBeSigned with pub.
func verifySignature(alg cose.Algorithm, pub crypto.PublicKey, toBeSigned, sig []byte) error {
	bad := errors.New("signature does not verify")
	switch alg {
	case cose.AlgorithmEdDSA:
		k, ok := pub.(ed25519.PublicKey)
		if !ok {
			return errors.New("EdDSA needs an Ed25519 key")
		}
		if !ed25519.Verify(k, toBeSigned, sig) {
			return bad
		}
		return nil
	case cose.AlgorithmES256, cose.AlgorithmES384, cose.AlgorithmES512:
		k, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("%v needs an ECDSA key", alg)
		}
		want := map[cose.Algorithm]elliptic.Curve{cose.AlgorithmES256: elliptic.P256(),
			cose.AlgorithmES384: elliptic.P384(), cose.AlgorithmES512: elliptic.P521()}[alg]
		if k.Curve != want {
			return fmt.Errorf("%v needs a key on %s", alg, want.Params().Name)
		}
		n := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*n {
			return bad
		}
		r, s := new(big.Int).SetBytes(sig[:n]), new(big.Int).SetBytes(sig[n:])
		if !ecdsa.Verify(k, hashed(ecdsaHash(alg), toBeSigned), r, s) {
			return bad
		}
		return nil
	case cose.AlgorithmPS256, cose.AlgorithmPS384, cose.AlgorithmPS512:
		k, ok := pub.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("%v needs an RSA key", alg)
		}
		h := map[cose.Algorithm]crypto.Hash{cose.AlgorithmPS256: crypto.SHA256,
			cose.AlgorithmPS384: crypto.SHA384, cose.AlgorithmPS512: crypto.SHA512}[alg]
		opts := &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: h}
		if err := rsa.VerifyPSS(k, h, hashed(h, toBeSigned), sig, opts); err != nil {
			return bad
		}
		return nil
	}
	return fmt.Errorf("unsupported signature algorithm %v", alg)
}

// coseVerifier adapts verifySignature to cose.Verifier.
type coseVerifier struct {
	alg cose.Algorithm
	pub crypto.PublicKey
}

func (v coseVerifier) Algorithm() cose.Algorithm { return v.alg }

func (v coseVerifier) Verify(toBeSigned, sig []byte) error {
	return verifySignature(v.alg, v.pub, toBeSigned, sig)
}
