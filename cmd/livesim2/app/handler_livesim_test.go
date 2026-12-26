// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestParamToMPD(t *testing.T) {
	cfg := ServerConfig{
		VodRoot:   "testdata/assets",
		TimeoutS:  0,
		LogFormat: logging.LogDiscard,
	}
	err := logging.InitSlog(cfg.LogLevel, cfg.LogFormat)
	require.NoError(t, err)

	// Load DRM configuration for tests
	drmCfg, err := drm.ReadDrmConfig("testdata/drm.json")
	require.NoError(t, err)
	cfg.DrmCfg = drmCfg

	server, err := SetupServer(context.Background(), &cfg)
	require.NoError(t, err)
	ts := httptest.NewServer(server.Router)
	defer ts.Close()
	testCases := []struct {
		desc             string
		mpd              string
		params           string
		wantedStatusCode int
		wantedInMPD      []string
	}{
		{
			desc:             "minimumUpdatePeriod",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "mup_1/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD:      []string{`minimumUpdatePeriod="PT1S"`},
		},
		{
			desc:             "latency target",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "ltgt_2500/ato_1/chunkdur_0.25/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD:      []string{`<Latency referenceId="0" target="2500" max="5000" min="1875"></Latency>`},
		},
		{
			desc:             "latency target",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "ato_1/chunkdur_0.25/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD:      []string{`<Latency referenceId="0" target="3500" max="7000" min="2625"></Latency>`},
		},
		{
			desc:             "period continuity",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "periods_60/continuous_1/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD:      []string{`<SupplementalProperty schemeIdUri="urn:mpeg:dash:period-continuity:2015" value="P`},
		},
		{
			desc:             "SVTA2053 ad creative signaling",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "svta_30:15;ads=2/",
			wantedStatusCode: http.StatusOK,
			//nolint:lll
			wantedInMPD: []string{
				`<EventStream schemeIdUri="urn:svta:advertising-wg:ad-creative-signaling" timescale="90000">`,
				`<Event presentationTime="2700000" duration="675000" id="1001">`,
				`&#34;version&#34;:2,&#34;type&#34;:&#34;slot&#34;`,
				`&#34;type&#34;:&#34;linear&#34;,&#34;start&#34;:0,&#34;duration&#34;:7.5`,
				`/sgai/beacon/svta-ad2/firstQuartile?evId=1`,
			},
		},
		{
			desc:             "SGAI ad endpoint with .mpd extension",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "sgai_30:15/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD: []string{
				`/sgai/ads.mpd?break=1&amp;dur=15"`,
			},
		},
		{
			desc:             "SVTA2053 rejected together with sgai",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "svta_30:15/sgai_30:15/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:             "ECCP ClearKey CBCS",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "eccp_cbcs/",
			wantedStatusCode: http.StatusOK,
			//nolint:lll
			wantedInMPD: []string{
				`<ContentProtection xmlns:cenc="urn:mpeg:cenc:2013" cenc:default_KID="2880fe36-e44b-f9bf-79d2-752e234818a5" schemeIdUri="urn:mpeg:dash:mp4protection:2011" value="cbcs"></ContentProtection>`,
				`<ContentProtection schemeIdUri="urn:uuid:e2719d58-a985-b3c9-781a-b030af78d30e" value="ClearKey1.0">`,
				`<dashif:Laurl xmlns:dashif="https://dashif.org/CPS" licenseType="EME-1.0">`,
			},
		},
		{
			desc:             "CPIX-based DRM with Widevine, PlayReady, and FairPlay",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "drm_EZDRM-1-key-cbcs-test/",
			wantedStatusCode: http.StatusOK,
			//nolint:lll
			wantedInMPD: []string{
				// Widevine
				`<ContentProtection schemeIdUri="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"`,
				`<dashif:Laurl xmlns:dashif="https://dashif.org/CPS" licenseType="EME-1.0">https://widevine-dash.ezdrm.com/proxy?pX=FFFFFF</dashif:Laurl>`,
				// PlayReady with both LaURL and CertificateURL
				`<ContentProtection schemeIdUri="urn:uuid:9a04f079-9840-4286-ab92-e65be0885f95"`,
				`<dashif:Laurl xmlns:dashif="https://dashif.org/CPS" licenseType="EME-1.0">https://playready.ezdrm.com/cency/preauth.asp?pX=FFFFFF</dashif:Laurl>`,
				`<dashif:Certurl xmlns:dashif="https://dashif.org/CPS">https://na-wv.ezdrm.com/demo/video/eleisure.cer</dashif:Certurl>`,
				// FairPlay with both LaURL and CertificateURL
				`<ContentProtection schemeIdUri="urn:uuid:94ce86fb-07ff-4f43-adb8-93d2fa968ca2"`,
				`<dashif:Laurl xmlns:dashif="https://dashif.org/CPS" licenseType="EME-1.0">https://us-dev.ezdrm.com/fps</dashif:Laurl>`,
				`<dashif:Certurl xmlns:dashif="https://dashif.org/CPS">https://na-fps.ezdrm.com/demo/video/eleisure.cer</dashif:Certurl>`,
			},
		},
		{
			desc:             "MPD with Patch",
			mpd:              "testpic_6s/Manifest.mpd",
			params:           "patch_60/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD: []string{
				`id="auto-patch-id"`, // id in MPD
				`id="1"`,             // id in AdaptationSet
				`id="2"`,             // id in AdaptationSet
				`<PatchLocation ttl="60">/patch/livesim2/patch_60/testpic_6s/Manifest.mpp?publishTime=`, // PatchLocation
			},
		},
		{
			desc:             "60s Periods with 8s segments",
			mpd:              "testpic_8s/Manifest.mpd",
			params:           "periods_60/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:             "120s Periods with 8s segments",
			mpd:              "testpic_8s/Manifest.mpd",
			params:           "periods_30/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD:      []string{`<Period id="P`},
		},
		{
			desc:             "no Periods per hour",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "periods_0/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:             "negative number of Periods per hour",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "periods_-1/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:             "Periods shorter than 1s",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "periods_3601/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:             "annexI without url query",
			mpd:              "testpic_2s/Manifest.mpd",
			params:           "annexI_a=1,b=3,a=3/",
			wantedStatusCode: http.StatusBadRequest,
			wantedInMPD:      nil,
		},
		{
			desc:             "annexI pair without =",
			mpd:              "testpic_2s/Manifest.mpd?a",
			params:           "annexI_a/",
			wantedStatusCode: http.StatusBadRequest,
			wantedInMPD:      nil,
		},
		{
			desc:             "annexI with url query",
			mpd:              "testpic_2s/Manifest.mpd?a=1&b=3&a=3",
			params:           "annexI_a=1,b=3,a=3/",
			wantedStatusCode: http.StatusOK,
			wantedInMPD: []string{
				`<EssentialProperty schemeIdUri="urn:mpeg:dash:urlparam:2014">`,
				`<up:UrlQueryInfo xmlns:up="urn:mpeg:dash:schema:urlparam:2014" queryTemplate="$querypart$" useMPDUrlQuery="true"></up:UrlQueryInfo>`,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			mpdURL := "/livesim2/" + tc.params + tc.mpd
			resp, body := testFullRequest(t, ts, "GET", mpdURL, nil)
			require.Equal(t, tc.wantedStatusCode, resp.StatusCode)
			if tc.wantedStatusCode != http.StatusOK {
				return
			}
			bodyStr := string(body)
			for _, wanted := range tc.wantedInMPD {
				require.Greater(t, strings.Index(bodyStr, wanted), -1, fmt.Sprintf("no match in MPD for %s", wanted))
			}
		})
	}
}

// TestFetches tests fetching of segments and other content.
func TestFetches(t *testing.T) {
	cfg := ServerConfig{
		VodRoot:   "testdata/assets",
		TimeoutS:  0,
		LogFormat: logging.LogDiscard,
	}
	err := logging.InitSlog(cfg.LogLevel, cfg.LogFormat)
	require.NoError(t, err)
	server, err := SetupServer(context.Background(), &cfg)
	require.NoError(t, err)
	ts := httptest.NewServer(server.Router)
	defer ts.Close()
	testCases := []struct {
		desc              string
		url               string
		params            string
		wantedStatusCode  int
		wantedContentType string
	}{
		{
			desc:              "mpd",
			url:               "testpic_2s/Manifest_thumbs.mpd",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `application/dash+xml`,
		},
		{
			desc:              "mpd",
			url:               "testpic_2s/Manifest_thumbs.mpd",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `application/dash+xml`,
		},
		{
			desc:              "thumbnail image",
			url:               "testpic_2s/thumbs/300.jpg?nowMS=610000",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `image/jpeg`,
		},
		{
			desc:              "thumbnail in low-latency mode",
			url:               "testpic_2s/thumbs/1.jpg?nowMS=12000",
			params:            "ato_1/chunkdur_1/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `image/jpeg`,
		},
		{
			desc:              "imsc1 image subtitle",
			url:               "testpic_2s/imsc1_img_en/300.m4s?nowMS=610000",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `application/mp4`,
		},
		{
			desc:              "imsc1 text subtitle",
			url:               "testpic_2s/imsc1_txt_sv/300.m4s?nowMS=610000",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `application/mp4`,
		},
		{
			desc:              "encrypted init segment",
			url:               "testpic_2s/V300/init.mp4",
			params:            "eccp_cbcs/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "encrypted media segment cbcs",
			url:               "testpic_2s/V300/300.m4s?nowMS=610000",
			params:            "eccp_cbcs/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "encrypted media segment cenc",
			url:               "testpic_2s/V300/300.m4s?nowMS=610000",
			params:            "eccp_cenc/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "AV1 clear media segment",
			url:               "testpic_2s_av1/av1/300.m4s?nowMS=610000",
			params:            "",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "AV1 encrypted init segment cbcs",
			url:               "testpic_2s_av1/av1/init.mp4",
			params:            "eccp_cbcs/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "AV1 encrypted media segment cbcs",
			url:               "testpic_2s_av1/av1/300.m4s?nowMS=610000",
			params:            "eccp_cbcs/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "AV1 encrypted media segment cenc",
			url:               "testpic_2s_av1/av1/300.m4s?nowMS=610000",
			params:            "eccp_cenc/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "thumbnail image too early",
			url:               "testpic_2s/thumbs/300.jpg?nowMS=510000",
			params:            "",
			wantedStatusCode:  425,
			wantedContentType: `image/jpeg`,
		},
		{
			desc:              "media segment too early",
			url:               "testpic_2s/V300/300.m4s?nowMS=510000",
			params:            "",
			wantedStatusCode:  425,
			wantedContentType: `video/mp4`,
		},
		{
			desc:             "video init segment Annex I, without query",
			url:              "testpic_2s/V300/init.mp4",
			params:           "annexI_a=1/",
			wantedStatusCode: http.StatusBadRequest,
		},
		{
			desc:              "video init segment Annex I, with query",
			url:               "testpic_2s/V300/init.mp4?a=1",
			params:            "annexI_a=1/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `video/mp4`,
		},
		{
			desc:              "audio init segment Annex I, without query",
			url:               "testpic_2s/A48/init.mp4",
			params:            "annexI_a=1/",
			wantedStatusCode:  http.StatusOK,
			wantedContentType: `audio/mp4`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			totURL := "/livesim2/" + tc.params + tc.url
			resp, body := testFullRequest(t, ts, "GET", totURL, nil)
			require.Equal(t, tc.wantedStatusCode, resp.StatusCode)
			if tc.wantedStatusCode != http.StatusOK {
				return
			}
			require.Greater(t, len(body), 0, "no body")
			gotContentType := resp.Header.Get("Content-Type")
			require.Equal(t, tc.wantedContentType, gotContentType, "wrong content type for url %s", totURL)
		})
	}
}

func TestCalcSubSegmentPart(t *testing.T) {
	testCases := []struct {
		desc                string
		segmentPart         string
		expNewSegmentPart   string
		expSubSegmentPart   string
		expectedErr         bool
		expectedContainsErr string
	}{
		{
			desc:              "valid sub-segment",
			segmentPart:       "segment_1.m4s",
			expNewSegmentPart: "segment.m4s",
			expSubSegmentPart: "1",
			expectedErr:       false,
		},
		{
			desc:              "no sub-segment part",
			segmentPart:       "segment.m4s",
			expNewSegmentPart: "",
			expSubSegmentPart: "",
			expectedErr:       false,
		},
		{
			desc:                "missing sub-segment part",
			segmentPart:         "segment_.m4s",
			expNewSegmentPart:   "",
			expSubSegmentPart:   "",
			expectedErr:         false,
			expectedContainsErr: "cannot parse sub-segment part",
		},
		{
			desc:                "missing segment and sub-segment part",
			segmentPart:         "_.m4s",
			expNewSegmentPart:   "",
			expSubSegmentPart:   "",
			expectedErr:         false,
			expectedContainsErr: "cannot parse original segment",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			newSegmentPart, subSegmentPart, err := calcSubSegmentPart(tc.segmentPart)

			if tc.expectedErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedContainsErr)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.expNewSegmentPart, newSegmentPart)
				require.Equal(t, tc.expSubSegmentPart, subSegmentPart)
			}
		})
	}
}
