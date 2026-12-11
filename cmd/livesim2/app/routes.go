// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/go-chi/chi/v5/middleware"
)

// redirect returns an HTTP redirect with "from" replaced by "to" in URL.
func redirect(from, to string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, from, to, 1)
		http.Redirect(w, r, r.URL.String(), http.StatusFound)
	}
}

// createReversePlayerProxy returns a handler that proxies request to an external player.
// prefix is the part that should be dropped, e.g. /player while playURL is a full player URL.
// The playURL host and scheme will replace the prefix in the uplink request.
func createReversePlayerProxy(prefix, playerURL string) http.Handler {
	url, _ := url.Parse(playerURL)

	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Path = strings.Replace(pr.In.URL.Path, prefix, "", 1)
			pr.Out.URL.Scheme = url.Scheme
			pr.Out.URL.Host = url.Host
			pr.Out.Host = url.Host
			pr.SetXForwarded() // Director got X-Forwarded-For added automatically, Rewrite does not
		},
	}
}

// Routes defines dispatches for all routes.
func (s *Server) Routes(ctx context.Context) error {
	for _, route := range logging.LogRoutes {
		s.Router.MethodFunc(route.Method, route.Path, route.Handler)
	}
	s.Router.Mount("/debug", middleware.Profiler())
	s.Router.MethodFunc("GET", "/healthz", s.healthzHandlerFunc)
	s.Router.MethodFunc("GET", "/favicon.ico", s.favIconFunc)
	s.Router.MethodFunc("GET", "/config", s.configHandlerFunc)
	s.Router.MethodFunc("GET", "/version", s.versionHandlerFunc)
	s.Router.MethodFunc("GET", "/assets", s.assetsHandlerFunc)
	s.Router.MethodFunc("GET", "/vod", s.assetsHandlerFunc)
	s.Router.MethodFunc("GET", "/urlgen/*", s.urlGenHandlerFunc)
	s.Router.MethodFunc("GET", "/urlgen", redirect("/urlgen", "/urlgen/"))
	s.Router.MethodFunc("GET", "/static/*", s.embeddedStaticHandlerFunc)
	s.Router.MethodFunc("HEAD", "/static/*", s.embeddedStaticHandlerFunc)
	s.Router.MethodFunc("GET", "/reqcount", s.reqCountHandlerFunc)
	s.Router.MethodFunc("GET", c2paTestCAPath, s.c2paTestCAHandlerFunc)
	s.Router.MethodFunc("OPTIONS", "/*", s.optionsHandlerFunc)
	s.Router.Handle("/player/*", createReversePlayerProxy("/player", s.Cfg.PlayURL))
	s.Router.MethodFunc("GET", "/patch/*", s.patchHandlerFunc)
	// SGAI (Server-Guided Ad Insertion): ad-decisioning (List MPD) and beacon endpoints.
	// /sgai/ads.mpd is the default; /sgai/ads is kept for existing URLs and ep= settings.
	// HEAD is registered too: shaka sends HEAD to find the MIME type of a URL without a
	// known extension, such as /sgai/ads.
	for _, path := range []string{"/sgai/ads.mpd", "/sgai/ads"} {
		s.Router.MethodFunc("GET", path, s.sgaiAdsHandlerFunc)
		s.Router.MethodFunc("HEAD", path, s.sgaiAdsHandlerFunc)
	}
	if s.Cfg.SgaiDemoDir != "" {
		s.Router.MethodFunc("GET", sgaiDemoPath, redirect(sgaiDemoPath, sgaiDemoPath+"/"))
		s.Router.MethodFunc("GET", sgaiDemoPath+"/*", s.sgaiDemoHandlerFunc)
		s.Router.MethodFunc("HEAD", sgaiDemoPath+"/*", s.sgaiDemoHandlerFunc)
	}
	// Beacons may arrive as GET or POST (shaka fires tracking beacons as POST).
	s.Router.MethodFunc("GET", "/sgai/beacon/*", s.sgaiBeaconHandlerFunc)
	s.Router.MethodFunc("POST", "/sgai/beacon/*", s.sgaiBeaconHandlerFunc)
	// SVTA2053 $remote.tracking resolution (svta_...;remote=1, sgai_...;svta=remote).
	s.Router.MethodFunc("GET", svtaRemoteTrackingPath+"*", s.svtaRemoteTrackingHandlerFunc)
	// Live HTML view of per-session ad decisions and beacons (polls the /api/sgai/sessions API).
	s.Router.MethodFunc("GET", "/sgai/session_status", s.sgaiSessionStatusHandlerFunc)
	// Content Steering: live HTML view (specific path, registered before the wildcard) and the
	// steering-manifest endpoint referenced by the MPD's <ContentSteering> element.
	s.Router.MethodFunc("GET", "/steering/session_status", s.steeringSessionStatusHandlerFunc)
	s.Router.MethodFunc("GET", "/steering/*", s.steeringManifestHandlerFunc)
	s.Router.MethodFunc("GET", "/", s.indexHandlerFunc)
	s.Router.MethodFunc("POST", "/*", s.laURLHandlerFunc)
	// LiveRouter is mounted at /livesim2
	s.LiveRouter.MethodFunc("GET", "/*", s.livesimHandlerFunc)
	s.LiveRouter.MethodFunc("HEAD", "/*", s.livesimHandlerFunc)
	s.LiveRouter.MethodFunc("POST", "/*", s.laURLHandlerFunc)
	s.LiveRouter.MethodFunc("OPTIONS", "/*", s.optionsHandlerFunc)
	// VodRouter is mounted at /vod
	s.VodRouter.MethodFunc("GET", "/*", s.vodHandlerFunc)
	s.VodRouter.MethodFunc("HEAD", "/*", s.vodHandlerFunc)
	s.VodRouter.MethodFunc("OPTIONS", "/*", s.optionsHandlerFunc)
	// Redirect /livesim to /livesim2 and /livesim-chunked for backwards compatibility
	s.Router.MethodFunc("GET", "/livesim/*", redirect("/livesim", "/livesim2"))
	s.Router.MethodFunc("GET", "/livesim-chunked/*", redirect("/livesim-chunked", "/livesim2"))
	// Redirect /dash/vod to /vod for backwards compatibility
	s.Router.MethodFunc("GET", "/dash/vod/*", redirect("/dash/vod", "/vod"))
	s.Router.MethodFunc("HEAD", "/dash/vod/*", redirect("/dash/vod", "/vod"))

	return nil
}
