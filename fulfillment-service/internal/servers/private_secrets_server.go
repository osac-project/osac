/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/sshkey"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const windowsUserDataSecretMaxBytes = 64 * 1024

type PrivateSecretsServerBuilder struct {
	logger              *slog.Logger
	attributionLogic    auth.AttributionLogic
	tenancyLogic        auth.TenancyLogic
	metricsRegisterer   prometheus.Registerer
	secretStore         vault.SecretStore
	filterDesc          protoreflect.MessageDescriptor
	hubSecretFetcher    HubSecretFetcher
	notificationsIssuer string
}

var _ privatev1.SecretsServer = (*PrivateSecretsServer)(nil)

type secretAccessPolicy struct {
	logger              *slog.Logger
	tenancyLogic        auth.TenancyLogic
	notificationsIssuer string
}

type PrivateSecretsServer struct {
	privatev1.UnimplementedSecretsServer

	secretAccessPolicy
	logger           *slog.Logger
	generic          *GenericServer[*privatev1.Secret]
	secretStore      vault.SecretStore
	hubSecretFetcher HubSecretFetcher
}

func NewPrivateSecretsServer() *PrivateSecretsServerBuilder {
	return &PrivateSecretsServerBuilder{}
}

func (b *PrivateSecretsServerBuilder) SetLogger(value *slog.Logger) *PrivateSecretsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateSecretsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateSecretsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateSecretsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateSecretsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateSecretsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateSecretsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateSecretsServerBuilder) SetSecretStore(value vault.SecretStore) *PrivateSecretsServerBuilder {
	b.secretStore = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateSecretsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateSecretsServerBuilder {
	b.filterDesc = value
	return b
}

// SetHubSecretFetcher sets the hub secret fetcher used to retrieve secrets from hub clusters.
// This is optional. When unset, hub secrets cannot be retrieved.
func (b *PrivateSecretsServerBuilder) SetHubSecretFetcher(value HubSecretFetcher) *PrivateSecretsServerBuilder {
	b.hubSecretFetcher = value
	return b
}

// SetNotificationsIssuer sets the trusted issuer for the osac-notifications
// client. Without it, the signing-secret reader grant never applies and the
// server treats no caller as the notifications client.
func (b *PrivateSecretsServerBuilder) SetNotificationsIssuer(value string) *PrivateSecretsServerBuilder {
	b.notificationsIssuer = value
	return b
}

func (b *PrivateSecretsServerBuilder) Build() (result *PrivateSecretsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.secretStore == nil {
		err = errors.New("secret store is mandatory")
		return
	}

	s := &PrivateSecretsServer{
		secretAccessPolicy: secretAccessPolicy{
			logger:              b.logger,
			tenancyLogic:        b.tenancyLogic,
			notificationsIssuer: b.notificationsIssuer,
		},
		logger:           b.logger,
		secretStore:      b.secretStore,
		hubSecretFetcher: b.hubSecretFetcher,
	}

	s.generic, err = NewGenericServer[*privatev1.Secret]().
		SetLogger(b.logger).
		SetService(privatev1.Secrets_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		AddAllowedTenants(auth.SharedTenant, auth.SystemTenant).
		Build()
	if err != nil {
		return
	}

	result = s
	return
}

// List fetches a list of secret objects from postgres.
// Secret data itself should never be included in the response, and users should use Get
// to fetch individual secrets with populated data.
func (s *PrivateSecretsServer) List(ctx context.Context,
	request *privatev1.SecretsListRequest) (response *privatev1.SecretsListResponse, err error) {
	request, err = s.filterProtectedSecrets(ctx, request)
	if err != nil {
		return nil, err
	}
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateSecretsServer) Get(ctx context.Context,
	request *privatev1.SecretsGetRequest) (response *privatev1.SecretsGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	if err != nil {
		return
	}

	obj := response.GetObject()
	if err = s.authorizePlatformSecretManagement(ctx, obj); err != nil {
		return
	}
	if err = s.authorizeProtectedSecret(ctx, obj, false); err != nil {
		return
	}
	if err = s.authorizeNotificationsSigningSecret(ctx, obj); err != nil {
		return
	}
	if obj.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT {
		tenant := obj.GetMetadata().GetTenant()
		project := obj.GetMetadata().GetProject()
		name := obj.GetMetadata().GetName()

		data, fetchErr := s.secretStore.Fetch(ctx, tenant, project, name)
		if fetchErr != nil {
			err = vault.ToGrpcError(fetchErr)
			return
		}

		obj.SetData(data)
	}

	if obj.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_HUB {
		if s.hubSecretFetcher == nil {
			err = grpcstatus.Errorf(grpccodes.FailedPrecondition,
				"hub secret retrieval is not configured")
			return
		}
		data, fetchErr := s.hubSecretFetcher.Fetch(ctx, obj.GetCoordinates())
		if fetchErr != nil {
			err = fetchErr
			return
		}
		if obj.GetType() == privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
			if err = validateSecretData(obj.GetType(), data); err != nil {
				return
			}
		}
		obj.SetData(data)
	}

	return
}

func (s *PrivateSecretsServer) Create(ctx context.Context,
	request *privatev1.SecretsCreateRequest) (response *privatev1.SecretsCreateResponse, err error) {

	secret := request.GetObject()

	err = s.validateSecretCreate(secret)
	if err != nil {
		return
	}
	if err = s.authorizeProtectedSecret(ctx, secret, true); err != nil {
		return
	}

	secret.SetId("")
	secret.SetDataRevision(0)

	// Default unspecified backend to Vault.
	if secret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_UNSPECIFIED {
		secret.SetBackend(privatev1.SecretBackend_SECRET_BACKEND_VAULT)
	}

	persistInVault := secret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT
	var data map[string][]byte
	if persistInVault {
		data = secret.GetData()
		secret.SetData(nil)
	}

	prepareCandidate := func(candidateCtx context.Context, _ *privatev1.Secret, candidate *privatev1.Secret) error {
		metadata := candidate.GetMetadata()
		if err := checkProtectedSecretTenant(candidateCtx, metadata); err != nil {
			return err
		}
		if authErr := s.authorizeProtectedSecret(candidateCtx, candidate, true); authErr != nil {
			return authErr
		}
		if requiresVaultSecretBackend(metadata.GetTenant(), metadata.GetProject()) &&
			candidate.GetBackend() != privatev1.SecretBackend_SECRET_BACKEND_VAULT {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"Secrets in tenant %q project %q must use the Vault backend", metadata.GetTenant(), metadata.GetProject())
		}
		if metadata.GetTenant() != auth.SharedTenant ||
			candidate.GetType() != privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
			return nil
		}
		if authErr := s.authorizePlatformSecretManagement(candidateCtx, candidate); authErr != nil {
			return authErr
		}
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"SSH public-key Secrets cannot be created in the shared tenant")
	}

	create := func(opCtx context.Context) error {
		if createErr := s.generic.CreateWithCandidatePreparation(opCtx, request, &response, prepareCandidate); createErr != nil {
			return createErr
		}
		created := response.GetObject()
		if authErr := s.authorizePlatformSecretManagement(opCtx, created); authErr != nil {
			return authErr
		}
		if !persistInVault || isDryRun(opCtx) {
			return nil
		}
		storeErr := s.secretStore.Store(
			opCtx,
			created.GetMetadata().GetTenant(),
			created.GetMetadata().GetProject(),
			created.GetMetadata().GetName(),
			data,
		)
		return vault.ToGrpcError(storeErr)
	}

	err = s.withSavepoint(ctx, create)
	if err != nil {
		response = nil
	}
	return
}

