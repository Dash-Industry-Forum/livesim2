package app

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Eyevinn/dash-mpd/mpd"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file cover ingest sources that send tracks in parallel, resend init
// segments, number their fragments, have media times that are not multiples of the segment
// duration, or have outages.

const (
	testCh       = "ch"
	testVideoDur = 172800 // duration of the video segments made by videoSegment, 1.92s
	testEpochNr  = 896605656
)

// testIngest is a receiver with the channel testCh in a synctest bubble.
type testIngest struct {
	t        *testing.T
	receiver *Receiver
	client   *http.Client
	url      string
	chDir    string
}

// runIngest runs f in a synctest bubble with a receiver that stores in dir.
func runIngest(t *testing.T, dir string, startNr int, f func(ti *testIngest)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		opts := Options{prefix: "/upload", timeShiftBufferDepthS: 30, storage: dir}
		ctx, cancel := context.WithCancel(context.Background())
		cfg := &Config{Channels: []ChannelConfig{{Name: testCh, StartNr: startNr}}}
		receiver, err := NewReceiver(ctx, &opts, cfg)
		require.NoError(t, err)
		defer func() {
			cancel()
			receiver.WaitAll()
		}()
		server := httptest.NewTestServer(t, setupRouter(receiver, opts.storage, ""))
		f(&testIngest{t: t, receiver: receiver, client: server.Client(),
			url: server.URL + "/upload/" + testCh, chDir: filepath.Join(dir, testCh)})
	})
}

// post sends body to a track and returns the status code. It may be called from any goroutine.
func (ti *testIngest) post(track string, body []byte) int {
	resp, err := ti.client.Post(fmt.Sprintf("%s/Streams(%s)", ti.url, track), "video/mp4", bytes.NewReader(body))
	if !assert.NoError(ti.t, err) {
		return 0
	}
	assert.NoError(ti.t, resp.Body.Close())
	return resp.StatusCode
}

// send sends body to a track and waits until the channel has handled it.
func (ti *testIngest) send(track string, body []byte) {
	ti.t.Helper()
	require.Equal(ti.t, http.StatusOK, ti.post(track, body))
	synctest.Wait()
}

func (ti *testIngest) timelineMPD() *mpd.MPD {
	ti.t.Helper()
	return readMPD(ti.t, filepath.Join(ti.chDir, timelineNrMPD))
}

// chunkTimes returns the tfdt times of the fragments of a stored segment.
func (ti *testIngest) chunkTimes(track string, nr int) []int {
	ti.t.Helper()
	f, err := mp4.ReadMP4File(filepath.Join(ti.chDir, track, fmt.Sprintf("%d.cmfv", nr)))
	require.NoError(ti.t, err)
	var times []int
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			assert.Equal(ti.t, nr, int(frag.Moof.Mfhd.SequenceNumber), "mfhd number")
			times = append(times, int(frag.Moof.Traf.Tfdt.BaseMediaDecodeTime()))
		}
	}
	return times
}

// videoSegment returns a video segment of duration testVideoDur with two chunks, which starts
// at time and has the mfhd numbers mfhdNrs.
func videoSegment(t *testing.T, time uint64, mfhdNrs [2]uint32) []byte {
	t.Helper()
	const srcCh = "awsMediaLiveScte35"
	data, err := os.ReadFile(filepath.Join("testdata", srcCh, "video", "896605656.cmfv"))
	require.NoError(t, err)
	chunks := splitInTwoChunks(t, "testdata", srcCh, trTestData{trName: "video", ext: ".cmfv"}, data)
	f, err := mp4.DecodeFile(bytes.NewReader(bytes.Join(chunks[:], nil)))
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, f.Segments[0].Styp.Encode(&out))
	i := 0
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			frag.Moof.Mfhd.SequenceNumber = mfhdNrs[i]
			frag.Moof.Traf.Tfdt.SetBaseMediaDecodeTime(time + uint64(i)*testVideoDur/2)
			require.NoError(t, frag.Encode(&out))
			i++
		}
	}
	require.Equal(t, 2, i)
	return out.Bytes()
}

