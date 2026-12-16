/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package computeinstance

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const diskRegistrationTestID = "019a0112-3456-7890-abcd-0123456789ab"

var _ = Describe("ComputeInstance disk registration preparation", func() {
	It("maps every persisted disk to a stable Volume request", func() {
		prepared, err := prepareDiskRegistrations(diskRegistrationTestInstance())
		Expect(err).ToNot(HaveOccurred())
		Expect(prepared).To(HaveLen(3))

		expectRequest := func(index int, key, name, tier string, size int64) {
			request := prepared[index].request
			Expect(prepared[index].diskKey).To(Equal(key))
			Expect(request.GetObject().GetMetadata().GetName()).To(Equal(name))
			Expect(request.GetObject().GetMetadata().GetTenant()).To(Equal("tenant-a"))
			Expect(request.GetObject().GetMetadata().GetProject()).To(BeEmpty())
			Expect(request.GetObject().GetSpec().GetStorageTier()).To(Equal(tier))
			Expect(request.GetObject().GetSpec().GetSizeGib()).To(Equal(size))
			Expect(request.GetObject().GetSpec().GetAccessMode()).To(
				Equal(privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE))
			Expect(request.GetObject().GetSpec().GetTopology().GetSegments()).To(Equal(map[string]string{
				"osac.io/node": "osac-volume-registration-pending",
			}))
		}

		expectRequest(0, "boot", "ci-"+diskRegistrationTestID+"-boot", "vm-boot", 40)
		expectRequest(1, "disk-1", "ci-"+diskRegistrationTestID+"-disk-1", "vm-data-fast", 100)
		expectRequest(2, "disk-2", "ci-"+diskRegistrationTestID+"-disk-2", "vm-data-capacity", 250)
	})

	DescribeTable("rejects the complete disk set when any disk is invalid",
		func(mutate func(*privatev1.ComputeInstance)) {
			instance := diskRegistrationTestInstance()
			mutate(instance)

			prepared, err := prepareDiskRegistrations(instance)
			Expect(err).To(HaveOccurred())
			Expect(prepared).To(BeNil())
		},
		Entry("no operator report", func(instance *privatev1.ComputeInstance) {
			instance.GetStatus().SetVolumes(nil)
		}),
		Entry("unresolved additional disk", func(instance *privatev1.ComputeInstance) {
			instance.GetStatus().GetVolumes()[2].SetProvisioner("")
		}),
		Entry("missing boot disk", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().SetBootDisk(nil)
		}),
		Entry("missing boot tier name", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().GetBootDisk().SetStorageTier(privatev1.StorageTierReference_builder{Id: "tier-id"}.Build())
		}),
		Entry("nonpositive boot size", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().GetBootDisk().SetSizeGib(0)
		}),
		Entry("missing additional disk", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().GetAdditionalDisks().SetItems([]*privatev1.ComputeInstanceDisk{nil})
		}),
		Entry("missing additional tier name", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().GetAdditionalDisks().GetItems()[1].SetStorageTier(
				privatev1.StorageTierReference_builder{Id: "tier-id"}.Build())
		}),
		Entry("nonpositive additional size", func(instance *privatev1.ComputeInstance) {
			instance.GetSpec().GetAdditionalDisks().GetItems()[1].SetSizeGib(-1)
		}),
		Entry("Volume name beyond the DNS label limit", func(instance *privatev1.ComputeInstance) {
			instance.SetId(strings.Repeat("a", 54))
		}),
	)

	It("uses the persisted additional-disk list as-is and derives identical names after restart", func() {
		instance := diskRegistrationTestInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		first, err := prepareDiskRegistrations(instance)
		Expect(err).ToNot(HaveOccurred())
		Expect(first).To(HaveLen(1))

		restarted := proto.Clone(instance).(*privatev1.ComputeInstance)
		second, err := prepareDiskRegistrations(restarted)
		Expect(err).ToNot(HaveOccurred())
		Expect(second[0].request.GetObject().GetMetadata().GetName()).To(Equal(
			first[0].request.GetObject().GetMetadata().GetName()))
		Expect(proto.Equal(second[0].request, first[0].request)).To(BeTrue())
	})

	It("reconstructs the complete boot and additional disk requests after restart", func() {
		instance := diskRegistrationTestInstance()
		first, err := prepareDiskRegistrations(instance)
		Expect(err).NotTo(HaveOccurred())

		restarted := proto.Clone(instance).(*privatev1.ComputeInstance)
		second, err := prepareDiskRegistrations(restarted)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(HaveLen(len(first)))
		for index := range first {
			Expect(second[index].diskKey).To(Equal(first[index].diskKey))
			Expect(proto.Equal(second[index].request, first[index].request)).To(BeTrue())
		}
	})

	It("keeps an explicitly empty additional-disk list empty", func() {
		instance := diskRegistrationTestInstance()
		instance.GetSpec().SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{
			Items: []*privatev1.ComputeInstanceDisk{},
		}.Build())

		prepared, err := prepareDiskRegistrations(instance)
		Expect(err).ToNot(HaveOccurred())
		Expect(prepared).To(HaveLen(1))
		Expect(prepared[0].diskKey).To(Equal("boot"))
	})
})

func diskRegistrationTestInstance() *privatev1.ComputeInstance {
	return privatev1.ComputeInstance_builder{
		Id: diskRegistrationTestID,
		Metadata: privatev1.Metadata_builder{
			Tenant:     "tenant-a",
			Project:    "",
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Spec: privatev1.ComputeInstanceSpec_builder{
			BootDisk: privatev1.ComputeInstanceDisk_builder{
				SizeGib:     proto.Int32(40),
				StorageTier: privatev1.StorageTierReference_builder{Id: "boot-tier-id", Name: "vm-boot"}.Build(),
			}.Build(),
			AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{
				Items: []*privatev1.ComputeInstanceDisk{
					privatev1.ComputeInstanceDisk_builder{
						SizeGib:     proto.Int32(100),
						StorageTier: privatev1.StorageTierReference_builder{Id: "fast-tier-id", Name: "vm-data-fast"}.Build(),
					}.Build(),
					privatev1.ComputeInstanceDisk_builder{
						SizeGib:     proto.Int32(250),
						StorageTier: privatev1.StorageTierReference_builder{Id: "capacity-tier-id", Name: "vm-data-capacity"}.Build(),
					}.Build(),
				},
			}.Build(),
		}.Build(),
		Status: privatev1.ComputeInstanceStatus_builder{Volumes: computeInstanceVolumesForTest("", "", "")}.Build(),
	}.Build()
}

func registrationStates(instance *privatev1.ComputeInstance) map[string]privatev1.ComputeInstanceVolumeRegistration_State {
	states := make(map[string]privatev1.ComputeInstanceVolumeRegistration_State)
	for _, registration := range instance.GetStatus().GetVolumeRegistration() {
		states[registration.GetDiskKey()] = registration.GetState()
	}
	return states
}
