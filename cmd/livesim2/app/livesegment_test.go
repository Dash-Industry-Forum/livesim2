// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	m "github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLiveSegment(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	logger := slog.Default()
	err := am.discoverAssets(logger)
	require.NoError(t, err)
	log := slog.Default()

	cases := []struct {
		asset           string
		initialization  string
		media           string
		segmentMimeType string
		mediaTimescale  int
	}{
		{
			asset:           "WAVE/vectors/cfhd_sets/12.5_25_50/t3/2022-10-17",
			initialization:  "1/init.mp4",
			media:           "1/$NrOrTime$.m4s",
			segmentMimeType: "video/mp4",
			mediaTimescale:  12800,
		},
		{
			asset:           "testpic_2s",
			initialization:  "V300/init.mp4",
			media:           "V300/$NrOrTime$.m4s",
			segmentMimeType: "video/mp4",
			mediaTimescale:  90000,
		},
		{
			asset:           "testpic_2s_av1",
			initialization:  "av1/init.mp4",
			media:           "av1/$NrOrTime$.m4s",
			segmentMimeType: "video/mp4",
			mediaTimescale:  12800,
		},
		{
			asset:           "testpic_2s",
			initialization:  "A48/init.mp4",
			media:           "A48/$NrOrTime$.m4s",
			segmentMimeType: "audio/mp4",
			mediaTimescale:  48000,
		},
	}
	var drmCfg *drm.DrmConfig = nil
	for _, tc := range cases {
		t.Run(tc.asset, func(t *testing.T) {
			for _, mpdType := range []string{"Number", "TimelineTime"} {
				for _, startTimeS := range []int{0, 1_700_000_000} {
					asset, ok := am.findAsset(tc.asset)
					require.True(t, ok)
					require.NoError(t, err)
					cfg := NewResponseConfig()
					cfg.StartTimeS = startTimeS
					switch mpdType {
					case "Number":
					case "TimelineTime":
						cfg.SegTimelineMode = SegTimelineModeTime
					case "TimelineNumber":
						cfg.SegTimelineMode = SegTimelineModeNr
					}
					nowMS := startTimeS*1000 + 100_000
					rr := httptest.NewRecorder()
					wroteInit, err := writeInitSegment(log, rr, cfg, drmCfg, asset, "2/init.mp4")
					require.False(t, wroteInit)
					require.NoError(t, err)
					rr = httptest.NewRecorder()
					wroteInit, err = writeInitSegment(log, rr, cfg, drmCfg, asset, tc.initialization)
					require.True(t, wroteInit)
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, rr.Code)
					initSeg := rr.Body.Bytes()
					sr := bits.NewFixedSliceReader(initSeg)
					mp4d, err := mp4.DecodeFileSR(sr)
					require.NoError(t, err)
					mediaTimescale := int(mp4d.Moov.Trak.Mdia.Mdhd.Timescale)
					assert.Equal(t, tc.mediaTimescale, mediaTimescale)
					media := tc.media
					nr := 40
					mediaTime := nr * 2 * mediaTimescale // This is exact even for audio for nr == 40
					switch mpdType {
					case "Number", "TimelineNumber":
						media = strings.ReplaceAll(media, "$NrOrTime$", fmt.Sprintf("%d", nr))
					default: // "TimelineTime":
						media = strings.ReplaceAll(media, "$NrOrTime$", fmt.Sprintf("%d", mediaTime))
					}
					so, err := genLiveSegment(log, vodFS, asset, cfg, media, nowMS, false /*isLast */)
					require.NoError(t, err, "%s startTimeS=%d", mpdType, startTimeS)
					require.Equal(t, tc.segmentMimeType, so.meta.rep.SegmentType())
					seg := so.seg
					bdt := seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
					require.Equal(t, mediaTime, int(bdt))
				}
			}
		})
	}
}

// TestStoppedEventSegments checks that once the stop_ time has passed, all segments of the event
// are available, as the static MPD describes them, and that none after the stop time are (#387).
func TestStoppedEventSegments(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	require.NoError(t, am.discoverAssets(log))
	asset, ok := am.findAsset("testpic_2s")
	require.True(t, ok)

	const startS, stopS = 1000, 2140 // 570 segments of 2 s
	for _, mpdType := range []string{"Number", "TimelineTime"} {
		for _, rep := range []struct {
			media     string
			timescale int
			frameDur  uint64
		}{{"V300/%d.m4s", 90000, 1}, {"A48/%d.m4s", 48000, 1024}} {
			cfg := NewResponseConfig()
			cfg.StartTimeS = startS
			cfg.StopTimeS = new(stopS)
			if mpdType == "TimelineTime" {
				cfg.SegTimelineMode = SegTimelineModeTime
			}
			segment := func(idx int, nowS int) error {
				id := int(cfg.getStartNr()) + idx
				if mpdType == "TimelineTime" {
					// Audio segments start at the first AAC frame at or after the video segment.
					id = int(calcAudioTimeFromRef(uint64(idx*2*90000), 90000, rep.frameDur, uint64(rep.timescale)))
				}
				_, err := genLiveSegment(log, vodFS, asset, cfg, fmt.Sprintf(rep.media, id), nowS*1000, false)
				return err
			}
			desc := fmt.Sprintf("%s %s", mpdType, rep.media)
			// While live, the time-shift buffer applies.
			require.ErrorIs(t, segment(0, startS+600), errGone, desc)
			require.NoError(t, segment(290, startS+600), desc)
			// A minute after the stop, the whole event is available, and nothing after it.
			require.NoError(t, segment(0, stopS+60), desc)
			require.NoError(t, segment(569, stopS+60), desc)
			require.ErrorIs(t, segment(570, stopS+60), errNotFound, desc)
		}
	}
}

// TestAc3Timing checks that the generated segments end within one frame from nominal segment duration.
func TestAc3Timing(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	err := am.discoverAssets(log)
	require.NoError(t, err)

	asset, ok := am.findAsset("bbb_hevc_ac3_8s")
	require.True(t, ok)
	cfg := NewResponseConfig()
	nowMS := 20_000
	for sNr := 0; sNr <= 5; sNr++ {
		media := "audio_$NrOrTime$.m4s"
		media = strings.ReplaceAll(media, "$NrOrTime$", fmt.Sprintf("%d", sNr))
		so, err := genLiveSegment(log, vodFS, asset, cfg, media, nowMS, false /* isLast */)
		require.NoError(t, err)
		bmdt := int(so.seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime())
		overShoot := bmdt - (2 * sNr * 48000)
		require.Less(t, overShoot, 1536)
		require.GreaterOrEqual(t, overShoot, 0)
	}
}

