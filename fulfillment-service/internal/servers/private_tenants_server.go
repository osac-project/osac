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
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	tenantcontroller "github.com/osac-project/osac/fulfillment-service/internal/controllers/tenant"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const defaultRoleField = "spec.default_role"

type PrivateTenantsServerBuilder struct {
	logger              *slog.Logger
	attributionLogic    auth.AttributionLogic
	tenancyLogic        auth.TenancyLogic
	metricsRegisterer   prometheus.Registerer
	filterDesc          protoreflect.MessageDescriptor
	onboardingProjector *tenantcontroller.TenantOnboardingStatusProjector
}

var _ privatev1.TenantsServer = (*PrivateTenantsServer)(nil)

type PrivateTenantsServer struct {
	privatev1.UnimplementedTenantsServer
	logger              *slog.Logger
	generic             *GenericServer[*privatev1.Tenant]
	dao                 *dao.GenericDAO[*privatev1.Tenant]
	secretsDao          *dao.GenericDAO[*privatev1.Secret]
	rolesDao            *dao.GenericDAO[*privatev1.Role]
	guards              *networkingGuards
	onboardingProjector *tenantcontroller.TenantOnboardingStatusProjector
}

func NewPrivateTenantsServer() *PrivateTenantsServerBuilder {
	return &PrivateTenantsServerBuilder{}
}

func (b *PrivateTenantsServerBuilder) SetLogger(value *slog.Logger) *PrivateTenantsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateTenantsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateTenantsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateTenantsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateTenantsServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer used to register the metrics for the underlying database
// access objects. This is optional. If not set, no metrics will be recorded.
func (b *PrivateTenantsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateTenantsServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateTenantsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateTenantsServerBuilder {
	b.filterDesc = value
	return b
}

// SetOnboardingProjector sets the calculator used to project private
// onboarding conditions for Cloud Provider Admin reads.
func (b *PrivateTenantsServerBuilder) SetOnboardingProjector(
	value *tenantcontroller.TenantOnboardingStatusProjector,
) *PrivateTenantsServerBuilder {
	b.onboardingProjector = value
	return b
}

func (b *PrivateTenantsServerBuilder) Build() (result *PrivateTenantsServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	// Create the generic server:
	generic, err := NewGenericServer[*privatev1.Tenant]().
		SetLogger(b.logger).
		SetService(privatev1.Tenants_ServiceDesc.ServiceName).
		SetTableName("tenants").
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}

	// Create the DAO:
	tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
		SetLogger(b.logger).
		SetTableName("tenants").
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext).
		Build()
	if err != nil {
		return
	}
	rolesDao, err := dao.NewGenericDAO[*privatev1.Role]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		Build()
	if err != nil {
		return
	}

	// Create and populate the object:
	guards, err := newNetworkingGuards(b.logger)
	if err != nil {
		return
	}
	onboardingProjector := b.onboardingProjector
	if onboardingProjector == nil {
		onboardingProjector = tenantcontroller.NewTenantOnboardingStatusProjector()
	}
	result = &PrivateTenantsServer{
		guards:              guards,
		logger:              b.logger,
		generic:             generic,
		dao:                 tenantsDao,
		secretsDao:          secretsDao,
		rolesDao:            rolesDao,
		onboardingProjector: onboardingProjector,
	}
	return
}

func (s *PrivateTenantsServer) List(ctx context.Context,
	request *privatev1.TenantsListRequest) (response *privatev1.TenantsListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	if err != nil {
		return
	}
	for i, item := range response.GetItems() {
		response.Items[i] = s.projectTenantForCaller(ctx, item)
	}
	return
}

func (s *PrivateTenantsServer) Get(ctx context.Context,
	request *privatev1.TenantsGetRequest) (response *privatev1.TenantsGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	if err != nil {
		return
	}
	response.SetObject(s.projectTenantForCaller(ctx, response.GetObject()))
	return
}

