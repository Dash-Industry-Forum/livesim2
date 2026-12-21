package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReceivingSeveralObjectsPerRequest checks that a request may carry the init segment and
// several media segments of a track, as when a whole track is sent in one request, and that
// each segment is then stored and listed as when it is sent in a request of its own. A styp
// box that starts a CMAF chunk does not start a segment.
func TestReceivingSeveralObjectsPerRequest(t *testing.T) {
	// Each function returns the bodies of the requests that send the init segment and the
	// media segments of a track.
	perObject := func(init []byte, segs [][]byte) [][]byte {
		return append([][]byte{init}, segs...)
	}
	cases := []struct {
		desc     string
		requests func(init []byte, segs [][]byte) [][]byte
	}{
		{
			desc: "init and segments in one request",
			requests: func(init []byte, segs [][]byte) [][]byte {
				return [][]byte{slices.Concat(append([][]byte{init}, segs...)...)}
			},
		},
		{
			desc: "init, then segments in one request",
			requests: func(init []byte, segs [][]byte) [][]byte {
				return [][]byte{init, slices.Concat(segs...)}
			},
		},
		{
			desc: "init and segments in one request that ends with an mfra box",
			requests: func(init []byte, segs [][]byte) [][]byte {
				emptyMfra := []byte{0, 0, 0, 8, 'm', 'f', 'r', 'a'}
				return [][]byte{slices.Concat(append(append([][]byte{init}, segs...), emptyMfra)...)}
			},
		},
		{
			desc: "two requests with init and segments",
			requests: func(init []byte, segs [][]byte) [][]byte {
				half := len(segs) / 2
				return [][]byte{
					slices.Concat(append([][]byte{init}, segs[:half]...)...),
					slices.Concat(append([][]byte{init}, segs[half:]...)...),
				}
			},
		},
	}
	for _, ck := range []chunking{noChunks, twoChunks, twoChunksWithStyp} {
		wantFiles, sent, wantTimeline := ingestTrackByTrack(t, perObject, ck)
		require.Len(t, wantFiles, 3*6, "init, init_org and four segments per track")
		for name, data := range sent {
			require.True(t, bytes.Equal(data, wantFiles[name]), "%s stored as sent, chunks=%s", name, ck)
		}
		require.NotEmpty(t, wantTimeline)
		for _, c := range cases {
			t.Run(fmt.Sprintf("%s/chunks=%s", c.desc, ck), func(t *testing.T) {
				files, _, timeline := ingestTrackByTrack(t, c.requests, ck)
				assert.Equal(t, slices.Sorted(maps.Keys(wantFiles)), slices.Sorted(maps.Keys(files)), "stored files")
				for name, data := range wantFiles {
					assert.True(t, bytes.Equal(data, files[name]), "content of %s", name)
				}
				assert.Equal(t, wantTimeline, timeline, "SegmentTimelines")
			})
		}
	}
}

// chunking says how the video segments are split into CMAF chunks.
type chunking string

const (
	// noChunks keeps each segment as one chunk.
	noChunks chunking = "one"
	// twoChunks splits each segment into two chunks, of which the first starts with the
	// styp box of the segment.
	twoChunks chunking = "two"
	// twoChunksWithStyp splits as twoChunks and starts the second chunk with a styp box with
	// the CMAF chunk brand cmfl.
	twoChunksWithStyp chunking = "two-with-styp"
)

