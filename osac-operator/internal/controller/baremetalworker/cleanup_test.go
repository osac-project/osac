// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type cleanupDeleteClient struct {
	*teardownReadClient
	deleteErr error
}

func (f *cleanupDeleteClient) DeleteBareMetalInstance(context.Context, string) error {
	f.deletes++
	if f.returned != nil {
		f.returned.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
	}
	return f.deleteErr
}

var _ = It("retains the BMI identity after a lost Delete acknowledgement", func() {
	r, base, co := workerReadHarness()
	lost := errors.New("lost acknowledgement")
	fc := &cleanupDeleteClient{teardownReadClient: &teardownReadClient{workerReadClient: base}, deleteErr: lost}
	r.fulfillment = fc
	co.Status.Workers[0].Phase = workerPhaseFailed
	Expect(r.Status().Update(context.Background(), co)).To(Succeed())
	w := co.Status.Workers[0]
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	if err := r.handleFailedWorkers(context.Background(), co); !errors.Is(err, lost) {
		Fail(fmt.Sprintf("lost response: %v", err))
	}
	for range 2 {
		Expect(r.handleFailedWorkers(context.Background(), co)).To(Succeed())
		Expect(fc.deletes).To(Equal(1), "persisted pending Delete repeated/released: %+v deletes=%d", co.Status.Workers, fc.deletes)
		Expect(co.Status.Workers[0].Instance.ID).To(Equal(w.Instance.ID), "persisted pending Delete repeated/released: %+v deletes=%d", co.Status.Workers, fc.deletes)
		Expect(co.Status.Workers[0].AttemptCount).To(Equal(int32(0)), "persisted pending Delete repeated/released: %+v deletes=%d", co.Status.Workers, fc.deletes)
	}
	fc.returned = nil
	base.getErr = status.Error(codes.NotFound, "archived")
	Expect(r.handleFailedWorkers(context.Background(), co)).To(Succeed())
	Expect(co.Status.Workers[0].AttemptCount).To(Equal(int32(1)), "missing retry checkpoint: %+v", co.Status.Workers)
	Expect(co.Status.Workers[0].Instance.ID).To(Equal(""), "missing retry checkpoint: %+v", co.Status.Workers)
})

var _ = It("polls for missing cleanup inventory without releasing the failed BMI", func() {
	ctx := context.Background()
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := &co.Status.Workers[0]
	w.Phase = workerPhaseFailed
	Expect(r.Status().Update(ctx, co)).To(Succeed())
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	fc.listed = []*privatev1.BareMetalInstance{fc.returned}
	agent := &unstructured.Unstructured{}
	agent.SetGroupVersionKind(agentGVK)
	agent.SetNamespace(co.Namespace)
	agent.SetName("awaiting-inventory")
	agent.SetLabels(map[string]string{infraEnvAgentLabel: co.Name + infraEnvNameSuffix})
	Expect(r.Create(ctx, agent)).To(Succeed())

	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(co)}
	res, err := r.Reconcile(ctx, req)
	Expect(err).NotTo(HaveOccurred())
	Expect(res.RequeueAfter).To(Equal(teardownRequeueInterval))
	Expect(fc.deletes).To(BeZero())
	Expect(r.Get(ctx, req.NamespacedName, co)).To(Succeed())
	Expect(co.Status.Workers[0].Instance.ID).To(Equal(fc.returned.GetId()))
	Expect(co.Status.Workers[0].NextRetryTime).To(BeNil())
})

