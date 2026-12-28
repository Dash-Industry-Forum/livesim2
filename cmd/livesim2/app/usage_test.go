// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
)

func TestURLOptionNames(t *testing.T) {
	for _, c := range []struct {
		url  string
		want []string
	}{
		{"/livesim2/testpic_2s/Manifest.mpd", []string{"none"}},
		{"/livesim2/testpic_2s/V300/1.m4s", []string{"none"}},
		{"/livesim2/sgai_p60:20;preroll=10/testpic_2s/Manifest.mpd", []string{"sgai"}},
		{"/livesim2/chunkdur_0.5/ato_1.5/testpic_2s/V300/1.m4s", []string{"chunkdur", "ato"}},
		{"/livesim2/c2pa_vsi/utc_head/testpic_2s/Manifest.mpd", []string{"c2pa_vsi", "utc"}},
		{"/livesim2/c2pa_seg/c2paalg_es256/testpic_2s/Manifest.mpd", []string{"c2pa_seg", "c2paalg"}},
		{"/livesim2/snr_1/snr_2/testpic_2s/Manifest.mpd", []string{"snr"}},
	} {
		cfg, err := processURLCfg(c.url, 0)
		require.NoError(t, err, c.url)
		assert.Equal(t, c.want, cfg.urlOptionNames(), c.url)
	}
}

func TestDailyClients(t *testing.T) {
	d := newDailyClients(prometheus.Labels{"service": "test"})
	now := time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	got := func() map[string]float64 { return gatherMetrics(t, d) }
	const (
		all  = `stream_clients_today{service="test"}`
		sgai = `url_option_clients_today{option="sgai",service="test"}`
		none = `url_option_clients_today{option="none",service="test"}`
	)
	assert.Equal(t, map[string]float64{all: 0}, got())

	d.add("192.0.2.1", []string{"sgai"})
	d.add("192.0.2.1", []string{"sgai"})
	d.add("192.0.2.1", []string{"none"})
	d.add("2001:db8::1", []string{"sgai"})
	assert.Equal(t, map[string]float64{all: 2, sgai: 2, none: 1}, got())

	// The day is in UTC, whatever the time zone of the clock is.
	now = time.Date(2026, 12, 29, 0, 59, 59, 0, time.FixedZone("CET", 3600))
	assert.Equal(t, map[string]float64{all: 2, sgai: 2, none: 1}, got())
	now = now.Add(time.Second)
	assert.Equal(t, map[string]float64{all: 0}, got(), "0 from midnight, without any request")
	d.add("192.0.2.1", []string{"none"})
	assert.Equal(t, map[string]float64{all: 1, none: 1}, got())

	d.maxEntries = 5
	for i := range 10 {
		d.add("198.51.100."+strconv.Itoa(i), []string{"none"})
	}
	assert.Equal(t, 5, d.entries, "limited")
}

// gatherMetrics returns the values of the metrics of c by name and labels.
func gatherMetrics(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	require.NoError(t, reg.Register(c))
	families, err := reg.Gather()
	require.NoError(t, err)
	values := make(map[string]float64)
	for _, f := range families {
		for _, m := range f.GetMetric() {
			labels := make([]string, 0, len(m.GetLabel()))
			for _, l := range m.GetLabel() {
				labels = append(labels, l.GetName()+`="`+l.GetValue()+`"`)
			}
			values[f.GetName()+"{"+strings.Join(labels, ",")+"}"] = m.GetGauge().GetValue()
		}
	}
	return values
}

