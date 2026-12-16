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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	localRaceTypeID  = "same-type-local-id"
	sharedRaceTypeID = "same-type-shared-id"
	raceTypeName     = "same-type-name"
)

func newSameTypeRaceFixture(storedByName bool) (*computeImageRaceFixture, string) {
	fixture := newComputeImageRaceFixture()
	for _, item := range []struct{ id, tenant string }{
		{localRaceTypeID, testTenant}, {sharedRaceTypeID, auth.SharedTenant},
	} {
		_, err := fixtureDAO[*privatev1.InstanceType]().Create().SetObject(privatev1.InstanceType_builder{
			Id: item.id, Metadata: privatev1.Metadata_builder{Name: raceTypeName, Tenant: item.tenant}.Build(),
			Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 16, State: privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
	}
	vmID, err := fixture.createVM(ctx, "same-type-vm", false)
	Expect(err).NotTo(HaveOccurred())
	stored, err := fixture.instances.generic.dao.Get().SetId(vmID).Do(ctx)
	Expect(err).NotTo(HaveOccurred())
	ref := privatev1.InstanceTypeReference_builder{Id: localRaceTypeID, Name: raceTypeName, Tenant: testTenant}.Build()
	if storedByName {
		ref = privatev1.InstanceTypeReference_builder{Name: raceTypeName}.Build()
	}
	stored.GetObject().GetSpec().SetInstanceType(ref)
	_, err = fixture.instances.generic.dao.Update().SetObject(stored.GetObject()).Do(ctx)
	Expect(err).NotTo(HaveOccurred())
	return fixture, vmID
}

var _ = Describe("Compute instance type deletion concurrency", func() {
	DescribeTable("locks a same-type update only when its stored reference lacks an ID", func(specCtx SpecContext, storedByName, targetByName, targetShared bool) {
		fixture, vmID := newSameTypeRaceFixture(storedByName)
		commitImageRaceFixture()

		targetID := localRaceTypeID
		if targetShared {
			targetID = sharedRaceTypeID
		}
		writer, err := testPool.Begin(specCtx)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = writer.Rollback(context.Background()) }()
		var lockedID string
		Expect(writer.QueryRow(specCtx, `select id from instance_types where id = $1 for update`, targetID).Scan(&lockedID)).To(Succeed())

		target := privatev1.InstanceTypeReference_builder{Id: targetID}.Build()
		if targetByName {
			target = privatev1.InstanceTypeReference_builder{Name: raceTypeName}.Build()
		}
		if targetShared {
			target.SetTenant(auth.SharedTenant)
		}
		request := startConcurrentRequest(specCtx, func(requestCtx context.Context) (string, error) {
			response, updateErr := fixture.instances.Update(requestCtx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{Id: vmID, Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: target,
				}.Build()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
			}.Build())
			if updateErr != nil {
				return "", updateErr
			}
			return response.GetObject().GetSpec().GetInstanceType().GetId(), nil
		})
		pid := receiveConcurrentPID(specCtx, request)
		mustBlock := storedByName || targetShared
		if mustBlock {
			waitForPostgresBlocker(specCtx, pid, int(writer.Conn().PgConn().PID()), "")
			Expect(writer.Commit(specCtx)).To(Succeed())
		}
		result := receiveConcurrentResult(specCtx, request)
		Expect(result.err).NotTo(HaveOccurred())
		Expect(result.id).To(Equal(targetID))
		if !mustBlock {
			Expect(writer.Commit(specCtx)).To(Succeed())
		}
	},
		Entry("stored ID and target ID", false, false, false),
		Entry("stored ID and target name", false, true, false),
		Entry("stored name and target ID", true, false, false),
		Entry("stored name and target name", true, true, false),
		Entry("same name in shared scope selects and locks another type", false, true, true),
	)

	DescribeTable("serializes legacy name-only VM updates with type deletion", func(specCtx SpecContext, deleteFirst bool) {
		fixture, vmID := newSameTypeRaceFixture(true)
		types, err := NewPrivateInstanceTypesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		commitImageRaceFixture()

		update := func(requestCtx context.Context) error {
			_, updateErr := fixture.instances.Update(requestCtx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{Id: vmID, Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: localRaceTypeID}.Build(),
				}.Build()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
			}.Build())
			return updateErr
		}
		deleteType := func(requestCtx context.Context) error {
			_, deleteErr := types.Delete(requestCtx, privatev1.InstanceTypesDeleteRequest_builder{Id: localRaceTypeID}.Build())
			return deleteErr
		}
		first, second := update, deleteType
		wantCode := codes.FailedPrecondition
		if deleteFirst {
			first, second = deleteType, update
			wantCode = codes.InvalidArgument
		}
		secondErr := runRequestsWithLockContention(specCtx, first, second)
		Expect(status.Code(secondErr)).To(Equal(wantCode), "%v", secondErr)

		readCtx := database.TxManagerIntoContext(specCtx, tm)
		_, err = database.WithNewTx(readCtx, func(checkCtx context.Context) (struct{}, error) {
			vm, getErr := fixture.instances.Get(checkCtx, privatev1.ComputeInstancesGetRequest_builder{Id: vmID}.Build())
			Expect(getErr).NotTo(HaveOccurred())
			ref := vm.GetObject().GetSpec().GetInstanceType()
			if deleteFirst {
				Expect(ref.GetId()).To(BeEmpty())
				Expect(ref.GetName()).To(Equal(raceTypeName))
			} else {
				Expect(ref.GetId()).To(Equal(localRaceTypeID))
			}
			_, typeErr := types.Get(checkCtx, privatev1.InstanceTypesGetRequest_builder{Id: localRaceTypeID}.Build())
			if deleteFirst {
				Expect(status.Code(typeErr)).To(Equal(codes.NotFound))
			} else {
				Expect(typeErr).NotTo(HaveOccurred())
			}
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("update commits before delete", false),
		Entry("delete commits before update", true),
	)

	DescribeTable("serializes VM writes with type deletion", func(specCtx SpecContext, resize, deleteFirst, retainType bool) {
		network := seedReadyDefaultNetworking(testTenant, 0)
		instances, err := NewPrivateComputeInstancesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		types, err := NewPrivateInstanceTypesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())

		const defaultType = "concurrency-default"
		const targetType = "concurrency-target"
		const templateID = "concurrency-template"
		for _, name := range []string{defaultType, targetType} {
			metadata := privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build()
			if name == targetType && retainType {
				metadata.SetFinalizers([]string{"test-finalizer"})
			}
			_, err = types.Create(ctx, privatev1.InstanceTypesCreateRequest_builder{
				Object: privatev1.InstanceType_builder{
					Metadata: metadata,
					Spec:     privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 16}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		_, err = fixtureDAO[*privatev1.DiskImage]().Create().SetObject(privatev1.DiskImage_builder{
			Id: "concurrency-image", Metadata: privatev1.Metadata_builder{Name: "concurrency-image", Tenant: testTenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = fixtureDAO[*privatev1.StorageTier]().Create().SetObject(privatev1.StorageTier_builder{
			Id: "standard", Metadata: privatev1.Metadata_builder{Name: "standard", Tenant: auth.SharedTenant}.Build(),
			Spec:   privatev1.StorageTierSpec_builder{Description: "test"}.Build(),
			Status: privatev1.StorageTierStatus_builder{State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = fixtureDAO[*privatev1.ComputeInstanceTemplate]().Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
			Id: templateID, Title: "Concurrency test",
			Metadata: privatev1.Metadata_builder{Name: templateID, Tenant: testTenant}.Build(),
			SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: defaultType}.Build(),
				DiskImage:    &privatev1.DiskImageReference{Id: "concurrency-image"},
				BootDisk: privatev1.ComputeInstanceDisk_builder{
					SizeGib: new(int32(10)), StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
				}.Build(),
				RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		create := func(requestCtx context.Context, name, typeID string) (string, error) {
			spec := privatev1.ComputeInstanceSpec_builder{
				Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: network.subnetID}.Build()}.Build(),
				},
			}.Build()
			if typeID != "" {
				spec.SetInstanceType(privatev1.InstanceTypeReference_builder{Id: typeID}.Build())
			}
			response, err := instances.Create(requestCtx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(), Spec: spec,
				}.Build(),
			}.Build())
			if err != nil {
				return "", err
			}
			return response.GetObject().GetId(), nil
		}
		var vmID string
		if resize {
			vmID, err = create(ctx, "resize-vm", "")
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		writeVM := func(requestCtx context.Context) error {
			if resize {
				_, err := instances.Update(requestCtx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{Id: vmID, Spec: privatev1.ComputeInstanceSpec_builder{
						InstanceType: privatev1.InstanceTypeReference_builder{Id: targetType}.Build(),
					}.Build()}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				return err
			}
			var err error
			vmID, err = create(requestCtx, "race-vm", targetType)
			return err
		}
		deleteType := func(requestCtx context.Context) error {
			_, err := types.Delete(requestCtx, privatev1.InstanceTypesDeleteRequest_builder{Id: targetType}.Build())
			return err
		}
		first, second := writeVM, deleteType
		wantCode := codes.FailedPrecondition
		if deleteFirst {
			first, second = deleteType, writeVM
			wantCode = codes.NotFound
			if resize || retainType {
				wantCode = codes.InvalidArgument
			}
		}
		secondErr := runRequestsWithLockContention(specCtx, first, second)
		Expect(status.Code(secondErr)).To(Equal(wantCode), "%v", secondErr)

		readCtx := database.TxManagerIntoContext(specCtx, tm)
		_, err = database.WithNewTx(readCtx, func(checkCtx context.Context) (struct{}, error) {
			typeResponse, typeErr := types.Get(checkCtx, privatev1.InstanceTypesGetRequest_builder{Id: targetType}.Build())
			if deleteFirst && !retainType {
				Expect(status.Code(typeErr)).To(Equal(codes.NotFound))
			} else {
				Expect(typeErr).NotTo(HaveOccurred())
				Expect(typeResponse.GetObject().GetMetadata().HasDeletionTimestamp()).To(Equal(deleteFirst))
			}
			if deleteFirst && !resize {
				var count int
				Expect(testPool.QueryRow(checkCtx, `select count(*) from compute_instances where name = 'race-vm'`).Scan(&count)).To(Succeed())
				Expect(count).To(BeZero())
			}
			if resize || !deleteFirst {
				vm, getErr := instances.Get(checkCtx, privatev1.ComputeInstancesGetRequest_builder{Id: vmID}.Build())
				Expect(getErr).NotTo(HaveOccurred())
				wantType := targetType
				if deleteFirst {
					wantType = defaultType
				}
				Expect(vm.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal(wantType))
			}
			_, countErr := instances.generic.quota.counter.Count(checkCtx, testTenant)
			Expect(countErr).NotTo(HaveOccurred())
			_, createErr := create(checkCtx, "after-race", "")
			return struct{}{}, createErr
		})
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("create commits before delete", false, false, false),
		Entry("delete commits before create", false, true, false),
		Entry("resize commits before delete", true, false, false),
		Entry("delete commits before resize", true, true, false),
		Entry("retained deletion commits before create", false, true, true),
		Entry("retained deletion commits before resize", true, true, true),
	)

	DescribeTable("preserves type references across catalog transactions", func(specCtx SpecContext, cluster bool, mode string) {
		network := seedReadyDefaultNetworking(testTenant, 0)
		instances, err := NewPrivateComputeInstancesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		types, err := NewPrivateInstanceTypesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		computeCatalog, err := NewPrivateComputeInstanceCatalogItemsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		clusterCatalog, err := NewPrivateClusterCatalogItemsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		const typeID = "catalog-concurrency-type"
		const defaultType = "catalog-concurrency-default"
		for _, name := range []string{typeID, defaultType} {
			_, err = types.Create(ctx, privatev1.InstanceTypesCreateRequest_builder{
				Object: privatev1.InstanceType_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
					Spec:     privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 16}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(seedComputeCatalogItemTemplate(ctx, testTenant, "", "catalog-vm-template")).To(Succeed())
		Expect(seedClusterCatalogItemTemplate(ctx, testTenant, "", "catalog-cluster-template")).To(Succeed())
		_, err = fixtureDAO[*privatev1.DiskImage]().Create().SetObject(privatev1.DiskImage_builder{
			Id: "catalog-image", Metadata: privatev1.Metadata_builder{Name: "catalog-image", Tenant: testTenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = fixtureDAO[*privatev1.StorageTier]().Create().SetObject(privatev1.StorageTier_builder{
			Id: "standard", Metadata: privatev1.Metadata_builder{Name: "standard", Tenant: auth.SharedTenant}.Build(),
			Spec:   privatev1.StorageTierSpec_builder{Description: "test"}.Build(),
			Status: privatev1.StorageTierStatus_builder{State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = fixtureDAO[*privatev1.ComputeInstanceTemplate]().Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
			Id: "direct-vm-template", Title: "Direct VM template",
			Metadata: privatev1.Metadata_builder{Name: "direct-vm-template", Tenant: testTenant}.Build(),
			SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: defaultType}.Build(),
				DiskImage:    &privatev1.DiskImageReference{Id: "catalog-image"},
				BootDisk:     privatev1.ComputeInstanceDisk_builder{SizeGib: new(int32(10)), StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build()}.Build(),
				RunStrategy:  privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		createVM := func(requestCtx context.Context, typeName string) (*privatev1.ComputeInstancesCreateResponse, error) {
			return instances.Create(requestCtx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-race-vm", Tenant: testTenant}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "direct-vm-template"}.Build(),
						InstanceType: privatev1.InstanceTypeReference_builder{Id: typeName}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{privatev1.ComputeNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{Id: network.subnetID}.Build(),
						}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
		}
		var vmID string
		var attachments []*privatev1.ComputeNetworkAttachment
		if mode == "cycle" && cluster {
			vm, createErr := createVM(ctx, defaultType)
			Expect(createErr).NotTo(HaveOccurred())
			vmID = vm.GetObject().GetId()
			attachments = vm.GetObject().GetSpec().GetNetworkAttachments()
		}
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		author := func(requestCtx context.Context) error {
			if cluster {
				_, err := clusterCatalog.Create(requestCtx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "catalog-cluster", Tenant: testTenant}.Build(),
						Title:    "Cluster catalog", Template: privatev1.ClusterTemplateReference_builder{Id: "catalog-cluster-template"}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachmentFieldPolicy_builder{Locked: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: network.subnetID}.Build(),
							}.Build()}.Build(),
							NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{Locked: privatev1.ClusterNodeSetMap_builder{
								Items: map[string]*privatev1.ClusterCatalogNodeSet{
									"workers": privatev1.ClusterCatalogNodeSet_builder{Size: 1, VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
										InstanceType: privatev1.InstanceTypeReference_builder{Id: typeID}.Build(),
									}.Build()}.Build(),
								},
							}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				return err
			}
			_, err := computeCatalog.Create(requestCtx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.ComputeInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-vm", Tenant: testTenant}.Build(),
					Title:    "VM catalog", Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "catalog-vm-template"}.Build(),
					Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
						InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{Locked: privatev1.InstanceTypeReference_builder{Id: typeID}.Build()}.Build(),
						NetworkAttachments: privatev1.ComputeNetworkAttachmentListFieldPolicy_builder{Locked: privatev1.ComputeNetworkAttachmentList_builder{
							Items: []*privatev1.ComputeNetworkAttachment{privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: network.subnetID}.Build(),
							}.Build()},
						}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			return err
		}

		deleteType := func(requestCtx context.Context) error {
			_, err := types.Delete(requestCtx, privatev1.InstanceTypesDeleteRequest_builder{Id: typeID}.Build())
			return err
		}
		if mode != "cycle" {
			first, second := author, deleteType
			wantCode := codes.FailedPrecondition
			if mode == "delete-first" {
				first, second = deleteType, author
				wantCode = codes.NotFound
				if cluster {
					wantCode = codes.InvalidArgument
				}
			}
			secondErr := runRequestsWithLockContention(specCtx, first, second)
			Expect(status.Code(secondErr)).To(Equal(wantCode), "%v", secondErr)
		} else {
			raceCtx, cancel := context.WithTimeout(specCtx, 15*time.Second)
			defer cancel()
			txCtx := database.TxManagerIntoContext(raceCtx, tm)
			var worker concurrentRequest
			_, err = database.WithNewTx(txCtx, func(gateCtx context.Context) (struct{}, error) {
				gateTx, err := database.TxFromContext(gateCtx)
				if err != nil {
					return struct{}{}, err
				}
				_, err = gateTx.Exec(gateCtx, `select id from subnets where id = $1 for update`, network.subnetID)
				if err != nil {
					return struct{}{}, err
				}
				var gatePID int
				if err = gateTx.QueryRow(gateCtx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					return struct{}{}, err
				}
				worker = startConcurrentRequest(raceCtx, func(workerCtx context.Context) (string, error) {
					if !cluster {
						return "", author(workerCtx)
					}
					_, err := instances.Update(workerCtx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: privatev1.ComputeInstance_builder{Id: vmID, Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: typeID}.Build(), NetworkAttachments: attachments,
						}.Build()}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type", "spec.network_attachments"}},
					}.Build())
					return "", err
				})
				pid := receiveConcurrentPID(raceCtx, worker)
				waitForPostgresBlocker(raceCtx, pid, gatePID, "%subnets%for update%")
				var unlocked int
				Expect(testPool.QueryRow(raceCtx, `select count(*) from
					(select id from instance_types where id = $1 for update skip locked) available`, typeID).Scan(&unlocked)).To(Succeed())
				Expect(unlocked).To(BeZero())
				if cluster {
					return struct{}{}, author(gateCtx)
				}
				vm, createErr := createVM(gateCtx, typeID)
				if createErr == nil {
					vmID = vm.GetObject().GetId()
				}
				return struct{}{}, createErr
			})
			Expect(err).NotTo(HaveOccurred(), "gate request and commit must succeed")
			Expect(receiveConcurrentResult(raceCtx, worker).err).NotTo(HaveOccurred())
			readCtx := database.TxManagerIntoContext(raceCtx, tm)
			_, err = database.WithNewTx(readCtx, func(checkCtx context.Context) (struct{}, error) {
				vm, err := instances.Get(checkCtx, privatev1.ComputeInstancesGetRequest_builder{Id: vmID}.Build())
				if err != nil {
					return struct{}{}, err
				}
				Expect(vm.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal(typeID))
				Expect(vm.GetObject().GetSpec().GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(network.subnetID))
				return struct{}{}, nil
			})
			Expect(err).NotTo(HaveOccurred())
		}
		var catalogCount, matchingCount int
		if cluster {
			Expect(testPool.QueryRow(specCtx, `select count(*), count(*) filter (where
				data #>> '{fields,node_sets,locked,items,workers,virtual_machine,instance_type,id}' = $1
				and data #>> '{fields,network_attachment,locked,subnet,id}' = $2)
				from cluster_catalog_items where name = 'catalog-cluster'`, typeID, network.subnetID).Scan(&catalogCount, &matchingCount)).To(Succeed())
		} else {
			Expect(testPool.QueryRow(specCtx, `select count(*), count(*) filter (where
				data #>> '{fields,instance_type,locked,id}' = $1
				and data #>> '{fields,network_attachments,locked,items,0,subnet,id}' = $2)
				from compute_instance_catalog_items where name = 'catalog-vm'`, typeID, network.subnetID).Scan(&catalogCount, &matchingCount)).To(Succeed())
		}
		if mode == "delete-first" {
			Expect(catalogCount).To(BeZero())
			Expect(matchingCount).To(BeZero())
		} else {
			Expect(catalogCount).To(Equal(1))
			Expect(matchingCount).To(Equal(1))
		}
		readCtx := database.TxManagerIntoContext(specCtx, tm)
		_, err = database.WithNewTx(readCtx, func(checkCtx context.Context) (struct{}, error) {
			_, getErr := types.Get(checkCtx, privatev1.InstanceTypesGetRequest_builder{Id: typeID}.Build())
			if mode == "delete-first" {
				Expect(status.Code(getErr)).To(Equal(codes.NotFound))
			} else {
				Expect(getErr).NotTo(HaveOccurred())
			}
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("VM create and compute catalog avoid type/subnet inversion", false, "cycle"),
		Entry("VM resize and cluster catalog avoid type/subnet inversion", true, "cycle"),
		Entry("compute catalog commits before type delete", false, "author-first"),
		Entry("type delete commits before compute catalog", false, "delete-first"),
		Entry("cluster catalog commits before type delete", true, "author-first"),
		Entry("type delete commits before cluster catalog", true, "delete-first"),
	)
})
