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
	"maps"
	"net/http"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var logger = slog.Default()

// mockRoleBindingsClient implements the minimal RoleBindingsClient interface for testing.
type mockRoleBindingsClient struct {
	privatev1.RoleBindingsClient
	calls        *[]string
	updateCalled bool
	updateReq    *privatev1.RoleBindingsUpdateRequest
	updateErr    error

	// live maps the identifiers of users to the bindings that aren't being deleted and reference them.
	live    map[string]*privatev1.RoleBinding
	listErr error
}

func (m *mockRoleBindingsClient) List(
	_ context.Context,
	req *privatev1.RoleBindingsListRequest,
	_ ...grpc.CallOption,
) (*privatev1.RoleBindingsListResponse, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	Expect(req.GetFilter()).To(ContainSubstring("this.metadata.deletion_timestamp == null"))
	response := &privatev1.RoleBindingsListResponse{}
	for userID, binding := range m.live {
		if strings.Contains(req.GetFilter(), fmt.Sprintf("u.id == %q", userID)) {
			response.SetItems(append(response.GetItems(), binding))
		}
	}
	return response, nil
}

func (m *mockRoleBindingsClient) Update(
	_ context.Context,
	req *privatev1.RoleBindingsUpdateRequest,
	_ ...grpc.CallOption,
) (*privatev1.RoleBindingsUpdateResponse, error) {
	if m.calls != nil {
		*m.calls = append(*m.calls, "role-binding-update")
	}
	m.updateCalled = true
	m.updateReq = req
	if m.updateErr != nil {
		return nil, m.updateErr
	}
	return &privatev1.RoleBindingsUpdateResponse{Object: req.GetObject()}, nil
}

// mockRolesClient implements the minimal RolesClient interface for testing.
type mockRolesClient struct {
	privatev1.RolesClient
	getResponse  *privatev1.RolesGetResponse
	getErr       error
	listResponse *privatev1.RolesListResponse
	listErr      error
}

func (m *mockRolesClient) Get(
	_ context.Context,
	_ *privatev1.RolesGetRequest,
	_ ...grpc.CallOption,
) (*privatev1.RolesGetResponse, error) {
	return m.getResponse, m.getErr
}

func (m *mockRolesClient) List(
	_ context.Context,
	_ *privatev1.RolesListRequest,
	_ ...grpc.CallOption,
) (*privatev1.RolesListResponse, error) {
	return m.listResponse, m.listErr
}

// mockUsersClient implements the minimal UsersClient interface for testing.
type mockUsersClient struct {
	privatev1.UsersClient
	getResponse *privatev1.UsersGetResponse
	getErr      error
	users       map[string]*privatev1.User
}

func (m *mockUsersClient) Get(
	_ context.Context,
	req *privatev1.UsersGetRequest,
	_ ...grpc.CallOption,
) (*privatev1.UsersGetResponse, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	if m.getResponse != nil {
		return m.getResponse, nil
	}
	if m.users != nil {
		if user, ok := m.users[req.GetId()]; ok {
			return &privatev1.UsersGetResponse{Object: user}, nil
		}
	}
	return nil, grpcstatus.Errorf(grpccodes.NotFound, "user %q not found", req.GetId())
}

func (m *mockUsersClient) List(
	_ context.Context,
	req *privatev1.UsersListRequest,
	_ ...grpc.CallOption,
) (*privatev1.UsersListResponse, error) {
	var matches []*privatev1.User
	for _, id := range slices.Sorted(maps.Keys(m.users)) {
		user := m.users[id]
		if req.GetFilter() == fmt.Sprintf("this.status.keycloak_user_id == %q", user.GetStatus().GetKeycloakUserId()) {
			matches = append(matches, user)
		}
	}
	start := min(int(req.GetOffset()), len(matches))
	end := min(start+int(req.GetLimit()), len(matches))
	return privatev1.UsersListResponse_builder{
		Items: matches[start:end], Size: int32(end - start), Total: int32(len(matches)),
	}.Build(), nil
}

// mockTenantsClient records Tenant lookup and signal calls without requiring a
// live gRPC connection.
type mockTenantsClient struct {
	privatev1.TenantsClient
	calls     *[]string
	listResp  *privatev1.TenantsListResponse
	listErr   error
	signalReq *privatev1.TenantsSignalRequest
	signalErr error
}

