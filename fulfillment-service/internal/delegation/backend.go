/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package delegation

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/servers/audit"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Backend accepts only tokens already verified by the JWT authentication interceptor.
// The issuer must reserve group membership for human provider staff and the client
// must be an interactive public client without service-account credentials.
type Backend struct {
	ProviderIssuer, ProviderGroup, HumanClientID string
	Roles                                        *auth.RoleEvaluator
	VMs                                          publicv1.ComputeInstancesServer
}

var _ Reads = (*Backend)(nil)

func (b *Backend) providerIdentity(ctx context.Context) (*auth.AuthContext, error) {
	token := auth.TokenFromContext(ctx)
	if token == nil || !token.Valid {
		return nil, status.Error(codes.Unauthenticated, "validated credential required")
	}
	claims, err := auth.ExtractAuthContext(token)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid credential")
	}
	if strings.TrimSpace(claims.TokenSubject) == "" || b.ProviderIssuer == "" || b.HumanClientID == "" || b.ProviderGroup == "" ||
		claims.Username == "" || strings.HasPrefix(claims.Username, "service-account-") || claims.ClientID != "" ||
		claims.AuthMethod != "jwt" || claims.ManagedServiceAccountCandidate || !slices.Contains(claims.Audiences, auth.Audience) ||
		claims.Issuer != b.ProviderIssuer || claims.AuthorizedParty != b.HumanClientID ||
		!slices.ContainsFunc(claims.Groups, func(x any) bool { g, ok := x.(string); return ok && g == b.ProviderGroup }) {
		return nil, status.Error(codes.PermissionDenied, "provider identity required")
	}
	return claims, nil
}

// authorizedProjects resolves the live grant and checks the exact public RPC permission.
// No project IDs means denial. The caller must restrict the operation to the returned IDs.
func (b *Backend) authorizedProjects(ctx context.Context, tenant, fullMethod string) ([]string, error) {
	claims, err := b.providerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	unavailable := status.Error(codes.Unavailable, "could not verify delegated permissions")
	store := dao.GrantStore{}
	permitted, err := store.HasImpersonate(ctx, claims.Username, claims.TokenSubject)
	if err != nil {
		return nil, unavailable
	}
	if !permitted {
		return nil, nil
	}
	candidates, err := store.AccountUseProjects(ctx, tenant, claims.Issuer, claims.TokenSubject)
	if err != nil {
		return nil, unavailable
	}
	var account *serviceaccounts.AuthorizationIdentity
	var scope *dao.AccountProjects
	for i := range candidates {
		candidate := &candidates[i]
		active, err := serviceaccounts.ResolveAuthorization(ctx, serviceaccounts.ClientID(tenant, candidate.AccountID), tenant)
		if err != nil {
			return nil, unavailable
		}
		if active == nil {
			continue
		}
		if account != nil {
			return nil, nil
		}
		account, scope = active, candidate
	}
	if account == nil || !scope.Designated || len(scope.ProjectIDs) == 0 {
		return nil, nil
	}
	audit.SetOnBehalfTarget(ctx, account.Tenant, account.ID)
	if b.Roles == nil {
		return nil, unavailable
	}
	allowed, err := b.Roles.AllowsManagedAccount(ctx, account, fullMethod)
	if err != nil {
		return nil, unavailable
	}
	if !allowed {
		return nil, nil
	}
	return scope.ProjectIDs, nil
}

func (b *Backend) vmReadContext(ctx context.Context, target, fullMethod string) (context.Context, error) {
	if !isSupportedReadRPC(fullMethod) {
		return nil, status.Error(codes.Unimplemented, "unsupported delegated read")
	}
	projects, err := b.authorizedProjects(ctx, target, fullMethod)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return nil, status.Error(codes.PermissionDenied, "delegated read not allowed")
	}
	if b.VMs == nil {
		return nil, status.Error(codes.Unavailable, "VM service unavailable")
	}
	return dao.WithVMProjectScope(ctx, target, projects), nil
}

func (b *Backend) List(ctx context.Context, target string, req *publicv1.ComputeInstancesListRequest) (response *publicv1.ComputeInstancesListResponse, err error) {
	scoped, err := b.vmReadContext(ctx, target, publicv1.ComputeInstances_List_FullMethodName)
	if err != nil {
		return nil, err
	}
	return b.VMs.List(scoped, req)
}

func (b *Backend) Get(ctx context.Context, target string, req *publicv1.ComputeInstancesGetRequest) (response *publicv1.ComputeInstancesGetResponse, err error) {
	scoped, err := b.vmReadContext(ctx, target, publicv1.ComputeInstances_Get_FullMethodName)
	if err != nil {
		return nil, err
	}
	return b.VMs.Get(scoped, req)
}

func (b *Backend) Review(ctx context.Context, target string, req *publicv1.SelfSubjectAccessReviewsCreateRequest) (response *publicv1.SelfSubjectAccessReviewsCreateResponse, err error) {
	spec := req.GetObject().GetSpec()
	fullMethod := "/" + spec.GetService() + "/" + spec.GetMethod()
	if !isSupportedReadRPC(fullMethod) {
		return nil, status.Error(codes.InvalidArgument, "unsupported review")
	}
	projects, err := b.authorizedProjects(ctx, target, fullMethod)
	if err != nil {
		return nil, err
	}
	obj := proto.CloneOf(req.GetObject())
	obj.SetStatus(publicv1.SelfSubjectAccessReviewStatus_builder{Allowed: len(projects) > 0}.Build())
	return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{Object: obj}.Build(), nil
}
