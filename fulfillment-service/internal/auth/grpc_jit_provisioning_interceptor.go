/*
Copyright (c) 2026 Red Hat Inc.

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
	"fmt"
	"log/slog"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/util"
)

//go:generate mockgen -source=$GOFILE -destination=grpc_jit_provisioning_interceptor_mock.go -package=$GOPACKAGE UserProvisioner

// UserProvisioner provisions user records in the database.
type UserProvisioner interface {
	Provision(ctx context.Context, username, tenant string, claims jwt.MapClaims) error
}

// GrpcJitProvisioningInterceptorBuilder builds a GrpcJitProvisioningInterceptor.
type GrpcJitProvisioningInterceptorBuilder struct {
	logger               *slog.Logger
	provisioner          UserProvisioner
	bootstrapAdminIssuer string
}

// GrpcJitProvisioningInterceptor performs just-in-time user provisioning for authenticated requests.
// It runs after authentication and authorization, provisioning users who have been granted access.
type GrpcJitProvisioningInterceptor struct {
	logger               *slog.Logger
	provisioner          UserProvisioner
	bootstrapAdminIssuer string
}

// NewGrpcJitProvisioningInterceptor creates a new builder.
func NewGrpcJitProvisioningInterceptor() *GrpcJitProvisioningInterceptorBuilder {
	return &GrpcJitProvisioningInterceptorBuilder{}
}

// SetLogger sets the logger.
func (b *GrpcJitProvisioningInterceptorBuilder) SetLogger(value *slog.Logger) *GrpcJitProvisioningInterceptorBuilder {
	b.logger = value
	return b
}

// SetProvisioner sets the user provisioner.
func (b *GrpcJitProvisioningInterceptorBuilder) SetProvisioner(value UserProvisioner) *GrpcJitProvisioningInterceptorBuilder {
	b.provisioner = util.NormalizeNil(value)
	return b
}

// SetBootstrapAdminIssuer pins one-time admin provisioning to the configured broker.
func (b *GrpcJitProvisioningInterceptorBuilder) SetBootstrapAdminIssuer(issuer string) *GrpcJitProvisioningInterceptorBuilder {
	b.bootstrapAdminIssuer = issuer
	return b
}

// Build creates the interceptor.
func (b *GrpcJitProvisioningInterceptorBuilder) Build() (result *GrpcJitProvisioningInterceptor, err error) {
	if b.logger == nil {
		return nil, fmt.Errorf("logger is mandatory")
	}
	result = &GrpcJitProvisioningInterceptor{
		logger:               b.logger,
		provisioner:          b.provisioner,
		bootstrapAdminIssuer: b.bootstrapAdminIssuer,
	}
	return result, nil
}

// BootstrapUnaryServer provisions the system binding before evaluating the first unary RPC.
func (i *GrpcJitProvisioningInterceptor) BootstrapUnaryServer(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if token := TokenFromContext(ctx); token != nil && i.bootstrapAdminIssuer != "" {
		identity, err := ExtractAuthContext(token)
		if err == nil && BootstrapAdminKeycloakID(ctx, i.bootstrapAdminIssuer, identity.Username) != "" {
			// Only the provisioner receives this scope. The handler receives the evaluated subject.
			bootstrapCtx := ContextWithSubject(ctx, &Subject{User: identity.Username, Tenant: SystemTenant, Tenants: AllTenants})
			bootstrapCtx = ContextWithAuthenticationMethod(bootstrapCtx, identity.AuthMethod)
			if err := i.provisionIfNeeded(bootstrapCtx); err != nil {
				return nil, err
			}
		}
	}
	return handler(ctx, req)
}

// UnaryServer is the unary server interceptor function.
func (i *GrpcJitProvisioningInterceptor) UnaryServer(ctx context.Context, req any,
	info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	err := i.provisionIfNeeded(ctx)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

// StreamServer is the stream server interceptor function.
//
// JIT provisioning is intentionally skipped for streaming RPCs. The database
// transaction interceptor (TxInterceptor) only covers unary calls, so streaming
// contexts never carry a transaction. Calling provisionIfNeeded here would
// always fail with "failed to get transaction from context". Users that reach
// a streaming endpoint are already authenticated and authorised; provisioning
// happens on their first unary call instead.
func (i *GrpcJitProvisioningInterceptor) StreamServer(srv any, stream grpc.ServerStream,
	info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	return handler(srv, stream)
}

// provisionIfNeeded checks if user provisioning is needed and performs it.
// Returns nil if provisioning is not needed or succeeds, error if provisioning fails.
func (i *GrpcJitProvisioningInterceptor) provisionIfNeeded(ctx context.Context) error {
	// Skip if no provisioner configured
	if i.provisioner == nil {
		return nil
	}

	// Get subject from context (set by authz interceptor)
	subject := SubjectFromContext(ctx)
	if subject == nil {
		// No subject means anonymous or unauthenticated request - skip provisioning
		return nil
	}
	if subject.ManagedServiceAccount || subject.ServiceAccountName != "" {
		// JWT service accounts are not tenant users.
		return nil
	}

	tenant := subject.Tenant
	if tenant == "" || tenant == SharedTenant {
		// Only provision user records for a known home tenant other than system or shared.
		return nil
	}

	// Get username from subject
	username := subject.User

	// Get JWT token from context for additional claims
	token := TokenFromContext(ctx)
	if token == nil {
		// No token in context - skip provisioning
		return nil
	}

	// Extract JWT claims for email, name, etc.
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		i.logger.ErrorContext(ctx, "Failed to extract claims from JWT token for user provisioning")
		return nil
	}

	// Provisioning normally shares the RPC transaction. Methods that manage their own
	// short transactions provide only the manager, so scope provisioning separately.
	provision := func(provisionCtx context.Context) error {
		return i.provisioner.Provision(provisionCtx, username, tenant, claims)
	}
	var err error
	// A missing transaction with a manager is expected for methods configured to
	// manage their own transactions. JIT provisioning still needs one, so scope it
	// separately; ordinary RPCs keep sharing their existing transaction.
	if _, txErr := database.TxFromContext(ctx); txErr == nil {
		err = provision(ctx)
	} else if _, managerErr := database.TxManagerFromContext(ctx); managerErr == nil {
		_, err = database.WithNewTx(ctx, func(txCtx context.Context) (struct{}, error) {
			return struct{}{}, provision(txCtx)
		})
	} else {
		err = provision(ctx)
	}
	if err != nil {
		i.logger.ErrorContext(ctx, "Failed to provision user",
			slog.String("!username", username),
			slog.String("!tenant", tenant),
			slog.Any("error", err),
		)
		return fmt.Errorf("user provisioning failed: %w", err)
	}

	return nil
}
