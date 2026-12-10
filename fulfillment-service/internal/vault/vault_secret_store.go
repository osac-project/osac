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
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"

	vaultapi "github.com/hashicorp/vault/api"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

// SecretStore defines the interface for storing and retrieving secret data from a Vault-compatible
// backend. Implementations are expected to handle per-tenant namespace isolation.
//
//go:generate mockgen -destination=vault_secret_store_mock.go -package=vault . SecretStore
type SecretStore interface {
	Store(ctx context.Context, tenant, project, name string, data map[string][]byte) error
	StoreCAS(ctx context.Context, tenant, project, name string, data map[string][]byte, version int) error
	Fetch(ctx context.Context, tenant, project, name string) (map[string][]byte, error)
	FetchWithVersion(ctx context.Context, tenant, project, name string) (map[string][]byte, int, error)
	FetchVersion(ctx context.Context, tenant, project, name string) (int, error)
	Delete(ctx context.Context, tenant, project, name string) error
}

type VaultSecretStoreBuilder struct {
	logger          *slog.Logger
	address         string
	tlsServerName   string
	tokenSource     TenantTokenSource
	parentNamespace string
	kvMountPath     string
	caPool          *trust.CertPool
}

type VaultSecretStore struct {
	logger          *slog.Logger
	client          *vaultapi.Client
	tokenSource     TenantTokenSource
	parentNamespace string
	kvMountPath     string
}

func NewVaultSecretStore() *VaultSecretStoreBuilder {
	return &VaultSecretStoreBuilder{
		kvMountPath: "secret",
	}
}

func (b *VaultSecretStoreBuilder) SetLogger(value *slog.Logger) *VaultSecretStoreBuilder {
	b.logger = value
	return b
}

func (b *VaultSecretStoreBuilder) SetAddress(value string) *VaultSecretStoreBuilder {
	b.address = value
	return b
}

// SetTLSServerName sets the server name used to verify the Vault TLS certificate.
func (b *VaultSecretStoreBuilder) SetTLSServerName(value string) *VaultSecretStoreBuilder {
	b.tlsServerName = value
	return b
}

func (b *VaultSecretStoreBuilder) SetTokenSource(value TenantTokenSource) *VaultSecretStoreBuilder {
	b.tokenSource = value
	return b
}

func (b *VaultSecretStoreBuilder) SetParentNamespace(value string) *VaultSecretStoreBuilder {
	b.parentNamespace = value
	return b
}

func (b *VaultSecretStoreBuilder) SetKVMountPath(value string) *VaultSecretStoreBuilder {
	b.kvMountPath = value
	return b
}

func (b *VaultSecretStoreBuilder) SetCaPool(value *trust.CertPool) *VaultSecretStoreBuilder {
	b.caPool = value
	return b
}

func (b *VaultSecretStoreBuilder) Build() (result *VaultSecretStore, err error) {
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

	config := vaultapi.DefaultConfig()
	config.Address = b.address

	if b.caPool != nil || b.tlsServerName != "" {
		transport, ok := config.HttpClient.Transport.(*http.Transport)
		if !ok {
			err = errors.New("unexpected transport type from vault default config")
			return
		}
		cloned := transport.Clone()
		if b.caPool != nil {
			cloned.TLSClientConfig.RootCAs = b.caPool.Pool()
		}
		if b.tlsServerName != "" {
			cloned.TLSClientConfig.ServerName = b.tlsServerName
		}
		config.HttpClient.Transport = cloned
	}

	client, err := vaultapi.NewClient(config)
	if err != nil {
		err = fmt.Errorf("failed to create vault client: %w", err)
		return
	}

	result = &VaultSecretStore{
		logger:          b.logger,
		client:          client,
		tokenSource:     b.tokenSource,
		parentNamespace: b.parentNamespace,
		kvMountPath:     b.kvMountPath,
	}
	return
}

func (s *VaultSecretStore) Store(ctx context.Context, tenant, project, name string,
	data map[string][]byte) error {
	return s.store(ctx, tenant, project, name, data)
}

