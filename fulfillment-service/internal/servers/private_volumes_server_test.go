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
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
)

var _ = Describe("Private volumes server", func() {
	Describe("Creation", func() {
		stubResolver := TierResolverFunc(func(_ context.Context, _ string) (*TierResolution, error) {
			return &TierResolution{
				Provider: "test-provider",
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
			}, nil
		})

		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetTierResolver(stubResolver).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateVolumesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetTierResolver(stubResolver).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTierResolver(stubResolver).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Can be built without a tier resolver (used by the read-only public delegate)", func() {
			server, err := NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails Create if tier resolver is not set", func() {
			server, err := NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "no-resolver"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("tier resolver is not configured"))
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateVolumesServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetTierResolver(func(_ context.Context, _ string) (*TierResolution, error) {
					return &TierResolution{
						Provider: "test-provider",
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
					}, nil
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = diskImagesDao.Create().SetObject(
				privatev1.DiskImage_builder{
					Id: "img-rhel-10",
					Metadata: privatev1.Metadata_builder{
						Name:   "rhel-10",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		createVolume := func() *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createVolumeWithName := func(name string) *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createStandaloneVolume := func() *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "standalone-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     50,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createVolumeWithOwner := func(reference string) *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "owned-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier:     "gold",
						SizeGib:         100,
						AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: reference}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createVolumeWithDiskImage := func(imageID string) *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "image-backed-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskImage: privatev1.DiskImageReference_builder{
							Id: imageID,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createVolumeWithTarget := func(diskKey string) *privatev1.Volume {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "targeted-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskKey:     proto.String(diskKey),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		Describe("applyVolumeUpdate", func() {
			// storedVolume carries every maskable field so each spec can focus
			// on the path under test and assert siblings are preserved.
			storedVolume := func() *privatev1.Volume {
				return privatev1.Volume_builder{
					Id:       "vol-apply",
					Metadata: privatev1.Metadata_builder{Name: "test-volume"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"zone": "z1", "rack": "r1"},
						}.Build(),
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-original"}.Build(),
						DiskImage: privatev1.DiskImageReference_builder{
							Id:   "img-original",
							Name: "rhel-10",
						}.Build(),
						DiskKey:     proto.String("boot"),
						SuppliedHub: "hub-stored",
					}.Build(),
					Status: privatev1.VolumeStatus_builder{
						State:    privatev1.VolumeState_VOLUME_STATE_PENDING,
						Provider: "test-provider",
					}.Build(),
				}.Build()
			}

			// apply runs applyVolumeUpdate on a fresh clone of the stored volume,
			// mirroring the Update flow. A nil paths list means no mask.
			apply := func(update *privatev1.Volume, paths ...string) (*privatev1.Volume, error) {
				var mask *fieldmaskpb.FieldMask
				if paths != nil {
					mask = &fieldmaskpb.FieldMask{Paths: paths}
				}
				return server.applyVolumeUpdate(cloneVolume(storedVolume()), update, mask)
			}

			It("merges the whole update when no mask is provided", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						SizeGib:         200,
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-merged"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update)
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetSizeGib()).To(Equal(int64(200)))
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(Equal("ci-merged"))
				Expect(merged.GetSpec().GetStorageTier()).To(Equal("gold"))
			})

			It("applies masked scalar spec fields", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{StorageTier: "silver"}.Build(),
				}.Build()

				merged, err := apply(update, "spec.storage_tier")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetStorageTier()).To(Equal("silver"))
				Expect(merged.GetSpec().GetSizeGib()).To(Equal(int64(100)))
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(Equal("ci-original"))
			})

			It("applies masked status fields", func() {
				update := privatev1.Volume_builder{
					Status: privatev1.VolumeStatus_builder{Provider: "vast-2"}.Build(),
				}.Build()

				merged, err := apply(update, "status.provider")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetStatus().GetProvider()).To(Equal("vast-2"))
			})

			It("replaces the owner for the exact mask path", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.compute_instance")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(Equal("ci-other"))
			})

			It("clears the owner for the exact mask path when the update omits it", func() {
				update := privatev1.Volume_builder{}.Build()

				merged, err := apply(update, "spec.compute_instance")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetComputeInstance()).To(BeNil())
			})

			It("applies a nested owner field, preserving stored siblings", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.compute_instance.id")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(Equal("ci-other"))
			})

			It("clears a nested owner field when the update omits the owner", func() {
				update := privatev1.Volume_builder{}.Build()

				merged, err := apply(update, "spec.compute_instance.id")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetComputeInstance()).ToNot(BeNil())
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(BeEmpty())
			})

			It("applies nested disk_image fields and scalar placement fields, preserving stored siblings", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						DiskImage: privatev1.DiskImageReference_builder{Name: "fedora"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.disk_image.name", "spec.disk_key")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetDiskImage().GetName()).To(Equal("fedora"))
				Expect(merged.GetSpec().GetDiskImage().GetId()).To(Equal("img-original"))
				Expect(merged.GetSpec().GetDiskKey()).To(BeEmpty())
				Expect(merged.GetSpec().GetSuppliedHub()).To(Equal("hub-stored"))
			})

			It("keeps a repeated nested value equal to the stored object", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-original"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.compute_instance.id")
				Expect(err).ToNot(HaveOccurred())
				Expect(validateVolumeImmutability(merged, storedVolume())).To(Succeed())
			})

			It("routes a nested owner change to the immutability check", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.compute_instance.id")
				Expect(err).ToNot(HaveOccurred())
				immutableErr := validateVolumeImmutability(merged, storedVolume())
				Expect(immutableErr).To(HaveOccurred())
				st, ok := status.FromError(immutableErr)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("spec.owner"))
			})

			It("routes a nested disk image change to the immutability check", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						DiskImage: privatev1.DiskImageReference_builder{Id: "img-other"}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.disk_image.id")
				Expect(err).ToNot(HaveOccurred())
				immutableErr := validateVolumeImmutability(merged, storedVolume())
				Expect(immutableErr).To(HaveOccurred())
				st, ok := status.FromError(immutableErr)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("spec.disk_image"))
			})

			It("replaces the whole topology for the exact mask path", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"osac.io/node": "worker-1"},
						}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.topology")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(Equal(
					map[string]string{"osac.io/node": "worker-1"}))
			})

			It("replaces the segments map for the map mask path", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"zone": "z9"},
						}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.topology.segments")
				Expect(err).ToNot(HaveOccurred())
				// The stored rack segment is gone: the whole map is replaced.
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(Equal(
					map[string]string{"zone": "z9"}))
			})

			It("clears the segments map when the update omits topology", func() {
				update := privatev1.Volume_builder{}.Build()

				merged, err := apply(update, "spec.topology.segments")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(BeEmpty())
			})

			It("sets a single segment key, preserving the other keys", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"zone": "z9"},
						}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.topology.segments.zone")
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(Equal(
					map[string]string{"zone": "z9", "rack": "r1"}))
			})

			It("creates the topology when segments are applied to a volume without one", func() {
				noTopology := cloneVolume(storedVolume())
				noTopology.GetSpec().SetTopology(nil)
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"zone": "z9"},
						}.Build(),
					}.Build(),
				}.Build()

				merged, err := server.applyVolumeUpdate(noTopology, update,
					&fieldmaskpb.FieldMask{Paths: []string{"spec.topology.segments"}})
				Expect(err).ToNot(HaveOccurred())
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(Equal(
					map[string]string{"zone": "z9"}))
			})

			It("rejects unknown mask paths", func() {
				_, err := apply(privatev1.Volume_builder{}.Build(), "spec.nonexistent")
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("nonexistent"))
			})

			It("detaches values aliased from the request", func() {
				update := privatev1.Volume_builder{
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{"zone": "z9"},
						}.Build(),
					}.Build(),
				}.Build()

				merged, err := apply(update, "spec.compute_instance", "spec.topology.segments")
				Expect(err).ToNot(HaveOccurred())
				update.GetSpec().GetComputeInstance().SetId("ci-mutated")
				update.GetSpec().GetTopology().SetSegments(map[string]string{"zone": "mutated"})
				Expect(merged.GetSpec().GetComputeInstance().GetId()).To(Equal("ci-other"))
				Expect(merged.GetSpec().GetTopology().GetSegments()).To(Equal(
					map[string]string{"zone": "z9"}))
			})
		})

		It("Creates and gets a volume", func() {
			created := createVolume()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetStorageTier()).To(Equal("gold"))
			Expect(created.GetSpec().GetSizeGib()).To(Equal(int64(100)))
			Expect(created.GetSpec().GetAccessMode()).To(Equal(
				privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE))
			Expect(created.GetStatus().GetState()).To(Equal(
				privatev1.VolumeState_VOLUME_STATE_PENDING))
			Expect(created.GetStatus().GetProvider()).To(Equal("test-provider"))

			getResponse, err := server.Get(ctx, privatev1.VolumesGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			obj := getResponse.GetObject()
			Expect(obj.GetId()).To(Equal(created.GetId()))
			Expect(obj.GetSpec().GetStorageTier()).To(Equal("gold"))
		})

		DescribeTable("signals a pre-write parent lookup failure and subsequently persists one inventory record",
			func(diskKey string, lookupErr error, expectedCode codes.Code) {
				disk := privatev1.ComputeInstanceDisk_builder{
					SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Name: "gold"}.Build(),
				}.Build()
				parent := privatev1.ComputeInstance_builder{
					Id:       uuid.NewString(),
					Metadata: privatev1.Metadata_builder{Name: "inventory-parent", Tenant: testTenant, Creator: "system", Finalizers: []string{finalizers.Controller}}.Build(),
					Spec:     privatev1.ComputeInstanceSpec_builder{BootDisk: disk}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
						privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: diskKey, State: privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN}.Build(),
					}}.Build(),
				}.Build()
				if diskKey != "boot" {
					parent.GetSpec().SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{proto.Clone(disk).(*privatev1.ComputeInstanceDisk)}}.Build())
				}
				_, err := server.computeInstances.dao.Create().SetObject(parent).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(suiteTx.End(ctx)).To(Succeed())
				suiteTx, err = tm.Begin(context.Background())
				Expect(err).NotTo(HaveOccurred())
				ctx = database.TxIntoContext(context.Background(), suiteTx)
				volume := privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "ci-" + parent.GetId() + "-" + diskKey, Tenant: testTenant}.Build(),
					Spec: privatev1.VolumeSpec_builder{StorageTier: "gold", SizeGib: 100,
						AccessMode: privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology:   privatev1.VolumeTopology_builder{Segments: map[string]string{"osac.io/node": "osac-volume-registration-pending"}}.Build(),
					}.Build(),
				}.Build()
				failedTx := database.NewMockTx(ctrl)
				failedTx.EXPECT().Query(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(suiteTx.Query).AnyTimes()
				failedTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(suiteTx.QueryRow).AnyTimes()
				failedTx.EXPECT().ReportError(gomock.Any()).DoAndReturn(suiteTx.ReportError).AnyTimes()
				failedTx.EXPECT().Savepoint(gomock.Any(), gomock.Any()).Return(lookupErr)
				_, err = server.Create(database.TxIntoContext(ctx, failedTx), privatev1.VolumesCreateRequest_builder{Object: volume}.Build())
				Expect(status.Code(err)).To(Equal(expectedCode))
				encoded, encodeErr := proto.Marshal(status.Convert(err).Proto())
				Expect(encodeErr).NotTo(HaveOccurred())
				decoded := status.New(codes.OK, "").Proto()
				Expect(proto.Unmarshal(encoded, decoded)).To(Succeed())
				details := status.FromProto(decoded).Details()
				Expect(details).To(HaveLen(1))
				info, ok := details[0].(*errdetails.ErrorInfo)
				Expect(ok).To(BeTrue())
				Expect(info.GetReason()).To(Equal("VOLUME_CREATE_NOT_PERSISTED"))
				Expect(info.GetDomain()).To(Equal("osac.private.v1.Volumes"))
				Expect(suiteTx.End(ctx)).To(Succeed())
				suiteTx, err = tm.Begin(context.Background())
				Expect(err).NotTo(HaveOccurred())
				ctx = database.TxIntoContext(context.Background(), suiteTx)
				listed, err := server.List(ctx, &privatev1.VolumesListRequest{})
				Expect(err).NotTo(HaveOccurred())
				Expect(listed.GetItems()).To(BeEmpty())
				created, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{Object: volume}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(created.GetObject().GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_AVAILABLE))
				Expect(suiteTx.End(ctx)).To(Succeed())
				suiteTx, err = tm.Begin(context.Background())
				Expect(err).NotTo(HaveOccurred())
				ctx = database.TxIntoContext(context.Background(), suiteTx)
				listed, err = server.List(ctx, &privatev1.VolumesListRequest{})
				Expect(err).NotTo(HaveOccurred())
				Expect(listed.GetItems()).To(HaveLen(1))
				Expect(listed.GetItems()[0].GetId()).To(Equal(created.GetObject().GetId()))
			},
			Entry("boot", "boot", status.Error(codes.Unavailable, "parent read unavailable"), codes.Unavailable),
			Entry("data", "disk-1", status.Error(codes.Unavailable, "parent read unavailable"), codes.Unavailable),
			Entry("canceled parent lookup", "boot", context.Canceled, codes.Canceled),
			Entry("parent lookup deadline", "boot", context.DeadlineExceeded, codes.DeadlineExceeded))

		DescribeTable("persists registration-only inventory state through private and public reads",
			func(segments map[string]string, inventory, suppliedStatus bool, diskKey string) {
				name := "registered-disk"
				if inventory {
					disk := privatev1.ComputeInstanceDisk_builder{
						SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Name: "gold"}.Build(),
					}.Build()
					parent := privatev1.ComputeInstance_builder{
						Id:       uuid.NewString(),
						Metadata: privatev1.Metadata_builder{Name: "inventory-parent", Tenant: testTenant, Creator: "system", Finalizers: []string{finalizers.Controller}}.Build(),
						Spec:     privatev1.ComputeInstanceSpec_builder{BootDisk: disk}.Build(),
						Status: privatev1.ComputeInstanceStatus_builder{VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
							privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: diskKey, State: privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN}.Build(),
						}}.Build(),
					}.Build()
					if diskKey != "boot" {
						parent.GetSpec().SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{proto.Clone(disk).(*privatev1.ComputeInstanceDisk)}}.Build())
					}
					_, err := server.computeInstances.dao.Create().SetObject(parent).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					name = "ci-" + parent.GetId() + "-" + diskKey
				}
				volume := privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold", SizeGib: 100,
						AccessMode: privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology:   privatev1.VolumeTopology_builder{Segments: segments}.Build(),
					}.Build(),
				}.Build()
				if suppliedStatus {
					volume.SetStatus(privatev1.VolumeStatus_builder{
						State: privatev1.VolumeState_VOLUME_STATE_FAILED, Message: new("stale failure"),
						StateTransitionTime: timestamppb.New(time.Unix(1, 0)),
						VendorVolumeId:      "caller-supplied-id", ProvisionedSizeGib: 999, Hub: "caller-hub",
						VendorContext: map[string]string{"caller": "context"},
						Provider:      "caller-provider", Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
					}.Build())
				}
				before := time.Now().Truncate(time.Second)
				created, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{Object: volume}.Build())
				Expect(err).NotTo(HaveOccurred())
				stored, err := server.Get(ctx, privatev1.VolumesGetRequest_builder{Id: created.GetObject().GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(proto.Equal(created.GetObject(), stored.GetObject())).To(BeTrue())
				actual := stored.GetObject()
				state := privatev1.VolumeState_VOLUME_STATE_PENDING
				if inventory {
					state = privatev1.VolumeState_VOLUME_STATE_AVAILABLE
					Expect(actual.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
					Expect(actual.GetStatus().GetStateTransitionTime().GetNanos()).To(BeZero())
					Expect(actual.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">=", before))
					Expect(actual.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally("<=", time.Now()))
					Expect(actual.GetStatus().GetMessage()).To(BeEmpty())
				}
				Expect(actual.GetStatus().GetState()).To(Equal(state))
				Expect(actual.GetStatus().GetVendorVolumeId()).To(BeEmpty())
				Expect(actual.GetStatus().GetProvisionedSizeGib()).To(BeZero())
				Expect(actual.GetStatus().GetVendorContext()).To(BeEmpty())
				Expect(actual.GetStatus().GetHub()).To(BeEmpty())
				Expect(actual.GetStatus().GetProvider()).To(Equal("test-provider"))
				Expect(actual.GetStatus().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
				Expect(actual.GetSpec().GetSizeGib()).To(Equal(int64(100)))
				Expect(actual.GetMetadata().GetTenant()).To(Equal(testTenant))
				publicServer, err := NewVolumesServer().SetLogger(logger).
					SetAttributionLogic(attribution).SetTenancyLogic(tenancy).
					SetTierResolver(server.tierResolver).Build()
				Expect(err).NotTo(HaveOccurred())
				public, err := publicServer.Get(ctx, publicv1.VolumesGetRequest_builder{Id: actual.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(public.GetObject().GetStatus().GetState().String()).To(Equal(state.String()))
				Expect(public.GetObject().GetStatus().GetMessage()).To(Equal(actual.GetStatus().GetMessage()))
			},
			Entry("CI inventory", map[string]string{"osac.io/node": "osac-volume-registration-pending"}, true, false, "boot"),
			Entry("CI data inventory", map[string]string{"osac.io/node": "osac-volume-registration-pending"}, true, false, "disk-1"),
			Entry("CI inventory discards stale vendor status", map[string]string{"osac.io/node": "osac-volume-registration-pending"}, true, true, "boot"),
			Entry("ordinary CSI on the placeholder node", map[string]string{"osac.io/node": "osac-volume-registration-pending"}, false, false, "boot"),
			Entry("ordinary CSI", map[string]string{"osac.io/node": "worker-1"}, false, false, "boot"),
			Entry("empty topology", nil, false, false, "boot"),
			Entry("near match", map[string]string{"osac.io/node": "osac-volume-registration-pending-other"}, false, false, "boot"),
			Entry("extra key", map[string]string{"osac.io/node": "osac-volume-registration-pending", "zone": "a"}, false, false, "boot"),
		)

		DescribeTable("requires persisted UNKNOWN proof for in-flight Create",
			func(intent, matchingSpec, persisted bool, scenario string) {
				parent := privatev1.ComputeInstance_builder{
					Id:       uuid.NewString(),
					Metadata: privatev1.Metadata_builder{Name: "inventory-parent", Tenant: testTenant, Creator: "system", Finalizers: []string{finalizers.Controller}}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{BootDisk: privatev1.ComputeInstanceDisk_builder{
						SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Name: "gold"}.Build(),
					}.Build()}.Build(),
					Status: &privatev1.ComputeInstanceStatus{},
				}.Build()
				if intent {
					parent.GetStatus().SetVolumeRegistration([]*privatev1.ComputeInstanceVolumeRegistration{
						privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "boot", State: privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN}.Build(),
					})
				}
				switch scenario {
				case "never attempted":
					parent.GetStatus().GetVolumeRegistration()[0].SetState(privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED)
				case "noncommitted":
					parent.GetStatus().GetVolumeRegistration()[0].SetState(privatev1.ComputeInstanceVolumeRegistration_STATE_NON_COMMITTED_FAILURE)
				case "other project":
					projects, err := dao.NewGenericDAO[*privatev1.Project]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
					Expect(err).NotTo(HaveOccurred())
					_, err = projects.Create().SetObject(privatev1.Project_builder{
						Metadata: privatev1.Metadata_builder{Name: "other-project", Tenant: testTenant}.Build(),
					}.Build()).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					parent.GetMetadata().SetProject("other-project")
				case "other tenant":
					tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
					Expect(err).NotTo(HaveOccurred())
					_, err = tenants.Create().SetObject(privatev1.Tenant_builder{
						Id: "other-tenant", Metadata: privatev1.Metadata_builder{Name: "other-tenant", Tenant: "other-tenant"}.Build(),
					}.Build()).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					parent.GetMetadata().SetTenant("other-tenant")
				case "malformed parent":
					parent.SetId("not-a-uuid")
				case "non-system":
					caller := auth.NewMockAttributionLogic(ctrl)
					caller.EXPECT().DetermineAssignedCreator(gomock.Any()).Return("ordinary-caller", nil).AnyTimes()
					var err error
					server, err = NewPrivateVolumesServer().SetLogger(logger).SetAttributionLogic(caller).
						SetTenancyLogic(tenancy).SetTierResolver(server.tierResolver).Build()
					Expect(err).NotTo(HaveOccurred())
				}
				if persisted {
					_, err := server.computeInstances.dao.Create().SetObject(parent).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
				}
				size := int64(100)
				if !matchingSpec {
					size++
				}
				response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "ci-" + parent.GetId() + "-boot", Tenant: testTenant, Creator: "system"}.Build(),
					Spec: privatev1.VolumeSpec_builder{StorageTier: "gold", SizeGib: size, AccessMode: privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology: privatev1.VolumeTopology_builder{Segments: map[string]string{"osac.io/node": "osac-volume-registration-pending"}}.Build(),
					}.Build(),
				}.Build()}.Build())
				Expect(err).NotTo(HaveOccurred())
				stored, err := server.Get(ctx, privatev1.VolumesGetRequest_builder{Id: response.GetObject().GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(proto.Equal(stored.GetObject(), response.GetObject())).To(BeTrue())
				state := privatev1.VolumeState_VOLUME_STATE_PENDING
				if scenario == "non-system" {
					Expect(stored.GetObject().GetMetadata().GetCreator()).To(Equal("ordinary-caller"))
				}
				if intent && matchingSpec && persisted && scenario == "" {
					state = privatev1.VolumeState_VOLUME_STATE_AVAILABLE
					Expect(stored.GetObject().GetStatus().GetStateTransitionTime().GetNanos()).To(BeZero())
				}
				Expect(stored.GetObject().GetStatus().GetState()).To(Equal(state))
				Expect(stored.GetObject().GetSpec().GetTopology().GetSegments()["osac.io/node"]).To(Equal("osac-volume-registration-pending"))
				Expect(stored.GetObject().GetStatus().GetMessage()).To(BeEmpty())
				Expect(stored.GetObject().GetStatus().GetVendorVolumeId()).To(BeEmpty())
				Expect(stored.GetObject().GetStatus().GetProvisionedSizeGib()).To(BeZero())
			},
			Entry("in-flight system request", true, true, true, ""),
			Entry("ordinary old-node request never attempted", true, true, true, "never attempted"),
			Entry("ordinary old-node request noncommitted", true, true, true, "noncommitted"),
			Entry("ordinary old-node request without intent", false, true, true, ""),
			Entry("ordinary old-node request with different spec", true, false, true, ""),
			Entry("ordinary old-node request with a nonexistent parent", true, true, false, ""),
			Entry("ordinary old-node request with another project", true, true, true, "other project"),
			Entry("ordinary old-node request with another tenant", true, true, true, "other tenant"),
			Entry("ordinary old-node request with malformed parent hint", true, true, false, "malformed parent"),
			Entry("client cannot spoof system attribution", true, true, true, "non-system"),
		)

		It("stamps the resolved provider over caller-provided status", func() {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "provider-stamped-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
					Status: privatev1.VolumeStatus_builder{
						Provider: "caller-provider",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetProvider()).To(Equal("test-provider"))
		})

		It("Creates a standalone volume", func() {
			created := createStandaloneVolume()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetStorageTier()).To(Equal("gold"))
			Expect(created.GetSpec().GetSizeGib()).To(Equal(int64(50)))
			Expect(created.GetStatus().GetState()).To(Equal(
				privatev1.VolumeState_VOLUME_STATE_PENDING))
		})

		It("preserves requested topology segments", func() {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "topology-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology: privatev1.VolumeTopology_builder{
							Segments: map[string]string{
								"osac.io/node":                "worker-1",
								"topology.kubernetes.io/zone": "zone-a",
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTopology().GetSegments()).To(Equal(map[string]string{
				"osac.io/node":                "worker-1",
				"topology.kubernetes.io/zone": "zone-a",
			}))
		})

		It("rejects a vendor LVMS volume without a node topology segment", func() {
			server.tierResolver = func(_ context.Context, _ string) (*TierResolution, error) {
				return &TierResolution{
					Provider: "lvms",
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				}, nil
			}

			_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "missing-node"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "local",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			Expect(err).To(MatchError(ContainSubstring(`topology.segments["osac.io/node"]`)))

			listResponse, listErr := server.List(ctx, privatev1.VolumesListRequest_builder{}.Build())
			Expect(listErr).ToNot(HaveOccurred())
			Expect(listResponse.GetItems()).To(BeEmpty())
		})

		It("creates a ComputeInstance-owned LVMS disk without node topology", func() {
			server.tierResolver = func(_ context.Context, _ string) (*TierResolution, error) {
				return &TierResolution{
					Provider: "lvms",
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				}, nil
			}
			owner := privatev1.ComputeInstanceLocalReference_builder{Id: "ci-test"}.Build()
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "ci-ci-test-disk-1"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier:     "local",
						SizeGib:         100,
						AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: owner,
						DiskKey:         proto.String("disk-1"),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			volume := response.GetObject()
			Expect(volume.GetId()).ToNot(BeEmpty())
			Expect(volume.GetSpec().GetComputeInstance().GetId()).To(Equal(owner.GetId()))
			Expect(volume.GetSpec().HasTopology()).To(BeFalse())
			Expect(volume.GetStatus().GetProvider()).To(Equal("lvms"))
			Expect(volume.GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_PENDING))
		})

		It("accepts a node-local volume and preserves all topology segments", func() {
			server.tierResolver = func(_ context.Context, _ string) (*TierResolution, error) {
				return &TierResolution{
					Provider: "lvms",
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				}, nil
			}

			segments := map[string]string{
				"osac.io/node":                "worker-1",
				"topology.kubernetes.io/zone": "zone-a",
			}
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "node-local"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "local",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						Topology:    privatev1.VolumeTopology_builder{Segments: segments}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetProvider()).To(Equal("lvms"))
			Expect(response.GetObject().GetSpec().GetTopology().GetSegments()).To(Equal(segments))
		})

		It("allows a network volume without a node topology segment", func() {
			server.tierResolver = func(_ context.Context, _ string) (*TierResolution, error) {
				return &TierResolution{
					Provider: "vast",
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				}, nil
			}

			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "network-volume"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "network",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetProvider()).To(Equal("vast"))
		})

		It("List volumes", func() {
			const count = 5
			for i := range count {
				createVolumeWithName(fmt.Sprintf("volume-%d", i))
			}

			response, err := server.List(ctx, privatev1.VolumesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("List volumes with limit", func() {
			const count = 5
			for i := range count {
				createVolumeWithName(fmt.Sprintf("volume-%d", i))
			}

			response, err := server.List(ctx, privatev1.VolumesListRequest_builder{
				Limit: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
		})

		It("List volumes with filter", func() {
			const count = 3
			var ids []string
			for i := range count {
				obj := createVolumeWithName(fmt.Sprintf("volume-%d", i))
				ids = append(ids, obj.GetId())
			}

			for _, id := range ids {
				response, err := server.List(ctx, privatev1.VolumesListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", id)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(id))
			}
		})

		It("List volumes with order", func() {
			createVolumeWithName("aaa-volume")
			createVolumeWithName("zzz-volume")

			response, err := server.List(ctx, privatev1.VolumesListRequest_builder{
				Order: new("metadata.name asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
			Expect(response.GetItems()[0].GetMetadata().GetName()).To(Equal("aaa-volume"))
			Expect(response.GetItems()[1].GetMetadata().GetName()).To(Equal("zzz-volume"))
		})

		It("Update applies partial changes via field mask", func() {
			created := createVolume()

			updateResponse, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Status: privatev1.VolumeStatus_builder{
						State:               privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
						StateTransitionTime: timestamppb.Now(),
						VendorVolumeId:      "vast-vol-123",
						Provider:            "test-provider",
						Protocol:            privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.state",
					"status.state_transition_time",
					"status.vendor_volume_id",
					"status.provider",
					"status.protocol",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetStatus().GetState()).To(Equal(
				privatev1.VolumeState_VOLUME_STATE_AVAILABLE))
			Expect(updateResponse.GetObject().GetStatus().GetVendorVolumeId()).To(Equal("vast-vol-123"))
			Expect(updateResponse.GetObject().GetStatus().GetProvider()).To(Equal("test-provider"))
			Expect(updateResponse.GetObject().GetStatus().GetProtocol()).To(Equal(
				privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
			Expect(updateResponse.GetObject().GetSpec().GetStorageTier()).To(Equal("gold"))
		})

		It("Rejects updates that change the provider", func() {
			created := createVolume()

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Status: privatev1.VolumeStatus_builder{
						Provider: "vast-1",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.provider"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("status.provider"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Rejects updates that change the protocol", func() {
			created := createVolume()

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Status: privatev1.VolumeStatus_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.protocol"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("status.protocol"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Rejects creation of a volume whose owner has an unspecified type", func() {
			_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "unspecified-owner-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier:     "gold",
						SizeGib:         100,
						AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("non-empty id"))
		})

		It("Rejects creation of a volume whose disk image has no ID", func() {
			_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "empty-disk-image-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskImage:   privatev1.DiskImageReference_builder{}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("must specify id or name"))
		})

		It("Resolves a name-only disk image reference to its canonical form", func() {
			created, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "name-only-disk-image-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskImage: privatev1.DiskImageReference_builder{
							Name: "rhel-10",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			stored := created.GetObject().GetSpec().GetDiskImage()
			Expect(stored.GetId()).To(Equal("img-rhel-10"))
			Expect(stored.GetName()).To(Equal("rhel-10"))
			Expect(stored.GetTenant()).To(Equal(testTenant))
			Expect(stored.GetShared()).To(BeFalse())
		})

		It("Resolves an identifier-based disk image reference to its canonical form", func() {
			created, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "id-only-disk-image-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskImage: privatev1.DiskImageReference_builder{
							Id: "img-rhel-10",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			stored := created.GetObject().GetSpec().GetDiskImage()
			Expect(stored.GetId()).To(Equal("img-rhel-10"))
			Expect(stored.GetName()).To(Equal("rhel-10"))
			Expect(stored.GetTenant()).To(Equal(testTenant))
		})

		It("Rejects creation of a volume whose disk image cannot be resolved", func() {
			_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "missing-disk-image-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						DiskImage: privatev1.DiskImageReference_builder{
							Name: "no-such-image",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("Rejects updates that change the owner", func() {
			created := createVolumeWithOwner("ci-original")

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("spec.owner"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		DescribeTable("Rejects masked updates that change an immutable field",
			func(maskPath string, create func() *privatev1.Volume, changed *privatev1.VolumeSpec) {
				created := create()

				_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id:   created.GetId(),
						Spec: changed,
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{maskPath}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				expected := maskPath
				if maskPath == "spec.compute_instance" {
					// The immutability error labels the owner concept, not the arm.
					expected = "spec.owner"
				}
				Expect(st.Message()).To(ContainSubstring(expected))
				Expect(st.Message()).To(ContainSubstring("immutable"))
			},
			Entry("owner", "spec.compute_instance",
				func() *privatev1.Volume { return createVolumeWithOwner("ci-original") },
				privatev1.VolumeSpec_builder{
					ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-other"}.Build(),
				}.Build()),
			Entry("disk_image", "spec.disk_image",
				func() *privatev1.Volume { return createVolumeWithDiskImage("img-rhel-10") },
				privatev1.VolumeSpec_builder{
					DiskImage: privatev1.DiskImageReference_builder{Id: "img-other"}.Build(),
				}.Build()),
			Entry("disk_key", "spec.disk_key",
				func() *privatev1.Volume { return createVolumeWithTarget("boot") },
				privatev1.VolumeSpec_builder{
					DiskKey: proto.String("disk-1"),
				}.Build()),
		)

		It("Allows a masked update that repeats the stored owner", func() {
			created := createVolumeWithOwner("ci-original")

			updateResponse, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-original"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.compute_instance"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetComputeInstance().GetId()).To(Equal("ci-original"))
		})

		It("Rejects updates that add an owner to an ownerless volume", func() {
			created := createVolume()

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-added"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("spec.owner"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Rejects updates that change the disk image", func() {
			created := createVolumeWithDiskImage("img-rhel-10")

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						DiskImage: privatev1.DiskImageReference_builder{
							Id: "img-other",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("spec.disk_image"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Rejects updates that change the disk key", func() {
			created := createVolumeWithTarget("boot")

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						DiskKey: proto.String("disk-1"),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("spec.disk_key"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Rejects updates that change the supplied hub", func() {
			created := createVolumeWithTarget("boot")

			_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: created.GetId(),
					Spec: privatev1.VolumeSpec_builder{
						DiskKey:     proto.String("boot"),
						SuppliedHub: "hub-other",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("spec.supplied_hub"))
			Expect(st.Message()).To(ContainSubstring("immutable"))
		})

		It("Allows the first protocol assignment from unspecified", func() {
			existing := privatev1.Volume_builder{
				Status: privatev1.VolumeStatus_builder{}.Build(),
			}.Build()
			merged := privatev1.Volume_builder{
				Status: privatev1.VolumeStatus_builder{
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				}.Build(),
			}.Build()

			Expect(validateVolumeImmutability(merged, existing)).To(Succeed())
		})

		It("Allows the first provider assignment from empty", func() {
			existing := privatev1.Volume_builder{
				Status: privatev1.VolumeStatus_builder{}.Build(),
			}.Build()
			merged := privatev1.Volume_builder{
				Status: privatev1.VolumeStatus_builder{
					Provider: "test-provider",
				}.Build(),
			}.Build()

			Expect(validateVolumeImmutability(merged, existing)).To(Succeed())
		})

		It("Delete removes the object", func() {
			created := createVolume()

			_, err := server.Delete(ctx, privatev1.VolumesDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Get(ctx, privatev1.VolumesGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("Generates UUID for id ignoring caller-provided value", func() {
			callerProvidedId := "my-custom-id"
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Id: callerProvidedId,
					Metadata: privatev1.Metadata_builder{
						Name: "test-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).ToNot(Equal(callerProvidedId))
			_, err = uuid.Parse(response.GetObject().GetId())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Create always sets state to CREATING regardless of caller-provided state", func() {
			response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-volume",
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: "gold",
						SizeGib:     100,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
					Status: privatev1.VolumeStatus_builder{
						State: privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				privatev1.VolumeState_VOLUME_STATE_PENDING))
		})

		Describe("Validation", func() {
			It("Create without metadata.name fails", func() {
				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("metadata.name"))
			})

			It("Create without storage_tier fails", func() {
				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-volume",
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							SizeGib:    100,
							AccessMode: privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("storage_tier"))
			})

			It("Create without size_gib fails", func() {
				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-volume",
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("size_gib"))
			})

			It("Create without access_mode fails", func() {
				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-volume",
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("access_mode"))
			})

			It("Create without spec fails", func() {
				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-volume",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("spec"))
			})
		})

		Describe("Name uniqueness", func() {
			It("Create with duplicate active name fails", func() {
				createVolumeWithName("unique-name")

				_, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "unique-name",
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     50,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.AlreadyExists))
			})

			It("Create after delete of same name succeeds", func() {
				created := createVolumeWithName("reusable-name")

				_, err := server.Delete(ctx, privatev1.VolumesDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				second := createVolumeWithName("reusable-name")
				Expect(second.GetId()).ToNot(Equal(created.GetId()))
				Expect(second.GetMetadata().GetName()).To(Equal("reusable-name"))
			})
		})

		Describe("Spec immutability", func() {
			It("Rejects update that changes storage_tier", func() {
				created := createVolume()

				_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id: created.GetId(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "silver",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.storage_tier"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("storage_tier"))
			})

			It("Rejects update that changes size_gib and preserves the original value", func() {
				created := createVolume()

				_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id: created.GetId(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     999,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.size_gib"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("size_gib"))

				getResponse, err := server.Get(ctx, privatev1.VolumesGetRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetSizeGib()).To(Equal(int64(100)))
			})

			It("Rejects update that changes topology", func() {
				response, err := server.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "immutable-topology-volume",
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
							Topology: privatev1.VolumeTopology_builder{
								Segments: map[string]string{"osac.io/node": "worker-1"},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id: response.GetObject().GetId(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
							Topology: privatev1.VolumeTopology_builder{
								Segments: map[string]string{"osac.io/node": "worker-2"},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.topology"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("topology"))
			})

			It("Rejects update that changes access_mode", func() {
				created := createVolume()

				_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id: created.GetId(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_MANY,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.access_mode"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("access_mode"))
			})

			It("Allows update that sends unchanged spec values", func() {
				created := createVolume()

				_, err := server.Update(ctx, privatev1.VolumesUpdateRequest_builder{
					Object: privatev1.Volume_builder{
						Id: created.GetId(),
						Spec: privatev1.VolumeSpec_builder{
							StorageTier: "gold",
							SizeGib:     100,
							AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"spec.storage_tier",
						"spec.size_gib",
						"spec.access_mode",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
		})

		Describe("Signal", func() {
			It("Signal succeeds for existing volume", func() {
				created := createVolume()

				_, err := server.Signal(ctx, privatev1.VolumesSignalRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Signal fails for non-existent volume", func() {
				_, err := server.Signal(ctx, privatev1.VolumesSignalRequest_builder{
					Id: "non-existent-id",
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.NotFound))
			})
		})
	})
})