// segmentNrs returns the first and last segment number of an Adaptation Set, and its start time.
func segmentNrs(as *mpd.AdaptationSetType) (first, last, startTime int) {
	st := as.SegmentTemplate
	first = int(*st.StartNumber)
	last = first - 1
	for _, s := range st.SegmentTimeline.S {
		last += int(s.R) + 1
	}
	return first, last, int(*st.SegmentTimeline.S[0].T)
}

// TestParallelTracks checks that the tracks of a new channel can be sent in parallel.
func TestParallelTracks(t *testing.T) {
	const nrTracks = 16
	init, _ := videoTestData(t)
	bodies := [][]byte{init}
	for nr := range uint32(5) {
		bodies = append(bodies, videoSegment(t, uint64(nr)*testVideoDur, [2]uint32{nr, nr}))
	}
	for range 5 {
		runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
			for _, body := range bodies {
				var wg sync.WaitGroup
				for i := range nrTracks {
					wg.Go(func() {
						assert.Equal(ti.t, http.StatusOK, ti.post(fmt.Sprintf("video%d.cmfv", i), body))
					})
				}
				wg.Wait()
			}
			synctest.Wait()
			ass := ti.timelineMPD().Periods[0].AdaptationSets
			require.Len(ti.t, ass, 1)
			assert.Len(ti.t, ass[0].Representations, nrTracks)
			_, last, _ := segmentNrs(ass[0])
			assert.Equal(ti.t, 4, last, "last segment")
		})
	}
}

// TestStartWithTrackWithoutSegments checks that a channel starts although one of its tracks
// has sent only its init segment.
func TestStartWithTrackWithoutSegments(t *testing.T) {
	init, _ := videoTestData(t)
	runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
		ti.send("video.cmfv", init)
		ti.send("late.cmfv", init)
		for nr := range uint32(2) {
			ti.send("video.cmfv", videoSegment(ti.t, uint64(nr)*testVideoDur, [2]uint32{nr, nr}))
		}
		reps := readMPD(ti.t, filepath.Join(ti.chDir, "manifest.mpd")).Periods[0].AdaptationSets[0].Representations
		require.Len(ti.t, reps, 2)
		assert.Equal(ti.t, "25/1", string(reps[0].FrameRate), "frame rate of segments with two chunks")
	})
}

// TestTimeShift checks that all chunks are shifted when the segment times are not multiples of
// the segment duration, also for times since 1970.
func TestTimeShift(t *testing.T) {
	const offset = 9000
	init, _ := videoTestData(t)
	for _, firstNr := range []int{0, testEpochNr} {
		t.Run(fmt.Sprintf("firstNr=%d", firstNr), func(t *testing.T) {
			runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
				ti.send("video.cmfv", init)
				for i := range 5 {
					nr := uint32(firstNr + i)
					ti.send("video.cmfv", videoSegment(ti.t, uint64(nr)*testVideoDur+offset, [2]uint32{nr, nr}))
				}
				// The channel starts at the second segment, and the times are shifted forward
				// to the next multiple.
				for nr := firstNr + 3; nr <= firstNr+5; nr++ {
					start := nr * testVideoDur
					assert.Equal(ti.t, []int{start, start + testVideoDur/2}, ti.chunkTimes("video", nr), "segment %d", nr)
				}
				first, last, startTime := segmentNrs(ti.timelineMPD().Periods[0].AdaptationSets[0])
				assert.Equal(ti.t, []int{firstNr + 3, firstNr + 5, (firstNr + 3) * testVideoDur}, []int{first, last, startTime})
			})
		})
	}
}

