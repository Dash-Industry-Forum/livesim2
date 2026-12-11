// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"io/fs"
	"net/http"
	"strconv"

	"github.com/Dash-Industry-Forum/livesim2/internal"
)

type welcomeInfo struct {
	Host     string
	Version  string
	SgaiDemo bool // the server serves the SGAI demo page (--sgaidemodir)
	C2PADemo bool // the server serves the C2PA demo page (--c2pademodir)
}

// indexHandlerFunc handles access to /.
func (s *Server) indexHandlerFunc(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	wi := welcomeInfo{Host: fullHost(s.Cfg.Host, r), Version: internal.Version(), SgaiDemo: s.Cfg.SgaiDemoDir != "",
		C2PADemo: s.Cfg.C2PADemoDir != ""}
	if err := welcomePage(wi).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// favIconFunc returns the DASH-IF favicon.
func (s *Server) favIconFunc(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	b, err := fs.ReadFile(content, "static/favicon.ico")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = w.Write(b)
}

// optionsHandlerFunc provides the allowed methods.
func (s *Server) optionsHandlerFunc(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "OPTIONS, GET, HEAD, POST")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) versionHandlerFunc(w http.ResponseWriter, r *http.Request) {
	s.jsonResponse(w, struct{ Version string }{Version: internal.Version()}, http.StatusOK)
}
