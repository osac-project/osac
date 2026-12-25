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
	"strings"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

const (
	TenantAuthMountPath  = "jwt"
	ServiceAuthRole      = "service-access"
	TenantKVAccessPolicy = "tenant-kv-access"

	namespaceCleanupPollInterval = 250 * time.Millisecond
	namespaceCleanupPollTimeout  = 2 * time.Second
)

// ErrNamespaceCleanupPending indicates that the polling deadline elapsed before removal was confirmed.
var ErrNamespaceCleanupPending = errors.New("vault namespace cleanup is still pending")

// LifecycleClient manages tenant namespace lifecycle in a Vault-compatible secret store.
// Implementations handle creating and configuring per-tenant namespaces with KV v2
// and Transit secret engines, JWT auth methods, policies, and roles.
//
//go:generate mockgen -destination=vault_lifecycle_mock.go -package=vault . LifecycleClient
type LifecycleClient interface {
	// EnsureTenantNamespace creates a tenant namespace with KV v2, Transit, JWT auth, policy, and role.
	// Each step is idempotent — "already exists" errors are tolerated.
	EnsureTenantNamespace(ctx context.Context, tenantName string) error

	// DeleteTenantNamespace requests deletion and returns success when the tenant namespace no longer exists.
	// The operation is idempotent. An error wrapping ErrNamespaceCleanupPending means another check is needed.
	DeleteTenantNamespace(ctx context.Context, tenantName string) error
}

type VaultLifecycleClientBuilder struct {
	logger            *slog.Logger
	address           string
	tokenSource       TokenSource
	parentNamespace   string
	kvMountPath       string
	transitMountPath  string
	keycloakIssuerURL string
	keycloakAudience  string
	serviceClientID   oauth.ClientID
	caPool            *trust.CertPool
	caPEM             string
}

type VaultLifecycleClient struct {
	logger            *slog.Logger
	client            *vaultapi.Client
	tokenSource       TokenSource
	parentNamespace   string
	kvMountPath       string
	transitMountPath  string
	keycloakIssuerURL string
	keycloakAudience  string
	serviceClientID   oauth.ClientID
	caPEM             string
}

func NewVaultLifecycleClient() *VaultLifecycleClientBuilder {
	return &VaultLifecycleClientBuilder{
		kvMountPath:      "secret",
		transitMountPath: "transit",
		keycloakAudience: "osac-api",
	}
}