// addPrfts adds a prft box in front of each moof of a segment. The media time is mediaOffset after
// the tfdt time. The boxes have version 0 if the media time fits.
func addPrfts(t *testing.T, segment []byte, mediaOffset uint64) []byte {
	t.Helper()
	f, err := mp4.DecodeFile(bytes.NewReader(segment))
	require.NoError(t, err)
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			mediaTime := frag.Moof.Traf.Tfdt.BaseMediaDecodeTime() + mediaOffset
			prft := mp4.CreatePrftBox(0, mp4.PrftTimeEncoderInput, 1, testNTP(mediaTime), mediaTime)
			if mediaTime > math.MaxUint32 {
				prft.Version = 1
			}
			frag.Children = slices.Insert(frag.Children, 0, mp4.Box(prft))
		}
	}
	var out bytes.Buffer
	require.NoError(t, f.Encode(&out))
	return out.Bytes()
}

// testNTP returns an NTP time that is unique for the media time.
func testNTP(mediaTime uint64) mp4.NTP64 {
	return mp4.NTP64(mp4.NTPEpochOffset<<32 + mediaTime)
}

// readPrfts returns the prft boxes of a stored segment, one per fragment, and the tfdt times.
func (ti *testIngest) readPrfts(track, name string) (prfts []*mp4.PrftBox, times []uint64) {
	ti.t.Helper()
	f, err := mp4.ReadMP4File(filepath.Join(ti.chDir, track, name))
	require.NoError(ti.t, err)
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			require.Len(ti.t, frag.Prfts, 1)
			assert.Equal(ti.t, int(frag.Moof.Size()+frag.Mdat.HeaderSize()), int(frag.Moof.Traf.Trun.DataOffset))
			prfts = append(prfts, frag.Prft)
			times = append(times, frag.Moof.Traf.Tfdt.BaseMediaDecodeTime())
		}
	}
	return prfts, times
}

// TestPrftTimeShift checks that the media times of the prft boxes are shifted like the media, and that
// their NTP times are kept.
func TestPrftTimeShift(t *testing.T) {
	const offset = 9000
	const timeShift = testVideoDur - offset
	const mediaOffset = 7200         // composition offset of the first presented frame
	const lastNrBefore32Bits = 24855 // the shift moves the media time of its first chunk beyond 32 bits
	require.Less(t, lastNrBefore32Bits*testVideoDur+offset+mediaOffset, math.MaxUint32)
	require.Greater(t, (lastNrBefore32Bits+1)*testVideoDur, math.MaxUint32)
	init, _ := videoTestData(t)
	for _, firstNr := range []int{0, lastNrBefore32Bits - 2, testEpochNr} {
		t.Run(fmt.Sprintf("firstNr=%d", firstNr), func(t *testing.T) {
			runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
				ti.send("video.cmfv", init)
				for i := range 5 {
					nr := uint32(firstNr + i)
					segment := videoSegment(ti.t, uint64(nr)*testVideoDur+offset, [2]uint32{nr, nr})
					ti.send("video.cmfv", addPrfts(ti.t, segment, mediaOffset))
				}
				for nr := firstNr + 3; nr <= firstNr+5; nr++ {
					prfts, times := ti.readPrfts("video", fmt.Sprintf("%d.cmfv", nr))
					require.Len(ti.t, prfts, 2)
					for i, prft := range prfts {
						assert.Equal(ti.t, uint64(nr*testVideoDur+i*testVideoDur/2), times[i], "segment %d", nr)
						assert.Equal(ti.t, times[i]+mediaOffset, prft.MediaTime, "segment %d", nr)
						assert.Equal(ti.t, testNTP(prft.MediaTime-timeShift), prft.NTPTimestamp, "segment %d", nr)
						assert.Equal(ti.t, prft.MediaTime > math.MaxUint32, prft.Version == 1, "segment %d", nr)
					}
				}
			})
		})
	}
}