var _ = It("rejects cleanup when the recorded worker slot has changed", func() {
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := co.Status.Workers[0]
	w.Phase = workerPhaseDeleting
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	latest := co.DeepCopy()
	latest.Status.Workers[0].Instance.ID = "concurrent-reference"
	Expect(r.Status().Update(context.Background(), latest)).To(Succeed())
	gone, err := r.cleanupWorker(context.Background(), co, &w)
	Expect(err).To(HaveOccurred(), "changed slot authorized deletion: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(gone).To(BeFalse(), "changed slot authorized deletion: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(fc.deletes).To(Equal(0), "changed slot authorized deletion: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
})

var _ = It("recovers an ID-less worker before retirement", func() {
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := co.Status.Workers[0]
	w.Phase = workerPhaseUnbinding
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	base.listed = []*privatev1.BareMetalInstance{fc.returned}
	w.Instance.ID = ""
	gone, err := r.cleanupWorker(context.Background(), co, &w)
	Expect(err).NotTo(HaveOccurred(), "name recovery boundary: %+v gone=%v err=%v deletes=%d", w, gone, err, fc.deletes)
	Expect(gone).To(BeFalse(), "name recovery boundary: %+v gone=%v err=%v deletes=%d", w, gone, err, fc.deletes)
	Expect(fc.deletes).To(Equal(0), "name recovery boundary: %+v gone=%v err=%v deletes=%d", w, gone, err, fc.deletes)
	Expect(w.Instance.ID).To(Equal(fc.returned.GetId()), "name recovery boundary: %+v gone=%v err=%v deletes=%d", w, gone, err, fc.deletes)
})

type cleanupRaceClient struct {
	client.Client
	beforeDelete func()
}

func (c *cleanupRaceClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	c.beforeDelete()
	// controller-runtime's fake does not enforce UID Delete preconditions.
	// Check the caller's options and simulate the API rejection here; real
	// apiserver precondition behavior belongs to acceptance coverage.
	options := (&client.DeleteOptions{}).ApplyOptions(opts)
	if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != obj.GetUID() {
		return c.Client.Delete(ctx, obj, opts...)
	}
	return errors.New("UID precondition rejected recreated Agent")
}

var _ = It("uses a UID precondition when deleting an Agent", func() {
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := co.Status.Workers[0]
	w.Phase = workerPhaseUnbinding
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	agent := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}, "status": map[string]any{"debugInfo": map[string]any{"state": "known-unbound"}}}}
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("agent")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("old")
	agent.SetLabels(map[string]string{workerNameLabel: w.Name})
	w.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}
	ctx := context.Background()
	Expect(r.Create(ctx, agent)).To(Succeed())
	kube := r.Client
	r.Client = &cleanupRaceClient{Client: kube, beforeDelete: func() {
		Expect(kube.Delete(ctx, agent)).To(Succeed())
		replacement := agent.DeepCopy()
		replacement.SetResourceVersion("")
		replacement.SetUID("successor")
		Expect(kube.Create(ctx, replacement)).To(Succeed())
	}}
	gone, err := r.cleanupWorker(ctx, co, &w)
	Expect(err).To(HaveOccurred(), "UID race bypassed: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(gone).To(BeFalse(), "UID race bypassed: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(fc.deletes).To(Equal(0), "UID race bypassed: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	latest := &unstructured.Unstructured{}
	latest.SetGroupVersionKind(agentGVK)
	Expect(kube.Get(ctx, client.ObjectKeyFromObject(agent), latest)).To(Succeed())
	Expect(string(latest.GetUID())).To(Equal("successor"), "successor mutated: %v", latest)
	Expect(latest.GetDeletionTimestamp().IsZero()).To(BeTrue(), "successor mutated: %v", latest)
})

var _ = It("deletes a detached reclaiming Agent", func() {
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := co.Status.Workers[0]
	w.Phase = workerPhaseUnbinding
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	agent := &unstructured.Unstructured{Object: map[string]interface{}{
		"spec":   map[string]interface{}{},
		"status": map[string]interface{}{"debugInfo": map[string]interface{}{"state": "reclaiming"}},
	}}
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("reclaiming-agent")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("reclaiming-uid")
	agent.SetLabels(map[string]string{workerNameLabel: w.Name})
	ctx := context.Background()
	Expect(r.Create(ctx, agent)).To(Succeed())

	Expect(r.requestCleanupAgent(ctx, co, &w, agent)).To(Succeed())
	removed := &unstructured.Unstructured{}
	removed.SetGroupVersionKind(agentGVK)
	Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), removed)).To(HaveOccurred())
})

