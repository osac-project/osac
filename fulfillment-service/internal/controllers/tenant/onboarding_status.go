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

	"google.golang.org/protobuf/types/known/timestamppb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// OnboardingComponent identifies one of the four minimal onboarding
// requirements.
type OnboardingComponent string

const (
	OnboardingComponentNetworking      OnboardingComponent = "networking"
	OnboardingComponentWorkloadStorage OnboardingComponent = "workload_storage"
	OnboardingComponentSecretStorage   OnboardingComponent = "secret_storage"
	OnboardingComponentBreakglass      OnboardingComponent = "breakglass"
)

// OnboardingComponentState is the projected state of one onboarding
// component.
type OnboardingComponentState string

const (
	OnboardingComponentStateSucceeded  OnboardingComponentState = "succeeded"
	OnboardingComponentStateInProgress OnboardingComponentState = "in_progress"
	OnboardingComponentStateFailed     OnboardingComponentState = "failed"
)

// OnboardingAggregateState is the projected state of all onboarding
// components.
type OnboardingAggregateState string

const (
	OnboardingAggregateStateOnBoarded  OnboardingAggregateState = "on_boarded"
	OnboardingAggregateStateInProgress OnboardingAggregateState = "in_progress"
	OnboardingAggregateStateFailed     OnboardingAggregateState = "failed"
)

// OnboardingComponentStatus is the projected state and evidence for one
// onboarding component.
type OnboardingComponentStatus struct {
	Component OnboardingComponent
	State     OnboardingComponentState
	Reason    string
	Message   string
}

// OnboardingAttemptEvidence describes the current persisted attempt for an
// onboarding component.
type OnboardingAttemptEvidence struct {
	ID       string
	Active   bool
	Deadline *timestamppb.Timestamp
}

// TenantOnboardingStatus is the read-time projection of Tenant onboarding
// evidence.
type TenantOnboardingStatus struct {
	Onboarded  bool
	State      OnboardingAggregateState
	Components []OnboardingComponentStatus
}

// TenantOnboardingStatusProjector derives onboarding status from persisted
// Tenant conditions and attempt evidence.
type TenantOnboardingStatusProjector struct{}

var onboardingComponents = []OnboardingComponent{
	OnboardingComponentNetworking,
	OnboardingComponentWorkloadStorage,
	OnboardingComponentSecretStorage,
	OnboardingComponentBreakglass,
}

var onboardingConditionTypes = map[OnboardingComponent]privatev1.TenantConditionType{
	OnboardingComponentNetworking:      privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
	OnboardingComponentWorkloadStorage: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
	OnboardingComponentSecretStorage:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
	OnboardingComponentBreakglass:      privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
}

var onboardingPendingReasons = map[OnboardingComponent]map[string]struct{}{
	OnboardingComponentNetworking: {
		"ResourcesPending": {},
	},
	OnboardingComponentWorkloadStorage: {
		"StorageReadyPending": {},
	},
	OnboardingComponentSecretStorage: {
		"VaultProvisioningPending": {},
	},
	OnboardingComponentBreakglass: {
		"CredentialPersistencePending": {},
	},
}

// NewTenantOnboardingStatusProjector creates a projector for Tenant
// onboarding evidence.
func NewTenantOnboardingStatusProjector() *TenantOnboardingStatusProjector {
	return &TenantOnboardingStatusProjector{}
}

// Project calculates onboarding status without mutating the supplied Tenant.
func (p *TenantOnboardingStatusProjector) Project(
	tenant *privatev1.Tenant,
	attempts map[OnboardingComponent]OnboardingAttemptEvidence,
	now time.Time,
) TenantOnboardingStatus {
	var conditions []*privatev1.TenantCondition
	if tenant != nil {
		conditions = tenant.GetStatus().GetConditions()
	}

	components := make([]OnboardingComponentStatus, 0, len(onboardingComponents))
	var secretStorageState OnboardingComponentState
	for _, component := range onboardingComponents {
		condition := findOnboardingCondition(conditions, onboardingConditionTypes[component])
		state, reason, message := projectOnboardingComponent(
			component,
			condition,
			attempts[component],
			now,
		)
		if component == OnboardingComponentBreakglass &&
			state == OnboardingComponentStateSucceeded &&
			secretStorageState != OnboardingComponentStateSucceeded {
			state, reason, message = breakglassPrerequisiteState(secretStorageState)
		}
		if component == OnboardingComponentSecretStorage {
			secretStorageState = state
		}
		components = append(components, OnboardingComponentStatus{
			Component: component,
			State:     state,
			Reason:    reason,
			Message:   message,
		})
	}

	onboarded, aggregate := aggregateOnboardingComponents(components)
	return TenantOnboardingStatus{
		Onboarded:  onboarded,
		State:      aggregate,
		Components: components,
	}
}

// ClearComputedStatus removes the computed aggregate from a Tenant before it
// is persisted or published.
func (p *TenantOnboardingStatusProjector) ClearComputedStatus(tenant *privatev1.Tenant) {
	if tenant == nil || tenant.GetStatus() == nil {
		return
	}
	tenant.GetStatus().SetOnboarded(false)
}

func breakglassPrerequisiteState(
	secretStorageState OnboardingComponentState,
) (OnboardingComponentState, string, string) {
	if secretStorageState == OnboardingComponentStateInProgress {
		return OnboardingComponentStateInProgress,
			"VaultPrerequisitePending",
			"Secret Storage must succeed before Breakglass"
	}
	return OnboardingComponentStateFailed,
		"VaultPrerequisiteFailed",
		"Secret Storage did not succeed"
}

func findOnboardingCondition(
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

func projectOnboardingComponent(
	component OnboardingComponent,
	condition *privatev1.TenantCondition,
	attempt OnboardingAttemptEvidence,
	now time.Time,
) (OnboardingComponentState, string, string) {
	if condition == nil {
		return OnboardingComponentStateFailed, "EvidenceMissing", "Required onboarding evidence is missing"
	}
	if attempt.Active && attempt.Deadline != nil && !attempt.Deadline.AsTime().After(now) {
		return OnboardingComponentStateFailed, "AttemptExpired", "Onboarding attempt validity deadline passed"
	}
	if condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
		return OnboardingComponentStateSucceeded, condition.GetReason(), condition.GetMessage()
	}
	if attempt.Active {
		return OnboardingComponentStateInProgress, "AttemptActive", "Onboarding attempt is active"
	}
	if condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED {
		return OnboardingComponentStateFailed, condition.GetReason(), condition.GetMessage()
	}
	if isOnboardingPendingReason(component, condition.GetReason()) {
		return OnboardingComponentStateInProgress, condition.GetReason(), condition.GetMessage()
	}
	return OnboardingComponentStateFailed, condition.GetReason(), condition.GetMessage()
}

func isOnboardingPendingReason(component OnboardingComponent, reason string) bool {
	if reason == "" {
		return true
	}
	reasons, ok := onboardingPendingReasons[component]
	if !ok {
		return false
	}
	_, ok = reasons[reason]
	return ok
}

func aggregateOnboardingComponents(
	components []OnboardingComponentStatus,
) (bool, OnboardingAggregateState) {
	var failed, pending bool
	for _, component := range components {
		switch component.State {
		case OnboardingComponentStateSucceeded:
			continue
		case OnboardingComponentStateInProgress:
			pending = true
		case OnboardingComponentStateFailed:
			failed = true
		}
	}
	switch {
	case failed:
		return false, OnboardingAggregateStateFailed
	case pending:
		return false, OnboardingAggregateStateInProgress
	default:
		return true, OnboardingAggregateStateOnBoarded
	}
}
