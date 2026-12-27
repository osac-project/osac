// Copyright (c) 2026 Red Hat Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
// in compliance with the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0

package authgate

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/osac-project/osac/osac-observability/internal/queryscope"
)

// issueClientCert mints a client certificate the test server accepts, so the
// proxy's mTLS hop is exercised the way Observatorium authenticates it.
func issueClientCert(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, key.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestMCOUpstream(t *testing.T) {
	dir := t.TempDir()
	caFile, certFile, keyFile := dir+"/ca", dir+"/cert", dir+"/key"
	save := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The upstream demands a client certificate, as Observatorium does, and
	// reports which one served the request so rotation is observable.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-Access-Token") != "" {
			t.Error("user header leaked")
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("bearer header sent to mTLS upstream")
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Query().Get("case") {
		case "deny":
			w.WriteHeader(403)
			return
		case "slow":
			<-r.Context().Done()
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		w.Header().Set("Seen", strings.Join([]string{r.Method, r.URL.Path, r.TLS.PeerCertificates[0].Subject.CommonName, r.Form.Get("query"), strings.Join(r.Form["match[]"], ",")}, " "))
		for _, selector := range r.Form["match[]"] {
			matchers, err := parser.NewParser(parser.Options{}).ParseMetricSelector(selector)
			if err != nil {
				t.Error(err)
				return
			}
		fixtures:
			for _, series := range []map[string]string{
				{"__name__": "up", "visibility": "platform", "job": "api", "platform_only": "a"},
				{"__name__": "other", "visibility": "provider", "job": "billing", "provider_only": "b"},
				{"__name__": "other", "job": "unknown", "unclassified": "c"},
			} {
				for _, matcher := range matchers {
					if !matcher.Matches(series[matcher.Name]) {
						continue fixtures
					}
				}
				switch r.URL.Path {
				case "/tenant/api/v1/labels":
					for _, name := range []string{"platform_only", "provider_only", "unclassified"} {
						if series[name] != "" {
							fmt.Fprintln(w, name)
						}
					}
				case "/tenant/api/v1/series":
					fmt.Fprintln(w, series["__name__"], series["job"])
				case "/tenant/api/v1/label/job/values":
					fmt.Fprintln(w, series["job"])
				}
			}
		}
	}))
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mco-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	// Issue the server a leaf certificate from the same CA with an IP SAN the
	// proxy can verify; StartTLS's own self-signed cert has none.
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "mco-test-upstream"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		BasicConstraintsValid: true,
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, srvKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, Certificates: []tls.Certificate{{Certificate: [][]byte{srvDER}, PrivateKey: srvKey}}}
	srv.StartTLS()
	defer srv.Close()
	save(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	rotate := func(name string) {
		certPEM, keyPEM := issueClientCert(t, caCert, caKey, name)
		save(certFile, certPEM)
		save(keyFile, keyPEM)
	}
	build := func(scope string) (*Gate, *backendTransport) {
		target, _ := url.Parse(srv.URL + "/tenant/")
		proxy, err := NewMCOProxy(target, caFile, certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		backend := proxy.Transport.(*backendTransport)
		if scope == "wrong" {
			backend.TLSClientConfig.RootCAs = x509.NewCertPool()
		}
		if scope == "platform" {
			backend.ResponseHeaderTimeout = 100 * time.Millisecond
		}
		sidecar := httptest.NewServer(proxy)
		t.Cleanup(sidecar.Close)
		g, err := New(Config{Authenticator: &stubAuth{}, Scope: queryscope.Rewriter{Label: "visibility", Value: scope}, AllowlistURL: sidecar.URL})
		if err != nil {
			t.Fatal(err)
		}
		return g, backend
	}
	rotate("one")
	cpa, cpaBackend := build("platform|provider")
	cia, ciaBackend := build("platform")
	send := func(g *Gate, method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "/api/v1/"+path, nil)
		if status != 401 {
			request.Header.Set("Authorization", "Bearer user")
		}
		request.Header.Set("Cookie", "user")
		request.Header.Set("X-Forwarded-Access-Token", "user")
		recorder := httptest.NewRecorder()
		g.ServeHTTP(recorder, request)
		if recorder.Code != status {
			t.Fatalf("%s: %d want %d", path, recorder.Code, status)
		}
		return recorder
	}
	// Neither persona can enumerate unclassified fleet data: the platform
	// admin sees the platform class alone, the provider admin both classes,
	// and both exclude series with no visibility stamp.
	metadata := map[string][2]string{
		"labels":           {"platform_only\nprovider_only\n", "platform_only\n"},
		"series":           {"up api\nother billing\n", "up api\n"},
		"label/job/values": {"api\nbilling\n", "api\n"},
	}
	for round, path := range []string{"query", "query_range", "labels", "series", "label/job/values"} {
		method, params, n := "GET", "?match[]=up&match[]=other", 2
		if strings.HasPrefix(path, "query") {
			method, params, n = "POST", "?query=up", 1
		}
		// A fresh client certificate is rotated in before each request, so
		// the name it served under proves the transport re-read the files
		// on every handshake instead of pinning the first pair. Keep-alives
		// would hide the handshake, so the idle pool is drained first: a
		// pooled TLS session never calls GetClientCertificate again.
		credential := fmt.Sprintf("cred-%d", round)
		for i, pair := range []struct {
			g       *Gate
			backend *backendTransport
		}{{cpa, cpaBackend}, {cia, ciaBackend}} {
			rotate(fmt.Sprintf("%s-%d", credential, i))
			pair.backend.CloseIdleConnections()
			response := send(pair.g, method, path+params, 200)
			if want, ok := metadata[path]; ok && response.Body.String() != want[i] {
				t.Errorf("%s role %d: got %q, want %q", path, i, response.Body.String(), want[i])
			}
			seen := response.HeaderMap.Get("Seen")
			wantCN := fmt.Sprintf("%s-%d", credential, i)
			if !strings.HasPrefix(seen, method+" /tenant/api/v1/"+path+" "+wantCN+" ") || strings.Count(seen, []string{`visibility=~"platform|provider"`, `visibility="platform"`}[i]) != n {
				t.Error(seen)
			}
		}
	}
	// Repeated selectors in one enumeration request are each scoped.
	repeated := send(cia, "GET", "labels?match[]=up&match[]=other&match[]=other", 200)
	if got := strings.Count(repeated.HeaderMap.Get("Seen"), `visibility="platform"`); got != 3 {
		t.Errorf("three selectors, %d scoped: %s", got, repeated.HeaderMap.Get("Seen"))
	}
	// Unsupported endpoints stay blocked and unauthenticated requests are
	// rejected without reaching the upstream.
	send(cia, "GET", "targets", 400)
	send(cpa, "GET", "labels", 401)
	send(cpa, "GET", "labels?case=deny", 403)

	send(cia, "GET", "labels?case=slow", 502)
	// An unreadable certificate fails closed instead of falling back to an
	// anonymous request. A fresh gate has no pooled connection to reuse, so
	// the handshake reads the broken file and fails.
	save(certFile, []byte(""))
	fresh, _ := build("platform")
	send(fresh, "GET", "labels", 502)
	rotate("new")
	wrong, _ := build("wrong")
	send(wrong, "GET", "labels", 502)
}

