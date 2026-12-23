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
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// PrivateRolesServerBuilder is a builder for creating instances of PrivateRolesServer.
type PrivateRolesServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
	permissionCatalog *catalog.Catalog
}

var _ privatev1.RolesServer = (*PrivateRolesServer)(nil)

// PrivateRolesServer implements the private roles gRPC service.
type PrivateRolesServer struct {
	privatev1.UnimplementedRolesServer

	logger            *slog.Logger
	generic           *GenericServer[*privatev1.Role]
	permissionCatalog *catalog.Catalog
}

// NewPrivateRolesServer creates a new builder for the private roles server.
func NewPrivateRolesServer() *PrivateRolesServerBuilder {
	return &PrivateRolesServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *PrivateRolesServerBuilder) SetLogger(value *slog.Logger) *PrivateRolesServerBuilder {
	b.logger = value
	return b
}

// SetAttributionLogic sets the attribution logic to use. This is optional.
func (b *PrivateRolesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateRolesServerBuilder {
	b.attributionLogic = value
	return b
}

// SetTenancyLogic sets the tenancy logic to use. This is mandatory.
func (b *PrivateRolesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateRolesServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer used to register the metrics for the underlying database
// access objects. This is optional. If not set, no metrics will be recorded.
func (b *PrivateRolesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateRolesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateRolesServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateRolesServerBuilder {
	b.filterDesc = value
	return b
}

// SetPermissionCatalog sets the permission catalog used to validate the permission rules of
// roles. This is mandatory.
func (b *PrivateRolesServerBuilder) SetPermissionCatalog(value *catalog.Catalog) *PrivateRolesServerBuilder {
	b.permissionCatalog = value
	return b
}

// Build creates the private roles server from the builder configuration.
func (b *PrivateRolesServerBuilder) Build() (result *PrivateRolesServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.permissionCatalog == nil {
		err = errors.New("permission catalog is mandatory")
		return
	}

	generic, err := NewGenericServer[*privatev1.Role]().
		SetLogger(b.logger).
		SetService(privatev1.Roles_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		AddAllowedTenants(auth.SharedTenant, auth.SystemTenant).
		Build()
	if err != nil {
		return
	}

	result = &PrivateRolesServer{
		logger:            b.logger,
		generic:           generic,
		permissionCatalog: b.permissionCatalog,
	}
	return
}

func (s *PrivateRolesServer) List(ctx context.Context,
	request *privatev1.RolesListRequest) (response *privatev1.RolesListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateRolesServer) Get(ctx context.Context,
	request *privatev1.RolesGetRequest) (response *privatev1.RolesGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateRolesServer) Create(ctx context.Context,
	request *privatev1.RolesCreateRequest) (response *privatev1.RolesCreateResponse, err error) {
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response, s.validatePermissions)
	return
}

func (s *PrivateRolesServer) Update(ctx context.Context,
	request *privatev1.RolesUpdateRequest) (response *privatev1.RolesUpdateResponse, err error) {
	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response, s.validatePermissions)
	return
}

func (s *PrivateRolesServer) Delete(ctx context.Context,
	request *privatev1.RolesDeleteRequest) (response *privatev1.RolesDeleteResponse, err error) {
	if id := request.GetId(); id != "" {
		if err = s.checkRoleUnused(ctx, id); err != nil {
			return
		}
	}

	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}
	return
}

func (s *PrivateRolesServer) checkRoleUnused(ctx context.Context, id string) error {
	role, err := getLockedReferenceResource(ctx, s.generic.dao, id)
	if err != nil {
		return ConvertDAOErrorToGRPC(err, "delete", id)
	}
	if _, scoped := auth.RoleMutationDecisionFromContext(ctx); scoped {
		if err := checkRoleMutationTenant(ctx, role.GetMetadata().GetTenant()); err != nil {
			return err
		}
	}

	referenced, err := s.hasRoleReferences(ctx, id)
	if err != nil {
		return err
	}
	if referenced {
		return grpcstatus.Error(grpccodes.FailedPrecondition, "Role is still referenced by a Tenant default role or RoleBinding")
	}
	return nil
}

func (s *PrivateRolesServer) hasRoleReferences(ctx context.Context, id string) (bool, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, grpcstatus.Error(grpccodes.Internal, "failed to check Role references")
	}

	// Search all tenants by Role ID
	var referenced bool
	err = tx.QueryRow(ctx, `
		select
			exists (select 1 from tenants where data #>> '{spec,default_role,id}' = $1)
			or exists (select 1 from role_bindings where data #>> '{spec,role,id}' = $1)`, id,
	).Scan(&referenced)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to check Role references", slog.Any("error", err))
		return false, grpcstatus.Error(grpccodes.Internal, "failed to check Role references")
	}
	return referenced, nil
}

