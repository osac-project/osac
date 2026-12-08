package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSpaHandlerAppliesCSPToHTMLResponsesOnly(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"index.html": "<html><body>OSAC</body></html>",
		"help.html":  "<html><body>Help</body></html>",
		"app.js":     "console.log('OSAC')",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	policy := "default-src 'self'; script-src 'self' https://plugins.example.com; connect-src 'self' https://plugins.example.com"
	handler := SpaHandler{Dir: root, ContentSecurityPolicy: policy}
	for _, test := range []struct {
		path     string
		wantCSP  string
		wantCode int
	}{
		{path: "/", wantCSP: policy, wantCode: http.StatusOK},
		{path: "/plugin-route", wantCSP: policy, wantCode: http.StatusOK},
		{path: "/index.html", wantCSP: policy, wantCode: http.StatusMovedPermanently},
		{path: "/help.html", wantCSP: policy, wantCode: http.StatusOK},
		{path: "/app.js", wantCode: http.StatusOK},
	} {
		t.Run(test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, test.path, nil)
			handler.ServeHTTP(recorder, request)

			if recorder.Code != test.wantCode {
				t.Fatalf("status = %d, want %d", recorder.Code, test.wantCode)
			}
			if got := recorder.Header().Get("Content-Security-Policy"); got != test.wantCSP {
				t.Fatalf("Content-Security-Policy = %q, want %q", got, test.wantCSP)
			}
		})
	}
}

func TestNativeAIGridDeepLinkServesFreshStyleNonce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	index := []byte("<!doctype html><html><head></head><body>OSAC</body></html>")
	if err := os.WriteFile(filepath.Join(root, "index.html"), index, 0600); err != nil {
		t.Fatal(err)
	}
	policy := "default-src 'self'; style-src 'self' https://plugins.example.org; connect-src 'self'"
	handler := SpaHandler{Dir: root, ContentSecurityPolicy: policy, StyleNonce: true}
	meta := regexp.MustCompile("<meta name=\"csp-nonce\" content=\"([A-Z2-7]+)\">")
	previous := ""
	for range 2 {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/extensions/ai-grid/monitoring", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("deep link returned %d", response.Code)
		}
		match := meta.FindStringSubmatch(response.Body.String())
		if len(match) != 2 || match[1] == previous {
			t.Fatal("expected a fresh nonce on each document")
		}
		previous = match[1]
		if got := response.Header().Get("Content-Security-Policy"); !strings.Contains(got, "style-src 'self' https://plugins.example.org 'nonce-"+previous+"'") {
			t.Errorf("CSP lost an existing plugin origin or did not authorize the nonce: %s", got)
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Error("the nonce-bearing HTML must not be cached")
		}
	}
}
