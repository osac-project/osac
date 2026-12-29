/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalworker

import (
	"context"
	"errors"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func ownedComputeFixture(co *v1alpha1.ClusterOrder, name, id string) *privatev1.ComputeInstance {
	return privatev1.ComputeInstance_builder{Id: id, Metadata: privatev1.Metadata_builder{
		Name: name, Tenant: "tenant", Labels: map[string]string{clusterOrderLabel: co.Name},
		Annotations: map[string]string{ownerReferenceAnnotation: "ClusterOrder/" + co.Name},
	}.Build(), Status: privatev1.ComputeInstanceStatus_builder{}.Build()}.Build()
}

func readyComputeFixture(co *v1alpha1.ClusterOrder, now time.Time, providerNetworking bool) *privatev1.ComputeInstance {
	ci := ownedComputeFixture(co, "vm-worker", "vm-id")
	conditions := make([]*privatev1.ComputeInstanceCondition, 0, 4)
	for _, kind := range []privatev1.ComputeInstanceConditionType{
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY,
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY,
	} {
		conditions = append(conditions, privatev1.ComputeInstanceCondition_builder{
			Type: kind, Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			LastTransitionTime: timestamppb.New(now),
		}.Build())
	}
	ci.GetStatus().SetConditions(conditions)
	name := "default"
	ci.SetSpec(privatev1.ComputeInstanceSpec_builder{}.Build())
	if providerNetworking {
		name = "tenant"
		ci.GetSpec().SetNetworkAttachments([]*privatev1.ComputeNetworkAttachment{
			privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: proofSubnetID}.Build()}.Build(),
		})
		ci.GetStatus().SetComputeNetworkAttachmentStatuses([]*privatev1.ComputeNetworkAttachmentStatus{
			privatev1.ComputeNetworkAttachmentStatus_builder{SubnetRef: proofSubnetID, IpAddress: proofLease}.Build(),
		})
	}
	ci.GetStatus().SetInterfaces([]*privatev1.ComputeInstanceInterfaceStatus{
		privatev1.ComputeInstanceInterfaceStatus_builder{Name: name, MacAddress: proofMAC, IpAddress: proofLease}.Build(),
	})
	return ci
}

// computeStageClient stores ComputeInstances in memory for worker recovery tests.
// responseErr simulates a lost Create response after the instance is stored.
type computeStageClient struct {
	*nodeSetClient
	instances   []*privatev1.ComputeInstance
	created     []*privatev1.ComputeInstance
	deletes     int
	gets        int
	getErr      error
	responseErr error
}

func (f *computeStageClient) CreateComputeInstance(ctx context.Context, obj *privatev1.ComputeInstance) (*privatev1.ComputeInstance, error) {
	f.created = append(f.created, proto.Clone(obj).(*privatev1.ComputeInstance))
	if f.createErr != nil {
		return nil, f.createErr
	}
	co := &v1alpha1.ClusterOrder{}
	if err := f.kube.Get(ctx, f.order, co); err != nil {
		return nil, err
	}
	recorded := false
	for _, w := range co.Status.Workers {
		if w.Kind == v1alpha1.WorkerKindComputeInstance && w.Instance.Name == obj.GetMetadata().GetName() && w.CreateState == v1alpha1.WorkerCreateStateAttempted {
			recorded = true
		}
	}
	if !recorded {
		f.reservationMissing = true
	}
	instance := proto.Clone(obj).(*privatev1.ComputeInstance)
	instance.SetId(fmt.Sprintf("compute-%d", len(f.instances)+1))
	f.instances = append(f.instances, instance)
	if f.responseErr != nil {
		return nil, f.responseErr
	}
	return instance, nil
}

func (f *computeStageClient) GetComputeInstance(_ context.Context, id string) (*privatev1.ComputeInstance, error) {
	f.gets++
	if f.getErr != nil {
		return nil, f.getErr
	}
	for _, instance := range f.instances {
		if instance.GetId() == id {
			return instance, nil
		}
	}
	return nil, status.Error(codes.NotFound, "missing compute instance")
}

