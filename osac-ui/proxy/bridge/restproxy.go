package bridge

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// upstreamTimeout bounds one forwarded REST exchange. The auth client already
// has one (main.go newHTTPClient); without this a read stalled on the billing
// provider would hold the browser connection and a proxy goroutine until Envoy
// (300 s) or the server WriteTimeout (15 min) gives up. It is longer than the
// fulfillment read it forwards, including the provider retries behind it.
const upstreamTimeout = 90 * time.Second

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
	return newRESTProxy(baseURL, tlsConfig, upstreamTimeout)
}

func newRESTProxy(baseURL string, tlsConfig *tls.Config, timeout time.Duration) (http.Handler, error) {
	target, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse fulfillment API URL: %w", err)
	}
	if target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("fulfillment API URL %q has no scheme or host", baseURL)
	}

	transport := &http.Transport{
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   2,
		ResponseHeaderTimeout: timeout,
	}
	if tlsConfig != nil {
		transport.TLSClientConfig = tlsConfig.Clone()
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
		},
		Transport: transport,
	}

	return withUpstreamTimeout(proxy, timeout), nil
}

// withUpstreamTimeout bounds the whole forwarded exchange, the guarantee
// http.Client.Timeout gives a plain client. httputil.ReverseProxy has no client
// of its own, so the deadline travels on the request context it forwards
// upstream; a stalled backend then fails that one request with a 502 instead of
// pinning the handler.
func withUpstreamTimeout(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