var _ = It("preserves the retry category for a bound failed worker", func() {
	r, _, co := workerReadHarness()
	w := co.Status.Workers[0]
	w.Phase = workerPhaseFailed
	w.LastFailureReason = eventReasonAgentRegistrationTimeout
	past := metav1.NewTime(time.Now().Add(-time.Hour))
	w.LastFailureTime = &past
	agent := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"debugInfo": map[string]any{"state": "installed"}}}}
	agent.SetName("bound")
	agent.SetUID("bound-uid")
	Expect(r.requestCleanupAgent(context.Background(), co, &w, agent)).To(Succeed())
	Expect(w.LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout), "cleanup changed retry category/history: %+v", w)
	Expect(w.LastFailureTime.Equal(&past)).To(BeTrue(), "cleanup changed retry category/history: %+v", w)
})

var _ = It("ends the invocation after a teardown mutation", func() {
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	co.Status.Workers[0].Phase = workerPhaseUnbinding
	Expect(r.Status().Update(context.Background(), co)).To(Succeed())
	w := co.Status.Workers[0]
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	agent := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}, "status": map[string]any{"debugInfo": map[string]any{"state": "known-unbound"}}}}
	agent.SetGroupVersionKind(agentGVK)
	agent.SetName("old-agent")
	agent.SetNamespace(co.Namespace)
	agent.SetUID("old")
	agent.SetLabels(map[string]string{workerNameLabel: w.Name})
	Expect(r.Create(context.Background(), agent)).To(Succeed())
	o := indexWorkerBMIs(r, co, nil)
	o.agents = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}
	stop, err := r.reconcileWorkerTeardown(context.Background(), co)
	Expect(err).NotTo(HaveOccurred(), "Agent mutation must end the invocation: stop=%v err=%v deletes=%d", stop, err, fc.deletes)
	Expect(stop).To(BeTrue(), "Agent mutation must end the invocation: stop=%v err=%v deletes=%d", stop, err, fc.deletes)
	Expect(fc.deletes).To(Equal(0), "Agent mutation must end the invocation: stop=%v err=%v deletes=%d", stop, err, fc.deletes)
})

var _ = DescribeTable("Agent tenant metadata during cleanup",
	func(ctx SpecContext, annotation string, foreignOrder bool, allowed bool) {
		r, base, co := workerReadHarness()
		fc := &teardownReadClient{workerReadClient: base}
		r.fulfillment = fc
		w := co.Status.Workers[0]
		w.Phase = workerPhaseUnbinding
		fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
		agent := &unstructured.Unstructured{Object: map[string]any{
			"spec":   map[string]any{},
			"status": map[string]any{"debugInfo": map[string]any{"state": "known-unbound"}},
		}}
		agent.SetGroupVersionKind(agentGVK)
		agent.SetNamespace(co.Namespace)
		agent.SetName("worker-agent")
		agent.SetUID("original-agent")
		order := co.Name
		if foreignOrder {
			order = "foreign-order"
		}
		agent.SetLabels(map[string]string{workerNameLabel: w.Name, clusterOrderLabel: order})
		if annotation != "" {
			agent.SetAnnotations(map[string]string{tenantAnnotationKey: annotation})
		}
		Expect(r.Create(ctx, agent)).To(Succeed())
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		before := agent.DeepCopy()

		gone, err := r.cleanupWorker(ctx, co, &w)
		Expect(gone).To(BeFalse())
		Expect(fc.deletes).To(BeZero(), "BMI deletion must await confirmed Agent absence")
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(agentGVK)
		getErr := r.Get(ctx, client.ObjectKeyFromObject(agent), current)
		if allowed {
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(getErr)).To(BeTrue(), "the detached Agent must be deleted")
		} else {
			Expect(err).To(HaveOccurred())
			Expect(getErr).NotTo(HaveOccurred())
			Expect(current).To(Equal(before))
		}
	},
	Entry("absent annotation", "", false, true),
	Entry("matching annotation", "tenant", false, true),
	Entry("conflicting annotation", "another-tenant", false, false),
	Entry("absent annotation with a foreign order", "", true, false),
	Entry("matching annotation with a foreign order", "tenant", true, false),
)

