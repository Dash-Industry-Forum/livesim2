// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Dash-Industry-Forum/livesim2/pkg/c2paseg"
	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// c2paSegFetch gets url and returns the status, the Server-Timing header and the body.
func c2paSegFetch(t *testing.T, url string) (int, string, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Get("Server-Timing"), body
}

// c2paSegRoots returns the server's test CA as the trust anchor.
func c2paSegRoots(t *testing.T, server *Server) *x509.CertPool {
	t.Helper()
	require.NotNil(t, server.assetMgr.c2paCA)
	roots := x509.NewCertPool()
	roots.AddCert(server.assetMgr.c2paCA.cert)
	return roots
}

func TestC2PASegSegments(t *testing.T) {
	ts, server := c2paTestServer(t)
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}
	const streamID = "/livesim2/c2pa_seg/testpic_2s"
	ids := map[uint64]string{} // manifest IDs of segment 300, per representation
	for _, rep := range []string{"V300", "A48"} {
		t.Run(rep, func(t *testing.T) {
			base := ts.URL + "/livesim2/c2pa_seg/testpic_2s/" + rep

			status, timing, init := c2paSegFetch(t, base+"/init.mp4?nowMS=610000")
			require.Equal(t, http.StatusOK, status)
			assert.True(t, strings.HasPrefix(timing, "c2pa;dur="), "Server-Timing %q", timing)
			m, err := c2paseg.Verify(init, opts)
			require.NoError(t, err)
			assert.Equal(t, "EdDSA", m.Algorithm.String())
			assert.Nil(t, m.Segment, "an init segment has no live video assertion")
			_, plain := c2paGet(t, ts.URL+"/livesim2/testpic_2s/"+rep+"/init.mp4?nowMS=610000")
			assert.Equal(t, plain, withoutC2PABox(t, init), "the signed init is the plain init plus the manifest box")

			validator := c2paseg.StreamValidator{Options: opts}
			prevID := ""
			for _, nr := range []uint64{298, 299, 300} {
				url := fmt.Sprintf("%s/%d.m4s?nowMS=610000", base, nr)
				status, timing, seg := c2paSegFetch(t, url)
				require.Equal(t, http.StatusOK, status)
				assert.True(t, strings.HasPrefix(timing, "c2pa;dur="), "Server-Timing %q", timing)
				m, err := validator.Validate(seg)
				require.NoError(t, err, "segment %d", nr)
				require.NotNil(t, m.Segment)
				assert.Equal(t, nr, m.Segment.SequenceNumber)
				assert.Equal(t, streamID, m.Segment.StreamID)
				assert.Equal(t, c2paseg.ContinuityManifestID, m.Segment.ContinuityMethod)
				assert.NotEmpty(t, m.Segment.PreviousManifestID, "segment %d has a predecessor", nr)
				if prevID != "" {
					assert.Equal(t, prevID, m.Segment.PreviousManifestID)
				}
				prevID = m.ID

				_, plain := c2paGet(t, fmt.Sprintf("%s/livesim2/testpic_2s/%s/%d.m4s?nowMS=610000", ts.URL, rep, nr))
				assert.Equal(t, plain, withoutC2PABox(t, seg), "the signed segment is the plain one plus the manifest box")
				// Ed25519 signing is deterministic, so a repeated request returns the same bytes.
				_, _, again := c2paSegFetch(t, url)
				assert.Equal(t, seg, again)
			}
			ids[300] = ids[300] + " " + prevID
		})
	}
	assert.Len(t, strings.Fields(ids[300]), 2)
	assert.NotEqual(t, strings.Fields(ids[300])[0], strings.Fields(ids[300])[1], "chains are per representation")
}

// TestC2PASegAlgorithms checks the signing algorithms of c2paalg_.
func TestC2PASegAlgorithms(t *testing.T) {
	ts, server := c2paTestServer(t)
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}
	for alg, coseAlg := range map[string]string{"ed25519": "EdDSA", "es256": "ES256", "ps256": "PS256"} {
		t.Run(alg, func(t *testing.T) {
			base := ts.URL + "/livesim2/c2pa_seg/c2paalg_" + alg + "/testpic_2s/V300"
			for _, path := range []string{"init.mp4", "300.m4s"} {
				status, body := c2paGet(t, base+"/"+path+"?nowMS=610000")
				require.Equal(t, http.StatusOK, status, path)
				m, err := c2paseg.Verify(body, opts)
				require.NoError(t, err, path)
				assert.Equal(t, coseAlg, m.Algorithm.String(), path)
			}
		})
	}
}

