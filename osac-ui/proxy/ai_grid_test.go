package main

import (
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestAIGridDisabledLeavesOnlyDiscovery(t *testing.T) {
	t.Parallel()

	router := chi.NewRouter()
	if err := registerAIGridRoutes(router, "", "", nil); err != nil {
		t.Fatal(err)
	}
	discovery := httptest.NewRecorder()
	router.ServeHTTP(discovery, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/ai-grid/enabled", nil))
	if discovery.Code != http.StatusOK || discovery.Body.String() != "{\"enabled\":false}\n" {
		t.Fatalf("unexpected discovery response: %d %s", discovery.Code, discovery.Body.String())
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/ai-grid/api/v1/user", nil)
	request.AddCookie(&http.Cookie{Name: "osac-access", Value: "session-token"})
	disabled := httptest.NewRecorder()
	router.ServeHTTP(disabled, request)
	if disabled.Code != http.StatusNotFound {
		t.Fatalf("disabled API returned %d", disabled.Code)
	}
}

func TestAIGridRewritesWithSessionAndVerifiesRelayTLS(t *testing.T) {
	t.Parallel()

	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/ai_grid.v1.ModelsService/ListModels?page=2" {
			t.Errorf("upstream URI = %s", r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer session-token" {
			t.Error("relay did not receive OSAC session credentials")
		}
		for _, name := range []string{"Cookie", "Proxy-Authorization", "X-Forwarded-Access-Token", "X-Auth-Request-User"} {
			if r.Header.Get(name) != "" {
				t.Errorf("relay received caller-supplied %s", name)
			}
		}
		w.Header().Set("Set-Cookie", "relay=should-not-reach-browser")
		_, _ = io.WriteString(w, "relay response")
	}))
	t.Cleanup(relay.Close)

	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: relay.Certificate().Raw})
	if _, err := x509.ParseCertificate(relay.Certificate().Raw); err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pemBytes, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		caFile  string
		session bool
		cross   bool
		want    int
	}{
		{name: "trusted relay", caFile: caFile, session: true, want: http.StatusOK},
		{name: "untrusted TLS", session: true, want: http.StatusBadGateway},
		{name: "missing session", caFile: caFile, want: http.StatusUnauthorized},
		{name: "cross-site write", caFile: caFile, session: true, cross: true, want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			if err := registerAIGridRoutes(router, relay.URL, tc.caFile, nil); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/ai-grid/ai_grid.v1.ModelsService/ListModels?page=2", nil)
			if tc.session {
				request.AddCookie(&http.Cookie{Name: "osac-access", Value: "session-token"})
			}
			request.Header.Set("Authorization", "Bearer browser-token")
			request.Header.Set("Proxy-Authorization", "Basic browser-credentials")
			request.Header.Set("X-Forwarded-Access-Token", "browser-token")
			request.Header.Set("X-Auth-Request-User", "browser-user")
			if tc.cross {
				request.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != tc.want {
				t.Errorf("status = %d, want %d: %s", response.Code, tc.want, response.Body.String())
			}
			if tc.want == http.StatusOK && response.Body.String() != "relay response" {
				t.Errorf("unexpected relay body: %q", response.Body.String())
			}
			if response.Header().Get("Set-Cookie") != "" {
				t.Error("browser received a relay cookie")
			}
		})
	}
}

func TestAIGridWaitsForInjectedTrustWithoutBlockingOtherRoutes(t *testing.T) {
	t.Parallel()

	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "trusted")
	}))
	t.Cleanup(relay.Close)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: relay.Certificate().Raw})

	router := chi.NewRouter()
	router.Get("/unrelated", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := registerAIGridRoutes(router, relay.URL, caFile, nil); err != nil {
		t.Fatalf("register AI Grid before injection: %v", err)
	}
	serve := func(path string, want int) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "osac-access", Value: "session-token"})
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("GET %s = %d, want %d: %s", path, res.Code, want, res.Body.String())
		}
	}
	write := func(contents []byte) {
		t.Helper()
		if err := os.WriteFile(caFile, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}

	serve("/unrelated", http.StatusNoContent)
	serve("/api/ai-grid/api/v1/user", http.StatusServiceUnavailable)
	write(bundle)
	serve("/api/ai-grid/api/v1/user", http.StatusOK)
	write(nil)
	serve("/unrelated", http.StatusNoContent)
	serve("/api/ai-grid/api/v1/user", http.StatusServiceUnavailable)
	write(bundle)
	serve("/api/ai-grid/api/v1/user", http.StatusOK)
}