func requiresVaultSecretBackend(tenant, project string) bool {
	return tenant == auth.SharedTenant || tenant == auth.SystemTenant ||
		auth.IsInReservedSystemProjectScope(tenant, project)
}

func (s *PrivateSecretsServer) Update(ctx context.Context,
	request *privatev1.SecretsUpdateRequest) (response *privatev1.SecretsUpdateResponse, err error) {
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	getRequest := &privatev1.SecretsGetRequest{}
	getRequest.SetId(id)
	var getResponse *privatev1.SecretsGetResponse
	err = s.generic.Get(ctx, getRequest, &getResponse)
	if err != nil {
		return
	}

	existingSecret := getResponse.GetObject()
	if err = s.authorizePlatformSecretManagement(ctx, existingSecret); err != nil {
		return
	}
	if err = s.authorizeProtectedSecret(ctx, existingSecret, true); err != nil {
		return
	}

	genericRequest := request
	if existingSecret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT {
		if err = validateSecretDataMask(request.GetUpdateMask()); err != nil {
			return
		}
		genericRequest = vaultSecretUpdateRequest(request)
	}

	update := func(opCtx context.Context) error {
		if err := checkProtectedSecretTenant(opCtx, existingSecret.GetMetadata()); err != nil {
			return err
		}

		var (
			storeInVault bool
			mergedData   map[string][]byte
			vaultSecret  *privatev1.Secret
			vaultVersion int
		)

		prepare := func(ctx context.Context, current, candidate *privatev1.Secret) error {
			if mask := request.GetUpdateMask(); mask != nil && len(mask.GetPaths()) == 0 {
				return nil
			}
			if current.GetBackend() != existingSecret.GetBackend() {
				return grpcstatus.Error(grpccodes.Aborted, "secret backend changed while preparing update; retry")
			}
			if err := validateSecretImmutability(candidate, request.GetUpdateMask(), current); err != nil {
				return err
			}
			candidate.SetDataRevision(current.GetDataRevision())
			dataPaths := secretDataPaths(request.GetUpdateMask())

			if current.GetBackend() != privatev1.SecretBackend_SECRET_BACKEND_VAULT ||
				len(dataPaths) == 0 {
				return s.validateSecretUpdate(ctx, candidate, request.GetUpdateMask(), current)
			}

			vaultSecret = current

			if dataPaths[0] == "data" {
				mergedData = request.GetObject().GetData()
				storeInVault = len(mergedData) > 0
			} else {
				vaultData, version, fetchErr := s.secretStore.FetchWithVersion(ctx,
					current.GetMetadata().GetTenant(),
					current.GetMetadata().GetProject(),
					current.GetMetadata().GetName())
				if fetchErr != nil {
					return vault.ToGrpcError(fetchErr)
				}
				vaultVersion = version

				mergedData = make(map[string][]byte, len(vaultData))
				for key, value := range vaultData {
					mergedData[key] = value
				}
				for _, path := range dataPaths {
					key := strings.TrimPrefix(path, "data.")
					if value, present := request.GetObject().GetData()[key]; present {
						mergedData[key] = value
					} else {
						delete(mergedData, key)
					}
				}
				storeInVault = true
			}
			candidate.SetData(mergedData)

			if err := s.validateSecretUpdate(ctx, candidate, request.GetUpdateMask(), current); err != nil {
				return err
			}
			if err := s.generic.validator.Validate(candidate); err != nil {
				return grpcstatus.Errorf(grpccodes.InvalidArgument, "validation failed: %s", err)
			}

			candidate.SetData(nil)
			if storeInVault && !isDryRun(ctx) {
				if dataPaths[0] == "data" {
					version, fetchErr := s.secretStore.FetchVersion(ctx,
						current.GetMetadata().GetTenant(),
						current.GetMetadata().GetProject(),
						current.GetMetadata().GetName())
					switch {
					case fetchErr == nil:
						vaultVersion = version
					case !vault.IsSecretNotFound(fetchErr):
						return vault.ToGrpcError(fetchErr)
					}
				}
				candidate.SetDataRevision(current.GetDataRevision() + 1)
			}
			return nil
		}

		if err := s.generic.UpdateWithCandidatePreparation(opCtx, genericRequest, &response, prepare); err != nil {
			return err
		}

		if !storeInVault || isDryRun(opCtx) {
			return nil
		}
		storeErr := s.secretStore.StoreCAS(
			opCtx,
			vaultSecret.GetMetadata().GetTenant(),
			vaultSecret.GetMetadata().GetProject(),
			vaultSecret.GetMetadata().GetName(),
			mergedData,
			vaultVersion,
		)
		return vault.ToGrpcError(storeErr)
	}

	err = s.withSavepoint(ctx, update)
	if err != nil {
		response = nil
	}
	return
}

