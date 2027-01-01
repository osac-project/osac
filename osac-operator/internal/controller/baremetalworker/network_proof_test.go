// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	proofBMIID     = "bmi-proof"
	proofSubnetID  = "subnet-proof"
	proofInterface = "eno1"
	proofMAC       = "aa:bb:cc:dd:ee:ff"
	proofLease     = "192.0.2.44"
)

func workerNetworkProofFixture(now time.Time) (*Reconciler, *v1alpha1.ClusterOrder,
	v1alpha1.WorkerStatus, *workerObservation) {
	interfaceName := proofInterface
	privateBMI := privatev1.BareMetalInstance_builder{
		Id: proofBMIID,
		Spec: privatev1.BareMetalInstanceSpec_builder{
			NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
				privatev1.BareMetalNetworkAttachment_builder{
					Subnet:    privatev1.SubnetLocalReference_builder{Id: proofSubnetID, Name: "subnet-proof-name"}.Build(),
					Interface: &interfaceName,
				}.Build(),
			},
		}.Build(),
		Status: privatev1.BareMetalInstanceStatus_builder{
			Conditions: []*privatev1.BareMetalInstanceCondition{
				privatev1.BareMetalInstanceCondition_builder{
					Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
			},
			NetworkAttachmentStatuses: []*privatev1.BareMetalNetworkAttachmentStatus{
				privatev1.BareMetalNetworkAttachmentStatus_builder{
					SubnetRef:  proofSubnetID,
					Interface:  proofInterface,
					IpAddress:  proofLease,
					MacAddress: proofMAC,
				}.Build(),
			},
			NetworkHandoffCompleteAt: timestamppb.New(now),
			IpDiscoveryCompleteAt:    timestamppb.New(now),
		}.Build(),
	}.Build()
	attachment := &v1alpha1.NetworkAttachment{
		Spec: v1alpha1.NetworkAttachmentSpec{
			Target: v1alpha1.NetworkAttachmentTarget{
				Kind: v1alpha1.NetworkAttachmentTargetBareMetalInstance,
				ID:   proofBMIID,
			},
			Subnet: proofSubnetID,
			Interface: v1alpha1.NetworkAttachmentInterface{
				Type:       v1alpha1.NetworkInterfacePhysical,
				Name:       proofInterface,
				MACAddress: proofMAC,
			},
			SecurityGroups: []string{"sg-proof"},
		},
		Status: v1alpha1.NetworkAttachmentStatus{Conditions: []metav1.Condition{{
			Type:   v1alpha1.NetworkConditionReady,
			Status: metav1.ConditionTrue,
		}}},
	}
	r := &Reconciler{NetworkingProvisioningEnabled: true}
	co := &v1alpha1.ClusterOrder{
		Spec: v1alpha1.ClusterOrderSpec{
			NetworkAttachment: &v1alpha1.ClusterNetworkAttachment{SubnetRef: proofSubnetID},
		},
	}
	observation := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{privateBMI})
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[proofBMIID] = []*v1alpha1.NetworkAttachment{attachment}
	worker := v1alpha1.WorkerStatus{
		Name:     "worker-0",
		Kind:     v1alpha1.WorkerKindBareMetalInstance,
		Phase:    workerPhaseWaitingForAgent,
		Instance: v1alpha1.WorkerInstanceReference{ID: proofBMIID},
	}
	return r, co, worker, observation
}

var _ = It("requires handoff and an accepted lease before worker binding", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	_, _, _, observation := workerNetworkProofFixture(now)
	bmi := observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[proofBMIID].(bareMetalInstance).BareMetalInstance
	attachments := observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[proofBMIID]

	proof := bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeTrue())
	Expect(proof.lease).NotTo(BeNil())
	Expect(proof.lease.macAddress).To(Equal(proofMAC))
	Expect(proof.lease.ipAddress).To(Equal(proofLease))
	Expect(agentMatchesWorkerLease(workerProofAgent(proofMAC, proofLease), proof.lease.macAddress, proof.lease.ipAddress)).To(BeTrue(),
		"Agent inventory with the accepted selected-port lease did not match")
	Expect(agentMatchesWorkerLease(workerProofAgent("00:11:22:33:44:55", proofLease), proof.lease.macAddress, proof.lease.ipAddress)).To(BeFalse(),
		"Agent inventory on a different interface MAC matched the worker lease")
	Expect(agentMatchesWorkerLease(workerProofAgent(proofMAC, "192.0.2.99"), proof.lease.macAddress, proof.lease.ipAddress)).To(BeFalse(),
		"Agent inventory with a different IP address matched the worker lease")

	bmi.GetStatus().ClearNetworkHandoffCompleteAt()
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true).IsZero()).To(BeTrue(), "missing handoff completion proof remained available")
	Expect(proof.prerequisitesReady).To(BeFalse(), "missing handoff completion permitted binding")

	bmi.GetStatus().SetNetworkHandoffCompleteAt(timestamppb.New(now))
	bmi.GetStatus().SetConditions([]*privatev1.BareMetalInstanceCondition{
		privatev1.BareMetalInstanceCondition_builder{
			Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		}.Build(),
	})
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeFalse(), "non-Ready BMI unexpectedly became bindable")
	bmi.GetStatus().SetConditions([]*privatev1.BareMetalInstanceCondition{
		privatev1.BareMetalInstanceCondition_builder{
			Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build(),
	})
	bmi.GetStatus().ClearIpDiscoveryCompleteAt()
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeFalse(), "unaccepted lease unexpectedly became bindable")
	bmi.GetStatus().SetIpDiscoveryCompleteAt(timestamppb.New(now))
	attachment := observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[proofBMIID][0]
	attachment.Status.Conditions[0].Status = metav1.ConditionFalse
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeFalse(), "unready NetworkAttachment unexpectedly became bindable")
	attachment.Status.Conditions[0].Status = metav1.ConditionTrue
	attachment.Generation = 1
	attachment.Status.Conditions[0].ObservedGeneration = 0
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeFalse(), "stale zero ObservedGeneration unexpectedly became bindable")
	attachment.Status.Conditions[0].ObservedGeneration = attachment.Generation
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress("00:11:22:33:44:55")
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(bareMetalRegistrationReadyAt(bmi, true)).To(Equal(now))
	Expect(proof.prerequisitesReady).To(BeFalse(), "mismatched accepted lease MAC unexpectedly became bindable")

	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(proofMAC)
	attachment.Spec.Interface.Name = "other-interface"
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(proof.prerequisitesReady).To(BeFalse(), "a different interface authorized binding")
	attachment.Spec.Interface.Name = proofInterface
	attachment.Spec.Subnet = "other-subnet"
	proof = bareMetalInstanceBindingStatus(bmi, attachments, proofSubnetID, true)
	Expect(proof.prerequisitesReady).To(BeFalse(), "a different subnet authorized binding")
})

