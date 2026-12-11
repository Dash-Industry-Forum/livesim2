// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/pkg/c2paseg"
)

type liveMPDType int

const (
	MAX_TIME_SHIFT_BUFFER_DEPTH_S = 48 * 3600
)

const (
	timeLineTime liveMPDType = iota
	timeLineNumber
	segmentNumber
	baseURLPrefix = "bu"
)

func (l liveMPDType) String() string {
	switch l {
	case timeLineTime:
		return "SegmentTimeline with $Time$"
	case timeLineNumber:
		return "SegmentTimeline with $Number$"
	case segmentNumber:
		return "SegmentNumber"
	default:
		return "Unknown"
	}
}

type SegTimelineMode string

const (
	SegTimelineModeNone      SegTimelineMode = ""
	SegTimelineModeTime      SegTimelineMode = "time"
	SegTimelineModePattern   SegTimelineMode = "pattern"
	SegTimelineModeNr        SegTimelineMode = "nr"
	SegTimelineModeNrPattern SegTimelineMode = "nrpattern"
)

type UTCTimingMethod string

const (
	UtcTimingDirect       UTCTimingMethod = "direct"
	UtcTimingHttpHead     UTCTimingMethod = "head"
	UtcTimingNtp          UTCTimingMethod = "ntp"
	UtcTimingSntp         UTCTimingMethod = "sntp"
	UtcTimingHttpXSDate   UTCTimingMethod = "httpxsdate"
	UtcTimingHttpXSDateMs UTCTimingMethod = "httpxsdatems"
	UtcTimingHttpISO      UTCTimingMethod = "httpiso"
	UtcTimingHttpISOMs    UTCTimingMethod = "httpisoms"
	UtcTimingNone         UTCTimingMethod = "none"
	UtcTimingKeep         UTCTimingMethod = "keep"
)

const (
	UtcTimingDirectScheme     = "urn:mpeg:dash:utc:direct:2014"
	UtcTimingHttpHeadScheme   = "urn:mpeg:dash:utc:http-head:2014"
	UtcTimingHttpISOScheme    = "urn:mpeg:dash:utc:http-iso:2014"
	UtcTimingHttpXSDateScheme = "urn:mpeg:dash:utc:http-xsdate:2014"
	UtcTimingNtpDateScheme    = "urn:mpeg:dash:utc:ntp:2014"
	UtcTimingSntpDateScheme   = "urn:mpeg:dash:utc:sntp:2014"
)

const (
	UtcTimingNtpServer  = "1.de.pool.ntp.org"
	UtcTimingSntpServer = "time.kfki.hu"
	// UtcTimingHttpXSDateServer format is xs:date, which is essentially ISO 8601
	UtcTimingXSDateHttpServer   = "https://time.akamai.com/?iso"
	UtcTimingXSDateHttpServerMS = "https://time.akamai.com/?iso&ms"
	//UtcTimingHttpISOHttpServer format is ISO 8601
	UtcTimingISOHttpServer   = "https://time.akamai.com/?iso"
	UtcTimingISOHttpServerMS = "https://time.akamai.com/?iso&ms"
	UtcTimingHeadAsset       = "/static/time.txt"
)

const (
	UrlParamSchemeIdUri               = "urn:mpeg:dash:urlparam:2014"
	SsrSchemeIdUri                    = "urn:mpeg:dash:ssr:2023"
	AdaptationSetSwitchingSchemeIdUri = "urn:mpeg:dash:adaptation-set-switching:2016"
	// CEA608AccessibilitySchemeIdUri is the Accessibility descriptor scheme for in-band
	// CTA-608 (CEA-608) captions, attached to the video AdaptationSet (value e.g. "CC1=eng").
	CEA608AccessibilitySchemeIdUri = "urn:scte:dash:cc:cea-608:2015"
)

