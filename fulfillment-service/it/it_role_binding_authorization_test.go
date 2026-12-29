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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Role binding authorization", Label("area:core"), func() {
	It("returns the same provisioned support account on explicit setup retry", func(ctx context.Context) {
		target := "delegation-" + uuid.New()[24:]
		tenants := privatev1.NewTenantsClient(tool.InternalView().EmergencyConn())
		tenantID := createTenant(ctx, tenants, target)
		waitForTenantSynced(ctx, tenants, tenantID)
		accounts := publicv1.NewServiceAccountsClient(tool.ExternalView().EmergencyConn())
		req := publicv1.ServiceAccountsCreateRequest_builder{
			EnsureTenantSupport: true,
			Object:              publicv1.ServiceAccount_builder{Metadata: publicv1.Metadata_builder{Tenant: target, Name: "provider-support"}.Build()}.Build(),
		}.Build()
		account, err := accounts.Create(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		id := account.GetObject().GetId()
		Expect(id).NotTo(BeEmpty())
		DeferCleanup(func(ctx context.Context) { deleteServiceAccount(ctx, accounts, id) })
		Eventually(func() publicv1.ServiceAccountState {
			result, err := accounts.Get(ctx, publicv1.ServiceAccountsGetRequest_builder{Id: id}.Build())
			if err != nil {
				return publicv1.ServiceAccountState_SERVICE_ACCOUNT_STATE_UNSPECIFIED
			}
			return result.GetObject().GetStatus().GetState()
		}).WithContext(ctx).WithTimeout(2 * time.Minute).WithPolling(time.Second).Should(Equal(publicv1.ServiceAccountState_SERVICE_ACCOUNT_STATE_READY))
		retry, err := accounts.Create(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(retry.GetObject().GetId()).To(Equal(id))
	})

	It("provisions an ordinary User on first login without a binding", func(ctx context.Context) {
		username := "unbound-" + uuid.New()[24:]
		createFirstLoginIdentity(ctx, username)
		Expect(tool.ensureUserInOrg(ctx, username, usersGroup)).To(Succeed())
		users := privatev1.NewUsersClient(tool.InternalView().AdminConn())
		filter := fmt.Sprintf("this.spec.username == %q && this.metadata.tenant == %q", username, usersGroup)
		page, err := users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetItems()).To(BeEmpty())
		DeferCleanup(func(cleanupCtx context.Context) {
			page, err := users.List(cleanupCtx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
			Expect(err).NotTo(HaveOccurred())
			if len(page.GetItems()) == 0 {
				return
			}
			Expect(page.GetItems()).To(HaveLen(1))
			id := page.GetItems()[0].GetId()
			_, err = users.Delete(cleanupCtx, privatev1.UsersDeleteRequest_builder{Id: id}.Build())
			if status.Code(err) == codes.NotFound {
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Eventually(func() codes.Code {
				ctx, cancel := context.WithTimeout(cleanupCtx, userCleanupRPCTimeout)
				defer cancel()
				_, err := users.Get(ctx, privatev1.UsersGetRequest_builder{Id: id}.Build())
				return status.Code(err)
			}, time.Minute, time.Second).Should(Equal(codes.NotFound))
		}, NodeTimeout(time.Minute+2*userCleanupRPCTimeout))

		conn, err := tool.MakeUserConnection(ctx, username, usersPassword)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		_, err = publicv1.NewClustersClient(conn).List(ctx, &publicv1.ClustersListRequest{})
		Expect(err).NotTo(HaveOccurred())
		page, err = users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetItems()).To(HaveLen(1))
	})

	It("applies a custom API grant without projection and revokes it with the same token", func(ctx context.Context) {
		admin := tool.InternalView().AdminConn()
		username := "role-binding-auth-" + uuid.New()[24:]
		userID, keycloakID := createRoleBindingTestUser(ctx, privatev1.NewUsersClient(admin), username,
			privatev1.Metadata_builder{Name: username, Tenant: usersGroup}.Build())
		Expect(tool.ensureUserInOrg(ctx, username, usersGroup)).To(Succeed())

		// A direct Keycloak grant must never authorize the API on its own.
		assignKeycloakRealmRole(ctx, keycloakID, getOrCreateKeycloakTenantAdminRole(ctx))
		source, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
		Expect(err).NotTo(HaveOccurred())
		Expect(readerTokenRoles(ctx, source)).To(ContainElement("tenant-admin"))
		token, err := source.Token(ctx)
		Expect(err).NotTo(HaveOccurred())
		fixed, err := auth.NewStaticTokenSource().SetLogger(tool.logger).SetToken(token).Build()
		Expect(err).NotTo(HaveOccurred())
		conn, err := tool.makeGrpcConn(externalServiceAddr, fixed)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)

		check := func(expected bool) {
			_, err := publicv1.NewUsersClient(conn).List(ctx, publicv1.UsersListRequest_builder{}.Build())
			code := codes.PermissionDenied
			if expected {
				code = codes.OK
			}
			Expect(status.Code(err)).To(Equal(code))
			review, err := publicv1.NewSelfSubjectAccessReviewsClient(conn).Create(ctx, publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
				Object: publicv1.SelfSubjectAccessReview_builder{
					Metadata: publicv1.Metadata_builder{Name: "users-list-review", Tenant: usersGroup}.Build(),
					Spec:     publicv1.SelfSubjectAccessReviewSpec_builder{Service: publicv1.Users_ServiceDesc.ServiceName, Method: "List"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(review.GetObject().GetStatus().GetAllowed()).To(Equal(expected))
		}
		check(false)
		roleName := "custom-" + username
		roles := privatev1.NewRolesClient(admin)
		role, err := roles.Create(ctx, privatev1.RolesCreateRequest_builder{Object: privatev1.Role_builder{
			Metadata: privatev1.Metadata_builder{Name: roleName, Tenant: usersGroup}.Build(),
			Spec: privatev1.RoleSpec_builder{Permissions: []*privatev1.PermissionRule{
				privatev1.PermissionRule_builder{Service: "osac.public.users", Methods: []string{"list"}}.Build(),
				privatev1.PermissionRule_builder{Service: "osac.public.selfsubjectaccessreviews", Methods: []string{"create"}}.Build(),
			}}.Build(),
		}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx context.Context) {
			_, err := roles.Delete(ctx, privatev1.RolesDeleteRequest_builder{Id: role.GetObject().GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
		binding, err := privatev1.NewRoleBindingsClient(admin).Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
			Object: privatev1.RoleBinding_builder{
				Metadata: privatev1.Metadata_builder{Name: username, Tenant: usersGroup}.Build(),
				Spec: privatev1.RoleBindingSpec_builder{
					Role:  privatev1.RoleReference_builder{Id: role.GetObject().GetId()}.Build(),
					Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: userID}.Build()},
				}.Build(),
			}.Build(),
		}.Build())
		id := binding.GetObject().GetId()
		Expect(err).NotTo(HaveOccurred())
		bindings := privatev1.NewRoleBindingsClient(admin)
		DeferCleanup(func(ctx context.Context) {
			_, err := bindings.Delete(ctx, privatev1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
			Expect(status.Code(err)).To(BeElementOf(codes.OK, codes.NotFound))
			Eventually(func() codes.Code {
				_, err := bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: id}.Build())
				return status.Code(err)
			}, time.Minute, time.Second).Should(Equal(codes.NotFound))
		})
		check(true)
		_, err = bindings.Delete(ctx, privatev1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		check(false)
	})
})
