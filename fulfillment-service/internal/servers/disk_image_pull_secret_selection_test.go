/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("DiskImage pull-secret selection", func() {
	It("retains the canonical DiskImage reference for a new VM", func() {
		candidate := privatev1.ComputeInstance_builder{}.Build()
		selected := privatev1.SecretReference_builder{
			Id: "secret-a", Name: "registry-a", Project: "images", Tenant: "tenant-a",
		}.Build()
		diskImage := privatev1.DiskImage_builder{
			Spec: privatev1.DiskImageSpec_builder{PullSecret: selected}.Build(),
		}.Build()

		recordDiskImagePullSecretSelection(candidate, diskImage)

		status := candidate.GetStatus()
		Expect(status.GetDiskImagePullSecretSelectionRecorded()).To(BeTrue())
		Expect(status.GetPullSecretCopyNeeded()).To(BeTrue())
		Expect(status.GetDiskImagePullSecret()).To(Equal(selected))
	})

	It("records an explicit no-secret choice", func() {
		candidate := privatev1.ComputeInstance_builder{}.Build()
		diskImage := privatev1.DiskImage_builder{Spec: privatev1.DiskImageSpec_builder{}.Build()}.Build()

		recordDiskImagePullSecretSelection(candidate, diskImage)

		status := candidate.GetStatus()
		Expect(status.GetDiskImagePullSecretSelectionRecorded()).To(BeTrue())
		Expect(status.GetPullSecretCopyNeeded()).To(BeFalse())
		Expect(status.GetDiskImagePullSecret()).To(BeNil())
	})
})
