/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package tenant

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Tenant onboarding status projector", func() {
	var projector *TenantOnboardingStatusProjector

	BeforeEach(func() {
		projector = NewTenantOnboardingStatusProjector()
	})

	condition := func(
		conditionType privatev1.TenantConditionType,
		status privatev1.ConditionStatus,
		reason string,
	) *privatev1.TenantCondition {
		return privatev1.TenantCondition_builder{
			Type:   conditionType,
			Status: status,
			Reason: &reason,
		}.Build()
	}

	tenantWith := func(conditions ...*privatev1.TenantCondition) *privatev1.Tenant {
		return privatev1.Tenant_builder{
			Status: privatev1.TenantStatus_builder{
				Conditions: conditions,
			}.Build(),
		}.Build()
	}

	successfulConditions := func() []*privatev1.TenantCondition {
		return []*privatev1.TenantCondition{
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				"AllResourcesReady",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				"StorageReady",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				"NamespaceReady",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				"CredentialsReady",
			),
		}
	}

	componentState := func(
		status TenantOnboardingStatus,
		component OnboardingComponent,
	) OnboardingComponentState {
		for _, item := range status.Components {
			if item.Component == component {
				return item.State
			}
		}
		Fail("component not found: " + string(component))
		return ""
	}

	DescribeTable("maps every onboarding component status",
		func(
			component OnboardingComponent,
			conditionType privatev1.TenantConditionType,
			conditionStatus privatev1.ConditionStatus,
			reason string,
			wantComponent OnboardingComponentState,
			wantAggregate OnboardingAggregateState,
		) {
			conditions := successfulConditions()
			replaced := false
			for i, current := range conditions {
				if current.GetType() == conditionType {
					conditions[i] = condition(conditionType, conditionStatus, reason)
					replaced = true
					break
				}
			}
			Expect(replaced).To(BeTrue())

			status := projector.Project(tenantWith(conditions...), nil, time.Now())

			Expect(componentState(status, component)).To(Equal(wantComponent))
			Expect(status.State).To(Equal(wantAggregate))
			Expect(status.Onboarded).
				To(Equal(wantAggregate == OnboardingAggregateStateOnBoarded))
		},
		Entry(
			"networking succeeds",
			OnboardingComponentNetworking,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			"AllResourcesReady",
			OnboardingComponentStateSucceeded,
			OnboardingAggregateStateOnBoarded,
		),
		Entry(
			"networking is pending",
			OnboardingComponentNetworking,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ResourcesPending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"networking is unavailable",
			OnboardingComponentNetworking,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"NetworkingStatusUnknown",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"networking failed",
			OnboardingComponentNetworking,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ResourceFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"workload storage succeeds",
			OnboardingComponentWorkloadStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			"StorageReady",
			OnboardingComponentStateSucceeded,
			OnboardingAggregateStateOnBoarded,
		),
		Entry(
			"workload storage is pending",
			OnboardingComponentWorkloadStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"StorageReadyPending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"workload storage is unavailable",
			OnboardingComponentWorkloadStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"StorageReadyStatusUnknown",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"workload storage failed",
			OnboardingComponentWorkloadStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"StorageReadyFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"Secret Storage succeeds",
			OnboardingComponentSecretStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			"NamespaceReady",
			OnboardingComponentStateSucceeded,
			OnboardingAggregateStateOnBoarded,
		),
		Entry(
			"Secret Storage is pending",
			OnboardingComponentSecretStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"VaultProvisioningPending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"Secret Storage is unavailable",
			OnboardingComponentSecretStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"VaultStatusUnknown",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"Secret Storage failed",
			OnboardingComponentSecretStorage,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ProvisionFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"Breakglass succeeds",
			OnboardingComponentBreakglass,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			"CredentialsReady",
			OnboardingComponentStateSucceeded,
			OnboardingAggregateStateOnBoarded,
		),
		Entry(
			"Breakglass is pending",
			OnboardingComponentBreakglass,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"CredentialPersistencePending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"Breakglass is unavailable",
			OnboardingComponentBreakglass,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"CredentialPersistenceStatusUnknown",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
		Entry(
			"Breakglass failed",
			OnboardingComponentBreakglass,
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"CredentialPersistenceFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
	)

	It("maps four successful components to On-Boarded", func() {
		status := projector.Project(tenantWith(successfulConditions()...), nil, time.Now())

		Expect(status.Onboarded).To(BeTrue())
		Expect(status.State).To(Equal(OnboardingAggregateStateOnBoarded))
		Expect(status.Components).To(HaveLen(4))
		Expect(componentState(status, OnboardingComponentNetworking)).
			To(Equal(OnboardingComponentStateSucceeded))
		Expect(componentState(status, OnboardingComponentWorkloadStorage)).
			To(Equal(OnboardingComponentStateSucceeded))
		Expect(componentState(status, OnboardingComponentSecretStorage)).
			To(Equal(OnboardingComponentStateSucceeded))
		Expect(componentState(status, OnboardingComponentBreakglass)).
			To(Equal(OnboardingComponentStateSucceeded))
	})

	It("keeps all-success projection independent of component order", func() {
		originalComponents := append([]onboardingComponentDefinition{}, onboardingComponents...)
		DeferCleanup(func() {
			onboardingComponents = originalComponents
		})
		onboardingComponents = []onboardingComponentDefinition{
			{
				component:     OnboardingComponentBreakglass,
				conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
				pendingReason: "CredentialPersistencePending",
			},
			{
				component:     OnboardingComponentSecretStorage,
				conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
				pendingReason: "VaultProvisioningPending",
			},
			{
				component:     OnboardingComponentWorkloadStorage,
				conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
				pendingReason: "StorageReadyPending",
			},
			{
				component:     OnboardingComponentNetworking,
				conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
				pendingReason: "ResourcesPending",
			},
		}

		status := projector.Project(tenantWith(successfulConditions()...), nil, time.Now())

		Expect(status.Onboarded).To(BeTrue())
		Expect(status.State).To(Equal(OnboardingAggregateStateOnBoarded))
		Expect(componentState(status, OnboardingComponentBreakglass)).
			To(Equal(OnboardingComponentStateSucceeded))
		Expect(componentState(status, OnboardingComponentSecretStorage)).
			To(Equal(OnboardingComponentStateSucceeded))
	})

	It("gives failure precedence over progress", func() {
		conditions := successfulConditions()
		conditions[1] = condition(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"StorageReadyPending",
		)
		conditions[3] = condition(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"CredentialPersistenceFailed",
		)

		status := projector.Project(tenantWith(conditions...), nil, time.Now())

		Expect(status.Onboarded).To(BeFalse())
		Expect(status.State).To(Equal(OnboardingAggregateStateFailed))
		Expect(componentState(status, OnboardingComponentWorkloadStorage)).
			To(Equal(OnboardingComponentStateInProgress))
		Expect(componentState(status, OnboardingComponentBreakglass)).
			To(Equal(OnboardingComponentStateFailed))
	})

	DescribeTable("separates pending from unavailable evidence",
		func(
			storageStatus privatev1.ConditionStatus,
			storageReason string,
			want OnboardingComponentState,
			wantAggregate OnboardingAggregateState,
		) {
			conditions := successfulConditions()
			conditions[1] = condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
				storageStatus,
				storageReason,
			)

			status := projector.Project(tenantWith(conditions...), nil, time.Now())

			Expect(status.State).To(Equal(wantAggregate))
			Expect(componentState(status, OnboardingComponentWorkloadStorage)).To(Equal(want))
			Expect(status.Onboarded).To(BeFalse())
		},
		Entry(
			"pending",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"StorageReadyPending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"unavailable",
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"StorageReadyStatusUnknown",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
	)

	DescribeTable("requires Breakglass evidence independently from Vault",
		func(
			breakglassStatus privatev1.ConditionStatus,
			breakglassReason string,
			want OnboardingComponentState,
			wantAggregate OnboardingAggregateState,
		) {
			conditions := successfulConditions()
			conditions[3] = condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
				breakglassStatus,
				breakglassReason,
			)

			status := projector.Project(tenantWith(conditions...), nil, time.Now())

			Expect(componentState(status, OnboardingComponentSecretStorage)).
				To(Equal(OnboardingComponentStateSucceeded))
			Expect(componentState(status, OnboardingComponentBreakglass)).To(Equal(want))
			Expect(status.State).To(Equal(wantAggregate))
		},
		Entry(
			"pending credential persistence",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"CredentialPersistencePending",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"failed credential persistence",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"CredentialPersistenceFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
	)

	DescribeTable("prevents Breakglass success until Secret Storage succeeds",
		func(
			vaultStatus privatev1.ConditionStatus,
			vaultReason string,
			wantBreakglass OnboardingComponentState,
			wantAggregate OnboardingAggregateState,
		) {
			conditions := successfulConditions()
			conditions[2] = condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
				vaultStatus,
				vaultReason,
			)

			status := projector.Project(tenantWith(conditions...), nil, time.Now())

			Expect(componentState(status, OnboardingComponentSecretStorage)).
				To(Not(Equal(OnboardingComponentStateSucceeded)))
			Expect(componentState(status, OnboardingComponentBreakglass)).To(Equal(wantBreakglass))
			Expect(status.State).To(Equal(wantAggregate))
			Expect(status.Onboarded).To(BeFalse())
		},
		Entry(
			"pending Vault prerequisite",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"",
			OnboardingComponentStateInProgress,
			OnboardingAggregateStateInProgress,
		),
		Entry(
			"failed Vault prerequisite",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ProvisionFailed",
			OnboardingComponentStateFailed,
			OnboardingAggregateStateFailed,
		),
	)

	It("keeps a failed attempt failed until a newer active attempt starts", func() {
		conditions := successfulConditions()
		conditions[0] = condition(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ResourceFailed",
		)
		tenant := tenantWith(conditions...)
		now := time.Now()

		failed := projector.Project(tenant, nil, now)
		Expect(componentState(failed, OnboardingComponentNetworking)).
			To(Equal(OnboardingComponentStateFailed))

		active := projector.Project(tenant, map[OnboardingComponent]OnboardingAttemptEvidence{
			OnboardingComponentNetworking: {
				ID:       "attempt-2",
				Active:   true,
				Deadline: timestamppb.New(now.Add(time.Minute)),
			},
		}, now)
		Expect(componentState(active, OnboardingComponentNetworking)).
			To(Equal(OnboardingComponentStateInProgress))
	})

	It("projects an expired active attempt as unavailable without mutating the tenant", func() {
		conditions := successfulConditions()
		conditions[0] = condition(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ResourcesPending",
		)
		tenant := tenantWith(conditions...)
		now := time.Now()
		attempts := map[OnboardingComponent]OnboardingAttemptEvidence{
			OnboardingComponentNetworking: {
				ID:       "attempt-1",
				Active:   true,
				Deadline: timestamppb.New(now.Add(-time.Minute)),
			},
		}

		status := projector.Project(tenant, attempts, now)

		Expect(status.Onboarded).To(BeFalse())
		Expect(status.State).To(Equal(OnboardingAggregateStateFailed))
		Expect(componentState(status, OnboardingComponentNetworking)).
			To(Equal(OnboardingComponentStateFailed))
		Expect(tenant.GetStatus().GetOnboarded()).To(BeFalse())
	})

	It("treats an expired active attempt as failed when its condition is true", func() {
		tenant := tenantWith(successfulConditions()...)
		now := time.Now()
		attempts := map[OnboardingComponent]OnboardingAttemptEvidence{
			OnboardingComponentNetworking: {
				ID:       "attempt-1",
				Active:   true,
				Deadline: timestamppb.New(now.Add(-time.Minute)),
			},
		}

		status := projector.Project(tenant, attempts, now)

		Expect(status.Onboarded).To(BeFalse())
		Expect(status.State).To(Equal(OnboardingAggregateStateFailed))
		Expect(componentState(status, OnboardingComponentNetworking)).
			To(Equal(OnboardingComponentStateFailed))
	})

	It("treats unavailable evidence as failed during an active attempt", func() {
		conditions := successfulConditions()
		conditions[3] = condition(
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
			"CredentialPersistenceStatusUnknown",
		)
		now := time.Now()
		attempts := map[OnboardingComponent]OnboardingAttemptEvidence{
			OnboardingComponentBreakglass: {
				ID:       "attempt-1",
				Active:   true,
				Deadline: timestamppb.New(now.Add(time.Minute)),
			},
		}

		status := projector.Project(tenantWith(conditions...), attempts, now)

		Expect(componentState(status, OnboardingComponentBreakglass)).
			To(Equal(OnboardingComponentStateFailed))
		Expect(status.State).To(Equal(OnboardingAggregateStateFailed))
		Expect(status.Onboarded).To(BeFalse())
	})

	It("maps missing required evidence to failed", func() {
		conditions := successfulConditions()[:3]

		status := projector.Project(tenantWith(conditions...), nil, time.Now())

		Expect(status.Onboarded).To(BeFalse())
		Expect(status.State).To(Equal(OnboardingAggregateStateFailed))
		Expect(componentState(status, OnboardingComponentBreakglass)).
			To(Equal(OnboardingComponentStateFailed))
	})

	It("treats a false condition with an empty reason as initial pending work", func() {
		conditions := []*privatev1.TenantCondition{
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"",
			),
			condition(
				privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"",
			),
		}

		status := projector.Project(tenantWith(conditions...), nil, time.Now())

		Expect(status.State).To(Equal(OnboardingAggregateStateInProgress))
		Expect(status.Onboarded).To(BeFalse())
	})
})