func (s *PrivateTenantsServer) projectTenantForCaller(
	ctx context.Context,
	object *privatev1.Tenant,
) *privatev1.Tenant {
	if object == nil || auth.IsControllerServiceAccount(ctx) {
		return object
	}

	projected := proto.Clone(object).(*privatev1.Tenant)
	status := projected.GetStatus()
	if status == nil {
		return projected
	}

	projectedStatus := privatev1.TenantStatus_builder{
		Onboarded: status.GetOnboarded(),
	}.Build()
	if auth.IsCloudProviderAdmin(ctx) {
		projectedStatus.SetState(status.GetState())
		projectedStatus.SetIdpTenantName(status.GetIdpTenantName())
		projectedStatus.SetBreakGlassUserId(status.GetBreakGlassUserId())
		projectedStatus.SetConditions(
			s.onboardingProjector.ProjectConditions(projected, nil, time.Now()),
		)
	}
	projected.SetStatus(projectedStatus)
	return projected
}

func (s *PrivateTenantsServer) Create(ctx context.Context,
	request *privatev1.TenantsCreateRequest) (response *privatev1.TenantsCreateResponse, err error) {
	// For tenants the name is mandatory:
	object := request.GetObject()
	metadata := object.GetMetadata()
	name := metadata.GetName()
	if name == "" {
		err = grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"field 'metadata.name' is mandatory",
		)
		return
	}

	// For tenants the identifier must be empty or equal to the name. If it is empty it will be set to the name.
	id := object.GetId()
	if id != "" && id != name {
		err = grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"field 'id' must be empty or equal to field 'metadata.name'",
		)
		return
	}
	if id == "" {
		object.SetId(name)
	}

	// The tenant of a tenant must be itself, so either empty or equal to the name. If it is empty it will be set to
	// the name.
	tenant := metadata.GetTenant()
	if tenant != "" && tenant != name {
		err = grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"field 'metadata.tenant' must be empty or equal to field 'metadata.name'",
		)
		return
	}
	if tenant == "" {
		metadata.SetTenant(name)
	}
	// Reuse is serialized before validation or any tenant mutation. The lock remains held by
	// this request transaction through the tenant INSERT.
	if err = database.CheckTenantIdentityReusable(ctx, name); err != nil {
		if errors.Is(err, database.ErrTenantIdentityRetained) {
			err = failedPreconditionWithReason(tenantIdentityRetainedReason,
				"Deleted tenant names cannot be reused on this hub. Choose a tenant name that has never been used on this hub.")
		} else {
			err = grpcstatus.Error(grpccodes.Internal, "failed to check tenant identity")
		}
		return
	}

	if err = s.validateBreakGlassCredentialsSecret(ctx, object, false); err != nil {
		return
	}

	// Domain validation is now handled by protovalidate in the interceptor
	// Delegate to the generic server:
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response, s.prepareDefaultRole)
	if err != nil {
		return
	}

	return
}

func (s *PrivateTenantsServer) Update(ctx context.Context,
	request *privatev1.TenantsUpdateRequest) (response *privatev1.TenantsUpdateResponse, err error) {
	if id := request.GetObject().GetId(); id != "" {
		if err = database.LockTenantIdentity(ctx, id); err != nil {
			return
		}
	}
	// Only validate the break-glass Secret reference when the update actually
	// touches it. Running the lookup for partial updates that omit the field
	// would perform a needless Secret resolution and mutate the request object,
	// diverging from the mask-aware behavior of the storage backends server.
	if updateIncludesField(request.GetUpdateMask(), breakGlassCredentialsSecretField) {
		if err = s.validateBreakGlassCredentialsSecret(ctx, request.GetObject(), true); err != nil {
			return
		}
	}
	// Domain validation is now handled by protovalidate after update_mask merge in generic server
	// Delegate to the generic server:
	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response, s.prepareDefaultRole)
	if err != nil {
		return
	}
	if err = s.clearStaleBreakGlassCredentialsSecretRef(ctx, response.GetObject()); err != nil {
		return
	}
	return
}

