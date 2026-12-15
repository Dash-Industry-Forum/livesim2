// Copyright 2025, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	m "github.com/Eyevinn/dash-mpd/mpd"
)

// Server-Guided Ad Insertion (SGAI) using DASH Ed.6 Alternative-MPD Replace events.
//
// A live stream is annotated with an EventStream of scheme
// AlternativeMPDReplaceScheme. Each Event carries a ReplacePresentation that
// points (via @uri) at an ad-decisioning endpoint. A player resolves that URI
// between earliestResolutionTime and presentationTime, switches to the returned
// (List) MPD for the break, and then resumes the live presentation.
const (
	// AlternativeMPDReplaceScheme is the Ed.6 Alternative-MPD Replacement event scheme.
	AlternativeMPDReplaceScheme = "urn:mpeg:dash:event:alternativeMPD:replace:2025"
	// UrlParam2025SchemeIdUri marks usage of the Ed.6 Annex I URL parameters (2025).
	UrlParam2025SchemeIdUri = "urn:mpeg:dash:urlparam:2025"
	// sgaiEventTimescale is the EventStream timescale. 90 kHz matches the MPEG-2 system /
	// SCTE-35 clock that ad-break signaling typically originates from (and allows
	// frame-accurate timing).
	sgaiEventTimescale = uint32(90000)

	// defaultSGAIAdEndpoint has an .mpd extension so that players can tell the MIME type from
	// the URL: shaka-player otherwise sends a HEAD request before every ad break to find it.
	defaultSGAIAdEndpoint     = "/sgai/ads.mpd"
	defaultSGAIResolveOffsetS = 60
	// sgaiMaxTimeShiftBufferDepthS is the largest timeShiftBufferDepth of an sgai_ stream; a
	// larger tsbd_ is reduced to it. A break may leave the MPD only when its end has left the
	// timeshift buffer (5.10.2.4), and the ad request names every break in the MPD (see
	// sgaiStateQueryTemplate), so this keeps both the MPD and the ad request short: with
	// p60:20 and the default resolve offset, at most six breaks.
	sgaiMaxTimeShiftBufferDepthS = 180
	// sgaiPrerollID is the Event@id (and @uri ?break=) of the preroll. The regular breaks
	// are numbered from 1 (fixed: 1-based index, periodic: occurrence number + 1), so 0 is free.
	sgaiPrerollID = uint64(0)
)

// SGAIConfig configures Alternative-MPD Replace ad breaks for a live stream.
type SGAIConfig struct {
	AdBreaks               // fixed breaks (offset from AST) or a periodic recurrence
	AdEndpoint      string `json:"AdEndpoint"`     // path to the ad-decisioning endpoint
	ResolveOffsetS  int    `json:"ResolveOffsetS"` // earliestResolutionTimeOffset (seconds)
	SkipAfterS      *int   `json:"SkipAfterS,omitempty"`
	NoJump          int32  `json:"NoJump,omitempty"`
	Clip            bool   `json:"Clip"`
	StartWithOffset bool   `json:"StartWithOffset"` // @startWithOffset on the regular breaks, only with Clip
	ExecuteOnce     bool   `json:"ExecuteOnce"`
	SVTA            bool   `json:"SVTA,omitempty"`       // add SVTA2053 signaling to the List MPD
	SVTARemote      bool   `json:"SVTARemote,omitempty"` // with $remote.tracking instead of inline tracking
	PrerollS        int    `json:"PrerollS,omitempty"`   // duration of a preroll break (0 = none).
}

