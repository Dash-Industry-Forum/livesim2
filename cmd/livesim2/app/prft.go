// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"iter"
	"math"
	"slices"

	"github.com/Eyevinn/mp4ff/mp4"
)

// The prft_1 option writes a ProducerReferenceTimeBox (prft, ISO/IEC 14496-12 8.14.5) in front of
// each media segment, or of each chunk when the segments are chunked. livesim2 acts as a live encoder
// into which every frame enters at its time on the live timeline, and out of which a segment or chunk
// comes when its last frame has entered. The box gives the media time of the first presented frame,
// and the UTC time when that frame entered the encoder. That is calculated from the media time, and not
// read from the clock, so that every request for a segment gives the same bytes. All tracks have the
// same relation between presentation time and UTC time, which the MPD signals in ProducerReferenceTime.
//
// The CMAF ingester writes the boxes unless prft_0 is set, since DASH-IF Live Media Ingest 1.2
// requires them (clause 6.2 item 21, https://dashif.org/Ingest/#interface-1-requirements).

// writesPrft tells if prft boxes are written in front of segments and chunks.
func (rc *ResponseConfig) writesPrft() bool {
	return rc.Prft != nil && *rc.Prft
}

// addPrft puts a prft box first in frag, where it replaces any prft box from the VoD asset.
// The presentation time zero of the track is at editListOffset on its media timeline, and is
// the availabilityStartTime. trex may be nil if all sample values are in the fragment.
func (rc *ResponseConfig) addPrft(frag *mp4.Fragment, trex *mp4.TrexBox, timescale uint32, editListOffset int64) {
	traf := frag.Moof.Traf
	mediaTime := earliestMediaTime(traf, trex)
	encoderInput := int64(mediaTime) - editListOffset + int64(rc.StartTimeS)*int64(timescale)
	prft := mp4.CreatePrftBox(1, mp4.PrftTimeEncoderInput, traf.Tfhd.TrackID,
		ntpFromMediaTime(encoderInput, timescale), mediaTime)
	removePrfts(frag)
	frag.Children = slices.Insert(frag.Children, 0, mp4.Box(prft))
	frag.Prft = prft
	frag.Prfts = []*mp4.PrftBox{prft}
}

// addSegmentPrft puts a prft box in front of the first fragment of a segment that is sent as a whole.
func (rc *ResponseConfig) addSegmentPrft(seg *mp4.MediaSegment, trex *mp4.TrexBox, timescale uint32, editListOffset int64) {
	for _, frag := range seg.Fragments[1:] {
		removePrfts(frag)
	}
	rc.addPrft(seg.Fragments[0], trex, timescale, editListOffset)
}

// addChunkPrfts puts a prft box in front of each chunk.
func (rc *ResponseConfig) addChunkPrfts(chunks iter.Seq2[chunk, error], timescale uint32, editListOffset int64) iter.Seq2[chunk, error] {
	return func(yield func(chunk, error) bool) {
		for chk, err := range chunks {
			if err == nil {
				rc.addPrft(chk.frag, nil, timescale, editListOffset)
			}
			if !yield(chk, err) {
				return
			}
		}
	}
}

func removePrfts(frag *mp4.Fragment) {
	frag.Children = slices.DeleteFunc(frag.Children, func(b mp4.Box) bool { return b.Type() == "prft" })
	frag.Prft, frag.Prfts = nil, nil
}

// earliestMediaTime returns the media time of the first sample of traf in presentation order.
func earliestMediaTime(traf *mp4.TrafBox, trex *mp4.TrexBox) uint64 {
	decodeTime := int64(traf.Tfdt.BaseMediaDecodeTime())
	earliest := int64(math.MaxInt64)
	for _, trun := range traf.Truns {
		trun.AddSampleDefaultValues(traf.Tfhd, trex)
		for _, s := range trun.Samples {
			earliest = min(earliest, decodeTime+int64(s.CompositionTimeOffset))
			decodeTime += int64(s.Dur)
		}
	}
	if earliest == math.MaxInt64 { // no samples
		earliest = decodeTime
	}
	return uint64(max(earliest, 0))
}

// ntpFromMediaTime returns the NTP time of t, which is in units of timescale since the epoch.
// It uses integers only, since a float64 cannot hold the time since the epoch with the
// resolution of a media timescale.
func ntpFromMediaTime(t int64, timescale uint32) mp4.NTP64 {
	ts := uint64(timescale)
	sinceNTPEpoch := uint64(t + mp4.NTPEpochOffset*int64(timescale))
	return mp4.NTP64(sinceNTPEpoch/ts<<32 | sinceNTPEpoch%ts<<32/ts)
}
