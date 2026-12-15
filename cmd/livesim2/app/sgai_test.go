// Copyright 2025, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"log/slog"
	"os"
	"testing"

	m "github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/dash-mpd/xml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateSGAIConfig(t *testing.T) {
	cases := []struct {
		name  string
		val   string
		ok    bool
		check func(t *testing.T, c *SGAIConfig)
	}{
		{name: "single break defaults", val: "30:15", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			require.Len(t, c.Breaks, 1)
			assert.Equal(t, AdBreak{OffsetS: 30, DurationS: 15}, c.Breaks[0])
			assert.Equal(t, defaultSGAIResolveOffsetS, c.ResolveOffsetS)
			assert.Equal(t, defaultSGAIAdEndpoint, c.AdEndpoint)
			assert.True(t, c.Clip)
			assert.False(t, c.StartWithOffset)
			assert.True(t, c.ExecuteOnce)
			assert.Nil(t, c.SkipAfterS)
			assert.Equal(t, int32(0), c.NoJump)
		}},
		{name: "all params", val: "30:15;skipafter=5;nojump=2;clip=1;once=0;resolve=10;ep=/x/ads", ok: true,
			check: func(t *testing.T, c *SGAIConfig) {
				require.NotNil(t, c.SkipAfterS)
				assert.Equal(t, 5, *c.SkipAfterS)
				assert.Equal(t, int32(2), c.NoJump)
				assert.True(t, c.Clip)
				assert.False(t, c.ExecuteOnce)
				assert.Equal(t, 10, c.ResolveOffsetS)
				assert.Equal(t, "/x/ads", c.AdEndpoint)
			}},
		{name: "multiple breaks", val: "30:15,90:30", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			require.Len(t, c.Breaks, 2)
			assert.Equal(t, AdBreak{OffsetS: 90, DurationS: 30}, c.Breaks[1])
		}},
		{name: "periodic", val: "p60:20", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			require.NotNil(t, c.Periodic)
			assert.Equal(t, 60, c.Periodic.PeriodS)
			assert.Equal(t, 20, c.Periodic.DurationS)
			assert.Empty(t, c.Breaks)
		}},
		{name: "periodic with params", val: "p30:10;skipafter=5", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			require.NotNil(t, c.Periodic)
			assert.Equal(t, 30, c.Periodic.PeriodS)
			require.NotNil(t, c.SkipAfterS)
			assert.Equal(t, 5, *c.SkipAfterS)
		}},
		{name: "svta signaling", val: "30:15;svta=1", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.True(t, c.SVTA)
		}},
		{name: "svta off by default", val: "30:15", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.False(t, c.SVTA)
		}},
		{name: "svta remote tracking", val: "30:15;svta=remote", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.True(t, c.SVTA)
			assert.True(t, c.SVTARemote)
		}},
		{name: "bad svta value", val: "30:15;svta=yes", ok: false},
		{name: "preroll", val: "p60:20;preroll=10", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.Equal(t, 10, c.PrerollS)
		}},
		{name: "preroll off by default", val: "30:15", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.Equal(t, 0, c.PrerollS)
		}},
		{name: "preroll before first break", val: "10:15;preroll=10", ok: true},
		{name: "preroll overlapping first break", val: "5:15;preroll=10", ok: false},
		{name: "preroll only", val: "preroll=10", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.Equal(t, 10, c.PrerollS)
			assert.True(t, c.empty())
		}},
		{name: "preroll only with options", val: "preroll=10;skipafter=5", ok: true, check: func(t *testing.T, c *SGAIConfig) {
			assert.Equal(t, 10, c.PrerollS)
			require.NotNil(t, c.SkipAfterS)
			assert.Equal(t, 5, *c.SkipAfterS)
		}},
		{name: "options without breaks or preroll", val: "skipafter=5", ok: false},
		{name: "empty break list before preroll", val: ";preroll=10", ok: false},
		{name: "zero preroll", val: "30:15;preroll=0", ok: false},
		{name: "zero preroll only", val: "preroll=0", ok: false},
		{name: "bad preroll", val: "30:15;preroll=x", ok: false},
		{name: "periodic dur >= period", val: "p20:20", ok: false},
		{name: "periodic zero period", val: "p0:5", ok: false},
		{name: "periodic zero dur", val: "p60:0", ok: false},
		{name: "periodic missing dur", val: "p60", ok: false},
		{name: "periodic mixed with fixed breaks", val: "p60:20,30:15", ok: false},
		{name: "empty", val: "", ok: false},
		{name: "missing dur", val: "30", ok: false},
		{name: "zero dur", val: "30:0", ok: false},
		{name: "negative offset", val: "-1:15", ok: false},
		{name: "bad nojump", val: "30:15;nojump=3", ok: false},
		{name: "unknown param", val: "30:15;foo=bar", ok: false},
		{name: "extra spaces", val: "30:15; nojump=2", ok: false},
		{name: "clip=0 accepted (renders clip=false)", val: "30:15;clip=0", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.False(t, c.Clip) }},
		{name: "clip=2 rejected", val: "30:15;clip=2", ok: false},
		{name: "startwithoffset=1", val: "30:15;startwithoffset=1", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.True(t, c.StartWithOffset) }},
		{name: "startwithoffset=true", val: "30:15;startwithoffset=true", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.True(t, c.StartWithOffset) }},
		{name: "startwithoffset=0", val: "30:15;startwithoffset=1;startwithoffset=0", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.False(t, c.StartWithOffset) }},
		{name: "startwithoffset=false", val: "30:15;startwithoffset=1;startwithoffset=false", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.False(t, c.StartWithOffset) }},
		{name: "bad startwithoffset", val: "30:15;startwithoffset=2", ok: false},
		{name: "startwithoffset=1 with clip=0 rejected", val: "30:15;clip=0;startwithoffset=1", ok: false},
		{name: "clip=0 after startwithoffset=1 rejected", val: "30:15;startwithoffset=1;clip=0", ok: false},
		{name: "startwithoffset=1 with clip=0 and preroll rejected", val: "preroll=10;clip=0;startwithoffset=1",
			ok: false},
		{name: "startwithoffset=0 with clip=0 accepted", val: "30:15;clip=0;startwithoffset=0", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.False(t, c.StartWithOffset) }},
		{name: "startwithoffset=1 with clip=1 accepted", val: "30:15;clip=1;startwithoffset=1", ok: true,
			check: func(t *testing.T, c *SGAIConfig) { assert.True(t, c.Clip && c.StartWithOffset) }},
		{name: "camel-case option rejected", val: "30:15;startWithOffset=1", ok: false},
		{name: "ep protocol-relative rejected", val: "30:15;ep=//evil.com", ok: false},
		{name: "ep no leading slash rejected", val: "30:15;ep=evil", ok: false},
		{name: "ep with userinfo rejected", val: "30:15;ep=/a@evil.com", ok: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := CreateSGAIConfig(c.val)
			if !c.ok {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			if c.check != nil {
				c.check(t, cfg)
			}
		})
	}
}

