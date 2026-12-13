// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/registryprobe"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type probeResolverFunc func(context.Context, *v1alpha1.ClusterOrder) (registryprobe.GuestAPI, error)

func (f probeResolverFunc) Resolve(
	ctx context.Context, order *v1alpha1.ClusterOrder,
) (registryprobe.GuestAPI, error) {
	return f(ctx, order)
}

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
	observation := indexWorkerBMIs([]*privatev1.BareMetalInstance{privateBMI})
	observation.networkAttachments[proofBMIID] = attachment
	co := &v1alpha1.ClusterOrder{
		Spec: v1alpha1.ClusterOrderSpec{
			NetworkAttachment: &v1alpha1.ClusterNetworkAttachment{SubnetRef: proofSubnetID},
		},
	}
	worker := v1alpha1.WorkerStatus{
		Name:              "worker-0",
		Kind:              workerKindBMI,
		Phase:             workerPhaseWaitingForAgent,
		BareMetalInstance: v1alpha1.BareMetalInstanceReference{ID: proofBMIID},
	}
	return &Reconciler{NetworkingProvisioningEnabled: true}, co, worker, observation
}

var _ = It("requires handoff and an accepted lease before worker binding", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)

	proof, ready, err := r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bmiReady).To(BeTrue())
	Expect(proof.bindingReady).To(BeTrue())
	Expect(proof.mac).To(Equal(proofMAC))
	Expect(proof.leaseAddress).To(Equal(proofLease))
	Expect(agentMatchesWorkerLease(workerProofAgent(proofMAC, proofLease), proof.mac, proof.leaseAddress)).To(BeTrue(),
		"Agent inventory with the accepted selected-port lease did not match")
	Expect(agentMatchesWorkerLease(workerProofAgent("00:11:22:33:44:55", proofLease), proof.mac, proof.leaseAddress)).To(BeFalse(),
		"Agent inventory on a different interface MAC matched the worker lease")

	bmi := observation.byID[proofBMIID]
	bmi.GetStatus().ClearNetworkHandoffCompleteAt()
	_, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeFalse(), "missing handoff completion proof remained available")

	bmi.GetStatus().SetNetworkHandoffCompleteAt(timestamppb.New(now))
	bmi.GetStatus().SetConditions([]*privatev1.BareMetalInstanceCondition{
		privatev1.BareMetalInstanceCondition_builder{
			Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		}.Build(),
	})
	proof, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bmiReady).To(BeFalse(), "non-Ready BMI unexpectedly became bindable")
	bmi.GetStatus().SetConditions([]*privatev1.BareMetalInstanceCondition{
		privatev1.BareMetalInstanceCondition_builder{
			Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build(),
	})
	bmi.GetStatus().ClearIpDiscoveryCompleteAt()
	proof, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bindingReady).To(BeFalse(), "unaccepted lease unexpectedly became bindable")
	bmi.GetStatus().SetIpDiscoveryCompleteAt(timestamppb.New(now))
	attachment := observation.networkAttachments[proofBMIID]
	attachment.Status.Conditions[0].Status = metav1.ConditionFalse
	proof, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bindingReady).To(BeFalse(), "unready NetworkAttachment unexpectedly became bindable")
	attachment.Status.Conditions[0].Status = metav1.ConditionTrue
	attachment.Generation = 1
	attachment.Status.Conditions[0].ObservedGeneration = 0
	proof, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bindingReady).To(BeFalse(), "stale zero ObservedGeneration unexpectedly became bindable")
	attachment.Status.Conditions[0].ObservedGeneration = attachment.Generation
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress("00:11:22:33:44:55")
	proof, ready, err = r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bindingReady).To(BeFalse(), "mismatched accepted lease MAC unexpectedly became bindable")
})

