package server

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SpaHandler handler that serves SPA assets
type SpaHandler struct {
	Dir                   string
	ContentSecurityPolicy string
	StyleNonce            bool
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
		h.setContentSecurityPolicy(w)
	}
	http.FileServer(http.Dir(h.Dir)).ServeHTTP(w, r)
}

func (h SpaHandler) serveIndex(w http.ResponseWriter, r *http.Request) {
	content, err := os.ReadFile(filepath.Join(h.Dir, "index.html"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if h.StyleNonce {
		nonce := rand.Text()
		policy := strings.Split(h.ContentSecurityPolicy, ";")
		for i := range policy {
			if strings.HasPrefix(strings.TrimSpace(policy[i]), "style-src ") {
				policy[i] += " 'nonce-" + nonce + "'"
			}
		}
		w.Header().Set("Content-Security-Policy", strings.Join(policy, ";"))
		w.Header().Set("Cache-Control", "no-store")
		meta := []byte("<meta name=\"csp-nonce\" content=\"" + nonce + "\">")
		content = bytes.Replace(content, []byte("</head>"), append(meta, []byte("</head>")...), 1)
	} else {
		h.setContentSecurityPolicy(w)
	}
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(content))
}

func (h SpaHandler) setContentSecurityPolicy(w http.ResponseWriter) {
	if h.ContentSecurityPolicy != "" {
		w.Header().Set("Content-Security-Policy", h.ContentSecurityPolicy)
	}
}
