// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"iter"
	"log/slog"
	"math"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

// genLiveSegment generates a live segment from one or more VoD segments following cfg and media type
// isLast triggers insertion of lmsg compatibility brand
func genLiveSegment(log *slog.Logger, vodFS fs.FS, a *asset, cfg *ResponseConfig,
	segmentPart string, nowMS int, isLast bool) (segOut, error) {
	var so segOut

	outSeg, err := createOutSeg(vodFS, a, cfg, segmentPart, nowMS)
	if err != nil {
		log.Error("createOutSeg error", "error", err, "asset", a.AssetPath, "segment", segmentPart)
		return so, fmt.Errorf("createOutSeg: %w", err)
	}
	if isImage(segmentPart) {
		return outSeg, nil
	}
	if outSeg.data != nil { // Non-processed mp4-file
		meta := outSeg.meta
		contentType := meta.rep.ContentType
		sr := bits.NewFixedSliceReader(outSeg.data)
		segFile, err := mp4.DecodeFileSR(sr)
		if err != nil {
			return so, fmt.Errorf("mp4Decode: %w", err)
		}
		if len(segFile.Segments) != 1 {
			return so, fmt.Errorf("not 1 but %d segments", len(segFile.Segments))
		}
		seg := segFile.Segments[0]
		if len(seg.Sidxs) > 1 {
			log.Error("more than one sidx not supported", "asset", a.AssetPath, "segment", segmentPart)
			return so, fmt.Errorf("more than one sidx not supported")
		}
		timeShift := meta.newTime - seg.Fragments[0].Moof.Traf.Tfdt.BaseMediaDecodeTime()
		if strings.HasPrefix(meta.rep.Codecs, "stpp") {
			// Shift segment and TTML timestamps inside segment
			err = shiftStppTimes(seg, meta.timescale, timeShift, meta.newNr)
			if err != nil {
				return so, fmt.Errorf("shiftStppTimes: %w", err)
			}
		} else {
			for _, frag := range seg.Fragments {
				traf := frag.Moof.Traf
				tfdt := traf.Tfdt
				oldTfdtSize := tfdt.Size()
				frag.Moof.Mfhd.SequenceNumber = meta.newNr
				oldTime := tfdt.BaseMediaDecodeTime()
				tfdt.SetBaseMediaDecodeTime(oldTime + timeShift)
				newTfdtSize := tfdt.Size()
				tfdtSizeDiff := int32(newTfdtSize) - int32(oldTfdtSize)
				if tfdtSizeDiff != 0 {
					traf.Trun.DataOffset += tfdtSizeDiff
					frag.Mdat.StartPos += uint64(tfdtSizeDiff)
				}
				if traf.Saio != nil {
					if saioAfterTfdt(traf) {
						for i := range traf.Saio.Offset {
							traf.Saio.Offset[i] += int64(tfdtSizeDiff)
						}
					}
				}
			}
		}

		// Inside an ad-break window (sgai_, svta_ or scte35_) the video track serves a
		// generated "AD BREAK <countdown>" slate — the visible ad — and, with scte35_ pre=,
		// an "AD BREAK IN <countdown>" one on the seconds leading up to it. With sgai_,
		// players that execute the Alternative-MPD event cover the break with the pod instead.
		if adBreaksFor(cfg) != nil && contentType == "video" && cfg.DRM == "" && !meta.rep.PreEncrypted {
			slateSeg, err := applyAdBreakSlate(vodFS, a, cfg, meta, seg)
			if err != nil {
				return so, fmt.Errorf("applyAdBreakSlate: %w", err)
			}
			if slateSeg != nil {
				seg = slateSeg
				log.Debug("ad break slate segment", "asset", a.AssetPath, "segment", segmentPart)
			}
		}

		if cfg.SCTE35 != nil && contentType == "video" {
			startTime := uint64(meta.newTime)
			endTime := startTime + uint64(meta.newDur)
			for _, emsg := range scte35EmsgsForSegment(cfg, startTime, endTime, uint64(meta.timescale)) {
				seg.Fragments[0].AddEmsg(emsg)
				log.Debug("added SCTE-35 emsg message", "asset", a.AssetPath, "segment", segmentPart,
					"id", emsg.ID, "presentationTime", emsg.PresentationTime)
			}
		}

		// CTA-608: refuse to inject if this video representation already carries
		// captions (detected at scan time), so we never emit a second, conflicting
		// caption stream. The MPD request is rejected the same way in LiveMPD; this
		// guards a direct segment request too.
		if cfg.CC608 != nil && contentType == "video" && meta.rep.HasCEA608 {
			return so, errCC608AlreadyCaptioned
		}
		// CTA-608: inject an in-band caption (UTC clock + segment number) into the
		// video samples as user_data_registered_itu_t_t35 SEI. Clear content only
		// (SEI must precede any encryption), matching the SGAI/pre-encrypted guards.
		if cfg.CC608 != nil && contentType == "video" && cfg.DRM == "" && !meta.rep.PreEncrypted {
			if err := applyCC608(seg, meta, cfg); err != nil {
				return so, fmt.Errorf("applyCC608: %w", err)
			}
			log.Debug("injected CTA-608 captions", "asset", a.AssetPath, "segment", segmentPart)
		}
		// In-band parameter sets come before any SEI, and before encryption, which keeps them in the clear.
		if cfg.InbandPS && contentType == "video" && !meta.rep.PreEncrypted {
			if err := addInbandParameterSets(seg, meta.rep); err != nil {
				return so, err
			}
		}
		outSeg.seg = seg
		outSeg.data = nil
	}
	if isLast && outSeg.seg.Styp != nil {
		outSeg.seg.Styp.AddCompatibleBrands([]string{"lmsg"})
	}
	return outSeg, nil
}

// saioAfterTfdt saio box comes after tfdt in traf
func saioAfterTfdt(traf *mp4.TrafBox) bool {
	tfdtIndex := -1
	saioIndex := -1
	for i, c := range traf.Children {
		switch c.Type() {
		case "saio":
			saioIndex = i
		case "tfdt":
			tfdtIndex = i
		}
	}
	if tfdtIndex == -1 || saioIndex == -1 {
		return false
	}
	return saioIndex > tfdtIndex
}

func isImage(segPath string) bool {
	return path.Ext(segPath) == ".jpg"
}

// CheckTimeValidity checks if availTimeS is a valid time given current time and parameters.
// Returns errors if too early, or too late. availabilityTimeOffset < 0 signals always available.
func CheckTimeValidity(availTimeS, nowS, timeShiftBufferDepthS, availabilityTimeOffsetS float64) error {
	if availabilityTimeOffsetS == +math.Inf(1) {
		return nil // Infinite availability time offset
	}

	// Valid interval [nowRel-cfg.tsbd, nowRel) where end-time must be used
	if availabilityTimeOffsetS > 0 {
		availTimeS -= availabilityTimeOffsetS
	}
	if availTimeS > nowS {
		return newErrTooEarly(int(math.Round((availTimeS - nowS) * 1000.0)))
	}
	if availTimeS < nowS-(timeShiftBufferDepthS+timeShiftBufferDepthMarginS) {
		return errGone
	}
	return nil
}

