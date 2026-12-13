// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessURLCfg(t *testing.T) {
	cases := []struct {
		url         string
		nowMS       int
		contentPart string
		wantedCfg   *ResponseConfig
		err         string
	}{
		{
			url:         "/livesim2/utc_direct-ntp-sntp-httpxsdate-httpiso-head/asset/x.mpd",
			nowMS:       0,
			contentPart: "asset/x.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "utc_direct-ntp-sntp-httpxsdate-httpiso-head", "asset", "x.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				UTCTimingMethods:             []UTCTimingMethod{"direct", "ntp", "sntp", "httpxsdate", "httpiso", "head"},
			},
			err: "",
		},
		{
			url:         "/livesim2/utc_unknown/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: `key="utc", val="unknown" is not a valid UTC timing method`,
		},
		{
			url:         "/livesim2/utc_none/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "utc_none", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				UTCTimingMethods:             []UTCTimingMethod{"none"},
			},
		},
		{
			url:         "/livesim2/snr_-1/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "snr_-1", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
		},
		{
			url:         "/livesim2/snr_-2/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			err:         `key=snr, err=strconv.ParseUint: parsing "-2": invalid syntax`,
		},
		{
			url:         "/livesim2/tsbd_1/drm_ezdrm1/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "tsbd_1", "drm_ezdrm1", "asset.mpd"},
				URLContentIdx:                4,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(1),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				DRM:                          "ezdrm1",
			},
			err: "",
		},
		{
			url:         "/livesim2/tsbd_1/tsb_asset/V300.cmfv",
			nowMS:       0,
			contentPart: "tsb_asset/V300.cmfv",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "tsbd_1", "tsb_asset", "V300.cmfv"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(1),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: "",
		},
		{
			url:         "/livesim2/tsbd_a/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=tsbd, err=strconv.Atoi: parsing "a": invalid syntax`,
		},
		{
			url:         "/livesim2/tsbd_1",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "no content part",
		},
		{
			url:         "/livesim2/timesubsstpp_en,sv/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "timesubsstpp_en,sv", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsStpp:                 []string{"en", "sv"},
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: "",
		},
		{
			url:         "/livesim2/timecc608_CC1-eng/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "timecc608_CC1-eng", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				CC608:                        &CC608Config{Channel: "CC1", Lang: "eng", Mode: CC608PaintOn},
			},
			err: "",
		},
		{
			url:         "/livesim2/timecc608_CC1-eng-pop-sc/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "timecc608_CC1-eng-pop-sc", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				CC608:                        &CC608Config{Channel: "CC1", Lang: "eng", Mode: CC608PopOn, SelfContained: true},
			},
			err: "",
		},
		{
			url:         "/livesim2/timecc608_CC1/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=timecc608, err=timecc608 must be <channel>-<lang>[-<mode>[-<modifier>]], got "CC1"`,
		},
		{
			url:         "/livesim2/timecc608_CC2-eng/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=timecc608, err=timecc608 channel "CC2" not supported (only CC1)`,
		},
		{
			url:         "/livesim2/timecc608_CC1-eng/drm_ezdrm1/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: timecc608 cannot be combined with drm (SEI must be added in the clear)",
		},
		{
			url:         "/livesim2/annexI_a/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=annexI, err="a" is not a key=value pair`,
		},
		{
			url:         "/livesim2/annexI_a=1,b/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=annexI, err="b" is not a key=value pair`,
		},
		{
			url:         "/livesim2/annexI_/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=annexI, err="" is not a key=value pair`,
		},
		{
			url:         "/livesim2/annexI_=1/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=annexI, err="=1" is not a key=value pair`,
		},
		{
			url:         "/livesim2/annexI_a=1=2/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=annexI, err="a=1=2" is not a key=value pair`,
		},
		{
			url:         "/livesim2/svta_30:15;ads=2/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "svta_30:15;ads=2", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				SVTA: &SVTAConfig{
					Breaks:      []AdBreak{{OffsetS: 30, DurationS: 15}},
					AdsPerBreak: 2,
					Timescale:   svtaDefaultTimescale,
				},
			},
			err: "",
		},
		{
			url:         "/livesim2/svta_30:x/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         `key=svta, err=svta break "30:x": bad duration`,
		},
		{
			url:         "/livesim2/svta_30:15/periods_60/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: svta cannot be combined with periods",
		},
		{
			url:         "/livesim2/svta_30:15/sgai_30:15/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: svta cannot be combined with sgai",
		},
		{
			url:         "/livesim2/mup_0/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg:   nil,
			err:         "url config: minimumUpdatePeriod must be > 0",
		},
		{
			url:         "/livesim2/mup_1/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "mup_1", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				MinimumUpdatePeriodS:         new(1),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: "",
		},
		{
			url:         "/livesim2/ltgt_2500/asset.mpd",
			nowMS:       1000,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "ltgt_2500", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				LatencyTargetMS:              new(uint32(2500)),
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: "",
		},
		{
			url:         "/livesim2/segtimeline_1/segtimelinenr_1/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "SegmentTimeline mode already set to \"time\"",
		},
		{
			url:         "/livesim2/periods_60/asset.mpd",
			nowMS:       1000,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "periods_60", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				PeriodsPerHour:               new(60),
			},
			err: "",
		},
		{
			url:         "/livesim2/periods_60/asset.mpd",
			nowMS:       1_000_000,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "periods_60", "asset.mpd"},
				URLContentIdx:                3,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				PeriodsPerHour:               new(60),
			},
			err: "",
		},
		{
			url:         "/livesim2/periods_60/continuous_1/asset.mpd",
			nowMS:       1_000_000,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "periods_60", "continuous_1", "asset.mpd"},
				URLContentIdx:                4,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				PeriodsPerHour:               new(60),
				ContMultiPeriodFlag:          true,
			},
			err: "",
		},
		{
			url:         "/livesim2/startrel_-20/stoprel_20/timeoffset_-1.5/asset.mpd",
			nowMS:       1_000_000,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "startrel_-20", "stoprel_20", "timeoffset_-1.5", "asset.mpd"},
				URLContentIdx:                5,
				StartTimeS:                   980,
				StopTimeS:                    new(1020),
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AddLocationFlag:              true,
				AvailabilityTimeCompleteFlag: true,
				TimeOffsetS:                  new(-1.5),
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
			},
			err: "",
		},
		{
			url:         "/livesim2/chunkdurssr_1,0.2/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: chunkDurSSR requires ssrAS to be configured",
		},
		{
			url:         "/livesim2/ssras_2,1/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: ssras_ needs a chunkdurssr_ entry for the low-delay AdaptationSet 2",
		},
		{
			url:         "/livesim2/ssras_2,1;4,3/chunkdurssr_2,0.5/asset.mpd",
			nowMS:       0,
			contentPart: "",
			wantedCfg:   nil,
			err:         "url config: ssras_ needs a chunkdurssr_ entry for the low-delay AdaptationSet 4",
		},
		{
			url:         "/livesim2/ssras_1,2/chunkdurssr_1,0.2/asset.mpd",
			nowMS:       0,
			contentPart: "asset.mpd",
			wantedCfg: &ResponseConfig{
				URLParts:                     []string{"", "livesim2", "ssras_1,2", "chunkdurssr_1,0.2", "asset.mpd"},
				URLContentIdx:                4,
				StartTimeS:                   0,
				TimeShiftBufferDepthS:        new(60),
				StartNr:                      new(uint32(0)),
				AvailabilityTimeCompleteFlag: true,
				TimeSubsDurMS:                defaultTimeSubsDurMS,
				TimeSubsSegNr:                true,
				SSRFlag:                      true,
				SSRAS:                        "1,2",
				ChunkDurSSR:                  "1,0.2",
			},
			err: "",
		},
	}

	for _, c := range cases {
		cfg, err := processURLCfg(c.url, c.nowMS)
		if c.err != "" {
			require.Error(t, err, c.url)
			require.Equal(t, c.err, err.Error())
			continue
		}
		assert.NoError(t, err)
		gotContentPart := cfg.URLContentPart()
		require.Equal(t, c.contentPart, gotContentPart)
		if c.wantedCfg != nil {
			require.Equal(t, c.wantedCfg, cfg)
		}
	}
}

