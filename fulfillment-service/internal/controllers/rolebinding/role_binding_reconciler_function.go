/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package rolebinding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// FunctionBuilder contains the data needed to build instances of the reconciler function.
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	idpClient  idp.ClientInterface
}

// NewFunction creates a builder that can be used to configure and create reconciler functions.
func NewFunction() *FunctionBuilder {
	return &FunctionBuilder{}
}

// SetLogger sets the logger that the reconciler will use to write log messages.
func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

// SetConnection sets the gRPC connection that the reconciler will use to communicate with the API server.
func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

// SetIdpClient sets the IDP client that the reconciler will use to assign roles to users.
func (b *FunctionBuilder) SetIdpClient(value idp.ClientInterface) *FunctionBuilder {
	b.idpClient = value
	return b
}

// Build uses the data stored in the builder to create and configure a new reconciler function.
func (b *FunctionBuilder) Build() (result *function, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("connection is mandatory")
		return
	}
	if b.idpClient == nil {
		err = errors.New("IDP client is mandatory")
		return
	}

	result = &function{
		logger:             b.logger,
		roleBindingsClient: privatev1.NewRoleBindingsClient(b.connection),
		rolesClient:        privatev1.NewRolesClient(b.connection),
		usersClient:        privatev1.NewUsersClient(b.connection),
		tenantsClient:      privatev1.NewTenantsClient(b.connection),
		idpClient:          b.idpClient,
		maskCalculator: masks.NewCalculator().
			Build(),
	}
	return
}

// function is the implementation of the reconciler function.
type function struct {
	logger             *slog.Logger
	roleBindingsClient privatev1.RoleBindingsClient
	rolesClient        privatev1.RolesClient
	usersClient        privatev1.UsersClient
	tenantsClient      privatev1.TenantsClient
	idpClient          idp.ClientInterface
	maskCalculator     *masks.Calculator
}

// retryDelay is the initial delay before trying again after an error. It grows with each attempt, up to one minute.
const retryDelay = time.Second

// Run executes the reconciliation logic for the given role binding.
func (r *function) Run(ctx context.Context, binding *privatev1.RoleBinding) error {
	oldBinding := proto.Clone(binding).(*privatev1.RoleBinding)

	task := &task{
		r:       r,
		binding: binding,
	}

	var err error
	if binding.HasMetadata() && binding.GetMetadata().HasDeletionTimestamp() {
		err = task.delete(ctx)
	} else {
		err = task.update(ctx)
	}
	if err != nil {
		return controllers.RequeueAfter(err, retryDelay)
	}

	updateMask := r.maskCalculator.Calculate(oldBinding, binding)

	if len(updateMask.GetPaths()) > 0 {
		_, err = r.roleBindingsClient.Update(ctx, privatev1.RoleBindingsUpdateRequest_builder{
			Object:     binding,
			UpdateMask: updateMask,
		}.Build())
		if err != nil {
			// Conflicts are retried by the shared reconciler:
			if controllers.IsConflict(err) {
				return err
			}
			return controllers.RequeueAfter(err, retryDelay)
		}
	}

	// Updating a deleting RoleBinding with no finalizers archives it. Wake the
	// owning Tenant only after that update commits so tenant deletion does not
	// wait for its retry interval (OSAC-9011).
	if oldBinding.HasMetadata() &&
		oldBinding.GetMetadata().HasDeletionTimestamp() &&
		slices.Contains(oldBinding.GetMetadata().GetFinalizers(), finalizers.Controller) &&
		len(binding.GetMetadata().GetFinalizers()) == 0 {
		task.signalTenant(ctx)
	}

	return nil
}

// task contains the data needed to reconcile a single role binding.
type task struct {
	r       *function
	binding *privatev1.RoleBinding
}

