/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const keycloakFixtureTimeout = 30 * time.Second
const userCleanupRPCTimeout = 10 * time.Second
const testRoleName = auth.TenantAdminRole

func createFirstLoginIdentity(ctx context.Context, username string) string {
	GinkgoHelper()
	code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodPost, "/users", map[string]any{
		"username": username, "enabled": true, "email": username + "@test.local",
		"emailVerified": true, "firstName": "Test", "lastName": "User",
		"credentials": []map[string]any{{"type": "password", "value": usersPassword, "temporary": false}},
	})
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusCreated))
	var keycloakID string
	DeferCleanup(func(cleanupCtx context.Context) {
		requestCtx, cancel := context.WithTimeout(cleanupCtx, keycloakFixtureTimeout)
		defer cancel()
		id := keycloakID
		if id == "" {
			var err error
			id, err = tool.keycloakUserID(requestCtx, username)
			Expect(err).ToNot(HaveOccurred())
		}
		code, _, err := tool.KeycloakAdminRequest(requestCtx, http.MethodDelete, "/users/"+id, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(BeElementOf(http.StatusNoContent, http.StatusNotFound))
	})
	keycloakID, err = tool.keycloakUserID(ctx, username)
	Expect(err).ToNot(HaveOccurred())
	return keycloakID
}

func joinProviderAdminGroup(ctx context.Context, username, keycloakID string) string {
	GinkgoHelper()
	Expect(tool.ensureUserInOrg(ctx, username, auth.SystemTenant)).To(Succeed())
	code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet, "/group-by-path/admins", nil)
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusOK))
	var group struct{ ID string }
	Expect(json.Unmarshal(body, &group)).To(Succeed())
	Expect(group.ID).NotTo(BeEmpty())
	membership := fmt.Sprintf("/users/%s/groups/%s", keycloakID, group.ID)
	code, _, err = tool.KeycloakAdminRequest(ctx, http.MethodPut, membership, nil)
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusNoContent))
	return membership
}