// checkSegmentTime checks that a segment, or a part of one, that starts at startS and is
// available at availTimeS can be served at nowS, all in seconds since the epoch. A stop_ event
// has no segments that start at or after the stop time. Once the stop time has passed, the MPD
// is static and describes the whole event, so its segments are not limited by the
// time-shift buffer depth.
func (rc *ResponseConfig) checkSegmentTime(startS, availTimeS, nowS float64) error {
	tsbdS := float64(*rc.TimeShiftBufferDepthS)
	if rc.StopTimeS != nil {
		stopS := float64(*rc.StopTimeS)
		if startS >= stopS {
			return fmt.Errorf("segment after the stop time: %w", errNotFound)
		}
		if nowS > stopS {
			tsbdS = max(tsbdS, nowS-float64(rc.StartTimeS))
		}
	}
	return CheckTimeValidity(availTimeS, nowS, tsbdS, rc.getAvailabilityTimeOffsetS())
}

// segMeta provides meta data information about a segment.
// For audio it may be a combination of several segments and sampleNrOffset may be non-zero.
type segMeta struct {
	rep       *RepData
	origTime  uint64
	newTime   uint64
	origNr    uint32
	newNr     uint32
	origDur   uint32
	newDur    uint32
	timescale uint32
}

// presentationStart returns the start of the segment on the presentation timeline that the MPD uses.
// It is before the decode time for an audio track with an edit list.
func (m segMeta) presentationStart() (int, error) {
	start, err := uint64ToInt(m.newTime)
	if err != nil {
		return 0, fmt.Errorf("newTime out of range: %w", err)
	}
	if m.rep.ContentType == "audio" && m.rep.EditListOffset > 0 {
		start -= int(m.rep.EditListOffset)
	}
	return start, nil
}

// findSegMetaFromTime finds the proper segMeta if media time is OK, or returns error.
// Time-related errors are TooEarly or Gone.
// time is measured relative to period start + presentationTimeOffset (PTO).
// Period start is in turn relative to startTime (availabilityStartTime)
// For now, period and PTO are both zero, but the startTime may be non-zero.
func findSegMetaFromTime(a *asset, rep *RepData, time uint64, cfg *ResponseConfig, nowMS int) (segMeta, error) {
	mediaRef := cfg.StartTimeS * rep.MediaTimescale // TODO. Add period + PTO
	wrapDur := a.LoopDurMS * rep.MediaTimescale / 1000
	timeInt, err := uint64ToInt(time)
	if err != nil {
		return segMeta{}, fmt.Errorf("time value out of range: %w", err)
	}
	nrWraps := timeInt / wrapDur
	wrapTime := nrWraps * wrapDur
	timeAfterWrap := timeInt - wrapTime
	idx := rep.findSegmentIndexFromTime(uint64(timeAfterWrap))
	if idx == len(rep.Segments) {
		return segMeta{}, fmt.Errorf("no matching segment")
	}
	seg := rep.Segments[idx]
	if seg.StartTime != uint64(timeAfterWrap) {
		return segMeta{}, fmt.Errorf("segment time mismatch %d <-> %d", timeAfterWrap, seg.StartTime)
	}

	// Check interval validity
	segStartS := float64(int(seg.StartTime)+wrapTime+mediaRef) / float64(rep.MediaTimescale)
	segAvailTimeS := float64(int(seg.EndTime)+wrapTime+mediaRef) / float64(rep.MediaTimescale)
	nowS := float64(nowMS) * 0.001
	err = cfg.checkSegmentTime(segStartS, segAvailTimeS, nowS)
	if err != nil {
		return segMeta{}, err
	}

	return segMeta{
		rep:       rep,
		origTime:  seg.StartTime,
		newTime:   time,
		origNr:    seg.Nr,
		newNr:     cfg.getStartNr() + uint32(idx) + uint32(nrWraps)*uint32(len(rep.Segments)),
		origDur:   uint32(seg.EndTime - seg.StartTime),
		newDur:    uint32(seg.EndTime - seg.StartTime),
		timescale: uint32(rep.MediaTimescale),
	}, nil
}

// findRefSegMetaFromTime finds the proper segMeta if media time is OK for rep, or returns error.
func findRefSegMetaFromTime(a *asset, rep *RepData, time uint64, cfg *ResponseConfig, nowMS int) (segMeta, error) {
	var sm segMeta
	if rep.ConstantSampleDuration == nil || *rep.ConstantSampleDuration == 0 {
		return sm, fmt.Errorf("no constant sample duration")
	}
	sampleDur := *rep.ConstantSampleDuration
	if time%uint64(sampleDur) != 0 {
		return sm, fmt.Errorf("time must be multiple of sample duration")
	}
	refRep := a.refRep
	refTotDur := uint64(refRep.duration())
	nrSegs := uint64(len(refRep.Segments))
	refTime := time * uint64(refRep.MediaTimescale) / uint64(rep.MediaTimescale)
	nrWraps := refTime / refTotDur
	wrapTime := nrWraps * refTotDur
	wrapNr := nrWraps * nrSegs
	refTimeAfterWrap := refTime - nrWraps*refTotDur
	var refStartTime, refEndTime uint64
	var refOutNr uint32
	relNr := refTimeAfterWrap / refTotDur
	for {
		endTime := refRep.Segments[relNr].EndTime
		if endTime < refTimeAfterWrap || relNr == 0 {
			break
		}
		relNr--
	}
	for {
		seg := refRep.Segments[relNr]
		if seg.EndTime > refTimeAfterWrap {
			absNr := relNr + wrapNr
			if absNr > math.MaxUint32 {
				return sm, fmt.Errorf("segment number %d exceeds uint32 range", absNr)
			}
			refOutNr = uint32(absNr) + cfg.getStartNr()
			refStartTime = wrapTime + seg.StartTime
			refEndTime = wrapTime + seg.EndTime
			break
		}
		relNr++
	}
	if refEndTime == 0 {
		return sm, fmt.Errorf("no matching reference segment")
	}
	dur := uint32(refRep.Segments[relNr].EndTime - refRep.Segments[relNr].StartTime)

	// Check interval validity
	mediaRef := uint64(cfg.StartTimeS) * uint64(refRep.MediaTimescale) // TODO. Add period offset
	segStartS := float64(refStartTime+mediaRef) / float64(refRep.MediaTimescale)
	segAvailTimeS := float64(refEndTime+mediaRef) / float64(refRep.MediaTimescale)
	nowS := float64(nowMS) * 0.001
	err := cfg.checkSegmentTime(segStartS, segAvailTimeS, nowS)
	if err != nil {
		return segMeta{}, err
	}

	return segMeta{
		rep:       refRep,
		origTime:  refRep.Segments[relNr].StartTime,
		newTime:   refStartTime,
		origNr:    refRep.Segments[relNr].Nr,
		newNr:     refOutNr,
		origDur:   dur,
		newDur:    dur,
		timescale: uint32(refRep.MediaTimescale),
	}, nil
}