// ingestTrackByTrack sends the tracks of the awsMediaLiveScte35 test channel, one after the
// other, in the requests that requests gives, with the video segments split as ck says.
// It returns the stored track files, the media segments sent, with the paths they are stored
// at, and the SegmentTimeline of each Adaptation Set.
func ingestTrackByTrack(t *testing.T, requests func(init []byte, segs [][]byte) [][]byte,
	ck chunking) (files, sent map[string][]byte, timeline []string) {
	t.Helper()
	const chName = "awsMediaLiveScte35"
	srcDir := "testdata"
	tmpDir := t.TempDir()
	files = make(map[string][]byte)
	sent = make(map[string][]byte)
	synctest.Test(t, func(t *testing.T) {
		opts := Options{prefix: "/upload", timeShiftBufferDepthS: 30, storage: tmpDir}
		ctx, cancel := context.WithCancel(context.Background())
		cfg := &Config{Channels: []ChannelConfig{{Name: chName, StartNr: 1}}}
		receiver, err := NewReceiver(ctx, &opts, cfg)
		require.NoError(t, err)
		defer func() {
			cancel()
			receiver.WaitAll()
		}()
		server := httptest.NewTestServer(t, setupRouter(receiver, opts.storage, ""))
		client := server.Client()
		trDatas := createTrackTestData(t, srcDir, chName)
		// The video track comes first, since it sets the segment duration of the channel.
		i := slices.IndexFunc(trDatas, func(trd trTestData) bool { return trd.trName == "video" })
		require.GreaterOrEqual(t, i, 0)
		trDatas[0], trDatas[i] = trDatas[i], trDatas[0]
		for _, trd := range trDatas {
			trDir := filepath.Join(srcDir, chName, trd.trName)
			init, err := os.ReadFile(filepath.Join(trDir, "init"+trd.ext))
			require.NoError(t, err)
			var segs [][]byte
			for nr := trd.minNr; nr <= trd.maxNr; nr++ {
				seg, err := os.ReadFile(filepath.Join(trDir, fmt.Sprintf("%d%s", nr, trd.ext)))
				require.NoError(t, err)
				if ck != noChunks && trd.trName == "video" {
					chunks := splitInTwoChunks(t, srcDir, chName, trd, seg)
					if ck == twoChunksWithStyp {
						chunks[1] = slices.Concat(encodeBox(t, mp4.NewStyp("cmfl", 0, []string{"cmfl"})), chunks[1])
					}
					seg = slices.Concat(chunks[:]...)
				}
				segs = append(segs, seg)
				// The segment number is the mfhd sequence number, less StartNr.
				sent[filepath.Join(trd.trName, fmt.Sprintf("%d%s", nr-1, trd.ext))] = seg
			}
			url := fmt.Sprintf("%s%s/%s/Streams(%s%s)", server.URL, opts.prefix, chName, trd.trName, trd.ext)
			for _, body := range requests(init, segs) {
				req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
				require.NoError(t, err)
				req.ContentLength = -1 // chunked transfer encoding
				resp, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusOK, resp.StatusCode)
			}
			synctest.Wait()
		}

		chDir := filepath.Join(tmpDir, chName)
		err = filepath.WalkDir(chDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Dir(path) == chDir {
				return err // only the files in the track directories
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(chDir, path)
			files[rel] = data
			return err
		})
		require.NoError(t, err)
		manifest := readMPD(t, filepath.Join(chDir, timelineNrMPD))
		for _, as := range manifest.Periods[0].AdaptationSets {
			for _, s := range as.SegmentTemplate.SegmentTimeline.S {
				var start uint64
				if s.T != nil {
					start = *s.T
				}
				timeline = append(timeline, fmt.Sprintf("%s t=%d d=%d r=%d", as.ContentType, start, s.D, s.R))
			}
		}
	})
	return files, sent, timeline
}

// TestReceivingRequestCutShort checks a request with the init segment and the media segments
// of the video track, of which the last ends in its mdat: the response is 400, the complete
// segments before it are stored and passed to the channel, and the incomplete one is not stored.
func TestReceivingRequestCutShort(t *testing.T) {
	init, segs := videoTestData(t)
	last := len(segs) - 1
	segs[last] = segs[last][:len(segs[last])-1000]
	codes, files, segDur := ingestVideo(t, [][]byte{slices.Concat(append([][]byte{init}, segs...)...)})
	assert.Equal(t, []int{http.StatusBadRequest}, codes)
	// The stored segment numbers are one less than the incoming, since StartNr is 1.
	assert.Equal(t, []string{"896605654.cmfv", "896605655.cmfv", "896605656.cmfv", "init.cmfv", "init_org.cmfv"}, files)
	// The channel finds its segment duration in the second and third segments, which have
	// the same duration, so the third has been passed on as complete.
	assert.Equal(t, uint32(172800), segDur, "segment duration of the channel")
}

