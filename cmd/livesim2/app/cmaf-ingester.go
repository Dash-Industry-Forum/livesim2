package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/internal"
	"github.com/Dash-Industry-Forum/livesim2/pkg/cmaf"
	m "github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

type ingesterState int

const CMAFIngestVersion = "1.1"

const (
	ingesterStateNotStarted ingesterState = iota
	ingesterStateRunning
	ingesterStateStopped
)

type cmafIngesterMgr struct {
	nr        atomic.Uint64
	ingesters map[uint64]*cmafIngester
	state     ingesterState
	s         *Server
	cancels   map[uint64]context.CancelFunc
	client    *http.Client // HTTP client of new ingesters
}

type cmafIngester struct {
	mgr            *cmafIngesterMgr
	client         *http.Client
	user           string
	passWord       string
	destRoot       string
	destName       string
	url            string
	log            *slog.Logger
	testNowMS      *int
	dur            *int
	nrSegsToSend   *int // calculate from dur and segDur
	streamsURLs    bool
	useChunked     bool
	cfg            *ResponseConfig
	asset          *asset
	repsData       []cmafRepData
	nextSegTrigger chan struct{}
	state          ingesterState
	report         []string
}

func NewCmafIngesterMgr(s *Server) *cmafIngesterMgr {
	return &cmafIngesterMgr{
		ingesters: make(map[uint64]*cmafIngester),
		cancels:   make(map[uint64]context.CancelFunc),
		state:     ingesterStateNotStarted,
		s:         s,
		client:    http.DefaultClient,
	}
}

func (cm *cmafIngesterMgr) Start() {
	cm.state = ingesterStateRunning
}

func (cm *cmafIngesterMgr) Close() {
	for i, cancel := range cm.cancels {
		if cm.ingesters[i].state == ingesterStateRunning {
			cancel()
		}
	}
}

func (cm *cmafIngesterMgr) NewCmafIngester(req CmafIngesterSetup) (nr uint64, err error) {
	if cm.state != ingesterStateRunning {
		return 0, fmt.Errorf("CMAF ingester manager not running")
	}
	for { // Get unique atomic number
		prev := cm.nr.Load()
		nr = prev + 1
		if cm.nr.CompareAndSwap(prev, nr) {
			break
		}
	}

	log := slog.Default().With(slog.Uint64("ingester", nr))

	mpdReq := httptest.NewRequest("GET", req.URL, nil)
	if req.TestNowMS != nil {
		mpdReq.URL.RawQuery = fmt.Sprintf("nowMS=%d", *req.TestNowMS)
	}
	nowMS, cfg, errHT := cfgFromRequest(mpdReq, log)
	if errHT != nil {
		return 0, fmt.Errorf("failed to get config from request: %w", *errHT)
	}
	if cfg.C2PASeg {
		// The ingester has no signer, so the segments would be sent without manifests.
		return 0, errC2PASegIngest
	}
	if cfg.Prft == nil {
		// All audio and video segments must have a prft box, see DASH-IF Live Media Ingest 1.2,
		// clause 6.2 item 21, https://dashif.org/Ingest/#interface-1-requirements.
		// The URL option prft_0 turns the boxes off.
		cfg.Prft = new(true)
	}

	contentPart := cfg.URLContentPart()
	log.Debug("CMAF ingest content", "url", contentPart)
	asset, ok := cm.s.assetMgr.findAsset(contentPart)
	if !ok {
		return 0, fmt.Errorf("unknown asset %q", contentPart)
	}
	_, mpdName := path.Split(contentPart)
	liveMPD, err := LiveMPD(asset, mpdName, cfg, nil, nowMS)
	if err != nil {
		return 0, fmt.Errorf("failed to generate live MPD: %w", err)
	}

	// Extract list of all representations with their information

	period := liveMPD.Periods[0]
	nrReps := 0
	for _, a := range period.AdaptationSets {
		nrReps += len(a.Representations)
	}

	repsData := make([]cmafRepData, 0, nrReps)

	adaptationSets := orderAdaptationSetsByContentType(period.AdaptationSets)

	for _, a := range adaptationSets {
		contentType := a.ContentType
		var mimeType string
		switch contentType {
		case "video":
			mimeType = "video/mp4"
		case "audio":
			mimeType = "audio/mp4"
		case "text":
			mimeType = "application/mp4"
		default:
			return 0, fmt.Errorf("unknown content type: %s", contentType)
		}
		for _, r := range a.Representations {
			segTmpl := r.GetSegmentTemplate()
			ext, err := cmaf.CMAFExtensionFromContentType(string(contentType))
			if err != nil {
				return 0, fmt.Errorf("error getting CMAF extension: %w", err)
			}
			labels, groupLabels := repLabels(r)
			rd := cmafRepData{
				repID:        r.Id,
				contentType:  string(contentType),
				mimeType:     mimeType,
				initPath:     replaceIdentifiers(r, segTmpl.Initialization),
				extension:    ext,
				mediaPattern: replaceIdentifiers(r, segTmpl.Media),
				bandWidth:    r.Bandwidth,
				roles:        r.Parent().Roles,
				labels:       labels,
				groupLabels:  groupLabels,
			}
			repsData = append(repsData, rd)
		}
	}

	c := cmafIngester{
		mgr:            cm,
		client:         cm.client,
		user:           req.User,
		passWord:       req.PassWord,
		destRoot:       req.DestRoot,
		destName:       req.DestName,
		url:            req.URL,
		testNowMS:      req.TestNowMS,
		dur:            req.Duration,
		streamsURLs:    req.StreamsURLs,
		useChunked:     cfg.ChunkDurS != nil,
		log:            log,
		cfg:            cfg,
		asset:          asset,
		repsData:       repsData,
		state:          ingesterStateNotStarted,
		nextSegTrigger: make(chan struct{}),
	}
	if c.dur != nil {
		c.nrSegsToSend = new(*c.dur * 1000 / asset.SegmentDurMS)
	}
	cm.ingesters[nr] = &c

	return nr, nil
}

