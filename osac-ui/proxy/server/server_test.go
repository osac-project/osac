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

func TestBuildContentSecurityPolicy(t *testing.T) {
	got := BuildContentSecurityPolicy([]string{"https://plugins.example.com"}, "test-nonce")
	wantParts := []string{
		"default-src 'self'",
		"script-src 'self' https://plugins.example.com",
		"style-src 'self' https://plugins.example.com 'nonce-test-nonce'",
		"style-src-attr 'unsafe-inline'",
		"font-src 'self' https://plugins.example.com data:",
		"img-src 'self' https://plugins.example.com data: blob:",
		"connect-src 'self' https://plugins.example.com",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
	}
	want := strings.Join(wantParts, "; ")
	if got != want {
		t.Fatalf("BuildContentSecurityPolicy() = %q, want %q", got, want)
	}
}

func TestSpaHandlerAppliesCSPToHTMLResponsesOnly(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"index.html": "<html><head></head><body>OSAC</body></html>",
		"help.html":  "<html><head></head><body>Help</body></html>",
		"app.js":     "console.log('OSAC')",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	origins := []string{"https://plugins.example.com"}
	handler := SpaHandler{Dir: root, PluginOrigins: origins}
	nonceRe := regexp.MustCompile(`'nonce-([^']+)'`)
	metaRe := regexp.MustCompile(`<meta name="csp-nonce" content="([^"]+)">`)

	for _, test := range []struct {
		path     string
		wantHTML bool
		wantCode int
	}{
		{path: "/", wantHTML: true, wantCode: http.StatusOK},
		{path: "/plugin-route", wantHTML: true, wantCode: http.StatusOK},
		{path: "/index.html", wantHTML: true, wantCode: http.StatusOK},
		{path: "/help.html", wantHTML: true, wantCode: http.StatusOK},
		{path: "/app.js", wantHTML: false, wantCode: http.StatusOK},
	} {
		t.Run(test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, test.path, nil)
			handler.ServeHTTP(recorder, request)

			if recorder.Code != test.wantCode {
				t.Fatalf("status = %d, want %d", recorder.Code, test.wantCode)
			}
			csp := recorder.Header().Get("Content-Security-Policy")
			if !test.wantHTML {
				if csp != "" {
					t.Fatalf("Content-Security-Policy = %q, want empty", csp)
				}
				return
			}
			if !strings.Contains(csp, "font-src 'self' https://plugins.example.com data:") {
				t.Fatalf("CSP missing font-src: %q", csp)
			}
			nonceMatch := nonceRe.FindStringSubmatch(csp)
			if len(nonceMatch) != 2 {
				t.Fatalf("CSP missing style nonce: %q", csp)
			}
			body := recorder.Body.String()
			metaMatch := metaRe.FindStringSubmatch(body)
			if len(metaMatch) != 2 {
				t.Fatalf("body missing csp-nonce meta: %q", body)
			}
			if metaMatch[1] != nonceMatch[1] {
				t.Fatalf("meta nonce %q != CSP nonce %q", metaMatch[1], nonceMatch[1])
			}
		})
	}
}

func TestInjectCSPNonceMetaIntoHead(t *testing.T) {
	got := string(injectCSPNonceMeta([]byte("<html><head><title>x</title></head></html>"), "abc"))
	want := `<html><head><meta name="csp-nonce" content="abc"><title>x</title></head></html>`
	if got != want {
		t.Fatalf("inject = %q, want %q", got, want)
	}
}
