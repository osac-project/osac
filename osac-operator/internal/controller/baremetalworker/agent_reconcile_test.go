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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func agentObservation(r *Reconciler, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, macs map[string][]string) *workerObservation {
	bmis := make([]*privatev1.BareMetalInstance, 0, len(workers))
	for _, w := range workers {
		var nics []*privatev1.BareMetalNICStatus
		for _, mac := range macs[w.Name] {
			nics = append(nics, privatev1.BareMetalNICStatus_builder{Mac: mac}.Build())
		}
		bmis = append(bmis, privatev1.BareMetalInstance_builder{
			Id:     w.Instance.ID,
			Status: privatev1.BareMetalInstanceStatus_builder{Hardware: privatev1.BareMetalHardware_builder{Nics: nics}.Build()}.Build(),
		}.Build())
	}
	return indexWorkerBMIs(r, co, bmis)
}

// reconcileAgentStage exercises the production observation projection and Agent
// action stages against a supplied worker slice and Agent snapshot. Standalone
// Agent tests arrange an observation instead of requiring a second production
// entry point.
func reconcileAgentStage(
	r *Reconciler, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, agents *unstructured.UnstructuredList, macs map[string][]string,
) ([]v1alpha1.WorkerStatus, ctrl.Result, error) {
	o := agentObservation(r, co, workers, macs)
	o.agents = agents
	current := workers
	var result ctrl.Result
	for range 2 {
		previous := current
		projected, err := projectAgentWorkerPhases(co, current, agents)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		projectReadySince(projected, time.Now())
		r.observeAgentReadiness(context.Background(), co, current, projected)
		current, result, err = r.reconcileObservedAgents(context.Background(), co, projected, o)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		if !workerAgentIdentityChanged(previous, current) {
			break
		}
	}
	return current, result, nil
}

func workerAgentIdentityChanged(before, after []v1alpha1.WorkerStatus) bool {
	for i := range after {
		previous := workerByName(before, after[i].Name)
		if previous == nil {
			continue
		}
		if previous.Agent == nil || after[i].Agent == nil {
			if previous.Agent != after[i].Agent {
				return true
			}
			continue
		}
		if previous.Agent.Name != after[i].Agent.Name || previous.Agent.UID != after[i].Agent.UID {
			return true
		}
	}
	return false
}

func agentPhaseFixture(worker string, installed bool) *unstructured.Unstructured {
	a := &unstructured.Unstructured{Object: map[string]any{}}
	a.SetGroupVersionKind(agentGVK)
	a.SetName("agent")
	a.SetNamespace("osac")
	a.SetUID("agent-uid")
	a.SetLabels(map[string]string{workerNameLabel: worker, clusterOrderLabel: "order"})
	state := "installing"
	if installed {
		state = "installed"
	}
	_ = unstructured.SetNestedField(a.Object, state, "status", "debugInfo", "state")
	return a
}

