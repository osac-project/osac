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

// TenantOnboardingStatus is the controller-time projection of Tenant
// onboarding evidence.
type TenantOnboardingStatus struct {
	Onboarded  bool
	State      OnboardingAggregateState
	Components []OnboardingComponentStatus
}

// TenantOnboardingStatusProjector derives onboarding status from persisted
// Tenant conditions and attempt evidence.
type TenantOnboardingStatusProjector struct{}

type onboardingComponentDefinition struct {
	component     OnboardingComponent
	conditionType privatev1.TenantConditionType
	pendingReason string
}

var onboardingComponents = []onboardingComponentDefinition{
	{
		component:     OnboardingComponentNetworking,
		conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		pendingReason: "ResourcesPending",
	},
	{
		component:     OnboardingComponentWorkloadStorage,
		conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		pendingReason: "StorageReadyPending",
	},
	{
		component:     OnboardingComponentSecretStorage,
		conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		pendingReason: "VaultProvisioningPending",
	},
	{
		component:     OnboardingComponentBreakglass,
		conditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		pendingReason: "CredentialPersistencePending",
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
	status, _ := p.projectOnboarding(tenant, attempts, now)
	return status
}

// ProjectConditions returns the four approved private onboarding conditions.
func (p *TenantOnboardingStatusProjector) ProjectConditions(
	tenant *privatev1.Tenant,
	now time.Time,
) []*privatev1.TenantCondition {
	status, sources := p.projectOnboarding(tenant, nil, now)

	projected := make([]*privatev1.TenantCondition, 0, len(onboardingComponents))
	for i, definition := range onboardingComponents {
		source := sources[i]
		component := status.Components[i]
		conditionStatus := projectedConditionStatus(source, component.State)
		transition := projectedTransitionTime(source, conditionStatus)
		projected = append(projected, privatev1.TenantCondition_builder{
			Type:               definition.conditionType,
			Status:             conditionStatus,
			Reason:             &component.Reason,
			Message:            &component.Message,
			LastTransitionTime: transition,
		}.Build())
	}
	return projected
}

func (p *TenantOnboardingStatusProjector) projectOnboarding(
	tenant *privatev1.Tenant,
	attempts map[OnboardingComponent]OnboardingAttemptEvidence,
	now time.Time,
) (TenantOnboardingStatus, []*privatev1.TenantCondition) {
	var sourceConditions []*privatev1.TenantCondition
	if tenant != nil {
		sourceConditions = tenant.GetStatus().GetConditions()
	}

	components := make([]OnboardingComponentStatus, 0, len(onboardingComponents))
	sources := make([]*privatev1.TenantCondition, 0, len(onboardingComponents))
	for _, definition := range onboardingComponents {
		source := findOnboardingCondition(sourceConditions, definition.conditionType)
		state, reason, message := projectOnboardingComponent(
			definition,
			source,
			attempts[definition.component],
			now,
		)
		components = append(components, OnboardingComponentStatus{
			Component: definition.component,
			State:     state,
			Reason:    reason,
			Message:   message,
		})
		sources = append(sources, source)
	}
	applyBreakglassPrerequisite(components)

	onboarded, aggregate := aggregateOnboardingComponents(components)
	status := TenantOnboardingStatus{
		Onboarded:  onboarded,
		State:      aggregate,
		Components: components,
	}
	return status, sources
}

func projectedTransitionTime(
	source *privatev1.TenantCondition,
	status privatev1.ConditionStatus,
) *timestamppb.Timestamp {
	if source == nil || source.GetStatus() != status {
		return nil
	}
	return source.GetLastTransitionTime()
}

func projectedConditionStatus(
	source *privatev1.TenantCondition,
	state OnboardingComponentState,
) privatev1.ConditionStatus {
	switch state {
	case OnboardingComponentStateSucceeded:
		return privatev1.ConditionStatus_CONDITION_STATUS_TRUE
	case OnboardingComponentStateInProgress:
		return privatev1.ConditionStatus_CONDITION_STATUS_FALSE
	case OnboardingComponentStateFailed:
		if source != nil && source.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
			return source.GetStatus()
		}
		return privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED
	default:
		return privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED
	}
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

func applyBreakglassPrerequisite(components []OnboardingComponentStatus) {
	secretStorageIndex := -1
	breakglassIndex := -1
	for i, component := range components {
		switch component.Component {
		case OnboardingComponentSecretStorage:
			secretStorageIndex = i
		case OnboardingComponentBreakglass:
			breakglassIndex = i
		}
	}
	if secretStorageIndex < 0 || breakglassIndex < 0 {
		return
	}
	if components[breakglassIndex].State != OnboardingComponentStateSucceeded ||
		components[secretStorageIndex].State == OnboardingComponentStateSucceeded {
		return
	}
	state, reason, message := breakglassPrerequisiteState(components[secretStorageIndex].State)
	components[breakglassIndex].State = state
	components[breakglassIndex].Reason = reason
	components[breakglassIndex].Message = message
}

func pendingOnboardingReason(conditionType privatev1.TenantConditionType) string {
	for _, definition := range onboardingComponents {
		if definition.conditionType == conditionType {
			return definition.pendingReason
		}
	}
	return ""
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
	definition onboardingComponentDefinition,
	condition *privatev1.TenantCondition,
	attempt OnboardingAttemptEvidence,
	now time.Time,
) (OnboardingComponentState, string, string) {
	if condition == nil {
		definition := syntheticOnboardingReason("EvidenceMissing")
		return definition.State, definition.Reason, definition.Message
	}
	if attempt.Active && attempt.Deadline != nil && !attempt.Deadline.AsTime().After(now) {
		definition := syntheticOnboardingReason("AttemptExpired")
		return definition.State, definition.Reason, definition.Message
	}
	reason := condition.GetReason()
	if condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_FALSE && reason == "" {
		reason = definition.pendingReason
	}
	if attempt.Active && condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_FALSE {
		definition := syntheticOnboardingReason("AttemptActive")
		return definition.State, definition.Reason, definition.Message
	}
	approved := approvedOnboardingReason(
		definition.conditionType,
		condition.GetStatus(),
		reason,
	)
	return approved.State, approved.Reason, approved.Message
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
