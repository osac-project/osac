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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	apiMeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func setHubStorageOnboarding(
	ctx context.Context,
	tenants privatev1.TenantsClient,
	tenant string,
	status metav1.ConditionStatus,
	reason, message string,
	transition time.Time,
) {
	key := crclient.ObjectKey{Namespace: hubNamespace, Name: tenant}
	Eventually(func(g Gomega) {
		object := &osacv1alpha1.Tenant{}
		g.Expect(tool.KubeClient().Get(ctx, key, object)).To(Succeed())
		object.Status.Phase = osacv1alpha1.TenantPhaseReady
		apiMeta.SetStatusCondition(&object.Status.Conditions, metav1.Condition{
			Type:               string(osacv1alpha1.TenantConditionStorageReady),
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastTransitionTime: metav1.NewTime(transition),
		})
		g.Expect(tool.KubeClient().Status().Update(ctx, object)).To(Succeed())
	}, time.Minute, time.Second).Should(Succeed())

	_, err := tenants.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: tenant}.Build())
	Expect(err).NotTo(HaveOccurred())
}

var _ = Describe("Tenant storage onboarding feedback", Label("area:storage"), func() {
	It("projects and retains operator storage conditions through signaling and reads", func(ctx context.Context) {
		const conditionType = privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY
		adminTenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		controllerTenants := privatev1.NewTenantsClient(tool.InternalView().ControllerConn())
		projects := privatev1.NewProjectsClient(tool.InternalView().AdminConn())
		name := fmt.Sprintf("test-storage-%s", uuid.New())
		id := createTenant(ctx, adminTenants, name)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, adminTenants, projects, id, name)
		})
		waitForTenantSynced(ctx, adminTenants, id)

		expectCondition := func(
			status privatev1.ConditionStatus,
			reason, message string,
			transition time.Time,
		) {
			Eventually(func(g Gomega) {
				response, err := controllerTenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
				g.Expect(err).NotTo(HaveOccurred())
				object := response.GetObject()
				g.Expect(object.GetStatus().GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))
				condition := findTenantCondition(object.GetStatus().GetConditions(), conditionType)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.GetStatus()).To(Equal(status))
				g.Expect(condition.GetReason()).To(Equal(reason))
				g.Expect(condition.GetMessage()).To(Equal(message))
				if !transition.IsZero() {
					g.Expect(condition.GetLastTransitionTime()).NotTo(BeNil())
					g.Expect(condition.GetLastTransitionTime().AsTime()).To(Equal(transition))
				}
				vault := findTenantCondition(
					object.GetStatus().GetConditions(),
					privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
				)
				g.Expect(vault).NotTo(BeNil())
				g.Expect(vault.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			}, time.Minute, time.Second).Should(Succeed())
		}

		By("Keeping absent operator storage evidence incomplete")
		expectCondition(
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"StorageReadyPending",
			"Waiting for workload storage onboarding to complete",
			time.Time{},
		)

		cases := []struct {
			source       metav1.ConditionStatus
			sourceReason string
			want         privatev1.ConditionStatus
			wantReason   string
			wantMessage  string
		}{
			{
				source:       metav1.ConditionFalse,
				sourceReason: "NotFound",
				want:         privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				wantReason:   "StorageResourcesMissing",
				wantMessage:  "Required workload storage resources are missing",
			},
			{
				source:       metav1.ConditionUnknown,
				sourceReason: "StorageReadyStatusUnknown",
				want:         privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
				wantReason:   "StorageReadyStatusUnknown",
				wantMessage:  "Workload storage onboarding status is unknown",
			},
			{
				source:       metav1.ConditionTrue,
				sourceReason: "Found",
				want:         privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				wantReason:   "StorageReady",
				wantMessage:  "Workload storage onboarding completed successfully",
			},
		}
		for i, test := range cases {
			By(fmt.Sprintf("Projecting operator condition %s", test.source))
			transition := time.Now().UTC().Truncate(time.Second).
				Add(time.Duration(i-3) * time.Hour)
			setHubStorageOnboarding(ctx, adminTenants, name,
				test.source, test.sourceReason, "", transition)
			expectCondition(test.want, test.wantReason, test.wantMessage,
				transition)

			By("Reading the persisted condition again through a fresh API request")
			expectCondition(test.want, test.wantReason, test.wantMessage,
				transition)

		}

		By("Mapping an unrecognized operator reason to the generic failure")
		unknownTransition := time.Now().UTC().Truncate(time.Second)
		setHubStorageOnboarding(ctx, adminTenants, name,
			metav1.ConditionFalse, "UnrecognizedReason",
			"https://backend.example.test/response?token=fixtureUnsafeMessage",
			unknownTransition)
		expectCondition(
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"OnboardingFailed",
			"Onboarding failed for an unrecognized reason",
			unknownTransition,
		)
	})
})