var _ = It("uses the latest publication evidence for the registration deadline", func() {
	networkReady := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	managementReady := networkReady.Add(5 * time.Minute)
	apiPublished := networkReady.Add(10 * time.Minute)
	worker := v1alpha1.WorkerStatus{}
	deadline := registrationDeadline(worker, networkReady, managementReady, &apiPublished, true, DefaultAgentRegistrationTimeout)
	want := metav1.NewTime(apiPublished.Add(DefaultAgentRegistrationTimeout))
	Expect(deadline).NotTo(BeNil())
	Expect(deadline.Equal(&want)).To(BeTrue())

	// The provider-networking-disabled path uses provision completion and
	// management publication; it does not require API DNS publication.
	disabledDeadline := registrationDeadline(worker, networkReady, managementReady, nil, false, DefaultAgentRegistrationTimeout)
	disabledWant := metav1.NewTime(managementReady.Add(DefaultAgentRegistrationTimeout))
	Expect(disabledDeadline).NotTo(BeNil())
	Expect(disabledDeadline.Equal(&disabledWant)).To(BeTrue())

	worker.RegistrationDeadline = deadline
	for _, providerNetworking := range []bool{false, true} {
		retained := registrationDeadline(worker, time.Time{}, managementReady, &apiPublished, providerNetworking, DefaultAgentRegistrationTimeout)
		Expect(retained.Equal(deadline)).To(BeTrue(), "missing prerequisites cleared the saved deadline")
		retained = registrationDeadline(worker, networkReady, networkReady, &networkReady, providerNetworking, DefaultAgentRegistrationTimeout)
		Expect(retained.Equal(deadline)).To(BeTrue(), "an earlier observation shortened the saved deadline")
	}
})

var _ = It("separates configuration completion from binding without provider networking", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	_, _, _, observation := workerNetworkProofFixture(now)
	bmi := observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[proofBMIID].(bareMetalInstance).BareMetalInstance
	Expect(bareMetalInstanceBindingStatus(bmi, nil, "", false)).To(BeZero())
	Expect(bareMetalRegistrationReadyAt(bmi, false).IsZero()).To(BeTrue())

	configured := privatev1.BareMetalInstanceCondition_builder{
		Type:               privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
		Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		LastTransitionTime: timestamppb.New(now),
	}.Build()
	bmi.GetStatus().SetConditions([]*privatev1.BareMetalInstanceCondition{configured})
	provisioning := bareMetalInstanceBindingStatus(bmi, nil, "", false)
	Expect(bareMetalRegistrationReadyAt(bmi, false)).To(Equal(now))
	Expect(provisioning.prerequisitesReady).To(BeFalse())
	Expect(provisioning.lease).To(BeNil())

	bmi.GetStatus().SetConditions(append(bmi.GetStatus().GetConditions(),
		privatev1.BareMetalInstanceCondition_builder{
			Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build()))
	provisioning = bareMetalInstanceBindingStatus(bmi, nil, "", false)
	Expect(bareMetalRegistrationReadyAt(bmi, false)).To(Equal(now))
	Expect(provisioning.prerequisitesReady).To(BeTrue())
	Expect(provisioning.lease).To(BeNil())

	configured.ClearLastTransitionTime()
	Expect(bareMetalInstanceBindingStatus(bmi, nil, "", false)).To(BeZero())
	Expect(bareMetalRegistrationReadyAt(bmi, false).IsZero()).To(BeTrue())
	configured.SetLastTransitionTime(&timestamppb.Timestamp{Seconds: 253402300800})
	Expect(bareMetalInstanceBindingStatus(bmi, nil, "", false)).To(BeZero())
	Expect(bareMetalRegistrationReadyAt(bmi, false).IsZero()).To(BeTrue())
	configured.SetLastTransitionTime(timestamppb.New(now))
	configured.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
	Expect(bareMetalInstanceBindingStatus(bmi, nil, "", false)).To(BeZero())
	Expect(bareMetalRegistrationReadyAt(bmi, false).IsZero()).To(BeTrue())
})

