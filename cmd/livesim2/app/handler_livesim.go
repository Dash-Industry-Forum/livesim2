// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/Eyevinn/dash-mpd/mpd"
)

type errorWithHttpType struct {
	msg        string
	statusCode int
}

func (e errorWithHttpType) Error() string {
	return e.msg
}

func generateAndLogHttpError(log *slog.Logger, msg string, statusCode int) *errorWithHttpType {
	log.Error(msg)
	return &errorWithHttpType{msg, statusCode}
}

func cfgFromRequest(r *http.Request, log *slog.Logger) (nowMS int, cfg *ResponseConfig, errHT *errorWithHttpType) {
	uPath := r.URL.Path
	u, err := url.Parse(uPath)
	if err != nil {
		return 0, nil, generateAndLogHttpError(log, "URL parsing", http.StatusInternalServerError)
	}

	q := r.URL.Query()
	nowMS, err = getNowMS(q.Get("nowMS"))
	if err != nil {
		return 0, nil, generateAndLogHttpError(log, "bad nowMS query", http.StatusBadRequest)
	}

	nowDate := q.Get("nowDate")
	if nowDate != "" {
		nowMS, err = getMSFromDate(nowDate)
		if err != nil {
			return 0, nil, generateAndLogHttpError(log, "bad nowDate query", http.StatusBadRequest)
		}
	}

	publishTime := q.Get("publishTime")
	if publishTime != "" {
		nowMS, err = getMSFromDate(publishTime)
		if err != nil {
			return 0, nil, generateAndLogHttpError(log, "bad publishTime query", http.StatusBadRequest)
		}
	}

	periodId := q.Get("period")

	cfg, err = processURLCfg(u.String(), nowMS)
	if err != nil {
		msg := fmt.Sprintf("processURL error: %q", err)
		return 0, nil, generateAndLogHttpError(log, msg, http.StatusBadRequest)
	}

	if cfg.TimeOffsetS != nil {
		offsetMS := int(*cfg.TimeOffsetS * 1000)
		nowMS += offsetMS
	}

	if nowMS < cfg.StartTimeS*1000 {
		msg := newErrTooEarly(cfg.StartTimeS*1000 - nowMS).Error()
		return 0, nil, generateAndLogHttpError(log, msg, http.StatusTooEarly)
	}

	if periodId != "" {
		cfg.PeriodId = periodId
	}

	return nowMS, cfg, nil
}

