/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package models

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Internal phases of a model, calculated from the catalog observations. They decide which model condition is true.
const (
	modelPhasePending            = "MODEL_PHASE_PENDING"
	modelPhaseReady              = "MODEL_PHASE_READY"
	modelPhaseFailed             = "MODEL_PHASE_FAILED"
	modelPhasePartiallyAvailable = "MODEL_PHASE_PARTIALLY_AVAILABLE"
)

// modelConditionTypes are the conditions that the status of a model always contains, in this order.
var modelConditionTypes = []publicv1.ModelConditionType{
	publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING,
	publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY,
	publicv1.ModelConditionType_MODEL_CONDITION_TYPE_FAILED,
	publicv1.ModelConditionType_MODEL_CONDITION_TYPE_DEGRADED,
}

// ModelConditions returns the conditions of a model where only the given type is true, with the given reason and
// message. The other conditions are false, without reason or message. Transition times are left unset: see
// PreserveModelConditionTransitions.
func ModelConditions(trueType publicv1.ModelConditionType, reason, message string) []*publicv1.ModelCondition {
	result := make([]*publicv1.ModelCondition, 0, len(modelConditionTypes))
	for _, conditionType := range modelConditionTypes {
		condition := publicv1.ModelCondition_builder{
			Type:   conditionType,
			Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
		}.Build()
		if conditionType == trueType {
			condition.SetStatus(publicv1.ConditionStatus_CONDITION_STATUS_TRUE)
			if reason != "" {
				condition.SetReason(reason)
			}
			if message != "" {
				condition.SetMessage(message)
			}
		}
		result = append(result, condition)
	}
	return result
}

// PrivateModelConditions is ModelConditions for the private API.
func PrivateModelConditions(trueType privatev1.ModelConditionType, reason, message string) []*privatev1.ModelCondition {
	public := ModelConditions(publicv1.ModelConditionType(trueType), reason, message)
	result := make([]*privatev1.ModelCondition, len(public))
	for i, condition := range public {
		result[i] = privatev1.ModelCondition_builder{
			Type:    privatev1.ModelConditionType(condition.GetType()),
			Status:  privatev1.ConditionStatus(condition.GetStatus()),
			Reason:  condition.Reason,
			Message: condition.Message,
		}.Build()
	}
	return result
}

// modelConditionsFromPhase returns the conditions for an internal phase. It returns nil when there is no phase.
func modelConditionsFromPhase(phase, reason, message string) []*publicv1.ModelCondition {
	switch phase {
	case "":
		return nil
	case modelPhaseReady:
		return ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY, reason, message)
	case modelPhasePartiallyAvailable:
		return ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_DEGRADED, reason, message)
	case modelPhaseFailed:
		return ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_FAILED, reason, message)
	default:
		return ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, reason, message)
	}
}

// PreserveModelConditionTransitions sets the transition times of the current conditions: a condition whose status
// didn't change keeps the time of the previous condition of the same type, and the others get the given time.
func PreserveModelConditionTransitions(previous, current []*publicv1.ModelCondition, now time.Time) {
	for _, condition := range current {
		condition.SetLastTransitionTime(timestamppb.New(now))
		for _, old := range previous {
			if old.GetType() == condition.GetType() && old.GetStatus() == condition.GetStatus() && old.HasLastTransitionTime() {
				condition.SetLastTransitionTime(old.GetLastTransitionTime())
				break
			}
		}
	}
}

// ModelConditionTrue returns the true condition of a model, or nil if there is none.
func ModelConditionTrue(conditions []*publicv1.ModelCondition) *publicv1.ModelCondition {
	for _, condition := range conditions {
		if condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE {
			return condition
		}
	}
	return nil
}