// TestPrftRescale checks that the media time of a prft box is rescaled like the media, for a text
// track with timescale 50000, which the receiver changes to 1000.
func TestPrftRescale(t *testing.T) {
	const inTime = 86208554400000
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", "zero_3.84s", "text-nor-0", name))
		require.NoError(t, err)
		return data
	}
	runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
		ti.send("text.cmft", read("init_org.cmft"))
		ti.send("text.cmft", addPrfts(ti.t, read("0.cmft"), 0))
		prfts, times := ti.readPrfts("text", "8090.cmft")
		require.Len(ti.t, prfts, 1)
		assert.Equal(ti.t, uint64(inTime/50), times[0])
		assert.Equal(ti.t, uint64(inTime/50), prfts[0].MediaTime)
		assert.Equal(ti.t, testNTP(inTime), prfts[0].NTPTimestamp)
	})
}

// boxTypes returns the types of the top-level boxes of a segment.
func boxTypes(f *mp4.File) []string {
	var types []string
	for _, box := range f.Children {
		types = append(types, box.Type())
	}
	return types
}

// addEmsgSidx adds emsg, prft and sidx boxes to a video segment with two chunks that starts at time
// start. The events of the version 1 emsg boxes are one second after the start. The sidx box has one
// reference per chunk. The tfdt and prft boxes have version boxVersion if their times fit.
func addEmsgSidx(t *testing.T, segment []byte, start uint64, withStyp bool, boxVersion byte) []byte {
	t.Helper()
	f, err := mp4.DecodeFile(bytes.NewReader(segment))
	require.NoError(t, err)
	encode := func(boxes ...mp4.Box) []byte {
		var buf bytes.Buffer
		for _, box := range boxes {
			require.NoError(t, box.Encode(&buf))
		}
		return buf.Bytes()
	}
	emsg := func(timescale uint32) *mp4.EmsgBox {
		return &mp4.EmsgBox{Version: 1, TimeScale: timescale, SchemeIDURI: "urn:scte:scte35:2013:bin",
			PresentationTime: start*uint64(timescale)/90000 + uint64(timescale)}
	}
	var chunks [][]byte
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			tfdt := frag.Moof.Traf.Tfdt
			tfdt.Version = max(tfdt.Version, boxVersion)
			frag.SetTrunDataOffsets()
			mediaTime := tfdt.BaseMediaDecodeTime()
			prft := mp4.CreatePrftBox(tfdt.Version, mp4.PrftTimeEncoderInput, 1, testNTP(mediaTime), mediaTime)
			chunks = append(chunks, encode(prft, frag.Moof, frag.Mdat))
		}
	}
	require.Len(t, chunks, 2)
	emsgV0 := &mp4.EmsgBox{Version: 0, TimeScale: 90000, PresentationTimeDelta: 90000, SchemeIDURI: "urn:x"}
	chunks[0] = slices.Concat(encode(emsgV0), chunks[0])
	chunks[1] = slices.Concat(encode(emsg(1000)), chunks[1])
	sidx := &mp4.SidxBox{Version: boxVersion, ReferenceID: 1, Timescale: 90000, EarliestPresentationTime: start}
	if start > math.MaxUint32 {
		sidx.Version = 1
	}
	for _, chunk := range chunks {
		sidx.SidxRefs = append(sidx.SidxRefs,
			mp4.SidxRef{ReferencedSize: uint32(len(chunk)), SubSegmentDuration: testVideoDur / 2})
	}
	var out []byte
	if withStyp {
		out = encode(f.Segments[0].Styp)
	}
	return slices.Concat(out, encode(emsg(90000), sidx), chunks[0], chunks[1])
}