var _ = Describe("Agent convergence", func() {
	tests := []struct {
		name, phase      string
		kind             v1alpha1.WorkerKind
		id               string
		agent, installed bool
		want             string
	}{
		{"waiting to binding", workerPhaseWaitingForAgent, v1alpha1.WorkerKindBareMetalInstance, "id", true, false, workerPhaseBinding},
		{"waiting to ready repairs interrupted status", workerPhaseWaitingForAgent, v1alpha1.WorkerKindBareMetalInstance, "id", true, true, workerPhaseReady},
		{"binding to ready", workerPhaseBinding, v1alpha1.WorkerKindBareMetalInstance, "id", true, true, workerPhaseReady},
		{"ready to binding", workerPhaseReady, v1alpha1.WorkerKindBareMetalInstance, "id", true, false, workerPhaseBinding},
		{"ready to waiting", workerPhaseReady, v1alpha1.WorkerKindBareMetalInstance, "id", false, false, workerPhaseWaitingForAgent},
		{"binding to waiting", workerPhaseBinding, v1alpha1.WorkerKindBareMetalInstance, "id", false, false, workerPhaseWaitingForAgent},
		{"failed protected", workerPhaseFailed, v1alpha1.WorkerKindBareMetalInstance, "id", true, true, workerPhaseFailed},
		{"unbinding protected", workerPhaseUnbinding, v1alpha1.WorkerKindBareMetalInstance, "id", true, true, workerPhaseUnbinding},
		{"deleting protected", workerPhaseDeleting, v1alpha1.WorkerKindBareMetalInstance, "id", true, true, workerPhaseDeleting},
		{"reservation protected", workerPhaseProvisioning, v1alpha1.WorkerKindBareMetalInstance, "", true, true, workerPhaseProvisioning},
		{"VM binding to ready", workerPhaseBinding, v1alpha1.WorkerKindComputeInstance, "id", true, true, workerPhaseReady},
		{"VM waiting to binding", workerPhaseWaitingForAgent, v1alpha1.WorkerKindComputeInstance, "id", true, false, workerPhaseBinding},
	}
	for _, tt := range tests {
		It(tt.name, func() {
			co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", CreationTimestamp: metav1.Now()}
			readySince := metav1.NewTime(time.Unix(100, 0))
			workers := []v1alpha1.WorkerStatus{{Name: "worker", Kind: tt.kind, Phase: tt.phase, Instance: v1alpha1.WorkerInstanceReference{Name: "bmi", ID: tt.id}, AttemptCount: 2, LastFailureReason: "previous", ReadySince: &readySince}}
			if tt.agent {
				workers[0].Agent = &v1alpha1.WorkerAgentReference{Name: "agent", UID: "agent-uid"}
			}
			before := workers[0]
			s := runtime.NewScheme()
			c := clientfake.NewClientBuilder().WithScheme(s)
			if tt.agent {
				c = c.WithObjects(agentPhaseFixture("worker", tt.installed))
			}
			r := &Reconciler{Client: c.Build(), recorder: events.NewFakeRecorder(10)}
			agents, err := r.listAgents(context.Background(), co)
			Expect(err).NotTo(HaveOccurred())
			got, result, err := reconcileAgentStage(r, co, workers, agents, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(got[0].Phase).To(Equal(tt.want), "phase = %s, want %s", got[0].Phase, tt.want)
			got[0].Phase = before.Phase
			if tt.want != workerPhaseReady {
				// A demotion clears the healthy interval; only a still-Ready worker
				// keeps the ReadySince captured before the projection.
				got[0].ReadySince = nil
				before.ReadySince = nil
			}
			Expect(got[0]).To(Equal(before), "observation changed worker identity/history: %+v", got[0])
			Expect(tt.want == workerPhaseWaitingForAgent && result.RequeueAfter != agentRequeueInterval).To(BeFalse(), "requeue = %v, want %v", result.RequeueAfter, agentRequeueInterval)
		})
	}
})

var _ = It("does not approve an Agent that is already terminating", func() {
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
	agent := agentPhaseFixture("worker", false)
	agent.SetFinalizers([]string{"test.finalizer"})
	deletionTime := metav1.Now()
	agent.SetDeletionTimestamp(&deletionTime)
	worker := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	c := clientfake.NewClientBuilder().WithObjects(agent).Build()
	r := &Reconciler{Client: c, apiReader: c}

	Expect(r.bindAgent(context.Background(), co, agent, &worker)).To(MatchError(errAgentLeaseChanged))
})

var _ = Describe("Agent binding refuses existing assignments", func() {
	for _, assignment := range []string{"cluster", "namespace", "worker", "label"} {
		It(assignment, func() {
			a := agentPhaseFixture("", false)
			labels := a.GetLabels()
			delete(labels, workerNameLabel)
			if assignment == "worker" {
				labels[workerNameLabel] = "other-worker"
			}
			if assignment == "label" {
				labels[clusterOrderLabel] = "other-cluster"
			}
			a.SetLabels(labels)
			if assignment == "cluster" || assignment == "namespace" {
				name, namespace := "order", "osac"
				if assignment == "cluster" {
					name = "other-cluster"
				} else {
					namespace = "other-namespace"
				}
				_ = unstructured.SetNestedMap(a.Object, map[string]any{jsonNameField: name, "namespace": namespace}, "spec", "clusterDeploymentName")
			}
			c := clientfake.NewClientBuilder().WithObjects(a).Build()
			r := &Reconciler{Client: c, apiReader: c}
			co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
			w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
			// The supplied snapshot is stale; rejection must use the authoritative read.
			stale := agentPhaseFixture("", false)
			before := a.DeepCopy()
			if err := r.bindAgent(context.Background(), co, stale, &w); err == nil {
				Fail("bound an Agent assigned elsewhere")
			}
			got := agentPhaseFixture("", false)
			Expect(c.Get(context.Background(), client.ObjectKeyFromObject(a), got)).To(Succeed())
			Expect(before).To(Equal(got), "modified an Agent assigned elsewhere")
		})
	}
})

type failingAgentPatchClient struct {
	client.Client
	patches  int
	conflict bool
	succeed  bool
}

func (c *failingAgentPatchClient) Patch(ctx context.Context, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
	c.patches++
	if c.succeed {
		return c.Client.Patch(ctx, obj, p, opts...)
	}
	if c.conflict {
		return apierrors.NewConflict(schema.GroupResource{Group: agentGVK.Group, Resource: "agents"}, obj.GetName(), errors.New("test conflict"))
	}
	return errors.New("test patch failure")
}

var _ = DescribeTable("protects ID-less reservations from Agent matching and timeouts", func(kind v1alpha1.WorkerKind) {
	ctx := context.Background()
	r := &Reconciler{recorder: events.NewFakeRecorder(10)}
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", CreationTimestamp: metav1.NewTime(time.Unix(100, 0))}
	w := newWorkerStatus("standard", "standard", "worker", "", workerPhaseWaitingForAgent)
	w.Kind = kind
	co.Status.Workers = []v1alpha1.WorkerStatus{w}
	got := r.checkAgentRegistrationTimeout(ctx, co, co.Status.Workers, nil, w.AttemptStartedAt.Add(r.registrationTimeout()+time.Second))
	Expect(got[0]).To(Equal(w), "timeout changed a reservation")
	a := agentPhaseFixture("", false)
	Expect(unstructured.SetNestedSlice(a.Object, []any{map[string]any{"macAddress": "aa"}}, "status", "inventory", "interfaces")).To(Succeed())
	associations := matchUnboundAgents(co, []unstructured.Unstructured{*a}, co.Status.Workers,
		map[string][]string{w.Name: {"aa"}})
	Expect(associations).NotTo(HaveKey(w.Name))
},
	Entry("bare metal", v1alpha1.WorkerKindBareMetalInstance),
	Entry("virtual machine", v1alpha1.WorkerKindComputeInstance),
)

var _ = Describe("Agent binding failure handling", func() {
	for _, conflict := range []bool{false, true} {
		It(map[bool]string{false: "patch failure", true: "exhausted conflicts"}[conflict], func() {
			a := agentPhaseFixture("", false)
			_ = unstructured.SetNestedSlice(a.Object, []any{map[string]any{"macAddress": "aa:bb:cc:dd:ee:ff"}}, "status", "inventory", "interfaces")
			c := &failingAgentPatchClient{Client: clientfake.NewClientBuilder().WithObjects(a).Build(), conflict: conflict}
			recorder := events.NewFakeRecorder(10)
			r := &Reconciler{Client: c, recorder: recorder}
			co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", CreationTimestamp: metav1.Now()}
			w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
			got, res, err := reconcileAgentStage(r, co, []v1alpha1.WorkerStatus{w}, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*a}}, map[string][]string{w.Name: {"aa:bb:cc:dd:ee:ff"}})
			Expect(err).To(HaveOccurred(), "binding failure was hidden")
			Expect(got).To(BeEmpty(), "failed bind returned stale worker state: %+v, %+v", got, res)
			Expect(res.IsZero()).To(BeTrue(), "failed bind returned stale worker state: %+v, %+v", got, res)
			Expect(c.patches).To(Equal(1), "bind patches=%d, want one", c.patches)
			Expect(recorder.Events).To(BeEmpty(), "failed bind emitted %d events", len(recorder.Events))
		})
	}
})