// StoreCAS writes only if the current Vault version matches version; zero requires a new path.
func (s *VaultSecretStore) StoreCAS(ctx context.Context, tenant, project, name string,
	data map[string][]byte, version int) error {
	return s.store(ctx, tenant, project, name, data, vaultapi.WithCheckAndSet(version))
}

func (s *VaultSecretStore) store(ctx context.Context, tenant, project, name string,
	data map[string][]byte, opts ...vaultapi.KVOption) error {
	if err := validatePathComponent(tenant, "tenant"); err != nil {
		return err
	}
	if project != "" {
		if err := validatePathComponent(project, "project"); err != nil {
			return err
		}
	}
	if err := validatePathComponent(name, "name"); err != nil {
		return err
	}

	client, err := s.tenantClient(ctx, tenant)
	if err != nil {
		return err
	}

	vaultData := make(map[string]any, len(data))
	for k, v := range data {
		vaultData[k] = base64.StdEncoding.EncodeToString(v)
	}

	secretPath := s.secretPath(project, name)
	_, err = client.KVv2(s.kvMountPath).Put(ctx, secretPath, vaultData, opts...)
	if err != nil {
		// If permission denied, the cached token may be stale (e.g., tenant namespace
		// was deleted and recreated). Invalidate the token and retry once.
		if isPermissionDeniedError(err) {
			s.logger.DebugContext(ctx, "Permission denied, invalidating cached token and retrying",
				slog.String("tenant", tenant),
			)
			s.tokenSource.InvalidateTenantToken(tenant)

			// Retry with a fresh token
			client, retryErr := s.tenantClient(ctx, tenant)
			if retryErr != nil {
				return retryErr
			}
			_, err = client.KVv2(s.kvMountPath).Put(ctx, secretPath, vaultData, opts...)
		}

		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to store secret in vault",
				slog.String("tenant", tenant),
				slog.String("error_code", grpcstatus.Code(ToGrpcError(err)).String()),
			)
			return fmt.Errorf("failed to store secret in vault: %w", err)
		}
	}

	return nil
}

func (s *VaultSecretStore) Fetch(ctx context.Context, tenant, project, name string) (
	map[string][]byte, error) {
	data, _, err := s.FetchWithVersion(ctx, tenant, project, name)
	return data, err
}

// FetchWithVersion returns the data and KV version from the same Vault snapshot.
func (s *VaultSecretStore) FetchWithVersion(ctx context.Context, tenant, project, name string) (
	map[string][]byte, int, error) {
	if err := validatePathComponent(tenant, "tenant"); err != nil {
		return nil, 0, err
	}
	if project != "" {
		if err := validatePathComponent(project, "project"); err != nil {
			return nil, 0, err
		}
	}
	if err := validatePathComponent(name, "name"); err != nil {
		return nil, 0, err
	}

	client, err := s.tenantClient(ctx, tenant)
	if err != nil {
		return nil, 0, err
	}

	secretPath := s.secretPath(project, name)
	secret, err := client.KVv2(s.kvMountPath).Get(ctx, secretPath)
	if err != nil {
		// If permission denied, the cached token may be stale (e.g., tenant namespace
		// was deleted and recreated). Invalidate the token and retry once.
		if isPermissionDeniedError(err) {
			s.logger.DebugContext(ctx, "Permission denied, invalidating cached token and retrying",
				slog.String("tenant", tenant),
			)
			s.tokenSource.InvalidateTenantToken(tenant)

			// Retry with a fresh token
			client, retryErr := s.tenantClient(ctx, tenant)
			if retryErr != nil {
				return nil, 0, retryErr
			}
			secret, err = client.KVv2(s.kvMountPath).Get(ctx, secretPath)
		}

		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to fetch secret from vault",
				slog.String("tenant", tenant),
				slog.String("path", secretPath),
				slog.Any("error", err),
			)
			return nil, 0, fmt.Errorf("failed to fetch secret from vault: %w", err)
		}
	}

	if secret.VersionMetadata == nil || secret.VersionMetadata.Version < 1 {
		return nil, 0, fmt.Errorf("missing or invalid secret version in vault response")
	}

	result := make(map[string][]byte, len(secret.Data))
	for k, v := range secret.Data {
		str, ok := v.(string)
		if !ok {
			return nil, 0, fmt.Errorf("unexpected type for secret data key %q: %T", k, v)
		}
		decoded, decodeErr := base64.StdEncoding.DecodeString(str)
		if decodeErr != nil {
			return nil, 0, fmt.Errorf("failed to decode secret data key %q: %w", k, decodeErr)
		}
		result[k] = decoded
	}

	return result, secret.VersionMetadata.Version, nil
}