var _ = Describe("Agent cleanup before BMI deletion", func() {
	It("advances an unrelated failed worker while an Agent conflict is pending", func(ctx SpecContext) {
		r, base, co := workerReadHarness()
		fc := &capacityRetryClient{workerReadClient: base}
		r.fulfillment = fc
		blocked := &co.Status.Workers[0]
		blocked.Phase = workerPhaseFailed
		blocked.Agent = &v1alpha1.WorkerAgentReference{Name: "recorded-agent", UID: "recorded-agent-uid"}
		blocked.AttemptCount = 3
		blocked.RetryCount = 2
		retryTime := metav1.NewTime(time.Unix(1_700_000_000, 0).UTC())
		blocked.NextRetryTime = &retryTime
		const mac = "02:00:00:00:00:01"
		bmi := ownedBMIFixture(co, blocked.Instance.Name, blocked.Instance.ID)
		bmi.SetStatus(privatev1.BareMetalInstanceStatus_builder{
			Hardware: privatev1.BareMetalHardware_builder{
				Nics: []*privatev1.BareMetalNICStatus{privatev1.BareMetalNICStatus_builder{Mac: mac}.Build()},
			}.Build(),
		}.Build())
		fc.bmis = []*privatev1.BareMetalInstance{bmi}
		co.Status.Workers = append(co.Status.Workers,
			newWorkerStatus("standard", "standard", "unrelated", "unrelated-id", workerPhaseFailed))
		Expect(r.Status().Update(ctx, co)).To(Succeed())
		blockedBefore := co.Status.Workers[0].DeepCopy()

		conflicting := &unstructured.Unstructured{}
		conflicting.SetGroupVersionKind(agentGVK)
		conflicting.SetNamespace(co.Namespace)
		conflicting.SetName("different-agent")
		conflicting.SetUID("different-agent-uid")
		conflicting.SetLabels(map[string]string{workerNameLabel: blocked.Name})
		Expect(unstructured.SetNestedSlice(conflicting.Object, []any{
			map[string]any{"macAddress": mac},
		}, "status", "inventory", "interfaces")).To(Succeed())
		Expect(r.Create(ctx, conflicting)).To(Succeed())

		Expect(r.handleFailedWorkers(ctx, co)).To(Succeed(), "an Agent conflict must not stop the failed-worker sweep")
		Expect(co.Status.Workers[0]).To(Equal(*blockedBefore))
		second := co.Status.Workers[1]
		Expect(second.Instance.ID).To(BeEmpty(), "the unrelated worker must reach its retry checkpoint in the same pass")
		Expect(second.NextRetryTime).NotTo(BeNil())
		Expect(second.AttemptCount).To(Equal(int32(1)))
		Expect(second.RetryCount).To(Equal(int32(1)))
		Expect(fc.deletes).To(BeEmpty())
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(agentGVK)
		Expect(r.Get(ctx, client.ObjectKeyFromObject(conflicting), current)).To(Succeed())
		Expect(current).To(Equal(conflicting))

		Expect(r.Status().Update(ctx, co)).To(Succeed())
		Expect(r.Delete(ctx, conflicting)).To(Succeed())
		Expect(r.handleFailedWorkers(ctx, co)).To(Succeed())
		Expect(fc.deletes).To(ConsistOf(bmi.GetId()))
		Expect(co.Status.Workers[0]).To(Equal(*blockedBefore), "the worker must wait for the BMI to disappear after Delete")
	})

	for _, state := range []string{"bound", "unbinding-but-bound", "detached", "ambiguous", "malformed", "malformed-lookup", "malformed-lookup-entry", "foreign"} {
		It(state, func() {
			r, base, co := workerReadHarness()
			fc := &teardownReadClient{workerReadClient: base}
			r.fulfillment = fc
			w := co.Status.Workers[0]
			w.Phase = workerPhaseDeleting
			fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
			agent := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}, "status": map[string]any{"debugInfo": map[string]any{"state": "known-unbound"}}}}
			agent.SetGroupVersionKind(agentGVK)
			agent.SetName("old-agent")
			agent.SetNamespace(co.Namespace)
			agent.SetUID("old-uid")
			agent.SetLabels(map[string]string{workerNameLabel: w.Name, clusterOrderLabel: co.Name})
			switch state {
			case "bound":
				agent.SetLabels(map[string]string{workerNameLabel: w.Name, "agentMachineRef": "machine"})
			case "unbinding-but-bound":
				agent.SetLabels(map[string]string{workerNameLabel: w.Name, "agentMachineRef": "machine"})
				Expect(unstructured.SetNestedField(agent.Object, agentUnbindingState, "status", "debugInfo", "state")).To(Succeed())
			case "malformed-lookup":
				agent.SetLabels(map[string]string{clusterOrderLabel: co.Name})
				Expect(unstructured.SetNestedField(agent.Object, "invalid", "status", "inventory", "interfaces")).To(Succeed())
			case "malformed-lookup-entry":
				agent.SetLabels(map[string]string{clusterOrderLabel: co.Name})
				Expect(unstructured.SetNestedSlice(agent.Object, []any{"invalid"}, "status", "inventory", "interfaces")).To(Succeed())
			case "detached":
				agent.SetFinalizers([]string{"test/hold"})
			case "malformed":
				agent.Object["status"] = "invalid"
			case "foreign":
				agent.SetLabels(map[string]string{workerNameLabel: w.Name, clusterOrderLabel: "foreign"})
			}
			Expect(r.Create(context.Background(), agent)).To(Succeed())
			if state == "ambiguous" {
				other := agent.DeepCopy()
				other.SetName("other-agent")
				other.SetResourceVersion("")
				other.SetUID("other-uid")
				Expect(r.Create(context.Background(), other)).To(Succeed())
			}
			o := indexWorkerBMIs(r, co, nil)
			o.agents = &unstructured.UnstructuredList{} // Deliberate cached omission.
			for range 2 {
				kept := r.reconcileTeardownWorkers(context.Background(), co, []v1alpha1.WorkerStatus{w})
				Expect(kept).To(HaveLen(1), "old Agent bypassed: workers=%+v deletes=%d", kept, fc.deletes)
				Expect(fc.deletes).To(Equal(0), "old Agent bypassed: workers=%+v deletes=%d", kept, fc.deletes)
				w = kept[0]
			}
			latest := &unstructured.Unstructured{}
			latest.SetGroupVersionKind(agentGVK)
			Expect(r.Get(context.Background(), client.ObjectKeyFromObject(agent), latest)).To(Succeed())
			Expect(latest.GetDeletionTimestamp().IsZero()).To(Equal((state != "detached")), "unsafe Agent deletion: %+v", latest)
		})
	}
})

