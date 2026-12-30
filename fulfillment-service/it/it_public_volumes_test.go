/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"
	"maps"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	"github.com/osac-project/osac/osac-operator/api/volumecontext"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public volumes API", Label("area:storage"), func() {
	var (
		ctx context.Context

		publicVolumesClient   publicv1.VolumesClient
		privateVolumesClient  privatev1.VolumesClient
		storageBackendsClient privatev1.StorageBackendsClient
		storageTiersClient    privatev1.StorageTiersClient

		backendId string
		tierId    string
		tierName  string
	)

	const testBackendPassword = "test-password"

	BeforeEach(func() {
		ctx = context.Background()

		publicVolumesClient = publicv1.NewVolumesClient(tool.ExternalView().UserConn())
		privateVolumesClient = privatev1.NewVolumesClient(tool.InternalView().AdminConn())
		storageBackendsClient = privatev1.NewStorageBackendsClient(tool.InternalView().AdminConn())
		storageTiersClient = privatev1.NewStorageTiersClient(tool.InternalView().AdminConn())

		// --- Seed a StorageBackend ---
		backendName := fmt.Sprintf("test-backend-%s", uuid.New()[24:32])
		backendResp, err := storageBackendsClient.Create(ctx,
			privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: backendName,
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://test-storage:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testBackendPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		backendId = backendResp.GetObject().GetId()

		DeferCleanup(func(ctx SpecContext) {
			_, _ = storageBackendsClient.Delete(ctx,
				privatev1.StorageBackendsDeleteRequest_builder{
					Id: backendId,
				}.Build())
		})

		// --- Seed a StorageTier ---
		tierName = fmt.Sprintf("test-tier-%s", uuid.New()[24:32])
		tierResp, err := storageTiersClient.Create(ctx,
			privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: tierName,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendId,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		tierId = tierResp.GetObject().GetId()

		DeferCleanup(func(ctx SpecContext) {
			// A volume Delete returns before the record is archived, and the
			// tier delete is refused while any volume still references the
			// tier. Wait for the spec's volumes to clear (the tier name is
			// unique to it), then check the delete error like the volume
			// cleanups do, so residue surfaces instead of silently leaking.
			filter := fmt.Sprintf("this.spec.storage_tier == %q", tierName)
			Eventually(func() (int32, error) {
				listed, listErr := privateVolumesClient.List(ctx,
					privatev1.VolumesListRequest_builder{Filter: &filter}.Build())
				if listErr != nil {
					return -1, listErr
				}
				return listed.GetTotal(), nil
			}, 30*time.Second, time.Second).Should(BeZero())
			_, err := storageTiersClient.Delete(ctx,
				privatev1.StorageTiersDeleteRequest_builder{
					Id: tierId,
				}.Build())
			Expect(err).ToNot(HaveOccurred())
		})
	})

	It("Creates, gets, and deletes a volume via the public API", func() {
		volName := fmt.Sprintf("pub-vol-%s", uuid.New()[24:32])

		// Create
		createResp, err := publicVolumesClient.Create(ctx,
			publicv1.VolumesCreateRequest_builder{
				Object: publicv1.Volume_builder{
					Metadata: publicv1.Metadata_builder{
						Name: volName,
					}.Build(),
					Spec: publicv1.VolumeSpec_builder{
						StorageTier: tierName,
						SizeGib:     10,
						AccessMode:  publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		volId := createResp.GetObject().GetId()
		Expect(volId).ToNot(BeEmpty())

		DeferCleanup(func(ctx SpecContext) {
			_, _ = publicVolumesClient.Delete(ctx,
				publicv1.VolumesDeleteRequest_builder{
					Id: volId,
				}.Build())
		})

		// Get
		getResp, err := publicVolumesClient.Get(ctx,
			publicv1.VolumesGetRequest_builder{
				Id: volId,
			}.Build())
		Expect(err).ToNot(HaveOccurred())

		vol := getResp.GetObject()
		Expect(vol.GetMetadata().GetName()).To(Equal(volName))
		Expect(vol.GetSpec().GetStorageTier()).To(Equal(tierName))
		Expect(vol.GetSpec().GetSizeGib()).To(Equal(int64(10)))
		Expect(vol.GetStatus().GetState()).To(Equal(
			publicv1.VolumeState_VOLUME_STATE_PENDING))

		// Delete
		_, err = publicVolumesClient.Delete(ctx,
			publicv1.VolumesDeleteRequest_builder{
				Id: volId,
			}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Verify deleted — volume deletion may be async, so retry until the
		// resource is no longer found rather than asserting immediately.
		Eventually(func(g Gomega) {
			_, err := publicVolumesClient.Get(ctx,
				publicv1.VolumesGetRequest_builder{
					Id: volId,
				}.Build())
			g.Expect(err).To(HaveOccurred())
			st, ok := grpcstatus.FromError(err)
			g.Expect(ok).To(BeTrue())
			g.Expect(st.Code()).To(Equal(grpccodes.NotFound))
		}, 30*time.Second, time.Second).Should(Succeed())
	})

	// The reference-validation interceptor resolves owner arms before the
	// handler runs, so the owner fixtures must be real ComputeInstances in
	// the test user's tenant.
	createVolumeOwnerInstances := func(ctx context.Context, count int) []*publicv1.ComputeInstance {
		GinkgoHelper()
		network := createNetworkFixture(ctx, usersGroup, "")
		instanceTypeID := createComputeInstanceTypeFixture(ctx)
		diskImage := createDiskImageFixture(ctx, "shared", resourceFixtureName())
		storageTierID := createCatalogItemStorageTierFixture(ctx)
		templateID := createComputeInstanceTemplateFixture(ctx, privatev1.ComputeInstanceTemplateSpecDefaults_builder{
			InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceTypeID}.Build(),
			DiskImage:    privatev1.DiskImageReference_builder{Id: diskImage.GetId()}.Build(),
			BootDisk: privatev1.ComputeInstanceDisk_builder{
				SizeGib:     new(int32(30)),
				StorageTier: privatev1.StorageTierReference_builder{Id: storageTierID}.Build(),
			}.Build(),
			RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
		}.Build(), nil)
		spec := publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: templateID, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build()
		instances := make([]*publicv1.ComputeInstance, 0, count)
		for range count {
			instance, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(err).NotTo(HaveOccurred())
			instances = append(instances, instance)
		}
		return instances
	}

	// TC-REQ1-02: A public create carrying an owner is rejected with the
	// contract message, no volume is created, and an ownerless volume renders
	// no owner.
	It("rejects a public volume create carrying an owner", func(ctx context.Context) {
		owners := createVolumeOwnerInstances(ctx, 1)
		rejectedName := fmt.Sprintf("owner-rejected-%s", uuid.New()[24:32])

		_, err := publicVolumesClient.Create(ctx,
			publicv1.VolumesCreateRequest_builder{
				Object: publicv1.Volume_builder{
					Metadata: publicv1.Metadata_builder{
						Name: rejectedName,
					}.Build(),
					Spec: publicv1.VolumeSpec_builder{
						StorageTier:     tierName,
						SizeGib:         10,
						AccessMode:      publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{Id: owners[0].GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).To(HaveOccurred())
		st, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(st.Message()).To(Equal("owner is system-managed"))

		filter := fmt.Sprintf("this.metadata.name == %q", rejectedName)
		listed, err := publicVolumesClient.List(ctx,
			publicv1.VolumesListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listed.GetTotal()).To(BeZero())

		ownerlessName := fmt.Sprintf("ownerless-%s", uuid.New()[24:32])
		created, err := publicVolumesClient.Create(ctx,
			publicv1.VolumesCreateRequest_builder{
				Object: publicv1.Volume_builder{
					Metadata: publicv1.Metadata_builder{
						Name: ownerlessName,
					}.Build(),
					Spec: publicv1.VolumeSpec_builder{
						StorageTier: tierName,
						SizeGib:     10,
						AccessMode:  publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		ownerlessId := created.GetObject().GetId()
		DeferCleanup(func(cleanupCtx SpecContext) {
			_, deleteErr := publicVolumesClient.Delete(cleanupCtx,
				publicv1.VolumesDeleteRequest_builder{Id: ownerlessId}.Build())
			Expect(deleteErr).ToNot(HaveOccurred())
		})

		getResp, err := publicVolumesClient.Get(ctx,
			publicv1.VolumesGetRequest_builder{Id: ownerlessId}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetSpec().GetComputeInstance()).To(BeNil())
		Expect(getResp.GetObject().GetSpec().GetCluster()).To(BeNil())
	})

	// TC-REQ1-03: Public updates cannot change or clear the owner of an owned
	// volume; the stored owner survives both attempts.
	It("rejects public volume updates that change or clear the owner", func(ctx context.Context) {
		owners := createVolumeOwnerInstances(ctx, 2)

		// Owned volumes are created by the system through the private API.
		// The admin conn defaults to the "shared" tenant, which cannot hold
		// tenant-scoped objects, so the tenant of the public user is set
		// explicitly.
		volName := fmt.Sprintf("owned-vol-%s", uuid.New()[24:32])
		created, err := privateVolumesClient.Create(ctx,
			privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   volName,
						Tenant: usersGroup,
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier:     tierName,
						SizeGib:         10,
						AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: owners[0].GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		volId := created.GetObject().GetId()
		DeferCleanup(func(cleanupCtx SpecContext) {
			_, deleteErr := privateVolumesClient.Delete(cleanupCtx,
				privatev1.VolumesDeleteRequest_builder{Id: volId}.Build())
			Expect(deleteErr).ToNot(HaveOccurred())
		})

		_, err = publicVolumesClient.Update(ctx,
			publicv1.VolumesUpdateRequest_builder{
				Object: publicv1.Volume_builder{
					Id: volId,
					Spec: publicv1.VolumeSpec_builder{
						ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{
							Id: owners[1].GetId(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.compute_instance"}},
			}.Build())
		Expect(err).To(HaveOccurred())
		st, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(st.Message()).To(Equal("owner is system-managed"))

		_, err = publicVolumesClient.Update(ctx,
			publicv1.VolumesUpdateRequest_builder{
				Object: publicv1.Volume_builder{
					Id:   volId,
					Spec: publicv1.VolumeSpec_builder{}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.compute_instance"}},
			}.Build())
		Expect(err).To(HaveOccurred())
		st, ok = grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(st.Message()).To(Equal("owner is system-managed"))

		getResp, err := publicVolumesClient.Get(ctx,
			publicv1.VolumesGetRequest_builder{Id: volId}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetSpec().GetComputeInstance().GetId()).To(Equal(owners[0].GetId()))
	})

	// TC-REQ1-01: Public List renders the stored owner of an owned volume
	// and omits the field for ownerless volumes — the list-path half of the
	// owner-visibility contract; Get-path visibility and the rejection
	// behavior are covered above.
	It("lists the owner of an owned volume and omits it for ownerless volumes", func(ctx context.Context) {
		owners := createVolumeOwnerInstances(ctx, 1)

		// Owned volumes are created by the system through the private API.
		// The admin conn defaults to the "shared" tenant, which cannot hold
		// tenant-scoped objects, so the tenant of the public user is set
		// explicitly.
		ownedName := fmt.Sprintf("owned-list-vol-%s", uuid.New()[24:32])
		created, err := privateVolumesClient.Create(ctx,
			privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   ownedName,
						Tenant: usersGroup,
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier:     tierName,
						SizeGib:         10,
						AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: owners[0].GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		ownedId := created.GetObject().GetId()
		DeferCleanup(func(cleanupCtx SpecContext) {
			_, deleteErr := privateVolumesClient.Delete(cleanupCtx,
				privatev1.VolumesDeleteRequest_builder{Id: ownedId}.Build())
			Expect(deleteErr).ToNot(HaveOccurred())
		})

		ownerlessName := fmt.Sprintf("ownerless-list-vol-%s", uuid.New()[24:32])
		ownerless, err := publicVolumesClient.Create(ctx,
			publicv1.VolumesCreateRequest_builder{
				Object: publicv1.Volume_builder{
					Metadata: publicv1.Metadata_builder{
						Name: ownerlessName,
					}.Build(),
					Spec: publicv1.VolumeSpec_builder{
						StorageTier: tierName,
						SizeGib:     10,
						AccessMode:  publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		ownerlessId := ownerless.GetObject().GetId()
		DeferCleanup(func(cleanupCtx SpecContext) {
			_, deleteErr := publicVolumesClient.Delete(cleanupCtx,
				publicv1.VolumesDeleteRequest_builder{Id: ownerlessId}.Build())
			Expect(deleteErr).ToNot(HaveOccurred())
		})

		ownedFilter := fmt.Sprintf("this.metadata.name == %q", ownedName)
		ownedListed, err := publicVolumesClient.List(ctx,
			publicv1.VolumesListRequest_builder{Filter: &ownedFilter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(ownedListed.GetTotal()).To(Equal(int32(1)))
		Expect(ownedListed.GetItems()).To(HaveLen(1))
		ownedOwner := ownedListed.GetItems()[0].GetSpec().GetComputeInstance()
		Expect(ownedOwner).NotTo(BeNil())
		Expect(ownedOwner.GetId()).To(Equal(owners[0].GetId()))

		ownerlessFilter := fmt.Sprintf("this.metadata.name == %q", ownerlessName)
		ownerlessListed, err := publicVolumesClient.List(ctx,
			publicv1.VolumesListRequest_builder{Filter: &ownerlessFilter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(ownerlessListed.GetTotal()).To(Equal(int32(1)))
		Expect(ownerlessListed.GetItems()).To(HaveLen(1))
		ownerlessSpec := ownerlessListed.GetItems()[0].GetSpec()
		Expect(ownerlessSpec.GetComputeInstance()).To(BeNil())
		Expect(ownerlessSpec.GetCluster()).To(BeNil())
	})

	It("rejects reserved metadata atomically and preserves private values on public replacement", func() {
		rejectedName := fmt.Sprintf("metadata-rejected-%s", uuid.New()[24:32])
		_, err := publicVolumesClient.Create(ctx, publicv1.VolumesCreateRequest_builder{
			Object: publicv1.Volume_builder{
				Metadata: publicv1.Metadata_builder{
					Name: rejectedName,
					Labels: map[string]string{
						"admin.osac.openshift.io/metadata-test": "private-marker",
						"example.com/metadata-test":             "ordinary-marker",
					},
					Annotations: map[string]string{
						"operator.admin.osac.openshift.io/metadata-test": "private-marker",
						"example.com/metadata-test":                      "ordinary-marker",
					},
				}.Build(),
				Spec: publicv1.VolumeSpec_builder{
					StorageTier: tierName,
					SizeGib:     10,
					AccessMode:  publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		filter := fmt.Sprintf("this.metadata.name == %q", rejectedName)
		listed, err := publicVolumesClient.List(ctx, publicv1.VolumesListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetTotal()).To(BeZero())

		name := fmt.Sprintf("metadata-volume-%s", uuid.New()[24:32])
		created, err := publicVolumesClient.Create(ctx, publicv1.VolumesCreateRequest_builder{
			Object: publicv1.Volume_builder{
				Metadata: publicv1.Metadata_builder{
					Name:        name,
					Labels:      map[string]string{"example.com/metadata-test": "visible-before"},
					Annotations: map[string]string{"example.com/metadata-test": "visible-before"},
				}.Build(),
				Spec: publicv1.VolumeSpec_builder{
					StorageTier: tierName,
					SizeGib:     10,
					AccessMode:  publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		id := created.GetObject().GetId()
		DeferCleanup(func(cleanupCtx SpecContext) {
			_, deleteErr := publicVolumesClient.Delete(cleanupCtx, publicv1.VolumesDeleteRequest_builder{Id: id}.Build())
			Expect(deleteErr).NotTo(HaveOccurred())
		})

		initial, err := privateVolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		selection := initial.GetObject().GetMetadata().GetAnnotations()[volumecontext.BackendSelection]
		Expect(selection).To(HavePrefix(backendId + "/"))
		Expect(created.GetObject().GetMetadata().GetAnnotations()).NotTo(HaveKey(volumecontext.BackendSelection))

		_, err = privateVolumesClient.Update(ctx, privatev1.VolumesUpdateRequest_builder{
			Object: privatev1.Volume_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{
						"admin.osac.openshift.io/metadata-test": "stored-label",
						"example.com/metadata-test":             "visible-before",
					},
					Annotations: map[string]string{
						"operator.admin.osac.openshift.io/metadata-test": "stored-annotation",
						"example.com/metadata-test":                      "visible-before",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		before, err := privateVolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(maps.Equal(before.GetObject().GetMetadata().GetLabels(), map[string]string{
			"admin.osac.openshift.io/metadata-test": "stored-label",
			"example.com/metadata-test":             "visible-before",
		})).To(BeTrue())
		Expect(maps.Equal(before.GetObject().GetMetadata().GetAnnotations(), map[string]string{
			"operator.admin.osac.openshift.io/metadata-test": "stored-annotation",
			"example.com/metadata-test":                      "visible-before",
			volumecontext.BackendSelection:                   selection,
		})).To(BeTrue())

		By("allowing private reserved-key queries while denying public existence probes")
		reservedFilter := fmt.Sprintf("this.metadata.name == %q && this.metadata.labels[%q] == %q",
			name, "admin.osac.openshift.io/metadata-test", "stored-label")
		privateList, err := privateVolumesClient.List(ctx, privatev1.VolumesListRequest_builder{Filter: &reservedFilter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(privateList.GetTotal()).To(Equal(int32(1)))
		for _, publicClient := range []publicv1.VolumesClient{
			publicVolumesClient,
			publicv1.NewVolumesClient(tool.ExternalView().AdminConn()),
		} {
			_, listErr := publicClient.List(ctx, publicv1.VolumesListRequest_builder{Filter: &reservedFilter}.Build())
			Expect(listErr).To(HaveOccurred())
			Expect(grpcstatus.Code(listErr)).To(Equal(grpccodes.InvalidArgument))
		}
		ordinaryFilter := fmt.Sprintf("this.metadata.name == %q && this.metadata.labels[%q] == %q",
			name, "example.com/metadata-test", "visible-before")
		ordinaryList, err := publicVolumesClient.List(ctx, publicv1.VolumesListRequest_builder{Filter: &ordinaryFilter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(ordinaryList.GetTotal()).To(Equal(int32(1)))
		Expect(ordinaryList.GetItems()).To(HaveLen(1))
		Expect(ordinaryList.GetItems()[0].GetMetadata().GetLabels()).To(Equal(map[string]string{
			"example.com/metadata-test": "visible-before",
		}))

		By("hiding reserved values from both user and administrator public views")
		userView, err := publicVolumesClient.Get(ctx, publicv1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		adminView, err := publicv1.NewVolumesClient(tool.ExternalView().AdminConn()).Get(ctx, publicv1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		for _, object := range []*publicv1.Volume{userView.GetObject(), adminView.GetObject()} {
			Expect(object.GetMetadata().GetLabels()).To(HaveKeyWithValue("example.com/metadata-test", "visible-before"))
			Expect(object.GetMetadata().GetAnnotations()).To(HaveKeyWithValue("example.com/metadata-test", "visible-before"))
			Expect(object.GetMetadata().GetLabels()).NotTo(HaveKey("admin.osac.openshift.io/metadata-test"))
			Expect(object.GetMetadata().GetAnnotations()).NotTo(HaveKey("operator.admin.osac.openshift.io/metadata-test"))
			Expect(object.GetMetadata().GetAnnotations()).NotTo(HaveKey(volumecontext.BackendSelection))
		}

		By("rejecting a mixed public replacement without changing private metadata")
		_, err = publicVolumesClient.Update(ctx, publicv1.VolumesUpdateRequest_builder{
			Object: publicv1.Volume_builder{
				Id: id,
				Metadata: publicv1.Metadata_builder{
					Labels: map[string]string{
						"admin.osac.openshift.io/metadata-test": "attacker-value",
						"example.com/metadata-test":             "must-not-persist",
					},
					Annotations: map[string]string{
						"operator.admin.osac.openshift.io/metadata-test": "attacker-value",
						"example.com/metadata-test":                      "must-not-persist",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		afterRejected, err := privateVolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(maps.Equal(afterRejected.GetObject().GetMetadata().GetLabels(), map[string]string{
			"admin.osac.openshift.io/metadata-test": "stored-label",
			"example.com/metadata-test":             "visible-before",
		})).To(BeTrue())
		Expect(maps.Equal(afterRejected.GetObject().GetMetadata().GetAnnotations(), map[string]string{
			"operator.admin.osac.openshift.io/metadata-test": "stored-annotation",
			"example.com/metadata-test":                      "visible-before",
			volumecontext.BackendSelection:                   selection,
		})).To(BeTrue())

		By("applying ordinary replacement while retaining the latest private maps")
		updated, err := publicVolumesClient.Update(ctx, publicv1.VolumesUpdateRequest_builder{
			Object: publicv1.Volume_builder{
				Id: id,
				Metadata: publicv1.Metadata_builder{
					Labels:      map[string]string{"example.com/metadata-test": "visible-after"},
					Annotations: map[string]string{"example.com/metadata-test": "visible-after"},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{"example.com/metadata-test": "visible-after"}))
		Expect(updated.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{"example.com/metadata-test": "visible-after"}))
		afterReplacement, err := privateVolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(maps.Equal(afterReplacement.GetObject().GetMetadata().GetLabels(), map[string]string{
			"admin.osac.openshift.io/metadata-test": "stored-label",
			"example.com/metadata-test":             "visible-after",
		})).To(BeTrue())
		Expect(maps.Equal(afterReplacement.GetObject().GetMetadata().GetAnnotations(), map[string]string{
			"operator.admin.osac.openshift.io/metadata-test": "stored-annotation",
			"example.com/metadata-test":                      "visible-after",
			volumecontext.BackendSelection:                   selection,
		})).To(BeTrue())

		By("clearing client-managed metadata in both private maps")
		_, err = privateVolumesClient.Update(ctx, privatev1.VolumesUpdateRequest_builder{
			Object: privatev1.Volume_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Labels:      map[string]string{},
					Annotations: map[string]string{},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		cleared, err := privateVolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(cleared.GetObject().GetMetadata().GetLabels()).To(BeEmpty())
		Expect(cleared.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			volumecontext.BackendSelection: selection,
		}))
	})

	// TC-IT6: Positive field allowlist — verify the public Volume response contains exactly
	// the approved fields and no unexpected fields. This prevents private fields from leaking
	// into the public API without explicit test updates.
	It("Public Volume response contains exactly the approved field set", func() {
		// Approved public fields per the CUD design document and public proto definitions.
		approvedVolumeFields := map[string]bool{
			"id": true, "metadata": true, "spec": true, "status": true,
		}
		approvedMetadataFields := map[string]bool{
			"creation_timestamp": true, "deletion_timestamp": true,
			"creator": true, "tenant": true, "name": true,
			"labels": true, "annotations": true, "version": true,
			"project": true, "description": true,
		}
		approvedSpecFields := map[string]bool{
			"storage_tier": true, "size_gib": true, "access_mode": true,
			"compute_instance": true, "cluster": true,
		}
		approvedStatusFields := map[string]bool{
			"state": true, "message": true,
		}

		assertExactFields := func(desc protoreflect.MessageDescriptor, approved map[string]bool, msgName string) {
			fields := desc.Fields()
			actual := map[string]bool{}
			for i := range fields.Len() {
				actual[string(fields.Get(i).Name())] = true
			}
			for field := range approved {
				Expect(actual).To(HaveKey(field),
					fmt.Sprintf("approved field %q missing from public %s", field, msgName))
			}
			for field := range actual {
				Expect(approved).To(HaveKey(field),
					fmt.Sprintf("unexpected field %q found in public %s — add to approved list or mark private", field, msgName))
			}
		}

		volDesc := (*publicv1.Volume)(nil).ProtoReflect().Descriptor()
		assertExactFields(volDesc, approvedVolumeFields, "Volume")

		mdDesc := volDesc.Fields().ByName("metadata").Message()
		assertExactFields(mdDesc, approvedMetadataFields, "Metadata")

		specDesc := volDesc.Fields().ByName("spec").Message()
		assertExactFields(specDesc, approvedSpecFields, "VolumeSpec")

		statusDesc := volDesc.Fields().ByName("status").Message()
		assertExactFields(statusDesc, approvedStatusFields, "VolumeStatus")
	})
})
