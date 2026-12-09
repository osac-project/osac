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
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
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
	idpClient          idp.ClientInterface
	maskCalculator     *masks.Calculator
}

const retryDelay = 2 * time.Second

var errRealmRoleNotFound = errors.New("role does not exist in Keycloak")

// Run reconciles the realm role named by a persisted RoleBinding.
func (r *function) Run(ctx context.Context, binding *privatev1.RoleBinding) error {
	before := proto.Clone(binding).(*privatev1.RoleBinding)
	t := task{r: r, binding: binding}
	reconcileErr := t.reconcile(ctx)
	if reconcileErr != nil {
		binding.GetStatus().SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
		binding.GetStatus().SetMessage("Waiting to reconcile Keycloak role mapping")
	}
	mask := r.maskCalculator.Calculate(before, binding)
	if len(mask.GetPaths()) != 0 {
		_, err := r.roleBindingsClient.Update(ctx, privatev1.RoleBindingsUpdateRequest_builder{
			Object: binding, UpdateMask: mask, Lock: true,
		}.Build())
		if err != nil {
			return errors.Join(err, reconcileErr)
		}
	}
	if reconcileErr != nil {
		return controllers.RequeueAfter(reconcileErr, retryDelay)
	}
	return nil
}

type task struct {
	r       *function
	binding *privatev1.RoleBinding
}

func (t *task) reconcile(ctx context.Context) error {
	binding := t.binding
	metadata := binding.GetMetadata()
	if metadata == nil {
		metadata = &privatev1.Metadata{}
		binding.SetMetadata(metadata)
	}
	deleting := metadata.HasDeletionTimestamp()
	hasFinalizer := slices.Contains(metadata.GetFinalizers(), finalizers.Controller)
	if deleting && !hasFinalizer {
		return nil
	}
	if !binding.HasStatus() {
		binding.SetStatus(&privatev1.RoleBindingStatus{})
	}
	bindingStatus := binding.GetStatus()
	tracked := bindingStatus.GetUsers()
	var desired []*privatev1.UserReference
	if !deleting {
		desired = binding.GetSpec().GetUsers()
		if bindingStatus.GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED {
			return nil
		}
		if !hasFinalizer {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), finalizers.Controller))
			bindingStatus.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
			return nil
		}
	}

	desiredIDs := make(map[string]bool, len(desired))
	for _, user := range desired {
		desiredIDs[user.GetId()] = true
	}
	trackedIDs := make(map[string]bool, len(tracked))
	for _, user := range tracked {
		trackedIDs[user.GetId()] = true
	}
	if !deleting && bindingStatus.GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_READY &&
		slices.EqualFunc(tracked, desired, sameUser) {
		return nil
	}

	if len(tracked) == 0 && len(desired) == 0 {
		t.finish(desired, deleting)
		return nil
	}
	ref := binding.GetSpec().GetRole()
	roleName := ref.GetName()
	// The canonical name remains available for cleanup if the Role is gone.
	if !deleting || roleName == "" {
		role, err := t.getRoleByNameOrID(ctx, controllers.RefKeyStr(ref))
		switch {
		case err == nil:
			roleName = role.GetMetadata().GetName()
		case status.Code(err) != codes.NotFound:
			return fmt.Errorf("resolve Role for Keycloak mapping: %w", err)
		case deleting:
			t.finish(desired, deleting)
			return nil
		default:
			bindingStatus.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
			bindingStatus.SetMessage("Role could not be resolved for Keycloak mapping")
			return nil
		}
	}

	// Persist every user we may touch before calling Keycloak so concurrent
	// spec changes and ambiguous responses cannot lose cleanup information.
	initialTracked := len(tracked)
	for _, user := range desired {
		if !trackedIDs[user.GetId()] {
			tracked = append(tracked, user)
			trackedIDs[user.GetId()] = true
		}
	}
	if len(tracked) != initialTracked {
		bindingStatus.SetUsers(tracked)
		bindingStatus.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING)
		return nil
	}

	var syncErr error
	for _, user := range tracked {
		err := t.reconcileUser(ctx, user.GetId(), roleName, desiredIDs[user.GetId()])
		if errors.Is(err, errRealmRoleNotFound) {
			bindingStatus.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED)
			bindingStatus.SetMessage(errRealmRoleNotFound.Error())
			return nil
		}
		if err != nil {
			syncErr = errors.Join(syncErr, fmt.Errorf("reconcile mapping for User %q: %w", user.GetId(), err))
		}
	}
	if syncErr == nil {
		t.finish(desired, deleting)
	}
	return syncErr
}

func sameUser(a, b *privatev1.UserReference) bool {
	return a.GetId() == b.GetId()
}