func (s *PrivateSecretsServer) Delete(ctx context.Context,
	request *privatev1.SecretsDeleteRequest) (response *privatev1.SecretsDeleteResponse, err error) {
	// Report errors to the transaction so that post-DB failures (e.g. Vault delete) trigger rollback.
	tx, txErr := database.TxFromContext(ctx)
	if txErr == nil {
		defer tx.ReportError(&err)
	}

	getRequest := &privatev1.SecretsGetRequest{}
	getRequest.SetId(request.GetId())
	var getResponse *privatev1.SecretsGetResponse
	err = s.generic.Get(ctx, getRequest, &getResponse)
	if err != nil {
		return
	}
	obj := getResponse.GetObject()
	if err = s.authorizePlatformSecretManagement(ctx, obj); err != nil {
		return
	}
	if err = s.authorizeProtectedSecret(ctx, obj, true); err != nil {
		return
	}

	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}

	if obj != nil && obj.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT {
		tenant := obj.GetMetadata().GetTenant()
		project := obj.GetMetadata().GetProject()
		name := obj.GetMetadata().GetName()

		deleteErr := s.secretStore.Delete(ctx, tenant, project, name)
		if deleteErr != nil {
			err = vault.ToGrpcError(deleteErr)
			return
		}
	}

	return
}

