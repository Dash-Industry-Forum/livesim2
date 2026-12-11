// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/a-h/templ"
)

// urlGenHandlerFunc returns page for generating URLs
func (s *Server) urlGenHandlerFunc(w http.ResponseWriter, r *http.Request) {
	assets := make([]*asset, 0, len(s.assetMgr.assets))
	for _, a := range s.assetMgr.assets {
		// The SGAI ad creatives are VoD assets too, but they are pod material for the
		// /sgai/ads.mpd decisioning — not looping live content to generate URLs for.
		if a.AssetPath == sgaiAdsBaseDir || strings.HasPrefix(a.AssetPath, sgaiAdsBaseDir+"/") {
			continue
		}
		assets = append(assets, a)
	}
	sort.Slice(assets, func(i, j int) bool {
		return assets[i].AssetPath < assets[j].AssetPath
	})
	fh := fullHost(s.Cfg.Host, r)
	playURL, err := createPlayURL(fh, s.Cfg.PlayURL)
	if err != nil {
		slog.Error("cannot create playurl", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	aInfo := assetsInfo{
		Host:     fh,
		PlayURL:  playURL,
		Assets:   make([]*assetInfo, 0, len(assets)),
		C2PA:     s.Cfg.C2PA,
		SgaiDemo: s.Cfg.SgaiDemoDir != "",
		C2PADemo: s.Cfg.C2PADemoDir != "",
	}
	for _, asset := range assets {
		mpds := make([]mpdInfo, 0, len(asset.MPDs))
		for _, mpd := range asset.MPDs {
			if asset.mpdNotLive[mpd.Name] != "" {
				continue // The URLs are for live streams
			}
			mpds = append(mpds, mpdInfo{
				Path:         mpd.Name,
				Desc:         mpd.Title,
				Dur:          mpd.Dur,
				NotLoopable:  asset.notLoopable(mpd.Name),
				RepConflicts: asset.repConflicts(mpd.Name),
			})
		}
		sort.Slice(mpds, func(i, j int) bool {
			return mpds[i].Path < mpds[j].Path
		})
		assetInfo := assetInfo{
			Path:         asset.AssetPath,
			LoopDurMS:    asset.LoopDurMS,
			MPDs:         mpds,
			PreEncrypted: asset.refRep.PreEncrypted,
		}
		aInfo.Assets = append(aInfo.Assets, &assetInfo)
	}
	w.Header().Set("Content-Type", "text/html")

	var data urlGenData
	var comp templ.Component
	switch r.URL.Path {
	case "/urlgen/mpds":
		// Changing the asset updates two regions of the page from a single response: the MPD
		// <select> (the primary hx-target) and the DRM options (an out-of-band swap into #drms).
		// The DRM choices are asset-dependent: a pre-encrypted asset offers no DRM choice at all.
		// See the assetOpts component in urlgen.templ.
		asset := r.URL.Query().Get("asset")
		for _, a := range aInfo.Assets {
			if a.Path == asset {
				data.MPDs = mpdsFromAssetInfo(a)
				data.MPDs[0].Selected = true
				data.DRMs = drmsFromAssetInfo(a, s.Cfg.DrmCfg, "")
			}
		}
		comp = assetOpts(data)
	case "/urlgen/create":
		data = createURL(r, aInfo, s.Cfg.DrmCfg)
		comp = urlgenPage(data)
	default:
		data, err = s.createInitData(aInfo)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		comp = urlgenPage(data)
	}
	// Render the component and handle errors
	if err := comp.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func mpdsFromAssetInfo(a *assetInfo) []nameWithSelect {
	mpds := make([]nameWithSelect, len(a.MPDs))
	for i, mpd := range a.MPDs {
		var notes []string
		if mpd.NotLoopable != "" {
			notes = append(notes, "not loopable")
		}
		if mpd.RepConflicts != "" {
			notes = append(notes, "conflicting Representations")
		}
		mpds[i] = nameWithSelect{Name: mpd.Path, Desc: strings.Join(notes, ", ")}
	}
	return mpds
}

func drmsFromAssetInfo(a *assetInfo, drmCfg *drm.DrmConfig, selected string) []nameWithSelect {
	if drmCfg == nil {
		return nil
	}
	drmPkgs := drmCfg.Packages
	if a != nil && a.PreEncrypted {
		return []nameWithSelect{{Name: "None", Selected: true, Disabled: true,
			Desc: fmt.Sprintf("No DRM choice available because asset %q is pre-encrypted", a.Path)}}
	}
	drms := make([]nameWithSelect, 0, 3+len(drmPkgs))
	drms = append(drms, nameWithSelect{Name: "None", Desc: "No DRM", Selected: selected == ""})
	drms = append(drms, nameWithSelect{Name: "eccp-cbcs", Desc: "ECCP with cbcs encryption", Selected: selected == "eccp-cbcs"})
	drms = append(drms, nameWithSelect{Name: "eccp-cenc", Desc: "ECCP with cenc encryption", Selected: selected == "eccp-cenc"})
	for _, pkg := range drmPkgs {
		drms = append(drms, nameWithSelect{Name: pkg.Name, Desc: pkg.Desc, Selected: selected == pkg.Name})
	}
	return drms
}

const (
	defaultTimeSubsDur   = "900"
	defaultTimeSubsReg   = "0"
	defaultTimeSubsSegNr = "1"
)

//nolint:lll
type urlGenData struct {
	PlayURL                     string
	URL                         string
	Host                        string
	Assets                      []assetWithSelect
	MPDs                        []nameWithSelect
	DRMs                        []nameWithSelect
	Stl                         segmentTimelineType
	Tsbd                        int // time-shift buffer depth in seconds
	MinimumUpdatePeriodS        string
	SuggestedPresentationDelayS string
	Ato                         string // availabilityTimeOffset, floating point seconds or "inf"
	ChunkDur                    string // chunk duration (float in seconds)
	LlTarget                    uint32 // low-latency target (in milliseconds)
	SSRASConfig                 string // low delay Adaptation Set configuration (adaptationSetId,ssrValue;...)
	ChunkDurSSR                 string // low delay chunk duration (float in seconds)
	TimeSubsStpp                string // languages for generated subtitles in stpp-format (comma-separated)
	TimeSubsWvtt                string // languages for generated subtitles in wvtt-format (comma-separated)
	TimeSubsStpc                string // languages for experimental paint-model stpc subtitles, plus optional ;params
	TimeSubsWvtc                string // languages for experimental paint-model wvtc subtitles, plus optional ;params
	TimeSubsDur                 string // cue duration of generated subtitles (in milliseconds)
	TimeSubsReg                 string // 0 for bottom and 1 for top
	TimeSubsSegNr               string // 1 to show the segment number in the cue text, 0 to leave it out
	TimeCC608                   string // in-band CTA-608 caption channel and language (e.g. CC1-eng)
	InbandPS                    bool   // in-band parameter sets (avc3/hev1)
	Prft                        bool   // prft box in front of segments and chunks
	C2PA                        string // C2PA signing method of the c2pa_ option, "" for none
	C2PAAvailable               bool   // the server runs with --c2pa, so the C2PA settings are shown
	C2PAMethods                 []nameWithSelect
	C2PAAlg                     string // signing algorithm of c2pa_seg (c2paalg_), "" for the default
	C2PAAlgs                    []nameWithSelect
	SgaiDemoAvailable           bool   // the server serves the SGAI demo page, so the SGAI section links to it
	C2PADemoAvailable           bool   // the server serves the C2PA demo page, so the C2PA section links to it
	Drm                         string // empty means no DRM setup
	UTCTiming                   string
	Periods                     string   // number of periods per hour (1-60)
	Continuous                  bool     // period continuity signaling
	XlinkPeriods                bool     // XLink periods signaling
	StartNR                     string   // startNumber (default=0) -1 translates to no value in MPD (fallback to default = 1)
	Start                       string   // sets timeline start (and availabilityStartTime) relative to Epoch (in seconds)
	Stop                        string   // sets stop-time for time-limited event (in seconds)
	StartRel                    string   // sets timeline start (and availabilityStartTime) relative to now (in seconds). Normally negative value.
	StopRel                     string   // sets stop-time for time-limited event relative to now (in seconds)
	Scte35Var                   string   // SCTE-35 insertion variant
	PatchTTL                    string   // MPD Patch TTL  inv value in seconds (> 0 to be valid))
	StatusCodes                 string   // comma-separated list of response code patterns to return
	AnnexI                      string   // comma-separated list of Annex I parameters as key=value pairs
	Traffic                     string   // comma-separated list of up/down/slow/hang intervals for one or more BaseURLs in MPD
	Sgai                        string   // SGAI (Ed.6 Alternative-MPD Replace) ad-break schedule and options
	Svta                        string   // SVTA2053 ad-creative-signaling ad-break schedule and options
	SgaiSessionID               string   // SGAI personalization session id (added as MPD-URL query parameter)
	SgaiInterests               string   // SGAI comma-separated interest tags (added as MPD-URL query parameter)
	Steer                       string   // Content Steering service locations and options (steer_ option value)
	SteerCSID                   string   // Content Steering group id (csid_ path token, shared decision for a group)
	SteerSessionID              string   // Content Steering session id (added as MPD-URL query parameter)
	Errors                      []string // error messages to display due to bad configuration
}

var initData urlGenData

func init() {
	initData.Assets = []assetWithSelect{
		{AssetPath: "Choose an asset...", MPDs: []nameWithSelect{{Name: "Choose an asset first"}}},
	}
	initData.Stl = Number
	initData.Tsbd = defaultTimeShiftBufferDepthS
	initData.LlTarget = defaultLatencyTargetMS
	initData.TimeSubsDur = defaultTimeSubsDur
	initData.TimeSubsReg = defaultTimeSubsReg
	initData.TimeSubsSegNr = defaultTimeSubsSegNr
}

type assetWithSelect struct {
	AssetPath string
	Selected  bool
	MPDs      []nameWithSelect
}

type nameWithSelect struct {
	Name     string
	Desc     string
	Selected bool
	Disabled bool // render the option as disabled (e.g. DRM choices for a pre-encrypted asset)
}

type segmentTimelineType string

const (
	Number                segmentTimelineType = "nr"
	TimelineTime          segmentTimelineType = "tlt"
	TimelineNumber        segmentTimelineType = "tlnr"
	TimelineTimePattern   segmentTimelineType = "tltp"
	TimelineNumberPattern segmentTimelineType = "tlnrp"
)

func (s *Server) createInitData(aInfo assetsInfo) (data urlGenData, err error) {
	data = initData
	data.Assets = make([]assetWithSelect, 0, len(aInfo.Assets)+1)
	data.MPDs = nil
	data.Assets = append(data.Assets, assetWithSelect{
		AssetPath: "Choose an asset...", Selected: true,
		MPDs: []nameWithSelect{{Name: "Choose an asset first"}},
	})
	for i := range aInfo.Assets {
		data.Assets = append(data.Assets, assetWithSelect{AssetPath: aInfo.Assets[i].Path})
	}
	data.Host = aInfo.Host
	data.DRMs = drmsFromAssetInfo(nil, s.Cfg.DrmCfg, "")
	data.C2PAAvailable = aInfo.C2PA
	data.C2PAMethods = c2paMethodsWithSelect("")
	data.C2PAAlgs = c2paAlgsWithSelect("")
	data.SgaiDemoAvailable = aInfo.SgaiDemo
	data.C2PADemoAvailable = aInfo.C2PADemo
	return data, nil
}

// c2paMethods are the signing methods of the c2pa_ URL option, as configurl.go parses them.
var c2paMethods = []nameWithSelect{
	{Name: "vsi", Desc: "VSI: a C2PA manifest in each init segment and a Verifiable Segment Info emsg in each media segment"},
	{Name: "seg", Desc: "Per-segment: a C2PA manifest in each init and media segment, chained by manifest ID"},
}

// c2paAlgs are the signing algorithms of the c2paalg_ URL option, the default first.
var c2paAlgs = []nameWithSelect{
	{Name: "", Desc: "Ed25519 (default)"},
	{Name: "es256", Desc: "ES256: ECDSA with P-256"},
	{Name: "ps256", Desc: "PS256: RSASSA-PSS with a 2048-bit key"},
}

// c2paAlgsWithSelect returns the choices of the C2PA algorithm select, with selected marked.
func c2paAlgsWithSelect(selected string) []nameWithSelect {
	algs := make([]nameWithSelect, 0, len(c2paAlgs))
	for _, a := range c2paAlgs {
		a.Selected = a.Name == selected
		algs = append(algs, a)
	}
	return algs
}

// checkURLGenC2PA checks the C2PA method of d against the server and the other settings of d,
// with the rules that a URL is checked with (verifyC2PAConfig).
func checkURLGenC2PA(d *urlGenData, available, chunked bool, drm string) error {
	switch {
	case !available:
		return errors.New("c2pa needs a server started with --c2pa")
	case !slices.ContainsFunc(c2paMethods, func(m nameWithSelect) bool { return m.Name == d.C2PA }):
		return fmt.Errorf("c2pa: unknown method %q", d.C2PA)
	case d.C2PAAlg != "" && !slices.Contains(c2paSegAlgs, d.C2PAAlg):
		return fmt.Errorf("c2paalg: unknown algorithm %q", d.C2PAAlg)
	}
	cfg := &ResponseConfig{
		C2PAVSI:  d.C2PA == "vsi",
		C2PASeg:  d.C2PA == "seg",
		C2PAAlg:  d.C2PAAlg,
		InbandPS: d.InbandPS,
		SSRFlag:  d.SSRASConfig != "",
	}
	if chunked {
		cfg.ChunkDurS = new(0.0)
	}
	if drm != "" && drm != "None" {
		cfg.DRM = drm
	}
	if d.TimeSubsStpp != "" {
		cfg.TimeSubsStpp = strings.Split(d.TimeSubsStpp, ",")
	}
	if d.TimeSubsWvtt != "" {
		cfg.TimeSubsWvtt = strings.Split(d.TimeSubsWvtt, ",")
	}
	if d.TimeSubsStpc != "" {
		cfg.TimeSubsStpc = &TimeSubsPaintConfig{}
	}
	if d.TimeSubsWvtc != "" {
		cfg.TimeSubsWvtc = &TimeSubsPaintConfig{}
	}
	return verifyC2PAConfig(cfg)
}

// c2paMethodsWithSelect returns the choices of the C2PA select, None first, with selected marked.
func c2paMethodsWithSelect(selected string) []nameWithSelect {
	methods := []nameWithSelect{{Name: "", Desc: "None", Selected: selected == ""}}
	for _, m := range c2paMethods {
		m.Selected = m.Name == selected
		methods = append(methods, m)
	}
	return methods
}

// createURL creates a URL from the request parameters. Errors are returned in ErrorMsg field.
func createURL(r *http.Request, aInfo assetsInfo, drmCfg *drm.DrmConfig) urlGenData {
	q := r.URL.Query()
	var sb strings.Builder // Used to build URL
	asset := q.Get("asset")
	mpd := q.Get("mpd")
	// fmt.Println("create", asset, mpd)
	data := initData
	data.Assets = make([]assetWithSelect, 0, len(aInfo.Assets))
	data.MPDs = nil
	var aI *assetInfo
	for i := range aInfo.Assets {
		a := assetWithSelect{AssetPath: aInfo.Assets[i].Path}
		if a.AssetPath == asset {
			a.Selected = true
			aI = aInfo.Assets[i]
			data.MPDs = make([]nameWithSelect, 0, len(a.MPDs)+1)
			for j := range aInfo.Assets[i].MPDs {
				name := aInfo.Assets[i].MPDs[j].Path
				selected := name == mpd
				data.MPDs = append(data.MPDs, nameWithSelect{Name: name, Selected: selected})
			}
		}
		data.Assets = append(data.Assets, a)
	}
	sb.WriteString(aInfo.Host)
	sb.WriteString("/livesim2/")
	stl := segmentTimelineType(q.Get("stl"))
	switch stl {
	case Number:
		data.Stl = Number
	case TimelineTime:
		data.Stl = TimelineTime
		sb.WriteString("segtimeline_1/")
	case TimelineNumber:
		data.Stl = TimelineNumber
		sb.WriteString("segtimelinenr_1/")
	case TimelineTimePattern:
		data.Stl = TimelineTimePattern
		sb.WriteString("segtimeline_pattern/")
	case TimelineNumberPattern:
		data.Stl = TimelineNumberPattern
		sb.WriteString("segtimelinenr_pattern/")
	default:
		fmt.Printf("Bad stl: %s\n", stl)
	}
	tsbd := q.Get("tsbd")
	if tsbd != "" {
		t, err := strconv.Atoi(tsbd)
		if err != nil {
			panic("bad tsbd")
		}
		if t != defaultTimeShiftBufferDepthS {
			data.Tsbd = t
			fmt.Fprintf(&sb, "tsbd_%d/", t)
		}
	}
	ato := q.Get("ato")
	if ato != "" {
		data.Ato = ato
		fmt.Fprintf(&sb, "ato_%s/", ato)
	}
	mup := q.Get("mup")
	if mup != "" {
		data.MinimumUpdatePeriodS = mup
		fmt.Fprintf(&sb, "mup_%s/", mup)
	}
	spd := q.Get("spd")
	if spd != "" {
		data.SuggestedPresentationDelayS = spd
		fmt.Fprintf(&sb, "spd_%s/", spd)
	}
	startNR := q.Get("snr")
	if startNR != "" {
		data.StartNR = startNR
		fmt.Fprintf(&sb, "snr_%s/", startNR)
	}
	utc := q.Get("utc")
	if utc != "" {
		data.UTCTiming = utc
		fmt.Fprintf(&sb, "utc_%s/", utc)
	}
	periods := q.Get("periods")
	if periods != "" {
		data.Periods = periods
		fmt.Fprintf(&sb, "periods_%s/", periods)
	}
	continuous := q.Get("continuous")
	if continuous != "" {
		data.Continuous = true
		sb.WriteString("continuous_1/")
	}
	xlink := q.Get("xlink")
	if xlink != "" {
		data.XlinkPeriods = true
		sb.WriteString("xlink_1/")
	}
	chunkDur := q.Get("chunkdur")
	if chunkDur != "" {
		data.ChunkDur = chunkDur
		fmt.Fprintf(&sb, "chunkdur_%s/", chunkDur)
	}
	if llTarget := q.Get("ltgt"); llTarget != "" {
		lt, err := parseUint32(llTarget)
		if err != nil {
			panic("bad ltgt")
		}
		if lt != defaultLatencyTargetMS {
			data.LlTarget = lt
			fmt.Fprintf(&sb, "ltgt_%d/", lt)
		}
	}
	if ptl := q.Get("patch-ttl"); ptl != "" {
		patchTTL, err := strconv.Atoi(ptl)
		if err != nil {
			panic("bad patch-ttl")
		}
		if patchTTL > 0 {
			data.PatchTTL = ptl
			fmt.Fprintf(&sb, "patch_%s/", ptl)
		}
	}
	start := q.Get("start")
	if start != "" {
		data.Start = start
		fmt.Fprintf(&sb, "start_%s/", start)
	}
	stop := q.Get("stop")
	if stop != "" {
		data.Stop = stop
		fmt.Fprintf(&sb, "stop_%s/", stop)
	}
	startRel := q.Get("startrel")
	if startRel != "" {
		data.StartRel = startRel
		fmt.Fprintf(&sb, "startrel_%s/", startRel)
	}
	stopRel := q.Get("stoprel")
	if stopRel != "" {
		data.StopRel = stopRel
		fmt.Fprintf(&sb, "stoprel_%s/", stopRel)
	}
	timeSubsStpp := q.Get("timesubsstpp")
	if timeSubsStpp != "" {
		data.TimeSubsStpp = timeSubsStpp
		fmt.Fprintf(&sb, "timesubsstpp_%s/", timeSubsStpp)
	}
	timeSubsWvtt := q.Get("timesubswvtt")
	if timeSubsWvtt != "" {
		data.TimeSubsWvtt = timeSubsWvtt
		fmt.Fprintf(&sb, "timesubswvtt_%s/", timeSubsWvtt)
	}
	timeSubsStpc := q.Get("timesubsstpc")
	if timeSubsStpc != "" {
		data.TimeSubsStpc = timeSubsStpc
		fmt.Fprintf(&sb, "timesubsstpc_%s/", timeSubsStpc)
	}
	timeSubsWvtc := q.Get("timesubswvtc")
	if timeSubsWvtc != "" {
		data.TimeSubsWvtc = timeSubsWvtc
		fmt.Fprintf(&sb, "timesubswvtc_%s/", timeSubsWvtc)
	}
	timeSubsDur := q.Get("timesubsdur")
	if timeSubsDur != "" && timeSubsDur != defaultTimeSubsDur {
		data.TimeSubsDur = timeSubsDur
		fmt.Fprintf(&sb, "timesubsdur_%s/", timeSubsDur)
	}
	timeSubsReg := q.Get("timesubsreg")
	if timeSubsReg != "" && timeSubsReg != defaultTimeSubsReg {
		data.TimeSubsReg = timeSubsReg
		fmt.Fprintf(&sb, "timesubsreg_%s/", timeSubsReg)
	}
	timeSubsSegNr := q.Get("timesubssegnr")
	if timeSubsSegNr != "" && timeSubsSegNr != defaultTimeSubsSegNr {
		data.TimeSubsSegNr = timeSubsSegNr
		fmt.Fprintf(&sb, "timesubssegnr_%s/", timeSubsSegNr)
	}
	timeCC608 := q.Get("timecc608")
	if timeCC608 != "" {
		data.TimeCC608 = timeCC608
		if _, err := CreateCC608Config(timeCC608); err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid timecc608: %s", err.Error()))
		} else {
			fmt.Fprintf(&sb, "timecc608_%s/", timeCC608)
		}
	}
	if q.Get("inbandps") != "" {
		data.InbandPS = true
		sb.WriteString("inbandps_1/")
	}
	if q.Get("prft") != "" {
		data.Prft = true
		sb.WriteString("prft_1/")
	}
	drm := q.Get("drm")
	switch drm {
	case "", "None":
		data.Drm = drm
	default:
		fmt.Fprintf(&sb, "drm_%s/", drm)
	}
	data.DRMs = drmsFromAssetInfo(aI, drmCfg, q.Get("drm"))
	scte35 := q.Get("scte35")
	if scte35 != "" {
		data.Scte35Var = scte35
		cfg, err := CreateSCTE35Config(scte35)
		switch {
		case err != nil:
			data.Errors = append(data.Errors, fmt.Sprintf("invalid scte35: %s", err.Error()))
		case periods != "" && cfg.MPDForm != "off":
			// Inband-only signaling survives the period splitting; MPD events do not.
			data.Errors = append(data.Errors, "scte35 with mpd events cannot be combined with periods")
		default:
			fmt.Fprintf(&sb, "scte35_%s/", scte35)
		}
	}
	sgai := q.Get("sgai")
	if sgai != "" {
		data.Sgai = sgai
		if _, err := CreateSGAIConfig(sgai); err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid sgai: %s", err.Error()))
		} else if periods != "" {
			data.Errors = append(data.Errors, "sgai cannot be combined with periods")
		} else {
			fmt.Fprintf(&sb, "sgai_%s/", sgai)
		}
	}
	svta := q.Get("svta")
	if svta != "" {
		data.Svta = svta
		switch {
		case sgai != "":
			data.Errors = append(data.Errors, "svta cannot be combined with sgai")
		case periods != "":
			data.Errors = append(data.Errors, "svta cannot be combined with periods")
		default:
			if _, err := CreateSVTAConfig(svta); err != nil {
				data.Errors = append(data.Errors, fmt.Sprintf("invalid svta: %s", err.Error()))
			} else {
				fmt.Fprintf(&sb, "svta_%s/", svta)
			}
		}
	}
	annexI := q.Get("annexI")
	if annexI != "" {
		data.AnnexI = annexI
		fmt.Fprintf(&sb, "annexI_%s/", annexI)
	}
	statusCodes := q.Get("statuscode")
	if statusCodes != "" {
		sc := newStringConverter()
		_ = sc.ParseSegStatusCodes("statuscode", statusCodes)
		if sc.err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("bad statuscode patterns: %s", sc.err.Error()))
		}
		data.StatusCodes = statusCodes
		fmt.Fprintf(&sb, "statuscode_%s/", statusCodes)
	}
	traffic := q.Get("traffic")
	if traffic != "" {
		_, err := CreateAllLossItvls(traffic)
		if err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("bad traffic pattern: %s", err.Error()))
		}
		data.Traffic = traffic
		fmt.Fprintf(&sb, "traffic_%s/", traffic)
	}
	steerCsid := q.Get("steerCsid")
	if steerCsid != "" {
		if !isValidServiceLocation(steerCsid) {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid steerCsid %q: use only [A-Za-z0-9._-]", steerCsid))
		} else {
			data.SteerCSID = steerCsid
		}
	}
	steer := q.Get("steer")
	if steer != "" {
		data.Steer = steer
		if _, err := CreateSteeringConfig(steer); err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid steer: %s", err.Error()))
		} else if traffic != "" {
			data.Errors = append(data.Errors, "steer cannot be combined with traffic")
		} else {
			// The csid_ group token, if any, precedes the steer_ token so it is carried into the
			// generated BaseURLs and the steering server URL (group = shared steering decision).
			if data.SteerCSID != "" {
				fmt.Fprintf(&sb, "csid_%s/", data.SteerCSID)
			}
			fmt.Fprintf(&sb, "steer_%s/", steer)
		}
	}
	ssrAS := q.Get("ssrAS")
	if ssrAS != "" {
		if err := validateSSRAS(ssrAS); err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid ssrAS: %s", err.Error()))
		} else {
			data.SSRASConfig = ssrAS
			fmt.Fprintf(&sb, "ssras_%s/", ssrAS)
		}
	}
	chunkDurSSR := q.Get("chunkDurSSR")
	if chunkDurSSR != "" {
		if err := validateChunkDurSSR(chunkDurSSR); err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("invalid chunkDurSSR: %s", err.Error()))
		} else {
			data.ChunkDurSSR = chunkDurSSR
			fmt.Fprintf(&sb, "chunkdurssr_%s/", chunkDurSSR)
		}
	}
	if data.SSRASConfig != "" {
		if err := verifySSRConfig(&ResponseConfig{SSRAS: data.SSRASConfig, ChunkDurSSR: data.ChunkDurSSR}); err != nil {
			data.Errors = append(data.Errors, err.Error())
		}
	}

	data.C2PAAvailable = aInfo.C2PA
	data.SgaiDemoAvailable = aInfo.SgaiDemo
	data.C2PADemoAvailable = aInfo.C2PADemo
	c2pa := q.Get("c2pa")
	data.C2PAMethods = c2paMethodsWithSelect(c2pa)
	c2paAlg := ""
	if c2pa == "seg" { // The algorithm select only applies to per-segment manifests
		c2paAlg = q.Get("c2paalg")
	}
	data.C2PAAlgs = c2paAlgsWithSelect(c2paAlg)
	if c2pa != "" {
		data.C2PA = c2pa
		data.C2PAAlg = c2paAlg
		if err := checkURLGenC2PA(&data, aInfo.C2PA, chunkDur != "", drm); err != nil {
			data.Errors = append(data.Errors, err.Error())
		} else {
			fmt.Fprintf(&sb, "c2pa_%s/", c2pa)
			if c2paAlg != "" {
				fmt.Fprintf(&sb, "c2paalg_%s/", c2paAlg)
			}
		}
	}

	fmt.Fprintf(&sb, "%s/%s", asset, mpd)

	if annexI != "" {
		query, err := queryFromAnnexI(annexI)
		if err != nil {
			data.Errors = append(data.Errors, fmt.Sprintf("bad annexI: %s", err.Error()))
		}
		if strings.Contains(sb.String(), "?") {
			sb.WriteString(strings.Replace(query, "?", "&", 1))
		} else {
			sb.WriteString(query)
		}
	}
	// SGAI personalization: sessionId and interests are plain MPD-URL query parameters that
	// are propagated to the ad-decisioning request via Annex I (see addSGAIReplaceEvents).
	// The same sessionId keys the SVTA2053 tracking beacons (see addSVTAAdCreativeEvents).
	if sessionID := q.Get("sgaiSessionId"); sessionID != "" {
		data.SgaiSessionID = sessionID
		appendQueryParam(&sb, "sessionId", sessionID)
	}
	if interests := q.Get("sgaiInterests"); interests != "" {
		data.SgaiInterests = interests
		appendQueryParam(&sb, "interests", interests)
	}
	// Content Steering session id is a plain MPD-URL query parameter (sessionId), baked into the
	// generated BaseURLs and steering server URL. Avoid a duplicate sessionId when SGAI also set it.
	if steerSession := q.Get("steerSessionId"); steerSession != "" {
		data.SteerSessionID = steerSession
		if q.Get("sgaiSessionId") == "" {
			appendQueryParam(&sb, "sessionId", steerSession)
		}
	}
	if len(data.Errors) > 0 {
		data.URL = ""
		data.PlayURL = ""
	} else {
		data.URL = sb.String()
		data.PlayURL = fmt.Sprintf(aInfo.PlayURL, url.QueryEscape(data.URL))
	}
	data.Host = aInfo.Host
	return data
}