func TestCheckAudioSegmentTimeAddressing(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	err := am.discoverAssets(log)
	require.NoError(t, err)

	cases := []struct {
		asset        string
		media        string
		refSegDur    uint64
		refTimescale uint64
		nowMS        int
		segNrStart   int
		segNrEnd     int
		nrSamplesMod []int
	}{
		{asset: "WAVE/vectors/cfhd_sets/14.985_29.97_59.94/t1/2022-10-17",
			media: "A48/$NrOrTime$.m4s", refSegDur: 2002, refTimescale: 1000, nowMS: 50_000, segNrStart: 3, segNrEnd: 4,
			nrSamplesMod: []int{94, 94, 94, 94, 94}},
		{asset: "testpic_6s", media: "A48/$NrOrTime$.m4s", refSegDur: 6000, refTimescale: 1000, nowMS: 50_000, segNrStart: 3, segNrEnd: 7,
			nrSamplesMod: []int{282, 281, 281, 281}},
	}

	for _, c := range cases {
		for _, mpdType := range []string{"TimelineTime", "Number"} {
			asset, ok := am.findAsset(c.asset)
			require.True(t, ok)
			cfg := NewResponseConfig()
			switch mpdType {
			case "Number":
			case "TimelineTime":
				cfg.SegTimelineMode = SegTimelineModeTime
			case "TimelineNumber":
				cfg.SegTimelineMode = SegTimelineModeNr
			}
			for nr := c.segNrStart; nr <= c.segNrEnd; nr++ {
				mediaTime := calcAudioTimeFromRef(uint64(nr)*c.refSegDur, c.refTimescale, 1024, 48000)
				var segMedia string
				switch mpdType {
				case "Number", "TimelineNumber":
					segMedia = strings.ReplaceAll(c.media, "$NrOrTime$", fmt.Sprintf("%d", nr))
				default:
					segMedia = strings.ReplaceAll(c.media, "$NrOrTime$", fmt.Sprintf("%d", mediaTime))
				}
				so, err := genLiveSegment(log, vodFS, asset, cfg, segMedia, c.nowMS, false /* isLast */)
				require.NoError(t, err)
				trun := so.seg.Fragments[0].Moof.Traf.Trun
				nrSamples := c.nrSamplesMod[nr%len(c.nrSamplesMod)]
				require.Equal(t, nrSamples, len(trun.Samples))
				t.Logf("nr %d segData: %s mpdType: %s mediaTime: %d\n", nr, so.meta.rep.SegmentType(), mpdType, mediaTime)
			}
		}
	}
}

func TestLiveThumbSegment(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	err := am.discoverAssets(log)
	require.NoError(t, err)

	cases := []struct {
		asset           string
		media           string
		segmentMimeType string
		mediaTimescale  int
		origPath        string
		reqNr           int
		nrSegs          int
	}{
		{
			asset:           "testpic_2s",
			media:           "thumbs/$NrOrTime$.jpg",
			segmentMimeType: "image/jpeg",
			mediaTimescale:  1,
			origPath:        "testdata/assets/testpic_2s/thumbs",
			reqNr:           43,
			nrSegs:          4,
		},
	}
	for _, tc := range cases {
		for _, mpdType := range []string{"Number", "TimelineTime"} {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok)
			cfg := NewResponseConfig()
			switch mpdType {
			case "Number":
			case "TimelineTime":
				cfg.SegTimelineMode = SegTimelineModeTime
			case "TimelineNumber":
				cfg.SegTimelineMode = SegTimelineModeNr
			}
			nowMS := 100_000
			media := tc.media
			// Always number, even if MPD is timelinetime
			media = strings.ReplaceAll(media, "$NrOrTime$", fmt.Sprintf("%d", tc.reqNr))
			so, err := genLiveSegment(log, vodFS, asset, cfg, media, nowMS, false /* isLast */)
			require.NoError(t, err)
			origNr := tc.reqNr%tc.nrSegs + 1 // one-based
			require.Equal(t, tc.segmentMimeType, so.meta.rep.SegmentType())
			origSeg, err := os.ReadFile(path.Join(tc.origPath, fmt.Sprintf("%d.jpg", origNr)))
			require.NoError(t, err)
			require.Equal(t, origSeg, so.data)
		}
	}
}

// TestWriteChunkedSegment runs in a synctest bubble, so the chunk pacing takes no real time
// and can be checked exactly.
func TestWriteChunkedSegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		vodFS := os.DirFS("testdata/assets")
		am := newAssetMgr(vodFS, "", false, false)
		log := slog.Default()
		err := am.discoverAssets(log)
		require.NoError(t, err)
		cfg := NewResponseConfig()
		cfg.AvailabilityTimeCompleteFlag = false
		cfg.AvailabilityTimeOffsetS = 7.0
		chunkDur := 1.0
		cfg.ChunkDurS = &chunkDur
		err = logging.InitSlog("debug", "discard")
		require.NoError(t, err)

		cases := []struct {
			asset          string
			initialization string
			media          string
			mediaTimescale int
			pacingDur      time.Duration
		}{
			{
				asset:          "testpic_8s",
				media:          "V300/$NrOrTime$.m4s",
				mediaTimescale: 15360,
				// At 86s, the chunks ending at 87s and 88s are not yet available
				pacingDur: 2 * time.Second,
			},
		}
		for _, tc := range cases {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok)
			require.NoError(t, err)
			nowMS := 86_000
			rr := httptest.NewRecorder()
			segmentPart := strings.Replace(tc.media, "$NrOrTime$", "10", 1)
			mediaTime := 80 * tc.mediaTimescale
			start := time.Now()
			err := writeChunkedSegment(context.Background(), log, rr, cfg, nil, vodFS, asset, segmentPart, nowMS, nil, false /* isLast */)
			require.NoError(t, err)
			require.Equal(t, tc.pacingDur, time.Since(start), "time to write the chunks")
			seg := rr.Body.Bytes()
			sr := bits.NewFixedSliceReader(seg)
			mp4d, err := mp4.DecodeFileSR(sr)
			require.NoError(t, err)
			bdt := mp4d.Segments[0].Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
			require.Equal(t, mediaTime, int(bdt))
			require.Equal(t, 8, len(mp4d.Segments[0].Fragments))
		}
	})
}

// TestChunkSegmentAcrossFragments checks that a chunk with samples from two fragments of
// a segment gets their data in order, both as samples and as the encoded mdat payload.
// The chunks also keep the trun version 0 of the segment, since the track has an edit list (#386).
func TestChunkSegmentAcrossFragments(t *testing.T) {
	init := mp4.CreateEmptyInit()
	init.AddEmptyTrack(1000, "video", "und")
	init.Moov.Trak.Edts = &mp4.EdtsBox{}
	trackID := init.Moov.Trak.Tkhd.TrackID
	// Two fragments with three 100ms samples each. The data of sample n is {n, n}.
	var buf bytes.Buffer
	for nr := range uint32(2) {
		frag, err := mp4.CreateFragment(nr+1, trackID)
		require.NoError(t, err)
		frag.Moof.Traf.Trun.Version = 0
		for i := range uint32(3) {
			n := byte(3*nr + i + 1)
			frag.AddFullSample(mp4.FullSample{
				Flags: mp4.SyncSampleFlags, Dur: 100, Size: 2,
				DecodeTime: uint64(100 * (3*nr + i)),
				Data:       []byte{n, n},
			})
		}
		require.NoError(t, frag.Encode(&buf))
	}
	f, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(buf.Bytes()))
	require.NoError(t, err)
	seg := f.Segments[0]
	require.Len(t, seg.Fragments, 2)

	meta := segMeta{newTime: 5000, newNr: 7, newDur: 600}
	chunks, err := chunkSegment(init, seg, meta, 400, nil, nil)
	require.NoError(t, err)
	wantData := [][]byte{{1, 1, 2, 2, 3, 3, 4, 4}, {5, 5, 6, 6}}
	wantDur := []uint64{400, 200}
	wantTime := []uint64{5000, 5400}
	i := 0
	for chk, err := range chunks {
		require.NoError(t, err)
		require.Less(t, i, len(wantData), "too many chunks")
		require.Equal(t, wantData[i], chk.frag.Mdat.Payload(), "chunk %d", i)
		var out bytes.Buffer
		require.NoError(t, chk.frag.Encode(&out))
		require.Equal(t, wantData[i], out.Bytes()[out.Len()-len(wantData[i]):], "chunk %d", i)
		require.Equal(t, wantDur[i], chk.dur, "chunk %d", i)
		require.Equal(t, wantTime[i], chk.frag.Moof.Traf.Tfdt.BaseMediaDecodeTime(), "chunk %d", i)
		require.Equal(t, byte(0), chk.frag.Moof.Traf.Trun.Version, "chunk %d", i)
		fss, err := chk.frag.GetFullSamples(init.Moov.Mvex.Trex)
		require.NoError(t, err)
		require.Len(t, fss, len(wantData[i])/2)
		for j, fs := range fss {
			require.Equal(t, wantData[i][2*j:2*j+2], fs.Data, "chunk %d sample %d", i, j)
		}
		i++
	}
	require.Equal(t, len(wantData), i, "number of chunks")

	// Only the requested chunk is made. Without an edit list, it has trun version 1.
	init.Moov.Trak.Edts = nil
	chunks, err = chunkSegment(init, seg, meta, 400, new(1), nil)
	require.NoError(t, err)
	nrChunks := 0
	for chk, err := range chunks {
		require.NoError(t, err)
		require.Nil(t, chk.styp)
		require.Equal(t, wantData[1], chk.frag.Mdat.Payload())
		require.Equal(t, byte(1), chk.frag.Moof.Traf.Trun.Version)
		nrChunks++
	}
	require.Equal(t, 1, nrChunks)
}