// authorizePlatformSecretManagement requires universal tenant scope to read or mutate shared and
// system Secrets. Shared metadata remains listable for template references;
// system metadata is hidden by tenant visibility filtering.
func (p *secretAccessPolicy) authorizePlatformSecretManagement(ctx context.Context, secret *privatev1.Secret) error {
	if secret == nil {
		return nil
	}
	tenant := secret.GetMetadata().GetTenant()
	if tenant != auth.SharedTenant && tenant != auth.SystemTenant {
		return nil
	}
	allowed, err := p.canManagePlatformSecrets(ctx)
	if err != nil {
		return err
	}
	if !allowed {
		return grpcstatus.Errorf(
			grpccodes.PermissionDenied,
			"%s Secrets can only be read or managed by platform administrators and controllers", tenant,
		)
	}
	return nil
}

func (p *secretAccessPolicy) canManagePlatformSecrets(ctx context.Context) (bool, error) {
	assignable, err := p.tenancyLogic.DetermineAssignableTenants(ctx)
	if err != nil {
		return false, grpcstatus.Errorf(grpccodes.Internal, "failed to determine platform Secret access")
	}
	return assignable.Universal(), nil
}

func (p *secretAccessPolicy) canReadAllProtectedSecrets(ctx context.Context) (bool, error) {
	if auth.IsAAPSecretReader(ctx) || auth.IsNotificationsClient(ctx, p.notificationsIssuer) {
		return false, nil
	}
	return p.canManageTenantSystemSecrets(ctx)
}

func (p *secretAccessPolicy) canManageTenantSystemSecrets(ctx context.Context) (bool, error) {
	if auth.IsControllerServiceAccount(ctx) {
		return true, nil
	}
	return p.canManagePlatformSecrets(ctx)
}

// authorizeNotificationsSigningSecret limits the notifications client's
// Secrets/Get to the webhook signing Secret referenced by a live
// NotificationSubscription. Every other Secret in every tenant is denied,
// including unprotected VALUE Secrets.
func (p *secretAccessPolicy) authorizeNotificationsSigningSecret(ctx context.Context,
	secret *privatev1.Secret) error {
	if secret == nil || !auth.IsNotificationsClient(ctx, p.notificationsIssuer) {
		return nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		p.logger.ErrorContext(ctx, "Failed to resolve the transaction for the signing Secret authorization",
			slog.String("secret_id", secret.GetId()),
			slog.Any("error", err),
		)
		return grpcstatus.Error(grpccodes.Internal, "failed to authorize the signing Secret read")
	}
	var exists bool
	err = tx.QueryRow(ctx,
		`select exists(
			select 1 from notification_subscriptions
			where deletion_timestamp = 'epoch'
				and data #>> '{status,signing_secret,id}' = $1
		)`, secret.GetId()).Scan(&exists)
	if err != nil {
		p.logger.ErrorContext(ctx, "Failed to probe the subscription signing Secret reference",
			slog.String("secret_id", secret.GetId()),
			slog.Any("error", err),
		)
		return grpcstatus.Error(grpccodes.Internal, "failed to authorize the signing Secret read")
	}
	if !exists {
		return grpcstatus.Errorf(grpccodes.PermissionDenied,
			"the notifications client can only read webhook signing Secrets: secret %q is not referenced by a live subscription",
			secret.GetId())
	}
	return nil
}

