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

package it

import (
	"context"
	"fmt"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const computeStorageLabel = "compute-storage"

var _ = Describe("ComputeInstance storage handoff", Ordered, Label(computeStorageLabel), func() {
	var fixture *computeStorageFixture

	BeforeAll(func(ctx context.Context) {
		Expect(config.TestSuite).To(Equal(computeStorageLabel),
			"run the isolated installer SUITE=compute-storage phase")
		installComputeStorageRecorder(ctx)
	})

	BeforeEach(func(ctx context.Context) {
		computeStorageRecorderRequest(ctx, "reset", map[string]any{})
		fixture = newComputeStorageFixture(ctx)
	})

	AfterEach(func(ctx context.Context) {
		Expect(readComputeStorageCaptures(ctx).Unexpected).To(BeEmpty())
	})

	It("preserves per-disk identity and classes through provisioning and guarded deletion", func(ctx context.Context) {
		fixture.addClass(ctx, 0)
		fixture.addClass(ctx, 1)
		instance := fixture.createInstance(ctx)
		parent, ids := waitComputeStorageDiskRecords(ctx, instance.GetId())
		names := expectComputeStorageRecordAttributes(ctx, parent, ids, fixture)
		job := waitComputeStorageLaunch(ctx, instance.GetId(), "osac-create-compute-instance")
		expectComputeStorageLaunch(job, parent, names, fixture)

		By("persisting the provisioning job on the managed resource")
		Eventually(func(g Gomega) {
			cr := getComputeStorageInstance(ctx, g, instance.GetId())
			g.Expect(cr.Status.Jobs).To(ContainElement(WithTransform(
				func(item osacv1alpha1.NetworkJobStatus) string { return item.JobID },
				Equal(strconv.Itoa(job.ID)),
			)))
		}, opTimeout, time.Second).Should(Succeed())

		By("reobserving the instance without registering or launching another disk")
		instances := privatev1.NewComputeInstancesClient(tool.InternalView().ControllerConn())
		_, err := instances.Signal(ctx, privatev1.ComputeInstancesSignalRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Consistently(func(g Gomega) {
			current, getErr := instances.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(computeStorageDiskIDs(current.GetObject())).To(Equal(ids))
			g.Expect(readComputeStorageCaptures(ctx).Jobs).To(HaveLen(1))
		}, 5*time.Second, time.Second).Should(Succeed())
		expectComputeStorageRecordAttributes(ctx, parent, ids, fixture)

		computeStorageRecorderRequest(ctx, fmt.Sprintf("complete/%d", job.ID), map[string]any{"status": "successful"})
		_, err = publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Delete(ctx,
			publicv1.ComputeInstancesDeleteRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		deletion := waitComputeStorageLaunch(ctx, instance.GetId(), "osac-delete-compute-instance")

		By("retaining records while workload teardown has not completed")
		volumes := privatev1.NewVolumesClient(tool.InternalView().ControllerConn())
		for _, id := range ids {
			_, getErr := volumes.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
			Expect(getErr).NotTo(HaveOccurred())
		}
		_, err = instances.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())

		computeStorageRecorderRequest(ctx, fmt.Sprintf("complete/%d", deletion.ID), map[string]any{"status": "successful"})
		Eventually(func(g Gomega) {
			for _, id := range ids {
				_, getErr := volumes.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
				g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
			}
			_, getErr := instances.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
			g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
		}, opTimeout, time.Second).Should(Succeed())
		fixture.expectClassesUnchanged(ctx)
	})

	It("resolves a visible shared StorageTier name for a tenant-scoped instance", func(ctx context.Context) {
		fixture.addClass(ctx, 0)
		fixture.addClass(ctx, 1)

		tiers := publicv1.NewStorageTiersClient(tool.ExternalView().UserConn())
		filter := fmt.Sprintf(`this.metadata.name == %q`, fixture.tierNames[0])
		listed, err := tiers.List(ctx, publicv1.StorageTiersListRequest_builder{
			Filter: &filter,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1), "the test user should see the shared tier")

		fixture.spec.SetBootDisk(publicv1.ComputeInstanceDisk_builder{
			SizeGib: new(int32(30)),
			StorageTier: publicv1.StorageTierReference_builder{
				Name: fixture.tierNames[0],
			}.Build(),
		}.Build())
		instance := fixture.createInstanceInTenant(ctx, usersGroup)

		resolvedTier := instance.GetSpec().GetBootDisk().GetStorageTier()
		Expect(resolvedTier.GetId()).To(Equal(fixture.tierIDs[0]))
		Expect(resolvedTier.GetName()).To(Equal(fixture.tierNames[0]))
	})

	It("retains retry diagnostics through public feedback and clears them before infrastructure readiness", func(ctx context.Context) {
		fixture.addClass(ctx, 0)
		fixture.addClass(ctx, 1)
		created := fixture.createInstance(ctx)
		id := created.GetId()
		first := waitComputeStorageLaunch(ctx, id, "osac-create-compute-instance")
		instances := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
		var observed *publicv1.ComputeInstance
		waitStatus := func(reason string, failed bool, ready bool) {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				response, err := instances.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				g.Expect(err).NotTo(HaveOccurred())
				observed = response.GetObject()
				g.Expect(observed.GetStatus().GetConditions()).To(ContainElement(Satisfy(func(c *publicv1.ComputeInstanceCondition) bool {
					want := publicv1.ConditionStatus_CONDITION_STATUS_FALSE
					if ready {
						want = publicv1.ConditionStatus_CONDITION_STATUS_TRUE
					}
					return c.GetType() == publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED && c.GetStatus() == want && c.GetReason() == reason
				})))
				g.Expect(observed.GetStatus().HasLastProvisioningFailure()).To(Equal(failed))
				g.Expect(observed.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
				if !ready {
					g.Expect(observed.GetStatus().GetState()).To(Equal(publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
				}
			}, time.Minute, time.Second).Should(Succeed())
		}
		waitStatus("WaitingForVM", false, false)
		initialTransition := proto.Clone(observed.GetStatus().GetStateTransitionTime())
		computeStorageRecorderRequest(ctx, fmt.Sprintf("complete/%d", first.ID), map[string]any{
			"status": "failed", "artifacts": map[string]any{
				"osac_error": map[string]any{"message": "fixture-private-provider-detail", "retryable": true},
			},
		})
		waitStatus("RetryScheduled", true, false)
		failure := proto.Clone(observed.GetStatus().GetLastProvisioningFailure()).(*publicv1.ComputeInstanceProvisioningFailure)
		Expect(failure.GetReason()).To(Equal(publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_REPORTED))
		Expect(failure.GetMessage()).To(Equal("Provisioning failed."))
		Expect(failure.GetAttempt()).To(Equal(int32(1)))
		Expect(failure.GetObservedAt()).NotTo(BeNil())
		Expect(proto.Equal(observed.GetStatus().GetStateTransitionTime(), initialTransition)).To(BeTrue())
		second := waitComputeStorageLaunchAfter(ctx, id, "osac-create-compute-instance", first.ID, 5*time.Minute)
		waitStatus("RetryRunning", true, false)
		Expect(proto.Equal(observed.GetStatus().GetLastProvisioningFailure(), failure)).To(BeTrue())
		Expect(proto.Equal(observed.GetStatus().GetStateTransitionTime(), initialTransition)).To(BeTrue())
		computeStorageRecorderRequest(ctx, fmt.Sprintf("complete/%d", second.ID), map[string]any{"status": "successful"})
		waitStatus("WaitingForVM", false, false)
		Expect(proto.Equal(observed.GetStatus().GetStateTransitionTime(), initialTransition)).To(BeTrue())
		var cr *osacv1alpha1.ComputeInstance
		Eventually(func(g Gomega) {
			cr = getComputeStorageInstance(ctx, g, id)
			g.Expect(cr.Status.Jobs).To(ContainElement(Satisfy(func(j osacv1alpha1.NetworkJobStatus) bool {
				return j.Task == "provision" && j.State == osacv1alpha1.NetworkJobStateSucceeded && j.LastFailure == nil
			})))
		}, time.Minute, time.Second).Should(Succeed())
		setComputeStorageVMPhase(ctx, cr, "Provisioning")
		waitStatus("ProvisioningStorage", false, false)
		Expect(proto.Equal(observed.GetStatus().GetStateTransitionTime(), initialTransition)).To(BeTrue())
		setComputeStorageVMPhase(ctx, cr, "Running")
		waitStatus("InfrastructureReady", false, true)
	})

	DescribeTable("blocks the VM job until each disk tier has exactly one class", func(ctx context.Context, matches int) {
		fixture.addClass(ctx, 0)
		for range matches {
			fixture.addClass(ctx, 1)
		}
		instance := fixture.createInstance(ctx)
		waitForComputeStorageGate(ctx, instance.GetId(), fixture.tierNames[1])
		Consistently(func(g Gomega) {
			g.Expect(listComputeStorageVolumes(ctx, g, instance.GetId())).To(BeEmpty())
			g.Expect(readComputeStorageCaptures(ctx).Jobs).To(BeEmpty())
		}, 5*time.Second, time.Second).Should(Succeed())

		By("fixing the mapping so the operator can register the disks and launch the job")
		if matches == 0 {
			fixture.addClass(ctx, 1)
		} else {
			fixture.removeLastClass(ctx)
		}
		parent, ids := waitComputeStorageDiskRecords(ctx, instance.GetId())
		names := expectComputeStorageRecordAttributes(ctx, parent, ids, fixture)
		job := waitComputeStorageLaunch(ctx, instance.GetId(), "osac-create-compute-instance")
		expectComputeStorageLaunch(job, parent, names, fixture)
	},
		Entry("missing additional-disk class", 0),
		Entry("ambiguous additional-disk class", 2),
	)

	It("adopts a disk committed by one of two concurrent Volume creates", func(ctx context.Context) {
		fixture.addClass(ctx, 0)
		instance := fixture.createInstance(ctx)
		waitForComputeStorageGate(ctx, instance.GetId(), fixture.tierNames[1])
		parentClient := privatev1.NewComputeInstancesClient(tool.InternalView().ControllerConn())
		response, err := parentClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		parent := response.GetObject()
		Expect(computeStorageDiskIDs(parent)).To(BeEmpty())

		volumes := privatev1.NewVolumesClient(tool.InternalView().ControllerConn())
		diskKey := "disk-1"
		name := fmt.Sprintf("ci-%s-%s", parent.GetId(), diskKey)
		type createResult struct {
			volume *privatev1.Volume
			err    error
		}
		start := make(chan struct{})
		results := make(chan createResult, 2)
		for range cap(results) {
			go func() {
				<-start
				reply, err := volumes.Create(ctx, privatev1.VolumesCreateRequest_builder{
					Object: privatev1.Volume_builder{
						Metadata: privatev1.Metadata_builder{
							Name: name, Tenant: parent.GetMetadata().GetTenant(), Project: parent.GetMetadata().GetProject(),
						}.Build(),
						Spec: privatev1.VolumeSpec_builder{
							ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: parent.GetId()}.Build(),
							DiskKey:         &diskKey,
							SizeGib:         12,
							StorageTier:     fixture.tierNames[1],
							AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
						}.Build(),
					}.Build(),
				}.Build())
				results <- createResult{volume: reply.GetObject(), err: err}
			}()
		}
		close(start)
		var winner *privatev1.Volume
		var codesSeen []codes.Code
		for range cap(results) {
			result := <-results
			codesSeen = append(codesSeen, status.Code(result.err))
			if result.err == nil {
				winner = result.volume
			}
		}
		Expect(codesSeen).To(ConsistOf(codes.OK, codes.AlreadyExists))
		Expect(winner.GetId()).NotTo(BeEmpty())
		winnerID := winner.GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			_, err := volumes.Delete(cleanupCtx, privatev1.VolumesDeleteRequest_builder{Id: winnerID}.Build())
			Expect(err == nil || status.Code(err) == codes.NotFound).To(BeTrue())
		})
		Expect(listComputeStorageVolumes(ctx, Default, parent.GetId())).To(HaveLen(1))

		fixture.addClass(ctx, 1)
		parent, ids := waitComputeStorageDiskRecords(ctx, parent.GetId())
		Expect(ids[diskKey]).To(Equal(winnerID))
		names := expectComputeStorageRecordAttributes(ctx, parent, ids, fixture)
		job := waitComputeStorageLaunch(ctx, parent.GetId(), "osac-create-compute-instance")
		expectComputeStorageLaunch(job, parent, names, fixture)
	})
})

