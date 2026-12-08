package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	proxymiddleware "github.com/osac/proxy/middleware"
)

const aiGridPrefix = "/api/ai-grid"

func registerAIGridRoutes(router chi.Router, relayURL, caFile string, onError func(*http.Request, error)) error {
	router.Get(aiGridPrefix+"/enabled", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Enabled bool `json:"enabled"`
		}{Enabled: relayURL != ""})
	})

	var handler http.Handler = http.NotFoundHandler()
	if relayURL != "" {
		upstream, err := newAIGridProxy(relayURL, caFile, onError)
		if err != nil {
			return err
		}
		handler = http.NewCrossOriginProtection().Handler(proxymiddleware.PluginBackendAuth(upstream))
	}
	router.Handle(aiGridPrefix, handler)
	// Explicitly register the disabled route as well so the SPA fallback does not
	// answer API requests with HTML.
	router.Handle(aiGridPrefix+"/*", handler)
	return nil
}

func newAIGridProxy(relayURL, caFile string, onError func(*http.Request, error)) (http.Handler, error) {
	target, err := url.Parse(relayURL)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" ||
		target.User != nil || target.RawQuery != "" || target.ForceQuery ||
		target.Fragment != "" || strings.Contains(relayURL, "#") || (target.Path != "" && target.Path != "/") {
		return nil, errors.New("AI_GRID_RELAY_URL must be an HTTPS origin")
	}

	transport := newProxyTransport(&tls.Config{MinVersion: tls.VersionTLS12})
	// The relay bounds writes at up to 50 seconds.
	transport.ResponseHeaderTimeout = 60 * time.Second
	var upstream http.RoundTripper = transport
	if caFile != "" {
		upstream = &aiGridCATransport{base: transport, caFile: caFile}
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			for name := range pr.Out.Header {
				switch name := strings.ToLower(name); {
				case strings.HasPrefix(name, "x-forwarded-"),
					strings.HasPrefix(name, "x-auth-"),
					strings.HasPrefix(name, "x-remote-"),
					name == "forwarded",
					name == "x-plugin-identity":
					delete(pr.Out.Header, http.CanonicalHeaderKey(name))
				}
			}
		},
		Transport: upstream,
		ModifyResponse: func(response *http.Response) error {
			response.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if onError != nil {
				onError(r, err)
			}
			if errors.Is(err, errAIGridTrustUnavailable) {
				http.Error(w, "AI Grid service unavailable", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, "AI Grid service unavailable", http.StatusBadGateway)
		},
	}
	return http.StripPrefix(aiGridPrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/api/v1/"),
			strings.HasPrefix(path, "/ai_grid.v1."),
			strings.HasPrefix(path, "/perses/api/"):
			proxy.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})), nil
}

var errAIGridTrustUnavailable = errors.New("AI Grid relay trust bundle unavailable")

// aiGridCATransport uses the currently projected CA bundle. OSAC can start
// before service CA injection, but no request can reach a relay without trust.
type aiGridCATransport struct {
	base   *http.Transport
	caFile string

	mu      sync.Mutex
	bundle  []byte
	current *http.Transport
}

func (t *aiGridCATransport) RoundTrip(r *http.Request) (*http.Response, error) {
	transport, err := t.transport()
	if err != nil {
		return nil, err
	}
	return transport.RoundTrip(r)
}

func (t *aiGridCATransport) transport() (*http.Transport, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	bundle, err := os.ReadFile(t.caFile)
	if err == nil && t.current != nil && bytes.Equal(bundle, t.bundle) {
		return t.current, nil
	}
	if t.current != nil {
		t.current.CloseIdleConnections()
		t.current = nil
		t.bundle = nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read AI_GRID_RELAY_CA_FILE: %w", errAIGridTrustUnavailable, err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		return nil, fmt.Errorf("%w: AI_GRID_RELAY_CA_FILE contains no PEM certificates", errAIGridTrustUnavailable)
	}
	transport := t.base.Clone()
	transport.TLSClientConfig.RootCAs = roots
	t.bundle = bundle
	t.current = transport
	return transport, nil
}