func TestSGAIStartWithOffset(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  string
		want bool
	}{
		{name: "default"},
		{name: "disabled", opt: ";startwithoffset=0"},
		{name: "enabled", opt: ";startwithoffset=1", want: true},
		{name: "clip=0 without startwithoffset", opt: ";clip=0;startwithoffset=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := processURLCfg("/livesim2/sgai_30:15;preroll=10"+tc.opt+"/asset/Manifest.mpd", 0)
			require.NoError(t, err)
			cfg.Host = "https://example.com"
			period := &m.Period{Id: "P0"}
			mpd := &m.MPD{Periods: []*m.Period{period}}
			addSGAIReplaceEvents(mpd, period, cfg, 0)

			require.Len(t, period.EventStreams, 1)
			require.Len(t, period.EventStreams[0].Events, 2)
			pre, regular := period.EventStreams[0].Events[0], period.EventStreams[0].Events[1]
			require.NotNil(t, pre.ReplacePresentation)
			require.NotNil(t, regular.ReplacePresentation)
			assert.False(t, pre.ReplacePresentation.StartWithOffset)
			assert.Equal(t, tc.want, regular.ReplacePresentation.StartWithOffset)
			var buf bytes.Buffer
			_, err = mpd.Write(&buf, "  ", true)
			require.NoError(t, err)
			if tc.want {
				assert.Equal(t, 1, bytes.Count(buf.Bytes(), []byte(`startWithOffset="true"`)))
			} else {
				assert.NotContains(t, buf.String(), "startWithOffset=")
			}
		})
	}
	t.Run("rejected with clip=0", func(t *testing.T) {
		_, err := processURLCfg("/livesim2/sgai_30:15;clip=0;startwithoffset=1/asset/Manifest.mpd", 0)
		require.ErrorContains(t, err, "startwithoffset=1 cannot be combined with clip=0")
	})
}