var _ = It("keeps ComputeInstance networking separate from a BMI with the same ID", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, _, worker, observation := workerNetworkProofFixture(now)
	worker.Kind = v1alpha1.WorkerKindComputeInstance
	r.WorkerNetworkConfigGate = true
	observation.instances[worker.Kind] = indexWorkerComputes(r,
		privatev1.ComputeInstance_builder{Id: worker.Instance.ID}.Build()).instances[worker.Kind]

	readyAt, err := r.observeWorkerRegistration(context.Background(), worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(readyAt.IsZero()).To(BeTrue())
	provisioning, err := r.observeWorkerBinding(context.Background(), worker, workerProofAgent(proofMAC, proofLease), observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(provisioning).To(BeZero())
})

var _ = Describe("ComputeInstance Agent binding", func() {
	It("checks the tenant MAC and IPv4 on the same Agent interface", func() {
		ci := readyComputeFixture(&v1alpha1.ClusterOrder{Name: "order"}, time.Now(), true)
		binding := computeInstanceBindingStatus(ci, true)
		Expect(binding.readyForAgent(workerProofAgent(proofMAC, proofLease))).To(BeTrue())
		Expect(binding.readyForAgent(workerProofAgent(proofMAC, "192.0.2.99"))).To(BeFalse())
		Expect(binding.readyForAgent(workerProofAgent("00:11:22:33:44:55", proofLease))).To(BeFalse())
		agent := workerProofAgent(proofMAC, "192.0.2.99")
		interfaces := []any{
			map[string]any{"macAddress": proofMAC, "ipV4Addresses": []any{"192.0.2.99/24"}},
			map[string]any{"macAddress": "00:11:22:33:44:55", "ipV4Addresses": []any{proofLease + "/24"}},
		}
		Expect(unstructured.SetNestedSlice(agent.Object, interfaces, "status", "inventory", "interfaces")).To(Succeed())
		Expect(binding.readyForAgent(agent)).To(BeFalse())
		ci.GetStatus().GetInterfaces()[0].SetIpAddress("192.0.2.99")
		ci.GetStatus().GetComputeNetworkAttachmentStatuses()[0].SetIpAddress("192.0.2.99")
		Expect(computeInstanceBindingStatus(ci, true).readyForAgent(workerProofAgent(proofMAC, "192.0.2.99"))).To(BeTrue())
	})

	DescribeTable("waits for VM prerequisites", func(change func(*privatev1.ComputeInstance)) {
		ci := readyComputeFixture(&v1alpha1.ClusterOrder{Name: "order"}, time.Now(), true)
		change(ci)
		Expect(computeInstanceBindingStatus(ci, true).prerequisitesReady).To(BeFalse())
	},
		Entry("configuration", func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}),
		Entry("provisioning", func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}),
		Entry("VM readiness", func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}),
		Entry("network readiness", func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}),
		Entry("deletion", func(ci *privatev1.ComputeInstance) {
			ci.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		}),
		Entry("missing attachment", func(ci *privatev1.ComputeInstance) {
			ci.GetSpec().SetNetworkAttachments(nil)
		}),
		Entry("wrong subnet", func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetComputeNetworkAttachmentStatuses()[0].SetSubnetRef("other-subnet")
		}),
		Entry("changed address", func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetInterfaces()[0].SetIpAddress("192.0.2.99")
		}),
		Entry("missing MAC", func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetInterfaces()[0].SetMacAddress("")
		}),
		Entry("wrong interface", func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetInterfaces()[0].SetName("secondary")
		}),
		Entry("ambiguous interface", func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().SetInterfaces(append(ci.GetStatus().GetInterfaces(), proto.Clone(ci.GetStatus().GetInterfaces()[0]).(*privatev1.ComputeInstanceInterfaceStatus)))
		}),
	)

	It("uses default-interface MAC feedback without tenant-network prerequisites", func() {
		r := &Reconciler{}
		co := &v1alpha1.ClusterOrder{Name: "order"}
		ci := readyComputeFixture(co, time.Now(), false)
		ci.GetStatus().GetInterfaces()[0].SetIpAddress("")
		worker := v1alpha1.WorkerStatus{Kind: v1alpha1.WorkerKindComputeInstance, Instance: v1alpha1.WorkerInstanceReference{ID: ci.GetId()}}
		observed := indexWorkerComputes(r, ci)
		binding, err := r.observeWorkerBinding(context.Background(), worker, workerProofAgent(proofMAC, proofLease), observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(binding.prerequisitesReady).To(BeTrue())
		Expect(binding.lease).To(BeNil())
		binding, err = r.observeWorkerBinding(context.Background(), worker, workerProofAgent("00:11:22:33:44:55", proofLease), observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(binding.prerequisitesReady).To(BeFalse())
	})

	It("keeps registration timing independent of IP discovery", func() {
		ctx := context.Background()
		now := time.Now().Truncate(time.Second)
		r := &Reconciler{NetworkingProvisioningEnabled: true, AgentRegistrationTimeout: 7 * time.Minute}
		co := &v1alpha1.ClusterOrder{Name: "order", Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true}, Status: v1alpha1.ClusterOrderStatus{
			Conditions:                 []metav1.Condition{{Type: string(v1alpha1.ClusterOrderConditionManagementPublicationReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(now)}},
			APIDNSRecordsPublishedTime: &metav1.Time{Time: now},
			Jobs:                       []v1alpha1.NetworkJobStatus{{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone, State: v1alpha1.NetworkJobStateSucceeded}},
		}}
		ci := readyComputeFixture(co, now.Add(750*time.Millisecond), true)
		ci.GetStatus().SetInterfaces(nil)
		computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		worker := v1alpha1.WorkerStatus{Name: "worker", Kind: v1alpha1.WorkerKindComputeInstance, Phase: workerPhaseWaitingForAgent,
			Instance: v1alpha1.WorkerInstanceReference{ID: ci.GetId()}, AttemptStartedAt: &metav1.Time{Time: now}}
		observed := indexWorkerComputes(r, ci)
		workers, changed, err := r.extendRegistrationDeadlines(ctx, co, []v1alpha1.WorkerStatus{worker}, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeTrue())
		Expect(workers[0].RegistrationDeadline.Time).To(BeTemporally("==", now.Add(r.AgentRegistrationTimeout)))
		deadline := workers[0].RegistrationDeadline.DeepCopy()
		ci.GetStatus().SetInterfaces([]*privatev1.ComputeInstanceInterfaceStatus{
			privatev1.ComputeInstanceInterfaceStatus_builder{Name: "primary", MacAddress: proofMAC, IpAddress: proofLease}.Build(),
		})
		networkReady := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY)
		networkReady.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
		networkReady.SetLastTransitionTime(timestamppb.New(now.Add(time.Hour)))
		_, changed, err = r.extendRegistrationDeadlines(ctx, co, workers, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED).ClearLastTransitionTime()
		again, changed, err := r.extendRegistrationDeadlines(ctx, co, workers, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(again[0].RegistrationDeadline).To(Equal(deadline))
		observed.agents = &unstructured.UnstructuredList{}
		expired := r.checkAgentRegistrationTimeout(ctx, co, again, observed, deadline.Add(time.Second))
		Expect(expired[0].Phase).To(Equal(workerPhaseFailed))
		Expect(expired[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout))
		computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED).SetLastTransitionTime(&timestamppb.Timestamp{Seconds: 253402300800})
		Expect(computeRegistrationReadyAt(ci).IsZero()).To(BeTrue())
	})
})

