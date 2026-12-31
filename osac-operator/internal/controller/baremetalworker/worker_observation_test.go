// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func indexWorkerBMIs(r *Reconciler, co *v1alpha1.ClusterOrder, bmis []*privatev1.BareMetalInstance) *workerObservation {
	GinkgoHelper()
	instances := make([]workerInstance, 0, len(bmis))
	for _, bmi := range bmis {
		instances = append(instances, bareMetalInstance{bmi})
	}
	adapter, err := r.instanceAdapterFor(v1alpha1.WorkerKindBareMetalInstance)
	Expect(err).NotTo(HaveOccurred())
	indexed := indexWorkerInstances(adapter, instances)
	indexed.observer, err = adapter.NewObserver(context.Background(), co)
	Expect(err).NotTo(HaveOccurred())
	return &workerObservation{instances: map[v1alpha1.WorkerKind]*instanceObservation{
		v1alpha1.WorkerKindBareMetalInstance: indexed,
	}}
}

func indexWorkerComputes(r *Reconciler, computes ...*privatev1.ComputeInstance) *workerObservation {
	GinkgoHelper()
	instances := make([]workerInstance, 0, len(computes))
	for _, ci := range computes {
		instances = append(instances, computeInstance{ci})
	}
	adapter := computeWorkerAdapter{fulfillment: r.fulfillment, networkingEnabled: r.NetworkingProvisioningEnabled}
	indexed := indexWorkerInstances(adapter, instances)
	var err error
	indexed.observer, err = adapter.NewObserver(context.Background(), nil)
	Expect(err).NotTo(HaveOccurred())
	return &workerObservation{instances: map[v1alpha1.WorkerKind]*instanceObservation{
		v1alpha1.WorkerKindComputeInstance: indexed,
	}}
}

// R05-U1: one logical BMI List and one Agent observation stage per invocation;
// a recorded ID that the List already returned needs no BMI Get.
var _ = It("observes listed workers with one BMI List and no fallback Get", func() {
	r, fc, co := workerReadHarness()
	bmi := ownedBMIFixture(co, "recorded-bmi", "recorded-id")
	fc.listed = []*privatev1.BareMetalInstance{bmi}
	fc.bmis = []*privatev1.BareMetalInstance{bmi}
	agent := agentPhaseFixture("", false)
	agent.SetNamespace(co.Namespace)
	agent.SetLabels(map[string]string{infraEnvAgentLabel: co.Name + infraEnvNameSuffix})
	Expect(r.Create(context.Background(), agent)).To(Succeed())

	observed, res, err := r.observeWorkerResources(context.Background(), co)
	Expect(err).NotTo(HaveOccurred(), "observation: result=%+v err=%v", res, err)
	Expect(res.IsZero()).To(BeTrue(), "observation: result=%+v err=%v", res, err)
	Expect(observed.agents).NotTo(BeNil(), "Agent observation stage missed the Agent: %+v", observed.agents)
	Expect(observed.agents.Items).To(HaveLen(1), "Agent observation stage missed the Agent: %+v", observed.agents)
	if _, err := r.observeExistingWorkers(context.Background(), co, "tenant", observed); err != nil {
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(fc.lists).To(Equal(1), "observation budget: lists=%d gets=%d, want 1/0", fc.lists, fc.gets)
	Expect(fc.gets).To(Equal(0), "observation budget: lists=%d gets=%d, want 1/0", fc.lists, fc.gets)
})

// R05-U2: a recorded ID omitted from the List is resolved by at most one
// fallback Get per invocation, for success, NotFound and error alike. Fresh
// destructive checks (cleanupWorker) remain explicit exceptions.
var _ = Describe("Invocation-local fallback Get caching", func() {
	for _, tt := range []struct {
		name string
		err  error
		bmis []*privatev1.BareMetalInstance
	}{
		{name: "success", bmis: nil},
		{name: "notfound", err: status.Error(codes.NotFound, "gone")},
		{name: "error", err: status.Error(codes.Internal, "unknown")},
	} {
		It(tt.name, func() {
			r, fc, co := bmiStageHarness(workerPhaseWaitingForAgent, "recorded-id")
			if tt.name == "success" {
				tt.bmis = []*privatev1.BareMetalInstance{ownedBMIFixture(co, "recorded-bmi", "recorded-id")}
			}
			fc.bmis = tt.bmis
			fc.getErr = tt.err
			observed := indexWorkerBMIs(r, co, nil)
			observed.agents = &unstructured.UnstructuredList{}
			_, _ = r.observeExistingWorkers(context.Background(), co, "tenant", observed)
			// A later stage reusing the same invocation snapshot must not pay for
			// the same fallback Get again.
			for range 3 {
				_ = r.observeWorkerMACs(context.Background(), co.Status.Workers, observed)
			}
			Expect(fc.gets).To(Equal(1), "fallback Gets=%d, want 1", fc.gets)
		})
	}

	It("continues MAC discovery after an instance read fails", func() {
		ctx := context.Background()
		r, fc, co := bmiStageHarness(workerPhaseWaitingForAgent, "recorded-id")
		fc.getErr = status.Error(codes.Internal, "read failed")
		healthy := ownedBMIFixture(co, "healthy", "healthy-id")
		healthy.SetStatus(privatev1.BareMetalInstanceStatus_builder{Hardware: privatev1.BareMetalHardware_builder{
			Nics: []*privatev1.BareMetalNICStatus{privatev1.BareMetalNICStatus_builder{Mac: proofMAC}.Build()},
		}.Build()}.Build())
		workers := append([]v1alpha1.WorkerStatus(nil), co.Status.Workers...)
		workers = append(workers, newWorkerStatus("standard", "standard", "healthy", "healthy-id", workerPhaseWaitingForAgent))
		observed := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{healthy})

		for range 2 {
			macs := r.observeWorkerMACs(ctx, workers, observed)
			Expect(macs[workers[0].Name]).To(BeEmpty())
			Expect(macs[workers[1].Name]).To(Equal([]string{proofMAC}))
		}
		Expect(fc.gets).To(Equal(1))
	})
})

