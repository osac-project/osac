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

const (
	// retryDelay is the initial delay before trying again after an error. It grows with each attempt, up to one minute.
	retryDelay = time.Second

	// identityDelay is the delay before checking again if a user has a Keycloak ID. It may never get one, so it is long
	// enough to have no effect on the other role bindings.
	identityDelay = 5 * time.Minute
)

// These are the messages of the status while there is work left. Tenants can read them, so they only have fixed texts
// and status codes; the identifiers of users and the text of errors are in the log. Each update of the status produces an
// event that starts another attempt, so a message must be the same as long as the reason is the same.
const (
	applyingMessage = "The role is still being applied"
	failedMessage   = "Failed to apply the role: "
	deletingMessage = "Waiting to remove the role before the role binding is deleted"
)

// Run executes the reconciliation logic for the given role binding.
func (r *function) Run(ctx context.Context, binding *privatev1.RoleBinding) error {
	if binding.GetSpec().HasAccountUse() {
		// The live binding is evaluated by Fulfillment; it has no Keycloak subjects or finalizer.
		return nil
	}
	oldBinding := proto.Clone(binding).(*privatev1.RoleBinding)

	task := &task{
		r:       r,
		binding: binding,
		saved:   oldBinding,
	}

	var err error
	if binding.HasMetadata() && binding.GetMetadata().HasDeletionTimestamp() {
		err = task.delete(ctx)
	} else {
		err = task.update(ctx)
	}

	// Save the changes also when there is an error, because the status says what is left to do:
	err = errors.Join(err, task.save(ctx))
	if err != nil {
		return err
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

	// saved is the role binding as it is in the server.
	saved *privatev1.RoleBinding
}

// save sends the changes of the role binding to the server, if there are any.
func (t *task) save(ctx context.Context) error {
	updateMask := t.r.maskCalculator.Calculate(t.saved, t.binding)
	if len(updateMask.GetPaths()) == 0 {
		return nil
	}
	response, err := t.r.roleBindingsClient.Update(ctx, privatev1.RoleBindingsUpdateRequest_builder{
		Object:     t.binding,
		UpdateMask: updateMask,
	}.Build())
	if err != nil {
		// Conflicts are retried by the shared reconciler:
		if controllers.IsConflict(err) {
			return err
		}
		return controllers.RequeueAfter(err, retryDelay)
	}

	// The next update of this pass must use the new version:
	if t.binding.HasMetadata() {
		t.binding.GetMetadata().SetVersion(response.GetObject().GetMetadata().GetVersion())
	}
	t.saved = proto.Clone(t.binding).(*privatev1.RoleBinding)
	return nil
}

func (t *task) update(ctx context.Context) error {
	if t.addFinalizer() {
		// Save also the users, so that the next pass can assign the role without another update:
		t.startApplying()
		return nil
	}
	t.setDefaults()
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
	if _, ok := errors.AsType[*idp.ErrNotFound](err); ok {
		return true
	}
	if apiErr, ok := errors.AsType[*apiclient.APIError](err); ok {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
			return false
		case http.StatusNotFound:
			// Keycloak didn't say that something doesn't exist, so this can be a proxy without a route:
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

// describeError returns the fixed text for a permanent error.
func describeError(err error) string {
	if _, ok := errors.AsType[*idp.ErrNotFound](err); ok {
		return "the user or the role doesn't exist in the identity provider"
	}
	if apiErr, ok := errors.AsType[*apiclient.APIError](err); ok {
		return fmt.Sprintf("the identity provider answered with status %d", apiErr.StatusCode)
	}
	return fmt.Sprintf("the request was rejected with code %s", grpcstatus.Code(err))
}

// errNoIdentity means that a user has no Keycloak ID. The user reconciler sets it, and nothing notifies this one.
var errNoIdentity = errors.New("user has no Keycloak ID")

// failures are the errors of the users of a role binding, by what to do about them.
type failures struct {
	retry     []error
	identity  []error
	permanent []error
}

func (f *failures) add(err error) {
	switch {
	case errors.Is(err, errNoIdentity):
		f.identity = append(f.identity, err)
	case isPermanent(err):
		f.permanent = append(f.permanent, err)
	default:
		f.retry = append(f.retry, err)
	}
}

func (f *failures) empty() bool {
	return len(f.retry) == 0 && len(f.identity) == 0 && len(f.permanent) == 0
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

// syncRoleAssignments gives the role to the users of the spec, and takes it from the users that aren't there any more.
//
// The users of the status are those that may have the role in Keycloak. They are saved before the role is assigned, so
// that it can always be removed again, whatever happens in between. Only the READY state means that all of them have it.
func (t *task) syncRoleAssignments(ctx context.Context) error {
	status := t.binding.GetStatus()
	desiredIDs := userIDs(t.binding.GetSpec().GetUsers())
	var assignedIDs []string
	if status.GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_READY {
		assignedIDs = userIDs(status.GetUsers())
		if sameElements(desiredIDs, assignedIDs) {
			return nil
		}
	}

	// Fetch the Role by name or ID
	role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(t.binding.GetSpec().GetRole()))
	if err != nil {
		t.r.logger.ErrorContext(ctx, "Failed to fetch role",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		t.startApplying()
		if !isPermanent(err) {
			return controllers.RequeueAfter(err, retryDelay)
		}
		t.setFailed("it doesn't exist or can't be identified")
		return nil
	}

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		status.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
		status.SetMessage("Role does not require a Keycloak mapping")
		status.SetUsers(nil)
		return nil
	}

	t.startApplying()
	err = t.save(ctx)
	if err != nil {
		return err
	}

	var failed failures
	users := slices.Clone(t.binding.GetSpec().GetUsers())
	for _, userRef := range status.GetUsers() {
		if slices.Contains(desiredIDs, userRef.GetId()) {
			continue
		}
		err := t.removeRoleFromUser(ctx, role, keycloakRoles, clientID, userRef.GetId())
		if err != nil {
			users = append(users, userRef)
			failed.add(err)
		}
	}
	for _, userID := range desiredIDs {
		if slices.Contains(assignedIDs, userID) {
			continue
		}
		err := t.assignRoleToUser(ctx, role, keycloakRoles, clientID, userID)
		if err != nil {
			failed.add(err)
		}
	}
	status.SetUsers(users)

	switch {
	case failed.empty():
		status.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
		status.SetMessage(fmt.Sprintf("Role %s assigned to %d user(s)", role.GetMetadata().GetName(), len(desiredIDs)))
		t.r.logger.InfoContext(ctx, "Role binding synced",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.String("role", role.GetMetadata().GetName()),
			slog.Int("users", len(desiredIDs)),
		)
	case len(failed.permanent) > 0:
		t.setFailed(describeError(failed.permanent[0]))
	}
	if len(failed.retry) > 0 {
		return controllers.RequeueAfter(errors.Join(failed.retry...), retryDelay)
	}
	return controllers.RequeueAtInterval(errors.Join(failed.identity...), identityDelay)
}

// startApplying records that the users of the spec may have the role from now on, and that there is work left. A FAILED
// binding stays so until everything is applied, so that the state doesn't change with each attempt.
func (t *task) startApplying() {
	t.setDefaults()
	status := t.binding.GetStatus()
	users := slices.Clone(status.GetUsers())
	known := userIDs(users)
	for _, userRef := range t.binding.GetSpec().GetUsers() {
		if !slices.Contains(known, userRef.GetId()) {
			users = append(users, userRef)
		}
	}
	status.SetUsers(users)
	if status.GetState() != privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED ||
		!strings.HasPrefix(status.GetMessage(), failedMessage) {
		status.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
		status.SetMessage(applyingMessage)
	}
}

func (t *task) setFailed(reason string) {
	t.binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
	t.binding.GetStatus().SetMessage(failedMessage + reason)
}

// assignRoleToUser gives the Keycloak roles to a user.
func (t *task) assignRoleToUser(ctx context.Context, role *privatev1.Role, keycloakRoles []*idp.Role,
	clientID, userID string) (err error) {
	defer func() {
		if err != nil {
			t.logUserError(ctx, "Failed to assign role to user", role, userID, err)
		}
	}()
	userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
		Id: userID,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to fetch user: %w", err)
	}
	idpUserID := userResp.GetObject().GetStatus().GetKeycloakUserId()
	if idpUserID == "" {
		return errNoIdentity
	}
	tenantName := t.binding.GetMetadata().GetTenant()
	if clientID != "" {
		// Client-level role (e.g., realm-management). mapRoleToKeycloak never returns a clientID today, so
		// AssignClientRolesToUser and RemoveClientRolesFromUser don't recognize missing resources. If that changes, they
		// need the same isMissing handling as the tenant-level pair, also for "Client not found". Without it, a missing
		// user, role or client is retried forever, and blocks the deletion of the binding.
		return t.r.idpClient.AssignClientRolesToUser(ctx, tenantName, idpUserID, clientID, keycloakRoles)
	}
	// Tenant-level role
	return t.r.idpClient.AssignTenantRolesToUser(ctx, tenantName, idpUserID, keycloakRoles)
}

func (t *task) logUserError(ctx context.Context, message string, role *privatev1.Role, userID string, err error) {
	t.r.logger.ErrorContext(ctx, message,
		slog.String("role_binding_id", t.binding.GetId()),
		slog.String("user_id", userID),
		slog.String("role", role.GetMetadata().GetName()),
		slog.Any("error", err),
	)
}

// userIDs returns the identifiers of the users, without duplicates.
func userIDs(refs []*privatev1.UserReference) []string {
	var ids []string
	for _, ref := range refs {
		if !slices.Contains(ids, ref.GetId()) {
			ids = append(ids, ref.GetId())
		}
	}
	return ids
}

// sameElements compares two lists without duplicates, in any order.
func sameElements(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(item string) bool {
		return !slices.Contains(b, item)
	})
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
		t.r.logger.ErrorContext(ctx, "Failed to fetch role for deletion",
			slog.String("role_binding_id", t.binding.GetId()),
			slog.Any("error", err),
		)
		if !isPermanent(err) {
			t.setDeleting(nil)
			return controllers.RequeueAfter(err, retryDelay)
		}
		// There is no role to remove:
		t.removeFinalizer()
		return nil
	}

	// Map OSAC role to Keycloak roles
	keycloakRoles, clientID := t.mapRoleToKeycloak(role)
	if len(keycloakRoles) == 0 {
		t.removeFinalizer()
		return nil
	}

	// The state of the binding doesn't say which users have the role, and the status can have users that aren't in the
	// spec any more. Continue with the other users if one fails.
	var failed failures
	for _, userID := range userIDs(slices.Concat(t.binding.GetSpec().GetUsers(), t.binding.GetStatus().GetUsers())) {
		err := t.removeRoleFromUser(ctx, role, keycloakRoles, clientID, userID)
		if err != nil {
			failed.add(err)
		}
	}
	if !failed.empty() {
		// The role is still there also after a permanent error, so keep the finalizer and try again:
		t.setDeleting(failed.permanent)
		return controllers.RequeueAfter(errors.Join(slices.Concat(failed.retry, failed.permanent)...), retryDelay)
	}

	t.removeFinalizer()
	return nil
}

