/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package provisioners

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// UserProvisionerBuilder builds a UserProvisioner.
type UserProvisionerBuilder struct {
	logger               *slog.Logger
	usersServer          privatev1.UsersServer
	roleBindingsServer   privatev1.RoleBindingsServer
	bootstrapAdminIssuer string
}

// UserProvisioner creates Users and the one-time binding for bootstrap platform admins.
type UserProvisioner struct {
	logger               *slog.Logger
	usersServer          privatev1.UsersServer
	roleBindingsServer   privatev1.RoleBindingsServer
	bootstrapAdminIssuer string
}

// NewUserProvisioner creates a new builder.
func NewUserProvisioner() *UserProvisionerBuilder {
	return &UserProvisionerBuilder{}
}

// SetLogger sets the logger.
func (b *UserProvisionerBuilder) SetLogger(value *slog.Logger) *UserProvisionerBuilder {
	b.logger = value
	return b
}

// SetUsersServer sets the users server (which handles event generation).
func (b *UserProvisionerBuilder) SetUsersServer(value privatev1.UsersServer) *UserProvisionerBuilder {
	b.usersServer = value
	return b
}

// SetBootstrapAdmin configures the verified issuer and the server used to create bootstrap bindings.
func (b *UserProvisionerBuilder) SetBootstrapAdmin(issuer string, roleBindingsServer privatev1.RoleBindingsServer) *UserProvisionerBuilder {
	b.bootstrapAdminIssuer = issuer
	b.roleBindingsServer = roleBindingsServer
	return b
}

// Build creates the provisioner.
func (b *UserProvisionerBuilder) Build() (result *UserProvisioner, err error) {
	if b.logger == nil {
		return nil, fmt.Errorf("logger is mandatory")
	}
	if b.usersServer == nil {
		return nil, fmt.Errorf("users server is mandatory")
	}
	if b.bootstrapAdminIssuer != "" && b.roleBindingsServer == nil {
		return nil, fmt.Errorf("role bindings server is mandatory for platform admin bootstrap")
	}
	result = &UserProvisioner{
		logger:               b.logger,
		usersServer:          b.usersServer,
		roleBindingsServer:   b.roleBindingsServer,
		bootstrapAdminIssuer: b.bootstrapAdminIssuer,
	}
	return result, nil
}

// Provision creates a user record if it doesn't exist.
// Creation emits an event for the User controller, which looks up the Keycloak
// user ID when it's missing. For bootstrap admins, provisioning sets the ID from
// the verified access token.
func (p *UserProvisioner) Provision(ctx context.Context, username, tenant string, claims jwt.MapClaims) error {
	var bootstrapAdminID string
	if tenant == auth.SystemTenant {
		bootstrapAdminID = auth.BootstrapAdminKeycloakID(ctx, p.bootstrapAdminIssuer, username)
	}

	// Check if user exists
	filter := fmt.Sprintf("this.spec.username==%q && this.metadata.tenant==%q", username, tenant)
	limit := int32(1)
	listResponse, err := p.usersServer.List(ctx, &privatev1.UsersListRequest{
		Filter: &filter,
		Limit:  &limit,
	})
	if err != nil {
		return fmt.Errorf("failed to check if user exists: %w", err)
	}

	// User already exists
	if listResponse.GetSize() > 0 {
		existing := listResponse.GetItems()[0]
		if bootstrapAdminID != "" {
			return p.reconcileBootstrapAdmin(ctx, existing, bootstrapAdminID)
		}
		return nil
	}

	// Extract claims
	email, _ := claims["email"].(string)

	// Sanitize username for use as metadata.name (must be DNS-1123 compliant).
	// DNS-1123 requires: lowercase letters, digits, and hyphens only, with no
	// leading or trailing hyphens. The original username is preserved in spec.username.
	sanitizedName := sanitizeForDNS1123(username)

	p.logger.InfoContext(ctx, "Provisioning user",
		slog.String("username", username),
		slog.String("name", sanitizedName),
		slog.String("tenant", tenant),
	)

	// Create user via server (this will trigger events for the controller).
	// Wrap in a savepoint so that a concurrent unique constraint violation
	// (AlreadyExists) doesn't poison the outer PostgreSQL transaction.
	user := privatev1.User_builder{
		Metadata: privatev1.Metadata_builder{
			Name:   sanitizedName,
			Tenant: tenant,
		}.Build(),
		Spec: privatev1.UserSpec_builder{
			Username: username,
			Email:    email,
			Enabled:  true,
		}.Build(),
	}.Build()
	if bootstrapAdminID != "" {
		user.SetStatus(privatev1.UserStatus_builder{
			KeycloakUserId: bootstrapAdminID,
		}.Build())
	}

	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to get transaction: %w", err)
	}
	var userAlreadyExists bool
	err = tx.Savepoint(ctx, func(spCtx context.Context) error {
		created, err := p.usersServer.Create(spCtx, &privatev1.UsersCreateRequest{
			Object: user,
		})
		if err != nil {
			userAlreadyExists = status.Code(err) == codes.AlreadyExists
			return fmt.Errorf("failed to create user: %w", err)
		}
		if bootstrapAdminID != "" {
			createdUser := created.GetObject()
			if err := p.createBootstrapAdminBinding(spCtx, createdUser.GetId()); err != nil {
				return err
			}
			return p.markBootstrapAdminBindingCreated(spCtx, createdUser, bootstrapAdminID)
		}
		return nil
	})
	// Handles potential race condition: concurrent requests to provision the same user.
	if userAlreadyExists {
		if bootstrapAdminID != "" {
			return p.reconcileExistingBootstrapAdmin(ctx, username, tenant, bootstrapAdminID)
		}
		return nil
	}
	return err
}