// livesimHandlerFunc handles mpd and segment requests.
// ?nowMS=... can be used to set the current time for testing.
func (s *Server) livesimHandlerFunc(w http.ResponseWriter, r *http.Request) {
	log := logging.SubLoggerWithRequestID(slog.Default(), r)
	nowMS, cfg, errHT := cfgFromRequest(r, log)
	if errHT != nil {
		http.Error(w, errHT.Error(), errHT.statusCode)
		return
	}
	if (cfg.C2PAVSI && s.assetMgr.c2pa == nil) || (cfg.C2PASeg && s.assetMgr.c2paSeg == nil) {
		http.Error(w, errC2PADisabled.Error(), http.StatusBadRequest)
		return
	}

	contentPart := cfg.URLContentPart()
	log.Debug("requested content", "url", contentPart)
	a, ok := s.assetMgr.findAsset(contentPart)
	if !ok {
		msg := fmt.Sprintf("unknown asset %q", contentPart)
		log.Error(msg)
		http.Error(w, msg, http.StatusNotFound)
		return
	}
	cfg.SetHost(s.Cfg.Host, r)
	if cfg.C2PASeg {
		stream, err := s.assetMgr.c2paSeg.stream(cfg, a)
		if err != nil {
			log.Error("c2pa_seg stream", "err", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cfg.c2paStream = stream
	}
	switch filepath.Ext(r.URL.Path) {
	case ".mpd":
		if !checkQuery(cfg.Query, r.URL) {
			if !checkQuery(cfg.Query, r.URL) {
				log.Error("query check mismatch", "cfg", cfg.Query.raw, "url", r.URL.RawQuery)
				http.Error(w, "query check mismatch ", http.StatusBadRequest)
				return
			}
		}
		if cfg.Steer != nil {
			// The session id is client-supplied on the MPD URL (?sessionId=/?sid=); it is baked
			// into the generated per-CDN BaseURLs and the ContentSteering server URL.
			cfg.SteerSessionID = steeringSessionID(r)
		}
		if cfg.SVTA != nil {
			// The same session id is baked into the SVTA2053 tracking URLs (a player fires
			// those verbatim, so nothing can add it later). A query value overrides the sid_
			// path token; without either, the beacons are simply unattributed.
			if sid := steeringSessionID(r); sid != "" {
				cfg.SteerSessionID = sid
			}
		}
		_, mpdName := path.Split(contentPart)
		err := writeLiveMPD(log, w, cfg, s.Cfg.DrmCfg, a, mpdName, nowMS)
		if err != nil {
			if errors.Is(err, errCC608AlreadyCaptioned) || errors.Is(err, errCC608Unsupported) ||
				errors.Is(err, errC2PAUnavailable) || errors.Is(err, errC2PASegEncrypted) ||
				errors.Is(err, errCannotEncrypt) {
				log.Info("liveMPD rejected", "err", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if errors.Is(err, errNotLive) || errors.Is(err, errNotFound) {
				log.Info("liveMPD not found", "err", err)
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			if tooEarly, ok := errors.AsType[errTooEarly](err); ok {
				log.Info("liveMPD too early", "err", err)
				http.Error(w, tooEarly.Error(), http.StatusTooEarly)
				return
			}
			log.Error("liveMPD", "err", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	case ".mp4", ".m4s", ".cmfv", ".cmfa", ".cmft", ".jpg", ".jpeg", ".m4v", ".m4a":
		segmentPart := strings.TrimPrefix(contentPart, a.AssetPath) // includes heading slash
		if cfg.SteerLocation != "" && s.steeringSessions != nil {
			// Segment fetched via a content-steering BaseURL: attribute it to its service
			// location (cdn_ path token) and session (sid_ path token), record the group
			// (csid_ path token) so group membership is known from the first segment, and remember
			// the address + segment last fetched, for the per-endpoint request distribution shown
			// by the API and the status page.
			s.steeringSessions.RecordSegment(cfg.SteerSessionID, cfg.SteerCSID, cfg.SteerLocation, segmentPart)
		}
		if len(cfg.Traffic) > 0 {
			var patternNr int
			patternNr, segmentPart = extractPattern(segmentPart)
			if patternNr >= 0 {
				itvls := cfg.Traffic[patternNr]
				switch itvls.StateAt(nowMS / 1000) {
				case lossNo:
					// Just continue
				case loss404:
					http.Error(w, "Not Found", http.StatusNotFound)
					return
				case lossSlow:
					time.Sleep(lossSlowTime)
				case lossHang:
					// Get the result, but after 10s
					time.Sleep(lossHangTime)
					http.Error(w, "Hang", http.StatusServiceUnavailable)
					return
				default:
					http.Error(w, "strange loss state", http.StatusInternalServerError)
					return
				}
			}
		}
		if cfg.Query != nil && contentTypeFromURL(cfg, a, segmentPart[1:]) == "video" {
			if !checkQuery(cfg.Query, r.URL) {
				log.Error("query check mismatch", "cfg", cfg.Query.raw, "url", r.URL.RawQuery)
				http.Error(w, "query check mismatch ", http.StatusBadRequest)
				return
			}
		}
		code, err := writeSegment(r.Context(), w, log, cfg, s.Cfg.DrmCfg, s.assetMgr.vodFS, a, segmentPart[1:],
			nowMS, s.textTemplates, false /*isLast */)
		if err != nil {
			log.Error("writeSegment", "code", code, "err", err)
			var tooEarly errTooEarly
			switch {
			case errors.Is(err, errNotFound):
				http.Error(w, "Not Found", http.StatusNotFound)
				return
			case errors.Is(err, errCC608AlreadyCaptioned), errors.Is(err, errCC608Unsupported),
				errors.Is(err, errC2PAUnavailable), errors.Is(err, errC2PASegEncrypted):
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			case errors.As(err, &tooEarly):
				http.Error(w, tooEarly.Error(), http.StatusTooEarly)
			case errors.Is(err, errGone):
				http.Error(w, "Gone", http.StatusGone)
			default:
				http.Error(w, "writeSegment", http.StatusInternalServerError)
				return
			}
		}
		if code != 0 {
			log.Debug("special return code", "code", code)
			http.Error(w, "triggered code", code)
			return
		}
	default:
		http.Error(w, "unknown file extension", http.StatusNotFound)
		return
	}
}

func checkQuery(cfgQuery *Query, u *url.URL) bool {
	if cfgQuery == nil {
		return true
	}
	uq := u.Query()
	for key, val := range cfgQuery.parts {
		uVal, ok := uq[key]
		if !ok {
			return false
		}
		if len(val) != len(uVal) {
			return false
		}
		for i := range val {
			if val[i] != uVal[i] {
				return false
			}
		}
	}
	return true
}

// contentTypeFromURL returns the content type of the segment.
// Should work for both init and media segments.
func contentTypeFromURL(cfg *ResponseConfig, a *asset, segmentPart string) string {
	// First check imit for time subs
	_, _, ok, err := matchTimeSubsInitLang(cfg, segmentPart)
	if ok && err == nil {
		return "subtitle"
	}
	// Next match against init segments
	for _, rep := range a.Reps {
		if segmentPart == rep.InitURI {
			return rep.ContentType
		}
	}
	// Finally match against media segments
	rep, _, err := findRepAndSegmentID(a, segmentPart)
	if err != nil {
		return "unknown"
	}
	return rep.ContentType
}

// getNowMS returns value from query or local clock.
func getNowMS(nowMSValue string) (nowMS int, err error) {
	if nowMSValue != "" {
		return strconv.Atoi(nowMSValue)
	}
	return int(time.Now().UnixMilli()), nil
}

// getMSFromDate returns a nowMS value based on date (+1ms).
// The extra millisecond is there to ensure that the corresponding manifest
// can be generated
func getMSFromDate(publishTimeValue string) (nowMS int, err error) {
	t, err := time.Parse(time.RFC3339, publishTimeValue)
	if err != nil {
		return -1, err
	}
	return int(t.UnixMilli()) + 1, nil
}

// extractPattern extracts the pattern number and return a modified segmentPart.
func extractPattern(segmentPart string) (int, string) {
	parts := strings.Split(segmentPart, "/")
	pPart := parts[1]
	if !strings.HasPrefix(pPart, baseURLPrefix) {
		return -1, segmentPart
	}
	nr, err := strconv.Atoi(pPart[len(baseURLPrefix):])
	if err != nil {
		return -1, segmentPart
	}
	// Remove the base URL part, but leave an empty string at start.
	parts = parts[1:]
	parts[0] = ""
	return nr, strings.Join(parts, "/")
}

func writeLiveMPD(log *slog.Logger, w http.ResponseWriter, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	a *asset, mpdName string, nowMS int) error {
	work := make([]byte, 0, 1024)
	buf := bytes.NewBuffer(work)
	lMPD, err := LiveMPD(a, mpdName, cfg, drmCfg, nowMS)
	if err != nil {
		return fmt.Errorf("convertToLive: %w", err)
	}

	var size int

	// Write either Period element if specified (in response to XLink request) of full MPD
	if cfg.PeriodId != "" {
		found := false
		for _, p := range lMPD.Periods {
			if p.Id == cfg.PeriodId {
				size, err = p.Write(buf, "  ")
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("period %s not found", cfg.PeriodId)
		}
	} else {
		size, err = lMPD.Write(buf, "  ", true)
	}

	if err != nil {
		return err
	}
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.Header().Set("Content-Type", "application/dash+xml")
	n, err := w.Write(buf.Bytes())
	if err != nil {
		log.Error("writing response")
		return err
	}
	if n != size {
		log.Error("could not write all bytes",
			"size", size,
			"nr written", n)
		return err
	}
	return nil
}

// writeSegment writes a segment to the response writer, but may also return a special status code if configured.
func writeSegment(ctx context.Context, w http.ResponseWriter, log *slog.Logger, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	vodFS fs.FS, a *asset, segmentPart string, nowMS int, tt *template.Template, isLast bool) (code int, err error) {
	// First check if init segment and return
	log.Debug("writeSegment", "segmentPart", segmentPart)
	isInitSegment, err := writeInitSegment(log, w, cfg, drmCfg, a, segmentPart)
	if err != nil {
		return 0, fmt.Errorf("writeInitSegment: %w", err)
	}
	if isInitSegment {
		return 0, nil
	}
	if len(cfg.SegStatusCodes) > 0 {
		code, err = calcStatusCode(cfg, a, segmentPart, nowMS)
		if err != nil {
			return 0, err
		}
		if code != 0 {
			return code, nil
		}
	}
	if cfg.SSRFlag {
		// Sub segment part (SSR/L3D) low-delay mode should return each subSegment as a separated response
		newSegmentPart, subSegmentPart, err := calcSubSegmentPart(segmentPart)
		// Check if there is a sub-segment part
		if newSegmentPart == "" && subSegmentPart == "" {
			return 0, writeLiveSegment(ctx, log, w, cfg, drmCfg, vodFS, a, segmentPart, nowMS, tt, isLast)
		}
		if err != nil {
			return 0, err
		}

		return 0, writeSubSegment(ctx, log, w, cfg, drmCfg, vodFS, a, newSegmentPart, subSegmentPart, nowMS, isLast)
	}
	if cfg.AvailabilityTimeCompleteFlag || isImage(segmentPart) {
		return 0, writeLiveSegment(ctx, log, w, cfg, drmCfg, vodFS, a, segmentPart, nowMS, tt, isLast)
	}
	// Only use chunked mode if chunk duration is explicitly configured
	if cfg.ChunkDurS != nil {
		return 0, writeChunkedSegment(ctx, log, w, cfg, drmCfg, vodFS, a, segmentPart, nowMS, tt, isLast)
	}
	// Default to non-chunked
	return 0, writeLiveSegment(ctx, log, w, cfg, drmCfg, vodFS, a, segmentPart, nowMS, tt, isLast)
}

var subSegmentRegex = regexp.MustCompile(`^(.*)_(\d+)$`)

func calcSubSegmentPart(segmentPart string) (string, string, error) {
	ext := filepath.Ext(segmentPart)

	if ext == "" {
		return "", "", fmt.Errorf("segment part has no extension: %s", segmentPart)
	}

	segmentPartWithoutExtension := strings.TrimSuffix(segmentPart, ext)
	matches := subSegmentRegex.FindStringSubmatch(segmentPartWithoutExtension)

	if len(matches) != 3 {
		return "", "", nil
	}

	originalSegment := matches[1]
	subSegmentPart := matches[2]
	newSegmentPart := originalSegment + ext

	return newSegmentPart, subSegmentPart, nil
}

// calcStatusCode returns the configured status code for the segment or 0 if none.
func calcStatusCode(cfg *ResponseConfig, a *asset, segmentPart string, nowMS int) (int, error) {
	rep, _, err := findRepAndSegmentID(a, segmentPart)
	if err != nil {
		return 0, fmt.Errorf("findRepAndSegmentID: %w", err)
	}

	// segMeta is to be used for all look up. For audio it uses reference (video) track
	segMeta, err := findSegMeta(a, cfg, segmentPart, nowMS)
	if err != nil {
		return 0, fmt.Errorf("findSegMeta: %w", err)
	}
	startTime, err := uint64ToInt(segMeta.newTime)
	if err != nil {
		return 0, fmt.Errorf("newTime out of range: %w", err)
	}
	repTimescale, err := uint32ToInt(segMeta.timescale)
	if err != nil {
		return 0, fmt.Errorf("timescale out of range: %w", err)
	}
	for _, ss := range cfg.SegStatusCodes {
		if !repInReps(rep.ID, ss.Reps) {
			continue
		}
		// Then move to the reference track and relate to cycles
		// From segment number we calculate a start time
		// The time gives us how many cycles we have passed (time / cycleDuration)
		cycle := ss.Cycle
		cycleInTimescale := cycle * repTimescale
		nrWraps := startTime / cycleInTimescale
		wrapStartS := nrWraps * cycle
		// Next we need to find the number after wrap
		// For that we need to find the first segment nr after wrapStart
		// Use nowMS = cycleStart to look up the latest segment published at that time
		firstNr := 0
		if nrWraps > 0 {
			lastNr := findLastSegNr(cfg, a, wrapStartS*1000, segMeta.rep)
			firstNr = lastNr + 1
		}
		segTime, err := findSegStartTime(a, cfg, firstNr, segMeta.rep)
		if err != nil {
			return 0, fmt.Errorf("findSegStartTime: %w", err)
		}
		if segTime < wrapStartS*repTimescale {
			firstNr += 1
		}
		newNrInt, err := uint32ToInt(segMeta.newNr)
		if err != nil {
			return 0, fmt.Errorf("newNr out of range: %w", err)
		}
		idx := newNrInt - firstNr
		if idx < 0 {
			return 0, fmt.Errorf("segment %d is before first segment %d", segMeta.newNr, firstNr)
		}
		if idx == ss.Rsq {
			return ss.Code, nil
		}
	}
	return 0, nil
}

func findLastSegNr(cfg *ResponseConfig, a *asset, nowMS int, rep *RepData) int {
	wTimes := calcWrapTimes(a, cfg, nowMS, mpd.Duration(60*time.Second))
	timeLineEntries, err := a.generateTimelineEntries(rep.ID, wTimes, 0, nil)
	if err != nil {
		// This should not happen with nil chunk duration, but handle gracefully
		return -1
	}
	return timeLineEntries.lastNr()
}

func findSegStartTime(a *asset, cfg *ResponseConfig, nr int, rep *RepData) (int, error) {
	wrapLen := len(rep.Segments)
	startNr := cfg.getStartNr()
	startNrInt, err := uint32ToInt(startNr)
	if err != nil {
		return 0, fmt.Errorf("startNr out of range: %w", err)
	}
	nrAfterStart := nr - startNrInt
	nrWraps := nrAfterStart / wrapLen
	relNr := nrAfterStart - nrWraps*wrapLen
	wrapDur := a.LoopDurMS * rep.MediaTimescale / 1000
	wrapTime := nrWraps * wrapDur
	seg := rep.Segments[relNr]
	return wrapTime + int(seg.StartTime), nil
}

func repInReps(segmentPart string, reps []string) bool {
	// TODO. Make better
	if len(reps) == 0 {
		return true
	}
	for _, rep := range reps {
		if strings.Contains(segmentPart, rep) {
			return true
		}
	}
	return false
}