// filterProtectedSecrets removes all secret classes that ordinary callers must
// not discover through List. The object-level authorization remains necessary
// because callers can request a protected object directly by ID.
func (s *PrivateSecretsServer) filterProtectedSecrets(ctx context.Context,
	request *privatev1.SecretsListRequest) (*privatev1.SecretsListRequest, error) {
	canManageTenantSystem, err := s.canManageTenantSystemSecrets(ctx)
	if err != nil {
		return nil, err
	}
	canReadAllCredentials := canManageTenantSystem &&
		!auth.IsAAPSecretReader(ctx) && !auth.IsNotificationsClient(ctx, s.notificationsIssuer)
	if canReadAllCredentials {
		return request, nil
	}

	if filter := request.GetFilter(); filter != "" {
		if err := validateCELSyntax(filter); err != nil {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid filter: %s", err)
		}
	}

	request = proto.Clone(request).(*privatev1.SecretsListRequest)
	filters := make([]string, 0, 2)
	if !canReadAllCredentials {
		protectedFilter := fmt.Sprintf("this.type != %d && this.type != %d",
			privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL,
			privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL,
		)
		subject, present := auth.SubjectFromContextOK(ctx)
		if present {
			var tenants []string
			for _, tenant := range subject.TenantAdminTenants {
				if tenant != auth.SystemTenant && tenant != auth.SharedTenant && subject.Tenants.Contains(tenant) {
					tenants = append(tenants, fmt.Sprintf("%q", tenant))
				}
			}
			if len(tenants) > 0 {
				protectedFilter = fmt.Sprintf("(%s) || this.metadata.tenant in [%s]",
					protectedFilter, strings.Join(tenants, ", "))
			}
		}
		filters = append(filters, fmt.Sprintf("(%s)", protectedFilter))
	}
	if !canManageTenantSystem {
		filters = append(filters, fmt.Sprintf("(this.metadata.tenant == '%s' || this.metadata.tenant == '%s' || (this.metadata.project != '%s' && !this.metadata.project.startsWith('%s.')))",
			auth.SharedTenant, auth.SystemTenant, auth.SystemProjectName, auth.SystemProjectName,
		))
	}
	protectedFilter := strings.Join(filters, " && ")
	if filter := request.GetFilter(); filter != "" {
		protectedFilter = fmt.Sprintf("(%s) && (%s)", filter, protectedFilter)
	}
	request.SetFilter(protectedFilter)
	return request, nil
}

func (p *secretAccessPolicy) authorizeProtectedSecret(ctx context.Context,
	secret *privatev1.Secret, mutate bool) error {
	if secret != nil && auth.IsInReservedSystemProjectScope(
		secret.GetMetadata().GetTenant(), secret.GetMetadata().GetProject(),
	) {
		allowed, err := p.canManageTenantSystemSecrets(ctx)
		if err != nil {
			return err
		}
		if !allowed {
			return grpcstatus.Error(grpccodes.PermissionDenied,
				"tenant system-project Secrets can only be read or managed by platform administrators and controllers")
		}
	}

	if !isProtectedSecret(secret) {
		return nil
	}

	if !mutate {
		if !auth.IsAAPSecretReader(ctx) && auth.IsTenantAdmin(ctx, secret.GetMetadata().GetTenant()) {
			return nil
		}
		allowed, err := p.canReadAllProtectedSecrets(ctx)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		return grpcstatus.Error(grpccodes.PermissionDenied,
			"protected Secrets can only be read by tenant admins and managed by platform administrators or controllers")
	}
	allowed, err := p.canManageTenantSystemSecrets(ctx)
	if err != nil {
		return err
	}
	if !allowed {
		return grpcstatus.Error(grpccodes.PermissionDenied,
			"protected Secrets can only be read by tenant admins and managed by platform administrators or controllers")
	}
	return nil
}

func isProtectedSecret(secret *privatev1.Secret) bool {
	if secret == nil {
		return false
	}
	return secret.GetType() == privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL || secret.GetType() == privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL
}

func checkProtectedSecretTenant(ctx context.Context, metadata *privatev1.Metadata) error {
	tenant := metadata.GetTenant()
	if !auth.IsInReservedSystemProjectScope(tenant, metadata.GetProject()) {
		return nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	var deleting bool
	err = tx.QueryRow(ctx, `select deletion_timestamp <> 'epoch' from tenants where id = $1`, tenant).Scan(&deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "tenant '%s' no longer exists", tenant)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return grpcstatus.FromContextError(err).Err()
	case err != nil:
		return grpcstatus.Errorf(grpccodes.Internal, "failed to check deletion status of tenant '%s'", tenant)
	case deleting:
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "tenant '%s' is being deleted", tenant)
	default:
		return nil
	}
}