// calcSegmentAvailabilityTime calculates the availability time in ms for a segment given the segment number.
func calcSegmentAvailabilityTime(a *asset, rep *RepData, nr uint32, cfg *ResponseConfig) (int64, error) {
	wrapLen := len(rep.Segments)
	startNr := cfg.getStartNr()
	nrAfterStart := int(nr) - int(startNr)
	nrWraps := nrAfterStart / wrapLen
	relNr := nrAfterStart - nrWraps*wrapLen
	wrapDur := a.LoopDurMS * rep.MediaTimescale / 1000
	wrapTime := nrWraps * wrapDur
	seg := rep.Segments[relNr]
	mediaRef := cfg.StartTimeS * rep.MediaTimescale // TODO. Add period offset

	// Check interval validity
	segAvailTimeS := float64(int(seg.EndTime)+wrapTime+mediaRef) / float64(rep.MediaTimescale)
	ato := cfg.getAvailabilityTimeOffsetS()
	if ato == +math.Inf(1) {
		return int64(cfg.StartTimeS) * 1000, nil
	}
	segAvailTimeS -= ato
	milliSeconds := int64(segAvailTimeS * 1_000)
	return milliSeconds, nil
}

// findSegMetaFromNr returns segMeta if segment is available.
func findSegMetaFromNr(a *asset, rep *RepData, nr uint32, cfg *ResponseConfig, nowMS int) (segMeta, error) {
	wrapLen := uint32(len(rep.Segments))
	startNr := cfg.getStartNr()
	if nr < startNr {
		return segMeta{}, fmt.Errorf("segment number %d before startNr %d", nr, startNr)
	}
	nrDiffSinceStart := nr - startNr
	nrWraps := nrDiffSinceStart / wrapLen
	relNr := nrDiffSinceStart - nrWraps*wrapLen
	wrapDur := uint64(a.LoopDurMS) * uint64(rep.MediaTimescale) / 1000
	wrapTime := uint64(nrWraps) * wrapDur
	seg := rep.Segments[relNr]
	segTime := wrapTime + seg.StartTime
	mediaRef := uint64(cfg.StartTimeS) * uint64(rep.MediaTimescale) // TODO. Add period offset

	// Check interval validity
	segStartS := float64(segTime+mediaRef) / float64(rep.MediaTimescale)
	segAvailTimeS := float64(seg.EndTime+wrapTime+mediaRef) / float64(rep.MediaTimescale)
	nowS := float64(nowMS) * 0.001
	err := cfg.checkSegmentTime(segStartS, segAvailTimeS, nowS)
	if err != nil {
		return segMeta{}, err
	}

	return segMeta{
		rep:       rep,
		origTime:  seg.StartTime,
		newTime:   segTime,
		origNr:    seg.Nr,
		newNr:     nr,
		origDur:   uint32(seg.EndTime - seg.StartTime),
		newDur:    uint32(seg.EndTime - seg.StartTime),
		timescale: uint32(rep.MediaTimescale),
	}, nil
}

type initMatch struct {
	isInit bool
	init   []byte
	rep    *RepData
}

func writeInitSegment(log *slog.Logger, w http.ResponseWriter, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	a *asset, segmentPart string) (isInit bool, err error) {
	isTimeSubsInit, err := writeTimeSubsInitSegment(w, cfg, segmentPart)
	if isTimeSubsInit {
		return true, err
	}
	match, err := matchInit(segmentPart, cfg, drmCfg, a)
	if err != nil {
		return false, fmt.Errorf("getInitBytes: %w", err)
	}
	if !match.isInit {
		return false, nil
	}
	signs, err := c2paSegSigns(cfg, match.rep)
	if err != nil {
		return false, err
	}
	if signs {
		if match.init, err = signC2PASegInit(w, cfg, match.rep, match.init); err != nil {
			return false, err
		}
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(match.init)))
	w.Header().Set("Content-Type", match.rep.SegmentType())
	_, err = w.Write(match.init)
	if err != nil {
		log.Error("writing response", "error", err)
		return false, err
	}
	return true, nil
}

func matchInit(segmentPart string, cfg *ResponseConfig, drmCfg *drm.DrmConfig, a *asset) (initMatch, error) {
	var im initMatch
	for _, rep := range a.Reps {
		if segmentPart == rep.InitURI {
			im.init = rep.initBytes
			if cfg.C2PAVSI && (rep.ContentType == "video" || rep.ContentType == "audio") {
				if rep.c2pa == nil {
					return im, errC2PAUnavailable
				}
				im.init = rep.c2pa.init
			}
			if rep.encData == nil { // pre-encrypted or subtitle track
				init, err := inbandInit(cfg, rep, im.init)
				if err != nil {
					return im, err
				}
				im.init = init
				im.isInit = true
				im.rep = rep
				return im, nil
			}
			if cfg.DRM != "" {
				switch cfg.DRM {
				case "eccp-cenc", "eccp-cbcs":
					scheme := strings.TrimPrefix(cfg.DRM, "eccp-")
					im.init = rep.encData.initEnc[scheme].initRaw
				default:
					// Here we should encrypt the raw init segment (and possibly add PSSH boxes)
					drmCfg, ok := drmCfg.Map[cfg.DRM]
					if !ok {
						return im, fmt.Errorf("drm configuration %q not found", cfg.DRM)
					}
					keyData, err := drmCfg.CPIXData.GetContentKey(rep.ContentType)
					if err != nil {
						return im, fmt.Errorf("get content key: %w", err)
					}
					scheme := keyData.CommonEncryptionScheme
					kid := sliceToId16(keyData.KeyID)
					iv := keyData.ExplicitIV
					_, initSeg, err := genEncInit(rep.initBytes, kid, iv, scheme)
					if err != nil {
						return im, fmt.Errorf("genEncInit: %w", err)
					}
					sw := bits.NewFixedSliceWriter(int(initSeg.Size()))
					err = initSeg.EncodeSW(sw)
					if err != nil {
						return im, fmt.Errorf("encode init segment: %w", err)
					}
					im.init = sw.Bytes()
				}
			}
			init, err := inbandInit(cfg, rep, im.init)
			if err != nil {
				return im, err
			}
			im.init = init
			im.rep = rep
			im.isInit = true
			return im, nil
		}
	}
	return im, nil
}

