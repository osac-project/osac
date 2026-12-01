// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Networking workload helpers", func() {
	Describe("BareMetalNetworkAttachment", func() {
		It("builds a subnet attachment with optional security group", func() {
			attachment := BareMetalNetworkAttachment("subnet-1", "sg-1")
			Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
			Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
			Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))

			withoutGroup := BareMetalNetworkAttachment("subnet-2", "")
			Expect(withoutGroup.GetSubnet().GetId()).To(Equal("subnet-2"))
			Expect(withoutGroup.GetSecurityGroups()).To(BeEmpty())
		})
	})

	Describe("ComputeNetworkAttachment", func() {
		It("builds a subnet attachment with optional security group", func() {
			attachment := ComputeNetworkAttachment("subnet-9", "sg-9")
			Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-9"))
			Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
			Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-9"))
		})
	})

	Describe("FindBareMetalInstanceCondition", func() {
		It("returns the matching condition or nil", func() {
			conditions := []*publicv1.BareMetalInstanceCondition{
				publicv1.BareMetalInstanceCondition_builder{
					Type:   publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
					Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
				publicv1.BareMetalInstanceCondition_builder{
					Type:   publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
					Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason: new("NetworkSetupFailed"),
				}.Build(),
			}

			found := FindBareMetalInstanceCondition(
				conditions,
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
			)
			Expect(found).NotTo(BeNil())
			Expect(found.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(found.GetReason()).To(Equal("NetworkSetupFailed"))

			Expect(FindBareMetalInstanceCondition(
				conditions,
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
			)).To(BeNil())
		})
	})
})