// A worker that expires before binding must not lose its timeout transition
// when a later worker's bind fails without changing that worker's own status.
var _ = It("persists a timeout transition when a later bind fails", func() {
	a := agentPhaseFixture("", false)
	_ = unstructured.SetNestedSlice(a.Object, []any{
		map[string]any{"macAddress": "aa:bb:cc:dd:ee:ff"},
	}, "status", "inventory", "interfaces")
	c := &failingAgentPatchClient{Client: clientfake.NewClientBuilder().WithObjects(a).Build()}
	r := &Reconciler{
		Client: c, recorder: events.NewFakeRecorder(10),
	}
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", CreationTimestamp: metav1.Now()}
	expired := newWorkerStatus("standard", "standard", "worker-a", "worker-a-id", workerPhaseWaitingForAgent)
	started := metav1.NewTime(time.Now().Add(-DefaultAgentRegistrationTimeout - time.Minute))
	expired.AttemptStartedAt = &started
	binding := newWorkerStatus("standard", "standard", "worker-b", "worker-b-id", workerPhaseWaitingForAgent)
	observation := agentObservation(r, co, []v1alpha1.WorkerStatus{binding}, map[string][]string{binding.Name: {"aa:bb:cc:dd:ee:ff"}})
	observation.agents = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*a}}

	got, res, err := r.reconcileObservedAgents(context.Background(), co,
		[]v1alpha1.WorkerStatus{expired, binding}, observation)
	Expect(err).NotTo(HaveOccurred(), "a timeout transition was discarded by a later bind failure")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
	Expect(got[0].Phase).To(Equal(workerPhaseFailed))
	Expect(got[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout))
	Expect(got[1].Phase).To(Equal(workerPhaseWaitingForAgent))
	Expect(c.patches).To(Equal(1), "bind patches=%d, want one", c.patches)
})

var _ = It("restarts Agent reconciliation after an optimistic binding conflict", func() {
	ctx := context.Background()
	a := agentPhaseFixture("", false)
	a.SetUID("agent-v1")
	_ = unstructured.SetNestedSlice(a.Object, []any{map[string]any{"macAddress": "aa"}}, "status", "inventory", "interfaces")
	base := clientfake.NewClientBuilder().WithObjects(a).Build()
	patchClient := &failingAgentPatchClient{Client: base, conflict: true}
	r := &Reconciler{Client: patchClient, apiReader: base, recorder: events.NewFakeRecorder(10)}
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
	w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	observed := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*a}}
	workers, result, err := reconcileAgentStage(r, co, []v1alpha1.WorkerStatus{w}, observed, map[string][]string{w.Name: {"aa"}})
	Expect(apierrors.IsConflict(err)).To(BeTrue(), "first invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(result.IsZero()).To(BeTrue(), "first invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(workers).To(BeNil(), "first invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(patchClient.patches).To(Equal(1), "agent patches=%d, want 1", patchClient.patches)
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(agentGVK)
	Expect(base.Get(ctx, client.ObjectKeyFromObject(a), current)).To(Succeed())
	Expect(current.GetLabels()[workerNameLabel]).To(Equal(""), "conflicted invocation took over the Agent")

	patchClient.conflict = false
	patchClient.succeed = true
	workers, result, err = reconcileAgentStage(r, co, []v1alpha1.WorkerStatus{w}, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*current}}, map[string][]string{w.Name: {"aa"}})
	Expect(err).NotTo(HaveOccurred(), "fresh invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(result.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter),
		"fresh invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(workers).To(HaveLen(1), "fresh invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(workers[0].Phase).To(Equal(workerPhaseBinding), "fresh invocation: workers=%+v result=%+v err=%v", workers, result, err)
	Expect(patchClient.patches).To(Equal(2), "agent patches=%d after restart, want 2", patchClient.patches)
})

var _ = It("binds a later CaaS worker after an earlier Agent patch fails", func() {
	ctx := context.Background()
	readyAt := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
		Status: v1alpha1.ClusterOrderStatus{Conditions: []metav1.Condition{{
			Type:               string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
			Status:             metav1.ConditionTrue,
			LastTransitionTime: readyAt,
		}}},
	}
	workers := []v1alpha1.WorkerStatus{
		newWorkerStatus("standard", "standard", "worker-a", "bmi-a", workerPhaseWaitingForAgent),
		newWorkerStatus("standard", "standard", "worker-b", "bmi-b", workerPhaseWaitingForAgent),
	}
	macs := map[string][]string{
		"worker-a": {"02:00:00:00:00:01"},
		"worker-b": {"02:00:00:00:00:02"},
	}
	agents := make([]client.Object, 0, len(workers))
	bmis := make([]*privatev1.BareMetalInstance, 0, len(workers))
	observed := &unstructured.UnstructuredList{}
	for i := range workers {
		w := &workers[i]
		id := w.Instance.ID
		a := agentPhaseFixture("", false)
		a.SetName(w.Name + "-agent")
		a.SetUID(types.UID(a.GetName() + "-uid"))
		Expect(unstructured.SetNestedSlice(a.Object, []any{
			map[string]any{"macAddress": macs[w.Name][0]},
		}, "status", "inventory", "interfaces")).To(Succeed())
		w.Agent = &v1alpha1.WorkerAgentReference{Name: a.GetName(), UID: string(a.GetUID())}
		agents = append(agents, a)
		observed.Items = append(observed.Items, *a)
		bmis = append(bmis, privatev1.BareMetalInstance_builder{
			Id: id,
			Status: privatev1.BareMetalInstanceStatus_builder{
				Conditions: []*privatev1.BareMetalInstanceCondition{
					privatev1.BareMetalInstanceCondition_builder{
						Type:   privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
						Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					}.Build(),
					privatev1.BareMetalInstanceCondition_builder{
						Type:               privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
						Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						LastTransitionTime: timestamppb.New(readyAt.Time),
					}.Build(),
				},
			}.Build(),
		}.Build())
	}
	firstAgentKey := client.ObjectKeyFromObject(agents[0])
	bindErr := errors.New("first Agent patch failed")
	c := clientfake.NewClientBuilder().WithObjects(agents...).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetObjectKind().GroupVersionKind() == agentGVK && client.ObjectKeyFromObject(obj) == firstAgentKey {
				return bindErr
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r := &Reconciler{
		Client: c, apiReader: c, recorder: events.NewFakeRecorder(10),
	}
	getAgent := func(key client.ObjectKey) *unstructured.Unstructured {
		GinkgoHelper()
		a := &unstructured.Unstructured{}
		a.SetGroupVersionKind(agentGVK)
		Expect(c.Get(ctx, key, a)).To(Succeed())
		return a
	}
	firstWorkerBefore := workers[0].DeepCopy()
	firstAgentBefore := getAgent(firstAgentKey)

	bound, err := r.matchAndBindAgents(ctx, co, observed, workers, macs, indexWorkerBMIs(r, co, bmis))

	Expect(err).To(MatchError(bindErr))
	Expect(workers[0]).To(Equal(*firstWorkerBefore))
	Expect(getAgent(firstAgentKey)).To(Equal(firstAgentBefore))
	Expect(bound).To(Equal(1), "the second worker should bind in the same pass")
	Expect(workers[1].Phase).To(Equal(workerPhaseBinding))
	secondAgent := getAgent(client.ObjectKeyFromObject(agents[1]))
	approved, _, err := unstructured.NestedBool(secondAgent.Object, "spec", "approved")
	Expect(err).NotTo(HaveOccurred())
	Expect(approved).To(BeTrue())
	Expect(secondAgent.GetLabels()).To(HaveKeyWithValue(workerNameLabel, workers[1].Name))
	Expect(secondAgent.GetLabels()).To(HaveKeyWithValue(agentBareMetalRoleLabel, literalTrue))
})

