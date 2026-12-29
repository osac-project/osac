package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestPluginSourceRoutesServeOnlyCurrentPath(t *testing.T) {
	router := chi.NewRouter()
	registerPluginSourceRoutes(router, []pluginDefinition{{ID: "inventory", URL: "https://inventory.example.com"}})

	for _, path := range []string{"/api/plugins", "/api/get-plugins"} {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			router.ServeHTTP(recorder, request)

			if path == "/api/get-plugins" {
				if recorder.Code != http.StatusNotFound {
					t.Fatalf("legacy path status = %d, want %d", recorder.Code, http.StatusNotFound)
				}
				return
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if !strings.Contains(recorder.Body.String(), `"id":"inventory"`) || !strings.Contains(recorder.Body.String(), `"url":"https://inventory.example.com"`) {
				t.Fatalf("body = %q, want configured plugin source", recorder.Body.String())
			}
		})
	}
}

func TestNewProxyTransportSetsResponseHeaderTimeout(t *testing.T) {
	transport := newProxyTransport(nil)
	defer transport.CloseIdleConnections()

	if got, want := transport.ResponseHeaderTimeout, 30*time.Second; got != want {
		t.Fatalf("ResponseHeaderTimeout = %s, want %s", got, want)
	}
}

func TestPluginBackendHandler_ProxiesSanitizedRequestsAndHidesCookies(t *testing.T) {
	var gotPath string
	var gotAuthorization string
	var gotCookie string
	var gotForwarded string
	var gotRemoteUser string
	var gotOrigin string
	var gotCSRFToken string
	var gotContentType string
	var gotXForwardedFor string
	var gotXForwardedHost string
	var gotXForwardedProto string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")
		gotForwarded = r.Header.Get("Forwarded")
		gotRemoteUser = r.Header.Get("X-Remote-User")
		gotOrigin = r.Header.Get("Origin")
		gotCSRFToken = r.Header.Get("X-CSRFToken")
		gotContentType = r.Header.Get("Content-Type")
		gotXForwardedFor = r.Header.Get("X-Forwarded-For")
		gotXForwardedHost = r.Header.Get("X-Forwarded-Host")
		gotXForwardedProto = r.Header.Get("X-Forwarded-Proto")
		w.Header().Add("Set-Cookie", "upstream=secret; Path=/")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "created")
	}))
	defer upstream.Close()

	plugin := pluginDefinition{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: upstream.URL}}
	handler := pluginBackendHandler(plugin, nil, func(_ *http.Request, err error) {
		t.Errorf("proxy error: %v", err)
	})
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/plugin/inventory/items", strings.NewReader("body"))
	request.AddCookie(&http.Cookie{Name: "osac-access", Value: "session-token"})
	request.Header.Set("Authorization", "Bearer attacker-token")
	request.Header.Set("Proxy-Authorization", "Basic attacker")
	request.Header.Set("Origin", "https://ui.example.com")
	request.Header.Set("X-CSRFToken", "attacker")
	request.Header.Set("Forwarded", "for=attacker")
	request.Header.Set("X-Forwarded-For", "attacker")
	request.Header.Set("X-Auth-Request-User", "attacker")
	request.Header.Set("X-Remote-User", "attacker")
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "198.51.100.77:4321"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusCreated || recorder.Body.String() != "created" {
		t.Fatalf("response = %d %q, want 201 created", recorder.Code, recorder.Body.String())
	}
	if gotPath != "/items" {
		t.Fatalf("upstream path = %q, want /items", gotPath)
	}
	if gotAuthorization != "Bearer session-token" {
		t.Fatalf("upstream Authorization = %q, want session token", gotAuthorization)
	}
	if gotCookie != "" || gotOrigin != "" || gotCSRFToken != "" {
		t.Fatalf("upstream received blacklisted headers: Cookie=%q Origin=%q X-CSRFToken=%q", gotCookie, gotOrigin, gotCSRFToken)
	}
	if gotForwarded != "" || gotRemoteUser != "attacker" {
		t.Fatalf("upstream headers = Forwarded:%q X-Remote-User:%q, want Forwarded removed by ReverseProxy and X-Remote-User preserved", gotForwarded, gotRemoteUser)
	}
	if gotContentType != "application/json" {
		t.Fatalf("upstream Content-Type = %q, want application/json", gotContentType)
	}
	if gotXForwardedFor != "198.51.100.77" || gotXForwardedHost != request.Host || gotXForwardedProto != "http" {
		t.Fatalf("upstream forwarding headers = (%q, %q, %q), want generated client and request values", gotXForwardedFor, gotXForwardedHost, gotXForwardedProto)
	}
	if got := recorder.Result().Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("response Set-Cookie = %q, want empty", got)
	}
}

func TestPluginBackendHandler_RejectsRefreshOnlySessionWithoutCallingBackend(t *testing.T) {
	var backendCalled bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		backendCalled = true
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()

	plugin := pluginDefinition{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: upstream.URL}}
	handler := pluginBackendHandler(plugin, nil, func(_ *http.Request, err error) {
		t.Errorf("proxy error: %v", err)
	})
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plugin/inventory/items", nil)
	request.AddCookie(&http.Cookie{Name: "osac-refresh", Value: "refresh-token"})
	request.Header.Set("Authorization", "Bearer attacker-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if backendCalled {
		t.Fatal("backend was called for a session without an access token")
	}
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
}