var _ = It("shares one fallback ComputeInstance Get across worker observations", func() {
	ctx := context.Background()
	r, fc, co, _ := computeStageHarness()
	r.NetworkingProvisioningEnabled = true
	now := time.Now()
	ci := readyComputeFixture(co, now, true)
	fc.instances = []*privatev1.ComputeInstance{ci}
	observed := indexWorkerComputes(r)
	workers := []v1alpha1.WorkerStatus{{
		Name: "worker", Kind: v1alpha1.WorkerKindComputeInstance, Phase: workerPhaseWaitingForAgent,
		Instance: v1alpha1.WorkerInstanceReference{ID: ci.GetId()},
	}}
	agent := workerProofAgent(proofMAC, proofLease)

	for range 3 {
		Expect(r.observeWorkerMACs(ctx, workers, observed)[workers[0].Name]).To(Equal([]string{proofMAC}))
		Expect(r.observeWorkerRegistration(ctx, workers[0], observed)).To(BeTemporally("==", now))
		binding, err := r.observeWorkerBinding(ctx, workers[0], agent, observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(binding.readyForAgent(agent)).To(BeTrue())
		Expect(observeProvisioningFailures(ctx, workers, observed, now)).To(Succeed())
		Expect(workers[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	}
	Expect(fc.gets).To(Equal(1))
})

// Initial discovery must consider every fabric attachment of a worker, not only
// the attachment the List returned last.
var _ = It("resolves every attachment MAC for initial Agent discovery", func() {
	observed := &bareMetalWorkerObserver{
		networkingEnabled: true,
		attachmentsByInstanceID: map[string][]*v1alpha1.NetworkAttachment{
			"bmi-1": {
				{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "aa:bb:cc:dd:ee:01"}}},
				{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "aa:bb:cc:dd:ee:02"}}},
			},
		},
	}
	bmi := bareMetalInstance{privatev1.BareMetalInstance_builder{Id: "bmi-1"}.Build()}
	facts := observed.Facts(bmi)
	Expect(facts.discoveryMACs).To(Equal([]string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}))
})