func waitForComputeStorageGate(ctx context.Context, id, tier string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		cr := getComputeStorageInstance(ctx, g, id)
		condition := meta.FindStatusCondition(cr.Status.Conditions, string(osacv1alpha1.ComputeInstanceConditionProvisioned))
		g.Expect(condition).NotTo(BeNil())
		g.Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(condition.Reason).To(Equal(osacv1alpha1.ReasonTenantNotReady))
		g.Expect(condition.Message).To(ContainSubstring(tier))
		g.Expect(cr.Status.Jobs).To(BeEmpty())
	}, opTimeout, time.Second).Should(Succeed())
}

func getComputeStorageInstance(ctx context.Context, g Gomega, id string) *osacv1alpha1.ComputeInstance {
	objects := &osacv1alpha1.ComputeInstanceList{}
	g.Expect(tool.KubeClient().List(ctx, objects, crclient.InNamespace(hubNamespace),
		crclient.MatchingLabels{labels.ComputeInstanceUuid: id})).To(Succeed())
	g.Expect(objects.Items).To(HaveLen(1))
	return &objects.Items[0]
}

func computeStorageDiskIDs(instance *privatev1.ComputeInstance) map[string]string {
	ids := make(map[string]string)
	for _, disk := range instance.GetStatus().GetVolumes() {
		ids[disk.GetDiskKey()] = disk.GetVolumeId()
	}
	return ids
}