var _ = Describe("ComputeInstance Agent approval", func() {
	var (
		r        *Reconciler
		co       *v1alpha1.ClusterOrder
		worker   v1alpha1.WorkerStatus
		ci       *privatev1.ComputeInstance
		observed *workerObservation
		agent    *unstructured.Unstructured
		fc       *computeStageClient
	)
	ctx := context.Background()

	BeforeEach(func() {
		now := time.Now().Truncate(time.Second)
		co = &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true}}
		co.Status.Conditions = []metav1.Condition{{Type: string(v1alpha1.ClusterOrderConditionManagementPublicationReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(now)}}
		co.Status.APIDNSRecordsPublishedTime = &metav1.Time{Time: now}
		co.Status.Jobs = []v1alpha1.NetworkJobStatus{{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone, State: v1alpha1.NetworkJobStateSucceeded}}
		co.Annotations = map[string]string{tenantAnnotationKey: "tenant"}
		ci = readyComputeFixture(co, now, true)
		worker = v1alpha1.WorkerStatus{Name: "worker", Kind: v1alpha1.WorkerKindComputeInstance, NodeSet: "vm-workers", Phase: workerPhaseWaitingForAgent,
			Instance: v1alpha1.WorkerInstanceReference{Name: ci.GetMetadata().GetName(), ID: ci.GetId()}}
		agent = workerProofAgent(proofMAC, proofLease)
		agent.SetGroupVersionKind(agentGVK)
		agent.SetName("agent")
		agent.SetNamespace(co.Namespace)
		agent.SetUID("agent-uid")
		agent.SetLabels(map[string]string{clusterOrderLabel: co.Name})
		kube := clientfake.NewClientBuilder().WithObjects(agent).WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*v1alpha1.NetworkAttachmentList); ok {
					return errors.New("VM approval read physical worker attachments")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
		fc = &computeStageClient{instances: []*privatev1.ComputeInstance{proto.Clone(ci).(*privatev1.ComputeInstance)}}
		r = &Reconciler{Client: kube, apiReader: kube, fulfillment: fc, NetworkingProvisioningEnabled: true, recorder: events.NewFakeRecorder(10)}
		observed = indexWorkerComputes(r, ci)
	})

	It("records the Agent before approval and waits for installation", func() {
		agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}
		workers := []v1alpha1.WorkerStatus{worker}
		macs := r.observeWorkerMACs(ctx, workers, observed)
		bound, err := r.matchAndBindAgents(ctx, co, agents, workers, macs, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(bound).To(BeZero())
		Expect(workers[0].Agent).To(Equal(&v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}))
		stored := agent.DeepCopy()
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
		Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeFalse())

		co.Status.Workers = workers
		bound, err = r.matchAndBindAgents(ctx, co, agents, workers, macs, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(bound).To(Equal(1))
		Expect(fc.gets).To(Equal(1))
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
		Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeTrue())
		projected, err := projectAgentWorkerPhases(co, workers, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*stored}})
		Expect(err).NotTo(HaveOccurred())
		Expect(projected[0].Phase).To(Equal(workerPhaseBinding))
		Expect(unstructured.SetNestedSlice(stored.Object, []any{map[string]any{"type": "Installed", "status": conditionStatusTrue}}, "status", "conditions")).To(Succeed())
		projected, err = projectAgentWorkerPhases(co, projected, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*stored}})
		Expect(err).NotTo(HaveOccurred())
		Expect(projected[0].Phase).To(Equal(workerPhaseReady))
	})

	DescribeTable("refreshes VM prerequisites before approval", func(providerNetworking bool, change func(*privatev1.ComputeInstance), wantApproved bool) {
		r.NetworkingProvisioningEnabled = providerNetworking
		ci = readyComputeFixture(co, time.Now(), providerNetworking)
		observed = indexWorkerComputes(r, ci)
		fresh := proto.Clone(ci).(*privatev1.ComputeInstance)
		fc.instances = []*privatev1.ComputeInstance{fresh}
		worker.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}
		cached, err := r.observeWorkerBinding(ctx, worker, agent, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(cached.readyForAgent(agent)).To(BeTrue())
		if change != nil {
			change(fresh)
		}
		err = r.bindAgent(ctx, co, agent, &worker, observed)
		if wantApproved {
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(err).To(MatchError(errAgentLeaseChanged))
		}
		Expect(fc.gets).To(Equal(1))
		stored := agent.DeepCopy()
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
		Expect(unstructuredNestedBool(stored, "spec", "approved")).To(Equal(wantApproved))
	},
		Entry("unchanged tenant network", true, (func(*privatev1.ComputeInstance))(nil), true),
		Entry("unchanged default network", false, (func(*privatev1.ComputeInstance))(nil), true),
		Entry("changed tenant IP", true, func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetInterfaces()[0].SetIpAddress("192.0.2.99")
			ci.GetStatus().GetComputeNetworkAttachmentStatuses()[0].SetIpAddress("192.0.2.99")
		}, false),
		Entry("binding pending with agreeing status addresses", true, func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}, false),
		Entry("changed default MAC", false, func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetInterfaces()[0].SetMacAddress("00:11:22:33:44:55")
		}, false),
		Entry("missing interface", true, func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().SetInterfaces(nil)
		}, false),
		Entry("changed subnet", true, func(ci *privatev1.ComputeInstance) {
			ci.GetStatus().GetComputeNetworkAttachmentStatuses()[0].SetSubnetRef("other-subnet")
		}, false),
		Entry("regressed VM readiness", false, func(ci *privatev1.ComputeInstance) {
			computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		}, false),
	)

	DescribeTable("rejects changed ownership on the final VM read", func(change func(*privatev1.Metadata)) {
		worker.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}
		change(fc.instances[0].GetMetadata())
		Expect(r.bindAgent(ctx, co, agent, &worker, observed)).To(MatchError(ContainSubstring("is not owned by ClusterOrder")))
		stored := agent.DeepCopy()
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
		Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeFalse())
	},
		Entry("name", func(m *privatev1.Metadata) { m.SetName("other") }),
		Entry("tenant", func(m *privatev1.Metadata) { m.SetTenant("other") }),
		Entry("owner", func(m *privatev1.Metadata) { m.SetAnnotations(nil) }),
		Entry("order label", func(m *privatev1.Metadata) { m.SetLabels(nil) }),
	)

	It("keeps the Agent unapproved when the fresh VM read fails", func() {
		worker.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}
		fc.getErr = status.Error(codes.Unavailable, "read failed")
		err := r.bindAgent(ctx, co, agent, &worker, observed)
		Expect(isWorkerReadError(err)).To(BeTrue())
		stored := agent.DeepCopy()
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
		Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeFalse())
	})

	It("rejects a replacement Agent UID on the final read", func() {
		worker.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}
		Expect(r.Delete(ctx, agent)).To(Succeed())
		replacement := agent.DeepCopy()
		replacement.SetResourceVersion("")
		replacement.SetUID("replacement-uid")
		Expect(r.Create(ctx, replacement)).To(Succeed())
		Expect(r.bindAgent(ctx, co, agent, &worker, observed)).To(MatchError(errWorkerObservationChanged))
	})

	It("rejects ambiguous VM Agent matches", func() {
		workers := []v1alpha1.WorkerStatus{worker}
		macs := r.observeWorkerMACs(ctx, workers, observed)
		other := agent.DeepCopy()
		other.SetName("other-agent")
		other.SetUID("other-uid")
		matches := matchUnboundAgents(co, []unstructured.Unstructured{*agent, *other}, workers, macs)
		Expect(matches[worker.Name].state).To(Equal(agentAmbiguous))
	})
})

