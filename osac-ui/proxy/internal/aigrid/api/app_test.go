package api

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/osac/proxy/internal/aigrid/config"
)

func TestRelayRequiresVerifiedProviderAdminForDeploymentConfig(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baseURL := "http://" + r.Host
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": baseURL, "jwks_uri": baseURL + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string][]map[string]string{"keys": {{
				"kty": "RSA", "kid": "current", "use": "sig", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.Close)
	app, err := NewApp(config.Config{OIDCIssuerURL: issuer.URL, OIDCClientID: "osac-ui"}, slog.New(slog.DiscardHandler), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	for _, tc := range []struct {
		name, path, role, group, audience string
		want                              int
	}{
		{name: "group admin", path: "/api/v1/config", group: "admins", audience: "osac-ui", want: http.StatusOK},
		{name: "realm admin", path: "/api/v1/config", role: "cloud-provider-admin", audience: "osac-ui", want: http.StatusOK},
		{name: "tenant bootstrap", path: "/api/v1/user", group: "tenant", audience: "osac-ui", want: http.StatusOK},
		{name: "tenant config", path: "/api/v1/config", group: "tenant", audience: "osac-ui", want: http.StatusForbidden},
		{name: "wrong audience", path: "/api/v1/config", group: "admins", audience: "some-other-ui", want: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss": issuer.URL, "sub": "provider", "aud": []string{tc.audience},
				"exp": time.Now().Add(time.Minute).Unix(), "groups": []string{tc.group},
				"realm_access": map[string][]string{"roles": {tc.role}},
			})
			token.Header["kid"] = "current"
			raw, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
			request.Header.Set("Authorization", "Bearer "+raw)
			request.Header.Set("X-Forwarded-User", "forged-provider")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.want, response.Body.String())
			}
			if tc.path == "/api/v1/user" && !strings.Contains(response.Body.String(), "\"isProviderAdmin\":false") {
				t.Errorf("tenant bootstrap did not report non-admin role: %s", response.Body.String())
			}
		})
	}
}