// FetchVersion reads the current KV version without fetching secret data.
// Missing paths return an error; deleted versions retain their current version.
func (s *VaultSecretStore) FetchVersion(ctx context.Context, tenant, project, name string) (int, error) {
	if err := validatePathComponent(tenant, "tenant"); err != nil {
		return 0, err
	}
	if project != "" {
		if err := validatePathComponent(project, "project"); err != nil {
			return 0, err
		}
	}
	if err := validatePathComponent(name, "name"); err != nil {
		return 0, err
	}

	client, err := s.tenantClient(ctx, tenant)
	if err != nil {
		return 0, err
	}

	secretPath := s.secretPath(project, name)
	metadata, err := client.KVv2(s.kvMountPath).GetMetadata(ctx, secretPath)
	if isPermissionDeniedError(err) {
		s.logger.DebugContext(ctx, "Permission denied, invalidating cached token and retrying",
			slog.String("tenant", tenant),
		)
		s.tokenSource.InvalidateTenantToken(tenant)
		client, retryErr := s.tenantClient(ctx, tenant)
		if retryErr != nil {
			return 0, retryErr
		}
		metadata, err = client.KVv2(s.kvMountPath).GetMetadata(ctx, secretPath)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to fetch secret metadata from vault: %w", err)
	}
	return metadata.CurrentVersion, nil
}

func (s *VaultSecretStore) Delete(ctx context.Context, tenant, project, name string) error {
	if err := validatePathComponent(tenant, "tenant"); err != nil {
		return err
	}
	if project != "" {
		if err := validatePathComponent(project, "project"); err != nil {
			return err
		}
	}
	if err := validatePathComponent(name, "name"); err != nil {
		return err
	}

	client, err := s.tenantClient(ctx, tenant)
	if err != nil {
		return err
	}

	secretPath := s.secretPath(project, name)
	err = client.KVv2(s.kvMountPath).DeleteMetadata(ctx, secretPath)
	if err != nil {
		// If permission denied, the cached token may be stale (e.g., tenant namespace
		// was deleted and recreated). Invalidate the token and retry once.
		if isPermissionDeniedError(err) {
			s.logger.DebugContext(ctx, "Permission denied, invalidating cached token and retrying",
				slog.String("tenant", tenant),
			)
			s.tokenSource.InvalidateTenantToken(tenant)

			// Retry with a fresh token
			client, retryErr := s.tenantClient(ctx, tenant)
			if retryErr != nil {
				return retryErr
			}
			err = client.KVv2(s.kvMountPath).DeleteMetadata(ctx, secretPath)
		}

		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to delete secret from vault",
				slog.String("tenant", tenant),
				slog.String("path", secretPath),
				slog.Any("error", err),
			)
			return fmt.Errorf("failed to delete secret from vault: %w", err)
		}
	}

	return nil
}

func (s *VaultSecretStore) tenantClient(ctx context.Context, tenant string) (*vaultapi.Client, error) {
	token, err := s.tokenSource.VaultToken(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("failed to obtain vault token: %w", err)
	}
	client, err := s.client.Clone()
	if err != nil {
		return nil, fmt.Errorf("failed to clone vault client: %w", err)
	}
	client.SetToken(token)
	client.SetNamespace(path.Join(s.parentNamespace, tenant))
	return client, nil
}

func (s *VaultSecretStore) secretPath(project, name string) string {
	if project != "" {
		return path.Join(project, name)
	}
	return name
}

var pathComponentRegexp = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]*[a-zA-Z0-9])?$`)

func validatePathComponent(value, label string) error {
	if value == "" {
		return fmt.Errorf("%s is mandatory", label)
	}
	if !pathComponentRegexp.MatchString(value) {
		return fmt.Errorf("%s contains invalid characters", label)
	}
	return nil
}