func TestNewTrunVersion(t *testing.T) {
	require.Equal(t, byte(0), newTrunVersion(true, 0))
	require.Equal(t, byte(1), newTrunVersion(false, 0), "version 0 with composition offsets needs an edit list")
	require.Equal(t, byte(1), newTrunVersion(true, 1))
	require.Equal(t, byte(1), newTrunVersion(false, 1))
}

func TestAvailabilityTime(t *testing.T) {
	testCases := []struct {
		desc       string
		availTimeS float64
		nowS       float64
		tsbd       float64
		ato        float64
		wantedErr  string
	}{
		{
			desc:       "too early",
			availTimeS: 4,
			nowS:       2,
			tsbd:       10,
			ato:        0,
			wantedErr:  "too early by 2000ms",
		},
		{
			desc:       "ato > 0",
			availTimeS: 14,
			nowS:       12,
			tsbd:       10,
			ato:        2,
			wantedErr:  "",
		},
		{
			desc:       "fine",
			availTimeS: 14,
			nowS:       15,
			tsbd:       10,
			ato:        0,
			wantedErr:  "",
		},
		{
			desc:       "too late",
			availTimeS: 140,
			nowS:       120,
			tsbd:       10,
			ato:        0,
			wantedErr:  "too late",
		},
		{
			desc:       "infinite ato future",
			availTimeS: 140,
			nowS:       120,
			tsbd:       10,
			ato:        math.Inf(1),
			wantedErr:  "",
		},
		{
			desc:       "infinite ato past",
			availTimeS: 5,
			nowS:       120,
			tsbd:       10,
			ato:        math.Inf(1),
			wantedErr:  "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			err := CheckTimeValidity(tc.availTimeS, tc.nowS, tc.tsbd, tc.ato)
			if tc.wantedErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err, tc.wantedErr)
			}
		})
	}
}

func TestTTMLTimeShifts(t *testing.T) {
	cases := []struct {
		desc       string
		ttml       string
		offsetMS   uint64
		wantedTTML string
	}{
		{
			desc:       "timestamps with fraction",
			ttml:       `begin="00:00:00.000" end="00:00:00.500"`,
			offsetMS:   3600000500,
			wantedTTML: `begin="1000:00:00.500" end="1000:00:01.000"`,
		},
		{
			desc:       "no fraction",
			ttml:       `begin="00:00:00" end="00:00:01"`,
			offsetMS:   500,
			wantedTTML: `begin="00:00:00.500" end="00:00:01.500"`,
		},
	}

	for _, c := range cases {
		gotTTMLBytes, err := shiftTTMLTimestamps([]byte(c.ttml), c.offsetMS)
		require.NoError(t, err)
		gotTTML := string(gotTTMLBytes)
		assert.Equal(t, c.wantedTTML, gotTTML)
	}
}

func TestStartNumber(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	err := am.discoverAssets(log)
	require.NoError(t, err)
	err = logging.InitSlog("debug", "discard")
	require.NoError(t, err)

	cases := []struct {
		asset              string
		media              string
		nowMS              int
		startNr            uint32
		requestNr          int
		expectedDecodeTime int
		expectedErr        string
	}{
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_000,
			startNr:            0,
			requestNr:          0,
			expectedDecodeTime: 0,
			expectedErr:        "",
		},
		{
			asset:       "testpic_2s",
			media:       "V300/$NrOrTime$.m4s",
			nowMS:       50_000,
			startNr:     5,
			requestNr:   0,
			expectedErr: "createOutSeg: not found",
		},
		{
			asset:              "testpic_2s",
			media:              "A48/$NrOrTime$.m4s",
			nowMS:              50_000,
			startNr:            5,
			requestNr:          5,
			expectedDecodeTime: 0,
			expectedErr:        "",
		},
	}
	for _, tc := range cases {
		asset, ok := am.findAsset(tc.asset)
		require.True(t, ok)
		require.NoError(t, err)
		cfg := NewResponseConfig()
		cfg.StartNr = new(tc.startNr)
		media := strings.Replace(tc.media, "$NrOrTime$", fmt.Sprintf("%d", (tc.requestNr)), 1)
		so, err := genLiveSegment(log, vodFS, asset, cfg, media, tc.nowMS, false /* isLast */)
		if tc.expectedErr != "" {
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.expectedErr)
			continue
		}
		require.NoError(t, err)
		moof := so.seg.Fragments[0].Moof
		seqNr := moof.Mfhd.SequenceNumber
		require.Equal(t, tc.requestNr, int(seqNr), "response segment sequence number")
		decodeTime := moof.Traf.Tfdt.BaseMediaDecodeTime()
		require.Equal(t, tc.expectedDecodeTime, int(decodeTime), "response segment decode time")

	}
}