var _ = It("keeps an Agent identity error ahead of an earlier read failure", func() {
	ctx := context.Background()
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
	workers := []v1alpha1.WorkerStatus{
		newWorkerStatus("standard", "standard", "worker-a", "bmi-a", workerPhaseWaitingForAgent),
		newWorkerStatus("standard", "standard", "worker-b", "bmi-b", workerPhaseWaitingForAgent),
	}
	first := agentPhaseFixture("", false)
	first.SetName("agent-a")
	first.SetUID("agent-a-uid")
	Expect(unstructured.SetNestedSlice(first.Object, []any{map[string]any{"macAddress": "aa"}}, "status", "inventory", "interfaces")).To(Succeed())
	second := agentPhaseFixture("", false)
	second.SetName("agent-b")
	second.SetUID("agent-b-uid")
	Expect(unstructured.SetNestedSlice(second.Object, []any{map[string]any{"macAddress": "bb"}}, "status", "inventory", "interfaces")).To(Succeed())
	Expect(unstructured.SetNestedMap(second.Object, map[string]any{"name": "another-cluster", "namespace": co.Namespace}, "spec", "clusterDeploymentName")).To(Succeed())
	readErr := errors.New("Agent read failed")
	c := clientfake.NewClientBuilder().WithObjects(first, second).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == first.GetName() {
				return readErr
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	r := &Reconciler{Client: c, apiReader: c, recorder: events.NewFakeRecorder(10)}
	observed := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*first, *second}}

	bound, err := r.matchAndBindAgents(ctx, co, observed, workers, map[string][]string{"worker-a": {"aa"}, "worker-b": {"bb"}}, nil)

	Expect(bound).To(BeZero())
	Expect(err).To(MatchError(ContainSubstring("bound to another cluster deployment")))
	Expect(isWorkerReadError(err)).To(BeFalse())
	Expect(workers[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	Expect(workers[1].Phase).To(Equal(workerPhaseWaitingForAgent))
})

var _ = It("rejects ambiguous MAC associations in both directions", func() {
	ctx := context.Background()
	makeAgent := func(name, mac, assigned string) *unstructured.Unstructured {
		agent := agentPhaseFixture(assigned, false)
		agent.SetName(name)
		agent.SetUID(types.UID(name + "-uid"))
		_ = unstructured.SetNestedSlice(agent.Object, []any{
			map[string]any{"macAddress": mac},
		}, "status", "inventory", "interfaces")
		return agent
	}
	worker := func(name, bmiID string) v1alpha1.WorkerStatus {
		return newWorkerStatus("standard", "standard", name, bmiID, workerPhaseWaitingForAgent)
	}
	for _, tc := range []struct {
		name    string
		agents  []*unstructured.Unstructured
		workers []v1alpha1.WorkerStatus
		macs    map[string][]string
	}{
		{
			name:    "one Agent matches several workers",
			agents:  []*unstructured.Unstructured{makeAgent("agent-0", "aa", "")},
			workers: []v1alpha1.WorkerStatus{worker("w-0", "bmi-0"), worker("w-1", "bmi-1")},
			macs:    map[string][]string{"w-0": {"aa"}, "w-1": {"aa"}},
		},
		{
			name:    "several Agents match one worker",
			agents:  []*unstructured.Unstructured{makeAgent("agent-0", "aa", ""), makeAgent("agent-1", "aa", "")},
			workers: []v1alpha1.WorkerStatus{worker("w-0", "bmi-0")},
			macs:    map[string][]string{"w-0": {"aa"}},
		},
		{
			name:    "assigned Agent is never a MAC fallback",
			agents:  []*unstructured.Unstructured{makeAgent("agent-0", "aa", "other-worker")},
			workers: []v1alpha1.WorkerStatus{worker("w-0", "bmi-0")},
			macs:    map[string][]string{"w-0": {"aa"}},
		},
	} {
		By(tc.name)
		func() {
			objects := make([]client.Object, 0, len(tc.agents))
			for _, agent := range tc.agents {
				objects = append(objects, agent)
			}
			c := clientfake.NewClientBuilder().WithObjects(objects...).Build()
			r := &Reconciler{
				Client: c, apiReader: c, recorder: events.NewFakeRecorder(10),
			}
			co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
			observed := &unstructured.UnstructuredList{}
			for _, agent := range tc.agents {
				observed.Items = append(observed.Items, *agent)
			}
			workers := append([]v1alpha1.WorkerStatus(nil), tc.workers...)

			bound, err := r.matchAndBindAgents(ctx, co, observed, workers, tc.macs, nil)
			Expect(err).ToNot(HaveOccurred(), "unexpected error: %v", err)
			Expect(bound).To(BeZero(), "ambiguous MAC evidence bound %d workers, want none", bound)
			for _, w := range workers {
				Expect(w.Phase).To(Equal(workerPhaseWaitingForAgent), "worker %s advanced to %s under ambiguous evidence", w.Name, w.Phase)
			}
			for _, agent := range tc.agents {
				got := &unstructured.Unstructured{}
				got.SetGroupVersionKind(agentGVK)
				Expect(c.Get(ctx, client.ObjectKeyFromObject(agent), got)).To(Succeed())
				if assigned := got.GetLabels()[workerNameLabel]; assigned != agent.GetLabels()[workerNameLabel] {
					Fail(fmt.Sprintf("Agent %s was reassigned to %q", agent.GetName(), assigned))
				}
			}
		}()
	}
})

var _ = It("recovers Agent binding after an interrupted status write", func() {
	ctx := context.Background()
	a := agentPhaseFixture("", false)
	_ = unstructured.SetNestedSlice(a.Object, []any{map[string]any{"macAddress": "aa"}}, "status", "inventory", "interfaces")
	c := clientfake.NewClientBuilder().WithObjects(a).Build()
	recorder := events.NewFakeRecorder(10)
	r := &Reconciler{Client: c, recorder: recorder}
	w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", Status: v1alpha1.ClusterOrderStatus{Workers: []v1alpha1.WorkerStatus{w}}}
	histogram := workerCorrelationDuration.WithLabelValues(tenantOf(co), workerTypeBareMetal, w.InstanceType)
	before := &dto.Metric{}
	Expect(histogram.(interface{ Write(*dto.Metric) error }).Write(before)).To(Succeed())
	agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*a}}
	bound, res, err := reconcileAgentStage(r, co, co.Status.Workers, agents, map[string][]string{w.Name: {"aa"}})
	Expect(err).NotTo(HaveOccurred(), "binding: %+v %+v %v", bound, res, err)
	Expect(bound[0].Phase).To(Equal(workerPhaseBinding), "binding: %+v %+v %v", bound, res, err)
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter), "binding: %+v %+v %v", bound, res, err)
	// Simulate a crash: discard bound worker status, retaining only the Agent patch.
	Expect(c.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
	agents.Items = []unstructured.Unstructured{*a}
	recovered, res, err := reconcileAgentStage(r, co, co.Status.Workers, agents, map[string][]string{w.Name: {"aa"}})
	Expect(err).NotTo(HaveOccurred(), "status repair: %+v %+v %v", recovered, res, err)
	Expect(recovered[0].Phase).To(Equal(workerPhaseBinding), "status repair: %+v %+v %v", recovered, res, err)
	Expect(res.IsZero()).To(BeTrue(), "status repair: %+v %+v %v", recovered, res, err)
	Expect(recovered[0].Instance).To(Equal(w.Instance), "status repair changed BMI identity")
	after := &dto.Metric{}
	Expect(histogram.(interface{ Write(*dto.Metric) error }).Write(after)).To(Succeed())
	if delta := after.GetHistogram().GetSampleCount() - before.GetHistogram().GetSampleCount(); delta != 1 {
		Fail(fmt.Sprintf("correlation observations = %d, want 1", delta))
	}
	Expect(recorder.Events).To(HaveLen(1), "binding events = %d, want 1", len(recorder.Events))
})

