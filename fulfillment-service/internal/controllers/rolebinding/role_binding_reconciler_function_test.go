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
	"time"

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

	// updates has a copy of the object of each update that worked, and nextVersion is the version that they return.
	updates     []*privatev1.RoleBinding
	nextVersion int32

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
	var items []*privatev1.RoleBinding
	for userID, binding := range m.live {
		if strings.Contains(req.GetFilter(), fmt.Sprintf("u.id == %q", userID)) {
			items = append(items, binding)
		}
	}
	total := int32(len(items))
	return privatev1.RoleBindingsListResponse_builder{Items: items, Size: total, Total: total}.Build(), nil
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
	m.updates = append(m.updates, proto.Clone(req.GetObject()).(*privatev1.RoleBinding))
	object := proto.Clone(req.GetObject()).(*privatev1.RoleBinding)
	if m.nextVersion != 0 {
		object.GetMetadata().SetVersion(m.nextVersion)
	}
	return &privatev1.RoleBindingsUpdateResponse{Object: object}, nil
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
		It("does not synchronize or finalize an account-use grant in Keycloak", func() {
			fn, err := NewFunction().SetLogger(logger).SetConnection(&grpc.ClientConn{}).
				SetIdpClient(idp.NewMockClientInterface(ctrl)).Build()
			Expect(err).NotTo(HaveOccurred())
			binding := privatev1.RoleBinding_builder{Id: "use", Spec: privatev1.RoleBindingSpec_builder{
				AccountUse: privatev1.AccountUse_builder{Subject: "provider"}.Build(),
			}.Build()}.Build()
			Expect(fn.Run(ctx, binding)).To(Succeed())
			Expect(binding.GetMetadata().GetFinalizers()).To(BeEmpty())
		})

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("user-1", "user-2"))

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("user-1"))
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
				Return(&apiclient.APIError{StatusCode: http.StatusForbidden})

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(Equal("Failed to apply the role: the identity provider answered with status 403"))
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(HavePrefix("Failed to apply the role: it doesn't exist"))
		})
	})

	Describe("syncRoleAssignments with changed users", func() {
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("user-1", "user-2", "user-3"))
			Expect(binding.GetStatus().GetMessage()).To(Equal("Role tenant-reader assigned to 3 user(s)"))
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("user-1", "user-2"))

			Expect(binding.GetStatus().GetMessage()).To(Equal("Role tenant-reader assigned to 2 user(s)"))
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("user-1", "user-3"))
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(HavePrefix("Failed to apply the role: it doesn't exist"))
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
				Return(&apiclient.APIError{StatusCode: http.StatusForbidden})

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(Equal("Failed to apply the role: the identity provider answered with status 403"))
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
				Return(&apiclient.APIError{StatusCode: http.StatusForbidden})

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.syncRoleAssignments(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED))
			Expect(binding.GetStatus().GetMessage()).To(Equal("Failed to apply the role: the identity provider answered with status 403"))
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
			}
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.delete(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(binding)).To(BeFalse())
		})
	})

	Describe("Failures", func() {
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
			f              *function

			// assigned has the Keycloak users that have the role, and errs the errors of their requests.
			assigned map[string]bool
			errs     map[string]error

			// binding is the object in the server.
			binding *privatev1.RoleBinding
		)

		BeforeEach(func() {
			bindingsClient = &mockRoleBindingsClient{}
			rolesClient = &mockRolesClient{
				getResponse: &privatev1.RolesGetResponse{Object: seededTestRole(auth.TenantReaderRole)},
			}
			usersClient = newMockUsersClient("a", "b", "c")
			tenantsClient = &mockTenantsClient{}
			assigned = map[string]bool{}
			errs = map[string]error{}
			idpClient := idp.NewMockClientInterface(ctrl)
			idpClient.EXPECT().AssignTenantRolesToUser(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes().
				DoAndReturn(func(_ context.Context, _, userID string, _ []*idp.Role) error {
					if errs[userID] == nil {
						assigned[userID] = true
					}
					return errs[userID]
				})
			idpClient.EXPECT().RemoveTenantRolesFromUser(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes().
				DoAndReturn(func(_ context.Context, _, userID string, _ []*idp.Role) error {
					if errs[userID] == nil {
						delete(assigned, userID)
					}
					return errs[userID]
				})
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

		setup := func(state privatev1.RoleBindingState, desired, synced []string) {
			binding = privatev1.RoleBinding_builder{
				Id: "rb",
				Metadata: privatev1.Metadata_builder{
					Tenant:     "test-org",
					Finalizers: []string{finalizers.Controller},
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
			for _, id := range synced {
				assigned["keycloak-"+id] = true
			}
		}

		// run does one attempt with a copy of the object in the server, and returns how often it was updated.
		run := func() (int, error) {
			bindingsClient.updates = nil
			err := f.Run(ctx, proto.Clone(binding).(*privatev1.RoleBinding))
			if count := len(bindingsClient.updates); count > 0 {
				binding = bindingsClient.updates[count-1]
			}
			return len(bindingsClient.updates), err
		}

		remove := func() {
			binding.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		}

		delay := func(err error) time.Duration {
			GinkgoHelper()
			retry, ok := errors.AsType[interface {
				error
				RequeueAfter() time.Duration
			}](err)
			Expect(ok).To(BeTrue(), "not retried: %v", err)
			return retry.RequeueAfter()
		}

		// The text of these errors is different each time, and has an address, a user and the body of a response:
		attempts := 0
		detailed := func(status int) error {
			attempts++
			return fmt.Errorf("Post \"https://keycloak.example.com/users/a?attempt=%d\": %w", attempts,
				&apiclient.APIError{StatusCode: status, Body: fmt.Sprintf("internal details %d", attempts)})
		}

		DescribeTable("applies the role after a transient error, and updates the status only once meanwhile",
			func(cause error) {
				setup(ready, []string{"a", "b"}, []string{"b", "c"})
				errs["keycloak-a"] = cause
				updates := 0
				for range 5 {
					count, err := run()
					updates += count
					Expect(err).To(MatchError(cause))
					Expect(delay(err)).To(Equal(retryDelay))
					Expect(binding.GetStatus().GetState()).To(Equal(pending))
					Expect(binding.GetStatus().GetMessage()).To(Equal(applyingMessage))
				}
				// One before the first request to Keycloak, and one because the role was removed from c:
				Expect(updates).To(Equal(2))
				Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("a", "b"))

				errs = map[string]error{}
				_, err := run()
				Expect(err).ToNot(HaveOccurred())
				Expect(binding.GetStatus().GetState()).To(Equal(ready))
				Expect(assigned).To(HaveLen(2))
			},
			Entry("connection closed", &apiclient.RequestError{Cause: errors.New("http2: server sent GOAWAY")}),
			Entry("timeout", &apiclient.RequestError{Cause: context.DeadlineExceeded}),
			Entry("server error", &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}),
			Entry("too many requests", &apiclient.APIError{StatusCode: http.StatusTooManyRequests}),
			Entry("expired token", &apiclient.APIError{StatusCode: http.StatusUnauthorized}),
			Entry("not found, but not from Keycloak", &apiclient.APIError{StatusCode: http.StatusNotFound}),
		)

		DescribeTable("tries again when the fulfillment API fails",
			func(state privatev1.RoleBindingState, prepare func()) {
				setup(state, []string{"a"}, []string{"b"})
				prepare()
				for range 3 {
					_, err := run()
					Expect(delay(err)).To(Equal(retryDelay))
					Expect(binding.GetStatus().GetState()).To(Equal(pending))
					Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("a", "b"))
				}
				count, _ := run()
				Expect(count).To(BeZero())
			},
			Entry("getting the role of a PENDING binding", pending, func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("getting the role of a READY binding", ready, func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("listing the roles", ready, func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.NotFound, "not found")
				rolesClient.listErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("getting the users", ready, func() {
				usersClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("listing the role bindings", ready, func() {
				bindingsClient.listErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
		)

		It("doesn't assign the role before the users are saved", func() {
			setup(ready, []string{"a"}, nil)
			bindingsClient.updateErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			_, err := run()
			Expect(delay(err)).To(Equal(retryDelay))
			Expect(assigned).To(BeEmpty())

			// Conflicts are left to the shared reconciler, which reads the object again:
			bindingsClient.updateErr = grpcstatus.Error(grpccodes.Aborted, "conflict")
			_, err = run()
			Expect(controllers.IsConflict(err)).To(BeTrue())
			Expect(controllers.IsRequeueable(err)).To(BeFalse())
			Expect(assigned).To(BeEmpty())
		})

		It("uses the new version for the second update of an attempt", func() {
			setup(ready, []string{"a"}, nil)
			binding.GetMetadata().SetVersion(7)
			bindingsClient.nextVersion = 8
			count, err := run()
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(Equal(2))
			Expect(bindingsClient.updates[0].GetMetadata().GetVersion()).To(Equal(int32(7)))
			Expect(bindingsClient.updates[1].GetMetadata().GetVersion()).To(Equal(int32(8)))
		})

		DescribeTable("saves a permanent error once, with a fixed text",
			func(state privatev1.RoleBindingState, prepare func(), message string) {
				setup(state, []string{"a"}, []string{"b"})
				updates := 0
				for range 5 {
					prepare()
					count, err := run()
					Expect(err).ToNot(HaveOccurred())
					updates += count
				}
				Expect(updates).To(BeNumerically("<=", 2))
				Expect(binding.GetStatus().GetState()).To(Equal(failed))
				Expect(binding.GetStatus().GetMessage()).To(Equal(message))
			},
			Entry("rejected assignment", ready, func() { errs["keycloak-a"] = detailed(http.StatusForbidden) },
				"Failed to apply the role: the identity provider answered with status 403"),
			Entry("rejected removal", ready, func() { errs["keycloak-b"] = detailed(http.StatusBadRequest) },
				"Failed to apply the role: the identity provider answered with status 400"),
			Entry("user or role missing in Keycloak", pending, func() {
				errs["keycloak-a"] = fmt.Errorf("%w: %w", &idp.ErrNotFound{Kind: "user or role"}, detailed(http.StatusNotFound))
			}, "Failed to apply the role: the user or the role doesn't exist in the identity provider"),
			Entry("missing user", pending, func() { delete(usersClient.users, "a") },
				"Failed to apply the role: the request was rejected with code NotFound"),
			Entry("missing role", failed, func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.NotFound, "internal details")
				rolesClient.listResponse = &privatev1.RolesListResponse{}
			}, "Failed to apply the role: it doesn't exist or can't be identified"),
		)

		It("keeps the FAILED state while permanent and transient errors alternate", func() {
			setup(pending, []string{"a"}, nil)
			errs["keycloak-a"] = detailed(http.StatusForbidden)
			_, err := run()
			Expect(err).ToNot(HaveOccurred())
			for range 3 {
				errs["keycloak-a"] = detailed(http.StatusServiceUnavailable)
				count, err := run()
				Expect(delay(err)).To(Equal(retryDelay))
				Expect(count).To(BeZero())
				errs["keycloak-a"] = detailed(http.StatusForbidden)
				count, err = run()
				Expect(err).ToNot(HaveOccurred())
				Expect(count).To(BeZero())
			}
			Expect(binding.GetStatus().GetState()).To(Equal(failed))
		})

		It("replaces the message of a binding that failed with another text", func() {
			setup(failed, []string{"a"}, nil)
			binding.GetStatus().SetMessage("Another text")
			errs["keycloak-a"] = detailed(http.StatusServiceUnavailable)
			_, err := run()
			Expect(delay(err)).To(Equal(retryDelay))
			Expect(binding.GetStatus().GetMessage()).To(Equal(applyingMessage))
		})

		It("recovers a FAILED binding, also from users that aren't in the spec any more", func() {
			setup(failed, []string{"a"}, []string{"a", "b"})
			_, err := run()
			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(ready))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("a"))
			Expect(assigned).To(Equal(map[string]bool{"keycloak-a": true}))
		})

		DescribeTable("removes the role from a user that got it in an attempt that failed",
			func(desired []string, deleted bool) {
				setup(pending, []string{"a", "b"}, nil)
				errs["keycloak-b"] = &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}
				_, err := run()
				Expect(err).To(HaveOccurred())
				Expect(assigned).To(HaveKey("keycloak-a"))

				errs = map[string]error{}
				binding.GetSpec().SetUsers(userRefs(desired...))
				if deleted {
					remove()
				}
				_, err = run()
				Expect(err).ToNot(HaveOccurred())
				Expect(assigned).ToNot(HaveKey("keycloak-a"))
				Expect(hasFinalizer(binding)).To(Equal(!deleted))
			},
			Entry("when the users change", []string{"b"}, false),
			Entry("when the binding is deleted", []string{"b"}, true),
		)

		It("waits longer for a user without a Keycloak ID, and assigns the role to the others", func() {
			setup(pending, []string{"a", "b"}, nil)
			usersClient.users["b"].GetStatus().SetKeycloakUserId("")
			_, err := run()
			Expect(delay(err)).To(Equal(identityDelay))
			Expect(binding.GetStatus().GetState()).To(Equal(pending))
			Expect(assigned).To(HaveKey("keycloak-a"))

			// A transient error doesn't have to wait that long:
			errs["keycloak-a"] = &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}
			_, err = run()
			Expect(delay(err)).To(Equal(retryDelay))
		})

		It("isn't blocked by a removed user without a Keycloak ID", func() {
			setup(ready, []string{"a"}, []string{"a", "b"})
			usersClient.users["b"].GetStatus().SetKeycloakUserId("")
			_, err := run()
			Expect(err).ToNot(HaveOccurred())
			Expect(binding.GetStatus().GetState()).To(Equal(ready))
			Expect(userIDs(binding.GetStatus().GetUsers())).To(ConsistOf("a"))
		})

		DescribeTable("keeps the finalizer until the role is removed, and updates the status once",
			func(status int, message string) {
				setup(ready, []string{"a", "b", "c"}, []string{"a", "b", "c"})
				remove()
				updates := 0
				for i := range 6 {
					errs = map[string]error{"keycloak-a": detailed(status)}
					if i%2 == 0 {
						errs["keycloak-b"] = detailed(http.StatusServiceUnavailable)
					}
					count, err := run()
					updates += count
					Expect(delay(err)).To(Equal(retryDelay))
					Expect(hasFinalizer(binding)).To(BeTrue())
					Expect(binding.GetStatus().GetState()).To(Equal(pending))
					Expect(binding.GetStatus().GetMessage()).To(Equal(message))
				}
				Expect(updates).To(Equal(1))
				Expect(assigned).To(HaveKey("keycloak-a"))
				Expect(assigned).ToNot(HaveKey("keycloak-c"))

				errs = map[string]error{}
				_, err := run()
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(binding)).To(BeFalse())
				Expect(assigned).To(BeEmpty())
			},
			Entry("transient", http.StatusServiceUnavailable, deletingMessage),
			Entry("permanent", http.StatusForbidden, deletingMessage+": the identity provider answered with status 403"),
			Entry("not found, but not from Keycloak", http.StatusNotFound, deletingMessage),
		)

		It("keeps the reason of the deletion while permanent and transient errors alternate", func() {
			setup(ready, []string{"a"}, []string{"a"})
			remove()
			updates := 0
			for i := range 6 {
				errs["keycloak-a"] = detailed([]int{http.StatusForbidden, http.StatusServiceUnavailable}[i%2])
				count, err := run()
				Expect(delay(err)).To(Equal(retryDelay))
				updates += count
			}
			Expect(updates).To(Equal(1))
		})

		DescribeTable("tries to delete again when the fulfillment API fails",
			func(prepare func()) {
				setup(ready, []string{"a"}, []string{"a"})
				remove()
				prepare()
				_, err := run()
				Expect(delay(err)).To(Equal(retryDelay))
				Expect(hasFinalizer(binding)).To(BeTrue())
				Expect(binding.GetStatus().GetMessage()).To(Equal(deletingMessage))
			},
			Entry("getting the role", func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("getting the user", func() {
				usersClient.getErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
			Entry("listing the role bindings", func() {
				bindingsClient.listErr = grpcstatus.Error(grpccodes.Unavailable, "unavailable")
			}),
		)

		DescribeTable("removes the role on deletion in any state, also from users that aren't in the spec any more",
			func(state privatev1.RoleBindingState, desired, synced []string) {
				setup(state, desired, synced)
				assigned = map[string]bool{"keycloak-a": true, "keycloak-b": true}
				remove()
				_, err := run()
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(binding)).To(BeFalse())
				Expect(assigned).To(BeEmpty())
			},
			Entry("PENDING", pending, []string{"a", "b"}, nil),
			Entry("FAILED", failed, []string{"a"}, []string{"a", "b"}),
			Entry("READY", ready, []string{"a"}, []string{"b"}),
		)

		DescribeTable("finishes the deletion when there is nothing to remove",
			func(prepare func()) {
				setup(ready, []string{"a"}, []string{"a"})
				remove()
				prepare()
				_, err := run()
				Expect(err).ToNot(HaveOccurred())
				Expect(hasFinalizer(binding)).To(BeFalse())
			},
			Entry("the role doesn't exist", func() {
				rolesClient.getErr = grpcstatus.Error(grpccodes.NotFound, "not found")
				rolesClient.listResponse = &privatev1.RolesListResponse{}
			}),
			Entry("the user doesn't exist", func() { delete(usersClient.users, "a") }),
			Entry("the user has no Keycloak ID", func() { usersClient.users["a"].GetStatus().SetKeycloakUserId("") }),
		)

		DescribeTable("checks if another role binding needs the role",
			func(roleName, otherTenant string, deleted, kept bool) {
				// The user "z" is the same person in another tenant, among many others:
				for i := range 250 {
					id := fmt.Sprintf("same-%03d", i)
					usersClient.users[id] = proto.Clone(usersClient.users["a"]).(*privatev1.User)
					usersClient.users[id].SetId(id)
				}
				usersClient.users["z"] = proto.Clone(usersClient.users["a"]).(*privatev1.User)
				usersClient.users["z"].SetId("z")
				role := seededTestRole(roleName)
				if roleName == auth.CloudProviderAdminRole {
					role.SetId(auth.CloudProviderAdminRoleID)
				}
				rolesClient.getResponse = &privatev1.RolesGetResponse{Object: role}
				bindingsClient.live = map[string]*privatev1.RoleBinding{"z": privatev1.RoleBinding_builder{
					Metadata: privatev1.Metadata_builder{Tenant: otherTenant}.Build(),
				}.Build()}

				setup(ready, []string{"b"}, []string{"a", "b"})
				binding.GetMetadata().SetTenant(auth.SystemTenant)
				if deleted {
					remove()
				}
				_, err := run()
				Expect(err).ToNot(HaveOccurred())
				if kept {
					Expect(assigned).To(HaveKey("keycloak-a"))
				} else {
					Expect(assigned).ToNot(HaveKey("keycloak-a"))
				}
			},
			Entry("on deletion", auth.TenantReaderRole, "other-org", true, true),
			Entry("when a user is removed", auth.TenantReaderRole, "other-org", false, true),
			Entry("on deletion, for a provider role in the system tenant",
				auth.CloudProviderAdminRole, auth.SystemTenant, true, true),
			Entry("on deletion, for a provider role in a tenant where it has no effect",
				auth.CloudProviderAdminRole, "other-org", true, false),
		)

		It("doesn't block the deletion of a tenant whose users are already gone", func() {
			setup(ready, []string{"a", "b"}, []string{"a", "b"})
			remove()
			usersClient.users = nil
			tenantsClient.listResp = privatev1.TenantsListResponse_builder{
				Items: []*privatev1.Tenant{privatev1.Tenant_builder{
					Id:       "tenant-1",
					Metadata: privatev1.Metadata_builder{Name: "test-org", DeletionTimestamp: timestamppb.Now()}.Build(),
				}.Build()},
			}.Build()
			_, err := run()
			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(binding)).To(BeFalse())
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.update(ctx)

			Expect(err).ToNot(HaveOccurred())
		})

		It("should do nothing for a READY binding without changes state", func() {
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
			f.roleBindingsClient = &mockRoleBindingsClient{}
			f.maskCalculator = masks.NewCalculator().Build()
			t := &task{r: f, binding: binding, saved: proto.Clone(binding).(*privatev1.RoleBinding)}

			err := t.update(ctx)

			Expect(err).ToNot(HaveOccurred())
		})
	})
})