// TestC2PASegChainStart checks that the first segment of a stream, at the
// availabilityStartTime, starts the chain without a previousManifestId.
func TestC2PASegChainStart(t *testing.T) {
	ts, server := c2paTestServer(t)
	validator := c2paseg.StreamValidator{Options: c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}}
	base := ts.URL + "/livesim2/start_600/c2pa_seg/testpic_2s/V300"
	var firstID string
	for _, nr := range []uint64{0, 1} {
		status, seg := c2paGet(t, fmt.Sprintf("%s/%d.m4s?nowMS=610000", base, nr))
		require.Equal(t, http.StatusOK, status)
		m, err := validator.Validate(seg)
		require.NoError(t, err, "segment %d", nr)
		assert.Equal(t, nr, m.Segment.SequenceNumber)
		if nr == 0 {
			assert.Empty(t, m.Segment.PreviousManifestID, "the chain starts at the availabilityStartTime")
			firstID = m.ID
		} else {
			assert.Equal(t, firstID, m.Segment.PreviousManifestID)
		}
		assert.Equal(t, "/livesim2/start_600/c2pa_seg/testpic_2s", m.Segment.StreamID)
	}
}

// TestC2PASegWithOptions checks c2pa_seg together with options that change the segments
// before they are signed, and that the MPD has no C2PA signalling.
func TestC2PASegWithOptions(t *testing.T) {
	ts, server := c2paTestServer(t)
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}
	status, mpd := c2paGet(t, ts.URL+"/livesim2/c2pa_seg/testpic_2s/Manifest.mpd?nowMS=610000")
	require.Equal(t, http.StatusOK, status)
	assert.NotContains(t, string(mpd), "c2pa", "c2pa_seg needs no MPD signalling")

	for _, tc := range []struct {
		desc, base, init, seg string
	}{
		{"scte35", "scte35_1/testpic_2s/V300", "init.mp4", "300.m4s"},
		{"inbandps", "inbandps_1/testpic_2s/V300", "init.mp4", "300.m4s"},
		{"time subtitles", "timesubsstpp_en/testpic_2s/V300", "init.mp4", "300.m4s"},
		{"segment timeline", "segtimeline_1/testpic_2s/V300", "init.mp4", "54000000.m4s"}, // 300 × 2 s × 90 kHz
		{"sidx", "bbb_hevc_ac3_8s", "video_init.mp4", "video_300.m4s"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			base := ts.URL + "/livesim2/c2pa_seg/" + tc.base
			status, init := c2paGet(t, base+"/"+tc.init+"?nowMS=610000")
			require.Equal(t, http.StatusOK, status)
			_, err := c2paseg.Verify(init, opts)
			require.NoError(t, err)
			status, seg := c2paGet(t, base+"/"+tc.seg+"?nowMS=610000")
			require.Equal(t, http.StatusOK, status, string(seg))
			m, err := c2paseg.Verify(seg, opts)
			require.NoError(t, err)
			assert.Equal(t, uint64(300), m.Segment.SequenceNumber)
			if tc.desc == "sidx" {
				checkSidxRefs(t, seg)
			}
		})
	}
}

// checkSidxRefs checks that the sidx of a signed segment still references its fragments.
func checkSidxRefs(t *testing.T, seg []byte) {
	t.Helper()
	pos, sidxEnd, total := 0, 0, 0
	for pos < len(seg) {
		size := int(uint32(seg[pos])<<24 | uint32(seg[pos+1])<<16 | uint32(seg[pos+2])<<8 | uint32(seg[pos+3]))
		if string(seg[pos+4:pos+8]) == "sidx" {
			sidx, err := mp4.DecodeBox(uint64(pos), bytes.NewReader(seg[pos:pos+size]))
			require.NoError(t, err)
			s := sidx.(*mp4.SidxBox)
			sidxEnd = pos + size + int(s.FirstOffset)
			for _, ref := range s.SidxRefs {
				total += int(ref.ReferencedSize)
			}
		}
		pos += size
	}
	require.NotZero(t, sidxEnd, "the segment has a sidx")
	assert.Equal(t, "moof", string(seg[sidxEnd+4:sidxEnd+8]), "the sidx's first reference is a moof")
	assert.Equal(t, len(seg)-sidxEnd, total, "the references cover the rest of the segment")
}

