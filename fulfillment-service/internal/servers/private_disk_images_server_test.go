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
	"context"
	"fmt"
	"maps"
	"math"
	"time"

	"buf.build/go/protovalidate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private disk images server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateDiskImagesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateDiskImagesServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Creates object with required fields and defaults", func() {
			response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "fedora-41",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetId()).ToNot(Equal("fedora-41"))
			Expect(object.GetSpec().GetLifecycle()).To(Equal(
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))
			Expect(object.GetSpec().GetGuestOsFamily()).To(Equal(
				privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX))
			Expect(object.GetSpec().GetSourceType()).To(Equal(
				privatev1.SourceType_SOURCE_TYPE_REGISTRY))
			Expect(object.GetSpec().GetSourceRef()).To(Equal("quay.io/containerdisks/fedora:41"))
			Expect(object.GetSpec().HasSha256Digest()).To(BeFalse())
			Expect(object.GetSpec().GetArchitecture()).To(ConsistOf(
				privatev1.Architecture_ARCHITECTURE_AMD64))
		})

		Describe("HTTP URL DiskImages", func() {
			const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789ABCDEF"
			const otherDigest = "1123456789abcdef0123456789abcdef0123456789abcdef0123456789ABCDEF"
			const sourceURL = "https://images.example.com/fedora.qcow2"

			create := func(sourceRef string) (*privatev1.DiskImage, error) {
				response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{Name: "registered-image"}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:   privatev1.SourceType_SOURCE_TYPE_HTTP_URL,
							SourceRef:    sourceRef,
							Sha256Digest: new(digest),
							Architecture: []privatev1.Architecture{
								privatev1.Architecture_ARCHITECTURE_AMD64,
							},
						}.Build(),
					}.Build(),
				}.Build())
				return response.GetObject(), err
			}

			DescribeTable("persists the registered source and digest",
				func(sourceRef string) {
					image, err := create(sourceRef)
					Expect(err).NotTo(HaveOccurred())
					got, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					spec := got.GetObject().GetSpec()
					Expect(spec.GetSourceType()).To(Equal(privatev1.SourceType_SOURCE_TYPE_HTTP_URL))
					Expect(spec.GetSourceRef()).To(Equal(sourceRef))
					Expect(spec.GetSha256Digest()).To(Equal(digest))
				},
				Entry("HTTP URL", "http://images.example.com/fedora.qcow2"),
				Entry("HTTPS URL with an escaped query", sourceURL+"?artifact=images%2Ffedora.qcow2"),
				Entry("HTTPS URL with the maximum port", "https://images.example.com:65535/fedora.qcow2"),
			)

			DescribeTable("rejects invalid HTTP URL image registrations without storing the image",
				func(sourceRef, reason string) {
					_, err := create(sourceRef)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(Equal("field 'spec.source_ref' " + reason))
					response, err := server.List(ctx, privatev1.DiskImagesListRequest_builder{
						Filter: new(`this.metadata.name == "registered-image"`),
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetItems()).To(BeEmpty())
				},
				Entry("missing URL", "", "must use an HTTP or HTTPS scheme"),
				Entry("non-HTTP scheme", "ftp://images.example.com/fedora.qcow2", "must use an HTTP or HTTPS scheme"),
				Entry("missing hostname", "https:///fedora.qcow2", "must include a hostname"),
				Entry("malformed URL", "https://images.example.com/%bad%", "is not a valid URL"),
				Entry("malformed query escape", sourceURL+"?artifact=%zz", "contains an invalid escape sequence in the query"),
				Entry("unescaped space", "https://images.example.com/disk image.qcow2", "must not contain unescaped spaces"),
				Entry("port above the maximum", "https://images.example.com:65536/fedora.qcow2", "must use a port between 1 and 65535"),
				Entry("port zero", "https://images.example.com:0/fedora.qcow2", "must use a port between 1 and 65535"),
			)

			DescribeTable("rejects digest changes without changing the stored image",
				func(mask *fieldmaskpb.FieldMask, checksum *string) {
					image, err := create(sourceURL)
					Expect(err).NotTo(HaveOccurred())
					spec := proto.CloneOf(image.GetSpec())
					if checksum == nil {
						spec.ClearSha256Digest()
					} else {
						spec.SetSha256Digest(*checksum)
					}
					_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
						Object:     privatev1.DiskImage_builder{Id: image.GetId(), Spec: spec}.Build(),
						UpdateMask: mask,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("sha256_digest"))
					got, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(got.GetObject().GetSpec().GetSha256Digest()).To(Equal(digest))
				},
				Entry("replacing via a digest mask", &fieldmaskpb.FieldMask{Paths: []string{"spec.sha256_digest"}}, new(otherDigest)),
				Entry("clearing via a digest mask", &fieldmaskpb.FieldMask{Paths: []string{"spec.sha256_digest"}}, (*string)(nil)),
				Entry("clearing via a spec mask", &fieldmaskpb.FieldMask{Paths: []string{"spec"}}, (*string)(nil)),
				Entry("replacing without a mask", (*fieldmaskpb.FieldMask)(nil), new(otherDigest)),
			)

			DescribeTable("preserves an omitted digest when editing architecture",
				func(mask *fieldmaskpb.FieldMask) {
					image, err := create(sourceURL)
					Expect(err).NotTo(HaveOccurred())
					response, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
						Object: privatev1.DiskImage_builder{
							Id: image.GetId(),
							Spec: privatev1.DiskImageSpec_builder{
								Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_ARM64},
							}.Build(),
						}.Build(),
						UpdateMask: mask,
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetObject().GetSpec().GetSha256Digest()).To(Equal(digest))
					Expect(response.GetObject().GetSpec().GetArchitecture()).To(ConsistOf(privatev1.Architecture_ARCHITECTURE_ARM64))
				},
				Entry("via an unrelated mask", &fieldmaskpb.FieldMask{Paths: []string{"spec.architecture"}}),
				Entry("without a mask", (*fieldmaskpb.FieldMask)(nil)),
			)
		})

		It("Creates object with explicit lifecycle and guest OS family", func() {
			response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "windows-2022",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:     "quay.io/containerdisks/windows:2022",
						GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
						Lifecycle:     privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetGuestOsFamily()).To(Equal(
				privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS))
			Expect(response.GetObject().GetSpec().GetLifecycle()).To(Equal(
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))
		})

		It("Allows same name across different tenants", func() {
			response1, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "fedora-41",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			response2, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "fedora-41",
						Tenant: "shared",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			Expect(response1.GetObject().GetId()).ToNot(Equal(response2.GetObject().GetId()))
		})

		It("Rejects create with unspecified source type", func() {
			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "bad-image",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/test:v1",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("source_type"))
		})

		It("Rejects create with nil object", func() {
			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("object is mandatory"))
		})

		It("Rejects create with nil spec", func() {
			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "no-spec",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("object spec is mandatory"))
		})

		It("Rejects create with non-AVAILABLE lifecycle", func() {
			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "deprecated-on-create",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:v1",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("AVAILABLE"))
		})

		It("Lists objects", func() {
			const count = 5
			for i := range count {
				_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("image-%d", i),
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:  fmt.Sprintf("quay.io/test:v%d", i),
							Architecture: []privatev1.Architecture{
								privatev1.Architecture_ARCHITECTURE_AMD64,
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			response, err := server.List(ctx, privatev1.DiskImagesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("Gets object by ID", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "get-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:get",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Updates mutable field (architecture) with field mask", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "update-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:update",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
							privatev1.Architecture_ARCHITECTURE_ARM64,
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.architecture"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetArchitecture()).To(ConsistOf(
				privatev1.Architecture_ARCHITECTURE_AMD64,
				privatev1.Architecture_ARCHITECTURE_ARM64,
			))

			getResponse, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetArchitecture()).To(ConsistOf(
				privatev1.Architecture_ARCHITECTURE_AMD64,
				privatev1.Architecture_ARCHITECTURE_ARM64,
			))
		})

		It("Updates labels and annotations with a field mask", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "metadata-update-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:metadata-update",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			labels := map[string]string{"admin.osac.openshift.io/metadata-test": "private-label"}
			annotations := map[string]string{"operator.admin.osac.openshift.io/metadata-test": "private-annotation"}
			updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels:      labels,
						Annotations: annotations,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"metadata.labels",
					"metadata.annotations",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(maps.Equal(updateResponse.GetObject().GetMetadata().GetLabels(), labels)).To(BeTrue())
			Expect(maps.Equal(updateResponse.GetObject().GetMetadata().GetAnnotations(), annotations)).To(BeTrue())

			getResponse, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(maps.Equal(getResponse.GetObject().GetMetadata().GetLabels(), labels)).To(BeTrue())
			Expect(maps.Equal(getResponse.GetObject().GetMetadata().GetAnnotations(), annotations)).To(BeTrue())

			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels:      map[string]string{},
						Annotations: map[string]string{},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"metadata.labels",
					"metadata.annotations",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err = server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetLabels()).To(BeEmpty())
			Expect(getResponse.GetObject().GetMetadata().GetAnnotations()).To(BeEmpty())
		})

		It("Updates without mask does not duplicate architecture", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "no-mask-update-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:nomask",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:nomask",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetArchitecture()).To(ConsistOf(
				privatev1.Architecture_ARCHITECTURE_AMD64,
			))
			Expect(updateResponse.GetObject().GetSpec().GetArchitecture()).To(HaveLen(1))
		})

		It("No-mask update without metadata preserves name and succeeds", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "nomask-metadata-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:nomask-meta",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:nomask-meta",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
							privatev1.Architecture_ARCHITECTURE_ARM64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetMetadata().GetName()).To(Equal("nomask-metadata-test"))
			Expect(updateResponse.GetObject().GetSpec().GetArchitecture()).To(ConsistOf(
				privatev1.Architecture_ARCHITECTURE_AMD64,
				privatev1.Architecture_ARCHITECTURE_ARM64,
			))
		})

		It("Masked update with stale version and lock returns ABORTED", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "lock-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:lock",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			initialVersion := object.GetMetadata().GetVersion()

			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: initialVersion,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
							privatev1.Architecture_ARCHITECTURE_ARM64,
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.architecture"}},
				Lock:       true,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.Aborted))
		})

		It("Rejects masked update that empties architecture list", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "empty-arch-update-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:empty-arch",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						Architecture: []privatev1.Architecture{},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.architecture"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("architecture"))
		})

		It("Masked update with UNSPECIFIED lifecycle preserves existing lifecycle", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "unspecified-lifecycle-test",
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:unspecified-lc",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetSpec().GetLifecycle()).To(
				Equal(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))

			updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:unspecified-lc",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.lifecycle"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetLifecycle()).To(
				Equal(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))
		})

		It("Deletes object", func() {
			createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "delete-test",
						Finalizers: []string{"a"},
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test:delete",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			deleteResponse, err := server.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			getResponse, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		Describe("Immutability", func() {
			var object *privatev1.DiskImage

			BeforeEach(func() {
				createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "immutable-test",
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:     "quay.io/test:v1",
							GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
							Architecture: []privatev1.Architecture{
								privatev1.Architecture_ARCHITECTURE_AMD64,
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = createResponse.GetObject()
			})

			It("Rejects source_ref change", func() {
				_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceRef: "quay.io/test:v2",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("source_ref"))
			})

			It("Rejects source_type change", func() {
				_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType: privatev1.SourceType(99),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("source_type"))
			})

			It("Rejects name change", func() {
				_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Metadata: privatev1.Metadata_builder{
							Name: "different-name",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("name"))
			})

			It("Rejects guest_os_family change", func() {
				_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("guest_os_family"))
			})
		})

		Describe("Lifecycle transitions", func() {
			createWithLifecycle := func(name string, lifecycle privatev1.DiskImageLifecycle) *privatev1.DiskImage {
				createResponse, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name: name,
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:  "quay.io/test:" + name,
							Architecture: []privatev1.Architecture{
								privatev1.Architecture_ARCHITECTURE_AMD64,
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				if lifecycle == privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE {
					return createResponse.GetObject()
				}

				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: lifecycle,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return updateResponse.GetObject()
			}

			It("Transitions AVAILABLE to DEPRECATED", func() {
				object := createWithLifecycle("avail-to-deprecated",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)

				before := time.Now()
				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetLifecycle()).To(Equal(
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED))
				dep := updated.GetSpec().GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp().AsTime()).To(BeTemporally(">=", before))
				Expect(dep.HasObsolescenceTimestamp()).To(BeFalse())
			})

			It("Transitions AVAILABLE to OBSOLETE directly", func() {
				object := createWithLifecycle("avail-to-obsolete",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)

				before := time.Now()
				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetLifecycle()).To(Equal(
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE))
				dep := updated.GetSpec().GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.HasDeprecationTimestamp()).To(BeFalse())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp().AsTime()).To(BeTemporally(">=", before))
			})

			It("Transitions DEPRECATED to OBSOLETE", func() {
				object := createWithLifecycle("depr-to-obsolete",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED)
				depTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()

				before := time.Now()
				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetLifecycle()).To(Equal(
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE))
				dep := updated.GetSpec().GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp().AsTime()).To(Equal(depTimestamp.AsTime()))
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp().AsTime()).To(BeTemporally(">=", before))
			})

			It("Transitions OBSOLETE to AVAILABLE and clears deprecation", func() {
				object := createWithLifecycle("obs-to-available",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED)

				// First transition to OBSOLETE:
				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse.GetObject().GetSpec().GetDeprecation()).ToNot(BeNil())

				// Transition back to AVAILABLE:
				updateResponse, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetLifecycle()).To(Equal(
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))
				Expect(updated.GetSpec().HasDeprecation()).To(BeFalse())
			})

			It("Same-state update does not change timestamps", func() {
				object := createWithLifecycle("same-state",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED)
				depTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()

				updateResponse, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.lifecycle"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetDeprecation().GetDeprecationTimestamp().AsTime()).To(
					Equal(depTimestamp.AsTime()))
			})
		})
	})

	Describe("Architecture validation", func() {
		var validator protovalidate.Validator

		BeforeEach(func() {
			var err error
			validator, err = protovalidate.New()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Accepts valid architectures", func() {
			spec := privatev1.DiskImageSpec_builder{
				SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []privatev1.Architecture{
					privatev1.Architecture_ARCHITECTURE_AMD64,
					privatev1.Architecture_ARCHITECTURE_ARM64,
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects ARCHITECTURE_UNSPECIFIED", func() {
			spec := privatev1.DiskImageSpec_builder{
				SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []privatev1.Architecture{
					privatev1.Architecture_ARCHITECTURE_UNSPECIFIED,
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("architecture"))
		})

		It("Rejects duplicate architectures", func() {
			spec := privatev1.DiskImageSpec_builder{
				SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:  "quay.io/test:v1",
				Architecture: []privatev1.Architecture{
					privatev1.Architecture_ARCHITECTURE_AMD64,
					privatev1.Architecture_ARCHITECTURE_AMD64,
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("architecture"))
		})

		It("Rejects empty architecture list", func() {
			spec := privatev1.DiskImageSpec_builder{
				SourceType:   privatev1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:    "quay.io/test:v1",
				Architecture: []privatev1.Architecture{},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("architecture"))
		})
	})
	Describe("Architecture updates", func() {
		var (
			service *PrivateDiskImagesServer
			tx      database.Tx
			image   *privatev1.DiskImage
		)
		exec := func(query string, args ...any) {
			GinkgoHelper()
			_, err := tx.Exec(ctx, query, args...)
			Expect(err).NotTo(HaveOccurred())
		}
		BeforeEach(func() {
			var err error
			tx, err = database.TxFromContext(ctx)
			Expect(err).NotTo(HaveOccurred())
			service = &PrivateDiskImagesServer{logger: logger}
			image = privatev1.DiskImage_builder{Id: "update-image", Spec: privatev1.DiskImageSpec_builder{
				Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64, privatev1.Architecture_ARCHITECTURE_ARM64, privatev1.Architecture_ARCHITECTURE_S390X},
			}.Build()}.Build()
			exec(`insert into disk_images (id, name, tenant, creator, data)
				values ('update-image', 'update-image', 'shared', 'system', '{"spec": {
					"source_type": "SOURCE_TYPE_REGISTRY", "source_ref": "quay.io/example/image:latest",
					"guest_os_family": "GUEST_OS_FAMILY_LINUX", "lifecycle": "DISK_IMAGE_LIFECYCLE_AVAILABLE",
					"architecture": ["ARCHITECTURE_AMD64", "ARCHITECTURE_ARM64", "ARCHITECTURE_S390X"]
				}}')`)
			exec(`insert into bare_metal_instance_types (id, name, tenant, data)
				select 'update-type-' || cpu, 'update-type-' || cpu, 'shared',
					jsonb_build_object('spec', jsonb_build_object('hardware',
						jsonb_build_object('cpu', jsonb_build_object('architecture', cpu))))
				from unnest(array['amd64', 'arm64', 's390x']) as cpu`)
			exec(`insert into bare_metal_instance_templates (id, name, tenant, data)
				values ('update-template', 'update-template', $1,
					'{"instance_type":{"id":"update-type-amd64"}}')`, testTenant)
		})
		insertInstance := func(cpu, imageID, tenant string) {
			GinkgoHelper()
			exec(`insert into bare_metal_instances (id, name, tenant, data)
				values ('dependent-' || $1, 'dependent-' || $1, $3,
					jsonb_build_object('spec', jsonb_build_object(
						'instance_type', jsonb_build_object('id', 'update-type-' || $1),
						'disk_image', jsonb_build_object('id', $2::text))))`, cpu, imageID, tenant)
		}
		insertCatalog := func(typePolicy, cpu string, lockedImage, published bool) {
			GinkgoHelper()
			var typeField string
			switch typePolicy {
			case "locked":
				typeField = fmt.Sprintf(`"instance_type":{"locked":{"id":"update-type-%s"}},`, cpu)
			case "default":
				typeField = fmt.Sprintf(`"instance_type":{"editable":{"default_value":{"id":"update-type-%s"}}},`, cpu)
			case "open":
				typeField = `"instance_type":{"editable":{}},`
			}
			imageField := `{"locked":{"id":"update-image"}}`
			if !lockedImage {
				imageField = `{"editable":{"default_value":{"id":"update-image"}}}`
			}
			fields := fmt.Sprintf(`{%s"disk_image":%s}`, typeField, imageField)
			exec(`insert into bare_metal_instance_catalog_items (id, name, tenant, data)
				values ('update-catalog', 'update-catalog', $1, jsonb_build_object(
					'template', jsonb_build_object('id', 'update-template'), 'fields', $2::jsonb, 'published', $3::boolean))`,
				testTenant, fields, published)
		}
		candidate := func(architectures ...privatev1.Architecture) *privatev1.DiskImage {
			result := proto.Clone(image).(*privatev1.DiskImage)
			result.GetSpec().SetArchitecture(architectures)
			return result
		}

		Describe("validateArchitectureUpdate", func() {
			DescribeTable("preserves architectures required by instances", func(cpu string, architectures []privatev1.Architecture, rejected bool) {
				insertInstance(cpu, image.GetId(), testTenant)
				err := service.validateArchitectureUpdate(ctx, image, candidate(architectures...))
				if rejected {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				} else {
					Expect(err).NotTo(HaveOccurred())
				}
			},
				Entry("amd64 removal", "amd64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_ARM64}, true),
				Entry("arm64 removal", "arm64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64}, true),
				Entry("s390x removal", "s390x", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64}, true),
				Entry("unused architectures removed", "amd64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64}, false),
				Entry("arm64 retained", "arm64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_ARM64}, false),
				Entry("s390x retained", "s390x", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_S390X}, false),
				Entry("unchanged", "amd64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64, privatev1.Architecture_ARCHITECTURE_ARM64, privatev1.Architecture_ARCHITECTURE_S390X}, false),
				Entry("reordered", "amd64", []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_S390X, privatev1.Architecture_ARCHITECTURE_ARM64, privatev1.Architecture_ARCHITECTURE_AMD64}, false))

			It("allows adding architectures without a dependency query", func() {
				current := candidate(privatev1.Architecture_ARCHITECTURE_AMD64)
				Expect(service.validateArchitectureUpdate(context.Background(), current,
					candidate(privatev1.Architecture_ARCHITECTURE_AMD64, privatev1.Architecture_ARCHITECTURE_ARM64))).To(Succeed())
			})
			It("allows unreferenced images to change architectures", func() {
				Expect(service.validateArchitectureUpdate(ctx, image, candidate(privatev1.Architecture_ARCHITECTURE_ARM64))).To(Succeed())
			})
			DescribeTable("protects concrete catalog combinations", func(typePolicy, cpu string, lockedImage, published, rejected bool) {
				insertCatalog(typePolicy, cpu, lockedImage, published)
				err := service.validateArchitectureUpdate(ctx, image, candidate(privatev1.Architecture_ARCHITECTURE_ARM64))
				if rejected {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				} else {
					Expect(err).NotTo(HaveOccurred())
				}
			}, Entry("locked type and image", "locked", "amd64", true, true, true),
				Entry("default type and image", "default", "amd64", false, true, true),
				Entry("template type and locked image", "template", "", true, true, true),
				Entry("template type and default image", "template", "", false, true, true),
				Entry("locked type overrides template", "locked", "arm64", true, true, false),
				Entry("default type overrides template", "default", "arm64", false, true, false),
				Entry("unpublished catalog", "locked", "amd64", true, false, true),
				Entry("open type choice", "open", "", true, true, false))

			It("checks shared-image dependencies across tenants without exposing their identities", func() {
				exec(`insert into tenants (id, name, tenant, data) values ('hidden-tenant', 'hidden-tenant', 'hidden-tenant', '{}')`)
				insertInstance("amd64", image.GetId(), "hidden-tenant")
				err := service.validateArchitectureUpdate(ctx, image, candidate(privatev1.Architecture_ARCHITECTURE_ARM64))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(And(HavePrefix("DISK_IMAGE_ARCHITECTURE_IN_USE:"),
					Not(ContainSubstring("hidden-tenant")), Not(ContainSubstring("dependent-amd64")), Not(ContainSubstring("quay.io"))))
			})
			It("matches image IDs rather than names shared by different tenants", func() {
				exec(`insert into disk_images (id, name, tenant, data) values ('other-image', 'update-image', $1, '{}')`, testTenant)
				insertInstance("amd64", "other-image", testTenant)
				Expect(service.validateArchitectureUpdate(ctx, image, candidate(privatev1.Architecture_ARCHITECTURE_ARM64))).To(Succeed())
			})
			DescribeTable("ignores deleted dependents", func(catalog bool) {
				if catalog {
					insertCatalog("locked", "amd64", true, true)
					exec(`update bare_metal_instance_catalog_items set deletion_timestamp = now() where id = 'update-catalog'`)
				} else {
					insertInstance("amd64", image.GetId(), testTenant)
					exec(`update bare_metal_instances set deletion_timestamp = now() where id = 'dependent-amd64'`)
				}
				Expect(service.validateArchitectureUpdate(ctx, image, candidate(privatev1.Architecture_ARCHITECTURE_ARM64))).To(Succeed())
			}, Entry("instance", false), Entry("catalog", true))
			It("allows repairing a previously incompatible catalog combination", func() {
				insertCatalog("locked", "amd64", true, true)
				Expect(service.validateArchitectureUpdate(ctx, candidate(privatev1.Architecture_ARCHITECTURE_ARM64),
					candidate(privatev1.Architecture_ARCHITECTURE_AMD64))).To(Succeed())
			})
		})

		Describe("Update architecture validation", func() {
			BeforeEach(func() {
				var err error
				service, err = NewPrivateDiskImagesServer().SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
				Expect(err).NotTo(HaveOccurred())
				stored, err := service.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				image = stored.GetObject()
				insertInstance("amd64", image.GetId(), testTenant)
			})
			It("saves an update that passes architecture validation", func() {
				response, err := service.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object:     candidate(privatev1.Architecture_ARCHITECTURE_AMD64),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.architecture"}},
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				stored, err := service.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetArchitecture()).To(Equal([]privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64}))
				Expect(proto.Equal(stored.GetObject(), response.GetObject())).To(BeTrue())
			})
			It("rejects a failing validation without changing stored data", func() {
				proposed := candidate(privatev1.Architecture_ARCHITECTURE_ARM64)
				proposed.GetSpec().SetLifecycle(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED)
				proposed.GetMetadata().SetLabels(map[string]string{"purpose": "rejected"})
				_, err := service.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: proposed, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec", "metadata.labels"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				stored, err := service.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(proto.Equal(stored.GetObject(), image)).To(BeTrue(), "the image, metadata, lifecycle timestamps, and version must be unchanged")
			})
		})
	})

	Describe("Boot volume minimum", func() {
		const minimumPath = "spec.minimum_boot_volume_size_gib"
		var server *PrivateDiskImagesServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())
		})

		spec := func(minimum *int32) *privatev1.DiskImageSpec {
			return privatev1.DiskImageSpec_builder{
				SourceType:               privatev1.SourceType_SOURCE_TYPE_REGISTRY,
				SourceRef:                "quay.io/containerdisks/fedora:41",
				GuestOsFamily:            privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
				Architecture:             []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
				MinimumBootVolumeSizeGib: minimum,
			}.Build()
		}

		get := func(id string) *privatev1.DiskImage {
			GinkgoHelper()
			response, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			return response.GetObject()
		}

		DescribeTable("validates a supplied minimum", func(minimum *int32, valid bool) {
			err := protovalidate.Validate(spec(minimum))
			if valid {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring("minimum_boot_volume_size_gib")))
			}
		},
			Entry("allows omission", nil, true),
			Entry("allows one GiB", new(int32(1)), true),
			Entry("allows the largest int32", new(int32(math.MaxInt32)), true),
			Entry("rejects explicit zero", new(int32(0)), false),
			Entry("rejects a negative size", new(int32(-1)), false),
		)

		DescribeTable("preserves the registered minimum on update",
			func(initial, updated *int32, path string, wantCode grpccodes.Code) {
				created, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{Name: "boot-minimum-update"}.Build(),
						Spec:     spec(initial),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				before := get(created.GetObject().GetId())
				update := proto.CloneOf(before)
				update.GetSpec().ClearMinimumBootVolumeSizeGib()
				if updated != nil {
					update.GetSpec().SetMinimumBootVolumeSizeGib(*updated)
				}
				update.GetMetadata().SetLabels(map[string]string{"purpose": "test"})
				update.GetSpec().SetArchitecture([]privatev1.Architecture{
					privatev1.Architecture_ARCHITECTURE_AMD64,
					privatev1.Architecture_ARCHITECTURE_ARM64,
				})
				request := privatev1.DiskImagesUpdateRequest_builder{Object: update}
				if path != "" {
					request.UpdateMask = &fieldmaskpb.FieldMask{Paths: []string{path}}
				}

				_, err = server.Update(ctx, request.Build())
				Expect(grpcstatus.Code(err)).To(Equal(wantCode))
				stored := get(before.GetId())
				if wantCode != grpccodes.OK {
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(minimumPath))
					Expect(proto.Equal(stored, before)).To(BeTrue())
					return
				}
				Expect(stored.GetSpec().HasMinimumBootVolumeSizeGib()).To(Equal(initial != nil))
				if initial != nil {
					Expect(stored.GetSpec().GetMinimumBootVolumeSizeGib()).To(Equal(*initial))
				}
				if path == "spec" {
					Expect(stored.GetSpec().GetArchitecture()).To(ContainElement(privatev1.Architecture_ARCHITECTURE_ARM64))
				}
				if path == "" {
					Expect(stored.GetMetadata().GetLabels()).To(HaveKeyWithValue("purpose", "test"))
				}
			},
			Entry("rejects adding through the child path", nil, new(int32(30)), minimumPath, grpccodes.InvalidArgument),
			Entry("rejects changing through the child path", new(int32(30)), new(int32(40)), minimumPath, grpccodes.InvalidArgument),
			Entry("rejects changes through an equivalent child path", new(int32(30)), new(int32(40)), "spec. minimum_boot_volume_size_gib", grpccodes.InvalidArgument),
			Entry("rejects explicit zero as a supplied value", nil, new(int32(0)), minimumPath, grpccodes.InvalidArgument),
			Entry("rejects clearing a present value", new(int32(30)), nil, minimumPath, grpccodes.InvalidArgument),
			Entry("rejects an explicit clear when absent", nil, nil, minimumPath, grpccodes.InvalidArgument),
			Entry("rejects an equivalent explicit clear when absent", nil, nil, "spec. minimum_boot_volume_size_gib", grpccodes.InvalidArgument),
			Entry("accepts repeating the stored value", new(int32(30)), new(int32(30)), minimumPath, grpccodes.OK),
			Entry("rejects removal through the parent mask", new(int32(30)), nil, "spec", grpccodes.InvalidArgument),
			Entry("rejects removal through an equivalent parent mask", new(int32(30)), nil, " spec ", grpccodes.InvalidArgument),
			Entry("accepts a parent replacement with the same value", new(int32(30)), new(int32(30)), "spec", grpccodes.OK),
			Entry("accepts a parent replacement that preserves absence", nil, nil, "spec", grpccodes.OK),
			Entry("rejects a maskless value change", new(int32(30)), new(int32(40)), "", grpccodes.InvalidArgument),
			Entry("keeps a present value when omitted on maskless update", new(int32(30)), nil, "", grpccodes.OK),
			Entry("keeps absence when omitted on maskless update", nil, nil, "", grpccodes.OK),
		)

		It("rejects a clear when overlapping masks select an omitted spec", func() {
			created, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{Name: "boot-minimum-overlapping-masks"}.Build(),
					Spec:     spec(new(int32(30))),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			before := get(created.GetObject().GetId())
			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object:     privatev1.DiskImage_builder{Id: before.GetId()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec", minimumPath}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(minimumPath))
			Expect(proto.Equal(get(before.GetId()), before)).To(BeTrue())
		})

		DescribeTable("checks the minimum when an equivalent parent mask overlaps a lifecycle path",
			func(minimum *int32, wantCode grpccodes.Code) {
				created, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{Name: "boot-minimum-overlapping-lifecycle"}.Build(),
						Spec:     spec(minimum),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				before := get(created.GetObject().GetId())
				_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object:     privatev1.DiskImage_builder{Id: before.GetId()}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{" spec ", "spec.lifecycle"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(wantCode))
				if wantCode != grpccodes.OK {
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(minimumPath))
				}
				Expect(proto.Equal(get(before.GetId()), before)).To(BeTrue())
			},
			Entry("preserves existing behavior when no minimum was registered", nil, grpccodes.OK),
			Entry("rejects removing a registered minimum", new(int32(30)), grpccodes.InvalidArgument),
		)

		It("preserves absence when reading and editing a pre-feature image", func() {
			const id = "legacy-boot-minimum-image"
			tx, err := database.TxFromContext(ctx)
			Expect(err).NotTo(HaveOccurred())
			_, err = tx.Exec(ctx, `insert into disk_images (id, name, tenant, creator, data)
				values ($1, $1, $2, 'system', '{"spec": {
					"source_type": "SOURCE_TYPE_REGISTRY",
					"source_ref": "quay.io/containerdisks/fedora:41",
					"guest_os_family": "GUEST_OS_FAMILY_LINUX",
					"lifecycle": "DISK_IMAGE_LIFECYCLE_AVAILABLE",
					"architecture": ["ARCHITECTURE_AMD64"]
				}}')`, id, testTenant)
			Expect(err).NotTo(HaveOccurred())
			Expect(get(id).GetSpec().HasMinimumBootVolumeSizeGib()).To(BeFalse())
			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Labels: map[string]string{"purpose": "test"}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			stored := get(id)
			Expect(stored.GetMetadata().GetLabels()).To(HaveKeyWithValue("purpose", "test"))
			Expect(stored.GetSpec().HasMinimumBootVolumeSizeGib()).To(BeFalse())
		})
	})

	Describe("Secure Boot declaration", func() {
		var server *PrivateDiskImagesServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		create := func(name string, declaration *bool) *privatev1.DiskImage {
			response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType:               privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:                "quay.io/test:" + name,
						Architecture:             []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
						UefiSecureBootCompatible: declaration,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		get := func(id string) *privatev1.DiskImage {
			response, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		updateDeclaration := func(id string, declaration *bool) (*privatev1.DiskImagesUpdateResponse, error) {
			return server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: id,
					Spec: privatev1.DiskImageSpec_builder{
						UefiSecureBootCompatible: declaration,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.uefi_secure_boot_compatible"}},
			}.Build())
		}

		It("creates no declaration when omitted", func() {
			object := create("secure-boot-absent", nil)
			Expect(object.GetSpec().HasUefiSecureBootCompatible()).To(BeFalse())
			stored := get(object.GetId())
			Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeFalse())
			Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(BeFalse())
		})

		DescribeTable("stores an explicit declaration on create",
			func(declaration bool) {
				object := create(fmt.Sprintf("secure-boot-%t", declaration), new(declaration))
				Expect(object.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(object.GetSpec().GetUefiSecureBootCompatible()).To(Equal(declaration))
				stored := get(object.GetId())
				Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(Equal(declaration))
			},
			Entry("compatible", true),
			Entry("incompatible", false),
		)

		DescribeTable("sets or changes the declaration on masked updates",
			func(initial, updated *bool) {
				object := create("secure-boot-update", initial)
				response, err := updateDeclaration(object.GetId(), updated)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUefiSecureBootCompatible()).To(Equal(*updated))
				stored := get(object.GetId())
				Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(Equal(*updated))
			},
			Entry("adds a compatible declaration", nil, new(true)),
			Entry("adds an incompatible declaration", nil, new(false)),
			Entry("changes compatible to incompatible", new(true), new(false)),
			Entry("changes incompatible to compatible", new(false), new(true)),
		)

		It("sets an explicit incompatible declaration when the mask path carries no value", func() {
			object := create("secure-boot-clear", new(true))
			response, err := updateDeclaration(object.GetId(), nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
			Expect(response.GetObject().GetSpec().GetUefiSecureBootCompatible()).To(BeFalse())
			stored := get(object.GetId())
			Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
			Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(BeFalse())
		})

		It("preserves the stored declaration when the mask path is omitted", func() {
			object := create("secure-boot-preserve", new(true))
			response, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels: map[string]string{"purpose": "declaration-preserve"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
			stored := get(object.GetId())
			Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
			Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(BeTrue())
		})

		DescribeTable("merges the declaration on updates without a mask",
			func(updated *bool, expected bool) {
				object := create("secure-boot-merge", new(true))
				_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: object.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:               privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:                "quay.io/test:secure-boot-merge",
							Architecture:             []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
							UefiSecureBootCompatible: updated,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				stored := get(object.GetId())
				Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(Equal(expected))
			},
			Entry("overwrites with an explicit value", new(false), false),
			Entry("preserves when the update omits the field", nil, true),
		)

		Describe("updates with existing bare metal references", func() {
			var tx database.Tx

			exec := func(query string, args ...any) {
				GinkgoHelper()
				_, err := tx.Exec(ctx, query, args...)
				Expect(err).NotTo(HaveOccurred())
			}

			BeforeEach(func() {
				var err error
				tx, err = database.TxFromContext(ctx)
				Expect(err).NotTo(HaveOccurred())
				exec(`insert into bare_metal_instance_types (id, name, tenant, data)
					values ('secure-boot-type-amd64', 'secure-boot-type-amd64', 'shared',
						jsonb_build_object('spec', jsonb_build_object('hardware',
							jsonb_build_object('cpu', jsonb_build_object('architecture', 'amd64')))))`)
				exec(`insert into bare_metal_instance_templates (id, name, tenant, data)
					values ('secure-boot-template', 'secure-boot-template', $1,
						'{"instance_type":{"id":"secure-boot-type-amd64"}}')`, testTenant)
			})

			insertInstance := func(imageID string) {
				GinkgoHelper()
				exec(`insert into bare_metal_instances (id, name, tenant, data)
					values ('secure-boot-dependent', 'secure-boot-dependent', $1,
						jsonb_build_object('spec', jsonb_build_object(
							'instance_type', jsonb_build_object('id', 'secure-boot-type-amd64'),
							'disk_image', jsonb_build_object('id', $2::text))))`, testTenant, imageID)
			}

			It("succeeds while instances and catalog items reference the image", func() {
				object := create("secure-boot-referenced", nil)
				insertInstance(object.GetId())
				exec(`insert into bare_metal_instance_catalog_items (id, name, tenant, data)
					values ('secure-boot-catalog', 'secure-boot-catalog', $1, jsonb_build_object(
						'template', jsonb_build_object('id', 'secure-boot-template'),
						'fields', jsonb_build_object(
							'instance_type', jsonb_build_object('locked', jsonb_build_object('id', 'secure-boot-type-amd64')),
							'disk_image', jsonb_build_object('locked', jsonb_build_object('id', $2::text))),
						'published', true))`, testTenant, object.GetId())

				response, err := updateDeclaration(object.GetId(), new(true))
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUefiSecureBootCompatible()).To(BeTrue())
				stored := get(object.GetId())
				Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(BeTrue())
			})
		})

		Describe("shared image authorization", func() {
			createShared := func(name string) *privatev1.DiskImage {
				response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:   privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:    "quay.io/test:" + name,
							Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			// The merged update request carries the stored tenant, so updating a
			// shared image goes through tenant assignment validation: shared is
			// visible to every subject but assignable only to admins.
			It("denies declaration updates on shared images for ordinary tenants", func() {
				shared := createShared("secure-boot-shared-denied")

				visibility, err := auth.NewVisibility().AddVisibleTenants(testTenant, auth.SharedTenant).Build()
				Expect(err).ToNot(HaveOccurred())
				restricted := auth.NewMockTenancyLogic(ctrl)
				restricted.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(testTenant, nil).
					AnyTimes()
				restricted.EXPECT().DetermineVisibility(gomock.Any()).
					Return(visibility, nil).
					AnyTimes()
				restricted.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet(testTenant), nil).
					AnyTimes()
				restrictedServer, err := NewPrivateDiskImagesServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restricted).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = restrictedServer.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
					Object: privatev1.DiskImage_builder{
						Id: shared.GetId(),
						Spec: privatev1.DiskImageSpec_builder{
							UefiSecureBootCompatible: new(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.uefi_secure_boot_compatible"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
				Expect(grpcstatus.Convert(err).Message()).To(Equal("you are not authorized to use the specified tenant"))

				stored := get(shared.GetId())
				Expect(stored.GetSpec().HasUefiSecureBootCompatible()).To(BeFalse())
			})

			It("allows declaration updates on shared images for cloud provider admins", func() {
				shared := createShared("secure-boot-shared-admin")

				response, err := updateDeclaration(shared.GetId(), new(true))
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUefiSecureBootCompatible()).To(BeTrue())
				stored := get(shared.GetId())
				Expect(stored.GetSpec().GetUefiSecureBootCompatible()).To(BeTrue())
			})
		})
	})

	Describe("pull_secret", func() {
		var (
			server     *PrivateDiskImagesServer
			secretsDao *dao.GenericDAO[*privatev1.Secret]
		)

		BeforeEach(func() {
			var err error
			server, err = NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createPullSecret := func(name string) *privatev1.Secret {
			GinkgoHelper()
			response, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:   name,
					Tenant: testTenant,
				}.Build(),
				Data: map[string][]byte{
					".dockerconfigjson": []byte(`{"auths":{}}`),
				},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createImage := func(name string, pullSecret *privatev1.SecretReference) *privatev1.DiskImage {
			GinkgoHelper()
			response, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   name,
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						PullSecret: pullSecret,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		It("sets, changes, and clears pull_secret", func() {
			secretA := createPullSecret("pull-a")
			secretB := createPullSecret("pull-b")

			image := createImage("image-with-pull", privatev1.SecretReference_builder{
				Name: secretA.GetMetadata().GetName(),
			}.Build())
			Expect(image.GetSpec().GetPullSecret().GetId()).To(Equal(secretA.GetId()))
			Expect(image.GetSpec().GetPullSecret().GetName()).To(Equal(secretA.GetMetadata().GetName()))

			updated, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						PullSecret: privatev1.SecretReference_builder{Id: secretB.GetId()}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pull_secret"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetPullSecret().GetId()).To(Equal(secretB.GetId()))

			cleared, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id:   image.GetId(),
					Spec: privatev1.DiskImageSpec_builder{}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pull_secret"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(cleared.GetObject().GetSpec().GetPullSecret()).To(BeNil())
		})

		It("rejects pull_secret subpath update masks", func() {
			secret := createPullSecret("pull-subpath")
			image := createImage("image-subpath-mask", privatev1.SecretReference_builder{
				Id: secret.GetId(),
			}.Build())

			_, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Spec: privatev1.DiskImageSpec_builder{
						PullSecret: privatev1.SecretReference_builder{Id: "other-id"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pull_secret.id"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec.pull_secret.id"))
			Expect(err.Error()).To(ContainSubstring("spec.pull_secret"))
		})

		It("replaces pull_secret on a no-mask name-only update", func() {
			secretA := createPullSecret("pull-merge-a")
			secretB := createPullSecret("pull-merge-b")
			image := createImage("image-merge-pull", privatev1.SecretReference_builder{
				Id: secretA.GetId(),
			}.Build())

			updated, err := server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: image.GetMetadata().GetVersion(),
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  image.GetSpec().GetSourceRef(),
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						Lifecycle: image.GetSpec().GetLifecycle(),
						PullSecret: privatev1.SecretReference_builder{
							Name: secretB.GetMetadata().GetName(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetPullSecret().GetId()).To(Equal(secretB.GetId()))
			Expect(updated.GetObject().GetSpec().GetPullSecret().GetName()).To(
				Equal(secretB.GetMetadata().GetName()))
		})

		It("allows unrelated updates without re-resolving an undiscoverable pull_secret", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "diskimage-keep-pull",
				Metadata: privatev1.Metadata_builder{
					Name: "diskimage-keep-pull", Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			hiddenSecret, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:    "keep-pull",
					Tenant:  testTenant,
					Project: "diskimage-keep-pull",
				}.Build(),
				Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			image := createImage("image-keep-pull", privatev1.SecretReference_builder{
				Id: hiddenSecret.GetObject().GetId(),
			}.Build())

			restrictedVisibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(restrictedVisibility, nil).AnyTimes()

			restrictedServer, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			updated, err := restrictedServer.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels: map[string]string{"env": "test"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("env", "test"))
			// Redaction still hides the undiscoverable Secret on the response.
			Expect(updated.GetObject().GetSpec().GetPullSecret()).To(BeNil())
			Expect(updated.GetObject().GetStatus().GetPullSecretSet()).To(BeTrue())

			stored, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: image.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetPullSecret().GetId()).To(
				Equal(hiddenSecret.GetObject().GetId()))
		})

		It("preserves an undiscoverable pull_secret when update_mask replaces parent spec", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "diskimage-keep-spec",
				Metadata: privatev1.Metadata_builder{
					Name: "diskimage-keep-spec", Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			hiddenSecret, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:    "keep-spec-pull",
					Tenant:  testTenant,
					Project: "diskimage-keep-spec",
				}.Build(),
				Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			image := createImage("image-keep-spec", privatev1.SecretReference_builder{
				Id: hiddenSecret.GetObject().GetId(),
			}.Build())

			restrictedVisibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(restrictedVisibility, nil).AnyTimes()

			restrictedServer, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Simulate a redacted Get: Spec without pull_secret, then Update with mask "spec".
			updated, err := restrictedServer.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: image.GetMetadata().GetVersion(),
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType:    image.GetSpec().GetSourceType(),
						SourceRef:     image.GetSpec().GetSourceRef(),
						GuestOsFamily: image.GetSpec().GetGuestOsFamily(),
						Architecture:  image.GetSpec().GetArchitecture(),
						Lifecycle:     image.GetSpec().GetLifecycle(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetPullSecret()).To(BeNil())
			Expect(updated.GetObject().GetStatus().GetPullSecretSet()).To(BeTrue())

			stored, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: image.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetPullSecret().GetId()).To(
				Equal(hiddenSecret.GetObject().GetId()))
		})

		It("allows create without a pull_secret", func() {
			image := createImage("public-image", nil)
			Expect(image.GetSpec().GetPullSecret()).To(BeNil())
			Expect(image.GetStatus().GetPullSecretSet()).To(BeFalse())
		})

		It("rejects a wrong secret type", func() {
			opaque, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "opaque-secret",
					Tenant: testTenant,
				}.Build(),
				Data: map[string][]byte{"key": []byte("value")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "wrong-type-image",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						PullSecret: privatev1.SecretReference_builder{Id: opaque.GetObject().GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("SECRET_TYPE_PULL_SECRET"))
		})

		It("rejects a nonexistent pull_secret", func() {
			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "missing-secret-image",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						PullSecret: privatev1.SecretReference_builder{Id: "missing-secret-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		It("rejects a scope-only pull_secret without id or name instead of clearing", func() {
			secret := createPullSecret("keep-on-bad-ref")
			image := createImage("image-keep-on-bad-ref", privatev1.SecretReference_builder{
				Id: secret.GetId(),
			}.Build())
			Expect(image.GetSpec().GetPullSecret().GetId()).To(Equal(secret.GetId()))

			_, err := server.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "shared-only-create",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						PullSecret: privatev1.SecretReference_builder{Shared: true}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("must specify id or name"))

			_, err = server.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id: image.GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: image.GetMetadata().GetVersion(),
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						PullSecret: privatev1.SecretReference_builder{Shared: true}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pull_secret"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("must specify id or name"))

			stored, err := server.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: image.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetPullSecret().GetId()).To(Equal(secret.GetId()))
		})

		It("rejects a pull_secret the caller cannot discover", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "diskimage-hidden-creds",
				Metadata: privatev1.Metadata_builder{
					Name: "diskimage-hidden-creds", Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			hiddenSecret, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:    "hidden-pull",
					Tenant:  testTenant,
					Project: "diskimage-hidden-creds",
				}.Build(),
				Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Default-project visibility only — the Secret's project is hidden.
			restrictedVisibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(restrictedVisibility, nil).AnyTimes()

			restrictedServer, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = restrictedServer.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "no-permission-image",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:41",
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
						PullSecret: privatev1.SecretReference_builder{
							Id: hiddenSecret.GetObject().GetId(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("not found"))
		})

		It("hides pull_secret on Get and List when the caller cannot discover it", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "diskimage-redact-creds",
				Metadata: privatev1.Metadata_builder{
					Name: "diskimage-redact-creds", Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			hiddenSecret, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:    "provider-pull",
					Tenant:  testTenant,
					Project: "diskimage-redact-creds",
				}.Build(),
				Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			image := createImage("image-redact-pull", privatev1.SecretReference_builder{
				Id: hiddenSecret.GetObject().GetId(),
			}.Build())
			Expect(image.GetSpec().GetPullSecret().GetId()).To(Equal(hiddenSecret.GetObject().GetId()))

			restrictedVisibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(restrictedVisibility, nil).AnyTimes()

			restrictedServer, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			got, err := restrictedServer.Get(ctx, privatev1.DiskImagesGetRequest_builder{
				Id: image.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetPullSecret()).To(BeNil())
			Expect(got.GetObject().GetStatus().GetPullSecretSet()).To(BeTrue())

			listed, err := restrictedServer.List(ctx, privatev1.DiskImagesListRequest_builder{
				Filter: new(fmt.Sprintf("this.id == '%s'", image.GetId())),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			Expect(listed.GetItems()[0].GetSpec().GetPullSecret()).To(BeNil())
			Expect(listed.GetItems()[0].GetStatus().GetPullSecretSet()).To(BeTrue())
		})

		It("rejects List filters on spec.pull_secret so membership cannot disclose a hidden reference", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "diskimage-filter-oracle",
				Metadata: privatev1.Metadata_builder{
					Name: "diskimage-filter-oracle", Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			hiddenSecret, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
				Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				Metadata: privatev1.Metadata_builder{
					Name:    "oracle-pull",
					Tenant:  testTenant,
					Project: "diskimage-filter-oracle",
				}.Build(),
				Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			image := createImage("image-filter-oracle", privatev1.SecretReference_builder{
				Id: hiddenSecret.GetObject().GetId(),
			}.Build())

			restrictedVisibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(restrictedVisibility, nil).AnyTimes()

			restrictedServer, err := NewPrivateDiskImagesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = restrictedServer.List(ctx, privatev1.DiskImagesListRequest_builder{
				Filter: new(fmt.Sprintf("this.spec.pull_secret.id == '%s'",
					hiddenSecret.GetObject().GetId())),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec.pull_secret"))

			// Membership via an allowed filter still returns the image; only the
			// field is redacted.
			listed, err := restrictedServer.List(ctx, privatev1.DiskImagesListRequest_builder{
				Filter: new(fmt.Sprintf("this.id == '%s'", image.GetId())),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			Expect(listed.GetItems()[0].GetSpec().GetPullSecret()).To(BeNil())
			Expect(listed.GetItems()[0].GetStatus().GetPullSecretSet()).To(BeTrue())
		})
	})
})