// CreateSGAIConfig parses the value of an "sgai" URL option.
//
// Grammar: ( <off>:<dur>[,<off>:<dur>...] | p<period>:<dur> )[;key=val;...]
// or, for a preroll without other breaks: preroll=<dur>[;key=val;...]
// keys: skipafter=<s>, nojump=<0|1|2>, clip=<0|1>, startwithoffset=<0|1>,
// once=<0|1>, resolve=<s>, ep=<path>, svta=<0|1|remote>, preroll=<dur>
// startwithoffset=1 cannot be combined with clip=0 (ISO/IEC 23009-1:2026 Table 62).
//
// Examples: 30:15;skipafter=5;nojump=2  => one 15s break 30s in, skippable after 5s,
// not skippable by seeking, latest such event wins.
// p60:20 => a 20s break at every start of a (UTC) minute, recurring forever.
// p60:20;preroll=10 => as above, plus a 10s preroll when the viewer joins.
// preroll=10 => only the 10s preroll.
func CreateSGAIConfig(val string) (*SGAIConfig, error) {
	if val == "" {
		return nil, fmt.Errorf("empty sgai config")
	}
	if hasExtraSpaces(val) {
		return nil, fmt.Errorf("sgai config %q has extra spaces", val)
	}
	cfg := &SGAIConfig{
		AdEndpoint:     defaultSGAIAdEndpoint,
		ResolveOffsetS: defaultSGAIResolveOffsetS,
		Clip:           true,
		ExecuteOnce:    true,
	}
	parts := strings.Split(val, ";")
	opts := parts
	if !strings.Contains(parts[0], "=") {
		// A break list comes first, unless the config is only options (a preroll alone).
		ab, err := parseAdBreaks("sgai", parts[0])
		if err != nil {
			return nil, err
		}
		cfg.AdBreaks = ab
		opts = parts[1:]
	}
	for _, kv := range opts {
		key, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("sgai param %q must be key=val", kv)
		}
		switch key {
		case "skipafter":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("sgai skipafter %q: must be >= 0", v)
			}
			cfg.SkipAfterS = &n
		case "nojump":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 2 {
				return nil, fmt.Errorf("sgai nojump %q: must be 0, 1 or 2", v)
			}
			cfg.NoJump = int32(n)
		case "clip":
			switch v {
			case "1", "true":
				cfg.Clip = true
			case "0", "false":
				cfg.Clip = false
			default:
				return nil, fmt.Errorf("sgai clip %q: must be 0 or 1", v)
			}
		case "startwithoffset":
			switch v {
			case "1", "true":
				cfg.StartWithOffset = true
			case "0", "false":
				cfg.StartWithOffset = false
			default:
				return nil, fmt.Errorf("sgai startwithoffset %q: must be 0 or 1", v)
			}
		case "once":
			cfg.ExecuteOnce = v == "1" || v == "true"
		case "svta":
			// Also describe each ad of the returned pod with SVTA2053 ad-creative signaling,
			// with remote as $remote.tracking (SVTA2053-1 §5.2.2.2).
			switch v {
			case "1", "true":
				cfg.SVTA, cfg.SVTARemote = true, false
			case "remote":
				cfg.SVTA, cfg.SVTARemote = true, true
			case "0", "false":
				cfg.SVTA, cfg.SVTARemote = false, false
			default:
				return nil, fmt.Errorf("sgai svta %q: must be 0, 1 or remote", v)
			}
		case "resolve":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("sgai resolve %q: must be >= 0", v)
			}
			cfg.ResolveOffsetS = n
		case "preroll":
			n, err := parseAdBreakSeconds(v)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("sgai preroll %q: must be > 0", v)
			}
			cfg.PrerollS = n
		case "ep":
			if !isCleanAbsPath(v) {
				return nil, fmt.Errorf("sgai ep %q: must be a clean absolute path (e.g. /sgai/ads.mpd)", v)
			}
			cfg.AdEndpoint = v
		default:
			return nil, fmt.Errorf("unknown sgai param %q", key)
		}
	}
	if cfg.empty() && cfg.PrerollS == 0 {
		return nil, fmt.Errorf("sgai config %q has no breaks and no preroll", val)
	}
	if cfg.StartWithOffset && !cfg.Clip {
		return nil, fmt.Errorf("sgai config %q: startwithoffset=1 cannot be combined with clip=0", val)
	}
	if cfg.PrerollS > 0 && len(cfg.Breaks) > 0 && cfg.Breaks[0].OffsetS < cfg.PrerollS {
		return nil, fmt.Errorf("sgai config %q: first break overlaps the preroll", val)
	}
	return cfg, nil
}

// isCleanAbsPath reports whether p is a safe absolute path (no scheme, authority, userinfo
// or backslashes), so that AdEndpoint cannot change the authority of the @uri when spliced
// after scheme://host (e.g. "@evil.com" or "//evil.com" would redirect the ad request).
func isCleanAbsPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	if strings.ContainsAny(p, "@\\") {
		return false
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" {
		return false
	}
	return true
}

