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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private identity providers server", func() {
	BeforeEach(func() {
		// The global default tenant mock returns testTenant. We create a valid tenant here
		// and use it explicitly in the tests.
		tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = tenantsDao.Create().
			SetObject(
				privatev1.Tenant_builder{
					Id: "my-tenant",
					Metadata: privatev1.Metadata_builder{
						Name:   "my-tenant",
						Tenant: "my-tenant",
					}.Build(),
				}.Build(),
			).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	Describe("Behaviour", func() {
		var server *PrivateIdentityProvidersServer

		BeforeEach(func() {
			var err error

			// Create server:
			server, err = NewPrivateIdentityProvidersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Creates an identity provider", func() {
			// Create request:
			request := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    "test-oidc",
						Project: "",
						Tenant:  "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()

			// Create identity provider:
			response, err := server.Create(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(response.Object).ToNot(BeNil())
			Expect(response.Object.Id).ToNot(BeEmpty())
			Expect(response.Object.Metadata.Name).To(Equal("test-oidc"))
			Expect(response.Object.Spec.Title).To(Equal("Test OIDC"))
			Expect(response.Object.Spec.Enabled).To(BeTrue())
			Expect(response.Object.Spec.GetOidc()).ToNot(BeNil())
			Expect(response.Object.Spec.GetOidc().Issuer).To(Equal("https://example.com"))
		})

		It("Rejects creating an identity provider in a named project", func() {
			_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    "default-project-idp",
						Project: "my-project",
						Tenant:  "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Default Project IdP",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError("rpc error: code = InvalidArgument desc = field 'metadata.project' must be empty"))
		})

		It("Sets tenant from the request context for identity providers", func() {
			// Create request with explicit tenant (required for identity providers):
			request := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()

			// Create identity provider:
			response, err := server.Create(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(response.Object).ToNot(BeNil())
			// Tenant should be preserved from the request
			Expect(response.Object.Metadata.Tenant).To(Equal("my-tenant"))
		})

		It("Lists identity providers", func() {
			// Create an identity provider first:
			createReq := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			_, err := server.Create(ctx, createReq)
			Expect(err).ToNot(HaveOccurred())

			// List identity providers:
			listResp, err := server.List(ctx, &privatev1.IdentityProvidersListRequest{
				Filter: new("this.metadata.name == 'test-oidc'"),
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(listResp.Size).To(Equal(int32(1)))
			Expect(listResp.Items).To(HaveLen(1))
			Expect(listResp.Items[0].Metadata.Name).To(Equal("test-oidc"))
		})

		It("Gets an identity provider by ID", func() {
			// Create an identity provider:
			createReq := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			createResp, err := server.Create(ctx, createReq)
			Expect(err).ToNot(HaveOccurred())

			// Get the identity provider:
			getResp, err := server.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{
				Id: createResp.Object.Id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResp.Object.Id).To(Equal(createResp.Object.Id))
			Expect(getResp.Object.Metadata.Name).To(Equal("test-oidc"))
		})

		It("Deletes an identity provider", func() {
			// Create an identity provider:
			createReq := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			createResp, err := server.Create(ctx, createReq)
			Expect(err).ToNot(HaveOccurred())

			// Delete the identity provider:
			deleteResponse, err := server.Delete(ctx, privatev1.IdentityProvidersDeleteRequest_builder{
				Id: createResp.Object.Id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(createResp.Object.Id))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Updates an identity provider", func() {
			// Create an identity provider:
			createReq := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			createResp, err := server.Create(ctx, createReq)
			Expect(err).ToNot(HaveOccurred())

			// Update the identity provider:
			updateReq := privatev1.IdentityProvidersUpdateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Id: createResp.Object.Id,
					Spec: privatev1.IdentityProviderSpec_builder{
						Title: "Updated OIDC Title",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"spec.title",
					},
				},
			}.Build()
			updateResp, err := server.Update(ctx, updateReq)
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResp.Object.Spec.Title).To(Equal("Updated OIDC Title"))
		})

		It("Creates an identity provider without a name when interceptor is not present", func() {
			// Name validation is enforced by the protovalidate interceptor, not the server handler.
			// In unit tests (no interceptor), creating with an empty name succeeds.
			_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects update of the name of an identity provider", func() {
			createResponse, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			id := object.GetId()
			updateResponse, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: "new-name",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"metadata.name",
					},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(updateResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"field 'metadata.name' is immutable",
			))
		})

		It("Rejects update of the tenant of an identity provider", func() {
			createResponse, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://example.com/auth",
							TokenUrl:         "https://example.com/token",
							ClientId:         "client-id",
							Issuer:           "https://example.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			id := object.GetId()
			updateResponse, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Tenant: "other-tenant",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"metadata.tenant",
					},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(updateResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"field 'metadata.tenant' is immutable",
			))
		})

		It("Creates an OIDC identity provider", func() {
			// Create request:
			request := privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc: privatev1.OidcConfig_builder{
							AuthorizationUrl: "https://accounts.google.com/o/oauth2/v2/auth",
							TokenUrl:         "https://oauth2.googleapis.com/token",
							ClientId:         "my-client-id",
							Issuer:           "https://accounts.google.com",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()

			// Create identity provider:
			response, err := server.Create(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(response.Object).ToNot(BeNil())
			Expect(response.Object.Id).ToNot(BeEmpty())
			Expect(response.Object.Metadata.Name).To(Equal("test-oidc"))
			Expect(response.Object.Spec.GetOidc()).ToNot(BeNil())
			Expect(response.Object.Spec.GetOidc().Issuer).To(Equal("https://accounts.google.com"))
		})

		Describe("Tenant Validation", func() {
			It("Allows creation when no tenant is specified and the default tenant is system", func() {
				// Build a server with a tenancy mock that returns SystemTenant as default,
				// simulating an admin creating a platform-scoped identity provider.
				localTenancy := auth.NewMockTenancyLogic(ctrl)
				localTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(auth.AllTenants, nil).
					AnyTimes()
				localTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(auth.SystemTenant, nil).
					AnyTimes()
				localTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(auth.TotalVisibility(), nil).
					AnyTimes()
				localServer, err := NewPrivateIdentityProvidersServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(localTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				// Use a dedicated transaction to verify the write is rolled back
				createTx, err := tm.Begin(context.Background())
				Expect(err).ToNot(HaveOccurred())
				createCtx := database.TxIntoContext(context.Background(), createTx)

				response, err := localServer.Create(createCtx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-oidc",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))

				// End the transaction and verify the successful create is committed.
				err = createTx.End(createCtx)
				Expect(err).ToNot(HaveOccurred())

				// Verify the identity provider was persisted.
				verifyTx, err := tm.Begin(context.Background())
				Expect(err).ToNot(HaveOccurred())
				verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
				DeferCleanup(func() {
					_ = verifyTx.End(verifyCtx)
				})

				listResp, err := localServer.List(verifyCtx, privatev1.IdentityProvidersListRequest_builder{
					Filter: new("this.metadata.name == 'test-oidc'"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listResp.GetItems()).To(HaveLen(1))
				Expect(listResp.GetItems()[0].GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			})

			It("Rejects creation when tenant is explicitly set to 'shared'", func() {
				request := privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "shared",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build()

				_, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(ContainSubstring("cannot be placed in the 'shared' tenant"))
			})

			It("Allows creation when tenant is explicitly set to 'system'", func() {
				request := privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "system",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build()

				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			})
		})
	})

	Describe("Client secret secret reference", func() {
		var (
			server     *PrivateIdentityProvidersServer
			secretsDao *dao.GenericDAO[*privatev1.Secret]
		)

		BeforeEach(func() {
			var err error
			server, err = NewPrivateIdentityProvidersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:   "my-secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_VALUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "my-secret-name",
					Tenant: testTenant,
				}.Build(),
				Data: map[string][]byte{"value": []byte("resolved-secret")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Secret that resolves by id/name but has the wrong semantic type.
			_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:   "valueless-secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "valueless-secret-name",
					Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		createIdp := func(oidc *privatev1.OidcConfig) (*privatev1.IdentityProvidersCreateResponse, error) {
			return server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc:    oidc,
					}.Build(),
				}.Build(),
			}.Build())
		}

		It("Creates an identity provider with client_secret_secret reference by id", func() {
			response, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "my-secret-id",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			ref := response.GetObject().GetSpec().GetOidc().GetClientSecretSecret()
			Expect(ref).ToNot(BeNil())
			Expect(ref.GetId()).To(Equal("my-secret-id"))
			Expect(ref.GetName()).To(Equal("my-secret-name"))
		})

		It("Creates an identity provider with client_secret_secret reference by name", func() {
			response, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Name: "my-secret-name",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			ref := response.GetObject().GetSpec().GetOidc().GetClientSecretSecret()
			Expect(ref.GetId()).To(Equal("my-secret-id"))
			Expect(ref.GetName()).To(Equal("my-secret-name"))
		})

		It("Rejects a shared client_secret_secret reference", func() {
			_, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:   "shared-client-secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_VALUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "shared-client-secret",
					Tenant: auth.SharedTenant,
				}.Build(),
				Data: map[string][]byte{"value": []byte("shared-value")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "shared-client-secret-id",
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("shared secrets cannot be used"))
		})

		It("Rejects create when client_secret_secret references a non-existent secret", func() {
			_, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "nonexistent-secret",
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("no secret"))
		})

		It("Rejects create when client_secret_secret is empty", func() {
			_, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl:   "https://example.com/auth",
				TokenUrl:           "https://example.com/token",
				ClientId:           "client-id",
				Issuer:             "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must specify id or name"))
		})

		It("Updates an identity provider with client_secret_secret reference", func() {
			createResponse, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.oidc.client_secret_secret")
			Expect(err).ToNot(HaveOccurred())

			updateResponse, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Oidc: privatev1.OidcConfig_builder{
							ClientSecretSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: updateMask,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			ref := updateResponse.GetObject().GetSpec().GetOidc().GetClientSecretSecret()
			Expect(ref.GetId()).To(Equal("my-secret-id"))
			Expect(ref.GetName()).To(Equal("my-secret-name"))
		})

		It("Rejects create when client_secret_secret references a secret with the wrong type", func() {
			_, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "valueless-secret-id",
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("expected"))
		})

		It("Rejects update when client_secret_secret references a secret with the wrong type", func() {
			createResponse, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.oidc.client_secret_secret")
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Oidc: privatev1.OidcConfig_builder{
							ClientSecretSecret: privatev1.SecretLocalReference_builder{
								Id: "valueless-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: updateMask,
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("expected"))
		})
	})

	Describe("Client secret secret Vault reference", func() {
		var (
			server    *PrivateIdentityProvidersServer
			mockStore *vault.MockSecretStore
		)

		BeforeEach(func() {
			var err error
			mockStore = vault.NewMockSecretStore(ctrl)
			server, err = NewPrivateIdentityProvidersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretStore(mockStore).
				Build()
			Expect(err).ToNot(HaveOccurred())

			secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Vault-backed secrets have no data in the database. Attachment validates the declared type
			// without fetching the secret value from Vault.
			_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:   "vault-secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_VALUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "vault-secret-name",
					Tenant: testTenant,
				}.Build(),
				Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		createIdp := func(oidc *privatev1.OidcConfig) (*privatev1.IdentityProvidersCreateResponse, error) {
			return server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
				Object: privatev1.IdentityProvider_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-oidc",
						Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.IdentityProviderSpec_builder{
						Title:   "Test OIDC",
						Enabled: true,
						Oidc:    oidc,
					}.Build(),
				}.Build(),
			}.Build())
		}

		It("validates the declared type without fetching data from Vault", func() {
			response, err := createIdp(privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-id",
				Issuer:           "https://example.com",
				ClientSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "vault-secret-id",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			ref := response.GetObject().GetSpec().GetOidc().GetClientSecretSecret()
			Expect(ref.GetId()).To(Equal("vault-secret-id"))
			Expect(ref.GetName()).To(Equal("vault-secret-name"))
		})

		Describe("Conditional client secret validation on Update", func() {
			var (
				server     *PrivateIdentityProvidersServer
				secretsDao *dao.GenericDAO[*privatev1.Secret]
				idpId      string
			)

			BeforeEach(func() {
				var err error
				server, err = NewPrivateIdentityProvidersServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				// Create a valid secret
				_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "valid-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_VALUE,
					Metadata: privatev1.Metadata_builder{
						Name:   "valid-secret",
						Tenant: testTenant,
					}.Build(),
					Data: map[string][]byte{"value": []byte("secret-value")},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create an identity provider
				createResp, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-idp",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test IDP",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
								ClientSecretSecret: privatev1.SecretLocalReference_builder{
									Id: "valid-secret-id",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				idpId = createResp.GetObject().GetId()
			})

			It("Does not validate client secret when updating only spec.title", func() {
				// Update only the title - should NOT trigger client secret validation
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Title: "Updated Title",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.title"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetSpec().GetTitle()).To(Equal("Updated Title"))
			})

			It("Validates client secret when updating spec.oidc.client_secret_secret", func() {
				// Update client_secret_secret - should trigger validation and reject non-existent secret
				_, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								ClientSecretSecret: privatev1.SecretLocalReference_builder{
									Id: "nonexistent-secret-id",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc.client_secret_secret"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("no secret"))
			})

			It("Validates client secret when updating spec.oidc", func() {
				// Update spec.oidc (broader path) - should trigger validation
				_, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								ClientSecretSecret: privatev1.SecretLocalReference_builder{
									Id: "nonexistent-secret-id",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("Validates client secret when updating spec", func() {
				// Update spec (top-level path) - should trigger validation
				_, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								ClientSecretSecret: privatev1.SecretLocalReference_builder{
									Id: "nonexistent-secret-id",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("Does not validate client secret when updating only status", func() {
				// Update only status - should NOT trigger client secret validation
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Status: privatev1.IdentityProviderStatus_builder{
							Phase:   privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
							Message: "Synced successfully",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.phase", "status.message"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
				Expect(updateResp.GetObject().GetStatus().GetMessage()).To(Equal("Synced successfully"))
			})

			It("Resets phase to UNKNOWN when updating spec fields", func() {
				// First set status to READY
				_, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Status: privatev1.IdentityProviderStatus_builder{
							Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.phase"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Update a spec field - should reset phase to UNKNOWN
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Title: "New Title",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.title"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetSpec().GetTitle()).To(Equal("New Title"))
				Expect(updateResp.GetObject().GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN))
			})

			It("Does not reset phase when updating only status fields", func() {
				// Set status to READY
				_, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Status: privatev1.IdentityProviderStatus_builder{
							Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.phase"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Update status.message - phase should remain READY
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Status: privatev1.IdentityProviderStatus_builder{
							Message: "Still ready",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.message"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
				Expect(updateResp.GetObject().GetStatus().GetMessage()).To(Equal("Still ready"))
			})

			It("Does not validate client secret when updating metadata during deletion", func() {
				// This simulates the deletion flow where the reconciler/finalizer updates
				// metadata.deletion_timestamp or metadata.finalizers. The client_secret_secret
				// should not be validated because metadata changes don't affect the IDP spec.

				// First, invalidate the secret by deleting it
				_, err := secretsDao.Delete().SetId("valid-secret-id").Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Now try to update metadata (simulating deletion timestamp being set)
				// This should succeed even though the client_secret_secret is now invalid
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Metadata: privatev1.Metadata_builder{
							Finalizers: []string{"osac.openshift.io/cleanup"},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"metadata.finalizers"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetMetadata().GetFinalizers()).To(Equal([]string{"osac.openshift.io/cleanup"}))
			})

			It("Validates client secret when actually changing it even if secret is invalid", func() {
				// Delete the valid secret first
				_, err := secretsDao.Delete().SetId("valid-secret-id").Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a new secret
				_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "new-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_VALUE,
					Metadata: privatev1.Metadata_builder{
						Name:   "new-secret",
						Tenant: testTenant,
					}.Build(),
					Data: map[string][]byte{"value": []byte("new-secret-value")},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Now try to change the client_secret_secret - this SHOULD validate
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: idpId,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								ClientSecretSecret: privatev1.SecretLocalReference_builder{
									Id: "new-secret-id",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc.client_secret_secret"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetSpec().GetOidc().GetClientSecretSecret().GetId()).To(Equal("new-secret-id"))
				Expect(updateResp.GetObject().GetSpec().GetOidc().GetClientSecretSecret().GetName()).To(Equal("new-secret"))
			})
		})

		Describe("OIDC URL validation", func() {
			var server *PrivateIdentityProvidersServer

			BeforeEach(func() {
				var err error
				server, err = NewPrivateIdentityProvidersServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
			})

			It("Rejects create with missing authorization_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.authorization_url is required"))
			})

			It("Rejects create with missing token_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.token_url is required"))
			})

			It("Rejects create with missing issuer", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.issuer is required"))
			})

			It("Rejects create with invalid authorization_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "not-a-valid-url",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.authorization_url must be an absolute URL"))
			})

			It("Rejects create with HTTP (non-HTTPS) authorization_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "http://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.authorization_url must use HTTPS"))
			})

			It("Rejects create with HTTP (non-HTTPS) token_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "http://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.token_url must use HTTPS"))
			})

			It("Rejects create with HTTP (non-HTTPS) issuer", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "http://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.issuer must use HTTPS"))
			})

			It("Rejects create with relative authorization_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.authorization_url must be an absolute URL"))
			})

			It("Accepts create with acr_values authorization query parameters", func() {
				response, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc-query",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth?acr_values=mfa%20loa2",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetOidc().GetAuthorizationUrl()).To(
					Equal("https://example.com/auth?acr_values=mfa%20loa2"))
			})

			It("Rejects query components on the issuer URL", func() {
				err := validateOidcUrls(privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth?acr_values=mfa",
					TokenUrl:         "https://example.com/token",
					Issuer:           "https://example.com?tenant_hint=engineering",
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(
					"spec.oidc.issuer must not contain a query component"))
			})

			It("Rejects fragments, including an empty fragment", func() {
				for _, authorizationURL := range []string{
					"https://example.com/auth#section",
					"https://example.com/auth?acr_values=mfa#",
				} {
					err := validateOidcUrl(authorizationURL, "spec.oidc.authorization_url", true, true)
					Expect(err).To(HaveOccurred(), authorizationURL)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must not contain a fragment"))
				}
			})

			It("Rejects authorization query parameters other than acr_values", func() {
				for _, parameter := range []string{
					"client_id",
					"redirect_uri",
					"response_type",
					"scope",
					"state",
					"login_hint",
					"tenant_hint",
					"ui_locales",
					"%63lient_id",
				} {
					authorizationURL := "https://example.com/auth?" + parameter + "=custom"
					err := validateOidcUrl(authorizationURL, "spec.oidc.authorization_url", true, true)
					Expect(err).To(HaveOccurred(), parameter)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("is not allowed"))
				}
			})

			It("Rejects malformed query encoding and repeated acr_values parameters", func() {
				for _, authorizationURL := range []string{
					"https://example.com/auth?acr_values=%ZZ",
					"https://example.com/auth?acr_values=mfa&acr_values=loa2",
				} {
					err := validateOidcUrl(authorizationURL, "spec.oidc.authorization_url", true, true)
					Expect(err).To(HaveOccurred(), authorizationURL)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				}
			})

			It("Validates OIDC URLs on updates without an update mask", func() {
				createResp, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc-nil-mask",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth?acr_values=mfa",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// A nil mask is a full-object replacement in the generic server, so the
				// URLs it carries must be validated instead of skipping the mask walk.
				updateWithoutMask := func(authorizationURL string) (*privatev1.IdentityProvidersUpdateResponse, error) {
					return server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
						Object: privatev1.IdentityProvider_builder{
							Id: createResp.GetObject().GetId(),
							Metadata: privatev1.Metadata_builder{
								Name:   "test-oidc-nil-mask",
								Tenant: "my-tenant",
							}.Build(),
							Spec: privatev1.IdentityProviderSpec_builder{
								Title:   "Test OIDC",
								Enabled: true,
								Oidc: privatev1.OidcConfig_builder{
									AuthorizationUrl: authorizationURL,
									TokenUrl:         "https://example.com/token",
									ClientId:         "client-id",
									Issuer:           "https://example.com",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build())
				}

				_, err = updateWithoutMask("https://example.com/auth?tenant_hint=engineering")
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("is not allowed"))

				updateResp, err := updateWithoutMask("https://example.com/auth?acr_values=loa2")
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetSpec().GetOidc().GetAuthorizationUrl()).To(
					Equal("https://example.com/auth?acr_values=loa2"))
				// A full replacement may change the spec, so the phase resets to UNKNOWN
				// like any other spec update and the provider is reconciled again.
				Expect(updateResp.GetObject().GetStatus().GetPhase()).To(
					Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN))
			})

			It("Accepts create with valid optional user_info_url", func() {
				response, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
								UserInfoUrl:      new("https://example.com/userinfo"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.Object.Spec.GetOidc().GetUserInfoUrl()).To(Equal("https://example.com/userinfo"))
			})

			It("Rejects create with invalid optional user_info_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
								UserInfoUrl:      new("http://example.com/userinfo"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.user_info_url must use HTTPS"))
			})

			It("Rejects create with invalid optional jwks_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
								JwksUrl:          new("http://example.com/jwks"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.jwks_url must use HTTPS"))
			})

			It("Rejects create with invalid optional logout_url", func() {
				_, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
								LogoutUrl:        new("http://example.com/logout"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.logout_url must use HTTPS"))
			})

			It("Validates URLs when updating authorization_url", func() {
				// Create a valid IDP first
				createResp, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Try to update to an invalid URL
				_, err = server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: createResp.Object.Id,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "http://insecure.com/auth",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc.authorization_url"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.oidc.authorization_url must use HTTPS"))

				// A valid URL with query parameters is accepted by the same masked update path.
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: createResp.Object.Id,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth?acr_values=mfa",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc.authorization_url"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.GetObject().GetSpec().GetOidc().GetAuthorizationUrl()).To(
					Equal("https://example.com/auth?acr_values=mfa"))
			})

			It("Accepts valid single-URL update without requiring other fields", func() {
				// Create an IDP with valid URLs
				createResp, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Update only token_url - should succeed without validating other required fields
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: createResp.Object.Id,
						Spec: privatev1.IdentityProviderSpec_builder{
							Oidc: privatev1.OidcConfig_builder{
								TokenUrl: "https://newdomain.example.com/token",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.oidc.token_url"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.Object.Spec.GetOidc().TokenUrl).To(Equal("https://newdomain.example.com/token"))
			})

			It("Does not validate URLs when updating unrelated fields", func() {
				// Create an IDP with valid URLs
				createResp, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Test OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://example.com/auth",
								TokenUrl:         "https://example.com/token",
								ClientId:         "client-id",
								Issuer:           "https://example.com",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Update only the title - should succeed without URL validation
				updateResp, err := server.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Id: createResp.Object.Id,
						Spec: privatev1.IdentityProviderSpec_builder{
							Title: "Updated Title",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.title"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResp.Object.Spec.Title).To(Equal("Updated Title"))
			})

			It("Accepts create with all valid URLs", func() {
				response, err := server.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
					Object: privatev1.IdentityProvider_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-oidc-complete",
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.IdentityProviderSpec_builder{
							Title:   "Complete OIDC",
							Enabled: true,
							Oidc: privatev1.OidcConfig_builder{
								AuthorizationUrl: "https://accounts.example.com/o/oauth2/v2/auth",
								TokenUrl:         "https://oauth2.example.com/token",
								ClientId:         "client-id-123",
								Issuer:           "https://accounts.example.com",
								UserInfoUrl:      new("https://openidconnect.example.com/v1/userinfo"),
								JwksUrl:          new("https://www.example.com/oauth2/v3/certs"),
								LogoutUrl:        new("https://accounts.example.com/logout"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.Object).ToNot(BeNil())
				oidc := response.Object.Spec.GetOidc()
				Expect(oidc.AuthorizationUrl).To(Equal("https://accounts.example.com/o/oauth2/v2/auth"))
				Expect(oidc.TokenUrl).To(Equal("https://oauth2.example.com/token"))
				Expect(oidc.Issuer).To(Equal("https://accounts.example.com"))
				Expect(oidc.GetUserInfoUrl()).To(Equal("https://openidconnect.example.com/v1/userinfo"))
				Expect(oidc.GetJwksUrl()).To(Equal("https://www.example.com/oauth2/v3/certs"))
				Expect(oidc.GetLogoutUrl()).To(Equal("https://accounts.example.com/logout"))
			})
		})
	})
})