func (t *task) update(ctx context.Context) error {
	if t.addFinalizer() {
		return nil
	}

	t.setDefaults()

	state := t.binding.GetStatus().GetState()

	// For READY bindings, check if the user list has changed. FAILED bindings are tried again when there is an event or a
	// periodic sync, because the cause may be gone. If the result is the same nothing is saved, so it doesn't loop.
	if state == privatev1.RoleBindingState_ROLE_BINDING_STATE_READY ||
		state == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED {
		return t.handleUserListChange(ctx)
	}

	// Role binding is PENDING, perform initial role assignment
	return t.syncRoleAssignments(ctx)
}

// permanentError is an error of the binding itself, so trying again without changing something doesn't help.
type permanentError struct {
	message string
}

func (e *permanentError) Error() string {
	return e.message
}

// isPermanent reports whether an error is known to be permanent. All the other errors are worth retrying, because
// network errors and the like can't be reliably recognized.
func isPermanent(err error) bool {
	if _, ok := errors.AsType[*permanentError](err); ok {
		return true
	}
	if apiErr, ok := errors.AsType[*apiclient.APIError](err); ok {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
			return false
		default:
			return apiErr.StatusCode < http.StatusInternalServerError
		}
	}
	switch grpcstatus.Code(err) {
	case grpccodes.NotFound, grpccodes.InvalidArgument:
		return true
	default:
		return false
	}
}

// retryableUserError returns the error of the given user if it is worth retrying, and nil if it is permanent.
func retryableUserError(userID string, err error) error {
	if isPermanent(err) {
		return nil
	}
	return fmt.Errorf("user %s: %w", userID, err)
}