func waitComputeStorageDiskRecords(ctx context.Context, id string) (*privatev1.ComputeInstance, map[string]string) {
	GinkgoHelper()
	instances := privatev1.NewComputeInstancesClient(tool.InternalView().ControllerConn())
	var parent *privatev1.ComputeInstance
	var ids map[string]string
	Eventually(func(g Gomega) {
		response, err := instances.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		g.Expect(err).NotTo(HaveOccurred())
		parent = response.GetObject()
		ids = computeStorageDiskIDs(parent)
		g.Expect(ids).To(HaveLen(2))
		g.Expect(ids["boot"]).NotTo(BeEmpty())
		g.Expect(ids["disk-1"]).NotTo(BeEmpty())
		g.Expect(ids["boot"]).NotTo(Equal(ids["disk-1"]))
	}, opTimeout, time.Second).Should(Succeed())
	return parent, ids
}

func listComputeStorageVolumes(ctx context.Context, g Gomega, id string) []*privatev1.Volume {
	GinkgoHelper()
	volumes := privatev1.NewVolumesClient(tool.InternalView().ControllerConn())
	filter := fmt.Sprintf("this.spec.compute_instance.id == %q", id)
	response, err := volumes.List(ctx, privatev1.VolumesListRequest_builder{Filter: &filter}.Build())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(response.GetTotal()).To(BeNumerically("==", len(response.GetItems())))
	return response.GetItems()
}

