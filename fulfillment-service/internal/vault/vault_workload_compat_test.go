/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	vaultapi "github.com/hashicorp/vault/api"

	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

// TestWorkloadBackendCompatibility starts the requested backend in isolated TLS
// dev mode. No ambient Vault endpoint, kubeconfig or administrator token is used.
// A TLS test issuer models Kubernetes claims and rotating signing keys. Actual
// Kubernetes token projection is a separate deployed acceptance check.
func TestWorkloadBackendCompatibility(t *testing.T) {
	binary := os.Getenv("OSAC_TEST_VAULT_BINARY")
	if binary == "" {
		t.Skip("set OSAC_TEST_VAULT_BINARY to an OpenBao or Vault Enterprise binary")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, addr, caFile := startTestVaultBackend(ctx, t, binary, dir)
	issuer, sign, rotate, testClientSecret := newTestWorkloadIssuer(t)
	issuerCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuer.Certificate().Raw})
	issuerFile := filepath.Join(dir, "issuer.pem")
	check(os.WriteFile(issuerFile, issuerCA, 0600))
	pool, err := trust.NewCertPool().SetLogger(log).AddFile(caFile).AddFile(issuerFile).Build()
	check(err)
	write := func(path string, data map[string]any) {
		t.Helper()
		_, err := admin.Logical().WriteWithContext(ctx, path, data)
		check(err)
	}
	write("sys/namespaces/osac", nil)
	admin.SetNamespace("osac")
	check(admin.Sys().EnableAuthWithOptionsWithContext(ctx, workloadMount, &vaultapi.EnableAuthOptions{Type: "jwt"}))
	w := WorkloadTrust{Issuer: issuer.URL, Namespace: "fixture", CAFile: issuerFile}
	parentSubject := "system:serviceaccount:fixture:fulfillment-vault-controller"
	childSubject := "system:serviceaccount:fixture:fulfillment-vault-grpc"
	write("auth/"+workloadMount+"/config", w.config(string(issuerCA)))
	role := w.role()
	role["bound_subject"] = parentSubject
	role["token_policies"] = []string{"lifecycle"}
	write("auth/"+workloadMount+"/role/lifecycle", role)
	var policy bytes.Buffer
	for _, path := range []string{"sys/namespaces", "sys/namespaces/*", "+/sys/mounts", "+/sys/mounts/*", "+/sys/auth/*", "+/sys/policies/*", "+/auth/*"} {
		fmt.Fprintf(&policy, "path %q { capabilities = [\"create\",\"read\",\"update\",\"delete\",\"list\",\"sudo\"] }\n", path)
	}
	check(admin.Sys().PutPolicyWithContext(ctx, "lifecycle", policy.String()))
	future := time.Now().Add(10 * time.Minute)
	controllerFile := filepath.Join(dir, "controller.jwt")
	grpcFile := filepath.Join(dir, "grpc.jwt")
	check(os.WriteFile(controllerFile, []byte(sign(parentSubject, workloadAudience, issuer.URL, future)), 0600))
	base := BaseConfig{AuthMode: workloadMode, Endpoint: "https://" + addr, Namespace: "osac", KVMountPath: "secret", WorkloadTokenFile: controllerFile}
	// Start with an actual legacy tenant and data. Preparation must add new roles
	// alongside existing ones, without changing the issuer of the legacy mount.
	legacyFile := filepath.Join(dir, "legacy-secret")
	check(os.WriteFile(legacyFile, []byte(testClientSecret), 0600))
	legacyBase := BaseConfig{Endpoint: base.Endpoint, Namespace: "osac", KVMountPath: "secret", KeycloakClientID: "fixture-client", KeycloakAudience: "osac-api", KeycloakIssuerURL: issuer.URL + "/legacy", KeycloakClientSecretFile: legacyFile, CaCertFile: issuerFile}
	legacyLifecycle := LifecycleConfig{MountPath: "jwt", Role: "lifecycle", TransitMountPath: "transit"}
	check(admin.Sys().EnableAuthWithOptionsWithContext(ctx, "jwt", &vaultapi.EnableAuthOptions{Type: "jwt"}))
	write("auth/jwt/config", map[string]any{"oidc_discovery_url": legacyBase.KeycloakIssuerURL, "oidc_discovery_ca_pem": string(issuerCA)})
	write("auth/jwt/role/lifecycle", map[string]any{"role_type": "jwt", "user_claim": "sub", "bound_subject": "fixture-client", "bound_audiences": []string{"osac-api"}, "token_policies": []string{"lifecycle"}, "token_ttl": 600})
	legacy, err := NewLifecycleClientFromConfig(log, legacyBase, legacyLifecycle, pool)
	check(err)
	check(legacy.EnsureTenantNamespace(ctx, "one"))
	legacySrc, err := NewServiceTenantTokenSourceFromConfig(log, legacyBase, pool)
	check(err)
	legacyLease, err := legacySrc.VaultToken(ctx, "one")
	check(err)
	before, err := admin.Clone()
	check(err)
	before.SetNamespace("osac/one")
	before.SetToken(legacyLease)
	_, err = before.KVv2("secret").Put(ctx, "before", map[string]any{"value": "persist"})
	check(err)
	preparedBase := legacyBase
	preparedBase.AuthMode = prepareMode
	// The parent uses discovery. Exercise the alternative trusted JWKS URL in children.
	w.JWKSURL = issuer.URL + "/keys"
	legacyLifecycle.Workload = w
	prepare, err := NewLifecycleClientFromConfig(log, preparedBase, legacyLifecycle, pool)
	check(err)
	check(prepare.EnsureTenantNamespace(ctx, "one"))
	check(prepare.EnsureTenantNamespace(ctx, "during"))
	client, err := NewLifecycleClientFromConfig(log, base, LifecycleConfig{Workload: w, MountPath: workloadMount, Role: "lifecycle", TransitMountPath: "transit"}, pool)
	check(err)
	for _, tenant := range []string{"one", "two"} {
		check(client.EnsureTenantNamespace(ctx, tenant))
	}
	check(client.EnsureTenantNamespace(ctx, "one"))
	base.WorkloadTokenFile = grpcFile
	src, err := NewServiceTenantTokenSourceFromConfig(log, base, pool)
	check(err)
	check(os.WriteFile(grpcFile, []byte(sign(childSubject, workloadAudience, issuer.URL, future)), 0600))
	_, err = src.VaultToken(ctx, "one")
	check(err)
	src.InvalidateTenantToken("one")
	// Rotate to an unseen kid after the tenant mount has used the original signing key.
	rotate()
	check(os.WriteFile(grpcFile, []byte(sign(childSubject, workloadAudience, issuer.URL, future)), 0600))
	tenantToken, err := src.VaultToken(ctx, "one")
	check(err)
	data, err := admin.Clone()
	check(err)
	data.SetNamespace("osac/one")
	data.SetToken(tenantToken)
	survivor, err := data.KVv2("secret").Get(ctx, "before")
	check(err)
	if survivor.Data["value"] != "persist" {
		t.Fatal("pre-existing data lost during cutover")
	}
	// Rollback preparation also covers tenants created after workload-only cutover.
	check(prepare.EnsureTenantNamespace(ctx, "two"))
	_, err = legacySrc.VaultToken(ctx, "two")
	check(err)
	legacySrc.InvalidateTenantToken("one")
	lease, err := legacySrc.VaultToken(ctx, "one")
	check(err)
	before.SetToken(lease)
	survivor, err = before.KVv2("secret").Get(ctx, "before")
	check(err)
	if survivor.Data["value"] != "persist" {
		t.Fatal("pre-existing data lost during rollback")
	}
	_, err = data.KVv2("secret").Put(ctx, "probe", map[string]any{"value": "fixture"})
	check(err)
	_, err = data.KVv2("secret").Get(ctx, "probe")
	check(err)
	check(data.KVv2("secret").Delete(ctx, "probe"))
	data.SetNamespace("osac/two")
	assertForbidden := func(err error) {
		t.Helper()
		var response *vaultapi.ResponseError
		if !errors.As(err, &response) || response.StatusCode != http.StatusForbidden {
			t.Fatal("expected forbidden response")
		}
	}
	_, err = data.KVv2("secret").Put(ctx, "probe", map[string]any{"value": "fixture"})
	assertForbidden(err)
	data.SetNamespace("osac")
	_, err = data.Logical().WriteWithContext(ctx, "sys/namespaces/denied", nil)
	assertForbidden(err)
	httpClient, err := newHTTPClient(pool, true)
	check(err)
	// The claims and kid match, but this key is not in the issuer's JWKS.
	foreignKey, err := rsa.GenerateKey(rand.Reader, 2048)
	check(err)
	foreign := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": issuer.URL, "sub": childSubject, "aud": workloadAudience, "exp": future.Unix(),
	})
	foreign.Header["kid"] = "rotated"
	foreignJWT, err := foreign.SignedString(foreignKey)
	check(err)
	if _, _, err = loginToVault(ctx, httpClient, base.Endpoint, "osac/one", workloadMount, ServiceAuthRole, foreignJWT); err == nil {
		t.Fatal("untrusted signing key accepted")
	}
	controllerLease, _, err := loginToVault(ctx, httpClient, base.Endpoint, "osac", workloadMount, "lifecycle", sign(parentSubject, workloadAudience, issuer.URL, future))
	check(err)
	data.SetToken(controllerLease)
	data.SetNamespace("osac/one")
	_, err = data.KVv2("secret").Get(ctx, "probe")
	assertForbidden(err)
	for _, tc := range []struct {
		name, ns, role, sub, aud, iss string
		exp                           time.Time
	}{
		{"wrong subject", "osac", "lifecycle", childSubject, workloadAudience, issuer.URL, future},
		{"controller as tenant", "osac/one", ServiceAuthRole, parentSubject, workloadAudience, issuer.URL, future},
		{"wrong audience", "osac/one", ServiceAuthRole, childSubject, "other", issuer.URL, future},
		{"wrong issuer", "osac/one", ServiceAuthRole, childSubject, workloadAudience, "https://untrusted.invalid", future},
		{"expired", "osac/one", ServiceAuthRole, childSubject, workloadAudience, issuer.URL, time.Now().Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := loginToVault(ctx, httpClient, base.Endpoint, tc.ns, workloadMount, tc.role, sign(tc.sub, tc.aud, tc.iss, tc.exp))
			if err == nil {
				t.Fatal("unexpected successful login")
			}
		})
	}
	// Retire only this fixture's legacy mounts. Even a newly issued legacy JWT
	// must no longer be able to obtain lifecycle or tenant access.
	for _, ns := range []string{"osac/one", "osac/two", "osac/during", "osac"} {
		admin.SetNamespace(ns)
		check(admin.Sys().DisableAuthWithContext(ctx, "jwt"))
	}
	legacySrc.InvalidateTenantToken("one")
	if _, err := legacySrc.VaultToken(ctx, "one"); err == nil {
		t.Fatal("legacy tenant login still accepted after retirement")
	}
	if _, _, err := loginToVault(ctx, httpClient, base.Endpoint, "osac", "jwt", "lifecycle", sign("fixture-client", "osac-api", legacyBase.KeycloakIssuerURL, future)); err == nil {
		t.Fatal("legacy lifecycle login still accepted after retirement")
	}

}

