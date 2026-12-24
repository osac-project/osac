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
	"google.golang.org/protobuf/proto"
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
	getFunc    func(ctx context.Context, req *privatev1.IdentityProvidersGetRequest) (*privatev1.IdentityProvidersGetResponse, error)
	updateFunc func(ctx context.Context, req *privatev1.IdentityProvidersUpdateRequest) (*privatev1.IdentityProvidersUpdateResponse, error)
}

func (m *mockIdentityProvidersClient) Get(ctx context.Context, req *privatev1.IdentityProvidersGetRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersGetResponse, error) {
	if m.getFunc != nil {
		return m.getFunc(ctx, req)
	}
	return nil, nil
}

func (m *mockIdentityProvidersClient) Create(ctx context.Context, req *privatev1.IdentityProvidersCreateRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersCreateResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) List(ctx context.Context, req *privatev1.IdentityProvidersListRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersListResponse, error) {
	return nil, nil
}

func (m *mockIdentityProvidersClient) Update(ctx context.Context, req *privatev1.IdentityProvidersUpdateRequest, _ ...grpc.CallOption) (*privatev1.IdentityProvidersUpdateResponse, error) {
	if m.updateFunc != nil {
		return m.updateFunc(ctx, req)
	}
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

func readyIdentityProvider(
	id string, spec *privatev1.IdentityProviderSpec, conditions ...*privatev1.IdentityProviderCondition,
) *privatev1.IdentityProvider {
	return privatev1.IdentityProvider_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:       "stable-idp",
			Tenant:     "my-org",
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Spec: spec,
		Status: privatev1.IdentityProviderStatus_builder{
			Phase:      privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			Conditions: conditions,
		}.Build(),
	}.Build()
}

func oidcIdentityProviderSpec(title string) *privatev1.IdentityProviderSpec {
	return privatev1.IdentityProviderSpec_builder{
		Title:   title,
		Enabled: true,
		Oidc: privatev1.OidcConfig_builder{
			AuthorizationUrl: "https://example.com/auth",
			TokenUrl:         "https://example.com/token",
			ClientId:         "client-123",
			Issuer:           "https://example.com",
		}.Build(),
	}.Build()
}

func conditionByType(
	identityProvider *privatev1.IdentityProvider, conditionType string,
) *privatev1.IdentityProviderCondition {
	for _, condition := range identityProvider.GetStatus().GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

func rollbackIdentityProvider(
	id, name string, spec *privatev1.IdentityProviderSpec, conditions ...*privatev1.IdentityProviderCondition,
) *privatev1.IdentityProvider {
	return privatev1.IdentityProvider_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:       name,
			Tenant:     "tenant-1",
			Finalizers: []string{finalizers.Controller},
			Version:    1,
		}.Build(),
		Spec: spec,
		Status: privatev1.IdentityProviderStatus_builder{
			Phase:      privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			Conditions: conditions,
		}.Build(),
	}.Build()
}

func pendingRollbackCondition() *privatev1.IdentityProviderCondition {
	return privatev1.IdentityProviderCondition_builder{
		Type:   organizationRollbackConditionType,
		Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason: "RollbackPending",
	}.Build()
}

type identityProviderPersistenceHarness struct {
	reconciler        *function
	current           *privatev1.IdentityProvider
	persisted         *privatev1.IdentityProvider
	fullObjectFetches int
}

func newIdentityProviderPersistenceHarness(
	reconciler *function, identityProvider *privatev1.IdentityProvider,
) *identityProviderPersistenceHarness {
	harness := &identityProviderPersistenceHarness{
		reconciler: reconciler,
		current:    identityProvider,
	}
	reconciler.identityProvidersClient = &mockIdentityProvidersClient{
		getFunc: func(
			_ context.Context, _ *privatev1.IdentityProvidersGetRequest,
		) (*privatev1.IdentityProvidersGetResponse, error) {
			harness.fullObjectFetches++
			return privatev1.IdentityProvidersGetResponse_builder{Object: harness.current}.Build(), nil
		},
		updateFunc: func(
			_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
		) (*privatev1.IdentityProvidersUpdateResponse, error) {
			object := proto.Clone(request.GetObject()).(*privatev1.IdentityProvider)
			object.GetMetadata().SetVersion(request.GetObject().GetMetadata().GetVersion() + 1)
			harness.persisted = object
			return privatev1.IdentityProvidersUpdateResponse_builder{Object: object}.Build(), nil
		},
	}
	reconciler.maskCalculator = masks.NewCalculator().Build()
	return harness
}