// ParseSGAIConfig parses an sgai option value, accumulating any error on the converter.
func (s *strConvAccErr) ParseSGAIConfig(key, val string) *SGAIConfig {
	if s.err != nil {
		return nil
	}
	cfg, err := CreateSGAIConfig(val)
	if err != nil {
		s.err = fmt.Errorf("key=%s, err=%w", key, err)
		return nil
	}
	return cfg
}

// sgaiAdURI builds the absolute ReplacePresentation@uri pointing at the ad-decisioning endpoint.
// The client appends the Annex I parameters of sgaiStateQueryTemplate.
func sgaiAdURI(cfg *ResponseConfig, id uint64, durS int) string {
	uri := fmt.Sprintf("%s%s?break=%d&dur=%d", cfg.Host, cfg.SGAI.AdEndpoint, id, durS)
	switch {
	case cfg.SGAI.SVTARemote:
		uri += "&svta=remote"
	case cfg.SGAI.SVTA:
		// The ad-decisioning endpoint is stateless about the stream configuration, so the
		// request for SVTA2053 signaling in the List MPD rides on the URI.
		uri += "&svta=1"
	}
	return uri
}

// sgaiPrerollEndEpochS is when the preroll Event ends: 2100-01-01T00:00:00Z in seconds since the
// epoch, far enough ahead to keep the event active wherever and whenever a viewer joins. It does
// not change with time, so the MPD needs no new publishTime for it.
const sgaiPrerollEndEpochS = 4102444800

// addSGAIReplaceEvents injects an Alternative-MPD Replace EventStream (one Event per break
// occurrence at nowMS) into the first Period, the sibling Annex I RequestParam, and the
// MPD-level urlparam:2025 marker.
//
// Each Event@presentationTime is an absolute offset from the availabilityStartTime, so it is
// stable across MPD refreshes. With a stream started at availabilityStartTime≈now (e.g.
// startrel_0) the break lands a fixed number of seconds after the viewer joins. Periodic
// configs instead anchor the breaks to the wall clock (see AdBreaks.instances), and keep the
// breaks that ended less than one timeShiftBufferDepth ago, as svta_ and scte35_ do. A viewer
// who seeks back into such a break can then have it replaced, and a viewer behind the live
// edge still finds the break being played, which has ended at the wall clock.
//
// With a preroll configured, an extra Event (id 0) is signaled at presentationTime 0, the
// period start, with a duration that runs to 2100-01-01 (see sgaiPrerollEndEpochS), while
// ReplacePresentation@maxDuration is the preroll duration, as in Annex G.23. Whenever a viewer
// joins, the playhead is inside the event, so the player executes it when playback starts.
// The preroll ReplacePresentation always has @clip=false, so that it plays in full, and
// @executeOnce=true, so that it plays only once, whatever the clip, startwithoffset and once
// settings (which apply to the regular breaks only). Since @startWithOffset must not be used
// with @clip=false (Table 62), the preroll never has it, so it always starts from the
// beginning. CreateSGAIConfig rejects startwithoffset=1 with clip=0, and the check below
// also keeps a config built without it from producing that combination.
func addSGAIReplaceEvents(mpd *m.MPD, period *m.Period, cfg *ResponseConfig, nowMS int) {
	if cfg.SGAI == nil {
		return
	}
	lookBackS := 0
	if cfg.TimeShiftBufferDepthS != nil {
		lookBackS = *cfg.TimeShiftBufferDepthS
	}
	insts := cfg.SGAI.instances(nowMS, cfg.StartTimeS, cfg.SGAI.ResolveOffsetS, lookBackS)
	if pre := cfg.SGAI.PrerollS; pre > 0 {
		// A periodic occurrence can start within the first pre seconds when the
		// availabilityStartTime is aligned with the cycle. A viewer who joins at the start
		// (e.g. startrel_0) would then get the preroll and that break in a row, so it is
		// dropped, as CreateSGAIConfig rejects a fixed first break that starts that early.
		insts = slices.DeleteFunc(insts, func(b adBreakInst) bool { return b.offsetS < int64(pre) })
	}
	if len(insts) == 0 && cfg.SGAI.PrerollS == 0 {
		return
	}
	ts := sgaiEventTimescale
	es := &m.EventStreamType{
		SchemeIdUri: AlternativeMPDReplaceScheme,
		Timescale:   new(ts),
	}
	all := insts
	if cfg.SGAI.PrerollS > 0 {
		all = append([]adBreakInst{{id: sgaiPrerollID, offsetS: 0, durS: cfg.SGAI.PrerollS}}, insts...)
	}
	for _, b := range all {
		evDurS := int64(b.durS)
		clip, executeOnce := cfg.SGAI.Clip, cfg.SGAI.ExecuteOnce
		startWithOffset := cfg.SGAI.StartWithOffset && clip
		if cfg.SGAI.PrerollS > 0 && b.id == sgaiPrerollID {
			evDurS = sgaiPrerollEndEpochS - int64(cfg.StartTimeS)
			// The preroll must play in full from the beginning, and only once.
			clip, executeOnce = false, true
			startWithOffset = false
		}
		inner := &m.AlternativeMPDEventType{
			Uri:                          sgaiAdURI(cfg, b.id, b.durS),
			EarliestResolutionTimeOffset: new(uint64(cfg.SGAI.ResolveOffsetS) * uint64(ts)),
			MaxDuration:                  uint64(b.durS) * uint64(ts),
			ExecuteOnce:                  executeOnce,
			NoJump:                       cfg.SGAI.NoJump,
		}
		if cfg.SGAI.SkipAfterS != nil {
			inner.SkipAfter = m.Duration(time.Duration(*cfg.SGAI.SkipAfterS) * time.Second)
		}
		es.Events = append(es.Events, &m.EventType{
			PresentationTime: uint64(b.offsetS) * uint64(ts),
			Duration:         new(uint64(evDurS) * uint64(ts)),
			Id:               new(b.id),
			ReplacePresentation: &m.AlternativeMPDReplaceEventType{
				Clip:                    new(clip),
				StartWithOffset:         startWithOffset,
				AlternativeMPDEventType: inner,
			},
		})
	}
	// Annex I: add the player state of every break, and carry the main MPD URL query (e.g.
	// the session id) onto the altmpd request.
	ids := make([]uint64, 0, len(all))
	for _, b := range all {
		ids = append(ids, b.id)
	}
	es.RequestParam = []*m.ExtendedUrlInfoType{{
		QueryTemplate:     sgaiStateQueryTemplate(ids),
		UseMPDUrlQuery:    true,
		IncludeInRequests: "altmpd",
	}}
	period.EventStreams = append(period.EventStreams, es)

	// MPD-level marker that Annex I (2025) URL parameters are used.
	mpd.EssentialProperties = append(mpd.EssentialProperties,
		m.NewDescriptor(UrlParam2025SchemeIdUri, "", ""))
}

