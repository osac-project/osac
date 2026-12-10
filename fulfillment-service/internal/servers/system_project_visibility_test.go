/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("System project visibility", func() {
	var (
		admin                                       context.Context
		projects                                    *ProjectsServer
		secrets                                     *SecretsServer
		privateSecrets                              *PrivateSecretsServer
		memberships                                 *PrivateProjectMembershipsServer
		store                                       *memorySecretStore
		hiddenProject, hiddenSecret, ordinarySecret string
	)
	tenantActor := func(tenant string, isAdmin, managed bool) context.Context {
		actor := auth.ContextWithSubject(ctx, &auth.Subject{
			User: "tenant-caller", Tenant: tenant, Tenants: collections.NewSet(tenant), ManagedServiceAccount: managed,
		})
		claims := jwt.MapClaims{"organization": map[string]any{
			tenant: map[string]any{"groups": []any{"/work/system:viewers", "/system/system:managers"}},
		}}
		if isAdmin {
			claims["realm_access"] = map[string]any{"roles": []any{"tenant-admin"}}
		}
		return auth.ContextWithToken(actor, &jwt.Token{Claims: claims})
	}
	createSecret := func(actor context.Context, tenant, project, name string, typ privatev1.SecretType) (*privatev1.SecretsCreateResponse, error) {
		return privateSecrets.Create(actor, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Tenant: tenant, Project: project, Name: name}.Build(),
				Type:     typ, Data: map[string][]byte{"client_secret": []byte("fixture-value")},
			}.Build(),
		}.Build())
	}

	BeforeEach(func() {
		const controllerIssuer = "https://keycloak.example.com/realms/osac"
		var err error
		tenants, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		admin = auth.ContextWithSubject(ctx, &auth.Subject{User: "provider", Tenants: auth.AllTenants})
		controller := auth.ContextWithSubject(ctx, &auth.Subject{
			User: "service-account-osac-controller", Tenants: auth.AllTenants,
		})
		controller = auth.ContextWithAuthenticationMethod(controller, "jwt")
		controller = auth.ContextWithToken(controller, &jwt.Token{Claims: jwt.MapClaims{
			"iss": controllerIssuer,
			"azp": "osac-controller",
		}})
		privateProjects, err := NewPrivateProjectsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenants).
			SetControllerOAuthIssuer(controllerIssuer).Build()
		Expect(err).NotTo(HaveOccurred())
		createProject := func(actor context.Context, name string) string {
			response, createErr := privateProjects.Create(actor, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{Metadata: privatev1.Metadata_builder{Tenant: testTenant, Name: name}.Build()}.Build(),
			}.Build())
			Expect(createErr).NotTo(HaveOccurred())
			return response.GetObject().GetId()
		}
		createProject(admin, "work")
		hiddenProject = createProject(controller, "system")
		projects, err = NewProjectsServer().SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenants).Build()
		Expect(err).NotTo(HaveOccurred())
		memberships, err = NewPrivateProjectMembershipsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenants).Build()
		Expect(err).NotTo(HaveOccurred())
		store = newMemorySecretStore()
		privateSecrets, err = NewPrivateSecretsServer().SetLogger(logger).SetTenancyLogic(tenants).
			SetAttributionLogic(attribution).SetSecretStore(store).Build()
		Expect(err).NotTo(HaveOccurred())
		secrets, err = NewSecretsServer().SetLogger(logger).SetTenancyLogic(tenants).
			SetAttributionLogic(attribution).SetSecretStore(store).Build()
		Expect(err).NotTo(HaveOccurred())
		hidden, err := createSecret(admin, testTenant, "system", "same-name", privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(err).NotTo(HaveOccurred())
		hiddenSecret = hidden.GetObject().GetId()
		ordinary, err := createSecret(admin, testTenant, "work", "same-name", privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(err).NotTo(HaveOccurred())
		ordinarySecret = ordinary.GetObject().GetId()
	})

	DescribeTable("applies the restriction before counts and direct operations",
		func(tenant string, isAdmin, managed bool, expectedTotal int32) {
			actor := tenantActor(tenant, isAdmin, managed)
			for _, limit := range []int32{0, 1} {
				projectPage, err := projects.List(actor, publicv1.ProjectsListRequest_builder{
					Limit: new(limit), Filter: new("this.metadata.name == 'system'"),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(projectPage.GetTotal()).To(BeZero())
				Expect(projectPage.GetItems()).To(BeEmpty())

				page, err := secrets.List(actor, publicv1.SecretsListRequest_builder{
					Limit: new(limit), Filter: new("this.metadata.name == 'same-name'"),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(page.GetTotal()).To(Equal(expectedTotal))
				if limit == 1 && expectedTotal == 1 {
					Expect(page.GetItems()).To(HaveLen(1))
					Expect(page.GetItems()[0].GetId()).To(Equal(ordinarySecret))
				}

				page, err = secrets.List(actor, publicv1.SecretsListRequest_builder{
					Limit: new(limit), Filter: new("this.metadata.project == 'system'"),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(page.GetTotal()).To(BeZero())
				Expect(page.GetItems()).To(BeEmpty())
			}
			_, err := projects.Get(actor, publicv1.ProjectsGetRequest_builder{Id: hiddenProject}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			_, err = projects.Delete(actor, publicv1.ProjectsDeleteRequest_builder{Id: hiddenProject}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			_, err = projects.Update(actor, publicv1.ProjectsUpdateRequest_builder{
				Object:     publicv1.Project_builder{Id: hiddenProject}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			_, err = secrets.Get(actor, publicv1.SecretsGetRequest_builder{Id: hiddenSecret}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			_, err = secrets.Update(actor, publicv1.SecretsUpdateRequest_builder{
				Object:     publicv1.Secret_builder{Id: hiddenSecret}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			_, err = secrets.Delete(actor, publicv1.SecretsDeleteRequest_builder{Id: hiddenSecret}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		},
		Entry("tenant admin", testTenant, true, false, int32(1)),
		Entry("tenant member with project groups", testTenant, false, false, int32(1)),
		Entry("managed service account", testTenant, false, true, int32(1)),
		Entry("other tenant", "another-tenant", true, false, int32(0)),
	)

	It("rejects grants and contained creates before persistence", func() {
		_, err := memberships.Create(admin, privatev1.ProjectMembershipsCreateRequest_builder{
			Object: privatev1.ProjectMembership_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant, Project: "system", Name: "grant"}.Build(),
				Spec:     privatev1.ProjectMembershipSpec_builder{Role: privatev1.ProjectMembershipRole_PROJECT_MEMBERSHIP_ROLE_VIEWER}.Build(),
			}.Build(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		stores := store.storeCount()
		_, err = createSecret(tenantActor(testTenant, true, false), "", "system", "forbidden", privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(store.storeCount()).To(Equal(stores))
	})

	It("preserves ordinary credential access, global provider access and per-project uniqueness", func() {
		duplicate, err := createSecret(admin, testTenant, "system", "same-name", privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(status.Code(err)).To(Equal(codes.AlreadyExists))
		Expect(duplicate).To(BeNil())

		credential, err := createSecret(admin, testTenant, "work", "ordinary-credential",
			privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL)
		Expect(err).NotTo(HaveOccurred())
		global, err := createSecret(admin, auth.SystemTenant, "", "global-secret", privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(err).NotTo(HaveOccurred())
		actor := tenantActor(testTenant, true, false)
		visible, err := secrets.Get(actor, publicv1.SecretsGetRequest_builder{Id: credential.GetObject().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(visible.GetObject().GetData()).To(HaveKey("client_secret"))
		protected, err := createSecret(admin, testTenant, "system", "protected-credential",
			privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL)
		Expect(err).NotTo(HaveOccurred())
		_, err = secrets.Get(actor, publicv1.SecretsGetRequest_builder{Id: protected.GetObject().GetId()}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		request := publicv1.SecretsGetRequest_builder{Id: global.GetObject().GetId()}.Build()
		_, err = secrets.Get(actor, request)
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		_, err = secrets.Get(admin, request)
		Expect(err).NotTo(HaveOccurred())
	})

	It("keeps protected Secret ownership immutable for full and masked updates", func() {
		current, err := privateSecrets.Get(admin, privatev1.SecretsGetRequest_builder{Id: hiddenSecret}.Build())
		Expect(err).NotTo(HaveOccurred())
		for _, path := range []string{"metadata.tenant", "metadata.project"} {
			for _, mask := range []*fieldmaskpb.FieldMask{nil, {Paths: []string{path}}} {
				candidate := proto.CloneOf(current.GetObject())
				if path == "metadata.tenant" {
					candidate.GetMetadata().SetTenant("another-tenant")
				} else {
					candidate.GetMetadata().SetProject("work")
				}
				_, err = privateSecrets.Update(admin, privatev1.SecretsUpdateRequest_builder{
					Object: candidate, UpdateMask: mask,
				}.Build())
				Expect(err).To(HaveOccurred())
			}
		}
	})
})
