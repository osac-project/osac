/*
Copyright (c) 2026 Red Hat Inc.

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

package servers

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	imageRaceID       = "compute-image-race-id"
	imageRaceName     = "compute-image-race-name"
	imageRaceTypeID   = "compute-image-race-type"
	imageRaceTemplate = "compute-image-race-template"
	imageRaceVMName   = "compute-image-race-vm"
)

type computeImageRaceFixture struct {
	instances *PrivateComputeInstancesServer
	images    *PrivateDiskImagesServer
	network   defaultNetworkingFixture
}

func newComputeImageRaceFixture() *computeImageRaceFixture {
	network := seedReadyDefaultNetworking(testTenant, 0)
	instances, err := NewPrivateComputeInstancesServer().SetLogger(logger).
		SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
	Expect(err).NotTo(HaveOccurred())
	images, err := NewPrivateDiskImagesServer().SetLogger(logger).
		SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
	Expect(err).NotTo(HaveOccurred())
	types, err := NewPrivateInstanceTypesServer().SetLogger(logger).
		SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
	Expect(err).NotTo(HaveOccurred())
	_, err = types.Create(ctx, privatev1.InstanceTypesCreateRequest_builder{
		Object: privatev1.InstanceType_builder{
			Metadata: privatev1.Metadata_builder{Name: imageRaceTypeID, Tenant: testTenant}.Build(),
			Spec:     privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 16}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())

	_, err = fixtureDAO[*privatev1.DiskImage]().Create().SetObject(privatev1.DiskImage_builder{
		Id: imageRaceID,
		Metadata: privatev1.Metadata_builder{
			Name: imageRaceName, Tenant: auth.SharedTenant,
		}.Build(),
		Spec: privatev1.DiskImageSpec_builder{
			Lifecycle:    privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
			Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
		}.Build(),
	}.Build()).Do(ctx)
	Expect(err).NotTo(HaveOccurred())
	_, err = fixtureDAO[*privatev1.StorageTier]().Create().SetObject(privatev1.StorageTier_builder{
		Id: "standard",
		Metadata: privatev1.Metadata_builder{
			Name: "standard", Tenant: auth.SharedTenant,
		}.Build(),
		Spec:   privatev1.StorageTierSpec_builder{Description: "test"}.Build(),
		Status: privatev1.StorageTierStatus_builder{State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE}.Build(),
	}.Build()).Do(ctx)
	Expect(err).NotTo(HaveOccurred())
	_, err = fixtureDAO[*privatev1.ComputeInstanceTemplate]().Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
		Id: imageRaceTemplate, Title: "Disk image concurrency test",
		Metadata: privatev1.Metadata_builder{
			Name: imageRaceTemplate, Tenant: testTenant,
		}.Build(),
		SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
			InstanceType: privatev1.InstanceTypeReference_builder{Id: imageRaceTypeID}.Build(),
			BootDisk: privatev1.ComputeInstanceDisk_builder{
				SizeGib: new(int32(10)), StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
			}.Build(),
			RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
		}.Build(),
	}.Build()).Do(ctx)
	Expect(err).NotTo(HaveOccurred())

	return &computeImageRaceFixture{instances: instances, images: images, network: network}
}

func (f *computeImageRaceFixture) createVM(requestCtx context.Context, name string, byName bool) (string, error) {
	imageRef := privatev1.DiskImageReference_builder{Id: imageRaceID, Tenant: auth.SharedTenant}.Build()
	if byName {
		imageRef = privatev1.DiskImageReference_builder{Name: imageRaceName, Tenant: auth.SharedTenant}.Build()
	}
	response, err := f.instances.Create(requestCtx, privatev1.ComputeInstancesCreateRequest_builder{
		Object: privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: imageRaceTemplate}.Build(),
				DiskImage: imageRef,
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: f.network.subnetID}.Build(),
					}.Build(),
				},
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return "", err
	}
	return response.GetObject().GetId(), nil
}

type concurrentResult struct {
	id  string
	err error
}

type concurrentStart struct {
	pid int
	err error
}

type concurrentRequest struct {
	start  <-chan concurrentStart
	result <-chan concurrentResult
}

func startConcurrentRequest(ctx context.Context, request func(context.Context) (string, error)) concurrentRequest {
	start := make(chan concurrentStart, 1)
	result := make(chan concurrentResult, 1)
	done := make(chan struct{})
	DeferCleanup(func() { Eventually(done).WithTimeout(5 * time.Second).Should(BeClosed()) })
	go func() {
		defer close(done)
		var id string
		started := false
		err := tm.Run(ctx, func(requestCtx context.Context) error {
			tx, err := database.TxFromContext(requestCtx)
			if err != nil {
				return err
			}
			var backendPID int
			if err := tx.QueryRow(requestCtx, `select pg_backend_pid()`).Scan(&backendPID); err != nil {
				return err
			}
			start <- concurrentStart{pid: backendPID}
			started = true
			id, err = request(requestCtx)
			return err
		})
		if !started {
			start <- concurrentStart{err: err}
		}
		result <- concurrentResult{id: id, err: err}
	}()
	return concurrentRequest{start: start, result: result}
}

func receiveConcurrentPID(ctx context.Context, request concurrentRequest) int {
	var start concurrentStart
	Eventually(request.start).WithContext(ctx).WithTimeout(10 * time.Second).Should(Receive(&start))
	Expect(start.err).NotTo(HaveOccurred(), "starting concurrent request")
	Expect(start.pid).NotTo(BeZero(), "concurrent request has no backend PID")
	return start.pid
}

func receiveConcurrentResult(ctx context.Context, request concurrentRequest) concurrentResult {
	var result concurrentResult
	Eventually(request.result).WithContext(ctx).WithTimeout(15 * time.Second).Should(Receive(&result))
	return result
}

func waitForPostgresBlocker(ctx context.Context, waiterPID, blockerPID int, queryPattern string) {
	Eventually(func() (bool, error) {
		var waiting bool
		err := testPool.QueryRow(ctx, `
			select exists (
				select 1 from pg_stat_activity
				where datname = current_database()
				  and pid = $1
				  and wait_event_type = 'Lock'
				  and $2 = any(pg_blocking_pids(pid))
				  and ($3 = '' or query ilike $3)
			)
		`, waiterPID, blockerPID, queryPattern).Scan(&waiting)
		return waiting, err
	}).WithContext(ctx).WithTimeout(10*time.Second).WithPolling(50*time.Millisecond).
		Should(BeTrue(), "backend %d should wait on backend %d while running %q", waiterPID, blockerPID, queryPattern)
}

func expectDiskImageSharedLock(ctx context.Context) {
	var id string
	err := testPool.QueryRow(ctx,
		`select id from disk_images where id = $1 for share nowait`, imageRaceID).Scan(&id)
	Expect(err).NotTo(HaveOccurred(), "shared DiskImage lock should allow another reader")
	Expect(id).To(Equal(imageRaceID))

	err = testPool.QueryRow(ctx,
		`select id from disk_images where id = $1 for no key update nowait`, imageRaceID).Scan(&id)
	var lockErr *pgconn.PgError
	Expect(errors.As(err, &lockErr)).To(BeTrue(), "expected row lock conflict, got %v", err)
	Expect(lockErr.Code).To(Equal("55P03"), "expected lock_not_available, got %s", lockErr.Code)
}

func commitImageRaceFixture() {
	Expect(suiteTx.End(ctx)).To(Succeed())
	suiteTx = nil
}

var _ = Describe("ComputeInstance DiskImage concurrency", func() {
	It("reports worker startup failure without waiting for a PID", func(specCtx SpecContext) {
		canceledCtx, cancel := context.WithCancel(specCtx)
		cancel()
		called := make(chan struct{}, 1)
		request := startConcurrentRequest(canceledCtx, func(context.Context) (string, error) {
			called <- struct{}{}
			return "", nil
		})
		var start concurrentStart
		Eventually(request.start).WithContext(specCtx).WithTimeout(5 * time.Second).Should(Receive(&start))
		Expect(start.pid).To(BeZero())
		Expect(errors.Is(start.err, context.Canceled)).To(BeTrue(), "%v", start.err)
		result := receiveConcurrentResult(specCtx, request)
		Expect(errors.Is(result.err, context.Canceled)).To(BeTrue(), "%v", result.err)
		Consistently(called).ShouldNot(Receive())
	})

	DescribeTable("serializes VM creation and image deletion", func(specCtx SpecContext, deleteFirst, retainImage, byName bool) {
		fixture := newComputeImageRaceFixture()
		if retainImage {
			image, err := fixtureDAO[*privatev1.DiskImage]().Get().SetId(imageRaceID).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			image.GetObject().GetMetadata().SetFinalizers([]string{"test-finalizer"})
			_, err = fixtureDAO[*privatev1.DiskImage]().Update().SetObject(image.GetObject()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
		}
		commitImageRaceFixture()

		raceCtx, cancel := context.WithTimeout(specCtx, 30*time.Second)
		defer cancel()
		txCtx := database.TxManagerIntoContext(raceCtx, tm)
		const vmName = imageRaceVMName
		var createRequest, deleteRequest concurrentRequest
		var vmResult, deleteResult concurrentResult

		if !deleteFirst {
			_, err := database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
				gateTx, err := database.TxFromContext(gateCtx)
				if err != nil {
					return struct{}{}, err
				}
				if _, err := gateTx.Exec(gateCtx, `lock table compute_instances in share mode`); err != nil {
					return struct{}{}, err
				}
				var gatePID int
				if err := gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					return struct{}{}, err
				}

				createRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					return fixture.createVM(requestCtx, vmName, byName)
				})
				createPID := receiveConcurrentPID(raceCtx, createRequest)
				waitForPostgresBlocker(raceCtx, createPID, gatePID, `%compute_instances%`)
				expectDiskImageSharedLock(raceCtx)

				deleteRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					_, err := fixture.images.Delete(requestCtx, privatev1.DiskImagesDeleteRequest_builder{Id: imageRaceID}.Build())
					return "", err
				})
				deletePID := receiveConcurrentPID(raceCtx, deleteRequest)
				waitForPostgresBlocker(raceCtx, deletePID, createPID, `%update disk_images%`)
				return struct{}{}, nil
			})
			Expect(err).NotTo(HaveOccurred())
			vmResult = receiveConcurrentResult(raceCtx, createRequest)
			deleteResult = receiveConcurrentResult(raceCtx, deleteRequest)
			Expect(vmResult.err).NotTo(HaveOccurred())
			Expect(status.Code(deleteResult.err)).To(Equal(codes.FailedPrecondition), "%v", deleteResult.err)
		} else {
			_, err := database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
				gateTx, err := database.TxFromContext(gateCtx)
				if err != nil {
					return struct{}{}, err
				}
				if err := gateTx.QueryRow(gateCtx,
					`select id from disk_images where id = $1 for update`, imageRaceID).Scan(new(string)); err != nil {
					return struct{}{}, err
				}
				var gatePID int
				if err := gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					return struct{}{}, err
				}

				deleteRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					_, err := fixture.images.Delete(requestCtx, privatev1.DiskImagesDeleteRequest_builder{Id: imageRaceID}.Build())
					return "", err
				})
				deletePID := receiveConcurrentPID(raceCtx, deleteRequest)
				waitForPostgresBlocker(raceCtx, deletePID, gatePID, `%update disk_images%`)

				createRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					return fixture.createVM(requestCtx, vmName, byName)
				})
				createPID := receiveConcurrentPID(raceCtx, createRequest)
				waitForPostgresBlocker(raceCtx, createPID, deletePID, "")
				return struct{}{}, nil
			})
			Expect(err).NotTo(HaveOccurred())
			deleteResult = receiveConcurrentResult(raceCtx, deleteRequest)
			vmResult = receiveConcurrentResult(raceCtx, createRequest)
			Expect(deleteResult.err).NotTo(HaveOccurred())
			wantCreateCode := codes.NotFound
			if retainImage {
				wantCreateCode = codes.InvalidArgument
			}
			Expect(status.Code(vmResult.err)).To(Equal(wantCreateCode), "%v", vmResult.err)
		}

		if vmResult.err != nil {
			var count int
			Expect(testPool.QueryRow(raceCtx,
				`select count(*) from compute_instances where name = $1`, vmName).Scan(&count)).To(Succeed())
			Expect(count).To(BeZero())
			return
		}

		checkCtx := database.TxManagerIntoContext(raceCtx, tm)
		_, err := database.WithNewTx(checkCtx, func(readCtx context.Context) (struct{}, error) {
			vm, err := fixture.instances.Get(readCtx, privatev1.ComputeInstancesGetRequest_builder{Id: vmResult.id}.Build())
			if err != nil {
				return struct{}{}, err
			}
			Expect(vm.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(imageRaceID))
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("VM create takes image lock before delete", false, false, false),
		Entry("delete takes image lock before name-based VM create", true, false, true),
		Entry("delete retains image while VM create waits", true, true, false),
	)

	It("allows VM create to share image lock while catalog author waits on subnet", func(specCtx SpecContext) {
		fixture := newComputeImageRaceFixture()
		const catalogTemplateID = "compute-image-race-catalog-template"
		Expect(seedComputeCatalogItemTemplate(ctx, testTenant, "", catalogTemplateID)).To(Succeed())
		catalog, err := NewPrivateComputeInstanceCatalogItemsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		commitImageRaceFixture()

		raceCtx, cancel := context.WithTimeout(specCtx, 30*time.Second)
		defer cancel()
		txCtx := database.TxManagerIntoContext(raceCtx, tm)
		var catalogRequest concurrentRequest
		var vmID string
		_, err = database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
			gateTx, err := database.TxFromContext(gateCtx)
			if err != nil {
				return struct{}{}, err
			}
			if err := gateTx.QueryRow(gateCtx,
				`select id from subnets where id = $1 for update`, fixture.network.subnetID).Scan(new(string)); err != nil {
				return struct{}{}, err
			}
			var gatePID int
			if err := gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
				return struct{}{}, err
			}

			catalogRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
				response, err := catalog.Create(requestCtx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.ComputeInstanceCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "compute-image-race-catalog", Tenant: testTenant}.Build(),
						Title:    "Image concurrency catalog",
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: catalogTemplateID}.Build(),
						Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
							DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
								Locked: privatev1.DiskImageReference_builder{Id: imageRaceID, Tenant: auth.SharedTenant}.Build(),
							}.Build(),
							NetworkAttachments: privatev1.ComputeNetworkAttachmentListFieldPolicy_builder{
								Locked: privatev1.ComputeNetworkAttachmentList_builder{
									Items: []*privatev1.ComputeNetworkAttachment{
										privatev1.ComputeNetworkAttachment_builder{
											Subnet: privatev1.SubnetLocalReference_builder{Id: fixture.network.subnetID}.Build(),
										}.Build(),
									},
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				if err != nil {
					return "", err
				}
				return response.GetObject().GetId(), nil
			})
			catalogPID := receiveConcurrentPID(raceCtx, catalogRequest)
			waitForPostgresBlocker(raceCtx, catalogPID, gatePID, `%subnets%for update%`)
			expectDiskImageSharedLock(raceCtx)

			vmID, err = fixture.createVM(gateCtx, imageRaceVMName, false)
			return struct{}{}, err
		})
		Expect(err).NotTo(HaveOccurred())
		catalogResult := receiveConcurrentResult(raceCtx, catalogRequest)
		Expect(catalogResult.err).NotTo(HaveOccurred())
		Expect(vmID).NotTo(BeEmpty())

		readCtx := database.TxManagerIntoContext(raceCtx, tm)
		_, err = database.WithNewTx(readCtx, func(requestCtx context.Context) (struct{}, error) {
			vm, err := fixture.instances.Get(requestCtx, privatev1.ComputeInstancesGetRequest_builder{Id: vmID}.Build())
			if err != nil {
				return struct{}{}, err
			}
			Expect(vm.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(imageRaceID))
			_, err = catalog.Get(requestCtx, privatev1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogResult.id}.Build())
			return struct{}{}, err
		})
		Expect(err).NotTo(HaveOccurred())
	})

	It("avoids image, ClusterVersion, and subnet lock inversion", func(specCtx SpecContext) {
		fixture := newComputeImageRaceFixture()
		sharedTenancy := auth.NewMockTenancyLogic(ctrl)
		sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SharedTenant, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
		versions, err := NewPrivateClusterVersionsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(sharedTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		catalog, err := NewPrivateClusterCatalogItemsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		oldVersion, err := versions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: "compute-image-race-old-version"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version: "4.17.0", Image: "quay.io/ocp:4.17.0",
					DiskImage: privatev1.DiskImageReference_builder{Id: imageRaceID}.Build(),
					IsDefault: new(true),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		const clusterTemplateID = "compute-image-race-cluster-template"
		Expect(seedClusterCatalogItemTemplate(ctx, testTenant, "", clusterTemplateID)).To(Succeed())
		commitImageRaceFixture()

		raceCtx, cancel := context.WithTimeout(specCtx, 30*time.Second)
		defer cancel()
		txCtx := database.TxManagerIntoContext(raceCtx, tm)
		var catalogRequest, versionRequest concurrentRequest
		var vmID string
		_, err = database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
			gateTx, err := database.TxFromContext(gateCtx)
			if err != nil {
				return struct{}{}, err
			}
			if err := gateTx.QueryRow(gateCtx,
				`select id from subnets where id = $1 for update`, fixture.network.subnetID).Scan(new(string)); err != nil {
				return struct{}{}, err
			}
			var gatePID int
			if err := gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
				return struct{}{}, err
			}

			catalogRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
				response, err := catalog.Create(requestCtx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "compute-image-race-cluster-catalog", Tenant: testTenant}.Build(),
						Title:    "Cluster image concurrency catalog",
						Template: privatev1.ClusterTemplateReference_builder{Id: clusterTemplateID}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{
								Locked: buildClusterVersionReference(oldVersion.GetObject()),
							}.Build(),
							NetworkAttachment: privatev1.ClusterNetworkAttachmentFieldPolicy_builder{
								Locked: privatev1.ClusterNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: fixture.network.subnetID}.Build(),
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				if err != nil {
					return "", err
				}
				return response.GetObject().GetId(), nil
			})
			catalogPID := receiveConcurrentPID(raceCtx, catalogRequest)
			waitForPostgresBlocker(raceCtx, catalogPID, gatePID, `%subnets%for update%`)
			var lockedID string
			lockErr := testPool.QueryRow(raceCtx,
				`select id from cluster_versions where id = $1 for update skip locked`, oldVersion.GetObject().GetId()).Scan(&lockedID)
			Expect(errors.Is(lockErr, pgx.ErrNoRows)).To(BeTrue(), "Cluster Catalog should hold old ClusterVersion row lock")

			versionRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
				response, err := versions.Create(requestCtx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "compute-image-race-new-version"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.18.0", Image: "quay.io/ocp:4.18.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: imageRaceID}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				if err != nil {
					return "", err
				}
				return response.GetObject().GetId(), nil
			})
			versionPID := receiveConcurrentPID(raceCtx, versionRequest)
			waitForPostgresBlocker(raceCtx, versionPID, catalogPID, `%cluster_versions%`)
			expectDiskImageSharedLock(raceCtx)

			vmID, err = fixture.createVM(gateCtx, imageRaceVMName, false)
			return struct{}{}, err
		})
		Expect(err).NotTo(HaveOccurred())
		catalogResult := receiveConcurrentResult(raceCtx, catalogRequest)
		versionResult := receiveConcurrentResult(raceCtx, versionRequest)
		Expect(catalogResult.err).NotTo(HaveOccurred())
		Expect(versionResult.err).NotTo(HaveOccurred())
		Expect(vmID).NotTo(BeEmpty())

		readCtx := database.TxManagerIntoContext(raceCtx, tm)
		_, err = database.WithNewTx(readCtx, func(requestCtx context.Context) (struct{}, error) {
			old, err := versions.Get(requestCtx, privatev1.ClusterVersionsGetRequest_builder{Id: oldVersion.GetObject().GetId()}.Build())
			if err != nil {
				return struct{}{}, err
			}
			Expect(old.GetObject().GetSpec().GetIsDefault()).To(BeFalse())
			current, err := versions.Get(requestCtx, privatev1.ClusterVersionsGetRequest_builder{Id: versionResult.id}.Build())
			if err != nil {
				return struct{}{}, err
			}
			Expect(current.GetObject().GetSpec().GetIsDefault()).To(BeTrue())
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("serializes ClusterVersion image updates with image deletion", func(specCtx SpecContext, deleteFirst bool) {
		fixture := newComputeImageRaceFixture()
		sharedTenancy := auth.NewMockTenancyLogic(ctrl)
		sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SharedTenant, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
		versions, err := NewPrivateClusterVersionsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(sharedTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		created, err := versions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: "image-update-race-version"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version: "4.18.0", Image: "quay.io/ocp:4.18.0",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		versionID := created.GetObject().GetId()
		commitImageRaceFixture()

		raceCtx, cancel := context.WithTimeout(specCtx, 30*time.Second)
		defer cancel()
		txCtx := database.TxManagerIntoContext(raceCtx, tm)
		var updateRequest, deleteRequest concurrentRequest
		_, err = database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
			gateTx, err := database.TxFromContext(gateCtx)
			if err != nil {
				return struct{}{}, err
			}
			if deleteFirst {
				err = gateTx.QueryRow(gateCtx, `select id from disk_images where id = $1 for update`, imageRaceID).Scan(new(string))
			} else {
				_, err = gateTx.Exec(gateCtx, `lock table cluster_versions in share mode`)
			}
			if err != nil {
				return struct{}{}, err
			}
			var gatePID int
			if err := gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
				return struct{}{}, err
			}

			startUpdate := func() concurrentRequest {
				return startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					_, err := versions.Update(requestCtx, privatev1.ClusterVersionsUpdateRequest_builder{
						Object: privatev1.ClusterVersion_builder{
							Id: versionID, Spec: privatev1.ClusterVersionSpec_builder{
								DiskImage: privatev1.DiskImageReference_builder{Id: imageRaceID, Name: imageRaceName}.Build(),
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
					}.Build())
					return "", err
				})
			}
			startDelete := func() concurrentRequest {
				return startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
					_, err := fixture.images.Delete(requestCtx, privatev1.DiskImagesDeleteRequest_builder{Id: imageRaceID}.Build())
					return "", err
				})
			}
			if deleteFirst {
				deleteRequest = startDelete()
				deletePID := receiveConcurrentPID(raceCtx, deleteRequest)
				waitForPostgresBlocker(raceCtx, deletePID, gatePID, "%update disk_images%")
				updateRequest = startUpdate()
				updatePID := receiveConcurrentPID(raceCtx, updateRequest)
				waitForPostgresBlocker(raceCtx, updatePID, deletePID, "%disk_images%")
			} else {
				updateRequest = startUpdate()
				updatePID := receiveConcurrentPID(raceCtx, updateRequest)
				waitForPostgresBlocker(raceCtx, updatePID, gatePID, "%cluster_versions%")
				expectDiskImageSharedLock(raceCtx)
				deleteRequest = startDelete()
				deletePID := receiveConcurrentPID(raceCtx, deleteRequest)
				waitForPostgresBlocker(raceCtx, deletePID, updatePID, "%update disk_images%")
			}
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		updateResult := receiveConcurrentResult(raceCtx, updateRequest)
		deleteResult := receiveConcurrentResult(raceCtx, deleteRequest)
		if deleteFirst {
			Expect(deleteResult.err).NotTo(HaveOccurred())
			Expect(status.Code(updateResult.err)).To(Equal(codes.NotFound), "%v", updateResult.err)
		} else {
			Expect(updateResult.err).NotTo(HaveOccurred())
			Expect(status.Code(deleteResult.err)).To(Equal(codes.FailedPrecondition), "%v", deleteResult.err)
		}
		_, err = database.WithNewTx(txCtx, func(readCtx context.Context) (struct{}, error) {
			version, err := versions.Get(readCtx, privatev1.ClusterVersionsGetRequest_builder{Id: versionID}.Build())
			if err != nil {
				return struct{}{}, err
			}
			if deleteFirst {
				Expect(version.GetObject().GetSpec().GetDiskImage()).To(BeNil())
			} else {
				Expect(version.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(imageRaceID))
			}
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		var imageCount, activeCount int
		Expect(testPool.QueryRow(raceCtx, `select count(*), count(*) filter (where deletion_timestamp = 'epoch') from disk_images where id = $1`, imageRaceID).
			Scan(&imageCount, &activeCount)).To(Succeed())
		if deleteFirst {
			Expect(imageCount).To(BeZero())
		} else {
			Expect(activeCount).To(Equal(1))
		}
	},
		Entry("update commits first", false),
		Entry("delete commits first", true),
	)
})