type ResponseConfig struct {
	URLParts                     []string             `json:"-"`
	URLContentIdx                int                  `json:"-"`
	UTCTimingMethods             []UTCTimingMethod    `json:"UTCTimingMethods,omitempty"`
	PeriodDurations              []int                `json:"PeriodDurations,omitempty"`
	StartTimeS                   int                  `json:"StartTimeS"`
	StopTimeS                    *int                 `json:"StopTimeS,omitempty"`
	TimeOffsetS                  *float64             `json:"TimeOffsetS,omitempty"`
	InitSegAvailOffsetS          *int                 `json:"InitSegAvailOffsetS,omitempty"`
	TimeShiftBufferDepthS        *int                 `json:"TimeShiftBufferDepthS,omitempty"`
	MinimumUpdatePeriodS         *int                 `json:"MinimumUpdatePeriodS,omitempty"`
	PeriodsPerHour               *int                 `json:"PeriodsPerHour,omitempty"`
	XlinkPeriods                 bool                 `json:"XlinkPeriods,omitempty"`
	XlinkPeriodsPerHour          *int                 `json:"XlinkPeriodsPerHour,omitempty"`
	PeriodId                     string               `json:"PeriodId,omitempty"`
	EtpPeriodsPerHour            *int                 `json:"EtpPeriodsPerHour,omitempty"`
	EtpDuration                  *int                 `json:"EtpDuration,omitempty"`
	PeriodOffset                 *int                 `json:"PeriodOffset,omitempty"`
	SCTE35                       *SCTE35Config        `json:"SCTE35,omitempty"`
	StartNr                      *uint32              `json:"StartNr,omitempty"`
	SuggestedPresentationDelayS  *int                 `json:"SuggestedPresentationDelayS,omitempty"`
	AvailabilityTimeOffsetS      float64              `json:"AvailabilityTimeOffsetS,omitempty"`
	ChunkDurS                    *float64             `json:"ChunkDurS,omitempty"`
	LatencyTargetMS              *uint32              `json:"LatencyTargetMS,omitempty"`
	AddLocationFlag              bool                 `json:"AddLocationFlag,omitempty"`
	Tfdt32Flag                   bool                 `json:"Tfdt32Flag,omitempty"`
	ContUpdateFlag               bool                 `json:"ContUpdateFlag,omitempty"`
	InsertAdFlag                 bool                 `json:"InsertAdFlag,omitempty"`
	ContMultiPeriodFlag          bool                 `json:"ContMultiPeriodFlag,omitempty"`
	SegTimelineMode              SegTimelineMode      `json:"SegTimelineMode,omitempty"`
	SidxFlag                     bool                 `json:"SidxFlag,omitempty"`
	SegTimelineLossFlag          bool                 `json:"SegTimelineLossFlag,omitempty"`
	AvailabilityTimeCompleteFlag bool                 `json:"AvailabilityTimeCompleteFlag,omitempty"`
	TimeSubsStpp                 []string             `json:"TimeSubsStppLanguages,omitempty"`
	TimeSubsWvtt                 []string             `json:"TimeSubsWvttLanguages,omitempty"`
	TimeSubsStpc                 *TimeSubsPaintConfig `json:"TimeSubsStpc,omitempty"`
	TimeSubsWvtc                 *TimeSubsPaintConfig `json:"TimeSubsWvtc,omitempty"`
	TimeSubsDurMS                int                  `json:"TimeSubsDurMS,omitempty"`
	TimeSubsSegNr                bool                 `json:"TimeSubsSegNr,omitempty"`
	TimeSubsRegion               int                  `json:"TimeSubsRegion,omitempty"`
	CC608                        *CC608Config         `json:"CC608,omitempty"`
	InbandPS                     bool                 `json:"InbandPS,omitempty"` // avc3/hev1 with in-band parameter sets
	C2PAVSI                      bool                 `json:"C2PAVSI,omitempty"`
	C2PASeg                      bool                 `json:"C2PASeg,omitempty"`
	C2PAAlg                      string               `json:"C2PAAlg,omitempty"` // c2paalg_ of c2pa_seg; "" for the default
	c2paStream                   *c2paseg.Stream      // signer of c2pa_seg, set by the handler
	Host                         string               `json:"Host,omitempty"`
	PatchTTL                     int                  `json:"Patch,omitempty"`
	DRM                          string               `json:"DRM,omitempty"` // Includes ECCP as eccp-cbcs or eccp-cenc
	SegStatusCodes               []SegStatusCodes     `json:"SegStatus,omitempty"`
	Traffic                      []LossItvls          `json:"Traffic,omitempty"`
	Query                        *Query               `json:"Query,omitempty"`
	SSRFlag                      bool                 `json:"SSRFlag,omitempty"`
	SSRAS                        string               `json:"SSRAS,omitempty"`
	ChunkDurSSR                  string               `json:"ChunkDurSSR,omitempty"`
	SGAI                         *SGAIConfig          `json:"SGAI,omitempty"`
	SVTA                         *SVTAConfig          `json:"SVTA,omitempty"`
	Steer                        *SteeringConfig      `json:"Steer,omitempty"`
	SteerLocation                string               `json:"-"` // service location of a steered segment request (cdn_ path token)
	SteerSessionID               string               `json:"-"` // content-steering session id (sid_ path token or ?sessionId=)
	SteerCSID                    string               `json:"-"` // content-steering group id (csid_ path token); shared group decision
}

