// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
)

// postLogLevel posts a new log level to h and returns the status code.
func postLogLevel(h http.Handler, level string) int {
	const boundary = "ZZZ"
	body := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"level\"\r\n\r\n" + level +
		"\r\n--" + boundary + "--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/loglevel", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code
}

// TestAdminEndpoints checks that profiling and the log level are only served by AdminHandler, and
// not by the public router.
func TestAdminEndpoints(t *testing.T) {
	require.NoError(t, logging.InitSlog("INFO", logging.LogDiscard))
	cfg, err := LoadConfig([]string{"livesim2", "--vodroot", "testdata/assets/testpic_2s",
		"--adminaddr", "localhost:8889"}, ".")
	require.NoError(t, err)
	assert.Equal(t, "localhost:8889", cfg.AdminAddr)
	server, err := SetupServer(t.Context(), cfg)
	require.NoError(t, err)

	admin := AdminHandler()
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/heap", "/debug/vars", "/loglevel"} {
		rr := httptest.NewRecorder()
		admin.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusOK, rr.Code, "admin %s", path)

		rr = httptest.NewRecorder()
		server.Router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		assert.GreaterOrEqual(t, rr.Code, 400, "public %s", path)
	}

	assert.GreaterOrEqual(t, postLogLevel(server.Router, "ERROR"), 400)
	assert.Equal(t, "INFO", logging.LogLevel(), "the public router does not set the level")
	assert.Equal(t, http.StatusOK, postLogLevel(admin, "ERROR"))
	assert.Equal(t, "ERROR", logging.LogLevel())
}

// TestAdminAddrInvalid checks that an adminaddr that is not host:port is refused.
func TestAdminAddrInvalid(t *testing.T) {
	for _, addr := range []string{"8889", "localhost"} {
		_, err := LoadConfig([]string{"livesim2", "--adminaddr", addr}, t.TempDir())
		assert.ErrorContains(t, err, "adminaddr", addr)
	}
}

// TestConfigHidesC2PASeed checks that /config tells if a C2PA seed is set, but not its value.
func TestConfigHidesC2PASeed(t *testing.T) {
	const seed = "not-for-publication"
	for _, c := range []struct{ seed, want string }{{"", ""}, {seed, "(hidden)"}} {
		s := Server{Cfg: &ServerConfig{C2PA: true, C2PASeed: c.seed, Host: "https://example.com"}}
		rr := httptest.NewRecorder()
		s.configHandlerFunc(rr, httptest.NewRequest(http.MethodGet, "/config", nil))
		require.Equal(t, http.StatusOK, rr.Code)
		assert.NotContains(t, rr.Body.String(), seed)
		var got ServerConfig
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
		assert.Equal(t, c.want, got.C2PASeed)
		assert.Equal(t, "https://example.com", got.Host)
		assert.Equal(t, c.seed, s.Cfg.C2PASeed, "the configuration in use is unchanged")
	}
}