func startTestVaultBackend(ctx context.Context, t *testing.T, binary, dir string) (*vaultapi.Client, string, string) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err)
	addr := l.Addr().String()
	check(l.Close())
	root := rand.Text()
	cmd := exec.CommandContext(ctx, binary, "server", "-dev", "-dev-tls", "-dev-tls-cert-dir="+dir, "-dev-listen-address="+addr)
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "VAULT_DEV_ROOT_TOKEN_ID=" + root, "BAO_DEV_ROOT_TOKEN_ID=" + root}
	for _, name := range []string{"VAULT_LICENSE", "VAULT_LICENSE_PATH"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	check(cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	caFile := filepath.Join(dir, "vault-ca.pem")
	var admin *vaultapi.Client
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		cfg := vaultapi.DefaultConfig()
		cfg.Address = "https://" + addr
		cfg.MaxRetries = 0
		if cfg.ConfigureTLS(&vaultapi.TLSConfig{CACert: caFile}) == nil {
			client, e := vaultapi.NewClient(cfg)
			if e == nil {
				client.SetToken(root)
				if _, e = client.Sys().HealthWithContext(ctx); e == nil {
					admin = client
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if admin == nil {
		t.Fatal("backend did not become ready with verified TLS")
	}

	return admin, addr, caFile
}

// Both test issuers use a TLS JWKS endpoint. Keep the previous verification key
// through rollover so that previously issued, unexpired JWTs remain valid.
func newTestWorkloadIssuer(t *testing.T) (*httptest.Server, func(string, string, string, time.Time) string, func(), string) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	check(err)
	kid := "first"
	publicKeys := map[string]*rsa.PublicKey{kid: &key.PublicKey}
	var mu sync.RWMutex
	sign := func(sub, aud, iss string, exp time.Time) string {
		mu.RLock()
		defer mu.RUnlock()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": iss, "sub": sub, "azp": sub, "aud": []string{aud}, "iat": time.Now().Add(-time.Minute).Unix(), "exp": exp.Unix()})
		tok.Header["kid"] = kid
		raw, e := tok.SignedString(key)
		check(e)
		return raw
	}
	testClientSecret := rand.Text()
	var issuer *httptest.Server
	issuer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer.URL, "jwks_uri": issuer.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/legacy/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer.URL + "/legacy", "jwks_uri": issuer.URL + "/keys", "token_endpoint": issuer.URL + "/legacy/token", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/legacy/token":
			if r.FormValue("client_id") != "fixture-client" || r.FormValue("client_secret") != testClientSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": sign("fixture-client", "osac-api", issuer.URL+"/legacy", time.Now().Add(5*time.Minute)), "expires_in": 300})
		case "/keys":
			mu.RLock()
			defer mu.RUnlock()
			keys := []map[string]string{}
			for id, pub := range publicKeys {
				keys = append(keys, map[string]string{"kid": id, "kty": "RSA", "use": "sig", "alg": "RS256", "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()), "n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes())})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.Close)

	rotate := func() {
		next, err := rsa.GenerateKey(rand.Reader, 2048)
		check(err)
		mu.Lock()
		key = next
		kid = "rotated"
		publicKeys[kid] = &next.PublicKey
		mu.Unlock()
	}
	return issuer, sign, rotate, testClientSecret
}