func TestC2PASegRejections(t *testing.T) {
	ts, _ := c2paTestServer(t)
	for _, tc := range []struct {
		desc, url, wantErr string
	}{
		{"partial segments", "c2pa_seg/ssras_2,1/chunkdurssr_2,0.5/testpic_2s/Manifest.mpd", "c2pa_seg cannot be combined with ssras"},
		{"both methods", "c2pa_seg/c2pa_vsi/testpic_2s/Manifest.mpd", "choose one method"},
		{"algorithm without c2pa_seg", "c2paalg_es256/testpic_2s/Manifest.mpd", "c2paalg needs c2pa_seg"},
		{"unknown algorithm", "c2pa_seg/c2paalg_mldsa44/testpic_2s/Manifest.mpd", "unknown algorithm"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			status, body := c2paGet(t, ts.URL+"/livesim2/"+tc.url+"?nowMS=610000")
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Contains(t, string(body), tc.wantErr)
		})
	}
}

// TestC2PASegCmafIngest checks that CMAF ingest refuses c2pa_seg, with or without the c2pa option,
// instead of sending segments without manifests.
func TestC2PASegCmafIngest(t *testing.T) {
	for _, enableC2PA := range []bool{true, false} {
		_, server := c2paTestServerWith(t, enableC2PA)
		cm := NewCmafIngesterMgr(server)
		cm.Start()
		_, err := cm.NewCmafIngester(CmafIngesterSetup{
			DestRoot:  "http://receiver.invalid",
			DestName:  "c2pa",
			URL:       "/livesim2/c2pa_seg/testpic_2s/Manifest.mpd",
			TestNowMS: new(610_000),
		})
		assert.ErrorIs(t, err, errC2PASegIngest, "c2pa option %t", enableC2PA)
		assert.Empty(t, cm.ingesters)
	}
}

// TestC2PASegDisabled checks that c2pa_seg needs a server with the c2pa option.
func TestC2PASegDisabled(t *testing.T) {
	ts, server := c2paTestServerWith(t, false)
	assert.Nil(t, server.assetMgr.c2paSeg)
	for _, url := range []string{"testpic_2s/Manifest.mpd", "testpic_2s/V300/init.mp4", "testpic_2s/V300/300.m4s"} {
		status, body := c2paGet(t, ts.URL+"/livesim2/c2pa_seg/"+url+"?nowMS=610000")
		assert.Equal(t, http.StatusBadRequest, status, url)
		assert.Contains(t, string(body), "C2PA is not enabled on this server", url)
	}
}

// TestC2PASegStreamID checks that the streamId leaves out the content-steering options that
// differ between the requests of one stream.
func TestC2PASegStreamID(t *testing.T) {
	for url, want := range map[string]string{
		"/livesim2/c2pa_seg/testpic_2s/V300/1.m4s":                       "/livesim2/c2pa_seg/testpic_2s",
		"/livesim2/c2pa_seg/c2paalg_es256/testpic_2s/V300/1.m4s":         "/livesim2/c2pa_seg/c2paalg_es256/testpic_2s",
		"/livesim2/steer_a,b/cdn_b/sid_x/c2pa_seg/testpic_2s/V300/1.m4s": "/livesim2/steer_a,b/c2pa_seg/testpic_2s",
	} {
		cfg, err := processURLCfg(url, 610000)
		require.NoError(t, err, url)
		assert.Equal(t, want, c2paStreamID(cfg, &asset{AssetPath: "testpic_2s"}), url)
	}
}

