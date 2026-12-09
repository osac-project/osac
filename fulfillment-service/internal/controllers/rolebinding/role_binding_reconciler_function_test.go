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
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const tenantAdminID = "019dd9f6-36cd-78bf-9fa2-1be4464108b0"

type mockRolesClient struct {
	privatev1.RolesClient
	err error
}

func (m mockRolesClient) Get(_ context.Context, request *privatev1.RolesGetRequest, _ ...grpc.CallOption) (*privatev1.RolesGetResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	return privatev1.RolesGetResponse_builder{Object: privatev1.Role_builder{
		Id: request.GetId(), Metadata: privatev1.Metadata_builder{Name: "tenant-admin"}.Build(),
	}.Build()}.Build(), nil
}

func (m mockRolesClient) List(context.Context, *privatev1.RolesListRequest, ...grpc.CallOption) (*privatev1.RolesListResponse, error) {
	return &privatev1.RolesListResponse{}, nil
}

type mockRoleBindingsClient struct {
	privatev1.RoleBindingsClient
	items  []*privatev1.RoleBinding
	update *privatev1.RoleBindingsUpdateRequest
	err    error
}

func (m *mockRoleBindingsClient) Update(_ context.Context, req *privatev1.RoleBindingsUpdateRequest, _ ...grpc.CallOption) (*privatev1.RoleBindingsUpdateResponse, error) {
	m.update = req
	return nil, m.err
}

func (m *mockRoleBindingsClient) List(context.Context, *privatev1.RoleBindingsListRequest, ...grpc.CallOption) (*privatev1.RoleBindingsListResponse, error) {
	return privatev1.RoleBindingsListResponse_builder{Items: m.items, Total: int32(len(m.items))}.Build(), nil
}

type mockUsersClient struct {
	privatev1.UsersClient
	user *privatev1.User
}

func (m mockUsersClient) Get(context.Context, *privatev1.UsersGetRequest, ...grpc.CallOption) (*privatev1.UsersGetResponse, error) {
	return privatev1.UsersGetResponse_builder{Object: m.user}.Build(), nil
}

func (m mockUsersClient) List(context.Context, *privatev1.UsersListRequest, ...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	return privatev1.UsersListResponse_builder{Items: []*privatev1.User{m.user}, Total: 1}.Build(), nil
}

