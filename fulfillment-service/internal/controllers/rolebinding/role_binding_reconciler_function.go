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
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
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

	// Skip reconciliation for terminal error state
	if state == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED {
		return nil
	}

	// For READY bindings, check if the user list has changed
	if state == privatev1.RoleBindingState_ROLE_BINDING_STATE_READY {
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

// handleUserListChange reconciles a READY binding when the user list changes.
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

	// Find users to remove (in synced but not in desired)
	var usersToRemove []*privatev1.UserReference
	for _, u := range syncedUsers {
		if !desiredSet[controllers.RefKeyStr(u)] {
			usersToRemove = append(usersToRemove, u)
		}
	}

	// If no changes, nothing to do
	if len(usersToAdd) == 0 && len(usersToRemove) == 0 {
		return nil
	}

	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		if !isPermanent(err) {
			return err
		}
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		t.binding.GetStatus().SetMessage(fmt.Sprintf("Failed to fetch role: %v", err))
		return nil
	}

	roleName := role.GetMetadata().GetName()
	tenantName := t.binding.GetMetadata().GetTenant()

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		return nil
	}

	// Remove roles from users that were removed from the binding
	var removalErrors []string
	for _, userRef := range usersToRemove {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			removalErrors = append(removalErrors, fmt.Sprintf("user %s: failed to fetch user: %v", userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role removal",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			removalErrors = append(removalErrors, fmt.Sprintf("user %s: no IDP user ID", userID))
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
			removalErrors = append(removalErrors, fmt.Sprintf("user %s: %v", userID, err))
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
	var assignmentErrors []string
	for _, userRef := range usersToAdd {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: failed to fetch user: %v", userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role assignment",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: no IDP user ID", userID))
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
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: %v", userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to assign role to user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
		}
	}

	// Update status based on results
	if len(assignmentErrors) > 0 || len(removalErrors) > 0 {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		var errorMsg string
		if len(assignmentErrors) > 0 {
			errorMsg += fmt.Sprintf("Failed to assign role to some users: %v. ", assignmentErrors)
		}
		if len(removalErrors) > 0 {
			errorMsg += fmt.Sprintf("Failed to remove role from some users: %v", removalErrors)
		}
		t.binding.GetStatus().SetMessage(errorMsg)
	} else {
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
		t.binding.GetStatus().SetMessage(fmt.Sprintf("Failed to fetch role: %v", err))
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

	// Assign the roles to each user in the binding
	var assignmentErrors []string
	for _, userRef := range t.binding.GetSpec().GetUsers() {
		userID := userRef.GetId()
		// Fetch the user to get their Keycloak ID
		userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
			Id: userID,
		}.Build())
		if err != nil {
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: failed to fetch user: %v", userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to fetch user for role assignment",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.Any("error", err),
			)
			continue
		}

		idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
		if idpUserID == "" {
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: no IDP user ID", userID))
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
			assignmentErrors = append(assignmentErrors, fmt.Sprintf("user %s: %v", userID, err))
			t.r.logger.ErrorContext(ctx, "Failed to assign role to user",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("idp_user_id", idpUserID),
				slog.String("role", roleName),
				slog.Any("error", err),
			)
		}
	}

	// Update status based on assignment results
	if len(assignmentErrors) > 0 {
		t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
		t.binding.GetStatus().SetMessage(fmt.Sprintf("Failed to assign role to some users: %v", assignmentErrors))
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

// delete removes the role from the users of the binding, and keeps the finalizer until that is done for all of them.
func (t *task) delete(ctx context.Context) error {
	// The role has already been removed if only other finalizers are left
	if !slices.Contains(t.binding.GetMetadata().GetFinalizers(), finalizers.Controller) {
		return nil
	}

	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		if !isPermanent(err) {
			return t.deletionBlocked(ctx, "The role can't be read", err)
		}
		// There is no role to remove:
		t.r.logger.WarnContext(ctx, "Failed to fetch role for deletion",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		t.removeFinalizer()
		return nil
	}

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		t.removeFinalizer()
		return nil
	}

	// The state of the binding doesn't say which users have the role: an attempt that failed may have assigned it to some
	// of them. The status can have users that aren't in the spec any more.
	userIDs := make([]string, 0, len(t.binding.GetSpec().GetUsers()))
	for _, userRef := range slices.Concat(t.binding.GetSpec().GetUsers(), t.binding.GetStatus().GetUsers()) {
		if !slices.Contains(userIDs, userRef.GetId()) {
			userIDs = append(userIDs, userRef.GetId())
		}
	}

	// Remove the roles from each user, and continue with the other users if one fails
	var (
		reasons []string
		errs    []error
	)
	for _, userID := range userIDs {
		err := t.removeRoleFromUser(ctx, role, keycloakRoles, clientID, userID)
		if err != nil {
			t.r.logger.ErrorContext(ctx, "Failed to remove role from user during delete",
				slog.String("role_binding_id", t.binding.GetId()),
				slog.String("user_id", userID),
				slog.String("role", role.GetMetadata().GetName()),
				slog.Any("error", err),
			)
			if reason := describeError(err); !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
			errs = append(errs, fmt.Errorf("user %s: %w", userID, err))
		}
	}
	if len(errs) > 0 {
		reason := fmt.Sprintf("The role isn't removed yet from %d of %d user(s): %s",
			len(errs), len(userIDs), strings.Join(reasons, ", "))
		return t.deletionBlocked(ctx, reason, errors.Join(errs...))
	}

	t.removeFinalizer()
	return nil
}

