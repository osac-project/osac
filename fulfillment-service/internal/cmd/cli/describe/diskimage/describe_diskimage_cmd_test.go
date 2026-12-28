/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package diskimage

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func formatDiskImage(di *publicv1.DiskImage) string {
	var buf bytes.Buffer
	Expect(renderDiskImage(&buf, di)).To(Succeed())
	return buf.String()
}

var _ = Describe("Describe diskimage command", func() {
	It("should create command without error", func() {
		cmd := Cmd()
		Expect(cmd).NotTo(BeNil())
		Expect(cmd.Use).To(Equal("diskimage [FLAG...] ID|NAME"))
	})

	It("should have diskimages alias", func() {
		cmd := Cmd()
		Expect(cmd.Aliases).To(ContainElement("diskimages"))
	})
})

var _ = Describe("Disk image rendering", func() {
	DescribeTable("renders all base fields", func(architecture publicv1.Architecture, label string) {
		di := publicv1.DiskImage_builder{
			Id: "fedora-41",
			Metadata: publicv1.Metadata_builder{
				Name: "fedora-41",
			}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType:    publicv1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:     "quay.io/containerdisks/fedora:41",
				GuestOsFamily: publicv1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
				Architecture: []publicv1.Architecture{
					architecture,
				},
				Lifecycle: publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
			}.Build(),
		}.Build()

		output := formatDiskImage(di)
		Expect(output).To(ContainSubstring("Name:"))
		Expect(output).To(ContainSubstring("fedora-41"))
		Expect(output).To(ContainSubstring("REGISTRY"))
		Expect(output).To(ContainSubstring("quay.io/containerdisks/fedora:41"))
		Expect(output).NotTo(ContainSubstring("SHA-256 Digest:"))
		Expect(output).To(ContainSubstring("LINUX"))
		Expect(output).To(ContainSubstring(label))
		Expect(output).To(ContainSubstring("AVAILABLE"))
	},
		Entry("amd64", publicv1.Architecture_ARCHITECTURE_AMD64, "amd64"),
		Entry("arm64", publicv1.Architecture_ARCHITECTURE_ARM64, "arm64"),
		Entry("s390x", publicv1.Architecture_ARCHITECTURE_S390X, "s390x"),
	)

	It("renders the registered HTTP URL and its digest", func() {
		const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		const sourceRef = "https://images.example.com/fedora.qcow2"
		image := publicv1.DiskImage_builder{
			Metadata: publicv1.Metadata_builder{Name: "http-url-image"}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType:   publicv1.SourceType_SOURCE_TYPE_HTTP_URL,
				SourceRef:    sourceRef,
				Sha256Digest: new(digest),
			}.Build(),
		}.Build()
		output := formatDiskImage(image)
		Expect(output).To(ContainSubstring("HTTP_URL"))
		Expect(output).To(ContainSubstring(sourceRef))
		Expect(output).To(MatchRegexp("(?m)^SHA-256 Digest: +" + digest + "$"))
	})

	It("strips enum prefixes", func() {
		di := publicv1.DiskImage_builder{
			Id: "test",
			Metadata: publicv1.Metadata_builder{
				Name: "test",
			}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType:    publicv1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:     "quay.io/test:v1",
				GuestOsFamily: publicv1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
				Architecture: []publicv1.Architecture{
					publicv1.Architecture_ARCHITECTURE_ARM64,
				},
				Lifecycle: publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
			}.Build(),
		}.Build()

		output := formatDiskImage(di)
		Expect(output).NotTo(ContainSubstring("SOURCE_TYPE_"))
		Expect(output).NotTo(ContainSubstring("GUEST_OS_FAMILY_"))
		Expect(output).NotTo(ContainSubstring("ARCHITECTURE_"))
		Expect(output).NotTo(ContainSubstring("DISK_IMAGE_LIFECYCLE_"))
		Expect(output).To(ContainSubstring("REGISTRY"))
		Expect(output).To(ContainSubstring("WINDOWS"))
		Expect(output).To(ContainSubstring("arm64"))
		Expect(output).To(ContainSubstring("DEPRECATED"))
	})

	It("renders multiple architectures comma-separated", func() {
		di := publicv1.DiskImage_builder{
			Id: "multi-arch",
			Metadata: publicv1.Metadata_builder{
				Name: "multi-arch",
			}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType: publicv1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []publicv1.Architecture{
					publicv1.Architecture_ARCHITECTURE_AMD64,
					publicv1.Architecture_ARCHITECTURE_ARM64,
					publicv1.Architecture_ARCHITECTURE_S390X,
				},
				Lifecycle: publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
			}.Build(),
		}.Build()

		output := formatDiskImage(di)
		Expect(output).To(ContainSubstring("amd64, arm64, s390x"))
	})

	It("renders deprecation timestamps when present", func() {
		di := publicv1.DiskImage_builder{
			Id: "deprecated",
			Metadata: publicv1.Metadata_builder{
				Name: "deprecated",
			}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType: publicv1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []publicv1.Architecture{
					publicv1.Architecture_ARCHITECTURE_AMD64,
				},
				Lifecycle: publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE,
				Deprecation: publicv1.DiskImageDeprecation_builder{
					DeprecationTimestamp:  timestamppb.Now(),
					ObsolescenceTimestamp: timestamppb.Now(),
				}.Build(),
			}.Build(),
		}.Build()

		output := formatDiskImage(di)
		Expect(output).To(ContainSubstring("Deprecated At:"))
		Expect(output).To(ContainSubstring("Obsolete At:"))
	})

	It("hides deprecation when not present", func() {
		di := publicv1.DiskImage_builder{
			Id: "available",
			Metadata: publicv1.Metadata_builder{
				Name: "available",
			}.Build(),
			Spec: publicv1.DiskImageSpec_builder{
				SourceType: publicv1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []publicv1.Architecture{
					publicv1.Architecture_ARCHITECTURE_AMD64,
				},
				Lifecycle: publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
			}.Build(),
		}.Build()

		output := formatDiskImage(di)
		Expect(output).NotTo(ContainSubstring("Deprecated At:"))
		Expect(output).NotTo(ContainSubstring("Obsolete At:"))
	})

	DescribeTable("renders the UEFI Secure Boot declaration distinctly",
		func(uefiSecureBootCompatible *bool, want string, notWant string) {
			di := publicv1.DiskImage_builder{
				Id: "secure-boot",
				Metadata: publicv1.Metadata_builder{
					Name: "secure-boot",
				}.Build(),
				Spec: publicv1.DiskImageSpec_builder{
					SourceType: publicv1.SourceType_SOURCE_TYPE_REGISTRY,
					SourceRef:  "quay.io/test:v1",
					Architecture: []publicv1.Architecture{
						publicv1.Architecture_ARCHITECTURE_AMD64,
					},
					Lifecycle:                publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
					UefiSecureBootCompatible: uefiSecureBootCompatible,
				}.Build(),
			}.Build()

			output := formatDiskImage(di)
			Expect(output).To(ContainSubstring("UEFI Secure Boot:"))
			Expect(output).To(ContainSubstring(want))
			if notWant != "" {
				Expect(output).NotTo(ContainSubstring(notWant))
			}
		},
		Entry("declared compatible", new(true), "compatible", "incompatible"),
		Entry("declared incompatible", new(false), "incompatible", "not declared"),
		Entry("absent declaration is interpreted as incompatible", nil, "not declared (incompatible)", ""),
	)

	DescribeTable("renders pull secret",
		func(ref *publicv1.SecretReference, wantValue string, omit bool, pullSecretSet bool) {
			var status *publicv1.DiskImageStatus
			if pullSecretSet {
				status = publicv1.DiskImageStatus_builder{PullSecretSet: true}.Build()
			}
			di := publicv1.DiskImage_builder{
				Id: "with-pull",
				Metadata: publicv1.Metadata_builder{
					Name: "with-pull",
				}.Build(),
				Spec: publicv1.DiskImageSpec_builder{
					SourceType: publicv1.SourceType_SOURCE_TYPE_REGISTRY,
					SourceRef:  "quay.io/test:v1",
					Architecture: []publicv1.Architecture{
						publicv1.Architecture_ARCHITECTURE_AMD64,
					},
					Lifecycle:  publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
					PullSecret: ref,
				}.Build(),
				Status: status,
			}.Build()

			output := formatDiskImage(di)
			if omit {
				Expect(output).NotTo(ContainSubstring("Pull Secret:"))
				return
			}
			Expect(output).To(ContainSubstring("Pull Secret:"))
			Expect(output).To(ContainSubstring(wantValue))
		},
		Entry("absent", nil, "", true, false),
		Entry("set without a visible reference", nil, "set", false, true),
		Entry("name only", publicv1.SecretReference_builder{Name: "registry-creds"}.Build(),
			"registry-creds", false, false),
		Entry("name and project", publicv1.SecretReference_builder{
			Name: "registry-creds", Project: "creds",
		}.Build(), "registry-creds (project: creds)", false, false),
		Entry("shared name", publicv1.SecretReference_builder{
			Name: "provider-pull", Shared: true,
		}.Build(), "provider-pull (shared)", false, false),
		Entry("id only", publicv1.SecretReference_builder{Id: "sec-123"}.Build(),
			"sec-123", false, false),
	)

})