// writeLiveSegment writes a segment as a whole.
//
// An audio segment can be requested from the end of the reference segment, but may end up to one
// audio frame later. It is not sent before it has ended, so a request in that interval has to wait.
func writeLiveSegment(ctx context.Context, log *slog.Logger, w http.ResponseWriter, cfg *ResponseConfig,
	drmCfg *drm.DrmConfig, vodFS fs.FS, a *asset, segmentPart string, nowMS int, tt *template.Template, isLast bool) error {
	log.Debug("writeLiveSegment", "segmentPart", segmentPart)
	start := time.Now()
	isTimeSubsMedia, err := writeTimeSubsMediaSegment(w, cfg, a, segmentPart, nowMS, tt, isLast)
	if isTimeSubsMedia {
		return err
	}
	outSeg, err := genLiveSegment(log, vodFS, a, cfg, segmentPart, nowMS, isLast)
	if err != nil {
		return fmt.Errorf("convertToLive: %w", err)
	}
	defer outSeg.bufs.release()
	if outSeg.seg != nil {
		if cfg.DRM != "" {
			frags := outSeg.seg.Fragments
			err := encryptFrags(log, cfg, drmCfg, outSeg.meta.rep, frags)
			if err != nil {
				return fmt.Errorf("encryptFrags: %w", err)
			}
		}
		if cfg.writesPrft() {
			rep := outSeg.meta.rep
			cfg.addSegmentPrft(outSeg.seg, getTrex(rep.initSeg), outSeg.meta.timescale, rep.EditListOffset)
		}
		if outSeg.meta.rep.ContentType == "audio" {
			if err := waitUntilEnded(ctx, cfg, outSeg.meta, nowMS, start); err != nil {
				return err
			}
		}
		updateSidx(outSeg.seg, outSeg.meta)
		segSigns, err := c2paSegSigns(cfg, outSeg.meta.rep)
		if err != nil {
			return err
		}
		vsiSigns := cfg.C2PAVSI && (outSeg.meta.rep.ContentType == "video" || outSeg.meta.rep.ContentType == "audio")
		if segSigns || vsiSigns {
			var signed []byte
			if segSigns {
				signed, err = signC2PASegMedia(w, cfg, outSeg.seg, outSeg.meta)
			} else {
				signed, err = signC2PASegment(w, outSeg.seg, outSeg.meta)
			}
			if err != nil {
				return fmt.Errorf("c2pa: %w", err)
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(signed)))
			w.Header().Set("Content-Type", outSeg.meta.rep.SegmentType())
			if _, err := w.Write(signed); err != nil {
				log.Error("write live segment response", "error", err)
				return err
			}
			return nil
		}
		w.Header().Set("Content-Length", strconv.FormatUint(outSeg.seg.Size(), 10))
		w.Header().Set("Content-Type", outSeg.meta.rep.SegmentType())
		// Encode writes the sample data straight from the segment buffer, without copying it.
		if err := outSeg.seg.Encode(w); err != nil {
			log.Error("write live segment response", "error", err)
			return err
		}
		return nil
	}
	data := outSeg.data
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Type", outSeg.meta.rep.SegmentType())
	if _, err := w.Write(data); err != nil {
		log.Error("write live segment response", "error", err)
		return err
	}
	return nil
}

