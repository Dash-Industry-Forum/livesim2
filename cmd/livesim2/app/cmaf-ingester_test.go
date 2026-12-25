package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Dash-Industry-Forum/livesim2/pkg/chunkparser"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"
)

func TestCmafIngesterMgr(t *testing.T) {
	// Create a new server with a test configuration
	// Then it is started, create a CMAF ingester manager with the server
	// Create a HTTP server that can receive data
	// Create a new CMAF ingester with the manager
	// Check that init and media segments are received.
	// TODO: Add test for DRM

	cfg := ServerConfig{
		VodRoot:   "testdata/assets",
		TimeoutS:  0,
		LogFormat: logging.LogText,
		LogLevel:  "debug",
	}
	err := logging.InitSlog(cfg.LogLevel, cfg.LogFormat)
	require.NoError(t, err)

	cases := []struct {
		livesimURL         string
		testNowMS          *int
		streamsURLs        bool
		nrTriggers         int
		expectedNrSegments int
	}{
		{"/livesim2/segtimeline_1/ato_1/chunkdur_1000/testpic_2s/Manifest.mpd", new(int(10000)), false, 2, 6},
		{"/livesim2/segtimeline_1/testpic_2s/Manifest.mpd", new(int(10000)), true, 2, 2},
		{"/livesim2/segtimeline_1/testpic_2s/Manifest.mpd", new(int(10000)), false, 2, 6},
	}

	// The bubble's fake clock makes the chunk pacing take no real time.
	synctest.Test(t, func(t *testing.T) {
		server, err := SetupServer(context.Background(), &cfg)
		require.NoError(t, err)
		cm := NewCmafIngesterMgr(server)
		cm.Start()

		for i, c := range cases {
			rc := newCmafReceiverTestServer()
			recServer := httptest.NewTestServer(t, rc)
			cm.client = recServer.Client()
			setup := CmafIngesterSetup{
				User:        "",
				PassWord:    "",
				DestRoot:    recServer.URL,
				DestName:    "testpic_ingest",
				URL:         c.livesimURL,
				TestNowMS:   c.testNowMS,
				Duration:    nil,
				StreamsURLs: c.streamsURLs,
			}
			cId, err := cm.NewCmafIngester(setup)
			require.NoError(t, err)
			require.Equal(t, uint64(i+1), cId, "CMAF ingester ID be one-based and increase by 1")
			cI := cm.ingesters[cId]
			require.NotNil(t, cI, "CMAF ingester should be created")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				cI.start(ctx)
			}()
			for range c.nrTriggers {
				cI.triggerNextSegment()
			}
			// Chunked segments are paced, so wait one segment duration for the last one to be sent.
			// With TestNowMS, no further segment is sent until triggered.
			synctest.Sleep(2 * time.Second)
			rc.mu.Lock()
			nrReceived := len(rc.receivedSegments)
			for path, data := range rc.receivedSegments {
				_, err := mp4.DecodeFile(bytes.NewReader(data))
				require.NoError(t, err, "segment %s should be complete", path)
			}
			rc.mu.Unlock()
			require.Equal(t, c.expectedNrSegments, nrReceived, "Number of segments received")
			cancel()
			<-done
		}
	})
}

