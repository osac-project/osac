// Copyright (c) 2026 Red Hat Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
// in compliance with the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0

package authgate

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"
)

const providerTimeout = 10 * time.Second

// NewMCOProxy builds the allowlist sidecar's authenticated upstream hop.
// MCO Observatorium authenticates its only tenant by mutual TLS: the caller
// must present the client certificate MCO provisions for the read-only
// metrics identity. There is no bearer path, so an end-user credential is
// never relayed: the outbound request carries no inbound header at all.
func NewMCOProxy(target *url.URL, caFile, certFile, keyFile string) (*httputil.ReverseProxy, error) {
	if target.Scheme != "https" || target.Host == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" || caFile == "" || certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("MCO requires an HTTPS base URL, CA bundle and client certificate")
	}
	bundle, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read MCO CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		return nil, fmt.Errorf("invalid MCO CA bundle")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			// Reload on every handshake so a kubelet-rotated secret is picked
			// up without a restart; the proxy would otherwise pin the first
			// certificate for the life of the process.
			pair, err := loadKeyPair(certFile, keyFile)
			if err != nil {
				return nil, fmt.Errorf("read MCO client certificate: %w", err)
			}
			return &pair, nil
		}}
	transport.ResponseHeaderTimeout = 2 * time.Minute
	return &httputil.ReverseProxy{Transport: &backendTransport{transport}, Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Header = make(http.Header)
		if p.Out.Method == http.MethodPost {
			p.Out.Header.Set("Content-Type", p.In.Header.Get("Content-Type"))
		}
		p.Out.Trailer = nil
	}}, nil
}

type backendTransport struct {
	*http.Transport
}

func loadKeyPair(certFile, keyFile string) (tls.Certificate, error) {
	// #nosec G304 -- the paths come from the pod spec, not from a request.
	cert, err := os.ReadFile(certFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	// #nosec G304 -- the paths come from the pod spec, not from a request.
	key, err := os.ReadFile(keyFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return pair, nil
}

// NewHTTPClient returns the client used to reach the identity provider. caFile
// names roots to trust beside the system pool; an empty value uses the system
// pool alone. The provider is normally the Keycloak Route, whose certificate a
// stock cluster signs with a cluster CA instead of a public one.
func NewHTTPClient(caFile string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if caFile == "" {
		return &http.Client{Timeout: providerTimeout, Transport: transport}, nil
	}
	// #nosec G304 -- the path comes from the pod spec, not from a request.
	contents, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA bundle: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(contents) {
		return nil, fmt.Errorf("CA bundle %s holds no certificate", caFile)
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: providerTimeout, Transport: transport}, nil
}