var _ = It("uses the latest publication evidence for the registration deadline", func() {
	networkReady := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	managementReady := networkReady.Add(5 * time.Minute)
	apiPublished := networkReady.Add(10 * time.Minute)
	worker := v1alpha1.WorkerStatus{}
	evidence := workerNetworkProof{networkReadyAt: networkReady, provisionReady: networkReady}
	deadline := registrationDeadline(worker, evidence, managementReady, &apiPublished, true)
	want := metav1.NewTime(apiPublished.Add(agentRegistrationTimeout))
	Expect(deadline).NotTo(BeNil())
	Expect(deadline.Equal(&want)).To(BeTrue())

	// The provider-networking-disabled path uses provision completion and
	// management publication; it does not require API DNS publication.
	disabledDeadline := registrationDeadline(worker, evidence, managementReady, nil, false)
	disabledWant := metav1.NewTime(managementReady.Add(agentRegistrationTimeout))
	Expect(disabledDeadline).NotTo(BeNil())
	Expect(disabledDeadline.Equal(&disabledWant)).To(BeTrue())
})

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
	worker.RegistryProbePrepared = true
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
	r.macResolver = func(context.Context, string) []string { return []string{proofMAC} }
	probeNames, err := registryprobe.NamesFor(co, worker.Name, worker.AttemptCount)
	Expect(err).NotTo(HaveOccurred())
	probeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: probeNames.ConfigMapName(), Namespace: probeNames.Namespace(),
			Labels: map[string]string{clusterOrderIDLabel: co.Labels[clusterOrderIDLabel]},
			Annotations: map[string]string{
				tenantAnnotationKey: tenantOf(co), ownerReferenceAnnotation: "ClusterOrder/" + co.Name,
			},
		},
		Data: map[string]string{
			registryprobe.RequestKey: registryprobe.RequestValue,
			registryprobe.StatusKey:  "ready",
			registryprobe.ImageKey:   co.Spec.ReleaseImage,
			registryprobe.ReasonKey:  "ImagePulled",
		},
	})
	r.registryProbeGuestResolver = probeResolverFunc(func(context.Context, *v1alpha1.ClusterOrder) (registryprobe.GuestAPI, error) {
		return registryprobe.GuestAPI{Client: probeClient, APIURL: co.Status.APIURL, CAData: []byte("test-ca")}, nil
	})
	agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}
	observation.agents = agents
	workers := []v1alpha1.WorkerStatus{worker}

	bound, err := r.matchAndBindAgents(context.Background(), co, agents, workers, r.macResolver, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(0))
	Expect(workers[0].Agent).To(BeNil(), "binding occurred without ManagementPublicationReady")
	co.Status.Conditions = []metav1.Condition{{
		Type:               string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		Status:             metav1.ConditionTrue,
		LastTransitionTime: metav1.NewTime(now),
	}}
	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, r.macResolver, observation)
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
	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, r.macResolver, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(0))
	Expect(registryprobe.ConditionReady(&workers[0], co.Spec.ReleaseImage)).To(BeTrue())
	Expect(workers[0].Agent).To(BeNil(), "worker Agent identity persisted before the registry result")

	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, r.macResolver, observation)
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

	bound, err = r.matchAndBindAgents(context.Background(), co, agents, workers, r.macResolver, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(bound).To(Equal(1))
	Expect(workers[0].Phase).To(Equal(workerPhaseBinding))
	Expect(kube.Get(context.Background(), client.ObjectKeyFromObject(agent), stored)).To(Succeed())
	Expect(unstructuredNestedBool(stored, "spec", "approved")).To(BeTrue(),
		"Agent was not approved after the persisted identity was observed")
})

