/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Role binding authorization", Label("area:core"), func() {
	It("grants system-wide tenant listing while a tenant admin is in admins", ginkgo.Serial, func(ctx context.Context) {
		const roleName = "tenant-admin"
		username := fmt.Sprintf("role-binding-auth-%s", uuid.New()[24:32])

		rolesClient := privatev1.NewRolesClient(tool.InternalView().AdminConn())
		usersClient := privatev1.NewUsersClient(tool.InternalView().AdminConn())
		roleBindingClient := privatev1.NewRoleBindingsClient(tool.InternalView().AdminConn())

		// Keep an unrelated tenant alive for the duration of the authorization checks.
		tenantsClient := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		otherTenantID := createTenant(ctx, tenantsClient, fmt.Sprintf("role-binding-auth-%s", uuid.New()))

		roleResponse, err := rolesClient.List(ctx, privatev1.RolesListRequest_builder{
			Filter: new("this.metadata.name == 'tenant-admin'"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(roleResponse.GetItems()).To(HaveLen(1))
		tenantAdminRoleID := roleResponse.GetItems()[0].GetId()
		Expect(tenantAdminRoleID).ToNot(BeEmpty())

		keycloakRoleCode, _, err := tool.KeycloakAdminRequest(
			ctx, http.MethodGet, "/roles/tenant-admin", nil,
		)
		Expect(err).ToNot(HaveOccurred())
		if keycloakRoleCode == http.StatusNotFound {
			keycloakRoleCode, _, err = tool.KeycloakAdminRequest(
				ctx, http.MethodPost, "/roles", map[string]any{"name": roleName},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(keycloakRoleCode).To(Equal(http.StatusCreated))
			DeferCleanup(func(cleanupCtx context.Context) {
				code, _, cleanupErr := tool.KeycloakAdminRequest(
					cleanupCtx, http.MethodDelete, "/roles/tenant-admin", nil,
				)
				Expect(cleanupErr).ToNot(HaveOccurred())
				Expect(code).To(Equal(http.StatusNoContent))
			})
			keycloakRoleCode, _, err = tool.KeycloakAdminRequest(
				ctx, http.MethodGet, "/roles/tenant-admin", nil,
			)
			Expect(err).ToNot(HaveOccurred())
		}
		Expect(keycloakRoleCode).To(Equal(http.StatusOK))

		groupsCode, groupsBody, err := tool.KeycloakAdminRequest(
			ctx, http.MethodGet, "/groups?search=admins", nil,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(groupsCode).To(Equal(http.StatusOK))
		var groups []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Path string `json:"path"`
		}
		Expect(json.Unmarshal(groupsBody, &groups)).To(Succeed())
		var adminsGroupID string
		for _, group := range groups {
			if group.Name == "admins" && (group.Path == "" || group.Path == "/admins") {
				adminsGroupID = group.ID
				break
			}
		}
		Expect(adminsGroupID).ToNot(BeEmpty(), "Keycloak realm must contain the admins group")

		userMetadata := privatev1.Metadata_builder{
			Name:   username,
			Tenant: usersGroup,
		}.Build()
		userID, createdKeycloakUserID := createRoleBindingTestUser(ctx, usersClient, username, userMetadata)
		keycloakUserID, err := tool.keycloakEnsureUserReady(ctx, username)
		Expect(err).ToNot(HaveOccurred())
		Expect(keycloakUserID).To(Equal(createdKeycloakUserID))
		Expect(tool.ensureUserInOrg(ctx, username, usersGroup)).To(Succeed())

		realmRoleMappingPresent := func() bool {
			code, body, err := tool.KeycloakAdminRequest(
				ctx, http.MethodGet, fmt.Sprintf("/users/%s/role-mappings/realm", keycloakUserID), nil,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusOK))
			var roleMappings []map[string]any
			Expect(json.Unmarshal(body, &roleMappings)).To(Succeed())
			for _, mapping := range roleMappings {
				if mapping["name"] == roleName {
					return true
				}
			}
			return false
		}
		adminsGroupMembershipPresent := func() bool {
			code, body, err := tool.KeycloakAdminRequest(
				ctx, http.MethodGet, fmt.Sprintf("/users/%s/groups", keycloakUserID), nil,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusOK))
			var userGroups []struct {
				ID string `json:"id"`
			}
			Expect(json.Unmarshal(body, &userGroups)).To(Succeed())
			for _, group := range userGroups {
				if group.ID == adminsGroupID {
					return true
				}
			}
			return false
		}
		Expect(adminsGroupMembershipPresent()).To(BeFalse())

		// A new token source for each phase forces a fresh login after role or
		// group changes; an existing token keeps its old authorization claims.
		newInternalUserConnection := func() *grpc.ClientConn {
			tokenSource, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
			Expect(err).ToNot(HaveOccurred())
			connection, err := tool.makeGrpcConn(internalServiceAddr, tokenSource)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() {
				Expect(connection.Close()).To(Succeed())
			})
			return connection
		}
		expectTenantListDenied := func(connection *grpc.ClientConn) {
			_, err := privatev1.NewTenantsClient(connection).List(ctx, privatev1.TenantsListRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
		}

		bindingResponse, err := roleBindingClient.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("tenant-admin-%s", uuid.New()[24:32]),
					Tenant: usersGroup,
				}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role: privatev1.RoleReference_builder{Id: tenantAdminRoleID, Tenant: "shared"}.Build(),
					Users: []*privatev1.UserReference{
						privatev1.UserReference_builder{Id: userID}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		bindingID := bindingResponse.GetObject().GetId()
		deleteRoleBinding := func(requestCtx context.Context, id string) {
			GinkgoHelper()
			_, err := roleBindingClient.Delete(requestCtx, privatev1.RoleBindingsDeleteRequest_builder{
				Id: id,
			}.Build())
			Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
			Eventually(func(g Gomega) {
				_, getErr := roleBindingClient.Get(requestCtx, privatev1.RoleBindingsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
		}
		DeferCleanup(deleteRoleBinding, bindingID)

		Eventually(func(g Gomega) {
			binding, err := roleBindingClient.Get(ctx, privatev1.RoleBindingsGetRequest_builder{
				Id: bindingID,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(binding.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY),
			)
		}, time.Minute, time.Second).Should(Succeed())
		Eventually(realmRoleMappingPresent, time.Minute, time.Second).Should(BeTrue())

		By("Tenant-admin alone cannot list every tenant")
		expectTenantListDenied(newInternalUserConnection())

		groupMembershipAdded := false
		removeAdminsMembership := func(requestCtx context.Context) {
			if !groupMembershipAdded {
				return
			}
			code, _, err := tool.KeycloakAdminRequest(
				requestCtx, http.MethodDelete,
				fmt.Sprintf("/users/%s/groups/%s", keycloakUserID, adminsGroupID), nil,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusNoContent))
			groupMembershipAdded = false
		}
		DeferCleanup(removeAdminsMembership)

		By("Adding the user to Keycloak's admins group")
		code, _, err := tool.KeycloakAdminRequest(
			ctx, http.MethodPut,
			fmt.Sprintf("/users/%s/groups/%s", keycloakUserID, adminsGroupID), nil,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Equal(http.StatusNoContent))
		groupMembershipAdded = true
		Eventually(adminsGroupMembershipPresent, time.Minute, time.Second).Should(BeTrue())

		By("A fresh login with both grants can list every tenant")
		groupAdminConnection := newInternalUserConnection()
		groupTenantResponse, err := privatev1.NewTenantsClient(groupAdminConnection).List(
			ctx, privatev1.TenantsListRequest_builder{}.Build(),
		)
		Expect(err).ToNot(HaveOccurred())

		// The elevated request also provisions a system User and a persistent admin binding.
		filter := fmt.Sprintf("this.metadata.tenant == 'system' && this.spec.username == %q", username)
		bootstrapUsers, err := usersClient.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(bootstrapUsers.GetItems()).To(HaveLen(1))
		bootstrapUser := bootstrapUsers.GetItems()[0]
		Expect(bootstrapUser.GetStatus().GetKeycloakUserId()).To(Equal(keycloakUserID))
		bootstrapUserID := bootstrapUser.GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			_, err := usersClient.Delete(cleanupCtx, privatev1.UsersDeleteRequest_builder{Id: bootstrapUserID}.Build())
			Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
			Eventually(func(g Gomega) {
				_, err := usersClient.Get(cleanupCtx, privatev1.UsersGetRequest_builder{Id: bootstrapUserID}.Build())
				g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}, time.Minute, time.Second).Should(Succeed())
		})
		filter = fmt.Sprintf("this.metadata.tenant == 'system' && this.metadata.name == %q", "bootstrap-admin-"+bootstrapUserID)
		bootstrapBindings, err := roleBindingClient.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(bootstrapBindings.GetItems()).To(HaveLen(1))
		bootstrapBindingID := bootstrapBindings.GetItems()[0].GetId()
		DeferCleanup(deleteRoleBinding, bootstrapBindingID)

		By("Waiting for both users to require controller cleanup")
		Eventually(func(g Gomega) {
			for _, id := range []string{userID, bootstrapUserID} {
				user, err := usersClient.Get(ctx, privatev1.UsersGetRequest_builder{Id: id}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(user.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
			}
		}, time.Minute, time.Second).Should(Succeed())

		platformTenantResponse, err := tenantsClient.List(ctx, privatev1.TenantsListRequest_builder{}.Build())
		Expect(err).ToNot(HaveOccurred())
		platformTenantIDs := make([]string, 0, len(platformTenantResponse.GetItems()))
		for _, tenant := range platformTenantResponse.GetItems() {
			platformTenantIDs = append(platformTenantIDs, tenant.GetId())
		}

		// Both tenants must be visible in the elevated user's list.
		groupTenantIDs := make([]string, 0, len(groupTenantResponse.GetItems()))
		for _, tenant := range groupTenantResponse.GetItems() {
			groupTenantIDs = append(groupTenantIDs, tenant.GetId())
		}
		Expect(platformTenantIDs).ToNot(BeEmpty())
		Expect(platformTenantIDs).To(ContainElements(usersGroup, otherTenantID))
		// Run serially so another spec cannot delete a tenant between snapshots;
		// the complete comparison detects both missing and extra results.
		Expect(groupTenantIDs).To(ConsistOf(platformTenantIDs))

		Eventually(func(g Gomega) {
			binding, err := roleBindingClient.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: bootstrapBindingID}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(binding.GetObject().GetStatus().GetState()).To(Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY))
		}, time.Minute, time.Second).Should(Succeed())

		By("Removing the tenant-admin binding, admins membership, and bootstrap binding")
		deleteRoleBinding(ctx, bindingID)
		Eventually(realmRoleMappingPresent, time.Minute, time.Second).Should(BeFalse())
		removeAdminsMembership(ctx)
		Eventually(adminsGroupMembershipPresent, time.Minute, time.Second).Should(BeFalse())
		deleteRoleBinding(ctx, bootstrapBindingID)

		By("A fresh login after all grants are removed is denied")
		expectTenantListDenied(newInternalUserConnection())
	})
})