// SegStatusCodes configures regular extraordinary segment response codes
type SegStatusCodes struct {
	// Cycle is cycle length in seconds
	Cycle int
	// Rsq is relative sequence number (in cycle)
	Rsq int
	// Code is the HTTP response code
	Code int
	// Reps is a list of applicable representations (empty means all)
	Reps []string
}

// CreateAllLossItvls creates loss intervals for multiple BaseURLs
func CreateAllLossItvls(pattern string) ([]LossItvls, error) {
	if pattern == "" {
		return nil, nil
	}
	nr := strings.Count(pattern, ",") + 1
	li := make([]LossItvls, 0, nr)
	for s := range strings.SplitSeq(pattern, ",") {
		li1, err := CreateLossItvls(s)
		if err != nil {
			return nil, err
		}
		li = append(li, li1)
	}
	return li, nil
}

type lossState int

const (
	lossUnknown lossState = iota
	lossNo
	loss404
	lossSlow     // Slow response
	lossHang     // Hangs for 10s
	lossSlowTime = 2 * time.Second
	lossHangTime = 10 * time.Second
)

// LossItvls is loss intervals for one BaseURL
type LossItvls struct {
	Itvls []LossItvl
}

// CycleDurS returns complete dur of cycle in seconds
func (l LossItvls) CycleDurS() int {
	dur := 0
	for _, itvl := range l.Itvls {
		dur += itvl.durS
	}
	return dur
}

func (l LossItvls) StateAt(nowS int) lossState {
	dur := l.CycleDurS()
	rest := nowS % dur
	for _, itvl := range l.Itvls {
		rest -= itvl.durS
		if rest < 0 {
			return itvl.state
		}
	}
	return lossUnknown
}

// CreateLossItvls creates a LossItvls from a pattern like u20d10 (20s up, 10 down)
func CreateLossItvls(pattern string) (LossItvls, error) {
	li := LossItvls{}
	state := lossUnknown
	dur := 0
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case 'u', 'd', 's', 'h':
			if state != lossUnknown {
				if dur == 0 {
					return LossItvls{}, fmt.Errorf("invalid loss pattern %q", pattern)
				}
				li.Itvls = append(li.Itvls, LossItvl{durS: dur, state: state})
			}
			dur = 0
			switch c {
			case 'u':
				state = lossNo
			case 'd':
				state = loss404
			case 's':
				state = lossSlow
			case 'h':
				state = lossHang
			}
		default:
			digit := c - '0'
			if digit > 9 {
				return LossItvls{}, fmt.Errorf("invalid loss pattern %q", pattern)
			}
			dur = dur*10 + int(digit)
		}
	}
	if state != lossUnknown {
		if dur == 0 {
			return LossItvls{}, fmt.Errorf("invalid loss pattern %q", pattern)
		}
		li.Itvls = append(li.Itvls, LossItvl{durS: dur, state: state})
	}
	return li, nil
}

type LossItvl struct {
	durS  int
	state lossState
}

type Query struct {
	raw   string
	parts url.Values
}

func baseURL(nr int) string {
	return fmt.Sprintf("bu%d/", nr)
}

// NewResponseConfig returns a new ResponseConfig with default values.
func NewResponseConfig() *ResponseConfig {
	c := ResponseConfig{
		StartTimeS:                   defaultAvailabilityStartTimeS,
		AvailabilityTimeCompleteFlag: defaultAvailabilityTimeComplete,
		SSRFlag:                      defaultSSRFlag,
		TimeShiftBufferDepthS:        new(defaultTimeShiftBufferDepthS),
		StartNr:                      new(defaultStartNr),
		TimeSubsDurMS:                defaultTimeSubsDurMS,
		TimeSubsSegNr:                true,
	}
	return &c
}