func (s *PrivateSecretsServer) withSavepoint(ctx context.Context, operation func(context.Context) error) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return operation(ctx)
	}
	return tx.Savepoint(ctx, operation)
}

func (s *PrivateSecretsServer) Signal(ctx context.Context,
	request *privatev1.SecretsSignalRequest) (response *privatev1.SecretsSignalResponse, err error) {
	getRequest := &privatev1.SecretsGetRequest{}
	getRequest.SetId(request.GetId())
	var getResponse *privatev1.SecretsGetResponse
	if err = s.generic.Get(ctx, getRequest, &getResponse); err != nil {
		return
	}
	if err = s.authorizePlatformSecretManagement(ctx, getResponse.GetObject()); err != nil {
		return
	}
	if err = s.authorizeProtectedSecret(ctx, getResponse.GetObject(), true); err != nil {
		return
	}
	err = s.generic.Signal(ctx, request, &response)
	return
}

func (s *PrivateSecretsServer) validateSecretCreate(secret *privatev1.Secret) error {
	if secret == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "secret is mandatory")
	}
	if secret.GetMetadata() == nil || secret.GetMetadata().GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'metadata.name' is required")
	}
	if secret.GetType() == privatev1.SecretType_SECRET_TYPE_UNSPECIFIED {
		secret.SetType(privatev1.SecretType_SECRET_TYPE_OPAQUE)
	}
	switch secret.GetBackend() {
	case privatev1.SecretBackend_SECRET_BACKEND_HUB:
		if secret.GetType() == privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"secret type %s does not support the HUB backend", secret.GetType())
		}
		if err := s.validateHubSecretCreate(secret); err != nil {
			return err
		}
	default:
		return validateSecretData(secret.GetType(), secret.GetData())
	}

	return nil
}

func (s *PrivateSecretsServer) validateHubSecretCreate(secret *privatev1.Secret) error {
	if len(secret.GetCoordinates()) == 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'coordinates' is required when backend is HUB")
	}
	for _, key := range []string{CoordinateHubID, CoordinateNamespace, CoordinateSecretName} {
		if secret.GetCoordinates()[key] == "" {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"coordinate %q is required when backend is HUB", key)
		}
	}
	if len(secret.GetData()) > 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'data' must be empty when backend is HUB")
	}
	return nil
}

func validateSecretDataMask(mask *fieldmaskpb.FieldMask) error {
	for _, path := range mask.GetPaths() {
		normalized := normalizeFieldMaskPath(path)
		if normalized != "data" && !strings.HasPrefix(normalized, "data.") {
			continue
		}
		// Match the reference validator's restrictions on scalar map-key paths.
		parts := strings.Split(path, ".")
		if len(parts) > 2 || parts[0] != "data" ||
			(len(parts) == 2 && (parts[1] == "" || strings.IndexFunc(parts[1], unicode.IsSpace) >= 0)) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"unsupported data mask path %q: expected 'data' or 'data.<key>'",
				path)
		}
	}
	return nil
}

// vaultSecretUpdateRequest adapts per-key data masks for generic validation and persistence.
func vaultSecretUpdateRequest(request *privatev1.SecretsUpdateRequest) *privatev1.SecretsUpdateRequest {
	if request.GetUpdateMask() == nil {
		return request
	}
	genericRequest := proto.Clone(request).(*privatev1.SecretsUpdateRequest)
	paths := make([]string, 0, len(request.GetUpdateMask().GetPaths()))
	dataSelected := false
	for _, path := range request.GetUpdateMask().GetPaths() {
		if path == "data" || strings.HasPrefix(path, "data.") {
			if dataSelected {
				continue
			}
			path = "data"
			dataSelected = true
		}
		paths = append(paths, path)
	}
	genericRequest.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: paths})
	genericRequest.GetObject().SetData(selectedSecretData(
		genericRequest.GetObject().GetData(),
		request.GetUpdateMask(),
	))
	return genericRequest
}

// secretDataPaths returns the update-mask paths that select secret data.
// A nil mask means full replacement, so it selects the whole data field.
// An exact data path also selects the whole field and takes precedence over child paths.
func secretDataPaths(mask *fieldmaskpb.FieldMask) []string {
	if mask == nil {
		return []string{"data"}
	}

	paths := make([]string, 0, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		if path == "data" {
			return []string{"data"}
		}
		if strings.HasPrefix(path, "data.") {
			paths = append(paths, path)
		}
	}
	return paths
}