func (m *mockTenantsClient) List(
	_ context.Context,
	_ *privatev1.TenantsListRequest,
	_ ...grpc.CallOption,
) (*privatev1.TenantsListResponse, error) {
	if m.calls != nil {
		*m.calls = append(*m.calls, "tenant-list")
	}
	if m.listErr != nil {
		return nil, m.listErr
	}
	if m.listResp != nil {
		return m.listResp, nil
	}
	return &privatev1.TenantsListResponse{}, nil
}

func (m *mockTenantsClient) Signal(
	_ context.Context,
	req *privatev1.TenantsSignalRequest,
	_ ...grpc.CallOption,
) (*privatev1.TenantsSignalResponse, error) {
	if m.calls != nil {
		*m.calls = append(*m.calls, "tenant-signal")
	}
	m.signalReq = req
	if m.signalErr != nil {
		return nil, m.signalErr
	}
	return &privatev1.TenantsSignalResponse{}, nil
}

// hasFinalizer checks if the controller finalizer is present.
func hasFinalizer(binding *privatev1.RoleBinding) bool {
	return slices.Contains(binding.GetMetadata().GetFinalizers(), finalizers.Controller)
}

func userRefs(ids ...string) []*privatev1.UserReference {
	refs := make([]*privatev1.UserReference, len(ids))
	for i, id := range ids {
		refs[i] = privatev1.UserReference_builder{Id: id}.Build()
	}
	return refs
}

// newMockUsersClient creates a mock users client that returns users with Keycloak IDs.
// userIDs should be a list of user IDs (e.g., "user-1", "user-2").
// The Keycloak ID for each user will be "keycloak-<userID>".
func newMockUsersClient(userIDs ...string) *mockUsersClient {
	users := make(map[string]*privatev1.User)
	for _, userID := range userIDs {
		users[userID] = privatev1.User_builder{
			Id: userID,
			Status: privatev1.UserStatus_builder{
				KeycloakUserId: "keycloak-" + userID,
			}.Build(),
		}.Build()
	}
	return &mockUsersClient{users: users}
}

func seededTestRole(name string) *privatev1.Role {
	const tenantAdminID = "019dd9f6-36cd-78bf-9fa2-1be4464108b0"
	const tenantReaderID = "019dd9f6-36ce-78fc-96d8-b87cf58bf14c"
	ids := map[string]string{
		auth.TenantAdminRole:  tenantAdminID,
		auth.TenantReaderRole: tenantReaderID,
	}
	return privatev1.Role_builder{
		Id:       ids[name],
		Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SharedTenant}.Build(),
	}.Build()
}

