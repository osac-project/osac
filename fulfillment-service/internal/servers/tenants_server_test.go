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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func findTenantCondition(
	conditions []*privatev1.TenantCondition,
	conditionType privatev1.TenantConditionType,
) *privatev1.TenantCondition {
	for _, condition := range conditions {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

var _ = Describe("Public tenants server", func() {
	var (
		privateServer *PrivateTenantsServer
		publicServer  *TenantsServer
	)

	BeforeEach(func() {
		var err error

		// Create the private server:
		privateServer, err = NewPrivateTenantsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Create public server:
		publicServer, err = NewTenantsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	Describe("Creation", func() {
		It("Can be built if all required parameters are set", func() {
			srv, err := NewTenantsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(srv).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			srv, err := NewTenantsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(srv).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			srv, err := NewTenantsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(srv).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		providerAdminContext := func(parent context.Context) context.Context {
			return auth.ContextWithAuthenticationMethod(auth.ContextWithSubject(parent, &auth.Subject{
				User:               "provider-admin",
				CloudProviderAdmin: true,
			}), "jwt")
		}
		tenantUserContext := func(parent context.Context) context.Context {
			return auth.ContextWithAuthenticationMethod(auth.ContextWithSubject(parent, &auth.Subject{
				User: "tenant-user",
			}), "jwt")
		}
		onboardingEvidenceConditions := func() []*privatev1.TenantCondition {
			unsafeMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
			return []*privatev1.TenantCondition{
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					Reason: new("AllResourcesReady"),
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:    privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
					Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason:  new("UnrecognizedReason"),
					Message: &unsafeMessage,
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					Reason: new("NamespaceReady"),
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					Reason: new("CredentialsReady"),
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:               privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
					Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					Reason:             new("BroaderComputeEvidence"),
					Message:            &unsafeMessage,
					LastTransitionTime: timestamppb.New(time.Unix(2_000, 0)),
				}.Build(),
			}
		}
		successfulOnboardingConditions := func() []*privatev1.TenantCondition {
			return []*privatev1.TenantCondition{
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
				privatev1.TenantCondition_builder{
					Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
			}
		}
		It("Lists tenants", func() {
			// Create the tenant using the private server, as that isn't implemented for the public server:
			_, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{
						Name: "my-tenant",
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// List tenants via the public server. It is important to use a filter to skip the builtin
			// tenants.
			listResponse, err := publicServer.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: new("this.metadata.name == 'my-tenant'"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.Size).To(Equal(int32(1)))
			Expect(listResponse.Items).To(HaveLen(1))
			Expect(listResponse.Items[0].Metadata.Name).To(Equal("my-tenant"))
		})

		It("Gets a tenant by identifier", func() {
			// Create the tenant using the private server, as that isn't implemented for the public server:
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{
						Name: "my-tenant",
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			id := object.GetId()

			// Get the tenant via the public server:
			getResponse, err := publicServer.Get(ctx, publicv1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetId()).To(Equal(id))
			Expect(getResponse.GetObject().GetMetadata().GetName()).To(Equal("my-tenant"))
		})

		It("Exposes only the public onboarding status field", func() {
			fields := (&publicv1.TenantStatus{}).ProtoReflect().Descriptor().Fields()
			Expect(fields.Len()).To(Equal(1))
			Expect(string(fields.Get(0).Name())).To(Equal("onboarded"))
			Expect(fields.Get(0).Number()).To(Equal(protoreflect.FieldNumber(1)))
		})

		It("Returns the stored onboarding status", func() {
			privateMessage := "private detail"
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "status-tenant"},
					Status: privatev1.TenantStatus_builder{
						Onboarded:        false,
						State:            privatev1.TenantState_TENANT_STATE_SYNCED,
						Message:          &privateMessage,
						IdpTenantName:    "idp-tenant",
						BreakGlassUserId: "breakglass-user",
						Conditions:       successfulOnboardingConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			publicGet, err := publicServer.Get(ctx, publicv1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(publicGet.GetObject().GetStatus().GetOnboarded()).To(BeFalse())

			publicList, err := publicServer.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: new("this.metadata.name == 'status-tenant'"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(publicList.GetItems()).To(HaveLen(1))
			Expect(publicList.GetItems()[0].GetStatus().GetOnboarded()).To(BeFalse())

			privateGet, err := privateServer.Get(controllerContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			privateStatus := privateGet.GetObject().GetStatus()
			Expect(privateStatus.GetOnboarded()).To(BeFalse())
			Expect(privateStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))
			Expect(privateStatus.GetMessage()).To(Equal("private detail"))
			Expect(privateStatus.GetIdpTenantName()).To(Equal("idp-tenant"))
			Expect(privateStatus.GetBreakGlassUserId()).To(Equal("breakglass-user"))
			Expect(privateStatus.GetConditions()).To(HaveLen(4))
		})

		It("Projects private Tenant reads by caller role", func() {
			privateMessage := "private detail"
			created, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "role-projection-tenant"},
					Status: privatev1.TenantStatus_builder{
						Onboarded:        false,
						State:            privatev1.TenantState_TENANT_STATE_SYNCED,
						Message:          &privateMessage,
						IdpTenantName:    "idp-tenant",
						BreakGlassUserId: "breakglass-user",
						Conditions:       onboardingEvidenceConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := created.GetObject().GetId()

			controllerGet, err := privateServer.Get(controllerContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			controllerStatus := controllerGet.GetObject().GetStatus()
			Expect(controllerStatus.GetConditions()).To(HaveLen(5))
			Expect(controllerStatus.GetMessage()).To(Equal("private detail"))
			Expect(controllerStatus.GetConditions()[1].GetMessage()).
				To(ContainSubstring("backend.example.test"))

			adminGet, err := privateServer.Get(providerAdminContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			adminStatus := adminGet.GetObject().GetStatus()
			Expect(adminStatus.GetOnboarded()).To(BeFalse())
			Expect(adminStatus.GetMessage()).To(BeEmpty())
			Expect(adminStatus.GetConditions()).To(HaveLen(5))
			Expect(adminStatus.GetConditions()[0].GetReason()).To(Equal("AllResourcesReady"))
			Expect(adminStatus.GetConditions()[0].GetMessage()).To(Equal("Default networking resources are ready"))
			Expect(adminStatus.GetConditions()[1].GetReason()).To(Equal("OnboardingFailed"))
			Expect(adminStatus.GetConditions()[1].GetMessage()).To(Equal("Onboarding failed for an unrecognized reason"))
			Expect(adminStatus.GetConditions()[2].GetReason()).To(Equal("SecretStorageReady"))
			Expect(adminStatus.GetConditions()[3].GetReason()).To(Equal("CredentialsReady"))
			compute := findTenantCondition(
				adminStatus.GetConditions(),
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
			)
			Expect(compute).ToNot(BeNil())
			Expect(compute.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(compute.GetReason()).To(Equal("InfrastructureStatusUnknown"))
			Expect(compute.GetMessage()).To(Equal("Tenant compute infrastructure readiness could not be determined"))
			Expect(proto.Equal(
				compute.GetLastTransitionTime(),
				timestamppb.New(time.Unix(2_000, 0)),
			)).To(BeTrue())
			for _, condition := range adminStatus.GetConditions() {
				Expect(condition.GetMessage()).NotTo(ContainSubstring("backend.example.test"))
				Expect(condition.GetMessage()).NotTo(ContainSubstring("fixtureUnsafeMessage"))
			}

			userGet, err := privateServer.Get(tenantUserContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			userStatus := userGet.GetObject().GetStatus()
			Expect(userStatus.GetOnboarded()).To(BeFalse())
			Expect(userStatus.GetConditions()).To(BeEmpty())
			Expect(userStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_UNSPECIFIED))
			Expect(userStatus.GetMessage()).To(BeEmpty())
			Expect(userStatus.GetIdpTenantName()).To(BeEmpty())
			Expect(userStatus.GetBreakGlassUserId()).To(BeEmpty())
		})

		It("Projects a Tenant without stored status", func() {
			created, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "no-status-projection-tenant"},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := created.GetObject().GetId()

			adminGet, err := privateServer.Get(providerAdminContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			adminStatus := adminGet.GetObject().GetStatus()
			Expect(adminStatus.GetOnboarded()).To(BeFalse())
			Expect(adminStatus.GetConditions()).To(HaveLen(4))
			for _, condition := range adminStatus.GetConditions() {
				Expect(condition.GetReason()).To(Equal("EvidenceMissing"))
				Expect(condition.GetMessage()).To(Equal("Required onboarding evidence is missing"))
				Expect(condition.GetLastTransitionTime()).To(BeNil())
			}

			userGet, err := privateServer.Get(tenantUserContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			userStatus := userGet.GetObject().GetStatus()
			Expect(userStatus.GetOnboarded()).To(BeFalse())
			Expect(userStatus.GetConditions()).To(BeEmpty())

			controllerGet, err := privateServer.Get(controllerContext(ctx), privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(controllerGet.GetObject().GetStatus()).To(BeNil())
		})

		It("Omits compute readiness when no stored compute condition exists", func() {
			created, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "no-compute-projection-tenant"},
					Status: privatev1.TenantStatus_builder{
						Onboarded:  true,
						Conditions: successfulOnboardingConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			adminGet, err := privateServer.Get(providerAdminContext(ctx), privatev1.TenantsGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			adminStatus := adminGet.GetObject().GetStatus()
			Expect(adminStatus.GetOnboarded()).To(BeTrue())
			Expect(adminStatus.GetConditions()).To(HaveLen(4))
			Expect(findTenantCondition(
				adminStatus.GetConditions(),
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
			)).To(BeNil())
		})

		It("Projects private Tenant lists by caller role", func() {
			privateMessage := "private detail"
			_, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "role-projection-list-tenant"},
					Status: privatev1.TenantStatus_builder{
						Onboarded:        false,
						State:            privatev1.TenantState_TENANT_STATE_SYNCED,
						Message:          &privateMessage,
						IdpTenantName:    "idp-tenant",
						BreakGlassUserId: "breakglass-user",
						Conditions:       onboardingEvidenceConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			filter := "this.metadata.name == 'role-projection-list-tenant'"
			adminList, err := privateServer.List(providerAdminContext(ctx), privatev1.TenantsListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(adminList.GetItems()).To(HaveLen(1))
			adminStatus := adminList.GetItems()[0].GetStatus()
			Expect(adminStatus.GetMessage()).To(BeEmpty())
			Expect(adminStatus.GetConditions()).To(HaveLen(5))
			Expect(adminStatus.GetConditions()[1].GetReason()).To(Equal("OnboardingFailed"))
			compute := findTenantCondition(
				adminStatus.GetConditions(),
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
			)
			Expect(compute).ToNot(BeNil())
			Expect(compute.GetReason()).To(Equal("InfrastructureStatusUnknown"))
			Expect(compute.GetMessage()).To(Equal("Tenant compute infrastructure readiness could not be determined"))

			userList, err := privateServer.List(tenantUserContext(ctx), privatev1.TenantsListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(userList.GetItems()).To(HaveLen(1))
			userStatus := userList.GetItems()[0].GetStatus()
			Expect(userStatus.GetOnboarded()).To(BeFalse())
			Expect(userStatus.GetConditions()).To(BeEmpty())
			Expect(userStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_UNSPECIFIED))
			Expect(userStatus.GetMessage()).To(BeEmpty())
			Expect(userStatus.GetIdpTenantName()).To(BeEmpty())
			Expect(userStatus.GetBreakGlassUserId()).To(BeEmpty())
		})

		It("Projects private Tenant mutation responses by caller role", func() {
			privateMessage := "private detail"
			createResponse, err := privateServer.Create(providerAdminContext(ctx), privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "mutation-projection-tenant",
						Finalizers: []string{finalizers.TenantLifecycle},
					}.Build(),
					Status: privatev1.TenantStatus_builder{
						Onboarded:        true,
						State:            privatev1.TenantState_TENANT_STATE_SYNCED,
						Message:          &privateMessage,
						IdpTenantName:    "idp-tenant",
						BreakGlassUserId: "breakglass-user",
						Conditions:       onboardingEvidenceConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			createdStatus := createResponse.GetObject().GetStatus()
			Expect(createdStatus.GetOnboarded()).To(BeTrue())
			Expect(createdStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))
			Expect(createdStatus.GetIdpTenantName()).To(Equal("idp-tenant"))
			Expect(createdStatus.GetBreakGlassUserId()).To(Equal("breakglass-user"))
			Expect(createdStatus.GetConditions()).To(HaveLen(5))
			Expect(createdStatus.GetMessage()).To(BeEmpty())
			createdCompute := findTenantCondition(
				createdStatus.GetConditions(),
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
			)
			Expect(createdCompute).ToNot(BeNil())
			Expect(createdCompute.GetReason()).To(Equal("InfrastructureStatusUnknown"))
			Expect(createdCompute.GetMessage()).To(Equal("Tenant compute infrastructure readiness could not be determined"))
			id := createResponse.GetObject().GetId()

			updateResponse, err := privateServer.Update(tenantUserContext(ctx), privatev1.TenantsUpdateRequest_builder{
				Object: privatev1.Tenant_builder{
					Id:       id,
					Metadata: &privatev1.Metadata{Labels: map[string]string{"projected": "true"}},
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			updatedStatus := updateResponse.GetObject().GetStatus()
			Expect(updatedStatus.GetOnboarded()).To(BeTrue())
			Expect(updatedStatus.GetConditions()).To(BeEmpty())
			Expect(updatedStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_UNSPECIFIED))
			Expect(updatedStatus.GetMessage()).To(BeEmpty())
			Expect(updatedStatus.GetIdpTenantName()).To(BeEmpty())
			Expect(updatedStatus.GetBreakGlassUserId()).To(BeEmpty())

			deleteResponse, err := privateServer.Delete(controllerContext(ctx), privatev1.TenantsDeleteRequest_builder{
				Id: id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deletedStatus := deleteResponse.GetObject().GetStatus()
			Expect(deletedStatus.GetOnboarded()).To(BeTrue())
			Expect(deletedStatus.GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))
			Expect(deletedStatus.GetMessage()).To(Equal("private detail"))
			Expect(deletedStatus.GetIdpTenantName()).To(Equal("idp-tenant"))
			Expect(deletedStatus.GetBreakGlassUserId()).To(Equal("breakglass-user"))
			Expect(deletedStatus.GetConditions()).To(HaveLen(5))
		})

		It("Persists controller-owned onboarding status through private update", func() {
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "aggregate-write-tenant"},
					Status:   privatev1.TenantStatus_builder{Onboarded: false}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			updateResponse, err := privateServer.Update(ctx, privatev1.TenantsUpdateRequest_builder{
				Object: privatev1.Tenant_builder{
					Id:     id,
					Status: privatev1.TenantStatus_builder{Onboarded: true}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.onboarded"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetStatus().GetOnboarded()).To(BeTrue())

			storedResponse, err := privateServer.dao.Get().SetId(id).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(storedResponse.GetObject().GetStatus().GetOnboarded()).To(BeTrue())

			publicGet, err := publicServer.Get(ctx, publicv1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(publicGet.GetObject().GetStatus().GetOnboarded()).To(BeTrue())
		})

		It("Filters tenants by stored onboarding status", func() {
			for _, tenant := range []struct {
				name      string
				onboarded bool
			}{
				{name: "onboarding-filter-true", onboarded: true},
				{name: "onboarding-filter-false", onboarded: false},
			} {
				_, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
					Object: privatev1.Tenant_builder{
						Metadata: &privatev1.Metadata{Name: tenant.name},
						Status:   privatev1.TenantStatus_builder{Onboarded: tenant.onboarded}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			filter := "this.status.onboarded == true"

			publicList, err := publicServer.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(publicList.GetTotal()).To(Equal(int32(1)))
			Expect(publicList.GetItems()).To(HaveLen(1))
			Expect(publicList.GetItems()[0].GetMetadata().GetName()).To(Equal("onboarding-filter-true"))

			privateList, err := privateServer.List(ctx, privatev1.TenantsListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(privateList.GetTotal()).To(Equal(int32(1)))
			Expect(privateList.GetItems()).To(HaveLen(1))
			Expect(privateList.GetItems()[0].GetMetadata().GetName()).To(Equal("onboarding-filter-true"))
		})

		It("Rejects public filters on private-only status fields", func() {
			privateMessage := "private detail"
			_, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "public-private-filter-tenant"},
					Status: privatev1.TenantStatus_builder{
						Message: &privateMessage,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			filter := `this.status.message == "private detail"`
			_, err = publicServer.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		It("Creates a tenant without status", func() {
			response, err := publicServer.Create(ctx, publicv1.TenantsCreateRequest_builder{
				Object: publicv1.Tenant_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "public-tenant",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).To(Equal("public-tenant"))
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal("public-tenant"))
		})

		It("Returns stored public tenant status after an update", func() {
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{Name: "status-restore-tenant"},
					Status: privatev1.TenantStatus_builder{
						Onboarded:  true,
						Conditions: successfulOnboardingConditions(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			updateResponse, err := publicServer.Update(ctx, publicv1.TenantsUpdateRequest_builder{
				Object: publicv1.Tenant_builder{
					Id: id,
					Metadata: publicv1.Metadata_builder{
						Name:   "status-restore-tenant",
						Labels: map[string]string{"public": "true"},
					}.Build(),
					Status: publicv1.TenantStatus_builder{Onboarded: false}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetMetadata().GetLabels()).
				To(HaveKeyWithValue("public", "true"))
			Expect(updateResponse.GetObject().GetStatus().GetOnboarded()).To(BeTrue())
		})

		It("Preserves the private billing id when a public update replaces the spec", func() {
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: privatev1.Metadata_builder{Name: "billed-tenant"}.Build(),
					Spec:     privatev1.TenantSpec_builder{ExternalBillingId: new("acct-1")}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			name, err := billingAccountName("acct-1")
			Expect(err).ToNot(HaveOccurred())
			_, err = suiteTx.Exec(ctx, `insert into billing_accounts (id, name, data)
				values ('acct-1', $1, jsonb_build_object('status', jsonb_build_object(
					'provider_key', 'fake', 'provider_account_reference', 'acct-1',
					'state', 'BILLING_ACCOUNT_STATE_ACTIVE',
					'state_observation_timestamp', '2026-01-01T00:00:00Z')))`, name)
			Expect(err).ToNot(HaveOccurred())
			_, err = suiteTx.Exec(ctx, `insert into tenant_billing_assignments
				(id, name, tenant, annotations, data)
				values ($1, $1, $2, jsonb_build_object('osac.openshift.io/tenant', $2::text),
					jsonb_build_object(
						'spec', jsonb_build_object('billing_account',
							jsonb_build_object('id', 'acct-1', 'name', $3::text)),
						'status', jsonb_build_object(
							'connection_state', 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED',
							'effective_from_timestamp', '2026-01-01T00:00:00Z')))`,
				"asg-"+id, id, name)
			Expect(err).ToNot(HaveOccurred())

			_, err = publicServer.Update(ctx, publicv1.TenantsUpdateRequest_builder{
				Object: publicv1.Tenant_builder{
					Id:   id,
					Spec: publicv1.TenantSpec_builder{Domains: []string{"public.example.com"}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			got, err := privateServer.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetExternalBillingId()).To(Equal("acct-1"))
			Expect(got.GetObject().GetSpec().GetDomains()).To(ConsistOf("public.example.com"))
		})

		It("Updates a tenant without status", func() {
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{
						Name: "update-tenant",
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			updateResponse, err := publicServer.Update(ctx, publicv1.TenantsUpdateRequest_builder{
				Object: publicv1.Tenant_builder{
					Id: id,
					Metadata: publicv1.Metadata_builder{
						Name:   "update-tenant",
						Labels: map[string]string{"public": "true"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("public", "true"))
		})

		It("Clears public tenant creation status", func() {
			response, err := publicServer.Create(ctx, publicv1.TenantsCreateRequest_builder{
				Object: publicv1.Tenant_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "status-clear-tenant",
					}.Build(),
					Status: publicv1.TenantStatus_builder{Onboarded: true}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().HasStatus()).To(BeFalse())
			Expect(response.GetObject().GetStatus().GetOnboarded()).To(BeFalse())
		})

		It("Rejects public tenant update with a status mask", func() {
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: &privatev1.Metadata{
						Name: "my-tenant",
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			_, err = publicServer.Update(ctx, publicv1.TenantsUpdateRequest_builder{
				Object: publicv1.Tenant_builder{
					Id: id,
					Metadata: publicv1.Metadata_builder{
						Name: "my-tenant",
					}.Build(),
					Status: publicv1.TenantStatus_builder{}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.onboarded"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("OUTPUT_ONLY"))
		})

		It("Can't delete a tenant, not implemented", func() {
			// Create the tenant using the private server, as that isn't implemented for the public server:
			createResponse, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "my-tenant",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			id := object.GetId()

			// Try to delete the tenant via the public server. It should fail with an Unimplemented error.
			_, err = publicServer.Delete(ctx, publicv1.TenantsDeleteRequest_builder{
				Id: id,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.Unimplemented))
		})

		It("Omits the external billing id", func() {
			billingID := "acct-1"
			created, err := privateServer.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: privatev1.Metadata_builder{Name: "billing-tenant"}.Build(),
					Spec: privatev1.TenantSpec_builder{
						ExternalBillingId: &billingID,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			got, err := publicServer.Get(ctx, publicv1.TenantsGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			encoded, err := protojson.Marshal(got.GetObject())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(encoded)).NotTo(ContainSubstring("external_billing_id"))
			Expect(string(encoded)).NotTo(ContainSubstring("externalBillingId"))

			listed, err := publicServer.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: new("this.metadata.name == 'billing-tenant'"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			encoded, err = protojson.Marshal(listed.GetItems()[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(string(encoded)).NotTo(ContainSubstring("externalBillingId"))
		})
	})
})
