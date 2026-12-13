/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	secureBootUnspecified = privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED
	secureBootDisabled    = privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED
	secureBootPreferred   = privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
	secureBootRequired    = privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED
)

func secureBootDeclaration(state string) *bool {
	switch state {
	case "true":
		return new(true)
	case "false":
		return new(false)
	case "absent":
		return nil
	default:
		panic("unknown Secure Boot declaration state: " + state)
	}
}

func secureBootResources(hardwareState, imageState, imageTenant string) (*privatev1.BareMetalInstanceType, *privatev1.DiskImage) {
	instanceType := privatev1.BareMetalInstanceType_builder{
		Id:       "type-id",
		Metadata: privatev1.Metadata_builder{Name: "type-name", Tenant: auth.SharedTenant}.Build(),
		Spec: privatev1.BareMetalInstanceTypeSpec_builder{
			Hardware: privatev1.BareMetalHardwareSpec_builder{
				UefiSecureBootSupported: secureBootDeclaration(hardwareState),
			}.Build(),
		}.Build(),
	}.Build()
	diskImage := privatev1.DiskImage_builder{
		Id:       "image-id",
		Metadata: privatev1.Metadata_builder{Name: "image-name", Tenant: imageTenant}.Build(),
		Spec: privatev1.DiskImageSpec_builder{
			UefiSecureBootCompatible: secureBootDeclaration(imageState),
		}.Build(),
	}.Build()
	return instanceType, diskImage
}

var _ = Describe("BareMetalInstance Secure Boot resolution", func() {
	DescribeTable("canonicalizes the user intention",
		func(input, expected privatev1.BareMetalInstanceSecureBootIntention) {
			Expect(canonicalBareMetalSecureBootIntention(input)).To(Equal(expected))
		},
		Entry("omitted to preferred", secureBootUnspecified, secureBootPreferred),
		Entry("disabled unchanged", secureBootDisabled, secureBootDisabled),
		Entry("preferred unchanged", secureBootPreferred, secureBootPreferred),
		Entry("required unchanged", secureBootRequired, secureBootRequired),
	)

	DescribeTable("resolves every successful declaration combination",
		func(intention privatev1.BareMetalInstanceSecureBootIntention, hardwareState, imageState string,
			expected privatev1.BareMetalInstanceSecureBootIntention) {
			instanceType, diskImage := secureBootResources(hardwareState, imageState, auth.SharedTenant)
			policy, err := resolveBareMetalSecureBootPolicy(intention, instanceType, diskImage)
			Expect(err).NotTo(HaveOccurred())
			Expect(policy).To(Equal(expected))
			Expect(policy).NotTo(Equal(secureBootUnspecified))
		},
		Entry("required with supported hardware and compatible image", secureBootRequired, "true", "true", secureBootRequired),
		Entry("preferred with true and true", secureBootPreferred, "true", "true", secureBootPreferred),
		Entry("preferred with true and false", secureBootPreferred, "true", "false", secureBootDisabled),
		Entry("preferred with true and absent", secureBootPreferred, "true", "absent", secureBootDisabled),
		Entry("preferred with false and true", secureBootPreferred, "false", "true", secureBootDisabled),
		Entry("preferred with false and false", secureBootPreferred, "false", "false", secureBootDisabled),
		Entry("preferred with false and absent", secureBootPreferred, "false", "absent", secureBootDisabled),
		Entry("preferred with absent and true", secureBootPreferred, "absent", "true", secureBootDisabled),
		Entry("preferred with absent and false", secureBootPreferred, "absent", "false", secureBootDisabled),
		Entry("preferred with absent and absent", secureBootPreferred, "absent", "absent", secureBootDisabled),
		Entry("disabled with true and true", secureBootDisabled, "true", "true", secureBootDisabled),
		Entry("disabled with true and false", secureBootDisabled, "true", "false", secureBootDisabled),
		Entry("disabled with true and absent", secureBootDisabled, "true", "absent", secureBootDisabled),
		Entry("disabled with false and true", secureBootDisabled, "false", "true", secureBootDisabled),
		Entry("disabled with false and false", secureBootDisabled, "false", "false", secureBootDisabled),
		Entry("disabled with false and absent", secureBootDisabled, "false", "absent", secureBootDisabled),
		Entry("disabled with absent and true", secureBootDisabled, "absent", "true", secureBootDisabled),
		Entry("disabled with absent and false", secureBootDisabled, "absent", "false", secureBootDisabled),
		Entry("disabled with absent and absent", secureBootDisabled, "absent", "absent", secureBootDisabled),
	)

	DescribeTable("reports every declaration blocking a required request",
		func(hardwareState, imageState string, expectedFields, expectedDescriptions []string) {
			instanceType, diskImage := secureBootResources(hardwareState, imageState, auth.SharedTenant)
			policy, err := resolveBareMetalSecureBootPolicy(secureBootRequired, instanceType, diskImage)
			Expect(policy).To(Equal(secureBootUnspecified))
			status := grpcstatus.Convert(err)
			Expect(status.Code()).To(Equal(codes.InvalidArgument))
			Expect(status.Message()).To(Equal("INCOMPATIBLE_SECURE_BOOT_DECLARATIONS"))
			Expect(status.Details()).To(HaveLen(1))
			badRequest, ok := status.Details()[0].(*errdetails.BadRequest)
			Expect(ok).To(BeTrue())
			violations := badRequest.GetFieldViolations()
			Expect(violations).To(HaveLen(len(expectedFields)))
			for index, field := range expectedFields {
				Expect(violations[index].GetField()).To(Equal(field))
				Expect(violations[index].GetDescription()).To(Equal(expectedDescriptions[index]))
			}
		},
		Entry("hardware false", "false", "true",
			[]string{"spec.instance_type"},
			[]string{"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is explicitly false"}),
		Entry("hardware absent", "absent", "true",
			[]string{"spec.instance_type"},
			[]string{"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is missing"}),
		Entry("image false", "true", "false",
			[]string{"spec.disk_image"},
			[]string{"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is explicitly false"}),
		Entry("image absent", "true", "absent",
			[]string{"spec.disk_image"},
			[]string{"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is missing"}),
		Entry("hardware false and image false", "false", "false",
			[]string{"spec.instance_type", "spec.disk_image"},
			[]string{
				"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is explicitly false",
				"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is explicitly false",
			}),
		Entry("hardware false and image absent", "false", "absent",
			[]string{"spec.instance_type", "spec.disk_image"},
			[]string{
				"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is explicitly false",
				"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is missing",
			}),
		Entry("hardware absent and image false", "absent", "false",
			[]string{"spec.instance_type", "spec.disk_image"},
			[]string{
				"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is missing",
				"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is explicitly false",
			}),
		Entry("hardware absent and image absent", "absent", "absent",
			[]string{"spec.instance_type", "spec.disk_image"},
			[]string{
				"BareMetalInstanceType \"type-name\" UEFI Secure Boot support declaration is missing",
				"DiskImage \"image-name\" UEFI Secure Boot compatibility declaration is missing",
			}),
	)
})