func (f *computeStageClient) ListComputeInstances(context.Context, string) ([]*privatev1.ComputeInstance, error) {
	return f.instances, nil
}

func (f *computeStageClient) DeleteComputeInstance(_ context.Context, id string) error {
	f.deletes++
	for _, instance := range f.instances {
		if instance.GetId() == id {
			instance.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING)
			instance.GetStatus().SetInterfaces(nil)
		}
	}
	return nil
}

func computeStageHarness() (*Reconciler, *computeStageClient, *v1alpha1.ClusterOrder, workerCreationInputs) {
	GinkgoHelper()
	ctx := context.Background()
	r, base, co := nodeSetHarness("compute-stage", v1alpha1.NodeRequest{
		NodeSet: "vm-workers", NumberOfNodes: 1, VirtualMachine: &v1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-worker"},
	})
	co.Annotations = map[string]string{tenantAnnotationKey: "tenant"}
	Expect(r.Update(ctx, co)).To(Succeed())
	now := metav1.Now()
	co.Status.Workers = []v1alpha1.WorkerStatus{{
		Name: "slot", NodeSet: "vm-workers", InstanceType: "vm-worker", Kind: v1alpha1.WorkerKindComputeInstance,
		Instance:    v1alpha1.WorkerInstanceReference{Name: "reserved-compute"},
		CreateState: v1alpha1.WorkerCreateStateReserved, Phase: workerPhaseProvisioning,
		CreationTimestamp: now, AttemptStartedAt: &now,
	}}
	Expect(r.Status().Update(ctx, co)).To(Succeed())
	base.cluster = privatev1.Cluster_builder{
		Id:       co.Labels[clusterOrderIDLabel],
		Metadata: privatev1.Metadata_builder{Tenant: "tenant"}.Build(),
		Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
			"vm-workers": privatev1.ClusterNodeSet_builder{
				VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{
						Id: "vm-type", Name: "vm-worker", Tenant: sharedTenant, Shared: true,
					}.Build(),
				}.Build(),
			}.Build(),
		}}.Build(),
	}.Build()
	fc := &computeStageClient{nodeSetClient: base}
	r.fulfillment = fc
	return r, fc, co, workerCreationInputs{image: privatev1.DiskImageReference_builder{Id: "rhcos"}.Build(), ignition: []byte("discovery-ignition")}
}

