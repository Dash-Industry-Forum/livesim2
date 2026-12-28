// Copyright 2023, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.

package app

import (
	"fmt"
	"net"
	"os"
	"path"
	"strings"

	"github.com/knadh/koanf"
	"github.com/knadh/koanf/parsers/json"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/providers/structs"

	"github.com/Dash-Industry-Forum/livesim2/pkg/drm"
	"github.com/Dash-Industry-Forum/livesim2/pkg/logging"
	"github.com/spf13/pflag"
)

const (
	defaultReqIntervalS             = 24 * 3600
	defaultAvailabilityStartTimeS   = 0
	defaultAvailabilityTimeComplete = true
	defaultSSRFlag                  = false
	defaultTimeShiftBufferDepthS    = 60
	defaultStartNr                  = uint32(0)
	timeShiftBufferDepthMarginS     = 10
	defaultTimeSubsDurMS            = 900
	defaultLatencyTargetMS          = uint32(3500)
	//nolint:lll
	defaultPlayURL = "https://reference.dashif.org/dash.js/nightly/samples/dash-if-reference-player/index.html?mpd=%s&autoLoad=true&muted=true"
)

type ServerConfig struct {
	LogFormat   string `json:"logformat"`
	LogLevel    string `json:"loglevel"`
	ReqLimitLog string `json:"reqlimitlog"`
	ReqLimitInt int    `json:"reqlimitint"` // in seconds
	Port        int    `json:"port"`
	// AdminAddr is the address (host:port) where AdminHandler is served over plain HTTP, such as
	// localhost:8889. Empty means that it is not served.
	AdminAddr   string `json:"adminaddr"`
	LiveWindowS int    `json:"livewindowS"`
	TimeoutS    int    `json:"timeoutS"`
	MaxRequests int    `json:"maxrequests"`
	// WhiteListBlocks is a comma-separated list of CIDR blocks that are not rate limited
	WhiteListBlocks string `json:"whitelistblocks"`
	VodRoot         string `json:"vodroot"`
	// RepDataRoot is the root directory for representation metadata
	RepDataRoot string `json:"repdataroot"`
	// WriteRepData is true if representation metadata should be written (will override existing metadata)
	WriteRepData bool `json:"writerepdata"`
	// WriteMissingRepData is true if representation metadata should be written only when missing
	WriteMissingRepData bool `json:"writemissingrepdata"`
	// Domains is a comma-separated list of domains for Let's Encrypt
	Domains string `json:"domains"`
	// CertPath is a path to a valid TLS certificate
	CertPath string `json:"-"`
	// KeyPath is a path to a valid private TLS key
	KeyPath string `json:"-"`
	// If Host is set, it will be used instead of autodetected value scheme://host.
	Host string `json:"host"`
	// PlayURL is a URL template to play asset including player and pattern %s to be replaced by MPD URL
	// For autoplay, start the player muted.
	PlayURL    string         `json:"playurl"`
	DrmCfgFile string         `json:"drmcfgfile"`
	DrmCfg     *drm.DrmConfig `json:"drmcfg"`
	// C2PA enables the experimental c2pa_vsi and c2pa_seg URL options. Off by default, since it
	// signs every clear audio and video init segment at startup.
	C2PA bool `json:"c2pa"`
	// C2PACertPath and C2PAKeyPath are PEM files with the certificate chain and private key
	// that sign C2PA manifests: the init segments of c2pa_vsi, and the segments of c2pa_seg
	// with the key's algorithm. If both are empty, livesim2 creates test certificates at
	// startup.
	C2PACertPath string `json:"c2pacert"`
	C2PAKeyPath  string `json:"c2pakey"`
	// C2PASeed is the secret that c2pa_seg derives its manifest IDs from. If empty, livesim2
	// draws a random one at startup, so the IDs change when it restarts.
	C2PASeed string `json:"c2paseed"`
	// SgaiDemoDir is a directory with the SGAI demo page (index.html), served at /sgai/demo/.
	// Empty means no demo page. The files are served from disk, not embedded.
	SgaiDemoDir string `json:"sgaidemodir"`
	// C2PADemoDir is a directory with the C2PA demo page (index.html), served at /c2pa/demo/.
	// It needs C2PA. Empty means no demo page. The files are served from disk, not embedded.
	C2PADemoDir string `json:"c2pademodir"`
}

var DefaultConfig = ServerConfig{
	LogFormat:   "text",
	LogLevel:    "INFO",
	Port:        8888,
	LiveWindowS: 300,
	TimeoutS:    60,
	MaxRequests: 0,
	ReqLimitInt: defaultReqIntervalS,
	VodRoot:     "./vod",
	// MetaRoot + means follow VodRoot, _ means no metadata
	RepDataRoot:         "+",
	WriteRepData:        false,
	WriteMissingRepData: false,
	PlayURL:             defaultPlayURL,
	WhiteListBlocks:     "",
}

