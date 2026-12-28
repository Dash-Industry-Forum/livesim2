// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"encoding/json"
	"net/http"
)

// configHandlerFunc returns the global config parameters. It is public, so it only tells that a
// C2PA seed is set, not its value.
func (s *Server) configHandlerFunc(w http.ResponseWriter, r *http.Request) {
	cfg := *s.Cfg
	if cfg.C2PASeed != "" {
		cfg.C2PASeed = "(hidden)"
	}
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
