// Package config holds the BFF runtime configuration, populated from flags with
// environment-variable fallbacks.
package config

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBackendAddress is the backend container in the same pod.
	DefaultBackendAddress = "127.0.0.1:9090"
	// DefaultBindAddress keeps the BFF off the pod network: only kube-auth-proxy
	// in the same pod (and the kubelet through it) can reach it in standalone mode.
	DefaultBindAddress = "127.0.0.1"
	// WriteTimeout is the server's write timeout: a response not written by then
	// (for example to a browser that stopped reading) has its connection cut.
	WriteTimeout = 60 * time.Second
	// MaxPersesTimeout keeps the exchange with Perses, with the provider-admin
	// check before it (at most 5 seconds, hub.Config's default), inside
	// WriteTimeout, so the relay can still answer 504.
	MaxPersesTimeout = WriteTimeout - 10*time.Second
	// MaxBackendTimeout keeps a call to the backend, with the provider-admin
	// check before it, inside WriteTimeout likewise, so the Connect relay can
	// still answer 504 for a unary call or a backend that sends no headers. It
	// bounds BackendWriteTimeout too.
	MaxBackendTimeout = WriteTimeout - 10*time.Second
)

// Config is the fully resolved BFF configuration.
type Config struct {
	// BindAddress is the host part of the listen address. Loopback by default.
	BindAddress string
	Port        int
	// CertFile and KeyFile enable TLS when both are set.
	CertFile string
	KeyFile  string

	// Accepted OSAC Keycloak issuer, client, and optional CA bundle.
	OIDCIssuerURL string
	OIDCClientID  string
	OIDCCAFile    string

	// Backend connection.
	BackendAddress    string
	BackendCAFile     string
	BackendServerName string
	BackendTimeout    time.Duration
	// BackendWriteTimeout bounds a call that changes data instead of
	// BackendTimeout: a write procedure on the Connect relay. The backend commits Models and
	// Subscriptions to a Git repository, which can take longer than a read; a
	// write cut while the backend still completes it tells the caller nothing
	// about its outcome.
	BackendWriteTimeout time.Duration

	// GridEndpoint is the consumer-facing inference URL shown to admins.
	GridEndpoint string
	// MapTileURL is the tile server for the fleet map; empty draws a bundled
	// land outline. Its host is the one image source the console's pages allow
	// besides their own origin (MapTileSource).
	MapTileURL string
	// MapTileAttribution is the attribution shown with MapTileURL's tiles;
	// unused when MapTileURL is empty.
	MapTileAttribution string
	// BillingURL is an external billing UI link; empty hides the menu item.
	BillingURL string

	// FakeBackend says the backend runs on fake infrastructure (make dev-fake,
	// the browser tests): the UI says its data is fixtures, and that no login
	// proxy runs, so an ended session is not sent to sign in again.
	FakeBackend bool

	// Perses is the hub's Perses server the Monitoring page reads through
	// /perses/api; an empty URL turns Monitoring off.
	PersesURL        string
	PersesCAFile     string
	PersesServerName string
	PersesInsecure   bool
	PersesTimeout    time.Duration
	// PersesProject is the one Perses project the relay reads (with the global
	// datasources); its dashboard-*-admin objects are the Monitoring tabs. Required
	// with PersesURL (bff/internal/perses says why).
	PersesProject string

	// ModelHardware is the Deploy model wizard's Hardware list, from the JSON in
	// MODEL_HARDWARE; DefaultModelHardware when that is empty.
	ModelHardware []ModelHardware

	LogLevel slog.Level
}