// setDeleting says in the status that the deletion waits, and why if there are permanent errors. That reason stays when
// the next attempts fail in another way, so that the status doesn't change with each attempt.
func (t *task) setDeleting(permanent []error) {
	t.setDefaults()
	status := t.binding.GetStatus()
	status.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
	switch {
	case len(permanent) > 0:
		status.SetMessage(deletingMessage + ": " + describeError(permanent[0]))
	case !strings.HasPrefix(status.GetMessage(), deletingMessage):
		status.SetMessage(deletingMessage)
	}
}

// removeRoleFromUser removes the Keycloak roles from a user. It isn't an error if there is nothing to remove, or if
// another role binding also gives the role to the user.
func (t *task) removeRoleFromUser(ctx context.Context, role *privatev1.Role, keycloakRoles []*idp.Role,
	clientID, userID string) (err error) {
	defer func() {
		if err != nil {
			t.logUserError(ctx, "Failed to remove role from user", role, userID, err)
		}
	}()

	// Fetch the user to get their Keycloak ID
	userResp, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{
		Id: userID,
	}.Build())
	if grpcstatus.Code(err) == grpccodes.NotFound {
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
	if err != nil {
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

// roleNeededByOtherBinding checks if another role binding that isn't being deleted gives the role to the Keycloak user.
// The roles of Keycloak don't belong to a tenant, so it looks at the users of all the tenants with the same Keycloak ID.
// This binding doesn't match, because it is being deleted or doesn't have the user in the spec any more.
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
		filter := fmt.Sprintf(
			"this.metadata.deletion_timestamp == null && "+
				"(this.spec.role.id == %q || this.spec.role.name == %q) && "+
				"this.spec.users.exists(u, u.id == %q)",
			role.GetId(), role.GetMetadata().GetName(), user.GetId(),
		)
		bindings, err := dao.DrainPages(ctx,
			func(ctx context.Context, limit, offset int32) ([]*privatev1.RoleBinding, int32, error) {
				page, err := t.r.roleBindingsClient.List(ctx, privatev1.RoleBindingsListRequest_builder{
					Filter: &filter, Limit: &limit, Offset: &offset,
				}.Build())
				return page.GetItems(), page.GetTotal(), err
			})
		if err != nil {
			return false, fmt.Errorf("failed to list role bindings: %w", err)
		}
		for _, binding := range bindings {
			// Some roles are only in Keycloak for the bindings of the system tenant:
			other := &task{r: t.r, binding: binding}
			if keycloakRoles, _ := other.mapRoleToKeycloak(role); len(keycloakRoles) > 0 {
				return true, nil
			}
		}
	}
	return false, nil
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