// A host that still runs the discovery image re-registers as a new Agent with
// the same name and a new UID after the recorded one is deleted. The uncached
// list proves the recorded identity is gone, so the unbound replacement becomes
// the cleanup target instead of pending forever.
var _ = It("records and deletes a same-name unbound replacement Agent", func() {
	ctx := context.Background()
	r, base, co := workerReadHarness()
	fc := &teardownReadClient{workerReadClient: base}
	r.fulfillment = fc
	w := co.Status.Workers[0]
	w.Phase = workerPhaseDeleting
	w.Agent = &v1alpha1.WorkerAgentReference{Name: "agent", UID: "recorded-uid"}
	fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
	mac := "aa:bb:cc:dd:ee:ff"
	fc.returned.SetStatus(privatev1.BareMetalInstanceStatus_builder{
		Hardware: privatev1.BareMetalHardware_builder{
			Nics: []*privatev1.BareMetalNICStatus{privatev1.BareMetalNICStatus_builder{Mac: mac}.Build()},
		}.Build(),
	}.Build())
	replacement := replacementAgentFixture(co.Namespace, "agent", "replacement-uid", mac)
	Expect(r.Create(ctx, replacement)).To(Succeed())

	gone, err := r.cleanupWorker(ctx, co, &w)
	Expect(err).NotTo(HaveOccurred(), "replacement adoption: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(gone).To(BeFalse())
	Expect(w.Agent).NotTo(BeNil())
	Expect(w.Agent.UID).To(Equal("replacement-uid"), "replacement identity not recorded: %+v", w.Agent)
	Expect(fc.deletes).To(Equal(0), "BMI released before the replacement was cleaned")
	Expect(r.Get(ctx, client.ObjectKeyFromObject(replacement), replacement)).To(Succeed())
	Expect(replacement.GetDeletionTimestamp().IsZero()).To(BeTrue(), "replacement deleted before its identity was recorded")

	gone, err = r.cleanupWorker(ctx, co, &w)
	Expect(err).NotTo(HaveOccurred(), "replacement deletion: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(gone).To(BeFalse())
	Expect(apierrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(replacement), replacement))).To(BeTrue(),
		"unbound replacement was not deleted")

	gone, err = r.cleanupWorker(ctx, co, &w)
	Expect(err).NotTo(HaveOccurred(), "cleanup completion: gone=%v err=%v deletes=%d", gone, err, fc.deletes)
	Expect(fc.deletes).To(Equal(1), "cleanup did not terminate after the replacement disappeared: %+v", w)
})