var _ = Describe("Bootstrap cloud provider admin", Label("area:core"), func() {
	It("provisions the binding on the first API request and revokes access after deletion", func(ctx context.Context) {
		username := "jit-admin-" + uuid.New()
		keycloakID := createFirstLoginIdentity(ctx, username)

		membership := joinProviderAdminGroup(ctx, username, keycloakID)

		adminConn := tool.InternalView().AdminConn()
		otherTenantID := createTenant(ctx, privatev1.NewTenantsClient(adminConn), "jit-admin-"+uuid.New())
		// Limit the list to stable fixtures so unrelated tenant cleanup cannot affect the result.
		tenantFilter := fmt.Sprintf("this.id == %q || this.id == %q", usersGroup, otherTenantID)
		users := privatev1.NewUsersClient(adminConn)
		bindings := privatev1.NewRoleBindingsClient(adminConn)
		filter := fmt.Sprintf("this.metadata.tenant == 'system' && this.spec.username == %q", username)
		userPage, err := users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(userPage.GetItems()).To(BeEmpty())

		callWithFreshToken := func() error {
			GinkgoHelper()
			source, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
			Expect(err).ToNot(HaveOccurred())
			conn, err := tool.makeGrpcConn(internalServiceAddr, source)
			Expect(err).ToNot(HaveOccurred())
			defer conn.Close()
			response, err := privatev1.NewTenantsClient(conn).List(ctx, privatev1.TenantsListRequest_builder{
				Filter: &tenantFilter,
			}.Build())
			if err == nil {
				tenantIDs := make([]string, 0, len(response.GetItems()))
				for _, tenant := range response.GetItems() {
					tenantIDs = append(tenantIDs, tenant.GetId())
				}
				Expect(tenantIDs).To(ConsistOf(usersGroup, otherTenantID))
			}
			return err
		}
		Expect(callWithFreshToken()).To(Succeed())
		userPage, err = users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(userPage.GetItems()).To(HaveLen(1))
		user := userPage.GetItems()[0]
		Expect(user.GetStatus().GetKeycloakUserId()).To(Equal(keycloakID))
		DeferCleanup(func(cleanupCtx context.Context) {
			_, err := users.Delete(cleanupCtx, privatev1.UsersDeleteRequest_builder{Id: user.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
			Eventually(func(g Gomega) {
				_, err := users.Get(cleanupCtx, privatev1.UsersGetRequest_builder{Id: user.GetId()}.Build())
				g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
		})

		filter = fmt.Sprintf("this.metadata.tenant == 'system' && this.metadata.name == %q", "bootstrap-admin-"+user.GetId())
		page, err := bindings.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(page.GetItems()).To(HaveLen(1))
		binding := page.GetItems()[0]
		Expect(binding.GetSpec().GetRole().GetId()).To(Equal(auth.CloudProviderAdminRoleID))
		Expect(binding.GetSpec().GetUsers()).To(HaveLen(1))
		Expect(binding.GetSpec().GetUsers()[0].GetId()).To(Equal(user.GetId()))
		deleteBinding := func(deleteCtx context.Context) {
			GinkgoHelper()
			_, err := bindings.Delete(deleteCtx, privatev1.RoleBindingsDeleteRequest_builder{Id: binding.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
			Eventually(func(g Gomega) {
				_, err := bindings.Get(deleteCtx, privatev1.RoleBindingsGetRequest_builder{Id: binding.GetId()}.Build())
				g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
		}
		DeferCleanup(deleteBinding)
		Eventually(func(g Gomega) {
			response, err := bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: binding.GetId()}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
		}, time.Minute, time.Second).Should(Succeed())

		code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodDelete, membership, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Equal(http.StatusNoContent))
		Expect(callWithFreshToken()).To(Succeed())
		deleteBinding(ctx)
		Expect(grpcstatus.Code(callWithFreshToken())).To(Equal(grpccodes.PermissionDenied))
	})
})

var _ = Describe("Role binding reconciler", Label("area:core"), func() {
	var (
		ctx            context.Context
		client         privatev1.RoleBindingsClient
		usersClient    privatev1.UsersClient
		testUserID     string
		testKeycloakID string
	)

	BeforeEach(func() {
		ctx = context.Background()
		client = privatev1.NewRoleBindingsClient(tool.InternalView().AdminConn())
		usersClient = privatev1.NewUsersClient(tool.InternalView().AdminConn())
		testUserID, testKeycloakID = createRoleBindingTestUser(ctx, usersClient, "my-user", nil)
	})

	It("completes a custom RoleBinding without a Keycloak counterpart", func() {
		roles := privatev1.NewRolesClient(tool.InternalView().AdminConn())
		name := "api-role-" + uuid.New()
		role, err := roles.Create(ctx, privatev1.RolesCreateRequest_builder{
			Object: privatev1.Role_builder{
				Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SharedTenant}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx context.Context) {
			_, err := roles.Delete(ctx, privatev1.RolesDeleteRequest_builder{Id: role.GetObject().GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		id := createReaderRoleBinding(ctx, testUserID, auth.SharedTenant, name)
		binding, err := client.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(binding.GetObject().GetStatus().GetUsers()).To(BeEmpty())
	})

	It("Adds the finalizer and sets the default state when a role binding is created", func() {
		// Create the role binding and remember to delete it after the test:
		createResponse, err := client.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("my-%s", uuid.New()),
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: testRoleName, Tenant: "shared"}.Build(),
					Users: []*privatev1.UserReference{
						privatev1.UserReference_builder{Id: testUserID}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		id := createResponse.GetObject().GetId()
		bindingDeleted := false
		deleteRoleBinding := func(requestCtx context.Context) {
			if bindingDeleted {
				return
			}
			_, err := client.Delete(requestCtx, privatev1.RoleBindingsDeleteRequest_builder{
				Id: id,
			}.Build())
			if err != nil {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}
			Eventually(func(g Gomega) {
				_, getErr := client.Get(requestCtx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(getErr).To(HaveOccurred())
				g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
			bindingDeleted = true
		}
		DeferCleanup(deleteRoleBinding)

		// Verify that reconciler eventually adds the finalizer and sets the state to READY after syncing:
		Eventually(
			func(g Gomega) {
				getResponse, err := client.Get(ctx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				object := getResponse.GetObject()
				g.Expect(object.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
				g.Expect(object.GetStatus().GetState()).To(
					Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY),
				)
			},
			time.Minute,
			time.Second,
		).Should(Succeed())
	})

	It("updates Keycloak role mappings when users on an existing binding change", func() {
		testCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()

		userBName := fmt.Sprintf("my-user-b-%s", uuid.New()[24:])
		userBID, userBKeycloakID := createRoleBindingTestUser(testCtx, usersClient, userBName, nil)
		bindingID := createReaderRoleBinding(testCtx, testUserID, auth.SharedTenant, testRoleName)

		initialMappingPollCtx, cancelInitialMappingPoll := context.WithTimeout(testCtx, time.Minute)
		defer cancelInitialMappingPoll()
		Eventually(func(g Gomega) {
			userAMappings, err := keycloakRealmRoleMappings(initialMappingPollCtx, testKeycloakID)
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return
			}
			userBMappings, err := keycloakRealmRoleMappings(initialMappingPollCtx, userBKeycloakID)
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return
			}

			g.Expect(userAMappings).To(ContainElement(HaveKeyWithValue("name", testRoleName)))
			g.Expect(userBMappings).ToNot(ContainElement(HaveKeyWithValue("name", testRoleName)))
		}, time.Minute, time.Second).Should(Succeed())

		_, err := client.Update(testCtx, privatev1.RoleBindingsUpdateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Id: bindingID,
				Spec: privatev1.RoleBindingSpec_builder{
					Users: []*privatev1.UserReference{
						privatev1.UserReference_builder{Id: userBID}.Build(),
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.users"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		updatedMappingPollCtx, cancelUpdatedMappingPoll := context.WithTimeout(testCtx, time.Minute)
		defer cancelUpdatedMappingPoll()
		Eventually(func(g Gomega) {
			bindingResponse, err := client.Get(updatedMappingPollCtx, privatev1.RoleBindingsGetRequest_builder{
				Id: bindingID,
			}.Build())
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return
			}
			binding := bindingResponse.GetObject()
			g.Expect(binding.GetStatus().GetState()).To(
				Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY),
				"role binding status message: %s", binding.GetStatus().GetMessage(),
			)
			g.Expect(binding.GetStatus().GetUsers()).To(HaveLen(1))
			if len(binding.GetStatus().GetUsers()) != 1 {
				return
			}
			g.Expect(binding.GetStatus().GetUsers()[0].GetId()).To(Equal(userBID))

			userAMappings, err := keycloakRealmRoleMappings(updatedMappingPollCtx, testKeycloakID)
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return
			}
			userBMappings, err := keycloakRealmRoleMappings(updatedMappingPollCtx, userBKeycloakID)
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return
			}

			g.Expect(userAMappings).ToNot(ContainElement(HaveKeyWithValue("name", testRoleName)))
			g.Expect(userBMappings).To(ContainElement(HaveKeyWithValue("name", testRoleName)))
		}, time.Minute, time.Second).Should(Succeed())
	})

	It("Removes the finalizer and deletes the role binding when it is deleted", func() {
		// Create the role binding:
		createResponse, err := client.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("my-%s", uuid.New()),
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: testRoleName, Tenant: "shared"}.Build(),
					Users: []*privatev1.UserReference{
						privatev1.UserReference_builder{Id: testUserID}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		id := createResponse.GetObject().GetId()

		// Wait for the reconciler to add the finalizer before deleting, as otherwise it would be deleted
		// immediately by the server without going through the reconciler.
		Eventually(
			func(g Gomega) {
				getResponse, err := client.Get(ctx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(getResponse.GetObject().GetMetadata().GetFinalizers()).To(
					ContainElement(finalizers.Controller),
				)
			},
			time.Minute,
			time.Second,
		).Should(Succeed())

		// Delete the role binding:
		_, err = client.Delete(ctx, privatev1.RoleBindingsDeleteRequest_builder{
			Id: id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Verify the role binding eventually disappears:
		Eventually(
			func(g Gomega) {
				_, err := client.Get(ctx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			},
			time.Minute,
			time.Second,
		).Should(Succeed())
	})

	DescribeTable("projects the bound reader role into a refreshed UI token",
		func(roleName, tenant string) {
			username := "role-sync-" + uuid.New()[24:]
			userID, _ := createRoleBindingTestUser(ctx, usersClient, username, privatev1.Metadata_builder{
				Name: username, Tenant: tenant,
			}.Build())
			Expect(tool.ensureUserInOrg(ctx, username, tenant)).To(Succeed())
			source, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
			Expect(err).NotTo(HaveOccurred())
			Expect(readerTokenRoles(ctx, source)).NotTo(ContainElement(roleName))
			createReaderRoleBinding(ctx, userID, tenant, roleName)
			refreshed, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
			Expect(err).NotTo(HaveOccurred())
			Expect(readerTokenRoles(ctx, refreshed)).To(ContainElement(roleName))
		},
		Entry("tenant reader", auth.TenantReaderRole, usersGroup),
		Entry("provider reader", auth.CloudProviderReaderRole, auth.SystemTenant),
	)
	It("Assigns and removes the Keycloak role mapping with a role binding", func() {
		roleMappingPath := fmt.Sprintf("/users/%s/role-mappings/realm", testKeycloakID)
		expectRoleMapping := func(g Gomega, wantPresent bool) {
			code, body, err := tool.KeycloakAdminRequest(ctx, "GET", roleMappingPath, nil)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(code).To(Equal(200))

			var roleMappings []map[string]any
			g.Expect(json.Unmarshal(body, &roleMappings)).To(Succeed())

			mapped := false
			for _, mapping := range roleMappings {
				if mapping["name"] == testRoleName {
					mapped = true
					break
				}
			}
			g.Expect(mapped).To(Equal(wantPresent))
		}

		createResponse, err := client.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("my-%s", uuid.New()),
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: testRoleName, Tenant: "shared"}.Build(),
					Users: []*privatev1.UserReference{
						privatev1.UserReference_builder{Id: testUserID}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		id := createResponse.GetObject().GetId()
		bindingDeleted := false
		deleteRoleBinding := func(requestCtx context.Context) {
			if bindingDeleted {
				return
			}
			_, err := client.Delete(requestCtx, privatev1.RoleBindingsDeleteRequest_builder{
				Id: id,
			}.Build())
			if err != nil {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}
			Eventually(func(g Gomega) {
				_, getErr := client.Get(requestCtx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(getErr).To(HaveOccurred())
				g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
			bindingDeleted = true
		}
		DeferCleanup(deleteRoleBinding)

		Eventually(
			func(g Gomega) {
				getResponse, err := client.Get(ctx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				object := getResponse.GetObject()
				g.Expect(object.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
				g.Expect(object.GetStatus().GetState()).To(
					Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY),
				)
			},
			time.Minute,
			time.Second,
		).Should(Succeed())

		Eventually(func(g Gomega) {
			expectRoleMapping(g, true)
		}, time.Minute, time.Second).Should(Succeed())

		deleteRoleBinding(ctx)
		Eventually(func(g Gomega) {
			expectRoleMapping(g, false)
		}, time.Minute, time.Second).Should(Succeed())
	})
})

var _ = Describe("RoleBinding references", Label("area:core"), func() {
	It("falls back to a shared role by name for a tenant RoleBinding", func() {
		ctx := context.Background()
		conn := tool.InternalView().AdminConn()
		tenantClient := privatev1.NewTenantsClient(conn)
		projectsClient := privatev1.NewProjectsClient(conn)
		client := privatev1.NewRoleBindingsClient(conn)
		tenantName := "role-binding-reference-" + uuid.New()
		tenantResponse, err := tenantClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Name: tenantName}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		tenantID := tenantResponse.GetObject().GetId()

		bindingID := ""
		DeferCleanup(func(cleanupCtx context.Context) {
			if bindingID != "" {
				_, err := client.Delete(cleanupCtx, privatev1.RoleBindingsDeleteRequest_builder{Id: bindingID}.Build())
				Expect(err).ToNot(HaveOccurred())
				Eventually(func(g Gomega) {
					_, err := client.Get(cleanupCtx, privatev1.RoleBindingsGetRequest_builder{Id: bindingID}.Build())
					status, ok := grpcstatus.FromError(err)
					g.Expect(ok).To(BeTrue())
					g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
				}, time.Minute, time.Second).Should(Succeed())
			}
			deleteTenant(cleanupCtx, tenantClient, projectsClient, tenantID, tenantName)
		})

		name := "tenant-admin-binding-" + uuid.New()
		response, err := client.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   name,
					Tenant: tenantName,
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Name: "tenant-admin", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		bindingID = response.GetObject().GetId()
		Expect(response.GetObject().GetSpec().GetRole().GetId()).ToNot(BeEmpty())
		Expect(response.GetObject().GetSpec().GetRole().GetTenant()).To(Equal("shared"))
	})
})

func createRoleBindingTestUser(
	ctx context.Context,
	usersClient privatev1.UsersClient,
	username string,
	metadata *privatev1.Metadata,
) (userID, keycloakUserID string) {
	GinkgoHelper()
	fixtureCtx, cancel := context.WithTimeout(ctx, keycloakFixtureTimeout)
	defer cancel()
	if metadata == nil {
		metadata = privatev1.Metadata_builder{
			Name: fmt.Sprintf("%s-%s", username, uuid.New()[24:32]),
		}.Build()
	}

	userPayload := map[string]any{
		"username":      username,
		"enabled":       true,
		"email":         fmt.Sprintf("%s@test.local", username),
		"emailVerified": true,
		"firstName":     "My",
		"lastName":      "Test",
		"credentials": []map[string]any{{
			"type":      "password",
			"value":     usersPassword,
			"temporary": false,
		}},
	}
	code, _, err := tool.KeycloakAdminRequest(fixtureCtx, http.MethodPost, "/users", userPayload)
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusCreated))

	DeferCleanup(func(cleanupCtx context.Context) {
		requestCtx, cancel := context.WithTimeout(cleanupCtx, keycloakFixtureTimeout)
		defer cancel()
		if keycloakUserID == "" {
			getUserCode, getUserBody, err := tool.KeycloakAdminRequest(
				requestCtx, http.MethodGet, fmt.Sprintf("/users?username=%s&exact=true", username), nil,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(getUserCode).To(Equal(http.StatusOK))
			var users []map[string]any
			Expect(json.Unmarshal(getUserBody, &users)).To(Succeed())
			if len(users) == 0 {
				return
			}
			Expect(users).To(HaveLen(1))
			var ok bool
			keycloakUserID, ok = users[0]["id"].(string)
			Expect(ok).To(BeTrue())
			Expect(keycloakUserID).ToNot(BeEmpty())
		}

		code, _, err := tool.KeycloakAdminRequest(
			requestCtx, http.MethodDelete, fmt.Sprintf("/users/%s", keycloakUserID), nil,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Or(Equal(http.StatusNoContent), Equal(http.StatusNotFound)))
	})

	DeferCleanup(func(cleanupCtx context.Context) {
		userIDToDelete := userID
		if userIDToDelete == "" {
			filter := fmt.Sprintf(
				"this.metadata.name == %q && this.metadata.tenant == %q",
				metadata.GetName(), metadata.GetTenant(),
			)
			listCtx, cancelList := context.WithTimeout(cleanupCtx, userCleanupRPCTimeout)
			listResponse, err := usersClient.List(listCtx, privatev1.UsersListRequest_builder{
				Filter: &filter,
			}.Build())
			cancelList()
			Expect(err).ToNot(HaveOccurred())
			if len(listResponse.GetItems()) == 0 {
				return
			}
			Expect(listResponse.GetItems()).To(HaveLen(1))
			if len(listResponse.GetItems()) != 1 {
				return
			}
			candidate := listResponse.GetItems()[0]
			Expect(keycloakUserID).ToNot(BeEmpty())
			if keycloakUserID == "" {
				return
			}
			Expect(candidate.GetStatus().GetKeycloakUserId()).To(
				Equal(keycloakUserID),
				"cleanup must only delete the OSAC User created for this Keycloak fixture",
			)
			if candidate.GetStatus().GetKeycloakUserId() != keycloakUserID {
				return
			}
			userIDToDelete = candidate.GetId()
		}

		deleteCtx, cancelDelete := context.WithTimeout(cleanupCtx, userCleanupRPCTimeout)
		_, err := usersClient.Delete(deleteCtx, privatev1.UsersDeleteRequest_builder{
			Id: userIDToDelete,
		}.Build())
		cancelDelete()
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return
		}
		Expect(err).ToNot(HaveOccurred())
		Eventually(func(g Gomega) bool {
			getCtx, cancelGet := context.WithTimeout(cleanupCtx, userCleanupRPCTimeout)
			_, err := usersClient.Get(getCtx, privatev1.UsersGetRequest_builder{
				Id: userIDToDelete,
			}.Build())
			cancelGet()
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return true
			}
			if err != nil {
				g.Expect(err).ToNot(HaveOccurred())
				return false
			}

			// Re-signal while present so the controller retries transient Keycloak failures.
			signalCtx, cancelSignal := context.WithTimeout(cleanupCtx, userCleanupRPCTimeout)
			_, err = usersClient.Signal(signalCtx, privatev1.UsersSignalRequest_builder{
				Id: userIDToDelete,
			}.Build())
			cancelSignal()
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return true
			}
			g.Expect(err).ToNot(HaveOccurred())
			return false
		}, time.Minute, time.Second).Should(BeTrue())
	})

	getUserCode, getUserBody, err := tool.KeycloakAdminRequest(
		fixtureCtx, http.MethodGet, fmt.Sprintf("/users?username=%s&exact=true", username), nil,
	)
	Expect(err).ToNot(HaveOccurred())
	Expect(getUserCode).To(Equal(http.StatusOK))
	var users []map[string]any
	Expect(json.Unmarshal(getUserBody, &users)).To(Succeed())
	Expect(users).To(HaveLen(1))
	var ok bool
	keycloakUserID, ok = users[0]["id"].(string)
	Expect(ok).To(BeTrue())
	Expect(keycloakUserID).ToNot(BeEmpty())

	userResponse, err := usersClient.Create(fixtureCtx, privatev1.UsersCreateRequest_builder{
		Object: privatev1.User_builder{
			Metadata: metadata,
			Spec:     privatev1.UserSpec_builder{Username: username, Enabled: true}.Build(),
			Status: privatev1.UserStatus_builder{
				KeycloakUserId: keycloakUserID,
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).ToNot(HaveOccurred())
	userID = userResponse.GetObject().GetId()

	return userID, keycloakUserID
}

func keycloakRealmRoleMappings(ctx context.Context, keycloakUserID string) ([]map[string]any, error) {
	GinkgoHelper()
	requestCtx, cancel := context.WithTimeout(ctx, keycloakFixtureTimeout)
	defer cancel()

	code, body, err := tool.KeycloakAdminRequest(
		requestCtx,
		http.MethodGet,
		fmt.Sprintf("/users/%s/role-mappings/realm", keycloakUserID),
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("read realm role mappings for Keycloak user %s: %w", keycloakUserID, err)
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("read realm role mappings for Keycloak user %s: unexpected status %d", keycloakUserID, code)
	}
	var mappings []map[string]any
	if err := json.Unmarshal(body, &mappings); err != nil {
		return nil, fmt.Errorf("decode realm role mappings for Keycloak user %s: %w", keycloakUserID, err)
	}
	return mappings, nil
}
