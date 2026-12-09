package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPluginBackendAuth_UsesSessionTokenAndAppliesHeaderBlacklist(t *testing.T) {
	t.Parallel()

	var got *http.Request
	handler := PluginBackendAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		copy := r.Clone(r.Context())
		got = copy
	}))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plugin/inventory/items", nil)
	request.AddCookie(&http.Cookie{Name: "osac-access", Value: "session-token"})
	request.AddCookie(&http.Cookie{Name: "other-cookie", Value: "private"})
	request.Header.Set("Authorization", "Bearer browser-token")
	request.Header.Set("Proxy-Authorization", "Basic browser-credentials")
	request.Header.Set("Origin", "https://ui.example.com")
	request.Header.Set("X-CSRFToken", "browser-csrf-token")
	request.Header.Set("Forwarded", "for=browser")
	request.Header.Set("X-Forwarded-For", "192.0.2.1")
	request.Header.Set("X-Forwarded-Access-Token", "browser-token")
	request.Header.Set("X-Auth-Request-User", "browser-user")
	request.Header.Set("X-Remote-User", "browser-user")
	request.Header.Set("X-Plugin-Identity", "browser-user")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "en-US")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("If-Match", `"revision-1"`)
	request.Header.Set("X-Request-ID", "request-1")

	handler.ServeHTTP(httptest.NewRecorder(), request)

	if got == nil {
		t.Fatal("expected downstream handler to run")
	}
	if got.Header.Get("Authorization") != "Bearer session-token" {
		t.Fatalf("Authorization = %q, want session token", got.Header.Get("Authorization"))
	}
	for _, name := range []string{"Proxy-Authorization", "Cookie", "Origin", "X-CSRFToken"} {
		if value := got.Header.Get(name); value != "" {
			t.Errorf("%s = %q, want empty", name, value)
		}
	}
	for name, want := range map[string]string{
		"Forwarded":                "for=browser",
		"X-Forwarded-For":          "192.0.2.1",
		"X-Forwarded-Access-Token": "browser-token",
		"X-Auth-Request-User":      "browser-user",
		"X-Remote-User":            "browser-user",
		"X-Plugin-Identity":        "browser-user",
		"Accept":                   "application/json",
		"Accept-Language":          "en-US",
		"Content-Type":             "application/json",
		"If-Match":                 `"revision-1"`,
		"X-Request-ID":             "request-1",
	} {
		if got := got.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestPluginBackendAuth_RejectsRefreshOnlySession(t *testing.T) {
	t.Parallel()

	var downstreamCalled bool
	handler := PluginBackendAuth(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		downstreamCalled = true
	}))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plugin/inventory/items", nil)
	request.AddCookie(&http.Cookie{Name: "osac-refresh", Value: "refresh-token"})
	request.Header.Set("Authorization", "Bearer browser-token")

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if downstreamCalled {
		t.Fatal("downstream handler was called without a session access token")
	}
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}
