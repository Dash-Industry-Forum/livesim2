// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"context"
	"hash/maphash"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Usage metrics: which URL options, how many clients, and which pages are used. They are public
// (/metrics), so they only have totals, and labels from sets that a client cannot extend.

const (
	urlOptionReqsName    = "url_option_requests_total"
	urlOptionClientsName = "url_option_clients_today"
	streamClientsName    = "stream_clients_today"
	pageViewsName        = "page_views_total"

	// noURLOption is the option label of streams without any URL option.
	noURLOption = "none"
	// maxDailyClientEntries limits the memory of dailyClients, about 20 bytes per entry. Clients
	// can send any X-Forwarded-For value, and each one counts as a client.
	maxDailyClientEntries = 500_000
)

// usagePages are the pages that page_views_total counts.
var usagePages = []string{
	"/", "/api/docs", "/assets", "/urlgen/", "/vod",
	sgaiDemoPath + "/", c2paDemoPath + "/",
	"/sgai/session_status", "/steering/session_status",
}

// requestUsage is what a handler reports to the Prometheus middleware about a request.
type requestUsage struct {
	urlOptions []string // of a stream request, nil for other requests
}

type requestUsageKey struct{}

// withRequestUsage returns r with a requestUsage in its context, for the handler to fill in.
func withRequestUsage(r *http.Request) (*http.Request, *requestUsage) {
	u := &requestUsage{}
	return r.WithContext(context.WithValue(r.Context(), requestUsageKey{}, u)), u
}

// reportURLOptions reports the URL options of a stream request.
func reportURLOptions(r *http.Request, cfg *ResponseConfig) {
	if u, ok := r.Context().Value(requestUsageKey{}).(*requestUsage); ok {
		u.urlOptions = cfg.urlOptionNames()
	}
}

// urlOptionNames returns the names of the options in the URL, each once and without its value, or
// noURLOption if there are none. The C2PA methods are separate options, c2pa_vsi and c2pa_seg.
func (c *ResponseConfig) urlOptionNames() []string {
	const firstOption = 2 // after "" and "livesim2"
	var names []string
	for i := firstOption; i < c.URLContentIdx; i++ {
		name, _, _ := strings.Cut(c.URLParts[i], "_")
		if name == "c2pa" {
			name = c.URLParts[i]
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return []string{noURLOption}
	}
	return names
}

// usageMetrics are the usage metrics of the server.
type usageMetrics struct {
	urlOptionReqs *prometheus.CounterVec
	pageViews     *prometheus.CounterVec
	clients       *dailyClients
}

func newUsageMetrics(serviceName string) *usageMetrics {
	labels := prometheus.Labels{"service": serviceName}
	m := usageMetrics{
		urlOptionReqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: urlOptionReqsName,
			Help: "Number of successful stream requests by URL option (" + noURLOption + " if the URL has no option)." +
				" A request counts once for each of its options.",
			ConstLabels: labels,
		}, []string{"option", "type"}),
		pageViews: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        pageViewsName,
			Help:        "Number of times a page was loaded.",
			ConstLabels: labels,
		}, []string{"page"}),
		clients: newDailyClients(labels),
	}
	for _, page := range usagePages {
		m.pageViews.WithLabelValues(page) // Start at 0, so that increase() includes the first view.
	}
	prometheus.MustRegister(m.urlOptionReqs, m.pageViews, m.clients)
	return &m
}

// record counts a finished request. path is the path as requested, since handlers may change the
// one in r, and reqType is its type as returned by requestType.
func (m *usageMetrics) record(r *http.Request, path, reqType string, status int, u *requestUsage) {
	if status >= http.StatusBadRequest {
		return
	}
	if u.urlOptions != nil {
		for _, option := range u.urlOptions {
			m.urlOptionReqs.WithLabelValues(option, reqType).Inc()
		}
		if ip, err := ipFromRequest(r); err == nil {
			m.clients.add(ip, u.urlOptions)
		}
		return
	}
	// A browser that has the page gets 304 when it loads it again.
	if r.Method == http.MethodGet && (status == http.StatusOK || status == http.StatusNotModified) &&
		slices.Contains(usagePages, path) {
		m.pageViews.WithLabelValues(path).Inc()
	}
}

// dailyClients counts the client addresses that have got a stream since midnight UTC, in total and
// by URL option. It is a prometheus.Collector, so that the counts are 0 from midnight and not from
// the first request after it.
//
// It does not keep the addresses, only hashes with a seed that is random for each day.
type dailyClients struct {
	mu         sync.Mutex
	now        func() time.Time
	maxEntries int
	allDesc    *prometheus.Desc
	optionDesc *prometheus.Desc

	day      time.Time
	seed     maphash.Seed
	entries  int
	all      map[uint64]struct{}
	byOption map[string]map[uint64]struct{}
}

func newDailyClients(labels prometheus.Labels) *dailyClients {
	return &dailyClients{
		now:        time.Now,
		maxEntries: maxDailyClientEntries,
		allDesc: prometheus.NewDesc(streamClientsName,
			"Number of client addresses that have got a stream since midnight UTC.", nil, labels),
		optionDesc: prometheus.NewDesc(urlOptionClientsName,
			"Number of client addresses that have got a stream with a URL option since midnight UTC.",
			[]string{"option"}, labels),
	}
}

// add counts the client at address ip for each of options.
func (d *dailyClients) add(ip string, options []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.startDay()
	client := maphash.String(d.seed, ip)
	d.addTo(d.all, client)
	for _, option := range options {
		clients, ok := d.byOption[option]
		if !ok {
			clients = make(map[uint64]struct{})
			d.byOption[option] = clients
		}
		d.addTo(clients, client)
	}
}

// addTo adds client to clients, unless the limit is reached. The caller must hold mu.
func (d *dailyClients) addTo(clients map[uint64]struct{}, client uint64) {
	if _, ok := clients[client]; ok || d.entries >= d.maxEntries {
		return
	}
	clients[client] = struct{}{}
	d.entries++
}

// startDay forgets all clients if a new day has started. The caller must hold mu.
func (d *dailyClients) startDay() {
	const day = 24 * time.Hour
	today := d.now().UTC().Truncate(day)
	if d.all != nil && today.Equal(d.day) {
		return
	}
	d.day = today
	d.seed = maphash.MakeSeed()
	d.entries = 0
	d.all = make(map[uint64]struct{})
	d.byOption = make(map[string]map[uint64]struct{})
}

// Describe implements prometheus.Collector.
func (d *dailyClients) Describe(ch chan<- *prometheus.Desc) {
	ch <- d.allDesc
	ch <- d.optionDesc
}

// Collect implements prometheus.Collector.
func (d *dailyClients) Collect(ch chan<- prometheus.Metric) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.startDay()
	ch <- prometheus.MustNewConstMetric(d.allDesc, prometheus.GaugeValue, float64(len(d.all)))
	for option, clients := range d.byOption {
		ch <- prometheus.MustNewConstMetric(d.optionDesc, prometheus.GaugeValue, float64(len(clients)), option)
	}
}
