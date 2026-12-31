/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package utils

import (
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("PrimaryIPAddress", func() {
	DescribeTable("Returns only the address of the primary interface",
		func(status *publicv1.ComputeInstanceStatus, expected string) {
			Expect(PrimaryIPAddress(status)).To(Equal(expected))
		},
		Entry("with several network attachments", publicv1.ComputeInstanceStatus_builder{
			ComputeNetworkAttachmentStatuses: []*publicv1.ComputeNetworkAttachmentStatus{
				publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.0.1.17"}.Build(),
				publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.200.1.9"}.Build(),
			},
		}.Build(), "10.0.1.17"),
		Entry("while only a secondary interface has one", publicv1.ComputeInstanceStatus_builder{
			ComputeNetworkAttachmentStatuses: []*publicv1.ComputeNetworkAttachmentStatus{
				publicv1.ComputeNetworkAttachmentStatus_builder{}.Build(),
				publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.200.1.9"}.Build(),
			},
			Interfaces: []*publicv1.ComputeInstanceInterfaceStatus{
				publicv1.ComputeInstanceInterfaceStatus_builder{Name: "net1", IpAddress: "10.200.1.9"}.Build(),
			},
		}.Build(), ""),
		Entry("without network attachments", publicv1.ComputeInstanceStatus_builder{
			Interfaces: []*publicv1.ComputeInstanceInterfaceStatus{
				publicv1.ComputeInstanceInterfaceStatus_builder{Name: "default", IpAddress: "10.128.0.42"}.Build(),
			},
		}.Build(), "10.128.0.42"),
		Entry("without a status", nil, ""),
	)
})
