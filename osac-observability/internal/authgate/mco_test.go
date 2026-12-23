package authgate

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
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

func TestMCOUpstream(t *testing.T) {
	dir := t.TempDir()
	ca, token := dir+"/ca", dir+"/token"
	save := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-Access-Token") != "" {
			t.Error("user header leaked")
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
		w.Header().Set("Seen", strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Form.Get("query"), strings.Join(r.Form["match[]"], ",")}, " "))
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
	defer srv.Close()
	save(ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	build := func(scope string) *Gate {
		target, _ := url.Parse(srv.URL + "/tenant/")
		proxy, err := NewMCOProxy(target, ca, token)
		if err != nil {
			t.Fatal(err)
		}
		if scope == "wrong" {
			proxy.Transport.(*backendTransport).TLSClientConfig.RootCAs = x509.NewCertPool()
		}
		if scope == "platform" {
			proxy.Transport.(*backendTransport).ResponseHeaderTimeout = 100 * time.Millisecond
		}
		sidecar := httptest.NewServer(proxy)
		t.Cleanup(sidecar.Close)
		g, err := New(Config{Authenticator: &stubAuth{}, Scope: queryscope.Rewriter{Label: "visibility", Value: scope}, AllowlistURL: sidecar.URL})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	cpa, cia := build("platform|provider"), build("platform")
	send := func(g *Gate, method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, nil)
		if status != 401 {
			r.Header.Set("Authorization", "Bearer user")
		}
		r.Header.Set("Cookie", "user")
		r.Header.Set("X-Forwarded-Access-Token", "user")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d want %d", path, w.Code, status)
		}
		return w
	}
	// Neither persona can enumerate unclassified fleet data.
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
		for i, g := range []*Gate{cpa, cia} {
			credential := []string{"one", "two"}[round%2]
			save(token, credential)
			response := send(g, method, path+params, 200)
			if want, ok := metadata[path]; ok && response.Body.String() != want[i] {
				t.Errorf("%s role %d: got %q, want %q", path, i, response.Body.String(), want[i])
			}
			seen := response.Header().Get("Seen")
			if !strings.HasPrefix(seen, method+" /tenant/api/v1/"+path+" Bearer "+credential+" ") || strings.Count(seen, []string{`visibility=~"platform|provider"`, `visibility="platform"`}[i]) != n {
				t.Error(seen)
			}
		}
	}
	send(cia, "GET", "targets", 400)
	send(cpa, "GET", "labels", 401)
	send(cpa, "GET", "labels?case=deny", 403)

	send(cia, "GET", "labels?case=slow", 502)
	save(token, "")
	send(cpa, "GET", "labels", 502)
	save(token, "new")
	wrong := build("wrong")
	send(wrong, "GET", "labels", 502)
}
