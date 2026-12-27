/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package identityprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/types/known/timestamppb"

	"google.golang.org/grpc"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// mockIdentityProvidersClient is a minimal mock for testing the gRPC client path
type mockIdentityProvidersClient struct {
	getFunc func(ctx context.Context, req *privatev1.IdentityProvidersGetRequest) (*privatev1.IdentityProvidersGetResponse, error)
}

func (m *mockIdentityProvidersClient) Get(ctx context.Context, req *privatev1.IdentityProvidersGetRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersGetResponse, error) {
	return m.getFunc(ctx, req)
}

func (m *mockIdentityProvidersClient) Create(ctx context.Context, req *privatev1.IdentityProvidersCreateRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersCreateResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) List(ctx context.Context, req *privatev1.IdentityProvidersListRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersListResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) Update(ctx context.Context, req *privatev1.IdentityProvidersUpdateRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersUpdateResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) Delete(ctx context.Context, req *privatev1.IdentityProvidersDeleteRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersDeleteResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) Signal(ctx context.Context, req *privatev1.IdentityProvidersSignalRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersSignalResponse, error) {
	return nil, nil
}

// mockSecretsClient is a minimal mock for testing secret-reference resolution.
type mockSecretsClient struct {
	getFunc func(ctx context.Context, req *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error)
}

func (m *mockSecretsClient) Get(ctx context.Context, req *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	return m.getFunc(ctx, req)
}

func (m *mockSecretsClient) List(ctx context.Context, req *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
	return nil, nil
}

func (m *mockSecretsClient) Create(ctx context.Context, req *privatev1.SecretsCreateRequest, _ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
	return nil, nil
}

func (m *mockSecretsClient) Update(ctx context.Context, req *privatev1.SecretsUpdateRequest, _ ...grpc.CallOption) (*privatev1.SecretsUpdateResponse, error) {
	return nil, nil
}

func (m *mockSecretsClient) Delete(ctx context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
	return nil, nil
}

func (m *mockSecretsClient) Signal(ctx context.Context, req *privatev1.SecretsSignalRequest, _ ...grpc.CallOption) (*privatev1.SecretsSignalResponse, error) {
	return nil, nil
}

var _ = Describe("Finalizer Management", func() {
	It("should add finalizer on first call", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		added := task.addFinalizer()
		Expect(added).To(BeTrue())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
	})

	It("should not add finalizer if already present", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		added := task.addFinalizer()
		Expect(added).To(BeFalse())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should return immediately after adding finalizer", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   "test-idp",
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.update(context.Background())
		Expect(err).ToNot(HaveOccurred())

		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(identityProvider.HasStatus()).To(BeFalse())
	})

	It("should initialize metadata when adding finalizer if not present", func() {
		identityProvider := privatev1.IdentityProvider_builder{}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		added := task.addFinalizer()
		Expect(added).To(BeTrue())
		Expect(identityProvider.HasMetadata()).To(BeTrue())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
	})
})

var _ = Describe("Default Values", func() {
	It("should set default status if missing", func() {
		identityProvider := privatev1.IdentityProvider_builder{}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.setDefaults()
		Expect(identityProvider.HasStatus()).To(BeTrue())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN))
	})

	It("should set default phase if unspecified", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Status: privatev1.IdentityProviderStatus_builder{}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.setDefaults()
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN))
	})

	It("should not override existing phase", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.setDefaults()
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})
})

var _ = Describe("Tenant Validation", func() {
	It("should succeed when tenant is set to a valid tenant", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "my-org",
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("must have a tenant assigned"))
	})

	It("should fail when metadata is missing", func() {
		identityProvider := privatev1.IdentityProvider_builder{}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("must have a tenant assigned"))
	})

	It("should fail when tenant is 'shared'", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "shared",
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cannot belong to 'shared' tenant"))
	})
})

var _ = Describe("Provider Type Detection", func() {
	It("should return oidc for OIDC config", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Spec: privatev1.IdentityProviderSpec_builder{
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		providerType := task.determineProviderTypeFromIdp(identityProvider)
		Expect(providerType).To(Equal("oidc"))
	})

	It("should return empty string when no config is set", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Spec: privatev1.IdentityProviderSpec_builder{}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		providerType := task.determineProviderTypeFromIdp(identityProvider)
		Expect(providerType).To(BeEmpty())
	})
})

