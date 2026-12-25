package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Dash-Industry-Forum/livesim2/pkg/chunkparser"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

// Receiver is a receiver of CMAF segments.
// There may be parallel full streams with their own set of tracks (streams).
type Receiver struct {
	ctx        context.Context
	prefix     string
	storage    string
	streamsMu  sync.Mutex        // protects streams
	streams    map[string]stream // mapped by stream.id()
	channelMgr *ChannelMgr
}

func NewReceiver(ctx context.Context, opts *Options, cfg *Config) (*Receiver, error) {
	r := &Receiver{
		ctx:        ctx,
		prefix:     opts.prefix,
		storage:    opts.storage,
		streams:    make(map[string]stream),
		channelMgr: NewChannelMgr(cfg, uint32(opts.timeShiftBufferDepthS), uint32(opts.receiveNrRawSegments)),
	}
	return r, nil
}

// WaitAll waits for all channel goroutines to finish.
// Should be called after context cancellation to ensure clean shutdown.
func (r *Receiver) WaitAll() {
	r.channelMgr.WaitAll()
}

// addStreamIfNew registers a stream at its first request, creates its directory, and loads the
// init segment stored by an earlier run, if any. Parallel requests wait until that is done.
func (r *Receiver) addStreamIfNew(log *slog.Logger, ch *channel, stream stream) error {
	r.streamsMu.Lock()
	defer r.streamsMu.Unlock()
	if _, ok := r.streams[stream.id()]; ok {
		return nil
	}
	log.Info("New stream", "streamId", stream.id(), "mediaType", stream.mediaType)
	err := os.MkdirAll(stream.trDir, 0755)
	if err != nil {
		return err
	}
	r.streams[stream.id()] = stream
	err = findAndProcessOrigInitSegment(log, ch, stream)
	if err != nil {
		log.Error("Failed to find and process original init segment", "err", err)
	}
	return nil
}