// R05-U3: a mutation ends the invocation. A successful BMI Create is not written
// back into the observation, and no synthetic NotFound repairs a Delete.
var _ = It("discards the observation snapshot after a mutation", func() {
	r, fc, co := nodeSetHarness("r05-mutation", nodeRequest("standard", 1))
	if _, err := r.reserveWorkerSlots(context.Background(), co); err != nil {
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(r.apiReader.Get(context.Background(), client.ObjectKeyFromObject(co), co)).To(Succeed())
	observed := indexWorkerBMIs(r, co, nil)
	_, res, err := r.reconcileDueWorkerCapacity(context.Background(), co,
		authoritativeTestCluster(context.Background(), r, co), workerCreationInputs{}, observed)
	Expect(err).NotTo(HaveOccurred())
	Expect(res.IsZero()).To(BeFalse(), "create did not return at its durable boundary")
	Expect(fc.names).To(HaveLen(1), "creates=%v, want one", fc.names)
	Expect(observed.instances[v1alpha1.WorkerKindBareMetalInstance].byID).To(BeEmpty(), "post-mutation index repair leaked into the observation: byID=%v byName=%v", observed.instances[v1alpha1.WorkerKindBareMetalInstance].byID, observed.instances[v1alpha1.WorkerKindBareMetalInstance].byName)
	Expect(observed.instances[v1alpha1.WorkerKindBareMetalInstance].byName).To(BeEmpty(), "post-mutation index repair leaked into the observation: byID=%v byName=%v", observed.instances[v1alpha1.WorkerKindBareMetalInstance].byID, observed.instances[v1alpha1.WorkerKindBareMetalInstance].byName)
})

// R05-U4: reconciled orders keep independent observation state.
var _ = It("keeps concurrent observations isolated", func() {
	ctx := context.Background()
	r := &Reconciler{}
	order := &v1alpha1.ClusterOrder{Name: "order"}
	first := indexWorkerBMIs(r, order, []*privatev1.BareMetalInstance{ownedBMIFixture(order, "a", "id-a")})
	second := indexWorkerBMIs(r, order, []*privatev1.BareMetalInstance{ownedBMIFixture(order, "b", "id-b")})

	var wg sync.WaitGroup
	for _, observed := range []*workerObservation{first, second} {
		wg.Add(1)
		go func(o *workerObservation) {
			defer GinkgoRecover()

			defer wg.Done()
			for range 100 {
				Expect(o.instances[v1alpha1.WorkerKindBareMetalInstance].byName).To(HaveLen(1), "observation index mutated: byID=%v byName=%v", o.instances[v1alpha1.WorkerKindBareMetalInstance].byID, o.instances[v1alpha1.WorkerKindBareMetalInstance].byName)
				Expect(o.instances[v1alpha1.WorkerKindBareMetalInstance].byID).To(HaveLen(1), "observation index mutated: byID=%v byName=%v", o.instances[v1alpha1.WorkerKindBareMetalInstance].byID, o.instances[v1alpha1.WorkerKindBareMetalInstance].byName)
				for id := range o.instances[v1alpha1.WorkerKindBareMetalInstance].byID {
					_, err := o.instances[v1alpha1.WorkerKindBareMetalInstance].facts(ctx, id)
					Expect(err).NotTo(HaveOccurred())
				}
			}
		}(observed)
	}
	wg.Wait()
	Expect(first.instances[v1alpha1.WorkerKindBareMetalInstance].byID).To(HaveLen(1), "observations shared index state: first=%v second=%v", first.instances[v1alpha1.WorkerKindBareMetalInstance].byID, second.instances[v1alpha1.WorkerKindBareMetalInstance].byID)
	Expect(second.instances[v1alpha1.WorkerKindBareMetalInstance].byID).To(HaveLen(1), "observations shared index state: first=%v second=%v", first.instances[v1alpha1.WorkerKindBareMetalInstance].byID, second.instances[v1alpha1.WorkerKindBareMetalInstance].byID)
})

var _ = It("keeps identical BM and VM names, IDs and attachment keys separate", func() {
	ctx := context.Background()
	r := &Reconciler{NetworkingProvisioningEnabled: true}
	co := &v1alpha1.ClusterOrder{Name: "order"}
	bmi := ownedBMIFixture(co, "same-name", "same-id")
	bmi.SetStatus(privatev1.BareMetalInstanceStatus_builder{Hardware: privatev1.BareMetalHardware_builder{
		Nics: []*privatev1.BareMetalNICStatus{privatev1.BareMetalNICStatus_builder{Mac: "02:00:00:00:00:01"}.Build()},
	}.Build()}.Build())
	vm := ownedComputeFixture(co, "same-name", "same-id")
	vm.GetStatus().SetInterfaces([]*privatev1.ComputeInstanceInterfaceStatus{
		privatev1.ComputeInstanceInterfaceStatus_builder{Name: "primary", MacAddress: "02:00:00:00:00:02"}.Build(),
	})
	observed := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{bmi})
	observed.instances[v1alpha1.WorkerKindComputeInstance] = indexWorkerComputes(r, vm).instances[v1alpha1.WorkerKindComputeInstance]
	bm, err := observed.instances[v1alpha1.WorkerKindBareMetalInstance].exactOwnedName(co, "tenant", "same-name")
	Expect(err).NotTo(HaveOccurred())
	ci, err := observed.instances[v1alpha1.WorkerKindComputeInstance].exactOwnedName(co, "tenant", "same-name")
	Expect(err).NotTo(HaveOccurred())
	Expect(bm).To(Equal(bareMetalInstance{bmi}))
	Expect(ci).To(Equal(computeInstance{vm}))
	observed.instances[v1alpha1.WorkerKindBareMetalInstance].observer.(*bareMetalWorkerObserver).attachmentsByInstanceID["same-id"] = []*v1alpha1.NetworkAttachment{
		{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "02:00:00:00:00:03"}}},
	}
	bmFacts, err := observed.instances[v1alpha1.WorkerKindBareMetalInstance].facts(ctx, "same-id")
	Expect(err).NotTo(HaveOccurred())
	vmFacts, err := observed.instances[v1alpha1.WorkerKindComputeInstance].facts(ctx, "same-id")
	Expect(err).NotTo(HaveOccurred())
	Expect(bmFacts.discoveryMACs).To(Equal([]string{"02:00:00:00:00:03"}))
	Expect(vmFacts.discoveryMACs).To(Equal([]string{"02:00:00:00:00:02"}))
})

