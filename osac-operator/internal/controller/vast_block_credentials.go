/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/volumecontext"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	vastSecretProviderLabel = "osac.openshift.io/storage-provider"
	vastSecretBackendLabel  = "osac.openshift.io/storage-backend-id"
	vastSecretAliasLabel    = "osac.openshift.io/storage-config-alias"
)

var errVASTBlockBinding = errors.New("VAST block volume has no matching recorded backend binding")

// readBlockTenantCreds verifies the original catalog selection and current
// preparation before allowing a block RPC. The binding compares target
// identity, not credentials, so an in-place credential rotation is allowed.
func (p *VastVendorProvisioner) readBlockTenantCreds(
	ctx context.Context, backends StorageBackendsClient, tenant, selection string,
) (tenantCreds, string, error) {
	backendID, fingerprint, ok := strings.Cut(selection, "/")
	if !ok || backendID == "" || fingerprint == "" || tenant == "" ||
		len(validation.IsValidLabelValue(backendID)) != 0 || len(validation.IsValidLabelValue(tenant)) != 0 {
		return tenantCreds{}, "", errors.New("VAST block volume has no valid backend selection")
	}
	if backends == nil {
		return tenantCreds{}, "", errors.New("VAST block storage backend lookup is unavailable")
	}
	response, err := backends.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: backendID}.Build())
	if err != nil {
		return tenantCreds{}, "", errors.New("cannot read the selected VAST block storage backend")
	}
	backend := response.GetObject()
	spec := backend.GetSpec()
	if backend.GetId() != backendID || backend.GetMetadata().HasDeletionTimestamp() ||
		spec.GetProvider() != storageProviderVAST || volumecontext.Fingerprint(spec.GetEndpoint(), tenant) != fingerprint {
		return tenantCreds{}, "", errors.New("selected VAST block storage backend no longer matches the original selection")
	}
	// AAP uses an endpoint without the optional URL scheme or trailing slash.
	// Normalize that same address for comparison while preserving the CSI client
	// and its transport configuration.
	catalogAddress := strings.TrimRight(spec.GetEndpoint(), "/")
	if scheme, address, hasScheme := strings.Cut(catalogAddress, "://"); hasScheme && (scheme == httpsScheme || scheme == "http") {
		catalogAddress = address
	}
	if strings.Contains(catalogAddress, "://") {
		return tenantCreds{}, "", errors.New("selected VAST block storage backend endpoint is invalid")
	}
	catalogEndpoint, err := normalizeVASTManagementEndpoint(catalogAddress)
	if err != nil {
		return tenantCreds{}, "", errors.New("selected VAST block storage backend endpoint is invalid")
	}

	secret, err := p.getBlockBackendSecret(ctx, tenant, backendID)
	if err != nil {
		return tenantCreds{}, "", err
	}
	creds := tenantCredsFromSecret(secret)
	vastTenantID := string(secret.Data["vast_tenant_id"])
	if strings.TrimSpace(creds.username) == "" || strings.TrimSpace(creds.password) == "" ||
		(strings.TrimSpace(creds.vipPoolName) == "" && strings.TrimSpace(creds.vipPoolFQDN) == "") {
		return tenantCreds{}, "", errors.New("VAST block backend Secret is incomplete")
	}
	tenantID, idErr := strconv.ParseUint(vastTenantID, 10, 64)
	uidHash, hashErr := hex.DecodeString(creds.uidHash)
	if idErr != nil || tenantID == 0 || hashErr != nil || len(uidHash) != 4 {
		return tenantCreds{}, "", errors.New("VAST block backend Secret tenant identity is invalid")
	}
	secretEndpoint, err := normalizeVASTManagementEndpoint(creds.vastEndpoint)
	if err != nil || creds.vastEndpoint != secretEndpoint || secretEndpoint != catalogEndpoint {
		return tenantCreds{}, "", errors.New("VAST block backend Secret endpoint does not match the original selection")
	}
	expected := volumecontext.Fingerprint(selection, secret.Namespace, secret.Name, string(secret.UID), vastTenantID, creds.uidHash)
	return creds, expected, nil
}

// getBlockBackendSecret uses the hub API reader and scope from the installed
// operator. Both the exact label match and the returned identity must hold.
func (p *VastVendorProvisioner) getBlockBackendSecret(ctx context.Context, tenant, backendID string) (*corev1.Secret, error) {
	secrets := &corev1.SecretList{}
	if err := p.reader.List(ctx, secrets, client.InNamespace(p.configNamespace), client.MatchingLabels{
		osacTenantKey:           tenant,
		vastSecretProviderLabel: storageProviderVAST,
		vastSecretBackendLabel:  backendID,
	}); err != nil {
		return nil, errors.New("cannot list VAST block backend Secrets")
	}
	if len(secrets.Items) != 1 {
		return nil, errors.New("VAST block backend requires exactly one matching Secret")
	}
	secret := &secrets.Items[0]
	_, alias := secret.Labels[vastSecretAliasLabel]
	if alias || secret.Name == "vast-tenant-config-"+tenant || !secret.DeletionTimestamp.IsZero() ||
		secret.Namespace != p.configNamespace || secret.Labels[osacTenantKey] != tenant ||
		secret.Labels[vastSecretProviderLabel] != storageProviderVAST ||
		secret.Labels[vastSecretBackendLabel] != backendID ||
		secret.UID == "" || secret.Type != corev1.SecretTypeOpaque || string(secret.Data["storage_provider_type"]) != storageProviderVAST {
		return nil, errors.New("VAST block backend Secret has conflicting identity")
	}
	return secret, nil
}