func (cm *cmafIngesterMgr) startIngester(nr uint64) {
	c, ok := cm.ingesters[nr]
	if !ok {
		return
	}
	var ctx context.Context
	var cancel context.CancelFunc
	ctx, cancel = context.WithCancel(context.Background())
	cm.cancels[nr] = cancel
	go c.start(ctx)
}

type cmafRepData struct {
	repID        string
	contentType  string
	mimeType     string
	initPath     string
	mediaPattern string
	extension    string
	bandWidth    uint32
	roles        []*m.DescriptorType
	labels       []*m.LabelType
	groupLabels  []*m.LabelType
}

// start starts the main ingest loop for sending init and media packets.
// It calculates the availability time for the next segment and
// then waits until that time to send all segments.
// Segments are sent in parallel for all representation, as
// low-latency mode requires parallel chunked-transfer encoding streams.
// If TestNowMS is set, the ingester runs in test mode, and
// the time is not taken from the system clock, but start from
// TestNowMS and increments to next segment every time testNextSegment()
// is called.
func (c *cmafIngester) start(ctx context.Context) {

	defer func() {
		c.state = ingesterStateStopped
	}()

	// Finally we should send off the init segments
	// and then start the loop for sending the media segments

	var initBin []byte
	contentType := "application/mp4"
	startTimeS := int64(c.cfg.StartTimeS)
	nrInitErrors := 0
	for _, rd := range c.repsData {
		prefix, lang, ok, err := matchTimeSubsInitLang(c.cfg, rd.initPath)
		if ok {
			if err != nil {
				msg := fmt.Sprintf("error matching time subs init lang: %v", err)
				c.report = append(c.report, msg)
				c.log.Error(msg)
				return
			}
			init := createTimeSubsInitSegment(prefix, lang, SUBS_TIME_TIMESCALE)
			setInitProps(init, rd, startTimeS)
			sw := bits.NewFixedSliceWriter(int(init.Size()))
			err := init.EncodeSW(sw)
			if err != nil {
				msg := fmt.Sprintf("Error encoding init segment: %v", err)
				c.report = append(c.report, msg)
				c.log.Error(msg)
				return
			}
			initBin = sw.Bytes()
		} else {
			match, err := matchInit(rd.initPath, c.cfg, c.mgr.s.Cfg.DrmCfg, c.asset)
			if err != nil {
				msg := fmt.Sprintf("Error matching init segment: %v", err)
				c.report = append(c.report, msg)
				c.log.Error(msg)
			}
			if !match.isInit {
				msg := fmt.Sprintf("Error matching init segment: %v", err)
				c.report = append(c.report, msg)
				c.log.Error(msg)
			}
			contentType = match.rep.SegmentType()
			initBin, err = setRawInitProps(match.init, rd, startTimeS)
			if err != nil {
				msg := fmt.Sprintf("Error setting init times: %v", err)
				c.report = append(c.report, msg)
				c.log.Error(msg)
			}
		}

		err = c.sendInitSegment(ctx, rd, initBin)
		if err != nil {
			msg := fmt.Sprintf("error uploading init segment: %v", err)
			c.report = append(c.report, msg)
			c.log.Error(msg)
			nrInitErrors++
		} else {
			c.log.Info("Sent init segment", "path", rd.initPath, "contentType", contentType, "size", len(initBin))
			c.report = append(c.report, fmt.Sprintf("Sent init segment %s", rd.initPath))
		}
	}
	if nrInitErrors > 0 {
		msg := fmt.Sprintf("Number of init errors: %d", nrInitErrors)
		c.report = append(c.report, msg)
		c.log.Error("could not upload init segments", "nrErrors", nrInitErrors)
		return
	}

	// Now calculate the availability time for the next segment
	var nowMS int
	if c.testNowMS != nil {
		nowMS = *c.testNowMS
	} else {
		nowMS = int(time.Now().UnixNano() / 1e6)
	}
	c.state = ingesterStateRunning

	refRep := c.asset.refRep
	lastNr := findLastSegNr(c.cfg, c.asset, nowMS, refRep)
	nextSegNr := lastNr + 1
	lastSegNrToSend := -1

	if c.nrSegsToSend != nil {
		lastSegNrToSend = nextSegNr + *c.nrSegsToSend
	}
	if lastSegNrToSend > 0 {
		c.log.Debug("First and last segment number to send", "first", nextSegNr, "last", lastSegNrToSend)
	}

	availabilityTime, err := calcSegmentAvailabilityTime(c.asset, refRep, uint32(nextSegNr), c.cfg)
	if err != nil {
		msg := fmt.Sprintf("Error calculating segment availability time: %v", err)
		c.report = append(c.report, msg)
		c.log.Error(msg)
		return
	}
	c.log.Info("Next segment availability time", "time", availabilityTime)
	deltaTime := 24 * time.Hour
	if c.testNowMS == nil {
		deltaTime = time.Duration(availabilityTime-int64(nowMS)) * time.Millisecond
	}
	timer := time.NewTimer(deltaTime)
	// Draining timer.C after Stop would block forever if the loop already received from it.
	defer timer.Stop()

	// Main loop for sending segments
	for {
		if lastSegNrToSend >= 0 && nextSegNr > lastSegNrToSend {
			c.log.Info("Last segment sent", "nr", lastSegNrToSend)
			return
		}
		c.log.Info("Waiting for next segment")
		select {
		case <-timer.C:
			// Send next segment
		case <-c.nextSegTrigger:
			// Send next segment
		case <-ctx.Done():
			c.log.Info("Context done, stopping ingest")
			return
		}
		isLast := nextSegNr == lastSegNrToSend
		err := c.sendMediaSegments(ctx, nextSegNr, int(availabilityTime), isLast)
		if err != nil {
			msg := fmt.Sprintf("Error sending media segments: %v", err)
			c.report = append(c.report, msg)
			c.log.Error(msg)
			return
		}
		nextSegNr++
		availabilityTime, err = calcSegmentAvailabilityTime(c.asset, refRep, uint32(nextSegNr), c.cfg)
		if err != nil {
			msg := fmt.Sprintf("Error calculating segment availability time: %v", err)
			c.report = append(c.report, msg)
			c.log.Error(msg)
			return
		}
		if c.testNowMS == nil {
			nowMS = int(time.Now().UnixNano() / 1e6)
		}

		c.log.Info("Next segment availability time", "time", availabilityTime)
		if c.testNowMS == nil {
			deltaTime := time.Duration(availabilityTime-int64(nowMS)) * time.Millisecond
			for deltaTime <= 0 {
				msg := fmt.Sprintf("Segment availability time in the past: %d", availabilityTime)
				c.report = append(c.report, msg)
				c.log.Error(msg)
				err := c.sendMediaSegments(ctx, nextSegNr, int(availabilityTime), false /* isLast */)
				if err != nil {
					msg := fmt.Sprintf("Error sending media segments: %v", err)
					c.report = append(c.report, msg)
					c.log.Error(msg)
					return
				}
				nextSegNr++
				availabilityTime, err = calcSegmentAvailabilityTime(c.asset, refRep, uint32(nextSegNr), c.cfg)
				if err != nil {
					msg := fmt.Sprintf("Error calculating segment availability time: %v", err)
					c.report = append(c.report, msg)
					c.log.Error(msg)
					return
				}
				nowMS = int(time.Now().UnixNano() / 1e6)
				deltaTime = time.Duration(availabilityTime-int64(nowMS)) * time.Millisecond
			}
			timer.Reset(deltaTime)
		}
	}

	// connect to URL
	// if user != "", do basic authentication
	// Use URL to get an MPD from internal engine
	// Generate init segments as described in MPD
	// Do HTTP PUT for each init segment
	// Then calculate next segment number and pause/sleep until time to send it.
	// Loop:
	//    Calculate time for next segment, and set timer
	//    At timer, push all generated segments (all representations)
	//    Count how many segments have been pushed, and stop
	//    if limit is passed.
	//    Note, for low-latency, one needs parallel HTTP sessions
	//    in H1/H2. There therefore need to be as many HTTP sessions
	//    to the same host as there are representations pushed.
	//
	// Error handling:
	//    If getting behind in time or not successful
	//        gather statistics into own report
	//    The upload client (HTTP client) should have timeout.
	// Stopping:
	// There should be a context so that one can cancel this loop
	//    * Either triggered by shutting down the server, or by REST DELETE
	//    * If DELETE, one should get a report back
	//    * Any ongoing uploads should ideally finish before stopping
	//      so that all representations are synchronized and have the same
	//      number of segments
	//
	// Reporting:
	//    * It should be possible to ask for a report by sending a GET request
	//    * DELETE should also return a report of what has been sent
	//
	// CMAF-Ingest interface
	//
	//    * Interface #1 may be to only send segments
	//    * The metadata then need to be added like role in `kind` boxes`
	//    * Sending an MPD would help
	//
	//    * SCTE-35 events should be sent as a separate event stream. This will mostly have
	//      empty segments. Should check what AWS is outputting to get a reference

	//
}

