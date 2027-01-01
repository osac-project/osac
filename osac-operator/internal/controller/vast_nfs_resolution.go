/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"sort"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/storagebackend"
)

const (
	storageProviderVAST        = "vast"
	storageProtocolNFS         = "nfs"
	vastNFSVolumeLookupTimeout = 10 * time.Second
)

// VASTNFSSecretsClient is the SecretsService surface used by VAST NFS
// reconciliation and Volume operations.
type VASTNFSSecretsClient interface {
	vastNFSSecretsClient
}

type tenantVASTNFSPreparationResolution struct {
	// Configs exists only in reconcile-local memory. Callers may use its
	// presence as readiness evidence, but must not add values to context, AAP
	// inputs, Kubernetes resources or logs.
	Configs map[string]VASTNFSConfig
	// DelegatedBackends identifies endpoint-only OSAC-managed VAST backends
	// serving at least one NFS tier. They do not use the legacy hub Secret.
	DelegatedBackends map[string]struct{}
	UnreadyBackends   map[string]struct{}
	// BackendLookupUnavailable distinguishes a failed Fulfillment backend lookup
	// from a missing or invalid tenant preparation Secret.
	BackendLookupUnavailable map[string]struct{}
	// PreparationReadUnavailable lists backends whose preparation Secret could
	// not be read because of a transient SecretsService error, as opposed to a
	// Secret that is missing or invalid.
	PreparationReadUnavailable map[string]struct{}
}

// transientlyUnready reports whether a backend is unready only because a
// lookup failed. Such a backend is retried, never treated as unprepared.
func (p *tenantVASTNFSPreparationResolution) transientlyUnready() bool {
	return p != nil && (len(p.BackendLookupUnavailable) > 0 || len(p.PreparationReadUnavailable) > 0)
}

// isTransientVASTNFSPreparationError reports whether a preparation lookup
// failed for a reason that a retry can fix: SecretsService was unreachable,
// timed out or refused the operator. A missing Secret (NotFound) and invalid
// content or configuration (FailedPrecondition, InvalidArgument) are not
// transient.
func isTransientVASTNFSPreparationError(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Aborted,
		codes.ResourceExhausted, codes.Internal, codes.Unknown,
		codes.Unauthenticated, codes.PermissionDenied:
		return true
	default:
		return false
	}
}

// resolveTenantVASTNFSPreparations resolves VAST NFS preparation once per
// endpoint-only backend during tenant reconciliation. Backends with their own
// credentials retain the existing shared-connection path.
func resolveTenantVASTNFSPreparations(
	ctx context.Context,
	tenantName string,
	tiers []provisioning.TierDefinition,
	backends StorageBackendsClient,
	secrets VASTNFSSecretsClient,
) *tenantVASTNFSPreparationResolution {
	result := &tenantVASTNFSPreparationResolution{
		Configs:                    make(map[string]VASTNFSConfig),
		DelegatedBackends:          make(map[string]struct{}),
		UnreadyBackends:            make(map[string]struct{}),
		BackendLookupUnavailable:   make(map[string]struct{}),
		PreparationReadUnavailable: make(map[string]struct{}),
	}

	backendIDs := make(map[string]struct{})
	for _, tier := range tiers {
		if tier.Provider == storageProviderVAST && tier.Protocol == storageProtocolNFS && tier.BackendID != "" {
			backendIDs[tier.BackendID] = struct{}{}
		}
	}
	if len(backendIDs) == 0 {
		return result
	}

	ids := make([]string, 0, len(backendIDs))
	for id := range backendIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		if backends == nil {
			result.UnreadyBackends[id] = struct{}{}
			result.BackendLookupUnavailable[id] = struct{}{}
			continue
		}
		response, err := backends.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: id}.Build())
		if err != nil || response == nil || response.GetObject() == nil {
			// If backend ownership or credential mode cannot be confirmed,
			// withhold this backend from the delegated path. Do not expose
			// upstream error text in readiness messages.
			result.DelegatedBackends[id] = struct{}{}
			result.UnreadyBackends[id] = struct{}{}
			result.BackendLookupUnavailable[id] = struct{}{}
			continue
		}
		backend := response.GetObject()
		if !isOSACManagedVASTNFSBackend(backend) {
			continue
		}

		result.DelegatedBackends[id] = struct{}{}
		if secrets == nil {
			result.UnreadyBackends[id] = struct{}{}
			continue
		}
		config, err := ResolveVASTNFSConfig(ctx, secrets, tenantName, backend)
		if err != nil || config.NFSAddress == "" {
			result.UnreadyBackends[id] = struct{}{}
			if err != nil && isTransientVASTNFSPreparationError(err) {
				result.PreparationReadUnavailable[id] = struct{}{}
			}
			continue
		}
		result.Configs[id] = config
	}

	return result
}