var _ = Describe("Config Building", func() {
	It("should build OIDC config correctly", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Spec: privatev1.IdentityProviderSpec_builder{
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		config := task.buildConfigFromIdp(identityProvider, "secret-456")
		Expect(config).To(HaveKeyWithValue("authorizationUrl", "https://example.com/auth"))
		Expect(config).To(HaveKeyWithValue("forwardParameters", ","))
		Expect(config).To(HaveKeyWithValue("tokenUrl", "https://example.com/token"))
		Expect(config).To(HaveKeyWithValue("clientId", "client-123"))
		Expect(config).To(HaveKeyWithValue("clientSecret", "secret-456"))
		Expect(config).To(HaveKeyWithValue("issuer", "https://example.com"))
	})

	It("disables request parameter forwarding when building OIDC config", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Spec: privatev1.IdentityProviderSpec_builder{
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth?acr_values=urn%3Aexample%3Amfa",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		config := (&task{identityProvider: identityProvider}).buildConfigFromIdp(identityProvider, "secret-456")
		Expect(config).To(HaveKeyWithValue("authorizationUrl", "https://example.com/auth?acr_values=urn%3Aexample%3Amfa"))
		Expect(config).To(HaveKeyWithValue("forwardParameters", ","))
	})

	It("should return empty config when no provider is configured", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Spec: privatev1.IdentityProviderSpec_builder{}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		config := task.buildConfigFromIdp(identityProvider, "")
		Expect(config).To(BeEmpty())
	})
})