// TestEmsgSidxTimeShift checks that emsg and sidx boxes are kept in place when the media is shifted, that
// their times are shifted with it, and that the sizes in the sidx box are still correct.
func TestEmsgSidxTimeShift(t *testing.T) {
	const offset = 9000
	// The shift moves the second chunk of this segment beyond 32 bits, and the first chunk of the next one.
	// If their tfdt and prft boxes have version 0, they grow.
	const nrAt32Bits = 24855
	require.Less(t, nrAt32Bits*testVideoDur+offset+testVideoDur/2-testVideoDur, math.MaxUint32)
	require.Less(t, nrAt32Bits*testVideoDur, math.MaxUint32)
	require.Greater(t, nrAt32Bits*testVideoDur+testVideoDur/2, math.MaxUint32)
	require.Less(t, nrAt32Bits*testVideoDur+offset, math.MaxUint32)
	init, _ := videoTestData(t)
	type testCase struct {
		firstNr    int
		withStyp   bool
		boxVersion byte
	}
	var cases []testCase
	for _, firstNr := range []int{0, nrAt32Bits - 4, testEpochNr} {
		for _, withStyp := range []bool{true, false} {
			for _, boxVersion := range []byte{0, 1} {
				cases = append(cases, testCase{firstNr: firstNr, withStyp: withStyp, boxVersion: boxVersion})
			}
		}
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("firstNr=%d,styp=%t,version=%d", c.firstNr, c.withStyp, c.boxVersion), func(t *testing.T) {
			wantTypes := []string{"emsg", "sidx", "emsg", "prft", "moof", "mdat", "emsg", "prft", "moof", "mdat"}
			if c.withStyp {
				wantTypes = slices.Insert(wantTypes, 0, "styp")
			}
			runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
				ti.send("video.cmfv", init)
				var segments [][]byte
				for i := range 5 {
					nr := uint32(c.firstNr + i)
					start := uint64(nr)*testVideoDur + offset
					segment := videoSegment(ti.t, start, [2]uint32{nr, nr})
					segments = append(segments, addEmsgSidx(ti.t, segment, start, c.withStyp, c.boxVersion))
				}
				if c.withStyp {
					// The channel has started after two segments. Send the others in one request.
					segments = append(segments[:2], slices.Concat(segments[2:]...))
				}
				for _, segment := range segments {
					ti.send("video.cmfv", segment)
				}
				for nr := c.firstNr + 3; nr <= c.firstNr+5; nr++ {
					start := uint64(nr * testVideoDur)
					f, err := mp4.ReadMP4File(filepath.Join(ti.chDir, "video", fmt.Sprintf("%d.cmfv", nr)))
					require.NoError(ti.t, err)
					require.Equal(ti.t, wantTypes, boxTypes(f))
					var emsgs []*mp4.EmsgBox
					var sidx *mp4.SidxBox
					var chunkSizes []int // sizes of the chunks after the sidx box, which end with an mdat box
					size := 0
					for _, child := range f.Children {
						size += int(child.Size())
						switch box := child.(type) {
						case *mp4.EmsgBox:
							emsgs = append(emsgs, box)
						case *mp4.SidxBox:
							sidx = box
							size = 0
						case *mp4.MdatBox:
							chunkSizes = append(chunkSizes, size)
							size = 0
						case *mp4.MoofBox:
							assert.GreaterOrEqual(ti.t, box.Traf.Tfdt.Version, c.boxVersion, "tfdt version")
						}
					}
					assert.Equal(ti.t, []int{int(start), int(start) + testVideoDur/2}, ti.chunkTimes("video", nr))
					assert.Equal(ti.t, start+90000, emsgs[0].PresentationTime, "version 1")
					assert.Equal(ti.t, uint32(90000), emsgs[1].PresentationTimeDelta, "version 0")
					assert.Equal(ti.t, start/90+1000, emsgs[2].PresentationTime, "second chunk, timescale 1000")
					assert.Equal(ti.t, start, sidx.EarliestPresentationTime)
					require.Len(ti.t, sidx.SidxRefs, 2)
					for i, ref := range sidx.SidxRefs {
						assert.Equal(ti.t, chunkSizes[i], int(ref.ReferencedSize), "segment %d chunk %d", nr, i)
					}
				}
			})
		})
	}
}