func (s *PrivateTenantsServer) prepareDefaultRole(ctx context.Context, current, candidate *privatev1.Tenant) error {
	// A public request cannot carry the private billing id, so a mask that replaces the whole spec would clear it.
	if current != nil && isPublicAPIView(ctx) && current.GetSpec().HasExternalBillingId() {
		if candidate.GetSpec() == nil {
			candidate.SetSpec(&privatev1.TenantSpec{})
		}
		candidate.GetSpec().SetExternalBillingId(current.GetSpec().GetExternalBillingId())
	}

	if current != nil && (current.GetSpec().HasExternalBillingId() != candidate.GetSpec().HasExternalBillingId() ||
		current.GetSpec().GetExternalBillingId() != candidate.GetSpec().GetExternalBillingId()) {
		tx, err := database.TxFromContext(ctx)
		if err != nil {
			return err
		}
		var hasCurrentAssignment bool
		if err = tx.QueryRow(ctx, `select exists (select 1 from tenant_billing_assignments
			where tenant = $1 and data`+currentAssignmentPredicate+`)`, current.GetId()).
			Scan(&hasCurrentAssignment); err != nil {
			s.logger.ErrorContext(ctx, "Failed to check current tenant billing assignment", slog.Any("error", err))
			return grpcstatus.Error(grpccodes.Internal, "failed to check current tenant billing assignment")
		}
		if hasCurrentAssignment {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"field 'spec.external_billing_id' cannot be changed while tenant has a current billing assignment")
		}
	}
	if candidate.GetSpec().HasExternalBillingId() && (current == nil ||
		candidate.GetSpec().GetExternalBillingId() != current.GetSpec().GetExternalBillingId()) {
		tx, err := database.TxFromContext(ctx)
		if err != nil {
			return err
		}
		var inUse bool
		if err = tx.QueryRow(ctx, `select exists (select 1 from tenants
			where id <> $1 and data #>> '{spec,external_billing_id}' = $2)
			or exists (select 1 from billing_accounts
			where data->'status'->>'external_billing_account_id' = $2)`,
			candidate.GetId(), candidate.GetSpec().GetExternalBillingId()).Scan(&inUse); err != nil {
			s.logger.ErrorContext(ctx, "Failed to check external billing ID uniqueness", slog.Any("error", err))
			return grpcstatus.Error(grpccodes.Internal, "failed to check external billing ID")
		}
		if inUse {
			return grpcstatus.Error(grpccodes.AlreadyExists,
				"field 'spec.external_billing_id' is already used by another tenant or billing account")
		}
	}
	ref := candidate.GetSpec().GetDefaultRole()
	if ref == nil || proto.Equal(current.GetSpec().GetDefaultRole(), ref) {
		return nil
	}

	role, err := s.resolveDefaultRole(ctx, candidate.GetMetadata().GetTenant(), ref)
	if err != nil {
		return err
	}
	canonicalizeResourceReference(ref, role)
	return nil
}

func (s *PrivateTenantsServer) resolveDefaultRole(ctx context.Context, tenant string, ref *privatev1.RoleReference) (*privatev1.Role, error) {
	refTenant := ref.GetTenant()
	scope := referenceScope{tenant: tenant, project: ref.GetProject()}
	if refTenant != "" {
		scope.tenant = refTenant
	}
	if scope.tenant != tenant && scope.tenant != auth.SharedTenant {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s must reference a Role in the Tenant or shared", defaultRoleField)
	}

	id, name := ref.GetId(), ref.GetName()
	allowSharedRole := refTenant == "" && scope.tenant != auth.SharedTenant
	if id == "" {
		if name == "" {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s must specify an ID or name", defaultRoleField)
		}
		resolvedID, err := s.lookupDefaultRoleID(ctx, scope, name, allowSharedRole)
		if err != nil {
			return nil, err
		}
		id = resolvedID
	}

	// Keep Role deletion serialized with the Tenant write in this transaction.
	role, err := getShareLockedReferenceResource(ctx, s.rolesDao, id)
	if err != nil {
		return nil, resourceLookupError(err, "Role", id, " in "+defaultRoleField, grpccodes.FailedPrecondition)
	}
	if err := validateDefaultRoleTarget(role, scope, name, allowSharedRole); err != nil {
		return nil, err
	}
	return role, nil
}

func validateDefaultRoleTarget(role *privatev1.Role, scope referenceScope, name string, allowSharedRole bool) error {
	metadata := role.GetMetadata()
	roleTenant := metadata.GetTenant()
	inAllowedTenant := roleTenant == scope.tenant || (allowSharedRole && roleTenant == auth.SharedTenant)
	inSelectedProject := scope.project == "" || scope.project == metadata.GetProject()
	switch {
	case !inAllowedTenant || !inSelectedProject:
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%s Role is outside the selected scope", defaultRoleField)
	case name != "" && name != metadata.GetName():
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%s ID and name identify different Roles", defaultRoleField)
	case metadata.HasDeletionTimestamp():
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "Role %q in %s is being deleted", role.GetId(), defaultRoleField)
	}
	return nil
}

