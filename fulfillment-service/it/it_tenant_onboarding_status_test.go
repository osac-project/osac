/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Tenant onboarding status", Label("area:core"), func() {
	var (
		ctx            context.Context
		publicClient   publicv1.TenantsClient
		privateClient  privatev1.TenantsClient
		projectsClient privatev1.ProjectsClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		publicClient = publicv1.NewTenantsClient(tool.ExternalView().AdminConn())
		privateClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		projectsClient = privatev1.NewProjectsClient(tool.InternalView().AdminConn())
	})

	waitForStorageOnboarding := func(ctx context.Context, id, reason, message string, onboarded bool) {
		Eventually(func(g Gomega) {
			response, err := privateClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetOnboarded()).To(Equal(onboarded))

			condition := findTenantCondition(
				response.GetObject().GetStatus().GetConditions(),
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			)
			g.Expect(condition).ToNot(BeNil())
			g.Expect(condition.GetReason()).To(Equal(reason))
			g.Expect(condition.GetMessage()).To(Equal(message))
		}, 2*time.Minute, time.Second).Should(Succeed())
	}

	setBreakglassOnboardingReady := func(ctx context.Context, id string) {
		response, err := privateClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())

		conditions := response.GetObject().GetStatus().GetConditions()
		breakglass := privatev1.TenantCondition_builder{
			Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			Reason: new("CredentialsReady"),
		}.Build()
		replaced := false
		for i, condition := range conditions {
			if condition.GetType() == privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY {
				conditions[i] = breakglass
				replaced = true
				break
			}
		}
		if !replaced {
			conditions = append(conditions, breakglass)
		}
		response.GetObject().GetStatus().SetConditions(conditions)

		_, err = privateClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: response.GetObject(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"status.conditions"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
	}

	makeDefaultNetworkingReady := func(ctx context.Context, tenantName, id string) {
		setTenantDefaultNetworkingResourcesReady(
			ctx,
			tenantName,
			privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn()),
			privatev1.NewSubnetsClient(tool.InternalView().AdminConn()),
			privatev1.NewSecurityGroupsClient(tool.InternalView().AdminConn()),
		)
		_, err := privateClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		waitForTenantDefaultNetworkingReady(ctx, privateClient, id)
	}

	tenantPrivateDetails := func(ctx context.Context, id string) (string, string) {
		response, err := privateClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		idpTenantName := response.GetObject().GetStatus().GetIdpTenantName()
		breakGlassUserID := response.GetObject().GetStatus().GetBreakGlassUserId()
		Expect(idpTenantName).ToNot(BeEmpty())
		Expect(breakGlassUserID).ToNot(BeEmpty())
		return idpTenantName, breakGlassUserID
	}

	assertNoUnsafeOnboardingText := func(encoded string, privateValues ...string) {
		forbidden := append([]string{
			"backend.example.test", "fixtureUnsafeMessage", "UnrecognizedReason",
		}, privateValues...)
		for _, value := range forbidden {
			Expect(strings.Contains(encoded, value)).To(BeFalse(),
				"serialized response contains %q: %s", value, encoded)
		}
	}

	assertNoPublicOnboardingDetail := func(encoded string, privateValues ...string) {
		assertNoUnsafeOnboardingText(encoded, privateValues...)
		Expect(strings.Contains(encoded, "conditions")).To(BeFalse(),
			"serialized response contains conditions: %s", encoded)
	}

	assertTenantRoleReads := func(
		ctx context.Context,
		clients map[string]publicv1.TenantsClient,
		tenantName, id string,
		onboarded bool,
		privateValues ...string,
	) {
		listFilter := fmt.Sprintf("this.metadata.name == %q", tenantName)
		for role, client := range clients {
			getResponse, err := client.Get(ctx, publicv1.TenantsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred(), "role %q", role)
			Expect(getResponse.GetObject().GetStatus().GetOnboarded()).To(Equal(onboarded), "role %q", role)

			encoded, err := protojson.Marshal(getResponse.GetObject().GetStatus())
			Expect(err).ToNot(HaveOccurred(), "role %q", role)
			assertNoPublicOnboardingDetail(string(encoded), privateValues...)

			listResponse, err := client.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: &listFilter,
			}.Build())
			Expect(err).ToNot(HaveOccurred(), "role %q", role)
			Expect(listResponse.GetItems()).To(HaveLen(1), "role %q", role)
			Expect(listResponse.GetItems()[0].GetStatus().GetOnboarded()).To(Equal(onboarded), "role %q", role)

			encodedList, err := protojson.Marshal(listResponse.GetItems()[0].GetStatus())
			Expect(err).ToNot(HaveOccurred(), "role %q", role)
			assertNoPublicOnboardingDetail(string(encodedList), privateValues...)
		}
	}

	conditionTypes := func(conditions []*privatev1.TenantCondition) []privatev1.TenantConditionType {
		types := make([]privatev1.TenantConditionType, 0, len(conditions))
		for _, condition := range conditions {
			types = append(types, condition.GetType())
		}
		return types
	}

	It("Protects public onboarding status writes", func() {
		name := fmt.Sprintf("onboarding-write-%s", uuid.New())
		publicCreate, err := publicClient.Create(ctx, publicv1.TenantsCreateRequest_builder{
			Object: publicv1.Tenant_builder{
				Metadata: &publicv1.Metadata{Name: name},
				Status:   publicv1.TenantStatus_builder{Onboarded: true}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(publicCreate.GetObject().HasStatus()).To(BeFalse())
		Expect(publicCreate.GetObject().GetStatus().GetOnboarded()).To(BeFalse())
		id := publicCreate.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, privateClient, projectsClient, id, name)
		})

		publicUpdate, err := publicClient.Update(ctx, publicv1.TenantsUpdateRequest_builder{
			Object: publicv1.Tenant_builder{
				Id: id,
				Metadata: &publicv1.Metadata{
					Name:   name,
					Labels: map[string]string{"public": "true"},
				},
				Status: publicv1.TenantStatus_builder{Onboarded: false}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(publicUpdate.GetObject().GetMetadata().GetLabels()).
			To(HaveKeyWithValue("public", "true"))

		_, err = publicClient.Update(ctx, publicv1.TenantsUpdateRequest_builder{
			Object: publicv1.Tenant_builder{
				Id:       id,
				Metadata: &publicv1.Metadata{Name: name},
				Status:   publicv1.TenantStatus_builder{}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.onboarded"}},
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(ContainSubstring("OUTPUT_ONLY"))
	})

	It("keeps Tenant reads binary for tenant roles and denies other tenants", func(ctx context.Context) {
		getOrCreateTenantDefaultNetworkClassFixture(ctx)
		adminIdentity := createCatalogItemTenantAdminIdentityFixture(ctx)
		makeDefaultNetworkingReady(ctx, adminIdentity.TenantID, adminIdentity.TenantID)
		setBreakglassOnboardingReady(ctx, adminIdentity.TenantID)
		tenantName := adminIdentity.TenantID
		tenantUserIdentity := createCatalogItemMemberIdentityFixture(ctx, tenantName)
		clients := map[string]publicv1.TenantsClient{
			"tenant-admin": publicv1.NewTenantsClient(adminIdentity.Conn),
			"tenant-user":  publicv1.NewTenantsClient(tenantUserIdentity.Conn),
		}
		idpTenantName, breakGlassUserID := tenantPrivateDetails(ctx, adminIdentity.TenantID)

		By("reporting pending onboarding without private detail")
		waitForStorageOnboarding(ctx, adminIdentity.TenantID,
			"StorageReadyPending", "Waiting for workload storage onboarding to complete", false)
		assertTenantRoleReads(ctx, clients, tenantName, adminIdentity.TenantID, false,
			idpTenantName, breakGlassUserID)

		By("reporting failed onboarding without private detail")
		unsafeMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
		setHubStorageOnboarding(ctx, privateClient, tenantName,
			metav1.ConditionFalse, "UnrecognizedReason", unsafeMessage, time.Now().UTC())
		waitForStorageOnboarding(ctx, adminIdentity.TenantID,
			"OnboardingFailed", "Onboarding failed for an unrecognized reason", false)
		assertTenantRoleReads(ctx, clients, tenantName, adminIdentity.TenantID, false,
			idpTenantName, breakGlassUserID)

		By("reporting successful onboarding without private detail")
		setHubStorageOnboarding(ctx, privateClient, tenantName,
			metav1.ConditionTrue, "StorageReady", "Storage onboarding completed", time.Now().UTC())
		waitForStorageOnboarding(ctx, adminIdentity.TenantID,
			"StorageReady", "Workload storage onboarding completed successfully", true)
		assertTenantRoleReads(ctx, clients, tenantName, adminIdentity.TenantID, true,
			idpTenantName, breakGlassUserID)

		otherTenantName := fmt.Sprintf("onboarding-other-%s", uuid.New())
		otherTenantID := createTenant(ctx, privateClient, otherTenantName)
		waitForTenantSynced(ctx, privateClient, otherTenantID)

		By("denying direct and listed access to another tenant")
		for role, client := range clients {
			_, err := client.Get(ctx, publicv1.TenantsGetRequest_builder{
				Id: otherTenantID,
			}.Build())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue(), "role %q", role)
			Expect(status.Code()).To(Equal(grpccodes.NotFound), "role %q", role)

			otherFilter := fmt.Sprintf("this.metadata.name == %q", otherTenantName)
			listResponse, listErr := client.List(ctx, publicv1.TenantsListRequest_builder{
				Filter: &otherFilter,
			}.Build())
			Expect(listErr).ToNot(HaveOccurred(), "role %q", role)
			Expect(listResponse.GetItems()).To(BeEmpty(), "role %q", role)
		}
	})

	It("gives Cloud Provider Admin sanitized onboarding detail", func(ctx context.Context) {
		adminIdentity := createCatalogItemTenantAdminIdentityFixture(ctx)
		unsafeMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
		setHubStorageOnboarding(ctx, privateClient, adminIdentity.TenantID,
			metav1.ConditionFalse, "UnrecognizedReason", unsafeMessage, time.Now().UTC())
		waitForStorageOnboarding(ctx, adminIdentity.TenantID,
			"OnboardingFailed", "Onboarding failed for an unrecognized reason", false)

		privateGet, err := privateClient.Get(ctx, privatev1.TenantsGetRequest_builder{
			Id: adminIdentity.TenantID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		status := privateGet.GetObject().GetStatus()
		Expect(status.GetOnboarded()).To(BeFalse())
		Expect(status.GetMessage()).To(BeEmpty())
		Expect(status.GetConditions()).To(HaveLen(4))
		Expect(conditionTypes(status.GetConditions())).To(ConsistOf(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		))

		storageCondition := findTenantCondition(
			status.GetConditions(),
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		)
		Expect(storageCondition).ToNot(BeNil())
		Expect(storageCondition.GetReason()).To(Equal("OnboardingFailed"))
		Expect(storageCondition.GetMessage()).To(Equal("Onboarding failed for an unrecognized reason"))

		encoded, err := protojson.Marshal(privateGet.GetObject())
		Expect(err).ToNot(HaveOccurred())
		assertNoUnsafeOnboardingText(string(encoded))
	})

	It("keeps Tenant events notification-only and refreshes current status", func(ctx context.Context) {
		getOrCreateTenantDefaultNetworkClassFixture(ctx)
		adminIdentity := createCatalogItemTenantAdminIdentityFixture(ctx)
		makeDefaultNetworkingReady(ctx, adminIdentity.TenantID, adminIdentity.TenantID)
		setBreakglassOnboardingReady(ctx, adminIdentity.TenantID)
		tenantName := adminIdentity.TenantID
		tenantUserIdentity := createCatalogItemMemberIdentityFixture(ctx, tenantName)
		setHubStorageOnboarding(ctx, privateClient, tenantName,
			metav1.ConditionTrue, "StorageReady", "Storage onboarding completed", time.Now().UTC())
		waitForStorageOnboarding(ctx, adminIdentity.TenantID,
			"StorageReady", "Workload storage onboarding completed successfully", true)
		idpTenantName, breakGlassUserID := tenantPrivateDetails(ctx, adminIdentity.TenantID)

		_, events, watchErrors := startPublicEventsWatch(
			ctx, publicv1.NewEventsClient(tenantUserIdentity.Conn))

		var matchingEvent *publicv1.Event
		attempt := 0
		lastUpdate := time.Time{}
		updateInterval := 250 * time.Millisecond

		Eventually(ctx, func(g Gomega) bool {
			select {
			case event := <-events:
				labels := event.GetTenant().GetMetadata().GetLabels()
				if event.GetTenant().GetId() == adminIdentity.TenantID &&
					strings.HasPrefix(labels["onboarding-event"], "notification-only-") {
					matchingEvent = event
					return true
				}
				return false
			default:
			}

			select {
			case watchErr := <-watchErrors:
				StopTrying("Watch ended before the onboarding event arrived").
					Wrap(watchErr).Now()
				return false
			default:
			}

			if time.Since(lastUpdate) >= updateInterval {
				attempt++
				_, err := privateClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
					Object: privatev1.Tenant_builder{
						Id: adminIdentity.TenantID,
						Metadata: privatev1.Metadata_builder{
							Name: tenantName,
							Labels: map[string]string{
								"onboarding-event": fmt.Sprintf("notification-only-%d", attempt),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
				}.Build())
				if err != nil {
					StopTrying("Tenant metadata update failed").Wrap(err).Now()
				}
				lastUpdate = time.Now()
			}
			return false
		}).WithTimeout(2 * time.Minute).WithPolling(100 * time.Millisecond).Should(BeTrue())

		Expect(matchingEvent.GetTenant().GetStatus().GetOnboarded()).To(BeFalse())
		encodedEvent, err := protojson.Marshal(matchingEvent.GetTenant().GetStatus())
		Expect(err).ToNot(HaveOccurred())
		assertNoPublicOnboardingDetail(string(encodedEvent), idpTenantName, breakGlassUserID)

		freshGet, err := publicv1.NewTenantsClient(tenantUserIdentity.Conn).Get(ctx,
			publicv1.TenantsGetRequest_builder{Id: adminIdentity.TenantID}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(freshGet.GetObject().GetStatus().GetOnboarded()).To(BeTrue())
	})
})