// getRoleByNameOrID fetches a role by ID or name. If the provided value is not found as an ID,
// it attempts to find the role by name.
func (t *task) getRoleByNameOrID(ctx context.Context, nameOrID string) (*privatev1.Role, error) {
	// Try fetching by ID first
	roleResponse, err := t.r.rolesClient.Get(ctx, privatev1.RolesGetRequest_builder{
		Id: nameOrID,
	}.Build())
	if err == nil {
		return roleResponse.GetObject(), nil
	}
	if !isPermanent(err) {
		return nil, fmt.Errorf("failed to get role: %w", err)
	}

	// If not found by ID, try listing by name
	t.r.logger.DebugContext(ctx, "Role not found by ID, trying by name",
		slog.String("name_or_id", nameOrID),
	)

	filter := fmt.Sprintf("this.metadata.name == '%s'", nameOrID)
	listResponse, err := t.r.rolesClient.List(ctx, privatev1.RolesListRequest_builder{
		Filter: &filter,
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list roles by name: %w", err)
	}

	roles := listResponse.GetItems()
	if len(roles) == 0 {
		return nil, &permanentError{fmt.Sprintf("role with name or ID '%s' not found", nameOrID)}
	}
	if len(roles) > 1 {
		return nil, &permanentError{fmt.Sprintf("multiple roles found with name '%s'", nameOrID)}
	}

	return roles[0], nil
}

// handleUserListChange reconciles a READY binding when the user list changes, or a FAILED binding.
// It computes the difference between desired users (spec.users) and synced users (status.synced_users),
// then adds roles to new users and removes roles from removed users.
func (t *task) handleUserListChange(ctx context.Context) error {
	desiredUsers := t.binding.GetSpec().GetUsers()
	syncedUsers := t.binding.GetStatus().GetUsers()

	// Convert to sets for efficient comparison
	desiredSet := make(map[string]bool)
	for _, u := range desiredUsers {
		desiredSet[controllers.RefKeyStr(u)] = true
	}
	syncedSet := make(map[string]bool)
	for _, u := range syncedUsers {
		syncedSet[controllers.RefKeyStr(u)] = true
	}

	// Find users to add (in desired but not in synced)
	var usersToAdd []*privatev1.UserReference
	for _, u := range desiredUsers {
		if !syncedSet[controllers.RefKeyStr(u)] {
			usersToAdd = append(usersToAdd, u)
		}
	}

	// When a previous attempt failed it isn't known which users got the role, so assign it to all of them:
	failed := t.binding.GetStatus().GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED
	if failed {
		usersToAdd = desiredUsers
	}

	// Find users to remove (in synced but not in desired)
	var usersToRemove []*privatev1.UserReference
	for _, u := range syncedUsers {
		if !desiredSet[controllers.RefKeyStr(u)] {
			usersToRemove = append(usersToRemove, u)
		}
	}

	// If no changes, nothing to do
	if !failed && len(usersToAdd) == 0 && len(usersToRemove) == 0 {
		return nil
	}

	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		if !isPermanent(err) {
			return err
		}
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		t.binding.GetStatus().SetMessage("Failed to fetch role: it doesn't exist or can't be identified")
		t.r.logger.ErrorContext(ctx, "Failed to fetch role",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		return nil
	}

	roleName := role.GetMetadata().GetName()
	tenantName := t.binding.GetMetadata().GetTenant()

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		if failed {
			t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
			t.binding.GetStatus().SetMessage("Role does not require a Keycloak mapping")
		}
		return nil
	}

	// Errors that are worth retrying, from any of the users:
	var retryErr error

	// Remove roles from users that were removed from the binding
	var removalErrors []error
	for _, userRef := range usersToRemove {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			removalErrors = append(removalErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role removal",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			// The user reconciler sets it, and nothing notifies this one when that happens:
			retryErr = errors.Join(retryErr, fmt.Errorf("user %s has no IDP user ID", userID))
			t.r.logger.ErrorContext(ctx, "User has no IDP user ID",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
			)
			continue
		}

		if clientID != "" {
			err = t.r.idpClient.RemoveClientRolesFromUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
		} else {
			err = t.r.idpClient.RemoveTenantRolesFromUser(ctx, tenantName, idpUserID, keycloakRoles)
		}

		if err != nil {
			removalErrors = append(removalErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to remove role from user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
		} else {
			t.r.logger.InfoContext(ctx, "Role removed from user during update",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
			)
		}
	}

	// Assign roles to users that were added to the binding
	var assignmentErrors []error
	for _, userRef := range usersToAdd {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			assignmentErrors = append(assignmentErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role assignment",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			// The user reconciler sets it, and nothing notifies this one when that happens:
			retryErr = errors.Join(retryErr, fmt.Errorf("user %s has no IDP user ID", userID))
			t.r.logger.ErrorContext(ctx, "User has no IDP user ID",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
			)
			continue
		}

		if clientID != "" {
			err = t.r.idpClient.AssignClientRolesToUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
		} else {
			err = t.r.idpClient.AssignTenantRolesToUser(ctx, tenantName, idpUserID, keycloakRoles)
		}

		if err != nil {
			assignmentErrors = append(assignmentErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to assign role to user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
		}
	}

	if retryErr != nil {
		return retryErr
	}

	// Update status based on results
	if len(assignmentErrors) > 0 || len(removalErrors) > 0 {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		var errorMsg string
		if len(assignmentErrors) > 0 {
			errorMsg += "Failed to assign role to " + describeErrors(assignmentErrors, len(usersToAdd)) + ". "
		}
		if len(removalErrors) > 0 {
			errorMsg += "Failed to remove role from " + describeErrors(removalErrors, len(usersToRemove))
		}
		t.binding.GetStatus().SetMessage(errorMsg)
	} else {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
		// Update synced_users to reflect current desired state
		t.binding.GetStatus().SetUsers(desiredUsers)
		t.binding.GetStatus().SetMessage(fmt.Sprintf("Role %s synced: added %d user(s), removed %d user(s)", roleName, len(usersToAdd), len(usersToRemove)))
	}

	t.r.logger.InfoContext(ctx, "Role binding user list changed",
		slog.String("role_binding_id", t.binding.GetId()),
		slog.String("role", roleName),
		slog.Int("users_added", len(usersToAdd)),
		slog.Int("users_removed", len(usersToRemove)),
		slog.Int("assignment_errors", len(assignmentErrors)),
		slog.Int("removal_errors", len(removalErrors)),
	)

	return nil
}

// syncRoleAssignments assigns the role to all users in the binding.
func (t *task) syncRoleAssignments(ctx context.Context) error {
	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		if !isPermanent(err) {
			return err
		}
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		t.binding.GetStatus().SetMessage("Failed to fetch role: it doesn't exist or can't be identified")
		t.r.logger.ErrorContext(ctx, "Failed to fetch role",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		return nil
	}

	roleName := role.GetMetadata().GetName()
	tenantName := t.binding.GetMetadata().GetTenant()

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
		t.binding.GetStatus().SetMessage("Role does not require a Keycloak mapping")
		return nil
	}

	// Errors that are worth retrying, from any of the users:
	var retryErr error

	// Assign the roles to each user in the binding
	var assignmentErrors []error
	for _, userRef := range t.binding.GetSpec().GetUsers() {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			assignmentErrors = append(assignmentErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role assignment",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			// The user reconciler sets it, and nothing notifies this one when that happens:
			retryErr = errors.Join(retryErr, fmt.Errorf("user %s has no IDP user ID", userID))
			t.r.logger.ErrorContext(ctx, "User has no IDP user ID",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
			)
			continue
		}

		if clientID != "" {
			// Client-level role (e.g., realm-management)
			err = t.r.idpClient.AssignClientRolesToUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
		} else {
			// Tenant-level role
			err = t.r.idpClient.AssignTenantRolesToUser(ctx, tenantName, idpUserID, keycloakRoles)
		}

		if err != nil {
			assignmentErrors = append(assignmentErrors, err)
			retryErr = errors.Join(retryErr, retryableUserError(userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to assign role to user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
		}
	}

	if retryErr != nil {
		return retryErr
	}

	// Update status based on assignment results
	if len(assignmentErrors) > 0 {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		t.binding.GetStatus().SetMessage(
			"Failed to assign role to " + describeErrors(assignmentErrors, len(t.binding.GetSpec().GetUsers())))
	} else {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
		t.binding.GetStatus().SetMessage(fmt.Sprintf("Role %s assigned to %d user(s)", roleName, len(t.binding.GetSpec().GetUsers())))
		// Track which users have been synced so we can detect changes later
		t.binding.GetStatus().SetUsers(t.binding.GetSpec().GetUsers())
	}

	t.r.logger.InfoContext(ctx, "Role binding synced",
		slog.String("role_binding_id", t.binding.GetId()),
		slog.String("role", roleName),
		slog.Int("users", len(t.binding.GetSpec().GetUsers())),
		slog.Int("errors", len(assignmentErrors)),
	)

	return nil
}

// mapRoleToKeycloak limits the temporary realm claims to Roles used by the API or UI.
func (t *task) mapRoleToKeycloak(role *privatev1.Role) ([]*idp.Role, string) {
	metadata := role.GetMetadata()
	name := metadata.GetName()
	switch name {
	case auth.CloudProviderAdminRole, auth.CloudProviderReaderRole:
		if t.binding.GetMetadata().GetTenant() != auth.SystemTenant {
			return nil, ""
		}
	case auth.CloudProviderIDPManagerRole, auth.TenantAdminRole, auth.TenantReaderRole, auth.TenantIDPManagerRole:
	default:
		return nil, ""
	}
	if !auth.IsBuiltInHumanRole(authz.RoleKey{ID: role.GetId(), Tenant: metadata.GetTenant()}, name) {
		return nil, ""
	}
	return []*idp.Role{{Name: name}}, ""
}

func (t *task) delete(ctx context.Context) error {
	// Skip if not in ready state (roles not assigned yet)
	if t.binding.GetStatus().GetState() != privatev1.RoleBindingState_ROLE_BINDING_STATE_READY {
		t.removeFinalizer()
		return nil
	}

	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		t.r.logger.ErrorContext(ctx, "Failed to fetch role for deletion",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		// Don't block deletion even if we can't fetch the role
		t.removeFinalizer()
		return nil
	}

	roleName := role.GetMetadata().GetName()
	tenantName := t.binding.GetMetadata().GetTenant()

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		t.removeFinalizer()
		return nil
	}

	// Remove the roles from each user in the binding
	for _, userRef := range t.binding.GetSpec().GetUsers() {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role removal during delete",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			t.r.logger.WarnContext(ctx, "User has no IDP user ID during delete",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
			)
			continue
		}

		if clientID != "" {
			// Client-level role (e.g., realm-management)
			err = t.r.idpClient.RemoveClientRolesFromUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
		} else {
			// Tenant-level role
			err = t.r.idpClient.RemoveTenantRolesFromUser(ctx, tenantName, idpUserID, keycloakRoles)
		}

		if err != nil {
			t.r.logger.ErrorContext(ctx, "Failed to remove role from user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
			// Continue removing from other users even if one fails
		} else {
			t.r.logger.InfoContext(ctx, "Role removed from user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
			)
		}
	}

	t.removeFinalizer()
	return nil
}

// describeErrors returns how many users have an error, and why. Tenants can read the status, so it doesn't have
// identifiers of users or the text of the errors; those are in the log.
func describeErrors(errs []error, total int) string {
	var reasons []string
	for _, err := range errs {
		if reason := describeError(err); !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return fmt.Sprintf("%d of %d user(s): %s", len(errs), total, strings.Join(reasons, ", "))
}

// describeError returns a short description of an error that is the same each time that the error happens.
func describeError(err error) string {
	if !isPermanent(err) {
		return "the request failed and will be tried again"
	}
	if apiErr, ok := errors.AsType[*apiclient.APIError](err); ok {
		return fmt.Sprintf("the identity provider answered with status %d", apiErr.StatusCode)
	}
	return fmt.Sprintf("the request was rejected with code %s", grpcstatus.Code(err))
}

func (t *task) setDefaults() {
	if !t.binding.HasStatus() {
		t.binding.SetStatus(&privatev1.RoleBindingStatus{})
	}
	if t.binding.GetStatus().GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_UNSPECIFIED {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
	}
}

func (t *task) addFinalizer() bool {
	if !t.binding.HasMetadata() {
		t.binding.SetMetadata(&privatev1.Metadata{})
	}
	list := t.binding.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.binding.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	if !t.binding.HasMetadata() {
		return
	}
	list := t.binding.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.binding.GetMetadata().SetFinalizers(list)
	}
}

// signalTenant looks up the deleting parent Tenant and signals it so the
// Tenant reconciler re-runs after this RoleBinding has been archived.
func (t *task) signalTenant(ctx context.Context) {
	tenantName := t.binding.GetMetadata().GetTenant()
	if tenantName == "" {
		return
	}
	listResp, err := t.r.tenantsClient.List(ctx, privatev1.TenantsListRequest_builder{
		Filter: new(fmt.Sprintf("this.metadata.name == %q", tenantName)),
		Limit:  new(int32(1)),
	}.Build())
	if err != nil {
		t.r.logger.WarnContext(ctx, "Failed to look up tenant for signaling",
			slog.String("tenant_name", tenantName),
			slog.Any("error", err),
		)
		return
	}
	items := listResp.GetItems()
	if len(items) == 0 {
		return
	}
	tenant := items[0]
	if !tenant.GetMetadata().HasDeletionTimestamp() {
		return
	}
	_, err = t.r.tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{
		Id: tenant.GetId(),
	}.Build())
	if err != nil {
		t.r.logger.WarnContext(ctx, "Failed to signal tenant after role binding deletion",
			slog.String("tenant_id", tenant.GetId()),
			slog.Any("error", err),
		)
	}
}