// TestReceivingMediaWithoutSegmentStart checks that media that follows the CMAF header in the
// same request is answered with 400 if it does not start with a styp box that starts a
// segment, since the segments cannot be found then, while segments without styp boxes are
// stored when each comes in a request of its own.
func TestReceivingMediaWithoutSegmentStart(t *testing.T) {
	init, segs := videoTestData(t)
	cmfl := encodeBox(t, mp4.NewStyp("cmfl", 0, []string{"cmfl"}))
	var noStyp, chunkStyp [][]byte
	for _, seg := range segs {
		require.Equal(t, "styp", string(seg[4:8]))
		media := seg[binary.BigEndian.Uint32(seg):]
		noStyp = append(noStyp, media)
		chunkStyp = append(chunkStyp, slices.Concat(cmfl, media))
	}
	initFiles := []string{"init.cmfv", "init_org.cmfv"}
	allFiles := []string{"896605654.cmfv", "896605655.cmfv", "896605656.cmfv", "896605657.cmfv",
		"init.cmfv", "init_org.cmfv"}
	cases := []struct {
		desc      string
		bodies    [][]byte
		wantCodes []int
		wantFiles []string
	}{
		{
			desc:      "init and segments without styp in one request",
			bodies:    [][]byte{slices.Concat(append([][]byte{init}, noStyp...)...)},
			wantCodes: []int{http.StatusBadRequest},
			wantFiles: initFiles,
		},
		{
			desc:      "init and one segment without styp in one request",
			bodies:    [][]byte{slices.Concat(init, noStyp[0])},
			wantCodes: []int{http.StatusBadRequest},
			wantFiles: initFiles,
		},
		{
			desc:      "init and segments with chunk styp boxes in one request",
			bodies:    [][]byte{slices.Concat(append([][]byte{init}, chunkStyp...)...)},
			wantCodes: []int{http.StatusBadRequest},
			wantFiles: initFiles,
		},
		{
			desc:      "init, then each segment without styp in a request of its own",
			bodies:    append([][]byte{init}, noStyp...),
			wantCodes: []int{http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK},
			wantFiles: allFiles,
		},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			codes, files, _ := ingestVideo(t, c.bodies)
			assert.Equal(t, c.wantCodes, codes)
			assert.Equal(t, c.wantFiles, files)
		})
	}
}

// videoTestData returns the init segment and the media segments 896605655 to 896605658 of the
// video track of the awsMediaLiveScte35 test channel.
func videoTestData(t *testing.T) (init []byte, segs [][]byte) {
	t.Helper()
	trDir := filepath.Join("testdata", "awsMediaLiveScte35", "video")
	init, err := os.ReadFile(filepath.Join(trDir, "init.cmfv"))
	require.NoError(t, err)
	for nr := 896605655; nr <= 896605658; nr++ {
		seg, err := os.ReadFile(filepath.Join(trDir, fmt.Sprintf("%d.cmfv", nr)))
		require.NoError(t, err)
		segs = append(segs, seg)
	}
	return init, segs
}

// ingestVideo sends requests with the bodies to the video track of the awsMediaLiveScte35 test
// channel, which has StartNr 1. It returns the status codes of the responses, the names of the
// stored files of the track, and the segment duration that the channel has found.
func ingestVideo(t *testing.T, bodies [][]byte) (codes []int, files []string, segDur uint32) {
	t.Helper()
	const chName = "awsMediaLiveScte35"
	tmpDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		opts := Options{prefix: "/upload", timeShiftBufferDepthS: 30, storage: tmpDir}
		ctx, cancel := context.WithCancel(context.Background())
		cfg := &Config{Channels: []ChannelConfig{{Name: chName, StartNr: 1}}}
		receiver, err := NewReceiver(ctx, &opts, cfg)
		require.NoError(t, err)
		defer func() {
			cancel()
			receiver.WaitAll()
		}()
		server := httptest.NewTestServer(t, setupRouter(receiver, opts.storage, ""))
		client := server.Client()
		url := fmt.Sprintf("%s%s/%s/Streams(video.cmfv)", server.URL, opts.prefix, chName)
		for _, body := range bodies {
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
			require.NoError(t, err)
			req.ContentLength = -1 // chunked transfer encoding
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			codes = append(codes, resp.StatusCode)
		}
		synctest.Wait()
		entries, err := os.ReadDir(filepath.Join(tmpDir, chName, "video"))
		require.NoError(t, err)
		for _, e := range entries {
			files = append(files, e.Name())
		}
		ch, ok := receiver.channelMgr.GetChannel(chName)
		require.True(t, ok)
		ch.mu.RLock()
		segDur = ch.masterSegDuration
		ch.mu.RUnlock()
	})
	return codes, files, segDur
}

// encodeBox returns the bytes of box.
func encodeBox(t *testing.T, box mp4.Box) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, box.Encode(&buf))
	return buf.Bytes()
}
