/*
Copyright (c) 2025 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// ObjectMetadata contains the metadata fields fetched from the database for authorization decisions.
type ObjectMetadata struct {
	Tenant  string
	Name    string
	Project string
}

// MetadataFetcher fetches object metadata for authorization. Returns nil if the object is not found or on error.
type MetadataFetcher func(ctx context.Context, id string) *ObjectMetadata

// GrpcAuthzInterceptorBuilder configures the authorization interceptor.
type GrpcAuthzInterceptorBuilder struct {
	logger                           *slog.Logger
	metadataFetcher                  MetadataFetcher
	projectMembershipMetadataFetcher MetadataFetcher
	evaluator                        AuthorizationEvaluator
	streamTxManager                  database.TxManager
}

// GrpcAuthzInterceptor authorizes RPCs using the subject from context.
type GrpcAuthzInterceptor struct {
	logger                           *slog.Logger
	evaluator                        AuthorizationEvaluator
	streamTxManager                  database.TxManager
	metadataFetcher                  MetadataFetcher
	projectMembershipMetadataFetcher MetadataFetcher
}

// NewGrpcAuthzInterceptor creates a builder that can then be used to configure and create a new authorization
// interceptor.
func NewGrpcAuthzInterceptor() *GrpcAuthzInterceptorBuilder {
	return &GrpcAuthzInterceptorBuilder{}
}

// SetLogger sets the logger that will be used to write to the log. This is mandatory.
func (b *GrpcAuthzInterceptorBuilder) SetLogger(value *slog.Logger) *GrpcAuthzInterceptorBuilder {
	b.logger = value
	return b
}

// SetMetadataFetcher sets the function used to retrieve object metadata (tenant and project name) for authorization.
// This is optional - if not set, metadata will not be fetched for authorization.
func (b *GrpcAuthzInterceptorBuilder) SetMetadataFetcher(value MetadataFetcher) *GrpcAuthzInterceptorBuilder {
	b.metadataFetcher = value
	return b
}

// SetProjectMembershipMetadataFetcher sets the function used to retrieve project membership metadata (tenant and
// project name) for authorization of project membership operations.
func (b *GrpcAuthzInterceptorBuilder) SetProjectMembershipMetadataFetcher(
	value MetadataFetcher) *GrpcAuthzInterceptorBuilder {
	b.projectMembershipMetadataFetcher = value
	return b
}

// SetEvaluator sets the AuthorizationEvaluator to use for policy evaluation. This is mandatory.
func (b *GrpcAuthzInterceptorBuilder) SetEvaluator(value AuthorizationEvaluator) *GrpcAuthzInterceptorBuilder {
	b.evaluator = value
	return b
}

// SetStreamTxManager supplies the short transaction used to authorize streaming RPCs.
func (b *GrpcAuthzInterceptorBuilder) SetStreamTxManager(value database.TxManager) *GrpcAuthzInterceptorBuilder {
	b.streamTxManager = value
	return b
}

// Build uses the data stored in the builder to create and configure a new interceptor.
func (b *GrpcAuthzInterceptorBuilder) Build() (result *GrpcAuthzInterceptor, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	if b.evaluator == nil {
		err = errors.New("evaluator is mandatory")
		return
	}

	// Create the interceptor:
	result = &GrpcAuthzInterceptor{
		logger:                           b.logger,
		metadataFetcher:                  b.metadataFetcher,
		projectMembershipMetadataFetcher: b.projectMembershipMetadataFetcher,
		evaluator:                        b.evaluator,
		streamTxManager:                  b.streamTxManager,
	}
	return
}

// UnaryServer is the unary server interceptor function.
func (i *GrpcAuthzInterceptor) UnaryServer(ctx context.Context, request any,
	info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (response any, err error) {
	ctx, err = i.authorize(ctx, info.FullMethod, request)
	if err != nil {
		return
	}
	return handler(ctx, request)
}

// StreamServer is the stream server interceptor function.
func (i *GrpcAuthzInterceptor) StreamServer(server any, stream grpc.ServerStream,
	info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx := stream.Context()
	if i.streamTxManager != nil {
		ctx = database.TxManagerIntoContext(ctx, i.streamTxManager)
	}
	ctx, err := i.authorize(ctx, info.FullMethod, nil)
	if err != nil {
		return err
	}
	stream = &grpcAuthzStream{
		context: ctx,
		stream:  stream,
	}
	return handler(server, stream)
}

// grpcAuthzStream wraps a gRPC server stream with a modified context.
type grpcAuthzStream struct {
	context context.Context
	stream  grpc.ServerStream
}

func (s *grpcAuthzStream) Context() context.Context {
	return s.context
}

func (s *grpcAuthzStream) RecvMsg(message any) error {
	return s.stream.RecvMsg(message)
}

func (s *grpcAuthzStream) SendHeader(md metadata.MD) error {
	return s.stream.SendHeader(md)
}

func (s *grpcAuthzStream) SendMsg(message any) error {
	return s.stream.SendMsg(message)
}

func (s *grpcAuthzStream) SetHeader(md metadata.MD) error {
	return s.stream.SetHeader(md)
}

func (s *grpcAuthzStream) SetTrailer(md metadata.MD) {
	s.stream.SetTrailer(md)
}

// authorize evaluates the given method and the verified token from the context.
func (i *GrpcAuthzInterceptor) authorize(ctx context.Context, method string, request any) (result context.Context,
	err error) {
	subject, ok := SubjectFromContextOK(ctx)
	if !ok || subject == nil {
		err = grpcstatus.Errorf(grpccodes.Unauthenticated, "method '%s' requires authentication", method)
		return
	}
	// Only authn installs Guest, after checking its anonymous-method allowlist.
	if subject == Guest {
		result = ctx
		return
	}
	token := TokenFromContext(ctx)
	if token == nil {
		err = grpcstatus.Errorf(grpccodes.Unauthenticated, "method '%s' requires authentication", method)
		return
	}
	result, err = i.authorizeWithToken(ctx, method, request, token)
	return
}

func (i *GrpcAuthzInterceptor) authorizeWithToken(ctx context.Context, method string, request any,
	token *jwt.Token) (result context.Context, err error) {
	logger := i.logger.With(slog.String("method", method))

	// Extract authentication context from the JWT token
	authContext, err := ExtractAuthContext(token)
	if err != nil {
		logger.ErrorContext(
			ctx,
			"Failed to extract authentication context",
			slog.Any("error", err),
		)
		err = grpcstatus.Error(grpccodes.Internal, "failed to process authorization")
		return
	}

	// Build context extensions from the request and method
	i.setRequestMetadata(ctx, authContext, method, request)

	// Evaluate the authorization policy using the shared evaluator
	decision, err := i.evaluate(ctx, authContext, method)
	if err != nil {
		logger.ErrorContext(
			ctx,
			"Failed to evaluate authorization policy",
			slog.Any("error", err),
		)
		err = grpcstatus.Error(grpccodes.Internal, "failed to evaluate authorization policy")
		return
	}

	if decision == nil || !decision.Allowed {
		logger.DebugContext(ctx, "Permission denied by authorization policy")
		err = grpcstatus.Error(grpccodes.PermissionDenied, "permission denied")
		return
	}
	// Authn owns identity. Apply only the permission-derived scope from the
	// current RoleBindings without changing the authenticated subject.
	subject := *SubjectFromContext(ctx)
	subject.Tenant = decision.SubjectTenant
	subject.PlatformScoped = decision.PlatformScoped
	subject.HomeTenant = decision.SubjectHomeTenant
	subject.Tenants = collections.NewSet(decision.SubjectTenants...)
	if slices.Contains(decision.SubjectTenants, "*") {
		subject.Tenants = AllTenants
	}
	subject.BindingAdmin = decision.BindingAdmin
	subject.TenantAdminTenants = decision.TenantAdminTenants
	subject.RestrictSharedVisibility = decision.RestrictSharedVisibility
	subject.CloudProviderAdmin = decision.CloudProviderAdmin
	result = ContextWithSubject(ctx, &subject)
	result = ContextWithAuthenticationMethod(result, authContext.AuthMethod)
	result = withRoleMutationDecision(result, method, decision.TenantGrants,
		decision.AllowSystemRoleBindingMutation)

	logger.DebugContext(
		result,
		"Permission granted by authorization policy",
		slog.String("user", SubjectFromContext(ctx).User),
	)
	return
}

// evaluate ensures the evaluator has a transaction for Role permission reads from
// PostgreSQL.
//
// Single requests reuse the transaction that the tx interceptor opened earlier in
// the chain, so authorization sees the same transaction as the handler.
//
// Streaming requests cannot hold a transaction open for their whole lifetime,
// so the tx interceptor does not provide one; instead, StreamServer injects a
// transaction manager into the context, and the evaluation opens a short
// transaction from it, scoped to the authorization read.
//
// With neither present (tests, embeddings without a manager), the evaluator
// runs directly: the database is only read for Role permissions.
func (i *GrpcAuthzInterceptor) evaluate(ctx context.Context, authContext *AuthContext, method string) (*AuthzDecision, error) {
	if _, err := database.TxFromContext(ctx); err != nil {
		if _, err := database.TxManagerFromContext(ctx); err == nil {
			return database.WithNewTx(ctx, func(txCtx context.Context) (*AuthzDecision, error) {
				return i.evaluator.Evaluate(txCtx, authContext, method)
			})
		}
	}
	return i.evaluator.Evaluate(ctx, authContext, method)
}

var roleMutationMethods = collections.NewSet(
	publicv1.Roles_Create_FullMethodName,
	publicv1.Roles_Update_FullMethodName,
	publicv1.Roles_Delete_FullMethodName,
	publicv1.RoleBindings_Create_FullMethodName,
	publicv1.RoleBindings_Update_FullMethodName,
	publicv1.RoleBindings_Delete_FullMethodName,
	privatev1.Roles_Create_FullMethodName,
	privatev1.Roles_Update_FullMethodName,
	privatev1.Roles_Delete_FullMethodName,
	privatev1.RoleBindings_Create_FullMethodName,
	privatev1.RoleBindings_Update_FullMethodName,
	privatev1.RoleBindings_Delete_FullMethodName,
)

var systemRoleBindingMutationMethods = collections.NewSet(
	publicv1.RoleBindings_Create_FullMethodName,
	publicv1.RoleBindings_Update_FullMethodName,
	publicv1.RoleBindings_Delete_FullMethodName,
	privatev1.RoleBindings_Create_FullMethodName,
	privatev1.RoleBindings_Update_FullMethodName,
	privatev1.RoleBindings_Delete_FullMethodName,
)

func withRoleMutationDecision(ctx context.Context, method string,
	tenantGrants map[string]*authz.Grants, allowSystemRoleBindingMutation bool) context.Context {
	if (tenantGrants == nil && !allowSystemRoleBindingMutation) || !roleMutationMethods.Contains(method) {
		return ctx
	}
	return ContextWithRoleMutationDecision(ctx, RoleMutationDecision{
		Grants: tenantGrants, AllowSystemRoleBindingMutation: allowSystemRoleBindingMutation,
	})
}

// extractId tries to extract the identifier of the object from the incoming request message. For get and delete
// requests, the identifier is directly available via the 'GetId' method. For update requests, the identifier is inside
// the 'object' field, which is accessed via protobuf reflection.
func (i *GrpcAuthzInterceptor) extractId(request any) string {
	// First try to get the identifier directly from the request. This works for any request message that has a
	// 'GetId' method, including get and delete requests.
	type idGetter interface {
		GetId() string
	}
	getter, ok := request.(idGetter)
	if ok {
		return getter.GetId()
	}

	// If the request doesn't have a direct identifier, try to extract it from the nested 'object' field using
	// protobuf reflection. This is necessary for update requests, for example, where the identifier is inside
	// the object.
	message, ok := request.(proto.Message)
	if !ok {
		return ""
	}
	reflect := message.ProtoReflect()
	field := reflect.Descriptor().Fields().ByName("object")
	if field == nil {
		return ""
	}
	if !reflect.Has(field) {
		return ""
	}
	value := reflect.Get(field)
	getter, ok = value.Message().Interface().(idGetter)
	if !ok {
		return ""
	}
	return getter.GetId()
}

// setRequestMetadata resolves the target object and project for authorization.
func (i *GrpcAuthzInterceptor) setRequestMetadata(ctx context.Context, authContext *AuthContext, method string, request any) {
	if request != nil {
		authContext.ID = i.extractId(request)

		// For project Get/Delete/Update operations, fetch the authoritative tenant and name from the database
		// to prevent clients from spoofing these values for authorization bypass.
		if i.shouldFetchProjectMetadata(method, authContext.ID) && i.metadataFetcher != nil {
			if meta := i.metadataFetcher(ctx, authContext.ID); meta != nil &&
				!IsReservedSystemProject(meta.Tenant, meta.Name, meta.Project) &&
				!IsInReservedSystemProjectScope(meta.Tenant, meta.Project) {
				authContext.Tenant = meta.Tenant
				authContext.Name = NormalizeProjectNameForAuthorization(meta.Name)
			}
		}

		// For project membership Get/Delete/Update, fetch the membership's tenant and project name
		// from the database for authorization.
		if i.shouldFetchProjectMembershipMetadata(method, authContext.ID) && i.projectMembershipMetadataFetcher != nil {
			if meta := i.projectMembershipMetadataFetcher(ctx, authContext.ID); meta != nil &&
				!IsInReservedSystemProjectScope(meta.Tenant, meta.Project) {
				authContext.Tenant = meta.Tenant
				authContext.Project = meta.Project
			}
		}

		if method == publicv1.ProjectMemberships_Create_FullMethodName {
			if req, ok := request.(*publicv1.ProjectMembershipsCreateRequest); ok {
				metadata := req.GetObject().GetMetadata()
				authContext.Project = metadata.GetProject()
				authContext.Tenant = metadata.GetTenant()
			}
		}
	}
}

// shouldFetchProjectMetadata determines if we should fetch project metadata from the database for authorization.
// This is needed for Get/Delete/Update operations to prevent clients from spoofing tenant/name values for
// authorization bypass.
func (i *GrpcAuthzInterceptor) shouldFetchProjectMetadata(method string, id string) bool {
	if id == "" {
		return false
	}
	// Fetch metadata for Projects Get, Delete, and Update operations
	return method == "/osac.public.v1.Projects/Get" ||
		method == "/osac.public.v1.Projects/Delete" ||
		method == "/osac.public.v1.Projects/Update"
}

// shouldFetchProjectMembershipMetadata determines if we should fetch project membership metadata for authorization.
func (i *GrpcAuthzInterceptor) shouldFetchProjectMembershipMetadata(method string, id string) bool {
	if id == "" {
		return false
	}
	return method == "/osac.public.v1.ProjectMemberships/Get" ||
		method == "/osac.public.v1.ProjectMemberships/Delete" ||
		method == "/osac.public.v1.ProjectMemberships/Update"
}
