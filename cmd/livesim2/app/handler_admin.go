// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
)

// AdminHandler returns the handler of the endpoints that only the operator should reach: profiling
// (/debug/pprof) and reading and setting the log level (/loglevel). They have no access control, so
// serve it at an address that is not public (the adminaddr option), never on Server.Router.
func AdminHandler() http.Handler {
	r := chi.NewRouter()
	r.Mount("/debug", middleware.Profiler())
	for _, route := range logging.LogRoutes {
		r.MethodFunc(route.Method, route.Path, route.Handler)
	}
	return r
}