var _ = Describe("RoleBinding Keycloak projection", func() {
	var (
		client     *mockRoleBindingsClient
		keycloak   *idp.MockClientInterface
		reconciler *function
		binding    *privatev1.RoleBinding
		ref        *privatev1.UserReference
	)

	BeforeEach(func() {
		keycloak = idp.NewMockClientInterface(gomock.NewController(GinkgoT()))
		client = &mockRoleBindingsClient{}
		reconciler = &function{
			logger: slog.Default(), roleBindingsClient: client, idpClient: keycloak, rolesClient: mockRolesClient{},
			maskCalculator: masks.NewCalculator().Build(),
			usersClient: mockUsersClient{user: privatev1.User_builder{
				Id: "user", Metadata: privatev1.Metadata_builder{Tenant: "a"}.Build(),
				Spec:   privatev1.UserSpec_builder{Enabled: true}.Build(),
				Status: privatev1.UserStatus_builder{KeycloakUserId: "keycloak-user"}.Build(),
			}.Build()},
		}
		ref = privatev1.UserReference_builder{Id: "user"}.Build()
		binding = privatev1.RoleBinding_builder{
			Id:       "binding",
			Metadata: privatev1.Metadata_builder{Tenant: "a", Version: 3}.Build(),
			Spec: privatev1.RoleBindingSpec_builder{
				Users: []*privatev1.UserReference{ref},
				Role:  privatev1.RoleReference_builder{Id: tenantAdminID, Name: "tenant-admin", Tenant: "shared"}.Build(),
			}.Build(),
		}.Build()
	})

	It("requires the configured dependencies", func() {
		_, err := NewFunction().Build()
		Expect(err).To(MatchError("logger is mandatory"))
		_, err = NewFunction().SetLogger(slog.Default()).Build()
		Expect(err).To(MatchError("connection is mandatory"))
		_, err = NewFunction().SetLogger(slog.Default()).SetConnection(&grpc.ClientConn{}).Build()
		Expect(err).To(MatchError("IDP client is mandatory"))
		_, err = NewFunction().SetLogger(slog.Default()).SetConnection(&grpc.ClientConn{}).SetIdpClient(keycloak).Build()
		Expect(err).NotTo(HaveOccurred())
	})

	It("records cleanup state before assigning roles and reports readiness after projection", func(ctx context.Context) {
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(client.update.GetLock()).To(BeTrue())
		Expect(client.update.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(client.update.GetObject().GetMetadata().GetVersion()).To(BeEquivalentTo(3))
		Expect(binding.GetStatus().GetUsers()).To(ConsistOf(ref))
		Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING))

		client.items = []*privatev1.RoleBinding{binding}
		keycloak.EXPECT().GetUserTenantRoles(ctx, "a", "keycloak-user").Return(nil, nil)
		keycloak.EXPECT().AssignTenantRolesToUser(ctx, "a", "keycloak-user", []*idp.Role{{Name: "tenant-admin"}}).Return(nil)
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
	})

	It("keeps unresolved Roles on the terminal failure path", func(ctx context.Context) {
		reconciler.rolesClient = mockRolesClient{err: status.Error(codes.NotFound, "missing Role")}
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
		Expect(binding.GetStatus().GetUsers()).To(BeEmpty())
	})

	It("retries when assignment succeeds but its response is lost", func(ctx context.Context) {
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		failure := errors.New("Keycloak did not return a response")
		gomock.InOrder(
			keycloak.EXPECT().GetUserTenantRoles(ctx, "a", "keycloak-user").Return(nil, nil),
			keycloak.EXPECT().AssignTenantRolesToUser(ctx, "a", "keycloak-user", []*idp.Role{{Name: "tenant-admin"}}).Return(failure),
			keycloak.EXPECT().GetUserTenantRoles(ctx, "a", "keycloak-user").Return([]*idp.Role{{Name: "tenant-admin"}}, nil),
		)
		err := reconciler.Run(ctx, binding)
		Expect(err).To(MatchError(failure))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(binding.GetStatus().GetUsers()).To(ConsistOf(ref))
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
	})

	It("retries while the User is waiting for a Keycloak identity", func(ctx context.Context) {
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		user := reconciler.usersClient.(mockUsersClient).user
		user.GetStatus().SetKeycloakUserId("")
		Expect(controllers.IsRequeueable(reconciler.Run(ctx, binding))).To(BeTrue())
		Expect(binding.GetStatus().GetUsers()).To(ConsistOf(ref))
	})

	It("preserves a projection supplied by another live binding during deletion", func(ctx context.Context) {
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		binding.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		client.items = []*privatev1.RoleBinding{privatev1.RoleBinding_builder{Spec: binding.GetSpec()}.Build()}
		keycloak.EXPECT().GetUserTenantRoles(ctx, "a", "keycloak-user").Return([]*idp.Role{{Name: "tenant-admin"}}, nil)
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(binding.GetMetadata().GetFinalizers()).To(BeEmpty())
	})

	It("retains its finalizer and retries failed revocations", func(ctx context.Context) {
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		binding.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		current := []*idp.Role{{Name: "tenant-admin"}, {Name: "unrelated-role"}}
		failure := errors.New("Keycloak unavailable")
		keycloak.EXPECT().GetUserTenantRoles(ctx, "a", "keycloak-user").Return(current, nil).Times(2)
		gomock.InOrder(
			keycloak.EXPECT().RemoveTenantRolesFromUser(ctx, "a", "keycloak-user", current[:1]).Return(failure),
			keycloak.EXPECT().RemoveTenantRolesFromUser(ctx, "a", "keycloak-user", current[:1]).Return(nil),
		)
		err := reconciler.Run(ctx, binding)
		Expect(err).To(MatchError(failure))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(binding.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(reconciler.Run(ctx, binding)).To(Succeed())
		Expect(binding.GetMetadata().GetFinalizers()).To(BeEmpty())
	})
})