var _ = Describe("RoleBinding Reconciler", func() {
	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	Describe("FunctionBuilder", func() {
		It("should build function successfully with all dependencies", func() {
			idpClient := idp.NewMockClientInterface(ctrl)

			builder := NewFunction().
				SetLogger(logger).
				SetConnection(&grpc.ClientConn{}).
				SetIdpClient(idpClient)

			fn, err := builder.Build()

			Expect(err).ToNot(HaveOccurred())
			Expect(fn).ToNot(BeNil())
			Expect(fn.logger).To(Equal(logger))
			Expect(fn.idpClient).To(Equal(idpClient))
		})

		It("should return error when logger is missing", func() {
			builder := NewFunction()

			_, err := builder.Build()

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("logger is mandatory"))
		})

		It("should return error when connection is missing", func() {
			builder := NewFunction().SetLogger(logger)

			_, err := builder.Build()

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("connection is mandatory"))
		})

		It("should return error when IDP client is missing", func() {
			builder := NewFunction().
				SetLogger(logger).
				SetConnection(&grpc.ClientConn{})

			_, err := builder.Build()

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("IDP client is mandatory"))
		})
	})

	Describe("Run", func() {
		It("should call update and persist changes", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1")

			bindingsClient := &mockRoleBindingsClient{}
			idpClient := idp.NewMockClientInterface(ctrl)
			// When binding already has finalizer, update will call syncRoleAssignments
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil).
				Times(1)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-run",
				Metadata: privatev1.Metadata_builder{
					Tenant:     "test-org",
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).ToNot(HaveOccurred())
			Expect(bindingsClient.updateCalled).To(BeTrue())
		})

		It("should call delete for bindings with deletion timestamp", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1")

			bindingsClient := &mockRoleBindingsClient{}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      &mockTenantsClient{},
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			deletionTime := timestamppb.Now()
			binding := privatev1.RoleBinding_builder{
				Id: "rb-delete-run",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					Finalizers:        []string{finalizers.Controller},
					DeletionTimestamp: deletionTime,
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(binding)).To(BeFalse())
		})

		It("should signal the parent tenant after the RoleBinding archival update commits", func() {
			calls := []string{}
			role := seededTestRole(auth.TenantReaderRole)
			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}
			usersClient := newMockUsersClient("user-1")
			bindingsClient := &mockRoleBindingsClient{calls: &calls}
			tenantsClient := &mockTenantsClient{
				calls: &calls,
				listResp: &privatev1.TenantsListResponse{
					Items: []*privatev1.Tenant{
						privatev1.Tenant_builder{
							Id: "tenant-id-1",
							Metadata: privatev1.Metadata_builder{
								DeletionTimestamp: timestamppb.Now(),
							}.Build(),
						}.Build(),
					},
					Size: 1,
				},
			}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      tenantsClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-signal",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					DeletionTimestamp: timestamppb.Now(),
					Finalizers:        []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetMetadata().GetFinalizers()).To(BeEmpty())
			Expect(calls).To(Equal([]string{"role-binding-update", "tenant-list", "tenant-signal"}))
			Expect(tenantsClient.signalReq.GetId()).To(Equal("tenant-id-1"))
		})

		It("should not fail RoleBinding archival when tenant signaling fails", func() {
			calls := []string{}
			role := seededTestRole(auth.TenantReaderRole)
			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}
			usersClient := newMockUsersClient("user-1")
			bindingsClient := &mockRoleBindingsClient{calls: &calls}
			tenantsClient := &mockTenantsClient{
				calls:     &calls,
				signalErr: fmt.Errorf("signal failed"),
				listResp: &privatev1.TenantsListResponse{
					Items: []*privatev1.Tenant{
						privatev1.Tenant_builder{
							Id: "tenant-id-1",
							Metadata: privatev1.Metadata_builder{
								DeletionTimestamp: timestamppb.Now(),
							}.Build(),
						}.Build(),
					},
					Size: 1,
				},
			}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      tenantsClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-signal-failed-signal",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					DeletionTimestamp: timestamppb.Now(),
					Finalizers:        []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetMetadata().GetFinalizers()).To(BeEmpty())
			Expect(calls).To(Equal([]string{"role-binding-update", "tenant-list", "tenant-signal"}))
		})

		It("should not signal the tenant when the RoleBinding update fails", func() {
			calls := []string{}
			role := seededTestRole(auth.TenantReaderRole)
			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}
			usersClient := newMockUsersClient("user-1")
			bindingsClient := &mockRoleBindingsClient{
				calls:     &calls,
				updateErr: fmt.Errorf("update failed"),
			}
			tenantsClient := &mockTenantsClient{calls: &calls}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      tenantsClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-signal-failed",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					DeletionTimestamp: timestamppb.Now(),
					Finalizers:        []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).To(HaveOccurred())
			Expect(calls).To(Equal([]string{"role-binding-update"}))
			Expect(tenantsClient.signalReq).To(BeNil())
		})

		It("should not signal while another finalizer keeps the RoleBinding from archiving", func() {
			calls := []string{}
			role := seededTestRole(auth.TenantReaderRole)
			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}
			usersClient := newMockUsersClient("user-1")
			bindingsClient := &mockRoleBindingsClient{calls: &calls}
			tenantsClient := &mockTenantsClient{calls: &calls}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(nil)

			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      tenantsClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-signal-pending",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					DeletionTimestamp: timestamppb.Now(),
					Finalizers:        []string{finalizers.Controller, "other-finalizer"},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			err := f.Run(ctx, binding)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetMetadata().GetFinalizers()).To(Equal([]string{"other-finalizer"}))
			Expect(calls).To(Equal([]string{"role-binding-update"}))
			Expect(tenantsClient.signalReq).To(BeNil())
		})
	})

	Describe("setDefaults", func() {
		It("should set status and state to PENDING when not set", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-1",
			}.Build()

			t := &task{binding: binding}
			t.setDefaults()

			Expect(binding.HasStatus()).To(BeTrue())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING))
		})

		It("should preserve existing state", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-2",
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			t := &task{binding: binding}
			t.setDefaults()

			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
		})
	})

	Describe("addFinalizer", func() {
		It("should add finalizer when not present", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-3",
			}.Build()

			t := &task{binding: binding}
			added := t.addFinalizer()

			Expect(added).To(BeTrue())
			Expect(hasFinalizer(binding)).To(BeTrue())
		})

		It("should not add duplicate finalizer", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-4",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
			}.Build()

			t := &task{binding: binding}
			added := t.addFinalizer()

			Expect(added).To(BeFalse())
			Expect(hasFinalizer(binding)).To(BeTrue())
		})
	})

	Describe("removeFinalizer", func() {
		It("should remove finalizer when present", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-5",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller, "other-finalizer"},
				}.Build(),
			}.Build()

			t := &task{binding: binding}
			t.removeFinalizer()

			Expect(hasFinalizer(binding)).To(BeFalse())
			Expect(binding.GetMetadata().GetFinalizers()).To(Equal([]string{"other-finalizer"}))
		})

		It("should handle missing finalizer gracefully", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-test-6",
			}.Build()

			t := &task{binding: binding}
			t.removeFinalizer()

			Expect(hasFinalizer(binding)).To(BeFalse())
		})
	})

	Describe("mapRoleToKeycloak", func() {
		It("maps the canonical platform admin only in the system tenant", func() {
			role := privatev1.Role_builder{
				Id:       "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5",
				Metadata: privatev1.Metadata_builder{Name: auth.CloudProviderAdminRole, Tenant: auth.SharedTenant}.Build(),
			}.Build()
			binding := privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SystemTenant}.Build(),
			}.Build()
			t := &task{binding: binding}
			roles, clientID := t.mapRoleToKeycloak(role)
			Expect(clientID).To(BeEmpty())
			Expect(roles).To(Equal([]*idp.Role{{Name: auth.CloudProviderAdminRole}}))

			binding.GetMetadata().SetTenant("test-org")
			roles, _ = t.mapRoleToKeycloak(role)
			Expect(roles).To(BeEmpty())
		})

		It("skips a same-named replacement for a built-in role", func() {
			role := seededTestRole(auth.TenantAdminRole)
			role.SetId("replacement")
			t := &task{}
			roles, _ := t.mapRoleToKeycloak(role)
			Expect(roles).To(BeEmpty())
		})
	})

	Describe("getRoleByNameOrID", func() {
		It("should fetch role by ID successfully", func() {
			role := privatev1.Role_builder{
				Id: "role-123",
				Metadata: privatev1.Metadata_builder{
					Name: "tenant-admin",
				}.Build(),
			}.Build()

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f}

			result, err := t.getRoleByNameOrID(ctx, "role-123")

			Expect(err).ToNot(HaveOccurred())
			Expect(result.GetId()).To(Equal("role-123"))
			Expect(result.GetMetadata().GetName()).To(Equal("tenant-admin"))
		})

		It("should fetch role by name when ID not found", func() {
			role := privatev1.Role_builder{
				Id: "role-456",
				Metadata: privatev1.Metadata_builder{
					Name: "tenant-admin",
				}.Build(),
			}.Build()

			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{role},
				},
			}

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f}

			result, err := t.getRoleByNameOrID(ctx, "tenant-admin")

			Expect(err).ToNot(HaveOccurred())
			Expect(result.GetId()).To(Equal("role-456"))
			Expect(result.GetMetadata().GetName()).To(Equal("tenant-admin"))
		})

		It("should return error when role not found by ID or name", func() {
			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{},
				},
			}

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f}

			_, err := t.getRoleByNameOrID(ctx, "nonexistent")

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not found"))
		})

		It("should return error when multiple roles found by name", func() {
			role1 := privatev1.Role_builder{
				Id:       "role-1",
				Metadata: privatev1.Metadata_builder{Name: "duplicate"}.Build(),
			}.Build()
			role2 := privatev1.Role_builder{
				Id:       "role-2",
				Metadata: privatev1.Metadata_builder{Name: "duplicate"}.Build(),
			}.Build()

			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{role1, role2},
				},
			}

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f}

			_, err := t.getRoleByNameOrID(ctx, "duplicate")

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("multiple roles found"))
		})
	})

	Describe("syncRoleAssignments", func() {
		It("skips Keycloak for a custom Role at creation, update, and deletion", func() {
			role := privatev1.Role_builder{
				Id:       "custom-role",
				Metadata: privatev1.Metadata_builder{Name: "custom-role", Tenant: auth.SharedTenant}.Build(),
			}.Build()
			binding := privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{Finalizers: []string{finalizers.Controller}}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Id: role.GetId()}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: &privatev1.RoleBindingStatus{},
			}.Build()
			t := &task{
				r: &function{
					rolesClient: &mockRolesClient{getResponse: &privatev1.RolesGetResponse{Object: role}},
					idpClient:   idp.NewMockClientInterface(ctrl),
				},
				binding: binding,
			}

			Expect(t.update(ctx)).To(Succeed())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(BeEmpty())

			binding.GetSpec().SetUsers([]*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-2"}.Build()})
			Expect(t.update(ctx)).To(Succeed())
			Expect(binding.GetStatus().GetUsers()).To(BeEmpty())

			Expect(t.delete(ctx)).To(Succeed())
			Expect(hasFinalizer(binding)).To(BeFalse())
		})

		It("should assign realm-level roles to all users", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-1", gomock.Eq([]*idp.Role{{
					Name:       "tenant-reader",
					ClientRole: false,
				}})).
				Return(nil)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-2", gomock.Eq([]*idp.Role{{
					Name:       "tenant-reader",
					ClientRole: false,
				}})).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-sync-1",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(Equal(userRefs("user-1", "user-2")))

			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("assigned to 2 user(s)"))
		})

		It("should assign tenant-admin role as realm-level role", func() {
			role := seededTestRole(auth.TenantAdminRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-1", gomock.Eq([]*idp.Role{{
					Name:       "tenant-admin",
					ClientRole: false,
				}})).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-sync-2",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-admin"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(Equal(userRefs("user-1")))
		})

		It("should set FAILED state when role assignment fails", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-1", gomock.Any()).
				Return(fmt.Errorf("IDP error"))

			binding := privatev1.RoleBinding_builder{
				Id: "rb-sync-fail",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("Failed to assign role"))
		})

		It("should set FAILED state when role not found", func() {
			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "role not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{},
				},
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-no-role",
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: "nonexistent"}.Build(),
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f, binding: binding}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("Failed to fetch role"))
		})
	})

	Describe("handleUserListChange", func() {
		It("should add new users when users are added to spec", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2", "user-3")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-3", gomock.Any()).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-add-user",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build(), privatev1.UserReference_builder{Id: "user-3"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(Equal(userRefs("user-1", "user-2", "user-3")))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("added 1 user(s)"))
		})

		It("should remove users when users are removed from spec", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2", "user-3")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-3", gomock.Any()).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-remove-user",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build(), privatev1.UserReference_builder{Id: "user-3"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(Equal(userRefs("user-1", "user-2")))

			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("removed 1 user(s)"))
		})

		It("should handle both additions and removals", func() {
			role := seededTestRole(auth.TenantAdminRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2", "user-3")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-2", gomock.Any()).
				Return(nil)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-3", gomock.Any()).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-both",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-admin"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-3"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(binding.GetStatus().GetUsers()).To(Equal(userRefs("user-1", "user-3")))
		})

		It("should do nothing when user list unchanged", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-no-change",
				Spec: privatev1.RoleBindingSpec_builder{
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
			}.Build()

			f := &function{logger: logger}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
		})

		It("should set FAILED state when role fetch fails", func() {
			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "role not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{},
				},
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-change-no-role",
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "nonexistent"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("Failed to fetch role"))
		})

		It("should set FAILED state when assignment fails during update", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				AssignTenantRolesToUser(ctx, "test-org", "keycloak-user-2", gomock.Any()).
				Return(fmt.Errorf("IDP error"))

			binding := privatev1.RoleBinding_builder{
				Id: "rb-fail-add",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("Failed to assign role"))
		})

		It("should set FAILED state when removal fails during update", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-2", gomock.Any()).
				Return(fmt.Errorf("IDP error"))

			binding := privatev1.RoleBinding_builder{
				Id: "rb-fail-remove",
				Metadata: privatev1.Metadata_builder{
					Tenant: "test-org",
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,
			}
			t := &task{r: f, binding: binding}

			err := t.handleUserListChange(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(ContainSubstring("Failed to remove role"))
		})
	})

	Describe("delete", func() {
		It("should remove roles from all users and remove finalizer", func() {
			role := seededTestRole(auth.TenantReaderRole)

			rolesClient := &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: role},
			}

			usersClient := newMockUsersClient("user-1", "user-2")

			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-1", gomock.Eq([]*idp.Role{{
					Name:       "tenant-reader",
					ClientRole: false,
				}})).
				Return(nil)
			idpClient.EXPECT().
				RemoveTenantRolesFromUser(ctx, "test-org", "keycloak-user-2", gomock.Eq([]*idp.Role{{
					Name:       "tenant-reader",
					ClientRole: false,
				}})).
				Return(nil)

			binding := privatev1.RoleBinding_builder{
				Id: "rb-delete",
				Metadata: privatev1.Metadata_builder{
					Tenant:     "test-org",
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: "tenant-reader"}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build(), privatev1.UserReference_builder{Id: "user-2"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
				usersClient: usersClient,
				idpClient:   idpClient,

				roleBindingsClient: &mockRoleBindingsClient{},
			}
			t := &task{r: f, binding: binding}

			err := t.delete(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(binding)).To(BeFalse())
		})

		It("should continue deletion even if role fetch fails", func() {
			rolesClient := &mockRolesClient{
				getErr: grpcstatus.Error(grpccodes.NotFound, "role not found"),
				listResponse: &privatev1.RolesListResponse{
					Items: []*privatev1.Role{},
				},
			}

			binding := privatev1.RoleBinding_builder{
				Id: "rb-delete-no-role",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: "missing-role"}.Build(),
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
				}.Build(),
			}.Build()

			f := &function{
				logger:      logger,
				rolesClient: rolesClient,
			}
			t := &task{r: f, binding: binding}

			err := t.delete(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(binding)).To(BeFalse())
		})
	})

	DescribeTable("tries again when the role can't be read, instead of saving the FAILED state",
		func(state privatev1.RoleBindingState, client *mockRolesClient) {
			bindingsClient := &mockRoleBindingsClient{}
			f := &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        client,
				maskCalculator:     masks.NewCalculator().Build(),
			}
			err := f.Run(ctx, privatev1.RoleBinding_builder{
				Id:       "rb-role-unavailable",
				Metadata: privatev1.Metadata_builder{Tenant: "test-org", Finalizers: []string{finalizers.Controller}}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: userRefs("user-1"),
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{State: state}.Build(),
			}.Build())
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(bindingsClient.updateCalled).To(BeFalse())
		},
		Entry("PENDING, getting by ID", privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
			&mockRolesClient{getErr: grpcstatus.Error(grpccodes.Unavailable, "unavailable")}),
		Entry("READY, getting by ID", privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
			&mockRolesClient{getErr: grpcstatus.Error(grpccodes.Unavailable, "unavailable")}),
		Entry("PENDING, listing by name", privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING,
			&mockRolesClient{
				getErr:  grpcstatus.Error(grpccodes.NotFound, "not found"),
				listErr: grpcstatus.Error(grpccodes.Unavailable, "unavailable"),
			}),
	)

	Describe("Role removal on deletion", func() {
		const (
			pending = privatev1.RoleBindingState_ROLE_BINDING_STATE_PENDING
			ready   = privatev1.RoleBindingState_ROLE_BINDING_STATE_READY
			failed  = privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED
		)

		var (
			bindingsClient *mockRoleBindingsClient
			rolesClient    *mockRolesClient
			usersClient    *mockUsersClient
			tenantsClient  *mockTenantsClient
			idpClient      *idp.MockClientInterface
			f              *function
		)

		BeforeEach(func() {
			bindingsClient = &mockRoleBindingsClient{}
			rolesClient = &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: seededTestRole(auth.TenantReaderRole)},
			}
			usersClient = newMockUsersClient("user-1", "user-2")
			tenantsClient = &mockTenantsClient{}
			idpClient = idp.NewMockClientInterface(ctrl)
			f = &function{
				logger:             logger,
				roleBindingsClient: bindingsClient,
				rolesClient:        rolesClient,
				usersClient:        usersClient,
				tenantsClient:      tenantsClient,
				idpClient:          idpClient,
				maskCalculator:     masks.NewCalculator().Build(),
			}
		})

		makeBinding := func(state privatev1.RoleBindingState, desired, synced []string) *privatev1.RoleBinding {
			return privatev1.RoleBinding_builder{
				Id: "rb-removal",
				Metadata: privatev1.Metadata_builder{
					Tenant:            "test-org",
					Finalizers:        []string{finalizers.Controller},
					DeletionTimestamp: timestamppb.Now(),
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Name: auth.TenantReaderRole}.Build(),
					Users: userRefs(desired...),
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: state,
					Users: userRefs(synced...),
				}.Build(),
			}.Build()
		}

		expectRemoval := func(userID string, err error) *gomock.Call {
			return idpClient.EXPECT().
				RemoveTenantRolesFromUser(gomock.Any(), "test-org", "keycloak-"+userID, gomock.Any()).
				Return(err)
		}

		// run reconciles a copy of the binding, like the reconciler does, and returns the saved object, if any.
		run := func(binding *privatev1.RoleBinding) (*privatev1.RoleBinding, error) {
			bindingsClient.updateReq = nil
			err := f.Run(ctx, proto.Clone(binding).(*privatev1.RoleBinding))
			return bindingsClient.updateReq.GetObject(), err
		}

		DescribeTable("keeps the finalizer and tries again until the role is removed",
			func(cause error, message string) {
				binding := makeBinding(ready, []string{"user-1", "user-2"}, []string{"user-1", "user-2"})
				gomock.InOrder(
					expectRemoval("user-1", cause),
					expectRemoval("user-1", cause),
					expectRemoval("user-1", nil),
				)
				expectRemoval("user-2", nil).Times(3)

				// The reason is saved, and the other user doesn't have to wait:
				saved, err := run(binding)
				Expect(err).To(MatchError(cause))
				Expect(controllers.IsRequeueable(err)).To(BeTrue())
				Expect(hasFinalizer(saved)).To(BeTrue())
				Expect(saved.GetStatus().GetState()).To(Equal(ready))
				Expect(saved.GetStatus().GetMessage()).To(Equal(
					"Waiting to delete the role binding. The role isn't removed yet from 1 of 2 user(s): " + message))
				Expect(bindingsClient.updateReq.GetUpdateMask().GetPaths()).To(Equal([]string{"status.message"}))

				// The event of that update must not produce another one:
				again, err := run(saved)
				Expect(controllers.IsRequeueable(err)).To(BeTrue())
				Expect(again).To(BeNil())

				saved, err = run(saved)
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(saved)).To(BeFalse())
			},
			Entry("connection closed", &apiclient.RequestError{Cause: errors.New("Post \"https://keycloak.example.com\": reset")}, "the request failed and will be tried again"),
			Entry("server error", &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}, "the request failed and will be tried again"),
			Entry("forbidden", &apiclient.APIError{StatusCode: http.StatusForbidden, Body: "internal details"}, "the identity provider answered with status 403"),
		)

		DescribeTable("tries again when the fulfillment API fails",
			func(setup func()) {
				setup()
				saved, err := run(makeBinding(ready, []string{"user-1"}, []string{"user-1"}))
				Expect(controllers.IsRequeueable(err)).To(BeTrue())
				Expect(hasFinalizer(saved)).To(BeTrue())
			},
			Entry("getting the role", func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("getting the user", func() {
				usersClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("listing the other role bindings", func() {
				bindingsClient.listErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
		)

		DescribeTable("removes the role in any state, also from users that aren't in the spec any more",
			func(state privatev1.RoleBindingState, desired, synced []string) {
				expectRemoval("user-1", nil)
				expectRemoval("user-2", nil)
				saved, err := run(makeBinding(state, desired, synced))
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(saved)).To(BeFalse())
			},
			Entry("PENDING", pending, []string{"user-1", "user-2"}, nil),
			Entry("FAILED", failed, []string{"user-1"}, []string{"user-1", "user-2"}),
			Entry("READY", ready, []string{"user-1"}, []string{"user-2"}),
		)

		DescribeTable("finishes when there is nothing to remove",
			func(setup func()) {
				setup()
				saved, err := run(makeBinding(ready, []string{"user-1"}, []string{"user-1"}))
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(saved)).To(BeFalse())
			},
			Entry("the role doesn't exist", func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.NotFound, "not found")
				rolesClient.listResponse = &privatev1.RolesListResponse{}
			}),
			Entry("the user doesn't exist", func() {
				delete(usersClient.users, "user-1")
			}),
			Entry("the user has no Keycloak ID", func() {
				usersClient.users["user-1"].GetStatus().SetKeycloakUserId("")
			}),
			Entry("the user or the role doesn't exist in Keycloak", func() {
				expectRemoval("user-1", fmt.Errorf("failed: %w", &apiclient.APIError{StatusCode: http.StatusNotFound}))
			}),
		)

		DescribeTable("keeps the role when another role binding needs it",
			func(otherUserID string) {
				// The other user is the same person in another tenant:
				usersClient.users[otherUserID] = privatev1.User_builder{
					Id:     otherUserID,
					Status: privatev1.UserStatus_builder{KeycloakUserId: "keycloak-user-1"}.Build(),
				}.Build()
				bindingsClient.live = map[string]*privatev1.RoleBinding{otherUserID: {}}
				expectRemoval("user-2", nil)

				saved, err := run(makeBinding(ready, []string{"user-1", "user-2"}, []string{"user-1", "user-2"}))
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(saved)).To(BeFalse())
			},
			Entry("for the same user", "user-1"),
			Entry("for the same Keycloak user in another tenant", "user-3"),
		)

		It("finds the other role binding when many users have the same Keycloak ID", func() {
			const count = 250
			for i := range count {
				id := fmt.Sprintf("same-%03d", i)
				usersClient.users[id] = privatev1.User_builder{
					Id:     id,
					Status: privatev1.UserStatus_builder{KeycloakUserId: "keycloak-user-1"}.Build(),
				}.Build()
			}
			bindingsClient.live = map[string]*privatev1.RoleBinding{fmt.Sprintf("same-%03d", count-1): {}}

			saved, err := run(makeBinding(ready, []string{"user-1"}, []string{"user-1"}))
			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(saved)).To(BeFalse())
		})

		It("doesn't block the deletion of a tenant whose users are already gone", func() {
			usersClient.users = nil
			tenantsClient.listResp = privatev1.TenantsListResponse_builder{
				Items: []*privatev1.Tenant{privatev1.Tenant_builder{
					Id:       "tenant-1",
					Metadata: privatev1.Metadata_builder{Name: "test-org", DeletionTimestamp: timestamppb.Now()}.Build(),
				}.Build()},
			}.Build()

			saved, err := run(makeBinding(ready, []string{"user-1", "user-2"}, []string{"user-1", "user-2"}))
			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(saved)).To(BeFalse())
			Expect(tenantsClient.signalReq.GetId()).To(Equal("tenant-1"))
		})
	})

	Describe("update", func() {
		It("should skip reconciliation for FAILED state", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-failed",
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED,
				}.Build(),
			}.Build()

			f := &function{logger: logger}
			t := &task{r: f, binding: binding}

			err := t.update(ctx)

			Expect(err).ToNot(HaveOccurred())
		})

		It("should call handleUserListChange for READY state", func() {
			binding := privatev1.RoleBinding_builder{
				Id: "rb-ready",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
				Status: privatev1.RoleBindingStatus_builder{
					State: privatev1.RoleBindingState_ROLE_BINDING_STATE_READY,
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "user-1"}.Build()},
				}.Build(),
			}.Build()

			f := &function{logger: logger}
			t := &task{r: f, binding: binding}

			err := t.update(ctx)

			Expect(err).ToNot(HaveOccurred())
		})
	})
})