// SegmentHandlerFunc is a handler for receiving segments, but will also accept MPDs (extension .mpd).
func (r *Receiver) SegmentHandlerFunc(w http.ResponseWriter, req *http.Request) {
	// Extract the path and filename from URL
	// Drop the first part that should be /upload or similar as specified by prefix.
	path := strings.TrimPrefix(req.URL.Path, r.prefix)
	slog.Debug("Trimmed path", "path", path)
	if chName, ok := matchMPD(path); ok {
		handleMPD(w, req, r.storage, chName)
		return
	}
	stream, ok, err := findStreamMatch(r.storage, path)
	if err != nil {
		slog.Error("Insecure stream path", "path", path, "err", err)
		http.Error(w, "Insecure stream path", http.StatusBadRequest)
		return
	}
	if !ok {
		slog.Error("Failed to find valid stream", "path", path)
		http.Error(w, "Failed to find valid stream", http.StatusBadRequest)
		return
	}
	ch := r.channelMgr.GetOrAddChannel(r.ctx, stream.chName, stream.chDir)
	if ch.ignore {
		slog.Debug("Dropping stream", "chName", stream.chName, "path", path)
		discardUpload(w, req, http.StatusOK)
		return
	}
	log := slog.Default().With(
		"chName", stream.chName,
		"trName", stream.trName,
	)
	if ch.authUser != "" || ch.authPswd != "" {
		user, pswd, ok := req.BasicAuth()
		if !ok || user != ch.authUser || pswd != ch.authPswd {
			log.Error("Unauthorized", "user", user, "chName", stream.chName)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}
	repCfg, ok := ch.repsCfg[stream.trName]
	if ok && repCfg.Ignore {
		log.Debug("Ignoring representation")
		discardUpload(w, req, http.StatusOK)
		return
	}
	err = r.addStreamIfNew(log, ch, stream)
	if err != nil {
		log.Error("Failed to create directory", "err", err)
		http.Error(w, "Failed to create directory", http.StatusInternalServerError)
		return
	}
	defer func() {
		log.Debug("Closing body", "url", path)
		err := req.Body.Close()
		if err != nil {
			log.Error("Failed to close request body", "err", err)
		}
	}()
	log.Debug("Headers", "path", path, "headers", req.Header)

	var contentLength uint32
	if req.Header.Get("Content-Length") != "" {
		cL, err := strconv.ParseUint(req.Header.Get("Content-Length"), 10, 32)
		if err != nil {
			log.Error("Failed to parse Content-Length", "err", err)
			http.Error(w, "Failed to parse Content-Length", http.StatusBadRequest)
			return
		}
		contentLength = uint32(cL)
	}

	var ofh *os.File
	var filePath string

	trName := stream.trName
	// A request can carry an init segment and several media segments, such as when a whole
	// track is sent in one request. Each is stored in its own file. The values of the master
	// track are read at the start of each media segment, since the first segments of the
	// master track set them.
	var masterTimescale, masterSegDur uint32
	var masterTimeShift int64
	var trackTimeShift int64 // masterTimeShift in the incoming timescale of the track
	rsd := &recSegData{name: trName}
	var sidxs sidxSizes // sidx boxes of the media segment

	// finishSegment closes the file of the media segment being received, which is then
	// complete, and passes the segment to the channel.
	finishSegment := func() {
		if ofh == nil {
			return
		}
		finalClose(ofh)
		ofh = nil
		if rsd.chunkNr > 0 {
			rsd.isComplete = true
			rsd.dur = rsd.totDur
			if masterSegDur != 0 && !rsd.isLmsg {
				warnIfShortSegment(log, ch.getTrData(trName), rsd, masterSegDur, masterTimescale)
			}
			ch.addCompleteSegData(*rsd)
		}
		rsd = &recSegData{name: trName}
	}
	// The media segment being received is complete when a styp box starts a new segment, an
	// ftyp or moov box starts an init segment, or an mfra box ends the stream. Media that
	// follows an init segment in the same request must start with a styp box that starts a
	// segment, since the segments of the request cannot be told apart otherwise.
	afterInit := false
	boxCallback := func(boxType string, box []byte) error {
		switch boxType {
		case "ftyp", "mfra":
			finishSegment()
		case "moov":
			finishSegment()
			afterInit = true
		case "styp":
			starts, err := startsSegment(box)
			if err != nil {
				return err
			}
			if starts {
				finishSegment()
				afterInit = false
				return nil
			}
			if afterInit {
				return fmt.Errorf("%w: its styp box starts a CMAF chunk or fragment", errNoSegmentStart)
			}
		case "sidx", "ssix", "prft", "emsg", "moof":
			if afterInit {
				return fmt.Errorf("%w: it starts with a %s box", errNoSegmentStart, boxType)
			}
		}
		return nil
	}

	defaultDur := new(uint32(0))

	nrReceived := 0 // Bytes received, which may differ from those written if the segment is changed
	chunkParserCallback := func(cd chunkparser.ChunkData) error {
		nrReceived += len(cd.Data)
		// Set ofh to the write file output and then write data
		data := cd.Data // Used so that you can overwrite cd.Data when needed
		if cd.IsInitSegment {
			var err error
			filePath, err = joinAbsPathSecurely(stream.trDir, fmt.Sprintf("%s%s", "init", stream.ext))
			if err != nil {
				return fmt.Errorf("insecure init segment path: %w", err)
			}
			err = os.MkdirAll(stream.trDir, 0755)
			if err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}
			log.Debug("Init segment received", "filePath", filePath)
			ofh, err = os.Create(filePath)
			if err != nil {
				return fmt.Errorf("failed to create file: %w", err)
			}
			data, err = processInitSegment(log, ch, stream, data, false /* isOrg */)
			if err != nil {
				return fmt.Errorf("failed to process init segment: %w", err)
			}
		} else {
			sr := bits.NewFixedSliceReader(cd.Data)
			chunk, err := mp4.DecodeFileSR(sr, mp4.WithDecodeFlags(mp4.DecFileFlags(mp4.DecModeLazyMdat)))
			if err != nil {
				return fmt.Errorf("%w: failed to decode chunk %d: %w", errBadBoxes, rsd.chunkNr, err)
			}
			if len(chunk.Segments) == 0 && chunk.Mfra != nil {
				// An mfra box after the last segment ends the stream (DASH-IF Ingest 6.2 item 7).
				// FFmpeg also writes one at the end of fragmented MP4 output.
				log.Debug("mfra box received")
				return nil
			}
			if len(chunk.Segments) == 0 || len(chunk.Segments[0].Fragments) == 0 {
				return fmt.Errorf("no segments or fragments in chunk")
			}
			log.Debug("Media chunk received", "chunkNr", rsd.chunkNr, "chName", stream.chName, "trName", trName)
			moof := chunk.Segments[0].Fragments[0].Moof
			inSizes := boxSizes(chunk.Children)
			trd := ch.getTrData(trName)
			if trd == nil {
				return fmt.Errorf("failed to find track data trName: %s", trName)
			}
			trex := trd.init.Moov.Mvex.Trex
			*defaultDur = trex.DefaultSampleDuration
			tfhd := moof.Traf.Tfhd
			if tfhd.DefaultSampleDuration != 0 {
				*defaultDur = tfhd.DefaultSampleDuration
			}
			if trd.timeScaleOut != trd.timeScaleIn {
				*defaultDur = uint32(rescale(int64(*defaultDur), trd.timeScaleIn, trd.timeScaleOut))
			}

			if rsd.chunkNr == 0 {
				sidxs = sidxSizes{}
				ch.mu.RLock()
				masterTimescale = ch.masterTimescale
				masterSegDur = ch.masterSegDuration
				masterTimeShift = ch.masterTimeShift
				rsd.isShifted = ch.isShifted()
				ch.mu.RUnlock()
				trackTimeShift = 0
				if masterTimeShift != 0 {
					trackTimeShift = rescale(masterTimeShift, masterTimescale, trd.timeScaleIn)
				}
				// The file is named by the outgoing sequence number. That is the incoming
				// sequence number less startNr, or, once the channel has found that this does
				// not fit the media times, the shifted time divided by the segment duration.
				rsd.seqNrIn = moof.Mfhd.SequenceNumber
				rsd.seqNr = rsd.seqNrIn - uint32(ch.startNr)
				if rsd.isShifted {
					t := int64(moof.Traf.Tfdt.BaseMediaDecodeTime()) + trackTimeShift
					rsd.seqNr = segNrFromTime(t, trd.timeScaleIn, masterSegDur, masterTimescale)
					log.Debug("SeqNr from time", "seqNrIn", rsd.seqNrIn, "seqNr", rsd.seqNr)
				}
				filePath, err = joinAbsPathSecurely(stream.trDir, fmt.Sprintf("%d%s", rsd.seqNr, stream.ext))
				if err != nil {
					return fmt.Errorf("insecure media segment path: %w", err)
				}
				ofh, err = os.Create(filePath)
				if err != nil {
					return fmt.Errorf("failed to create file: %w", err)
				}

				if styp := chunk.Segments[0].Styp; styp != nil {
					for _, brand := range styp.CompatibleBrands() {
						switch brand {
						case "lmsg": // Last segment of a live stream
							rsd.isLmsg = true
						case "slat": // According to DASH-IF CMAF Ingest spec Section 6.2
							rsd.isSlate = true
						default:
							// Not interesting
						}
					}
				}
				ch.mu.RLock()
				maxNrBufSegs := ch.maxNrBufSegs
				ch.mu.RUnlock()
				if maxNrBufSegs > 0 {
					deleteSegPath, err := joinAbsPathSecurely(stream.trDir, fmt.Sprintf("%d%s", rsd.seqNr-maxNrBufSegs, stream.ext))
					if err != nil {
						return fmt.Errorf("insecure delete segment path: %w", err)
					}
					if fileExists(deleteSegPath) {
						log.Debug("Deleting old segment", "path", deleteSegPath)
						err = os.Remove(deleteSegPath)
						if err != nil {
							log.Warn("Failed to delete old segment", "path", deleteSegPath, "err", err)
						}
					}
				}
			}
			// Every chunk has a time of its own, so all of them are shifted and rescaled.
			toOutTime := func(t uint64) uint64 {
				return uint64(rescale(int64(t)+trackTimeShift, trd.timeScaleIn, trd.timeScaleOut))
			}
			inTime := moof.Traf.Tfdt.BaseMediaDecodeTime()
			outTime := toOutTime(inTime)
			if outTime != inTime {
				log.Debug("Time change", "inTime", inTime, "outTime", outTime, "seqNr", rsd.seqNr)
				setTfdtTime(moof.Traf.Tfdt, outTime)
			}
			for _, child := range chunk.Children {
				switch box := child.(type) {
				case *mp4.PrftBox:
					setPrftMediaTime(box, toOutTime(box.MediaTime))
				case *mp4.EmsgBox:
					shiftEmsg(box, masterTimeShift, masterTimescale)
				case *mp4.SidxBox:
					shiftSidx(box, masterTimeShift, masterTimescale)
				}
			}
			if rsd.chunkNr == 0 {
				rsd.dts = outTime
			}
			if moof.Mfhd.SequenceNumber != rsd.seqNr {
				log.Debug("Sequence number changed", "oldSeqNr", rsd.seqNr, "newSeqNr", moof.Mfhd.SequenceNumber)
				moof.Mfhd.SequenceNumber = rsd.seqNr
			}
			if trd.timeScaleOut != trd.timeScaleIn && moof.Traf.Trun.HasSampleDuration() {
				for i := range moof.Traf.Trun.Samples {
					s := &moof.Traf.Trun.Samples[i]
					s.Dur = uint32(rescale(int64(s.Dur), trd.timeScaleIn, trd.timeScaleOut))
				}
			}
			dur := uint32(moof.Traf.Trun.Duration(*defaultDur))
			rsd.nrSamples += uint16(moof.Traf.Trun.SampleCount())
			ch.addChunkData(*rsd)
			log.Debug("Media chunk processed", "chunkNr", rsd.chunkNr, "dur", dur)
			rsd.chunkNr++
			rsd.totDur += dur
			if rsd.isShifted || trd.timeScaleIn != trd.timeScaleOut {
				if err = sidxs.addChunk(chunk.Children, inSizes); err != nil {
					return fmt.Errorf("failed to change chunk: %w", err)
				}
				if err = sidxs.rewrite(ofh); err != nil {
					return fmt.Errorf("failed to change stored chunk: %w", err)
				}
				data, err = encodeChunk(chunk)
				if err != nil {
					return fmt.Errorf("failed to encode chunk: %w", err)
				}
			}
		}
		n, err := ofh.Write(data)
		if err != nil {
			return fmt.Errorf("failed to write chunk: %w", err)
		}
		log.Info("Wrote segment", "name", filepath.Base(ofh.Name()), "nrBytes", n)
		if n != len(data) {
			return fmt.Errorf("failed to write all chunk bytes %d of %d", n, len(data))
		}
		if cd.IsInitSegment {
			// The parser sends the init segment whole.
			finalClose(ofh)
			ofh = nil
			return nil
		}
		rsd.totSize += uint32(n)
		return nil
	}

	log.Debug("Receiving file", "url", path, "contentLength", contentLength, "totSize", rsd.totSize)
	const maxBufSize = 200 * 1024 * 1024 // 200MB
	if contentLength > maxBufSize {
		log.Error("Content-Length exceeds maximum buffer size", "contentLength", contentLength, "maxBufSize", maxBufSize)
		http.Error(w, "Content-Length too large", http.StatusRequestEntityTooLarge)
		return
	}
	// The buffer grows with the data that arrives, so neither a Content-Length nor the size
	// in a box header allocates memory before the data is there.
	const initialBufSize = 64 * 1024
	buf := make([]byte, initialBufSize)
	if ch.receiveNrRaws == 0 {
		p := chunkparser.NewMP4ChunkParser(req.Body, buf, chunkParserCallback)
		p.SetMaxChunkSize(maxBufSize)
		p.SetBoxCallback(boxCallback)
		err = p.Parse()
		if err == nil && contentLength > 0 && nrReceived != int(contentLength) {
			err = fmt.Errorf("received %d of %d bytes: %w", nrReceived, contentLength, io.ErrUnexpectedEOF)
		}
		if err != nil {
			if ofh != nil {
				// Do not keep the part of the segment that was written before the error.
				// Segments of the request that were complete before it are kept.
				finalClose(ofh)
				if rmErr := os.Remove(filePath); rmErr != nil {
					log.Warn("Failed to remove incomplete file", "path", filePath, "err", rmErr)
				}
			}
			if errors.Is(err, chunkparser.ErrChunkTooLarge) {
				log.Error("Chunk too large", "err", err)
				http.Error(w, "Chunk too large", http.StatusRequestEntityTooLarge)
				return
			}
			if errors.Is(err, errNoSegmentStart) {
				log.Error("Segments cannot be found", "err", err)
				http.Error(w, "The segments after the CMAF header in a request must start with a styp box "+
					"that starts a segment, since they cannot be told apart otherwise. Send each segment "+
					"in a request of its own, or start each with such a styp box.", http.StatusBadRequest)
				return
			}
			if errors.Is(err, chunkparser.ErrBoxSize) {
				log.Error("Box size not accepted", "err", err)
				http.Error(w, "A box has size 0 (to the end of the file), size 1 (64-bit size) or another size "+
					"below 8. Each box must have its size in the 32-bit size field.", http.StatusBadRequest)
				return
			}
			if errors.Is(err, errBadBoxes) {
				log.Error("Boxes cannot be decoded", "err", err)
				http.Error(w, "The MP4 boxes cannot be decoded", http.StatusBadRequest)
				return
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				// The upload ended inside a box, so the segment is incomplete. With a 400 response,
				// the ingest source should send it again (DASH-IF Ingest §4, items 14 and 19).
				log.Error("Incomplete segment", "err", err)
				http.Error(w, "Incomplete segment", http.StatusBadRequest)
				return
			}
			log.Error("Failed to parse MP4 chunk", "err", err)
			http.Error(w, "Failed to parse MP4 chunk", http.StatusInternalServerError)
			return
		}
		finishSegment()
		w.WriteHeader(http.StatusOK)
		return
	}
	// Receive raw segments
	nrRead := 0
	nrWritten := 0
	ch.mu.Lock()
	trD, ok := ch.trDatas[stream.trName]
	if !ok {
		log.Debug("New raw track data")
		trD = &trData{name: stream.trName}
		ch.trDatas[stream.trName] = trD
	}
	nrSegsReceived := trD.nrSegsReceived
	ch.mu.Unlock()

	if nrSegsReceived >= ch.receiveNrRaws && (contentLength == 0 || contentLength >= 4096) {
		log.Debug("Max number of raw segments received. Will not store.", "nrSegsReceived",
			nrSegsReceived, "receiveNrRaws", ch.receiveNrRaws)
		err = req.Body.Close()
		if err != nil {
			log.Error("Failed to close request body", "err", err)
		}
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	fileName := fmt.Sprintf("%s_%d%s", stream.trName, nrSegsReceived, stream.ext)
	if contentLength != 0 && contentLength < 4096 {
		fileName = fmt.Sprintf("%s_init_%d%s", stream.trName, nrSegsReceived, stream.ext)
	}
	filePath, err = joinAbsPathSecurely(stream.trDir, fileName)
	if err != nil {
		log.Error("Insecure raw segment path", "err", err)
		http.Error(w, "Insecure raw segment path", http.StatusBadRequest)
		return
	}
	log.Info("Receiving raw segment", "url", path, "filePath", filePath, "size", contentLength)
	ofh, err = os.Create(filePath)
	if err != nil {
		log.Error("Failed to create file", "err", err)
		http.Error(w, "Failed to create file", http.StatusBadRequest)
		return
	}
	defer finalClose(ofh)
	for {
		n, err := req.Body.Read(buf)
		if err != nil && err != io.EOF {
			log.Error("Failed to read request body", "err", err)
			http.Error(w, "Failed to read request body", http.StatusBadRequest)
			return
		}
		eof := err == io.EOF
		if n == 0 && eof {
			break
		}

		nrRead += n
		nOut, err := ofh.Write(buf[:n])
		if err != nil {
			log.Error("Failed to write file", "err", err)
			http.Error(w, "Failed to write file", http.StatusInternalServerError)
		}
		nrWritten += nOut
		if nOut != n {
			log.Error("Failed to write all bytes", "nOut", nOut, "n", n)
			http.Error(w, "Failed to write all bytes", http.StatusInternalServerError)
		}
		if eof {
			break
		}
	}
	ch.mu.Lock()
	trD.nrSegsReceived++
	ch.mu.Unlock()
}

// rescale converts t between timescales, rounding towards zero. It does not calculate the
// product t*to, which overflows for times since 1970 in timescales such as 90000.
func rescale(t int64, from, to uint32) int64 {
	if from == to {
		return t
	}
	f, o := int64(from), int64(to)
	return t/f*o + t%f*o/f
}

// encodeChunk returns all boxes of a chunk in the order they were received. The segments of
// chunk do not include a sidx box that has no styp box before it.
func encodeChunk(chunk *mp4.File) ([]byte, error) {
	for _, seg := range chunk.Segments {
		for _, frag := range seg.Fragments {
			if frag.Moof == nil || frag.Mdat == nil {
				return nil, fmt.Errorf("fragment without moof or mdat")
			}
			frag.SetTrunDataOffsets() // the size of the moof box may have changed
		}
	}
	chunk.FragEncMode = mp4.EncModeBoxTree
	sw := bits.NewFixedSliceWriter(int(chunk.Size()))
	if err := chunk.EncodeSW(sw); err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

// setTfdtTime sets the time of a tfdt box. A version 1 box keeps its version, also if the time
// fits in version 0, since boxes must not shrink.
func setTfdtTime(tfdt *mp4.TfdtBox, t uint64) {
	version := tfdt.Version
	tfdt.SetBaseMediaDecodeTime(t)
	tfdt.Version = max(tfdt.Version, version)
}

// shiftEmsg adds timeShift, which is in timescale, to the presentation time of an emsg box. The
// time in a version 0 box is relative to the segment, so it is not changed.
func shiftEmsg(emsg *mp4.EmsgBox, timeShift int64, timescale uint32) {
	if timeShift == 0 || emsg.Version == 0 {
		return
	}
	emsg.PresentationTime += uint64(rescale(timeShift, timescale, emsg.TimeScale))
}

// shiftSidx adds timeShift, which is in timescale, to the earliest presentation time of a sidx box.
func shiftSidx(sidx *mp4.SidxBox, timeShift int64, timescale uint32) {
	if timeShift == 0 {
		return
	}
	sidx.EarliestPresentationTime += uint64(rescale(timeShift, timescale, sidx.Timescale))
	if sidx.EarliestPresentationTime > math.MaxUint32 {
		sidx.Version = 1 // version 0 has 32-bit times
	}
}

// setPrftMediaTime sets the media time of a prft box, and the box version that its size needs.
// The NTP time is kept, since it is the time of the same frame.
func setPrftMediaTime(prft *mp4.PrftBox, mediaTime uint64) {
	prft.MediaTime = mediaTime
	if mediaTime > math.MaxUint32 {
		prft.Version = 1 // version 0 has a 32-bit media_time
	}
}

// segNrFromTime returns the number of the segment that starts closest to time t in timescale,
// for segments of duration segDur in segTimescale of which number 0 starts at time 0.
func segNrFromTime(t int64, timescale, segDur, segTimescale uint32) uint32 {
	return uint32((rescale(t, timescale, segTimescale) + int64(segDur)/2) / int64(segDur))
}

// DiscardUpload reads and discards the upload and returns the status code.
// warnIfShortSegment logs a warning for a video or audio segment that is more than 10%
// shorter than the segment duration of the channel. The bytes cannot show that the last
// chunks of a segment are missing if it ends after a complete chunk, but its duration can.
// A segment can also be short for other reasons, so it is still accepted.
func warnIfShortSegment(log *slog.Logger, trd *trData, rsd *recSegData, masterSegDur, masterTimescale uint32) {
	if trd == nil || (trd.contentType != "video" && trd.contentType != "audio") || masterTimescale == 0 {
		return
	}
	segDur := uint64(masterSegDur) * uint64(trd.timeScaleOut) / uint64(masterTimescale)
	if uint64(rsd.totDur)*10 < segDur*9 {
		log.Warn("Segment shorter than the segment duration, possibly incomplete",
			"seqNr", rsd.seqNr, "dur", rsd.totDur, "segDur", segDur, "timescale", trd.timeScaleOut)
	}
}

// errBadBoxes is returned for content with boxes that cannot be decoded.
var errBadBoxes = errors.New("bad MP4 boxes")

// errNoSegmentStart is returned for media that follows the CMAF header in a request without a
// styp box that starts a segment, since the segments of the request cannot be found then.
var errNoSegmentStart = errors.New("the media after the CMAF header does not start a segment")

// startsSegment tells if a styp box starts a CMAF segment. A styp box can also start a CMAF
// fragment or chunk, as its brands cmff, cmfl and cmfr say, and then it starts a segment only
// if it also has the segment brand cmfs (ISO/IEC 23000-19:2024, 7.3.2 and 7.3.3). A styp box
// with none of these brands, such as one with only the DASH brands msdh and msix, starts a
// segment.
func startsSegment(styp []byte) (bool, error) {
	box, err := mp4.DecodeBoxSR(0, bits.NewFixedSliceReader(styp))
	if err != nil {
		return false, fmt.Errorf("decode styp box: %w", err)
	}
	s, ok := box.(*mp4.StypBox)
	if !ok {
		return false, fmt.Errorf("%s box is not a styp box", box.Type())
	}
	brands := append([]string{s.MajorBrand()}, s.CompatibleBrands()...)
	if slices.Contains(brands, "cmfs") {
		return true, nil
	}
	isChunkOrFragment := slices.ContainsFunc(brands, func(b string) bool {
		return b == "cmff" || b == "cmfl" || b == "cmfr"
	})
	return !isChunkOrFragment, nil
}

func discardUpload(w http.ResponseWriter, req *http.Request, statusCode int) {
	path := req.URL.Path
	slog.Debug("Discarding upload", "path", path)
	n, err := io.Copy(io.Discard, req.Body)
	if err != nil {
		slog.Warn("Failed to discard bytes", "path", path, "err", err)
	}
	slog.Debug("Discarded bytes", "path", path, "nrBytes", n)
	err = req.Body.Close()
	if err != nil {
		slog.Error("Failed to close request body", "path", path, "err", err)
	}
	w.WriteHeader(statusCode)
}

// DeleteHandlerFunc is a handler for deleting segments. Not used since fixed timeshiftBufferDepth.
func (r *Receiver) DeleteHandlerFunc(w http.ResponseWriter, req *http.Request) {
	slog.Debug("DeleteHandlerFunc called", "url", req.URL.Path)
}

func fileExists(filePath string) bool {
	_, err := os.Stat(filePath)
	return !os.IsNotExist(err)
}

func findAndProcessOrigInitSegment(log *slog.Logger, ch *channel, stream stream) error {
	path, err := joinAbsPathSecurely(stream.trDir, fmt.Sprintf("%s%s", "init_org", stream.ext))
	if err != nil {
		return fmt.Errorf("insecure init_org path: %w", err)
	}
	if !fileExists(path) {
		return nil
	}
	log.Info("Init segment exists, loading it", "path", path)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read init segment: %w", err)
	}
	data, err = processInitSegment(log, ch, stream, data, false /* isOrg */)
	if err != nil {
		return fmt.Errorf("failed to process init segment: %w", err)
	}
	initPath, err := joinAbsPathSecurely(stream.trDir, fmt.Sprintf("%s%s", "init", stream.ext))
	if err != nil {
		return fmt.Errorf("insecure init path: %w", err)
	}
	err = os.WriteFile(initPath, data, 0644)
	if err != nil {
		return fmt.Errorf("failed to write init segment: %w", err)
	}
	return nil
}

func processInitSegment(log *slog.Logger, ch *channel, s stream, data []byte, isOrg bool) ([]byte, error) {
	sr := bits.NewFixedSliceReader(data)
	// Write original init segment to init_org.ext
	if !isOrg {
		origFilePath, err := joinAbsPathSecurely(s.trDir, fmt.Sprintf("%s%s", "init_org", s.ext))
		if err != nil {
			return nil, fmt.Errorf("insecure init_org path: %w", err)
		}
		if fileExists(origFilePath) {
			log.Debug("Original init segment already exists", "path", origFilePath)
		}
		err = os.WriteFile(origFilePath, data, 0644)
		if err != nil {
			return nil, fmt.Errorf("failed to write original init segment: %w", err)
		}
	}
	iSeg, err := mp4.DecodeFileSR(sr)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode init segment: %w", errBadBoxes, err)
	}
	init := iSeg.Init
	err = ch.addInitDataAndUpdateTimescale(s, init)
	if err != nil {
		return nil, fmt.Errorf("failed to addInitData: %w", err)
	}
	sw := bits.NewFixedSliceWriter(int(init.Size()))
	err = init.EncodeSW(sw)
	if err != nil {
		return nil, fmt.Errorf("failed to encode wvtt init segment: %w", err)
	}
	return sw.Bytes(), nil
}