// A replacement that another cluster, machine or tenant owns must never be
// adopted: cleanup stays pending and the object is left untouched.
var _ = DescribeTable("keeps an unsafe replacement Agent pending",
	func(mutation string) {
		ctx := context.Background()
		r, base, co := workerReadHarness()
		fc := &teardownReadClient{workerReadClient: base}
		r.fulfillment = fc
		w := co.Status.Workers[0]
		w.Phase = workerPhaseDeleting
		w.Agent = &v1alpha1.WorkerAgentReference{Name: "agent", UID: "recorded-uid"}
		fc.returned = ownedBMIFixture(co, w.Instance.Name, w.Instance.ID)
		mac := "aa:bb:cc:dd:ee:ff"
		fc.returned.SetStatus(privatev1.BareMetalInstanceStatus_builder{
			Hardware: privatev1.BareMetalHardware_builder{
				Nics: []*privatev1.BareMetalNICStatus{privatev1.BareMetalNICStatus_builder{Mac: mac}.Build()},
			}.Build(),
		}.Build())
		replacement := replacementAgentFixture(co.Namespace, "agent", "replacement-uid", mac)
		switch mutation {
		case "bound-machine":
			replacement.SetLabels(map[string]string{"agentMachineRef": "machine"})
		case "bound-cluster":
			Expect(unstructured.SetNestedField(replacement.Object, "other-cluster", "spec", "clusterDeploymentName", "name")).To(Succeed())
		case "foreign-worker":
			replacement.SetLabels(map[string]string{workerNameLabel: "other-worker"})
		case "foreign-tenant":
			replacement.SetAnnotations(map[string]string{tenantAnnotationKey: "other-tenant"})
		case "not-detached":
			Expect(unstructured.SetNestedField(replacement.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		}
		Expect(r.Create(ctx, replacement)).To(Succeed())

		gone, err := r.cleanupWorker(ctx, co, &w)
		Expect(errors.Is(err, errReplacementAgentPending)).To(BeTrue(),
			"unsafe replacement did not park the worker: gone=%v err=%v", gone, err)
		Expect(gone).To(BeFalse())
		Expect(w.Agent.UID).To(Equal("recorded-uid"), "unsafe replacement recorded: %+v", w.Agent)
		Expect(fc.deletes).To(Equal(0))
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(agentGVK)
		Expect(r.Get(ctx, client.ObjectKeyFromObject(replacement), latest)).To(Succeed())
		Expect(latest.GetDeletionTimestamp().IsZero()).To(BeTrue(), "unsafe replacement mutated: %+v", latest)
	},
	Entry("bound to a machine", "bound-machine"),
	Entry("bound to another cluster", "bound-cluster"),
	Entry("bound to another worker", "foreign-worker"),
	Entry("owned by another tenant", "foreign-tenant"),
	Entry("not detached", "not-detached"),
)

func replacementAgentFixture(namespace, name, uid, mac string) *unstructured.Unstructured {
	agent := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{},
		"status": map[string]any{
			"debugInfo": map[string]any{"state": "known-unbound"},
			"inventory": map[string]any{"interfaces": []any{
				map[string]any{"macAddress": mac},
			}},
		},
	}}
	agent.SetGroupVersionKind(agentGVK)
	agent.SetNamespace(namespace)
	agent.SetName(name)
	agent.SetUID(types.UID(uid))
	return agent
}