func (rc *ResponseConfig) liveMPDType() liveMPDType {
	switch rc.SegTimelineMode {
	case SegTimelineModeTime, SegTimelineModePattern:
		return timeLineTime
	case SegTimelineModeNr, SegTimelineModeNrPattern:
		return timeLineNumber
	default:
		return segmentNumber
	}
}

// getRepType returns the live representation type depending on MPD and segment name (type).
// Normally follows the MPD type, but for image (thumbnails), always returns segmentNumber.
func (rc *ResponseConfig) getRepType(segName string) liveMPDType {
	if isImage(segName) {
		return segmentNumber
	}
	return rc.liveMPDType()
}

// HasSegmentTimelineTime returns true if any SegmentTimeline mode with time is active.
func (rc *ResponseConfig) HasSegmentTimelineTime() bool {
	return rc.SegTimelineMode != SegTimelineModeNone
}

// getAvailabilityTimeOffset returns the availabilityTimeOffsetS. Note that it can be infinite.
func (rc *ResponseConfig) getAvailabilityTimeOffsetS() float64 {
	return rc.AvailabilityTimeOffsetS
}

// lowLatencyChunked reports whether the segments are offered in chunks before they are
// complete, with @availabilityTimeComplete false and a finite @availabilityTimeOffset
// (chunkdur_ together with ato_), as in the DASH-IF low-latency modes.
func (rc *ResponseConfig) lowLatencyChunked() bool {
	ato := rc.getAvailabilityTimeOffsetS()
	return !rc.AvailabilityTimeCompleteFlag && ato > 0 && !math.IsInf(ato, +1)
}

// addsPeriods reports whether an option adds Periods to the MPD as time goes on.
func (rc *ResponseConfig) addsPeriods() bool {
	return rc.PeriodsPerHour != nil || rc.XlinkPeriodsPerHour != nil ||
		rc.EtpPeriodsPerHour != nil || rc.InsertAdFlag
}

// getStartNr for MPD. Default value if not set is 1.
func (rc *ResponseConfig) getStartNr() uint32 {
	// Default startNr is 1 according to spec, but can be overridden by actual value set in cfg.
	if rc.StartNr != nil {
		return *rc.StartNr
	}
	return 1
}