func TestLLSegmentAvailability(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	log := slog.Default()
	err := am.discoverAssets(log)
	require.NoError(t, err)
	err = logging.InitSlog("error", "discard")
	require.NoError(t, err)

	cases := []struct {
		asset              string
		media              string
		nowMS              int
		startNr            uint32
		mpdType            string
		requestMedia       int
		expectedNr         int
		expectedDecodeTime int
		expectedErr        string
	}{
		{
			asset:        "testpic_2s",
			media:        "V300/$NrOrTime$.m4s",
			nowMS:        50_000,
			mpdType:      "Number",
			requestMedia: 25,
			expectedErr:  "too early",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			mpdType:            "Number",
			requestMedia:       25,
			expectedNr:         25,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			mpdType:            "TimelineNumber",
			requestMedia:       25,
			expectedNr:         25,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			mpdType:            "TimelineTime",
			requestMedia:       4_500_000,
			expectedNr:         25,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			startNr:            1,
			mpdType:            "Number",
			requestMedia:       26,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		{
			asset:        "testpic_2s",
			media:        "V300/$NrOrTime$.m4s",
			nowMS:        50_500,
			startNr:      1,
			mpdType:      "Number",
			requestMedia: 27,
			expectedErr:  "too early",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			mpdType:            "TimelineNumber",
			startNr:            1,
			requestMedia:       26,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		{
			asset:              "testpic_2s",
			media:              "V300/$NrOrTime$.m4s",
			nowMS:              50_500,
			mpdType:            "TimelineTime",
			startNr:            1,
			requestMedia:       4_500_000,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
			expectedErr:        "",
		},
		// VoD asset with SegmentTimeline and $Number$, in all three live formats.
		{
			asset:              "timeline_number_2s",
			media:              "V400/$NrOrTime$.m4s",
			nowMS:              50_500,
			startNr:            1,
			mpdType:            "Number",
			requestMedia:       26,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
		},
		{
			asset:              "timeline_number_2s",
			media:              "V400/$NrOrTime$.m4s",
			nowMS:              50_500,
			startNr:            1,
			mpdType:            "TimelineNumber",
			requestMedia:       26,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
		},
		{
			asset:              "timeline_number_2s",
			media:              "V400/$NrOrTime$.m4s",
			nowMS:              50_500,
			startNr:            1,
			mpdType:            "TimelineTime",
			requestMedia:       4_500_000,
			expectedNr:         26,
			expectedDecodeTime: 50 * 90000,
		},
		{
			asset:              "timeline_number_2s",
			media:              "A128/$NrOrTime$.m4s",
			nowMS:              51_000,
			startNr:            1,
			mpdType:            "TimelineTime",
			requestMedia:       6*384_000 + 96_256, // second segment of the seventh loop
			expectedNr:         26,
			expectedDecodeTime: 6*384_000 + 96_256,
		},
		{
			asset:              "WAVE/av",
			media:              "aac/$NrOrTime$.m4s",
			nowMS:              10_000, // Early time where segment 0 time=0, duration shortened
			mpdType:            "TimelineTime",
			requestMedia:       0,  // Client requests time=0 - this is NOT shifted for segment 0
			expectedNr:         0,  // Should return segment 0 (0-based sequence number)
			expectedDecodeTime: 0,  // Expected decode time
			expectedErr:        "", // Should work - no mapping needed for segment 0
		},
		{
			asset:              "WAVE/av",
			media:              "aac/$NrOrTime$.m4s",
			nowMS:              70_000, // Later time where segment time is shifted
			mpdType:            "TimelineTime",
			requestMedia:       3069952, // Client requests adjusted time 64*48000-2048
			expectedNr:         32,      // Should map to correct segment number
			expectedDecodeTime: 3072000, // Original unadjusted decode time
			expectedErr:        "",      // Should work when implemented
		},
	}
	for _, tc := range cases {
		asset, ok := am.findAsset(tc.asset)
		require.True(t, ok)
		require.NoError(t, err)
		cfg := NewResponseConfig()
		cfg.AvailabilityTimeCompleteFlag = false
		cfg.AvailabilityTimeOffsetS = 1.5
		switch tc.mpdType {
		case "TimelineTime":
			cfg.SegTimelineMode = SegTimelineModeTime
		case "TimelineNumber":
			cfg.SegTimelineMode = SegTimelineModeNr
		case "Number":
			// Nothing
		default:
			require.Fail(t, "unknown mpdType")
		}
		if tc.startNr != 0 {
			cfg.StartNr = new(tc.startNr)
		}
		media := strings.Replace(tc.media, "$NrOrTime$", fmt.Sprintf("%d", (tc.requestMedia)), 1)
		so, err := genLiveSegment(log, vodFS, asset, cfg, media, tc.nowMS, false /* isLast */)
		if tc.expectedErr != "" {
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.expectedErr)
			continue
		}
		require.NoError(t, err)
		moof := so.seg.Fragments[0].Moof
		seqNr := moof.Mfhd.SequenceNumber
		require.Equal(t, tc.expectedNr, int(seqNr), "response segment sequence number")
		decodeTime := moof.Traf.Tfdt.BaseMediaDecodeTime()
		require.Equal(t, tc.expectedDecodeTime, int(decodeTime), "response segment decode time")
	}
}

func TestSegmentStatusCodeResponse(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	logger := slog.Default()
	err := am.discoverAssets(logger)
	require.NoError(t, err)

	cases := []struct {
		desc     string
		asset    string
		media    string
		mpdType  string
		nrOrTime int
		ss       []SegStatusCodes
		nowMS    int
		expCode  int
	}{
		{
			desc:     "hit cyclic 404",
			asset:    "testpic_2s",
			media:    "V300/$NrOrTime$.m4s",
			mpdType:  "Number",
			nrOrTime: 30,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404, Rsq: 0},
			},
			expCode: 404,
		},
		{
			desc:     "miss cyclic 404",
			asset:    "testpic_2s",
			media:    "V300/$NrOrTime$.m4s",
			mpdType:  "Number",
			nrOrTime: 31,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404, Rsq: 0},
			},
			expCode: 0,
		},
		{
			desc:     "hit cyclic 404 for timeline time",
			asset:    "testpic_2s",
			media:    "V300/$NrOrTime$.m4s",
			mpdType:  "TimelineTime",
			nrOrTime: 90000 * 30,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404},
			},
			expCode: 404,
		},
		{
			desc:     "miss cyclic 404 for timeline time",
			asset:    "testpic_2s",
			media:    "V300/$NrOrTime$.m4s",
			mpdType:  "TimelineTime",
			nrOrTime: 90000 * 32,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404},
			},
			expCode: 0,
		},
		{
			desc:     "hit cyclic 404 with specific rep",
			asset:    "testpic_2s",
			media:    "A48/$NrOrTime$.m4s",
			mpdType:  "Number",
			nrOrTime: 30,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404, Reps: []string{"A48"}},
			},
			expCode: 404,
		},
		{
			desc:     "hit cyclic 404 but not specific rep",
			asset:    "testpic_2s",
			media:    "A48/$NrOrTime$.m4s",
			mpdType:  "Number",
			nrOrTime: 30,
			nowMS:    90_000,
			ss: []SegStatusCodes{
				{Cycle: 30, Code: 404, Reps: []string{"V300"}},
			},
			expCode: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok)
			require.NoError(t, err)
			cfg := NewResponseConfig()
			switch tc.mpdType {
			case "Number":
			case "TimelineTime":
				cfg.SegTimelineMode = SegTimelineModeTime
			case "TimelineNumber":
				cfg.SegTimelineMode = SegTimelineModeNr
			}
			cfg.SegStatusCodes = tc.ss
			media := strings.ReplaceAll(tc.media, "$NrOrTime$", fmt.Sprintf("%d", tc.nrOrTime))
			rr := httptest.NewRecorder()
			code, err := writeSegment(context.TODO(), rr, slog.Default(), cfg, nil,
				vodFS, asset, media, tc.nowMS, nil, false /* isLast */)
			require.NoError(t, err)
			require.Equal(t, tc.expCode, code)
		})
	}
}