// TestC2PASegCredentials checks that c2pacert and c2pakey sign for their own algorithm, and
// that a seed gives the same manifest IDs every time.
func TestC2PASegCredentials(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	ca, err := newC2PATestCA()
	require.NoError(t, err)
	key, chain, err := ca.es256Credentials()
	require.NoError(t, err)
	dir := t.TempDir()
	var certPEM []byte
	for _, c := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certPath, certPEM, 0o600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
	loadedKey, loadedChain, err := loadC2PAKeyPair(certPath, keyPath)
	require.NoError(t, err)

	creds, err := newC2PASegCredentials(logger, "seed", loadedKey, loadedChain, ca)
	require.NoError(t, err)
	other, err := newC2PASegCredentials(logger, "seed", nil, nil, ca)
	require.NoError(t, err)
	a := &asset{AssetPath: "testpic_2s"}
	for _, alg := range c2paSegAlgs {
		cfg, err := processURLCfg("/livesim2/c2pa_seg/c2paalg_"+alg+"/testpic_2s/V300/1.m4s", 610000)
		require.NoError(t, err)
		st, err := creds.stream(cfg, a)
		require.NoError(t, err)
		signed, err := st.SignInit("V300", c2paTestInit(t))
		require.NoError(t, err)
		m, err := c2paseg.Verify(signed, c2paseg.VerifyOptions{})
		require.NoError(t, err)
		if alg == "es256" {
			assert.Equal(t, chain[0].Raw, m.Chain[0].Raw, "the configured certificate signs es256")
		} else {
			assert.NotEqual(t, chain[0].Raw, m.Chain[0].Raw, "a test certificate signs %s", alg)
		}
		otherSt, err := other.stream(cfg, a)
		require.NoError(t, err)
		assert.Equal(t, st.ManifestID("V300", 7), otherSt.ManifestID("V300", 7), "the seed fixes the IDs")
	}
	random, err := newC2PASegCredentials(logger, "", nil, nil, ca)
	require.NoError(t, err)
	assert.NotEqual(t, creds.secret, random.secret)
}

// c2paTestInit returns the plain V300 init segment of testpic_2s.
func c2paTestInit(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/assets/testpic_2s/V300/init.mp4")
	require.NoError(t, err)
	return data
}

// TestC2PASegConfigNeedsOption checks that c2paseed is refused without c2pa.
func TestC2PASegConfigNeedsOption(t *testing.T) {
	_, err := LoadConfig([]string{"livesim2", "--c2paseed", "x"}, t.TempDir())
	assert.ErrorContains(t, err, "c2paseed needs the c2pa option")
	cfg, err := LoadConfig([]string{"livesim2", "--c2pa", "--c2paseed", "x"}, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "x", cfg.C2PASeed)
}

// TestC2PATestCA checks that the server serves its test CA as a trust anchor.
func TestC2PATestCA(t *testing.T) {
	ts, server := c2paTestServer(t)
	status, body := c2paGet(t, ts.URL+c2paTestCAPath)
	require.Equal(t, http.StatusOK, status)
	block, _ := pem.Decode(body)
	require.NotNil(t, block)
	assert.Equal(t, server.assetMgr.c2paCA.cert.Raw, block.Bytes)

	ts, _ = c2paTestServerWith(t, false)
	status, _ = c2paGet(t, ts.URL+c2paTestCAPath)
	assert.Equal(t, http.StatusNotFound, status)
}

// TestC2PASegChunked checks that a chunked segment gets its manifest box after its last mdat,
// and that the segments chain as unchunked ones do.
func TestC2PASegChunked(t *testing.T) {
	ts, server := c2paTestServer(t)
	validator := c2paseg.StreamValidator{Options: c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}}
	_, unchunked := c2paGet(t, ts.URL+"/livesim2/c2pa_seg/testpic_2s/V300/298.m4s?nowMS=610000")
	unchunkedManifest, err := c2paseg.Verify(unchunked, c2paseg.VerifyOptions{})
	require.NoError(t, err)
	for _, nr := range []int{298, 299, 300} {
		url := fmt.Sprintf("%s/livesim2/c2pa_seg/chunkdur_0.5/testpic_2s/V300/%d.m4s?nowMS=610000", ts.URL, nr)
		status, seg := c2paGet(t, url)
		require.Equal(t, http.StatusOK, status)
		m, err := validator.Validate(seg)
		require.NoError(t, err, "segment %d", nr)
		assert.Equal(t, uint64(nr), m.Segment.SequenceNumber)
		assert.Equal(t, "/livesim2/c2pa_seg/chunkdur_0.5/testpic_2s", m.Segment.StreamID)

		f, err := mp4.DecodeFile(bytes.NewReader(seg))
		require.NoError(t, err)
		frags := f.Segments[0].Fragments
		assert.Len(t, frags, 4, "2 s in chunks of 0.5 s")
		last := frags[len(frags)-1].Children
		assert.Equal(t, "uuid", last[len(last)-1].Type(), "the manifest box follows the last mdat")

		_, plain := c2paGet(t, fmt.Sprintf("%s/livesim2/chunkdur_0.5/testpic_2s/V300/%d.m4s?nowMS=610000", ts.URL, nr))
		assert.Equal(t, plain, withoutC2PABox(t, seg), "the signed segment is the plain one plus the manifest box")
		if nr == 298 {
			assert.NotEqual(t, unchunkedManifest.ID, m.ID, "chunkdur_ makes another stream")
		}
	}
}