func TestAddSGAIReplaceEvents(t *testing.T) {
	cfg := NewResponseConfig()
	cfg.Host = "https://example.com"
	skip := 5
	cfg.SGAI = &SGAIConfig{
		Breaks:         []AdBreak{{OffsetS: 30, DurationS: 15}},
		AdEndpoint:     "/sgai/ads",
		ResolveOffsetS: 60,
		SkipAfterS:     &skip,
		NoJump:         2,
		Clip:           true,
		ExecuteOnce:    true,
	}
	period := &m.Period{Id: "P0"}
	mpd := &m.MPD{Periods: []*m.Period{period}}

	addSGAIReplaceEvents(mpd, period, cfg, 0)

	require.Len(t, period.EventStreams, 1)
	es := period.EventStreams[0]
	assert.Equal(t, AlternativeMPDReplaceScheme, string(es.SchemeIdUri))
	require.NotNil(t, es.Timescale)
	assert.Equal(t, uint32(90000), *es.Timescale)

	require.Len(t, es.Events, 1)
	ev := es.Events[0]
	assert.Equal(t, uint64(2700000), ev.PresentationTime) // 30s * 90000
	require.NotNil(t, ev.Duration)
	assert.Equal(t, uint64(1350000), *ev.Duration) // 15s * 90000
	require.NotNil(t, ev.Id)
	assert.Equal(t, uint64(1), *ev.Id)

	rp := ev.ReplacePresentation
	require.NotNil(t, rp)
	require.NotNil(t, rp.AlternativeMPDEventType, "embedded pointer must be allocated")
	assert.Equal(t, "https://example.com/sgai/ads?break=1&dur=15", rp.Uri)
	// With svta=1 the ad-decisioning endpoint is asked for SVTA2053 signaling in the List MPD.
	svtaCfg := *cfg.SGAI
	svtaCfg.SVTA = true
	withSVTA := *cfg
	withSVTA.SGAI = &svtaCfg
	assert.Equal(t, "https://example.com/sgai/ads?break=1&dur=15&svta=1", sgaiAdURI(&withSVTA, 1, 15))
	svtaCfg.SVTARemote = true
	assert.Equal(t, "https://example.com/sgai/ads?break=1&dur=15&svta=remote", sgaiAdURI(&withSVTA, 1, 15))
	assert.Equal(t, uint64(1350000), rp.MaxDuration)
	assert.True(t, rp.ExecuteOnce)
	assert.Equal(t, int32(2), rp.NoJump)
	require.NotNil(t, rp.Clip)
	assert.True(t, *rp.Clip)

	require.Len(t, es.RequestParam, 1)
	assert.Equal(t, "altmpd", es.RequestParam[0].IncludeInRequests)
	assert.True(t, es.RequestParam[0].UseMPDUrlQuery)
	assert.Equal(t, "prta_1=$urn:mpeg:dash:state:execution-delta#1$"+
		"&apda_1=$urn:mpeg:dash:state:expected-duration#1$"+
		"&count_1=$urn:mpeg:dash:state:execution-count#1$&$querypart$", es.RequestParam[0].QueryTemplate)

	require.Len(t, mpd.EssentialProperties, 1)
	assert.Equal(t, UrlParam2025SchemeIdUri, string(mpd.EssentialProperties[0].SchemeIdUri))

	// Marshal via dash-mpd's own writer (the path livesim2 uses) so Duration renders as
	// ISO-8601. Guards against the embedded-pointer attributes being dropped and confirms
	// RequestParam serializes in the default DASH namespace.
	var buf bytes.Buffer
	_, err := mpd.Write(&buf, "  ", true)
	require.NoError(t, err)
	xmlStr := buf.String()
	for _, want := range []string{
		`schemeIdUri="urn:mpeg:dash:event:alternativeMPD:replace:2025"`,
		`timescale="90000"`,
		`presentationTime="2700000"`,
		`<ReplacePresentation`,
		`uri="https://example.com/sgai/ads?break=1&amp;dur=15"`,
		`earliestResolutionTimeOffset="5400000"`, // v0.15.1: decimal, not 5.4e+06
		`clip="true"`,                            // v0.15.1: *bool renders explicitly
		`maxDuration="1350000"`,
		`executeOnce="true"`,
		`noJump="2"`,
		`skipAfter="PT5S"`,
		`includeInRequests="altmpd"`,
	} {
		assert.Contains(t, xmlStr, want)
	}
}

