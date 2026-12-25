// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"cmp"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	m "github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"

	"github.com/Dash-Industry-Forum/livesim2/pkg/c2pavsi"
)

const prftBoxSize = 32 // version 1

// ntpAt returns the NTP time that is num/den seconds after the epoch, rounded down to 2^-32 s.
func ntpAt(num, den int64) mp4.NTP64 {
	n := new(big.Int).Add(big.NewInt(num), new(big.Int).Mul(big.NewInt(mp4.NTPEpochOffset), big.NewInt(den)))
	n.Lsh(n, 32).Quo(n, big.NewInt(den))
	return mp4.NTP64(n.Uint64())
}

// topBoxes returns the types of the top-level boxes of a segment.
func topBoxes(t *testing.T, data []byte) []string {
	t.Helper()
	var types []string
	for len(data) > 0 {
		require.GreaterOrEqual(t, len(data), 8)
		size := int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
		types = append(types, string(data[4:8]))
		require.LessOrEqual(t, size, len(data))
		data = data[size:]
	}
	return types
}

func decodeFragments(t *testing.T, body []byte) []*mp4.Fragment {
	t.Helper()
	f, err := mp4.DecodeFile(bytes.NewReader(body))
	require.NoError(t, err)
	var frags []*mp4.Fragment
	for _, seg := range f.Segments {
		frags = append(frags, seg.Fragments...)
	}
	return frags
}

func requirePrft(t *testing.T, frag *mp4.Fragment, wantNTP mp4.NTP64, wantMediaTime uint64) {
	t.Helper()
	require.Len(t, frag.Prfts, 1)
	p := frag.Prft
	require.Equal(t, uint32(mp4.PrftTimeEncoderInput), p.Flags)
	require.Equal(t, frag.Moof.Traf.Tfhd.TrackID, p.ReferenceTrackID)
	require.Equal(t, wantMediaTime, p.MediaTime, "media time")
	require.Equal(t, wantNTP, p.NTPTimestamp, "NTP time %s, want %s", p.NTPTimestamp, wantNTP)
}

// firstMediaTime returns the media time of the first presented sample of frag.
func firstMediaTime(t *testing.T, frag *mp4.Fragment) int64 {
	t.Helper()
	samples, err := frag.GetFullSamples(nil)
	require.NoError(t, err)
	first := slices.MinFunc(samples, func(a, b mp4.FullSample) int {
		return cmp.Compare(a.PresentationTime(), b.PresentationTime())
	})
	return int64(first.PresentationTime())
}

func TestNTPFromMediaTime(t *testing.T) {
	require.Equal(t, mp4.NTP64(mp4.NTPEpochOffset<<32), ntpFromMediaTime(0, 90000))
	require.Equal(t, mp4.NTP64(mp4.NTPEpochOffset<<32|1<<31), ntpFromMediaTime(500, 1000))
	require.Equal(t, mp4.NTP64((mp4.NTPEpochOffset-1)<<32), ntpFromMediaTime(-1000, 1000), "before the epoch")
	for _, timescale := range []int64{1000, 15360, 48000, 90000, 10_000_000} {
		for _, frac := range []int64{0, 1, timescale / 3, timescale - 1} {
			units := 1_800_000_000*timescale + frac
			require.Equal(t, ntpAt(units, timescale), ntpFromMediaTime(units, uint32(timescale)))
		}
	}
}

func TestEarliestMediaTime(t *testing.T) {
	frag, err := mp4.CreateFragment(1, 1)
	require.NoError(t, err)
	for i, cto := range []int32{200, 500, -50, 100} {
		frag.AddFullSample(mp4.FullSample{
			Dur: 100, Size: 1, CompositionTimeOffset: cto,
			DecodeTime: uint64(1000 + 100*i), Data: []byte{0},
		})
	}
	require.Equal(t, uint64(1150), earliestMediaTime(frag.Moof.Traf, nil))
}

