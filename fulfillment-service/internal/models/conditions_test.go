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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Model conditions", func() {
	DescribeTable("make exactly the condition of the phase true",
		func(phase string, want publicv1.ModelConditionType) {
			conditions := modelConditionsFromPhase(phase, "SomeReason", "some message")
			Expect(conditions).To(HaveLen(4))
			var trueTypes []publicv1.ModelConditionType
			for _, condition := range conditions {
				if condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE {
					trueTypes = append(trueTypes, condition.GetType())
					Expect(condition.GetReason()).To(Equal("SomeReason"))
					Expect(condition.GetMessage()).To(Equal("some message"))
				} else {
					Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
					Expect(condition.HasReason()).To(BeFalse(), "false condition has a reason")
				}
			}
			Expect(trueTypes).To(Equal([]publicv1.ModelConditionType{want}))
		},
		Entry("pending", modelPhasePending, publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING),
		Entry("ready", modelPhaseReady, publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY),
		Entry("failed", modelPhaseFailed, publicv1.ModelConditionType_MODEL_CONDITION_TYPE_FAILED),
		Entry("partially available", modelPhasePartiallyAvailable, publicv1.ModelConditionType_MODEL_CONDITION_TYPE_DEGRADED),
	)

	It("has no conditions without a phase", func() {
		Expect(modelConditionsFromPhase("", "", "")).To(BeNil())
	})

	It("keeps the transition time of conditions whose status didn't change", func() {
		before := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		now := before.Add(time.Hour)
		previous := ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, "NotReady", "")
		for _, condition := range previous {
			condition.SetLastTransitionTime(timestamppb.New(before))
		}
		current := ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY, "Ready", "")

		PreserveModelConditionTransitions(previous, current, now)

		times := map[publicv1.ModelConditionType]time.Time{}
		for _, condition := range current {
			times[condition.GetType()] = condition.GetLastTransitionTime().AsTime()
		}
		Expect(times).To(Equal(map[publicv1.ModelConditionType]time.Time{
			publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING: now,
			publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY:       now,
			publicv1.ModelConditionType_MODEL_CONDITION_TYPE_FAILED:      before,
			publicv1.ModelConditionType_MODEL_CONDITION_TYPE_DEGRADED:    before,
		}))
	})
})