// waitUntilEnded waits until the segment described by meta has ended, less the availabilityTimeOffset.
// It does not wait if that is infinite. nowMS is the time at start, and can be set to any value.
func waitUntilEnded(ctx context.Context, cfg *ResponseConfig, meta segMeta, nowMS int, start time.Time) error {
	ato := cfg.getAvailabilityTimeOffsetS()
	if math.IsInf(ato, +1) {
		return nil
	}
	startTime, err := meta.presentationStart()
	if err != nil {
		return err
	}
	timescale := int(meta.timescale)
	availTime := startTime + int(meta.newDur) + cfg.StartTimeS*timescale
	// As in CheckTimeValidity, a negative offset has no effect.
	availTime -= int(math.Round(max(ato, 0) * float64(timescale)))
	availMS := (availTime*1000 + timescale - 1) / timescale // rounded up, to not be early
	wait := time.Duration(availMS-nowMS)*time.Millisecond - time.Since(start)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// updateSidx makes the segment index (sidx) that a segment brings from the VoD asset
// describe the live segment as sent. The live segment has another timing, and its
// fragments can have another size: a version 1 tfdt, emsg boxes, CTA-608 captions and
// encryption all grow them, and a live audio segment is built from other samples than
// the VoD segment whose sidx it carries. A sidx with one reference per fragment keeps
// them; any other sidx gets a single reference to the whole segment.
func updateSidx(seg *mp4.MediaSegment, meta segMeta) {
	sidx := seg.Sidx
	if sidx == nil || len(sidx.SidxRefs) == 0 {
		return
	}
	sidx.Timescale = meta.timescale
	sidx.EarliestPresentationTime = meta.newTime
	if meta.newTime > math.MaxUint32 {
		sidx.Version = 1 // version 0 has a 32-bit earliest_presentation_time
	}
	if len(sidx.SidxRefs) != len(seg.Fragments) {
		sidx.SidxRefs = sidx.SidxRefs[:1]
	}
	if len(sidx.SidxRefs) == 1 {
		var size uint64
		for _, frag := range seg.Fragments {
			size += frag.Size()
		}
		sidx.SidxRefs[0].ReferencedSize = uint32(size)
		sidx.SidxRefs[0].SubSegmentDuration = meta.newDur
		return
	}
	// A subsegment lasts until the next fragment starts, and the last one until the segment ends.
	end := meta.newTime + uint64(meta.newDur)
	for i := len(seg.Fragments) - 1; i >= 0; i-- {
		frag := seg.Fragments[i]
		start := frag.Moof.Traf.Tfdt.BaseMediaDecodeTime()
		sidx.SidxRefs[i].ReferencedSize = uint32(frag.Size())
		sidx.SidxRefs[i].SubSegmentDuration = uint32(end - start)
		end = start
	}
}

// encryptFrags encrypts the fragments of a segment in place.
func encryptFrags(log *slog.Logger, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	rp *RepData, frags []*mp4.Fragment) error {
	enc, err := fragmentEncryptor(log, cfg, drmCfg, rp)
	if err != nil || enc == nil {
		return err
	}
	for i, f := range frags {
		if err := enc.EncryptFragment(f); err != nil {
			return fmt.Errorf("encrypt fragments: fragment %d: %w", i, err)
		}
	}
	return nil
}

// fragmentEncryptor returns an encryptor for the fragments of one segment of rp.
// A segment's fragments form one decode sequence, so they are encrypted with the same
// encryptor, in order. mp4ff makes a fresh per-sequence sample protector for it, which
// keeps AV1 reference-frame state consistent across the fragments and safe under
// concurrent requests (ipd itself is immutable and shared).
// It returns nil for a track without encryption data, such as a subtitle track, whose
// init segment matchInit serves in the clear.
func fragmentEncryptor(log *slog.Logger, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	rp *RepData) (*mp4.FragmentEncryptor, error) {
	var ipd *mp4.InitProtectData
	var key, kid, iv []byte
	var scheme string
	ed := rp.encData
	if ed == nil {
		return nil, nil
	}
	switch cfg.DRM {
	case "eccp-cenc", "eccp-cbcs":
		scheme = strings.TrimPrefix(cfg.DRM, "eccp-")
		ipd = ed.initEnc[scheme].pd
		key = ed.key[:]
		iv = ed.iv[:]
	default: //  cfg.DRM != ""
		dd, ok := drmCfg.Map[cfg.DRM]
		if !ok {
			return nil, fmt.Errorf("drm configuration %q not found", cfg.DRM)
		}
		keyData, err := dd.CPIXData.GetContentKey(rp.ContentType)
		if err != nil {
			return nil, fmt.Errorf("get content key for %s: %w", rp.ContentType, err)
		}
		scheme = keyData.CommonEncryptionScheme
		ipdStart := *ed.initEnc[scheme].pd
		ipd = &ipdStart
		tenc := *ipd.Tenc
		tenc.DefaultKID = keyData.KeyID
		tenc.DefaultConstantIV = keyData.ExplicitIV
		iv = keyData.ExplicitIV
		ipd.Tenc = &tenc
		key = keyData.Key
	}
	log.Debug("encrypting with DRM", "scheme", scheme, "kid", hex.EncodeToString(kid), "iv", hex.EncodeToString(iv))
	enc, err := ipd.NewFragmentEncryptor(key, iv)
	if err != nil {
		return nil, fmt.Errorf("encrypt fragments: %w", err)
	}
	return enc, nil
}

type segOut struct {
	seg  *mp4.MediaSegment
	data []byte // Mainly used for image out
	meta segMeta
	bufs segBufs // Hold the VoD segment data that seg and data refer to
}

// findRepAndSegmentID finds the rep and segment ID (nr or time) for a given cfg and live segment request.
// segID must be uint64 since it can be a timestamp.
func findRepAndSegmentID(a *asset, segmentPart string) (r *RepData, segID uint64, err error) {
	for _, rep := range a.Reps {
		mParts := rep.mediaRegexp.FindStringSubmatch(segmentPart)
		if mParts == nil {
			continue
		}
		if len(mParts) != 2 {
			return nil, 0, fmt.Errorf("bad segment match")
		}
		segID, err = strconv.ParseUint(mParts[1], 10, 64)
		if err != nil {
			return nil, 0, err
		}
		return rep, segID, nil
	}
	return nil, 0, errNotFound
}

// createOutSeg from the corresponding VoD segments. Checks time as well.
func createOutSeg(vodFS fs.FS, a *asset, cfg *ResponseConfig, segmentPart string, nowMS int) (segOut, error) {
	var so segOut
	rep, segID, err := findRepAndSegmentID(a, segmentPart)
	if err != nil {
		return so, fmt.Errorf("findRepAndSegmentID: %w", err)
	}

	if rep.ContentType == "audio" && !rep.PreEncrypted {
		so, err = createAudioSegment(vodFS, a, cfg, segmentPart, nowMS, rep, segID)
		if err != nil {
			return so, fmt.Errorf("createAudioSegment: %w", err)
		}
		return so, nil
	}

	switch cfg.getRepType(segmentPart) {
	case segmentNumber, timeLineNumber:
		if segID > math.MaxUint32 {
			return so, fmt.Errorf("segment number %d exceeds uint32 range", segID)
		}
		nr := uint32(segID)
		if nr < uint32(cfg.getStartNr()) {
			return so, errNotFound
		}
		so.meta, err = findSegMetaFromNr(a, rep, nr, cfg, nowMS)
	case timeLineTime:
		time := uint64(segID)
		so.meta, err = findSegMetaFromTime(a, rep, time, cfg, nowMS)
	default:
		return so, fmt.Errorf("unknown liveMPD type")
	}
	if err != nil {
		return so, err
	}
	segPath := path.Join(a.AssetPath, replaceTimeAndNr(rep.MediaURI, so.meta.origTime, so.meta.origNr))
	so.data, err = so.bufs.read(vodFS, segPath)
	if err != nil {
		return so, fmt.Errorf("read segment: %w", err)
	}
	return so, nil
}

func findSegMeta(a *asset, cfg *ResponseConfig, segmentPart string, nowMS int) (segMeta, error) {
	var sm segMeta
	rep, segID, err := findRepAndSegmentID(a, segmentPart)
	if err != nil {
		return sm, fmt.Errorf("findRepAndSegmentID: %w", err)
	}

	if rep.ContentType == "audio" {
		sm, err := findRefSegMeta(a, cfg, segmentPart, nowMS, rep, segID)
		if err != nil {
			return sm, fmt.Errorf("findRefSegMeta: %w", err)
		}
		return sm, nil
	} else {
		switch cfg.getRepType(segmentPart) {
		case segmentNumber, timeLineNumber:
			if segID > math.MaxUint32 {
				return sm, fmt.Errorf("segment number %d exceeds uint32 range", segID)
			}
			nr := uint32(segID)
			if nr < uint32(cfg.getStartNr()) {
				return sm, errNotFound
			}
			sm, err = findSegMetaFromNr(a, rep, nr, cfg, nowMS)
		case timeLineTime:
			time := uint64(segID)
			sm, err = findSegMetaFromTime(a, rep, time, cfg, nowMS)
		default:
			return sm, fmt.Errorf("unknown liveMPD type")
		}
		if err != nil {
			return sm, err
		}
	}
	return sm, nil
}

func createAudioSegment(vodFS fs.FS, a *asset, cfg *ResponseConfig, segmentPart string, nowMS int,
	rep *RepData, segID uint64) (segOut, error) {
	refRep := a.refRep
	refTimescale := uint64(refRep.MediaTimescale)

	refMeta, err := findRefSegMeta(a, cfg, segmentPart, nowMS, rep, segID)
	if err != nil {
		return segOut{}, fmt.Errorf("findRefSegMeta: %w", err)
	}

	recipe := calcAudioSegRecipe(refMeta.newNr,
		refMeta.newTime,
		refMeta.newTime+uint64(refMeta.newDur),
		uint64(refRep.duration()),
		refTimescale, rep)
	var so segOut
	so.seg, err = createAudioSeg(vodFS, a, recipe, &so.bufs)
	if err != nil {
		return so, fmt.Errorf("createAudioSeg: %w", err)
	}
	so.meta = segMeta{
		rep:       rep,
		newTime:   recipe.startTime,
		newDur:    uint32(recipe.endTime - recipe.startTime),
		newNr:     recipe.segNr,
		timescale: uint32(rep.MediaTimescale),
	}

	return so, nil
}

// findRefSegMeta finds the reference track meta data given other following track like audio
func findRefSegMeta(a *asset, cfg *ResponseConfig, segmentPart string, nowMS int, rep *RepData, segID uint64) (segMeta, error) {
	var refMeta segMeta
	var err error
	switch cfg.getRepType(segmentPart) {
	case segmentNumber, timeLineNumber:
		if segID > math.MaxUint32 {
			return refMeta, fmt.Errorf("segment number %d exceeds uint32 range", segID)
		}
		outSegNr := uint32(segID)
		refMeta, err = findSegMetaFromNr(a, a.refRep, outSegNr, cfg, nowMS)
		if err != nil {
			return refMeta, fmt.Errorf("findSegMetaFromNr from reference: %w", err)
		}
	case timeLineTime:
		// Apply editListOffset mapping for audio segments
		// The MPD shows adjusted timeline where segment 0 has shortened duration
		// We need to map the adjusted time back to the original timeline
		requestTime := uint64(segID)
		if rep.EditListOffset > 0 && rep.ContentType == "audio" {
			// For times after segment 0, we need to add back the editListOffset
			// because segment 0's duration was shortened by editListOffset
			if requestTime > 0 {
				requestTime = requestTime + uint64(rep.EditListOffset)
			}
		}

		refMeta, err = findRefSegMetaFromTime(a, rep, requestTime, cfg, nowMS)
		if err != nil {
			return refMeta, fmt.Errorf("findRefSegMetaFromTime: %w", err)
		}
	default:
		return refMeta, fmt.Errorf("unknown liveMPD type")
	}
	return refMeta, nil
}

// prepareChunks generates a live segment and returns an iterator over its chunks,
// which are made, and encrypted if needed, one at a time as they are iterated over.
func prepareChunks(log *slog.Logger, vodFS fs.FS, a *asset, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	segmentPart string, nowMS int, isLast bool, chunkIndex *int) (segOut, iter.Seq2[chunk, error], error) {

	so, err := genLiveSegment(log, vodFS, a, cfg, segmentPart, nowMS, isLast)
	if err != nil {
		return so, nil, fmt.Errorf("convertToLive: %w", err)
	}
	if isImage(segmentPart) {
		return so, nil, nil
	}
	if so.seg == nil {
		return so, nil, fmt.Errorf("no segment data for chunked segment")
	}

	rep := so.meta.rep
	seg := so.seg

	// Calculate chunk duration in media timescale units
	chunkDurS, err := requestChunkDurS(cfg, rep)
	if err != nil {
		return so, nil, err
	}
	if chunkDurS == nil || *chunkDurS <= 0 {
		// No chunk duration configured - chunking should not be performed
		return so, nil, fmt.Errorf("chunking requested but no chunk duration configured (chunkDurS or chunkDurSSR)")
	}
	chunkDur := int(*chunkDurS * float64(rep.MediaTimescale))
	var enc *mp4.FragmentEncryptor
	if cfg.DRM != "" {
		enc, err = fragmentEncryptor(log, cfg, drmCfg, rep)
		if err != nil {
			return so, nil, fmt.Errorf("encryptFrags: %w", err)
		}
	}
	chunks, err := chunkSegment(rep.initSeg, seg, so.meta, chunkDur, chunkIndex, enc)
	if err != nil {
		return so, nil, fmt.Errorf("chunkSegment: %w", err)
	}
	if cfg.writesPrft() {
		chunks = cfg.addChunkPrfts(chunks, so.meta.timescale, rep.EditListOffset)
	}
	return so, chunks, nil
}

func setHeaders(w http.ResponseWriter, so segOut, segmentPart string) error {
	w.Header().Set("Content-Type", so.meta.rep.SegmentType())
	if isImage(segmentPart) {
		w.Header().Set("Content-Length", strconv.Itoa(len(so.data)))
		_, err := w.Write(so.data)
		if err != nil {
			return fmt.Errorf("could not write image segment: %w", err)
		}
		return nil
	}
	return nil
}

// writeChunkedSegment splits a segment into chunks and send them as they become available timewise.
//
// nowMS serves as reference for the current time and can be set to any value. Media time will
// be incremented with respect to nowMS.
func writeChunkedSegment(ctx context.Context, log *slog.Logger, w http.ResponseWriter, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	vodFS fs.FS, a *asset, segmentPart string, nowMS int, tt *template.Template, isLast bool) error {

	log.Debug("writeChunkedSegment", "segmentPart", segmentPart)

	isTimeSubs, err := writeChunkedTimeSubsSegment(ctx, w, cfg, a, segmentPart, nowMS, tt, isLast)
	if isTimeSubs {
		return err
	}

	so, chunks, err := prepareChunks(log, vodFS, a, cfg, drmCfg, segmentPart, nowMS, isLast, nil)
	if err != nil {
		return err
	}
	defer so.bufs.release()

	err = setHeaders(w, so, segmentPart)
	if err != nil {
		return err
	}
	if isImage(segmentPart) {
		return nil
	}
	startTime, err := so.meta.presentationStart()
	if err != nil {
		return err
	}
	rep := so.meta.rep
	signs, err := c2paSegSigns(cfg, rep)
	if err != nil {
		return err
	}
	if signs {
		return writeC2PASegChunks(ctx, w, cfg, so.meta, chunks, startTime, rep.MediaTimescale, cfg.StartTimeS, nowMS)
	}
	return writeChunksPaced(ctx, w, chunks, startTime, rep.MediaTimescale, cfg.StartTimeS, nowMS)
}

// writeChunkedTimeSubsSegment returns true and delivers a generated time subtitle segment
// as chunks if the URL matches. The chunks have the same duration as the video chunks.
func writeChunkedTimeSubsSegment(ctx context.Context, w http.ResponseWriter, cfg *ResponseConfig, a *asset,
	segmentPart string, nowMS int, tt *template.Template, isLast bool) (bool, error) {
	tss, isTimeSubs, err := matchTimeSubsMediaSegment(cfg, a, segmentPart, nowMS)
	if !isTimeSubs {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	subsChunks, err := genTimeSubsChunks(tss, cfg, tt, isLast)
	if err != nil {
		return true, fmt.Errorf("genTimeSubsChunks: %w", err)
	}
	chunks := chunkSeq(subsChunks)
	if cfg.writesPrft() {
		chunks = cfg.addChunkPrfts(chunks, SUBS_TIME_TIMESCALE, 0)
	}
	// No Content-Length, since the chunks are sent as they become available.
	w.Header().Set("Content-Type", "application/mp4")
	return true, writeChunksPaced(ctx, w, chunks, tss.startMS, SUBS_TIME_TIMESCALE, cfg.StartTimeS, nowMS)
}

// writeChunksPaced writes the chunks of a segment as they become available timewise.
// startMediaTime is the start of the segment on the presentation timeline, in units of timescale.
//
// nowMS serves as reference for the current time and can be set to any value.
func writeChunksPaced(ctx context.Context, w http.ResponseWriter, chunks iter.Seq2[chunk, error],
	startMediaTime, timescale, startTimeS, nowMS int) error {
	startUnixMS := unixMS()
	chunkAvailTime := startMediaTime + startTimeS*timescale
	for chk, err := range chunks {
		if err != nil {
			return err
		}
		chunkAvailTime += int(chk.dur)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		chunkAvailMS := (chunkAvailTime*1000 + timescale - 1) / timescale // rounded up, to not be early
		if chunkAvailMS >= nowMS {
			nowUpdateMS := unixMS() - startUnixMS + nowMS
			if chunkAvailMS >= nowUpdateMS {
				sleepMS := chunkAvailMS - nowUpdateMS
				time.Sleep(time.Duration(sleepMS * 1_000_000))
			}
		}
		err := writeChunk(w, chk)
		if err != nil {
			return fmt.Errorf("writeChunk: %w", err)
		}
	}
	return nil
}

func writeSubSegment(ctx context.Context, log *slog.Logger, w http.ResponseWriter, cfg *ResponseConfig, drmCfg *drm.DrmConfig,
	vodFS fs.FS, a *asset, segmentPart string, subSegmentPart string, nowMS int, isLast bool) error {

	log.Debug("writeSubSegment", "segmentPart", segmentPart, "subSegmentPart", subSegmentPart)

	chunkIndex, err := strconv.Atoi(subSegmentPart)
	if err != nil {
		return fmt.Errorf("bad chunk index: %w", err)
	}
	if chunkIndex < 0 {
		return fmt.Errorf("non-positive chunk index: %d", chunkIndex)
	}

	// A Partial Segment becomes available before the segment, so the segment is made
	// without checking its availability, and the Partial Segment is checked below.
	segCfg := cfg
	if !isImage(segmentPart) {
		c := *cfg
		c.AvailabilityTimeOffsetS = math.Inf(1)
		segCfg = &c
	}
	so, chunks, err := prepareChunks(log, vodFS, a, segCfg, drmCfg, segmentPart, nowMS, isLast, &chunkIndex)
	if err != nil {
		return err
	}
	defer so.bufs.release()
	if !isImage(segmentPart) {
		if err := checkPartialSegmentAvailability(cfg, so.meta, chunkIndex, nowMS); err != nil {
			return err
		}
	}

	err = setHeaders(w, so, segmentPart)
	if err != nil {
		return err
	}
	if isImage(segmentPart) {
		return nil
	}

	// Only the requested chunk is made.
	for chk, err := range chunks {
		if err != nil {
			return fmt.Errorf("get chunk %d: %w", chunkIndex, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := writeChunk(w, chk); err != nil {
			return fmt.Errorf("writeChunk: %w", err)
		}
		return nil
	}
	return fmt.Errorf("get chunk %d: no chunk", chunkIndex)
}

// requestChunkDurS returns the chunk duration of rep for a request. That is the chunkdurssr_
// duration of the low-delay Adaptation Set of rep, if set, as the MPD signals it, and
// otherwise the chunkdur_ duration. It comes from the request, since the Representation
// data is shared by all requests.
func requestChunkDurS(cfg *ResponseConfig, rep *RepData) (*float64, error) {
	return adaptationSetChunkDurS(cfg, rep.adaptationSetID)
}

// adaptationSetChunkDurS returns the chunk duration of the Adaptation Set with id asID for
// a request: the chunkdurssr_ duration if it is a low-delay Adaptation Set, and otherwise
// the chunkdur_ duration.
func adaptationSetChunkDurS(cfg *ResponseConfig, asID *uint32) (*float64, error) {
	if cfg.SSRFlag && asID != nil {
		nextMap, _, err := parseSSRAS(cfg.SSRAS)
		if err != nil {
			return nil, fmt.Errorf("parse SSRAS: %w", err)
		}
		if _, isLowDelay := nextMap[*asID]; isLowDelay {
			chunkDurMap, err := parseChunkDurSSR(cfg.ChunkDurSSR)
			if err != nil {
				return nil, fmt.Errorf("parse ChunkDurSSR: %w", err)
			}
			if chunkDurS, ok := chunkDurMap[*asID]; ok {
				return &chunkDurS, nil
			}
		}
	}
	return cfg.ChunkDurS, nil
}

// checkPartialSegmentAvailability checks that the Partial Segment with sub-number subNr of the
// Segment Sequence of meta is available. Its MPD duration is the sequence duration divided by
// @k, which gives its MPD start time and availability start time (ISO/IEC 23009-1 5.3.9.7.1),
// and the availabilityTimeOffset applies to it as to any other segment.
func checkPartialSegmentAvailability(cfg *ResponseConfig, meta segMeta, subNr, nowMS int) error {
	chunkDurS, err := requestChunkDurS(cfg, meta.rep)
	if err != nil {
		return err
	}
	k, err := calculateK(uint64(meta.newDur), int(meta.timescale), chunkDurS)
	if err != nil {
		return err
	}
	nrParts := uint64(1)
	if k != nil {
		nrParts = *k
	}
	if uint64(subNr) >= nrParts {
		return fmt.Errorf("sub-number %d with @k=%d: %w", subNr, nrParts, errNotFound)
	}
	mediaRef := uint64(cfg.StartTimeS) * uint64(meta.timescale)
	partStart := meta.newTime + mediaRef + uint64(subNr)*uint64(meta.newDur)/nrParts
	partEnd := meta.newTime + mediaRef + uint64(subNr+1)*uint64(meta.newDur)/nrParts
	return cfg.checkSegmentTime(float64(partStart)/float64(meta.timescale), float64(partEnd)/float64(meta.timescale),
		float64(nowMS)*0.001)
}

func unixMS() int {
	return int(time.Now().UnixMilli())
}

type chunk struct {
	styp *mp4.StypBox
	frag *mp4.Fragment
	dur  uint64 // in media timescale
}

func createChunk(styp *mp4.StypBox, trackID, seqNr uint32) chunk {
	frag, _ := mp4.CreateFragment(seqNr, trackID)
	return chunk{
		styp: styp,
		frag: frag,
		dur:  0,
	}
}

// newTrunVersion returns the trun version of the fragments that livesim2 makes for a track whose
// segments have trun version segVersion. CMAF uses version 0 with composition offsets only
// together with an edit list, and version 1 without one. Version 1 is also what mp4ff's
// CreateFragment and Fragment.Reset make.
func newTrunVersion(hasEditList bool, segVersion byte) byte {
	if segVersion == 0 && hasEditList {
		return 0
	}
	return 1
}

// chunkSegment splits a segment into chunks of specified duration, and returns them as an iterator.
// The first chunk gets an styp box if one is available in the incoming segment.
// If chunkIndex is non-nil, only the chunk at that specific index (0-based) is made.
// If enc is non-nil, the chunks are encrypted with it, in order.
//
// The chunks are made one at a time in a single fragment, which is reset for the next
// chunk, so that its boxes and encryption boxes are allocated only once. A chunk may
// therefore only be used until the iteration continues.
//
// CTA-608 captions (timecc608) need no handling here: prepareChunks calls
// genLiveSegment first, which injects the per-frame SEI into the whole segment's
// video samples (applyCC608) before this function runs. The FullSamples read below
// therefore already carry their caption SEI, and each chunk inherits its share (the
// per-second cues are self-contained per segment and reassembled by the receiver in
// presentation order across the chunks). Re-injecting here would duplicate the SEI.
func chunkSegment(init *mp4.InitSegment, seg *mp4.MediaSegment, segMeta segMeta, chunkDur int, chunkIndex *int,
	enc *mp4.FragmentEncryptor) (iter.Seq2[chunk, error], error) {
	trex := init.Moov.Mvex.Trex
	nrSamples := 0
	for _, f := range seg.Fragments {
		for _, trun := range f.Moof.Traf.Truns {
			nrSamples += int(trun.SampleCount())
		}
	}
	fs := make([]mp4.FullSample, 0, nrSamples)
	for _, f := range seg.Fragments {
		var err error
		fs, err = f.AppendFullSamples(fs, trex)
		if err != nil {
			return nil, err
		}
	}
	// ends[k] is the index in fs after the last sample of chunk k.
	var ends []int
	var totalDur = 0
	sampleDecodeTime := segMeta.newTime
	for i := range fs {
		fs[i].DecodeTime = sampleDecodeTime
		sampleDecodeTime += uint64(fs[i].Dur)
		totalDur += int(fs[i].Dur)
		if totalDur < chunkDur*(len(ends)+1) && i < len(fs)-1 {
			continue
		}
		ends = append(ends, i+1)
	}
	first, last := 0, len(ends)-1
	if chunkIndex != nil {
		if *chunkIndex >= len(ends) {
			return nil, fmt.Errorf("chunk %d %w", *chunkIndex, errNotFound)
		}
		first, last = *chunkIndex, *chunkIndex
	}
	trackID := init.Moov.Trak.Tkhd.TrackID
	trunVersion := newTrunVersion(init.Moov.Trak.Edts != nil, seg.Fragments[0].Moof.Traf.Trun.Version)

	return func(yield func(chunk, error) bool) {
		var frag *mp4.Fragment
		for k := first; k <= last; k++ {
			var err error
			if frag == nil {
				frag, err = mp4.CreateFragment(segMeta.newNr, trackID)
			} else {
				err = frag.Reset(segMeta.newNr)
			}
			if err != nil {
				yield(chunk{}, fmt.Errorf("chunk %d: %w", k, err))
				return
			}
			frag.Moof.Traf.Trun.Version = trunVersion
			start := 0
			if k > 0 {
				start = ends[k-1]
			}
			samples := fs[start:ends[k]]
			// The samples share the segment data without copying it, and encryption
			// changes it in place, as it does for an unchunked segment.
			frag.AddFullSamples(samples)
			if enc != nil {
				if err := enc.EncryptFragment(frag); err != nil {
					yield(chunk{}, fmt.Errorf("encrypt chunk %d: %w", k, err))
					return
				}
			}
			chk := chunk{frag: frag}
			if k == 0 {
				chk.styp = seg.Styp
			}
			lastSample := samples[len(samples)-1]
			chk.dur = lastSample.DecodeTime + uint64(lastSample.Dur) - samples[0].DecodeTime
			if !yield(chk, nil) {
				return
			}
		}
	}, nil
}

// chunkSeq returns an iterator over a slice of chunks.
func chunkSeq(chunks []chunk) iter.Seq2[chunk, error] {
	return func(yield func(chunk, error) bool) {
		for _, chk := range chunks {
			if !yield(chk, nil) {
				return
			}
		}
	}
}

func writeChunk(w http.ResponseWriter, chk chunk) error {
	if chk.styp != nil {
		err := chk.styp.Encode(w)
		if err != nil {
			return err
		}
	}
	err := chk.frag.Encode(w)
	if err != nil {
		return err
	}
	flusher := w.(http.Flusher)
	flusher.Flush()
	return nil
}

// shiftStppTime shifts the baseMediaDecodeTime and the TTML timestamps in an stpp segment.
// Both stpp text and stpp image with embedded images as sub samples are supported.
// Note that other "timestamps" that matches the pattern hh:mm:ss[.mmm] will also be shifted.
func shiftStppTimes(seg *mp4.MediaSegment, timescale uint32, timeShift uint64, newNr uint32) error {
	nrFrags := len(seg.Fragments)
	if nrFrags != 1 {
		return fmt.Errorf("not 1 but %d fragments", nrFrags)
	}
	frag := seg.Fragments[0]
	frag.Moof.Mfhd.SequenceNumber = newNr
	traf := frag.Moof.Traf
	oldTime := traf.Tfdt.BaseMediaDecodeTime()
	traf.Tfdt.SetBaseMediaDecodeTime(oldTime + timeShift)
	samples, err := frag.GetFullSamples(nil)
	if err != nil {
		return fmt.Errorf("getFullSamples: %w", err)
	}
	if len(samples) != 1 {
		return fmt.Errorf("not 1 but %d samples in stpp file", len(samples))
	}
	data := samples[0].Data
	timeShiftMS := uint64(math.Round(float64(timeShift) / float64(timescale) * 1000.0))
	var subs *mp4.SubsBox
	for _, c := range traf.Children {
		if c.Type() == "subs" {
			subs = c.(*mp4.SubsBox)
		}
	}
	var newData []byte
	if subs != nil {
		if len(subs.Entries) != 1 {
			return fmt.Errorf("not 1 but %d subs entries in stpp file", len(subs.Entries))
		}
		ttmlSize := subs.Entries[0].SubSamples[0].SubsampleSize
		ttmlData := data[:ttmlSize]
		newTTMLData, err := shiftTTMLTimestamps(ttmlData, timeShiftMS)
		if err != nil {
			return fmt.Errorf("shiftTTMLTimestamps: %w", err)
		}
		subs.Entries[0].SubSamples[0].SubsampleSize = uint32(len(newTTMLData))
		newData = append(newTTMLData, data[ttmlSize:]...)
	} else {
		newData, err = shiftTTMLTimestamps(data, timeShiftMS)
		if err != nil {
			return fmt.Errorf("shiftTTMLTimestamps: %w", err)
		}
	}
	newSize := uint32(len(newData))
	tfhd := frag.Moof.Traf.Tfhd
	if tfhd.HasDefaultSampleSize() {
		tfhd.DefaultSampleSize = newSize
	}
	trun := frag.Moof.Traf.Trun
	if trun.HasSampleSize() {
		trun.Samples[0].Size = newSize
	}
	mdat := frag.Mdat
	mdat.Data = []byte(newData)
	return nil
}

var timeExp = regexp.MustCompile(`(?P<hours>\d\d+):(?P<minutes>\d\d):(?P<seconds>\d\d)(?P<milliseconds>\.\d\d\d)?`)

// shiftTTMLTimestamps shifts the begin and end timestamps in a TTML file.
func shiftTTMLTimestamps(data []byte, timeShiftMS uint64) ([]byte, error) {
	str := string(data)
	idxMatches := timeExp.FindAllStringIndex(str, -1)
	if len(idxMatches) == 0 {
		return data, nil
	}
	b := strings.Builder{}
	b.WriteString(str[:idxMatches[0][0]])
	for i, idxPair := range idxMatches {
		if i > 0 {
			b.WriteString(str[idxMatches[i-1][1]:idxPair[0]])
		}
		newTimestamp := shiftTimestamp(str[idxPair[0]:idxPair[1]], timeShiftMS)
		b.WriteString(newTimestamp)
	}
	b.WriteString(str[idxMatches[len(idxMatches)-1][1]:])
	return []byte(b.String()), nil
}

// shiftTimestamp shifts a timestamp of the form hh:mm:ss.mmm by milliseconds.
// The millisecond part of timestamp is optional, but will always be present in the output.
func shiftTimestamp(timestamp string, timeshiftMS uint64) string {
	match := timeExp.FindStringSubmatch(timestamp)
	hours, _ := strconv.Atoi(match[1])
	minutes, _ := strconv.Atoi(match[2])
	seconds, _ := strconv.Atoi(match[3])
	milliseconds := 0
	if match[4] != "" {
		milliseconds, _ = strconv.Atoi(match[4][1:]) // Skip the fraction "." start
	}
	totalMS := uint64(hours)*3600000 + uint64(minutes)*60000 + uint64(seconds)*1000 + uint64(milliseconds)
	newTotalMS := totalMS + timeshiftMS
	newHours := newTotalMS / 3600000
	newMinutes := (newTotalMS % 3600000) / 60000
	newSeconds := (newTotalMS % 60000) / 1000
	newMilliseconds := newTotalMS % 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", newHours, newMinutes, newSeconds, newMilliseconds)
}
