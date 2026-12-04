/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Disk images server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewDiskImagesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewDiskImagesServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("OBSOLETE filtering", func() {
		var server *DiskImagesServer
		var privateServer *PrivateDiskImagesServer
		var createWithLifecycle func(string, privatev1.DiskImageLifecycle, privatev1.Architecture)

		BeforeEach(func() {
			var err error
			server, err = NewDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			privateServer, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			createWithLifecycle = func(name string, lifecycle privatev1.DiskImageLifecycle, architecture privatev1.Architecture) {
				createResponse, createErr := privateServer.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name: name,
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:   privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:    "quay.io/test:" + name,
							Architecture: []privatev1.Architecture{architecture},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(createErr).ToNot(HaveOccurred())

				if lifecycle == privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE {
					return
				}

				_, updateErr := privateServer.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(updateErr).ToNot(HaveOccurred())

				if lifecycle == privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED {
					return
				}

				_, updateErr = privateServer.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(updateErr).ToNot(HaveOccurred())
			}

			createWithLifecycle("image-available", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, privatev1.Architecture_ARCHITECTURE_AMD64)
			createWithLifecycle("image-deprecated", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED, privatev1.Architecture_ARCHITECTURE_AMD64)
			createWithLifecycle("image-obsolete", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, privatev1.Architecture_ARCHITECTURE_AMD64)
		})

		It("Filters by architecture", func() {
			baseline, err := server.List(ctx, publicv1.DiskImagesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(baseline.GetItems()).To(HaveLen(2))

			matching := publicv1.DiskImagesListRequest_builder{}.Build()
			matching.SetFilter("1 in this.spec.architecture")
			matchingResponse, err := server.List(ctx, matching)
			Expect(err).ToNot(HaveOccurred())

			nonmatching := publicv1.DiskImagesListRequest_builder{}.Build()
			nonmatching.SetFilter("2 in this.spec.architecture")
			nonmatchingResponse, err := server.List(ctx, nonmatching)
			Expect(err).ToNot(HaveOccurred())
			Expect(nonmatchingResponse.GetItems()).To(BeEmpty())

			names := make([]string, len(matchingResponse.GetItems()))
			for i, item := range matchingResponse.GetItems() {
				names[i] = item.GetMetadata().GetName()
			}
			Expect(names).To(ConsistOf("image-available", "image-deprecated"))

			createWithLifecycle("image-arm64", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, privatev1.Architecture_ARCHITECTURE_ARM64)
			createWithLifecycle("image-s390x", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, privatev1.Architecture_ARCHITECTURE_S390X)
			request := publicv1.DiskImagesListRequest_builder{}.Build()
			request.SetFilter("2 in this.spec.architecture || 3 in this.spec.architecture")
			response, err := server.List(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			names = make([]string, len(response.GetItems()))
			for i, item := range response.GetItems() {
				names[i] = item.GetMetadata().GetName()
			}
			Expect(names).To(ConsistOf("image-arm64", "image-s390x"))
		})

		DescribeTable("Rejects invalid architecture filters", func(filter, message string) {
			request := publicv1.DiskImagesListRequest_builder{}.Build()
			request.SetFilter(filter)
			_, err := server.List(ctx, request)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(message))
		},
			Entry(
				"zero enum", `0 in this.spec.architecture`,
				"invalid enum value 0 for field 'spec.architecture'; valid values are "+
					"1 (ARCHITECTURE_AMD64), 2 (ARCHITECTURE_ARM64), 3 (ARCHITECTURE_S390X)"),
			Entry(
				"unknown enum", `99 in this.spec.architecture`,
				"invalid enum value 99 for field 'spec.architecture'; valid values are "+
					"1 (ARCHITECTURE_AMD64), 2 (ARCHITECTURE_ARM64), 3 (ARCHITECTURE_S390X)"),
			Entry(
				"wrong type", `'ARCHITECTURE_AMD64' in this.spec.architecture`,
				"filter field 'spec.architecture' requires an integer enum value, not \"ARCHITECTURE_AMD64\"; valid values are "+
					"1 (ARCHITECTURE_AMD64), 2 (ARCHITECTURE_ARM64), 3 (ARCHITECTURE_S390X)"),
			Entry(
				"wrong type in conjunction", "this.id == 'image' && "+
					"'ARCHITECTURE_AMD64' in this.spec.architecture",
				"filter field 'spec.architecture' requires an integer enum value, not \"ARCHITECTURE_AMD64\"; valid values are "+
					"1 (ARCHITECTURE_AMD64), 2 (ARCHITECTURE_ARM64), 3 (ARCHITECTURE_S390X)"),
			Entry(
				"nonliteral", `(1 + 1) in this.spec.architecture`,
				"membership of enum field 'spec.architecture' requires a literal integer value"),
		)

		It("Excludes OBSOLETE from default list", func() {
			response, err := server.List(ctx, publicv1.DiskImagesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(2))
			names := make([]string, len(response.GetItems()))
			for i, item := range response.GetItems() {
				names[i] = item.GetMetadata().GetName()
			}
			Expect(names).To(ConsistOf("image-available", "image-deprecated"))
		})

		It("Includes OBSOLETE when explicit lifecycle filter is set", func() {
			request := publicv1.DiskImagesListRequest_builder{}.Build()
			request.SetFilter(fmt.Sprintf("this.spec.lifecycle == %d",
				int32(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE)))
			response, err := server.List(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(1))
			Expect(response.GetItems()[0].GetMetadata().GetName()).To(Equal("image-obsolete"))
		})

		It("Returns DEPRECATED and OBSOLETE when user filter references lifecycle", func() {
			request := publicv1.DiskImagesListRequest_builder{}.Build()
			request.SetFilter(fmt.Sprintf("this.spec.lifecycle != %d",
				int32(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)))
			response, err := server.List(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(2))
			names := make([]string, len(response.GetItems()))
			for i, item := range response.GetItems() {
				names[i] = item.GetMetadata().GetName()
			}
			Expect(names).To(ConsistOf("image-deprecated", "image-obsolete"))
		})
	})

	Describe("Secure Boot declaration", func() {
		var server *DiskImagesServer
		var privateServer *PrivateDiskImagesServer

		BeforeEach(func() {
			var err error
			server, err = NewDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			privateServer, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("distinguishes declared and absent declarations on reads",
			func(declaration *bool) {
				createResponse, err := privateServer.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "secure-boot-public",
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:               privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:                "quay.io/test:secure-boot-public",
							Architecture:             []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
							UefiSecureBootCompatible: declaration,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, publicv1.DiskImagesGetRequest_builder{
					Id: createResponse.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				if declaration == nil {
					Expect(getResponse.GetObject().GetSpec().HasUefiSecureBootCompatible()).To(BeFalse())
					return
				}
				Expect(getResponse.GetObject().GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(getResponse.GetObject().GetSpec().GetUefiSecureBootCompatible()).To(Equal(*declaration))
			},
			Entry("compatible image", new(true)),
			Entry("incompatible image", new(false)),
			Entry("undeclared image", nil),
		)
	})
})
