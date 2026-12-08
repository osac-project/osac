package config

import (
	"strings"
	"testing"
)

func lookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]
		if ok {
			return value, ok
		}
		value, ok = map[string]string{
			"CERT_FILE":       "/certs/tls.crt",
			"KEY_FILE":        "/certs/tls.key",
			"OIDC_ISSUER_URL": "https://keycloak.example/realms/osac",
			"OIDC_CLIENT_ID":  "osac-ui",
		}[key]
		return value, ok
	}
}

func TestParseRequiresTLSAndLoopbackBackend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "TLS", env: map[string]string{"CERT_FILE": ""}, want: "cert-file and key-file are required"},
		{name: "OIDC", env: map[string]string{"OIDC_CLIENT_ID": ""}, want: "oidc-issuer-url and oidc-client-id are required"},
		{name: "backend trust boundary", env: map[string]string{"BACKEND_ADDRESS": "backend.example:9090"}, want: "loopback IP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(nil, lookup(tc.env)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