// TestSegmentPrftReplacesVoDPrft checks that prft boxes of the VoD asset are not kept.
func TestSegmentPrftReplacesVoDPrft(t *testing.T) {
	seg := mp4.NewMediaSegment()
	for i := range 2 {
		frag := mp4.NewFragment()
		frag.AddChild(mp4.CreatePrftBox(1, 24, 1, 1<<32, 77))
		frag.AddChild(&mp4.EmsgBox{SchemeIDURI: "urn:x"})
		made, err := mp4.CreateFragment(uint32(i+1), 1)
		require.NoError(t, err)
		made.AddFullSample(mp4.FullSample{Dur: 1000, Size: 1, DecodeTime: uint64(5000 + 1000*i), Data: []byte{0}})
		frag.AddChild(made.Moof)
		frag.AddChild(made.Mdat)
		seg.AddFragment(frag)
	}
	cfg := NewResponseConfig()
	cfg.StartTimeS = 3
	cfg.addSegmentPrft(seg, nil, 1000, 500)
	var buf bytes.Buffer
	require.NoError(t, seg.Encode(&buf))
	require.Equal(t, int(seg.Size()), buf.Len())
	require.Equal(t, []string{"styp", "prft", "emsg", "moof", "mdat", "emsg", "moof", "mdat"}, topBoxes(t, buf.Bytes()))
	requirePrft(t, decodeFragments(t, buf.Bytes())[0], ntpAt(75, 10), 5000)
}

func TestPrftConfig(t *testing.T) {
	for opt, want := range map[string]bool{"": false, "prft_0/": false, "prft_1/": true} {
		cfg, err := processURLCfg("/livesim2/"+opt+"testpic_2s/Manifest.mpd", 100_000)
		require.NoError(t, err)
		require.Equal(t, want, cfg.writesPrft())
		require.Equal(t, opt == "", cfg.Prft == nil, "the CMAF ingester needs to know if it is set")
	}
	_, err := processURLCfg("/livesim2/prft_2/testpic_2s/Manifest.mpd", 100_000)
	require.ErrorContains(t, err, "prft")
}

// TestPrftSegments checks the prft box of complete segments: that its time is the presentation time
// of the first frame on the live timeline, that it is the only change to the segment, and that the
// segment is the same for every request time.
func TestPrftSegments(t *testing.T) {
	_, get := testLiveServer(t)
	const nr = 800_000_000 // starts at 1_600_000_000 s
	const nowMS = 1_600_000_010_000
	const audioStart = 1_600_000_000 * 48000 / 1024 * 1024 // on an audio frame
	const videoStart = 1_600_000_000*90000 + 2*3000        // V300 has a composition offset of two frames
	const subsStart = 1_600_000_000 * 1000
	const editListStart = 1_600_000_000*15360 + 1024 // the edit list starts at the first composition time
	cases := []struct {
		desc, opts, path string
		num, den         int64
		mediaTime        uint64
	}{
		{"video", "", "testpic_2s/V300/%d.m4s", videoStart, 90000, videoStart},
		{"audio", "", "testpic_2s/A48/%d.m4s", audioStart, 48000, audioStart},
		{"subtitles", "", "testpic_2s/imsc1_txt_sv/%d.m4s", subsStart, 1000, subsStart},
		{"generated subtitles", "timesubswvtt_en/", "testpic_2s/timewvtt-en/%d.m4s", subsStart, 1000, subsStart},
		{"early video", "ato_0.5/", "testpic_2s/V300/%d.m4s", videoStart, 90000, videoStart},
		{"always available", "ato_inf/", "testpic_2s/V300/%d.m4s", videoStart, 90000, videoStart},
		{"encrypted", "eccp_cbcs/", "testpic_2s/V300/%d.m4s", videoStart, 90000, videoStart},
		{"edit list", "", "testpic_2s_low_delay/360/%d.m4s", 1_600_000_000, 1, editListStart},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			path := fmt.Sprintf(tc.path, nr)
			status, plain := get("/livesim2/"+tc.opts+path, nowMS)
			require.Equal(t, http.StatusOK, status, string(plain))
			require.NotContains(t, topBoxes(t, plain), "prft")

			status, body := get("/livesim2/prft_1/"+tc.opts+path, nowMS)
			require.Equal(t, http.StatusOK, status, string(body))
			require.Equal(t, []string{"styp", "prft", "moof", "mdat"}, topBoxes(t, body))
			requirePrft(t, decodeFragments(t, body)[0], ntpAt(tc.num, tc.den), tc.mediaTime)

			i := bytes.Index(body, []byte("prft")) - 4
			require.Equal(t, plain, append(bytes.Clone(body[:i]), body[i+prftBoxSize:]...), "the rest of the segment")

			for _, laterMS := range []int{137, 20_000} {
				_, again := get("/livesim2/prft_1/"+tc.opts+path, nowMS+laterMS)
				require.True(t, bytes.Equal(body, again), "same segment %d ms later", laterMS)
			}
		})
	}
}