// TestC2PASegPrft checks that c2pa_seg signs the prft boxes of prft_1, and changes nothing else in
// the segment: whole and chunked, and for assets with an edit list.
func TestC2PASegPrft(t *testing.T) {
	ts, server := c2paTestServer(t)
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}
	for _, chunkOpt := range []string{"", "chunkdur_0.5/"} {
		for _, rep := range []string{"testpic_2s/V300", "testpic_2s/A48", "testpic_2s_low_delay/360", "WAVE/av/aac"} {
			t.Run(chunkOpt+rep, func(t *testing.T) {
				path := chunkOpt + rep + "/300.m4s?nowMS=610000"
				status, plain := c2paGet(t, ts.URL+"/livesim2/prft_1/"+path)
				require.Equal(t, http.StatusOK, status, string(plain))
				status, seg := c2paGet(t, ts.URL+"/livesim2/prft_1/c2pa_seg/"+path)
				require.Equal(t, http.StatusOK, status, string(seg))
				_, err := c2paseg.Verify(seg, opts)
				require.NoError(t, err)
				assert.Equal(t, plain, withoutC2PABox(t, seg), "the signed segment is the plain one plus the manifest box")

				prft := bytes.Index(seg, []byte("prft"))
				require.Positive(t, prft)
				seg[prft+12]++ // the NTP time, after the type, version and flags, and reference track ID
				_, err = c2paseg.Verify(seg, opts)
				assert.Error(t, err, "a changed prft time")
			})
		}
	}
}

// TestC2PASegEncrypted checks that c2pa_seg signs the encrypted init and media segments of eccp_ and
// drm_, whole and chunked, and that a signed segment still decrypts to the clear samples.
func TestC2PASegEncrypted(t *testing.T) {
	ts, server := c2paTestServer(t)
	drmCfg, err := drm.ReadDrmConfig("testdata/drm.json")
	require.NoError(t, err)
	server.Cfg.DrmCfg = drmCfg
	const drmName = "EZDRM-1-key-cbcs-test"
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}
	eccpKey := kidToKey(kidFromString(""))

	for _, drmOpt := range []string{"eccp_cbcs", "eccp_cenc", "drm_" + drmName} {
		for _, chunkOpt := range []string{"", "chunkdur_0.5/"} {
			for _, rep := range []string{"V300", "A48"} {
				t.Run(drmOpt+"/"+chunkOpt+rep, func(t *testing.T) {
					get := func(options, file string) []byte {
						status, body := c2paGet(t, ts.URL+"/livesim2/"+options+chunkOpt+"testpic_2s/"+rep+"/"+file+"?nowMS=610000")
						require.Equal(t, http.StatusOK, status, string(body))
						return body
					}
					key := eccpKey[:]
					if strings.HasPrefix(drmOpt, "drm_") {
						keyData, err := drmCfg.Map[drmName].CPIXData.GetContentKey(map[string]string{"V300": "video", "A48": "audio"}[rep])
						require.NoError(t, err)
						key = keyData.Key
					}

					init := get("c2pa_seg/"+drmOpt+"/", "init.mp4")
					_, err := c2paseg.Verify(init, opts)
					require.NoError(t, err)
					assert.Equal(t, get(drmOpt+"/", "init.mp4"), withoutC2PABox(t, init),
						"the signed init is the encrypted one plus the manifest box")
					initFile, err := mp4.DecodeFile(bytes.NewReader(init))
					require.NoError(t, err)
					decInfo, err := mp4.DecryptInit(initFile.Init)
					require.NoError(t, err)

					validator := c2paseg.StreamValidator{Options: opts}
					for _, name := range []string{"299.m4s", "300.m4s"} {
						seg := get("c2pa_seg/"+drmOpt+"/", name)
						m, err := validator.Validate(seg)
						require.NoError(t, err, name)
						assert.Equal(t, "/livesim2/c2pa_seg/"+drmOpt+"/"+chunkOpt+"testpic_2s", m.Segment.StreamID)
						assert.Equal(t, get(drmOpt+"/", name), withoutC2PABox(t, seg),
							"the signed segment is the encrypted one plus the manifest box")

						clearSamples := c2paSegSamples(t, get("", name), nil, nil)
						assert.NotEqual(t, clearSamples, c2paSegSamples(t, seg, nil, nil), "the samples are encrypted")
						assert.Equal(t, clearSamples, c2paSegSamples(t, seg, &decInfo, key), "the samples after decryption")
					}
				})
			}
		}
	}
}

