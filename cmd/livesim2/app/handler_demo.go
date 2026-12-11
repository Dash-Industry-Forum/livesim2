// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"net/http"
)

const (
	// sgaiDemoPath is where the SGAI demo page (the --sgaidemodir directory) is served.
	sgaiDemoPath = "/sgai/demo"
	// c2paDemoPath is where the C2PA demo page (the --c2pademodir directory) is served.
	c2paDemoPath = "/c2pa/demo"
)

// demoDirHandlerFunc serves the files of a demo directory at prefix. They are served from
// disk, not embedded, so the page can be changed without a new build. Cache-Control no-cache
// makes browsers revalidate on every load, so a changed page shows up on the next reload
// instead of a heuristically cached old copy.
func demoDirHandlerFunc(prefix, dir string) http.HandlerFunc {
	files := http.StripPrefix(prefix, http.FileServer(http.Dir(dir)))
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}
}

// addDemoDir serves the demo directory dir at prefix/, and redirects prefix there.
func (s *Server) addDemoDir(prefix, dir string) {
	files := demoDirHandlerFunc(prefix, dir)
	s.Router.MethodFunc("GET", prefix, redirect(prefix, prefix+"/"))
	s.Router.MethodFunc("GET", prefix+"/*", files)
	s.Router.MethodFunc("HEAD", prefix+"/*", files)
}