var _ = It("starts a new worker's timeout independently of the parent order's age", func() {
	oldOrder := metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	recent := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	w.AttemptStartedAt = &recent
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac", CreationTimestamp: oldOrder,
		Status: v1alpha1.ClusterOrderStatus{Workers: []v1alpha1.WorkerStatus{w}},
	}
	r := &Reconciler{recorder: events.NewFakeRecorder(10)}
	got, res, err := reconcileAgentStage(r, co, co.Status.Workers, &unstructured.UnstructuredList{}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "new worker on old order inherited parent age: %+v result=%+v", got[0], res)
	Expect(res.RequeueAfter).To(Equal(agentRequeueInterval), "new worker on old order inherited parent age: %+v result=%+v", got[0], res)
})

// An old failure timestamp is not reused
// as the next attempt's registration origin, so retry backoff is not counted
// against the fresh attempt.
var _ = It("excludes retry backoff from the attempt timeout", func() {
	oldFailure := metav1.NewTime(time.Now().Add(-2 * time.Hour).Truncate(time.Second))
	recent := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	w.LastFailureTime = &oldFailure
	w.LastFailureReason = eventReasonAgentRegistrationTimeout
	w.AttemptStartedAt = &recent
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Status: v1alpha1.ClusterOrderStatus{Workers: []v1alpha1.WorkerStatus{w}},
	}
	r := &Reconciler{recorder: events.NewFakeRecorder(10)}
	got, res, err := reconcileAgentStage(r, co, co.Status.Workers, &unstructured.UnstructuredList{}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "retry attempt inherited backoff failure age: %+v result=%+v", got[0], res)
	Expect(res.RequeueAfter).To(Equal(agentRequeueInterval), "retry attempt inherited backoff failure age: %+v result=%+v", got[0], res)
})