func (c *cmafIngester) triggerNextSegment() {
	c.nextSegTrigger <- struct{}{}
}

func (c *cmafIngester) dest() string {
	d := c.destRoot
	if c.destName != "" {
		d = fmt.Sprintf("%s/%s", c.destRoot, c.destName)
	}
	return d
}

func (c *cmafIngester) sendInitSegment(ctx context.Context, rd cmafRepData, rawInitSeg []byte) error {
	fileName := fmt.Sprintf("%s/init%s", rd.repID, rd.extension)
	if c.streamsURLs {
		fileName = fmt.Sprintf("Streams(%s%s)", rd.repID, rd.extension)
	}
	url := fmt.Sprintf("%s/%s", c.dest(), fileName)
	buf := bytes.NewBuffer(rawInitSeg)
	req, err := http.NewRequestWithContext(ctx, "PUT", url, buf)
	if err != nil {
		return fmt.Errorf("error creating request: %w", err)
	}
	slog.Info("Sending init segment", "fileName", fileName, "url", url)
	setReqHeaders(req, rd.contentType, c.user, c.passWord)
	err = c.sendRequest(ctx, req, url)
	if err != nil {
		return fmt.Errorf("error sending request: %w", err)
	}
	return nil
}

func (c *cmafIngester) sendRequest(_ context.Context, req *http.Request, url string) error {
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("Error sending request: %w", err)
	}
	_, err = io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("Error reading response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		slog.Warn("Bad status code", "code", resp.StatusCode, "url", url)
		return fmt.Errorf("bad status code: %d", resp.StatusCode)
	}
	defer func() {
		resp.Body.Close()
	}()
	return nil
}

