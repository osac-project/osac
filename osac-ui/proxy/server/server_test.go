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

func TestSpaHandlerPublishesFreshStyleNonce(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<html><head></head><body></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := "default-src 'self'; script-src 'self'; style-src 'self' https://plugins.example.com; connect-src 'self'"
	handler := SpaHandler{Dir: root, ContentSecurityPolicy: policy, EnableStyleNonce: true}
	var previous string
	parseNonce := regexp.MustCompile(`<meta name="csp-nonce" content="([A-Z2-7]+)">`)
	for _, path := range []string{"/", "/extensions/example"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		match := parseNonce.FindStringSubmatch(response.Body.String())
		if len(match) != 2 || match[1] == previous {
			t.Fatalf("expected a fresh HTML nonce at %s", path)
		}
		previous = match[1]
		wantPolicy := strings.Replace(policy, "https://plugins.example.com;", "https://plugins.example.com 'nonce-"+previous+"';", 1)
		if got := response.Header().Get("Content-Security-Policy"); got != wantPolicy {
			t.Fatalf("policy = %q, want %q", got, wantPolicy)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
	}
}