// Parse reads flags from args (without the program name) and environment variables.
func Parse(args []string, lookupEnv func(string) (string, bool)) (Config, error) {
	fs := flag.NewFlagSet("ai-grid-relay", flag.ContinueOnError)
	env := envReader{lookup: lookupEnv}

	var cfg Config
	var logLevel, modelHardware string

	fs.StringVar(&cfg.BindAddress, "bind-address", env.str("BIND_ADDRESS", DefaultBindAddress), "Interface to listen on; 0.0.0.0 for all")
	fs.IntVar(&cfg.Port, "port", env.int("port", "PORT", 8080), "Listen port")
	fs.StringVar(&cfg.CertFile, "cert-file", env.str("CERT_FILE", ""), "TLS certificate file; enables TLS with key-file")
	fs.StringVar(&cfg.KeyFile, "key-file", env.str("KEY_FILE", ""), "TLS private key file")
	fs.StringVar(&cfg.OIDCIssuerURL, "oidc-issuer-url", env.str("OIDC_ISSUER_URL", ""), "Keycloak issuer URL for OSAC access tokens")
	fs.StringVar(&cfg.OIDCClientID, "oidc-client-id", env.str("OIDC_CLIENT_ID", ""), "OSAC UI client ID accepted by the relay")
	fs.StringVar(&cfg.OIDCCAFile, "oidc-ca-file", env.str("OIDC_CA_FILE", ""), "CA bundle for OIDC discovery and JWKS")
	fs.StringVar(&cfg.BackendAddress, "backend-address", env.str("BACKEND_ADDRESS", DefaultBackendAddress), "ai-grid-backend gRPC address")
	fs.StringVar(&cfg.BackendCAFile, "backend-ca-file", env.str("BACKEND_CA_FILE", ""), "CA for TLS to the backend; empty for plaintext")
	fs.StringVar(&cfg.BackendServerName, "backend-server-name", env.str("BACKEND_SERVER_NAME", ""), "Expected TLS server name of the backend")
	fs.DurationVar(&cfg.BackendTimeout, "backend-timeout", env.duration("backend-timeout", "BACKEND_TIMEOUT", 10*time.Second), "Per-RPC timeout towards the backend")
	fs.DurationVar(&cfg.BackendWriteTimeout, "backend-write-timeout", env.duration("backend-write-timeout", "BACKEND_WRITE_TIMEOUT", 30*time.Second), "Per-RPC timeout towards the backend for a write procedure on the Connect relay; at most 50s")
	fs.StringVar(&cfg.GridEndpoint, "grid-endpoint", env.str("GRID_CONSUMER_URL", ""), "Consumer-facing AI grid inference URL")
	fs.StringVar(&cfg.MapTileURL, "map-tile-url", env.str("MAP_TILE_URL", ""), "Tile server URL template for the fleet map; empty draws a bundled land outline")
	fs.StringVar(&cfg.MapTileAttribution, "map-tile-attribution", env.str("MAP_TILE_ATTRIBUTION", ""), "Attribution shown with the map-tile-url tiles")
	fs.StringVar(&cfg.BillingURL, "billing-url", env.str("BILLING_URL", ""), "External billing UI URL")
	fs.BoolVar(&cfg.FakeBackend, "fake-backend", env.boolean("fake-backend", "FAKE_BACKEND", false), "The backend runs on fake infrastructure (make dev-fake): the UI shows a banner, and no login proxy runs")
	fs.StringVar(&cfg.PersesURL, "perses-url", env.str("PERSES_URL", ""), "The hub's Perses server for the Monitoring page; empty turns Monitoring off")
	fs.StringVar(&cfg.PersesCAFile, "perses-ca-file", env.str("PERSES_CA_FILE", ""), "CA for the Perses server's certificate; empty for system roots")
	fs.StringVar(&cfg.PersesServerName, "perses-server-name", env.str("PERSES_SERVER_NAME", ""), "Expected TLS server name of the Perses server (for a port-forward)")
	fs.BoolVar(&cfg.PersesInsecure, "perses-insecure", env.boolean("perses-insecure", "PERSES_INSECURE", false), "Allow plaintext to a non-loopback Perses server (development only)")
	fs.DurationVar(&cfg.PersesTimeout, "perses-timeout", env.duration("perses-timeout", "PERSES_TIMEOUT", 30*time.Second), "Bound on the exchange with the Perses server, from connecting to the last byte of its answer; at most 50s")
	fs.StringVar(&cfg.PersesProject, "perses-project", env.str("PERSES_PROJECT", ""), "Perses project the Monitoring page reads, whose dashboard-*-admin objects are its tabs; required with perses-url")
	fs.StringVar(&modelHardware, "model-hardware", env.str("MODEL_HARDWARE", ""), "The Deploy model wizard's hardware choices, a JSON list (the chart's console.models.hardware); empty for the built-in NVIDIA GPU and CPU only")
	fs.StringVar(&logLevel, "log-level", env.str("LOG_LEVEL", "info"), "Log level: debug, info, warn, error")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	// A flag given on the command line wins over its variable, so a variable
	// that does not parse is only an error when its value would be used.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	var envErrs []error
	for _, e := range env.errs {
		if !given[e.flag] {
			envErrs = append(envErrs, e.err)
		}
	}
	if err := errors.Join(envErrs...); err != nil {
		return Config{}, err
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(logLevel)); err != nil {
		return Config{}, fmt.Errorf("invalid log level %q: %w", logLevel, err)
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return Config{}, fmt.Errorf("invalid port %d", cfg.Port)
	}
	if cfg.CertFile == "" || cfg.KeyFile == "" {
		return Config{}, errors.New("cert-file and key-file are required")
	}
	if strings.TrimSpace(cfg.OIDCIssuerURL) == "" || strings.TrimSpace(cfg.OIDCClientID) == "" {
		return Config{}, errors.New("oidc-issuer-url and oidc-client-id are required")
	}
	host, _, err := net.SplitHostPort(cfg.BackendAddress)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return Config{}, errors.New("backend-address must be a loopback IP address and port")
	}
	if cfg.PersesURL != "" && strings.TrimSpace(cfg.PersesProject) == "" {
		return Config{}, fmt.Errorf("perses-project must be set with perses-url: Perses sends the caller's token on to the datasources it queries, so the relay reads one project, whose dashboards and datasources only provider admins may write")
	}
	if cfg.PersesTimeout <= 0 || cfg.PersesTimeout > MaxPersesTimeout {
		return Config{}, fmt.Errorf("perses-timeout must be positive and at most %s, to stay inside the server's %s write timeout", MaxPersesTimeout, WriteTimeout)
	}
	if cfg.BackendTimeout <= 0 || cfg.BackendTimeout > MaxBackendTimeout {
		return Config{}, fmt.Errorf("backend-timeout must be positive and at most %s, to stay inside the server's %s write timeout", MaxBackendTimeout, WriteTimeout)
	}
	if cfg.BackendWriteTimeout <= 0 || cfg.BackendWriteTimeout > MaxBackendTimeout {
		return Config{}, fmt.Errorf("backend-write-timeout must be positive and at most %s, to stay inside the server's %s write timeout", MaxBackendTimeout, WriteTimeout)
	}
	if _, err := MapTileSource(cfg.MapTileURL); err != nil {
		return Config{}, err
	}
	hardware, err := ParseModelHardware(modelHardware)
	if err != nil {
		return Config{}, err
	}
	cfg.ModelHardware = hardware
	return cfg, nil
}

