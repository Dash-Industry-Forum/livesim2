<img src="cmd/livesim2/app/static/livesim2-logo-animated.svg" alt="livesim2 – DASH Live Source Simulator" width="720">

![Test](https://github.com/Dash-Industry-Forum/livesim2/workflows/Go/badge.svg)
[![golangci-lint](https://github.com/Dash-Industry-Forum/livesim2/actions/workflows/golangci-lint.yml/badge.svg)](https://github.com/Dash-Industry-Forum/livesim2/actions/workflows/golangci-lint.yml)
[![govulncheck](https://github.com/Dash-Industry-Forum/livesim2/actions/workflows/govulncheck.yml/badge.svg)](https://github.com/Dash-Industry-Forum/livesim2/actions/workflows/govulncheck.yml)
[![GoDoc](https://godoc.org/github.com/Dash-Industry-Forum/livesim2?status.svg)](http://godoc.org/github.com/Dash-Industry-Forum/livesim2)

`livesim2` is the second generation of the [DASH-IF live source simulator][1].

*Test it at [https://livesim2.dashif.org](https://livesim2.dashif.org) or set up your own server
using your own DASH content or test content available
at [livesim-content](https://github.com/Dash-Industry-Forum/livesim-content).
See the [wiki](https://github.com/Dash-Industry-Forum/livesim2/wiki) for more info.*

As the original simulator ([livesim1][1]), the output is a wall-clock (UTC) synchronized
infinite linear stream of segments. This achieved by looping input VoD DASH assets,
and changing time stamps so that an infinite "live" stream is available.
The synchronization is done modulo asset duration,
for example: a 1-hour asset restarts every hour on full hours, and a 30s asset
restarts every 30s on full and half minutes. If there is a clock display in the video, and
the length is full minutes or similar, it is
therefore easy to directly see how long the system delay is from publishing to
screen presentation. The very short example assets bundled with the code are only
8s long, which means that they restart every time the UTC time is a multiple of 8s,
relative to the Epoch start 1970-01-01:00:00:00Z.

To provide full UTC time stamps on-screen and the possibility to test subtitles,
livesim2 can generate subtitles for any number of languages.
This is done by a URL parameter like `/timesubsstpp_en,sv` which will result in
two `stpp` (segmented TTML) subtitle tracks with with language codes "en" and "sv", respectively.
There is a corresponding setting for `wvtt` (segmented WebVTT) subtitles using `/timesubswvtt_en,sv`.
Both are chunked like the video when `chunkdur_` is set; see [Low-latency subtitles](#low-latency-subtitles),
which also describes the experimental `/timesubsstpc_` and `/timesubswvtc_` paint-model variants.

For in-band closed captions, `/timecc608_CC1-eng` injects a CTA-608 (CEA-608) caption
into the AVC/HEVC video itself, showing a ticking UTC clock and the segment number on
channel CC1, and advertises it with a CEA-608 `Accessibility` descriptor. The value is
`<channel>-<lang>[-<mode>[-<modifier>]]` (only `CC1` is supported so far). It cannot be
combined with encryption and is rejected for assets that already carry captions.

With `/inbandps_1`, AVC and HEVC video carries its parameter sets in-band: `avc1` and `hvc1` are
signaled as `avc3` and `hev1` in the MPD and the init segment, and the SPS and PPS (plus VPS for
HEVC) of the init segment are added in front of the slices of each IDR or IRAP picture that lacks
them. Since all MPDs of an asset share its Representations, this replaces separate avc3 copies of the
content. It works with encryption, but not with pre-encrypted assets or `c2pa_vsi`.

With `/prft_1`, a `ProducerReferenceTimeBox` (`prft`) is written in front of each media segment, or of
each chunk with `chunkdur_`. livesim2 acts as a live encoder that a frame enters at its time on the live
timeline. The box gives that UTC time for the first presented frame, together with the media time of the
frame (`flags` 0, encoder input), so that a client can calculate the latency. The segment or chunk itself
is available when its last frame has entered, so one segment or chunk duration later (less `ato_` for
complete segments and for Partial Segments). The times are calculated and not read from the clock, so a
segment is the same every time it is requested. The MPD signals the boxes with
`ProducerReferenceTime@inband="true"` and `@type="encoder"`. [CMAF ingest](#cmaf-ingest-support) sends them
by default.

`<lang>` is a three-letter ISO 639-2 code, since it ends up in the SCTE 214-1 descriptor
value — `<Accessibility schemeIdUri="urn:scte:dash:cc:cea-608:2015" value="CC1=eng"/>` —
whose scheme is defined in those terms. That is a different language form from DASH's
RFC 5646 `@lang` attribute, which this option leaves alone, so `eng` and `swe` are codes
here while `en`, `en-US` and `zh-Hans` are rejected.

The optional mode field picks how a caption reaches the screen. All three write one 608
byte pair per frame — that is the CTA-608 wire rate — so what differs is where those pairs
go and what a receiver needs besides the segment in hand:

| mode | URL | caption appears | self-contained segments |
|---|---|---|---|
| paint-on | `/timecc608_CC1-eng` (default) | types on, two characters per frame | yes |
| roll-up | `/timecc608_CC1-eng-roll3` | types onto a scrolling window | yes |
| pop-on | `/timecc608_CC1-eng-pop` | whole, exactly on its second | no |
| pop-on | `/timecc608_CC1-eng-pop-sc` | whole, ~0.5 s late | yes |

**Paint-on** is the default. Each second clears the screen and then writes the caption
straight onto it, two characters at a time, so it takes ~0.5 s at 30 fps to arrive and
stands complete for the rest of the second. Nothing a cue needs lives outside its own
segment, so every segment decodes standalone: a client can start, seek or join anywhere
and be correct from the first cue boundary it sees. The typing is also a useful liveness
tell — a frozen caption is a stalled stream.

**Roll-up** (`-roll2`, `-roll3`) types each line onto the base row of a scrolling window
of that many rows, the way live broadcast captioning works. The caption lines sit on rows
2 and 3, which makes row 3 the base row and caps the window at 3 rows — a 4-row window
would need a row 0. With two lines per second, `-roll2` keeps no history and `-roll3`
keeps the previous second's bottom line. The window is reset at the start of each segment,
so the display owes nothing to the previous segment either.

**Pop-on** (`-pop`) is the mode with a trade-off. A pop-on caption is two transmissions —
a build written into the receiver's non-displayed memory, and an `EOC` that flips it on
screen. The flip rides the first frame of its cue and the ~15-19 pair build is sent over
the frames *before* it, so the caption is displayed over exactly the interval its text
names. But that build has to live somewhere: for a segment's first cue it is in the
**previous segment**, and each segment likewise carries the build for the first cue of the
segment that follows it. Segments are still generated independently and on demand, since
both sides derive that shared cue from the same wall-clock time and segment number.

The cost is that captions are not self-contained per segment. A client that starts, seeks,
or joins mid-stream gets a segment's leading `EOC` without the build that belongs to it,
and what it shows for that first cue period depends on its decoder: a fresh 608 decoder has
nothing loaded and shows **no caption**, while one that keeps 608 state across the
discontinuity flips whatever was last preloaded and can show **one cue of a stale
caption**. Either way it corrects at the next cue boundary, typically within a second.

This is a receiver-side matter, not something the server can paper over: any pair sent
ahead of the `EOC` to clear the state would erase the build that is about to be flipped.
A player should reset its 608 decoder state on a seek or other discontinuity — which is
what turns the stale case into the blank one — exactly as it resets any other decoder.

Appending `-sc` to pop-on (`/timecc608_CC1-eng-pop-sc`) switches that trade the other way:
a cue's build and its flip both ride the cue's own frames, so every caption stays inside
the segment that carries it. The cost is latency — the flip can only follow its own build,
so each caption appears ~0.5 s into the second its clock names and remains up into the next
one. Use `-pop` for frame-accurate timing, `-pop-sc` to test a player against pop-on
captions that are decodable segment by segment. `-sc` applies to pop-on only; paint-on and
roll-up are self-contained by construction.

Unlike [livesim1][1], which is written in Python, `livesim2` is written in Go and designed to handle
content in a more flexible and versatile way. It is intended to be very easy to install and deploy locally
since it is compiled into a single binary that serves the content via a built-in
performant HTTP/2 server. There is also a very simple way of setting up HTTPS
using Let´s Encrypt.

Similarly to [livesim1][1], the output is highly configurable by adding parameters inside the URLs.
These parameters are included not only in the MPD requests, but in
all segment requests allowing the server to be stateless, and
be able to generate streams with a huge number of
parameter variations. Currently, not all parameters of [livesim1][1] are implemented,
but livesim2 has many parameters that livesim1 lacks, like the generated subtitles mentioned above.

The [URL wiki page][urlparams] lists what is available and the served page `/urlgen`
makes it easy to construct URLs to play the content with specific parameters set.

Beside `livesim2` there is a tool called `dashfetcher` in this repo.
That tool can be used to download the MPD and all segments of a DASH VoD asset.

## livesim2 server

The server is configured in one or more ways in increasing priority:

1. Default values
2. In a config file
3. Via command-line parameters
4. With environment variables

Major values to configure are:

* the top directory `vodroot` for searching for VoD assets to be used
* the HTTPS `domains` if Let's Encrypt automatic certificates are used
  * `certpath` and `keypath` if HTTPS is used with manually downloaded certificates
  * the HTTP/HTTPS `port` if `domains` is not being used (default: 8888)

Once the server is started, it will scan the file tree starting from
`vodroot` and gather metadata about all DASH VoD assets it finds.
Currently, only source VoD assets using SegmentTemplate with `$Number$`, and
SegmentTimeline with `$Time$` or `$Number$`, are supported.

### Command-line parameters

A complete list of parameters, and their access
via the command line looks like:

```sh
  --adminaddr string         address (e.g. localhost:8889) that serves /debug/pprof and /loglevel over plain HTTP, without access control. Empty: not served
  --c2pa                     Experimental: enable C2PA live media signing (the c2pa_vsi and c2pa_seg URL options). Signs every clear audio and video init segment at startup
  --c2pacert string          C2PA claim-signing certificate chain (PEM), with --c2pa. Default: a generated test certificate
  --c2pademodir string       directory with the C2PA demo page (e.g. web/c2pa-demo), served at /c2pa/demo/, with --c2pa. Empty: no demo page
  --c2pakey string           C2PA claim-signing private key (PEM), with --c2pa
  --c2paseed string          C2PA secret for the manifest IDs of c2pa_seg, with --c2pa. Default: random at startup
  --certpath string          path to TLS certificate file (for HTTPS). Use domains instead if possible
  --cfg string               path to a JSON config file
  --domains string           One or more DNS domains (comma-separated) for auto certificate from Let's Encrypt
  --drmcfgfile string        DRM config file path
  --host string              full scheme://host used in MPD Location/BaseURL. If empty, auto-detected from the request (honors X-Forwarded-Proto)
  --keypath string           path to TLS private key file (for HTTPS). Use domains instead if possible.
  --livewindow int           default live window (seconds) (default 300)
  --logformat string         log format [text, json, pretty, discard] (default "text")
  --loglevel string          log level [DEBUG, INFO, WARN, ERROR] (default "INFO")
  --maxrequests int          max nr of request per IP address per 24 hours
  --playurl string           URL template to play mpd. %s will be replaced by MPD URL (default "https://reference.dashif.org/dash.js/nightly/samples/dash-if-reference-player/index.html?mpd=%s&autoLoad=true&muted=true")
  --port int                 HTTP port (default 8888)
  --repdataroot string       Representation metadata root directory. "+" copies vodroot value. "-" disables usage. (default "+")
  --reqlimitint int          interval for request limit i seconds (only used if maxrequests > 0) (default 86400)
  --reqlimitlog string       path to request limit log file (only written if maxrequests > 0)
  --sgaidemodir string       directory with the SGAI demo page (e.g. web/sgai-demo), served at /sgai/demo/. Empty: no demo page
  --timeoutS int             timeout for all requests (seconds) (default 60)
  --vodroot string           VoD root directory (default "./vod")
  --whitelistblocks string   comma-separated list of CIDR blocks that are not rate limited
  --writemissingrepdata      Write representation metadata only if missing or outdated
  --writerepdata             (Re)generate and overwrite all representation metadata
```

### Quicker load by using metadata files

For assets with many segments, the scanning process can take a considerable time.
The possibility to generate and read extra representation metadata files has
therefore been added. For representation `repX`, the corresponding metadata file
is `repX_data.json.gz`. As the file extensions indicates, these files are gzipped
JSON files. To generate such files, turn on `writerepdata` (always (re)generates and
overwrites the files) or `writemissingrepdata` (writes only the files that are missing
or outdated, leaving current ones untouched).
The root directory for such files is by default the same as the VoD root directory,
meaning that the metadata files will be in the same directories as the corresponding
MPDs. However, it is possible to use another path, by specifying `repdataroot`.

Each file has a format version. When a livesim2 release derives more data from the
segments, it raises the version, and files with an older version are ignored. The
representation is then scanned at every start, with the log message
`RepData cache is stale, regenerating`, until its file is rewritten. `writemissingrepdata`
rewrites such files, and can stay on, since it writes nothing when all files are current.
The files do not record which segments they were made from, so after changing the
segments of an asset, regenerate its files once with `writerepdata`.

The current format is version 2, which adds the SAP grid of video representations that
`ssras_` derives the `SegmentSequenceProperties@cadence` from. Files written by livesim2 v1.14.0
or earlier have version 1, or no version at all, so they are scanned again at every start until
they are rewritten. livesim2 v1.14.0 still reads version 2 files. The files in
[livesim-content][livesim-content] are version 2 from its v2.0.0 release.

Once the server has started, it is possible to find out information about the server and
the assets using the root HTTP endpoint

* /

that in turn points to:

* /urlgen
* /assets
* /config
* /healthz
* /metrics

and links to the Wiki page for more information.

It is also possible to explore the file tree and play Vod assets by starting at

* /vod/...

Profiling (`/debug/pprof/`) and the log level (`/loglevel`) are not served on the public port, but
only at the address `--adminaddr`, if it is set. That address has no access control, so bind it to
`localhost` and use, for example, an SSH tunnel to reach it. With `--adminaddr localhost:8889`:

    ssh -L 8889:localhost:8889 <server>
    curl -F level=debug localhost:8889/loglevel
    go tool pprof 'http://localhost:8889/debug/pprof/profile?seconds=30'

Finally, any VoD MPD like `/vod/cfhd/stream.mpd` is available as a live stream by
replacing `/vod/` with `livesim2` e.g. `/livesim2/cfhd/stream.mpd`.

### Backwards compatibility with livesim

For backwards compatibility with the first version of `livesim` where `/livesim` was used
as a prefix for simulated live output, and `/dash/vod` was the path to the VoD assets,
these two paths are redirected by the server with an HTTP 302 response as:

    /livesim/* -> /livesim2/*
    /dash/vod/* -> /vod/*

### MPD Restrictions

The following restrictions apply to the VoD manifest to be used with livesim2

* live-profile (separate segments)
* one Period with all representations of "same" duration
* no BaseURL elements, except a relative AdaptationSet BaseURL to another asset, such as `../testpic_2s/`,
  which then provides the segments of that AdaptationSet (`testpic_6s/mixeddur.mpd` in livesim-content)
* no Location elements
* initialization and media attributes in SegmentTemplate on AdaptationSet level

### Special Time Test Parameter `nowMS`

The query string parameter `?nowMS=...` can be used in any request
to set the wall-clock time that `livesim2` uses as reference time. The time is measured with respect to
the 1970 Epoch start, and makes it possible to test time-dependent requests in a deterministic way.

## Get Started

Install Go 1.27.5 or later.

Then run

```sh
> go mod tidy
```

to fetch and install all dependencies.

To build `dashfetcher` and `livesim2` you can use the `Makefile` like

```sh
> make build
```

to create binaries in the `/out` directory with embedded version numbers.

During development it may be easier to use the usual go commands:

```sh
> cd cmd/dashfetcher
> go build .
> cd ../../cmd/livesim2
> go build .
```

or compile and run directly with `go run .`.

### HTTPS with automatic certificates

To enable HTTPS in an easy manner, make sure that you have DNS pointing to your machine,
and that ports 80 and 443 are forwarded. Then use the parameter
`--domains=your.domain.com,second.domain.com` to automatically fetch TLS certificates
from Let's Encrypt for your domains to this machine. The certificates are automatically
renewed before they expire.

#### HTTPS with manual certificates

The old-fashioned way of using manually acquired TLS certificates is also supported.
Use the two parameters `certpath` and `keypath` to point to the respective files,
and set the `port` to 443.`

## Content

The content must be a DASH VoD asset in `isoff-live` format
(individual segment files) with `SegmentTemplate with $Number$`, or
`SegmentTimeline` with `$Time$` or `$Number$` (as made by e.g. Shaka
Packager). With `$Number$`, the segments are numbered from `startNumber`.
The video segments duration must have an exact average duration so that
the total duration is the number of segments
time that average. The total duration must be an integral number of milliseconds.
For example, an asset with alternating segment duration sof 8s and 4s, is fine
as long as there are an equal number of each leading so that the avererage duration is
6s. The segment duration is not allowed to vary more than 50% compared to that
average duration in order for livesim2 to be able to generate MPDs with SegmentTemplate
with \$Number\$.

The input audio segment do not need to follow the duration of the video segments,
although it is beneficial if they are the same, as for example 1.92s segments for
50fps video and 48kHz AAC audio. If the audio segment duration is not identical to
the corresponding video segment, the audio will be resegmented as to follow the
video segments as far as possible. Every audio segment will start less than one audio
frame after the video segment starts.

There are multiple ways to get content to the livesim2 server.

1. Use the bundled test content (only 8s or 12s long)
2. Fetch content that was used with [livesim1][1] from
   github at [livesim-content][livesim-content]
3. Use the `dashfetcher` tool to download a DASH asset
4. Use an existing VoD asset in `isoff-live` profile

livesim2 will scan all the segments of all representations and store metadata about
each segments timing in memory.

To avoid doing this at every startup, livesim2 supports storing and reading
such representation data from a file. The generation of such data is controlled via the `writerepdata`, `writemissingrepdata` and `repdataroot` configuration parameters.

If such files are detected at startup, they will be used instead of scanning the files,
unless the `writerepdata` parameter is set, which forces a re-scan and overwrites the
files. Use `writemissingrepdata` instead to generate only the files that are missing or
outdated (and still use the current ones). See
[Quicker load by using metadata files](#quicker-load-by-using-metadata-files) for the format
versions.

### Bundled test streams with the livesim2 server

A few very short (8s) test assets are bundled with the code.
These makes it possible to start the server and get live output by running

```sh
> cd cmd/livesim2
> ./livesim2 --vodroot=app/testdata/assets
```

The log will list the available assets and the port where the server runs.

They can then be streamed via URLs like:

```link
http://localhost:8888/livesim2/WAVE/vectors/cfhd_sets/12.5_25_50/t3/2022-10-17/stream.mpd
http://localhost:8888/livesim2/testpic_2s/Manifest_thumbs.mpd
http://localhost:8888/livesim2/testpic_8s/Manifest.mpd
```

The default pattern provides MPDs with SegmentTemplate using `$Number$`. To stream with
SegmentTimeline with `$Time$`, one should add the parameter `/segtimeline_1` between
`livesim2` and the start of the asset path. For SegmentTimeline with `$Number$`, use
`/segtimelinenr_1` instead. Other parameters are added in a similar way.

Adding longer assets somewhere under the `vodroot` results in longer loops.
All sources are NTP synchronized (using the host machine clock) with a initial start
time given by availabilityStartTime and wrap every sequence duration after that.

#### Edit lists

CMAF allows two types of edit lists.

1. Time-shift for audio priming in audio streams
2. Time-shift for video to initial zero-valued presentation time

There are two test assets included for these cases

1. `WAVE/av/combined.mpod` has shifted audio where the first two frames are used for priming. This is seen
    in the MPD which has a shorter initial segment. This is reflected in the livesim2 MPD where all
    segments are shifted by this amount
2. `bbb_hevc_ac3_8s/manifest.mpd` has an edit list for video which shifts all composition time offsets
    so that the first presentation time is zero. This shift is kept in the MPD and in the `sidx` boxes
    of the output from livesim2

### livesim-content at Github

The repo [livesim-content][livesim-content] has the content of the
[livesim1 online][1-online] service, and more, so the same use cases can be reproduced.
Each representation is stored as a zip archive in Git LFS, so install
[git-lfs](https://git-lfs.com) first, then clone the repo and unpack the archives:

```sh
git lfs install
git clone https://github.com/Dash-Industry-Forum/livesim-content.git
cd livesim-content
./unpack_all.sh
```

and then set `--vodroot` to the `livesim-content` top directory or include that in
a bigger file tree. Its README describes how to fetch only some of the assets.

livesim-content v2.0.0 (2026-10-22) has these changes:

- Edit lists in testpic_2s and testpic_6s make video and audio start at time 0.
- `testpic_2s/Manifest_avc3.mpd` is removed; use the `inbandps_1` URL option instead.
- The representation data files are in format version 2.
- A `contentgen` tool generates new test assets.

When updating an older clone, unpack the zip files that changed again, overwriting the old
files (`unzip -o`), since the representation data files describe the new segments.

### dashfetcher tool

The tool `dashfetcher` fetches DASH VoD assets via HTTP given an MPD URLs.
Currently it supports MPDs with SegmentTimeline with `$Time$` and
SegmentTemplate with `$Number$`. The assets must have no explicit `<BaseURL>` elements to
work properly. With the `-a/--auto` option, the path to the asset is preserved
as much as possible and adapted to the local path.

Files already downloaded will not be downloaded again, unless `-f/--force` is
used. As an example, to download a CTA-WAVE asset one can run

```sh
dashfetcher --auto https://dash.akamaized.net/WAVE/vectors/cfhd_sets/12.5_25_50/t3/2022-10-17/stream.mpd
```

which will result in a locally stored DASH VoD asset in the directory

```sh
./vod/WAVE/vectors/cfhd_sets/12.5_25_0t3/2022-10-17/
```

with an MPD called `stream.mpd` and the segments stored in subdirectories named after their relative
URLs. The download URL is added to a file `mpdlist.json` which is read by livesim2, to provide
information about the asset.

One can have multiple MPDs in the same asset directory and they may share some representations.
That is an easy way to have variants with different representation combinations.

#### Running dashfetcher

`dashfetcher` was created to facilitate download of DASH assets with lots of small segment files. One particular such source was the CTA-WAVE test content. However, that content is also available as zip-files, so it is more efficient to download an unzip these files instead of making individual downloads of the segments.

For example, the asset above is also
available at `https://dash.akamaized.net/WAVE/vectors/cfhd_sets/12.5_25_50/t3/2022-10-17/t3.zip`.

The `dashfetcher` binary can be found as `out/dashfetcher` after `make build`.

```sh
> dashfetcher --help
```

will provide a long help text that explains how to use it and will also provide an example URL to CTA-WAVE content.

### CMAF Ingest Support

livesim2 includes CMAF Ingest support (version 1.1), allowing it to act as a CMAF ingest source
that pushes live segments to a configurable destination. This is useful for testing CMAF ingest
receivers and validating ingest workflows.

The CMAF ingest functionality converts livesim2's VoD-based live streams into CMAF segments
and sends them via HTTP PUT requests to a destination URL in real-time.

Each media segment, or each chunk with `chunkdur_`, is sent with a `ProducerReferenceTimeBox` (`prft`), as described
for the URL option `prft_1` above. The DASH-IF Live Media Ingest Protocol requires this box in all audio and video
segments since version 1.1 (see [clause 6.2, item 21, of version 1.2](https://dashif.org/Ingest/#interface-1-requirements)).
To test a receiver without it, add `prft_0` to the `livesimURL`.

#### CMAF Ingest REST API

The REST API is available at `/api/cmaf-ingests` and supports the following operations:

**POST /api/cmaf-ingests** - Create and start a CMAF ingest session

Request body:

```json
{
  "destRoot": "http://receiver-server.com/upload",
  "destName": "channel_name",
  "livesimURL": "/livesim2/testpic_2s/Manifest.mpd",
  "user": "optional_username",
  "password": "optional_password",
  "duration": 60,
  "testNowMS": null,
  "streamsURLs": false
}
```

Fields:

- `destRoot` (required): Destination URL root where segments will be sent
- `destName` (required): Destination channel/asset name
- `livesimURL` (required): Full livesim2 URL path to an MPD (without scheme/host)
- `user` (optional): Username for basic authentication
- `password` (optional): Password for basic authentication
- `duration` (optional): Duration in seconds to send segments (0 = infinite)
- `testNowMS` (optional): Test mode start time (ms since epoch) for step-wise testing
- `streamsURLs` (optional): Use `Streams(track.cmfv)` format instead of numbered segments

**GET /api/cmaf-ingests/{id}** - Get status and report of an active ingest session

**GET /api/cmaf-ingests/{id}/step** - Step to next segment (only in test mode with `testNowMS`)

**DELETE /api/cmaf-ingests/{id}** - Stop an ingest session

#### cmaf-ingest-receiver Tool

A standalone receiver tool is included at `cmd/cmaf-ingest-receiver/` for testing CMAF ingest.
It receives CMAF segments sent by livesim2 (or other CMAF sources) and stores them locally,
generating MPD manifests automatically. A request may carry one segment, or the CMAF header and
several segments of a track, each starting with a `styp` box; each segment is stored on its own.
Boxes with size 0 (to the end of the file) or 1 (64-bit size) are rejected.

Build with:

```sh
make build
```

The binary will be at `out/cmaf-ingest-receiver`.

Run with:

```sh
out/cmaf-ingest-receiver -port 8080 -storage ./segments -prefix /upload
```

Key options:

```sh
-port 8080           # HTTP receiver port
-storage "./storage" # Storage root directory
-prefix "/upload"    # URL prefix for ingest endpoints
-tsbd 90             # TimeShiftBufferDepth in seconds
-loglevel "info"     # Log level (debug, info, warn)
-config ""           # Path to JSON config file
```

The receiver creates a directory structure like:

```
storage/
└── channel/
    ├── manifest.mpd             # Auto-generated MPD with $Number$
    ├── manifest_timeline_nr.mpd # Auto-generated MPD with SegmentTimeline
    └── track/
        ├── init.cmfv     # Init segment
        ├── nr.cmfv       # Media segment nr
        └── ...
```

#### CMAF Ingest Example

Start the cmaf-ingest-receiver:

```sh
out/cmaf-ingest-receiver -port 8080 -storage ./segments -prefix /upload
```

Start livesim2:

```sh
out/livesim2 --vodroot=cmd/livesim2/app/testdata/assets
```

Create a CMAF ingest session:

```sh
curl -X POST http://localhost:8888/api/cmaf-ingests \
  -H "Content-Type: application/json" \
  -d '{
    "destRoot": "http://localhost:8080/upload",
    "destName": "test_channel",
    "livesimURL": "/livesim2/testpic_2s/Manifest.mpd",
    "duration": 60
  }'
```

whith should return a response like

```json
{
  "$schema":"http://localhost:8888/api/schemas/CmafIngestDeleteResponseBody.json",
  "destRoot":"http://localhost:8080/upload",
  "destName":"test_channel",
  "livesim-url":"/livesim2/testpic_2s/Manifest.mpd",
  "id":"1"}
```

You can check the status by using the ingester `id`:

```sh
curl http://localhost:8888/api/cmaf-ingests/1
```

The receiver will store segments in `./segments/test_channel/` and generate playable MPD files.

## Server-Guided Ad Insertion (SGAI)

livesim2 can signal **Server-Guided Ad Insertion** using DASH 6th-edition *Alternative-MPD
Replace* events. The main live stream stays a single continuous-timeline presentation; an
`EventStream` of scheme `urn:mpeg:dash:event:alternativeMPD:replace:2025` marks the ad breaks
and points each break at an ad-decisioning endpoint. A player resolves that endpoint during the
break, plays the returned (personalized) ad pod, and then resumes the live edge. Players that do
not support the event keep playing the underlying content, so it is always a graceful fallback.

Enable it with the `sgai_` URL option, which schedules the breaks:

- Fixed breaks: `sgai_30:15` (one 15 s break 30 s after the availabilityStartTime), or a
  comma-separated list `sgai_18:20,48:20,78:20` in time order, without overlaps.
- Periodic breaks: `sgai_p60:20` (a 20 s break at every full UTC minute, recurring forever;
  wall-clock anchored, so all sessions share the schedule and a late joiner lands mid-break).
  Breaks that ended stay in the MPD for one `timeShiftBufferDepth` (`tsbd_`), so a viewer who
  seeks back into one can have it replaced as well.
- Options are appended with `;key=val`: `skipafter=<s>`, `nojump=<0|1|2>`, `clip=<0|1>`,
  `startwithoffset=<0|1>` (signal `@startWithOffset`, so that a player that executes a break late
  starts the ad pod at the same offset; an error with `clip=0`), `once=<0|1>`, `resolve=<s>`
  (earliest resolution offset), `ep=<path>` (ad endpoint, default `/sgai/ads.mpd`),
  `svta=<0|1|remote>` (add SVTA2053 ad-creative signaling to the returned ad pod, see
  [below](#svta2053-ad-creative-signaling)). For example `sgai_p60:20;skipafter=5`.
- Preroll: `preroll=<dur>` adds a Replace event (`id="0"`, ad request `?break=0&dur=<dur>`) at
  `presentationTime="0"`, the period start, with `maxDuration` `<dur>` seconds and a `duration` that
  runs to 2100-01-01T00:00:00Z (Annex G.23). Whenever a viewer joins, the playhead is inside the
  event, so the player executes it once when playback starts. The event is the same in every MPD
  update. The preroll always has `clip="false"` and `executeOnce="true"`, and no `startWithOffset`;
  the `clip`, `startwithoffset` and `once` settings apply only to the regular breaks.
  Add it to a break list, as in `sgai_p60:20;preroll=10`, or use it alone, as in
  `sgai_preroll=10`, for a preroll and no other breaks.

The `EventStream` has a `RequestParam` that adds the Annex I player state of every break in it to the
ad request: `prta_<id>` (execution-delta: how late the break starts, in seconds), `apda_<id>`
(expected-duration: the seconds left to play) and `count_<id>` (execution-count: how many times the
break was executed before). A state value names its break, and one `RequestParam` serves all the
breaks of the `EventStream`, so the ad endpoint takes the values of the requested break (`break=`).
The [monitor](#monitoring) shows them with each ad decision.

`sgai_` limits the `timeShiftBufferDepth` to 180 s; a larger `tsbd_` is reduced to it. A break may
only leave the MPD once its end has left the timeshift buffer, and the ad request names every break
in the MPD, so the limit keeps both short: with `sgai_p60:20` the MPD holds at most six breaks.

The `/urlgen/` page and the [URL wiki page][urlparams] document the `sgai_` option and its
parameters.

### Ad creatives and personalization

The ad creatives are ordinary Single-Period-Static DASH VoD assets placed under
`<vodroot>/ads/` (one directory per ad). An optional `<vodroot>/ads/ads.json` tags each ad with
a title and interest keywords, e.g.:

```json
{
  "train_ad":        { "title": "Train Journey",             "interests": ["travel"] },
  "gotland_runt_ad": { "title": "Gotland Runt Sailing Race", "interests": ["sailing", "boats"] }
}
```

Those two creatives are bundled under the test vodroot, so SGAI works out of the box.
[livesim-content][livesim-content] has five 10 s creatives in its `ads/` directory, and these are
the ones livesim2.dashif.org serves:

| Ad | Title | Interests |
| -- | ----- | --------- |
| `train_ad` | Train Journey | `travel` |
| `namibia_ad` | Namibia | `travel` |
| `namibia_safari_ad` | Namibia Safari | `travel`, `safari` |
| `gotland_runt_ad` | Gotland Runt Sailing Race | `sailing`, `boats` |
| `stockholm_sailing_ad` | Sailing in Stockholm | `sailing`, `boats` |

`/api/sgai/ads` lists the catalog of a running server.

A viewer is identified and steered with two query parameters that are propagated to the ad
request via Annex I: `sessionId` (personalization key) and `interests` (a comma-separated list).
They can be added on the `/urlgen/` page or directly on the MPD URL, for example
`…/Manifest.mpd?sessionId=alice&interests=travel,sailing`. With no `sessionId`, ad decisions and
impression beacons are still recorded but grouped under a single shared `anon` session in the
monitor and API.

### How the ad pod is selected

The `/sgai/ads.mpd` endpoint returns a personalized **List MPD** that imports the chosen ads as a pod.
Its `.mpd` extension lets players tell the MIME type from the URL; without it, Shaka Player before
5.3.6 sent a `HEAD` request before every break to find it. The old path `/sgai/ads` still works.
The selection follows these rules (see `selectPod` in `sgai_ads.go`):

- Ads tagged with any requested interest come first (rotated per `sessionId` for variety),
  then the remaining ads are used as filler.
- The pod is trimmed to fit the break duration: ads are added while the running total stays within
  the break, and at least the lead ad is always kept.
- If the break is **longer** than the available ads, the pod is as long as the inventory allows and
  the remainder of the break shows the generated **"AD BREAK" countdown slate** (the visible "ad to
  be replaced") — a gapless mismatch is not padded.
- If the break is **shorter** than a single ad, the lead ad is still returned and the player clamps
  playout to the event's `maxDuration`.
- With **no `interests`**, or interests that match **no** creative, `/sgai/ads.mpd` answers `404`; the
  player skips the break and the viewer keeps the AD BREAK slate. A clean setup — interests that
  match some ads and a break duration that is a multiple of the ad length (e.g. `sgai_…:20` for
  the bundled 10 s ads, with `interests=travel,sailing`) — gives a gapless two-ad pod.

### Demo page

Started with `--sgaidemodir web/sgai-demo`, livesim2 serves a demo page at `/sgai/demo/`, and the
landing page and the `/urlgen/` page link to it. The page plays one live stream in two Shaka Player
instances with different interests, so the two get different ads at the same time: a preroll when the
page loads, and a pod at each break (`p60:20;preroll=10`; `?breaks=` sets another schedule). Each
session's ad decisions and beacons are shown below the videos. The page needs Shaka Player 5.4.0 or
later, which it loads from jsDelivr. It uses `testrotate_2s` from livesim-content
if the server has it, otherwise `testpic_2s`. The files are served from disk, so they can be changed
without a new build.

The page counts against `--maxrequests`: its two players make about 200 requests a minute to
`/livesim2` and `/vod`, so with `--maxrequests 10000` an open page uses up its IP's quota in under an
hour. That IP then gets `429` on every stream until the limiter's interval (`--reqlimitint`, 24 h by
default) restarts. For a screen that runs the demo for long, such as at an event, add its address to
`--whitelistblocks`.

### Monitoring

Each ad fires impression and quartile callback beacons to `/sgai/beacon` (carrying the session and
break id via Annex I). Each session's beacons and ad decisions are recorded, the decisions with their
break id and the player state sent with the ad request. They can be inspected live at
`/sgai/session_status?sid=<sessionId>` or via the API at `/api/sgai/sessions[/{sid}]` and
`/api/sgai/ads` (the ad catalog). An identical beacon for the same ad, event and break occurrence
is collapsed within a short window, so a player re-firing one is counted once — except for the
interaction events below, which a viewer can legitimately trigger repeatedly.

Adding `;svta=1` to the option (see [SVTA2053 ad creative signaling](#svta2053-ad-creative-signaling))
puts an SVTA2053 `EventStream` in every ad Period of the returned List MPD, and that is what makes
the fuller reporting possible. A DASH callback event says no more than "GET this URL when playback
reaches this presentation time", so it can only express points on the timeline; the SVTA2053
tracking events are typed instead, which adds two things the callback beacons cannot carry:

- `start`, naming the first frame of the creative. As a callback event it would need a second event
  at the same presentation time as the impression, so the callback set leaves it out.
- `pause` and `resume`, which fire when the viewer interrupts the ad. Without them an interruption
  is visible only indirectly, as quartiles arriving late and the tail of the creative going
  unreported.

Either way the beacon URL carries the creative's own catalog id, so a pod is reported per creative
even though a player may model the whole pod as a single ad.

### Player support

Stock Shaka Player plays SGAI streams without patches. It executes the Replace events, resolves
the List MPD, adds the Annex I query to the ad request and the beacons, and fires the callback
beacons. Use 5.4.0 or later. Earlier versions skip the preroll, start a viewer who joins during a
break in the middle of the pod, report the pod as a single ad, and send no player state in the ad
request.

dash.js does not execute Alternative-MPD events yet, so it keeps playing the main content and
shows the AD BREAK slate.

## SVTA2053 ad creative signaling

livesim2 can signal ad creatives with the SVTA's own scheme, **SVTA2053 Ad Creative Signaling**
(payload version 2). Ad-creative windows of the live timeline are marked with an `EventStream` of
scheme `urn:svta:advertising-wg:ad-creative-signaling` holding one `Event` per creative, whose
node data is the v2 JSON payload: the creative's identifiers, its duration, and the tracking URLs
the player should fire while it plays. This complements the Ed.6 SGAI mechanism above: SGAI
*replaces* a break with personalized ads, whereas SVTA2053 *describes* the creatives that are in
the presentation, which is what ad-measurement workflows consume.

Enable it with the `svta_` URL option, which uses the same break schedule grammar as `sgai_`:

- Fixed breaks: `svta_30:15`, or a comma-separated list `svta_30:15,90:15` in time order, without
  overlaps.
- Periodic breaks: `svta_p60:20` (a 20 s creative at every full UTC minute, wall-clock anchored).
- Options are appended with `;key=val`:

  | Option | Meaning | Default |
  | ------ | ------- | ------- |
  | `ads=<n>` | creatives the break is split into (1-20) | 1 |
  | `skip=<s>` | `skipOffset` in seconds on each creative | none |
  | `click=<0\|1>` | add `clickThrough` and a `clickTracking` beacon | 0 |
  | `verif=<0\|1>` | add an ad-verification resource | 0 |
  | `pod=<0\|1>` | also signal the whole break as a pod (`podStart`/`podEnd`) | 0 |
  | `ts=<n>` | `EventStream@timescale` (a positive 32-bit integer) | 90000 |
  | `remote=<0\|1\|404\|wrongtype>` | give the tracking as a `$remote.tracking` URL (see below) | 0 |

For example `svta_p60:20;ads=2` signals two 10 s creatives every UTC minute. As for `sgai_`, the
video track serves the generated **AD BREAK** countdown slate inside each window, so the signaled
creative is visible. `svta_` cannot be combined with `sgai_` or with the multi-period options.

The tracking events are the VAST names: the timeline points (`impression`, `start`,
`firstQuartile`, `midpoint`, `thirdQuartile`, `complete`), the interaction events `pause` and
`resume`, and `clickTracking` with `click=1`. The interaction events carry no offset — per
SVTA2053-1 §4.4.5 the timing of an offset-less event follows the semantics of its type — and they
are what makes an interrupted ad playout visible as an interruption rather than merely as late
quartiles and an unreported tail. Only this carriage can express them: a DASH Ed.6 callback event
says no more than "GET this URL at this presentation time", so no interaction can trigger one.
Their URLs point back at
livesim2's own `/sgai/beacon` endpoint, with the session and break ids baked in — a player fires
these URLs verbatim, so nothing can add them later. Add `?sessionId=<id>` to the MPD URL to key
the beacons to a viewer and watch the whole round trip live at
`/sgai/session_status?sid=<sessionId>`. Shaka Player supports the scheme out of the box, which
makes an end-to-end ad-measurement test possible without any SSAI stack. Use 5.3.3 or later.
Earlier versions dropped the signaling of an ad pod after the first break (fixed in 5.2.9),
reported an ad's first playout as a `resume` (fixed in 5.2.10), never reported `complete` for the
last creative of a pod
([shaka-player#10545](https://github.com/shaka-project/shaka-player/issues/10545), fixed in 5.2.11
and 5.3.0), and ignored a pod Event whose slots are signaled separately, as with `pod=1` (fixed in
5.3.3).

The SGAI ad pods can carry the same signaling: `sgai_…;svta=1` adds an SVTA2053 `EventStream` to
every ad Period of the returned List MPD, describing the creative that Period imports, with the
same tracking set as above. That set is a superset of what the Period's callback `EventStream` can
express: `start` is included, which the callback events leave out because it would need a second
event at the same instant as the impression, and so are the interaction events, which no callback
event can express. It is opt-in because a player acting on both signalings would report each
timeline point twice.

### Remote tracking

SVTA2053-1 §5.2.2.2 lets a Pod or Slot give its tracking as a URL instead of inline: a
`$remote.tracking` key whose URL resolves to a `trackingEvent` envelope, which the player should
fetch when the creative is about to play. `svta_…;remote=1` signals every creative (and the pod
with `pod=1`) that way, and declares `features.remoteFields` in the envelope as Table 15
requires; `sgai_…;svta=remote` does the same in the List MPD. The URLs point at livesim2's
`/svta/tracking/<adId>` endpoint, which answers with the same tracking set as the inline form,
so the beacons are the same. Every fetch is recorded in the session, so
`/sgai/session_status?sid=<sessionId>` shows when the player resolved each creative relative to
its impression.

`remote=404` and `remote=wrongtype` make the resolution fail, with a 404 response or with a valid
envelope of the wrong type (`verification`), to test the error handling of §5.2.2.2.2: the player
should discard the field and fire no tracking for that creative. Shaka Player supports remote
tracking from 5.3.0: it resolves each creative as it starts, and discards the field after a
failure.

## SCTE-35 ad-avail signaling

livesim2 marks the ad breaks of a live stream with **SCTE-35** cue messages, carried the two ways
ANSI/SCTE 214-1 defines: inband as `emsg` boxes (scheme `urn:scte:scte35:2013:bin`, §6.7.3) and in
the MPD as an `EventStream` (§6.7.2.1). A cue is either a legacy `splice_insert()` carrying the
break duration, or a `time_signal()` carrying one or more `segmentation_descriptor()` levels.

Enable it with the `scte35_` URL option, which uses the same break-schedule grammar as `sgai_` and
`svta_`:

- Legacy presets: `scte35_1`, `scte35_2` and `scte35_3` — one, two or three `splice_insert` breaks
  per minute, unchanged from earlier versions (they are now shorthand for `p60:20@10`,
  `p60:10@10,40` and `p60:10@10,36,46`).
- Fixed breaks: `scte35_30:15`, or a comma-separated list `scte35_30:15,90:15` in time order,
  without overlaps.
- Periodic breaks: `scte35_p60:20@10` — a 20 s break 10 s after every full UTC minute. The `@`
  offsets place the breaks inside the cycle and may list several per cycle.
- Options are appended with `;key=val`:

  | Option | Meaning | Default |
  | ------ | ------- | ------- |
  | `cmd=insert\|timesignal` | splice command | `insert` |
  | `seg=<level>[,<level>...]` | segmentation levels, outermost first (see below) | `po` |
  | `ads=<n>` | split the break into `n` creative segments (0-20) | 0 |
  | `adseg=<level>` | level used for those creative segments | `ad` |
  | `emsg=<0\|1>` | inband carriage | 1 |
  | `mpd=off\|bin\|xml` | MPD `EventStream`: none, `2014:xml+bin`, or `2013:xml` | `off` |
  | `lead=<s>` | how far ahead of the splice point the cue is delivered | 7 |
  | `end=<0\|1>` | also emit the closing message | 1 for `timesignal`, 0 for `insert` |
  | `repeat=<0\|1>` | repeat the cue in every segment of the lead window | 0 |
  | `upid=<type>:<value>` | `segmentation_upid` for every level; `upid=0:` for none (MID is not supported) | one URI per level (see below) |
  | `value=<s>` | `@value` of the `emsg` and the `(Inband)EventStream` (a PID or a URI) | empty |
  | `ts=<n>` | `EventStream@timescale` | 90000 |
  | `slate=<0\|1>` | serve the AD BREAK countdown slate inside the breaks | 1 (0 for the legacy presets) |
  | `pre=<s>` | also slate the seconds before each break with an AD BREAK IN countdown | 0 |

The segmentation levels are `break` (0x22/0x23), `po` (Provider Placement Opportunity, 0x34/0x35),
`dpo` (Distributor PO, 0x36/0x37), `ad` (Provider Advertisement, 0x30/0x31), `dad` (Distributor
Advertisement, 0x32/0x33), `promo` (0x3C/0x3D) and `dpromo` (0x3E/0x3F).

### The segmentation hierarchy

SCTE-35 nests, and every level that opens at the same instant travels in **one** message, as
consecutive descriptors of its descriptor loop (SCTE 35 Figure 5). So `seg=` is a list, outermost
first, and `ads=<n>` adds the innermost repeating level. With
`scte35_p60:20@10;cmd=timesignal;seg=break,po;ads=2` each break produces three `time_signal`
messages:

| at | descriptors |
| --- | --- |
| break start | Break Start `0x22`, Provider PO Start `0x34` (both with a 20 s `segmentation_duration`), Provider Ad Start `0x30` (10 s, `sub_segment_num=1`, `sub_segments_expected=2`) |
| +10 s | Provider Ad End `0x31` (ad 1), Provider Ad Start `0x30` (ad 2, `sub_segment_num=2`) |
| break end | Provider Ad End `0x31` (ad 2), Provider PO End `0x35`, Break End `0x23` |

The creatives are numbered as SCTE 35 2023r1 §10.3.3.14 asks: `sub_segment_num` and
`sub_segments_expected` on their Starts, where the segmentation type has those fields (`ad`, `dad`,
`po` and `dpo`, not `promo` or `break`). `segment_num` and `segments_expected` number the Breaks of a
Program, which livesim2 does not do, so they are 0. The `seg=` levels must all be outer to the
`adseg=` level, since an Advertisement may not contain nested Advertisements.

Each level carries its own `segmentation_event_id`, shared between its start and its end as
SCTE 35 §10.3.3.5 requires, and derived from the break start second so it survives an MPD refresh
unchanged. It also has its own `segmentation_upid`, so every Start and End is identifiable by it:
`urn:dashif:livesim2:break:<id>` for the Break, with `:<level>` appended for a level inside it and
`:<n>` for creative `n`, as in `urn:dashif:livesim2:break:<id>:ad:2`.

`Event@id` and `emsg.id` are the second of the splice point, plus 2^31 for a closing message. So
when a break ends where the next one starts, its closing message and the next opening message have
different ids, and a client does not drop the second as a repeat.

With `cmd=insert;end=1`, the closing message is a `splice_insert()` with `out_of_network_indicator`
0 and a `break_duration()` of 0 without `auto_return`, and its Event has duration 0. DVB A178-3
(TS 103 752-3) requires the `break_duration()` in every `splice_insert()`.

### Seeing the break

By default a `scte35_` stream also *shows* its avails: inside each break the video track serves the
generated **AD BREAK** countdown slate (the same one `sgai_` and `svta_` use), so the window the cue
messages describe is visible rather than only announced. `slate=0` turns that off and keeps the
underlying content, which is what the legacy `scte35_1|2|3` presets do — those have always been
signaling-only, and stay that way.

`pre=<s>` extends this backwards: the given number of seconds before each break are slated with an
**AD BREAK IN** countdown. Since a cue is delivered `lead` seconds ahead of its splice point, a
`pre=` at least as large as `lead` makes the announcement visible on screen at the moment it arrives
in the stream — useful for checking by eye that a player or splicer acted on the cue in time. The
countdown reaches zero exactly as the break starts, where the AD BREAK countdown takes over. The
slate is video-only and needs an unencrypted AVC representation with one fragment per segment, like
the other slates; other segments keep their content.

### Timing and combinations

A cue is delivered one `lead` (7 s by default) before its splice point — inband in the segment
holding the announce point, and in the MPD at the same moment, so the two carriages agree. A splice
point less than one `lead` after the availabilityStartTime is announced in the first segment. With
`repeat=1` the cue is also delivered in every later segment that starts before the splice point. MPD
events are kept for as long as the segments they cover are available (SCTE 214-1 §6.7.2.1 item 4).
Media times are epoch-locked, so `Event@presentationTime` is an absolute offset from the
availabilityStartTime and the payload's `splice_time()` is the same instant on the 90 kHz clock
(modulo 2^33, as SCTE-35 prescribes).

`scte35_` can be combined with `sgai_` or `svta_` as long as all of them use the **same** break
schedule (the legacy presets count as their `p60` schedules, so `scte35_1` goes with `sgai_p60:20@10`): SCTE-35 then announces the avail that the Alternative-MPD event fills with a real ad pod,
or that SVTA2053 describes for measurement. Inband-only signaling (`mpd=off`, the default) also
works with the multi-period options; MPD events do not, since the event stream lives in the first
Period.

## C2PA live media signing (experimental)

livesim2 can sign live streams with [C2PA](https://c2pa.org) content credentials, so that a client
can check that every segment comes from the signer of the stream. It supports both live video
methods of C2PA 2.5: Verifiable Segment Info (`c2pa_vsi`) and per-segment manifests (`c2pa_seg`).

Both need a server started with `--c2pa`. `--c2pacert` and `--c2pakey` give the claim-signing
certificate chain and private key (PEM). Without them, livesim2 creates a test CA and test
certificates at startup, which validators report as untrusted unless they get the test CA as a
trust anchor. livesim2 serves it at `/c2pa/testca.pem`. The `/urlgen/` page shows the C2PA settings
only on a server with `--c2pa`.

Segments that livesim2 signs on request carry the response header `Server-Timing: c2pa;dur=<ms>`
with the time it took to sign them. VSI init segments are signed at startup, and chunked segments
after their headers are sent, so they have none.

### Verifiable Segment Info (`c2pa_vsi`)

- When the server loads the assets, it signs the init segment of each clear audio and video
  representation with a C2PA manifest, whose `c2pa.session-keys` assertion announces a new Ed25519
  session key for that representation.
- Add `c2pa_vsi` to the URL, as in `/livesim2/c2pa_vsi/testpic_2s/Manifest.mpd`. The signed init
  segments are served, and each media segment gets a C2PA Verifiable Segment Info (VSI) `emsg` box
  (scheme `urn:c2pa:verifiable-segment-info`, value `fseg`) signed with the session key. The MPD
  announces it with an `InbandEventStream`.
- The session keys are new at every start and differ between server instances, so serve a stream
  from one instance, and fetch the init segment again after a restart.
- `c2pa_vsi` cannot be combined with encryption (`drm_`, `eccp_`), chunked low-latency delivery
  (`chunkdur_`, `ssras_`), generated time subtitles or `inbandps_1`.

### Per-segment manifests (`c2pa_seg`)

- Add `c2pa_seg` to the URL, as in `/livesim2/c2pa_seg/testpic_2s/Manifest.mpd`. Each audio
  and video init and media segment gets its own C2PA manifest, in a `uuid` box after the `styp`
  (C2PA 2.5 §15.4). A media segment's manifest has a `c2pa.hash.bmff.v3` hash of the segment and a
  `c2pa.livevideo.segment` assertion with the segment number as `sequenceNumber`, and the manifest
  ID of the segment before it as `previousManifestId`. The MPD is unchanged.
- The chains are per representation. The segment at the `availabilityStartTime` starts the chain
  and has no `previousManifestId`.
- livesim2 derives the manifest IDs from a secret, the stream and the segment number, so every
  segment is signed on request, in any order and on any server instance. `--c2paseed` sets the
  secret; without it, livesim2 draws a random one at startup, and the IDs change when it restarts.
- The `streamId` is the URL path of the stream's MPD directory, such as
  `/livesim2/c2pa_seg/testpic_2s`, without the content-steering options `cdn_` and `sid_`.
- `c2paalg_<alg>` chooses the signing algorithm: `ed25519` (default), `es256` or `ps256`, each with
  its own test certificate. A `--c2pakey` key signs for its own algorithm.
- With chunked low-latency delivery (`chunkdur_`), each chunk is sent as soon as it is ready, and
  the manifest box comes after the segment's last `mdat`, where no hashed box follows it. This
  placement is an experiment: C2PA 2.5 puts the box before the first `mdat`, and CMAF has no place
  for a box after the last fragment of a segment. The change is proposed to the C2PA working group
  in [c2pa-org/specs-core#2779](https://github.com/c2pa-org/specs-core/issues/2779), which only C2PA
  members can read; there is a
  [public summary](https://github.com/c2pa-org/specifications/issues/134#issuecomment-7675454790).
  The pinned c2patool of the reference setup accepts the placement.
- Encrypted streams (`eccp_`, `drm_`, and pre-encrypted assets) are signed after the encryption, as
  in `/livesim2/c2pa_seg/eccp_cbcs/testpic_2s/Manifest.mpd`. The hash covers the encrypted samples,
  so a player can check a segment without the key, before it decrypts it.
- `c2pa_seg` cannot be combined with partial segments (`ssras_`) or CMAF ingest yet.

### C2PA demo page

Started with `--c2pa --c2pademodir web/c2pa-demo`, livesim2 serves a demo page at `/c2pa/demo/`,
and the landing page and the `/urlgen/` page link to it. The page plays one live stream in two
dash.js players, signed with VSI on the left and with per-segment manifests on the right. For each
segment it shows whether dash.js found it valid, the bytes that the C2PA boxes add, livesim2's
signing time, and how long after the download dash.js reported the result. The right player can
switch the signing algorithm, and between whole segments, low latency (0.5 s chunks, 3 s target)
and ultra-low latency (one frame per chunk, 1 s target). The players take the time from `time.akamai.com`
(`utc_httpisoms`), so the clock of the machine running livesim2 must be synchronized as well.

The page needs a dash.js build with C2PA validation, which dash.js has not released yet. Build it
from the `c2pa-livesim2-fixes` branch of [Eyevinn/dash.js](https://github.com/Eyevinn/dash.js/tree/c2pa-livesim2-fixes)
(dash.js PR #5102 with fixes for low-latency delivery) and copy it next to the page:

```sh
# in the dash.js checkout
npm ci && npm run webpack-build-modern
# in livesim2, with DASHJS set to the dash.js checkout
mkdir -p web/c2pa-demo/dashjs
cp $DASHJS/dist/modern/umd/dash.all.min.js $DASHJS/dist/modern/umd/[0-9]*.min.js web/c2pa-demo/dashjs/
```

The numbered file is the C2PA validation engine, which dash.js loads from the directory of its own
script. Git ignores `web/c2pa-demo/dashjs/`, and `?dashjs=<URL>` makes the page load dash.js from
elsewhere. dash.js gets no trust anchors from the page, so it checks signatures, hashes and the chain
of manifest IDs, but not the certificates. As with the SGAI demo page, the files are served from
disk, and the page's two players count against `--maxrequests`.

## DASH Content Steering

livesim2 can be used to demonstrate and test client behavior for **DASH Content Steering**
(ISO/IEC 23009-1 6th ed. §K.3.6, ETSI TS 103 998). A single server advertises two or more *service locations* ("CDNs") that all point
back to itself, plus a root `<ContentSteering>` element referencing a steering endpoint on the
same server. A DASH client (e.g. dash.js) polls that endpoint, which returns a steering manifest
with a `PATHWAY-PRIORITY` ordering and a TTL; by changing the ordering the server makes the client
switch CDN. Because every CDN points back here, the per-CDN segment requests are counted per
session and can be watched live — which makes the switch observable.

Enable it with the `steer_` URL option:

- Service locations: a comma-separated list of names, at least two: `steer_alpha,beta` (or
  `steer_cdnA,cdnB,cdnC`).
- Options are appended with `;key=val`:
  - `ttl=<seconds>` — steering-manifest TTL (default `300`); the client re-polls every TTL.
  - `mode=rotate|trigger` — `trigger` (default) holds the priority at the default order until a
    switch is triggered via the API / monitor; `rotate` rotates the priority one step every TTL
    automatically (wall-clock based, so all clients rotate in lockstep).
  - `qbs=<0|1>` — `ContentSteering@queryBeforeStart` (resolve the steering server before
    playback starts).
  - `default=<name>` — the initial top service location (default: the first one listed).

A viewer is identified with a `sessionId` (or `sid`) query parameter, as for SGAI, e.g.
`…/steer_alpha,beta;ttl=20/testpic_2s/Manifest.mpd?sessionId=alice`. The server bakes the session
id and the chosen service location into each `<BaseURL>` so segment requests are attributable to a
(session, CDN) pair. If no `sessionId` is supplied, requests fall back to a single shared `anon`
session — they still show as one bucket in the monitor and API, and the generated URLs use
`sid_anon` and `?sessionId=anon`.

#### Moving several clients together — groups (`csid`)

To switch a *group* of clients at once, add a `csid_<group>` path token before `steer_`, e.g.
`…/csid_groupA/steer_alpha,beta;ttl=20/testpic_2s/Manifest.mpd?sessionId=alice`. The steering
*decision* (the pinned priority and any manual override) is then owned by the group and shared by
every member, so a single group switch moves them all on their next poll — while each member keeps
its own per-CDN segment counts and `_DASH_pathway` verification. Give several viewers the same
`csid` with distinct `sessionId`s. A stream with no `csid` behaves as before: a group of one that
owns its own decision. (Note: in `mode=rotate` all clients already rotate in lockstep regardless of
grouping — `csid` matters for `mode=trigger` and switches.)

### Driving and monitoring the switch

The live monitor at `/steering/session_status?sid=<sessionId>` shows, per session, the segment
request distribution across the CDNs and the current `PATHWAY-PRIORITY`, polled every second. It
has a **Switch CDN** button (advance one step) and a per-CDN **make top** button to set the order
directly — handy for driving a switch by hand and watching the client follow on its next poll. A
**Steering polls** table below it lists each poll's reported `_DASH_pathway`/`_DASH_throughput`,
the priority served back, and the verification verdict for that client message (see below).

### Verifying the client's steering messages

On each poll the client appends `_DASH_pathway` and `_DASH_throughput`. These are a *per-pathway
measurement report* — a positionally-paired list of the pathways the client has measured and their
throughputs in bits/s (e.g. `_DASH_pathway=beta,alpha&_DASH_throughput=802522000,647618000`), in an
implementation-defined order — **not** a declaration of the single pathway in use. livesim2 validates
their **format** and flags:

- a `_DASH_pathway` entry that is not one of the configured service locations,
- a `_DASH_throughput` entry that is not a non-negative integer,
- a `_DASH_pathway`/`_DASH_throughput` entry-count mismatch.

Whether the client actually **followed** a steering decision is judged from its **segment requests**
(the `cdn_` token in the BaseURL it fetches through) — the ground truth — not from `_DASH_pathway`.
Once the client has been steered to a top CDN and had a **10 s grace period** to converge (measured
from when it *received* that top on a poll, so a switch it has not yet polled for is never faulted),
a segment still fetched from a different CDN marks the session **off-pathway** — the real "client
ignored steering" signal. It clears as soon as the client fetches from the steered CDN again.

Format issues (per poll) and off-pathway episodes are rolled up into a per-session `issueCount`. The
monitor shows a **verify** verdict (`✓` conformant / `⚠ N`) per session, an off-pathway banner, and
the timeline of polls/switches/off-pathway detections; the same is exposed over the API (`issueCount`
and `offPathway` on the session, `issues` on each event). Each session also records when it last
fetched steering (`lastPolledAt`) and the last address (`lastLocation`) and segment (`lastSegment`)
it fetched, shown in the session, group and list views.

Open the monitor with `?csid=<group>` for the **group view**: the aggregate per-CDN distribution
across all members, the member list, a **Switch group** button that moves every member, and the
group's switch timeline. With no `?sid=`/`?csid=` it lists active groups and sessions.

The same is available over the API:

- `GET /api/steering/sessions[/{sid}]` — list sessions / one session's per-CDN counts and timeline.
- `POST /api/steering/sessions/{sid}/switch` with body `{"target":"next"}` (advance one step) or
  `{"target":"<name>"}` (promote a service location) — pin a new priority. The client picks it up
  on its next steering poll (within TTL). This is how an automated dash.js test can load a stream,
  confirm a steady CDN, trigger a switch, and assert the client moves.
- `POST /api/steering/sessions/{sid}/clear` and `POST /api/steering/sessions/clear` — reset.
- `GET /api/steering/groups[/{csid}]` — list groups (member counts, aggregate per-CDN counts) / one
  group's members, shared priority, and switch timeline.
- `POST /api/steering/groups/{csid}/switch` (same body as the session switch) — move the whole group
  at once. `POST /api/steering/groups/{csid}/clear` resets the group and its members.

The steering endpoint itself is `GET /steering/[csid_<group>/]steer_<spec>?sessionId=<id>`, returning
the steering manifest as `application/json`; the client appends `_DASH_pathway` and `_DASH_throughput`,
which are recorded for inspection. `mode=trigger` (the default) is best for scripted/monitor-driven
switches; use `mode=rotate` for a hands-off "switches every TTL" demo.

## Low-latency subtitles

The generated `timesubsstpp_` and `timesubswvtt_` subtitle tracks are chunked like the
video: when `chunkdur_<s>` is set, a subtitle segment is delivered as a sequence of CMAF
chunks of that same duration, streamed in one response as the chunks become available.
The last chunk of a segment is shorter if the segment duration is not a multiple of the
chunk duration. The subtitle `AdaptationSet` gets the same `availabilityTimeOffset` and
`availabilityTimeComplete="false"` as the video and audio ones, so a low-latency client
starts fetching subtitles as early as it starts fetching video.

Without `chunkdur_`, the behaviour is unchanged: one segment, one fragment.

This is a **reference for what today's signalling can express**, since this is where
subtitles get expensive. The live sources of subtitles — teletext, DVB subtitles,
CTA-608/708, live captioning — are *paint-model*: a cue stays on screen until it is
replaced or erased, and its end time is not known when it starts. ISOBMFF timed text is
*interval-model*: a sample says exactly what is shown for exactly its own duration. Every
chunk therefore has to restate what is on screen, and for `stpp` that restatement is a
complete TTML document. There is no way in ISO/IEC 14496-30 today to say "nothing
changed".

What livesim2 does with what exists:

- **A cue keeps its true `begin`.** ISO/IEC 14496-30 §5.9(1) allows a computed begin time
  earlier than the composition time of the sample that carries it, and §5.9(2) allows the
  same element in adjacent documents in adjacent samples to keep "the same computed
  earliest and latest composition time in every document in which it appears" — which is
  this restatement, named. DVB-DASH (ETSI TS 103 285) §11.7 adds that times need not be
  truncated to the sample. livesim2 does not clip: a cue that started in an earlier chunk
  is restated with the time it really started.
- **No `end` until the cue ends.** A cue that is still on screen at the end of a chunk is
  written as `<p begin="…">` with no `end` attribute. The `end` is written only in the
  chunk where the cue actually ends. This is the closest an interval-model container gets
  to the paint model without a spec change.
- **Unchanged restatements are marked redundant.** The two rules above make consecutive
  restatements of an unchanged cue *byte-identical*, which is what §5.9(3) needs in order
  to be usable at all: such a sample carries `sample_depends_on = 2` and
  `sample_has_redundancy = 1` in its `trun` sample flags (ISO/IEC 14496-12 §8.8.3.1). For
  tracks that are neither video, audio nor hint, §8.6.4 lets a receiver discard such a
  sample and add its duration to the preceding one — skip-and-extend in the base standard.
  The first sample of a segment is never marked, since that is what a client tuning in at
  a segment boundary has to decode.

`wvtt` follows the same rules where it can. A `wvtt` sample carries no timing of its own,
so a cue is always clipped to the chunk that carries it; but a continued cue is restated
with a byte-identical `vttc`, and consecutive chunks with nothing on screen repeat the
same empty `vtte`, so the redundancy marking applies just as it does for `stpp`.

### Saying that a cue is the same cue

Byte equality is how a receiver recognises a restatement, but it is a proxy for cue
identity, and both formats can say it outright — so livesim2 does.

- Each `stpp` cue carries an `xml:id` naming **the cue**, `c<utc-second>`, not its position
  in a segment. An id derived from the segment number would change at every segment
  boundary and tell a receiver that a persisting cue is a new one, which matters because
  dash.js and shaka both compare the id when deciding whether two cues are the same.
- Each `wvtt` cue carries a `vsid` (`CueSourceIDBox`) with the same value. ISO/IEC 14496-30
  §6.6 calls a matching `source_ID` "diagnostic that the same cue is still active". It
  earns its place more here than in `stpp`, since WebVTT cues are objects with enter and
  exit behaviour that a receiver would otherwise tear down and re-create.

One thing still breaks byte equality across a segment boundary: the cue text names the
segment it came from — `1970-01-01T00:00:00Z / en # 0`. That is useful when watching a
stream and harmless within a segment, but it means a cue restated in the **next** segment
is never byte-identical. `timesubssegnr_0` leaves the number out, which is what makes an
unchanged cue restate byte for byte across a boundary:

```
/livesim2/chunkdur_0.5/ato_1.5/ltgt_3000/timesubsstpp_en/timesubsdur_5000/timesubssegnr_0/testpic_2s/Manifest.mpd
```

`timesubsdur_5000` gives cues that outlive a 2 s segment, so the case actually arises.
Note that the first sample of each segment is still never marked redundant even when it is
identical — a client tuning in at a segment boundary has to decode it.

With `testpic_2s`, `timesubsstpp_en` and `chunkdur_0.2` — a 2 s segment, 200 ms chunks,
one cue per second — a segment comes out as:

| chunk | cue stated | redundant |
|---|---|---|
| 0 | `<p xml:id="0-0" begin="00:00:00.000">` | no |
| 1–3 | the same document, byte for byte | **yes** |
| 4 | `<p xml:id="0-0" begin="00:00:00.000" end="00:00:00.900">` | no |
| 5 | `<p xml:id="0-1" begin="00:00:01.000">` | no |
| 6–8 | the same document, byte for byte | **yes** |
| 9 | `<p xml:id="0-1" begin="00:00:01.000" end="00:00:01.900">` | no |

Eight of the ten chunks say nothing new, and each still costs a complete ~1.6 kB TTML
document: ~16 kB per 2 s segment, ~64 kbps, and ten XML parses per second for content that
changes once a second. The same stream unchunked is ~7 kbps and one parse per second, at
the price of subtitles lagging video by up to a segment. `wvtt` is far cheaper — ~1.6 kB
per segment for the same 200 ms cadence, since its header lives in the sample entry — but
pays the same restatement in kind.

That gap is the point of the reference: the redundancy flag lets a receiver skip the
*parse*, but the bytes are still sent, because there is no way to signal "no change" in
8 bytes instead of a document. Proposals for that signalling — a no-change box under a
new sample entry, and a document that stays active until the next one supersedes it — are
written up in [paint-model subtitles][paint-model]. Everything above uses only signalling
that is already standardised; the experimental variants below close the gap and are
clearly separated from it.

### Experimental: paint-model tracks (`timesubsstpc_`, `timesubswvtc_`)

> **Not standardised.** The four-character codes `stpc`, `wvtc`, `ttmn`, `ttmb` and `vttn`
> are placeholders taken from the design and are **not registered with MP4RA**. They may
> change or disappear. Use them to measure and to test receivers, not in production.

`timesubsstpc_<langs>` and `timesubswvtc_<langs>` generate the same cues on the same
timeline as `timesubsstpp_` and `timesubswvtt_`, but a chunk that restates what the
previous chunk already said is sent as an **8-byte no-change box** — `ttmn` for TTML,
`vttn` for WebVTT — instead of the restatement. `vttn` is the peer of `vtte`: where `vtte`
clears the screen, `vttn` says the cues continue.

These are separate sample entries, not a relabelling. Under them a sample is no longer
always a self-contained document, which ISO/IEC 14496-30 §5.6 requires of `stpp`, so a
receiver that does not know them must not select the track — and a new 4CC reaches exactly
the selection machinery that already exists, the RFC 6381 `codecs` parameter. The
no-change and body-only samples are accordingly **non-sync samples that depend on an
earlier sample of the same segment** (`sample_is_non_sync_sample = 1`,
`sample_depends_on = 1`), which is what a sync-sample-only format cannot express.

| parameter | default | meaning |
|---|---|---|
| `;nochange=0\|1` | `1` | send the no-change box. `nochange=0` is a control: it differs from the `stpp`/`wvtt` track only in the 4CC |
| `;body=0\|1` | `0` | **stpc only.** Send only the `<body>` of a changed document, in a `ttmb` box; the `<head>` is spliced from the first chunk of the segment |

The first chunk of every segment always carries a complete document, so segment-level
random access is untouched: the dependency never reaches across a segment boundary.

Listing an old and a new option together gives two `AdaptationSet`s with the same language
and the same timeline, so the bytes compare directly:

```
/livesim2/chunkdur_0.2/ato_1.8/ltgt_2000/timesubsstpp_en/timesubsstpc_en/testpic_2s/Manifest.mpd
```

With `testpic_2s`, `chunkdur_0.2` and one cue per second, the same segment that costs ten
documents above comes out as:

| chunk | `timesubsstpp_en` | `timesubsstpc_en` | `timesubsstpc_en;body=1` |
|---|---|---|---|
| 0 | 1477 B document | 1477 B document | 1477 B document |
| 1–3 | 1477 B each, redundant | **8 B `ttmn`** | **8 B `ttmn`** |
| 4 | 1496 B (cue ends) | 1496 B | **178 B `ttmb`** |
| 5 | 1477 B (next cue) | 1477 B | **159 B `ttmb`** |
| 6–8 | 1477 B each, redundant | **8 B `ttmn`** | **8 B `ttmn`** |
| 9 | 1496 B (cue ends) | 1496 B | **178 B `ttmb`** |

~14.8 kB per segment becomes ~6.0 kB, or ~2.0 kB with `body=1` — against ~1.5 kB for the
same content unchunked, which is the floor. `wvtc` moves less in absolute terms because a
`wvtt` cue is already small (55 B here), but the shape is the same, and it is the cheaper
design vehicle precisely because its header already lives in the `vttC` box of the sample
entry, which is what `body=1` has to reconstruct for TTML.

The `ttmn`, `ttmb` and `vttn` boxes and the `stpc`/`wvtc` sample entries are implemented in
[mp4ff](https://github.com/Eyevinn/mp4ff); `mp4ff-subslister` renders them, which is the
quickest way to look at what is actually sent.

One piece of that has arrived since: ISO/IEC 14496-12:2026 §8.8.18 adds the
`RedundantSampleOriginalTimingBox` (`rsot`) in the `traf`, whose NOTE 1 describes exactly
this case — "in adaptive streaming context where media segments of fixed duration are not
aligned with variable frame rate media such as text, possible duplicated redundant samples
may happen at segment boundaries". With `rsot_elapsed_duration` set, the first sample of
the fragment **shall** carry `sample_depends_on = 2` and `sample_has_redundancy = 1`, the
pair livesim2 already writes, and the receiver rule is to extend the previous sample by
this sample's duration — or, at tune-in, to present it for the signalled
`elapsed_duration`. `rsot_original_duration` likewise gives the untruncated duration of a
fragment's last sample. That does not save any bytes, but it does say at the container
level what `stpp` can only say inside the XML and `wvtt` cannot say at all. livesim2 does
not write it yet: it is not in mp4ff.

### What players do with it

Neither of the two open-source players checks anything before parsing. Both run a full XML
parse of **every** `stpp` sample, and neither reads the sample flags at all, so
`sample_has_redundancy` reaches no decision anywhere: dash.js's `getSamplesInfo` extracts
only `cts`, `duration`, `offset`, `size` and `subSizes`, and shaka's TRUN parser has a line
that says `// Skip "sample_flags" if present.` The saving the flag is meant to enable is
therefore still theoretical — it is the parse rate, not the byte count, that it would cut.

What both do instead is compare **cues**, after parsing:

- **dash.js 5.2.1** — `streaming.text.extendSegmentedCues` (default on) looks for an
  already-buffered cue that is adjacent to the new one and compares 13 properties including
  the text and the whole ISD; a match is merged by extending the existing cue's end time.
  It also gives its TTML parser the *sample's* start and end, so the clipping of §5.9(4) is
  per sample. The result on this stream is one cue per real cue, of its true duration.
- **shaka-player 5.2.0** — `shaka.text.Cue.equal` drops a cue that duplicates one already
  held, but it requires start and end to match within 1 ms, so it removes exact repeats and
  never merges adjacent fragments.

Shaka has a further problem with chunked `stpp` that is worth knowing about before using
these streams to test it. `Mp4TtmlParser` passes **one segment-level time context to every
sample**, and `TtmlTextParser` then clips each cue with
`Math.max(start, segmentStart)` / `Math.min(end, segmentEnd)`. With one sample per segment,
as everyone packages today, clipping to the segment and clipping to the sample are the same
thing. With several samples per segment they are not: a cue with no `end` becomes
`Infinity` and is clipped to the end of the **segment** instead of the end of its chunk. On
a 2 s segment with 0.5 s chunks that yields a 2 s cue sitting on top of the correctly ended
0.9 s one — two captions on screen at once, the stale one lasting until the segment ends.
Shaka's `Mp4VttParser` does track per-sample times, so `wvtt` is not affected the same way.

Not covered: the sub-segment (`chunkdurssr_`) low-latency mode, where each chunk is a
separate request, still applies to video and audio only.

## Running tests

The unit tests can be run from the top directory with the usual recursive Go test command
`go test ./...` or with the make targets for testing, linting, and coverage:

```sh
> make test
> make check
> make coverage
```

## Deployment

Both `dashfetcher` and `livesim2` can be compiled to single binaries
on any Go compiler target platform such as Windows, MacOS, and Linux.
Since the result is a single binary it is easy to start it anywhere.

On Linux, `livesim2` can be run as a `systemd` service.
More information can be found in the [deployment/README.md](deployment/README.md) file.

To get information about the available assets and other information
access the server's root URL.

### Usage metrics

Besides the number and duration of requests by status code, `/metrics` tells how the server is used:

| Metric | Labels | Value |
|--------|--------|-------|
| `stream_clients_today` | | client addresses that have got a stream since midnight UTC |
| `url_option_clients_today` | `option` | the same, for streams with a URL option |
| `url_option_requests_total` | `option`, `type` | successful stream requests with a URL option |
| `page_views_total` | `page` | loads of the start page, `/urlgen/`, the demo pages, the session status pages and a few others |

* `option` is the name of an option, such as `sgai`, `steer` or `chunkdur`. The C2PA methods are `c2pa_vsi` and
  `c2pa_seg`, and `none` is a stream without options. A stream with several options counts for each of them.
* `type` is `mpd`, `segment` or `other`.
* A client is an IP address, or the value of `X-Forwarded-For`, so people behind the same address count as one. livesim2
  keeps only hashes of the addresses for these counts, and only until midnight UTC. A restart starts the count of the
  day again.

[livesim2-usage.json](deployment/grafana/livesim2-usage.json) is a Grafana dashboard with clients and page views per day.
Import it and choose a Prometheus data source that scrapes `/metrics`. Prometheus keeps data for 15 days by default. Start
it with, for example, `--storage.tsdb.retention.time=400d` to follow the usage for longer.

### Docker

A `Dockerfile` is also provided. It builds a stand-alone livesim2 service.
A new image is automatically built and uploaded to the Github Container Registry (ghcr.io)
for each new release. To use the v1.7.0 image with a folder `test_streams` with
VoD assets, you can use docker compose to mount `test_streams` in the
default folder path `/vod` by using a compose.yml file like this:

```yaml
services:
  livesim2:
    image: ghcr.io/dash-industry-forum/livesim2/livesim2:v1.7.0
    ports:
      - 8888:8888
    volumes:
      - ./test_streams:/vod/test_streams
    restart: always
```

## List of functionality and options

The most direct information about the URL parameters
and how to find them, is available via the `/urlgen/`
page that can be reached once the server is running.
The livesim2 online page is [/urlgen/][urlgen].

The URL parameters are also listed on this project's Wiki page
[URL-parameters][urlparams]. Some more information
about how they are working is also available on the Wiki.

## Project and plan for new features/enhancement

The sponsored transition from livesim to livesim2 is covered on a [wiki page][l2-status].
On the [livesim2 project page][l2-project] the status of issues and proposed new ideas are listed.
Draft ideas are changed into [livesim2 issues][l2-issues] if prioritized.

## Sponsoring

It is possible to sponsor the project for further development. See the
[SPONSORING.md](SPONSORING.md) file for more information.

## License

See [LICENSE.md](LICENSE.md).

The gopher in the logo and favicon is adapted from the Go gopher, created by
[Renée French](https://reneefrench.blogspot.com/) and licensed under
[CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).

[1]: https://github.com/Dash-Industry-Forum/dash-live-source-simulator
[1-online]: https://livesim.dashif.org
[urlparams]: https://github.com/Dash-Industry-Forum/livesim2/wiki/URL-Parameters
[livesim-content]: https://github.com/Dash-Industry-Forum/livesim-content
[l2-project]: https://github.com/orgs/Dash-Industry-Forum/projects/7
[l2-issues]: https://github.com/Dash-Industry-Forum/livesim2/issues
[l2-status]: https://github.com/Dash-Industry-Forum/livesim2/wiki/Sponsored-transition-from-livesim1-to-livesim2
[urlgen]: https://livesim2.dashif.org/urlgen/
[paint-model]: https://github.com/Eyevinn/paint-model-subtitles