// TestMpeghAssets tests MPEG-H assets with 1.6s segment duration
func TestMpeghAssets(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	logger := slog.Default()
	err := am.discoverAssets(logger)
	require.NoError(t, err)

	testCases := []struct {
		asset                  string
		mpdName                string
		audioRepId             string
		videoRepId             string
		expectedAudioTimescale int
		expectedVideoTimescale int
		expectedSegmentDurMs   int
		expectedAudioCodec     string
		expectedVideoCodec     string
	}{
		{
			asset:                  "mpegh_BL_1_6",
			mpdName:                "BL_1_6.mpd",
			audioRepId:             "mhm1_64kbps_per_signal",
			videoRepId:             "hvc1_10000kbps",
			expectedAudioTimescale: 48000,
			expectedVideoTimescale: 50,
			expectedSegmentDurMs:   1600, // 1.6 seconds
			expectedAudioCodec:     "mhm1.0x10",
			expectedVideoCodec:     "hvc1.1.6.L123.90",
		},
		{
			asset:                  "mpegh_LC_1_6",
			mpdName:                "LC_1_6.mpd",
			audioRepId:             "mhm1_64kbps_per_signal",
			videoRepId:             "hvc1_10000kbps",
			expectedAudioTimescale: 48000,
			expectedVideoTimescale: 50,
			expectedSegmentDurMs:   1600, // 1.6 seconds
			expectedAudioCodec:     "mhm1.0x0B",
			expectedVideoCodec:     "hvc1.1.6.L123.90",
		},
	}

	var drmCfg *drm.DrmConfig = nil
	for _, tc := range testCases {
		t.Run(tc.asset, func(t *testing.T) {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok, "Asset %s not found", tc.asset)

			cfg := NewResponseConfig()
			nowMS := 10_000 // 10 seconds into stream

			// Test MPD generation
			liveMPD, err := LiveMPD(asset, tc.mpdName, cfg, nil, nowMS)
			require.NoError(t, err, "Failed to generate live MPD")
			require.NotNil(t, liveMPD, "Live MPD is nil")
			require.Len(t, liveMPD.Periods, 1, "Expected exactly one period")
			require.Len(t, liveMPD.Periods[0].AdaptationSets, 2, "Expected exactly two adaptation sets")

			// Test audio and video adaptation sets
			var audioAS, videoAS *m.AdaptationSetType
			for _, as := range liveMPD.Periods[0].AdaptationSets {
				switch as.ContentType {
				case "audio":
					audioAS = as
				case "video":
					videoAS = as
				}
			}
			require.NotNil(t, audioAS, "Audio adaptation set not found")
			require.NotNil(t, videoAS, "Video adaptation set not found")

			// Verify audio adaptation set
			require.Equal(t, tc.expectedAudioCodec, audioAS.Codecs, "Audio codec mismatch")
			require.Equal(t, "audio/mp4", audioAS.MimeType, "Audio mime type mismatch")
			require.Equal(t, tc.expectedAudioTimescale, int(*audioAS.SegmentTemplate.Timescale), "Audio timescale mismatch")
			expectedAudioDuration := tc.expectedSegmentDurMs * tc.expectedAudioTimescale / 1000
			require.Equal(t, expectedAudioDuration, int(*audioAS.SegmentTemplate.Duration), "Audio duration mismatch")

			// Verify video adaptation set
			require.Equal(t, tc.expectedVideoCodec, videoAS.Codecs, "Video codec mismatch")
			require.Equal(t, "video/mp4", videoAS.MimeType, "Video mime type mismatch")
			require.Equal(t, tc.expectedVideoTimescale, int(*videoAS.SegmentTemplate.Timescale), "Video timescale mismatch")
			expectedVideoDuration := tc.expectedSegmentDurMs * tc.expectedVideoTimescale / 1000
			require.Equal(t, expectedVideoDuration, int(*videoAS.SegmentTemplate.Duration), "Video duration mismatch")

			// Test audio init segment
			audioInitPath := fmt.Sprintf("%s_init.mp4", tc.audioRepId)
			rr := httptest.NewRecorder()
			wroteInit, err := writeInitSegment(logger, rr, cfg, drmCfg, asset, audioInitPath)
			require.True(t, wroteInit, "Failed to write audio init segment")
			require.NoError(t, err, "Error writing audio init segment")
			require.Equal(t, http.StatusOK, rr.Code, "Audio init segment returned wrong status code")

			// Verify audio init segment content
			initSeg := rr.Body.Bytes()
			require.Greater(t, len(initSeg), 0, "Audio init segment is empty")
			sr := bits.NewFixedSliceReader(initSeg)
			mp4File, err := mp4.DecodeFileSR(sr)
			require.NoError(t, err, "Failed to parse audio init segment")
			require.NotNil(t, mp4File.Init, "Init segment has no init part")
			audioTimescale := int(mp4File.Moov.Trak.Mdia.Mdhd.Timescale)
			require.Equal(t, tc.expectedAudioTimescale, audioTimescale, "Audio init segment timescale mismatch")

			// Test audio media segment (segment 0)
			audioMediaPath := fmt.Sprintf("%s_0.m4s", tc.audioRepId)
			so, err := genLiveSegment(logger, vodFS, asset, cfg, audioMediaPath, nowMS, false)
			require.NoError(t, err, "Failed to generate audio segment")
			require.NotNil(t, so, "Audio segment output is nil")
			require.Equal(t, "audio/mp4", so.meta.rep.SegmentType(), "Audio segment wrong type")

			// Verify audio segment timing (1.6s duration = 76800 at 48kHz)
			seg := so.seg
			require.Len(t, seg.Fragments, 1, "Expected exactly one fragment in audio segment")
			baseDecodeTime := seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
			require.Equal(t, 0, int(baseDecodeTime), "First audio segment should start at time 0")

			// Test video init segment
			videoInitPath := fmt.Sprintf("%s_init.mp4", tc.videoRepId)
			rr = httptest.NewRecorder()
			wroteInit, err = writeInitSegment(logger, rr, cfg, drmCfg, asset, videoInitPath)
			require.True(t, wroteInit, "Failed to write video init segment")
			require.NoError(t, err, "Error writing video init segment")
			require.Equal(t, http.StatusOK, rr.Code, "Video init segment returned wrong status code")

			// Verify video init segment content
			initSeg = rr.Body.Bytes()
			require.Greater(t, len(initSeg), 0, "Video init segment is empty")
			sr = bits.NewFixedSliceReader(initSeg)
			mp4File, err = mp4.DecodeFileSR(sr)
			require.NoError(t, err, "Failed to parse video init segment")
			require.NotNil(t, mp4File.Init, "Init segment has no init part")
			videoTimescale := int(mp4File.Moov.Trak.Mdia.Mdhd.Timescale)
			require.Equal(t, tc.expectedVideoTimescale, videoTimescale, "Video init segment timescale mismatch")

			// Test video media segment (segment 0)
			videoMediaPath := fmt.Sprintf("%s_0.m4s", tc.videoRepId)
			so, err = genLiveSegment(logger, vodFS, asset, cfg, videoMediaPath, nowMS, false)
			require.NoError(t, err, "Failed to generate video segment")
			require.NotNil(t, so, "Video segment output is nil")
			require.Equal(t, "video/mp4", so.meta.rep.SegmentType(), "Video segment wrong type")

			// Verify video segment timing (1.6s duration = 80 at 50Hz)
			seg = so.seg
			require.Len(t, seg.Fragments, 1, "Expected exactly one fragment in video segment")
			baseDecodeTime = seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
			require.Equal(t, 0, int(baseDecodeTime), "First video segment should start at time 0")

			// Test segment 1 to verify timing progression
			audioMediaPath = fmt.Sprintf("%s_1.m4s", tc.audioRepId)
			so, err = genLiveSegment(logger, vodFS, asset, cfg, audioMediaPath, nowMS, false)
			require.NoError(t, err, "Failed to generate audio segment 1")
			baseDecodeTime = so.seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
			expectedAudioTime := 76800 // 1.6s * 48000
			require.Equal(t, expectedAudioTime, int(baseDecodeTime), "Second audio segment timing incorrect")

			videoMediaPath = fmt.Sprintf("%s_1.m4s", tc.videoRepId)
			so, err = genLiveSegment(logger, vodFS, asset, cfg, videoMediaPath, nowMS, false)
			require.NoError(t, err, "Failed to generate video segment 1")
			baseDecodeTime = so.seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
			expectedVideoTime := 80 // 1.6s * 50
			require.Equal(t, expectedVideoTime, int(baseDecodeTime), "Second video segment timing incorrect")

			t.Logf("Successfully tested MPEG-H asset %s with 1.6s segments", tc.asset)
		})
	}
}