func (h *identityProviderPersistenceHarness) run() (*privatev1.IdentityProvider, error) {
	h.persisted = nil
	err := h.reconciler.Run(ctx, h.current)
	return h.persisted, err
}

func deletingIdentityProvider(
	id, name string, phase privatev1.IdentityProviderPhase,
	conditions ...*privatev1.IdentityProviderCondition,
) *privatev1.IdentityProvider {
	return privatev1.IdentityProvider_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:              name,
			Tenant:            "tenant-1",
			Finalizers:        []string{finalizers.Controller},
			DeletionTimestamp: timestamppb.New(time.Now()),
		}.Build(),
		Status: privatev1.IdentityProviderStatus_builder{
			Phase:      phase,
			Conditions: conditions,
		}.Build(),
	}.Build()
}

var _ = Describe("Domain routing conditions", func() {
	It("preserves the transition timestamp and skips identical updates", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Metadata: privatev1.Metadata_builder{
				Name:       "stable-idp",
				Tenant:     "my-org",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.IdentityProviderStatus_builder{}.Build(),
		}.Build()
		task := &task{identityProvider: identityProvider}
		task.setDefaults()

		transitionTime := timestamppb.New(time.Unix(0, 0))
		identityProvider.GetStatus().SetConditions([]*privatev1.IdentityProviderCondition{
			privatev1.IdentityProviderCondition_builder{
				Type:               domainRoutingConditionType,
				Status:             privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason:             "RoutingSyncFailed",
				Message:            "Organization domain routing update failed",
				LastTransitionTime: transitionTime,
			}.Build(),
		})

		task.setCondition(domainRoutingConditionType, false, "RoutingSyncFailed", "Organization domain routing update failed")
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetLastTransitionTime()).To(Equal(transitionTime))

		task.setCondition(domainRoutingConditionType, false, "RoutingSyncRetry", "Organization domain routing update failed")
		Expect(identityProvider.GetStatus().GetConditions()[0].GetReason()).To(Equal("RoutingSyncRetry"))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetLastTransitionTime()).To(Equal(transitionTime))

		task.setCondition(domainRoutingConditionType, true, "RoutingSynced", "Organization domain routing is current")
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)
		Expect(identityProvider.GetStatus().GetConditions()[0].GetLastTransitionTime()).ToNot(Equal(transitionTime))
	})
})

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

	It("invalidates routing before a full resync and restores it after success", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-routing-invalidation",
			Metadata: privatev1.Metadata_builder{
				Name:       "routing-invalidation-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: oidcIdentityProviderSpec("Routing Invalidation OIDC"),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
				Conditions: []*privatev1.IdentityProviderCondition{{
					Type:   domainRoutingConditionType,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}},
			}.Build(),
		}.Build()

		gomock.InOrder(
			mockClient.EXPECT().
				CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(nil, &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
				Times(1),
			mockClient.EXPECT().
				CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(&idp.IdentityProvider{Alias: "tenant-1-routing-invalidation-idp"}, nil).
				Times(1),
		)

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())

		routing := conditionByType(identityProvider, domainRoutingConditionType)
		Expect(routing).ToNot(BeNil())
		Expect(routing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(routing.GetReason()).To(Equal("RoutingSyncPending"))

		Expect(task.update(ctx)).To(Succeed())
		routing = conditionByType(identityProvider, domainRoutingConditionType)
		Expect(routing).ToNot(BeNil())
		Expect(routing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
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

	It("should skip reconciliation for READY identity providers after routing is synced", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}

		identityProvider := readyIdentityProvider("", nil, privatev1.IdentityProviderCondition_builder{
			Type:   domainRoutingConditionType,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build())

		// No Keycloak methods should be invoked once routing is current.
		// gomock will fail the test if any unexpected call is made on mockClient.

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY))
	})

	It("upgrades READY identity providers that have not synced domain routing", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}
		identityProvider := readyIdentityProvider("", nil)

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "my-org").
			Return(nil).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetType()).To(Equal(domainRoutingConditionType))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)

		// The second reconcile must be a no-op, proving the upgrade is idempotent.
		err = task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
	})

	It("reports a READY routing upgrade failure without rewriting the provider", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}
		identityProvider := readyIdentityProvider("", nil)
		routingErr := errors.New("organization routing unavailable")

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "my-org").
			Return(routingErr).
			Times(1)
		// Updating the realm provider is intentionally not expected.

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(err).To(MatchError(routingErr))
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
	})

	It("persists a failed routing condition through Run", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		identityProvider := readyIdentityProvider("idp-routing-run-failure", nil)

		var persisted *privatev1.IdentityProvider
		reconciler := &function{
			logger: logger,
			identityProvidersClient: &mockIdentityProvidersClient{
				updateFunc: func(
					_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
				) (*privatev1.IdentityProvidersUpdateResponse, error) {
					persisted = request.GetObject()
					return privatev1.IdentityProvidersUpdateResponse_builder{
						Object: persisted,
					}.Build(), nil
				},
			},
			idpClient:      mockClient,
			maskCalculator: masks.NewCalculator().Build(),
		}

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "my-org").
			Return(&apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
			Times(1)

		err := reconciler.Run(ctx, identityProvider)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(persisted).ToNot(BeNil())
		Expect(persisted.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(persisted.GetStatus().GetConditions()[0].GetType()).To(Equal(domainRoutingConditionType))
		Expect(persisted.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
		Expect(persisted.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
	})

	It("does not rewrite a ready provider after a temporary ownership check failure", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		identityProvider := readyIdentityProvider("idp-ownership-temporary", nil)

		var persisted *privatev1.IdentityProvider
		reconciler := &function{
			logger: logger,
			identityProvidersClient: &mockIdentityProvidersClient{
				updateFunc: func(
					_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
				) (*privatev1.IdentityProvidersUpdateResponse, error) {
					persisted = request.GetObject()
					return privatev1.IdentityProvidersUpdateResponse_builder{
						Object: persisted,
					}.Build(), nil
				},
			},
			idpClient:      mockClient,
			maskCalculator: masks.NewCalculator().Build(),
		}

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(nil, &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
			Times(1)
		// EnsureTenantDomainRouting, CreateIdentityProvider, and UpdateIdentityProvider
		// are intentionally not called.

		err := reconciler.Run(ctx, identityProvider)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(persisted).ToNot(BeNil())
		Expect(persisted.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(persisted.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
	})

	It("repairs a ready provider only after a confirmed not-found ownership check", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		identityProvider := readyIdentityProvider("idp-ownership-not-found", privatev1.IdentityProviderSpec_builder{
			Title:   "Stable OIDC",
			Enabled: true,
			Oidc: privatev1.OidcConfig_builder{
				AuthorizationUrl: "https://example.com/auth",
				TokenUrl:         "https://example.com/token",
				ClientId:         "client-123",
				Issuer:           "https://example.com",
			}.Build(),
		}.Build())

		reconciler := &function{
			logger: logger,
			identityProvidersClient: &mockIdentityProvidersClient{
				getFunc: func(
					_ context.Context, _ *privatev1.IdentityProvidersGetRequest,
				) (*privatev1.IdentityProvidersGetResponse, error) {
					return privatev1.IdentityProvidersGetResponse_builder{
						Object: identityProvider,
					}.Build(), nil
				},
				updateFunc: func(
					_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
				) (*privatev1.IdentityProvidersUpdateResponse, error) {
					return privatev1.IdentityProvidersUpdateResponse_builder{
						Object: request.GetObject(),
					}.Build(), nil
				},
			},
			idpClient:      mockClient,
			maskCalculator: masks.NewCalculator().Build(),
		}

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
			Times(1)
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "my-org", gomock.Any()).
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)
	})

	It("keeps a missing READY provider UNKNOWN until full sync succeeds", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := idp.NewMockClientInterface(ctrl)

		identityProvider := readyIdentityProvider(
			"idp-ownership-not-found-retry", oidcIdentityProviderSpec("Stable OIDC"),
		)

		reconciler := &function{
			logger:    logger,
			idpClient: mockClient,
		}

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
			Times(1)
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "my-org", gomock.Any()).
			Return(nil, &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN),
		)
		pendingRouting := conditionByType(identityProvider, domainRoutingConditionType)
		Expect(pendingRouting).ToNot(BeNil())
		Expect(pendingRouting.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(pendingRouting.GetReason()).To(Equal("RoutingSyncPending"))

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "my-org", gomock.Any()).
			Return(nil, &apiclient.APIError{StatusCode: http.StatusConflict}).
			Times(1)
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "my-org", "my-org-stable-idp").
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)
		mockClient.EXPECT().
			UpdateIdentityProvider(gomock.Any(), "my-org", gomock.Any()).
			Return(&idp.IdentityProvider{Alias: "my-org-stable-idp"}, nil).
			Times(1)

		err = task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)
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
			logger:                  logger,
			idpClient:               mockClient,
			identityProvidersClient: &mockIdentityProvidersClient{},
			maskCalculator:          masks.NewCalculator().Build(),
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should skip Keycloak delete when ownership check returns 404 (not in this tenant's org)", func() {
		identityProvider := deletingIdentityProvider(
			"idp-foreign-delete",
			"test-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
		)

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

	DescribeTable("requeues a temporary ownership-check failure",
		func(cleanupPending, providerExists bool) {
			var conditions []*privatev1.IdentityProviderCondition
			if cleanupPending {
				conditions = append(conditions, privatev1.IdentityProviderCondition_builder{
					Type:   domainRoutingCleanupConditionType,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason: "CleanupPending",
				}.Build())
			}
			identityProvider := deletingIdentityProvider(
				"idp-ownership-retry",
				"ownership-retry-idp",
				privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
				conditions...,
			)

			firstGet := mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-ownership-retry-idp").
				Return(nil, &apiclient.APIError{StatusCode: http.StatusServiceUnavailable})
			var secondGet *gomock.Call
			if providerExists {
				secondGet = mockClient.EXPECT().
					GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-ownership-retry-idp").
					Return(&idp.IdentityProvider{Alias: "tenant-1-ownership-retry-idp"}, nil)
			} else {
				secondGet = mockClient.EXPECT().
					GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-ownership-retry-idp").
					Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound})
			}
			calls := []any{firstGet, secondGet}
			if providerExists {
				calls = append(calls, mockClient.EXPECT().
					DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-ownership-retry-idp").
					Return(nil))
			}
			calls = append(calls, mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-ownership-retry-idp").
				Return(nil))
			gomock.InOrder(calls...)

			task := &task{r: reconciler, identityProvider: identityProvider}
			err := task.delete(ctx)
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))

			Expect(task.delete(ctx)).To(Succeed())
			Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		},
		Entry("before cleanup", false, true),
		Entry("after cleanup is pending", true, false),
	)

	It("should attempt Keycloak deletion for UNKNOWN phase identity providers", func() {
		identityProvider := deletingIdentityProvider(
			"idp-unknown-delete",
			"test-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
		)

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
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-test-idp").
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

	It("should attempt Keycloak deletion for ERROR phase identity providers", func() {
		identityProvider := deletingIdentityProvider(
			"idp-error-delete",
			"error-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR,
		)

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
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-error-idp").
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

	It("should delete from IDP and remove finalizer when deleting READY identity provider", func() {
		identityProvider := deletingIdentityProvider(
			"idp-123",
			"test-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

		// Ownership check passes
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-test-idp"}, nil).
			Times(1)

		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-test-idp").
			Return(nil).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-test-idp").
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
		identityProvider := deletingIdentityProvider(
			"idp-404",
			"missing-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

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
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-missing-idp").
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

	It("requeues temporary non-404 delete failures", func() {
		identityProvider := deletingIdentityProvider(
			"idp-error",
			"failing-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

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
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
	})

	It("requeues transient realm deletion failures", func() {
		identityProvider := deletingIdentityProvider(
			"idp-realm-delete-retry",
			"realm-delete-retry-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)
		identityProvider.GetMetadata().SetVersion(1)
		provider := &idp.IdentityProvider{Alias: "tenant-1-realm-delete-retry-idp"}

		reconciler.identityProvidersClient = &mockIdentityProvidersClient{
			updateFunc: func(
				_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
			) (*privatev1.IdentityProvidersUpdateResponse, error) {
				object := proto.Clone(request.GetObject()).(*privatev1.IdentityProvider)
				object.GetMetadata().SetVersion(request.GetObject().GetMetadata().GetVersion() + 1)
				return privatev1.IdentityProvidersUpdateResponse_builder{
					Object: object,
				}.Build(), nil
			},
		}
		reconciler.maskCalculator = masks.NewCalculator().Build()

		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(provider, nil).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(&apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
				Times(1),
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
		)

		err := reconciler.Run(ctx, identityProvider)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		cleanup := conditionByType(identityProvider, domainRoutingCleanupConditionType)
		Expect(cleanup).ToNot(BeNil())
		Expect(cleanup.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		cleanup = conditionByType(identityProvider, domainRoutingCleanupConditionType)
		Expect(cleanup.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("repairs routing when deletion interrupts pending rollback cleanup", func() {
		identityProvider := deletingIdentityProvider(
			"idp-rollback-delete-cleanup",
			"rollback-delete-cleanup-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			privatev1.IdentityProviderCondition_builder{
				Type:   organizationRollbackConditionType,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason: "RollbackPending",
			}.Build(),
		)

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-rollback-delete-cleanup-idp").
			Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-rollback-delete-cleanup-idp").
			Return(nil).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		Expect(task.delete(ctx)).To(Succeed())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		cleanup := conditionByType(identityProvider, domainRoutingCleanupConditionType)
		Expect(cleanup.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("retries Organization routing cleanup after the realm provider is already deleted", func() {
		identityProvider := deletingIdentityProvider(
			"idp-cleanup-retry",
			"cleanup-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
			privatev1.IdentityProviderCondition_builder{
				Type:   domainRoutingCleanupConditionType,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason: "CleanupPending",
			}.Build(),
		)

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-cleanup-idp").
			Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-cleanup-idp").
			Return(nil).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		Expect(task.delete(ctx)).To(Succeed())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetType()).To(Equal(domainRoutingCleanupConditionType))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)
	})

	It("keeps the finalizer until Organization routing cleanup succeeds", func() {
		identityProvider := deletingIdentityProvider(
			"idp-routing-cleanup-fail",
			"cleanup-fail-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-cleanup-fail-idp").
				Return(&idp.IdentityProvider{Alias: "tenant-1-cleanup-fail-idp"}, nil),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-cleanup-fail-idp").
				Return(nil),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-cleanup-fail-idp").
				Return(&apiclient.APIError{StatusCode: http.StatusServiceUnavailable}),
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-cleanup-fail-idp").
				Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-cleanup-fail-idp").
				Return(nil),
		)

		var persisted *privatev1.IdentityProvider
		reconciler.identityProvidersClient = &mockIdentityProvidersClient{
			updateFunc: func(
				_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
			) (*privatev1.IdentityProvidersUpdateResponse, error) {
				persisted = request.GetObject()
				return privatev1.IdentityProvidersUpdateResponse_builder{
					Object: persisted,
				}.Build(), nil
			},
		}
		reconciler.maskCalculator = masks.NewCalculator().Build()

		err := reconciler.Run(ctx, identityProvider)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetType()).To(Equal(domainRoutingCleanupConditionType))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
		Expect(persisted).ToNot(BeNil())
		Expect(persisted.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("does not delete the provider when saving the cleanup checkpoint fails", func() {
		identityProvider := deletingIdentityProvider(
			"idp-checkpoint-failure",
			"checkpoint-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-checkpoint-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-checkpoint-idp"}, nil).
			Times(1)
		// DeleteIdentityProvider and EnsureTenantDomainRouting are intentionally not called.

		updateErr := errors.New("status write failed")
		reconciler.identityProvidersClient = &mockIdentityProvidersClient{
			updateFunc: func(
				_ context.Context, _ *privatev1.IdentityProvidersUpdateRequest,
			) (*privatev1.IdentityProvidersUpdateResponse, error) {
				return nil, updateErr
			},
		}

		err := reconciler.Run(ctx, identityProvider)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to persist cleanup checkpoint"))
		Expect(identityProvider.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
	})

	It("persists the cleanup checkpoint before deleting the provider", func() {
		identityProvider := deletingIdentityProvider(
			"idp-checkpoint-order",
			"checkpoint-order-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

		var events []string
		var requestVersions []int32
		var checkpoint *privatev1.IdentityProvider
		var finalized *privatev1.IdentityProvider
		identityProvider.GetMetadata().SetVersion(1)
		reconciler.identityProvidersClient = &mockIdentityProvidersClient{
			updateFunc: func(
				_ context.Context, request *privatev1.IdentityProvidersUpdateRequest,
			) (*privatev1.IdentityProvidersUpdateResponse, error) {
				events = append(events, "persist")
				requestVersions = append(requestVersions, request.GetObject().GetMetadata().GetVersion())
				object := proto.Clone(request.GetObject()).(*privatev1.IdentityProvider)
				object.GetMetadata().SetVersion(request.GetObject().GetMetadata().GetVersion() + 1)
				if len(events) == 2 {
					checkpoint = object
				} else {
					finalized = object
				}
				return privatev1.IdentityProvidersUpdateResponse_builder{
					Object: object,
				}.Build(), nil
			},
		}

		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-checkpoint-order-idp").
				DoAndReturn(func(
					_ context.Context, _, _ string,
				) (*idp.IdentityProvider, error) {
					events = append(events, "ownership-check")
					return &idp.IdentityProvider{Alias: "tenant-1-checkpoint-order-idp"}, nil
				}),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-checkpoint-order-idp").
				DoAndReturn(func(_ context.Context, _, _ string) error {
					events = append(events, "delete")
					return nil
				}),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-checkpoint-order-idp").
				DoAndReturn(func(_ context.Context, _ string, _ ...string) error {
					events = append(events, "repair-routing")
					return nil
				}),
		)

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(events).To(Equal([]string{
			"ownership-check", "persist", "delete", "repair-routing", "persist",
		}))
		Expect(checkpoint).ToNot(BeNil())
		Expect(checkpoint.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		Expect(checkpoint.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		)
		Expect(requestVersions).To(Equal([]int32{1, 2}),
			"the finalizer write must carry the version returned by the checkpoint write")
		Expect(finalized).ToNot(BeNil())
		Expect(finalized.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
	})

	It("handles a missing Organization as completed cleanup", func() {
		identityProvider := deletingIdentityProvider(
			"idp-missing-org",
			"missing-org-idp",
			privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY,
		)

		missingOrgErr := fmt.Errorf("failed to get identity provider: %w",
			&idp.ErrNotFound{Kind: "organization", Name: "tenant-1"})
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-missing-org-idp").
			Return(nil, missingOrgErr).
			Times(1)
		// DeleteIdentityProvider and EnsureTenantDomainRouting are intentionally not called.

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		Expect(identityProvider.GetStatus().GetConditions()).To(HaveLen(1))
		Expect(identityProvider.GetStatus().GetConditions()[0].GetStatus()).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE),
		)
	})

	It("initializes a missing status before deletion-time condition writes", func() {
		deletionTimestamp := timestamppb.New(time.Now())
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-nil-status",
			Metadata: privatev1.Metadata_builder{
				Name:              "nil-status-idp",
				Tenant:            "tenant-1",
				Finalizers:        []string{finalizers.Controller},
				DeletionTimestamp: deletionTimestamp,
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-nil-status-idp").
			Return(&idp.IdentityProvider{Alias: "tenant-1-nil-status-idp"}, nil).
			Times(1)
		mockClient.EXPECT().
			DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-nil-status-idp").
			Return(nil).
			Times(1)
		mockClient.EXPECT().
			EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-nil-status-idp").
			Return(nil).
			Times(1)

		Expect(reconciler.Run(ctx, identityProvider)).To(Succeed())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN),
		)
		Expect(identityProvider.GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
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

	It("reports a create-path Organization routing conflict without an alias-collision diagnosis", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-organization-routing-conflict",
			Metadata: privatev1.Metadata_builder{
				Name:       "routing-conflict-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Routing Conflict OIDC",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &idp.ErrOrganizationConflict{
				Operation: "routing",
				Err:       &apiclient.APIError{StatusCode: http.StatusConflict},
			}).
			Times(1)
		// GetIdentityProvider is intentionally not called: this is not a realm
		// alias collision, and the client has already rolled back the realm provider.

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR),
		)
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("Organization routing conflict"))
		Expect(identityProvider.GetStatus().GetMessage()).ToNot(ContainSubstring("Alias collision"))
	})

	It("finishes rollback cleanup when the conflict repeats", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-repeated-conflict-cleanup",
			Metadata: privatev1.Metadata_builder{
				Name:       "repeated-conflict-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: oidcIdentityProviderSpec("Repeated Conflict Cleanup OIDC"),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()

		firstErr := errors.Join(
			&idp.ErrOrganizationConflict{
				Operation: "membership",
				Err:       &apiclient.APIError{StatusCode: http.StatusConflict},
			},
			&apiclient.APIError{StatusCode: http.StatusServiceUnavailable},
		)

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, firstErr).
			Times(1)
		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-repeated-conflict-idp").
				Return(&idp.IdentityProvider{Alias: "tenant-1-repeated-conflict-idp"}, nil).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", "tenant-1-repeated-conflict-idp").
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", "tenant-1-repeated-conflict-idp").
				Return(nil).
				Times(1),
		)
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(&idp.IdentityProvider{Alias: "tenant-1-repeated-conflict-idp"}, nil).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN),
		)
		Expect(identityProvider.GetStatus().GetMessage()).To(BeEmpty())
		rollback := conditionByType(identityProvider, organizationRollbackConditionType)
		Expect(rollback).ToNot(BeNil())
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(rollback.GetReason()).To(Equal("RollbackPending"))

		err = task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		rollback = conditionByType(identityProvider, organizationRollbackConditionType)
		Expect(rollback).ToNot(BeNil())
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		Expect(task.update(ctx)).To(Succeed())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
	})

	It("recovers when the link and rollback cleanup both fail transiently", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-rollback-cleanup-retry",
			Metadata: privatev1.Metadata_builder{
				Name:       "rollback-cleanup-retry-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: oidcIdentityProviderSpec("Rollback Cleanup Retry OIDC"),
			Status: privatev1.IdentityProviderStatus_builder{
				Phase: privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN,
			}.Build(),
		}.Build()
		provider := &idp.IdentityProvider{Alias: "tenant-1-rollback-cleanup-retry-idp"}
		firstErr := &idp.ErrRollbackCleanup{
			Err:        &apiclient.APIError{StatusCode: http.StatusServiceUnavailable},
			CleanupErr: &apiclient.APIError{StatusCode: http.StatusServiceUnavailable},
		}

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, firstErr).
			Times(1)
		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
		)
		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(provider, nil).
			Times(1)

		task := &task{r: reconciler, identityProvider: identityProvider}
		err := task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		rollback := conditionByType(identityProvider, organizationRollbackConditionType)
		Expect(rollback).ToNot(BeNil())
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(rollback.GetReason()).To(Equal("RollbackPending"))

		err = task.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		rollback = conditionByType(identityProvider, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		Expect(task.update(ctx)).To(Succeed())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("synced successfully"))
	})

	It("retires stale rollback cleanup after a successful sync", func() {
		identityProvider := rollbackIdentityProvider(
			"idp-stale-rollback",
			"stale-rollback-idp",
			oidcIdentityProviderSpec("Stable Rollback Cleanup OIDC"),
			pendingRollbackCondition(),
		)
		provider := &idp.IdentityProvider{Alias: "tenant-1-stale-rollback-idp"}

		harness := newIdentityProviderPersistenceHarness(reconciler, identityProvider)

		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(provider, nil).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
				Return(&apiclient.APIError{StatusCode: http.StatusServiceUnavailable}).
				Times(1),
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil, &apiclient.APIError{StatusCode: http.StatusNotFound}).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(&apiclient.APIError{StatusCode: http.StatusNotFound}).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(provider, nil).
				Times(1),
			mockClient.EXPECT().
				CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(nil, &apiclient.APIError{StatusCode: http.StatusConflict}).
				Times(1),
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(provider, nil).
				Times(1),
			mockClient.EXPECT().
				UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				Return(provider, nil).
				Times(1),
		)

		first, err := harness.run()
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(first).ToNot(BeNil())
		rollback := conditionByType(first, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		harness.current = first
		second, err := harness.run()
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(second).ToNot(BeNil())
		rollback = conditionByType(second, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		harness.current = second
		third, err := harness.run()
		Expect(err).ToNot(HaveOccurred())
		Expect(third.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		rollback = conditionByType(third, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		third.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN)
		harness.current = third
		fourth, err := harness.run()
		Expect(err).ToNot(HaveOccurred())
		Expect(fourth.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		rollback = conditionByType(fourth, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	DescribeTable("persists rollback intent across compensation failures",
		func(cleanupErr error) {
			identityProvider := rollbackIdentityProvider(
				"idp-rollback-compensation",
				"rollback-compensation-idp",
				oidcIdentityProviderSpec("Rollback Compensation OIDC"),
			)
			provider := &idp.IdentityProvider{Alias: "tenant-1-rollback-compensation-idp"}
			firstErr := errors.Join(
				&idp.ErrOrganizationConflict{
					Operation: "membership",
					Err:       &apiclient.APIError{StatusCode: http.StatusConflict},
				},
				cleanupErr,
			)

			harness := newIdentityProviderPersistenceHarness(reconciler, identityProvider)

			gomock.InOrder(
				mockClient.EXPECT().
					CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
					Return(nil, firstErr).
					Times(1),
				mockClient.EXPECT().
					GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
					Return(provider, nil).
					Times(1),
				mockClient.EXPECT().
					DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
					Return(nil).
					Times(1),
				mockClient.EXPECT().
					EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
					Return(nil).
					Times(1),
				mockClient.EXPECT().
					CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
					Return(provider, nil).
					Times(1),
			)

			first, err := harness.run()
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(first).ToNot(BeNil())
			rollback := conditionByType(first, organizationRollbackConditionType)
			Expect(rollback).ToNot(BeNil())
			Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

			harness.current = first
			second, err := harness.run()
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(second).ToNot(BeNil())
			rollback = conditionByType(second, organizationRollbackConditionType)
			Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

			harness.current = second
			third, err := harness.run()
			Expect(err).ToNot(HaveOccurred())
			Expect(third.GetStatus().GetPhase()).To(
				Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
			)
			rollback = conditionByType(third, organizationRollbackConditionType)
			Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		},
		Entry("HTTP failure", &apiclient.APIError{StatusCode: http.StatusServiceUnavailable}),
		Entry("transport failure", &apiclient.RequestError{Cause: errors.New("connection reset")}),
	)

	It("resumes pending rollback cleanup before resolving the client secret", func() {
		identityProvider := rollbackIdentityProvider(
			"idp-rollback-secret",
			"rollback-secret-idp",
			privatev1.IdentityProviderSpec_builder{
				Title:   "Rollback Secret OIDC",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
					ClientSecretSecret: privatev1.SecretLocalReference_builder{
						Id: "secret-123",
					}.Build(),
				}.Build(),
			}.Build(),
			pendingRollbackCondition(),
		)
		provider := &idp.IdentityProvider{Alias: "tenant-1-rollback-secret-idp"}

		secretErr := errors.New("secrets API unavailable")
		secretCalls := 0
		harness := newIdentityProviderPersistenceHarness(reconciler, identityProvider)
		reconciler.secretsClient = &mockSecretsClient{
			getFunc: func(
				_ context.Context, _ *privatev1.SecretsGetRequest,
			) (*privatev1.SecretsGetResponse, error) {
				secretCalls++
				if secretErr != nil {
					return nil, secretErr
				}
				return privatev1.SecretsGetResponse_builder{
					Object: privatev1.Secret_builder{
						Id: "secret-123",
						Data: map[string][]byte{
							"value": []byte("resolved-secret"),
						},
					}.Build(),
				}.Build(), nil
			},
		}

		gomock.InOrder(
			mockClient.EXPECT().
				GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(provider, nil).
				Times(1),
			mockClient.EXPECT().
				DeleteIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				EnsureTenantDomainRouting(gomock.Any(), "tenant-1", provider.Alias).
				Return(nil).
				Times(1),
			mockClient.EXPECT().
				CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
				DoAndReturn(func(
					_ context.Context, _ string, idpProvider *idp.IdentityProvider,
				) (*idp.IdentityProvider, error) {
					Expect(idpProvider.Config).To(HaveKeyWithValue("clientSecret", "resolved-secret"))
					return provider, nil
				}).
				Times(1),
		)

		first, err := harness.run()
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(secretCalls).To(BeZero())
		Expect(harness.fullObjectFetches).To(BeZero())
		Expect(first.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN),
		)
		rollback := conditionByType(first, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		secretErr = nil
		harness.current = first
		second, err := harness.run()
		Expect(err).ToNot(HaveOccurred())
		Expect(secretCalls).To(Equal(1))
		Expect(harness.fullObjectFetches).To(Equal(1))
		Expect(second.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		rollback = conditionByType(second, organizationRollbackConditionType)
		Expect(rollback.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("reports an update-path Organization membership conflict", func() {
		identityProvider := privatev1.IdentityProvider_builder{
			Id: "idp-organization-membership-conflict",
			Metadata: privatev1.Metadata_builder{
				Name:       "membership-conflict-idp",
				Tenant:     "tenant-1",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.IdentityProviderSpec_builder{
				Title:   "Membership Conflict OIDC",
				Enabled: true,
				Oidc: privatev1.OidcConfig_builder{
					AuthorizationUrl: "https://example.com/auth",
					TokenUrl:         "https://example.com/token",
					ClientId:         "client-123",
					Issuer:           "https://example.com",
				}.Build(),
			}.Build(),
		}.Build()
		provider := &idp.IdentityProvider{Alias: "tenant-1-membership-conflict-idp"}

		mockClient.EXPECT().
			CreateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &apiclient.APIError{StatusCode: http.StatusConflict}).
			Times(1)
		mockClient.EXPECT().
			GetIdentityProvider(gomock.Any(), "tenant-1", provider.Alias).
			Return(provider, nil).
			Times(1)
		mockClient.EXPECT().
			UpdateIdentityProvider(gomock.Any(), "tenant-1", gomock.Any()).
			Return(nil, &idp.ErrOrganizationConflict{
				Operation: "membership",
				Err:       &apiclient.APIError{StatusCode: http.StatusConflict},
			}).
			Times(1)

		task := &task{
			r:                reconciler,
			identityProvider: identityProvider,
		}

		err := task.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityProvider.GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR),
		)
		Expect(identityProvider.GetStatus().GetMessage()).To(ContainSubstring("Organization membership conflict"))
		Expect(identityProvider.GetStatus().GetMessage()).ToNot(ContainSubstring("Alias collision"))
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