// ListenAddr is the address passed to the HTTP server.
func (c Config) ListenAddr() string { return net.JoinHostPort(c.BindAddress, strconv.Itoa(c.Port)) }

// envReader reads the environment fallbacks of the flags. A value that does
// not parse is an error, as the same value given as a flag is, rather than
// silently the default (PORT=8o80 serving on 8080); Parse reports them all,
// except those whose flag was given. Each typed reader takes the name of the
// flag the variable is the fallback of, for that.
type envReader struct {
	lookup func(string) (string, bool)
	errs   []envError
}

type envError struct {
	flag string
	err  error
}

func (e *envReader) str(key, fallback string) string {
	if v, ok := e.lookup(key); ok && v != "" {
		return v
	}
	return fallback
}

func (e *envReader) invalid(flagName, key, value string, err error) {
	e.errs = append(e.errs, envError{flagName, fmt.Errorf("environment variable %s=%q: %w", key, value, err)})
}

func (e *envReader) int(flagName, key string, fallback int) int {
	if v, ok := e.lookup(key); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			e.invalid(flagName, key, v, errors.New("not a whole number"))
			return fallback
		}
		return n
	}
	return fallback
}

func (e *envReader) boolean(flagName, key string, fallback bool) bool {
	if v, ok := e.lookup(key); ok && v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			e.invalid(flagName, key, v, errors.New("not a boolean (true, false, 1 or 0)"))
			return fallback
		}
		return b
	}
	return fallback
}

func (e *envReader) duration(flagName, key string, fallback time.Duration) time.Duration {
	if v, ok := e.lookup(key); ok && v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			e.invalid(flagName, key, v, errors.New("not a duration with a unit, such as 30s"))
			return fallback
		}
		return d
	}
	return fallback
}

// OSLookupEnv adapts os.LookupEnv for Parse.
func OSLookupEnv(key string) (string, bool) { return os.LookupEnv(key) }