// TestRemovedLivesim1Options checks that livesim1 options that livesim2 never implemented
// are not recognized, so they start the content path and the request fails with 404.
func TestRemovedLivesim1Options(t *testing.T) {
	for _, opt := range []string{"dur_60", "init_2", "tfdt_32", "cont_1", "etp_10", "etpDuration_60",
		"insertad_1", "peroff_1", "sidx_1", "segtimelineloss_1"} {
		cfg, err := processURLCfg("/livesim2/"+opt+"/asset.mpd", 0)
		require.NoError(t, err, opt)
		assert.Equal(t, opt+"/asset.mpd", cfg.URLContentPart(), opt)
	}
}

func TestParseLossItvls(t *testing.T) {
	cases := []struct {
		desc        string
		patter      string
		wantedItvls []LossItvls
	}{
		{"empty", "", nil},
		{"up 10s", "u10",
			[]LossItvls{
				{Itvls: []LossItvl{
					{10, lossNo}}},
			},
		},
		{"up20s down3s up12s", "u10d3u12",
			[]LossItvls{
				{Itvls: []LossItvl{
					{10, lossNo},
					{3, loss404},
					{12, lossNo}}},
			},
		},
		{"up 5s", "u5",
			[]LossItvls{
				{Itvls: []LossItvl{
					{5, lossNo}}},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			gotItvls, err := CreateAllLossItvls(c.patter)
			require.NoError(t, err)
			require.Equal(t, c.wantedItvls, gotItvls)
		})
	}
}

func TestFullHost(t *testing.T) {
	cases := []struct {
		desc    string
		cfgHost string
		tls     bool
		xfp     string
		want    string
	}{
		{"cfgHost wins over everything", "https://override.example", true, "http", "https://override.example"},
		{"cfgHost wins over XFP only", "https://override.example", false, "https", "https://override.example"},
		{"plain http when no signals", "", false, "", "http://example.com"},
		{"https when TLS terminates locally", "", true, "", "https://example.com"},
		{"XFP=https sets https without local TLS", "", false, "https", "https://example.com"},
		{"XFP=http overrides local TLS", "", true, "http", "http://example.com"},
		{"XFP comma-list picks first entry", "", false, "https, http", "https://example.com"},
		{"XFP case-insensitive", "", false, "HTTPS", "https://example.com"},
		{"XFP with surrounding whitespace", "", false, "  https  ", "https://example.com"},
		{"bogus XFP falls back to TLS detection", "", true, "ftp", "https://example.com"},
		{"bogus XFP falls back to http when no TLS", "", false, "javascript", "http://example.com"},
		{"empty XFP falls back to TLS detection", "", true, "", "https://example.com"},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			r, err := http.NewRequest("GET", "/", nil)
			require.NoError(t, err)
			r.Host = "example.com"
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if c.xfp != "" {
				r.Header.Set("X-Forwarded-Proto", c.xfp)
			}
			assert.Equal(t, c.want, fullHost(c.cfgHost, r))
		})
	}
}