func (s *PrivateRolesServer) Signal(ctx context.Context,
	request *privatev1.RolesSignalRequest) (response *privatev1.RolesSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

// validatePermissions checks the permission rules of a role candidate against the permission
// catalog. The generic server calls it after applying the update mask, so it always validates the
// final set of rules of the role.
func (s *PrivateRolesServer) validatePermissions(ctx context.Context, current, candidate *privatev1.Role) error {
	tenant := candidate.GetMetadata().GetTenant()
	if current != nil && current.GetMetadata().GetTenant() != tenant {
		return grpcstatus.Error(grpccodes.InvalidArgument, "Role tenant cannot change")
	}
	grants, err := roleMutationGrants(ctx, tenant)
	if err != nil {
		return err
	}
	return validateRoleRules(s.permissionCatalog, grants, candidate.GetSpec().GetPermissions())
}

func roleMutationGrants(ctx context.Context, tenant string) (*authz.Grants, error) {
	decision, ok := auth.RoleMutationDecisionFromContext(ctx)
	if !ok {
		// Platform administrators and managed service accounts have no scoped delegation snapshot.
		return nil, nil
	}
	if err := checkRoleMutationTenant(ctx, tenant); err != nil {
		return nil, err
	}
	grants := decision.Grants[tenant]
	if grants == nil || grants.Tenant != tenant || len(grants.Methods) == 0 {
		return nil, grpcstatus.Error(grpccodes.PermissionDenied, "role mutation requires delegation grants in the target tenant")
	}
	return grants, nil
}

func checkRoleMutationTenant(ctx context.Context, tenant string) error {
	if tenant == auth.SystemTenant && auth.AllowsSystemRoleBindingMutation(ctx) {
		return nil
	}
	if tenant == auth.SharedTenant || tenant == auth.SystemTenant ||
		!auth.SubjectFromContext(ctx).Tenants.Contains(tenant) {
		return grpcstatus.Error(grpccodes.PermissionDenied, "role mutation is not authorized in the target tenant")
	}
	return nil
}

func validateRoleRules(permissionCatalog *catalog.Catalog, grants *authz.Grants, rules []*privatev1.PermissionRule) error {
	if permissionCatalog == nil {
		return grpcstatus.Error(grpccodes.Internal, "permission catalog is unavailable")
	}
	firstUncovered := 0
	for i, rule := range rules {
		var err error
		covered := true
		if grants == nil {
			err = permissionCatalog.ValidateRule(rule.GetService(), rule.GetMethods())
		} else {
			covered, err = grants.Covers(permissionCatalog, rule.GetService(), rule.GetMethods())
		}
		if err != nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid permissions rule %d: %s", i+1, err)
		}
		if !covered && firstUncovered == 0 {
			firstUncovered = i + 1
		}
	}
	if firstUncovered != 0 {
		return grpcstatus.Errorf(grpccodes.PermissionDenied, "permissions rule %d exceeds grants in the target tenant", firstUncovered)
	}
	return nil
}