// removeRoleFromUser removes the Keycloak roles from a user. It isn't an error if there is nothing to remove, or if
// another role binding also gives the role to the user.
func (t *task) removeRoleFromUser(ctx context.Context, role *privatev1.Role, keycloakRoles []*idp.Role,
	clientID, userID string) error {
	// Fetch the user to get their Keycloak ID
	userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
		Id: userID,
	}.Build())
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to fetch user: %w", err)
	}
	idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
	if idpUserID == "" {
		return nil
	}

	needed, err := t.roleNeededByOtherBinding(ctx, role, idpUserID)
	if err != nil {
		return err
	}
	if needed {
		t.r.logger.InfoContext(ctx, "Role kept because another role binding needs it",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.String("user_id", userID),
			slog.String("role", role.GetMetadata().GetName()),
		)
		return nil
	}

	tenantName := t.binding.GetMetadata().GetTenant()
	if clientID != "" {
		// Client-level role (e.g., realm-management)
		err = t.r.idpClient.RemoveClientRolesFromUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
	} else {
		// Tenant-level role
		err = t.r.idpClient.RemoveTenantRolesFromUser(ctx, tenantName, idpUserID, keycloakRoles)
	}
	if err != nil && !isNotFound(err) {
		return err
	}
	t.r.logger.InfoContext(ctx, "Role removed from user",
		slog.String("role_binding_id", t.binding.GetId()),
		slog.String("user_id", userID),
		slog.String("idp_user_id", idpUserID),
		slog.String("role", role.GetMetadata().GetName()),
	)
	return nil
}

// roleNeededByOtherBinding checks if a role binding that isn't being deleted gives the role to the Keycloak user. The
// roles of Keycloak don't belong to a tenant, so it looks at the users of all the tenants with the same Keycloak ID.
func (t *task) roleNeededByOtherBinding(ctx context.Context, role *privatev1.Role, idpUserID string) (bool, error) {
	filter := fmt.Sprintf("this.status.keycloak_user_id == %q", idpUserID)
	users, err := dao.DrainPages(ctx, func(ctx context.Context, limit, offset int32) ([]*privatev1.User, int32, error) {
		page, err := t.r.usersClient.List(ctx, privatev1.UsersListRequest_builder{
			Filter: &filter, Limit: &limit, Offset: &offset,
		}.Build())
		return page.GetItems(), page.GetTotal(), err
	})
	if err != nil {
		return false, fmt.Errorf("failed to list users: %w", err)
	}
	for _, user := range users {
		// One is enough, because the server applies the filter before the limit:
		bindings, err := t.r.roleBindingsClient.List(ctx, privatev1.RoleBindingsListRequest_builder{
			Filter: new(fmt.Sprintf(
				"this.metadata.deletion_timestamp == null && "+
					"(this.spec.role.id == %q || this.spec.role.name == %q) && "+
					"this.spec.users.exists(u, u.id == %q)",
				role.GetId(), role.GetMetadata().GetName(), user.GetId(),
			)),
			Limit: new(int32(1)),
		}.Build())
		if err != nil {
			return false, fmt.Errorf("failed to list role bindings: %w", err)
		}
		if len(bindings.GetItems()) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// deletionBlocked saves in the status why the binding can't be deleted yet, and returns the error so that it is tried
// again. Tenants can read the status, so the reason must not have identifiers of users or the text of the errors; those
// are in the log. It must not change between attempts either, because each update produces an event that starts another
// one.
func (t *task) deletionBlocked(ctx context.Context, reason string, cause error) error {
	message := "Waiting to delete the role binding. " + reason
	if t.binding.GetStatus().GetMessage() == message {
		return cause
	}
	t.setDefaults()
	t.binding.GetStatus().SetMessage(message)
	_, err := t.r.roleBindingsClient.Update(ctx, privatev1.RoleBindingsUpdateRequest_builder{
		Object:     t.binding,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.message"}},
	}.Build())
	return errors.Join(cause, err)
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

// isNotFound reports whether an error says that an object of the fulfillment API or of Keycloak doesn't exist.
func isNotFound(err error) bool {
	if apiErr, ok := errors.AsType[*apiclient.APIError](err); ok {
		return apiErr.StatusCode == http.StatusNotFound
	}
	return grpcstatus.Code(err) == grpccodes.NotFound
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