// validateSSRAS validates the format adaptationSetId,ssrValue;adaptationSetId,ssrValue;...
// where both adaptationSetId and ssrValue must be integers
func validateSSRAS(config string) error {
	if config == "" {
		return nil
	}

	pairs := strings.SplitSeq(config, ";")
	for pair := range pairs {
		parts := strings.Split(pair, ",")
		if len(parts) != 2 {
			return fmt.Errorf("invalid format in pair '%s': expected 'adaptationSetId,ssrValue'", pair)
		}

		adaptationSetId := strings.TrimSpace(parts[0])
		if id, err := strconv.Atoi(adaptationSetId); err != nil || id < 0 {
			return fmt.Errorf("adaptationSetId '%s' must be a non-negative integer", adaptationSetId)
		}

		ssrValue := strings.TrimSpace(parts[1])
		if _, err := strconv.Atoi(ssrValue); err != nil {
			return fmt.Errorf("ssrValue '%s' must be an integer", ssrValue)
		}
	}
	return nil
}

// validateChunkDurSSR validates the format adaptationSetId,chunkDuration;adaptationSetId,chunkDuration;...
// where adaptationSetId must be an integer and chunkDuration must be a decimal number in seconds (e.g., 1, 0.1)
func validateChunkDurSSR(config string) error {
	if config == "" {
		return nil
	}
	pairs := strings.SplitSeq(config, ";")
	for pair := range pairs {
		parts := strings.Split(pair, ",")
		if len(parts) != 2 {
			return fmt.Errorf("invalid format in pair '%s': expected 'adaptationSetId,chunkDuration'", pair)
		}
		adaptationSetId := strings.TrimSpace(parts[0])
		if id, err := strconv.Atoi(adaptationSetId); err != nil || id < 0 {
			return fmt.Errorf("adaptationSetId '%s' must be a non-negative integer", adaptationSetId)
		}
		chunkDuration := strings.TrimSpace(parts[1])
		if _, err := strconv.ParseFloat(chunkDuration, 64); err != nil {
			return fmt.Errorf("chunkDuration '%s' must be a decimal number in seconds", chunkDuration)
		}
	}
	return nil
}

// appendQueryParam appends key=val to the URL being built, using "?" if no query string
// exists yet and "&" otherwise.
func appendQueryParam(sb *strings.Builder, key, val string) {
	sep := "?"
	if strings.Contains(sb.String(), "?") {
		sep = "&"
	}
	fmt.Fprintf(sb, "%s%s=%s", sep, key, val)
}

func queryFromAnnexI(annexI string) (string, error) {
	var out strings.Builder
	pairs := strings.Split(annexI, ",")
	for i, p := range pairs {
		parts := strings.Split(p, "=")
		if len(parts) != 2 {
			return "", fmt.Errorf("bad key-value pair: %s", p)
		}
		if i == 0 {
			fmt.Fprintf(&out, "?%s=%s", parts[0], parts[1])
		} else {
			fmt.Fprintf(&out, "&%s=%s", parts[0], parts[1])
		}
	}
	return out.String(), nil
}
