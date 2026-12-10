package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SpaHandler handler that serves SPA assets
type SpaHandler struct {
	Dir string
	// PluginOrigins are exact frontend origins allowlisted in the HTML CSP
	// (script-src, style-src, font-src, img-src, connect-src).
	PluginOrigins []string
}

// BuildContentSecurityPolicy builds the OSAC UI CSP for an HTML document.
// nonce must be unique per document and match meta[name=csp-nonce] in the body
// so federated plugins (Emotion/MUI, Perses) can emit nonce'd <style> tags.
// style-src-attr keeps React/PatternFly style={{...}} attributes working: a
// style-src nonce alone makes browsers treat style attributes as blocked.
func BuildContentSecurityPolicy(pluginOrigins []string, nonce string) string {
	sources := append([]string{"'self'"}, pluginOrigins...)
	joined := strings.Join(sources, " ")
	style := joined
	if nonce != "" {
		style = joined + " 'nonce-" + nonce + "'"
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + joined,
		"style-src " + style,
		"style-src-attr 'unsafe-inline'",
		"font-src " + joined + " data:",
		"img-src " + joined + " data: blob:",
		"connect-src " + joined,
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
	}, "; ")
}

// ServeHTTP serves HTTP requests with the contents of the file system
func (h SpaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(h.Dir, filepath.Clean("/"+r.URL.Path))
	fi, err := os.Stat(path)
	if os.IsNotExist(err) || (err == nil && fi.IsDir()) {
		h.serveIndex(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if filepath.Ext(path) == ".html" {
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusInternalServerError)
			return
		}
		h.serveHTML(w, r, filepath.Base(path), content)
		return
	}
	http.FileServer(http.Dir(h.Dir)).ServeHTTP(w, r)
}

func (h SpaHandler) serveIndex(w http.ResponseWriter, r *http.Request) {
	content, err := os.ReadFile(filepath.Join(h.Dir, "index.html"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.serveHTML(w, r, "index.html", content)
}

func (h SpaHandler) serveHTML(w http.ResponseWriter, r *http.Request, name string, content []byte) {
	nonce, err := newNonce()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", BuildContentSecurityPolicy(h.PluginOrigins, nonce))
	body := injectCSPNonceMeta(content, nonce)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

func newNonce() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate csp nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func injectCSPNonceMeta(html []byte, nonce string) []byte {
	meta := []byte(`<meta name="csp-nonce" content="` + nonce + `">`)
	lower := bytes.ToLower(html)
	if i := bytes.Index(lower, []byte("<head>")); i >= 0 {
		insert := i + len("<head>")
		out := make([]byte, 0, len(html)+len(meta))
		out = append(out, html[:insert]...)
		out = append(out, meta...)
		out = append(out, html[insert:]...)
		return out
	}
	if i := bytes.Index(lower, []byte("<head ")); i >= 0 {
		if end := bytes.IndexByte(html[i:], '>'); end >= 0 {
			insert := i + end + 1
			out := make([]byte, 0, len(html)+len(meta))
			out = append(out, html[:insert]...)
			out = append(out, meta...)
			out = append(out, html[insert:]...)
			return out
		}
	}
	return append(meta, html...)
}