func (s *PrivateTenantsServer) lookupDefaultRoleID(ctx context.Context, scope referenceScope, name string, allowSharedFallback bool) (string, error) {
	lookup := references.NewScopedDAOLookupFunc(s.rolesDao)
	result, err := lookup(ctx, scope.tenant, scope.project, "", name)
	var notFound interface{ IsNotFound() bool }
	if allowSharedFallback && errors.As(err, &notFound) && notFound.IsNotFound() {
		result, err = lookup(ctx, auth.SharedTenant, scope.project, "", name)
	}
	if err != nil {
		return "", resourceLookupError(err, "Role", name, " in "+defaultRoleField, grpccodes.FailedPrecondition)
	}
	return result.ID, nil
}

func (s *PrivateTenantsServer) Delete(ctx context.Context,
	request *privatev1.TenantsDeleteRequest) (response *privatev1.TenantsDeleteResponse, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return
	}
	defer tx.ReportError(&err)
	if request.GetId() != "" {
		if err = database.LockTenantIdentity(ctx, request.GetId()); err != nil {
			return
		}
	}

	// Lock the Tenant, so the guard and the creates in the tenant, which lock it too, run one after the other.
	if err = s.rejectDeleteWhileResourcesExist(ctx, request.GetId()); err != nil {
		return
	}
	// The tenant's unsent quota warnings reference the tenant with a foreign key
	// and have no API of their own. Remove them here, when the deletion is
	// accepted, so they cannot block the final removal of the tenant row. For
	// tenants the identifier is the name.
	if err = s.deleteQuotaOutbox(ctx, request.GetId()); err != nil {
		return
	}
	getResponse, getErr := s.dao.Get().SetId(request.GetId()).Do(ctx)
	// Delete the break-glass secret before generic.Delete so its project and
	// tenant FKs cannot deadlock teardown (projects cannot be removed while
	// the secret exists, and the tenant cannot be removed while projects exist).
	if getErr == nil {
		tenant := getResponse.GetObject()
		s.deleteBreakGlassSecret(ctx, tenant)
		if err = s.persistBreakGlassCredentialsSecretRefClear(ctx, tenant); err != nil {
			return
		}
	}
	subject := auth.SubjectFromContext(ctx)
	if subject.User != "" {
		var actor string
		if err = tx.QueryRow(ctx, `select set_config('osac.tenant_deletion_actor', $1, true)`, subject.User).Scan(&actor); err != nil {
			return
		}
	}
	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}
	return
}

func (s *PrivateTenantsServer) Signal(ctx context.Context,
	request *privatev1.TenantsSignalRequest) (response *privatev1.TenantsSignalResponse, err error) {
	if request.GetId() != "" {
		if err = database.LockTenantIdentity(ctx, request.GetId()); err != nil {
			return
		}
	}
	err = s.generic.Signal(ctx, request, &response)
	return
}

const (
	breakGlassCredentialsSecretName = "break-glass-credentials"
	// tenantIdentityRetainedReason is the stable ErrorInfo reason for a reserved deleted tenant name,
	// independent of whether the prior tenant retained billing history.
	tenantIdentityRetainedReason = "TENANT_IDENTITY_RETAINED"
)

// breakGlassCredentialsSecretField is the update-mask path guarding break-glass
// Secret reference validation on partial updates.
const breakGlassCredentialsSecretField = "spec.break_glass_credentials_secret"

func (s *PrivateTenantsServer) deleteBreakGlassSecret(ctx context.Context, tenant *privatev1.Tenant) {
	if tenant == nil {
		return
	}
	deleted := map[string]struct{}{}
	if id := tenant.GetSpec().GetBreakGlassCredentialsSecret().GetId(); id != "" {
		s.deleteSecretByID(ctx, tenant, id)
		deleted[id] = struct{}{}
	}
	tenantName := tenant.GetMetadata().GetName()
	if tenantName == "" {
		return
	}
	filter := fmt.Sprintf("this.metadata.tenant == %s && this.metadata.name == %s",
		strconv.Quote(tenantName), strconv.Quote(breakGlassCredentialsSecretName))
	listResp, err := s.secretsDao.List().SetFilter(filter).Do(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to list break-glass credentials secrets",
			slog.String("tenant", tenantName),
			slog.Any("error", err))
		return
	}
	for _, secret := range listResp.GetItems() {
		id := secret.GetId()
		if _, ok := deleted[id]; ok {
			continue
		}
		s.deleteSecretByID(ctx, tenant, id)
	}
}