func TestMehdBoxRemovedFromInitSegment(t *testing.T) {
	var drmCfg *drm.DrmConfig = nil
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	logger := slog.Default()
	err := am.discoverAssets(logger)
	require.NoError(t, err)
	asset, ok := am.findAsset("testpic_8s")
	require.True(t, ok)
	cfg := NewResponseConfig()
	initV300 := "V300/init.mp4"
	match, err := matchInit(initV300, cfg, drmCfg, asset)
	require.NoError(t, err)
	sr := bits.NewFixedSliceReader(match.init)
	mp4File, err := mp4.DecodeFileSR(sr)
	require.NoError(t, err)
	initSeg := mp4File.Init
	require.NotNil(t, initSeg)
	require.Nil(t, initSeg.Moov.Mvex.Mehd)
}

func TestWriteSubSegment(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	err := logging.InitSlog("debug", "discard")
	require.NoError(t, err)
	log := slog.Default()
	err = am.discoverAssets(log)
	require.NoError(t, err)

	cases := []struct {
		desc           string
		asset          string
		media          string
		subSegmentPart string
		nowMS          int
		expSeqNr       uint32
		expErr         string
		shouldPanic    bool
	}{
		{
			desc:           "first video sub-segment (8s)",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "0",
			nowMS:          88_000,
			expSeqNr:       10,
		},
		{
			desc:           "last video sub-segment (8s)",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "7",
			nowMS:          88_000,
			expSeqNr:       10,
		},
		{
			desc:           "valid sub-segment (8s segment)",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "1",
			nowMS:          88_000,
			expSeqNr:       10,
		},
		{
			desc:           "too early",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "1",
			nowMS:          79_000,
			expErr:         "too early by 3000ms", // Partial Segment 1 of 80-88 s ends at 82 s
		},
		{
			desc:           "gone",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "1",
			nowMS:          400_000,
			expErr:         "gone",
		},
		{
			desc:           "invalid sub-segment part (not a number)",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "abc",
			nowMS:          86_000,
			expErr:         "bad chunk index: strconv.Atoi: parsing \"abc\": invalid syntax",
		},
		{
			desc:           "invalid sub-segment index (out of bounds)",
			asset:          "testpic_8s",
			media:          "V300/10.m4s",
			subSegmentPart: "9",
			nowMS:          88_000,
			expErr:         "chunk 9 not found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok)

			cfg := NewResponseConfig()
			cfg.SSRAS = "1,2"
			cfg.ChunkDurSSR = "1,1.0"
			cfg.ChunkDurS = new(1.0)

			rr := httptest.NewRecorder()
			ctx := context.Background()

			if tc.shouldPanic {
				require.Panics(t, func() {
					// This call is expected to panic
					_ = writeSubSegment(ctx, log, rr, cfg, nil, vodFS, asset, tc.media, tc.subSegmentPart, tc.nowMS, false /* isLast */)
				})

				return
			}

			err := writeSubSegment(ctx, log, rr, cfg, nil, vodFS, asset, tc.media, tc.subSegmentPart, tc.nowMS, false /* isLast */)

			if tc.expErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expErr)
				return
			}
			require.NoError(t, err)

			seg := rr.Body.Bytes()

			// A subsegment is a (styp+)moof+mdat which is a valid file
			sr := bits.NewFixedSliceReader(seg)
			mp4d, err := mp4.DecodeFileSR(sr)
			require.NoError(t, err)
			require.Equal(t, 1, len(mp4d.Segments[0].Fragments))

			moof := mp4d.Segments[0].Fragments[0].Moof
			require.Equal(t, tc.expSeqNr, moof.Mfhd.SequenceNumber)
		})
	}
}

func TestWriteSubSegmentWithChunkDuration(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	err := logging.InitSlog("debug", "discard")
	require.NoError(t, err)
	log := slog.Default()
	err = am.discoverAssets(log)
	require.NoError(t, err)

	cases := []struct {
		desc                    string
		asset                   string
		media                   string
		subSegmentPart          string
		nowMS                   int
		chunkDurS               *float64
		availabilityTimeOffsetS float64
		expSeqNr                uint32
		expErr                  string
	}{
		{
			desc:                    "chunk 5 with explicit chunkDurS=0.2s and minimal availabilityTimeOffset",
			asset:                   "testpic_8s",
			media:                   "V300/10.m4s",
			subSegmentPart:          "5",
			nowMS:                   88_000,
			chunkDurS:               new(0.2),
			availabilityTimeOffsetS: 0.1,
			expSeqNr:                10,
		},
		{
			desc:                    "chunk 10 with explicit chunkDurS=0.2s and minimal availabilityTimeOffset",
			asset:                   "testpic_8s",
			media:                   "V300/10.m4s",
			subSegmentPart:          "10",
			nowMS:                   88_000,
			chunkDurS:               new(0.2),
			availabilityTimeOffsetS: 0.1,
			expSeqNr:                10,
		},
		{
			desc:                    "chunk 5 with explicit chunkDurS=0.2s and availabilityTimeOffset=1.8s",
			asset:                   "testpic_8s",
			media:                   "V300/10.m4s",
			subSegmentPart:          "5",
			nowMS:                   88_000,
			chunkDurS:               new(0.2),
			availabilityTimeOffsetS: 1.8,
			expSeqNr:                10,
		},
	}

	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			asset, ok := am.findAsset(tc.asset)
			require.True(t, ok)

			cfg := NewResponseConfig()
			cfg.AvailabilityTimeCompleteFlag = false
			cfg.SSRAS = "1,2"
			cfg.AvailabilityTimeOffsetS = tc.availabilityTimeOffsetS
			cfg.ChunkDurS = tc.chunkDurS

			rr := httptest.NewRecorder()
			ctx := context.Background()

			err := writeSubSegment(ctx, slog.Default(), rr, cfg, nil, vodFS, asset, tc.media, tc.subSegmentPart, tc.nowMS, false)

			if tc.expErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expErr)
				return
			}
			require.NoError(t, err)

			seg := rr.Body.Bytes()

			// A subsegment is a (styp+)moof+mdat which is a valid file
			sr := bits.NewFixedSliceReader(seg)
			mp4d, err := mp4.DecodeFileSR(sr)
			require.NoError(t, err)
			require.Equal(t, 1, len(mp4d.Segments[0].Fragments))

			moof := mp4d.Segments[0].Fragments[0].Moof
			require.Equal(t, tc.expSeqNr, moof.Mfhd.SequenceNumber)
		})
	}
}

