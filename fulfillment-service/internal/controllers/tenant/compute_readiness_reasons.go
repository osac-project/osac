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
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type computeReadinessReasonKey struct {
	Status privatev1.ConditionStatus
	Reason string
}

var computeReadinessMessages = map[computeReadinessReasonKey]string{
	{Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE, Reason: "InfrastructureReady"}:           "Tenant compute infrastructure is ready on all participating hubs",
	{Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: "InfrastructurePending"}:        "Tenant compute infrastructure is still being prepared",
	{Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: "InfrastructureFailed"}:         "Tenant compute infrastructure preparation failed",
	{Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: "InfrastructureDeleting"}:       "Tenant compute infrastructure is being removed",
	{Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: "InfrastructureNotProvisioned"}: "Tenant compute infrastructure has not been provisioned",
}

const genericComputeReadinessReason = "InfrastructureStatusUnknown"

// ProjectComputeReadinessCondition returns a sanitized compute-readiness
// condition, or nil when no compute evidence is stored.
func ProjectComputeReadinessCondition(tenant *privatev1.Tenant) *privatev1.TenantCondition {
	source := findOnboardingCondition(
		tenant.GetStatus().GetConditions(),
		privatev1.TenantConditionType_TENANT_CONDITION_TYPE_COMPUTE_INFRASTRUCTURE_READY,
	)
	if source == nil {
		return nil
	}

	reason, message := approvedComputeReadinessReason(source.GetStatus(), source.GetReason())
	return privatev1.TenantCondition_builder{
		Type:               source.GetType(),
		Status:             source.GetStatus(),
		Reason:             &reason,
		Message:            &message,
		LastTransitionTime: source.GetLastTransitionTime(),
	}.Build()
}

func approvedComputeReadinessReason(
	status privatev1.ConditionStatus,
	reason string,
) (string, string) {
	if message, ok := computeReadinessMessages[computeReadinessReasonKey{
		Status: status,
		Reason: reason,
	}]; ok {
		return reason, message
	}
	return genericComputeReadinessReason, "Tenant compute infrastructure readiness could not be determined"
}