func expectComputeStorageRecordAttributes(ctx context.Context, parent *privatev1.ComputeInstance, ids map[string]string, fixture *computeStorageFixture) map[string]string {
	GinkgoHelper()
	records := listComputeStorageVolumes(ctx, Default, parent.GetId())
	Expect(records).To(HaveLen(len(ids)))
	names := make(map[string]string, len(records))
	for _, volume := range records {
		key := volume.GetSpec().GetDiskKey()
		Expect(ids).To(HaveKey(key))
		Expect(volume.GetId()).To(Equal(ids[key]))
		Expect(volume.GetMetadata().GetTenant()).To(Equal(parent.GetMetadata().GetTenant()))
		Expect(volume.GetMetadata().GetProject()).To(Equal(parent.GetMetadata().GetProject()))
		Expect(volume.GetSpec().GetComputeInstance().GetId()).To(Equal(parent.GetId()))
		Expect(volume.GetSpec().HasTopology()).To(BeFalse())
		Expect(volume.GetSpec().GetAccessMode()).To(Equal(privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE))
		Expect(volume.GetStatus().GetProvider()).To(Equal("netapp"))
		if key == "boot" {
			Expect(volume.GetSpec().GetStorageTier()).To(Equal(fixture.tierNames[0]))
			Expect(volume.GetSpec().GetSizeGib()).To(Equal(int64(30)))
			Expect(volume.GetSpec().GetDiskImage().GetId()).To(Equal(parent.GetSpec().GetDiskImage().GetId()))
		} else {
			Expect(volume.GetSpec().GetStorageTier()).To(Equal(fixture.tierNames[1]))
			Expect(volume.GetSpec().GetSizeGib()).To(Equal(int64(12)))
			Expect(volume.GetSpec().HasDiskImage()).To(BeFalse())
		}
		names[key] = volume.GetMetadata().GetName()
	}
	return names
}

func waitComputeStorageLaunch(ctx context.Context, id, template string) computeStorageCapture {
	GinkgoHelper()
	return waitComputeStorageLaunchAfter(ctx, id, template, 0, opTimeout)
}

func expectComputeStorageLaunch(job computeStorageCapture, parent *privatev1.ComputeInstance, names map[string]string, fixture *computeStorageFixture) {
	GinkgoHelper()
	vars := job.Payload.ExtraVars.JobVars
	Expect(vars.DiskVolumeNames).To(Equal(names))
	Expect(vars.Resource.Annotations["osac.openshift.io/tenant"]).To(Equal(parent.GetMetadata().GetTenant()))
	Expect(vars.Resource.Spec.BootDisk.StorageTier).To(Equal(fixture.tierNames[0]))
	Expect(vars.Resource.Spec.AdditionalDisks).To(HaveLen(1))
	Expect(vars.Resource.Spec.AdditionalDisks[0].StorageTier).To(Equal(fixture.tierNames[1]))
	Expect(vars.Classes).To(ConsistOf(
		osacv1alpha1.ResolvedStorageClass{Tier: fixture.tierNames[0], Name: fixture.classes[0].Name},
		osacv1alpha1.ResolvedStorageClass{Tier: fixture.tierNames[1], Name: fixture.classes[1].Name},
	))
	Expect(vars.Connections).To(BeEmpty(), "CSP storage does not send credentials or provider provisioning inputs")
	Expect(vars.TierDefinitions).To(BeEmpty(), "CSP classes must not trigger JIT storage provisioning")
}