// TestCmafIngesterResend checks that a media segment whose upload fails is reported and
// sent once more, both when the receiver aborts the upload and when it answers 400,
// as the cmaf-ingest-receiver does for an incomplete segment.
func TestCmafIngesterResend(t *testing.T) {
	cfg := ServerConfig{VodRoot: "testdata/assets", TimeoutS: 0, LogFormat: logging.LogDiscard}
	require.NoError(t, logging.InitSlog(cfg.LogLevel, cfg.LogFormat))
	const chunkedURL = "/livesim2/segtimeline_1/ato_1/chunkdur_1000/testpic_2s/Manifest.mpd"
	const wholeURL = "/livesim2/segtimeline_1/testpic_2s/Manifest.mpd"
	cases := []struct {
		desc       string
		livesimURL string
		failure    string
	}{
		{"chunked, aborted", chunkedURL, "abort"},
		{"chunked, 400", chunkedURL, "400"},
		{"whole, aborted", wholeURL, "abort"},
		{"whole, 400", wholeURL, "400"},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server, err := SetupServer(context.Background(), &cfg)
				require.NoError(t, err)
				cm := NewCmafIngesterMgr(server)
				cm.Start()

				// The first upload of each media segment fails, and later ones are received.
				rc := newCmafReceiverTestServer()
				var mu sync.Mutex
				nrFailed := make(map[string]int)
				recServer := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					fail := !strings.Contains(r.URL.Path, "init") && nrFailed[r.URL.Path] == 0
					if fail {
						nrFailed[r.URL.Path]++
					}
					mu.Unlock()
					if !fail {
						rc.ServeHTTP(w, r)
						return
					}
					switch c.failure {
					case "abort":
						_, _ = io.CopyN(io.Discard, r.Body, 1000)
						panic(http.ErrAbortHandler)
					case "400":
						http.Error(w, "Incomplete segment", http.StatusBadRequest)
					}
				}))
				cm.client = recServer.Client()
				setup := CmafIngesterSetup{
					DestRoot:  recServer.URL,
					DestName:  "testpic_ingest",
					URL:       c.livesimURL,
					TestNowMS: new(10000),
				}
				cId, err := cm.NewCmafIngester(setup)
				require.NoError(t, err)
				cI := cm.ingesters[cId]
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					cI.start(ctx)
				}()
				cI.triggerNextSegment()
				// Wait for the paced chunks of both the failed upload and the resend.
				synctest.Sleep(4 * time.Second)
				cancel()
				<-done

				require.Len(t, nrFailed, 2, "a failed upload for each media segment")
				rc.mu.Lock()
				defer rc.mu.Unlock()
				require.Len(t, rc.receivedSegments, 4, "init and media segments received")
				for path, data := range rc.receivedSegments {
					f, err := mp4.DecodeFile(bytes.NewReader(data))
					require.NoError(t, err, path)
					if !strings.Contains(path, "init") {
						require.Len(t, f.Segments, 1, path)
					}
				}
				report := strings.Join(cI.report, "\n")
				require.Equal(t, 2, strings.Count(report, "Upload of "), report)
				require.Equal(t, 2, strings.Count(report, "Resent "), report)
			})
		})
	}
}

// TestCmafIngesterPrft checks that the ingester sends the same prft boxes as the URL option prft_1
// gives, unless prft_0 is set.
func TestCmafIngesterPrft(t *testing.T) {
	cfg := ServerConfig{VodRoot: "testdata/assets", TimeoutS: 0, LogFormat: logging.LogDiscard}
	require.NoError(t, logging.InitSlog(cfg.LogLevel, cfg.LogFormat))
	cases := []struct {
		desc     string
		opts     string
		wantPrft bool
		nrChunks int
	}{
		{"complete segments", "timesubsstpp_en/", true, 1},
		{"chunks", "ato_1/chunkdur_1/", true, 2},
		{"prft_1", "prft_1/", true, 1},
		{"prft_0", "prft_0/", false, 1},
		{"prft_0 with chunks", "prft_0/ato_1/chunkdur_1/", false, 2},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server, err := SetupServer(context.Background(), &cfg)
				require.NoError(t, err)
				cm := NewCmafIngesterMgr(server)
				cm.Start()
				rc := newCmafReceiverTestServer()
				recServer := httptest.NewTestServer(t, rc)
				cm.client = recServer.Client()
				cId, err := cm.NewCmafIngester(CmafIngesterSetup{
					DestRoot:  recServer.URL,
					DestName:  "ingest",
					URL:       "/livesim2/" + c.opts + "testpic_2s/Manifest.mpd",
					TestNowMS: new(10000),
				})
				require.NoError(t, err)
				cI := cm.ingesters[cId]
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					cI.start(ctx)
				}()
				cI.triggerNextSegment()
				synctest.Sleep(4 * time.Second) // the chunks are paced
				cancel()
				<-done

				rc.mu.Lock()
				defer rc.mu.Unlock()
				nrMedia := 0
				for path, data := range rc.receivedSegments {
					if strings.Contains(path, "/init.") {
						continue
					}
					nrMedia++
					frags := decodeFragments(t, data)
					require.Len(t, frags, c.nrChunks, path)
					for _, frag := range frags {
						require.Equal(t, c.wantPrft, frag.Prft != nil, path)
					}

					// The segment is the same as the one that a client gets with the option set.
					segPath := strings.TrimSuffix(strings.TrimPrefix(path, "ingest/"), filepath.Ext(path)) + ".m4s"
					wantOpts := c.opts
					if c.wantPrft {
						wantOpts = "prft_1/" + strings.TrimPrefix(c.opts, "prft_1/")
					}
					rr := httptest.NewRecorder()
					server.Router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet,
						"/livesim2/"+wantOpts+"testpic_2s/"+segPath+"?nowMS=20000", nil))
					require.Equal(t, http.StatusOK, rr.Code, segPath)
					require.Equal(t, rr.Body.Bytes(), data, path)
				}
				require.Equal(t, len(cI.repsData), nrMedia, "one media segment for each track")
			})
		})
	}
}