func isOSACManagedVASTNFSBackend(backend *privatev1.StorageBackend) bool {
	return backend != nil &&
		backend.GetSpec().GetProvider() == storageProviderVAST &&
		!storagebackend.HasRetiredOwnershipField(backend.GetSpec()) &&
		!hasBackendCredentialSource(backend.GetSpec().GetCredentials())
}

func hasBackendCredentialSource(credentials *privatev1.StorageBackendCredentials) bool {
	return credentials != nil && (credentials.GetUsername() != "" ||
		credentials.GetPassword() != "" || credentials.GetPasswordSecret() != nil)
}

// resolveVASTNFSVolumeConfig selects the tier's current backend and resolves
// its preparation. Backend pinning across Volume operations is deferred.
func resolveVASTNFSVolumeConfig(
	ctx context.Context,
	tiers StorageTiersLister,
	backends StorageBackendsClient,
	secrets VASTNFSSecretsClient,
	tenantName string,
	tierName string,
) (string, VASTNFSConfig, error) {
	if tiers == nil {
		return "", VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "storage tier lookup is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, vastNFSVolumeLookupTimeout)
	defer cancel()

	filter := "this.metadata.name == " + strconv.Quote(tierName)
	limit := int32(2)
	response, err := tiers.List(ctx, privatev1.StorageTiersListRequest_builder{
		Filter: &filter,
		Limit:  &limit,
	}.Build())
	if err != nil {
		return "", VASTNFSConfig{}, status.Error(codes.Unavailable, "cannot resolve the storage tier for VAST NFS volume")
	}
	if response == nil {
		return "", VASTNFSConfig{}, status.Error(codes.Unavailable, "storage tier lookup returned no response")
	}
	items := response.GetItems()
	if response.GetTotal() > 1 || len(items) > 1 {
		return "", VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS volume tier is ambiguous")
	}
	if len(items) != 1 || items[0].GetMetadata().GetName() != tierName {
		return "", VASTNFSConfig{}, status.Error(codes.NotFound, "VAST NFS volume tier was not found")
	}
	if items[0].GetSpec().GetProtocol() != privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS {
		return "", VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS volume tier does not use NFS")
	}
	associations := items[0].GetSpec().GetBackends()
	if len(associations) == 0 || associations[0].GetBackendId() == "" {
		return "", VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS volume tier has no registered backend")
	}
	backendID := associations[0].GetBackendId()
	if backends == nil {
		return backendID, VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "storage backend lookup is unavailable")
	}
	backendResponse, err := backends.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: backendID}.Build())
	if err != nil || backendResponse == nil || backendResponse.GetObject() == nil {
		return backendID, VASTNFSConfig{}, status.Error(codes.Unavailable, "cannot resolve the registered VAST backend")
	}
	backend := backendResponse.GetObject()
	if backend.GetSpec().GetProvider() != storageProviderVAST {
		return backendID, VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS volume tier references a non-VAST backend")
	}
	if storagebackend.HasRetiredOwnershipField(backend.GetSpec()) {
		return backendID, VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS volume provisioning requires an OSAC-managed backend")
	}
	if hasBackendCredentialSource(backend.GetSpec().GetCredentials()) {
		return backendID, VASTNFSConfig{}, status.Error(codes.FailedPrecondition,
			"VAST NFS volume provisioning does not support backend-wide credentials; use the tenant/backend preparation Secret")
	}
	config, err := ResolveVASTNFSConfig(ctx, secrets, tenantName, backend)
	if err != nil {
		if status.Code(err) == codes.DeadlineExceeded {
			return backendID, VASTNFSConfig{}, status.Error(codes.Unavailable, "VAST NFS preparation lookup timed out")
		}
		return backendID, VASTNFSConfig{}, err
	}
	if config.NFSAddress == "" {
		return backendID, VASTNFSConfig{}, status.Error(codes.FailedPrecondition, "VAST NFS preparation must provide endpoints.data as a DNS name; VIP pool names are not supported")
	}
	return backendID, config, nil
}

// isTerminalVASTNFSResolutionError identifies configuration and request errors
// that cannot become valid through a timed retry. A missing preparation Secret
// is different: tenant onboarding may add it later, so that case remains
// retryable. Service availability and other transient lookup errors also retry.
func isTerminalVASTNFSResolutionError(err error) bool {
	if err == nil || isVASTNFSPreparationSecretNotFound(err) {
		return false
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound,
		codes.PermissionDenied, codes.Unauthenticated, codes.Unimplemented:
		return true
	default:
		return false
	}
}
