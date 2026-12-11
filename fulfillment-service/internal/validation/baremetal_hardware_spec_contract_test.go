/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package validation

import (
	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("BareMetalHardwareSpec contract validation", func() {
	var validator protovalidate.Validator

	BeforeEach(func() {
		var err error
		validator, err = protovalidate.New()
		Expect(err).ToNot(HaveOccurred())
	})

	DescribeTable("accepts only exact canonical architectures in both API schemas",
		func(architecture string, accepted bool) {
			for _, cpu := range []proto.Message{
				privatev1.BareMetalCPUSpec_builder{Cores: 4, ThreadsPerCore: 2, Architecture: architecture}.Build(),
				publicv1.BareMetalCPUSpec_builder{Cores: 4, ThreadsPerCore: 2, Architecture: architecture}.Build(),
			} {
				field := cpu.ProtoReflect().Descriptor().Fields().ByName("architecture")
				Expect(field.Number()).To(Equal(protoreflect.FieldNumber(2)))
				Expect(field.Kind()).To(Equal(protoreflect.StringKind))
				err := validator.Validate(cpu)
				if accepted {
					Expect(err).ToNot(HaveOccurred())
				} else {
					Expect(err).To(HaveOccurred())
					Expect(err.Error()).To(And(ContainSubstring("architecture"), ContainSubstring("amd64"),
						ContainSubstring("arm64"), ContainSubstring("s390x")))
				}
			}
		},
		Entry("amd64", "amd64", true),
		Entry("arm64", "arm64", true),
		Entry("s390x", "s390x", true),
		Entry("x86 alias", "x86_64", false),
		Entry("arm alias", "aarch64", false),
		Entry("uppercase x86", "AMD64", false),
		Entry("uppercase arm", "ARM64", false),
		Entry("uppercase s390x", "S390X", false),
		Entry("mixed case", "Amd64", false),
		Entry("leading space", " amd64", false),
		Entry("trailing space", "amd64 ", false),
		Entry("arm whitespace", " arm64 ", false),
		Entry("s390x whitespace", " s390x ", false),
		Entry("newline", "amd64\n", false),
		Entry("empty", "", false),
		Entry("unknown", "ppc64le", false),
	)

	Describe("Fabric port requirement", func() {
		DescribeTable("accepts hardware spec with at least one fabric port",
			func(spec *privatev1.BareMetalHardwareSpec) {
				Expect(validator.Validate(spec)).To(Succeed())
			},
			Entry("single fabric port", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          32,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 128,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-0",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
				},
			}.Build()),
			Entry("fabric port among other roles", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          16,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 64,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "mgmt-0",
						Role:  "management",
						Type:  "Ethernet",
						Speed: "1Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-0",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "stor-0",
						Role:  "storage",
						Type:  "Ethernet",
						Speed: "100Gbps",
					}.Build(),
				},
			}.Build()),
			Entry("multiple fabric ports", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          64,
					Architecture:   "arm64",
					ThreadsPerCore: 1,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 256,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-0",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-1",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
				},
			}.Build()),
		)

		DescribeTable("rejects hardware spec without a fabric port",
			func(spec *privatev1.BareMetalHardwareSpec) {
				err := validator.Validate(spec)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("at least one network port with role 'fabric' is required"))
			},
			Entry("no network ports", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          32,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 128,
				}.Build(),
			}.Build()),
			Entry("only management ports", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          16,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 64,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "mgmt-0",
						Role:  "management",
						Type:  "Ethernet",
						Speed: "1Gbps",
					}.Build(),
				},
			}.Build()),
			Entry("storage and lifecycle ports but no fabric", privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          8,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 32,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "stor-0",
						Role:  "storage",
						Type:  "Ethernet",
						Speed: "100Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "bmc-0",
						Role:  "lifecycle",
						Type:  "Ethernet",
						Speed: "1Gbps",
					}.Build(),
				},
			}.Build()),
		)
	})

	Describe("Unique port names", func() {
		It("rejects duplicate port names", func() {
			spec := privatev1.BareMetalHardwareSpec_builder{
				Cpu: privatev1.BareMetalCPUSpec_builder{
					Cores:          16,
					Architecture:   "amd64",
					ThreadsPerCore: 2,
				}.Build(),
				Memory: privatev1.BareMetalMemorySpec_builder{
					TotalGb: 64,
				}.Build(),
				NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-0",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name:  "data-0",
						Role:  "fabric",
						Type:  "Ethernet",
						Speed: "25Gbps",
					}.Build(),
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("network port names must be unique"))
		})
	})

	Describe("Secure boot support declaration", func() {
		secureBootPtr := func(value bool) *bool {
			return &value
		}

		DescribeTable("exposes the same optional bool in both API schemas",
			func(spec proto.Message) {
				field := spec.ProtoReflect().Descriptor().Fields().ByName("uefi_secure_boot_supported")
				Expect(field).ToNot(BeNil())
				Expect(field.Number()).To(Equal(protoreflect.FieldNumber(7)))
				Expect(field.Kind()).To(Equal(protoreflect.BoolKind))
				Expect(field.HasPresence()).To(BeTrue())
			},
			Entry("private", privatev1.BareMetalHardwareSpec_builder{}.Build()),
			Entry("public", publicv1.BareMetalHardwareSpec_builder{}.Build()),
		)

		DescribeTable("accepts a valid hardware spec with the declaration set or unset",
			func(declaration *bool) {
				spec := privatev1.BareMetalHardwareSpec_builder{
					Cpu: privatev1.BareMetalCPUSpec_builder{
						Cores:          16,
						Architecture:   "amd64",
						ThreadsPerCore: 2,
					}.Build(),
					Memory: privatev1.BareMetalMemorySpec_builder{
						TotalGb: 64,
					}.Build(),
					NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
						privatev1.BareMetalNetworkPortSpec_builder{
							Name:  "data-0",
							Role:  "fabric",
							Type:  "Ethernet",
							Speed: "25Gbps",
						}.Build(),
					},
					UefiSecureBootSupported: declaration,
				}.Build()
				Expect(validator.Validate(spec)).To(Succeed())
			},
			Entry("unset", nil),
			Entry("true", secureBootPtr(true)),
			Entry("false", secureBootPtr(false)),
		)
	})
})