// c2paSegSamples returns the mdat payloads of a media segment, decrypted if decInfo is set.
func c2paSegSamples(t *testing.T, data []byte, decInfo *mp4.DecryptInfo, key []byte) []byte {
	t.Helper()
	f, err := mp4.DecodeFile(bytes.NewReader(data))
	require.NoError(t, err)
	require.Len(t, f.Segments, 1)
	if decInfo != nil {
		require.NoError(t, mp4.DecryptSegment(f.Segments[0], *decInfo, key))
	}
	var samples []byte
	for _, frag := range f.Segments[0].Fragments {
		samples = append(samples, frag.Mdat.Data...)
	}
	return samples
}

// TestC2PASegPreEncrypted checks that c2pa_seg signs the segments of a pre-encrypted asset. The first
// loop of an ECCP stream, whose segments are the VoD segments encrypted, serves as the asset.
func TestC2PASegPreEncrypted(t *testing.T) {
	source, _ := c2paTestServer(t)
	vodRoot := t.TempDir()
	assetDir := filepath.Join(vodRoot, "encrypted")
	write := func(name string, data []byte) {
		path := filepath.Join(assetDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, data, 0o644))
	}
	mpd, err := os.ReadFile("testdata/assets/testpic_2s/Manifest.mpd")
	require.NoError(t, err)
	write("Manifest.mpd", mpd)
	for _, rep := range []string{"V300", "A48"} {
		base := source.URL + "/livesim2/eccp_cbcs/testpic_2s/" + rep
		status, init := c2paGet(t, base+"/init.mp4?nowMS=9000")
		require.Equal(t, http.StatusOK, status)
		write(rep+"/init.mp4", init)
		for nr := range 4 {
			status, seg := c2paGet(t, fmt.Sprintf("%s/%d.m4s?nowMS=9000", base, nr))
			require.Equal(t, http.StatusOK, status)
			write(fmt.Sprintf("%s/%d.m4s", rep, nr+1), seg)
		}
	}

	server, err := SetupServer(t.Context(), &ServerConfig{VodRoot: vodRoot, LogFormat: logging.LogDiscard, C2PA: true})
	require.NoError(t, err)
	ts := httptest.NewServer(server.Router)
	defer ts.Close()
	a, ok := server.assetMgr.findAsset("encrypted")
	require.True(t, ok)
	opts := c2paseg.VerifyOptions{Roots: c2paSegRoots(t, server)}

	status, _ := c2paGet(t, ts.URL+"/livesim2/c2pa_seg/encrypted/Manifest.mpd?nowMS=610000")
	assert.Equal(t, http.StatusOK, status)
	for _, rep := range []string{"V300", "A48"} {
		require.True(t, a.Reps[rep].PreEncrypted, rep)
		for _, name := range []string{"init.mp4", "300.m4s"} {
			path := "encrypted/" + rep + "/" + name
			status, plain := c2paGet(t, ts.URL+"/livesim2/"+path+"?nowMS=610000")
			require.Equal(t, http.StatusOK, status, path)
			status, signed := c2paGet(t, ts.URL+"/livesim2/c2pa_seg/"+path+"?nowMS=610000")
			require.Equal(t, http.StatusOK, status, path)
			_, err := c2paseg.Verify(signed, opts)
			require.NoError(t, err, path)
			assert.Equal(t, plain, withoutC2PABox(t, signed), "%s: the signed one is the plain one plus the manifest box", path)
		}
	}
}