func (t *task) finish(desired []*privatev1.UserReference, deleting bool) {
	if deleting {
		metadata := t.binding.GetMetadata()
		metadata.SetFinalizers(slices.DeleteFunc(metadata.GetFinalizers(), func(value string) bool {
			return value == finalizers.Controller
		}))
		return
	}
	bindingStatus := t.binding.GetStatus()
	bindingStatus.SetUsers(desired)
	bindingStatus.SetState(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY)
	bindingStatus.ClearMessage()
}

func (t *task) reconcileUser(ctx context.Context, id, roleName string, desired bool) error {
	result, err := t.r.usersClient.Get(ctx, privatev1.UsersGetRequest_builder{Id: id}.Build())
	if !desired && status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	keycloakID := result.GetObject().GetStatus().GetKeycloakUserId()
	if keycloakID == "" {
		if desired {
			return errors.New("waiting for the User's Keycloak identity")
		}
		return nil
	}
	tenant := t.binding.GetMetadata().GetTenant()
	current, err := t.r.idpClient.GetUserTenantRoles(ctx, tenant, keycloakID)
	var apiErr *apiclient.APIError
	if !desired && errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	index := slices.IndexFunc(current, func(role *idp.Role) bool { return role.Name == roleName })
	if desired {
		if index >= 0 {
			return nil
		}
		err := t.r.idpClient.AssignTenantRolesToUser(ctx, tenant, keycloakID, []*idp.Role{{Name: roleName}})
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			// The user can also disappear between the mapping read and the write.
			_, roleErr := t.r.idpClient.GetRealmRole(ctx, roleName)
			if errors.As(roleErr, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				return errRealmRoleNotFound
			}
		}
		return err
	}
	if index < 0 {
		return nil
	}
	preserved, err := t.hasOtherBinding(ctx, keycloakID, roleName)
	if err != nil || preserved {
		return err
	}
	err = t.r.idpClient.RemoveTenantRolesFromUser(ctx, tenant, keycloakID, []*idp.Role{current[index]})
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}

// Realm mappings are shared by every Fulfillment User linked to this identity.
func (t *task) hasOtherBinding(ctx context.Context, keycloakID, roleName string) (bool, error) {
	filter := fmt.Sprintf("this.status.keycloak_user_id == %q && this.metadata.deletion_timestamp == null", keycloakID)
	users, err := dao.DrainPages(ctx, func(ctx context.Context, limit, offset int32) ([]*privatev1.User, int32, error) {
		page, err := t.r.usersClient.List(ctx, privatev1.UsersListRequest_builder{
			Filter: &filter, Limit: &limit, Offset: &offset,
		}.Build())
		return page.GetItems(), page.GetTotal(), err
	})
	if err != nil {
		return false, fmt.Errorf("list Users with the same Keycloak identity: %w", err)
	}
	for _, user := range users {
		filter := fmt.Sprintf("this.id != %q && this.metadata.tenant == %q && this.spec.role.name == %q && this.spec.users.exists(u, u.id == %q) && this.metadata.deletion_timestamp == null",
			t.binding.GetId(), user.GetMetadata().GetTenant(), roleName, user.GetId())
		page, err := t.r.roleBindingsClient.List(ctx, privatev1.RoleBindingsListRequest_builder{
			Filter: &filter, Limit: new(int32(1)),
		}.Build())
		if err != nil {
			return false, fmt.Errorf("check other RoleBindings for the same mapping: %w", err)
		}
		if len(page.GetItems()) != 0 {
			return true, nil
		}
	}
	return false, nil
}

func (t *task) getRoleByNameOrID(ctx context.Context, nameOrID string) (*privatev1.Role, error) {
	// Try fetching by ID first
	roleResponse, err := t.r.rolesClient.Get(ctx, privatev1.RolesGetRequest_builder{
		Id: nameOrID,
	}.Build())
	if err == nil {
		return roleResponse.GetObject(), nil
	}
	if status.Code(err) != codes.NotFound {
		return nil, err
	}

	// If not found by ID, try listing by name
	t.r.logger.DebugContext(ctx, "Role not found by ID, trying by name",
		slog.String("name_or_id", nameOrID),
	)

	filter := fmt.Sprintf("this.metadata.name == %q", nameOrID)
	listResponse, err := t.r.rolesClient.List(ctx, privatev1.RolesListRequest_builder{
		Filter: &filter,
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list roles by name: %w", err)
	}

	roles := listResponse.GetItems()
	if len(roles) == 0 {
		return nil, status.Error(codes.NotFound, "Role was not found")
	}
	if len(roles) > 1 {
		return nil, status.Error(codes.NotFound, "Role name resolved to multiple results")
	}

	return roles[0], nil
}