func setReqHeaders(req *http.Request, contentType, user, password string) {
	req.Header.Set("Connection", "keep-alive")
	if user != "" && password != "" {
		req.SetBasicAuth(user, password)
	}
	switch contentType {
	case "video":
		req.Header.Set("Content-Type", "video/mp4")
	case "audio":
		req.Header.Set("Content-Type", "audio/mp4")
	case "text":
		req.Header.Set("Content-Type", "application/mp4")
	default:
		slog.Warn("unknown content type", "type", contentType)
	}
	req.Header.Set("DASH-IF-Ingest", CMAFIngestVersion)
	req.Header.Set("DASH-IF-livesim2", internal.Version())
}

// sendMediaSegments sends all media segments for all representations. isLast triggers lmsg insertion.
// sendMediaSegments sends media segment nextSegNr for all representations.
// availMS is the availability time of the segment, and is used to select the segment.
// The segments are generated and paced relative to the current time,
// so that a segment sent after its availability time is not late
// by that difference for all of its chunks.
func (c *cmafIngester) sendMediaSegments(ctx context.Context, nextSegNr, availMS int, isLast bool) error {
	nowMS := availMS
	if c.testNowMS == nil {
		nowMS = max(availMS, unixMS())
	}
	c.log.Debug("Start media segment", "nr", nextSegNr, "availMS", availMS, "nowMS", nowMS, "useChunked", c.useChunked)
	wTimes := calcWrapTimes(c.asset, c.cfg, availMS+50, m.Duration(100*time.Millisecond))
	var uploads []mediaUpload
	if c.cfg.HasSegmentTimelineTime() {
		var segPart string
		var refSegEntries segEntries
		atoMS := int(c.cfg.getAvailabilityTimeOffsetS() * 1000)
		for idx, rd := range c.repsData {
			var se segEntries
			var err error
			// The first representation is used as reference for generating timeline entries
			if idx == 0 {
				refSegEntries, err = c.asset.generateTimelineEntries(rd.repID, wTimes, atoMS, nil)
				if err != nil {
					return err
				}
				se = refSegEntries
			} else {
				switch rd.contentType {
				case "video", "text", "image":
					se, err = c.asset.generateTimelineEntries(rd.repID, wTimes, atoMS, nil)
					if err != nil {
						return err
					}
				case "audio":
					se, err = c.asset.generateTimelineEntriesFromRef(refSegEntries, rd.repID, nil)
					if err != nil {
						return err
					}
				default:
					return fmt.Errorf("unknown content type %s", rd.contentType)
				}
			}
			segTime := int(se.lastTime())
			segPart = replaceTimeOrNr(rd.mediaPattern, segTime)
			segPath := fmt.Sprintf("%s/%d%s", rd.repID, segTime, rd.extension)
			if c.streamsURLs {
				segPath = fmt.Sprintf("Streams(%s%s)", rd.repID, rd.extension)
			}
			uploads = append(uploads, mediaUpload{segPath: segPath, segPart: segPart, contentType: rd.contentType})
		}
	} else {
		for _, rd := range c.repsData {
			segPart := replaceTimeOrNr(rd.mediaPattern, nextSegNr)
			segPath := fmt.Sprintf("%s/%d%s", rd.repID, nextSegNr, rd.extension)
			if c.streamsURLs {
				segPath = fmt.Sprintf("Streams(%s%s)", rd.repID, rd.extension)
			}
			uploads = append(uploads, mediaUpload{segPath: segPath, segPart: segPart, contentType: rd.contentType})
		}
	}
	c.sendInParallel(ctx, uploads, nextSegNr, nowMS, isLast)
	if ctx.Err() != nil {
		return nil // The ingest has been stopped
	}
	var resends []mediaUpload
	for _, u := range uploads {
		if _, ok := errors.AsType[uploadError](u.err); !ok {
			continue
		}
		msg := fmt.Sprintf("Upload of %s failed: %v", u.segPath, u.err)
		c.report = append(c.report, msg)
		c.log.Error(msg)
		resends = append(resends, mediaUpload{segPath: u.segPath, segPart: u.segPart, contentType: u.contentType})
	}
	if len(resends) == 0 {
		return nil
	}
	// Send the segments whose upload failed once more, as DASH-IF Ingest §4 item 14 recommends.
	// They are available by now, so their chunks are sent at once.
	if c.testNowMS == nil {
		nowMS = max(availMS, unixMS())
	}
	c.sendInParallel(ctx, resends, nextSegNr, nowMS, isLast)
	for _, u := range resends {
		msg := fmt.Sprintf("Resent %s", u.segPath)
		if u.err != nil {
			msg = fmt.Sprintf("Resend of %s failed: %v", u.segPath, u.err)
			c.log.Error(msg)
		} else {
			c.log.Info(msg)
		}
		c.report = append(c.report, msg)
	}
	return nil
}