func selectedSecretData(data map[string][]byte, mask *fieldmaskpb.FieldMask) map[string][]byte {
	paths := secretDataPaths(mask)
	if len(paths) == 0 || paths[0] == "data" {
		return data
	}
	selected := make(map[string][]byte, len(paths))
	for _, path := range paths {
		key := strings.TrimPrefix(path, "data.")
		if value, present := data[key]; present {
			selected[key] = value
		}
	}
	return selected
}

func validateSecretImmutability(newSecret *privatev1.Secret,
	updateMask *fieldmaskpb.FieldMask, existingSecret *privatev1.Secret) error {
	backendUpdated := updateMask == nil || updateIncludesField(updateMask, "backend")
	if backendUpdated && newSecret.GetBackend() != existingSecret.GetBackend() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'backend' is immutable and cannot be changed from '%s' to '%s'",
			existingSecret.GetBackend(), newSecret.GetBackend())
	}
	typeUpdated := updateMask == nil || len(updateMask.GetPaths()) == 0 ||
		updateIncludesField(updateMask, "type")
	if typeUpdated && newSecret.GetType() != existingSecret.GetType() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'type' is immutable and cannot be changed from '%s' to '%s'",
			existingSecret.GetType(), newSecret.GetType())
	}

	dataUpdated := updateMask == nil || len(updateMask.GetPaths()) == 0 ||
		updateIncludesField(updateMask, "data")
	if !dataUpdated {
		return nil
	}
	if existingSecret.GetType() == privatev1.SecretType_SECRET_TYPE_USER_DATA ||
		existingSecret.GetType() == privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'data' is immutable for secrets of type %s", existingSecret.GetType())
	}
	return nil
}

func (s *PrivateSecretsServer) validateSecretUpdate(_ context.Context,
	newSecret *privatev1.Secret, updateMask *fieldmaskpb.FieldMask, existingSecret *privatev1.Secret) error {
	if err := validateSecretImmutability(newSecret, updateMask, existingSecret); err != nil {
		return err
	}
	dataUpdated := updateMask == nil || len(updateMask.GetPaths()) == 0 ||
		updateIncludesField(updateMask, "data")
	if !dataUpdated {
		return nil
	}
	if existingSecret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_HUB && len(newSecret.GetData()) > 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'data' must be empty when backend is HUB")
	}
	if existingSecret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_HUB {
		return nil
	}
	return validateSecretData(existingSecret.GetType(), newSecret.GetData())
}

func validateSecretData(secretType privatev1.SecretType, data map[string][]byte) error {
	key := ""
	switch secretType {
	case privatev1.SecretType_SECRET_TYPE_OPAQUE, privatev1.SecretType_SECRET_TYPE_UNSPECIFIED, privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL:
		return nil
	case privatev1.SecretType_SECRET_TYPE_PULL_SECRET:
		key = ".dockerconfigjson"
	case privatev1.SecretType_SECRET_TYPE_KUBECONFIG:
		key = "kubeconfig"
	case privatev1.SecretType_SECRET_TYPE_USER_DATA, privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA:
		key = "userdata"
	case privatev1.SecretType_SECRET_TYPE_VALUE:
		key = "value"
	case privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY:
		key = "public_key"
	case privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL:
		key = "client_secret"
	default:
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'type' has unknown value %d", secretType)
	}
	if len(data[key]) == 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"secret type %s requires a non-empty data[%q] entry", secretType, key)
	}
	if secretType == privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
		if err := sshkey.ValidateSSHKeySecretData(secretType, data); err != nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"secret type %s has invalid data[%q]: %s", secretType, key, err)
		}
	}
	if secretType == privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA {
		return validateWindowsUserDataSecret(data[key], isPureXMLNoDTD)
	}
	return nil
}

// validateWindowsUserDataSecret checks size and XML after validateSecretData
// has enforced the required non-empty userdata key.
func validateWindowsUserDataSecret(value []byte, xmlValidator func([]byte) error) error {
	if len(value) > windowsUserDataSecretMaxBytes {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"secret type %s data[%q] exceeds the maximum of %d bytes",
			privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, userDataSecretDataKey,
			windowsUserDataSecretMaxBytes)
	}
	if err := xmlValidator(value); err != nil {
		return mapWindowsXMLValidationError(err, fmt.Sprintf("secret type %s data[%q]",
			privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, userDataSecretDataKey))
	}
	return nil
}