type Config struct {
	Konf      *koanf.Koanf
	ServerCfg ServerConfig
}

// LoadConfig loads defaults, config file, command line, and finally applies environment variables
//
// VodRoot is set to cwd/root by default.
func LoadConfig(args []string, cwd string) (*ServerConfig, error) {
	// First set default values
	k := koanf.New(".")
	defaults := DefaultConfig
	err := k.Load(structs.Provider(defaults, "json"), nil)
	if err != nil {
		return nil, err
	}

	f := pflag.NewFlagSet("livesim2", pflag.ContinueOnError)
	f.Usage = func() {
		parts := strings.Split(args[0], "/")
		name := parts[len(parts)-1]
		fmt.Fprintf(os.Stderr, "Run as %s [options]:\n", name)
		f.PrintDefaults()

	}
	// Path to one or more config files to load into koanf along with some config params.
	cfgFile := f.String("cfg", "", "path to a JSON config file")
	f.Int("port", k.Int("port"), "HTTP port")
	f.String("adminaddr", k.String("adminaddr"),
		"address (e.g. localhost:8889) that serves /debug/pprof and /loglevel over plain HTTP, without access control. "+
			"Empty: not served")
	lf := strings.Join(logging.LogFormats, ", ")
	f.String("logformat", k.String("logformat"), fmt.Sprintf("log format [%s]", lf))
	ll := strings.Join(logging.LogLevels, ", ")
	f.String("loglevel", k.String("loglevel"), fmt.Sprintf("log level [%s]", ll))
	f.Int("livewindow", k.Int("livewindowS"), "default live window (seconds)")
	f.String("vodroot", k.String("vodroot"), "VoD root directory")
	f.String("repdataroot", k.String("repdataroot"), `Representation metadata root directory. "+" copies vodroot value. "-" disables usage.`)
	f.Bool("writerepdata", k.Bool("writerepdata"), "(Re)generate and overwrite all representation metadata")
	f.Bool("writemissingrepdata", k.Bool("writemissingrepdata"), "Write representation metadata only if missing or outdated")
	f.String("whitelistblocks", k.String("whitelistblocks"), "comma-separated list of CIDR blocks that are not rate limited")
	f.Int("timeoutS", k.Int("timeoutS"), "timeout for all requests (seconds)")
	f.Int("maxrequests", k.Int("maxrequests"), "max nr of request per IP address per 24 hours")
	f.String("reqlimitlog", k.String("reqlimitlog"), "path to request limit log file (only written if maxrequests > 0)")
	f.Int("reqlimitint", k.Int("reqlimitint"), "interval for request limit i seconds (only used if maxrequests > 0)")
	f.String("domains", k.String("domains"), "One or more DNS domains (comma-separated) for auto certificate from Let's Encrypt")
	f.String("certpath", k.String("certpath"), "path to TLS certificate file (for HTTPS). Use domains instead if possible")
	f.String("keypath", k.String("keypath"), "path to TLS private key file (for HTTPS). Use domains instead if possible.")
	f.String("host", k.String("host"),
		"full scheme://host used in MPD Location/BaseURL. "+
			"If empty, auto-detected from the request (honors X-Forwarded-Proto)")
	f.String("playurl", k.String("playurl"), "URL template to play mpd. %s will be replaced by MPD URL")
	f.String("drmcfgfile", k.String("drmcfgfile"), "DRM config file path")
	f.Bool("c2pa", k.Bool("c2pa"),
		"Experimental: enable C2PA live media signing (the c2pa_vsi and c2pa_seg URL options). "+
			"Signs every clear audio and video init segment at startup")
	f.String("c2pacert", k.String("c2pacert"),
		"C2PA claim-signing certificate chain (PEM), with --c2pa. Default: a generated test certificate")
	f.String("c2pakey", k.String("c2pakey"), "C2PA claim-signing private key (PEM), with --c2pa")
	f.String("c2paseed", k.String("c2paseed"),
		"C2PA secret for the manifest IDs of c2pa_seg, with --c2pa. Default: random at startup")
	f.String("sgaidemodir", k.String("sgaidemodir"),
		"directory with the SGAI demo page (e.g. web/sgai-demo), served at /sgai/demo/. Empty: no demo page")
	f.String("c2pademodir", k.String("c2pademodir"),
		"directory with the C2PA demo page (e.g. web/c2pa-demo), served at /c2pa/demo/, with --c2pa. "+
			"Empty: no demo page")

	if err := f.Parse(args[1:]); err != nil {
		return nil, fmt.Errorf("command line parse: %w", err)
	}

	// Load the config files provided in the commandline.
	if *cfgFile != "" {
		cf := file.Provider(*cfgFile)
		if err := k.Load(cf, json.Parser()); err != nil {
			return nil, fmt.Errorf("load config file: %w", err)
		}
	}

	// Possibly override config file with commandline parameters
	if err := k.Load(posflag.Provider(f, ".", k), nil); err != nil {
		return nil, fmt.Errorf("parsing cli: %v", err)
	}

	// Overload with environment variables
	err = k.Load(env.Provider("LIVESIM_", ".", func(s string) string {
		return strings.ReplaceAll(strings.ToLower(
			strings.TrimPrefix(s, "LIVESIM_")), "_", ".")
	}), nil)
	if err != nil {
		return nil, err
	}

	err = checkTLSParams(k)
	if err != nil {
		return nil, err
	}
	if addr := k.String("adminaddr"); addr != "" {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return nil, fmt.Errorf("adminaddr: %w", err)
		}
	}
	if !k.Bool("c2pa") && (k.String("c2pacert") != "" || k.String("c2pakey") != "") {
		return nil, fmt.Errorf("c2pacert and c2pakey need the c2pa option")
	}
	if !k.Bool("c2pa") && k.String("c2paseed") != "" {
		return nil, fmt.Errorf("c2paseed needs the c2pa option")
	}
	if !k.Bool("c2pa") && k.String("c2pademodir") != "" {
		return nil, fmt.Errorf("c2pademodir needs the c2pa option")
	}

	// Make vodPath absolute in case it is not already
	vodRoot, err := makeAbsolutePath(k, "vodroot", cwd)
	if err != nil {
		return nil, fmt.Errorf("make vodroot absolute: %w", err)
	}
	// Update repDataRoot to consistent value including absolute path
	repDataRoot := k.String("repdataroot")
	switch repDataRoot {
	case "+":
		// Copy repdataroot value from vodroot
		repDataRoot = vodRoot
		err = k.Load(confmap.Provider(map[string]any{
			"repdataroot": repDataRoot,
		}, "."), nil)
		if err != nil {
			return nil, err
		}
	case "-":
		// Set repdataroot to empty string, and disable writerepdata
		repDataRoot = ""
		err = k.Load(confmap.Provider(map[string]any{
			"repdataroot": "",
		}, "."), nil)
		if err != nil {
			return nil, err
		}
		err = k.Load(confmap.Provider(map[string]any{
			"writerepdata": false,
		}, "."), nil)
		if err != nil {
			return nil, err
		}
	}
	if repDataRoot != "" && !path.IsAbs(repDataRoot) {
		repDataRoot = path.Join(cwd, repDataRoot)
		err = k.Load(confmap.Provider(map[string]any{
			"repdataroot": repDataRoot,
		}, "."), nil)
		if err != nil {
			return nil, err
		}
	}

	if k.String("domains") != "" {
		err = k.Load(confmap.Provider(map[string]any{
			"port": 443,
		}, "."), nil)
		if err != nil {
			return nil, err
		}
	}

	// Make drmconfig absolute in case it is not already
	_, err = makeAbsolutePath(k, "drmconfig", cwd)
	if err != nil {
		return nil, fmt.Errorf("make drmconfig absolute: %w", err)
	}

	sgaiDemoDir, err := makeAbsolutePath(k, "sgaidemodir", cwd)
	if err != nil {
		return nil, fmt.Errorf("make sgaidemodir absolute: %w", err)
	}
	if sgaiDemoDir != "" {
		if _, err := os.Stat(path.Join(sgaiDemoDir, "index.html")); err != nil {
			return nil, fmt.Errorf("sgaidemodir: %w", err)
		}
	}
	c2paDemoDir, err := makeAbsolutePath(k, "c2pademodir", cwd)
	if err != nil {
		return nil, fmt.Errorf("make c2pademodir absolute: %w", err)
	}
	if c2paDemoDir != "" {
		if _, err := os.Stat(path.Join(c2paDemoDir, "index.html")); err != nil {
			return nil, fmt.Errorf("c2pademodir: %w", err)
		}
	}

	// Unmarshal into cfg
	var cfg ServerConfig
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func makeAbsolutePath(k *koanf.Koanf, key, cwd string) (string, error) {
	absPath := k.String(key)
	if absPath != "" && !path.IsAbs(absPath) {
		absPath = path.Join(cwd, absPath)
		err := k.Load(confmap.Provider(map[string]any{
			key: absPath,
		}, "."), nil)
		if err != nil {
			return "", err
		}
	}
	return absPath, nil
}

func checkTLSParams(k *koanf.Koanf) error {
	domains := k.String("domains")
	certPath := k.String("certpath")
	keyPath := k.String("keypath")
	switch {
	case domains != "":
		if certPath != "" || keyPath != "" {
			return fmt.Errorf("cannot use certpath and keypath together with Let's Encrypt domains")
		}
		return nil
	case certPath == "" && keyPath == "":
		return nil // HTTP
	case certPath != "" && keyPath != "":
		return nil // HTTPS
	default:
		return fmt.Errorf("certpath and keypath must both be empty or set")
	}
}