// mediaUpload is the upload of the media segment of one representation.
type mediaUpload struct {
	segPath     string
	segPart     string
	contentType string
	err         error
}

// sendInParallel sends the media segments of the uploads in parallel, since low-latency
// mode requires parallel chunked-transfer encoding streams, and sets their errors.
func (c *cmafIngester) sendInParallel(ctx context.Context, uploads []mediaUpload, segNr, nowMS int, isLast bool) {
	var wg sync.WaitGroup
	for i := range uploads {
		u := &uploads[i]
		wg.Go(func() {
			u.err = c.sendMediaSegment(ctx, u.segPath, u.segPart, u.contentType, segNr, nowMS, isLast)
		})
	}
	wg.Wait()
}

// uploadError is an error in sending a segment to the receiving entity, so that the
// segment should be sent again.
type uploadError struct {
	err error
}

func (e uploadError) Error() string { return e.err.Error() }
func (e uploadError) Unwrap() error { return e.err }

// sendMediaSegment sends a media segment to the destination URL.
// The segment may be written in chunks, rather than as a whole.
// If sending it fails, or it gets an error response, an uploadError is returned.
func (c *cmafIngester) sendMediaSegment(ctx context.Context, segPath, segPart, contentType string,
	segNr, nowMS int, isLast bool) error {

	u := fmt.Sprintf("%s/%s", c.dest(), segPath)
	c.log.Info("send media segment", "path", segPath, "segNr", segNr, "nowMS", nowMS, "url", u, "chunked", c.useChunked)

	src := newCmafSource(c.log, c.client, u, contentType, c.user, c.passWord, c.useChunked)

	// Create media segment based on number and send it to segPath
	var sendDone chan error
	if c.useChunked {
		sendDone = make(chan error, 1)
		go func() {
			sendDone <- src.sendChunked(ctx)
		}()
	}
	code, err := writeSegment(ctx, src, c.log, c.cfg, c.mgr.s.Cfg.DrmCfg, c.mgr.s.assetMgr.vodFS,
		c.asset, segPart, nowMS, c.mgr.s.textTemplates, isLast)
	c.log.Info("writeSegment", "code", code, "err", err)
	if c.useChunked {
		// Closing the pipe ends the request body. On error, the request is aborted.
		if err != nil {
			src.pw.CloseWithError(err)
		} else {
			src.pw.Close()
		}
		sendErr := <-sendDone
		// When the upload fails, the pipe is closed, so that writeSegment cannot write the rest.
		if sendErr != nil && (err == nil || errors.Is(err, io.ErrClosedPipe)) {
			return uploadError{sendErr}
		}
	}
	if err != nil {
		c.log.Error("writeSegment", "code", code, "err", err)
		var tooEarly errTooEarly
		switch {
		case errors.Is(err, errNotFound):
			c.log.Error("segment not found", "path", segPath)
		case errors.As(err, &tooEarly):
			c.log.Error("segment too early", "path", segPath)
		case errors.Is(err, errGone):
			c.log.Error("segment gone", "path", segPath)
		}
		return err
	}
	if c.useChunked {
		return nil
	}
	// The segment is sent with its Content-Length, so all of it must have been written.
	contentLength, err := src.contentLength()
	if err != nil {
		return err
	}
	if src.buffer == nil || src.buffer.Len() != contentLength {
		nrWritten := 0
		if src.buffer != nil {
			nrWritten = src.buffer.Len()
		}
		return fmt.Errorf("%s: wrote %d of %d bytes", segPath, nrWritten, contentLength)
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", u, src.buffer)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	setReqHeaders(req, src.contentType, src.user, src.password)
	slog.Info("Sending media segment", "url", u)
	if err := c.sendRequest(ctx, req, u); err != nil {
		return uploadError{err}
	}
	return nil
}

// cmafSource intermediates HTTP response writer and client push writer.
// If useChunked, everything written is streamed through a pipe as the body
// of a chunked PUT request, otherwise it is collected and sent as a whole
// using Content-Length.
type cmafSource struct {
	contentType string
	url         string
	h           http.Header
	status      int
	log         *slog.Logger
	client      *http.Client
	pr          *io.PipeReader
	pw          *io.PipeWriter
	buffer      *bytes.Buffer
	user        string
	password    string
	useChunked  bool
}

func newCmafSource(log *slog.Logger, client *http.Client, url string, contentType, user, password string,
	useChunked bool) *cmafSource {
	cs := cmafSource{
		client:      client,
		url:         url,
		contentType: contentType,
		h:           make(http.Header),
		log:         log,
		user:        user,
		password:    password,
		useChunked:  useChunked,
	}
	if useChunked {
		cs.pr, cs.pw = io.Pipe()
	}
	return &cs
}

// sendChunked sends a PUT request with the pipe as body.
// Since the body has no known length, it is sent with chunked transfer encoding,
// and the HTTP client flushes every chunk it reads from the pipe.
// The pipe is closed on return, so that a writer is never left blocked.
// An error is returned if the request fails or gets an error response.
func (cs *cmafSource) sendChunked(ctx context.Context) error {
	defer cs.pr.Close()
	req, err := http.NewRequestWithContext(ctx, "PUT", cs.url, cs.pr)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	setReqHeaders(req, cs.contentType, cs.user, cs.password)
	resp, err := cs.client.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer func() {
		cs.log.Debug("Closing body", "url", cs.url)
		resp.Body.Close()
	}()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("bad status code: %d", resp.StatusCode)
	}
	_, err = io.ReadAll(resp.Body) // Normally no body, but ready to be sure that buffers are cleared
	if err != nil {
		cs.log.Warn("Error reading response body", "err", err)
	}
	return nil
}