// TestUsageMetrics checks the usage metrics that /metrics has after requests to a server.
func TestUsageMetrics(t *testing.T) {
	demoDir := t.TempDir()
	for _, name := range []string{"index.html", "sgai-demo.js"} {
		require.NoError(t, os.WriteFile(path.Join(demoDir, name), []byte("x"), 0o644))
	}
	require.NoError(t, logging.InitSlog("ERROR", logging.LogDiscard))
	cfg, err := LoadConfig([]string{"livesim2", "--vodroot", "testdata/assets",
		"--sgaidemodir", demoDir, "--maxrequests", "4"}, ".")
	require.NoError(t, err)
	server, err := SetupServer(t.Context(), cfg)
	require.NoError(t, err)

	// The metrics are shared with the other tests: start without clients, on a day that does not end.
	clients := prometheusMW.usage.clients
	setClock := func(now func() time.Time) {
		clients.mu.Lock()
		defer clients.mu.Unlock()
		clients.now, clients.all = now, nil
	}
	oldNow := clients.now
	setClock(func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) })
	t.Cleanup(func() { setClock(oldNow) })

	get := func(url, client string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.RemoteAddr = client + ":1234"
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		rr := httptest.NewRecorder()
		server.Router.ServeHTTP(rr, req)
		return rr
	}
	metrics := func() map[string]float64 {
		values := make(map[string]float64)
		for line := range strings.Lines(get("/metrics", "192.0.2.9").Body.String()) {
			name, value, ok := strings.Cut(strings.TrimSpace(line), "} ")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			v, err := strconv.ParseFloat(value, 64)
			require.NoError(t, err, line)
			values[strings.Replace(name, `,service="livesim2"`, "", 1)+"}"] = v
		}
		return values
	}
	before := metrics()

	const a, b = "192.0.2.1", "192.0.2.2"
	for _, c := range []struct {
		url, client string
		status      int
	}{
		{"/livesim2/chunkdur_0.5/ato_1.5/testpic_2s/Manifest.mpd?nowMS=100000", a, 200},
		{"/livesim2/chunkdur_0.5/ato_1.5/testpic_2s/V300/40.m4s?nowMS=100000", a, 200},
		{"/livesim2/testpic_2s/Manifest.mpd?nowMS=100000", a, 200},
		{"/livesim2/segtimeline_1/patch_60/testpic_2s/Manifest.mpd?nowMS=100000", b, 200},
		{"/patch/livesim2/segtimeline_1/patch_60/testpic_2s/Manifest.mpp?publishTime=1970-01-01T00:01:36Z&nowMS=100000", b, 200},
		{"/livesim2/testpic_2s/V300/1000.m4s?nowMS=100000", b, 425},          // too early
		{"/livesim2/periods_0/testpic_2s/Manifest.mpd?nowMS=100000", b, 400}, // bad value
		{"/livesim2/nooption_1/testpic_2s/Manifest.mpd?nowMS=100000", b, 404},
		{"/livesim2/ltgt_2500/testpic_2s/Manifest.mpd?nowMS=100000", b, 429}, // fifth request with maxrequests 4
		{"/sgai/demo/", a, 200},
		{"/sgai/demo/sgai-demo.js", a, 200},
		{"/sgai/demo", a, 302},
		{"/c2pa/demo/", a, 405}, // not enabled
		{"/steering/session_status", a, 200},
	} {
		assert.Equal(t, c.status, get(c.url, c.client).Code, c.url)
	}
	modified := get("/sgai/demo/", a).Header().Get("Last-Modified")
	assert.Equal(t, http.StatusNotModified, get("/sgai/demo/", b, "If-Modified-Since", modified).Code)

	after := metrics()
	got := make(map[string]float64)
	for name, value := range after {
		if value == before[name] {
			continue
		}
		for _, prefix := range []string{urlOptionReqsName, urlOptionClientsName, streamClientsName, pageViewsName} {
			if strings.HasPrefix(name, prefix) {
				got[name] = value - before[name]
			}
		}
	}
	assert.Equal(t, map[string]float64{
		`url_option_requests_total{option="ato",type="mpd"}`:           1,
		`url_option_requests_total{option="ato",type="segment"}`:       1,
		`url_option_requests_total{option="chunkdur",type="mpd"}`:      1,
		`url_option_requests_total{option="chunkdur",type="segment"}`:  1,
		`url_option_requests_total{option="none",type="mpd"}`:          1,
		`url_option_requests_total{option="patch",type="mpd"}`:         1,
		`url_option_requests_total{option="patch",type="other"}`:       1,
		`url_option_requests_total{option="segtimeline",type="mpd"}`:   1,
		`url_option_requests_total{option="segtimeline",type="other"}`: 1,
		`url_option_clients_today{option="ato"}`:                       1,
		`url_option_clients_today{option="chunkdur"}`:                  1,
		`url_option_clients_today{option="none"}`:                      1,
		`url_option_clients_today{option="patch"}`:                     1,
		`url_option_clients_today{option="segtimeline"}`:               1,
		`stream_clients_today{service="livesim2"}`:                     2,
		`page_views_total{page="/sgai/demo/"}`:                         3,
		`page_views_total{page="/steering/session_status"}`:            1,
	}, got)
	assert.Contains(t, after, `page_views_total{page="/c2pa/demo/"}`, "pages start at 0")
	for name := range after {
		assert.NotContains(t, name, "192.0.2.")
	}
}
