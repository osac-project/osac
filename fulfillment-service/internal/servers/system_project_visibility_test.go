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
		controller                                  context.Context
		projects                                    *ProjectsServer
		secrets                                     *SecretsServer
		privateSecrets                              *PrivateSecretsServer
		memberships                                 *PrivateProjectMembershipsServer
		store                                       *memorySecretStore
		hiddenProject, hiddenSecret, ordinarySecret string
	)
	tenantActor := func(tenant string, isAdmin, managed bool) context.Context {
		subject := &auth.Subject{
			User: "tenant-caller", Tenant: tenant, Tenants: collections.NewSet(tenant), ManagedServiceAccount: managed,
		}
		claims := jwt.MapClaims{"organization": map[string]any{
			tenant: map[string]any{"groups": []any{"/work/system:viewers", "/system/system:managers"}},
		}}
		if isAdmin {
			subject.TenantAdminTenants = []string{tenant}
		}
		return auth.ContextWithToken(auth.ContextWithSubject(ctx, subject), &jwt.Token{Claims: claims})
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
		controller = auth.ContextWithSubject(ctx, &auth.Subject{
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

	It("does not let a tenant admin's type exception reveal tenant system-project Secrets", func() {
		actor := tenantActor(testTenant, true, false)
		filter := "this.metadata.tenant == '" + testTenant +
			"' && this.metadata.project == 'system' && this.metadata.name == 'same-name'"
		page, err := privateSecrets.List(actor, privatev1.SecretsListRequest_builder{
			Filter: &filter,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(BeZero())
		Expect(page.GetItems()).To(BeEmpty())
	})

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

	It("limits tenant system-project Secret management to platform admins and the controller", func() {
		const name = "system-project-managed-secret"
		first, err := createSecret(admin, testTenant, "system", name, privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(err).NotTo(HaveOccurred())

		ownerScopeFilter := "this.metadata.tenant == '" + testTenant + "' && this.metadata.project == 'system'"
		ownerFilter := ownerScopeFilter + " && this.metadata.name == '" + name + "'"
		page, err := privateSecrets.List(admin, privatev1.SecretsListRequest_builder{
			Filter: new(ownerFilter),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(Equal(int32(1)))
		Expect(page.GetItems()).To(HaveLen(1))
		Expect(page.GetItems()[0].GetId()).To(Equal(first.GetObject().GetId()))
		Expect(page.GetItems()[0].GetData()).To(BeEmpty())

		secretTypes := []struct {
			name       string
			secretType privatev1.SecretType
			initial    map[string][]byte
			updated    map[string][]byte
			immutable  bool
		}{
			{"opaque", privatev1.SecretType_SECRET_TYPE_OPAQUE, map[string][]byte{"value": []byte("before")}, map[string][]byte{"value": []byte("after")}, false},
			{"pull-secret", privatev1.SecretType_SECRET_TYPE_PULL_SECRET, map[string][]byte{".dockerconfigjson": []byte("before")}, map[string][]byte{".dockerconfigjson": []byte("after")}, false},
			{"kubeconfig", privatev1.SecretType_SECRET_TYPE_KUBECONFIG, map[string][]byte{"kubeconfig": []byte("before")}, map[string][]byte{"kubeconfig": []byte("after")}, false},
			{"user-data", privatev1.SecretType_SECRET_TYPE_USER_DATA, map[string][]byte{"userdata": []byte("before")}, map[string][]byte{"userdata": []byte("after")}, true},
			{"value", privatev1.SecretType_SECRET_TYPE_VALUE, map[string][]byte{"value": []byte("before")}, map[string][]byte{"value": []byte("after")}, false},
			{"ssh-public-key", privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, map[string][]byte{"public_key": []byte(testSSHPublicKey)}, map[string][]byte{"public_key": []byte(testSSHPublicKey)}, false},
			{"service-account-credential", privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL, map[string][]byte{"client_secret": []byte("before")}, map[string][]byte{"client_secret": []byte("after")}, false},
			{"breakglass-credential", privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL, map[string][]byte{"password": []byte("before")}, map[string][]byte{"password": []byte("after")}, false},
			{"windows-user-data", privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, map[string][]byte{"userdata": []byte("<root>before</root>")}, map[string][]byte{"userdata": []byte("<root>after</root>")}, true},
		}
		for _, tc := range secretTypes {
			secretName := "system-type-" + tc.name
			created, createErr := privateSecrets.Create(admin, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Tenant: testTenant, Project: "system", Name: secretName}.Build(),
					Type:     tc.secretType,
					Data:     tc.initial,
				}.Build(),
			}.Build())
			Expect(createErr).NotTo(HaveOccurred(), tc.name)

			typeFilter := ownerScopeFilter + " && this.metadata.name == '" + secretName + "'"
			typePage, listErr := privateSecrets.List(admin, privatev1.SecretsListRequest_builder{
				Filter: new(typeFilter),
			}.Build())
			Expect(listErr).NotTo(HaveOccurred(), tc.name)
			Expect(typePage.GetTotal()).To(Equal(int32(1)), tc.name)
			Expect(typePage.GetItems()).To(HaveLen(1), tc.name)
			Expect(typePage.GetItems()[0].GetData()).To(BeEmpty(), tc.name)

			read, getErr := privateSecrets.Get(admin, privatev1.SecretsGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(getErr).NotTo(HaveOccurred(), tc.name)
			Expect(read.GetObject().GetData()).To(Equal(tc.initial), tc.name)

			_, updateErr := privateSecrets.Update(admin, privatev1.SecretsUpdateRequest_builder{
				Object: privatev1.Secret_builder{
					Id:   created.GetObject().GetId(),
					Data: tc.updated,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
			}.Build())
			if tc.immutable {
				Expect(status.Code(updateErr)).To(Equal(codes.InvalidArgument), tc.name)
			} else {
				Expect(updateErr).NotTo(HaveOccurred(), tc.name)
			}

			read, getErr = privateSecrets.Get(admin, privatev1.SecretsGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(getErr).NotTo(HaveOccurred(), tc.name)
			if tc.immutable {
				Expect(read.GetObject().GetData()).To(Equal(tc.initial), tc.name)
			} else {
				Expect(read.GetObject().GetData()).To(Equal(tc.updated), tc.name)
			}

			_, deleteErr := privateSecrets.Delete(admin, privatev1.SecretsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(deleteErr).NotTo(HaveOccurred(), tc.name)
		}
		fetchesBeforeUnauthorizedAccess := store.fetchCount()

		for _, actor := range []context.Context{
			tenantActor(testTenant, true, false),
			tenantActor(testTenant, false, false),
		} {
			page, err = privateSecrets.List(actor, privatev1.SecretsListRequest_builder{
				Filter: new(ownerFilter),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetTotal()).To(BeZero())
			Expect(page.GetItems()).To(BeEmpty())
			ordinaryPage, err := privateSecrets.List(actor, privatev1.SecretsListRequest_builder{
				Filter: new("this.metadata.tenant == '" + testTenant + "' && this.metadata.name == 'same-name'"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(ordinaryPage.GetTotal()).To(Equal(int32(1)))
			Expect(ordinaryPage.GetItems()[0].GetId()).To(Equal(ordinarySecret))

			_, err = privateSecrets.Get(actor, privatev1.SecretsGetRequest_builder{
				Id: first.GetObject().GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			_, err = privateSecrets.Update(actor, privatev1.SecretsUpdateRequest_builder{
				Object:     privatev1.Secret_builder{Id: first.GetObject().GetId()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			_, err = privateSecrets.Delete(actor, privatev1.SecretsDeleteRequest_builder{
				Id: first.GetObject().GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			stores := store.storeCount()
			_, err = createSecret(actor, testTenant, "system", "unauthorized-system-secret",
				privatev1.SecretType_SECRET_TYPE_OPAQUE)
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			Expect(store.storeCount()).To(Equal(stores))
		}
		Expect(store.fetchCount()).To(Equal(fetchesBeforeUnauthorizedAccess))

		otherOwner := tenantActor("another-tenant", true, false)
		otherOwnerPage, err := privateSecrets.List(otherOwner, privatev1.SecretsListRequest_builder{
			Filter: new(ownerFilter),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(otherOwnerPage.GetTotal()).To(BeZero())
		_, err = privateSecrets.Get(otherOwner, privatev1.SecretsGetRequest_builder{
			Id: first.GetObject().GetId(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(store.fetchCount()).To(Equal(fetchesBeforeUnauthorizedAccess))

		created, err := createSecret(controller, testTenant, "system", "controller-system-secret",
			privatev1.SecretType_SECRET_TYPE_OPAQUE)
		Expect(err).NotTo(HaveOccurred())
		controllerFilter := ownerScopeFilter + " && this.metadata.name == 'controller-system-secret'"
		controllerPage, err := privateSecrets.List(controller, privatev1.SecretsListRequest_builder{
			Filter: new(controllerFilter),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(controllerPage.GetTotal()).To(Equal(int32(1)))
		Expect(controllerPage.GetItems()).To(HaveLen(1))
		for _, item := range controllerPage.GetItems() {
			Expect(item.GetData()).To(BeEmpty())
		}

		read, err := privateSecrets.Get(controller, privatev1.SecretsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(read.GetObject().GetData()).To(HaveKeyWithValue("client_secret", []byte("fixture-value")))

		_, err = privateSecrets.Update(controller, privatev1.SecretsUpdateRequest_builder{
			Object: privatev1.Secret_builder{
				Id:   created.GetObject().GetId(),
				Data: map[string][]byte{"client_secret": []byte("updated-value")},
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		_, err = privateSecrets.Delete(controller, privatev1.SecretsDeleteRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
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