// processURLCfg returns all information that can be extracted from url
func processURLCfg(confURL string, nowMS int) (*ResponseConfig, error) {
	// Mimics configprocessor.process_url

	cfgURL, err := url.QueryUnescape(confURL)
	if err != nil {
		return nil, fmt.Errorf("url.QueryUnescape: %w", err)
	}
	urlParts := strings.Split(cfgURL, "/")
	cfg := NewResponseConfig()
	cfg.URLParts = urlParts
	sc := strConvAccErr{}
	contentStartIdx := -1
	skipStart := 2
cfgLoop:
	for i, part := range urlParts {
		if i < skipStart {
			continue // Skip "" and "livesim"
		}
		key, val, ok := strings.Cut(part, "_")
		if !ok {
			contentStartIdx = i
			break cfgLoop
		}
		switch key {
		case "start", "ast":
			cfg.StartTimeS = sc.Atoi(key, val)
		case "stop":
			cfg.StopTimeS = sc.AtoiPtr(key, val)
		case "startrel":
			cfg.StartTimeS = sc.Atoi(key, val) + ms2S(nowMS)
			cfg.AddLocationFlag = true
		case "stoprel":
			cfg.StopTimeS = sc.AtoiPtr(key, val)
			*cfg.StopTimeS += ms2S(nowMS)
			cfg.AddLocationFlag = true
		case "dur": // Adds a presentation duration for multiple periods
			cfg.PeriodDurations = append(cfg.PeriodDurations, sc.Atoi(key, val))
		case "timeoffset": //Time offset in seconds versus NTP
			cfg.TimeOffsetS = sc.Atof(key, val)
		case "init": // Make the init segment available earlier
			cfg.InitSegAvailOffsetS = sc.AtoiPtr(key, val)
		case "tsbd": // Timeshift Buffer Depth
			cfg.TimeShiftBufferDepthS = sc.AtoiPtr(key, val)
		case "mup": //minimum update period (in s)
			cfg.MinimumUpdatePeriodS = sc.AtoiPtr(key, val)
		case "modulo": // Make a number of time-limited sessions every hour
			return nil, fmt.Errorf("option %q not implemented", key)
		case "tfdt": // Use 32-bit tfdt (which means that AST must be more recent as well)
			cfg.Tfdt32Flag = true
		case "cont": // Continuous update of MPD AST and segNr
			cfg.ContUpdateFlag = true
		case "periods": // Make n periods per hour
			cfg.PeriodsPerHour = sc.AtoiPtr(key, val)
		case "xlink": // Make periods access via xlink
			// cfg.XlinkPeriodsPerHour = sc.AtoiPtr(key, val)
			cfg.XlinkPeriods = true
		case "etp": // Early terminated periods per hour
			cfg.EtpPeriodsPerHour = sc.AtoiPtr(key, val)
		case "etpDuration": // Add a presentation duration for multiple periods
			cfg.EtpDuration = sc.AtoiPtr(key, val)
		case "insertad": // insert an ad via xlink
			cfg.InsertAdFlag = true
		case "continuous": // Only valid when periods_per_hour is set
			cfg.ContMultiPeriodFlag = true
		case "segtimeline":
			if cfg.SegTimelineMode != SegTimelineModeNone {
				return nil, fmt.Errorf("SegmentTimeline mode already set to %q", cfg.SegTimelineMode)
			}
			if val == "pattern" {
				cfg.SegTimelineMode = SegTimelineModePattern
			} else {
				cfg.SegTimelineMode = SegTimelineModeTime
			}
		case "segtimelinenr":
			if cfg.SegTimelineMode != SegTimelineModeNone {
				return nil, fmt.Errorf("SegmentTimeline mode already set to %q", cfg.SegTimelineMode)
			}
			if val == "pattern" {
				cfg.SegTimelineMode = SegTimelineModeNrPattern
			} else {
				cfg.SegTimelineMode = SegTimelineModeNr
			}
		case "peroff": // Set the period offset
			cfg.PeriodOffset = sc.AtoiPtr(key, val)
		case "scte35": // SCTE-35 ad-avail signaling: 1|2|3, or <off>:<dur>[,...][;k=v...]
			cfg.SCTE35 = sc.ParseSCTE35Config(key, val)
		case "utc": // Get hyphen-separated list of utc-timing methods and make into list
			cfg.UTCTimingMethods = sc.SplitUTCTimings(key, val)
		case "snr": // Segment startNumber. -1 means default implicit number which ==  1
			if val == "-1" {
				cfg.StartNr = nil
			} else {
				cfg.StartNr = sc.AtoiUint32Ptr(key, val)
			}
		case "ato": // availabilityTimeOffset
			cfg.AvailabilityTimeOffsetS = sc.AtofInf(key, val)
		case "ltgt": // latencyTargetMS
			cfg.LatencyTargetMS = sc.AtoiUint32Ptr(key, val)
		case "spd": // suggestedPresentationDelay
			cfg.SuggestedPresentationDelayS = sc.AtoiPtr(key, val)
		case "sidx": // Insert sidx in each segment
			cfg.SidxFlag = true
		case "segtimelineloss": // Segment timeline loss case
			cfg.SegTimelineLossFlag = true
		case "chunkdur": // chunk duration in seconds
			cfg.ChunkDurS = sc.AtofPosPtr(key, val)
			cfg.AvailabilityTimeCompleteFlag = false
		case "timesubsstpp": // comma-separated list of languages
			cfg.TimeSubsStpp = strings.Split(val, ",")
		case "timesubswvtt": // comma-separated list of languages
			cfg.TimeSubsWvtt = strings.Split(val, ",")
		case "timesubsstpc": // experimental paint-model TTML: <langs>[;nochange=0|1][;body=0|1]
			cfg.TimeSubsStpc = sc.ParseTimeSubsPaintConfig(key, "stpc", val)
		case "timesubswvtc": // experimental paint-model WebVTT: <langs>[;nochange=0|1]
			cfg.TimeSubsWvtc = sc.ParseTimeSubsPaintConfig(key, "wvtc", val)
		case "timesubsdur": // duration in milliseconds
			cfg.TimeSubsDurMS = sc.Atoi(key, val)
		case "timesubssegnr": // include the segment number in the cue text (0 or 1)
			cfg.TimeSubsSegNr = sc.Atoi(key, val) != 0
		case "timesubsreg": // region (0 or 1)
			cfg.TimeSubsRegion = sc.Atoi(key, val)
		case "timecc608": // in-band CTA-608 captions: <channel>-<lang> (e.g. CC1-eng)
			cfg.CC608 = sc.ParseCC608Config(key, val)
		case "inbandps": // in-band parameter sets: avc1 and hvc1 video as avc3 and hev1
			switch val {
			case "1":
				cfg.InbandPS = true
			case "0":
			default:
				sc.err = fmt.Errorf("inbandps: value %q is not 0 or 1", val)
			}
		case "c2pa": // C2PA live media signing: vsi (Verifiable Segment Info) or seg (per-segment manifests)
			switch val {
			case "vsi":
				cfg.C2PAVSI = true
			case "seg":
				cfg.C2PASeg = true
			default:
				sc.err = fmt.Errorf("c2pa: unknown method %q (supported: vsi, seg)", val)
			}
		case "c2paalg": // signing algorithm of c2pa_seg
			if !slices.Contains(c2paSegAlgs, val) {
				sc.err = fmt.Errorf("c2paalg: unknown algorithm %q (supported: %s)", val, strings.Join(c2paSegAlgs, ", "))
			}
			cfg.C2PAAlg = val
		case "statuscode":
			cfg.SegStatusCodes = sc.ParseSegStatusCodes(key, val)
		case "traffic":
			cfg.Traffic = sc.ParseLossItvls(key, val)
		case "drm":
			cfg.DRM = val
		case "eccp":
			cfg.DRM = "eccp-" + val
		case "patch":
			ttl := sc.Atoi(key, val)
			if ttl > 0 {
				cfg.PatchTTL = ttl
			}
		case "annexI":
			cfg.Query = sc.ParseQuery(key, val)
		case "ssras":
			cfg.SSRAS = val
			cfg.SSRFlag = true
		case "chunkdurssr":
			cfg.ChunkDurSSR = val
		case "sgai": // Ed.6 Alternative-MPD Replace ad breaks: <off>:<dur>[,...][;k=v...]
			cfg.SGAI = sc.ParseSGAIConfig(key, val)
		case "svta": // SVTA2053 ad creative signaling: <off>:<dur>[,...][;k=v...]
			cfg.SVTA = sc.ParseSVTAConfig(key, val)
		case "steer": // DASH Content Steering: <loc1>,<loc2>[,...][;ttl=s;mode=rotate|trigger;qbs=0|1;default=loc]
			cfg.Steer = sc.ParseSteeringConfig(key, val)
		case "cdn": // service location of a steered segment request (set in generated BaseURLs)
			cfg.SteerLocation = val
		case "sid": // content-steering session id (set in generated BaseURLs)
			cfg.SteerSessionID = val
		case "csid": // content-steering group id (author-set on the stream URL, shared steering decision)
			if !isValidServiceLocation(val) {
				sc.err = fmt.Errorf("csid %q: must be non-empty and use only [A-Za-z0-9._-]", val)
			}
			cfg.SteerCSID = val
		default:
			contentStartIdx = i
			break cfgLoop
		}
	}
	if sc.err != nil {
		return nil, sc.err
	}
	if contentStartIdx == -1 {
		return nil, fmt.Errorf("no content part")
	}

	err = verifyAndFillConfig(cfg, nowMS)
	if err != nil {
		return cfg, fmt.Errorf("url config: %w", err)
	}
	cfg.URLContentIdx = contentStartIdx
	return cfg, nil
}