type cmafReceiverTestServer struct {
	mu                      sync.Mutex
	receivedSegments        map[string][]byte
	receivedPartialSegments map[string][]byte
}

func newCmafReceiverTestServer() *cmafReceiverTestServer {
	return &cmafReceiverTestServer{
		receivedSegments:        make(map[string][]byte),
		receivedPartialSegments: make(map[string][]byte),
	}
}

// ServeHTTP implements the http.Handler interface
// It is used to receive data from a CMAF ingester
// that sends data using PUT requests.
// The data can either be a full segment or a stream
// sent using HTTP Chunked-Transfer-Encoding so that it grows over time.
// The data is stored in the receivedSegments map if complete,
// but non-complete data is stored in the receivedPartialSegments map until completed.
func (s *cmafReceiverTestServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Check if the request is a PUT request
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// Get the segment name from the URL path
	segmentName := r.URL.Path[1:]

	ingestVersion := r.Header.Get("DASH-IF-Ingest")
	if ingestVersion != CMAFIngestVersion {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if r.Header.Get("Content-Length") != "" { // Receive full segment based on Content-Length
		contentLen, _ := strconv.Atoi(r.Header.Get("Content-Length"))
		buf := make([]byte, contentLen)
		n, err := io.ReadFull(r.Body, buf)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
		if n != contentLen {
			w.WriteHeader(http.StatusBadRequest)
		}
		s.mu.Lock()
		s.receivedSegments[segmentName] = buf
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	}

	ci := make([]chunkparser.ChunkData, 0, 2)

	buf := make([]byte, 32*1024)
	cp := chunkparser.NewMP4ChunkParser(r.Body, buf, func(cd chunkparser.ChunkData) error {
		cd.Data = bytes.Clone(cd.Data) // the parser reuses its buffer
		ci = append(ci, cd)
		return nil
	})

	err := cp.Parse()
	if err == nil {
		s.mu.Lock()
		for _, c := range ci {
			s.receivedSegments[segmentName] = append(s.receivedSegments[segmentName], c.Data...)
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusInternalServerError)
	slog.Error("Failed to parse MP4 chunk", "err", err)
}

// TestCmafSourceChunkedNoHoldBack checks that all bytes of a Write reach the
// receiver before the next Write is made, so that no part of a CMAF chunk
// is delayed until the next chunk is produced.
func TestCmafSourceChunkedNoHoldBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		received := make(chan int, 100)
		recServer := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			buf := make([]byte, 16*1024)
			for {
				n, err := r.Body.Read(buf)
				if n > 0 {
					received <- n
				}
				if err != nil {
					break
				}
			}
			w.WriteHeader(http.StatusOK)
		}))
		client := recServer.Client()

		cs := newCmafSource(slog.Default(), client, recServer.URL+"/seg.m4s", "video", "", "", true)
		sendDone := make(chan error, 1)
		go func() {
			sendDone <- cs.sendChunked(context.Background())
		}()

		// The fake clock only reaches the timeout if the bytes are held back.
		waitForBytes := func(want int) {
			t.Helper()
			got := 0
			timeout := time.After(2 * time.Second)
			for got < want {
				select {
				case n := <-received:
					got += n
				case <-timeout:
					t.Fatalf("received %d of %d bytes before next write", got, want)
				}
			}
			require.Equal(t, want, got)
		}

		// Sizes below, at, and above the 32KB io.Copy buffer size of the HTTP client
		for _, size := range []int{100, 32 * 1024, 60_000, 100_000} {
			n, err := cs.Write(make([]byte, size))
			require.NoError(t, err)
			require.Equal(t, size, n)
			waitForBytes(size)
		}
		require.NoError(t, cs.pw.Close())
		require.NoError(t, <-sendDone)
	})
}