var _ = DescribeTable("selects the ComputeInstance discovery interface without physical attachment reads", func(enabled bool) {
	ctx := context.Background()
	co := &v1alpha1.ClusterOrder{Name: "order"}
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	r := &Reconciler{NetworkingProvisioningEnabled: enabled}
	ci := readyComputeFixture(co, time.Now(), enabled)
	ci.GetStatus().SetInterfaces(append(ci.GetStatus().GetInterfaces(),
		privatev1.ComputeInstanceInterfaceStatus_builder{Name: "secondary", MacAddress: "00:11:22:33:44:55"}.Build()))
	observed := indexWorkerComputes(r, ci)
	indexed := observed.instances[v1alpha1.WorkerKindComputeInstance]
	observer, err := indexed.adapter.NewObserver(ctx, co)
	Expect(err).NotTo(HaveOccurred())
	indexed.observer = observer
	worker := v1alpha1.WorkerStatus{Name: "worker", Kind: v1alpha1.WorkerKindComputeInstance, Phase: workerPhaseWaitingForAgent,
		Instance: v1alpha1.WorkerInstanceReference{ID: ci.GetId()}}
	macs := r.observeWorkerMACs(ctx, []v1alpha1.WorkerStatus{worker}, observed)
	Expect(macs[worker.Name]).To(Equal([]string{proofMAC}))
	ci.GetStatus().SetInterfaces(ci.GetStatus().GetInterfaces()[1:])
	macs = r.observeWorkerMACs(ctx, []v1alpha1.WorkerStatus{worker}, observed)
	Expect(macs[worker.Name]).To(BeEmpty())
},
	Entry("networking enabled", true),
	Entry("networking disabled", false),
)

