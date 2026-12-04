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
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/credentialfile"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

const (
	workloadMode         = "workload"
	prepareMode          = "prepare"
	workloadMount        = "osac-workload"
	workloadAudience     = "osac-vault"
	workloadLeaseSeconds = 600
)

type loginJWT func(context.Context) (string, error)

// newLoginJWT keeps only the projected path in workload mode. There is no
// discovery or client credentials fallback if a rotated token is unavailable.
func newLoginJWT(logger *slog.Logger, tokenFile, issuer string, id oauth.ClientID, secretFile, audience string, ca *trust.CertPool) (loginJWT, error) {
	if tokenFile != "" {
		return func(context.Context) (string, error) { return credentialfile.Read(tokenFile, "workload JWT") }, nil
	}
	if issuer == "" {
		return nil, errors.New("keycloak issuer URL is mandatory")
	}
	if err := id.Validate("keycloak client ID"); err != nil {
		return nil, err
	}
	if secretFile == "" {
		return nil, errors.New("keycloak client secret file is mandatory")
	}
	store, err := auth.NewMemoryTokenStore().SetLogger(logger).Build()
	if err != nil {
		return nil, err
	}
	source, err := oauth.NewTokenSource().
		SetLogger(logger).
		SetFlow(oauth.CredentialsFlow).
		SetIssuer(issuer).
		SetClientId(id.Value).
		SetClientIdFile(id.File).
		SetClientSecretFile(secretFile).
		SetAudience(audience).
		SetCaPool(ca).
		SetStore(store).
		Build()
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (string, error) {
		token, err := source.Token(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to obtain keycloak token: %w", err)
		}
		return token.Access, nil
	}, nil
}

// WorkloadTrust is used by the controller when configuring child JWT mounts.
// The issuer CA is independent of the CA used for Fulfillment-to-Vault TLS.
type WorkloadTrust struct{ Issuer, JWKSURL, Namespace, CAFile string }

func validHTTPS(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func (w WorkloadTrust) validate() error {
	if !validHTTPS(w.Issuer) || (w.JWKSURL != "" && !validHTTPS(w.JWKSURL)) {
		return errors.New("workload issuer and optional JWKS URL must be HTTPS URLs")
	}
	if len(validation.IsDNS1123Label(w.Namespace)) != 0 {
		return errors.New("workload namespace must be a Kubernetes namespace name")
	}
	return nil
}

func (w WorkloadTrust) config(ca string) map[string]any {
	cfg := map[string]any{"bound_issuer": w.Issuer, "jwt_supported_algs": []string{"RS256"}}
	if w.JWKSURL != "" {
		cfg["jwks_url"] = w.JWKSURL
		if ca != "" {
			cfg["jwks_ca_pem"] = ca
		}
	} else {
		cfg["oidc_discovery_url"] = w.Issuer
		if ca != "" {
			cfg["oidc_discovery_ca_pem"] = ca
		}
	}
	return cfg
}

func (w WorkloadTrust) role() map[string]any {
	return map[string]any{
		"role_type":              "jwt",
		"user_claim":             "sub",
		"bound_subject":          "system:serviceaccount:" + w.Namespace + ":fulfillment-vault-grpc",
		"bound_audiences":        []string{workloadAudience},
		"token_policies":         []string{TenantKVAccessPolicy},
		"token_ttl":              workloadLeaseSeconds,
		"token_explicit_max_ttl": workloadLeaseSeconds,
		"clock_skew_leeway":      -1,
		"expiration_leeway":      -1,
		"not_before_leeway":      -1,
	}
}