// TestPrftStartTime checks that the prft time is relative to the availabilityStartTime.
func TestPrftStartTime(t *testing.T) {
	_, get := testLiveServer(t)
	status, body := get("/livesim2/prft_1/start_1600000000/snr_0/testpic_2s/V300/3.m4s", 1_600_000_010_000)
	require.Equal(t, http.StatusOK, status, string(body))
	requirePrft(t, decodeFragments(t, body)[0], ntpAt(1_600_000_006*90000+2*3000, 90000), 6*90000+2*3000)
}

// TestPrftMatchesMPD checks that the MPD signals the prft boxes of all segments except images, and that
// each box has the relation between presentation time and wall-clock time that the MPD gives. The
// presentation time of the segment is S@t, which is before the media time if there is an edit list.
func TestPrftMatchesMPD(t *testing.T) {
	_, get := testLiveServer(t)
	const nowMS = 1_600_000_011_000
	for _, tc := range []struct{ opts, asset, mpd string }{
		{"", "testpic_2s", "Manifest.mpd"},
		{"", "testpic_2s", "Manifest_thumbs.mpd"},
		{"", "testpic_2s_low_delay", "Manifest.mpd"},
		{"start_1599999000/", "testpic_2s", "Manifest.mpd"},
		{"periods_60/", "testpic_2s", "Manifest.mpd"},
		{"timesubsstpp_en/", "testpic_2s", "Manifest_imsc1.mpd"},
		{"timesubswvtt_en/ato_1/chunkdur_1/", "testpic_2s", "Manifest.mpd"},
		{"", "WAVE/av", "combined.mpd"}, // 2048 audio samples before the edit list starts
	} {
		t.Run(tc.opts+tc.asset+"/"+tc.mpd, func(t *testing.T) {
			base := "/livesim2/prft_1/segtimeline_1/tsbd_16/" + tc.opts + tc.asset
			status, body := get(base+"/"+tc.mpd, nowMS)
			require.Equal(t, http.StatusOK, status, string(body))
			mpd, err := m.MPDFromBytes(body)
			require.NoError(t, err)
			nrSegs := map[m.RFC6838ContentTypeType]int{}
			for _, p := range mpd.Periods {
				for _, as := range p.AdaptationSets {
					if as.ContentType == "image" {
						require.Empty(t, as.ProducerReferenceTimes)
						nrSegs["image"]++
						continue
					}
					require.Len(t, as.ProducerReferenceTimes, 1)
					prt := as.ProducerReferenceTimes[0]
					require.True(t, prt.Inband)
					require.Equal(t, m.ProducerReferenceTimeTypeType("encoder"), prt.Type)
					require.Zero(t, prt.PresentationTime)
					require.Equal(t, string(mpd.AvailabilityStartTime), prt.WallClockTime)
					ast, err := time.Parse(time.RFC3339, prt.WallClockTime)
					require.NoError(t, err)

					st := as.SegmentTemplate
					timescale := int64(st.GetTimescale())
					var start uint64
					for _, s := range st.SegmentTimeline.S {
						if s.T != nil {
							start = *s.T
						}
						for range s.R + 1 {
							media := strings.NewReplacer("$RepresentationID$", as.Representations[0].Id, "$Time$",
								fmt.Sprint(start)).Replace(string(st.Media))
							status, body := get(base+"/"+media, nowMS+4000) // later, so that chunks are not paced
							require.Equal(t, http.StatusOK, status, "%s: %s", media, body)
							frag := decodeFragments(t, body)[0]
							require.NotNil(t, frag.Prft, media)
							presentationTime := int64(start)
							if as.ContentType == "video" && tc.asset != "testpic_2s_low_delay" {
								// The composition offset of the first frame is not removed by an edit list.
								presentationTime += int64(frag.Prft.MediaTime - frag.Moof.Traf.Tfdt.BaseMediaDecodeTime())
							}
							want := ntpAt(presentationTime+ast.Unix()*timescale, timescale)
							require.Equal(t, want, frag.Prft.NTPTimestamp, media)
							start += s.D
							nrSegs[as.ContentType]++
						}
					}
				}
			}
			require.Positive(t, nrSegs["video"])
			if strings.Contains(tc.mpd, "thumbs") {
				require.Positive(t, nrSegs["image"])
			}
			if strings.Contains(tc.opts, "subs") {
				require.Positive(t, nrSegs["text"])
			}
		})
	}
}