// A fixed policy clock makes exact, just-before and
// just-after boundaries are evaluated without sleeps.
var _ = It("applies inclusive timeout, retry and healthy-reset clock boundaries", func() {
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	origin := metav1.NewTime(base)
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac"}
	timeoutWorker := func() v1alpha1.WorkerStatus {
		w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
		w.AttemptStartedAt = &origin
		return w
	}
	for _, tt := range []struct {
		name string
		now  time.Time
		want string
	}{
		{"just before timeout", base.Add(DefaultAgentRegistrationTimeout - time.Second), workerPhaseWaitingForAgent},
		{"exact timeout", base.Add(DefaultAgentRegistrationTimeout), workerPhaseFailed},
		{"just after timeout", base.Add(DefaultAgentRegistrationTimeout + time.Second), workerPhaseFailed},
	} {
		By(tt.name)
		func() {
			r := &Reconciler{recorder: events.NewFakeRecorder(10)}
			got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{timeoutWorker()}, nil, tt.now)
			Expect(got[0].Phase).To(Equal(tt.want), "phase=%s want %s", got[0].Phase, tt.want)
		}()
	}

	due := metav1.NewTime(base.Add(time.Minute))
	retry := v1alpha1.WorkerStatus{Phase: workerPhaseFailed, NextRetryTime: &due}
	Expect(isRetryDue(retry, base)).To(BeFalse(), "retry due boundary is not inclusive of the deadline")
	Expect(isRetryDue(retry, due.Time)).To(BeTrue(), "retry due boundary is not inclusive of the deadline")
	Expect(isRetryDue(retry, due.Time.Add(time.Second))).To(BeTrue(), "retry due boundary is not inclusive of the deadline")
	Expect(isRetryDue(v1alpha1.WorkerStatus{Phase: workerPhaseFailed}, base)).To(BeTrue(), "nil retry deadline must be due")

	ready := newWorkerStatus("standard", "standard", "ready", "ready-id", workerPhaseReady)
	ready.AttemptCount = 1
	ready.RetryCount = 1
	ready.ReadySince = &origin
	for _, tt := range []struct {
		name string
		now  time.Time
		want int32
	}{
		{"just before healthy threshold", base.Add(minHealthyDuration - time.Second), 1},
		{"exact healthy threshold", base.Add(minHealthyDuration), 1},
		{"just after healthy threshold", base.Add(minHealthyDuration + time.Second), 1},
	} {
		By(tt.name)
		func() {
			workers := []v1alpha1.WorkerStatus{ready}
			resetHealthyWorkers(ctrllog.FromContext(context.Background()), co, workers, tt.now)
			Expect(workers[0].AttemptCount).To(Equal(tt.want), "attemptCount=%d want %d", workers[0].AttemptCount, tt.want)
			wantRetryCount := int32(0)
			if tt.name == "just before healthy threshold" {
				wantRetryCount = 1
			}
			Expect(workers[0].RetryCount).To(Equal(wantRetryCount),
				"retryCount=%d want %d", workers[0].RetryCount, wantRetryCount)
		}()
	}
})

var _ = It("honours a custom AgentRegistrationTimeout", func() {
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	origin := metav1.NewTime(base)
	co := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{Name: "order", Namespace: "osac"}}
	worker := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	worker.AttemptStartedAt = &origin
	r := &Reconciler{recorder: events.NewFakeRecorder(10), AgentRegistrationTimeout: 5 * time.Minute}
	Expect(r.registrationTimeout()).To(Equal(5 * time.Minute))

	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{worker}, nil, base.Add(5*time.Minute-time.Second))
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	got = r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{worker}, nil, base.Add(5*time.Minute))
	Expect(got[0].Phase).To(Equal(workerPhaseFailed))
	Expect(got[0].LastFailureMessage).To(ContainSubstring("5m0s"))

	for _, v := range []time.Duration{0, -time.Minute} {
		zero := &Reconciler{AgentRegistrationTimeout: v}
		Expect(zero.registrationTimeout()).To(Equal(DefaultAgentRegistrationTimeout), "value %v must fall back to the default window", v)
	}
})

var _ = It("records Agent timeout and readiness observations once", func() {
	recorder := events.NewFakeRecorder(10)
	r := &Reconciler{recorder: recorder}
	fixed := metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	w := newWorkerStatus("standard", "standard", "worker", "id", workerPhaseWaitingForAgent)
	w.AttemptStartedAt = &fixed
	co := &v1alpha1.ClusterOrder{Name: "order", Namespace: "osac", CreationTimestamp: fixed, Status: v1alpha1.ClusterOrderStatus{Workers: []v1alpha1.WorkerStatus{w}}}
	failures := workerProvisioningFailures.WithLabelValues(tenantOf(co), workerTypeBareMetal, w.InstanceType)
	beforeFailures := testutil.ToFloat64(failures)
	got, res, err := reconcileAgentStage(r, co, co.Status.Workers, &unstructured.UnstructuredList{}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(got[0].Phase).To(Equal(workerPhaseFailed), "incorrect timeout: %+v, %+v", got, res)
	Expect(got[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout), "incorrect timeout: %+v, %+v", got, res)
	Expect(res.IsZero()).To(BeTrue(), "incorrect timeout: %+v, %+v", got, res)
	co.Status.Workers = got
	got, _, err = reconcileAgentStage(r, co, got, &unstructured.UnstructuredList{}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(got[0].Phase).To(Equal(workerPhaseFailed), "repeated observation resurrected failed worker")
	Expect(recorder.Events).To(HaveLen(1), "timeout events = %d, want 1", len(recorder.Events))
	if delta := testutil.ToFloat64(failures) - beforeFailures; delta != 1 {
		Fail(fmt.Sprintf("failure metric delta = %v, want 1", delta))
	}
	// A recent attempt origin must not time out even with stale failure history:
	// the failure timestamp is not the registration clock.
	recent := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	w.AttemptStartedAt = &recent
	w.LastFailureTime = &fixed
	co.Status.Workers = []v1alpha1.WorkerStatus{w}
	got, res, err = reconcileAgentStage(r, co, co.Status.Workers, &unstructured.UnstructuredList{}, nil)
	Expect(err).NotTo(HaveOccurred(), "recent retry timed out: %+v, %+v, %v", got, res, err)
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "recent retry timed out: %+v, %+v, %v", got, res, err)
	Expect(res.RequeueAfter).To(Equal(agentRequeueInterval), "recent retry timed out: %+v, %+v, %v", got, res, err)
	// Newly installed Binding workers emit readiness once; ReadySince is initialized.
	w.Phase = workerPhaseBinding
	beforeMetric := &dto.Metric{}
	histogram := workerProvisioningDuration.WithLabelValues(tenantOf(co), workerTypeBareMetal, w.InstanceType)
	Expect(histogram.(interface{ Write(*dto.Metric) error }).Write(beforeMetric)).To(Succeed())
	agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agentPhaseFixture(w.Name, true)}}
	got, _, err = reconcileAgentStage(r, co, []v1alpha1.WorkerStatus{w}, agents, nil)
	Expect(err).NotTo(HaveOccurred(), "missing readiness: %+v, %v", got, err)
	Expect(got[0].ReadySince).NotTo(BeNil(), "missing readiness: %+v, %v", got, err)
	since := got[0].ReadySince.DeepCopy()
	got, _, err = reconcileAgentStage(r, co, got, agents, nil)
	Expect(err).NotTo(HaveOccurred(), "duplicate readiness or timestamp reset: %+v, %v, events=%d", got, err, len(recorder.Events))
	Expect(got[0].ReadySince.Equal(since)).To(BeTrue(), "duplicate readiness or timestamp reset: %+v, %v, events=%d", got, err, len(recorder.Events))
	Expect(recorder.Events).To(HaveLen(2), "duplicate readiness or timestamp reset: %+v, %v, events=%d", got, err, len(recorder.Events))
	afterMetric := &dto.Metric{}
	Expect(histogram.(interface{ Write(*dto.Metric) error }).Write(afterMetric)).To(Succeed())
	if delta := afterMetric.GetHistogram().GetSampleCount() - beforeMetric.GetHistogram().GetSampleCount(); delta != 1 {
		Fail(fmt.Sprintf("readiness observations = %d, want 1", delta))
	}
})