// TestSGAIResolveOffsetZero checks that resolve=0 is written, since an absent
// earliestResolutionTimeOffset does not mean 0.
func TestSGAIResolveOffsetZero(t *testing.T) {
	cfg := NewResponseConfig()
	cfg.Host = "https://example.com"
	cfg.SGAI = &SGAIConfig{
		Breaks:     []AdBreak{{OffsetS: 30, DurationS: 15}},
		AdEndpoint: "/sgai/ads",
	}
	period := &m.Period{Id: "P0"}
	mpd := &m.MPD{Periods: []*m.Period{period}}

	addSGAIReplaceEvents(mpd, period, cfg, 0)

	var buf bytes.Buffer
	_, err := mpd.Write(&buf, "  ", true)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), `earliestResolutionTimeOffset="0"`)
}

func TestAddSGAIReplaceEventsPeriodic(t *testing.T) {
	cfg := NewResponseConfig()
	cfg.Host = "https://example.com"
	cfg.SGAI = &SGAIConfig{
		Periodic:       &AdBreakPeriodic{PeriodS: 60, DurationS: 20},
		AdEndpoint:     "/sgai/ads",
		ResolveOffsetS: 60,
		Clip:           true,
		ExecuteOnce:    true,
	}
	period := &m.Period{Id: "P0"}
	mpd := &m.MPD{Periods: []*m.Period{period}}

	// now = 90s after epoch (AST = epoch): minute 1 (60-80s) is over but still in the
	// default 60s timeshift buffer, so it is signaled together with minutes 2 and 3 (120s,
	// 180s) within the 90+60+60 horizon. Minute 0 (0-20s) has left the buffer.
	addSGAIReplaceEvents(mpd, period, cfg, 90_000)

	require.Len(t, period.EventStreams, 1)
	es := period.EventStreams[0]
	require.Len(t, es.Events, 3)
	assert.Equal(t, uint64(60*90000), es.Events[0].PresentationTime)
	assert.Equal(t, uint64(2), *es.Events[0].Id)
	ev := es.Events[1]
	assert.Equal(t, uint64(120*90000), ev.PresentationTime)
	require.NotNil(t, ev.Duration)
	assert.Equal(t, uint64(20*90000), *ev.Duration)
	require.NotNil(t, ev.Id)
	assert.Equal(t, uint64(3), *ev.Id) // 120/60 + 1: occurrence number since the epoch
	assert.Equal(t, "https://example.com/sgai/ads?break=3&dur=20", ev.ReplacePresentation.Uri)
	assert.Equal(t, uint64(180*90000), es.Events[2].PresentationTime)
	assert.Equal(t, uint64(4), *es.Events[2].Id)

	// The RequestParam asks for the state of every break, the past one too.
	require.Len(t, es.RequestParam, 1)
	assert.Equal(t, sgaiStateQueryTemplate([]uint64{2, 3, 4}), es.RequestParam[0].QueryTemplate)

	ids := func(nowMS int) []uint64 {
		period := &m.Period{Id: "P0"}
		addSGAIReplaceEvents(&m.MPD{Periods: []*m.Period{period}}, period, cfg, nowMS)
		es := period.EventStreams[0]
		var out []uint64
		for _, ev := range es.Events {
			out = append(out, *ev.Id)
		}
		require.Len(t, es.RequestParam, 1)
		assert.Equal(t, sgaiStateQueryTemplate(out), es.RequestParam[0].QueryTemplate, "nowMS=%d", nowMS)
		return out
	}
	// Minute 1 ended at 80s, and stays until it is one timeshift buffer behind now.
	assert.Equal(t, []uint64{2, 3, 4, 5}, ids(139_500))
	assert.Equal(t, []uint64{3, 4, 5}, ids(140_500))
	// A shorter buffer drops it sooner, and without one only a break in progress is kept.
	cfg.TimeShiftBufferDepthS = new(30)
	assert.Equal(t, []uint64{3, 4}, ids(110_500))
	cfg.TimeShiftBufferDepthS = nil
	assert.Equal(t, []uint64{2, 3, 4}, ids(79_500))
	assert.Equal(t, []uint64{3, 4}, ids(80_500))
}