// TestEncryptUnsupportedTracks checks eccp_ on tracks that livesim2 does not encrypt.
// An MPD with video or audio of such a codec (MPEG-H, VVC) is refused, and subtitle
// tracks keep their clear segments, as their init segments already did, also when chunked.
func TestEncryptUnsupportedTracks(t *testing.T) {
	_, get := testLiveServer(t)
	const nowMS = 100_000
	for _, mpd := range []string{"mpegh_BL_1_6/BL_1_6.mpd", "testpic_2s_vvc/Manifest.mpd"} {
		status, body := get("/livesim2/eccp_cenc/"+mpd, nowMS)
		require.Equal(t, http.StatusBadRequest, status, mpd)
		require.Contains(t, string(body), "cannot be encrypted", mpd)
	}
	status, _ := get("/livesim2/eccp_cenc/testpic_2s/Manifest_imsc1.mpd", nowMS)
	require.Equal(t, http.StatusOK, status)
	for _, prefix := range []string{"", "chunkdur_0.5/"} {
		for _, seg := range []string{"imsc1_txt_sv/init.mp4", "imsc1_txt_sv/40.m4s"} {
			status, clear := get("/livesim2/"+prefix+"testpic_2s/"+seg, nowMS)
			require.Equal(t, http.StatusOK, status, prefix+seg)
			status, body := get("/livesim2/"+prefix+"eccp_cenc/testpic_2s/"+seg, nowMS)
			require.Equal(t, http.StatusOK, status, prefix+seg)
			require.Equal(t, clear, body, "%s%s is in the clear", prefix, seg)
		}
	}
}

// TestLiveSegmentSidx checks that the sidx a VoD segment brings describes the live segment
// as sent, also when a larger tfdt, emsg boxes, captions or encryption grow it, and for
// audio segments built from other samples than the VoD segment.
func TestLiveSegmentSidx(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	require.NoError(t, am.discoverAssets(slog.Default()))
	nowMS := 1_700_000_000_000 // media times above 2^32 need a version 1 sidx

	cases := []struct {
		desc, urlOpts, asset, rep string
		segDurS                   int
	}{
		{"video", "", "testpic_8s", "V300", 8},
		{"video with SCTE-35 emsg", "scte35_1/", "testpic_8s", "V300", 8},
		{"video with captions", "timecc608_CC1-eng/", "testpic_8s", "V300", 8},
		{"video with prft", "prft_1/", "testpic_8s", "V300", 8},
		{"encrypted video", "eccp_cbcs/", "testpic_8s", "V300", 8},
		{"audio", "", "testpic_2s_av1", "A48", 2},
		{"audio with prft", "prft_1/", "testpic_2s_av1", "A48", 2},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			a, ok := am.findAsset(tc.asset)
			require.True(t, ok)
			rep := a.Reps[tc.rep]
			trex := rep.initSeg.Moov.Mvex.Trex
			nrEmsgs := 0
			lastNr := nowMS/1000/tc.segDurS - 2
			for nr := lastNr - 5; nr <= lastNr; nr++ {
				segPart := fmt.Sprintf("%s/%d.m4s", tc.rep, nr)
				cfg, err := processURLCfg("/livesim2/"+tc.urlOpts+tc.asset+"/"+segPart, nowMS)
				require.NoError(t, err)
				rr := httptest.NewRecorder()
				err = writeLiveSegment(t.Context(), slog.Default(), rr, cfg, nil, vodFS, a, segPart, nowMS, nil, false)
				require.NoError(t, err, segPart)
				f, err := mp4.DecodeFile(rr.Body)
				require.NoError(t, err)
				seg := f.Segments[0]
				sidx := seg.Sidx
				require.NotNil(t, sidx)
				nrEmsgs += len(seg.Fragments[0].Emsgs)

				tfdt := seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
				require.Greater(t, tfdt, uint64(math.MaxUint32))
				assert.Equal(t, uint32(rep.MediaTimescale), sidx.Timescale)
				assert.Equal(t, byte(1), sidx.Version)
				assert.Equal(t, tfdt, sidx.EarliestPresentationTime)
				require.Len(t, sidx.SidxRefs, len(seg.Fragments))
				for i, frag := range seg.Fragments {
					samples, err := frag.GetFullSamples(trex)
					require.NoError(t, err)
					var dur uint64
					for _, s := range samples {
						dur += uint64(s.Dur)
					}
					assert.Equal(t, frag.Size(), uint64(sidx.SidxRefs[i].ReferencedSize), "%s ref %d size", segPart, i)
					assert.Equal(t, dur, uint64(sidx.SidxRefs[i].SubSegmentDuration), "%s ref %d duration", segPart, i)
				}
			}
			if tc.urlOpts == "scte35_1/" {
				require.Positive(t, nrEmsgs, "some segment should carry an SCTE-35 emsg")
			}
		})
	}
}

// TestUpdateSidx checks the sidx references for segments with more than one fragment.
func TestUpdateSidx(t *testing.T) {
	// Two fragments of three 1000-tick samples, with different sizes, from 2^32.
	newSeg := func(nrRefs int) *mp4.MediaSegment {
		seg := mp4.NewMediaSegment()
		for i := range 2 {
			frag, err := mp4.CreateFragment(1, 1)
			require.NoError(t, err)
			for j := range 3 {
				frag.AddFullSample(mp4.FullSample{
					Dur:        1000,
					Size:       uint32(i + 1),
					DecodeTime: 1<<32 + uint64(3000*i+1000*j),
					Data:       make([]byte, i+1),
				})
			}
			seg.AddFragment(frag)
		}
		seg.AddSidx(&mp4.SidxBox{Timescale: 1, SidxRefs: make([]mp4.SidxRef, nrRefs)})
		return seg
	}
	meta := segMeta{newTime: 1 << 32, newDur: 6000, timescale: 1000}

	cases := []struct {
		desc   string
		nrRefs int
		single bool
	}{
		{"one reference per fragment", 2, false},
		{"one reference", 1, true},
		{"other number of references", 3, true},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			seg := newSeg(tc.nrRefs)
			updateSidx(seg, meta)
			sidx := seg.Sidx
			assert.Equal(t, byte(1), sidx.Version)
			assert.Equal(t, uint64(1<<32), sidx.EarliestPresentationTime)
			assert.Equal(t, uint32(1000), sidx.Timescale)
			size0, size1 := uint32(seg.Fragments[0].Size()), uint32(seg.Fragments[1].Size())
			require.NotEqual(t, size0, size1)
			want := []mp4.SidxRef{{ReferencedSize: size0, SubSegmentDuration: 3000},
				{ReferencedSize: size1, SubSegmentDuration: 3000}}
			if tc.single {
				want = []mp4.SidxRef{{ReferencedSize: size0 + size1, SubSegmentDuration: 6000}}
			}
			assert.Equal(t, want, sidx.SidxRefs)
		})
	}
}