var _ = Describe("IDP Sync", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *idp.MockClientInterface
		reconciler *function
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = idp.NewMockClientInterface(ctrl)

		reconciler = &function{
			logger:    logger,
			idpClient: mockClient,
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should sync identity provider with OIDC config", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-456",
			Metadata: privatev1.Metadata_builder{
				Name:       "google-sso",
				Tenant:     "tenant-2",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Google SSO",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://accounts.google.com/o/oauth2/auth",
					TokenUrl:         "https://oauth2.googleapis.com/token",
					ClientId:         "client-123",
					Issuer:           "https://accounts.google.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(tenantName).To(Equal("tenant-2"))
				Expect(idpProvider.Alias).To(Equal("tenant-2-google-sso"))
				Expect(idpProvider.DisplayName).To(Equal("Google SSO"))
				Expect(idpProvider.Type).To(Equal("oidc"))
				Expect(idpProvider.Enabled).To(BeTrue())
				Expect(idpProvider.Config).To(HaveKeyWithValue("issuer", "https://accounts.google.com"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("should fetch the full object via identityProvidersClient", func() {
		// This test verifies the full-object fetch path in syncToIDP
		// when identityProvidersClient is set (real controller scenario)

		// Create an event object simulating a watch event.
		identityProviderEvent := privatev1.IdentityProvider_builder{
			Id: "idp-789",
			Metadata: privatev1.Metadata_builder{
				Name:       "oidc-provider",
				Tenant:     "tenant-3",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "OIDC Provider",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://auth.example.com/authorize",
					TokenUrl:         "https://auth.example.com/token",
					ClientId:         "client-xyz",
					Issuer:           "https://auth.example.com",
				}.Build(),
			}.Build(),
		}.Build()

		// Create the full object returned by Get.
		fullIdentityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-789",
			Metadata: privatev1.Metadata_builder{
				Name:       "oidc-provider",
				Tenant:     "tenant-3",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Fetched OIDC Provider",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://auth.example.com/authorize",
					TokenUrl:         "https://auth.example.com/token",
					ClientId:         "client-xyz",
					Issuer:           "https://auth.example.com",
				}.Build(),
			}.Build(),
		}.Build()

		// Mock the gRPC client Get call
		getCalls := 0
		mockGrpcClient := &mockIdentityProvidersClient{
			getFunc: func(ctx context.Context, req *privatev1.IdentityProvidersGetRequest) (*privatev1.IdentityProvidersGetResponse, error) {
				getCalls++
				Expect(req.GetId()).To(Equal("idp-789"))
				return privatev1.IdentityProvidersGetResponse_builder{
					Object: fullIdentityProvider,
				}.Build(), nil
			},
		}

		reconciler := &function{
			logger:                  logger,
			identityProvidersClient: mockGrpcClient,
			idpClient:               mockClient,
		}

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				// Verify the full object was used.
				Expect(tenantName).To(Equal("tenant-3"))
				Expect(idpProvider.DisplayName).To(Equal("Fetched OIDC Provider"))
				Expect(idpProvider.Config).To(HaveKeyWithValue("clientSecret", ""))
				Expect(idpProvider.Config).To(HaveKeyWithValue("clientAuthMethod", "client_secret_post"))
				Expect(idpProvider.Config).To(HaveKeyWithValue("authorizationUrl", "https://auth.example.com/authorize"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProviderEvent,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(getCalls).To(Equal(1))
		Expect(identityProviderEvent.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("should use tenant-prefixed alias", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "test-idp",
				Tenant:     "my-tenant",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Test IDP",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(tenantName).To(Equal("my-tenant"))
				Expect(idpProvider.Alias).To(Equal("my-tenant-test-idp"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should set ERROR state on IDP creation failure", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "test-oidc",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title: "Test OIDC",
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, fmt.Errorf("IDP connection timeout")).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("Identity provider creation in IDP failed"))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("IDP connection timeout"))
	})

	It("should not return error on IDP failure", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "test-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, fmt.Errorf("identity provider already exists")).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should sync disabled identity provider", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "disabled-oidc",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Disabled OIDC",
				Enabled: false,
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(tenantName).To(Equal("tenant-1"))
				Expect(idpProvider.Enabled).To(BeFalse())
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})
})

var _ = Describe("Client secret secret resolution", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *idp.MockClientInterface
		reconciler *function
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = idp.NewMockClientInterface(ctrl)
		reconciler = &function{
			logger:    logger,
			idpClient: mockClient,
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("resolves client_secret_secret via the Secrets API", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-secret-ref",
			Metadata: privatev1.Metadata_builder{
				Name:       "oidc-provider",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "OIDC Provider",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://auth.example.com/authorize",
					TokenUrl:         "https://auth.example.com/token",
					ClientId:         "client-xyz",
					Issuer:           "https://auth.example.com",
					ClientSecretSecret: privatev1.SecretLocalReference_builder{
						Id:   "my-secret-id",
						Name: "my-secret-name",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()

		reconciler.secretsClient = &mockSecretsClient{
			getFunc: func(ctx context.Context, req *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error) {
				Expect(req.GetId()).To(Equal("my-secret-id"))
				return privatev1.SecretsGetResponse_builder{
					Object: privatev1.Secret_builder{
						Id: "my-secret-id",
						Data: map[string][]byte{
							"value": []byte("resolved-from-vault"),
						},
					}.Build(),
				}.Build(), nil
			},
		}

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(idpProvider.Config).To(HaveKeyWithValue("clientSecret", "resolved-from-vault"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("sets ERROR phase when the referenced secret is missing data[\"value\"]", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-bad-secret",
			Metadata: privatev1.Metadata_builder{
				Name:       "oidc-provider",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "OIDC Provider",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://auth.example.com/authorize",
					TokenUrl:         "https://auth.example.com/token",
					ClientId:         "client-xyz",
					Issuer:           "https://auth.example.com",
					ClientSecretSecret: privatev1.SecretLocalReference_builder{
						Id: "my-secret-id",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()

		reconciler.secretsClient = &mockSecretsClient{
			getFunc: func(ctx context.Context, req *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error) {
				return privatev1.SecretsGetResponse_builder{
					Object: privatev1.Secret_builder{
						Id: "my-secret-id",
						Data: map[string][]byte{
							"other": []byte("not-the-value"),
						},
					}.Build(),
				}.Build(), nil
			},
		}

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		// A resolution failure is surfaced via an ERROR status (consistent with the IDP creation
		// error path) rather than a returned error, so the status is persisted by the caller.
		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).
			To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring(`missing data["value"]`))
	})

	It("sets ERROR phase when the Secrets API fetch fails", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-fetch-error",
			Metadata: privatev1.Metadata_builder{
				Name:       "oidc-provider",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "OIDC Provider",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://auth.example.com/authorize",
					TokenUrl:         "https://auth.example.com/token",
					ClientId:         "client-xyz",
					Issuer:           "https://auth.example.com",
					ClientSecretSecret: privatev1.SecretLocalReference_builder{
						Id: "my-secret-id",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()

		reconciler.secretsClient = &mockSecretsClient{
			getFunc: func(ctx context.Context, req *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error) {
				return nil, errors.New("secrets API unavailable")
			},
		}

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).
			To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("secrets API unavailable"))
	})
})

var _ = Describe("Skip Reconciliation", func() {
	It("should sync UNKNOWN identity providers to IDP via CreateIdentityProvider", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}

		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-unknown-sync",
			Metadata: privatev1.Metadata_builder{
				Name:       "test-oidc",
				Tenant:     "my-org",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Updated OIDC",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "my-org", gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(idpProvider.Alias).To(Equal("my-org-test-oidc"))
				Expect(idpProvider.DisplayName).To(Equal("Updated OIDC"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("should skip reconciliation for READY identity providers with no spec change", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}

		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "stable-idp",
				Tenant:     "my-org",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			}.Build(),
		}.Build()

		// No Keycloak methods should be invoked for a READY IDP.
		// gomock will fail the test if any unexpected call is made on mockClient.

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("should skip reconciliation for error state identity providers", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant:     "my-org",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase:   privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR,
				Message: "Previous sync failed",
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		err := task.update(context.Background())
		Expect(err).ToNot(HaveOccurred())
	})
})

var _ = Describe("Deletion", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *idp.MockClientInterface
		reconciler *function
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = idp.NewMockClientInterface(ctrl)

		reconciler = &function{
			logger:    logger,
			idpClient: mockClient,
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should skip Keycloak delete when ownership check returns 404 (not in this tenant's org)", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-foreign-delete",
			Metadata: privatev1.Metadata_builder{
				Name:              "test-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()

		// Ownership check: IdP not linked to this tenant's org
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(nil, &apiclient.APIError{
				StatusCode: 404,
				Body:       "Identity provider not found",
			}).
			Times(1)

		// DeleteIdentityProvider must NOT be called — the IdP doesn't belong to this tenant
		// (gomock will fail if DeleteIdentityProvider is invoked)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("should attempt Keycloak deletion for UNKNOWN phase identity providers", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-unknown-delete",
			Metadata: privatev1.Metadata_builder{
				Name:              "test-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()

		// Ownership check: IdP is linked to this tenant's org
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-test-idp"}, nil).
			Times(1)

		// Even for UNKNOWN phase, deletion should attempt Keycloak cleanup.
		// 404 is expected if the IdP was never synced.
		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(&apiclient.APIError{
				StatusCode: 404,
				Body:       "Identity provider not found",
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("should attempt Keycloak deletion for ERROR phase identity providers", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-error-delete",
			Metadata: privatev1.Metadata_builder{
				Name:              "error-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR,
			}.Build(),
		}.Build()

		// Ownership check: IdP is linked to this tenant's org
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-error-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-error-idp"}, nil).
			Times(1)

		// ERROR phase may have a partially-created IdP in Keycloak; deletion should
		// attempt cleanup. 404 is handled gracefully.
		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-error-idp").
			Return(&apiclient.APIError{
				StatusCode: 404,
				Body:       "Identity provider not found",
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("should delete from IDP and remove finalizer when deleting READY identity provider", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-123",
			Metadata: privatev1.Metadata_builder{
				Name:              "test-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			}.Build(),
		}.Build()

		// Ownership check passes
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-test-idp"}, nil).
			Times(1)

		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(nil).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("should remove finalizer when IdP deletion returns 404 (already deleted)", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-404",
			Metadata: privatev1.Metadata_builder{
				Name:              "missing-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			}.Build(),
		}.Build()

		// Ownership check passes
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-missing-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-missing-idp"}, nil).
			Times(1)

		// Simulate 404 - IdP was already deleted at realm level
		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-missing-idp").
			Return(&apiclient.APIError{
				StatusCode: 404,
				Body:       "Identity provider not found",
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("should keep finalizer and return error on non-404 delete failure", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-error",
			Metadata: privatev1.Metadata_builder{
				Name:              "failing-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			}.Build(),
		}.Build()

		// Ownership check passes
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-failing-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-failing-idp"}, nil).
			Times(1)

		// Simulate transient error (500)
		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-failing-idp").
			Return(&apiclient.APIError{
				StatusCode: 500,
				Body:       "Internal server error",
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to delete identity provider from IDP"))
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
	})

	It("should remove finalizer when called", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.removeFinalizer()
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should handle removal when finalizer not present", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.removeFinalizer()
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(HaveLen(1))
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should handle removal when metadata is not present", func() {
		identityProvider := privatev1.IdentityProvider_builder{}.Build()

		task := &task{
			identityProvider: identityProvider,
		}

		task.removeFinalizer()
		Expect(identityProvider.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("409 Conflict Upsert", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *idp.MockClientInterface
		reconciler *function
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = idp.NewMockClientInterface(ctrl)

		reconciler = &function{
			logger:    logger,
			idpClient: mockClient,
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should handle 409 conflict as upsert during creation", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-conflict",
			Metadata: privatev1.Metadata_builder{
				Name:       "existing-oidc",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Existing OIDC",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		// Create returns 409 - IdP already exists in Keycloak
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &apiclient.APIError{
				StatusCode: 409,
				Body:       "Identity provider already exists",
			}).
			Times(1)

		// Ownership check: GetIdentityProvider succeeds (IdP belongs to this tenant)
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-existing-oidc").
			Return(&idp.IdentityProvider{Alias: "tenant-1-existing-oidc"}, nil).
			Times(1)

		// Fallback to update
		mockClient.EXPECT().
			UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			DoAndReturn(func(ctx context.Context, tenantName string, idpProvider *idp.IdentityProvider) (*idp.IdentityProvider, error) {
				Expect(idpProvider.Alias).To(Equal("tenant-1-existing-oidc"))
				Expect(idpProvider.DisplayName).To(Equal("Existing OIDC"))
				return idpProvider, nil
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("synced successfully"))
	})

	It("should set ERROR phase on 409 when IdP belongs to a different tenant (alias collision)", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-collision",
			Metadata: privatev1.Metadata_builder{
				Name:       "corp-sso",
				Tenant:     "acme",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Corp SSO",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		// Create returns 409 — alias "acme-corp-sso" already taken by tenant "acme-corp"
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "acme", gomock.Any()).
			Return(nil, &apiclient.APIError{
				StatusCode: 409,
				Body:       "Identity provider already exists",
			}).
			Times(1)

		// Ownership check: GetIdentityProvider returns 404 — IdP is NOT linked to this tenant's org
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "acme", "acme-corp-sso").
			Return(nil, fmt.Errorf("failed to get identity provider: %w", &apiclient.APIError{
				StatusCode: 404,
				Body:       "Identity provider not found",
			})).
			Times(1)

		// UpdateIdentityProvider must NOT be called — the IdP belongs to another tenant
		// (gomock will fail the test if UpdateIdentityProvider is invoked)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("Alias collision"))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("different tenant"))
	})

	It("Sets the ERROR phase when the upsert update has a configuration error", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-conflict-fail",
			Metadata: privatev1.Metadata_builder{
				Name:       "fail-oidc",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title: "Fail OIDC",
				Oidc: privatev1.OidcConfig_builder{
					Issuer: "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		// Create returns 409
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &apiclient.APIError{
				StatusCode: 409,
				Body:       "Identity provider already exists",
			}).
			Times(1)

		// Ownership check passes
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-fail-oidc").
			Return(&idp.IdentityProvider{Alias: "tenant-1-fail-oidc"}, nil).
			Times(1)

		// Update also fails
		mockClient.EXPECT().
			UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &apiclient.APIError{StatusCode: http.StatusBadRequest}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR))
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("update in IDP failed"))
	})

	It("Retries a temporary groups mapper failure without waiting for another spec change", func() {
		// The provider is already linked to its tenant and has a pending spec update.
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-retry",
			Metadata: privatev1.Metadata_builder{
				Name:       "corp-oidc",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Oidc: privatev1.OidcConfig_builder{Issuer: "https://example.com"}.Build(),
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()
		provider := &idp.IdentityProvider{Alias: "tenant-1-corp-oidc"}
		reconciler.identityProvidersClient = &mockIdentityProvidersClient{
			getFunc: func(
				_ context.Context, _ *privatev1.IdentityProvidersGetRequest,
			) (response *privatev1.IdentityProvidersGetResponse, err error) {
				response = privatev1.IdentityProvidersGetResponse_builder{Object: identityProvider}.Build()
				return
			},
		}
		reconciler.maskCalculator = masks.NewCalculator().Build()

		// Both attempts find the same provider. Only the first mapper update fails.
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &apiclient.APIError{StatusCode: http.StatusConflict}).Times(2)
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
			Return(provider, nil).Times(2)
		gomock.InOrder(
			mockClient.EXPECT().
				UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(nil, fmt.Errorf("failed to update upstream groups mapper: %w",
					&apiclient.APIError{StatusCode: http.StatusServiceUnavailable})),
			mockClient.EXPECT().
				UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(provider, nil),
		)

		// A retry completes the pending update without the user editing the object again.
		err := reconciler.Run(ctx, identityProvider)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN),
		)
		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
	})
})
