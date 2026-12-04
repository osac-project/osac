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
	"net/http"
	"path"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

type ServiceTenantTokenSourceBuilder struct {
	workloadTokenFile        string
	logger                   *slog.Logger
	vaultAddress             string
	parentNamespace          string
	keycloakIssuerURL        string
	keycloakClientID         oauth.ClientID
	keycloakClientSecretFile string
	keycloakAudience         string
	caPool                   *trust.CertPool
}

type ServiceTenantTokenSource struct {
	logger          *slog.Logger
	vaultAddress    string
	parentNamespace string
	jwt             loginJWT
	workload        bool
	httpClient      *http.Client

	mu           sync.Mutex
	tenantTokens map[string]cachedToken

	sfGroup singleflight.Group
}

type cachedToken struct {
	token  string
	expiry time.Time
}

func NewServiceTenantTokenSource() *ServiceTenantTokenSourceBuilder {
	return &ServiceTenantTokenSourceBuilder{}
}

func (b *ServiceTenantTokenSourceBuilder) SetLogger(value *slog.Logger) *ServiceTenantTokenSourceBuilder {
	b.logger = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetVaultAddress(value string) *ServiceTenantTokenSourceBuilder {
	b.vaultAddress = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetParentNamespace(value string) *ServiceTenantTokenSourceBuilder {
	b.parentNamespace = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetKeycloakIssuerURL(value string) *ServiceTenantTokenSourceBuilder {
	b.keycloakIssuerURL = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetKeycloakClientID(value string) *ServiceTenantTokenSourceBuilder {
	b.keycloakClientID.Value = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetKeycloakClientIDFile(path string) *ServiceTenantTokenSourceBuilder {
	b.keycloakClientID.File = path
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetKeycloakClientSecretFile(path string) *ServiceTenantTokenSourceBuilder {
	b.keycloakClientSecretFile = path
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetKeycloakAudience(value string) *ServiceTenantTokenSourceBuilder {
	b.keycloakAudience = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) SetCaPool(value *trust.CertPool) *ServiceTenantTokenSourceBuilder {
	b.caPool = value
	return b
}

func (b *ServiceTenantTokenSourceBuilder) Build() (result *ServiceTenantTokenSource, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.vaultAddress == "" {
		err = errors.New("vault address is mandatory")
		return
	}
	if b.parentNamespace == "" {
		err = errors.New("parent namespace is mandatory")
		return
	}
	jwt, err := newLoginJWT(b.logger, b.workloadTokenFile, b.keycloakIssuerURL, b.keycloakClientID, b.keycloakClientSecretFile, b.keycloakAudience, b.caPool)
	if err != nil {
		return nil, err
	}
	httpClient, httpErr := newHTTPClient(b.caPool, b.workloadTokenFile != "")
	if httpErr != nil {
		err = httpErr
		return
	}

	result = &ServiceTenantTokenSource{
		logger:          b.logger,
		vaultAddress:    b.vaultAddress,
		parentNamespace: b.parentNamespace,
		jwt:             jwt,
		workload:        b.workloadTokenFile != "",
		httpClient:      httpClient,
		tenantTokens:    make(map[string]cachedToken),
	}
	return
}

func (s *ServiceTenantTokenSource) VaultToken(ctx context.Context, tenant string) (string, error) {
	if tenant == "" {
		return "", errors.New("tenant is required for service vault authentication")
	}

	if err := validatePathComponent(tenant, "tenant"); err != nil {
		return "", err
	}
	s.mu.Lock()
	if cached, ok := s.tenantTokens[tenant]; ok && time.Until(cached.expiry) > 30*time.Second {
		token := cached.token
		s.mu.Unlock()
		return token, nil
	}
	s.mu.Unlock()

	result, err, _ := s.sfGroup.Do(tenant, func() (any, error) {
		jwt, err := s.jwt(ctx)
		if err != nil {
			return "", err
		}

		mount := TenantAuthMountPath
		if s.workload {
			mount = workloadMount
		}
		namespace := path.Join(s.parentNamespace, tenant)
		vaultToken, leaseDuration, loginErr := loginToVault(
			ctx,
			s.httpClient,
			s.vaultAddress,
			namespace,
			mount,
			ServiceAuthRole,
			jwt,
		)
		if loginErr != nil {
			return "", fmt.Errorf("failed to login to vault for tenant %q: %w", tenant, loginErr)
		}

		ttl := time.Duration(leaseDuration) * time.Second
		if leaseDuration <= 0 || (s.workload && leaseDuration > workloadLeaseSeconds) {
			return "", errors.New("invalid Vault token lease duration")
		}

		s.mu.Lock()
		s.tenantTokens[tenant] = cachedToken{
			token:  vaultToken,
			expiry: time.Now().Add(ttl),
		}
		s.mu.Unlock()

		s.logger.DebugContext(ctx, "Service authenticated to vault for tenant",
			slog.String("tenant", tenant),
		)

		return vaultToken, nil
	})
	if err != nil {
		return "", err
	}
	return result.(string), nil
}

func (s *ServiceTenantTokenSource) InvalidateTenantToken(tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tenantTokens, tenant)
}