func handleMPD(w http.ResponseWriter, req *http.Request, storage, chName string) {
	absChPath, err := joinAbsPathSecurely(storage, chName)
	if err != nil {
		slog.Error("Failed to construct channel path", "err", err)
		http.Error(w, "Failed to construct channel path", http.StatusInternalServerError)
		return
	}
	err = os.MkdirAll(absChPath, 0755)
	if err != nil {
		slog.Error("Failed to create directory", "err", err)
		http.Error(w, "Failed to create directory", http.StatusInternalServerError)
		return
	}
	absMpdPath, err := joinAbsPathSecurely(absChPath, "received.mpd")
	if err != nil {
		slog.Error("Failed to construct MPD path", "err", err)
		http.Error(w, "Failed to construct MPD path", http.StatusInternalServerError)
		return
	}
	slog.Debug("Matched MPD", "chName", chName, "path", req.URL.Path, "outFile", absMpdPath)
	ofh, err := os.Create(absMpdPath)
	if err != nil {
		slog.Error("Failed to create file", "err", err)
		http.Error(w, "Failed to create file", http.StatusInternalServerError)
		return
	}
	defer finalClose(ofh)
	_, err = io.Copy(ofh, req.Body)
	if err != nil {
		slog.Error("Failed to write MPD", "err", err)
		http.Error(w, "Failed to write MPD", http.StatusInternalServerError)
		return
	}
	finalClose(req.Body)
	slog.Info("MPD received", "path", req.URL.Path, "storedPath", absMpdPath)
	w.WriteHeader(http.StatusOK)
}

// joinAbsPathSecurely joins path1 and path2 and returns the absolute path.
// It ensures that the resulting path is within path1 to avoid directory traversal attacks.
func joinAbsPathSecurely(path1, path2 string) (string, error) {
	absPath1, err := filepath.Abs(path1)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path for base: %w", err)
	}
	absPath, err := filepath.Abs(filepath.Join(path1, path2))
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path: %w", err)
	}
	if !strings.HasPrefix(absPath, absPath1) {
		return "", fmt.Errorf("unsecure path: %s", absPath)
	}
	return absPath, nil
}