func (b *VaultLifecycleClientBuilder) SetLogger(value *slog.Logger) *VaultLifecycleClientBuilder {
	b.logger = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetAddress(value string) *VaultLifecycleClientBuilder {
	b.address = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetTokenSource(value TokenSource) *VaultLifecycleClientBuilder {
	b.tokenSource = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetParentNamespace(value string) *VaultLifecycleClientBuilder {
	b.parentNamespace = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetKVMountPath(value string) *VaultLifecycleClientBuilder {
	b.kvMountPath = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetTransitMountPath(value string) *VaultLifecycleClientBuilder {
	b.transitMountPath = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetKeycloakIssuerURL(value string) *VaultLifecycleClientBuilder {
	b.keycloakIssuerURL = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetKeycloakAudience(value string) *VaultLifecycleClientBuilder {
	b.keycloakAudience = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetCaPool(value *trust.CertPool) *VaultLifecycleClientBuilder {
	b.caPool = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetServiceClientID(value string) *VaultLifecycleClientBuilder {
	b.serviceClientID.Value = value
	return b
}

func (b *VaultLifecycleClientBuilder) SetServiceClientIDFile(path string) *VaultLifecycleClientBuilder {
	b.serviceClientID.File = path
	return b
}

func (b *VaultLifecycleClientBuilder) SetCaPEM(value string) *VaultLifecycleClientBuilder {
	b.caPEM = value
	return b
}

func (b *VaultLifecycleClientBuilder) Build() (result *VaultLifecycleClient, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.address == "" {
		err = errors.New("address is mandatory")
		return
	}
	if b.tokenSource == nil {
		err = errors.New("token source is mandatory")
		return
	}
	if b.parentNamespace == "" {
		err = errors.New("parent namespace is mandatory")
		return
	}
	if b.keycloakIssuerURL == "" {
		err = errors.New("keycloak issuer URL is mandatory")
		return
	}
	if err = b.serviceClientID.Validate("service client ID"); err != nil {
		return
	}
	if err = validatePathComponent(b.kvMountPath, "KV mount path"); err != nil {
		return
	}
	if err = validatePathComponent(b.transitMountPath, "Transit mount path"); err != nil {
		return
	}
	if b.transitMountPath == b.kvMountPath {
		err = errors.New("transit mount path must differ from KV mount path")
		return
	}

	config := vaultapi.DefaultConfig()
	config.Address = b.address

	if b.caPool != nil {
		transport, ok := config.HttpClient.Transport.(*http.Transport)
		if !ok {
			err = errors.New("unexpected transport type from vault default config")
			return
		}
		cloned := transport.Clone()
		cloned.TLSClientConfig.RootCAs = b.caPool.Pool()
		config.HttpClient.Transport = cloned
	}

	client, clientErr := vaultapi.NewClient(config)
	if clientErr != nil {
		err = fmt.Errorf("failed to create vault client: %w", clientErr)
		return
	}

	result = &VaultLifecycleClient{
		logger:            b.logger,
		client:            client,
		tokenSource:       b.tokenSource,
		parentNamespace:   b.parentNamespace,
		kvMountPath:       b.kvMountPath,
		transitMountPath:  b.transitMountPath,
		keycloakIssuerURL: b.keycloakIssuerURL,
		keycloakAudience:  b.keycloakAudience,
		serviceClientID:   b.serviceClientID,
		caPEM:             b.caPEM,
	}
	return
}

func (c *VaultLifecycleClient) EnsureTenantNamespace(ctx context.Context, tenantName string) error {
	if err := validatePathComponent(tenantName, "tenant name"); err != nil {
		return err
	}

	serviceID, err := c.serviceClientID.Resolve()
	if err != nil {
		return fmt.Errorf("resolve client ID for tenant Vault role: %w", err)
	}

	parentClient, err := c.parentClient(ctx)
	if err != nil {
		return fmt.Errorf("failed to create parent namespace client: %w", err)
	}

	tenantClient, err := c.tenantClient(ctx, tenantName)
	if err != nil {
		return fmt.Errorf("failed to create tenant namespace client: %w", err)
	}

	if err := c.createNamespace(ctx, parentClient, tenantName); err != nil {
		return err
	}
	if err := c.mountKV(ctx, tenantClient, tenantName); err != nil {
		return err
	}
	if tenantName != auth.SharedTenant {
		if err := c.mountTransit(ctx, tenantClient, tenantName); err != nil {
			return err
		}
	}
	if err := c.enableJWTAuth(ctx, tenantClient, tenantName); err != nil {
		return err
	}
	if err := c.configureJWTAuth(ctx, tenantClient, tenantName); err != nil {
		return err
	}
	if err := c.createPolicy(ctx, tenantClient, tenantName); err != nil {
		return err
	}
	if err := c.createRole(ctx, tenantClient, tenantName, serviceID); err != nil {
		return err
	}
	// The identifier is not a secret, and recording it shows which identity a
	// re-bind picked up.
	c.logger.DebugContext(ctx, "Tenant Vault role bound to client ID",
		slog.String("tenant", tenantName),
		slog.String("client_id", serviceID),
	)

	c.logger.InfoContext(ctx, "Tenant vault namespace provisioned",
		slog.String("tenant", tenantName),
		slog.String("namespace", path.Join(c.parentNamespace, tenantName)),
	)
	return nil
}

func (c *VaultLifecycleClient) DeleteTenantNamespace(ctx context.Context, tenantName string) error {
	if err := validatePathComponent(tenantName, "tenant name"); err != nil {
		return err
	}

	parentClient, err := c.parentClient(ctx)
	if err != nil {
		return fmt.Errorf("failed to create parent namespace client: %w", err)
	}

	logical := parentClient.Logical()
	namespacePath := "sys/namespaces/" + tenantName
	_, err = logical.DeleteWithContext(ctx, namespacePath)
	if err != nil && !isNotFoundError(err) {
		return fmt.Errorf("failed to delete namespace %q: %w", tenantName, err)
	}

	// OpenBao can acknowledge DELETE while namespace cleanup is still running.
	pollCtx, cancel := context.WithTimeoutCause(ctx, namespaceCleanupPollTimeout, ErrNamespaceCleanupPending)
	defer cancel()
	err = wait.PollUntilContextCancel(pollCtx, namespaceCleanupPollInterval, true,
		func(ctx context.Context) (bool, error) {
			response, err := logical.ReadRawWithContext(ctx, namespacePath)
			remaining, err := logical.ParseRawResponseAndCloseBody(response, err)
			if err != nil {
				return false, err
			}
			return response.StatusCode == http.StatusNotFound && remaining == nil, nil
		},
	)
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(pollCtx), ErrNamespaceCleanupPending) {
		return fmt.Errorf("namespace %q: %w", tenantName, ErrNamespaceCleanupPending)
	}
	if err != nil {
		return fmt.Errorf("failed to verify deletion of namespace %q: %w", tenantName, err)
	}

	c.logger.InfoContext(ctx, "Tenant vault namespace deleted",
		slog.String("tenant", tenantName),
		slog.String("namespace", path.Join(c.parentNamespace, tenantName)),
	)
	return nil
}

func (c *VaultLifecycleClient) createNamespace(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	_, err := client.Logical().WriteWithContext(ctx,
		fmt.Sprintf("sys/namespaces/%s", tenantName), nil)
	if err != nil && !isAlreadyExistsError(err) {
		return fmt.Errorf("failed to create namespace %q: %w", tenantName, err)
	}
	return nil
}

func (c *VaultLifecycleClient) mountKV(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	return c.mountEngine(ctx, client, tenantName, c.kvMountPath, &vaultapi.MountInput{
		Type:    "kv",
		Options: map[string]string{"version": "2"},
	})
}

func (c *VaultLifecycleClient) mountTransit(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	return c.mountEngine(ctx, client, tenantName, c.transitMountPath, &vaultapi.MountInput{Type: "transit"})
}

func (c *VaultLifecycleClient) mountEngine(ctx context.Context, client *vaultapi.Client,
	tenantName, mountPath string, input *vaultapi.MountInput) error {
	err := client.Sys().MountWithContext(ctx, mountPath, input)
	if err == nil {
		return nil
	}
	if !isAlreadyExistsError(err) {
		return mountProvisioningError("mount", input.Type, tenantName, err)
	}

	// Reuse an occupied path only when its engine and required options match.
	mounts, err := client.Sys().ListMountsWithContext(ctx)
	if err != nil {
		return mountProvisioningError("inspect mount", input.Type, tenantName, err)
	}
	mount := mounts[mountPath+"/"]
	if mount == nil || mount.Type != input.Type {
		return fmt.Errorf("%s mount path %q for tenant %q is occupied by another engine; configure a different %s mount path", input.Type, mountPath, tenantName, input.Type)
	}
	for key, value := range input.Options {
		if mount.Options[key] != value {
			return fmt.Errorf("%s mount path %q for tenant %q has incompatible options; configure a different %s mount path", input.Type, mountPath, tenantName, input.Type)
		}
	}
	return nil
}

// Provider response bodies can contain sensitive data. Report the operation and
// HTTP status without including the body or request credentials.
func mountProvisioningError(operation, engine, tenantName string, err error) error {
	if response, ok := errors.AsType[*vaultapi.ResponseError](err); ok {
		return fmt.Errorf("failed to %s %s for tenant %q (HTTP %d); verify lifecycle mount permissions and backend availability", operation, engine, tenantName, response.StatusCode)
	}
	return fmt.Errorf("failed to %s %s for tenant %q; verify backend connectivity and TLS configuration", operation, engine, tenantName)
}

func (c *VaultLifecycleClient) enableJWTAuth(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	err := client.Sys().EnableAuthWithOptionsWithContext(ctx, TenantAuthMountPath, &vaultapi.EnableAuthOptions{
		Type: "jwt",
	})
	if err != nil && !isAlreadyExistsError(err) {
		return fmt.Errorf("failed to enable JWT auth for tenant %q: %w", tenantName, err)
	}
	if err != nil {
		// The path is taken: reuse it only when it already holds the JWT method.
		auths, err := client.Sys().ListAuthWithContext(ctx)
		if err != nil {
			return fmt.Errorf("failed to list auth methods for tenant %q: %w", tenantName, err)
		}
		if auth := auths[TenantAuthMountPath+"/"]; auth == nil || auth.Type != "jwt" {
			return fmt.Errorf("auth path %q of tenant %q does not hold the jwt method", TenantAuthMountPath, tenantName)
		}
	}
	return nil
}

func (c *VaultLifecycleClient) configureJWTAuth(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	config := map[string]any{
		"oidc_discovery_url": c.keycloakIssuerURL,
		"default_role":       ServiceAuthRole,
	}
	if c.caPEM != "" {
		config["oidc_discovery_ca_pem"] = c.caPEM
	}
	_, err := client.Logical().WriteWithContext(ctx, fmt.Sprintf("auth/%s/config", TenantAuthMountPath), config)
	if err != nil {
		return fmt.Errorf("failed to configure JWT auth for tenant %q: %w", tenantName, err)
	}
	return nil
}

func (c *VaultLifecycleClient) createPolicy(ctx context.Context, client *vaultapi.Client,
	tenantName string) error {
	policy := fmt.Sprintf(`path "%s/data/*" {
  capabilities = ["create", "read", "update", "delete", "list"]
}
path "%s/metadata/*" {
  capabilities = ["read", "delete", "list"]
}`, c.kvMountPath, c.kvMountPath)

	err := client.Sys().PutPolicyWithContext(ctx, TenantKVAccessPolicy, policy)
	if err != nil {
		return fmt.Errorf("failed to create policy for tenant %q: %w", tenantName, err)
	}
	return nil
}

func (c *VaultLifecycleClient) createRole(ctx context.Context, client *vaultapi.Client,
	tenantName, serviceID string) error {
	_, err := client.Logical().WriteWithContext(ctx,
		fmt.Sprintf("auth/%s/role/%s", TenantAuthMountPath, ServiceAuthRole), map[string]any{
			"role_type":       "jwt",
			"bound_audiences": []string{c.keycloakAudience},
			"bound_claims": map[string]any{
				"azp": []string{serviceID},
			},
			"user_claim": "azp",
			"policies":   []string{TenantKVAccessPolicy},
		})
	if err != nil {
		return fmt.Errorf("failed to create role for tenant %q: %w", tenantName, err)
	}
	return nil
}

func (c *VaultLifecycleClient) parentClient(ctx context.Context) (*vaultapi.Client, error) {
	token, err := c.tokenSource.VaultToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to obtain vault token: %w", err)
	}
	client, err := c.client.Clone()
	if err != nil {
		return nil, fmt.Errorf("failed to clone vault client: %w", err)
	}
	client.SetToken(token)
	client.SetNamespace(c.parentNamespace)
	return client, nil
}

func (c *VaultLifecycleClient) tenantClient(ctx context.Context, tenantName string) (*vaultapi.Client, error) {
	token, err := c.tokenSource.VaultToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to obtain vault token: %w", err)
	}
	client, err := c.client.Clone()
	if err != nil {
		return nil, fmt.Errorf("failed to clone vault client: %w", err)
	}
	client.SetToken(token)
	client.SetNamespace(path.Join(c.parentNamespace, tenantName))
	return client, nil
}

func isAlreadyExistsError(err error) bool {
	var respErr *vaultapi.ResponseError
	// OpenBao answers an occupied path with 409; Vault uses 400 and a message.
	if errors.As(err, &respErr) && respErr.StatusCode == http.StatusConflict {
		return true
	}
	if errors.As(err, &respErr) && respErr.StatusCode == http.StatusBadRequest {
		body := strings.Join(respErr.Errors, " ")
		return strings.Contains(body, "already exists") ||
			strings.Contains(body, "existing mount") ||
			strings.Contains(body, "path is already in use")
	}
	return false
}

func isNotFoundError(err error) bool {
	var respErr *vaultapi.ResponseError
	if errors.As(err, &respErr) && respErr.StatusCode == http.StatusNotFound {
		return true
	}
	return false
}