func bareMetalNetworkConfigFixture(co *v1alpha1.ClusterOrder, agent *unstructured.Unstructured) *unstructured.Unstructured {
	config := &unstructured.Unstructured{}
	config.SetGroupVersionKind(nmStateConfigListGVK.GroupVersion().WithKind("NMStateConfig"))
	config.SetName(co.Name + "-" + agent.GetName() + "-network")
	config.SetNamespace(co.Namespace)
	config.SetLabels(map[string]string{clusterOrderLabel: co.Name})
	config.SetAnnotations(map[string]string{agentUIDAnnotation: string(agent.GetUID())})
	return config
}

var _ = DescribeTable("observes Agent-dependent bare-metal binding prerequisites",
	func(change string, wantReady, wantError bool) {
		ctx := context.Background()
		now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
		r, co, worker, observation := workerNetworkProofFixture(now)
		co.Name, co.Namespace = "caas-order", "osac"
		r.WorkerNetworkConfigGate = change != "disabled"
		agent := workerProofAgent(proofMAC, proofLease)
		agent.SetName("worker-agent")
		agent.SetUID("worker-agent-uid")
		config := bareMetalNetworkConfigFixture(co, agent)
		objects := []client.Object{config}
		switch change {
		case "missing":
			objects = nil
		case "wrong-name":
			config.SetName("other-network")
		case "wrong-namespace":
			config.SetNamespace("other-namespace")
		case "wrong-agent":
			config.SetAnnotations(map[string]string{agentUIDAnnotation: "other-agent-uid"})
		case "missing-agent-uid":
			agent.SetUID("")
		case "deleting":
			deleted := metav1.NewTime(now)
			config.SetDeletionTimestamp(&deleted)
			config.SetFinalizers([]string{"test"})
		}
		scheme := runtime.NewScheme()
		scheme.AddKnownTypeWithName(nmStateConfigListGVK, &unstructured.UnstructuredList{})
		reads := 0
		readFailure := errors.New("network configuration read failed")
		kube := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				reads++
				if change == "read-error" || change == "disabled" {
					return readFailure
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
		r.Client, r.apiReader = kube, kube
		observer := observation.instances[worker.Kind].observer.(*bareMetalWorkerObserver)
		observer.reader = kube
		observer.workerNetworkConfigGate = r.WorkerNetworkConfigGate

		readyAt, err := r.observeWorkerRegistration(ctx, worker, observation)
		Expect(err).NotTo(HaveOccurred())
		Expect(readyAt).To(Equal(now))
		Expect(reads).To(BeZero(), "registration waited for Agent-dependent configuration")
		binding, err := r.observeWorkerBinding(ctx, worker, agent, observation)
		if wantError {
			Expect(err).To(MatchError(readFailure))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(binding.prerequisitesReady).To(Equal(wantReady))
		if change == "disabled" {
			Expect(reads).To(BeZero())
		} else {
			Expect(reads).To(Equal(1))
		}
	},
	Entry("accepts configuration for the matched Agent", "ready", true, false),
	Entry("waits for missing configuration", "missing", false, false),
	Entry("rejects a different configuration name", "wrong-name", false, false),
	Entry("rejects another namespace", "wrong-namespace", false, false),
	Entry("rejects another Agent UID", "wrong-agent", false, false),
	Entry("requires the matched Agent UID", "missing-agent-uid", false, false),
	Entry("rejects terminating configuration", "deleting", false, false),
	Entry("returns configuration read errors", "read-error", false, true),
	Entry("skips the disabled BM requirement", "disabled", true, false),
)

var _ = DescribeTable("rechecks provisioning before Agent approval", func(change string, providerNetworking, wantApproved bool) {
	ctx := context.Background()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)
	co.Name = "caas-order"
	co.Namespace = "osac"
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	r.networkingNamespace = "networking"
	r.NetworkingProvisioningEnabled = providerNetworking
	r.WorkerNetworkConfigGate = change == "configuration"
	agent := workerProofAgent(proofMAC, proofLease)
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("worker-agent")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("worker-agent-uid")
	worker.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}

	co.Annotations = map[string]string{tenantAnnotationKey: "tenant"}
	worker.Instance.Name = "bm-worker"
	cachedBMI := observation.instances[worker.Kind].byID[worker.Instance.ID].(bareMetalInstance).BareMetalInstance
	cachedBMI.SetMetadata(ownedBMIFixture(co, worker.Instance.Name, worker.Instance.ID).GetMetadata())
	if !providerNetworking {
		cachedBMI.GetStatus().SetConditions(append(cachedBMI.GetStatus().GetConditions(),
			privatev1.BareMetalInstanceCondition_builder{
				Type:               privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
				Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				LastTransitionTime: timestamppb.New(now),
			}.Build()))
	}
	bmi := proto.Clone(cachedBMI).(*privatev1.BareMetalInstance)
	attachment := observation.instances[worker.Kind].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[worker.Instance.ID][0].DeepCopy()
	attachment.Name = "worker-attachment"
	attachment.Namespace = r.networkingNamespace
	switch change {
	case "lease":
		bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress("192.0.2.99")
	case "attachment":
		attachment.Status.Conditions[0].Status = metav1.ConditionFalse
	case "instance":
		bmi.GetStatus().GetConditions()[0].SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
	}
	scheme := runtime.NewScheme()
	Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	scheme.AddKnownTypeWithName(nmStateConfigListGVK, &unstructured.UnstructuredList{})
	config := bareMetalNetworkConfigFixture(co, agent)
	objects := []client.Object{agent, config}
	if providerNetworking {
		objects = append(objects, attachment)
	}
	attachmentReads, configReads := 0, 0
	kube := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1alpha1.NetworkAttachmentList); ok {
				attachmentReads++
			}
			if list.GetObjectKind().GroupVersionKind() == nmStateConfigListGVK {
				configReads++
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	r.Client, r.apiReader = kube, kube
	fc := &bmiObservationClient{nodeSetClient: &nodeSetClient{bmis: []*privatev1.BareMetalInstance{bmi}}}
	r.fulfillment = fc
	observer := observation.instances[worker.Kind].observer.(*bareMetalWorkerObserver)
	observer.reader = kube
	observer.workerNetworkConfigGate = r.WorkerNetworkConfigGate
	observer.networkingEnabled = providerNetworking

	cached, err := r.observeWorkerBinding(ctx, worker, agent, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(cached.readyForAgent(agent)).To(BeTrue())
	Expect(fc.gets).To(BeZero())
	if change == "configuration" {
		Expect(kube.Get(ctx, client.ObjectKeyFromObject(config), config)).To(Succeed())
		config.SetGroupVersionKind(nmStateConfigListGVK.GroupVersion().WithKind("NMStateConfig"))
		config.SetAnnotations(map[string]string{agentUIDAnnotation: "replacement-agent-uid"})
		Expect(kube.Update(ctx, config)).To(Succeed())
	}
	err = r.bindAgent(ctx, co, agent, &worker, observation)
	if wantApproved {
		Expect(err).NotTo(HaveOccurred())
	} else {
		Expect(err).To(MatchError(errAgentLeaseChanged))
	}
	Expect(fc.gets).To(Equal(1), "approval reused the cached instance")
	if providerNetworking {
		Expect(attachmentReads).To(Equal(1))
	} else {
		Expect(attachmentReads).To(BeZero())
	}
	if change == "configuration" {
		Expect(configReads).To(Equal(2), "approval reused the Agent-dependent configuration")
	}
	stored := &unstructured.Unstructured{}
	stored.SetGroupVersionKind(agentGVK)
	Expect(kube.Get(ctx, client.ObjectKeyFromObject(agent), stored)).To(Succeed())
	Expect(unstructuredNestedBool(stored, "spec", "approved")).To(Equal(wantApproved))
},
	Entry("approves unchanged provisioning", "unchanged", true, true),
	Entry("rejects a changed lease", "lease", true, false),
	Entry("rejects an unready attachment", "attachment", true, false),
	Entry("rejects an unready instance", "instance", true, false),
	Entry("rejects changed Agent-dependent configuration", "configuration", true, false),
	Entry("approves with provider networking disabled", "unchanged", false, true),
	Entry("rejects an unready instance with provider networking disabled", "instance", false, false),
	Entry("rejects changed configuration with provider networking disabled", "configuration", false, false),
)

var _ = It("requires successful API DNS publication evidence before binding", func() {
	published := metav1.NewTime(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	co := &v1alpha1.ClusterOrder{}
	co.Status.APIDNSRecordsPublishedTime = &published
	Expect(workerAPIRecordsPublished(co)).To(BeFalse(),
		"API DNS timestamp without a successful publication job authorized binding")
	co.Status.Jobs = []v1alpha1.NetworkJobStatus{{
		Task:    "publish_public_dns_api",
		Manager: v1alpha1.NetworkJobManagerNone,
		State:   v1alpha1.NetworkJobStateFailed,
	}}
	Expect(workerAPIRecordsPublished(co)).To(BeFalse(), "failed API DNS publication job authorized binding")
	co.Status.Jobs[0].State = v1alpha1.NetworkJobStateSucceeded
	Expect(workerAPIRecordsPublished(co)).To(BeTrue(),
		"successful API DNS publication with timestamp did not authorize binding")
})

var _ = It("persists CaaS Agent identity before approval", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)
	co.Name = "caas-order"
	co.Namespace = "osac"
	co.UID = "caas-order-uid"
	co.Labels = map[string]string{clusterOrderIDLabel: "cluster-id"}
	co.Annotations = map[string]string{tenantAnnotationKey: "tenant-a"}
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	co.Spec.ReleaseImage = "registry.example.test/ocp/release:4.22.0"
	worker.AttemptCount = 1
	agent := workerProofAgent(proofMAC, proofLease)
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("worker-agent")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("worker-agent-uid")
	agent.SetLabels(map[string]string{clusterOrderLabel: co.Name})
	kube := clientfake.NewClientBuilder().WithObjects(agent).Build()
	r.Client = kube
	r.apiReader = kube
	r.recorder = events.NewFakeRecorder(10)
	agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}
	observation.agents = agents
	workers := []v1alpha1.WorkerStatus{worker}

	bound, err := r.matchAndBindAgents(context.Background(), co, agents, workers, map[string][]string{worker.Name: {proofMAC}}, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(0))
	Expect(workers[0].Agent).To(BeNil(), "binding occurred without ManagementPublicationReady")
	co.Status.Conditions = []metav1.Condition{{
		Type:               string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		Status:             metav1.ConditionTrue,
		LastTransitionTime: metav1.NewTime(now),
	}}
	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, map[string][]string{worker.Name: {proofMAC}}, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(0))
	Expect(workers[0].Agent).To(BeNil(), "binding occurred without API DNS publication")
	apiTime := metav1.NewTime(now)
	co.Status.APIDNSRecordsPublishedTime = &apiTime
	co.Status.Jobs = []v1alpha1.NetworkJobStatus{{
		Task:    "publish_public_dns_api",
		Manager: v1alpha1.NetworkJobManagerNone,
		State:   v1alpha1.NetworkJobStateSucceeded,
	}}
	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, map[string][]string{worker.Name: {proofMAC}}, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(0))
	Expect(workers[0].Agent).NotTo(BeNil())
	Expect(workers[0].Agent.Name).To(Equal(agent.GetName()))
	Expect(workers[0].Agent.UID).To(Equal(string(agent.GetUID())))
	stored := &unstructured.Unstructured{}
	stored.SetGroupVersionKind(agentGVK)
	Expect(kube.Get(context.Background(), client.ObjectKeyFromObject(agent), stored)).To(Succeed())
	Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeFalse(),
		"Agent was approved before its identity was persisted")

	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, map[string][]string{worker.Name: {proofMAC}}, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(1))
	Expect(workers[0].Phase).To(Equal(workerPhaseBinding))
	Expect(kube.Get(context.Background(), client.ObjectKeyFromObject(agent), stored)).To(Succeed())
	Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeTrue(),
		"Agent was not approved after the persisted identity was observed")
})