// TestSGAIStateQueryTemplate checks the Annex I names and values of each break, and that the
// main MPD URL query comes last.
func TestSGAIStateQueryTemplate(t *testing.T) {
	assert.Equal(t, "$querypart$", sgaiStateQueryTemplate(nil))
	got := sgaiStateQueryTemplate([]uint64{0, 29916899})
	assert.Equal(t, "prta_0=$urn:mpeg:dash:state:execution-delta#0$"+
		"&apda_0=$urn:mpeg:dash:state:expected-duration#0$"+
		"&count_0=$urn:mpeg:dash:state:execution-count#0$"+
		"&prta_29916899=$urn:mpeg:dash:state:execution-delta#29916899$"+
		"&apda_29916899=$urn:mpeg:dash:state:expected-duration#29916899$"+
		"&count_29916899=$urn:mpeg:dash:state:execution-count#29916899$&$querypart$", got)
}

func TestAddSGAIReplaceEventsPreroll(t *testing.T) {
	cfg := NewResponseConfig()
	cfg.Host = "https://example.com"
	cfg.SGAI = &SGAIConfig{
		Periodic:       &AdBreakPeriodic{PeriodS: 60, DurationS: 20},
		AdEndpoint:     "/sgai/ads",
		ResolveOffsetS: 60,
		Clip:           true,
		ExecuteOnce:    false,
		PrerollS:       10,
	}
	period := &m.Period{Id: "P0"}
	mpd := &m.MPD{Periods: []*m.Period{period}}

	// AST = epoch, so the occurrence of minute 0 (0-20s) starts inside the preroll and is
	// dropped; minutes 1 and 2 (60s, 120s) are signaled after the preroll.
	addSGAIReplaceEvents(mpd, period, cfg, 0)

	require.Len(t, period.EventStreams, 1)
	es := period.EventStreams[0]
	require.Len(t, es.Events, 3)
	pre := es.Events[0]
	assert.Equal(t, uint64(0), pre.PresentationTime)
	require.NotNil(t, pre.Duration)
	assert.Equal(t, uint64(4102444800*90000), *pre.Duration) // AST = epoch: ends 2100-01-01
	require.NotNil(t, pre.Id)
	assert.Equal(t, uint64(0), *pre.Id)
	rp := pre.ReplacePresentation
	require.NotNil(t, rp)
	assert.Equal(t, "https://example.com/sgai/ads?break=0&dur=10", rp.Uri)
	assert.Equal(t, uint64(10*90000), rp.MaxDuration)
	// The preroll is always executeOnce=true and clip=false, whatever the regular breaks use.
	assert.True(t, rp.ExecuteOnce)
	require.NotNil(t, rp.Clip)
	assert.False(t, *rp.Clip)
	assert.False(t, es.Events[1].ReplacePresentation.ExecuteOnce)
	assert.True(t, *es.Events[1].ReplacePresentation.Clip)

	assert.Equal(t, uint64(60*90000), es.Events[1].PresentationTime)
	assert.Equal(t, uint64(2), *es.Events[1].Id)
	assert.Equal(t, uint64(120*90000), es.Events[2].PresentationTime)

	// The RequestParam asks for the state of the preroll and of the regular breaks.
	require.Len(t, es.RequestParam, 1)
	assert.Equal(t, sgaiStateQueryTemplate([]uint64{0, 2, 3}), es.RequestParam[0].QueryTemplate)

	var buf bytes.Buffer
	_, err := mpd.Write(&buf, "  ", true)
	require.NoError(t, err)
	xmlStr := buf.String()
	assert.Contains(t, xmlStr, `<Event presentationTime="0" duration="369220032000000" id="0">`)
	assert.Contains(t, xmlStr, `uri="https://example.com/sgai/ads?break=0&amp;dur=10"`)

	// The Event ends 2100-01-01 whenever the MPD is made, so that it is active wherever the
	// viewer joins, while maxDuration and the ad request keep the preroll duration.
	for _, tc := range []struct {
		astS  int
		nowMS int
	}{
		{astS: 0, nowMS: 75_500},
		{astS: 1_800_000_000, nowMS: 1_800_000_075_500},
		{astS: 1_800_000_000, nowMS: 1_900_000_000_000},
	} {
		cfg.StartTimeS = tc.astS
		period := &m.Period{Id: "P0"}
		addSGAIReplaceEvents(&m.MPD{Periods: []*m.Period{period}}, period, cfg, tc.nowMS)
		pre := period.EventStreams[0].Events[0]
		require.Equal(t, uint64(0), *pre.Id)
		assert.Equal(t, uint64(0), pre.PresentationTime)
		assert.Equal(t, uint64(4102444800-tc.astS)*90000, *pre.Duration, "ast=%d nowMS=%d", tc.astS, tc.nowMS)
		assert.Equal(t, uint64(10*90000), pre.ReplacePresentation.MaxDuration)
		assert.Equal(t, "https://example.com/sgai/ads?break=0&dur=10", pre.ReplacePresentation.Uri)
	}
}