// sgaiStateQueryTemplate returns the RequestParam@queryTemplate of an EventStream whose breaks
// have the Event@id values ids. For each break it asks the player for the Annex I.4 state
// (Table I.5): how late its execution starts (prta_<id>), the duration left to play
// (apda_<id>) and how many times it was executed before (count_<id>). The URL query of the
// main MPD (e.g. the session id) follows.
//
// A state value names its event (#<id>), and the one RequestParam of an EventStream is used
// for the requests of all its events, so the ad server takes the values of the requested
// break (?break=) from the ones of all breaks. Naming only the next break would give a
// request after a seek back the state of another break. So would a player that keeps the
// RequestParam of the MPD where it first saw a break, since a break enters the MPD before
// the previous one has ended. One EventStream per break would need a @value per break,
// against the clustering of the events of one type in one EventStream (5.10.2.1).
func sgaiStateQueryTemplate(ids []uint64) string {
	const state = "urn:mpeg:dash:state:"
	var sb strings.Builder
	// The state values come first so that the query stays well-formed when the MPD URL has
	// no query ($querypart$ then expands to empty rather than leaving a trailing "&&").
	for _, id := range ids {
		fmt.Fprintf(&sb, "prta_%[2]d=$%[1]sexecution-delta#%[2]d$&apda_%[2]d=$%[1]sexpected-duration#%[2]d$"+
			"&count_%[2]d=$%[1]sexecution-count#%[2]d$&", state, id)
	}
	sb.WriteString("$querypart$")
	return sb.String()
}