var _ = It("preserves bare-metal worker failure behavior through instance observation", func() {
	ctx := context.Background()
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
	bmi := ownedBMIFixture(co, "worker", "bmi-id")
	bmi.SetStatus(privatev1.BareMetalInstanceStatus_builder{
		State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED,
		Conditions: []*privatev1.BareMetalInstanceCondition{
			privatev1.BareMetalInstanceCondition_builder{
				Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason: proto.String(v1alpha1.ReasonProvisioningFailed),
			}.Build(),
		},
	}.Build())
	co.Status.Workers = []v1alpha1.WorkerStatus{
		newWorkerStatus("standard", "standard", "worker", bmi.GetId(), workerPhaseWaitingForAgent),
	}
	r := &Reconciler{}
	observed := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{bmi})
	observed.agents = &unstructured.UnstructuredList{}
	workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
	Expect(err).NotTo(HaveOccurred())
	Expect(workers[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	Expect(workers[0].LastFailureReason).To(BeEmpty())
	Expect(workers[0].LastFailureTime).To(BeNil())
})

var _ = Describe("ComputeInstance provisioning failure observation", func() {
	var (
		r        *Reconciler
		co       *v1alpha1.ClusterOrder
		ci       *privatev1.ComputeInstance
		failure  *privatev1.ComputeInstanceProvisioningFailure
		observed *workerObservation
	)
	ctx := context.Background()

	BeforeEach(func() {
		r = &Reconciler{}
		co = &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
		ci = readyComputeFixture(co, time.Now(), true)
		failure = privatev1.ComputeInstanceProvisioningFailure_builder{
			Reason:     privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_REPORTED,
			Message:    "Provisioning failed.",
			Attempt:    1,
			ObservedAt: timestamppb.Now(),
		}.Build()
		co.Status.Workers = []v1alpha1.WorkerStatus{{Name: "worker", Kind: v1alpha1.WorkerKindComputeInstance,
			Phase: workerPhaseWaitingForAgent, CreateState: v1alpha1.WorkerCreateStateAttempted,
			Instance: v1alpha1.WorkerInstanceReference{Name: ci.GetMetadata().GetName(), ID: ci.GetId()}}}
		observed = indexWorkerComputes(r, ci)
		observed.agents = &unstructured.UnstructuredList{}
	})

	It("marks an unassociated VM worker failed while retaining its instance identity", func() {
		ci.GetStatus().SetLastProvisioningFailure(failure)
		condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED)
		condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition.SetReason(v1alpha1.ReasonProvisioningFailed)
		before := co.Status.Workers[0]
		workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(workers[0].Phase).To(Equal(workerPhaseFailed))
		Expect(workers[0].Instance).To(Equal(before.Instance))
		Expect(workers[0].CreateState).To(Equal(before.CreateState))
		Expect(workers[0].LastFailureReason).To(Equal(v1alpha1.ReasonProvisioningFailed))
		Expect(workers[0].LastFailureTime).NotTo(BeNil())
		Expect(workers[0].NextRetryTime).To(BeNil())
		Expect(co.Status.Workers[0]).To(Equal(before))
		co.Status.Workers = workers
		again, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(Equal(workers))
	})

	It("retains a VM worker after an infrastructure error while its first provisioning attempt is running", func() {
		ci.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED)
		computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY).SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED)
		condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition.SetReason(v1alpha1.ReasonProvisioningFailed)
		condition.SetMessage("VM image pull failed")
		workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(workers[0].Phase).To(Equal(workerPhaseWaitingForAgent))
		Expect(workers[0].Instance).To(Equal(co.Status.Workers[0].Instance))
		Expect(workers[0].LastFailureReason).To(BeEmpty())
		Expect(workers[0].LastFailureTime).To(BeNil())
	})

	It("observes a terminal VM network failure", func() {
		condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY)
		condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition.SetReason(v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed)
		workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(workers[0].Phase).To(Equal(workerPhaseFailed))
	})

	DescribeTable("retains VM workers while provisioning retries are pending or running", func(reason string) {
		ci.GetStatus().SetLastProvisioningFailure(failure)
		condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED)
		condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition.SetReason(reason)
		workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(workers[0].Phase).To(Equal(workerPhaseWaitingForAgent))
		Expect(workers[0].LastFailureReason).To(BeEmpty())
	},
		Entry("retry scheduled", "RetryScheduled"),
		Entry("retry running", "RetryRunning"),
	)

	DescribeTable("keeps Agent-associated workers in the installation lifecycle", func(installed bool, phase string) {
		ci.GetStatus().SetLastProvisioningFailure(failure)
		condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED)
		condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
		condition.SetReason(v1alpha1.ReasonProvisioningFailed)
		agent := agentPhaseFixture("worker", installed)
		observed.agents.Items = []unstructured.Unstructured{*agent}
		workers, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).NotTo(HaveOccurred())
		Expect(workers[0].Phase).To(Equal(phase))
		Expect(workers[0].Agent.UID).To(Equal(string(agent.GetUID())))
		Expect(workers[0].LastFailureReason).To(BeEmpty())
	},
		Entry("installing", false, workerPhaseBinding),
		Entry("installed", true, workerPhaseReady),
	)

	It("preserves worker state when the ComputeInstance read fails", func() {
		r.fulfillment = &computeStageClient{getErr: status.Error(codes.Unavailable, "read failed")}
		observed = indexWorkerComputes(r)
		before := co.Status.Workers[0]
		_, err := r.observeExistingWorkers(ctx, co, "tenant", observed)
		Expect(err).To(HaveOccurred())
		Expect(co.Status.Workers[0]).To(Equal(before))
	})
})