func (cs *cmafSource) Header() http.Header {
	return cs.h
}

// Flush is a no-op, since every Write in chunked mode returns only after
// the HTTP client has read all of it.
func (cs *cmafSource) Flush() {
	cs.log.Debug("Flush")
}

// Write sends b in the request body in chunked mode. Otherwise, it adds b to the buffer
// that is sent with the Content-Length that was set, since a segment may be written in
// several parts.
func (cs *cmafSource) Write(b []byte) (int, error) {
	if cs.useChunked {
		return cs.pw.Write(b)
	}
	if cs.buffer == nil {
		contentLength, err := cs.contentLength()
		if err != nil {
			return 0, err
		}
		cs.buffer = bytes.NewBuffer(make([]byte, 0, contentLength))
	}
	return cs.buffer.Write(b)
}

// contentLength returns the Content-Length that was set for the segment.
func (cs *cmafSource) contentLength() (int, error) {
	cl, err := strconv.Atoi(cs.h.Get("Content-Length"))
	if err != nil || cl <= 0 {
		return 0, fmt.Errorf("bad content length %q", cs.h.Get("Content-Length"))
	}
	return cl, nil
}

func (cs *cmafSource) WriteHeader(status int) {
	cs.log.Debug("Writer status", "status", status)
	cs.status = status
}