var _ = It("enforces a stored registration deadline while publication is unready", func() {
	fixed := metav1.NewTime(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	deadline := metav1.NewTime(fixed.Add(DefaultAgentRegistrationTimeout))
	w := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseWaitingForAgent)
	w.RegistrationDeadline = &deadline
	co := &v1alpha1.ClusterOrder{
		Name: "caas-order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
		Status: v1alpha1.ClusterOrderStatus{
			// The deadline was derived from ready prerequisites earlier; a later
			// regression must not stop it counting and hold the host forever.
			Conditions: []metav1.Condition{{
				Type:   string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
				Status: metav1.ConditionFalse,
			}},
		},
	}
	r := &Reconciler{recorder: events.NewFakeRecorder(10), NetworkingProvisioningEnabled: true}
	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{w}, nil, deadline.Time)
	Expect(got[0].Phase).To(Equal(workerPhaseFailed), "a stored deadline must expire without publication: %+v", got[0])
	Expect(got[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout))
})

// A proof read failure must not suspend a stored deadline: the worker would
// otherwise stay WaitingForAgent and keep its host for as long as the read
// keeps failing. Other workers must still get their proved extensions.
var _ = It("enforces stored deadlines and keeps proved extensions when a proof read fails", func() {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, worker, observation := workerNetworkProofFixture(now)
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
	expired := metav1.NewTime(time.Now().Add(-time.Minute))
	blocked := newWorkerStatus("standard", "standard", "blocked", "unreadable-id", workerPhaseWaitingForAgent)
	blocked.RegistrationDeadline = &expired
	observation.instances[blocked.Kind].gets[blocked.Instance.ID] = instanceGetResult{err: errors.New("fulfillment unavailable")}
	worker.Name = "ready-worker"
	r.recorder = events.NewFakeRecorder(10)

	got, res, err := r.reconcileObservedAgents(context.Background(), co,
		[]v1alpha1.WorkerStatus{blocked, worker}, observation)
	Expect(err).NotTo(HaveOccurred(), "the durable deadline boundary was lost to the proof error")
	Expect(got[0].Phase).To(Equal(workerPhaseFailed), "proof failure suspended the stored deadline: %+v", got[0])
	Expect(got[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout))
	Expect(got[1].RegistrationDeadline).NotTo(BeNil(), "one worker's proof failure starved another's extension")
	Expect(res.RequeueAfter).To(Equal(workerBoundaryRequeue().RequeueAfter))
})

var _ = It("surfaces a proof read failure when no stored deadline expires", func() {
	proofFailure := errors.New("fulfillment unavailable")
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	r, co, _, observation := workerNetworkProofFixture(now)
	co.Spec.SupportsAutomaticCaaSEndpoints = true
	co.Status.Conditions = []metav1.Condition{{
		Type:   string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(now),
	}}
	future := metav1.NewTime(time.Now().Add(time.Hour))
	w := newWorkerStatus("standard", "standard", "waiting", "unreadable-id", workerPhaseWaitingForAgent)
	w.RegistrationDeadline = &future
	observation.instances[w.Kind].gets[w.Instance.ID] = instanceGetResult{err: proofFailure}

	got, _, err := r.reconcileObservedAgents(context.Background(), co, []v1alpha1.WorkerStatus{w}, observation)
	Expect(err).To(MatchError(proofFailure), "a still-valid deadline must surface the read failure for retry")
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent))
})

var _ = It("observes Agents before selecting slots and classifying stale ignition", func() {
	_, _, co := nodeSetHarness("order", nodeRequest("standard", 1))
	co.Annotations = map[string]string{infraEnvUIDAnnotation: "old"}
	co.Status.Workers = []v1alpha1.WorkerStatus{
		newWorkerStatus("standard", "standard", "installed", "id-1", workerPhaseWaitingForAgent),
		newWorkerStatus("standard", "standard", "missing", "id-2", workerPhaseReady),
	}
	co.Status.Workers[0].Agent = &v1alpha1.WorkerAgentReference{Name: "agent", UID: "agent-uid"}
	agents := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agentPhaseFixture("installed", true)}}
	for i := range agents.Items {
		agents.Items[i].SetNamespace(co.Namespace)
	}
	projected, err := projectAgentWorkerPhases(co, co.Status.Workers, agents)
	Expect(err).NotTo(HaveOccurred())
	co.Status.Workers = projected
	plan := planWorkerSlots(co)
	Expect(plan.selected).To(HaveLen(1), "incorrect early retention: %+v", plan)
	Expect(plan.selected[0].Name).To(Equal("installed"), "incorrect early retention: %+v", plan)
	co.Status.Workers = classifyStaleIgnition(co, "new")
	Expect(co.Status.Workers[0].Phase).To(Equal(workerPhaseReady), "incorrect stale ignition classification: %+v", co.Status.Workers)
	Expect(co.Status.Workers[1].Phase).To(Equal(workerPhaseFailed), "incorrect stale ignition classification: %+v", co.Status.Workers)
})

