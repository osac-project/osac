/*
Copyright 2026.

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

package controller

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mc "sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

const (
	dstVMName      = "dst-vm"
	dstAPIID       = "dst-api-id"
	dstNamespace   = "dst-workloads"
	dstTenant      = "dst-tenant"
	dstProvision   = "dst-provision"
	dstDeprovision = "dst-deprovision"
	dstPoll        = 2 * time.Second
)

type dstManager struct {
	mcmanager.Manager
	target cluster.Cluster
}

func (m dstManager) GetCluster(_ context.Context, name mc.ClusterName) (cluster.Cluster, error) {
	if name != mcmanager.LocalCluster {
		return nil, fmt.Errorf("unexpected cluster %q", name)
	}
	return m.target, nil
}

type dstCluster struct {
	cluster.Cluster
	cached        client.Client
	authoritative client.Reader
}

func (c dstCluster) GetClient() client.Client    { return c.cached }
func (c dstCluster) GetAPIReader() client.Reader { return c.authoritative }

type dstEvent struct {
	at   time.Time
	name string
	run  func()
}

type dstSimulation struct {
	ctx                  context.Context
	start                time.Time
	clock                *clocktesting.FakeClock
	rng                  *rand.Rand
	events               []dstEvent
	eventsRun            int
	budget               dstBudget
	phase                string
	pendingFaults        map[string]bool
	trace                []string
	store                client.Client
	persistence          *dstPersistence
	target               *dstCluster
	aap                  *dstAAP
	reconciler           *ComputeInstanceReconciler
	key                  client.ObjectKey
	resources            []client.Object
	owner                dstOwner
	evidence             dstOwnershipEvidence
	checkpoint           func(dstCheckpoint)
	controllerEpoch      int
	provisionAccepted    bool
	ready                bool
	deleted              bool
	retryDelay           time.Duration
	removeResourcesAfter time.Duration
}

func newDSTSimulation(ctx context.Context, scenario string, seed uint64, revision string) *dstSimulation {
	GinkgoHelper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{v1alpha1.AddToScheme, corev1.AddToScheme, kubevirtv1.AddToScheme} {
		Expect(add(scheme)).To(Succeed())
	}
	dvGVK := dataVolumeListGVK
	dvGVK.Kind = "DataVolume"
	scheme.AddKnownTypeWithName(dvGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(dataVolumeListGVK, &unstructured.UnstructuredList{})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ci := &v1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{
		Namespace: "dst-control", Name: dstVMName, UID: types.UID("dst-compute-uid"),
		Labels:      map[string]string{osacComputeInstanceIDLabel: dstAPIID},
		Annotations: map[string]string{osacTenantKey: dstTenant},
	}}
	tenant := &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Namespace: ci.Namespace, Name: dstTenant},
		Status:     v1alpha1.TenantStatus{Phase: v1alpha1.TenantPhaseReady, Namespace: dstNamespace},
	}
	tenant.SetStatusCondition(v1alpha1.TenantConditionClusterStorageReady, metav1.ConditionTrue, "Ready", "")
	sentinels := []client.Object{
		&corev1.Secret{ObjectMeta: dstSentinelMeta("dst-secret", "dst-sentinel-secret")},
		&kubevirtv1.VirtualMachine{ObjectMeta: dstSentinelMeta(dstVMName, "dst-sentinel-vm")},
	}
	// The plain tracker avoids apply-field handling of KubeVirt uint64 fields.
	tracker := clienttesting.NewObjectTracker(scheme, serializer.NewCodecFactory(scheme).UniversalDecoder())
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjectTracker(tracker).
		WithStatusSubresource(ci, tenant).
		WithIndex(&v1alpha1.ExternalIPAttachment{}, autoExternalIPAttachmentOwnerIndexField, func(obj client.Object) []string {
			return autoExternalIPAttachmentOwnerIndexValues(obj.(*v1alpha1.ExternalIPAttachment))
		}).
		WithObjects(ci, tenant).WithObjects(sentinels...).Build()
	provider := &dstAAP{wlFakeAAP: newWLFakeAAP(), operations: make(map[int]*dstOperation)}
	clock := clocktesting.NewFakeClock(start)
	persistence := &dstPersistence{Client: store}
	target := &dstCluster{cached: store, authoritative: store}
	sim := &dstSimulation{
		ctx: ctx, start: start, budget: dstDefaultBudget, pendingFaults: make(map[string]bool), removeResourcesAfter: 3 * time.Second, clock: clock, rng: rand.New(rand.NewPCG(seed, 0)),
		store: store, persistence: persistence, target: target, aap: provider, key: client.ObjectKeyFromObject(ci),
		owner:    dstOwner{apiID: dstAPIID, uid: ci.UID, tenant: dstTenant},
		evidence: dstOwnershipEvidence{settled: make(map[int]bool), removed: make(map[types.UID]bool)},
	}
	sim.record("scenario=%s seed=%d revision=%s providerNetworking=false poll=%s maxEvents=%d maxVirtualTime=%s instance=%s uid=%s apiID=%s",
		scenario, seed, revision, dstPoll, sim.budget.maxEvents, sim.budget.maxVirtualTime, sim.key, ci.UID, dstAPIID)
	persistence.record = sim.record
	provider.sim = sim
	for _, sentinel := range sentinels {
		Expect(store.Get(ctx, client.ObjectKeyFromObject(sentinel), sentinel)).To(Succeed())
		sim.evidence.sentinels = append(sim.evidence.sentinels, sentinel)
	}
	sim.startController()
	return sim
}

func (s *dstSimulation) startController() {
	s.controllerEpoch++
	s.retryDelay = 0
	engine := networktask.New(s.persistence, s.store, s.aap, networktask.Config{
		Organization: "dst", PollInterval: dstPoll,
	}).WithClock(s.clock)
	s.reconciler = &ComputeInstanceReconciler{
		Client: s.persistence, APIReader: s.store, Scheme: s.store.Scheme(), Recorder: events.NewFakeRecorder(100),
		mgr: dstManager{target: s.target}, Engine: engine, ProvisionTemplate: dstProvision, DeprovisionTemplate: dstDeprovision,
		TenantNamespace: s.key.Namespace, NetworkingNamespace: s.key.Namespace,
		StatusPollInterval: dstPoll, targetCluster: mcmanager.LocalCluster, now: s.clock.Now,
	}
}

func (s *dstSimulation) record(format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf("%s %s", s.clock.Since(s.start), fmt.Sprintf(format, args...)))
}

func (s *dstSimulation) traceText() string { return strings.Join(s.trace, "\n") }

func (s *dstSimulation) fail(format string, args ...any) {
	GinkgoHelper()
	Fail(fmt.Sprintf("%s\ntrace:\n%s", fmt.Sprintf(format, args...), s.traceText()))
}

func (s *dstSimulation) schedule(delay time.Duration, name string, run func()) {
	s.events = append(s.events, dstEvent{at: s.clock.Now().Add(delay), name: name, run: run})
}

func (s *dstSimulation) drain(afterEvent func()) {
	GinkgoHelper()
	if err := s.runEvents(afterEvent); err != nil {
		s.fail("%s", err)
	}
}

func (s *dstSimulation) runEvents(afterEvent func()) error {
	s.recordPhase()
	for len(s.events) > 0 {
		slices.SortStableFunc(s.events, func(a, b dstEvent) int { return a.at.Compare(b.at) })
		if s.eventsRun >= s.budget.maxEvents {
			return s.budgetFailure("event limit")
		}
		if s.events[0].at.Sub(s.start) > s.budget.maxVirtualTime {
			return s.budgetFailure("virtual time limit")
		}
		tied := 1
		for tied < len(s.events) && s.events[tied].at.Equal(s.events[0].at) {
			tied++
		}
		i := s.rng.IntN(tied)
		e := s.events[i]
		s.events = slices.Delete(s.events, i, i+1)
		s.clock.SetTime(e.at)
		s.eventsRun++
		s.record("event=%s", e.name)
		e.run()
		s.observe()
		afterEvent()
		s.recordPhase()
	}
	if len(s.pendingFaults) != 0 {
		return fmt.Errorf("event queue drained before faults ended: %v", s.outstandingFaults())
	}
	return nil
}

func (s *dstSimulation) reconcile() {
	defer func() {
		if stopped := recover(); stopped != nil {
			if stopped != dstControllerCrash {
				panic(stopped)
			}
			s.record("controller crashed epoch=%d", s.controllerEpoch)
			s.startController()
			s.schedule(0, "reconcile after restart", s.reconcile)
		}
	}()
	epoch := s.controllerEpoch
	result, err := s.reconciler.Reconcile(s.ctx, mcreconcile.Request{
		Request: reconcile.Request{NamespacedName: s.key}, ClusterName: mcmanager.LocalCluster,
	})
	s.record("requeueAfter=%s error=%v", result.RequeueAfter, err)
	s.scheduleRequeue(result, err, func() {
		if epoch == s.controllerEpoch {
			s.reconcile()
		}
	})
}

func (s *dstSimulation) scheduleRequeue(result reconcile.Result, err error, run func()) {
	switch {
	case err != nil:
		if s.retryDelay == 0 {
			s.retryDelay = time.Second
		}
		s.schedule(s.retryDelay, "retry", run)
		s.retryDelay = min(2*s.retryDelay, 8*time.Second)
	default:
		s.retryDelay = 0
		if result.RequeueAfter > 0 {
			s.schedule(result.RequeueAfter, "poll", run)
		}
	}
}

func (s *dstSimulation) delete() {
	ci := &v1alpha1.ComputeInstance{}
	if err := s.store.Get(s.ctx, s.key, ci); err != nil {
		s.fail("read before deletion: %v", err)
	}
	if err := s.store.Delete(s.ctx, ci); err != nil {
		s.fail("request deletion: %v", err)
	}
	s.schedule(0, "delete observation", s.reconcile)
}

func (s *dstSimulation) createResources(owner dstOwner) {
	metadata := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: dstNamespace, Name: name, UID: types.UID(name + "-uid"),
			Labels:      map[string]string{computeInstanceIDVMLabel: owner.apiID, osacComputeInstanceNameLabel: dstVMName},
			Annotations: map[string]string{osacTenantKey: owner.tenant}}
	}
	dv := &unstructured.Unstructured{}
	gv := dataVolumeListGVK.GroupVersion().WithKind("DataVolume")
	dv.SetGroupVersionKind(gv)
	dv.SetNamespace(dstNamespace)
	dv.SetName("dst-disk")
	dv.SetUID("dst-disk-uid")
	dv.SetLabels(metadata("dst-disk").Labels)
	dv.SetAnnotations(metadata("dst-disk").Annotations)
	s.resources = []client.Object{
		&kubevirtv1.VirtualMachine{ObjectMeta: metadata(dstVMName), Status: kubevirtv1.VirtualMachineStatus{
			PrintableStatus: kubevirtv1.VirtualMachineStatusRunning,
			Conditions:      []kubevirtv1.VirtualMachineCondition{{Type: kubevirtv1.VirtualMachineReady, Status: corev1.ConditionTrue}},
		}},
		&kubevirtv1.VirtualMachineInstance{ObjectMeta: metadata(dstVMName), Status: kubevirtv1.VirtualMachineInstanceStatus{Phase: kubevirtv1.Running}},
		&corev1.Pod{ObjectMeta: metadata("dst-launcher")},
		&corev1.Secret{ObjectMeta: metadata("dst-secret")},
		dv,
	}
	for i, obj := range s.resources {
		obj.SetUID(types.UID(fmt.Sprintf("%s-resource-%d", owner.uid, i)))
		if err := s.store.Create(s.ctx, obj); err != nil {
			s.fail("create %T %s: %v", obj, client.ObjectKeyFromObject(obj), err)
		}
		s.evidence.created = append(s.evidence.created, dstCreatedResource{
			owner: owner, object: obj.DeepCopyObject().(client.Object),
		})
		s.record("created %T %s uid=%s owner=%s", obj, client.ObjectKeyFromObject(obj), obj.GetUID(), owner.apiID)
	}
}

func (s *dstSimulation) observe() {
	ci := &v1alpha1.ComputeInstance{}
	err := s.store.Get(s.ctx, s.key, ci)
	if err != nil && !apierrors.IsNotFound(err) {
		s.fail("observe ComputeInstance: %v", err)
	}
	s.deleted = apierrors.IsNotFound(err)
	finalizer := controllerutil.ContainsFinalizer(ci, osacComputeInstanceFinalizer)
	if err := s.checkOwnership(ci); err != nil {
		s.fail("%s", err)
	}
	s.ready = ci.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady)
	// Condition and phase timestamps are written by production wall-clock
	// helpers. The baseline observes their transitions, which do not use
	// those timestamps to schedule work.
	s.record("phase=%s ready=%t finalizer=%t deleted=%t resources=%d", ci.Status.Phase, s.ready, finalizer, s.deleted, len(s.resources))
	for _, job := range ci.Status.Jobs {
		s.record("job status task=%s state=%s", job.Task, job.State)
	}
}