func verifyAndFillConfig(cfg *ResponseConfig, nowMS int) error {
	if nowMS < 0 {
		return fmt.Errorf("nowMS must be >= 0")
	}
	if cfg.TimeSubsRegion < 0 || cfg.TimeSubsRegion > 1 {
		return fmt.Errorf("timesubsreg number must be 0 or 1")
	}
	if cfg.MinimumUpdatePeriodS != nil && *cfg.MinimumUpdatePeriodS <= 0 {
		return fmt.Errorf("minimumUpdatePeriod must be > 0")
	}
	if cfg.getAvailabilityTimeOffsetS() > 0 && cfg.LatencyTargetMS == nil {
		cfg.LatencyTargetMS = new(defaultLatencyTargetMS)
	}
	if cfg.TimeShiftBufferDepthS != nil {
		tsbd := *cfg.TimeShiftBufferDepthS
		if tsbd < 0 || tsbd > MAX_TIME_SHIFT_BUFFER_DEPTH_S {
			return fmt.Errorf("timeShiftBufferDepth %ds is not less than %ds", tsbd, MAX_TIME_SHIFT_BUFFER_DEPTH_S)
		}
		if cfg.SGAI != nil && tsbd > sgaiMaxTimeShiftBufferDepthS {
			cfg.TimeShiftBufferDepthS = new(sgaiMaxTimeShiftBufferDepthS)
		}
	}
	if cfg.ContMultiPeriodFlag && cfg.PeriodsPerHour == nil {
		return fmt.Errorf("period continuity set, but not multiple periods per hour")
	}
	// We do not check here that the drm is one that has been configured,
	// since pre-encrypted content will influence what is valid.

	if cfg.CC608 != nil && cfg.DRM != "" {
		// SEI must be spliced into the clear elementary stream, so in-band CTA-608
		// injection is incompatible with on-the-fly encryption. Pre-encrypted assets
		// are rejected later, at serve time, when the representation is known.
		return fmt.Errorf("timecc608 cannot be combined with drm (SEI must be added in the clear)")
	}

	if err := verifyC2PAConfig(cfg); err != nil {
		return err
	}

	if cfg.ChunkDurSSR != "" && cfg.SSRAS == "" {
		return fmt.Errorf("chunkDurSSR requires ssrAS to be configured")
	}
	if err := verifySSRConfig(cfg); err != nil {
		return err
	}
	if err := verifyAdSignaling(cfg); err != nil {
		return err
	}
	if cfg.Steer != nil {
		if len(cfg.Steer.CDNs) < 2 {
			return fmt.Errorf("steer needs at least two service locations")
		}
		// Content Steering owns BaseURL generation; the traffic feature also adds BaseURLs.
		if len(cfg.Traffic) > 0 {
			return fmt.Errorf("steer cannot be combined with traffic (both generate BaseURLs)")
		}
	}
	return nil
}