var _ = Describe("shared ComputeInstance creation and recovery", func() {
	DescribeTable("preserves the selected VM instance type", func(ref *privatev1.InstanceTypeReference) {
		_, fc, co, inputs := computeStageHarness()
		fc.cluster.GetSpec().GetNodeSets()["vm-workers"].GetVirtualMachine().SetInstanceType(ref)
		fc.cluster.GetSpec().GetNodeSets()["sibling"] = privatev1.ClusterNodeSet_builder{
			VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{
					Id: "sibling-vm-type", Name: ref.GetName(), Tenant: "other-tenant", Project: "other-project",
				}.Build(),
			}.Build(),
		}.Build()
		request, err := (computeWorkerAdapter{}).buildCreateRequest(workerCreateParams{
			Order: co, Cluster: fc.cluster, NodeRequest: co.Spec.NodeRequests[0],
			Name: co.Status.Workers[0].Instance.Name, Image: inputs.image, Ignition: string(inputs.ignition),
		})
		Expect(err).NotTo(HaveOccurred())
		got := request.GetSpec().GetInstanceType()
		Expect(proto.Equal(got, ref)).To(BeTrue(), "got %v, want %v", got, ref)
		Expect(got).NotTo(BeIdenticalTo(ref))
	},
		Entry("shared type", privatev1.InstanceTypeReference_builder{
			Id: "shared-vm-type", Name: "vm-worker", Tenant: sharedTenant, Shared: true,
		}.Build()),
		Entry("same-named tenant/project type", privatev1.InstanceTypeReference_builder{
			Id: "tenant-vm-type", Name: "vm-worker", Tenant: "tenant", Project: "project",
		}.Build()),
	)

	It("retains and creates initial VM capacity independently per NodeSet", func() {
		ctx := context.Background()
		r, fc, co, inputs := computeStageHarness()
		first, second := computeNodeRequest("vm-worker", 2), computeNodeRequest("vm-worker", 1)
		first.NodeSet, second.NodeSet = "compute", "batch"
		nodeSet := fc.cluster.GetSpec().GetNodeSets()["vm-workers"]
		fc.cluster.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
			first.NodeSet: nodeSet, second.NodeSet: nodeSet,
		})
		co.Spec.NodeRequests = []v1alpha1.NodeRequest{first, second}
		Expect(r.Update(ctx, co)).To(Succeed())
		co.Status.Workers = nil
		Expect(r.Status().Update(ctx, co)).To(Succeed())
		added, err := r.reserveWorkerSlots(ctx, co)
		Expect(err).NotTo(HaveOccurred())
		Expect(added).To(BeTrue())
		setWorkerSummary(co)
		assertWorkerCounts(co, 3, 0, 0)
		for range 4 {
			Expect(r.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
			res, err := r.reconcileWorkerLifecycle(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.IsZero()).To(BeTrue(), "initial VM capacity must stay retained")
			_, _, err = r.reconcileDueWorkerCapacity(ctx, co, authoritativeTestCluster(ctx, r, co), inputs, indexWorkerComputes(r, fc.instances...))
			Expect(err).NotTo(HaveOccurred())
			Expect(planWorkerSlots(co).excess).To(BeEmpty())
		}
		Expect(fc.created).To(HaveLen(3))
		Expect(fc.reservationMissing).To(BeFalse())
		Expect(co.Status.Workers).To(HaveLen(3))
		setWorkerSummary(co)
		assertWorkerCounts(co, 3, 3, 0)
		for i := range co.Status.Workers {
			w := &co.Status.Workers[i]
			Expect(w.Kind).To(Equal(v1alpha1.WorkerKindComputeInstance))
			Expect(w.InstanceType).To(Equal("vm-worker"))
			if w.NodeSet == "compute" {
				w.Phase = workerPhaseReady
			}
		}
		setWorkerSummary(co)
		assertWorkerCounts(co, 3, 3, 2)
		Expect(requestedWorkersByNodeSet(co)).To(Equal(map[string]int64{"compute": 2, "batch": 1}))
		Expect(allocateMissingWorkerSlots(co)).To(Succeed())
		Expect(co.Status.Workers).To(HaveLen(3))
	})

	It("creates a VM with discovery boot inputs and recovers a lost response after restart", func() {
		ctx := context.Background()
		r, fc, co, inputs := computeStageHarness()
		fc.responseErr = status.Error(codes.DeadlineExceeded, "lost acknowledgement")
		prev := co.Status.Workers[0]
		stop, _, err := r.createSelectedWorker(ctx, co, authoritativeTestCluster(ctx, r, co), &co.Spec.NodeRequests[0], &prev, inputs, &workerObservation{
			instances: map[v1alpha1.WorkerKind]*instanceObservation{
				v1alpha1.WorkerKindComputeInstance: indexWorkerInstances(computeWorkerAdapter{fulfillment: fc}, nil),
			},
		})
		Expect(err).To(HaveOccurred())
		Expect(stop).To(BeFalse())
		Expect(fc.reservationMissing).To(BeFalse())
		Expect(fc.created).To(HaveLen(1))
		spec := fc.created[0].GetSpec()
		Expect(spec.GetTemplate().GetId()).To(Equal("osac.templates.ocp_virt_vm"))
		Expect(proto.Equal(spec.GetInstanceType(), fc.cluster.GetSpec().GetNodeSets()["vm-workers"].GetVirtualMachine().GetInstanceType())).To(BeTrue())
		Expect(spec.GetDiskImage().GetId()).To(Equal("rhcos"))
		Expect(spec.GetUserDataSource().GetInline()).To(Equal(string(inputs.ignition)))
		Expect(r.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
		Expect(co.Status.Workers[0].CreateState).To(Equal(v1alpha1.WorkerCreateStateAttempted))
		Expect(co.Status.Workers[0].Instance.ID).To(BeEmpty())
		restarted := &Reconciler{Client: r.Client, apiReader: r.apiReader, fulfillment: fc, recorder: r.recorder}
		observed, _, err := restarted.observeWorkerResources(ctx, co)
		Expect(err).NotTo(HaveOccurred())
		prev = co.Status.Workers[0]
		fc.cluster.GetSpec().SetNodeSets(nil)
		stop, _, err = restarted.createSelectedWorker(ctx, co, authoritativeTestCluster(ctx, restarted, co), &co.Spec.NodeRequests[0], &prev, workerCreationInputs{}, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(stop).To(BeTrue())
		Expect(r.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
		Expect(co.Status.Workers[0].Instance.ID).To(Equal("compute-1"))
		Expect(fc.created).To(HaveLen(1))
	})

	It("records the ComputeInstance Create rejection reason", func() {
		ctx := context.Background()
		r, fc, co, inputs := computeStageHarness()
		fc.createErr = status.Error(codes.InvalidArgument, "rejected compute worker")
		prev := co.Status.Workers[0]
		_, _, err := r.createSelectedWorker(ctx, co, authoritativeTestCluster(ctx, r, co), &co.Spec.NodeRequests[0], &prev, inputs, &workerObservation{
			instances: map[v1alpha1.WorkerKind]*instanceObservation{
				v1alpha1.WorkerKindComputeInstance: indexWorkerInstances(computeWorkerAdapter{fulfillment: fc}, nil),
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
		Expect(co.Status.Workers[0].CreateState).To(Equal(v1alpha1.WorkerCreateStateReserved))
		Expect(co.Status.Workers[0].Phase).To(Equal(workerPhaseFailed))
		Expect(co.Status.Workers[0].LastFailureReason).To(Equal("ComputeInstanceCreateRejected"))
	})

	DescribeTable("validates VM creation inputs before recording Attempted", func(image *privatev1.DiskImageReference, ignition []byte, changeCluster func(*privatev1.Cluster)) {
		ctx := context.Background()
		r, fc, co, _ := computeStageHarness()
		if changeCluster != nil {
			changeCluster(fc.cluster)
		}
		prev := co.Status.Workers[0]
		stop, _, err := r.createSelectedWorker(ctx, co, authoritativeTestCluster(ctx, r, co), &co.Spec.NodeRequests[0], &prev,
			workerCreationInputs{image: image, ignition: ignition}, &workerObservation{
				instances: map[v1alpha1.WorkerKind]*instanceObservation{
					v1alpha1.WorkerKindComputeInstance: indexWorkerInstances(computeWorkerAdapter{fulfillment: fc}, nil),
				},
			})
		Expect(stop).To(BeFalse())
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errInstanceCreateRejected)).To(BeFalse())
		Expect(fc.created).To(BeEmpty())
		Expect(r.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
		Expect(co.Status.Workers[0].CreateState).To(Equal(v1alpha1.WorkerCreateStateReserved))
	},
		Entry("missing image", nil, []byte("ignition"), nil),
		Entry("missing Ignition", privatev1.DiskImageReference_builder{Id: "rhcos"}.Build(), []byte(nil), nil),
		Entry("missing NodeSet", privatev1.DiskImageReference_builder{Id: "rhcos"}.Build(), []byte("ignition"), func(cluster *privatev1.Cluster) {
			cluster.GetSpec().SetNodeSets(nil)
		}),
		Entry("unresolved type", privatev1.DiskImageReference_builder{Id: "rhcos"}.Build(), []byte("ignition"), func(cluster *privatev1.Cluster) {
			cluster.GetSpec().GetNodeSets()["vm-workers"].GetVirtualMachine().GetInstanceType().SetId("")
		}),
		Entry("mismatched type name", privatev1.DiskImageReference_builder{Id: "rhcos"}.Build(), []byte("ignition"), func(cluster *privatev1.Cluster) {
			cluster.GetSpec().GetNodeSets()["vm-workers"].GetVirtualMachine().GetInstanceType().SetName("other-worker")
		}),
	)
})