// TestEmsgSidxRescale checks that emsg and sidx boxes, which have their own timescale, are not changed when the
// timescale of a text track is.
func TestEmsgSidxRescale(t *testing.T) {
	const inTime = 86208554400000
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", "zero_3.84s", "text-nor-0", name))
		require.NoError(t, err)
		return data
	}
	sidx := &mp4.SidxBox{Version: 1, ReferenceID: 1, Timescale: 50000, EarliestPresentationTime: inTime,
		SidxRefs: []mp4.SidxRef{{ReferencedSize: 1000, SubSegmentDuration: 192000}}}
	emsg := &mp4.EmsgBox{Version: 1, TimeScale: 50000, PresentationTime: inTime, SchemeIDURI: "urn:x"}
	f, err := mp4.DecodeFile(bytes.NewReader(read("0.cmft")))
	require.NoError(t, err)
	f.Children = slices.Insert(f.Children, slices.Index(boxTypes(f), "moof"), mp4.Box(sidx), mp4.Box(emsg))
	f.FragEncMode = mp4.EncModeBoxTree
	var segment bytes.Buffer
	require.NoError(t, f.Encode(&segment))
	runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
		ti.send("text.cmft", read("init_org.cmft"))
		ti.send("text.cmft", segment.Bytes())
		got, err := mp4.ReadMP4File(filepath.Join(ti.chDir, "text", "8090.cmft"))
		require.NoError(ti.t, err)
		require.Equal(ti.t, boxTypes(f), boxTypes(got))
		frag := got.Segments[0].Fragments[0]
		assert.Equal(ti.t, uint64(inTime/50), frag.Moof.Traf.Tfdt.BaseMediaDecodeTime())
		require.Len(ti.t, frag.Emsgs, 1)
		assert.Equal(ti.t, emsg, frag.Emsgs[0])
		require.NotNil(ti.t, got.Sidx, "there is no styp box, so the sidx box belongs to the file")
		assert.Equal(ti.t, sidx.EarliestPresentationTime, got.Sidx.EarliestPresentationTime)
	})
}

// TestFragmentNumbers checks a source that has times from 0 and counts fragments in mfhd, as
// FFmpeg does. The first mfhd number is 1. Segments are then numbered by their time.
func TestFragmentNumbers(t *testing.T) {
	init, _ := videoTestData(t)
	for _, startNr := range []int{0, 1} {
		t.Run(fmt.Sprintf("startNr=%d", startNr), func(t *testing.T) {
			runIngest(t, t.TempDir(), startNr, func(ti *testIngest) {
				ti.send("video.cmfv", init)
				const nrSegs = 30
				for i := range uint32(nrSegs) {
					ti.send("video.cmfv", videoSegment(ti.t, uint64(i)*testVideoDur, [2]uint32{2*i + 1, 2*i + 2}))
				}
				first, last, startTime := segmentNrs(ti.timelineMPD().Periods[0].AdaptationSets[0])
				assert.Equal(ti.t, nrSegs-1, last)
				assert.Equal(ti.t, first*testVideoDur, startTime)
				assert.Greater(ti.t, last-first, 10)
				for nr := first; nr <= last; nr++ {
					assert.Equal(ti.t, nr*testVideoDur, ti.chunkTimes("video", nr)[0])
				}
				assert.False(ti.t, testFileExists(filepath.Join(ti.chDir, "video", "5.cmfv")), "old segments are deleted")
			})
		})
	}
}