// TestCmafSourceChunkedReceiverGone checks that a writer is not blocked
// forever if the request fails.
func TestCmafSourceChunkedReceiverGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The request fails without the body being read or closed
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("receiver gone")
		})}
		cs := newCmafSource(slog.Default(), client, "http://example.com/seg.m4s", "video", "", "", true)
		sendDone := make(chan error, 1)
		go func() {
			sendDone <- cs.sendChunked(context.Background())
		}()
		writeErr := make(chan error, 1)
		go func() {
			var err error
			for err == nil {
				_, err = cs.Write(make([]byte, 1000))
			}
			writeErr <- err
		}()
		select {
		case err := <-writeErr:
			require.Error(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("writer blocked after failed request")
		}
		require.Error(t, <-sendDone)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestCmafIngesterSegmentAfterAvailability checks that a chunked segment sent
// after its availability time is paced against the current time, so that
// it is completed when it ends, rather than late by the time it was started late.
func TestCmafIngesterSegmentAfterAvailability(t *testing.T) {
	cfg := ServerConfig{
		VodRoot:   "testdata/assets",
		TimeoutS:  0,
		LogFormat: logging.LogText,
		LogLevel:  "info",
	}
	err := logging.InitSlog(cfg.LogLevel, cfg.LogFormat)
	require.NoError(t, err)

	// The bubble's fake clock makes the waiting and the pacing take no real time.
	synctest.Test(t, func(t *testing.T) {
		server, err := SetupServer(context.Background(), &cfg)
		require.NoError(t, err)
		cm := NewCmafIngesterMgr(server)
		cm.Start()

		var mu sync.Mutex
		completedMS := make(map[string]int)
		recServer := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			completedMS[r.URL.Path] = unixMS()
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		cm.client = recServer.Client()

		// 2s segments with 0.5s chunks. With ato 1.5s, a segment is available after its first chunk.
		setup := CmafIngesterSetup{
			DestRoot: recServer.URL,
			DestName: "testpic_ingest",
			URL:      "/livesim2/ato_1.5/chunkdur_0.5/testpic_2s/Manifest.mpd",
		}
		cId, err := cm.NewCmafIngester(setup)
		require.NoError(t, err)
		c := cm.ingesters[cId]

		// Pick the segment in progress, and start sending it at least minLateMS after its availability time
		const minLateMS = 500
		segNr := findLastSegNr(c.cfg, c.asset, unixMS(), c.asset.refRep) + 1
		availMS, err := calcSegmentAvailabilityTime(c.asset, c.asset.refRep, uint32(segNr), c.cfg)
		require.NoError(t, err)
		if wait := int(availMS) + minLateMS - unixMS(); wait > 0 {
			time.Sleep(time.Duration(wait) * time.Millisecond)
		}
		lateMS := unixMS() - int(availMS)
		segEndMS := int(availMS) + 1500

		err = c.sendMediaSegments(context.Background(), segNr, int(availMS), false)
		require.NoError(t, err)

		mu.Lock()
		defer mu.Unlock()
		require.Len(t, completedMS, len(c.repsData))
		for path, doneMS := range completedMS {
			delayMS := doneMS - segEndMS
			require.Less(t, delayMS, lateMS/2, "segment %s completed %dms after its end, started %dms late",
				path, delayMS, lateMS)
		}
	})
}

func TestRepLabels(t *testing.T) {
	const mpdStr = `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period>
    <GroupLabel id="2">Audio</GroupLabel>
    <AdaptationSet>
      <GroupLabel id="1" lang="en">Main video</GroupLabel>
      <Label id="1" lang="sv-SE">Huvudvideo</Label>
      <Representation id="V300"/>
      <Representation id="V600">
        <Label id="1" lang="en">Main video 600kbps</Label>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`
	mpdIn, err := mpd.ReadFromString(mpdStr)
	require.NoError(t, err)
	reps := mpdIn.Periods[0].AdaptationSets[0].Representations

	labels, groupLabels := repLabels(reps[0])
	require.Len(t, labels, 1)
	require.Equal(t, "Huvudvideo", labels[0].Value, "labels of the Adaptation Set")
	require.Len(t, groupLabels, 2)
	require.Equal(t, "Main video", groupLabels[0].Value)
	require.Equal(t, "Audio", groupLabels[1].Value)

	labels, _ = repLabels(reps[1])
	require.Len(t, labels, 1)
	require.Equal(t, "Main video 600kbps", labels[0].Value, "labels of the Representation")
}

func TestLablBoxes(t *testing.T) {
	labels := []*mpd.LabelType{
		{Id: 1, Lang: "sv-SE", Value: "Huvudvideo"},
		{Value: "No group"},
		{Id: 70000, Value: "Too large id"},
	}
	groupLabels := []*mpd.LabelType{
		{Id: 1, Lang: "en", Value: "Main video"},
		{Value: "Group label with id 0"},
		{Id: 2, Value: "Group without labels"},
	}
	boxes := lablBoxes(labels, groupLabels)
	require.Equal(t, []*mp4.LablBox{
		{LabelID: 1, Language: "sv-SE", Label: "Huvudvideo"},
		{Label: "No group"},
		{Flags: mp4.LablIsGroupLabelFlag, LabelID: 1, Language: "en", Label: "Main video"},
	}, boxes)
}

func TestSetRawInitPropsLabels(t *testing.T) {
	rawInit, err := os.ReadFile("testdata/assets/testpic_2s/V300/init.mp4")
	require.NoError(t, err)
	rd := cmafRepData{
		bandWidth: 300000,
		roles:     []*mpd.DescriptorType{{SchemeIdUri: "urn:mpeg:dash:role:2011", Value: "main"}},
		labels:    []*mpd.LabelType{{Id: 1, Lang: "sv-SE", Value: "Huvudvideo"}},
		groupLabels: []*mpd.LabelType{
			{Id: 1, Lang: "en", Value: "Main video"},
		},
	}
	outInit, err := setRawInitProps(rawInit, rd, 0)
	require.NoError(t, err)
	trak := decodeInit(t, outInit).Moov.Trak
	require.NotNil(t, trak.Udta)
	require.Len(t, trak.Udta.Children, 3, "one kind and two labl boxes")
	kind, ok := trak.Udta.Children[0].(*mp4.KindBox)
	require.True(t, ok)
	require.Equal(t, "main", kind.Value)
	require.Len(t, trak.Udta.Labls, 2)
	require.Equal(t, "Huvudvideo", trak.Udta.Labls[0].Label)
	group := trak.Udta.GroupLabl(1)
	require.NotNil(t, group)
	require.Equal(t, "Main video", group.Label)

	// Labels from the MPD replace those already in the init segment, in its only udta box.
	rd = cmafRepData{bandWidth: 300000, labels: []*mpd.LabelType{{Lang: "en", Value: "Video"}}}
	outInit, err = setRawInitProps(outInit, rd, 0)
	require.NoError(t, err)
	trak = decodeInit(t, outInit).Moov.Trak
	nrUdta := 0
	for _, c := range trak.Children {
		if _, ok := c.(*mp4.UdtaBox); ok {
			nrUdta++
		}
	}
	require.Equal(t, 1, nrUdta)
	require.Len(t, trak.Udta.Children, 2, "kind box kept, labl boxes replaced")
	require.Len(t, trak.Udta.Labls, 1)
	require.Equal(t, "Video", trak.Udta.Labls[0].Label)
	require.False(t, trak.Udta.Labls[0].IsGroupLabel())
}

func decodeInit(t *testing.T, rawInit []byte) *mp4.InitSegment {
	t.Helper()
	f, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(rawInit))
	require.NoError(t, err)
	require.NotNil(t, f.Init)
	return f.Init
}