// One worker's registry probe read failure must not starve another worker's
// binding: the first error is still surfaced once progress is persisted.
var _ = It("keeps binding other workers after a worker-specific probe error", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	image := "registry.example.test/ocp/release:4.22.0"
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
	co.Spec.ReleaseImage = image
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
	workerA.BareMetalInstance.Name = "worker-a"
	workerA.AttemptCount = 1
	workerA.RegistryProbePrepared = true
	workerA.RegistryProbeImage = image
	workerB := workerA
	workerB.Name = "worker-b"
	workerB.BareMetalInstance.Name = "worker-b"
	workerB.BareMetalInstance.ID = bmiB

	bmi := proto.Clone(observation.byID[proofBMIID]).(*privatev1.BareMetalInstance)
	bmi.SetId(bmiB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress(leaseB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(macB)
	attachment := observation.networkAttachments[proofBMIID].DeepCopy()
	attachment.Spec.Target.ID = bmiB
	attachment.Spec.Interface.MACAddress = macB
	observation.byID[bmiB] = bmi
	observation.networkAttachments[bmiB] = attachment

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
	r.Client = kube
	r.apiReader = kube
	r.recorder = events.NewFakeRecorder(10)
	r.macResolver = func(_ context.Context, id string) []string {
		if id == bmiB {
			return []string{macB}
		}
		return []string{proofMAC}
	}

	probeNames, err := registryprobe.NamesFor(co, workerB.Name, workerB.AttemptCount)
	Expect(err).NotTo(HaveOccurred())
	probeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: probeNames.ConfigMapName(), Namespace: probeNames.Namespace(),
			Labels: map[string]string{clusterOrderIDLabel: co.Labels[clusterOrderIDLabel]},
			Annotations: map[string]string{
				tenantAnnotationKey: tenantOf(co), ownerReferenceAnnotation: "ClusterOrder/" + co.Name,
			},
		},
		Data: map[string]string{
			registryprobe.RequestKey: registryprobe.RequestValue,
			registryprobe.StatusKey:  "ready",
			registryprobe.ImageKey:   image,
			registryprobe.ReasonKey:  "ImagePulled",
		},
	})
	r.registryProbeGuestResolver = probeResolverFunc(func(context.Context, *v1alpha1.ClusterOrder) (registryprobe.GuestAPI, error) {
		return registryprobe.GuestAPI{Client: probeClient, APIURL: co.Status.APIURL, CAData: []byte("test-ca")}, nil
	})

	workers := []v1alpha1.WorkerStatus{workerA, workerB}
	got, res, err := r.reconcileObservedAgents(context.Background(), co, workers, observation)
	Expect(err).NotTo(HaveOccurred(), "one worker's probe error stopped the other worker")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	Expect(got[1].RegistryAccessReady).NotTo(BeNil(), "the healthy worker's probe result was not persisted")

	got, res, err = r.reconcileObservedAgents(context.Background(), co, got, observation)
	Expect(err).NotTo(HaveOccurred(), "the retry dropped the persisted probe result")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[1].Agent).NotTo(BeNil(), "the healthy worker did not record its Agent identity")

	got, res, err = r.reconcileObservedAgents(context.Background(), co, got, observation)
	Expect(err).NotTo(HaveOccurred(), "the retry dropped the persisted Agent identity")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "the errored worker lost its retry eligibility")
	Expect(got[1].Phase).To(Equal(workerPhaseBinding), "the healthy worker was not bound")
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
	workerA.BareMetalInstance.Name = "worker-a"
	workerB := workerA
	workerB.Name = "worker-b"
	workerB.BareMetalInstance.Name = "worker-b"
	workerB.BareMetalInstance.ID = bmiB

	bmi := proto.Clone(observation.byID[proofBMIID]).(*privatev1.BareMetalInstance)
	bmi.SetId(bmiB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress(leaseB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(macB)
	attachment := observation.networkAttachments[proofBMIID].DeepCopy()
	attachment.Spec.Target.ID = bmiB
	attachment.Spec.Interface.MACAddress = macB
	observation.byID[bmiB] = bmi
	observation.networkAttachments[bmiB] = attachment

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
	r.macResolver = func(_ context.Context, id string) []string {
		if id == bmiB {
			return []string{macB}
		}
		return []string{proofMAC}
	}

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
	agent := &unstructured.Unstructured{Object: map[string]interface{}{}}
	_ = unstructured.SetNestedSlice(agent.Object, []interface{}{
		map[string]interface{}{"macAddress": mac, "ipV4Addresses": []interface{}{ip + "/24"}},
	}, "status", "inventory", "interfaces")
	return agent
}

// The order may reference the subnet by name while the BMI, the lease status
// and the NetworkAttachment carry the canonical id.
var _ = It("binds a worker whose order references the subnet by name", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)
	co.Spec.NetworkAttachment.SubnetRef = "subnet-proof-name"
	proof, ready, err := r.workerNetworkProof(context.Background(), co, worker, observation)
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(BeTrue())
	Expect(proof.bindingReady).To(BeTrue(), "a name-based subnet reference blocked binding")
	Expect(proof.mac).To(Equal(proofMAC))
	Expect(proof.leaseAddress).To(Equal(proofLease))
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
	workerA.BareMetalInstance.Name = "worker-a"
	workerA.BareMetalInstance.ID = bmiA
	workerB := workerA
	workerB.Name = "worker-b"
	workerB.BareMetalInstance.Name = "worker-b"
	workerB.BareMetalInstance.ID = bmiB

	bmi := proto.Clone(observation.byID[proofBMIID]).(*privatev1.BareMetalInstance)
	bmi.SetId(bmiB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetIpAddress(leaseB)
	bmi.GetStatus().GetNetworkAttachmentStatuses()[0].SetMacAddress(macB)
	attachment := observation.networkAttachments[proofBMIID].DeepCopy()
	attachment.Spec.Target.ID = bmiB
	attachment.Spec.Interface.MACAddress = macB
	observation.byID[bmiB] = bmi
	observation.networkAttachments[bmiB] = attachment
	proofFailure := status.Error(codes.Unavailable, "proof read failed")
	observation.gets[bmiA] = bmiGetResult{err: proofFailure}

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
	r.macResolver = func(_ context.Context, id string) []string {
		if id == bmiB {
			return []string{macB}
		}
		return []string{proofMAC}
	}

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
