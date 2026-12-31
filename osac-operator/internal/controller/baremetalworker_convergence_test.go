// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllermetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/baremetalworker"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type workerStatusFaultClient struct {
	client.Client
	fail func(*api.ClusterOrder) bool
	err  error
}

func (c *workerStatusFaultClient) Status() client.SubResourceWriter {
	return &workerStatusFaultWriter{SubResourceWriter: c.Client.Status(), c: c}
}

type workerStatusFaultWriter struct {
	client.SubResourceWriter
	c *workerStatusFaultClient
}

func (w *workerStatusFaultWriter) Patch(ctx context.Context, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
	if co, ok := obj.(*api.ClusterOrder); ok && w.c.fail(co) {
		return w.c.err
	}
	return w.SubResourceWriter.Patch(ctx, obj, p, opts...)
}

// applyRejectionCheckpointRace persists one competing write immediately before
// the checkpoint reaches the API server. It leaves the reconciler's snapshot
// untouched, so the real JSON Patch must decide whether that snapshot is valid.
func applyRejectionCheckpointRace(
	ctx context.Context, c client.Client, order, original *api.ClusterOrder, competing string,
) {
	GinkgoHelper()
	switch competing {
	case "target mutation":
		order.Status.Workers[0].AttemptCount++
	case "target removal":
		order.Status.Workers = order.Status.Workers[1:]
	case "worker reordering":
		order.Status.Workers[0], order.Status.Workers[1] = order.Status.Workers[1], order.Status.Workers[0]
	case "object replacement":
		replaceRejectionCheckpointOrder(ctx, c, order, original)
	case "unrelated updates":
		updateUnrelatedRejectionCheckpointFields(ctx, c, order)
	default:
		Fail("unknown rejection checkpoint race: " + competing)
	}
	Expect(c.Status().Update(ctx, order)).To(Succeed())
}

func replaceRejectionCheckpointOrder(ctx context.Context, c client.Client, order, original *api.ClusterOrder) {
	GinkgoHelper()
	oldUID := order.UID
	order.Finalizers = nil
	Expect(c.Update(ctx, order)).To(Succeed())
	Expect(c.Delete(ctx, order)).To(Succeed())
	order.ObjectMeta = metav1.ObjectMeta{
		Name: original.Name, Namespace: original.Namespace,
		Labels: original.Labels, Annotations: original.Annotations,
	}
	workers := order.Status.Workers
	Expect(c.Create(ctx, order)).To(Succeed())
	Expect(order.UID).NotTo(Equal(oldUID))
	order.Status.Workers = workers
}

func updateUnrelatedRejectionCheckpointFields(ctx context.Context, c client.Client, order *api.ClusterOrder) {
	GinkgoHelper()
	order.Annotations["checkpoint-race"] = "preserved"
	order.Spec.NodeRequests[0].NumberOfNodes = 3
	Expect(c.Update(ctx, order)).To(Succeed())
	order.Status.Workers[1].AttemptCount = 7
	order.SetStatusCondition(api.ConditionWorkersFailed, metav1.ConditionFalse, "competing condition", "RaceFixture")
}

func workerProvisioningFailureCount() float64 {
	GinkgoHelper()
	families, err := controllermetrics.Registry.Gather()
	Expect(err).NotTo(HaveOccurred())
	var total float64
	for _, family := range families {
		if family.GetName() != "osac_caas_worker_provisioning_failures_total" {
			continue
		}
		for _, metric := range family.Metric {
			total += metric.GetCounter().GetValue()
		}
	}
	return total
}

// workerAttemptRaceClient places interruption/competing writes around the real
// apiserver's optimistic create-intent patch. It never intercepts provider calls.
type workerAttemptRaceClient struct {
	client.Client
	before func()
	after  func() error
}

func (c *workerAttemptRaceClient) Status() client.SubResourceWriter {
	return &workerAttemptRaceWriter{SubResourceWriter: c.Client.Status(), c: c}
}

type workerAttemptRaceWriter struct {
	client.SubResourceWriter
	c *workerAttemptRaceClient
}

func (w *workerAttemptRaceWriter) Patch(ctx context.Context, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
	order, ok := obj.(*api.ClusterOrder)
	if !ok || len(order.Status.Workers) != 1 || order.Status.Workers[0].CreateState != api.WorkerCreateStateAttempted {
		return w.SubResourceWriter.Patch(ctx, obj, p, opts...)
	}
	if w.c.before != nil {
		hook := w.c.before
		w.c.before = nil
		hook()
	}
	if err := w.SubResourceWriter.Patch(ctx, obj, p, opts...); err != nil {
		return err
	}
	if w.c.after != nil {
		hook := w.c.after
		w.c.after = nil
		return hook()
	}
	return nil
}

// agentPatchFaultClient runs beforeAgentPatch immediately before an Agent patch
// reaches the real apiserver. It lets a test inject a competing writer after the
// reconciler's fresh Agent read but before its optimistic Patch, without any
// production fault-injection hook.
type agentPatchFaultClient struct {
	client.Client
	beforeAgentPatch func(ctx context.Context, agent *unstructured.Unstructured) error
}

func (c *agentPatchFaultClient) Patch(ctx context.Context, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
	if agent, ok := obj.(*unstructured.Unstructured); ok && c.beforeAgentPatch != nil {
		hook := c.beforeAgentPatch
		c.beforeAgentPatch = nil
		if err := hook(ctx, agent); err != nil {
			return err
		}
	}
	return c.Client.Patch(ctx, obj, p, opts...)
}

type infraEnvUIDPatchFaultClient struct {
	client.Client
	err error
}

func (c *infraEnvUIDPatchFaultClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if co, ok := obj.(*api.ClusterOrder); ok && co.Annotations["osac.openshift.io/infraenv-uid"] != "" {
		return c.err
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

type workerReadFaultClient struct {
	client.Client
	agentErr    error
	nodePoolErr error
}

func (c *workerReadFaultClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if obj.GetObjectKind().GroupVersionKind() == agentGVK && c.agentErr != nil {
		return c.agentErr
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *workerReadFaultClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if list.GetObjectKind().GroupVersionKind().Kind == "NodePoolList" && c.nodePoolErr != nil {
		return c.nodePoolErr
	}
	return c.Client.List(ctx, list, opts...)
}

type workerDiskImageRaceClient struct {
	baremetalworker.FulfillmentClient
	beforeRead func()
	readErr    error
}

func (f *workerDiskImageRaceClient) GetDiskImage(ctx context.Context, id string) (*privatev1.DiskImage, error) {
	if f.beforeRead != nil {
		before := f.beforeRead
		f.beforeRead = nil
		before()
	}
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.FulfillmentClient.GetDiskImage(ctx, id)
}

type workerCreateRaceClient struct {
	baremetalworker.FulfillmentClient
	beforeCreate func()
}

func (f *workerCreateRaceClient) CreateBareMetalInstance(ctx context.Context, obj *privatev1.BareMetalInstance) (*privatev1.BareMetalInstance, error) {
	if f.beforeCreate != nil {
		before := f.beforeCreate
		f.beforeCreate = nil
		before()
	}
	return f.FulfillmentClient.CreateBareMetalInstance(ctx, obj)
}

var _ = Describe("Unified worker reconciliation", Label("baremetalworker"), func() {
	const tenant = "unified-tenant"
	var co *api.ClusterOrder
	var fc *workerFulfillmentStub
	var provider baremetalworker.FulfillmentClient
	var ignition *workerIgnitionEndpoint
	var r *baremetalworker.Reconciler

	var recorder *events.FakeRecorder
	buildReconciler := func(c client.Client) *baremetalworker.Reconciler {
		return baremetalworker.NewReconciler(c, k8sClient, scheme.Scheme, provider, baremetalworker.NewIgnitionFetcher(nil), recorder, testNamespace)
	}
	BeforeEach(func() {
		name := "unified-" + uuid.NewString()
		co = &api.ClusterOrder{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Labels: map[string]string{"osac.openshift.io/clusterorder-uuid": "cluster"}, Annotations: map[string]string{"osac.openshift.io/tenant": tenant}}, Spec: api.ClusterOrderSpec{TemplateID: "test", PullSecret: `{"auths":{}}`, NodeRequests: []api.NodeRequest{{NodeSet: "standard", NumberOfNodes: 1, BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"}}}}}
		fc = newWorkerFulfillmentStub()
		recorder = events.NewFakeRecorder(100)
		provider = fc
		ignition = newWorkerIgnitionEndpoint()

		fc.AddCluster(privatev1.Cluster_builder{Id: "cluster", Metadata: privatev1.Metadata_builder{Tenant: tenant}.Build(), Spec: privatev1.ClusterSpec_builder{Version: privatev1.ClusterVersionReference_builder{Id: "version"}.Build()}.Build()}.Build())
		fc.AddClusterVersion(privatev1.ClusterVersion_builder{Id: "version", Spec: privatev1.ClusterVersionSpec_builder{DiskImage: privatev1.DiskImageReference_builder{Id: "image"}.Build()}.Build()}.Build())
		fc.AddDiskImage(privatev1.DiskImage_builder{Id: "image", Metadata: privatev1.Metadata_builder{Name: "image"}.Build()}.Build())
		fc.AddBareMetalInstanceType(newInstanceType("standard", "data-0"))
		r = buildReconciler(k8sClient)
		Expect(k8sClient.Create(ctx, co)).To(Succeed())
		DeferCleanup(func() {
			ignition.Close()
			latest := &api.ClusterOrder{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(co), latest) == nil {
				latest.Finalizers = nil
				_ = k8sClient.Update(ctx, latest)
				if latest.DeletionTimestamp.IsZero() {
					_ = k8sClient.Delete(ctx, latest)
				}
			}
			_ = k8sClient.Delete(ctx, newInfraEnv(co.Name+"-infraenv"))
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: co.Name + "-pull-secret", Namespace: co.Namespace}})
		})
	})
	getOrder := func() *api.ClusterOrder {
		GinkgoHelper()
		latest := &api.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), latest)).To(Succeed())
		return latest
	}
	getAgent := func(name string) *unstructured.Unstructured {
		GinkgoHelper()
		agent := &unstructured.Unstructured{}
		agent.SetGroupVersionKind(agentGVK)
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: name, Namespace: co.Namespace}, agent)).To(Succeed())
		return agent
	}
	run := func() (reconcile.Result, error) {
		return r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(co)})
	}
	ready := func() {
		GinkgoHelper()
		for range 2 {
			_, err := run()
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(setWorkerIgnitionURL(ctx, co.Name+"-infraenv", co.Namespace, ignition.URL())).To(Succeed())
	}
	provision := func() api.WorkerStatus {
		GinkgoHelper()
		ready()
		// Reserve and create are distinct persisted checkpoints.
		for range 2 {
			_, err := run()
			Expect(err).NotTo(HaveOccurred())
		}
		latest := getOrder()
		Expect(latest.Status.Workers[0].Instance.ID).NotTo(BeEmpty())
		Expect(latest.Status.Workers).To(HaveLen(1))
		return latest.Status.Workers[0]
	}

	markFailed := func() api.WorkerStatus {
		GinkgoHelper()
		latest := getOrder()
		w := &latest.Status.Workers[0]
		w.Phase = "Failed"
		w.LastFailureReason = "AgentRegistrationTimeout"
		past := metav1.NewTime(time.Now().Add(-time.Hour))
		now := metav1.Now()
		w.LastFailureTime = &now
		w.ReadySince = &past
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		return getOrder().Status.Workers[0]
	}
	step := func() reconcile.Result {
		GinkgoHelper()
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	It("expires a persisted registration deadline with fractional provisioning time", func() {
		r.NetworkingProvisioningEnabled = false
		worker := provision()
		latest := getOrder()
		latest.Spec.SupportsAutomaticCaaSEndpoints = true
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())

		start := metav1.NewTime(time.Now().Truncate(time.Second).Add(-time.Hour))
		latest.Status.Workers[0].AttemptStartedAt = &start
		apimeta.SetStatusCondition(&latest.Status.Conditions, metav1.Condition{
			Type: string(api.ClusterOrderConditionManagementPublicationReady), Status: metav1.ConditionTrue,
			Reason: "Published", LastTransitionTime: start,
		})
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		fc.bmis[worker.Instance.ID].SetStatus(privatev1.BareMetalInstanceStatus_builder{
			Conditions: []*privatev1.BareMetalInstanceCondition{privatev1.BareMetalInstanceCondition_builder{
				Type:               privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
				Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				LastTransitionTime: timestamppb.New(start.Add(750 * time.Millisecond)),
			}.Build()},
		}.Build())

		step()
		Expect(getOrder().Status.Workers[0].RegistrationDeadline).NotTo(BeNil())
		step()
		Expect(getOrder().Status.Workers[0].LastFailureReason).To(Equal("AgentRegistrationTimeout"))
	})

	makeRetryDue := func() {
		GinkgoHelper()
		latest := getOrder()
		Expect(latest.Status.Workers[0].NextRetryTime).NotTo(BeNil())
		// Explicit fixture clock transition; do not sleep through production backoff.
		past := metav1.NewTime(time.Now().Add(-time.Minute))
		latest.Status.Workers[0].NextRetryTime = &past
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
	}
	cleanupAgent := func(w api.WorkerStatus, state string) *unstructured.Unstructured {
		GinkgoHelper()
		agent := &unstructured.Unstructured{Object: map[string]interface{}{
			"spec": map[string]interface{}{}, "status": map[string]interface{}{
				"debugInfo": map[string]interface{}{"state": state},
			},
		}}
		agent.SetGroupVersionKind(agentGVK)
		agent.SetName(co.Name + "-cleanup-agent")
		agent.SetNamespace(co.Namespace)
		agent.SetLabels(map[string]string{"osac.openshift.io/worker-name": w.Name})
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() {
			latest := agent.DeepCopy()
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), latest) == nil {
				latest.SetFinalizers(nil)
				Expect(k8sClient.Update(ctx, latest)).To(Succeed())
				_ = k8sClient.Delete(ctx, latest)
			}
		})
		return agent
	}

	It("retains a failed incarnation until absence and schedules one distinct replacement", func() {
		old := provision()
		fc.SetPendingDeletion(true)
		markFailed()
		step() // Request Delete, not completion.
		for range 3 {
			Expect(step().RequeueAfter).To(BeNumerically(">", 0))
			w := getOrder().Status.Workers[0]
			Expect(w.Instance).To(Equal(old.Instance))
			Expect(w.Phase).To(Equal("Failed"))
			Expect(w.AttemptCount).To(BeZero())
			Expect(w.NextRetryTime).To(BeNil())
		}
		Expect(fc.DeleteCalls()).To(Equal([]string{old.Instance.ID}))
		Expect(fc.CreateCalls()).To(HaveLen(1))
		fc.CompleteDeletion(old.Instance.ID)
		step()
		checkpoint := getOrder().Status.Workers[0]
		Expect(checkpoint.Instance.ID).To(BeEmpty())
		Expect(checkpoint.AttemptCount).To(Equal(int32(1)))
		Expect(checkpoint.NextRetryTime).NotTo(BeNil())
		Expect(checkpoint.ReadySince).To(BeNil())
		step()
		Expect(getOrder().Status.Workers[0]).To(Equal(checkpoint))
		makeRetryDue()
		// R09: the replacement attempt persists a fresh origin before its Create.
		step()
		awaiting := getOrder().Status.Workers[0]
		Expect(awaiting.AttemptStartedAt).NotTo(BeNil())
		Expect(awaiting.Instance.ID).To(BeEmpty())
		step()
		replacement := getOrder().Status.Workers[0]
		Expect(replacement.Instance.Name).To(Equal(old.Instance.Name))
		Expect(replacement.Instance.ID).NotTo(BeEmpty())
		Expect(replacement.Instance.ID).NotTo(Equal(old.Instance.ID))
		Expect(replacement.AttemptCount).To(Equal(int32(1)))
		Expect(replacement.ReadySince).To(BeNil())
		Expect(fc.CreateCalls()).To(HaveLen(2))
	})

	DescribeTable("retains retirement references and the finalizer through delay and outages", func(parentDeleting bool) {
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		ready()
		step() // Reserve both slots.
		step()
		step() // One Create per invocation.
		step() // Persist normal phase repair before exercising retirement.
		old := getOrder().Status.Workers[0]
		retiring := func() api.WorkerStatus {
			GinkgoHelper()
			for _, w := range getOrder().Status.Workers {
				if w.Name == old.Name {
					return w
				}
			}
			Fail("retiring worker disappeared before completion")
			return api.WorkerStatus{}
		}
		fc.SetPendingDeletion(true)
		markFailed()
		step() // R09: persist the failed demotion before retirement.
		latest = getOrder()
		if parentDeleting {
			Expect(k8sClient.Delete(ctx, latest)).To(Succeed())
		} else {
			latest.Spec.NodeRequests[0].NumberOfNodes = 1
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		}
		step() // Durable retirement before external cleanup.
		Expect(retiring().Phase).To(Equal("Unbinding"))
		Expect(fc.DeleteCalls()).To(BeEmpty())
		step()
		for range 2 {
			step()
			Expect(retiring().Instance).To(Equal(old.Instance))
			Expect(getOrder().Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		}
		fc.SetListEmptyOnce()
		fc.SetGetError(old.Instance.ID, status.Error(codes.PermissionDenied, "cleanup Get denied"))
		_, err := run()
		Expect(err).To(HaveOccurred())
		Expect(getOrder().Status.Workers).To(HaveLen(2))
		Expect(getOrder().Finalizers).NotTo(BeEmpty())
		fc.SetGetError(old.Instance.ID, nil)
		fc.SetListError(status.Error(codes.Unavailable, "cleanup List outage"))
		_, err = run()
		Expect(err).To(MatchError(ContainSubstring("cleanup List outage")))
		Expect(retiring().Instance).To(Equal(old.Instance))
		fc.SetListError(nil)
		fc.CompleteDeletion(old.Instance.ID)
		if parentDeleting {
			for _, w := range getOrder().Status.Workers[1:] {
				fc.CompleteDeletion(w.Instance.ID)
			}
		}
		step()
		if parentDeleting {
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue())
		} else {
			Expect(getOrder().Status.Workers).To(HaveLen(1))
			Expect(getOrder().Status.Workers[0].Instance.ID).NotTo(Equal(old.Instance.ID))
		}
		Expect(fc.CreateCalls()).To(HaveLen(2))
	}, Entry("failed scale-down", false), Entry("parent deletion", true))

	It("cancels a Reserved worker after restart before any Create and clears the finalizer", func() {
		ready()
		step() // Durable reservation, no external Create.
		reserved := getOrder().Status.Workers[0]
		Expect(reserved.CreateState).To(Equal(api.WorkerCreateStateReserved))
		Expect(reserved.Instance.ID).To(BeEmpty())
		Expect(fc.CreateCalls()).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		Expect(k8sClient.Delete(ctx, newInfraEnv(co.Name+"-infraenv"))).To(Succeed())
		r = buildReconciler(k8sClient)
		step() // Persist retirement.
		Expect(getOrder().Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateReserved))
		r = buildReconciler(k8sClient)
		step() // Cancel and finalize without creation prerequisites.
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue())
		Expect(fc.CreateCalls()).To(BeEmpty())
		Expect(fc.DeleteCalls()).To(BeEmpty())
	})

	It("rejects a stale Create when cancellation wins the intent patch race", func() {
		ready()
		step()
		latest := getOrder()
		latest.Finalizers = append(latest.Finalizers, "test.osac.openshift.io/hold")
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		cancel := buildReconciler(k8sClient)
		r = buildReconciler(&workerAttemptRaceClient{Client: k8sClient, before: func() {
			Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
			for range 2 {
				_, err := cancel.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(co)})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(getOrder().Status.Workers).To(BeEmpty())
			Expect(getOrder().Finalizers).NotTo(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		}})
		_, err := run()
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "real resourceVersion must fence stale Create")
		Expect(fc.CreateCalls()).To(BeEmpty())
		Expect(getOrder().Status.Workers).To(BeEmpty())
	})

	It("retains a winning intent through deletion racing before the external Create", func() {
		ready()
		step()
		cancel := buildReconciler(k8sClient)
		r = buildReconciler(&workerAttemptRaceClient{Client: k8sClient, after: func() error {
			Expect(getOrder().Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateAttempted))
			Expect(fc.CreateCalls()).To(BeEmpty())
			Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
			for range 2 {
				_, err := cancel.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(co)})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(getOrder().Status.Workers).To(HaveLen(1))
			Expect(getOrder().Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
			return nil
		}})
		_, err := run()
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "retirement must reject the delayed identity write")
		Expect(fc.CreateCalls()).To(HaveLen(1))
		r = buildReconciler(k8sClient)
		step() // Owned name recovery.
		Expect(getOrder().Status.Workers[0].Instance.ID).NotTo(BeEmpty())
		step() // Request BMI deletion.
		step() // Confirm absence and finalize.
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue())
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(fc.DeleteCalls()).To(HaveLen(1))
	})

	It("retains persisted intent interrupted before the API call across restart", func() {
		ready()
		step()
		interrupted := errors.New("interrupted after intent persistence")
		r = buildReconciler(&workerAttemptRaceClient{Client: k8sClient, after: func() error { return interrupted }})
		_, err := run()
		Expect(err).To(MatchError(interrupted))
		Expect(getOrder().Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateAttempted))
		Expect(fc.CreateCalls()).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		for range 3 {
			r = buildReconciler(k8sClient)
			step()
			Expect(getOrder().Status.Workers).To(HaveLen(1))
			Expect(getOrder().Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		}
		Expect(fc.CreateCalls()).To(BeEmpty())
		Expect(fc.DeleteCalls()).To(BeEmpty())
	})

	It("records a definitively rejected create when deletion races the journal and finalizes", func() {
		ready()
		step() // Durable reservation, no external Create.
		// Deletion lands between the Attempted journal write and the Create
		// response, and fulfillment rejects the create because its cluster is
		// already deleting: the rejected-create deadlock window.
		fc.SetCreateError(status.Error(codes.InvalidArgument, "the owner reference of bare_metal_instances targets a deleting cluster"))
		r = buildReconciler(&workerAttemptRaceClient{Client: k8sClient, after: func() error {
			Expect(getOrder().Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateAttempted))
			Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
			return nil
		}})
		step() // Journal, rejected create and rejection checkpoint in one invocation.
		rejected := getOrder()
		Expect(rejected.Status.Workers).To(HaveLen(1), "rejection dropped the worker: %+v", rejected.Status.Workers)
		w := rejected.Status.Workers[0]
		Expect(w.Phase).To(Equal("Failed"), "rejection checkpoint: %+v", w)
		Expect(w.CreateState).To(Equal(api.WorkerCreateStateReserved), "journal not re-armed: %+v", w)
		Expect(w.LastFailureReason).To(Equal("BMICreateRejected"), "rejection checkpoint: %+v", w)
		Expect(w.Instance.ID).To(BeEmpty(), "rejected create left an identity: %+v", w)
		Expect(fc.CreateCalls()).To(HaveLen(1), "rejected create not issued exactly once")
		r = buildReconciler(k8sClient)
		step() // Persist retirement (Failed -> Unbinding).
		step() // Cancel the re-armed reservation and finalize.
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue(), "finalizer never cleared after a rejected create")
		Expect(fc.CreateCalls()).To(HaveLen(1), "teardown re-created after the rejection")
		Expect(fc.DeleteCalls()).To(BeEmpty(), "no BMI ever existed, but teardown deleted one")
	})

	// Exercise the real status subresource at the checkpoint request, after
	// any client-side read. No timing sleeps or local JSON application can
	// establish these atomicity guarantees.
	DescribeTable("atomically checkpoints a rejection against concurrent writes", func(competing string) {
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		ready()
		step() // Reserve two workers.
		Expect(getOrder().Status.Workers).To(HaveLen(2))
		fc.SetCreateError(status.Error(codes.InvalidArgument, "request rejected"))
		before := workerProvisioningFailureCount()
		var raced *api.ClusterOrder
		fired := false
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, fail: func(submitted *api.ClusterOrder) bool {
			if fired || len(submitted.Status.Workers) == 0 || submitted.Status.Workers[0].LastFailureReason != "BMICreateRejected" {
				return false
			}
			fired = true
			raced = getOrder()
			applyRejectionCheckpointRace(ctx, k8sClient, raced, co, competing)
			raced = getOrder()
			return false
		}})
		_, err := run()
		Expect(fired).To(BeTrue(), "checkpoint request never reached race hook")
		got := getOrder()
		if competing == "unrelated updates" {
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.Workers[0].Phase).To(Equal("Failed"))
			Expect(got.Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateReserved))
			Expect(got.Status.Workers[1:]).To(Equal(raced.Status.Workers[1:]))
			Expect(got.Status.Conditions).To(Equal(raced.Status.Conditions))
			Expect(got.Status.DesiredWorkers).To(Equal(raced.Status.DesiredWorkers))
			Expect(got.Status.CurrentWorkers).To(Equal(raced.Status.CurrentWorkers))
			Expect(got.Status.ReadyWorkers).To(Equal(raced.Status.ReadyWorkers))
			Expect(got.Annotations).To(Equal(raced.Annotations))
			Expect(got.Spec).To(Equal(raced.Spec))
			Expect(workerProvisioningFailureCount()).To(Equal(before + 1))
		} else {
			Expect(err).To(HaveOccurred())
			Expect(got.Status).To(Equal(raced.Status), "stale checkpoint must be atomic")
			Expect(workerProvisioningFailureCount()).To(Equal(before))
		}
		var rejectionEvents int
		for len(recorder.Events) > 0 {
			if strings.Contains(<-recorder.Events, "BMICreateRejected") {
				rejectionEvents++
			}
		}
		if competing == "unrelated updates" {
			Expect(rejectionEvents).To(Equal(1))
		} else {
			Expect(rejectionEvents).To(BeZero())
		}
		Expect(fc.CreateCalls()).To(HaveLen(1))
	},
		Entry("target mutation", "target mutation"),
		Entry("target removal", "target removal"),
		Entry("worker reordering", "worker reordering"),
		Entry("object replacement", "object replacement"),
		Entry("unrelated updates", "unrelated updates"),
	)

	It("fails a rejected create through the standard retry machinery", func() {
		ready()
		step() // Reservation.
		fc.SetCreateError(status.Error(codes.InvalidArgument, "the owner reference of bare_metal_instances targets a deleting cluster"))
		r = buildReconciler(k8sClient)
		step() // Journal, rejected create, checkpoint.
		rejected := getOrder()
		Expect(rejected.Status.Workers[0].Phase).To(Equal("Failed"), "rejection checkpoint: %+v", rejected.Status.Workers[0])
		Expect(rejected.Status.Workers[0].CreateState).To(Equal(api.WorkerCreateStateReserved), "rejection checkpoint: %+v", rejected.Status.Workers[0])
		Expect(rejected.Status.Workers[0].LastFailureReason).To(Equal("BMICreateRejected"), "rejection checkpoint: %+v", rejected.Status.Workers[0])
		step() // The standard machinery arms the retry and its condition.
		armed := getOrder()
		Expect(armed.Status.Workers[0].AttemptCount).To(Equal(int32(1)), "backoff not armed: %+v", armed.Status.Workers[0])
		Expect(armed.Status.Workers[0].NextRetryTime).NotTo(BeNil(), "backoff not armed: %+v", armed.Status.Workers[0])
		Expect(apimeta.IsStatusConditionTrue(armed.Status.Conditions, api.ConditionWorkersFailed)).To(BeTrue(), "failed-worker condition lagged the checkpoint")
		Expect(fc.CreateCalls()).To(HaveLen(1))
		// Growing backoff, due retries and no-tight-loop policy live in Unit.
	})

	It("retains legacy ID-less state without inferring safety from its timestamp", func() {
		ready()
		step()
		latest := getOrder()
		latest.Status.Workers[0].CreateState = ""
		Expect(latest.Status.Workers[0].AttemptStartedAt).NotTo(BeNil())
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		for range 3 {
			r = buildReconciler(k8sClient)
			step()
			Expect(getOrder().Status.Workers).To(HaveLen(1))
			Expect(getOrder().Status.Workers[0].CreateState).To(BeEmpty())
			Expect(getOrder().Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		}
		Expect(fc.CreateCalls()).To(BeEmpty())
	})

	It("recovers a lost Create acknowledgement during deletion only after delayed visibility", func() {
		ready()
		step()
		provider = &lostWorkerResponseClient{FulfillmentClient: fc}
		r = buildReconciler(k8sClient)
		_, err := run()
		Expect(err).To(MatchError(ContainSubstring("lost successful Create acknowledgement")))
		attempted := getOrder().Status.Workers[0]
		Expect(attempted.CreateState).To(Equal(api.WorkerCreateStateAttempted))
		Expect(attempted.Instance.ID).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		fc.SetListEmptyCalls(10) // Both observation and fresh cleanup may list.
		r = buildReconciler(k8sClient)
		for range 3 {
			step()
			Expect(getOrder().Status.Workers[0].Instance.ID).To(BeEmpty())
			Expect(getOrder().Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		}
		Expect(fc.DeleteCalls()).To(BeEmpty())
		fc.SetListEmptyCalls(0)
		step() // Recover the same owned BMI.
		Expect(getOrder().Status.Workers[0].Instance.Name).To(Equal(attempted.Instance.Name))
		Expect(getOrder().Status.Workers[0].Instance.ID).NotTo(BeEmpty())
		step() // Delete request.
		step() // Authoritative absence.
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue())
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(fc.DeleteCalls()).To(HaveLen(1))
	})

	It("recovers an interrupted provisioning ID during deletion without creating", func() {
		ready()
		step() // Reserve.
		interrupted := errors.New("lost ID persistence")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: interrupted, fail: func(order *api.ClusterOrder) bool {
			return order.Status.Workers[0].Instance.ID != ""
		}})
		_, err := run()
		Expect(err).To(MatchError(interrupted))
		reserved := getOrder().Status.Workers[0]
		Expect(reserved.Instance.ID).To(BeEmpty())
		stored, err := fc.ListBareMetalInstances(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(HaveLen(1))
		fc.SetPendingDeletion(true)
		Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		// Finalization must not need ignition or image/instance-type prerequisites.
		Expect(k8sClient.Delete(ctx, newInfraEnv(co.Name+"-infraenv"))).To(Succeed())
		r = buildReconciler(k8sClient)
		step()
		Expect(getOrder().Status.Workers[0].Instance.ID).To(Equal(stored[0].GetId()))
		Expect(fc.DeleteCalls()).To(BeEmpty())
		step() // Retirement intent.
		step() // Delete request.
		Expect(getOrder().Finalizers).NotTo(BeEmpty())
		Expect(fc.DeleteCalls()).To(Equal([]string{stored[0].GetId()}))
		fc.CompleteDeletion(stored[0].GetId())
		step()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), &api.ClusterOrder{}))).To(BeTrue())
		Expect(fc.CreateCalls()).To(HaveLen(1))
	})

	It("waits for authoritative old Agent removal despite cached omission", func() {
		old := provision()
		markFailed()
		agent := cleanupAgent(old, "known-unbound")
		agent.SetFinalizers([]string{"test.osac.openshift.io/agent-cleanup"})
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		cache := &cleanupAgentFaultClient{Client: k8sClient, omitAgents: true}
		r = buildReconciler(cache)
		for range 3 {
			step()
			Expect(getOrder().Status.Workers[0].Instance.ID).To(Equal(old.Instance.ID))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			Expect(fc.CreateCalls()).To(HaveLen(1))
		}
		Expect(cache.omittedLists).To(BeNumerically(">", 0))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		Expect(agent.GetDeletionTimestamp().IsZero()).To(BeFalse())
		// Only the simulated test-owned Agent lifecycle finalizer is advanced.
		agent.SetFinalizers(nil)
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		step()
		Expect(fc.DeleteCalls()).To(Equal([]string{old.Instance.ID}))
		step()
		Expect(getOrder().Status.Workers[0].NextRetryTime).NotTo(BeNil())
	})

	It("rejects deletion of a recreated Agent using real API UID preconditions", func() {
		old := provision()
		markFailed()
		step() // R09: persist the failed demotion before Agent deletion preconditions.
		agent := cleanupAgent(old, "known-unbound")
		oldUID := agent.GetUID()
		fault := &cleanupAgentFaultClient{Client: k8sClient, beforeDelete: func() {
			Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
			replacement := agent.DeepCopy()
			replacement.SetUID("")
			replacement.SetResourceVersion("")
			Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
			Expect(replacement.GetUID()).NotTo(Equal(oldUID))
		}}
		r = buildReconciler(fault)
		_, err := run()
		Expect(apierrors.IsConflict(err)).To(BeTrue())
		Expect(apierrors.IsConflict(fault.deleteErr)).To(BeTrue(), "real apiserver must reject stale preconditions")
		Expect(fault.deleteErr).To(MatchError(ContainSubstring("UID")))
		Expect(fault.deleteOptions.Preconditions.UID).To(HaveValue(Equal(oldUID)))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		Expect(agent.GetUID()).NotTo(Equal(oldUID))
		Expect(agent.GetDeletionTimestamp().IsZero()).To(BeTrue())
		Expect(fc.DeleteCalls()).To(BeEmpty())
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(getOrder().Status.Workers[0].Instance.ID).To(Equal(old.Instance.ID))
	})

	It("blocks bound Failed cleanup and excludes old readiness from its replacement", func() {
		old := provision()
		markFailed()
		step() // R09: persist the failed demotion, clearing the old healthy interval.
		failed := getOrder().Status.Workers[0]
		Expect(failed.ReadySince).To(BeNil())
		agent := cleanupAgent(old, "installed")
		Expect(unstructured.SetNestedMap(agent.Object, map[string]interface{}{"name": co.Name, "namespace": co.Namespace}, "spec", "clusterDeploymentName")).To(Succeed())
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		for range 3 {
			step()
			Expect(getOrder().Status.Workers[0]).To(Equal(failed))
			Expect(getOrder().Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
		}
		Expect(fc.DeleteCalls()).To(BeEmpty())
		Expect(fc.CreateCalls()).To(HaveLen(1))
		found := false
		for len(recorder.Events) > 0 {
			if strings.Contains(<-recorder.Events, "WorkerCleanupBlocked") {
				found = true
			}
		}
		Expect(found).To(BeTrue(), "bound remediation must have an observable blocker")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
		Expect(agent.GetDeletionTimestamp().IsZero()).To(BeTrue())
		// Simulate the owner completing detach; never clear a production hook.
		unstructured.RemoveNestedField(agent.Object, "spec", "clusterDeploymentName")
		Expect(unstructured.SetNestedField(agent.Object, "known-unbound", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		step() // Agent removal.
		step() // BMI request.
		step() // Confirm absence and schedule.
		makeRetryDue()
		step() // R09: persist the fresh attempt origin.
		step() // Fresh replacement observation, not old installed evidence.
		w := getOrder().Status.Workers[0]
		Expect(w.Instance.ID).NotTo(Equal(old.Instance.ID))
		Expect(w.Phase).To(Equal("WaitingForAgent"))
		Expect(w.ReadySince).To(BeNil())
		Expect(getOrder().Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
		Expect(fc.CreateCalls()).To(HaveLen(2))
	})

	It("measures the registration timeout from the persisted attempt origin", func() {
		provision()
		// The order is fresh; only the persisted attempt origin may drive the clock.
		latest := getOrder()
		recent := metav1.NewTime(time.Now().Add(-time.Minute))
		latest.Status.Workers[0].AttemptStartedAt = &recent
		latest.Status.Workers[0].CreationTimestamp = metav1.NewTime(time.Now().Add(-24 * time.Hour))
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		step()
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("WaitingForAgent"))

		// An expired origin fails without waiting for a real 30-minute timeout.
		latest = getOrder()
		stale := metav1.NewTime(time.Now().Add(-time.Hour))
		latest.Status.Workers[0].AttemptStartedAt = &stale
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		step()
		failed := getOrder().Status.Workers[0]
		Expect(failed.Phase).To(Equal("Failed"))
		Expect(failed.LastFailureReason).To(Equal("AgentRegistrationTimeout"))
	})

	It("keeps one attempt origin across a lost Create acknowledgement and restart", func() {
		ready()
		step() // Reserve only; the origin is part of the reservation write.
		reserved := getOrder().Status.Workers[0]
		Expect(reserved.AttemptStartedAt).NotTo(BeNil())
		Expect(reserved.Instance.ID).To(BeEmpty())

		// The Create succeeds but its ID status write is lost.
		interrupted := errors.New("interrupted ID persistence")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: interrupted, fail: func(latest *api.ClusterOrder) bool {
			return len(latest.Status.Workers) > 0 && latest.Status.Workers[0].Instance.ID != ""
		}})
		_, err := run()
		Expect(errors.Is(err, interrupted)).To(BeTrue())
		lost := getOrder().Status.Workers[0]
		Expect(lost.Instance.ID).To(BeEmpty())
		Expect(lost.AttemptStartedAt).To(Equal(reserved.AttemptStartedAt))

		// A restarted reconciler recovers the same identity and origin.
		r = buildReconciler(k8sClient)
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		recovered := getOrder().Status.Workers[0]
		Expect(recovered.Instance.ID).NotTo(BeEmpty())
		Expect(recovered.AttemptStartedAt).To(Equal(reserved.AttemptStartedAt))
	})

	It("backfills a legacy attempt once without extending its deadline", func() {
		provision()
		latest := getOrder()
		latest.Status.Workers[0].AttemptStartedAt = nil
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		step()
		backfilled := getOrder().Status.Workers[0].AttemptStartedAt
		Expect(backfilled).NotTo(BeNil())
		step()
		Expect(getOrder().Status.Workers[0].AttemptStartedAt).To(Equal(backfilled), "backfill must be one-time")

		// The persisted origin, not the parent order age, schedules the timeout.
		latest = getOrder()
		stale := metav1.NewTime(time.Now().Add(-time.Hour))
		latest.Status.Workers[0].AttemptStartedAt = &stale
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		step()
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Failed"))
	})

	It("persists reserve -> one create -> observe checkpoints for NodeSets sharing a type", func() {
		latest := getOrder()
		latest.Spec.NodeRequests = []api.NodeRequest{
			{NodeSet: "compute", NumberOfNodes: 1, BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"}},
			{NodeSet: "batch", NumberOfNodes: 1, BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"}},
		}
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		// Finalizer and InfraEnv preparation are separate from allocation.
		for range 2 {
			_, err := run()
			Expect(err).NotTo(HaveOccurred())
			Expect(fc.CreateCalls()).To(BeEmpty())
		}
		Expect(setWorkerIgnitionURL(ctx, co.Name+"-infraenv", co.Namespace, ignition.URL())).To(Succeed())
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		reserved := getOrder().Status.Workers
		Expect(reserved).To(HaveLen(2))
		Expect(fc.CreateCalls()).To(BeEmpty())
		for _, w := range reserved {
			Expect(w.Instance.Name).NotTo(BeEmpty())
			Expect(w.Instance.ID).To(BeEmpty())
		}
		for count := 1; count <= 2; count++ {
			_, err = run()
			Expect(err).NotTo(HaveOccurred())
			workers := getOrder().Status.Workers
			Expect(fc.CreateCalls()).To(HaveLen(count))
			Expect(workers).To(HaveLen(2))
			for i, w := range workers {
				Expect(w.Name).To(Equal(reserved[i].Name))
				Expect(w.NodeSet).To(Equal(reserved[i].NodeSet))
				Expect(w.InstanceType).To(Equal("standard"))
			}
			Expect(workers[count-1].Instance.ID).NotTo(BeEmpty())
		}
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(fc.CreateCalls()).To(HaveLen(2))
	})

	It("recovers a lost Create acknowledgement after restart and delayed List visibility", func() {
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		ready()
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		reserved := getOrder().Status.Workers
		Expect(reserved).To(HaveLen(2))
		fault := &lostWorkerResponseClient{FulfillmentClient: fc}
		provider = fault
		r = buildReconciler(k8sClient)
		_, err = run()
		Expect(err).To(MatchError(ContainSubstring("lost successful Create acknowledgement")))
		// Only the selected slot advances to durable Create intent; its identity
		// and attempt clock remain unchanged across the lost response.
		reserved[0].CreateState = api.WorkerCreateStateAttempted
		Expect(getOrder().Status.Workers).To(Equal(reserved))
		Expect(fault.successful).To(Equal(1))
		stored, err := fc.ListBareMetalInstances(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(HaveLen(1))
		Expect(stored[0].GetMetadata().GetName()).To(Equal(reserved[0].Instance.Name))

		// Both the observation and AlreadyExists re-list omit the committed BMI.
		// A subsequent explicit call must recheck the same name, not reserve anew.
		r = buildReconciler(k8sClient)
		fc.SetListEmptyCalls(2)
		wait, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(wait.RequeueAfter).To(Equal(30 * time.Second))
		Expect(getOrder().Status.Workers).To(Equal(reserved))
		Expect(fault.successful).To(Equal(1))
		fc.SetListEmptyOnce()
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		workers := getOrder().Status.Workers
		Expect(workers[0].Instance.ID).To(Equal(stored[0].GetId()))
		Expect(workers[1]).To(Equal(reserved[1]), "recovery must not launch another independent create")
		Expect(fault.successful).To(Equal(1))
		for _, request := range fc.CreateCalls() {
			Expect(request.GetMetadata().GetName()).To(Equal(reserved[0].Instance.Name))
		}
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(fault.successful).To(Equal(2))
		stored, err = fc.ListBareMetalInstances(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(HaveLen(2))
		for i, worker := range getOrder().Status.Workers {
			Expect(worker.Name).To(Equal(reserved[i].Name))
			Expect(worker.Instance.ID).NotTo(BeEmpty())
		}
	})

	DescribeTable("refuses unsafe recovery candidates without adopting identities", func(kind string, visibleInitially bool) {
		ready()
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		reserved := getOrder().Status.Workers
		candidate := privatev1.BareMetalInstance_builder{Id: "incarnation", Metadata: privatev1.Metadata_builder{
			Name: reserved[0].Instance.Name, Tenant: tenant,
			Labels:      map[string]string{"osac.openshift.io/cluster-order": co.Name},
			Annotations: map[string]string{"osac.openshift.io/owner-reference": "ClusterOrder/" + co.Name},
		}.Build()}.Build()
		candidates := []*privatev1.BareMetalInstance{candidate}
		switch kind {
		case "foreign tenant":
			candidate.GetMetadata().SetTenant("foreign")
		case "foreign owner":
			candidate.GetMetadata().SetAnnotations(map[string]string{"osac.openshift.io/owner-reference": "ClusterOrder/foreign"})
		case "ambiguous":
			other := proto.Clone(candidate).(*privatev1.BareMetalInstance)
			other.SetId("other-incarnation")
			candidates = append(candidates, other)
		case "deletion timestamp":
			candidate.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		case "deleting state":
			candidate.SetStatus(privatev1.BareMetalInstanceStatus_builder{State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING}.Build())
		}
		fault := &workerRelistClient{FulfillmentClient: fc, candidates: candidates, visibleInitially: visibleInitially}
		provider = fault
		r = buildReconciler(k8sClient)
		wait, err := run()
		if kind == "deletion timestamp" || kind == "deleting state" {
			Expect(err).NotTo(HaveOccurred())
			Expect(wait.RequeueAfter).To(Equal(30 * time.Second))
		} else {
			Expect(err).To(HaveOccurred())
		}
		if visibleInitially {
			Expect(fault.creates).To(Equal(0), "must reject deleting reference before creation")
			Expect(fault.lists).To(Equal(1))
		} else {
			Expect(fault.creates).To(Equal(1))
			Expect(fault.lists).To(Equal(2), "must exercise the AlreadyExists re-list")
			reserved[0].CreateState = api.WorkerCreateStateAttempted
		}
		Expect(getOrder().Status.Workers).To(Equal(reserved))
		Expect(fc.DeleteCalls()).To(BeEmpty())
	}, Entry("foreign tenant", "foreign tenant", false), Entry("foreign owner", "foreign owner", false),
		Entry("ambiguous", "ambiguous", false), Entry("deletion timestamp", "deletion timestamp", false), Entry("deleting state", "deleting state", false),
		Entry("initially visible deletion timestamp", "deletion timestamp", true), Entry("initially visible deleting state", "deleting state", true))

	It("recovers a successful create after its ID status write fails without another Create", func() {
		ready()
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		reserveExistingWorker(co, "reserved")
		_, err := run() // Persist the other slot before injecting the ID-write fault.
		Expect(err).NotTo(HaveOccurred())
		other := getOrder().Status.Workers[1]
		interrupted := errors.New("interrupted ID persistence")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: interrupted, fail: func(latest *api.ClusterOrder) bool {
			return len(latest.Status.Workers) > 0 && latest.Status.Workers[0].Instance.ID != ""
		}})
		_, err = run()
		Expect(errors.Is(err, interrupted)).To(BeTrue())
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(getOrder().Status.Workers[1]).To(Equal(other), "failed ID persistence must not launch another create")
		reserved := getOrder().Status.Workers[0]
		Expect(reserved.Instance.Name).To(Equal("reserved"))
		Expect(reserved.Instance.ID).To(BeEmpty())
		r = buildReconciler(k8sClient)
		beforeLists, beforeGets := len(fc.ListCalls()), len(fc.GetCalls())
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		recovered := getOrder().Status.Workers[0]
		Expect(recovered.Name).To(Equal(reserved.Name))
		stored, err := fc.ListBareMetalInstances(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(HaveLen(1))
		Expect(recovered.Instance.ID).To(Equal(stored[0].GetId()))
		Expect(recovered.Instance.ID).NotTo(Equal("reserved"))
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(fc.ListCalls()).To(HaveLen(beforeLists + 2)) // Includes the assertion's List.
		Expect(fc.GetCalls()).To(HaveLen(beforeGets))
	})
	It("replaces an authoritative NotFound slot across prune, reserve and create checkpoints", func() {
		old := provision()
		Expect(fc.DeleteBareMetalInstance(ctx, old.Instance.ID)).To(Succeed())
		createsBefore := len(fc.CreateCalls())
		for range 3 {
			_, err := run()
			Expect(err).NotTo(HaveOccurred())
		}
		workers := getOrder().Status.Workers
		Expect(workers).To(HaveLen(1))
		Expect(workers[0].Name).NotTo(Equal(old.Name))
		Expect(workers[0].Instance.Name).NotTo(Equal(old.Instance.Name))
		Expect(workers[0].Instance.ID).NotTo(BeEmpty())
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore + 1))
	})
	It("keeps an omitted listed ID using exactly one authoritative fallback Get", func() {
		old := provision()
		fc.SetListEmptyOnce()
		getsBefore, listsBefore, createsBefore := len(fc.GetCalls()), len(fc.ListCalls()), len(fc.CreateCalls())
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Instance).To(Equal(old.Instance))
		Expect(fc.GetCalls()).To(HaveLen(getsBefore + 1))
		Expect(fc.ListCalls()).To(HaveLen(listsBefore + 1))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
	})
	DescribeTable("does not prune or replace workers from unknown provider evidence", func(failure string) {
		old := provision()
		createsBefore := len(fc.CreateCalls())
		switch failure {
		case "Get":
			fc.SetListEmptyOnce()
			fc.SetGetError(old.Instance.ID, status.Error(codes.Internal, "Get outage"))
		case "List":
			fc.SetListError(status.Error(codes.Internal, "List outage"))
		case "Unavailable":
			fc.SetListError(baremetalworker.ErrFulfillmentServiceUnavailable)
		}
		result, err := run()
		if failure == "Unavailable" {
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(5 * time.Minute))
			Expect(apimeta.IsStatusConditionTrue(getOrder().Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeTrue())
		} else {
			Expect(err).To(HaveOccurred())
		}
		Expect(getOrder().Status.Workers).To(ConsistOf(old))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
	}, Entry("Get error", "Get"), Entry("List error", "List"), Entry("service unavailable", "Unavailable"))
	It("keeps unavailability and semantic outcomes independent across orders", func() {
		// Order A (the shared fixture) owns one provisioned worker.
		workerA := provision()

		// Order B (same tenant) records a BMI the provider no longer has, so its
		// next fallback Get is an authoritative NotFound: a semantic absence.
		other := &api.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "r08-" + uuid.NewString(),
				Namespace:   testNamespace,
				Labels:      map[string]string{"osac.openshift.io/clusterorder-uuid": "cluster"},
				Annotations: map[string]string{"osac.openshift.io/tenant": tenant},
			},
			Spec: *co.Spec.DeepCopy(),
		}
		Expect(k8sClient.Create(ctx, other)).To(Succeed())
		DeferCleanup(func() {
			latest := &api.ClusterOrder{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(other), latest) == nil {
				latest.Finalizers = nil
				_ = k8sClient.Update(ctx, latest)
				if latest.DeletionTimestamp.IsZero() {
					_ = k8sClient.Delete(ctx, latest)
				}
			}
			_ = k8sClient.Delete(ctx, newInfraEnv(other.Name+"-infraenv"))
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: other.Name + "-pull-secret", Namespace: other.Namespace}})
		})
		other.Status.Workers = []api.WorkerStatus{{
			Name: "r08-b", Kind: "BareMetalInstance", NodeSet: "standard", InstanceType: "standard",
			Phase: "WaitingForAgent", CreationTimestamp: metav1.Now(),
			Instance: api.WorkerInstanceReference{Name: "r08-b", ID: "gone-bmi"},
		}}
		Expect(k8sClient.Status().Update(ctx, other)).To(Succeed())
		reconcileOrder := func(order *api.ClusterOrder) (reconcile.Result, error) {
			return r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(order)})
		}
		readOrder := func(order *api.ClusterOrder) *api.ClusterOrder {
			GinkgoHelper()
			latest := &api.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(order), latest)).To(Succeed())
			return latest
		}

		// Order A: a transport outage persists an order-scoped condition with the
		// bounded unavailable delay and retains the recorded incarnation.
		fc.SetListEmptyOnce()
		fc.SetGetError(workerA.Instance.ID, fmt.Errorf("%w: %w",
			baremetalworker.ErrFulfillmentServiceUnavailable, status.Error(codes.Unavailable, "R08 outage")))
		result, err := reconcileOrder(co)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(5 * time.Minute))
		expectingOutage := readOrder(co)
		Expect(apimeta.IsStatusConditionTrue(expectingOutage.Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeTrue())
		Expect(expectingOutage.Status.Workers).To(ConsistOf(workerA))

		// Order B: an authoritative NotFound prunes the stale slot even while A is
		// unavailable, and neither order's condition affects the other. The first
		// invocation only records the finalizer; the second observes and prunes.
		for range 2 {
			result, err = reconcileOrder(other)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Second))
		}
		pruned := readOrder(other)
		Expect(pruned.Status.Workers).To(BeEmpty())
		Expect(apimeta.IsStatusConditionTrue(pruned.Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeFalse())
		Expect(apimeta.IsStatusConditionTrue(readOrder(co).Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeTrue(), "order B's success must not clear order A's outage")

		// Recovery is explicit: the next successful invocation for A clears the
		// condition and keeps the recorded incarnation.
		fc.SetGetError(workerA.Instance.ID, nil)
		_, err = reconcileOrder(co)
		Expect(err).NotTo(HaveOccurred())
		recovered := readOrder(co)
		Expect(apimeta.IsStatusConditionTrue(recovered.Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeFalse())
		Expect(recovered.Status.Workers).To(ConsistOf(workerA))
	})
	It("repairs identity and early Ready phase before the InfraEnv gate", func() {
		ready()
		reserveExistingWorker(co, "recorded")
		bmi, err := fc.CreateBareMetalInstance(ctx, privatev1.BareMetalInstance_builder{Id: "owned-id", Metadata: privatev1.Metadata_builder{Name: "recorded", Tenant: tenant, Labels: map[string]string{"osac.openshift.io/cluster-order": co.Name}, Annotations: map[string]string{"osac.openshift.io/owner-reference": "ClusterOrder/" + co.Name}}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		fc.SetHostMAC(bmi.GetId(), "aa:bb:cc:dd:ee:ff")
		agent := &unstructured.Unstructured{}
		agent.SetGroupVersionKind(agentGVK)
		agent.SetName(co.Name + "-agent")
		agent.SetNamespace(co.Namespace)
		agent.SetLabels(map[string]string{"infraenvs.agent-install.openshift.io": co.Name + "-infraenv", "osac.openshift.io/worker-name": "recorded"})
		Expect(unstructured.SetNestedField(agent.Object, true, "spec", "approved")).To(Succeed())
		Expect(unstructured.SetNestedSlice(agent.Object, []interface{}{map[string]interface{}{"macAddress": "aa:bb:cc:dd:ee:ff"}}, "status", "inventory", "interfaces")).To(Succeed())
		Expect(unstructured.SetNestedField(agent.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, agent) })
		infra := newInfraEnv(co.Name + "-infraenv")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(infra), infra)).To(Succeed())
		unstructured.RemoveNestedField(infra.Object, "status", "bootArtifacts", "discoveryIgnitionURL")
		Expect(k8sClient.Update(ctx, infra)).To(Succeed())
		getsBefore, createsBefore := len(fc.GetCalls()), len(fc.CreateCalls())
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		repaired := getOrder().Status.Workers[0]
		Expect(repaired.Instance.ID).To(Equal("owned-id"))
		Expect(repaired.Phase).To(Equal("Ready"))
		Expect(repaired.ReadySince).NotTo(BeNil())
		Expect(fc.GetCalls()).To(HaveLen(getsBefore))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
	})
	It("does not record a recreated InfraEnv UID when stale-failure status persistence fails", func() {
		old := provision()
		latest := getOrder()
		storedUID := latest.Annotations["osac.openshift.io/infraenv-uid"]
		Expect(storedUID).NotTo(BeEmpty())
		infra := newInfraEnv(co.Name + "-infraenv")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(infra), infra)).To(Succeed())
		Expect(k8sClient.Delete(ctx, infra)).To(Succeed())
		// The replacement models the object the reconciler recreates for an
		// authoritatively absent InfraEnv: same name, same owner, new UID.
		replacement := newOwnedInfraEnv(co)
		Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
		Expect(setWorkerIgnitionURL(ctx, replacement.GetName(), co.Namespace, ignition.URL())).To(Succeed())
		interrupted := errors.New("stale failure persistence failed")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: interrupted, fail: func(latest *api.ClusterOrder) bool {
			return len(latest.Status.Workers) > 0 && latest.Status.Workers[0].Phase == "Failed"
		}})
		_, err := run()
		Expect(errors.Is(err, interrupted)).To(BeTrue())
		latest = getOrder()
		Expect(latest.Annotations["osac.openshift.io/infraenv-uid"]).To(Equal(storedUID))
		Expect(latest.Status.Workers).To(ConsistOf(old))
		Expect(fc.CreateCalls()).To(HaveLen(1))
		Expect(fc.DeleteCalls()).To(BeEmpty())
	})
	It("restarts after a real status conflict without overwriting another writer", func() {
		old := provision()
		fc.SetHostMAC(old.Instance.ID, "aa:bb:cc:dd:ee:44")
		agent := &unstructured.Unstructured{}
		agent.SetGroupVersionKind(agentGVK)
		agent.SetName(co.Name + "-agent")
		agent.SetNamespace(co.Namespace)
		agent.SetLabels(map[string]string{"infraenvs.agent-install.openshift.io": co.Name + "-infraenv", "osac.openshift.io/worker-name": old.Name})
		Expect(unstructured.SetNestedField(agent.Object, true, "spec", "approved")).To(Succeed())
		Expect(unstructured.SetNestedMap(agent.Object, map[string]interface{}{"name": co.Name, "namespace": co.Namespace}, "spec", "clusterDeploymentName")).To(Succeed())
		Expect(unstructured.SetNestedSlice(agent.Object, []interface{}{map[string]interface{}{"macAddress": "aa:bb:cc:dd:ee:44"}}, "status", "inventory", "interfaces")).To(Succeed())
		Expect(unstructured.SetNestedField(agent.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, agent) })
		injected := false
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, fail: func(candidate *api.ClusterOrder) bool {
			if !injected && candidate.Status.ReadyWorkers != nil && *candidate.Status.ReadyWorkers == 1 {
				injected = true
				latest := getOrder()
				apimeta.SetStatusCondition(&latest.Status.Conditions, metav1.Condition{Type: "ConcurrentOwner", Status: metav1.ConditionTrue, Reason: "Preserved", LastTransitionTime: metav1.Now()})
				Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			}
			// The underlying optimistic Patch now conflicts with the real apiserver.
			return false
		}})
		// The first invocation persists the phase repair, aggregates and conditions
		// in one write. Another status writer wins the optimistic race first, so the
		// write is rejected and the invocation restarts.
		_, err := run()
		Expect(err).To(HaveOccurred())
		Expect(injected).To(BeTrue())
		latest := getOrder()
		Expect(latest.Status.Workers).To(HaveLen(1))
		Expect(latest.Status.Workers[0].Phase).To(Equal("WaitingForAgent"),
			"the rejected write must not overwrite the concurrent writer")
		Expect(apimeta.IsStatusConditionTrue(latest.Status.Conditions, "ConcurrentOwner")).To(BeTrue())
		// A fresh invocation observes the persisted phase and converges the aggregate
		// fields without rebasing the stale calculation over the concurrent
		// worker/condition update.
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		latest = getOrder()
		Expect(latest.Status.Workers).To(HaveLen(1))
		Expect(latest.Status.Workers[0].Phase).To(Equal("Ready"))
		Expect(apimeta.IsStatusConditionTrue(latest.Status.Conditions, "ConcurrentOwner")).To(BeTrue())
		Expect(latest.Status.CurrentWorkers).NotTo(BeNil())
		Expect(*latest.Status.CurrentWorkers).To(Equal(int32(1)))
		Expect(latest.Status.ReadyWorkers).NotTo(BeNil())
		Expect(*latest.Status.ReadyWorkers).To(Equal(int32(1)))
		Expect(latest.Status.DesiredWorkers).NotTo(BeNil())
		Expect(*latest.Status.DesiredWorkers).To(Equal(int32(1)))
		Expect(fc.CreateCalls()).To(HaveLen(1))
	})

	It("propagates a real Agent binding conflict without takeover", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:55"
		fc.SetHostMAC(old.Instance.ID, mac)
		agentName := co.Name + "-agent"
		Expect(createWorkerAgent(ctx, workerAgentFixture{
			Name: agentName, Namespace: co.Namespace, MAC: mac,
		})).To(Succeed())
		// The cluster-order label models the controller's watch filter; the Agent is
		// deliberately left unbound so the next reconcile attempts late binding.
		agent := getAgent(agentName)
		agentLabels := agent.GetLabels()
		if agentLabels == nil {
			agentLabels = map[string]string{}
		}
		agentLabels["osac.openshift.io/cluster-order"] = co.Name
		agent.SetLabels(agentLabels)
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, agent) })

		createsBefore := len(fc.CreateCalls())
		patches := 0
		competingRV := ""
		r = buildReconciler(&agentPatchFaultClient{Client: k8sClient, beforeAgentPatch: func(ctx context.Context, patched *unstructured.Unstructured) error {
			patches++
			// A competing writer rebinds the Agent after the reconciler's fresh read but
			// before its optimistic Patch, advancing the live resource version. The
			// worker-name label is left unset so a fresh invocation must refuse adoption
			// through the binding guard rather than skipping an already-labelled Agent.
			live := &unstructured.Unstructured{}
			live.SetGroupVersionKind(agentGVK)
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(patched), live); err != nil {
				return err
			}
			if err := unstructured.SetNestedMap(live.Object, map[string]interface{}{
				"name": "other-cluster", "namespace": co.Namespace,
			}, "spec", "clusterDeploymentName"); err != nil {
				return err
			}
			if err := k8sClient.Update(ctx, live); err != nil {
				return err
			}
			competingRV = live.GetResourceVersion()
			return nil
		}})

		// The optimistic Patch carries the stale base resource version and is rejected.
		_, err := run()
		Expect(err).To(HaveOccurred())
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected a propagated optimistic-lock conflict, got %v", err)
		Expect(patches).To(Equal(1), "exactly one Agent patch attempt, no in-reconcile retry")

		// No takeover: the competing binding and its resource version survive untouched.
		live := getAgent(agentName)
		Expect(live.GetResourceVersion()).To(Equal(competingRV))
		Expect(live.GetLabels()).NotTo(HaveKey("osac.openshift.io/worker-name"))
		competingName, _, _ := unstructured.NestedString(live.Object, "spec", "clusterDeploymentName", "name")
		Expect(competingName).To(Equal("other-cluster"))

		// The interrupted invocation persisted no worker progress and caused no external effect.
		interrupted := getOrder()
		Expect(interrupted.Status.Workers).To(HaveLen(1))
		Expect(interrupted.Status.Workers[0].Name).To(Equal(old.Name))
		Expect(interrupted.Status.Workers[0].Phase).To(Equal("WaitingForAgent"))
		Expect(interrupted.Status.Workers[0].Instance).To(Equal(old.Instance))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(fc.DeleteCalls()).To(BeEmpty())

		// A fresh invocation respects the competing binding and refuses to adopt it.
		r = buildReconciler(k8sClient)
		_, err = run()
		Expect(err).To(MatchError(ContainSubstring("bound to another cluster deployment")))
		Expect(getAgent(agentName).GetLabels()).NotTo(HaveKey("osac.openshift.io/worker-name"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))

		// Once the test owner releases the competing binding, OSAC may approve
		// and label the Agent; CAP-Agent owns the ClusterDeployment binding.
		released := getAgent(agentName)
		unstructured.RemoveNestedField(released.Object, "spec", "clusterDeploymentName")
		Expect(k8sClient.Update(ctx, released)).To(Succeed())
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		prepared := getAgent(agentName)
		Expect(prepared.GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", old.Name))
		_, hasDeployment, err := unstructured.NestedFieldNoCopy(prepared.Object, "spec", "clusterDeploymentName")
		Expect(err).NotTo(HaveOccurred())
		Expect(hasDeployment).To(BeFalse(), "OSAC must leave the ClusterDeployment binding to CAP-Agent")
	})

	It("recovers a Failed ID-less reference during deletion without history reset or allocation", func() {
		ready()
		reserveExistingWorker(co, "failed-reservation")
		latest := getOrder()
		w := &latest.Status.Workers[0]
		w.Phase = "Failed"
		w.AttemptCount = 4
		w.LastFailureReason = "previous"
		future := metav1.NewTime(time.Now().Add(time.Hour))
		w.NextRetryTime = &future
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		_, err := fc.CreateBareMetalInstance(ctx, privatev1.BareMetalInstance_builder{Id: "old-bmi", Metadata: privatev1.Metadata_builder{Name: "failed-reservation", Tenant: tenant, DeletionTimestamp: timestamppb.Now(), Labels: map[string]string{"osac.openshift.io/cluster-order": co.Name}, Annotations: map[string]string{"osac.openshift.io/owner-reference": "ClusterOrder/" + co.Name}}.Build(), Status: privatev1.BareMetalInstanceStatus_builder{State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Delete(ctx, latest)).To(Succeed())
		createsBefore := len(fc.CreateCalls())
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		// ID recovery is a durable observation boundary. Deletion proceeds only
		// on the next explicit invocation from the fresh persisted reference.
		result, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second)) // Persist retirement before mutation.
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Unbinding"))
		result, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
		Expect(fc.DeleteCalls()).To(BeEmpty(), "deletion metadata proves the request is already persisted")
		recovered := getOrder().Status.Workers
		Expect(recovered).To(HaveLen(1))
		Expect(recovered[0].Instance.ID).To(Equal("old-bmi"))
		Expect(recovered[0].AttemptCount).To(Equal(int32(4)))
		Expect(recovered[0].LastFailureReason).To(Equal("previous"))
		Expect(recovered[0].NextRetryTime).NotTo(BeNil())
		Expect(recovered[0].Phase).To(Equal("Deleting"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(fc.GetInstanceTypeCalls()).To(BeEmpty())
	})

	// registerUnboundAgent places a MAC-correlated but not-yet-bound Agent in the
	// cluster-order watch filter, so the next reconcile may late-bind it.
	registerUnboundAgent := func(name, mac string) *unstructured.Unstructured {
		GinkgoHelper()
		Expect(createWorkerAgent(ctx, workerAgentFixture{
			Name: name, Namespace: co.Namespace, MAC: mac,
		})).To(Succeed())
		agent := getAgent(name)
		labels := agent.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels["osac.openshift.io/cluster-order"] = co.Name
		agent.SetLabels(labels)
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, agent) })
		return getAgent(name)
	}

	Context("independent worker cleanup", func() {
		var failed, reserved api.WorkerStatus
		var createErr error
		var creates int

		BeforeEach(func() {
			failed = provision()
			markFailed()
			step()
			latest := getOrder()
			latest.Spec.NodeRequests = append(latest.Spec.NodeRequests, api.NodeRequest{
				NodeSet: "pending", NumberOfNodes: 1,
				BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"},
			})
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			step()
			Expect(getOrder().Status.Workers).To(HaveLen(2))
			reserved = getOrder().Status.Workers[1]
			Expect(reserved.CreateState).To(Equal(api.WorkerCreateStateReserved))
			createErr = status.Error(codes.Internal, "Create failed")
			fc.SetCreateError(createErr)
			creates = len(fc.CreateCalls())
		})

		DescribeTable("cleans a failed worker when recording the InfraEnv UID is rejected", func(rejection error) {
			const uidKey = "osac.openshift.io/infraenv-uid"

			latest := getOrder()
			delete(latest.Annotations, uidKey)
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())

			r = buildReconciler(&infraEnvUIDPatchFaultClient{Client: k8sClient, err: rejection})

			_, err := run()

			Expect(errors.Is(err, rejection)).To(BeTrue())
			Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
			Expect(fc.CreateCalls()).To(HaveLen(creates))
			Expect(getOrder().Annotations).NotTo(HaveKey(uidKey))
		},
			Entry("Forbidden", apierrors.NewForbidden(
				api.GroupVersion.WithResource("clusterorders").GroupResource(),
				"order", errors.New("UID annotation denied"),
			)),
			Entry("Invalid", apierrors.NewInvalid(
				api.GroupVersion.WithKind("ClusterOrder").GroupKind(),
				"order", field.ErrorList{field.TooLong(field.NewPath("metadata", "annotations"), "", 256*1024)},
			)),
		)

		It("cleans a failed worker while another worker's initial Create keeps failing", func() {
			expected := reserved
			expected.CreateState = api.WorkerCreateStateAttempted
			for attempt := range 3 {
				_, err := run()
				Expect(errors.Is(err, createErr)).To(BeTrue())
				Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
				calls := fc.CreateCalls()
				Expect(calls).To(HaveLen(creates + attempt + 1))
				Expect(calls[len(calls)-1].GetMetadata().GetName()).To(Equal(reserved.Instance.Name))
				pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
				Expect(ok).To(BeTrue())
				Expect(pending).To(Equal(expected))
			}
			retrying, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(retrying.Instance.ID).To(BeEmpty())
			Expect(retrying.NextRetryTime).NotTo(BeNil())
		})

		It("cleans a failed worker while another worker's retry Create keeps failing", func() {
			latest := getOrder()
			retry := &latest.Status.Workers[1]
			retry.Phase = "Failed"
			retry.AttemptCount = 2
			retry.RetryCount = 2
			retry.LastFailureReason = "AgentRegistrationTimeout"
			past := metav1.NewTime(time.Now().Add(-time.Minute))
			retry.NextRetryTime = &past
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			expected := getOrder().Status.Workers[1]
			expected.CreateState = api.WorkerCreateStateAttempted

			for attempt := range 3 {
				_, err := run()
				Expect(errors.Is(err, createErr)).To(BeTrue())
				Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
				calls := fc.CreateCalls()
				Expect(calls).To(HaveLen(creates + attempt + 1))
				Expect(calls[len(calls)-1].GetMetadata().GetName()).To(Equal(reserved.Instance.Name))
				pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
				Expect(ok).To(BeTrue())
				Expect(pending).To(Equal(expected))
			}
			retrying, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(retrying.Instance.ID).To(BeEmpty())
			Expect(retrying.NextRetryTime).NotTo(BeNil())
		})

		It("cleans a failed worker when another worker's later Create is rejected", func() {
			expected := reserved
			expected.CreateState = api.WorkerCreateStateAttempted
			latest := getOrder()
			latest.Status.Workers[1] = expected
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			rejected := status.Error(codes.ResourceExhausted, "quota exhausted")
			fc.SetCreateError(rejected)

			for attempt := range 2 {
				_, err := run()

				Expect(errors.Is(err, rejected)).To(BeTrue())
				Expect(status.Code(err)).To(Equal(codes.ResourceExhausted))
				Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
				calls := fc.CreateCalls()
				Expect(calls).To(HaveLen(creates + attempt + 1))
				Expect(calls[len(calls)-1].GetMetadata().GetName()).To(Equal(expected.Instance.Name))
				pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
				Expect(ok).To(BeTrue())
				Expect(pending).To(Equal(expected))
			}
			cleaned, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(cleaned.Instance.ID).To(BeEmpty())
			Expect(cleaned.NextRetryTime).NotTo(BeNil())
		})

		It("cleans a failed worker while NodePool listing fails", func() {
			latest := getOrder()
			latest.Status.ClusterReference = &api.ClusterOrderClusterReferenceType{Namespace: co.Namespace, HostedClusterName: co.Name}
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			readErr := apierrors.NewServiceUnavailable("NodePool listing failed")
			r = buildReconciler(&workerReadFaultClient{Client: k8sClient, nodePoolErr: readErr})

			for range 2 {
				_, err := run()

				Expect(errors.Is(err, readErr)).To(BeTrue())
				Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
				Expect(fc.CreateCalls()).To(HaveLen(creates))
				pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
				Expect(ok).To(BeTrue())
				Expect(pending).To(Equal(reserved))
			}
			cleaned, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(cleaned.Instance.ID).To(BeEmpty())
			Expect(cleaned.NextRetryTime).NotTo(BeNil())
		})

		It("requests failed-worker deletion while another worker's fresh Agent read fails", func() {
			fc.SetCreateError(nil)
			fc.SetPendingDeletion(true)
			step()
			pending := getOrder().Status.Workers[1]
			Expect(pending.Instance.ID).NotTo(BeEmpty())
			fc.SetHostMAC(failed.Instance.ID, "aa:bb:cc:dd:ee:91")
			fc.SetHostMAC(pending.Instance.ID, "aa:bb:cc:dd:ee:92")
			agent := registerUnboundAgent(co.Name+"-pending-agent", "aa:bb:cc:dd:ee:92")
			Expect(unstructured.SetNestedField(agent.Object, false, "spec", "approved")).To(Succeed())
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			readErr := apierrors.NewServiceUnavailable("Agent read failed")
			c := &workerReadFaultClient{Client: k8sClient, agentErr: readErr}
			r = baremetalworker.NewReconciler(c, c, scheme.Scheme, provider, baremetalworker.NewIgnitionFetcher(nil), recorder, testNamespace)

			for range 2 {
				_, err := run()

				Expect(errors.Is(err, readErr)).To(BeTrue())
				Expect(fc.DeleteCalls()).To(Equal([]string{failed.Instance.ID}))
				Expect(fc.CreateCalls()).To(HaveLen(creates + 1))
				worker, ok := workerStatusByName(getOrder().Status.Workers, pending.Name)
				Expect(ok).To(BeTrue())
				Expect(worker).To(Equal(pending))
				unchanged := getAgent(agent.GetName())
				Expect(unchanged.GetLabels()).NotTo(HaveKey("osac.openshift.io/worker-name"))
				Expect(unchanged.Object["spec"]).To(HaveKeyWithValue("approved", false))
			}
			waiting, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(waiting.Instance).To(Equal(failed.Instance))
			Expect(waiting.NextRetryTime).To(BeNil())

			c.agentErr = nil
			step()
			Expect(getAgent(agent.GetName()).GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", pending.Name))
			fc.CompleteDeletion(failed.Instance.ID)
			for range 3 {
				step()
			}
			cleaned, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
			Expect(ok).To(BeTrue())
			Expect(cleaned.Instance.ID).To(BeEmpty())
			Expect(cleaned.NextRetryTime).NotTo(BeNil())
		})

		It("stops cleanup after a real reservation conflict", func() {
			latest := getOrder()
			latest.Status.Workers = latest.Status.Workers[:1]
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			before := getOrder().Status.Workers
			injected := false
			r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, fail: func(next *api.ClusterOrder) bool {
				if !injected && len(next.Status.Workers) == 2 {
					injected = true
					latest := getOrder()
					latest.SetStatusCondition("ConcurrentOwner", metav1.ConditionTrue, "preserved", "RaceFixture")
					Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
				}
				return false
			}})

			_, err := run()

			Expect(apierrors.IsConflict(err)).To(BeTrue())
			Expect(injected).To(BeTrue())
			Expect(getOrder().Status.Workers).To(Equal(before))
			Expect(apimeta.IsStatusConditionTrue(getOrder().Status.Conditions, "ConcurrentOwner")).To(BeTrue())
			Expect(fc.CreateCalls()).To(HaveLen(creates))
			Expect(fc.DeleteCalls()).To(BeEmpty())
		})

		It("stops cleanup when a creation-input condition cannot be saved", func() {
			fc.AddClusterVersion(privatev1.ClusterVersion_builder{Id: "version", Spec: privatev1.ClusterVersionSpec_builder{}.Build()}.Build())
			writeErr := apierrors.NewServiceUnavailable("status write failed")
			r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: writeErr, fail: func(next *api.ClusterOrder) bool {
				return apimeta.IsStatusConditionTrue(next.Status.Conditions, api.ConditionRHCOSImageNotFound)
			}})
			before := getOrder().Status.Workers

			_, err := run()

			Expect(errors.Is(err, writeErr)).To(BeTrue())
			Expect(getOrder().Status.Workers).To(Equal(before))
			Expect(fc.CreateCalls()).To(HaveLen(creates))
			Expect(fc.DeleteCalls()).To(BeEmpty())
		})

		It("stops cleanup after a real idle-capacity condition conflict", func() {
			latest := getOrder()
			latest.Status.Workers[1].Phase = "Failed"
			future := metav1.NewTime(time.Now().Add(time.Hour))
			latest.Status.Workers[1].NextRetryTime = &future
			latest.SetStatusCondition(api.ConditionFulfillmentServiceUnavailable, metav1.ConditionTrue, "unavailable", "Unavailable")
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			before := getOrder().Status.Workers
			injected := false
			r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, fail: func(next *api.ClusterOrder) bool {
				if !injected && apimeta.IsStatusConditionFalse(next.Status.Conditions, api.ConditionFulfillmentServiceUnavailable) {
					injected = true
					latest := getOrder()
					latest.SetStatusCondition("ConcurrentOwner", metav1.ConditionTrue, "preserved", "RaceFixture")
					Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
				}
				return false
			}})

			_, err := run()

			Expect(apierrors.IsConflict(err)).To(BeTrue())
			Expect(injected).To(BeTrue())
			Expect(getOrder().Status.Workers).To(Equal(before))
			Expect(apimeta.IsStatusConditionTrue(getOrder().Status.Conditions, "ConcurrentOwner")).To(BeTrue())
			Expect(fc.CreateCalls()).To(HaveLen(creates))
			Expect(fc.DeleteCalls()).To(BeEmpty())
		})

		It("defers cleanup when the worker plan changes during a failed Create", func() {
			provider = &workerCreateRaceClient{FulfillmentClient: fc, beforeCreate: func() {
				latest := getOrder()
				latest.Spec.NodeRequests[1].NumberOfNodes = 2
				Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			}}
			r = buildReconciler(k8sClient)

			result, err := run()

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Second))
			latest := getOrder()
			Expect(latest.Spec.NodeRequests[1].NumberOfNodes).To(Equal(2))
			Expect(latest.Status.Workers).To(HaveLen(2))
			Expect(latest.Status.Workers[0].Instance).To(Equal(failed.Instance))
			Expect(latest.Status.Workers[1].CreateState).To(Equal(api.WorkerCreateStateAttempted))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			Expect(fc.CreateCalls()).To(HaveLen(creates + 1))
		})

		It("defers cleanup to the teardown gate when deletion starts during a failed Create", func() {
			latest := getOrder()
			latest.Spec.SupportsAutomaticCaaSEndpoints = true
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			provider = &workerCreateRaceClient{FulfillmentClient: fc, beforeCreate: func() {
				Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
			}}
			r = buildReconciler(k8sClient)
			r.NetworkingProvisioningEnabled = false

			result, err := run()

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Second))
			latest = getOrder()
			Expect(latest.DeletionTimestamp.IsZero()).To(BeFalse())
			Expect(apimeta.IsStatusConditionTrue(latest.Status.Conditions,
				string(api.ClusterOrderConditionClusterTeardownReady))).To(BeFalse())
			Expect(latest.Status.Workers[0].Instance).To(Equal(failed.Instance))
			Expect(latest.Status.Workers[1].CreateState).To(Equal(api.WorkerCreateStateAttempted))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			Expect(fc.CreateCalls()).To(HaveLen(creates + 1))
		})
	})

	It("cleans a failed worker while another worker waits for its instance type", func() {
		failed := provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.NodeRequests = append(latest.Spec.NodeRequests, api.NodeRequest{
			NodeSet: "pending", NumberOfNodes: 1,
			BareMetal: &api.BareMetalNodeSpec{InstanceType: "missing-type"},
		})
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step()
		reserved := getOrder().Status.Workers[1]
		Expect(reserved.Instance.ID).To(BeEmpty())
		creates := len(fc.CreateCalls())

		for range 3 {
			Expect(step().RequeueAfter).To(BeNumerically(">", 0))
		}

		Expect(fc.GetInstanceTypeCalls()).To(ContainElement("missing-type"))
		Expect(fc.DeleteCalls()).To(ContainElement(failed.Instance.ID))
		retrying, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retrying.Instance.ID).To(BeEmpty())
		Expect(retrying.NextRetryTime).NotTo(BeNil())
		pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
		Expect(ok).To(BeTrue())
		Expect(pending).To(Equal(reserved))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})

	It("cleans a failed worker when another worker's instance-type lookup is denied", func() {
		failed := provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.NodeRequests = append(latest.Spec.NodeRequests, api.NodeRequest{
			NodeSet: "pending", NumberOfNodes: 1,
			BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"},
		})
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step()
		reserved := getOrder().Status.Workers[1]
		denied := status.Error(codes.PermissionDenied, "instance-type lookup denied")
		fc.SetInstanceTypeError(denied)
		creates := len(fc.CreateCalls())

		_, err := run()
		Expect(errors.Is(err, denied)).To(BeTrue())
		Expect(fc.DeleteCalls()).To(ContainElement(failed.Instance.ID))
		retained, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retained.Instance).To(Equal(failed.Instance))

		_, err = run()
		Expect(errors.Is(err, denied)).To(BeTrue())
		retrying, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retrying.Instance.ID).To(BeEmpty())
		Expect(retrying.NextRetryTime).NotTo(BeNil())
		pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
		Expect(ok).To(BeTrue())
		Expect(pending).To(Equal(reserved))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})

	It("cleans a failed worker when another worker has no stored fabric interface", func() {
		// Create the fixture with its immutable attachment and a valid first node set.
		Expect(k8sClient.Delete(ctx, co)).To(Succeed())
		co.ObjectMeta = metav1.ObjectMeta{
			Name: co.Name, Namespace: co.Namespace, Labels: co.Labels, Annotations: co.Annotations,
		}
		co.Spec.NetworkAttachment = &api.ClusterNetworkAttachment{SubnetRef: "subnet"}
		co.Spec.NodeRequests[0].BareMetal.FabricInterface = "data-0"
		Expect(k8sClient.Create(ctx, co)).To(Succeed())
		failed := provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.NodeRequests = append(latest.Spec.NodeRequests, api.NodeRequest{
			NodeSet: "pending", NumberOfNodes: 1,
			BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"},
		})
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step()
		reserved := getOrder().Status.Workers[1]
		creates := len(fc.CreateCalls())

		_, err := run()
		Expect(err).To(MatchError(ContainSubstring("no stored fabric interface")))
		Expect(fc.DeleteCalls()).To(ContainElement(failed.Instance.ID))
		retained, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retained.Instance).To(Equal(failed.Instance))

		_, err = run()
		Expect(err).To(MatchError(ContainSubstring("no stored fabric interface")))
		retrying, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retrying.Instance.ID).To(BeEmpty())
		Expect(retrying.NextRetryTime).NotTo(BeNil())
		pending, ok := workerStatusByName(getOrder().Status.Workers, reserved.Name)
		Expect(ok).To(BeTrue())
		Expect(pending).To(Equal(reserved))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})

	It("defers cleanup when the worker plan changes during an image wait", func() {
		provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step()
		before := getOrder()
		Expect(before.Status.Workers).To(HaveLen(2))
		provider = &workerDiskImageRaceClient{
			FulfillmentClient: fc,
			beforeRead: func() {
				latest := getOrder()
				latest.Spec.NodeRequests[0].NumberOfNodes = 3
				Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			},
			readErr: status.Error(codes.NotFound, "disk image not found"),
		}
		r = buildReconciler(k8sClient)
		creates := len(fc.CreateCalls())

		result, err := run()

		latest = getOrder()
		Expect(latest.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3))
		Expect(fc.DeleteCalls()).To(BeEmpty())
		Expect(latest.Status.Workers).To(Equal(before.Status.Workers))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
	})

	It("defers cleanup when the worker plan changes during an image error", func() {
		provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step()
		before := getOrder()
		Expect(before.Status.Workers).To(HaveLen(2))
		provider = &workerDiskImageRaceClient{
			FulfillmentClient: fc,
			beforeRead: func() {
				latest := getOrder()
				latest.Spec.NodeRequests[0].NumberOfNodes = 3
				Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			},
			readErr: status.Error(codes.PermissionDenied, "disk image lookup denied"),
		}
		r = buildReconciler(k8sClient)
		creates := len(fc.CreateCalls())

		result, err := run()

		latest = getOrder()
		Expect(latest.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3))
		Expect(fc.DeleteCalls()).To(BeEmpty())
		Expect(latest.Status.Workers).To(Equal(before.Status.Workers))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
	})

	It("defers cleanup when cluster deletion starts during creation input reads", func() {
		failed := provision()
		markFailed()
		step() // Persist the cleared readiness interval before testing cleanup.
		latest := getOrder()
		latest.Spec.SupportsAutomaticCaaSEndpoints = true
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		r.NetworkingProvisioningEnabled = false
		step()
		Expect(getOrder().Status.Workers).To(HaveLen(2))
		provider = &workerDiskImageRaceClient{FulfillmentClient: fc, beforeRead: func() {
			Expect(k8sClient.Delete(ctx, getOrder())).To(Succeed())
		}}
		r = buildReconciler(k8sClient)
		r.NetworkingProvisioningEnabled = false
		creates := len(fc.CreateCalls())

		Expect(step().RequeueAfter).To(BeNumerically(">", 0))

		deleting := getOrder()
		Expect(deleting.DeletionTimestamp.IsZero()).To(BeFalse())
		Expect(apimeta.IsStatusConditionTrue(deleting.Status.Conditions, string(api.ClusterOrderConditionClusterTeardownReady))).To(BeFalse())
		Expect(fc.DeleteCalls()).To(BeEmpty())
		Expect(step().RequeueAfter).To(BeNumerically(">", 0))
		Expect(fc.DeleteCalls()).To(BeEmpty())
		retained, ok := workerStatusByName(getOrder().Status.Workers, failed.Name)
		Expect(ok).To(BeTrue())
		Expect(retained.Instance).To(Equal(failed.Instance))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})

	provisionTwoWorkers := func() (api.WorkerStatus, api.WorkerStatus) {
		GinkgoHelper()
		first := provision()
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step() // Save the second worker's reservation.
		step() // Create its instance.
		workers := getOrder().Status.Workers
		Expect(workers).To(HaveLen(2))
		Expect(workers[0].Name).To(Equal(first.Name))
		Expect(workers[1].Instance.ID).NotTo(BeEmpty())
		return workers[0], workers[1]
	}

	Context("independent worker retirement", func() {
		var retained, retiring api.WorkerStatus
		var agent, np *unstructured.Unstructured
		var creates int

		BeforeEach(func() {
			retained, retiring = provisionTwoWorkers()
			latest := getOrder()
			latest.Spec.NodeRequests[0].NumberOfNodes = 1
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			step()
			latest = getOrder()
			Expect(latest.Status.Workers[1].Name).To(Equal(retiring.Name))
			retiring = latest.Status.Workers[1]
			Expect(retiring.Phase).To(Equal("Unbinding"))
			latest.Status.ClusterReference = &api.ClusterOrderClusterReferenceType{Namespace: co.Namespace, HostedClusterName: co.Name}
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())

			fc.SetHostMAC(retained.Instance.ID, "aa:bb:cc:dd:ee:81")
			agent = registerUnboundAgent(co.Name+"-retained-agent", "aa:bb:cc:dd:ee:81")
			Expect(unstructured.SetNestedField(agent.Object, false, "spec", "approved")).To(Succeed())
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			np = &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "hypershift.openshift.io/v1beta1", "kind": "NodePool",
				"metadata": map[string]interface{}{
					"name": co.Name + "-workers", "namespace": co.Namespace,
					"labels": map[string]interface{}{"osac.openshift.io/cluster-order": co.Name, "osac.openshift.io/node-set": "standard"},
				},
				"spec": map[string]interface{}{"clusterName": co.Name, "replicas": int64(2)},
			}}
			Expect(k8sClient.Create(ctx, np)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, np))).To(Succeed())
			})
			creates = len(fc.CreateCalls())
		})

		AfterEach(func() {
			worker, ok := workerStatusByName(getOrder().Status.Workers, retained.Name)
			Expect(ok).To(BeTrue())
			Expect(worker.Instance).To(Equal(retained.Instance))
			Expect(getAgent(agent.GetName()).GetUID()).To(Equal(agent.GetUID()))
			Expect(fc.DeleteCalls()).NotTo(ContainElement(retained.Instance.ID))
			Expect(fc.CreateCalls()).To(HaveLen(creates))
		})

		It("approves the retained Agent when the retiring BMI is absent", func() {
			fc.CompleteDeletion(retiring.Instance.ID)

			for range 8 {
				step()
			}

			worker, ok := workerStatusByName(getOrder().Status.Workers, retained.Name)
			Expect(ok).To(BeTrue())
			Expect(worker.Phase).To(Equal("Binding"))
			approved := getAgent(agent.GetName())
			Expect(approved.GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", retained.Name))
			Expect(approved.Object["spec"]).To(HaveKeyWithValue("approved", true))
			_, retiringPresent := workerStatusByName(getOrder().Status.Workers, retiring.Name)
			Expect(retiringPresent).To(BeFalse())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(np), np)).To(Succeed())
			Expect(np.Object["spec"]).To(HaveKeyWithValue("replicas", int64(1)))
		})

		It("updates capacity and approves the retained Agent while detach is pending", func() {
			bound := cleanupAgent(retiring, "bound")
			Expect(unstructured.SetNestedField(bound.Object, map[string]interface{}{"name": co.Name, "namespace": co.Namespace}, "spec", "clusterDeploymentName")).To(Succeed())
			Expect(k8sClient.Update(ctx, bound)).To(Succeed())
			latest := getOrder()
			Expect(latest.Status.Workers[1].Name).To(Equal(retiring.Name))
			latest.Status.Workers[1].Agent = &api.WorkerAgentReference{Name: bound.GetName(), UID: string(bound.GetUID())}
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())

			for range 8 {
				step()
			}

			approved := getAgent(agent.GetName())
			Expect(approved.GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", retained.Name))
			Expect(approved.Object["spec"]).To(HaveKeyWithValue("approved", true))
			pending, ok := workerStatusByName(getOrder().Status.Workers, retiring.Name)
			Expect(ok).To(BeTrue())
			Expect(pending.Phase).To(Equal("Unbinding"))
			Expect(getAgent(bound.GetName()).GetUID()).To(Equal(bound.GetUID()))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(np), np)).To(Succeed())
			Expect(np.Object["spec"]).To(HaveKeyWithValue("replicas", int64(1)))
		})

		It("keeps cleanup pending for an unknown Agent while approving the retained Agent", func() {
			fc.CompleteDeletion(retiring.Instance.ID)
			unknown := registerUnboundAgent(co.Name+"-unknown-agent", "aa:bb:cc:dd:ee:83")

			for range 8 {
				step()
			}

			approved := getAgent(agent.GetName())
			Expect(approved.GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", retained.Name))
			Expect(approved.Object["spec"]).To(HaveKeyWithValue("approved", true))
			_, retiringPresent := workerStatusByName(getOrder().Status.Workers, retiring.Name)
			Expect(retiringPresent).To(BeTrue())
			Expect(getAgent(unknown.GetName()).GetUID()).To(Equal(unknown.GetUID()))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(np), np)).To(Succeed())
			Expect(np.Object["spec"]).To(HaveKeyWithValue("replicas", int64(1)))
		})

		It("approves the retained Agent and finishes cleanup while the NodePool is missing", func() {
			fc.CompleteDeletion(retiring.Instance.ID)
			Expect(k8sClient.Delete(ctx, np)).To(Succeed())

			for range 8 {
				Expect(step().RequeueAfter).To(BeNumerically(">", 0))
			}

			approved := getAgent(agent.GetName())
			Expect(approved.GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", retained.Name))
			Expect(approved.Object["spec"]).To(HaveKeyWithValue("approved", true))
			_, retiringPresent := workerStatusByName(getOrder().Status.Workers, retiring.Name)
			Expect(retiringPresent).To(BeFalse())
		})

		It("requests deletion while the retained Agent awaits instance MACs", func() {
			fc.SetHostMAC(retained.Instance.ID, "")
			fc.SetHostMAC(retiring.Instance.ID, "aa:bb:cc:dd:ee:82")

			for range 8 {
				step()
			}

			worker, ok := workerStatusByName(getOrder().Status.Workers, retained.Name)
			Expect(ok).To(BeTrue())
			Expect(worker.Phase).To(Equal("WaitingForAgent"))
			unapproved := getAgent(agent.GetName())
			Expect(unapproved.GetLabels()).NotTo(HaveKey("osac.openshift.io/worker-name"))
			Expect(unapproved.Object["spec"]).To(HaveKeyWithValue("approved", false))
			pending, ok := workerStatusByName(getOrder().Status.Workers, retiring.Name)
			Expect(ok).To(BeTrue())
			Expect(pending.Phase).To(Equal("Deleting"))
			Expect(fc.DeleteCalls()).To(ContainElement(retiring.Instance.ID))
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(np), np)).To(Succeed())
			Expect(np.Object["spec"]).To(HaveKeyWithValue("replicas", int64(1)))
		})
	})

	It("recovers interrupted binding from the Agent without a second patch or Create", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:71"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r05-e1-agent", mac)
		createsBefore := len(fc.CreateCalls())

		// The Agent patch succeeds, then the worker status write is lost.
		statusErr := errors.New("worker status write interrupted")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: statusErr, fail: func(candidate *api.ClusterOrder) bool {
			return len(candidate.Status.Workers) > 0 && candidate.Status.Workers[0].Phase == "Binding"
		}})
		_, err := run()
		Expect(err).To(MatchError(statusErr))
		Expect(getAgent(agent.GetName()).GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", old.Name))
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("WaitingForAgent"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))

		// A fresh invocation derives Binding from the labeled Agent without repatching it.
		r = buildReconciler(k8sClient)
		version := getAgent(agent.GetName()).GetResourceVersion()
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Binding"))
		Expect(getOrder().Status.Workers[0].Instance).To(Equal(old.Instance))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(getAgent(agent.GetName()).GetResourceVersion()).To(Equal(version), "status repair must not rebind the Agent")

		// Installed progression is observed by another fresh invocation, still without a rebind.
		installed := getAgent(agent.GetName())
		Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, installed)).To(Succeed())
		version = getAgent(agent.GetName()).GetResourceVersion()
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Ready"))
		Expect(getOrder().Status.Workers[0].ReadySince).NotTo(BeNil())
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(getAgent(agent.GetName()).GetResourceVersion()).To(Equal(version))
	})

	It("keeps demotion and protected history independent of blocked prerequisites", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:72"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r05-e2-agent", mac)
		// Bind, then report installed so the worker reaches Ready.
		step()
		installed := getAgent(agent.GetName())
		Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, installed)).To(Succeed())
		step()
		ready := getOrder().Status.Workers[0]
		Expect(ready.Phase).To(Equal("Ready"))
		Expect(ready.ReadySince).NotTo(BeNil())
		createsBefore := len(fc.CreateCalls())

		// Block provisioning prerequisites. Ready demotion still happens on the next
		// explicit observation and retains identity/history.
		blocked := getOrder()
		blocked.Spec.PullSecret = ""
		Expect(k8sClient.Update(ctx, blocked)).To(Succeed())
		uninstalled := getAgent(agent.GetName())
		Expect(unstructured.SetNestedSlice(uninstalled.Object, []interface{}{
			map[string]interface{}{"type": "Installed", "status": "False"},
		}, "status", "conditions")).To(Succeed())
		Expect(k8sClient.Update(ctx, uninstalled)).To(Succeed())
		step()
		demoted := getOrder().Status.Workers[0]
		Expect(demoted.Phase).To(Equal("Binding"))
		Expect(demoted.Instance).To(Equal(old.Instance))
		// R09: demotion ends the continuous healthy interval.
		Expect(demoted.ReadySince).To(BeNil())
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))

		// A protected phase is not resurrected from an installed Agent while provider
		// cleanup is blocked, and its identity/history survive.
		protected := getOrder()
		protected.Status.Workers[0].Phase = "Unbinding"
		protected.Status.Workers[0].AttemptCount = 3
		protected.Status.Workers[0].LastFailureReason = "previous"
		Expect(k8sClient.Status().Update(ctx, protected)).To(Succeed())
		before := getOrder().Status.Workers[0]
		fc.SetDeleteError(errors.New("provider deletion pending"))
		step()
		got := getOrder().Status.Workers[0]
		Expect(got.Phase).To(Equal("Unbinding"))
		Expect(got.Instance).To(Equal(before.Instance))
		Expect(got.AttemptCount).To(Equal(int32(3)))
		Expect(got.LastFailureReason).To(Equal("previous"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
	})

	It("fails only the stale waiting worker and records the replacement UID afterwards", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:81"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r07-e2-agent", mac)
		// Bind, then report installed so the first worker reaches Ready.
		step()
		installed := getAgent(agent.GetName())
		Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, installed)).To(Succeed())
		step()
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Ready"))
		storedUID := getOrder().Annotations["osac.openshift.io/infraenv-uid"]
		Expect(storedUID).NotTo(BeEmpty())

		// A second worker is still waiting for its Agent when the InfraEnv is replaced.
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		for i := 0; i < 6; i++ {
			workers := getOrder().Status.Workers
			if len(workers) == 2 && workers[1].Instance.ID != "" {
				break
			}
			step()
		}
		workers := getOrder().Status.Workers
		Expect(workers).To(HaveLen(2))
		Expect(workers[1].Phase).To(Equal("WaitingForAgent"))
		Expect(workers[1].Instance.ID).NotTo(BeEmpty())

		// Block a creation prerequisite: stale classification is InfraEnv evidence,
		// not a creation input, so it must not be gated on the disk image.
		fc.AddClusterVersion(privatev1.ClusterVersion_builder{
			Id: "version", Spec: privatev1.ClusterVersionSpec_builder{
				DiskImage: privatev1.DiskImageReference_builder{Id: "missing-image"}.Build(),
			}.Build(),
		}.Build())
		creates := len(fc.CreateCalls())

		// An authoritatively absent InfraEnv is recreated with a new UID; the deleted
		// object's Ready claim must not be reused as evidence.
		infra := newInfraEnv(co.Name + "-infraenv")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(infra), infra)).To(Succeed())
		oldInfraUID := infra.GetUID()
		Expect(k8sClient.Delete(ctx, infra)).To(Succeed())
		recreated := false
		for i := 0; i < 10 && !recreated; i++ {
			step()
			got := newInfraEnv(co.Name + "-infraenv")
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(got), got); err == nil && got.GetUID() != oldInfraUID {
				recreated = true
			}
		}
		Expect(recreated).To(BeTrue(), "the reconciler must recreate an authoritatively absent InfraEnv")
		Expect(setWorkerIgnitionURL(ctx, co.Name+"-infraenv", co.Namespace, ignition.URL())).To(Succeed())

		// The replacement is a durable boundary: only the waiting worker fails, and the
		// replacement UID is not acknowledged in the same invocation as the repair.
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second), "stale-worker classification is a durable boundary")
		workers = getOrder().Status.Workers
		Expect(workers[0].Phase).To(Equal("Ready"), "bound and installed Agent evidence is not stale")
		Expect(workers[0].Instance).To(Equal(old.Instance))
		Expect(workers[1].Phase).To(Equal("Failed"))
		Expect(workers[1].LastFailureReason).To(Equal("AgentRegistrationTimeout"))
		Expect(getOrder().Annotations["osac.openshift.io/infraenv-uid"]).To(Equal(storedUID),
			"the replacement UID must not be recorded before the stale worker keeps its evidence")
		Expect(fc.CreateCalls()).To(HaveLen(creates))

		// The next invocation records the replacement UID. The healthy worker keeps its
		// incarnation and the failed worker waits for its own retry.
		step()
		latest = getOrder()
		Expect(latest.Annotations["osac.openshift.io/infraenv-uid"]).NotTo(Equal(storedUID))
		Expect(latest.Status.Workers).To(HaveLen(2))
		Expect(latest.Status.Workers[0].Phase).To(Equal("Ready"))
		Expect(latest.Status.Workers[0].Instance).To(Equal(old.Instance))
		Expect(latest.Status.Workers[1].Phase).To(Equal("Failed"))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})
	It("makes no Ready decision from the pre-bind snapshot", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:73"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r05-e3-agent", mac)
		// The Agent already reports installed before this invocation, but binding is
		// a separate action and the pre-bind snapshot must not report Ready.
		Expect(unstructured.SetNestedField(agent.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, agent)).To(Succeed())
		createsBefore := len(fc.CreateCalls())

		step()
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Binding"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))

		// A fresh invocation observes the labeled installed Agent and reports Ready
		// without repatching the Agent or allocating again.
		version := getAgent(agent.GetName()).GetResourceVersion()
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Ready"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(getAgent(agent.GetName()).GetResourceVersion()).To(Equal(version))
	})

	It("does not take over a same-name Agent recreated under stale evidence", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:76"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r06-e3-agent", mac)
		createsBefore := len(fc.CreateCalls())

		// Between the reconciler's observation and its optimistic patch, the Agent is
		// deleted and replaced by a same-name object with a new UID.
		recreated := false
		var replacement *unstructured.Unstructured
		r = buildReconciler(&agentPatchFaultClient{Client: k8sClient, beforeAgentPatch: func(callbackCtx context.Context, observed *unstructured.Unstructured) error {
			if recreated {
				return nil
			}
			recreated = true
			latest := getAgent(observed.GetName())
			replacement = latest.DeepCopy()
			Expect(k8sClient.Delete(callbackCtx, latest)).To(Succeed())
			replacement.SetUID("")
			replacement.SetResourceVersion("")
			replacement.SetCreationTimestamp(metav1.Time{})
			replacement.SetManagedFields(nil)
			replacement.SetLabels(map[string]string{"osac.openshift.io/cluster-order": co.Name})
			return k8sClient.Create(callbackCtx, replacement)
		}})
		_, err := run()
		Expect(err).To(HaveOccurred(), "a recreated Agent must not be patched under stale evidence")
		Expect(recreated).To(BeTrue())
		Expect(replacement.GetUID()).ToNot(Equal(agent.GetUID()))
		Expect(getAgent(agent.GetName()).GetLabels()).ToNot(HaveKey("osac.openshift.io/worker-name"))
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("WaitingForAgent"))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))

		// A fresh reconciler observes the replacement as a new incarnation and binds it.
		r = buildReconciler(k8sClient)
		_, err = run()
		Expect(err).ToNot(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Binding"))
		Expect(getAgent(agent.GetName()).GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", old.Name))
	})

	It("reconstructs binding from durable Agent evidence after a restart", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:77"
		fc.SetHostMAC(old.Instance.ID, mac)
		agent := registerUnboundAgent(co.Name+"-r06-e4-agent", mac)
		createsBefore := len(fc.CreateCalls())

		// The Agent patch succeeds but the worker status write is lost.
		statusErr := errors.New("worker status write interrupted")
		r = buildReconciler(&workerStatusFaultClient{Client: k8sClient, err: statusErr, fail: func(candidate *api.ClusterOrder) bool {
			return len(candidate.Status.Workers) > 0 && candidate.Status.Workers[0].Phase == "Binding"
		}})
		_, err := run()
		Expect(err).To(MatchError(statusErr))
		Expect(getAgent(agent.GetName()).GetLabels()).To(HaveKeyWithValue("osac.openshift.io/worker-name", old.Name))
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("WaitingForAgent"))
		patchedVersion := getAgent(agent.GetName()).GetResourceVersion()

		// A brand-new reconciler with no in-memory association state reconstructs the
		// Binding from the durable Agent label alone, with no second Agent or BMI patch.
		r = buildReconciler(k8sClient)
		_, err = run()
		Expect(err).ToNot(HaveOccurred())
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Binding"))
		Expect(getOrder().Status.Workers[0].Instance).To(Equal(old.Instance))
		Expect(fc.CreateCalls()).To(HaveLen(createsBefore))
		Expect(getAgent(agent.GetName()).GetResourceVersion()).To(Equal(patchedVersion), "restart must not rebind the Agent")
	})

	It("retires and cleans up while InfraEnv, image and pull-secret prerequisites are unavailable", func() {
		provision()
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		step() // Reserve the second slot.
		step() // Create it.
		workers := getOrder().Status.Workers
		Expect(workers).To(HaveLen(2))
		Expect(workers[1].Instance.ID).NotTo(BeEmpty())
		// Scale back down: one slot retires, and every creation prerequisite is
		// then removed (pull secret, InfraEnv and resolvable disk image).
		latest = getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 1
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		blocked := getOrder()
		blocked.Spec.PullSecret = ""
		Expect(k8sClient.Update(ctx, blocked)).To(Succeed())
		infra := newInfraEnv(co.Name + "-infraenv")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(infra), infra)).To(Succeed())
		Expect(k8sClient.Delete(ctx, infra)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: co.Name + "-pull-secret", Namespace: co.Namespace}})).To(Succeed())
		fc.AddClusterVersion(privatev1.ClusterVersion_builder{
			Id: "version",
			Spec: privatev1.ClusterVersionSpec_builder{
				DiskImage: privatev1.DiskImageReference_builder{Id: "missing-image"}.Build(),
			}.Build(),
		}.Build())
		fetches, creates := ignition.Calls(), len(fc.CreateCalls())

		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		var retiring api.WorkerStatus
		marked := 0
		for _, w := range getOrder().Status.Workers {
			if w.Phase == "Unbinding" {
				retiring = w
				marked++
			}
		}
		Expect(marked).To(Equal(1), "exactly one excess slot retires")
		Expect(retiring.Instance.ID).NotTo(BeEmpty())
		Expect(ignition.Calls()).To(Equal(fetches))
		Expect(fc.CreateCalls()).To(HaveLen(creates))

		// Cleanup proceeds; the unavailable prerequisite is still reported instead of
		// silently completing the invocation.
		for i := 0; i < 4 && len(fc.DeleteCalls()) == 0; i++ {
			result, err = run()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		}
		Expect(fc.DeleteCalls()).To(ContainElement(retiring.Instance.ID))
		Expect(ignition.Calls()).To(Equal(fetches), "cleanup must not fetch discovery ignition")
		Expect(fc.CreateCalls()).To(HaveLen(creates))
	})

	Context("Agent binding alongside failed-worker cleanup", func() {
		var first, second api.WorkerStatus
		var agent *unstructured.Unstructured
		var creates int

		BeforeEach(func() {
			first, second = provisionTwoWorkers()
			latest := getOrder()
			latest.Status.Workers[1].Phase = "Failed"
			latest.Status.Workers[1].LastFailureReason = "InfrastructureError"
			failure := metav1.NewTime(time.Now().Add(-time.Hour))
			future := metav1.NewTime(time.Now().Add(time.Hour))
			latest.Status.Workers[1].LastFailureTime = &failure
			latest.Status.Workers[1].NextRetryTime = &future
			Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
			fc.SetHostMAC(first.Instance.ID, "aa:bb:cc:dd:ee:74")
			fc.SetHostMAC(second.Instance.ID, "aa:bb:cc:dd:ee:75")
			agent = registerUnboundAgent(co.Name+"-healthy-agent", "aa:bb:cc:dd:ee:74")
			creates = len(fc.CreateCalls())
		})

		AfterEach(func() {
			worker, ok := workerStatusByName(getOrder().Status.Workers, first.Name)
			Expect(ok).To(BeTrue())
			Expect(worker.Instance).To(Equal(first.Instance))
			Expect(worker.Phase).To(Equal("Ready"))
			Expect(fc.DeleteCalls()).NotTo(ContainElement(first.Instance.ID))
			Expect(fc.CreateCalls()).To(HaveLen(creates))
		})

		It("binds and installs the healthy worker before deleting the failed instance", func() {
			Expect(step().RequeueAfter).To(BeNumerically(">", 0))
			bound, ok := workerStatusByName(getOrder().Status.Workers, first.Name)
			Expect(ok).To(BeTrue())
			Expect(bound.Phase).To(Equal("Binding"))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			pending, ok := workerStatusByName(getOrder().Status.Workers, second.Name)
			Expect(ok).To(BeTrue())
			Expect(pending.Phase).To(Equal("Failed"))
			Expect(pending.Instance.ID).To(Equal(second.Instance.ID))

			installed := getAgent(agent.GetName())
			Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
			Expect(k8sClient.Update(ctx, installed)).To(Succeed())
			step()
			ready, ok := workerStatusByName(getOrder().Status.Workers, first.Name)
			Expect(ok).To(BeTrue())
			Expect(ready.Phase).To(Equal("Ready"))
			Expect(fc.DeleteCalls()).To(BeEmpty())

			step()
			Expect(fc.DeleteCalls()).To(ContainElement(second.Instance.ID))
		})

		It("binds and installs the healthy worker when the failed instance is absent", func() {
			fc.CompleteDeletion(second.Instance.ID)

			Expect(step().RequeueAfter).To(BeNumerically(">", 0))
			bound, ok := workerStatusByName(getOrder().Status.Workers, first.Name)
			Expect(ok).To(BeTrue())
			Expect(bound.Phase).To(Equal("Binding"))
			Expect(fc.DeleteCalls()).To(BeEmpty())
			pending, ok := workerStatusByName(getOrder().Status.Workers, second.Name)
			Expect(ok).To(BeTrue())
			Expect(pending.Instance.ID).To(Equal(second.Instance.ID))

			installed := getAgent(agent.GetName())
			Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
			Expect(k8sClient.Update(ctx, installed)).To(Succeed())
			step()
			ready, ok := workerStatusByName(getOrder().Status.Workers, first.Name)
			Expect(ok).To(BeTrue())
			Expect(ready.Phase).To(Equal("Ready"))
			Expect(getOrder().Status.Workers[1].Instance.ID).To(Equal(second.Instance.ID))

			step()
			retrying, ok := workerStatusByName(getOrder().Status.Workers, second.Name)
			Expect(ok).To(BeTrue())
			Expect(retrying.Instance.ID).To(BeEmpty())
			Expect(retrying.NextRetryTime).NotTo(BeNil())
			Expect(fc.DeleteCalls()).To(BeEmpty())
		})
	})

	It("rechecks pending states without Agent or NodePool watch events", func() {
		old := provision()
		const mac = "aa:bb:cc:dd:ee:75"
		fc.SetHostMAC(old.Instance.ID, mac)
		// Waiting for its Agent: the invocation schedules its own bounded recheck.
		res, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(30 * time.Second))
		// A registered but not yet installed Agent binds, and the pending state keeps
		// a bounded recheck even though no Agent or NodePool event is delivered.
		agent := registerUnboundAgent(co.Name+"-r04-e3-agent", mac)
		res, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Binding"))
		installed := getAgent(agent.GetName())
		Expect(unstructured.SetNestedField(installed.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Update(ctx, installed)).To(Succeed())
		res, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(getOrder().Status.Workers[0].Phase).To(Equal("Ready"))
		// A stable Ready order holds no polling timer and relies on watches.
		res, err = run()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
	})

	It("persists the worker summary while the image lookup is blocked", func() {
		old := provision()
		// A stale summary: the worker waits for its Agent while Ready is still 1.
		stale := getOrder()
		stale.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, stale)).To(Succeed())
		one := int32(1)
		stale.Status.ReadyWorkers = &one
		Expect(k8sClient.Status().Update(ctx, stale)).To(Succeed())
		// The resolved ClusterVersion now references an unknown disk image.
		fc.AddClusterVersion(privatev1.ClusterVersion_builder{
			Id: "version",
			Spec: privatev1.ClusterVersionSpec_builder{
				DiskImage: privatev1.DiskImageReference_builder{Id: "missing-image"}.Build(),
			}.Build(),
		}.Build())
		creates, deletes := len(fc.CreateCalls()), len(fc.DeleteCalls())

		wait, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(wait.RequeueAfter).To(BeNumerically(">", 0))
		Expect(wait.RequeueAfter).To(BeNumerically("<=", 30*time.Second))
		latest := getOrder()
		Expect(latest.Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
		Expect(latest.Status.DesiredWorkers).To(HaveValue(Equal(int32(2))))
		Expect(latest.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))))
		Expect(latest.Status.Workers[0].Instance.ID).To(Equal(old.Instance.ID))
		Expect(fc.CreateCalls()).To(HaveLen(creates))
		Expect(fc.DeleteCalls()).To(HaveLen(deletes))
	})

	It("reports intent before reservation and advances current/ready with evidence", func() {
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		// Finalizer and InfraEnv creation are separate boundaries; while the
		// ignition artifact is unpublished the summary already reports intent and
		// no allocation.
		for range 3 {
			step()
		}
		before := getOrder()
		Expect(before.Status.Workers).To(BeEmpty())
		Expect(before.Status.DesiredWorkers).To(HaveValue(Equal(int32(2))))
		Expect(before.Status.CurrentWorkers).To(HaveValue(Equal(int32(0))))
		Expect(before.Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
		Expect(setWorkerIgnitionURL(ctx, co.Name+"-infraenv", co.Namespace, ignition.URL())).To(Succeed())

		// Reservations hold names but no verified identity, so they stay out of current.
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		reserved := getOrder()
		Expect(reserved.Status.Workers).To(HaveLen(2))
		Expect(reserved.Status.CurrentWorkers).To(HaveValue(Equal(int32(0))))
		for _, w := range reserved.Status.Workers {
			Expect(w.Instance.Name).NotTo(BeEmpty())
			Expect(w.Instance.ID).To(BeEmpty())
		}

		// Each successful create persists an identity; the next observation counts it.
		for count := 1; count <= 2; count++ {
			_, err = run()
			Expect(err).NotTo(HaveOccurred())
			Expect(getOrder().Status.Workers[count-1].Instance.ID).NotTo(BeEmpty())
		}
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		observed := getOrder()
		Expect(observed.Status.CurrentWorkers).To(HaveValue(Equal(int32(2))))
		Expect(observed.Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))

		// A unique compatible, installed Agent advances exactly one worker to Ready.
		first := observed.Status.Workers[0]
		const mac = "aa:bb:cc:dd:ee:91"
		fc.SetHostMAC(first.Instance.ID, mac)
		agent := &unstructured.Unstructured{}
		agent.SetGroupVersionKind(agentGVK)
		agent.SetName(co.Name + "-r10-e1-agent")
		agent.SetNamespace(co.Namespace)
		agent.SetLabels(map[string]string{
			"infraenvs.agent-install.openshift.io": co.Name + "-infraenv",
			"osac.openshift.io/worker-name":        first.Name,
		})
		Expect(unstructured.SetNestedField(agent.Object, true, "spec", "approved")).To(Succeed())
		Expect(unstructured.SetNestedMap(agent.Object, map[string]interface{}{"name": co.Name, "namespace": co.Namespace}, "spec", "clusterDeploymentName")).To(Succeed())
		Expect(unstructured.SetNestedSlice(agent.Object, []interface{}{map[string]interface{}{"macAddress": mac}}, "status", "inventory", "interfaces")).To(Succeed())
		Expect(unstructured.SetNestedField(agent.Object, "installed", "status", "debugInfo", "state")).To(Succeed())
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, agent) })
		for range 2 {
			_, err = run()
			Expect(err).NotTo(HaveOccurred())
		}
		converged := getOrder()
		Expect(converged.Status.CurrentWorkers).To(HaveValue(Equal(int32(2))))
		Expect(converged.Status.ReadyWorkers).To(HaveValue(Equal(int32(1))))
	})

	It("drops desired immediately on scale-down and keeps retiring references until cleanup", func() {
		latest := getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 2
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		ready()
		for range 4 {
			step()
		}
		scaled := getOrder()
		Expect(scaled.Status.Workers).To(HaveLen(2))
		Expect(scaled.Status.DesiredWorkers).To(HaveValue(Equal(int32(2))))
		Expect(scaled.Status.CurrentWorkers).To(HaveValue(Equal(int32(2))))

		// The intent drops in the same write that records the retirement intent.
		latest = getOrder()
		latest.Spec.NodeRequests[0].NumberOfNodes = 1
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		retiring := getOrder()
		Expect(retiring.Status.DesiredWorkers).To(HaveValue(Equal(int32(1))))
		Expect(retiring.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))))
		Expect(retiring.Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
		Expect(retiring.Status.Workers).To(HaveLen(2), "the journal reference stays until cleanup confirms absence")
		unbinding := 0
		for _, w := range retiring.Status.Workers {
			if w.Phase == "Unbinding" {
				unbinding++
				Expect(w.Instance.ID).NotTo(BeEmpty())
			}
		}
		Expect(unbinding).To(Equal(1))
	})

	It("partitions capacity per NodeSet so surplus cannot mask a missing set", func() {
		latest := getOrder()
		latest.Spec.NodeRequests = []api.NodeRequest{
			{NodeSet: "compute", NumberOfNodes: 1, BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"}},
			{NodeSet: "batch", NumberOfNodes: 1, BareMetal: &api.BareMetalNodeSpec{InstanceType: "standard"}},
		}
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		ready()
		for range 4 {
			step()
		}
		Expect(getOrder().Status.Workers).To(HaveLen(2))

		// Relabel the batch reservation as a second compute worker: compute now has
		// surplus while batch is missing, both sharing one instance type.
		latest = getOrder()
		for i := range latest.Status.Workers {
			if latest.Status.Workers[i].NodeSet == "batch" {
				latest.Status.Workers[i].NodeSet = "compute"
			}
		}
		Expect(k8sClient.Status().Update(ctx, latest)).To(Succeed())
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		got := getOrder()
		Expect(got.Status.DesiredWorkers).To(HaveValue(Equal(int32(2))), "intent still covers both NodeSets")
		Expect(got.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))), "surplus compute cannot satisfy the missing batch set")
		Expect(got.Status.ReadyWorkers).To(HaveValue(Equal(int32(0))))
	})

	It("retains the last summary across a provider outage and recovers explicitly", func() {
		provision()
		step()
		before := getOrder()
		Expect(before.Status.DesiredWorkers).To(HaveValue(Equal(int32(1))))
		Expect(before.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))))
		Expect(before.Status.Workers).To(HaveLen(1))

		// A List outage is unknown, not absence: no fabricated zero summary.
		fc.SetListError(fmt.Errorf("%w: %w", baremetalworker.ErrFulfillmentServiceUnavailable,
			status.Error(codes.Unavailable, "R10 provider outage")))
		result, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(5 * time.Minute))
		blocked := getOrder()
		Expect(apimeta.IsStatusConditionTrue(blocked.Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeTrue())
		Expect(blocked.Status.DesiredWorkers).To(HaveValue(Equal(int32(1))))
		Expect(blocked.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))))
		Expect(blocked.Status.Workers).To(ConsistOf(before.Status.Workers))

		// Recovery is explicit on the next successful observation.
		fc.SetListError(nil)
		_, err = run()
		Expect(err).NotTo(HaveOccurred())
		recovered := getOrder()
		Expect(apimeta.IsStatusConditionTrue(recovered.Status.Conditions, api.ConditionFulfillmentServiceUnavailable)).To(BeFalse())
		Expect(recovered.Status.DesiredWorkers).To(HaveValue(Equal(int32(1))))
		Expect(recovered.Status.CurrentWorkers).To(HaveValue(Equal(int32(1))))
	})
})

// workerStatusByName returns the recorded worker with the given slot name.
func workerStatusByName(workers []api.WorkerStatus, name string) (api.WorkerStatus, bool) {
	for _, w := range workers {
		if w.Name == name {
			return w, true
		}
	}
	return api.WorkerStatus{}, false
}