// NewMCOProxy must refuse everything but a complete mTLS hop: an HTTP
// upstream, user-info or query in the URL, and a missing file each fail the
// gate at start-up rather than degrading to an unauthenticated proxy.
func TestNewMCOProxyRejectsAnIncompleteConfiguration(t *testing.T) {
	dir := t.TempDir()
	// Any parseable PEM serves as the CA/cert/key stand-in: these cases must
	// fail on the URL or the missing file, never by parsing the bundles.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mco-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	for _, path := range []string{dir + "/ca", dir + "/cert", dir + "/key"} {
		if err := os.WriteFile(path, caPEM, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(dir+"/garbage", []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		target string
		ca     string
		cert   string
		key    string
	}{
		{"http upstream", "http://mco.example.com/api/metrics/v1/default/", dir + "/ca", dir + "/cert", dir + "/key"},
		{"no host", "https:///api/metrics/v1/default/", dir + "/ca", dir + "/cert", dir + "/key"},
		{"user info", "https://user:pass@mco.example.com/", dir + "/ca", dir + "/cert", dir + "/key"},
		{"query in url", "https://mco.example.com/?x=1", dir + "/ca", dir + "/cert", dir + "/key"},
		{"fragment in url", "https://mco.example.com/#f", dir + "/ca", dir + "/cert", dir + "/key"},
		{"missing ca", "https://mco.example.com/", dir + "/missing", dir + "/cert", dir + "/key"},
		{"unparsable ca", "https://mco.example.com/", dir + "/garbage", dir + "/cert", dir + "/key"},
	} {
		target, err := url.Parse(tc.target)
		if err != nil {
			t.Fatalf("%s: parse: %v", tc.name, err)
		}
		if _, err := NewMCOProxy(target, tc.ca, tc.cert, tc.key); err == nil {
			t.Errorf("%s: NewMCOProxy accepted it", tc.name)
		}
	}
}