type parentBox interface {
	AddChild(b mp4.Box)
}

func setInitProps(initSeg *mp4.InitSegment, rd cmafRepData, startTimeS int64) {
	moov := initSeg.Moov
	moov.Mvhd.SetCreationTimeS(startTimeS)
	moov.Mvhd.SetModificationTimeS(startTimeS)
	trak := moov.Trak
	trak.Tkhd.SetCreationTimeS(startTimeS)
	trak.Tkhd.SetModificationTimeS(startTimeS)
	trak.Mdia.Mdhd.SetCreationTimeS(startTimeS)
	trak.Mdia.Mdhd.SetModificationTimeS(startTimeS)
	stsd := trak.Mdia.Minf.Stbl.Stsd
	btrt := stsd.GetBtrt()
	if btrt == nil {
		sampleEntry, ok := stsd.Children[0].(parentBox)
		if ok {
			sampleEntry.AddChild(&mp4.BtrtBox{BufferSizeDB: 0, MaxBitrate: rd.bandWidth, AvgBitrate: rd.bandWidth})
		}
	}
	labls := lablBoxes(rd.labels, rd.groupLabels)
	if len(rd.roles) == 0 && len(labls) == 0 {
		return
	}
	udta := trak.Udta
	if udta == nil {
		udta = &mp4.UdtaBox{}
		trak.AddChild(udta)
	}
	for _, role := range rd.roles {
		kind := mp4.KindBox{}
		kind.SchemeURI = "urn:mpeg:dash:role:2011"
		kind.Value = role.Value
		udta.AddChild(&kind)
	}
	if len(labls) > 0 {
		// The MPD labels replace any labels already in the VoD init segment.
		udta.Children = slices.DeleteFunc(udta.Children, func(b mp4.Box) bool {
			_, isLabl := b.(*mp4.LablBox)
			return isLabl
		})
		udta.Labls = nil
		for _, labl := range labls {
			udta.AddChild(labl)
		}
	}
}