// TestPrftSignaling checks that the MPD only signals prft boxes that are there.
func TestPrftSignaling(t *testing.T) {
	_, get := testLiveServer(t)
	for _, tc := range []struct {
		opts                    string
		wantElement, wantInband bool
	}{
		{"", false, false},
		{"prft_0/", false, false},
		{"prft_1/", true, true},
		{"ato_1/chunkdur_1/", true, false},
		{"prft_1/ato_1/chunkdur_1/", true, true},
	} {
		status, body := get("/livesim2/"+tc.opts+"testpic_2s/Manifest.mpd", 100_000)
		require.Equal(t, http.StatusOK, status, string(body))
		require.Equal(t, tc.wantElement, bytes.Contains(body, []byte("<ProducerReferenceTime ")), tc.opts)
		require.Equal(t, tc.wantInband, bytes.Contains(body, []byte(`inband="true"`)), tc.opts)
	}
}

// TestPrftChunks checks that each chunk has a prft box with the media time and the UTC time of its
// first presented frame, and that a chunk is the same whenever it is requested.
func TestPrftChunks(t *testing.T) {
	_, get := testLiveServer(t)
	cases := []struct {
		desc, opts, segment string
		timescale           int64
	}{
		{"video", "", "V300/50.m4s", 90000},
		{"encrypted video", "eccp_cenc/", "V300/50.m4s", 90000},
		{"audio", "", "A48/50.m4s", 48000},
		{"generated subtitles", "timesubsstpp_en/", "timestpp-en/50.m4s", 1000},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			path := "/livesim2/prft_1/chunkdur_0.5/ato_1.5/" + tc.opts + "testpic_2s/" + tc.segment
			status, body := get(path, 110_000)
			require.Equal(t, http.StatusOK, status, string(body))
			boxes := []string{"styp"}
			frags := decodeFragments(t, body)
			require.Len(t, frags, 4)
			for i, frag := range frags {
				boxes = append(boxes, "prft", "moof", "mdat")
				mediaTime := firstMediaTime(t, frag)
				requirePrft(t, frag, ntpAt(mediaTime, tc.timescale), uint64(mediaTime))
				require.InDelta(t, 100+0.5*float64(i), float64(mediaTime)/float64(tc.timescale), 0.1)
			}
			require.Equal(t, boxes, topBoxes(t, body))
			_, again := get(path, 115_000)
			require.True(t, bytes.Equal(body, again), "same chunks later")
		})
	}
}

// TestPrftPartialSegments checks the prft box of Partial Segments.
func TestPrftPartialSegments(t *testing.T) {
	_, get := testLiveServer(t)
	for subNr := range 4 {
		// Segment 51 covers 102-104 s.
		path := strings.Replace(ssrPartialPath("0.5", subNr), "/livesim2/", "/livesim2/prft_1/", 1)
		status, body := get(path, 102_500+500*subNr)
		require.Equal(t, http.StatusOK, status, string(body))
		frag := decodeFragments(t, body)[0]
		mediaTime := firstMediaTime(t, frag)
		require.InDelta(t, 102+0.5*float64(subNr), float64(mediaTime-1024)/15360, 0.05)
		requirePrft(t, frag, ntpAt(mediaTime-1024, 15360), uint64(mediaTime)) // the edit list starts at 1024
	}
}

// TestPrftWithC2PA checks that the prft box is covered by the C2PA signature, and comes before the emsg boxes.
func TestPrftWithC2PA(t *testing.T) {
	ts, server := c2paTestServer(t)
	for _, tc := range []struct {
		opts, rep, boxes string
	}{
		{"", "V300", "styp prft emsg moof mdat"},
		{"", "A48", "styp prft emsg moof mdat"},
		{"scte35_1/", "V300", "styp prft emsg emsg moof mdat"},
	} {
		found := false
		for nr := 270; nr <= 300; nr++ {
			status, seg := c2paGet(t, fmt.Sprintf("%s/livesim2/prft_1/c2pa_vsi/%stestpic_2s/%s/%d.m4s?nowMS=610000",
				ts.URL, tc.opts, tc.rep, nr))
			require.Equal(t, http.StatusOK, status, string(seg))
			key := c2paRepOf(t, server, tc.rep).signer.PublicKey()
			_, err := c2pavsi.Verify(seg, key)
			require.NoError(t, err)
			seg[bytes.Index(seg, []byte("prft"))+20] ^= 1 // in ntp_timestamp
			_, err = c2pavsi.Verify(seg, key)
			require.Error(t, err)
			found = found || strings.Join(topBoxes(t, seg), " ") == tc.boxes
		}
		require.True(t, found, "%s%s: no segment with %s", tc.opts, tc.rep, tc.boxes)
	}
}