func TestSGAIPrerollFromURL(t *testing.T) {
	cfg, err := processURLCfg("/livesim2/sgai_30:15;preroll=10/asset/Manifest.mpd", 0)
	require.NoError(t, err)
	require.NotNil(t, cfg.SGAI)
	assert.Equal(t, 10, cfg.SGAI.PrerollS)
}

// TestSGAIPrerollOnly checks a live MPD with a preroll and no other breaks: it has the one
// preroll Event, the same in every MPD, and no slate schedule.
func TestSGAIPrerollOnly(t *testing.T) {
	vodFS := os.DirFS("testdata/assets")
	am := newAssetMgr(vodFS, "", false, false)
	require.NoError(t, am.discoverAssets(slog.Default()))
	asset, ok := am.findAsset("testpic_2s")
	require.True(t, ok)

	var firstEvents []byte
	var firstPublishS float64
	for _, nowS := range []int{10, 75, 3600} {
		nowMS := nowS*1000 + 500
		cfg, err := processURLCfg("/livesim2/sgai_preroll=10/testpic_2s/Manifest.mpd", nowMS)
		require.NoError(t, err)
		assert.Nil(t, adBreaksFor(cfg), "no break windows to slate")
		mpd, err := LiveMPD(asset, "Manifest.mpd", cfg, nil, nowMS)
		require.NoError(t, err)
		require.Len(t, mpd.Periods, 1)
		require.Len(t, mpd.Periods[0].EventStreams, 1)
		es := mpd.Periods[0].EventStreams[0]
		require.Len(t, es.Events, 1)
		ev := es.Events[0]
		require.NotNil(t, ev.Id)
		assert.Equal(t, sgaiPrerollID, *ev.Id)
		assert.Equal(t, uint64(0), ev.PresentationTime)
		require.NotNil(t, ev.ReplacePresentation)
		assert.Equal(t, uint64(10*sgaiEventTimescale), ev.ReplacePresentation.MaxDuration)
		require.Len(t, es.RequestParam, 1)
		assert.Equal(t, sgaiStateQueryTemplate([]uint64{0}), es.RequestParam[0].QueryTemplate)

		events, err := xml.Marshal(es)
		require.NoError(t, err)
		publishS, err := mpd.PublishTime.ConvertToSeconds()
		require.NoError(t, err)
		if firstEvents == nil {
			firstEvents, firstPublishS = events, publishS
			continue
		}
		assert.Equal(t, string(firstEvents), string(events), "preroll Event changed at %ds", nowS)
		assert.Equal(t, firstPublishS, publishS, "publishTime changed at %ds", nowS)
	}
}

// TestSGAITimeShiftBufferLimit checks that sgai_ limits the timeShiftBufferDepth to
// sgaiMaxTimeShiftBufferDepthS, whatever the order of the options, and leaves a shorter one.
func TestSGAITimeShiftBufferLimit(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"/livesim2/tsbd_600/sgai_p60:20/asset/Manifest.mpd", 180},
		{"/livesim2/sgai_p60:20/tsbd_600/asset/Manifest.mpd", 180},
		{"/livesim2/tsbd_120/sgai_p60:20/asset/Manifest.mpd", 120},
		{"/livesim2/sgai_p60:20/asset/Manifest.mpd", defaultTimeShiftBufferDepthS},
		{"/livesim2/tsbd_600/asset/Manifest.mpd", 600},
	} {
		cfg, err := processURLCfg(tc.url, 0)
		require.NoError(t, err, tc.url)
		require.NotNil(t, cfg.TimeShiftBufferDepthS, tc.url)
		assert.Equal(t, tc.want, *cfg.TimeShiftBufferDepthS, tc.url)
	}
}

func TestSGAIRejectedWithMultiPeriod(t *testing.T) {
	// sgai must not be combined with periods/xlink/etp/insertad.
	_, err := processURLCfg("/livesim2/sgai_30:15/periods_4/asset/Manifest.mpd", 0)
	assert.Error(t, err)
}