// TestEncryptHEVCInbandPPS checks that HEVC video whose samples carry a PPS that the hvcC lacks,
// as bbb_hevc_ac3_8s has, is encrypted, and that its samples decrypt to those of the clear segment.
// cbcs needs that PPS to find the end of the slice headers.
func TestEncryptHEVCInbandPPS(t *testing.T) {
	server, get := testLiveServer(t)
	a, ok := server.assetMgr.findAsset("bbb_hevc_ac3_8s")
	require.True(t, ok)
	rep := a.Reps["1"]
	const nr = 50
	nowMS := (nr + 5) * a.SegmentDurMS
	status, clearBody := get(fmt.Sprintf("/livesim2/bbb_hevc_ac3_8s/video_%d.m4s", nr), nowMS)
	require.Equal(t, http.StatusOK, status)
	clear := decodeSegmentSamples(t, clearBody, rep.initSeg)
	for _, scheme := range []string{"cenc", "cbcs"} {
		t.Run(scheme, func(t *testing.T) {
			base := "/livesim2/eccp_" + scheme + "/bbb_hevc_ac3_8s/"
			status, body := get(base+"video_init.mp4", nowMS)
			require.Equal(t, http.StatusOK, status)
			initFile, err := mp4.DecodeFile(bytes.NewReader(body))
			require.NoError(t, err)
			di, err := mp4.DecryptInit(initFile.Init)
			require.NoError(t, err)

			status, body = get(base+fmt.Sprintf("video_%d.m4s", nr), nowMS)
			require.Equal(t, http.StatusOK, status, string(body))
			encFile, err := mp4.DecodeFile(bytes.NewReader(body))
			require.NoError(t, err)
			require.NoError(t, mp4.DecryptSegment(encFile.Segments[0], di, rep.encData.key[:]))
			var decrypted bytes.Buffer
			require.NoError(t, encFile.Segments[0].Encode(&decrypted))
			dec := decodeSegmentSamples(t, decrypted.Bytes(), rep.initSeg)
			require.Len(t, dec, len(clear))
			for i := range clear {
				require.Equal(t, clear[i].Data, dec[i].Data, "sample %d", i)
			}
		})
	}
}

// TestAudioSegmentAvailability checks that a complete audio segment is not sent before its last sample
// has ended, which is up to one audio frame after the end of the video segment, although it can be
// requested from the end of the video segment.
func TestAudioSegmentAvailability(t *testing.T) {
	const videoEndMS = 102_000
	const audioEndMS = 102_016 // 102.016 s is the first end of a 1024-sample frame from 102 s
	vodFS := os.DirFS("testdata/assets")
	cases := []struct {
		desc, opts, asset, segment string
		nowMS                      int
		wantWaitMS                 int64
	}{
		{"video when available", "", "testpic_2s", "V300/50.m4s", videoEndMS, 0},
		{"audio when video is available", "", "testpic_2s", "A48/50.m4s", videoEndMS, audioEndMS - videoEndMS},
		{"audio in between", "", "testpic_2s", "A48/50.m4s", videoEndMS + 10, audioEndMS - videoEndMS - 10},
		{"audio when available", "", "testpic_2s", "A48/50.m4s", audioEndMS, 0},
		{"audio later", "", "testpic_2s", "A48/50.m4s", 110_000, 0},
		{"early audio", "ato_1/", "testpic_2s", "A48/50.m4s", videoEndMS - 1000, audioEndMS - videoEndMS},
		{"audio that is always available", "ato_inf/", "testpic_2s", "A48/50.m4s", 90_000, 0},
		// The 2048 samples before the edit list make the audio end before the video.
		{"audio with edit list", "", "WAVE/av", "aac/4800512.m4s", videoEndMS, 0},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				am := newAssetMgr(vodFS, "", false, false)
				require.NoError(t, am.discoverAssets(slog.New(slog.DiscardHandler)))
				a, ok := am.findAsset(tc.asset)
				require.True(t, ok)
				cfg, err := processURLCfg("/livesim2/"+tc.opts+tc.asset+"/"+tc.segment, tc.nowMS)
				require.NoError(t, err)
				if tc.asset == "WAVE/av" {
					cfg.SegTimelineMode = SegTimelineModeTime
				}
				start := time.Now()
				rr := httptest.NewRecorder()
				err = writeLiveSegment(t.Context(), slog.Default(), rr, cfg, nil, vodFS, a, tc.segment, tc.nowMS, nil, false)
				require.NoError(t, err)
				require.Equal(t, tc.wantWaitMS, time.Since(start).Milliseconds())
				require.NotZero(t, rr.Body.Len())

				if tc.wantWaitMS > 0 {
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					rr = httptest.NewRecorder()
					err = writeLiveSegment(ctx, slog.Default(), rr, cfg, nil, vodFS, a, tc.segment, tc.nowMS, nil, false)
					require.ErrorIs(t, err, context.Canceled)
					require.Zero(t, rr.Body.Len())
				}
			})
		})
	}
}

// TestPresentationStart checks that the edit list only moves audio, and that a time that does not fit
// in an int gives an error.
func TestPresentationStart(t *testing.T) {
	for _, tc := range []struct {
		contentType string
		newTime     uint64
		want        int
		wantErr     bool
	}{
		{"audio", 5000, 2952, false},
		{"audio", 0, -2048, false},
		{"video", 5000, 5000, false},
		{"audio", math.MaxInt64 + 1, 0, true},
	} {
		rep := &RepData{ContentType: tc.contentType, EditListOffset: 2048}
		got, err := segMeta{rep: rep, newTime: tc.newTime}.presentationStart()
		require.Equal(t, tc.wantErr, err != nil)
		require.Equal(t, tc.want, got)
	}
}

// timedWriter is an http.ResponseWriter that records when the first byte after each flush is written.
type timedWriter struct {
	*httptest.ResponseRecorder
	start  time.Time
	atMS   []int64
	middle bool
}

func (w *timedWriter) Write(p []byte) (int, error) {
	if !w.middle {
		w.atMS = append(w.atMS, time.Since(w.start).Milliseconds())
		w.middle = true
	}
	return w.ResponseRecorder.Write(p)
}

func (w *timedWriter) Flush() { w.middle = false }

// TestChunkPacing checks that each chunk is sent when its last sample has ended, if that is later than
// the request, and not before. It runs in a synctest bubble, so the pacing takes no real time.
func TestChunkPacing(t *testing.T) {
	const nowMS = 100_700 // the segment starts at 100 s
	cases := []struct {
		desc, opts, asset, segment string
		wantMS                     []int64 // when the chunks end, in ms after 100 s
	}{
		{"video", "", "testpic_2s", "V300/50.m4s", []int64{500, 1000, 1500, 2000}},
		// The first audio frame starts at 100.011 s, and the chunks have 24, 23, 24 and 23 frames of 1024/48000 s.
		{"audio", "", "testpic_2s", "A48/50.m4s", []int64{523, 1014, 1526, 2016}},
		{"generated subtitles", "timesubsstpp_en/", "testpic_2s", "timestpp-en/50.m4s", []int64{500, 1000, 1500, 2000}},
		// The same frames, but the edit list moves them 2048 samples earlier.
		{"audio with edit list", "segtimeline_1/", "WAVE/av", "aac/4798464.m4s", []int64{480, 971, 1483, 1974}},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server, _ := testLiveServer(t)
				a, ok := server.assetMgr.findAsset(tc.asset)
				require.True(t, ok)
				cfg, err := processURLCfg("/livesim2/chunkdur_0.5/ato_1.5/"+tc.opts+tc.asset+"/"+tc.segment, nowMS)
				require.NoError(t, err)
				w := &timedWriter{ResponseRecorder: httptest.NewRecorder(), start: time.Now()}
				_, err = writeSegment(t.Context(), w, slog.Default(), cfg, nil, server.assetMgr.vodFS, a,
					tc.segment, nowMS, server.textTemplates, false)
				require.NoError(t, err)
				var want []int64
				for _, endMS := range tc.wantMS {
					want = append(want, max(100_000+endMS-nowMS, 0))
				}
				require.Equal(t, want, w.atMS)
			})
		})
	}
}
