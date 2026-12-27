// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func indexWorkerBMIs(r *Reconciler, bmis []*privatev1.BareMetalInstance) *workerObservation {
	instances := make([]workerInstance, 0, len(bmis))
	for _, bmi := range bmis {
		instances = append(instances, bareMetalInstance{bmi})
	}
	instanceClient := bareMetalWorkerClient{fulfillment: r.fulfillment, networkingEnabled: r.NetworkingProvisioningEnabled}
	return &workerObservation{instances: map[v1alpha1.WorkerKind]*instanceObservation{
		v1alpha1.WorkerKindBareMetalInstance: indexWorkerInstances(instanceClient, instances),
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
			observed := indexWorkerBMIs(r, nil)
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
})

// Initial discovery must consider every fabric attachment of a worker, not only
// the attachment the List returned last.
var _ = It("resolves every attachment MAC for initial Agent discovery", func() {
	r := &Reconciler{NetworkingProvisioningEnabled: true}
	observed := indexWorkerBMIs(r, nil)
	observed.instances[v1alpha1.WorkerKindBareMetalInstance].networkAttachmentsByID["bmi-1"] = []*v1alpha1.NetworkAttachment{
		{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "aa:bb:cc:dd:ee:01"}}},
		{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "aa:bb:cc:dd:ee:02"}}},
	}
	Expect(observed.instances[v1alpha1.WorkerKindBareMetalInstance].macAddresses(context.Background(), "bmi-1", true)).To(
		Equal([]string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}))
})

// R05-U3: a mutation ends the invocation. A successful BMI Create is not written
// back into the observation, and no synthetic NotFound repairs a Delete.
var _ = It("discards the observation snapshot after a mutation", func() {
	r, fc, co := nodeSetHarness("r05-mutation", nodeRequest("standard", 1))
	if _, err := r.reserveWorkerSlots(context.Background(), co); err != nil {
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(r.apiReader.Get(context.Background(), client.ObjectKeyFromObject(co), co)).To(Succeed())
	observed := indexWorkerBMIs(r, nil)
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
	first := indexWorkerBMIs(r, []*privatev1.BareMetalInstance{ownedBMIFixture(order, "a", "id-a")})
	second := indexWorkerBMIs(r, []*privatev1.BareMetalInstance{ownedBMIFixture(order, "b", "id-b")})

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
					_ = o.instances[v1alpha1.WorkerKindBareMetalInstance].macAddresses(ctx, id, false)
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
		privatev1.ComputeInstanceInterfaceStatus_builder{MacAddress: "02:00:00:00:00:02"}.Build(),
	})
	observed := indexWorkerBMIs(r, []*privatev1.BareMetalInstance{bmi})
	observed.instances[v1alpha1.WorkerKindComputeInstance] = indexWorkerInstances(computeWorkerClient{fulfillment: r.fulfillment}, []workerInstance{computeInstance{vm}})
	bm, err := observed.instances[v1alpha1.WorkerKindBareMetalInstance].exactOwnedName(co, "tenant", "same-name")
	Expect(err).NotTo(HaveOccurred())
	ci, err := observed.instances[v1alpha1.WorkerKindComputeInstance].exactOwnedName(co, "tenant", "same-name")
	Expect(err).NotTo(HaveOccurred())
	Expect(bm.MACAddresses()).To(Equal([]string{"02:00:00:00:00:01"}))
	Expect(ci.MACAddresses()).To(Equal([]string{"02:00:00:00:00:02"}))
	observed.instances[v1alpha1.WorkerKindBareMetalInstance].networkAttachmentsByID["same-id"] = []*v1alpha1.NetworkAttachment{
		{Spec: v1alpha1.NetworkAttachmentSpec{Interface: v1alpha1.NetworkAttachmentInterface{MACAddress: "02:00:00:00:00:03"}}},
	}
	Expect(observed.instances[v1alpha1.WorkerKindBareMetalInstance].macAddresses(ctx, "same-id", true)).To(Equal([]string{"02:00:00:00:00:03"}))
	Expect(observed.instances[v1alpha1.WorkerKindComputeInstance].macAddresses(ctx, "same-id", true)).To(Equal([]string{"02:00:00:00:00:02"}))
})