func (s *PrivateTenantsServer) deleteSecretByID(ctx context.Context, tenant *privatev1.Tenant, id string) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to get transaction for break-glass secret deletion",
			slog.String("tenant", tenant.GetMetadata().GetName()),
			slog.String("secret_id", id),
			slog.Any("error", err))
		return
	}
	// Use a savepoint so a missing/already-deleted secret does not mark the
	// outer Tenants/Delete transaction for rollback via DAO ReportError.
	err = tx.Savepoint(ctx, func(spCtx context.Context) error {
		_, err := s.secretsDao.Delete().SetId(id).Do(spCtx)
		if err != nil {
			var nf *dao.ErrNotFound
			if errors.As(err, &nf) {
				return nil
			}
			return err
		}
		return nil
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to delete break-glass credentials secret",
			slog.String("tenant", tenant.GetMetadata().GetName()),
			slog.String("secret_id", id),
			slog.Any("error", err))
	}
}

// deleteQuotaOutbox removes the tenant's unsent quota warnings. The outbox rows
// reference the tenant with a foreign key and have no API of their own, so they
// are removed in the Tenants/Delete transaction: leaving them behind would keep
// the tenant from being archived after its finalizers are gone.
func (s *PrivateTenantsServer) deleteQuotaOutbox(ctx context.Context, tenant string) error {
	return deleteQuotaOutboxRows(ctx, s.logger,
		`delete from quota_outbox where tenant = $1`, []any{tenant},
		fmt.Sprintf("failed to delete tenant '%s'", tenant),
		slog.String("tenant", tenant),
	)
}

func (s *PrivateTenantsServer) clearStaleBreakGlassCredentialsSecretRef(ctx context.Context,
	tenant *privatev1.Tenant) error {
	ref := tenant.GetSpec().GetBreakGlassCredentialsSecret()
	if ref == nil {
		return nil
	}
	_, err := references.NewDAOLookupFunc(s.secretsDao)(ctx, "", "", ref.GetId(), ref.GetName())
	if err == nil {
		return nil
	}
	var nf interface{ IsNotFound() bool }
	if !errors.As(err, &nf) || !nf.IsNotFound() {
		return nil
	}
	if err = s.persistBreakGlassCredentialsSecretRefClear(ctx, tenant); err != nil {
		return err
	}
	tenant.GetSpec().ClearBreakGlassCredentialsSecret()
	return nil
}

func (s *PrivateTenantsServer) persistBreakGlassCredentialsSecretRefClear(ctx context.Context,
	tenant *privatev1.Tenant) error {
	if tenant.GetSpec().GetBreakGlassCredentialsSecret() == nil {
		return nil
	}
	updated := proto.Clone(tenant).(*privatev1.Tenant)
	updated.GetSpec().ClearBreakGlassCredentialsSecret()
	_, err := s.dao.Update().SetObject(updated).Do(ctx)
	if err != nil {
		return fmt.Errorf("failed to clear break-glass credentials secret reference: %w", err)
	}
	return nil
}

