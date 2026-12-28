# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

Changes since the latest release are listed in [changelog.d](changelog.d/).

## [1.16.0] - 2026-12-28

### Added

- `sgai_` setting `preroll=<dur>`: a preroll ad when a viewer joins (Annex G.23), with other breaks or alone,
  e.g. `sgai_p60:20;preroll=10` or `sgai_preroll=10`
- `sgai_` setting `startwithoffset=<0|1>`: signal `@startWithOffset`, so that a player that executes a break late
  starts the ad pod at the same offset (an error with `clip=0`; never on the preroll)
- `--sgaidemodir` serves an SGAI demo page at `/sgai/demo/` (source in `web/sgai-demo/`): one live stream in two
  Shaka Player 5.4.0 instances that get different personalized ads, as a preroll and at every break.
- Low-latency MPDs (`chunkdur_` with `ato_`) signal the DASH-IF low-latency profile, a Resync element, an MPD validity
  expiration InbandEventStream (not with `periods_`), and `@qualityRanking` in Adaptation Sets with several Representations.
- URL option `prft_1` writes a `ProducerReferenceTimeBox` (`prft`) in front of each media segment or chunk, with the
  encoder input time of its first frame, and signals it in the MPD. CMAF ingest sends the boxes by default (#442)
- Usage metrics at `/metrics`: clients per day and requests by URL option, and page views, with a Grafana dashboard in
  `deployment/grafana/`.
- Experimental C2PA per-segment manifests: URL options `c2pa_seg` and `c2paalg_` (Ed25519, ES256, PS256), server option
  `--c2paseed`, test CA at `/c2pa/testca.pem`. Works with `chunkdur_` (manifest box last) and for encrypted streams.
- `--c2pademodir` serves a C2PA demo page at `/c2pa/demo/` (source in `web/c2pa-demo/`): one live stream signed with
  `c2pa_vsi` and `c2pa_seg`, checked segment by segment in two dash.js players. VSI segments get `Server-Timing` too.
- `--adminaddr` (e.g. `localhost:8889`) serves the endpoints for the operator, `/debug/pprof/` and `/loglevel`.

### Changed

- The SGAI ad-decisioning endpoint (`sgai_` default `ep`) is now `/sgai/ads.mpd`, so Shaka Player no longer sends a
  `HEAD` request before every ad break. `/sgai/ads` still works.
- `sgai_` ad requests carry the Annex I state of every break (`prta_<id>`, `apda_<id>`, `count_<id>`) instead of `prta`
  for one; the SGAI session status page and API show it. Beacons take only `sessionId`, `sid` and `break` from the query.
- `/debug/pprof/` and `/loglevel` are no longer served on the public port, only at the address `--adminaddr`.
- `sgai_` limits the `timeShiftBufferDepth` to 180 s (a larger `tsbd_` is reduced), so the MPD holds at most six breaks.
- Go 1.27.5 or later is required (`go.mod`), for its security fixes in cgo, the go command, the compiler, the linker,
  `net/http`, `mime/multipart` and `encoding/json`.
- hi264 bumped to v0.12.3, which makes the AD BREAK slate about three times faster to generate; also mp4ff v0.65.0,
  dash-mpd v0.20.0, templ v0.3.1118, cbor v2.10.0, pflag v1.1.0 (`--help` shows boolean flags as `--flag[=true|false]`)
  and x/net v0.64.0 (fixes GO-2026-7051).

### Fixed

- Complete audio segments are not sent before their last sample has ended, which is up to one audio frame after the end
  of the video segment (#442).
- `periods_` gives 400 instead of 500 if the segment duration of the asset does not divide the Period duration, and for
  a number of Periods per hour outside 1-3600.
- `cmaf-ingest-receiver`: segments sent with the CMAF header in one request are stored one by one, split at `styp`,
  instead of as one, or failing with 500; media after the header without a segment `styp` gives 400 (#435).
- `cmaf-ingest-receiver`: no crash when tracks are sent in parallel, a track has no segments yet, or an outage is longer
  than the time-shift buffer; resent init segments are not added to the MPD again (#445).
- `cmaf-ingest-receiver`: time shifts work for all chunks and for times since 1970, and sources that count fragments in
  `mfhd`, such as FFmpeg, get an MPD (#445).
- `cmaf-ingest-receiver`: the times in `prft`, `emsg` and `sidx` boxes, and the sizes in `sidx`, follow the media when a
  stream is shifted or rescaled, and a `sidx` box without `styp` is no longer dropped (#448).
- `cmaf-ingest-receiver`: answers 400 instead of 500 to boxes with size 0 or 1 (64-bit size) and to boxes that cannot be
  decoded.
- `sgai_` periodic breaks stay in the MPD until they leave the timeshift buffer, as with `svta_` and `scte35_`, instead
  of leaving it when they end.
- A `>` in the text of a VoD MPD, such as in a `BaseURL`, no longer hangs livesim2 at startup, and assets whose MPD has
  durations with years and months, such as `P0Y0M0DT0H0M4S`, are no longer skipped.
- Test-asset MPDs: `testpic_2s/Manifest_thumbs.mpd`, `testpic_2s/cea608.mpd` and `testpic_6s/Manifest.mpd` signal
  DASH-IF IOP simple instead of the unknown profile `urn:com:dashif:dash264`, the thumbnail Adaptation Set has
  `segmentAlignment`, and `cea608.mpd` has the 8 s duration of its segments instead of 1 h.

### Removed

- The livesim1 URL options `dur_`, `init_`, `tfdt_`, `cont_`, `etp_`, `etpDuration_`, `insertad_`, `peroff_`, `sidx_`
  and `segtimelineloss_`, which livesim2 accepted but did not implement. A URL with one now fails with 404.

## [1.15.3] - 2026-10-27

### Changed

- Go 1.27.3 or later is required (`go.mod`), for the security fixes of Go 1.27.2 and 1.27.3 in `crypto/tls`,
  `crypto/x509`, `net/http` and other packages.
- mp4ff dependency bumped to v0.61.0, which fixes cbcs encryption (500) of video whose samples carry a PPS that the
  sample entry lacks, such as `bbb_hevc_ac3_8s`; also hi264 v0.12.1, templ v0.3.1100, chi v5.5.0, huma v2.40.0,
  certmagic v0.25.6 and Prometheus client_golang v1.25.0.

### Fixed

- Audio with an edit list in SegmentTimeline modes: audio-only MPDs had `S@t` 1024 ticks late, and with
  `periods_` each new Period started without audio for about 2 s (#385).
- `chunkdur_` chunks and ad-break slate segments had `trun` version 1 also when the content has version 0
  and an edit list (#386).
- After the `stop_` time, the segments of the now static MPD gave 410 outside the time-shift buffer, and
  segments after the stop time were served. All segments of the event are now available, and none after it (#387).
- MPD EventStreams of `scte35_` (with `mpd=`), `sgai_` and `svta_` changed without a new `MPD@publishTime` (#388).
- `ssras_` without a `chunkdurssr_` entry for a low-delay AdaptationSet gave 500 for its Partial Segments. The
  URL now gets 400, and `/urlgen` says what is missing (#389).
- Low-latency `$Number$` MPDs (`chunkdur_`, `ssras_`) kept the `@timescale` of the VoD MPD. They now use the
  media timescale (#390).
- `startrel_`/`stoprel_`: the MPD at the `Location` lacks the `Location` element but had the same `@publishTime`.
  The MPD with the `Location` now has a `@publishTime` one second earlier (#391).
- `/assets` offered MPDs that cannot be made live, such as those with side-loaded subtitles, and their live
  URLs gave 500. They are now marked as VoD only, `/urlgen` leaves them out, and their live URLs give 404 (#392).
- In SegmentTimeline modes, an AdaptationSet with a BaseURL to another asset, such as the 2 s video of
  `testpic_6s/mixeddur.mpd`, got the timeline of its own asset. It now gets that of the other asset (#393).
- `periods_` in the SegmentTimeline modes: a new Period had an empty `SegmentTimeline` until its first
  segment was complete. The Period is now added when its first segments are complete (#399).
- Test-asset VoD MPDs: `dolby-ac4/2997fps` implied a second segment that does not exist, `mpegh_BL_1_6` and
  `mpegh_LC_1_6` were not schema-valid, and the WAVE `stream_w_beeps.mpd` had a too short `@maxSegmentDuration`.
- `start_` in SegmentTimeline modes: the MPD had an empty `SegmentTimeline` until the first segment was
  available. It now gives 425 Too Early until then, as before the start time, where the message now has the
  right time (#399).
- `timecc608_` gave 500 for video whose segments consist of one-frame fragments, such as the WAVE 25 fps
  content. The captions of a segment now run across its fragments.
- `eccp_` and `drm_`: subtitle segments gave 500 instead of staying clear like their init segments, and MPDs
  with tracks that livesim2 cannot encrypt, such as MPEG-H and VVC, were served. Such MPDs now get 400.
- `timecc608_` on AV1 or VVC video gave 500 for every segment. The MPD and its segments now get 400.

## [1.15.2] - 2026-10-23

### Added

- A livesim2 logo in the README and on the welcome page, with a favicon and a link preview image.

### Fixed

- `/favicon.ico` returned an HTML page instead of an icon.
- An `annexI_` URL value with a pair that is not `key=value`, such as `annexI_a`, gave 500 (a recovered panic) instead of 400.

## [1.15.1] - 2026-10-23

### Added

- `/urlgen/` has C2PA settings, shown only when the server runs with `--c2pa`, with a select for the `c2pa_` method.

### Fixed

- Builds with `make build` or `make forlinux` no longer report a `+dirty` version just because `out/` or
  `out-linux/` exists: `.gitignore` now ignores both.
- `--help` shows the `--timeoutS` default and says that `--writemissingrepdata` also rewrites outdated files.
  The README lists every command-line option and describes C2PA signing.

## [1.15.0] - 2026-10-23

### Added

- VoD assets with SegmentTimeline and `$Number$`, as made by e.g. Shaka Packager, are now supported (#152),
  with the test asset `timeline_number_2s` made by the livesim-content `contentgen` tool.
- Experimental C2PA live media signing: server option `--c2pa` (`--c2pacert`/`--c2pakey`) and URL option `c2pa_vsi`,
  signing init segments with a C2PA manifest and media segments with C2PA 2.5 VSI `emsg` boxes.
- URL option `inbandps_1` signals AVC and HEVC video as `avc3`/`hev1` and adds the parameter sets in-band in front of
  the slices of each IDR or IRAP picture, instead of needing separate avc3 content.
- SVTA2053 remote tracking (#332): `svta_…;remote=1` and `sgai_…;svta=remote` give the tracking as a `$remote.tracking`
  URL, `remote=404|wrongtype` makes its resolution fail, and `/sgai/session_status` shows each fetch.
- `/assets` and urlgen flag MPDs that cannot be looped, since a Representation is more than a segment shorter than the
  loop, and MPDs that define a Representation differently from another MPD of the asset, which is also logged.

### Changed

- Go 1.27 or later is now required (`go.mod`, GitHub Actions workflows and the `Dockerfile` build stage), with
  updated `golang.org/x` dependencies.
- mp4ff dependency bumped to v0.60.0, which encrypts (most of all cbcs) and decodes segments with far fewer allocations
  and keeps the `free` and `skip` boxes of VoD init segments; dash-mpd bumped to v0.19.0 (final DASH 6th edition schema).
- Live segments are written straight to the response, and audio, chunked and `timecc608_` segments share or
  build their sample data without extra copies, cutting allocated bytes per segment by 20-67% and time by up to 40%.
  VoD segments are read into reused buffers, and the chunks of a segment are made in one reused fragment, which
  cuts what is left by up to 98% (clear video) and the allocations of chunked segments by up to 69%.
- Live MPDs give each Adaptation Set without an `@id` the lowest free id from 1, since period continuity, MPD patches
  and MPD updates refer to Adaptation Sets by `@id`. Before, only `patch_ttl` added ids, to video and audio only.
- The livesim2 CMAF ingester reports segment uploads that fail or get an error response, and sends them once more.

### Fixed

- cmaf-ingest-receiver answers the first master-track segment uploads only after deriving the number and time
  shift from them, so uploads that follow are always renumbered.
- Live MPDs set `@maxSegmentDuration` from the actual segment durations, so it is no longer shorter than
  the audio segments (`PT2S` for 2.005 s segments).
- SegmentTimeline (`$Time$`) audio segments returned 410 when `start_` or `startrel_` set a non-zero availabilityStartTime.
- Live MPD signaling: `@publishTime` no longer stays at availabilityStartTime for SegmentTimeline MPDs with
  thumbnails, `utc_direct` carries the current time instead of an empty value, and `snr_-1` omits `@startNumber` as documented instead of failing with 400.
- Live segments of assets with a `sidx` now get a `sidx` that matches them: 64-bit earliest presentation time,
  and sizes and durations that include `scte35_` `emsg` boxes, encryption and resegmented audio.
- The livesim2 CMAF ingester no longer leaks a goroutine when an ingest stops on an error.
- `timesubsstpc_` and `timesubswvtc_` sample entries carry their mandatory `ttma` box (5 s maximum activation).
- `sgai_` with `resolve=0` writes `earliestResolutionTimeOffset="0"` instead of leaving the attribute out.
- cmaf-ingest-receiver answers 400 to an upload that ends inside an MP4 box, and removes what it wrote, instead of
  storing the truncated segment and listing it in the MPD. A box of size 0 or 1 no longer makes it hang.
- `ssras_` Partial Segments use the `chunkdurssr_` duration of their own URL, not that of the last MPD request,
  and no longer fail with 500 before any MPD has been requested.
- `ssras_` Partial Segments become available after their own MPD duration, the sequence duration divided by `@k`,
  instead of after the whole segment; an unavailable one gives 425 instead of an empty 200 response.
- `continuous_1` period-continuity descriptors give the `@id` of the previous Period instead of `1`, and are left
  out of the first Period.
- cmaf-ingest-receiver no longer allocates the size that a box header or `Content-Length` claims before the data
  arrives, and answers 413 to a chunk larger than 200 MB.
- `ssras_` signals the `SegmentSequenceProperties@cadence` that the IDR pictures of the content allow, not always 1.
  Repdata files are now version 2; older ones are re-scanned at each start until `--writemissingrepdata` rewrites them.
- The closing `splice_insert` of `scte35_…;end=1` carries a `break_duration()` of 0, which DVB A178-3 requires in
  every `splice_insert`.
- Bundled test MPDs: the broken `profiles` attribute of two `testpic_2s` manifests, the `mimeType` of the VVC MPD, and
  the codecs of two WAVE MPDs, which are `avc3`.

## [1.14.0] - 2026-09-30

### Added

- Experimental URL options `timesubsstpc_` and `timesubswvtc_` for paint-model subtitles: unchanged chunks are
  sent as 8-byte no-change samples (unregistered 4CCs; see [paint-model subtitles](https://github.com/Eyevinn/paint-model-subtitles)).
- New URL option `svta_` for SVTA2053 Ad Creative Signaling (payload version 2, issue #310). Ad-creative
  windows of the live timeline are marked with an `EventStream` of scheme
  `urn:svta:advertising-wg:ad-creative-signaling`, one `Event` per creative whose node data is the v2 JSON
  payload: the creative's identifiers, its duration and the tracking URLs to fire while it plays. It uses
  the same break-schedule grammar as `sgai_` (`svta_30:15,90:15` or `svta_p60:20`), with `;ads=<n>` to
  split a break into several creatives, `;skip=`, `;click=`, `;verif=` and `;pod=` for the rest of the
  payload, and `;ts=` for the `EventStream@timescale` — for example
  `/livesim2/svta_p60:20;ads=2/testpic_2s/Manifest.mpd?sessionId=alice`. As for `sgai_`, the video track
  serves the generated AD BREAK countdown slate inside each window, so the signaled creative is visible.
  See the [README](README.md#svta2053-ad-creative-signaling).
- Each signaled creative carries the VAST-named tracking events `impression`, `start`, `firstQuartile`,
  `midpoint`, `thirdQuartile`, `complete`, `pause` and `resume`, plus `clickTracking` with `;click=1`. None
  of them carry an offset, so per SVTA2053-1 §4.4.5 each fires according to the semantics of its type: the
  timeline points where their names say, `pause` and `resume` when the viewer interrupts the ad. The URLs
  point back at livesim2's own `/sgai/beacon` endpoint with the session and break ids baked in (a player
  fires them verbatim), so the whole ad-measurement round trip can be watched live at
  `/sgai/session_status`. An identical beacon for the same ad, event and break occurrence is collapsed
  within a short window, the interaction events excepted, since a viewer can pause and resume repeatedly
  inside one creative. Verified with stock Shaka Player 5.2.9, the first release that reports the signaling
  of every break and treats an ad reaching its playout limit as complete.
- New `svta=<0|1>` setting on the `sgai_` option. With `sgai_...;svta=1` every ad Period of the List MPD
  returned by the ad-decisioning endpoint also gets an SVTA2053 `EventStream` describing the creative that
  Period imports, with its real catalog id and duration and the same tracking set as above. That set is a
  superset of what a DASH callback event can express, which is the reason to want it: `start` would need a
  second callback event at the same presentation time as the impression, and an interaction has no
  presentation time at all. Opt-in, since a player acting on both it and the existing callback beacons
  reports each timeline point twice.
- The generated `timesubsstpp_`/`timesubswvtt_` subtitles are now chunked like the video: with
  `chunkdur_<s>` a subtitle segment is delivered as a sequence of CMAF chunks of that same duration,
  streamed as they become available, instead of returning 404. The subtitle `AdaptationSet` also gets the
  same `availabilityTimeOffset` and `availabilityTimeComplete="false"` as the video and audio ones, so a
  low-latency client fetches subtitles as early as it fetches video. The sub-segment (`chunkdurssr_`)
  mode still covers video and audio only.
- Generated subtitle cues now carry an identifier for the cue itself: an `xml:id` of
  `c<utc-second>` on each `stpp` cue, and a `vsid` (`CueSourceIDBox`, ISO/IEC 14496-30 §6.6,
  "diagnostic that the same cue is still active") with the same value on each `wvtt` cue. The
  `stpp` id previously encoded the segment number and the cue's index within it, so a cue that
  persisted across a segment boundary was given a new id at every boundary — the opposite of
  what an id is for, and dash.js and shaka both compare it when matching cues.
- New URL option `timesubssegnr_0` leaves the segment number out of the generated cue text.
  The text otherwise names the segment that carries it, which is useful when watching a stream
  but stops a cue restated in the next segment from being byte-identical. With
  `timesubsdur_5000/timesubssegnr_0` a cue outlives a 2 s segment and restates byte for byte
  across the boundary. Default unchanged.
- A chunk that restates an unchanged subtitle is marked as redundant: `sample_depends_on = 2` plus
  `sample_has_redundancy = 1` in the `trun` sample flags (ISO/IEC 14496-12 §8.8.3.1), which for a
  non-audiovisual track means the receiver may discard the sample and extend the preceding one
  (§8.6.4) and so skip the XML parse. The first sample of a segment is never marked, since a client
  tuning in at a segment boundary has to decode it. This uses only signalling that exists today; see
  the [README](README.md#low-latency-subtitles) for what it costs and what it cannot express.

- The `scte35_` URL option takes the `sgai_` break schedule plus `;key=val` settings, adding `time_signal` cues
  with nested segmentation levels ([README](README.md#scte-35-ad-avail-signaling)), proposed by @tru64master in PR #327.
- `scte35_` can also carry its cues in an MPD `EventStream`, with `mpd=bin` or `mpd=xml`.
- The periodic break schedule of `sgai_`, `svta_` and `scte35_` takes in-cycle offsets: `p60:10@10,40`.
- `scte35_` can be combined with `sgai_` and `svta_` when they use the same break schedule.
- `scte35_` breaks show the AD BREAK slate (`slate=0` turns it off), and `pre=<s>` counts down to each break.
- CMAF ingest carries track labels in `labl` boxes: the livesim2 ingester writes the MPD `Label` and `GroupLabel`,
  and `cmaf-ingest-receiver` maps them back unless `displayName` is configured.

### Fixed

- The livesim2 CMAF ingester no longer adds a second `udta` box to an init segment that already has one.
- A livesim2 built from a Windows checkout served its XML templates, such as TTML subtitles, with CRLF line endings.
- The generated subtitle AdaptationSets could share an `id`. `addTimeSubs` is called once per
  format and numbered from a fixed base each time, so `timesubsstpp_en` and `timesubswvtt_sv`
  in the same stream both became `id="100"`, which DASH does not allow within a Period and
  which MPD patching keys on. Ids are now taken from the lowest free value at or above 100,
  which also avoids colliding with an id used by the source MPD.
- The `UTCTiming` descriptor inside `ProducerReferenceTime` was hardcoded to the default
  `urn:mpeg:dash:utc:http-xsdate:2014` source and ignored the `utc_` option, so any other setting
  produced a timing anchor that appeared nowhere else in the MPD.
- The SCTE-35 messages generated for the `scte35_` URL option carried `pts_adjustment = 2^33 - pts_time`
  instead of zero, so the splice time a receiver computes as `(pts_time + pts_adjustment) mod 2^33` was
  always 0. The intended time was only visible in the `emsg` header. The splice time is now set on the
  `splice_info_section` rather than on the `splice_insert()` command, which is what gots derives
  `pts_adjustment` from, and a regression test decodes the generated payload to check both fields.
- CMAF ingest with chunked transfer encoding held back the last bytes of every CMAF chunk except
  the last one in a segment until the next chunk was written, adding one chunk duration of latency
  (issue #341). The request body is now streamed through an `io.Pipe`, so each write goes on the
  wire as soon as it is made, and a failed request no longer leaves the segment writer blocked.
- CMAF ingest with `ato` > 0 could start on a segment whose availability time had already passed, and
  then paced its chunks against that availability time instead of the current time. Every chunk was
  pushed late by up to `ato`, and since later segments were sent with the same reference, the session
  took tens of seconds to catch up (issue #342). Chunks are now paced against the current time, so a
  segment sent late pushes its completed chunks at once and the rest as they end. The availability
  time is still used to select the segment.
- The AD BREAK slate of `sgai_` and `svta_` failed segments made of several fragments; they now keep their
  content. On video timescales above about 5 MHz it also missed its breaks.

### Changed

- The version shown by `--version`, `/version` and the `DASH-IF-livesim2` header is the one Go embeds from the git tag
  and commit, also in the Docker image; `internal/version.go` and the Makefile `-ldflags` are gone.
- mp4ff dependency bumped to v0.57.0, the first release with the paint-model sample entries and boxes.
- dash-mpd dependency bumped to v0.18.1, which reads and writes `GroupLabel` elements correctly.
- `scte35_1|2|3` are now shorthands for `p60:20@10`, `p60:10@10,40` and `p60:10@10,36,46`, anchored to the
  wall clock instead of the availabilityStartTime. With `sgai_` or `svta_` they need that same schedule.
- The fixed breaks of `sgai_`, `svta_` and `scte35_` must be listed in time order and must not overlap.
- The ad-break schedule (fixed or periodic breaks, the break instances signaled in an MPD, and the AD BREAK
  slate window) is now shared between `sgai_` and `svta_` in `AdBreaks`. The signaled set of a periodic
  schedule additionally keeps breaks that ended but are still inside the timeshift buffer for `svta_`, so a
  viewer seeking back still sees the ad-creative signaling.
- Generated subtitle cues are no longer clipped to the fragment that carries them. A cue keeps the
  `begin` time it really has, which ISO/IEC 14496-30 §5.9(1) permits, §5.9(2) names as the same element
  recurring in adjacent samples, and DVB-DASH (ETSI TS 103 285) §11.7 says need not be truncated, and gets an `end` attribute only in the fragment where it ends.
  That is what makes an unchanged restatement byte-identical and the redundancy marking above usable.
  Output only changes where a cue actually crosses a fragment boundary, which for whole segments
  happens only when the segment duration is not a whole number of seconds.
- `calcCueItvls` no longer emits a zero-length cue for a cue that ended before the requested interval,
  and picks the cue period correctly when `timesubsdur_` is longer than a second.
- Chunked (`chunkdur_`) segments share the segment's sample data instead of copying it, cutting their
  allocated bytes by about 70%.

## [1.13.0] - 2026-08-11

### Added

- Optional mode field on `timecc608`, whose value is now `<channel>-<lang>[-<mode>[-<modifier>]]`, choosing
  the CTA-608 caption mode: `paint` (the default), `pop`, `pop-sc`, `roll2` or `roll3`. Paint-on and roll-up
  type the caption out two characters per frame — paint-on onto a screen cleared at the start of each
  second, roll-up onto the base row of a 2- or 3-row window that scrolls the earlier lines up — and both
  keep every caption inside the segment that carries it, so segments stay independently decodable for a
  client that starts, seeks or joins mid-stream. Roll-up is limited to 2 or 3 rows because the caption's own
  lines put its base row at row 3. Generated by go-608 v0.9.0's `generate.BuildUnitPaintCues` and
  `BuildUnitRollUpCues`.

### Changed

- `timecc608` defaults to paint-on instead of pop-on, so by default no segment's captions depend on its
  neighbours. Pop-on remains available as `-pop`, with `-pop-sc` for the self-contained placement; a bare
  `-sc` (which used to ask for that) is rejected with a message pointing at `-pop-sc`.
- The `timecc608` language must be a three-letter ISO 639-2 code (`eng`, `swe`), the form the SCTE 214-1
  CEA-608 accessibility descriptor value is defined in, and the only place this option's language is used.
  RFC 5646 tags that DASH's `@lang` accepts — `en`, `en-US`, `zh-Hans` — were previously allowed through
  into `value="CC1=..."` and are now rejected. With the language a single field, an unknown mode or
  modifier is reported instead of being read as part of it.
- mp4ff dependency bumped to v0.55.0 and go-608 to v0.9.0
- The CTA-608 cue scheduling for `timecc608` is back to go-608's per-unit builders, whose v0.8.0
  `generate.Unit` (number, start time and frame count as independent inputs) and `WithFlipAtCueStart`
  cover both pop-on flip placements livesim2 needs, so the local copy of that scheduler is gone. Same
  bytes on the wire.
- A `timecc608` caption cue is never shorter than a second now that go-608 v0.9.0 divides a segment down
  into whole periods: a segment whose duration is not a multiple of a second, e.g. 1.92 s, gets one cue
  covering it instead of two shorter ones. Segments of 2 s and 2.002 s are unaffected.

### Fixed

- In-band CTA-608 captions in pop-on mode (`timecc608_CC1-eng-pop`) are now displayed over exactly the
  interval their text names, instead of appearing 0.6-0.75 s into it. Each cue's flip rides its cue's first
  frame, with the build sent over the preceding frames. Such captions consequently span segment boundaries,
  which costs a client that starts or seeks mid-stream its first cue period — see the
  [README](README.md). The new default mode, paint-on, has neither problem.

## [1.12.0] - 2026-07-23

### Added

- AV1 video support: assets with `av01`/`av1C` sample entries are recognized as video and served,
  and AV1 segments can be encrypted on the fly for both `cenc` and `cbcs` schemes. Per-segment
  common-encryption protection ranges (clear OBU/tile headers, protected tile data) are computed by
  mp4ff via `mp4.EncryptFragments`, which builds a fresh AV1 frame-header decoder per segment so
  concurrent requests are race-free. A new `testpic_2s_av1` test asset (AV1 1280x720@25 at 400 and
  600 kbps, using moqlivemock content, + AAC) exercises the path.
- In-band CTA-608 (CEA-608) closed captions: the `timecc608_<channel>-<lang>` URL option (e.g.
  `timecc608_CC1-eng`) injects a caption into the AVC/HEVC video elementary stream itself, showing a
  ticking UTC clock and the segment number on channel CC1, frame-accurate to wall-clock. The caption is
  built by the shared [go-608](https://github.com/Eyevinn/go-608) `generate.BuildUnitCues` helper (one
  self-contained pop-on cue per ~second, distributed one 608 pair per frame in presentation order) and
  carried as `user_data_registered_itu_t_t35` SEI on every frame, on both the default whole-segment path
  and the low-latency chunked path. The video AdaptationSet is advertised with a
  `urn:scte:dash:cc:cea-608:2015` `Accessibility` descriptor. The option cannot be combined with
  encryption and is rejected (HTTP 400) for assets that already carry CEA-608/708 captions (detected from
  the source MPD descriptor or existing `cc_data` SEI at scan time). Surfaced in the `/urlgen/` form.
- New test asset `testpic_2s/cea608.mpd` (video representation `V300_with_cc1_and_cc3`, `CC1=eng;CC3=swe`)
  carrying real in-band CEA-608 captions, used as the "already captioned" reject case.

### Changed

- Bumped `github.com/Eyevinn/mp4ff` to v0.54.0 for AV1 common-encryption (cenc/cbcs) support and
  the immutable-`InitProtectData` / `EncryptFragments` API; segment encryption now calls
  `mp4.EncryptFragments` per segment instead of looping `EncryptFragment`.

## [1.11.0] - 2026-06-30

### Added

- DASH Content Steering (ISO/IEC 23009-1 6th ed. §K.3.6, ETSI TS 103 998): the `steer_` URL option
  advertises several service locations ("CDNs") that point back to this server and adds a
  `<ContentSteering>` element; the steering endpoint returns a `PATHWAY-PRIORITY` manifest with a
  configurable `ttl=` and `mode=trigger` (hold until switched) or `mode=rotate`. Per-session,
  per-CDN segment requests are tracked and switchable via the `/api/steering/…` API and a live
  `/steering/session_status` monitor page; client steering messages
  (`_DASH_pathway`/`_DASH_throughput`) are verified and off-pathway clients flagged. An optional
  `csid_<group>` token groups sessions under one shared decision. The `/urlgen/` form has a Content
  Steering section and the index page links to the monitor.
- DASH XLink for multi-period: the `xlink_1` URL option activates the replacement of completed past
  periods elements with remote elements using XLink elements with `xlink:href="onRequest"`.
  The XLink urls for each completed period target the same endpoint as the manifest and adding the
  `?period=<period_id>` query parameter, which is interpreted by livesim2 to return the corresponding Period element.

### Changed

- URL generator: DRM options now follow the selected asset and are disabled for pre-encrypted assets.
- The SGAI and Content Steering live monitor pages (`/sgai/session_status`,
  `/steering/session_status`) now follow the system light/dark setting (via Pico CSS) like the
  other web pages, with theme-aware status colours for legibility on both backgrounds, while
  staying full-width and compact for their denser tables. Their shared styles and JS helpers
  (`esc`/`fmtTime`/`setDot`) are factored into `static/session_status.css` and
  `static/session_status_common.js`.
- Migrated the HTML web pages (welcome, assets, VoD assets, URL generator, SGAI
  session status) from Go's `html/template` to type-safe [templ](https://templ.guide)
  components (`*.templ` → generated `*_templ.go`). The `text/template` XML subtitle
  templates (`stpptime.xml`, `stpptimecue.xml`) are unchanged. Building now runs
  `templ generate` (see `make templ`); a `make templ-check` target and a pre-commit
  hook (triggered by both `*.templ` and `*_templ.go` changes) keep the generated code in
  sync, and the generated `*_templ.go` files are excluded from `golangci-lint`.
- Updated `github.com/go-chi/chi/v5` from v5.2.2 to v5.2.4.

### Fixed

- cmaf-ingest-receiver tests: replaced fixed `time.Sleep` waits for the receiver's asynchronous
  writes with polling (`EventuallyWithT`), fixing intermittent failures on the Windows CI runner.
- Hardened the `esc()` helper on the SGAI session-status page (added in v1.10.0) to also escape
  `"` and `'`, so values interpolated into double-quoted HTML attributes cannot break out of the
  attribute (attribute XSS); matches the same hardening on the content-steering status page.

## [1.10.0] - 2026-06-15

### Changed

- Upgraded the project to Go 1.25 (`go.mod`, GitHub Actions workflows, and the `Dockerfile` build stage).
- Default `--playurl` reference player switched from `dash.js/latest` to `dash.js/nightly`,
  since `latest` currently ignores the MPD URL parameters passed via `?mpd=`.

### Added

- Server-Guided Ad Insertion (SGAI) per DASH Ed.6 Alternative-MPD: `sgai_` URL option
  injects Replace events (`urn:mpeg:dash:event:alternativeMPD:replace:2025`) with
  Annex I RequestParam; `/sgai/ads` returns a personalized List MPD for an
  interest-steered request (interest steering, per-session rotation within a match,
  duration fit); ad creatives are SPS VoD assets under `<vodroot>/ads/` with optional
  `ads.json` tags; `/sgai/beacon` records impression + quartile beacons; session store
  with `/api/sgai/ads`, `/api/sgai/sessions[/{sid}]` APIs and a live
  `/sgai/session_status` monitor page.
- Periodic SGAI ad breaks: `sgai_p<period>:<dur>` schedules a break at every wall-clock
  multiple of the period (e.g. `p60:20` = 20 s at every full UTC minute), with windowed
  event signaling and stable per-occurrence ids; late joiners land mid-break.
- Generated "AD BREAK" countdown slate served on the video track inside SGAI break
  windows: encoded with hi264 against the representation's own SPS/PPS (IDR per second
  + P_Skip), mirroring the replaced segment's frame timing and per-sample sizes
  (filler-NALU padding) so frame rate and bitrate match; audio untouched.
- An ad pod is only generated for an interest-steered request: with no `interests=` (the
  default — e.g. a plain stream with no sessionId/interests) or interests that match no
  ad, `/sgai/ads` answers 404 and the break stays unfilled, so the viewer keeps the
  underlying AD BREAK slate (the base ad).
- `Cache-Control: no-store` on ad creatives (`/vod/ads/*`) and List MPD responses.
- SGAI section on the urlgen page; SGAI mentioned on the landing page and in the
  OpenAPI description; ad creatives filtered out of the urlgen asset list.
- Two minimal example ad creatives bundled under the test vodroot
  (`testdata/assets/ads/`): `train_ad` (travel) and `gotland_runt_ad`
  (sailing, boats), each a single 640×360 representation plus audio, so SGAI
  works out of the box and `interests=travel,sailing` yields a two-ad pod.
- README section documenting SGAI: the `sgai_` schedule option, ad creatives
  and `interests`/`sessionId` personalization, the pod-selection and AD BREAK
  slate behavior, and the monitoring endpoints.
- Honor the `X-Forwarded-Proto` header (set by a fronting proxy / CDN) when constructing the scheme in MPD `Location` and `BaseURL` elements. Only `http` and `https` are accepted; other values fall back to local TLS detection.

### Fixed

- Misleading `--writerepdata` description in the CLI help and README: the flag always
  (re)generates and overwrites representation metadata, but was documented as "if not
  present". Corrected the help/README text and added the missing `--writemissingrepdata`
  flag to the README option list (use it to write only missing files). Behavior unchanged.
- IV reuse across fragments in `cenc` encryption mode by chaining the IV
  returned by `mp4.EncryptFragment` (Issue #295)

### Removed

- `--scheme` CLI flag. It was never read by the server and had no effect. Use `--host=https://example.com` (full scheme://host) for a hard override, or rely on `X-Forwarded-Proto` from your proxy.

## [1.9.0] - 2026-02-06

### Added

- VVC test content (testpic_2s_vvc)
- New `--writemissingrepdata` CLI option to generate RepData files only for representations that lack them (Issue #271)
- Version field in RepData structure to support future format evolution
- Support for DASH-IF Certurl ContentProtection element
- Pattern support for audio SegmentTimeline following DASH Ed. 6
- New URL options `segtimeline_pattern/` and `segtimelinenr_pattern/`
- URL generator page options for both pattern cases
- Documentation for CMAF Ingest

### Fixed

- Anchored regex for matching representation
- Security alerts from CodeQL
- Race conditions in CMAF Ingest tests

## [1.8.0] - 2025-09-11

### Added

- HEVC encryption support
- AC-4 audio support (including full encryption)
- MPEG-H audio support (including full encryption)
- AC-3 and EC-3 full encryption support
- Support for CMAF-compliant audio edit list
- Documented the CMAF edit list support for both audio and video

### Changed

- Minimal Go version increased to 1.23
- Updated dash-mpd to v0.13.0 (Full DASH Ed. 6 support)
- Updated mp4ff to v0.50.0 (more codecs support)

### Fixed

- One HTTP PUT with Content-Length in cmaf-ingest
- Fixed typo in urlgen template
- Lost error reporting in initial segment parsing
- Added `Access-Control-Expose-Header` to make UTCTiming HEAD work (Issue #251)

### Added

- Test asset with varying segment duration (4s and 8s) with exact 6s average
- Described how to use Dockerfile from Github Container repository (ghcr.io)

## [1.7.0] - 2025-01-17

### Changed

- CMAF ingest of full segments now send Content-Length header

### Added

- Basic Annex I support for announcing that MPD query parameters should be used in all video segment requests
- Verification that the MPD and the video segments carry the URL-specified query parameters

### Fixed

- endNumber in live MPD (Issue #235)
- urlgen page crashed when no DRM configuration
- mpd part of play URL in urlgen is now query escaped
- ContentProtect for DRMs in CPIX file with no configured LaURL
- Updated to golangci-lint v2 and fixed all remarks

### Chore

- updated dependencies

## [1.6.0] - 2024-12-03

### Added

- On-the-fly encryption with keys from commercial DRM (Widevine and PlayReady) via CPIX document
- DRM configuration and URL generation on `urlgen` page
- Unified ECCP and other DRMs using the new URL parameter `/drm_X`

### Fixed

- CLI parameter -h for livesim2

## [1.5.2] - 2024-11-05

### Fixed

- Segment size bug for ECCP encryption (introduced in v1.5.1)
- `--timeout` parameter not working. Changed to `--timeoutS`

## [1.5.1] - 2024-11-01

### Added

- Better logging when loading asset representation data
- Check that pre-encrypted content has the same duration for all representations
- Test that endNumber in SegmentTemplate will limit segments used
- Automatic build of Docker Images

### Fixed

- Pre-encrypted content is not re-fragmented, but left as it
- Dockerfile to insert version in binary (requires full repo or tag)

## [1.5.0] - 2024-10-02

### Added

- Added functions and constants for CMAF file extensions in pkg/cmaf
- Short HEVC + AC-3 test content
- Generation of CMAF ingest streams with a REST-based API
- New program `cmaf-ingest-receiver` that can receive one or more CMAF ingest streams
- New option `--whitelistblocks` for unlimited number of requests to some CIDR blocks
- Much improved `cmaf-ingest-receiver`
- Link on starting page to Wiki page on preparing content

### Fixed

- Will now set contentType from mimeType on AdaptationSet or Representation level.
- If contentType and mimedType is not present, contentType will be set from codecs string.
- Issue with audio resegmentation.

### Changed

- Go version changed to 1.22

## [1.4.1] - 2024-05-28

### Fixed

- publishTime of MPD for multiperiod with SegmentTimeline

## [1.4.0] - 2024-05-25

### Added

- More error logging for segment generation.
- New endpoint /version responds with livesim2 version
- Some more links in the Welcome page

### Fixed

- fix patch response for multiperiod segment-timeline
- fix publishTime for multiperiod SegmentTemplate with Number

## [1.3.1] - 2024-05-08

### Fixed

- correct low-latency MPD update time for SegmentTimeline

## [1.3.0] - 2024-04-23

### Added

- MPD Patch functionality with new `/patch_ttl` URL configuration
- nowDate query parameter as an alternative to nowMS for MPD and patch
- MPD Patch has Expires header equal to publishTime + ttl + 10s

### Fixed

- Timed stpp subtitles EBU-TT-D linePadding
- Update dependencies

## [1.2.2] - 2024-03-05

### Fixed

- Add extra CORS headers to fix ECCP key request

## [1.2.1] - 2024-03-04

### Fixed

- Correct UTCTiming schemes for http-iso and http-head
- Make urlgen fields for negative test cases easier to fill
- Fix OPTIONS for livesim2/ path
- Fix encryption of segments for representations with previous metadata

## [1.2.0] - 2024-02-16

### Added

- Support for DASH-IF Enhanced Clear Key Content Protection (ECCP)
- On the fly encryption for ECCP using cbcs or cenc scheme

### Fixed

- Make HTTP OPTIONS method work for all URLs
- Make --playurl work for general paths
- Derive and insert contentType if missing
- Remove any mehd box from init segment
- Asset lookup for case where one asset path is prefix of another

## [1.1.1] - 2024-01-19

### Fixed

- The UTCTiming output for xsdate is now the same as for ISO
- The DASH-IF content protection signaling updated to follow ECCP in IOP 5.0

## [1.1.0] - 2024-01-04

### Added

- UTCTiming "mode" `keep` forwards UTCTiming values from VoD MPD
- UTCTiming "modes" `httpisoms` and `httpxsdatems` for millisecond resolution
- Support for Marlin DRM and DASH-IF ClearKey in MPD

### Fixed

- Default UTCTiming signaling schemeIdUri set to "urn:mpeg:dash:utc:http-xsdate:2014"

## [1.0.1] - 2023-11-15

### Fixed

- Correct contentType match for subtitles (text)

## [1.0.0] - 2023-10-30

### Added

- New highly configurable `statuscode` parameter for cyclic bad segment request responses
- New URL parameter `traffic` to simulate periodic issues with fetching
  segments. Supports multiple parallel BaseURLs.
- Dockerfile to build a minimal Docker image with sample test content

### Changed

- Upgrade to Go 1.21
- Changed logging to slog instead of zerolog. Log levels limited to DEBUG, INFO, WARN, ERROR.

### Fixed

- Vertical spacing for buttons on web pages

## [0.9.0] - 2023-10-13

### Added

- Support for audio segments not matching video duration. Audio timing follows video by resegmentation
- Test content with 29.97fps with and without audio beeps
- /debug/pprof entry for profiling
- log url and location for redirected HTTP requests

### Changed

- The online player is now proxied via /player when livesim2 runs with http
- The online playURL should now including scheme
- repdata (representation data on disk) format extended with commonSampleDuration
- writerepdata option writes repdata even if existing

### Fixed

- added muted=true to default playURL
- HTTP 410 Gone response for segments before timeShiftBufferDepth
- limited methods in OPTIONS response

## [0.8.0] - 2023-09-22

### Added

- Prometheus counters and histograms for request timing
- Direct links to play assets mapped to latest dash.js with http or https scheme
- Timing-Allow-Origin header to enable more detailed timing in client
- /genurl page with URL generator supporting all URL parameters
- /reqcount page for checking requests per interval
- New option to log requests per interval to a file

### Changed

- The / page has been slightly rewritten
- The /assets and /vod pages slightly changed
- The request limit interval can now be configured

### Fixed

- utc-timing URLs use https scheme

## [0.7.0] - 2023-08-24

### Added

- much improved information web pages. Extracts MPD information from `ProgramInformation` inside MPDs.
- Full URLs to assets is listed and can be copied to clipboard from pages `/assets` and `/vod`
- support for `/scte35_x` URL config to insert periodic SCTE-35 emsg message (1, 2, or 3 per minute)
- server startup boost by loading (and writing) previously generated gzipped tar files with representation metadata
- new configuration parameters `repdataroot` and `writerepdata` to control this
- HTTP redirect from `/livesim` to `/livesim2` and `/dash/vod` to `/vod` for compatibility with livesim1
- support assets with stpp subtitles in both text and image format. New test content added
- support DASH-IF thumbnails including multi-period. New test content added
- new URL parameter `timesubswvtt` provides generated timing wvtt subtitles
- `timesubsstpp` and `timesubswvtt` now work with SegmentTimeline
- `continuous_1` URL parameter to signal multiperiod continuity
- Automatic Let's Encrypt certificates for HTTPS for one or more domains via `domains` parameter

### Fixed

- `/ato_inf` (infinite availability offset) now makes all segments in past and future available

## [0.6.0] - 2023-06-10

### Changed

- moved list URL parameters to [livesim2 wiki](https://github.com/Dash-Industry-Forum/livesim2/wiki/URL-Parameters)
- removed `scheme` and `urlprefix` configuration. Now replaced with `host` which overrides `scheme://host` in all generated URLs

### Added

- new URL parameter `periods` provides multiple periods (n <= 60 per hours, segment and period durations must be compatible)
- new URL parameter `segtimelinenr` turns on SegmentTimeline with `$Number$` addressing
- new URL parameter `mup` to set minimumUpdatePeriod in MPD
- new URL parameter `subsstppreg` can set vertical region
- new URL parameter `ltgt` sets latency target in milliseconds
- new URL parameter `utc` to set one, multiple, or zero UTCTiming methods
- new functionality to handle relative start and stop times by generating a Location element
- new config parameters `scheme` and `host` to be used in generated Location and BaseURL elements

### Fixed

- PublishTime now reflects the last change in MPD in ms and not current time.
- availabilityTimeOffset now gives the right PublishTime value for complete segments
- infinite availabilityTimeOffset for SegmentTimeline now results in an error
- Git version and date inserted properly when running "make build"
- livesim2 version header inserted in every HTTP response
- start-over case with `start` and `stop` time now provides proper dynamic and static MPDs

## [0.5.1] - 2023-03-09

### Fixed

- make `ato=inf` work, i.e. infinite availabilityTimeOffset

### Added

- list of complete MPD paths in /assets response

## [0.5.0] - 2023-03-07

### Added

- First public release and version
- `dashfetcher` tool to fetch a DASH asset online
- `livesim2` server to stream simulated DASH live
- supports SegmentTimeline with $Time$
- supports SegmentTemplate with $Number$
- supports low-latency mode with on-the-fly chunking
- features and URLs listed at livesim2 root page
- configurable generated stpp subtitles with timing info

[Unreleased]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.16.0...HEAD
[1.16.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.15.3...v1.16.0
[1.15.3]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.15.2...v1.15.3
[1.15.2]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.15.1...v1.15.2
[1.15.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.15.0...v1.15.1
[1.15.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.14.0...v1.15.0
[1.14.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.13.0...v1.14.0
[1.13.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.12.0...v1.13.0
[1.12.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.11.0...v1.12.0
[1.11.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.10.0...v1.11.0
[1.10.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.9.0...v1.10.0
[1.9.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.7.0...v1.8.0
[1.7.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.5.2...v1.6.0
[1.5.2]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.5.1...v1.5.2
[1.5.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.5.0...v1.5.1
[1.5.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.4.1...v1.5.0
[1.4.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.3.1...v1.4.0
[1.3.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.2.2...v1.3.0
[1.2.2]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.2.1...v1.2.2
[1.2.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.1.1...v1.2.0
[1.1.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.9.0...v1.0.0
[0.9.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.5.1...v0.6.0
[0.5.1]: https://github.com/Dash-Industry-Forum/livesim2/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/Dash-Industry-Forum/livesim2/releases/tag/v0.5.0