func (p *UserProvisioner) reconcileExistingBootstrapAdmin(ctx context.Context, username, tenant, bootstrapAdminID string) error {
	filter := fmt.Sprintf("this.spec.username==%q && this.metadata.tenant==%q", username, tenant)
	limit := int32(1)
	response, err := p.usersServer.List(ctx, &privatev1.UsersListRequest{Filter: &filter, Limit: &limit})
	if err != nil {
		return fmt.Errorf("failed to re-read existing bootstrap admin User: %w", err)
	}
	if response.GetSize() == 0 {
		return fmt.Errorf("existing bootstrap admin User disappeared after concurrent creation")
	}
	return p.reconcileBootstrapAdmin(ctx, response.GetItems()[0], bootstrapAdminID)
}

func (p *UserProvisioner) reconcileBootstrapAdmin(ctx context.Context, user *privatev1.User, bootstrapAdminID string) error {
	storedID := user.GetStatus().GetKeycloakUserId()
	if storedID != "" && storedID != bootstrapAdminID {
		return status.Errorf(
			codes.PermissionDenied,
			"bootstrap admin User %q has a conflicting Keycloak user ID",
			user.GetId(),
		)
	}
	if user.GetStatus().GetCloudProviderAdminBindingCreated() {
		if storedID == bootstrapAdminID {
			return nil
		}
		return p.markBootstrapAdminBindingCreated(ctx, user, bootstrapAdminID)
	}
	if err := p.ensureBootstrapAdminBinding(ctx, user.GetId()); err != nil {
		return err
	}
	return p.markBootstrapAdminBindingCreated(ctx, user, bootstrapAdminID)
}

func (p *UserProvisioner) markBootstrapAdminBindingCreated(ctx context.Context, user *privatev1.User, bootstrapAdminID string) error {
	status := user.GetStatus()
	if status == nil {
		status = &privatev1.UserStatus{}
		user.SetStatus(status)
	}
	status.SetKeycloakUserId(bootstrapAdminID)
	status.SetCloudProviderAdminBindingCreated(true)
	if _, err := p.usersServer.Update(ctx, privatev1.UsersUpdateRequest_builder{
		Object: user,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
			"status.keycloak_user_id",
			"status.cloud_provider_admin_binding_created",
		}},
		Lock: true,
	}.Build()); err != nil {
		return fmt.Errorf("failed to mark bootstrap cloud provider admin RoleBinding: %w", err)
	}
	return nil
}

func (p *UserProvisioner) createBootstrapAdminBinding(ctx context.Context, userID string) error {
	bindingName := "bootstrap-admin-" + userID
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to get transaction for bootstrap cloud provider admin RoleBinding: %w", err)
	}
	err = tx.Savepoint(ctx, func(spCtx context.Context) error {
		_, err := p.roleBindingsServer.Create(spCtx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name: bindingName, Tenant: auth.SystemTenant,
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{
						Id: auth.CloudProviderAdminRoleID, Name: auth.CloudProviderAdminRole, Tenant: auth.SharedTenant,
					}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: userID}.Build()},
				}.Build(),
			}.Build(),
		}.Build())
		if err != nil {
			return err
		}
		return nil
	})
	if status.Code(err) == codes.AlreadyExists {
		return p.verifyExistingBootstrapAdminBinding(ctx, bindingName, userID)
	}
	if err != nil {
		return fmt.Errorf("failed to create bootstrap cloud provider admin RoleBinding: %w", err)
	}
	return nil
}

func (p *UserProvisioner) verifyExistingBootstrapAdminBinding(ctx context.Context, bindingName, userID string) error {
	filter := fmt.Sprintf("this.metadata.name==%q && this.metadata.tenant==%q", bindingName, auth.SystemTenant)
	limit := int32(1)
	response, err := p.roleBindingsServer.List(ctx, &privatev1.RoleBindingsListRequest{
		Filter: &filter,
		Limit:  &limit,
	})
	if err != nil {
		return fmt.Errorf("failed to inspect existing bootstrap cloud provider admin RoleBinding: %w", err)
	}
	if response.GetSize() == 0 {
		return bootstrapAdminBindingConflictError(bindingName)
	}

	binding := response.GetItems()[0]
	if binding.GetSpec().GetRole().GetId() != auth.CloudProviderAdminRoleID ||
		!roleBindingIncludesUser(binding, userID) {
		return bootstrapAdminBindingConflictError(bindingName)
	}

	// A matching soft-deleted binding still records that bootstrap provisioning completed.
	// The status marker prevents this path from recreating a binding that was intentionally deleted.
	return nil
}

func roleBindingIncludesUser(binding *privatev1.RoleBinding, userID string) bool {
	for _, user := range binding.GetSpec().GetUsers() {
		if user.GetId() == userID {
			return true
		}
	}
	return false
}

func bootstrapAdminBindingConflictError(bindingName string) error {
	return status.Errorf(
		codes.Aborted,
		"bootstrap cloud provider admin RoleBinding %q is already used by a different binding",
		bindingName,
	)
}

func (p *UserProvisioner) ensureBootstrapAdminBinding(ctx context.Context, userID string) error {
	if userID == "" {
		return fmt.Errorf("failed to create bootstrap cloud provider admin RoleBinding: existing User has no ID")
	}
	return p.createBootstrapAdminBinding(ctx, userID)
}

// sanitizeForDNS1123 converts a username to a DNS-1123 compliant name.
// DNS-1123 names must:
// - Contain only lowercase letters (a-z), digits (0-9), and hyphens (-)
// - Not start or end with a hyphen
func sanitizeForDNS1123(username string) string {
	return utils.SanitizeDNS1123Name(username, 0, nil)
}

var _ auth.UserProvisioner = (*UserProvisioner)(nil)