// A host that presented an Agent must keep its reservation: the remaining
// blocker is a cluster-side binding prerequisite that another host cannot fix.
var _ = It("keeps the reserved host when an observed Agent cannot bind before the bound", func() {
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	expired := metav1.NewTime(fixed.Add(-time.Minute))
	started := metav1.NewTime(fixed.Add(-time.Hour))
	w := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseWaitingForAgent)
	w.RegistrationDeadline = &expired
	w.AttemptStartedAt = &started
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
	}
	agent := agentPhaseFixture("", false)
	_ = unstructured.SetNestedSlice(agent.Object, []any{
		map[string]any{"macAddress": "aa:bb:cc:dd:ee:ff"},
	}, "status", "inventory", "interfaces")
	recorder := events.NewFakeRecorder(10)
	r := &Reconciler{recorder: recorder}
	observation := agentObservation(r, co, []v1alpha1.WorkerStatus{w}, map[string][]string{w.Name: {"aa:bb:cc:dd:ee:ff"}})
	observation.agents = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*agent}}

	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{w}, observation, fixed)
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "replaced a host that presented an Agent: %+v", got[0])
	Expect(got[0].StallReason).To(Equal(registrationReasonBindingPrerequisitePrefix + "ManagementPublicationPending"))
	Expect(got[0].StalledSince).NotTo(BeNil(), "stall start was not recorded")
	Expect(got[0].LastFailureReason).To(BeEmpty(), "a stall is not a failure")
	Expect(got[0].LastFailureTime).To(BeNil(), "a stall is not a failure")
	Expect(got[0].AttemptCount).To(Equal(w.AttemptCount), "a stall must not consume an attempt")
	Expect(recorder.Events).To(HaveLen(1), "stall events = %d, want 1", len(recorder.Events))

	repeated := r.checkAgentRegistrationTimeout(context.Background(), co, got, observation, fixed.Add(time.Minute))
	Expect(repeated[0].StallReason).To(Equal(got[0].StallReason))
	Expect(repeated[0].StalledSince).To(Equal(got[0].StalledSince), "stall start is not durable")
	Expect(recorder.Events).To(HaveLen(1), "repeated observation re-emitted the stall event")
})

// Prerequisites that never become observable cannot be fixed by a replacement
// either, so the host is retained and the stall is reported once the shared
// registration window elapses.
var _ = It("stalls a worker whose prerequisites never became observable", func() {
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
	}
	recorder := events.NewFakeRecorder(10)
	r := &Reconciler{recorder: recorder}
	observation := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{privatev1.BareMetalInstance_builder{Id: "worker-id"}.Build()})
	observation.agents = &unstructured.UnstructuredList{}

	recent := metav1.NewTime(fixed.Add(-DefaultAgentRegistrationTimeout + time.Minute))
	early := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseWaitingForAgent)
	early.AttemptStartedAt = &recent
	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{early}, observation, fixed)
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent))
	Expect(got[0].StallReason).To(BeEmpty(), "reported a stall before the safety cap: %+v", got[0])

	late := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseWaitingForAgent)
	stale := metav1.NewTime(fixed.Add(-DefaultAgentRegistrationTimeout - time.Minute))
	late.AttemptStartedAt = &stale
	got = r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{late}, observation, fixed)
	Expect(got[0].Phase).To(Equal(workerPhaseWaitingForAgent), "replaced a host that never had an Agent and no observable prerequisites: %+v", got[0])
	Expect(got[0].StallReason).To(Equal(registrationReasonPrerequisitesNotObservable))
	Expect(got[0].StalledSince).NotTo(BeNil())
	Expect(got[0].LastFailureReason).To(BeEmpty(), "a stall is not a failure")
})

// The bound decides replacement, never the stall report: a worker that leaves
// WaitingForAgent by binding must not keep a stale stall.
var _ = It("clears a stall report once the worker leaves the waiting phase", func() {
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	stalled := metav1.NewTime(fixed.Add(-time.Minute))
	w := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseBinding)
	w.StallReason = registrationReasonBindingPrerequisitePrefix + "NetworkProofPending"
	w.StalledSince = &stalled
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
	}
	r := &Reconciler{recorder: events.NewFakeRecorder(10)}
	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{w}, nil, fixed)
	Expect(got[0].StallReason).To(BeEmpty(), "stale stall survived binding: %+v", got[0])
	Expect(got[0].StalledSince).To(BeNil(), "stale stall start survived binding: %+v", got[0])
})

// The only replacement case is a host that never presented itself.
var _ = It("replaces the host when no Agent was observed before the bound", func() {
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	expired := metav1.NewTime(fixed.Add(-time.Minute))
	w := newWorkerStatus("standard", "standard", "worker", "worker-id", workerPhaseWaitingForAgent)
	w.RegistrationDeadline = &expired
	co := &v1alpha1.ClusterOrder{
		Name: "order", Namespace: "osac",
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
	}
	r := &Reconciler{recorder: events.NewFakeRecorder(10)}
	observation := indexWorkerBMIs(r, co, []*privatev1.BareMetalInstance{privatev1.BareMetalInstance_builder{Id: "worker-id"}.Build()})
	observation.agents = &unstructured.UnstructuredList{}
	got := r.checkAgentRegistrationTimeout(context.Background(), co, []v1alpha1.WorkerStatus{w}, observation, fixed)
	Expect(got[0].Phase).To(Equal(workerPhaseFailed))
	Expect(got[0].LastFailureReason).To(Equal(eventReasonAgentRegistrationTimeout))
	Expect(got[0].StallReason).To(BeEmpty(), "a replaced worker must not report a stall: %+v", got[0])
})