// repLabels returns the Labels of a Representation, or those of its Adaptation Set
// if it has none, and the GroupLabels of the Representation, Adaptation Set and Period.
func repLabels(r *m.RepresentationType) (labels, groupLabels []*m.LabelType) {
	labels = r.Labels
	groupLabels = slices.Clone(r.GroupLabels)
	a := r.Parent()
	if len(labels) == 0 {
		labels = a.Labels
	}
	groupLabels = append(groupLabels, a.GroupLabels...)
	if p := a.Parent(); p != nil {
		groupLabels = append(groupLabels, p.GroupLabels...)
	}
	return labels, groupLabels
}

// lablBoxes returns the labl boxes that signal the labels of a track in DASH-IF ingest.
// Every Label becomes a labl box, and a GroupLabel becomes a labl box with the
// is_group_label flag if one of the Labels belongs to its label group.
// label_id has 16 bits, so a Label with a larger @id is left out, and label_id zero
// means no label group, so a GroupLabel with @id zero is left out.
func lablBoxes(labels, groupLabels []*m.LabelType) []*mp4.LablBox {
	var boxes []*mp4.LablBox
	labelIDs := make(map[uint32]bool)
	for _, l := range labels {
		if l.Id > math.MaxUint16 {
			continue
		}
		labelIDs[l.Id] = true
		boxes = append(boxes, &mp4.LablBox{LabelID: uint16(l.Id), Language: l.Lang, Label: l.Value})
	}
	for _, gl := range groupLabels {
		if gl.Id == 0 || !labelIDs[gl.Id] {
			continue
		}
		boxes = append(boxes, &mp4.LablBox{
			Flags:    mp4.LablIsGroupLabelFlag,
			LabelID:  uint16(gl.Id),
			Language: gl.Lang,
			Label:    gl.Value,
		})
	}
	return boxes
}

func setRawInitProps(rawInit []byte, rd cmafRepData, startTimeS int64) (newRawInit []byte, err error) {
	sr := bits.NewFixedSliceReader(rawInit)
	f, err := mp4.DecodeFileSR(sr)
	if err != nil {
		return nil, err
	}
	initSeg := f.Init
	setInitProps(initSeg, rd, startTimeS)
	sw := bits.NewFixedSliceWriter(int(initSeg.Size()))
	err = initSeg.EncodeSW(sw)
	if err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}