// A candidate Agent whose authoritative read fails must not stop later workers
// from recording their Agent identity in the same pass.
var _ = It("keeps recording other workers when an Agent read fails", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	const (
		bmiB   = "bmi-proof-1"
		macB   = "aa:bb:cc:dd:ee:01"
		leaseB = "192.0.2.45"
	)
	r, co, workerA, observation := workerNetworkProofFixture(now)
	co.Name = "caas-order"
	co.Namespace = "osac"
	co.UID = "caas-order-uid"
	co.Labels = map[string]string{clusterOrderIDLabel: "cluster-id"}
	co.Annotations = map[string]string{tenantAnnotationKey: "tenant-a"}
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	co.Status.Conditions = []metav1.Condition{{
		Type:   string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(now),
	}}
	published := metav1.NewTime(now)
	co.Status.APIDNSRecordsPublishedTime = &published
	co.Status.Jobs = []v1alpha1.NetworkJobStatus{{
		Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
		State: v1alpha1.NetworkJobStateSucceeded,
	}}
	workerA.Name = "worker-a"
	workerA.Instance.Name = "worker-a"
	workerB := workerA
	workerB.Name = "worker-b"
	workerB.Instance.Name = "worker-b"
	workerB.Instance.ID = bmiB

	bmi := proto.Clone(observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[proofBMIID].(bareMetalInstance).BareMetalInstance).(*privatev1.BareMetalInstance)
	bmi.SetId(bmiB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress(leaseB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(macB)
	attachment := observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[proofBMIID][0].DeepCopy()
	attachment.Spec.Target.ID = bmiB
	attachment.Spec.Interface.MACAddress = macB
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[bmiB] = bareMetalInstance{bmi}
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[bmiB] = []*v1alpha1.NetworkAttachment{attachment}

	deadline := metav1.NewTime(time.Now().Add(time.Hour))
	workerA.RegistrationDeadline = &deadline
	workerB.RegistrationDeadline = &deadline

	agentA := workerProofAgent(proofMAC, proofLease)
	agentA.SetGroupVersionKind(agentGVK)
	agentA.SetName("agent-a")
	agentA.SetNamespace(co.Namespace)
	agentA.SetUID("agent-a-uid")
	agentA.SetLabels(map[string]string{clusterOrderLabel: co.Name})
	agentB := workerProofAgent(macB, leaseB)
	agentB.SetGroupVersionKind(agentGVK)
	agentB.SetName("agent-b")
	agentB.SetNamespace(co.Namespace)
	agentB.SetUID("agent-b-uid")
	agentB.SetLabels(map[string]string{clusterOrderLabel: co.Name})
	observation.agents = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agentA, *agentB}}

	kube := clientfake.NewClientBuilder().WithObjects(agentA, agentB).Build()
	r.Client = &agentGetFailClient{Client: kube, failName: "agent-a"}
	r.apiReader = r.Client
	r.recorder = events.NewFakeRecorder(10)

	got, res, err := r.reconcileObservedAgents(context.Background(),
		co, []v1alpha1.WorkerStatus{workerA, workerB}, observation)
	Expect(err).NotTo(HaveOccurred(), "one Agent read failure stopped the other worker")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[0].Agent).To(BeNil())
	Expect(got[1].Agent).NotTo(BeNil(), "the healthy worker did not record its Agent identity")
})