// verifySSRConfig checks that each low-delay AdaptationSet of ssras_ has a chunk duration in
// chunkdurssr_, since its Partial Segments cannot be made without one.
func verifySSRConfig(cfg *ResponseConfig) error {
	nextMap, _, err := parseSSRAS(cfg.SSRAS)
	if err != nil {
		return fmt.Errorf("ssras: %w", err)
	}
	chunkDurs, err := parseChunkDurSSR(cfg.ChunkDurSSR)
	if err != nil {
		return fmt.Errorf("chunkdurssr: %w", err)
	}
	for _, asID := range slices.Sorted(maps.Keys(nextMap)) {
		if _, ok := chunkDurs[asID]; !ok {
			return fmt.Errorf("ssras_ needs a chunkdurssr_ entry for the low-delay AdaptationSet %d", asID)
		}
	}
	return nil
}

func (c *ResponseConfig) URLContentPart() string {
	return strings.Join(c.URLParts[c.URLContentIdx:], "/")
}

// fullHost returns scheme://host for use in MPD elements.
//
// Precedence:
//  1. cfgHost (operator override, expected to already include scheme).
//  2. X-Forwarded-Proto header (set by a fronting proxy), if it carries
//     a recognized scheme.
//  3. r.TLS — https when the connection itself is TLS, otherwise http.
func fullHost(cfgHost string, r *http.Request) string {
	if cfgHost != "" {
		return cfgHost
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
		// Some proxies send a comma-separated list; take the first entry.
		if idx := strings.IndexByte(xfp, ','); idx >= 0 {
			xfp = strings.TrimSpace(xfp[:idx])
		}
		switch strings.ToLower(xfp) {
		case "http", "https":
			scheme = strings.ToLower(xfp)
		}
	}
	return fmt.Sprintf("%s://%s", scheme, r.Host)
}

// SetHost sets scheme://host to non-trivial cfgValue or tries to detect from request.
func (c *ResponseConfig) SetHost(cfgValue string, r *http.Request) {
	c.Host = fullHost(cfgValue, r)
}

func ms2S(ms int) int {
	return int(math.Round(float64(ms) * 0.001))
}