func (s *PrivateTenantsServer) validateBreakGlassCredentialsSecret(ctx context.Context,
	tenant *privatev1.Tenant, allowStaleRef bool) error {
	ref := tenant.GetSpec().GetBreakGlassCredentialsSecret()
	if ref == nil {
		return nil
	}
	if ref.GetId() == "" && ref.GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"break_glass_credentials_secret must specify id or name")
	}
	resolved, err := references.NewDAOLookupFunc(s.secretsDao)(ctx, "", "", ref.GetId(), ref.GetName())
	if err != nil {
		var deniedErr *dao.ErrDenied
		if errors.As(err, &deniedErr) {
			return grpcstatus.Errorf(grpccodes.PermissionDenied, "%s", deniedErr.Reason)
		}
		var nf interface{ IsNotFound() bool }
		if errors.As(err, &nf) && nf.IsNotFound() {
			if allowStaleRef {
				if tenant.HasSpec() {
					tenant.GetSpec().ClearBreakGlassCredentialsSecret()
				}
				return nil
			}
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"there is no secret with identifier or name '%s'", refKey(ref))
		}
		s.logger.ErrorContext(ctx, "Failed to resolve break_glass_credentials_secret reference", "error", err)
		return grpcstatus.Errorf(grpccodes.Internal, "failed to resolve break_glass_credentials_secret reference")
	}
	if resolved.Tenant == auth.SharedTenant {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"shared secrets cannot be used as break_glass_credentials_secret references")
	}
	if err := validateResolvedSecretType(ctx, s.logger, s.secretsDao, ref, resolved,
		"break_glass_credentials_secret", privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL); err != nil {
		return err
	}
	resolvedRef := &privatev1.SecretLocalReference{}
	resolvedRef.SetId(resolved.ID)
	resolvedRef.SetName(resolved.Name)
	if !tenant.HasSpec() {
		tenant.SetSpec(&privatev1.TenantSpec{})
	}
	tenant.GetSpec().SetBreakGlassCredentialsSecret(resolvedRef)
	return nil
}

// Domain validation has been migrated to protovalidate constraints in tenant_type.proto.
// The following validations are now handled declaratively:
// - Non-empty domains (min_len: 1)
// - Max length 253 chars (max_len: 253)
// - Not an IP address (CEL: not_ip_address)
// - At least two labels (CEL: min_two_labels, checks for '.')
// - Valid DNS labels (CEL: valid_dns_labels, validates each segment)
// - No duplicates (unique: true)

// rejectDeleteWhileResourcesExist locks the Tenant record and rejects its delete while any workload, or any networking
// resource without the default label, exists in the tenant. The default networking resources are deleted by the tenant
// reconciler after the delete is accepted.
func (s *PrivateTenantsServer) rejectDeleteWhileResourcesExist(ctx context.Context, tenant string) error {
	locked, err := lockRecord(ctx, s.guards.tenants, tenant)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return grpcstatus.Errorf(grpccodes.NotFound, "tenant '%s' not found", tenant)
		}
		return err
	}
	if deleteAlreadyAccepted(locked.GetMetadata()) {
		return nil
	}
	nonDefault := fmt.Sprintf(`this.metadata.tenant == %q && this.metadata.labels["%s"] != "true"`, tenant, defaultLabel)
	inTenant := fmt.Sprintf(`this.metadata.tenant == %q`, tenant)
	checks := []struct {
		kind  string
		count func() (int, string, error)
	}{
		{"ComputeInstance", func() (int, string, error) { return countRecords(ctx, s.guards.computeInstances, inTenant) }},
		{"BareMetalInstance", func() (int, string, error) {
			return countRecords(ctx, s.guards.bareMetalInstances, inTenant)
		}},
		{"Cluster", func() (int, string, error) { return countRecords(ctx, s.guards.clusters, inTenant) }},
		{"ExternalIPAttachment", func() (int, string, error) {
			return countRecords(ctx, s.guards.externalIPAttachments, nonDefault)
		}},
		{"NATGateway", func() (int, string, error) { return countRecords(ctx, s.guards.natGateways, nonDefault) }},
		{"ExternalIP", func() (int, string, error) { return countRecords(ctx, s.guards.externalIPs, nonDefault) }},
		{"FabricDomain", func() (int, string, error) { return countRecords(ctx, s.guards.fabricDomains, inTenant) }},
		{"SecurityGroup", func() (int, string, error) {
			return countRecords(ctx, s.guards.securityGroups, nonDefault)
		}},
		{"Subnet", func() (int, string, error) { return countRecords(ctx, s.guards.subnets, nonDefault) }},
		{"VirtualNetwork", func() (int, string, error) {
			return countRecords(ctx, s.guards.virtualNetworks, nonDefault)
		}},
	}
	for _, check := range checks {
		count, firstID, err := check.count()
		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to check tenant resources", slog.Any("error", err))
			return grpcstatus.Errorf(grpccodes.Internal, "failed to check the resources of tenant '%s'", tenant)
		}
		if count > 0 {
			return grpcstatus.Errorf(grpccodes.FailedPrecondition,
				"cannot delete tenant '%s': %d %s resource(s) still exist (including '%s')",
				tenant, count, check.kind, firstID)
		}
	}
	return nil
}
