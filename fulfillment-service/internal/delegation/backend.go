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

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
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
	publicv1.UnimplementedSelfSubjectAccessReviewsServer
	Billing, References grpc.UnaryServerInterceptor
}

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
func (b *Backend) authorizedProjects(ctx context.Context, tenant, fullMethod string) (*dao.AccountProjects, error) {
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
	allowed, err := b.Roles.AllowsDelegatedAccount(ctx, account, fullMethod)
	if err != nil {
		return nil, unavailable
	}
	if !allowed {
		return nil, nil
	}
	return scope, nil
}

// Authorize resolves live grants for the canonical RPC before any handler
// or reference lookup. Reviews use the same checks but never execute the RPC.
func (b *Backend) Authorize(ctx context.Context, target string, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	method := info.FullMethod
	review, preview := req.(*publicv1.SelfSubjectAccessReviewsCreateRequest)
	if preview {
		spec := review.GetObject().GetSpec()
		method = "/" + spec.GetService() + "/" + spec.GetMethod()
	}
	grant, err := b.authorizedProjects(ctx, target, method)
	if err != nil {
		return nil, err
	}
	if preview {
		obj := proto.CloneOf(review.GetObject())
		obj.SetStatus(publicv1.SelfSubjectAccessReviewStatus_builder{Allowed: grant != nil}.Build())
		return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{Object: obj}.Build(), nil
	}
	if grant == nil {
		return nil, status.Error(codes.PermissionDenied, "delegated operation not allowed")
	}
	actor, ok := auth.SubjectFromContextOK(ctx)
	if !ok || actor.User == "" {
		return nil, status.Error(codes.Unauthenticated, "missing provider subject")
	}
	// The outer audit interceptor keeps the verified human. Downstream
	// handlers see only the effective account, including metadata.creator.
	// Never pass the provider's group memberships to tenancy logic.
	ctx = auth.ContextWithToken(ctx, nil)
	ctx = auth.ContextWithSubject(ctx, &auth.Subject{
		User: grant.AccountID, ServiceAccountID: grant.AccountID, Tenant: target, Tenants: collections.NewSet(target), RestrictSharedVisibility: true,
	})
	ctx, err = dao.WithWorkloadScope(ctx, target, grant.ProjectIDs, method)
	if err != nil {
		return nil, status.Error(codes.PermissionDenied, "invalid delegated scope")
	}
	workload, _ := serviceaccounts.WorkloadFor(method)
	if workload.Read() {
		return next(ctx, req)
	}
	if b.Billing == nil || b.References == nil {
		return nil, status.Error(codes.Unavailable, "delegated write guards unavailable")
	}
	ctx, err = checkWrite(ctx, req, target, workload.Verb)
	if err != nil {
		return nil, err
	}
	return b.Billing(ctx, req, info, func(ctx context.Context, r any) (any, error) {
		return b.References(ctx, r, info, next)
	})
}