var _ = Describe("ComputeInstance cleanup", func() {
	DescribeTable("uses only the selected discovery interface for MAC fallback",
		func(enabled bool, names []string, agentMAC string, matched, pending bool) {
			ctx := context.Background()
			r, _, co, _ := computeStageHarness()
			r.NetworkingProvisioningEnabled = enabled
			ci := ownedComputeFixture(co, "instance", "id")
			interfaces := make([]*privatev1.ComputeInstanceInterfaceStatus, 0, len(names))
			for i, name := range names {
				interfaces = append(interfaces, privatev1.ComputeInstanceInterfaceStatus_builder{
					Name: name, MacAddress: fmt.Sprintf("02:00:00:00:00:%02d", i+1),
				}.Build())
			}
			ci.GetStatus().SetInterfaces(interfaces)
			agent := replacementAgentFixture(co.Namespace, "unlabelled-agent", "agent-uid", agentMAC)
			Expect(r.Create(ctx, agent)).To(Succeed())
			got, adopted, err := r.cleanupAgent(ctx, co, co.Status.Workers[0], computeInstance{ci})
			if pending {
				Expect(errors.Is(err, errWorkerRecoveryPending)).To(BeTrue(), "%v", err)
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(got != nil).To(Equal(matched))
			Expect(adopted).To(BeFalse())
			Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		},
		Entry("primary interface", true, []string{"default", "primary"}, "02:00:00:00:00:02", true, false),
		Entry("default interface", false, []string{"primary", "default"}, "02:00:00:00:00:02", true, false),
		Entry("ignores another NIC with provider networking", true, []string{"primary", "secondary"}, "02:00:00:00:00:02", false, false),
		Entry("ignores another NIC without provider networking", false, []string{"default", "secondary"}, "02:00:00:00:00:02", false, false),
		Entry("missing primary interface", true, []string{"default"}, "02:00:00:00:00:01", false, true),
		Entry("missing default interface", false, []string{"primary"}, "02:00:00:00:00:01", false, true),
		Entry("duplicate primary interface", true, []string{"primary", "primary"}, "02:00:00:00:00:01", false, true),
		Entry("duplicate default interface", false, []string{"default", "default"}, "02:00:00:00:00:01", false, true),
	)

	It("keeps Agent-first VM cleanup working after interface MACs disappear", func() {
		ctx := context.Background()
		r, fc, co, _ := computeStageHarness()
		co.Spec.SupportsAutomaticCaaSEndpoints = true
		Expect(r.Update(ctx, co)).To(Succeed())
		w := &co.Status.Workers[0]
		w.Instance.ID = "compute-1"
		w.Phase = workerPhaseUnbinding
		w.CreateState = v1alpha1.WorkerCreateStateAttempted
		Expect(r.Status().Update(ctx, co)).To(Succeed())
		instance := ownedComputeFixture(co, w.Instance.Name, w.Instance.ID)
		instance.GetStatus().SetInterfaces([]*privatev1.ComputeInstanceInterfaceStatus{
			privatev1.ComputeInstanceInterfaceStatus_builder{Name: "default", MacAddress: "02:00:00:00:00:01"}.Build(),
		})
		fc.instances = []*privatev1.ComputeInstance{instance}
		agent := replacementAgentFixture(co.Namespace, "unlabelled-agent", "agent-uid", "02:00:00:00:00:01")
		Expect(r.Create(ctx, agent)).To(Succeed())
		other := &unstructured.Unstructured{}
		other.SetGroupVersionKind(agentGVK)
		other.SetNamespace(co.Namespace)
		other.SetName("another-order-agent")
		other.SetUID("another-order-agent-uid")
		other.SetLabels(map[string]string{clusterOrderLabel: "another-order"})
		Expect(r.Create(ctx, other)).To(Succeed())
		current := co.Status.Workers[0]
		gone, err := r.cleanupWorker(ctx, co, &current)
		Expect(err).NotTo(HaveOccurred())
		Expect(gone).To(BeFalse())
		Expect(current.Agent).To(Equal(&v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: string(agent.GetUID())}))
		Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		Expect(fc.deletes).To(BeZero())
		co.Status.Workers[0] = current
		Expect(r.Status().Update(ctx, co)).To(Succeed())
		instance.GetStatus().SetInterfaces(nil)
		gone, err = r.cleanupWorker(ctx, co, &current)
		Expect(err).NotTo(HaveOccurred())
		Expect(gone).To(BeFalse())
		Expect(fc.deletes).To(BeZero())
		deleted := &unstructured.Unstructured{}
		deleted.SetGroupVersionKind(agentGVK)
		Expect(apierrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(agent), deleted))).To(BeTrue())
		gone, err = r.cleanupWorker(ctx, co, &current)
		Expect(err).NotTo(HaveOccurred())
		Expect(gone).To(BeFalse())
		Expect(fc.deletes).To(Equal(1))
		Expect(current.Instance.ID).To(Equal(instance.GetId()))
		co.Status.Workers[0] = current
		Expect(r.Status().Update(ctx, co)).To(Succeed())
		gone, err = r.cleanupWorker(ctx, co, &current)
		Expect(err).NotTo(HaveOccurred())
		Expect(gone).To(BeFalse(), "deleting state is not absence")
		Expect(fc.deletes).To(Equal(1))
		fc.instances = nil
		gone, err = r.cleanupWorker(ctx, co, &current)
		Expect(err).NotTo(HaveOccurred())
		Expect(gone).To(BeTrue(), "the recorded ID must return NotFound before release")
		Expect(r.Get(ctx, client.ObjectKeyFromObject(other), other)).To(Succeed())
		Expect(string(other.GetUID())).To(Equal("another-order-agent-uid"))
	})

	DescribeTable("keeps cleanup pending when VM MACs and Agent association are unavailable",
		func(ctx SpecContext, recordedAgent bool) {
			r, fc, co, _ := computeStageHarness()
			w := &co.Status.Workers[0]
			w.Phase = workerPhaseDeleting
			w.Instance.ID = "compute-1"
			if recordedAgent {
				w.Agent = &v1alpha1.WorkerAgentReference{Name: "agent", UID: "old-uid"}
			}
			Expect(r.Status().Update(ctx, co)).To(Succeed())
			instance := ownedComputeFixture(co, w.Instance.Name, w.Instance.ID)
			instance.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING)
			fc.instances = []*privatev1.ComputeInstance{instance}
			agent := replacementAgentFixture(co.Namespace, "agent", "agent-uid", "02:00:00:00:00:01")
			Expect(r.Create(ctx, agent)).To(Succeed())
			gone, err := r.cleanupWorker(ctx, co, w)
			Expect(errors.Is(err, errWorkerRecoveryPending)).To(BeTrue(), "%v", err)
			Expect(gone).To(BeFalse())
			Expect(fc.deletes).To(BeZero())
			Expect(r.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
			Expect(string(agent.GetUID())).To(Equal("agent-uid"))
		},
		Entry("unlabelled Agent with a different UID", true),
		Entry("unlabelled Agent without a saved reference", false),
	)
})