type agentGetFailClient struct {
	client.Client
	failName string
}

func (c *agentGetFailClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object,
	opts ...client.GetOption,
) error {
	if _, ok := obj.(*unstructured.Unstructured); ok && key.Name == c.failName {
		return apierrors.NewInternalError(errors.New("injected Agent read failure"))
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func unstructuredNestedBool(object *unstructured.Unstructured, fields ...string) bool {
	GinkgoHelper()
	value, found, err := unstructured.NestedBool(object.Object, fields...)
	Expect(err).NotTo(HaveOccurred(), "reading %v from Agent", fields)
	return found && value
}

func workerProofAgent(mac, ip string) *unstructured.Unstructured {
	agent := &unstructured.Unstructured{Object: map[string]any{}}
	_ = unstructured.SetNestedSlice(agent.Object, []any{
		map[string]any{"macAddress": mac, "ipV4Addresses": []any{ip + "/24"}},
	}, "status", "inventory", "interfaces")
	return agent
}

// The order may reference the subnet by name while the BMI, the lease status
// and the NetworkAttachment carry the canonical id.
var _ = It("binds a worker whose order references the subnet by name", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)
	co.Spec.NetworkAttachment.SubnetRef = "subnet-proof-name"
	proof, err := r.observeWorkerBinding(context.Background(), worker, workerProofAgent(proofMAC, proofLease), observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(proof.prerequisitesReady).To(BeTrue(), "a name-based subnet reference blocked binding")
	Expect(proof.lease).NotTo(BeNil())
	Expect(proof.lease.macAddress).To(Equal(proofMAC))
	Expect(proof.lease.ipAddress).To(Equal(proofLease))
})

// A proof read failure for one worker must not stop a healthy worker from
// binding its unambiguous Agent; the failure is surfaced only once no further
// progress can be recorded.
var _ = It("binds a healthy worker while another worker's network proof read fails", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	const (
		bmiA   = "bmi-proof-2"
		bmiB   = "bmi-proof-1"
		macB   = "aa:bb:cc:dd:ee:01"
		leaseB = "192.0.2.45"
	)
	r, co, workerA, observation := workerNetworkProofFixture(now)
	co.Name = "caas-order"
	co.Namespace = "osac"
	co.UID = "caas-order-uid"
	co.Labels = map[string]string{clusterOrderIDLabel: "cluster-id"}
	co.Annotations = map[string]string{tenantAnnotationKey: "tenant-a"}
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	co.Status.Conditions = []metav1.Condition{{
		Type:   string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(now),
	}}
	published := metav1.NewTime(now)
	co.Status.APIDNSRecordsPublishedTime = &published
	co.Status.Jobs = []v1alpha1.NetworkJobStatus{{
		Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
		State: v1alpha1.NetworkJobStateSucceeded,
	}}
	workerA.Name = "worker-a"
	workerA.Instance.Name = "worker-a"
	workerA.Instance.ID = bmiA
	workerB := workerA
	workerB.Name = "worker-b"
	workerB.Instance.Name = "worker-b"
	workerB.Instance.ID = bmiB

	bmi := proto.Clone(observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[proofBMIID].(bareMetalInstance).BareMetalInstance).(*privatev1.BareMetalInstance)
	bmi.SetId(bmiB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress(leaseB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(macB)
	attachment := observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[proofBMIID][0].DeepCopy()
	attachment.Spec.Target.ID = bmiB
	attachment.Spec.Interface.MACAddress = macB
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].byID[bmiB] = bareMetalInstance{bmi}
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID[bmiB] = []*v1alpha1.NetworkAttachment{attachment}
	proofFailure := status.Error(codes.Unavailable, "proof read failed")
	observation.instances[v1alpha1.WorkerKindBareMetalInstance].gets[bmiA] = instanceGetResult{err: proofFailure}

	deadline := metav1.NewTime(time.Now().Add(time.Hour))
	workerA.RegistrationDeadline = &deadline
	workerB.RegistrationDeadline = &deadline

	agent := workerProofAgent(macB, leaseB)
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("agent-b")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("agent-b-uid")
	agent.SetLabels(map[string]string{clusterOrderLabel: co.Name})
	observation.agents = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}

	kube := clientfake.NewClientBuilder().WithObjects(agent).Build()
	r.Client = kube
	r.apiReader = kube
	r.recorder = events.NewFakeRecorder(10)

	workers := []v1alpha1.WorkerStatus{workerA, workerB}
	got, res, err := r.reconcileObservedAgents(context.Background(), co, workers, observation)
	Expect(err).NotTo(HaveOccurred(), "the failed proof read blocked the healthy worker")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[1].Agent).NotTo(BeNil(), "the healthy worker did not record its Agent identity")

	got, res, err = r.reconcileObservedAgents(context.Background(), co, got, observation)
	Expect(err).NotTo(HaveOccurred(), "the retry dropped the persisted Agent identity")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[1].Phase).To(Equal(workerPhaseBinding), "the healthy worker was not bound")
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent))

	got, res, err = r.reconcileObservedAgents(context.Background(), co, got, observation)
	Expect(err).To(MatchError(proofFailure), "the failed proof read was not surfaced for retry")
	Expect(res).To(Equal(ctrl.Result{}))
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "the errored worker lost its retry eligibility")
})
