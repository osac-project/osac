package bridge

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// NewRESTProxy creates an http.Handler that forwards REST requests to the
// fulfillment REST gateway. FULFILLMENT_API_URL serves both gRPC and REST: the
// ingress proxy routes "/api/*" to the REST gateway, which serializes JSON
// with proto field names. The incoming path is preserved so the gateway's
// google.api.http annotation paths match, and the auth middleware's
// Authorization header passes through unchanged.
//
// Use this instead of the Connect transcoder for REST routes: the transcoder
// registers the annotated path verbatim but strips /api/fulfillment for
// Connect, and it serializes JSON with camelCase names.
func NewRESTProxy(baseURL string, tlsConfig *tls.Config) (http.Handler, error) {
	target, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse fulfillment API URL: %w", err)
	}
	if target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("fulfillment API URL %q has no scheme or host", baseURL)
	}

	transport := &http.Transport{
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 2,
	}
	if tlsConfig != nil {
		transport.TLSClientConfig = tlsConfig.Clone()
	}

	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
		},
		Transport: transport,
	}, nil
}