// TestResentInit checks that init segments that are sent again, before or after the start of
// the channel or after a restart of the receiver, do not change the MPD.
func TestResentInit(t *testing.T) {
	const srcCh = "awsMediaLiveScte35"
	read := func(track, name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", srcCh, track, name))
		require.NoError(t, err)
		return data
	}
	// ingest sends the init segments initsBefore times before the media segments and
	// initsAfter times before the last of them. It returns the timeline MPD.
	ingest := func(t *testing.T, dir string, initsBefore, initsAfter int) string {
		var out string
		runIngest(t, dir, 1, func(ti *testIngest) {
			sendInits := func(n int) {
				for range n {
					ti.send("audio.cmfa", read("audio", "init.cmfa"))
					ti.send("video.cmfv", read("video", "init.cmfv"))
				}
			}
			sendInits(initsBefore)
			for nr := 896605655; nr <= 896605658; nr++ {
				if nr == 896605658 {
					sendInits(initsAfter)
				}
				ti.send("video.cmfv", read("video", fmt.Sprintf("%d.cmfv", nr)))
				ti.send("audio.cmfa", read("audio", fmt.Sprintf("%d.cmfa", nr)))
			}
			data, err := os.ReadFile(filepath.Join(ti.chDir, timelineNrMPD))
			require.NoError(ti.t, err)
			out = string(data)
			ch, ok := ti.receiver.channelMgr.GetChannel(testCh)
			require.True(ti.t, ok)
			assert.Equal(ti.t, []string{"audio", "video"}, ch.trIDs)
		})
		return out
	}
	want := ingest(t, t.TempDir(), 1, 0)
	assert.Equal(t, want, ingest(t, t.TempDir(), 2, 0), "resent before the start")
	assert.Equal(t, want, ingest(t, t.TempDir(), 1, 2), "resent after the start")
	dir := t.TempDir()
	ingest(t, dir, 1, 0)
	assert.Equal(t, want, ingest(t, dir, 1, 0), "sent to a restarted receiver, which has loaded the stored ones")
}

// TestLongOutage checks that the channel continues after an outage that is longer than the
// time-shift buffer, both when the buffer is full and when it is not.
func TestLongOutage(t *testing.T) {
	init, _ := videoTestData(t)
	for _, lastBefore := range []uint32{5, 14, 15, 16, 17, 24} {
		t.Run(fmt.Sprintf("lastBefore=%d", lastBefore), func(t *testing.T) {
			runIngest(t, t.TempDir(), 0, func(ti *testIngest) {
				ti.send("video.cmfv", init)
				send := func(from, to uint32) {
					for nr := from; nr <= to; nr++ {
						ti.send("video.cmfv", videoSegment(ti.t, uint64(nr)*testVideoDur, [2]uint32{nr, nr}))
					}
				}
				send(0, lastBefore)
				send(100, 101)
				first, last, _ := segmentNrs(ti.timelineMPD().Periods[0].AdaptationSets[0])
				assert.Equal(ti.t, []int{100, 101}, []int{first, last})
			})
		})
	}
}

// TestSegDataBufferShrink checks that a buffer can be filled after it has been made smaller
// than its content, as when the time-shift buffer is shorter than the initial window.
func TestSegDataBufferShrink(t *testing.T) {
	b := newSegDataBuffer(8)
	for nr := uint32(1); nr <= 5; nr++ {
		require.NoError(t, b.add(recSegData{seqNr: nr}))
	}
	b.resize(3)
	for nr := uint32(6); nr <= 9; nr++ {
		require.NoError(t, b.add(recSegData{seqNr: nr}))
	}
	require.Equal(t, uint32(3), b.nrItems())
	assert.Equal(t, uint32(7), b.items[0].seqNr)
}

func TestRescale(t *testing.T) {
	const epochTime = testEpochNr * testVideoDur
	cases := []struct {
		t        int64
		from, to uint32
		want     int64
	}{
		{t: epochTime, from: 90000, to: 90000, want: epochTime},
		{t: epochTime, from: 90000, to: 48000, want: epochTime / 15 * 8},
		{t: epochTime / 15 * 8, from: 48000, to: 90000, want: epochTime},
		{t: 1_800_000_000 * 10_000_000, from: 10_000_000, to: 1000, want: 1_800_000_000 * 1000},
		{t: 100, from: 90000, to: 1000, want: 1},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, rescale(c.t, c.from, c.to), "%d from %d to %d", c.t, c.from, c.to)
	}
	assert.Equal(t, uint32(testEpochNr), segNrFromTime(epochTime/15*8+500, 48000, testVideoDur, 90000))
}
