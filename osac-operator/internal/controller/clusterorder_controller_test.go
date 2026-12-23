/*
Copyright 2025.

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
	stderrors "errors"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/secretreference"
)

const (
	standardCaaSTemplateID = "osac.templates.ocp_small"
	maasCaaSTemplateID     = "osac.templates.ocp_4_20_ai_maas"
)

func readyClusterOrderNodePool(instanceType string, replicas int32) hypershiftv1beta1.NodePool {
	return hypershiftv1beta1.NodePool{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: instanceType, agentInstanceTypeLabel: instanceType}},
		Spec: hypershiftv1beta1.NodePoolSpec{
			Replicas: p32(replicas),
		},
		Status: hypershiftv1beta1.NodePoolStatus{
			Replicas: replicas,
			Version:  "4.18.0",
			Conditions: []hypershiftv1beta1.NodePoolCondition{
				{Type: hypershiftv1beta1.NodePoolAllMachinesReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 1},
				{Type: hypershiftv1beta1.NodePoolReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 1},
				{Type: hypershiftv1beta1.NodePoolUpdatingVersionConditionType, Status: corev1.ConditionFalse, ObservedGeneration: 1},
			},
		},
	}
}

func TestVMWorkerReadiness(t *testing.T) {
	order := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{NodeRequests: []v1alpha1.NodeRequest{
		{NodeSet: "compute", NumberOfNodes: 2, VirtualMachine: &v1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-large"}},
		{NodeSet: "batch", NumberOfNodes: 1, VirtualMachine: &v1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-large"}},
	}}, Status: v1alpha1.ClusterOrderStatus{
		Phase: v1alpha1.ClusterOrderPhaseProgressing, DesiredWorkers: p32(3), CurrentWorkers: p32(3), ReadyWorkers: p32(3),
		ProvisioningJobs: []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded}},
	}}
	hc := &hypershiftv1beta1.HostedCluster{Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
		{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
		{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
		{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
		{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
	}}}
	for _, tt := range []struct {
		name      string
		change    func(*v1alpha1.ClusterOrder, []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool
		wantReady bool
	}{
		{name: "installed workers and matching NodePools", wantReady: true},
		{name: "missing summary", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.Status.ReadyWorkers = nil
			return pools
		}},
		{name: "uninstalled worker", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.Status.ReadyWorkers = p32(2)
			return pools
		}},
		{name: "missing confirmed instance", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.Status.CurrentWorkers = p32(2)
			return pools
		}},
		{name: "stale desired summary", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.Status.DesiredWorkers = p32(2)
			return pools
		}},
		{name: "failed worker", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.SetStatusCondition(v1alpha1.ConditionWorkersFailed, metav1.ConditionTrue, "", v1alpha1.ReasonProvisioningFailed)
			return pools
		}},
		{name: "unavailable worker observation", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.SetStatusCondition(v1alpha1.ConditionFulfillmentServiceUnavailable, metav1.ConditionTrue, "", "Unavailable")
			return pools
		}},
		{name: "missing NodePool", change: func(_ *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			return pools[:1]
		}},
		{name: "zero observed replicas", change: func(_ *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			pools[1].Status.Replicas = 0
			return pools
		}},
		{name: "surplus cannot cover another set", change: func(_ *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			pools[0].Status.Replicas = 3
			pools[1].Status.Replicas = 0
			return pools
		}},
		{name: "duplicate NodePool", change: func(_ *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			pools[1] = *pools[0].DeepCopy()
			return pools
		}},
		{name: "missing observed release", change: func(_ *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			pools[1].Status.Version = ""
			return pools
		}},
		{name: "provision job running", change: func(co *v1alpha1.ClusterOrder, pools []hypershiftv1beta1.NodePool) []hypershiftv1beta1.NodePool {
			co.Status.ProvisioningJobs[0].State = v1alpha1.JobStateRunning
			return pools
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			co := order.DeepCopy()
			pools := []hypershiftv1beta1.NodePool{readyClusterOrderNodePool("compute", 2), readyClusterOrderNodePool("batch", 1)}
			if tt.change != nil {
				pools = tt.change(co, pools)
			}
			r := &ClusterOrderReconciler{}
			r.reconcileClusterOrderReadiness(co, hc, pools, false, v1alpha1.ClusterOrderPhaseProgressing)
			if got := co.Status.Phase == v1alpha1.ClusterOrderPhaseReady; got != tt.wantReady {
				t.Errorf("Ready = %v, want %v", got, tt.wantReady)
			}
		})
	}
}

func TestClusterOrderPendingReadinessKeepsTransitionTime(t *testing.T) {
	ctx := t.Context()
	started := metav1.NewTime(time.Now().Add(-time.Hour))
	order := &v1alpha1.ClusterOrder{
		ObjectMeta: metav1.ObjectMeta{Name: "order", Namespace: "tenant"},
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true, NodeRequests: []v1alpha1.NodeRequest{{
			NodeSet: "workers", NumberOfNodes: 1, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "workers"},
		}}},
		Status: v1alpha1.ClusterOrderStatus{
			Phase: v1alpha1.ClusterOrderPhaseProgressing, PhaseTransitionTime: &started,
			DesiredWorkers: p32(1), CurrentWorkers: p32(1), ReadyWorkers: p32(1),
			ProvisioningJobs: []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded}},
		},
	}
	hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "tenant"},
		Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
			{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
			{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
			{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
			{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
		}}}
	pool := readyClusterOrderNodePool("workers", 1)
	pool.Name, pool.Namespace = "workers", hc.Namespace
	pool.Labels[osacClusterOrderNameLabel] = order.Name
	scheme := runtime.NewScheme()
	if err := hypershiftv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&pool).Build()
	r := &ClusterOrderReconciler{Client: kube,
		Engine: networktask.New(kube, kube, nil, networktask.Config{ProvisioningEnabled: true})}
	for range 2 {
		if err := r.handleHostedCluster(ctx, order, hc); err != nil {
			t.Fatal(err)
		}
		if !apimeta.IsStatusConditionFalse(order.Status.Conditions, string(v1alpha1.ClusterOrderConditionEndpointsReady)) {
			t.Fatal("missing management publication must leave endpoints pending")
		}
		if order.Status.Phase != v1alpha1.ClusterOrderPhaseProgressing || !order.Status.PhaseTransitionTime.Equal(&started) {
			t.Fatalf("pending order changed its phase or transition time: phase=%s time=%v", order.Status.Phase, order.Status.PhaseTransitionTime)
		}
	}
}

func TestVMNodePoolObservation(t *testing.T) {
	ctx := context.Background()
	co := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{Name: "order"}, Spec: v1alpha1.ClusterOrderSpec{NodeRequests: []v1alpha1.NodeRequest{{
		NodeSet: "workers", NumberOfNodes: 2, VirtualMachine: &v1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-small"},
	}}}}
	pool := readyClusterOrderNodePool("workers", 1)
	pool.Name, pool.Namespace, pool.Spec.ClusterName = "workers", "tenant", "cluster"
	pool.Labels[agentInstanceTypeLabel] = "vm-small"
	pool.Labels[osacClusterOrderNameLabel] = co.Name
	r := &ClusterOrderReconciler{}
	if err := r.handleNodePool(ctx, co, &pool); err != nil {
		t.Fatal(err)
	}
	if len(co.Status.NodeRequests) != 1 || co.Status.NodeRequests[0].NumberOfNodes != 1 || co.Status.NodeRequests[0].VirtualMachine == nil || co.Status.NodeRequests[0].BareMetal != nil {
		t.Fatalf("unexpected observed VM NodeSet: %+v", co.Status.NodeRequests)
	}
	pool.Status.Replicas, pool.Status.Version = 0, "4.22.1"
	if err := r.handleNodePool(ctx, co, &pool); err != nil {
		t.Fatal(err)
	}
	hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "tenant", Labels: map[string]string{osacClusterOrderNameLabel: co.Name}}}
	recordObservedClusterVersions(co, hc, nil, []hypershiftv1beta1.NodePool{pool})
	if co.Status.NodeRequests[0].NumberOfNodes != 1 || co.Status.NodeRequests[0].ObservedVersion != "4.22.1" {
		t.Fatalf("zero replicas must retain the positive count and refresh the version: %+v", co.Status.NodeRequests[0])
	}
	remote := privatev1.Cluster_builder{Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
		"workers": privatev1.ClusterNodeSet_builder{VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
			InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "vm-small", Tenant: "shared"}.Build(),
		}.Build()}.Build(),
	}}.Build(), Status: &privatev1.ClusterStatus{}}.Build()
	syncClusterOrderNodeRequests(ctx, co, remote)
	syncClusterOrderObservedVersions(co, remote)
	observed := remote.GetStatus().GetNodeSets()["workers"]
	if observed.GetSize() != 1 || observed.HasBareMetal() || observed.GetVirtualMachine().GetInstanceType().GetId() != "type-id" || observed.GetObservedVersion() != "4.22.1" {
		t.Fatalf("unexpected VM feedback: %v", observed)
	}
	thresholds := ClusterOrderStallThresholds{WorkersJoining: 10 * time.Minute, WorkersJoiningByInstanceType: map[string]time.Duration{"vm-small": 20 * time.Minute}}
	if got := thresholds.workersJoiningThreshold(co.Spec.NodeRequests); got != 20*time.Minute {
		t.Fatalf("VM joining threshold = %s, want 20m", got)
	}
}

type hostedClusterListErrorClient struct {
	client.Client
	err error
}

func (c hostedClusterListErrorClient) List(
	ctx context.Context, list client.ObjectList, opts ...client.ListOption,
) error {
	if _, ok := list.(*hypershiftv1beta1.HostedClusterList); ok {
		return c.err
	}
	return c.Client.List(ctx, list, opts...)
}

var _ = Describe("ClusterOrder Controller", func() {
	Context("When reconciling a resource", func() {
		const resourceName = "test-resource"

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: "default", // TODO(user):Modify as needed
		}
		clusterorder := &v1alpha1.ClusterOrder{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind ClusterOrder")
			err := k8sClient.Get(ctx, typeNamespacedName, clusterorder)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.ClusterOrder{
					ObjectMeta: metav1.ObjectMeta{
						Name:      resourceName,
						Namespace: "default",
					},
					Spec: v1alpha1.ClusterOrderSpec{
						TemplateID:     "test",
						AddOnOperators: []string{"operator-one"},
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			// TODO(user): Cleanup logic after each test, like removing the resource instance.
			resource := &v1alpha1.ClusterOrder{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance ClusterOrder")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
				MaxJobHistory:        provisioning.DefaultMaxJobHistory,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())

			stored := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, stored)).To(Succeed())
			Expect(stored.Spec.AddOnOperators).To(Equal([]string{"operator-one"}))
		})
	})

	Context("When adding the controller finalizer", func() {
		It("should preserve a concurrent storage finalizer", func() {
			ctx := context.Background()
			initial := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "concurrent-finalizer",
					Namespace: "default",
				},
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID:     "test",
					AddOnOperators: []string{"operator-one"},
				},
			}
			conflictClient := fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithObjects(initial).
				WithInterceptorFuncs(interceptor.Funcs{
					Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						latest := &v1alpha1.ClusterOrder{}
						Expect(c.Get(ctx, client.ObjectKeyFromObject(obj), latest)).To(Succeed())
						latest.Finalizers = append(latest.Finalizers, clusterStorageFinalizer)
						Expect(c.Update(ctx, latest)).To(Succeed())
						return c.Patch(ctx, obj, patch, opts...)
					},
				}).
				Build()

			instance := &v1alpha1.ClusterOrder{}
			key := client.ObjectKeyFromObject(initial)
			Expect(conflictClient.Get(ctx, key, instance)).To(Succeed())

			reconciler := &ClusterOrderReconciler{
				Client:               conflictClient,
				apiReader:            conflictClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
				MaxJobHistory:        provisioning.DefaultMaxJobHistory,
			}
			_, err := reconciler.handleUpdate(ctx, reconcile.Request{NamespacedName: key}, instance)
			Expect(errors.IsConflict(err)).To(BeTrue())

			stored := &v1alpha1.ClusterOrder{}
			Expect(conflictClient.Get(ctx, key, stored)).To(Succeed())
			Expect(stored.Finalizers).To(ConsistOf(clusterStorageFinalizer))
		})
	})

	Context("EvaluateAction (formerly shouldTriggerProvision)", func() {
		ctx := context.Background()

		evaluateAction := func(instance *v1alpha1.ClusterOrder) (provisioning.Action, *v1alpha1.JobStatus) {
			provState := &provisioning.State{
				Jobs:                 &instance.Status.ProvisioningJobs,
				DesiredConfigVersion: instance.Status.DesiredConfigVersion,
			}
			return provisioning.EvaluateAction(provState, func() bool {
				return provisioning.CheckAPIServerForNonTerminalProvisionJob(ctx, k8sClient, client.ObjectKeyFromObject(instance), &v1alpha1.ClusterOrder{}, func(obj client.Object) []v1alpha1.JobStatus {
					return obj.(*v1alpha1.ClusterOrder).Status.ProvisioningJobs
				})
			})
		}

		It("should trigger when no job exists and config versions differ", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).To(BeNil())
		})

		It("should trigger when job has empty ID and config versions differ", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
					ProvisioningJobs:     []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: ""}},
				},
			}
			action, _ := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
		})

		It("should trigger when no job exists", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).To(BeNil())
		})

		It("should poll when job is still running", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					ProvisioningJobs: []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: "job-1", State: v1alpha1.JobStateRunning}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Poll))
			Expect(job).NotTo(BeNil())
			Expect(job.JobID).To(Equal("job-1"))
		})

		It("should poll when job is pending", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					ProvisioningJobs: []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: "job-1", State: v1alpha1.JobStatePending}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Poll))
			Expect(job).NotTo(BeNil())
		})

		It("should skip when job succeeded with matching ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
					ProvisioningJobs:     []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: "job-1", State: v1alpha1.JobStateSucceeded, ConfigVersion: "abc123"}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Skip))
			Expect(job).NotTo(BeNil())
		})

		It("should trigger when job succeeded but ConfigVersion differs", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "new-version",
					ProvisioningJobs:     []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: "job-1", State: v1alpha1.JobStateSucceeded, ConfigVersion: "old-version"}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).NotTo(BeNil())
		})

		It("should trigger when job failed with different ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "new-version",
					ProvisioningJobs:     []v1alpha1.JobStatus{{Type: v1alpha1.JobTypeProvision, JobID: "job-1", State: v1alpha1.JobStateFailed, ConfigVersion: "old-version"}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).NotTo(BeNil())
		})

		It("should skip when latest job succeeded with matching ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:          v1alpha1.JobTypeProvision,
						JobID:         "job-1",
						State:         v1alpha1.JobStateSucceeded,
						ConfigVersion: "abc123",
					}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Skip))
			Expect(job).NotTo(BeNil())
		})

		It("should backoff when latest job failed with matching ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "abc123",
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:          v1alpha1.JobTypeProvision,
						JobID:         "job-1",
						State:         v1alpha1.JobStateFailed,
						ConfigVersion: "abc123",
					}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Backoff))
			Expect(job).NotTo(BeNil())
		})

		It("should trigger when latest job failed with different ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "new-version",
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:          v1alpha1.JobTypeProvision,
						JobID:         "job-1",
						State:         v1alpha1.JobStateFailed,
						ConfigVersion: "old-version",
					}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).NotTo(BeNil())
		})

		It("should trigger when latest job succeeded with different ConfigVersion", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "new-version",
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:          v1alpha1.JobTypeProvision,
						JobID:         "job-1",
						State:         v1alpha1.JobStateSucceeded,
						ConfigVersion: "old-version",
					}},
				},
			}
			action, job := evaluateAction(instance)
			Expect(action).To(Equal(provisioning.Trigger))
			Expect(job).NotTo(BeNil())
		})

		It("should requeue when API server has non-terminal job but cache shows none", func() {
			instanceName := "test-co-api-server-check"
			apiInstance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      instanceName,
					Namespace: "default",
				},
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "test",
				},
			}
			Expect(k8sClient.Create(ctx, apiInstance)).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, apiInstance)
			})

			jobTimestamp := metav1.NewTime(time.Now().UTC())
			apiInstance.Status.DesiredConfigVersion = "v1"
			apiInstance.Status.ProvisioningJobs = []v1alpha1.JobStatus{
				{Type: v1alpha1.JobTypeProvision, JobID: "running-job", State: v1alpha1.JobStateRunning, Timestamp: jobTimestamp},
			}
			Expect(k8sClient.Status().Update(ctx, apiInstance)).To(Succeed())

			staleInstance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      instanceName,
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					DesiredConfigVersion: "v1",
				},
			}

			action, job := evaluateAction(staleInstance)
			Expect(action).To(Equal(provisioning.Requeue))
			Expect(job).To(BeNil())
		})
	})

	Context("handleProvisioning", func() {
		var reconciler *ClusterOrderReconciler

		BeforeEach(func() {
			reconciler = &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: &mockProvisioningProvider{},
			}
		})

		ctx := context.Background()

		It("should skip provisioning when ManagementStateManual annotation is set", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						osacManagementStateAnnotation: ManagementStateManual,
					},
				},
				Status: v1alpha1.ClusterOrderStatus{DesiredConfigVersion: "v1"},
			}

			result, err := reconciler.handleProvisioning(ctx, instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			latestProvisionJob := provisioning.FindLatestJobByType(instance.Status.ProvisioningJobs, v1alpha1.JobTypeProvision)
			Expect(latestProvisionJob).To(BeNil())
		})
	})

	Context("handleDeprovisioning", func() {
		var reconciler *ClusterOrderReconciler

		BeforeEach(func() {
			reconciler = &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: &mockProvisioningProvider{},
			}
		})

		ctx := context.Background()

		It("should skip deprovisioning when ManagementStateManual annotation is set", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						osacManagementStateAnnotation: ManagementStateManual,
					},
				},
			}

			result, err := reconciler.handleDeprovisioning(ctx, instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			latestDeprovisionJob := provisioning.FindLatestJobByType(instance.Status.ProvisioningJobs, v1alpha1.JobTypeDeprovision)
			Expect(latestDeprovisionJob).To(BeNil())
		})
	})

	Context("patchStatusWithRetry add-on ownership", func() {
		It("preserves a newer AddOnOperatorsReady condition", func() {
			const name = "stale-addon-condition"
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec:       v1alpha1.ClusterOrderSpec{TemplateID: "test.template"},
			}
			Expect(k8sClient.Create(context.Background(), instance)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(context.Background(), instance) })
			Expect(k8sClient.Get(context.Background(), client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			instance.Status.AddOnOperatorJobs = []v1alpha1.AddOnOperatorJobStatus{{
				Name: "operator-one",
				JobStatus: v1alpha1.JobStatus{
					JobID: "addon-job-1", Type: v1alpha1.JobTypeProvision,
					State: v1alpha1.JobStateSucceeded, Timestamp: metav1.Now(),
				},
			}}
			instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionTrue,
				"All add-on operators installed", "AddOnOperatorsReady")
			Expect(k8sClient.Status().Update(context.Background(), instance)).To(Succeed())

			stale := instance.Status
			stale.Conditions = []metav1.Condition{{
				Type:   string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady),
				Status: metav1.ConditionFalse, Reason: "Stale", Message: "stale status",
			}}
			reconciler := &ClusterOrderReconciler{Client: k8sClient, apiReader: k8sClient}
			_, err := reconciler.patchStatusWithRetry(context.Background(), client.ObjectKeyFromObject(instance), stale)
			Expect(err).NotTo(HaveOccurred())

			updated := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(context.Background(), client.ObjectKeyFromObject(instance), updated)).To(Succeed())
			condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(updated.Status.AddOnOperatorJobs).To(HaveLen(1))
		})

		It("uses an optimistic lock for main status patches", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{Name: "status-optimistic-lock", Namespace: "default"},
				Spec:       v1alpha1.ClusterOrderSpec{TemplateID: "test.template"},
			}
			Expect(k8sClient.Create(context.Background(), instance)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(context.Background(), instance) })

			baseClient := fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithStatusSubresource(&v1alpha1.ClusterOrder{}).
				WithObjects(instance).
				Build()
			lockedClient := interceptor.NewClient(baseClient, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if subResourceName == "status" {
						data, err := patch.Data(obj)
						Expect(err).NotTo(HaveOccurred())
						Expect(string(data)).To(ContainSubstring("resourceVersion"))
					}
					return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
				},
			})
			reconciler := &ClusterOrderReconciler{Client: lockedClient, apiReader: lockedClient}
			computed := instance.Status
			computed.ProvisioningJobs = []v1alpha1.JobStatus{{
				JobID: "main-job", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning, Timestamp: metav1.Now(),
			}}

			_, err := reconciler.patchStatusWithRetry(context.Background(), client.ObjectKeyFromObject(instance), computed)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("handleDesiredConfigVersion", func() {
		It("should produce consistent hash for same spec", func() {
			reconciler := &ClusterOrderReconciler{}
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "test-template",
				},
			}
			err := reconciler.handleDesiredConfigVersion(instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(instance.Status.DesiredConfigVersion).NotTo(BeEmpty())

			firstHash := instance.Status.DesiredConfigVersion
			err = reconciler.handleDesiredConfigVersion(instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(instance.Status.DesiredConfigVersion).To(Equal(firstHash))
		})

		It("should include node-request release images in the spec hash", func() {
			reconciler := &ClusterOrderReconciler{}
			nodeRequest := v1alpha1.NodeRequest{
				NodeSet: "compute", NumberOfNodes: 1,
				BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"},
			}
			instance1 := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "template-a",
					NodeRequests: []v1alpha1.NodeRequest{func() v1alpha1.NodeRequest {
						request := nodeRequest
						request.ReleaseImage = "quay.io/ocp/release:4.17.0"
						return request
					}()},
				},
			}
			instance2 := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "template-a",
					NodeRequests: []v1alpha1.NodeRequest{func() v1alpha1.NodeRequest {
						request := nodeRequest
						request.ReleaseImage = "quay.io/ocp/release:4.18.0"
						return request
					}()},
				},
			}
			Expect(reconciler.handleDesiredConfigVersion(instance1)).To(Succeed())
			Expect(reconciler.handleDesiredConfigVersion(instance2)).To(Succeed())
			Expect(instance1.Status.DesiredConfigVersion).NotTo(Equal(instance2.Status.DesiredConfigVersion))
		})

		It("should skip dispatch after an annotation-only edit", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{v1alpha1.UpgradeAttemptIDAnnotation: "cluster-id"},
				},
				Spec: v1alpha1.ClusterOrderSpec{TemplateID: "template-a"},
				Status: v1alpha1.ClusterOrderStatus{
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type: v1alpha1.JobTypeProvision, JobID: "job-1",
						State: v1alpha1.JobStateSucceeded,
					}},
				},
			}
			reconciler := &ClusterOrderReconciler{}
			Expect(reconciler.handleDesiredConfigVersion(instance)).To(Succeed())
			job := &instance.Status.ProvisioningJobs[0]
			job.ConfigVersion = instance.Status.DesiredConfigVersion

			instance.Annotations[v1alpha1.UpgradeAttemptIDAnnotation] = "annotation-only-id"
			Expect(reconciler.handleDesiredConfigVersion(instance)).To(Succeed())
			action, latestJob := provisioning.EvaluateAction(&provisioning.State{
				Jobs:                 &instance.Status.ProvisioningJobs,
				DesiredConfigVersion: instance.Status.DesiredConfigVersion,
			}, func() bool { return false })
			Expect(action).To(Equal(provisioning.Skip))
			Expect(latestJob.JobID).To(Equal("job-1"))
		})

		It("should produce different hash for different spec", func() {
			reconciler := &ClusterOrderReconciler{}
			instance1 := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{TemplateID: "template-a"},
			}
			instance2 := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{TemplateID: "template-b"},
			}
			Expect(reconciler.handleDesiredConfigVersion(instance1)).To(Succeed())
			Expect(reconciler.handleDesiredConfigVersion(instance2)).To(Succeed())
			Expect(instance1.Status.DesiredConfigVersion).NotTo(Equal(instance2.Status.DesiredConfigVersion))
		})
	})

	Context("management-state unmanaged with deletion", func() {
		ctx := context.Background()

		It("should still handle delete for unmanaged ClusterOrder with finalizer", func() {
			managedThenUnmanaged := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "managed-then-unmanaged",
					Namespace: "default",
					Annotations: map[string]string{
						osacManagementStateAnnotation: ManagementStateUnmanaged,
					},
					Finalizers: []string{osacFinalizer},
				},
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "test",
				},
			}
			Expect(k8sClient.Create(ctx, managedThenUnmanaged)).To(Succeed())

			key := types.NamespacedName{Name: managedThenUnmanaged.Name, Namespace: managedThenUnmanaged.Namespace}

			controllerReconciler := &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
				MaxJobHistory:        provisioning.DefaultMaxJobHistory,
			}

			Expect(k8sClient.Delete(ctx, managedThenUnmanaged)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: key,
			})
			Expect(err).NotTo(HaveOccurred())

			Eventually(func() bool {
				return errors.IsNotFound(k8sClient.Get(ctx, key, &v1alpha1.ClusterOrder{}))
			}, 5*time.Second, 100*time.Millisecond).Should(BeTrue())
		})

		It("does not wait for non-terminal add-on jobs before starting cluster teardown", func() {
			deletionTimestamp := metav1.Now()
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "delete-with-addon-job",
					Namespace:         "default",
					DeletionTimestamp: &deletionTimestamp,
					Finalizers:        nil,
				},
				Status: v1alpha1.ClusterOrderStatus{
					AddOnOperatorJobs: []v1alpha1.AddOnOperatorJobStatus{{
						Name: "cert-manager",
						JobStatus: v1alpha1.JobStatus{
							JobID: "active-addon-job",
							State: v1alpha1.JobStateRunning,
						},
					}},
				},
			}
			reconciler := &ClusterOrderReconciler{
				Client:             k8sClient,
				apiReader:          k8sClient,
				StatusPollInterval: time.Minute,
			}

			result, err := reconciler.handleDelete(context.Background(), reconcile.Request{}, instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseDeleting))
		})
	})

	Context("handleHostedCluster", func() {
		var reconciler *ClusterOrderReconciler

		BeforeEach(func() {
			reconciler = &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
			}
		})

		ctx := context.Background()

		It("should set Phase to Ready when HostedCluster is ready", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-no-phase",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}
			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))

			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionControlPlaneAvailable)).To(BeTrue())
			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionClusterAvailable)).To(BeTrue())
		})

		DescribeTable("sets WorkersReady from live NodePool capacity",
			func(name string, replicas int32, expectedReady bool) {
				instance := &v1alpha1.ClusterOrder{
					ObjectMeta: metav1.ObjectMeta{Name: "workers-" + name + "-live", Namespace: "default"},
					Status:     v1alpha1.ClusterOrderStatus{Phase: v1alpha1.ClusterOrderPhaseProgressing},
					Spec: v1alpha1.ClusterOrderSpec{
						NodeRequests: []v1alpha1.NodeRequest{{
							NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 1,
						}},
					},
				}
				hc := &hypershiftv1beta1.HostedCluster{
					ObjectMeta: metav1.ObjectMeta{Name: "workers-" + name + "-live", Namespace: "default"},
					Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
					}},
				}
				initialReplicas := int32(1)
				if expectedReady {
					initialReplicas = 0
				}
				nodePool := readyClusterOrderNodePool("worker", initialReplicas)
				nodePool.ObjectMeta = metav1.ObjectMeta{
					Name:      "workers-" + name + "-live-worker",
					Namespace: "default",
					Labels: map[string]string{
						agentNodeSetLabel:         "worker",
						osacClusterOrderNameLabel: instance.Name,
						agentInstanceTypeLabel:    "worker",
					},
				}
				Expect(k8sClient.Create(ctx, &nodePool)).To(Succeed())
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &nodePool))).To(Succeed())
				})
				nodePool.Status.Conditions = []hypershiftv1beta1.NodePoolCondition{
					{Type: hypershiftv1beta1.NodePoolAllMachinesReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 1},
					{Type: hypershiftv1beta1.NodePoolReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 1},
					{Type: hypershiftv1beta1.NodePoolUpdatingVersionConditionType, Status: corev1.ConditionFalse, ObservedGeneration: 1},
				}
				nodePool.Status.Version = "4.18.0"
				statusBase := nodePool.DeepCopy()
				statusBase.Status = hypershiftv1beta1.NodePoolStatus{}
				nodePool.Status.Replicas = replicas
				Expect(k8sClient.Status().Patch(ctx, &nodePool, client.MergeFrom(statusBase))).To(Succeed())
				reconciler.Client = k8sClient

				stored := &hypershiftv1beta1.NodePool{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&nodePool), stored)).To(Succeed())
				Expect(stored.Status.Replicas).To(Equal(replicas))
				Expect(stored.Status.Conditions).To(HaveLen(3))
				Expect(stored.Status.Conditions[0].Status).To(Equal(corev1.ConditionTrue))
				Expect(stored.Status.Conditions[1].Status).To(Equal(corev1.ConditionTrue))
				Expect(stored.Status.Conditions[2].Status).To(Equal(corev1.ConditionFalse))
				Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())

				workersReady := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionWorkersReady)
				Expect(workersReady).NotTo(BeNil())
				expectedStatus := metav1.ConditionFalse
				if expectedReady {
					expectedStatus = metav1.ConditionTrue
				}
				Expect(workersReady.Status).To(Equal(expectedStatus))
				expectedReason := v1alpha1.ReasonAsExpected
				if !expectedReady {
					expectedReason = v1alpha1.ReasonWorkersJoining
				}
				Expect(workersReady.Reason).To(Equal(expectedReason))
			},
			Entry("matching capacity", "ready", int32(1), true),
			Entry("incomplete capacity", "not-ready", int32(0), false),
		)

		It("should finalize Ready after provisioning and live worker readiness", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
					Conditions: []metav1.Condition{{
						Type:   string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady),
						Status: metav1.ConditionFalse,
					}},
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:  v1alpha1.JobTypeProvision,
						State: v1alpha1.JobStateSucceeded,
					}},
				},
				Spec: v1alpha1.ClusterOrderSpec{
					AddOnOperators: []string{"operator-one"},
					NodeRequests:   []v1alpha1.NodeRequest{{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 1}},
				},
			}
			hc := &hypershiftv1beta1.HostedCluster{Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
				{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
				{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
				{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
				{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
			}}}
			nodePools := []hypershiftv1beta1.NodePool{readyClusterOrderNodePool("worker", 1)}

			instance.Status.DesiredWorkers = p32(1)
			instance.Status.CurrentWorkers = p32(1)
			instance.Status.ReadyWorkers = p32(1)
			reconciler.reconcileClusterOrderReadiness(instance, hc, nodePools, false, instance.Status.Phase)
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionFalse))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonAsExpected))
			operatorCondition := apimeta.FindStatusCondition(instance.Status.Conditions, string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady))
			Expect(operatorCondition).NotTo(BeNil())
			Expect(operatorCondition.Status).To(Equal(metav1.ConditionFalse))
		})

		It("should finalize Ready through handleHostedCluster", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{Name: "test-hc-finalize-ready", Namespace: "default"},
				Status: v1alpha1.ClusterOrderStatus{
					Phase:          v1alpha1.ClusterOrderPhaseProgressing,
					DesiredWorkers: p32(1),
					CurrentWorkers: p32(1),
					ReadyWorkers:   p32(1),
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type:  v1alpha1.JobTypeProvision,
						State: v1alpha1.JobStateSucceeded,
					}},
				},
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 1}},
				},
			}
			hc := &hypershiftv1beta1.HostedCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "test-hc-finalize-ready", Namespace: "default"},
				Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
					{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
					{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
					{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
					{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
				}},
			}
			nodePool := readyClusterOrderNodePool("worker", 1)
			nodePool.ObjectMeta = metav1.ObjectMeta{
				Name:      "test-hc-finalize-ready-worker",
				Namespace: "default",
				Labels: map[string]string{agentNodeSetLabel: "worker",
					osacClusterOrderNameLabel: instance.Name,
					agentInstanceTypeLabel:    "worker",
				},
			}
			reconciler.Client = fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithObjects(&nodePool).
				Build()

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionFalse))
		})

		DescribeTable("should require every NodePool to match its requested capacity",
			func(requests []v1alpha1.NodeRequest, nodePools []hypershiftv1beta1.NodePool, expected bool) {
				Expect(nodePoolsMatchRequests(requests, nodePools)).To(Equal(expected))
			},
			Entry("all pools match", []v1alpha1.NodeRequest{
				{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "gpu"}, NumberOfNodes: 2},
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 3},
			}, []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("gpu", 2), readyClusterOrderNodePool("worker", 3),
			}, true),
			Entry("one pool is under capacity", []v1alpha1.NodeRequest{
				{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "gpu"}, NumberOfNodes: 2},
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 3},
			}, []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("gpu", 1), readyClusterOrderNodePool("worker", 3),
			}, false),
			Entry("one pool is over capacity", []v1alpha1.NodeRequest{
				{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "gpu"}, NumberOfNodes: 2},
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 3},
			}, []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("gpu", 3), readyClusterOrderNodePool("worker", 3),
			}, false),
			Entry("duplicate instance types do not collapse", []v1alpha1.NodeRequest{
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 1},
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 5},
			}, []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("worker", 5),
			}, false),
			Entry("duplicate node pool instance types do not match", []v1alpha1.NodeRequest{
				{NodeSet: "worker", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"}, NumberOfNodes: 1},
			}, []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("worker", 1), readyClusterOrderNodePool("worker", 1),
			}, false),
			Entry("empty requests and pools do not match", []v1alpha1.NodeRequest{}, []hypershiftv1beta1.NodePool{}, false),
		)

		It("matches NodePool capacity using only bare-metal instance types", func() {
			requests := []v1alpha1.NodeRequest{
				{NodeSet: "bm-gpu", NumberOfNodes: 2, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm-gpu"}},
				{NodeSet: "bm-worker", NumberOfNodes: 3, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm-worker"}},
			}
			pools := []hypershiftv1beta1.NodePool{
				readyClusterOrderNodePool("bm-gpu", 2), readyClusterOrderNodePool("bm-worker", 3),
			}
			Expect(nodePoolsMatchRequests(requests, pools)).To(BeTrue())
		})

		It("matches NodePools by the instance type label and rejects the old selector", func() {
			requests := []v1alpha1.NodeRequest{{NodeSet: "bm.large",
				NumberOfNodes: 2,
				BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
			}}
			pool := readyClusterOrderNodePool("bm.large", 2)
			pool.Labels = map[string]string{"osac.openshift.io/node-set": "bm.large", "osac.openshift.io/instance_type": "bm.large"}
			Expect(nodePoolsMatchRequests(requests, []hypershiftv1beta1.NodePool{pool})).To(BeTrue())

			pool.Labels = map[string]string{"osac.openshift.io/resource_class": "bm.large"}
			Expect(nodePoolsMatchRequests(requests, []hypershiftv1beta1.NodePool{pool})).To(BeFalse())
		})

		DescribeTable("rejects direct ClusterOrders without a valid bare-metal instance type",
			func(name string, bareMetal *v1alpha1.BareMetalNodeSpec) {
				order := &v1alpha1.ClusterOrder{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
					Spec: v1alpha1.ClusterOrderSpec{
						TemplateID:   "test_template",
						NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "workers", NumberOfNodes: 2, BareMetal: bareMetal}},
					},
				}
				Expect(k8sClient.Create(ctx, order)).To(HaveOccurred())
			},
			Entry("missing bareMetal", "missing-instance-type", nil),
			Entry("empty instanceType", "empty-instance-type", &v1alpha1.BareMetalNodeSpec{}),
		)

		It("should not modify Phase when HostedCluster is not yet available", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-not-available",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
		})

		It("should fail closed when a non-terminal order has no HostedCluster", func() {
			name := "test-hc-absent"
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:        name,
					Namespace:   "default",
					Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateManual},
					Finalizers:  []string{osacFinalizer},
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseReady,
					Conditions: []metav1.Condition{
						{Type: v1alpha1.ConditionClusterAvailable, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAsExpected},
						{Type: v1alpha1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonAsExpected},
					},
				},
			}
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: generateNamespaceName(instance)}})
			})

			_, err := reconciler.handleUpdate(ctx, reconcile.Request{}, instance)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionTrue))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonControlPlaneStarting))
			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionClusterAvailable)).To(BeTrue())
		})

		It("should return HostedCluster lookup errors", func() {
			lookupErr := stderrors.New("hosted cluster list failed")
			name := "test-hc-lookup-error"
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:        name,
					Namespace:   "default",
					Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateManual},
					Finalizers:  []string{osacFinalizer},
				},
			}
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: generateNamespaceName(instance)}})
			})

			reconciler.Client = hostedClusterListErrorClient{Client: k8sClient, err: lookupErr}
			_, err := reconciler.handleUpdate(ctx, reconcile.Request{}, instance)
			Expect(err).To(MatchError(lookupErr))
		})

		It("should set Progressing reason to StageUnknown when HC has no conditions", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-no-conditions",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonStageUnknown))
		})

		It("should set Progressing reason to PreparingInfrastructure when InfrastructureReady is absent", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-no-infra",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonPreparingInfrastructure))
		})

		It("should set Progressing reason to PreparingInfrastructure when InfrastructureReady is False", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-infra-false",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonPreparingInfrastructure))
		})

		It("should set Progressing reason to ControlPlaneStarting when InfrastructureReady is True", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-infra-true",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonControlPlaneStarting))
		})

		It("should set Progressing reason to ControlPlaneStarting when KubeAPIServerAvailable is True but Available is False", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-kube-true-avail-false",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonControlPlaneStarting))
		})

		It("should set Progressing reason to ControlPlaneStarting when Available is True but KubeAPIServerAvailable is False", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-avail-true-kube-false",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonControlPlaneStarting))
		})

		It("should set Progressing reason to WorkersJoining when KubeAPIServerAvailable and Available are True", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-workers-joining",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonWorkersJoining))
		})

		It("should keep a BMaaS order progressing when the HostedCluster is ready but workers are pending", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-workers-pending",
					Namespace: "default",
				},
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "bm.large",
						NumberOfNodes: 1,
						BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
					}},
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase:          v1alpha1.ClusterOrderPhaseProgressing,
					DesiredWorkers: p32(1),
					CurrentWorkers: p32(1),
					ReadyWorkers:   p32(0),
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "Ready"},
					},
				},
			}

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			reconciler.provisioningCallbacks(instance).OnSuccess(provisioning.ProvisionStatus{})

			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionClusterAvailable)).To(BeTrue())
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionTrue))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonWorkersJoining))
		})

		It("should transition a BMaaS order to Ready when all workers are ready", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-workers-ready",
					Namespace: "default",
				},
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "bm.large",
						NumberOfNodes: 1,
						BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
					}},
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase:          v1alpha1.ClusterOrderPhaseProgressing,
					DesiredWorkers: p32(1),
					CurrentWorkers: p32(1),
					ReadyWorkers:   p32(1),
					ProvisioningJobs: []v1alpha1.JobStatus{{
						Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateSucceeded,
					}},
					Workers: []v1alpha1.WorkerStatus{{
						NodeSet: "bm.large",
						Name:    "worker-0",
						Kind:    "BareMetalInstance",
						Phase:   "Ready",
					}},
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				ObjectMeta: metav1.ObjectMeta{Name: instance.Name, Namespace: instance.Namespace},
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "Ready"},
					},
				},
			}

			nodePool := readyClusterOrderNodePool("bm.large", 1)
			nodePool.Name, nodePool.Namespace = "test-hc-workers-ready-pool", instance.Namespace
			nodePool.Labels[osacClusterOrderNameLabel] = instance.Name
			reconciler.Client = fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithObjects(&nodePool).
				Build()

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			reconciler.provisioningCallbacks(instance).OnSuccess(provisioning.ProvisionStatus{})

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionFalse))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonAsExpected))
		})

		// R10-U5: parent readiness consumes the NodeSet-safe persisted summary and
		// refuses to promote from a stale or blocked observation.
		It("should gate BMaaS readiness on NodeSet-safe capacity and observation blockers", func() {
			bareMetal := func(nodeSet string, count int) v1alpha1.NodeRequest {
				return v1alpha1.NodeRequest{NodeSet: nodeSet, NumberOfNodes: count, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: nodeSet}}
			}
			order := func(requests []v1alpha1.NodeRequest, desired, current, ready int32) *v1alpha1.ClusterOrder {
				return &v1alpha1.ClusterOrder{
					Spec: v1alpha1.ClusterOrderSpec{NodeRequests: requests},
					Status: v1alpha1.ClusterOrderStatus{
						DesiredWorkers: p32(desired),
						CurrentWorkers: p32(current),
						ReadyWorkers:   p32(ready),
					},
				}
			}

			Expect(workersReady(order([]v1alpha1.NodeRequest{bareMetal("a", 2)}, 2, 0, 0))).To(BeFalse(),
				"in-flight reservation is not ready")
			Expect(workersReady(order([]v1alpha1.NodeRequest{bareMetal("a", 1)}, 1, 1, 1))).To(BeTrue(),
				"converged capacity is ready")
			Expect(workersReady(order([]v1alpha1.NodeRequest{bareMetal("a", 1)}, 1, 1, 1))).To(BeTrue(),
				"surplus cleanup does not block readiness")
			Expect(workersReady(order([]v1alpha1.NodeRequest{bareMetal("a", 1), bareMetal("b", 1)}, 2, 2, 1))).To(BeFalse(),
				"one missing NodeSet blocks readiness even when another is ready")
			Expect(workersReady(order([]v1alpha1.NodeRequest{bareMetal("a", 2)}, 1, 2, 2))).To(BeFalse(),
				"a summary that lags the spec must not promote readiness")
			Expect(workersReady(order(nil, 0, 0, 0))).To(BeTrue(),
				"orders without bare-metal workers are ready")
			Expect(workersReady(nil)).To(BeFalse(), "nil order is not ready")

			blocked := order([]v1alpha1.NodeRequest{bareMetal("a", 1)}, 1, 1, 1)
			blocked.SetStatusCondition(v1alpha1.ConditionFulfillmentServiceUnavailable,
				metav1.ConditionTrue, "backend outage", "FulfillmentServiceUnavailable")
			Expect(workersReady(blocked)).To(BeFalse(),
				"an unknown observation must not promote readiness from a stale ready summary")

			failed := order([]v1alpha1.NodeRequest{bareMetal("a", 1)}, 1, 0, 0)
			failed.SetStatusCondition(v1alpha1.ConditionWorkersFailed,
				metav1.ConditionTrue, "retry 1", "WorkersRetrying")
			Expect(workersReady(failed)).To(BeFalse(), "a retrying worker blocks readiness")
		})

		It("should keep a CaaS order progressing until the HostedCluster is available", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-caas-gate",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "Ready"},
					},
				},
			}
			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			callbacks := reconciler.provisioningCallbacks(instance)
			callbacks.OnSuccess(provisioning.ProvisionStatus{})
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))

			hc.Status.Conditions = []metav1.Condition{
				{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
				{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
				{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
				{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.Now(), Reason: "Ready"},
				{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.Now(), Reason: "Ready"},
			}
			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			callbacks.OnSuccess(provisioning.ProvisionStatus{})

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
		})

		It("should restore a progressing stage when a Ready order becomes unavailable", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-ready-regression",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseReady,
					Conditions: []metav1.Condition{
						{Type: v1alpha1.ConditionControlPlaneAvailable, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAsExpected},
						{Type: v1alpha1.ConditionClusterAvailable, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAsExpected},
						{Type: v1alpha1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonAsExpected},
						{Type: v1alpha1.ConditionWorkersFailed, Status: metav1.ConditionTrue, Reason: "WorkersRetrying"},
					},
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionFalse, Reason: "NotReady"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionTrue, Reason: "Degraded"},
					},
				},
			}

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionTrue))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonControlPlaneStarting))
			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionControlPlaneAvailable)).To(BeTrue())
			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionClusterAvailable)).To(BeTrue())
			Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionWorkersFailed)).To(BeTrue())
		})

		It("should not revive a Failed order when HostedCluster and workers are ready", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-failed-terminal",
					Namespace: "default",
				},
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "bm.large",
						NumberOfNodes: 1,
						BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
					}},
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase:          v1alpha1.ClusterOrderPhaseFailed,
					DesiredWorkers: p32(1),
					CurrentWorkers: p32(1),
					ReadyWorkers:   p32(1),
					Conditions: []metav1.Condition{
						{Type: v1alpha1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonProvisioningFailed},
					},
				},
			}

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, Reason: "Ready"},
					},
				},
			}

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseFailed))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionFalse))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonProvisioningFailed))
		})

		It("should allow sub-stage reason to regress when HC conditions transiently disappear", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-reason-regression",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"Workers Joining", v1alpha1.ReasonWorkersJoining)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonStageUnknown))
		})

		It("should keep stage conditions with ReasonAsExpected unchanged", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-stage-reasons",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				"", v1alpha1.ReasonProgressing)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			controlPlaneCreated := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionControlPlaneCreated)
			Expect(controlPlaneCreated).NotTo(BeNil())
			Expect(controlPlaneCreated.Reason).To(Equal(v1alpha1.ReasonAsExpected))

			controlPlaneAvailable := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionControlPlaneAvailable)
			Expect(controlPlaneAvailable).NotTo(BeNil())
			Expect(controlPlaneAvailable.Reason).To(Equal(v1alpha1.ReasonAsExpected))
		})

		It("should not overwrite Progressing=False when Phase is Ready", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hc-phase-ready",
					Namespace: "default",
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseReady,
				},
			}
			instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse,
				"", v1alpha1.ReasonAsExpected)

			hc := &hypershiftv1beta1.HostedCluster{
				Status: hypershiftv1beta1.HostedClusterStatus{
					Conditions: []metav1.Condition{
						{Type: string(hypershiftv1beta1.InfrastructureReady), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
						{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().UTC()), Reason: "Ready"},
					},
				},
			}

			err := reconciler.handleHostedCluster(ctx, instance, hc)
			Expect(err).NotTo(HaveOccurred())

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionFalse))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonAsExpected))
		})
	})

	Context("workersReady", func() {
		newBMOrder := func() *v1alpha1.ClusterOrder {
			return &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "bm.large",
						NumberOfNodes: 1,
						BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
					}},
				},
			}
		}

		It("should reject bare-metal workers when aggregate counts are missing", func() {
			Expect(workersReady(newBMOrder())).To(BeFalse())
		})

		It("should reject bare-metal workers when all aggregate counts are zero", func() {
			instance := newBMOrder()
			instance.Status.DesiredWorkers = p32(0)
			instance.Status.CurrentWorkers = p32(0)
			instance.Status.ReadyWorkers = p32(0)

			Expect(workersReady(instance)).To(BeFalse())
		})

		It("should reject bare-metal workers when current workers are below desired", func() {
			instance := newBMOrder()
			instance.Status.DesiredWorkers = p32(2)
			instance.Status.CurrentWorkers = p32(1)
			instance.Status.ReadyWorkers = p32(1)

			Expect(workersReady(instance)).To(BeFalse())
		})

		It("should reject bare-metal workers when WorkersFailed is true", func() {
			instance := newBMOrder()
			instance.Status.DesiredWorkers = p32(1)
			instance.Status.CurrentWorkers = p32(1)
			instance.Status.ReadyWorkers = p32(1)
			instance.SetStatusCondition(v1alpha1.ConditionWorkersFailed, metav1.ConditionTrue, "worker failed", "WorkersRetrying")

			Expect(workersReady(instance)).To(BeFalse())
		})
	})

	Context("handleNodePool", func() {
		var reconciler *ClusterOrderReconciler

		BeforeEach(func() {
			reconciler = &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
			}
		})

		ctx := context.Background()

		It("records the observed instance type in status", func() {
			instance := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{NodeRequests: []v1alpha1.NodeRequest{
				{NodeSet: "bm.large", NumberOfNodes: 2, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"}},
			}}}
			nodePool := readyClusterOrderNodePool("bm.large", 2)

			Expect(reconciler.handleNodePool(ctx, instance, &nodePool)).To(Succeed())
			Expect(instance.Status.NodeRequests).To(ConsistOf(v1alpha1.NodeRequestStatus{NodeSet: "bm.large",
				NumberOfNodes: 2, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
			}))
		})

		It("should write observed node count to status, not spec", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 3,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Spec.NodeRequests).To(HaveLen(1),
				"spec.nodeRequests must not be mutated")
			Expect(instance.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"spec.nodeRequests[0].numberOfNodes must remain unchanged")

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"status.nodeRequests should have exactly one entry")
			Expect(instance.Status.NodeRequests[0].BareMetal.InstanceType).To(Equal("m1.large"))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"status.nodeRequests[0].numberOfNodes should reflect observed replicas")
		})

		It("should update existing status entry instead of appending", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 2},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 3,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3))
			Expect(instance.Spec.NodeRequests).To(HaveLen(1),
				"spec must not be modified")
		})

		It("should update the status entry matching the node pool resource class", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
						{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 1},
					},
				},
			}

			nodePools := &hypershiftv1beta1.NodePoolList{Items: []hypershiftv1beta1.NodePool{
				{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.small", agentInstanceTypeLabel: "m1.small"}},
					Spec:       hypershiftv1beta1.NodePoolSpec{Replicas: p32(2)},
					Status:     hypershiftv1beta1.NodePoolStatus{Replicas: 2},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
					Spec:       hypershiftv1beta1.NodePoolSpec{Replicas: p32(4)},
					Status:     hypershiftv1beta1.NodePoolStatus{Replicas: 4},
				},
			}}
			status := []v1alpha1.NodeRequestStatus{
				{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 0},
				{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 0},
			}
			instance.Status.NodeRequests = status

			err := reconciler.handleNodePools(ctx, instance, nodePools)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(ConsistOf(
				v1alpha1.NodeRequestStatus{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 4},
				v1alpha1.NodeRequestStatus{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 2},
			))
		})

		It("should not modify status when replicas already match", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 5},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 5,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(5))
		})

		It("skips status update when observed replicas is zero (new NodePool)", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(BeEmpty(),
				"no status entry should be created when observed replicas is zero")
		})

		It("preserves existing positive status when observed replicas is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"existing status entry must be preserved")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"existing numberOfNodes must not change when observed replicas is zero")
		})

		It("removes pre-existing zero entry when observed replicas is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 0},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(BeEmpty(),
				"pre-existing zero entry must be removed to prevent feedback from forwarding it")
		})

		It("removes pre-existing zero entry while preserving unrelated entries", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.gpu"}, NumberOfNodes: 2},
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.gpu"}, NumberOfNodes: 4},
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 0},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"only the matching zero entry should be removed")
			Expect(instance.Status.NodeRequests[0].NodeSet).To(Equal("gpu"),
				"unrelated entry must be preserved")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(4),
				"unrelated entry value must be unchanged")
		})
	})

	Context("provisioning callbacks", func() {
		DescribeTable("OnFailed phase and condition based on ClusterReference state",
			func(setup func(*v1alpha1.ClusterOrder), expectedPhase v1alpha1.ClusterOrderPhaseType) {
				instance := &v1alpha1.ClusterOrder{
					Status: v1alpha1.ClusterOrderStatus{Phase: v1alpha1.ClusterOrderPhaseProgressing},
				}
				setup(instance)
				callbacks := (&ClusterOrderReconciler{}).provisioningCallbacks(instance)
				callbacks.OnFailed("job failed")

				Expect(instance.Status.Phase).To(Equal(expectedPhase))
				cond := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(v1alpha1.ReasonProvisioningFailed))
				Expect(cond.Message).To(ContainSubstring("job failed"))
			},
			Entry("nil ClusterReference -> Failed with condition",
				func(_ *v1alpha1.ClusterOrder) {}, v1alpha1.ClusterOrderPhaseFailed),
			Entry("empty HostedClusterName -> Failed with condition",
				func(i *v1alpha1.ClusterOrder) {
					i.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{}
				},
				v1alpha1.ClusterOrderPhaseFailed),
		)

		It("should preserve Progressing condition when OnFailed guard is active (OSAC-2024)", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
					Conditions: []metav1.Condition{
						{
							Type:               v1alpha1.ConditionProgressing,
							Status:             metav1.ConditionTrue,
							Reason:             v1alpha1.ReasonProgressing,
							Message:            "provisioning in progress",
							LastTransitionTime: metav1.NewTime(time.Now().UTC()),
						},
					},
				},
			}
			instance.SetClusterReferenceHostedClusterName("my-cluster")

			callbacks := (&ClusterOrderReconciler{}).provisioningCallbacks(instance)
			callbacks.OnFailed("ancillary task failed")

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			cond := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(v1alpha1.ReasonProgressing))
			Expect(cond.Message).To(Equal("provisioning in progress"))
		})

		It("should keep BMaaS Phase=Progressing and set WorkersJoining on OnSuccess while workers are pending", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{{NodeSet: "bm.large",
						NumberOfNodes: 1,
						BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"},
					}},
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase:          v1alpha1.ClusterOrderPhaseProgressing,
					DesiredWorkers: p32(1),
					CurrentWorkers: p32(1),
					ReadyWorkers:   p32(0),
				},
			}

			reconciler := &ClusterOrderReconciler{}
			callbacks := reconciler.provisioningCallbacks(instance)
			callbacks.OnSuccess(provisioning.ProvisionStatus{})

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			cond := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(v1alpha1.ReasonWorkersJoining))
		})

		It("should keep CaaS orders progressing after provisioning recovery until HostedCluster readiness", func() {
			instance := &v1alpha1.ClusterOrder{
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
					Conditions: []metav1.Condition{
						{
							Type:               v1alpha1.ConditionProgressing,
							Status:             metav1.ConditionFalse,
							Reason:             v1alpha1.ReasonProvisioningFailed,
							Message:            "previous failure",
							LastTransitionTime: metav1.NewTime(time.Now().UTC()),
						},
					},
				},
			}

			reconciler := &ClusterOrderReconciler{}
			callbacks := reconciler.provisioningCallbacks(instance)
			callbacks.OnSuccess(provisioning.ProvisionStatus{})

			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
			cond := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(v1alpha1.ReasonProgressing))
			Expect(cond.Message).To(BeEmpty())
		})
	})

	Context("handleNodePool", func() {
		var reconciler *ClusterOrderReconciler

		BeforeEach(func() {
			reconciler = &ClusterOrderReconciler{
				Client:               k8sClient,
				apiReader:            k8sClient,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: noopProvisioningProvider{},
			}
		})

		ctx := context.Background()

		It("should write observed node count to status, not spec", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 3,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Spec.NodeRequests).To(HaveLen(1),
				"spec.nodeRequests must not be mutated")
			Expect(instance.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"spec.nodeRequests[0].numberOfNodes must remain unchanged")

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"status.nodeRequests should have exactly one entry")
			Expect(instance.Status.NodeRequests[0].BareMetal.InstanceType).To(Equal("m1.large"))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"status.nodeRequests[0].numberOfNodes should reflect observed replicas")
		})

		It("should update existing status entry instead of appending", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 2},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 3,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3))
			Expect(instance.Spec.NodeRequests).To(HaveLen(1),
				"spec must not be modified")
		})

		It("should update the status entry matching the node pool resource class", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
						{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 1},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.small", agentInstanceTypeLabel: "m1.small"}},
				Spec:       hypershiftv1beta1.NodePoolSpec{Replicas: p32(2)},
				Status:     hypershiftv1beta1.NodePoolStatus{Replicas: 2},
			}
			instance.Status.NodeRequests = []v1alpha1.NodeRequestStatus{
				{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 0},
				{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 0},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(ConsistOf(
				v1alpha1.NodeRequestStatus{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 0},
				v1alpha1.NodeRequestStatus{NodeSet: "m1.small", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.small"}, NumberOfNodes: 2},
			))
		})

		It("should not modify status when replicas already match", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "m1.large", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "m1.large"}, NumberOfNodes: 5},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "m1.large", agentInstanceTypeLabel: "m1.large"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(5),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 5,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1))
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(5))
		})

		It("skips status update when observed replicas is zero (new NodePool)", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(BeEmpty(),
				"no status entry should be created when observed replicas is zero")
		})

		It("preserves existing positive status when observed replicas is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"existing status entry must be preserved")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"existing numberOfNodes must not change when observed replicas is zero")
		})

		It("skips status update when spec replicas is nil and observed is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						agentNodeSetLabel:      "workers",
						agentInstanceTypeLabel: "ci-worker-bm",
					},
				},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: nil,
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(BeEmpty(),
				"no status entry should be created when observed replicas is zero")
		})

		It("preserves existing nonzero status when spec replicas is nil and observed is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						agentNodeSetLabel:      "workers",
						agentInstanceTypeLabel: "ci-worker-bm",
					},
				},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: nil,
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"existing status entry must be preserved")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(3),
				"existing numberOfNodes must not be overwritten when observed is zero")
		})

		It("reports positive observed replicas when spec replicas is nil (autoscaling)", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						agentNodeSetLabel:      "workers",
						agentInstanceTypeLabel: "ci-worker-bm",
					},
				},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: nil, // autoscaling: Spec.Replicas must be nil
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 5, // autoscaler has provisioned nodes
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"autoscaling NodePool with positive observed replicas must create a status entry")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(5),
				"status should reflect observed replica count from autoscaler")
		})

		It("updates existing status with autoscaling observed replicas", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 3},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						agentNodeSetLabel:      "workers",
						agentInstanceTypeLabel: "ci-worker-bm",
					},
				},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: nil, // autoscaling
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 7, // autoscaler scaled up
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"existing status entry must be updated")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(7),
				"status should reflect autoscaler's updated observed count")
		})

		It("removes pre-existing zero entry when observed replicas is zero", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 0},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(BeEmpty(),
				"pre-existing zero entry must be removed to prevent feedback from forwarding it")
		})

		It("removes pre-existing zero entry while preserving unrelated entries", func() {
			instance := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					NodeRequests: []v1alpha1.NodeRequest{
						{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.gpu"}, NumberOfNodes: 2},
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 1},
					},
				},
				Status: v1alpha1.ClusterOrderStatus{
					NodeRequests: []v1alpha1.NodeRequestStatus{
						{NodeSet: "gpu", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.gpu"}, NumberOfNodes: 4},
						{NodeSet: "workers", BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "ci-worker-bm"}, NumberOfNodes: 0},
					},
				},
			}

			nodePool := &hypershiftv1beta1.NodePool{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{agentNodeSetLabel: "workers", agentInstanceTypeLabel: "ci-worker-bm"}},
				Spec: hypershiftv1beta1.NodePoolSpec{
					Replicas: p32(1),
				},
				Status: hypershiftv1beta1.NodePoolStatus{
					Replicas: 0,
				},
			}

			err := reconciler.handleNodePool(ctx, instance, nodePool)
			Expect(err).NotTo(HaveOccurred())

			Expect(instance.Status.NodeRequests).To(HaveLen(1),
				"only the matching zero entry should be removed")
			Expect(instance.Status.NodeRequests[0].NodeSet).To(Equal("gpu"),
				"unrelated entry must be preserved")
			Expect(instance.Status.NodeRequests[0].NumberOfNodes).To(Equal(4),
				"unrelated entry value must be unchanged")
		})
	})

	Context("ClusterOrder endpoint discovery", func() {
		It("selects the shared endpoint lifecycle from the resolved template capability", func() {
			standard := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID:                     standardCaaSTemplateID,
				SupportsAutomaticCaaSEndpoints: true,
			}}
			maas := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID:                     maasCaaSTemplateID,
				SupportsAutomaticCaaSEndpoints: true,
			}}
			customCaaS := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID:                     "provider.templates.custom_caas",
				SupportsAutomaticCaaSEndpoints: true,
			}}
			ci := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID: "osac.templates.ocp_ci_small",
			}}
			unqualifiedCI := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID: "ocp_ci_small",
			}}
			nico := &v1alpha1.ClusterOrder{Spec: v1alpha1.ClusterOrderSpec{
				TemplateID: "osac.templates.ocp_4_20_small_nico",
			}}

			Expect(clusterOrderUsesEndpointLifecycle(standard)).To(BeTrue())
			Expect(clusterOrderUsesEndpointLifecycle(maas)).To(BeTrue())
			Expect(clusterOrderUsesEndpointLifecycle(customCaaS)).To(BeTrue())
			Expect(clusterOrderUsesEndpointLifecycle(ci)).To(BeFalse())
			Expect(clusterOrderUsesEndpointLifecycle(unqualifiedCI)).To(BeFalse())
			Expect(clusterOrderUsesEndpointLifecycle(nico)).To(BeFalse())

			Expect(clusterOrderUsesAutomaticEndpointLifecycle(standard, true)).To(BeTrue())
			Expect(clusterOrderUsesAutomaticEndpointLifecycle(maas, true)).To(BeTrue())
			Expect(clusterOrderUsesAutomaticEndpointLifecycle(standard, false)).To(BeFalse(),
				"legacy CaaS orders without automatic ExternalIP ownership keep annotation endpoints")
			Expect(clusterOrderUsesAutomaticEndpointLifecycle(ci, true)).To(BeFalse())
		})

		It("keeps annotation endpoint discovery for legacy templates", func() {
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					osacAPIEndpointAnnotation:     "10.0.1.240",
					osacIngressEndpointAnnotation: "10.0.1.241",
				}},
			}

			reconcileVIPEndpoints(instance)

			Expect(instance.Status.ApiEndpoint).To(Equal("10.0.1.240"))
			Expect(instance.Status.IngressEndpoint).To(Equal("10.0.1.241"))
		})

		It("gates API attachments on management readiness for CaaS templates and wrappers", func() {
			standard := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID:                     standardCaaSTemplateID,
					SupportsAutomaticCaaSEndpoints: true,
				},
				Status: v1alpha1.ClusterOrderStatus{ApiEndpoint: "192.0.2.10"},
			}
			Expect(clusterAPIEndpointAvailableForAttachment(standard)).To(BeFalse())
			standard.SetStatusCondition(string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
				metav1.ConditionTrue, "", endpointReasonAsExpected)
			Expect(clusterAPIEndpointAvailableForAttachment(standard)).To(BeTrue())

			maas := &v1alpha1.ClusterOrder{
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID:                     maasCaaSTemplateID,
					SupportsAutomaticCaaSEndpoints: true,
				},
				Status: v1alpha1.ClusterOrderStatus{ApiEndpoint: "192.0.2.12"},
			}
			Expect(clusterAPIEndpointAvailableForAttachment(maas)).To(BeFalse())
			maas.SetStatusCondition(string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
				metav1.ConditionTrue, "", endpointReasonAsExpected)
			Expect(clusterAPIEndpointAvailableForAttachment(maas)).To(BeTrue())

			ci := &v1alpha1.ClusterOrder{Status: v1alpha1.ClusterOrderStatus{ApiEndpoint: "192.0.2.11"}}
			Expect(clusterAPIEndpointAvailableForAttachment(ci)).To(BeTrue())
		})

		It("accepts one API Service IPv4 VIP with the configured frontend port", func() {
			service := &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:  corev1.ServiceTypeLoadBalancer,
					Ports: []corev1.ServicePort{{Name: "https", Port: 6443}},
				},
				Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.10"}},
				}},
			}

			address, port, check := managementAPIVIP(service, 6443)
			Expect(address.String()).To(Equal("192.0.2.10"))
			Expect(port).To(Equal(int32(6443)))
			Expect(check.ready).To(BeTrue())
		})

		It("does not accept a hostname as an API VIP", func() {
			service := &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:  corev1.ServiceTypeLoadBalancer,
					Ports: []corev1.ServicePort{{Name: "https", Port: 6443}},
				},
				Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{{Hostname: "api.example.test"}},
				}},
			}

			address, port, check := managementAPIVIP(service, 6443)
			Expect(address.IsValid()).To(BeFalse())
			Expect(port).To(BeZero())
			Expect(check.ready).To(BeFalse())
			Expect(check.reason).To(Equal(managementPublicationPending))
		})

		It("fails when the API Service frontend port differs from the controlPlaneEndpoint", func() {
			service := &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:  corev1.ServiceTypeLoadBalancer,
					Ports: []corev1.ServicePort{{Name: "https", Port: 6443}},
				},
				Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.10"}},
				}},
			}

			_, _, check := managementAPIVIP(service, 7443)
			Expect(check.ready).To(BeFalse())
			Expect(check.reason).To(Equal(managementPublicationFailed))
		})

		It("reports provider networking disabled without creating endpoint jobs", func() {
			instance := &v1alpha1.ClusterOrder{}
			reconciler := &ClusterOrderReconciler{}

			Expect(reconciler.reconcileClusterEndpointLifecycle(ctx, instance, nil, true)).To(Succeed())
			condition := apimeta.FindStatusCondition(instance.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionEndpointsReady))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Reason).To(Equal(endpointReasonProvisioningDisabled))
			Expect(instance.Status.Jobs).To(BeEmpty())
		})
	})

	Context("SSH key resolution for AAP launches", func() {
		newSSHKeyTestOrder := func(sshKey *v1alpha1.FulfillmentSecretReference) *v1alpha1.ClusterOrder {
			return &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "ssh-key-launch",
					Namespace: "default",
					Labels:    map[string]string{osacClusterOrderIDLabel: "cluster-id"},
					Annotations: map[string]string{
						"osac.openshift.io/tenant": "tenant1",
					},
				},
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID: "test",
					SSHKey:     sshKey,
				},
			}
		}

		newSSHKeyTestReconciler := func(provider *extraVarsCaptureProvider, secrets secretreference.SecretsReader, instance *v1alpha1.ClusterOrder) *ClusterOrderReconciler {
			fakeReader := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).Build()
			clusterKey := (*privatev1.SecretReference)(nil)
			if instance.Spec.SSHKey != nil {
				clusterKey = privatev1.SecretReference_builder{
					Id: instance.Spec.SSHKey.ID, Name: "key", Project: "system",
				}.Build()
			}
			cluster := privatev1.Cluster_builder{
				Id:       "cluster-id",
				Metadata: privatev1.Metadata_builder{Tenant: "tenant1"}.Build(),
				Spec:     privatev1.ClusterSpec_builder{SshKey: clusterKey}.Build(),
			}.Build()
			if stub, ok := secrets.(*stubSSHKeyClient); ok && instance.Spec.SSHKey != nil {
				stub.secretID = instance.Spec.SSHKey.ID
			}
			return &ClusterOrderReconciler{
				Client:               fakeReader,
				apiReader:            fakeReader,
				Scheme:               k8sClient.Scheme(),
				ProvisioningProvider: provider,
				StatusPollInterval:   time.Minute,
				MaxJobHistory:        provisioning.DefaultMaxJobHistory,
				SecretsClient:        secrets,
				ClustersClient: &mockClustersClient{getResponse: privatev1.ClustersGetResponse_builder{
					Object: cluster,
				}.Build()},
			}
		}

		It("launches with the resolved key as a top-level ssh_public_key variable", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-1"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})

			secrets := &stubSSHKeyClient{key: launchTestKey}
			reconciler := newSSHKeyTestReconciler(provider, secrets, instance)

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeTrue())
			Expect(provider.extraVars).To(HaveKeyWithValue("ssh_public_key", launchTestKey))
			Expect(result.RequeueAfter).To(Equal(time.Minute))
			Expect(secrets.filters).To(ConsistOf(`this.metadata.tenant == "tenant1" && this.metadata.project == "system" && this.metadata.name == "key"`))
		})

		It("launches without the ssh_public_key variable when no reference is set", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-2"}
			instance := newSSHKeyTestOrder(nil)

			reconciler := newSSHKeyTestReconciler(provider, &stubSSHKeyClient{}, instance)

			_, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeTrue())
			Expect(provider.extraVars).NotTo(HaveKey("ssh_public_key"))
		})

		It("holds provisioning when the Secret cannot be resolved", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-3"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "missing-key"})

			reconciler := newSSHKeyTestReconciler(provider,
				&stubSSHKeyClient{err: stderrors.New("ssh key secret 'missing-key' not found")}, instance)

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionTrue))
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonSSHKeyResolutionPending))
			Expect(progressing.Message).To(Equal("the SSH key Secret could not be resolved"))
			remoteCluster := &privatev1.Cluster{Status: &privatev1.ClusterStatus{}}
			syncClusterOrderConditions(context.Background(), instance, remoteCluster)
			publicProgressing := findClusterCondition(
				remoteCluster, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(publicProgressing).NotTo(BeNil())
			Expect(publicProgressing.GetMessage()).To(Equal("the SSH key Secret could not be resolved"))
			Expect(publicProgressing.GetMessage()).NotTo(ContainSubstring("missing-key"))
		})

		It("holds provisioning when the resolved Secret has no public key", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-empty-key"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "empty-key"})
			reconciler := newSSHKeyTestReconciler(provider, &stubSSHKeyClient{}, instance)

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonSSHKeyResolutionPending))
			Expect(progressing.Message).To(Equal("the SSH key Secret has no public_key data"))
		})

		It("holds provisioning when the resolved public key is malformed", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-invalid-key"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "invalid-key"})
			secrets := &stubSSHKeyClient{key: "not-a-valid-public-key"}
			reconciler := newSSHKeyTestReconciler(provider, secrets, instance)

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse())
			Expect(result.RequeueAfter).To(Equal(sshKeyResolutionRetry))
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Reason).To(Equal(v1alpha1.ReasonSSHKeyResolutionPending))
			Expect(progressing.Message).To(Equal("the SSH key Secret contains invalid public_key data"))
			Expect(progressing.Message).NotTo(ContainSubstring("not-a-valid-public-key"))
		})

		It("holds provisioning when the stored Cluster belongs to another tenant", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-wrong-tenant"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubSSHKeyClient{key: launchTestKey}
			reconciler := newSSHKeyTestReconciler(provider, secrets, instance)
			wrongTenantCluster := privatev1.Cluster_builder{
				Id:       "cluster-id",
				Metadata: privatev1.Metadata_builder{Tenant: "tenant2"}.Build(),
				Spec: privatev1.ClusterSpec_builder{SshKey: privatev1.SecretReference_builder{
					Id: "key-id", Name: "key", Project: "system",
				}.Build()}.Build(),
			}.Build()
			reconciler.ClustersClient = &mockClustersClient{getResponse: privatev1.ClustersGetResponse_builder{
				Object: wrongTenantCluster,
			}.Build()}

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse())
			Expect(secrets.filters).To(BeEmpty())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		})

		It("does not read a ClusterOrder key that differs from the stored Cluster", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-stale-order-key"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "order-key-id"})
			secrets := &stubSSHKeyClient{key: launchTestKey}
			reconciler := newSSHKeyTestReconciler(provider, secrets, instance)
			storedCluster := privatev1.Cluster_builder{
				Id:       "cluster-id",
				Metadata: privatev1.Metadata_builder{Tenant: "tenant1"}.Build(),
				Spec: privatev1.ClusterSpec_builder{SshKey: privatev1.SecretReference_builder{
					Id: "stored-key-id", Name: "key", Project: "system",
				}.Build()}.Build(),
			}.Build()
			reconciler.ClustersClient = &mockClustersClient{getResponse: privatev1.ClustersGetResponse_builder{
				Object: storedCluster,
			}.Build()}

			result, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse())
			Expect(secrets.filters).To(BeEmpty())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		})

		It("does not resolve the Secret while an existing job is polled", func() {
			provider := &extraVarsCaptureProvider{JobID: "job-4"}
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			instance.Status.ProvisioningJobs = []v1alpha1.JobStatus{{
				JobID:         "existing-job",
				Type:          v1alpha1.JobTypeProvision,
				State:         v1alpha1.JobStateRunning,
				ConfigVersion: "",
			}}

			keyClient := &stubSSHKeyClient{key: launchTestKey}
			reconciler := newSSHKeyTestReconciler(provider, keyClient, instance)

			_, err := reconciler.handleProvisioning(context.Background(), instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.launched).To(BeFalse(), "polling an existing job must not launch")
			Expect(keyClient.filters).To(BeEmpty(), "the Secret must not be listed while polling")
			Expect(keyClient.getIDs).To(BeEmpty(), "the Secret must not be read while polling")
		})

		It("holds provisioning when the Secret client is not configured", func() {
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			reconciler := newSSHKeyTestReconciler(&extraVarsCaptureProvider{}, nil, instance)

			variables, proceed, retry := reconciler.prepareSSHKeyLaunch(context.Background(), instance)()
			Expect(variables).To(BeNil())
			Expect(proceed).To(BeFalse())
			Expect(retry).To(Equal(sshKeyResolutionRetry))
		})

		It("holds provisioning when the owning Cluster cannot be loaded", func() {
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			reconciler := newSSHKeyTestReconciler(&extraVarsCaptureProvider{}, &stubSSHKeyClient{}, instance)
			reconciler.ClustersClient = &mockClustersClient{getError: stderrors.New("Fulfillment unavailable")}

			variables, proceed, retry := reconciler.prepareSSHKeyLaunch(context.Background(), instance)()
			Expect(variables).To(BeNil())
			Expect(proceed).To(BeFalse())
			Expect(retry).To(Equal(sshKeyResolutionRetry))
		})

		It("holds provisioning when the owning Cluster is unavailable", func() {
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			reconciler := newSSHKeyTestReconciler(&extraVarsCaptureProvider{}, &stubSSHKeyClient{}, instance)
			reconciler.ClustersClient = &mockClustersClient{getResponse: privatev1.ClustersGetResponse_builder{}.Build()}

			variables, proceed, retry := reconciler.prepareSSHKeyLaunch(context.Background(), instance)()
			Expect(variables).To(BeNil())
			Expect(proceed).To(BeFalse())
			Expect(retry).To(Equal(sshKeyResolutionRetry))
		})

		It("holds provisioning when the resolved Cluster does not match the ClusterOrder", func() {
			instance := newSSHKeyTestOrder(&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			reconciler := newSSHKeyTestReconciler(&extraVarsCaptureProvider{}, &stubSSHKeyClient{}, instance)
			cluster := privatev1.Cluster_builder{
				Id:       "another-cluster",
				Metadata: privatev1.Metadata_builder{Tenant: "tenant1"}.Build(),
				Spec: privatev1.ClusterSpec_builder{SshKey: privatev1.SecretReference_builder{
					Id: "key-id", Name: "key", Project: "system",
				}.Build()}.Build(),
			}.Build()
			reconciler.ClustersClient = &mockClustersClient{getResponse: privatev1.ClustersGetResponse_builder{
				Object: cluster,
			}.Build()}

			variables, proceed, retry := reconciler.prepareSSHKeyLaunch(context.Background(), instance)()
			Expect(variables).To(BeNil())
			Expect(proceed).To(BeFalse())
			Expect(retry).To(Equal(sshKeyResolutionRetry))
		})

		validReference := privatev1.SecretReference_builder{
			Id: "key-id", Name: "key", Project: "system",
		}.Build()
		validSecretMetadata := privatev1.Metadata_builder{
			Name: "key", Tenant: "tenant1", Project: "system",
		}.Build()

		DescribeTable("rejects malformed or out-of-scope protected Secret references",
			func(reference *privatev1.SecretReference, client *stubSSHKeyClient, expectGet bool) {
				_, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
					context.Background(), "tenant1", reference)
				Expect(err).To(HaveOccurred())
				if expectGet {
					Expect(client.getIDs).To(ConsistOf("key-id"))
				} else {
					Expect(client.getIDs).To(BeEmpty())
				}
			},
			Entry("foreign tenant selector",
				privatev1.SecretReference_builder{
					Id: "key-id", Name: "key", Project: "system", Tenant: "tenant2",
				}.Build(),
				&stubSSHKeyClient{secretID: "key-id"}, false,
			),
			Entry("shared selector",
				privatev1.SecretReference_builder{
					Id: "key-id", Name: "key", Project: "system", Shared: true,
				}.Build(),
				&stubSSHKeyClient{secretID: "key-id"}, false,
			),
			Entry("missing owner-scope name",
				privatev1.SecretReference_builder{Id: "key-id", Project: "system"}.Build(),
				&stubSSHKeyClient{secretID: "key-id"}, false,
			),
			Entry("owner-scope list failure",
				validReference,
				&stubSSHKeyClient{secretID: "key-id", listErr: stderrors.New("list failed")}, false,
			),
			Entry("owner-scope list cardinality mismatch",
				validReference,
				&stubSSHKeyClient{
					secretID: "key-id",
					listResponse: privatev1.SecretsListResponse_builder{
						Size: 0, Total: 0,
					}.Build(),
				}, false,
			),
			Entry("owner-scope list metadata mismatch",
				validReference,
				&stubSSHKeyClient{
					secretID: "key-id",
					listResponse: privatev1.SecretsListResponse_builder{
						Size: 1, Total: 1,
						Items: []*privatev1.Secret{privatev1.Secret_builder{
							Id: "key-id",
							Metadata: privatev1.Metadata_builder{
								Name: "other", Tenant: "tenant1", Project: "system",
							}.Build(),
						}.Build()},
					}.Build(),
				}, false,
			),
			Entry("Secret Get failure",
				validReference,
				&stubSSHKeyClient{secretID: "key-id", getErr: stderrors.New("get failed")}, true,
			),
			Entry("nil Secret response",
				validReference,
				&stubSSHKeyClient{
					secretID:    "key-id",
					getResponse: privatev1.SecretsGetResponse_builder{}.Build(),
				}, true,
			),
			Entry("fetched Secret metadata mismatch",
				validReference,
				&stubSSHKeyClient{
					secretID: "key-id",
					listResponse: privatev1.SecretsListResponse_builder{
						Size: 1, Total: 1,
						Items: []*privatev1.Secret{privatev1.Secret_builder{
							Id: "key-id", Metadata: validSecretMetadata,
						}.Build()},
					}.Build(),
					getResponse: privatev1.SecretsGetResponse_builder{
						Object: privatev1.Secret_builder{
							Id: "key-id",
							Metadata: privatev1.Metadata_builder{
								Name: "other", Tenant: "tenant1", Project: "system",
							}.Build(),
							Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						}.Build(),
					}.Build(),
				}, true,
			),
			Entry("wrong Secret type",
				validReference,
				&stubSSHKeyClient{
					secretID: "key-id",
					getResponse: privatev1.SecretsGetResponse_builder{
						Object: privatev1.Secret_builder{
							Id:       "key-id",
							Metadata: validSecretMetadata,
							Type:     privatev1.SecretType_SECRET_TYPE_UNSPECIFIED,
						}.Build(),
					}.Build(),
				}, true,
			),
		)

		It("checks owner metadata before resolving an ID-only Secret reference in a tenant project", func() {
			client := &stubSSHKeyClient{
				key:      launchTestKey,
				secretID: "key-id",
				getResponse: privatev1.SecretsGetResponse_builder{
					Object: privatev1.Secret_builder{
						Id: "key-id",
						Metadata: privatev1.Metadata_builder{
							Name: "key", Tenant: "tenant1", Project: "project-a",
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data: map[string][]byte{"public_key": []byte(launchTestKey)},
					}.Build(),
				}.Build(),
			}
			secret, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
				context.Background(), "tenant1", privatev1.SecretReference_builder{
					Id: "key-id", Project: "project-a",
				}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(secret.GetData()["public_key"]).To(Equal([]byte(launchTestKey)))
			Expect(client.filters).To(ConsistOf(`this.id == "key-id" && this.metadata.tenant == "tenant1"`))
			Expect(client.getIDs).To(ConsistOf("key-id"))
		})

		It("keeps an omitted project scoped to the tenant default project", func() {
			secret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "key", Tenant: "tenant1",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(launchTestKey)},
			}.Build()
			client := &stubSSHKeyClient{getResponse: privatev1.SecretsGetResponse_builder{Object: secret}.Build()}

			resolved, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
				context.Background(), "tenant1", privatev1.SecretReference_builder{Id: "key-id"}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.GetData()["public_key"]).To(Equal([]byte(launchTestKey)))
			Expect(client.filters).To(ConsistOf(`this.id == "key-id" && this.metadata.tenant == "tenant1"`))
			Expect(client.getIDs).To(ConsistOf("key-id"))
		})

		It("rejects an omitted project when the Secret belongs to another project", func() {
			secret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "key", Tenant: "tenant1", Project: "project-a",
				}.Build(),
			}.Build()
			client := &stubSSHKeyClient{getResponse: privatev1.SecretsGetResponse_builder{Object: secret}.Build()}

			_, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
				context.Background(), "tenant1", privatev1.SecretReference_builder{Id: "key-id"}.Build())
			Expect(err).To(MatchError(ContainSubstring("selected project")))
			Expect(client.filters).To(ConsistOf(`this.id == "key-id" && this.metadata.tenant == "tenant1"`))
			Expect(client.getIDs).To(BeEmpty())
		})

		It("rejects an ID-only reference to a protected Secret before fetching its value", func() {
			protected := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "key", Tenant: "tenant1", Project: "system.keys",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(launchTestKey)},
			}.Build()
			client := &stubSSHKeyClient{getResponse: privatev1.SecretsGetResponse_builder{Object: protected}.Build()}

			_, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
				context.Background(), "tenant1", privatev1.SecretReference_builder{Id: "key-id"}.Build())
			Expect(err).To(MatchError(ContainSubstring("requires a full reference")))
			Expect(client.filters).To(ConsistOf(`this.id == "key-id" && this.metadata.tenant == "tenant1"`))
			Expect(client.getIDs).To(BeEmpty())
		})

		It("uses the shared owner-scoped resolver for protected SSH-key references", func() {
			secret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "key", Tenant: "tenant1", Project: "system",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(launchTestKey)},
			}.Build()
			client := &stubSSHKeyClient{
				listResponse: privatev1.SecretsListResponse_builder{
					Size: 1, Total: 1, Items: []*privatev1.Secret{secret},
				}.Build(),
				getResponse: privatev1.SecretsGetResponse_builder{Object: secret}.Build(),
			}
			resolved, err := (&ClusterOrderReconciler{SecretsClient: client}).resolveClusterOrderSSHKey(
				context.Background(), "tenant1", privatev1.SecretReference_builder{
					Id: "key-id", Name: "key", Project: "system",
				}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.GetData()["public_key"]).To(Equal([]byte(launchTestKey)))
			Expect(client.filters).To(ConsistOf(`this.metadata.tenant == "tenant1" && this.metadata.project == "system" && this.metadata.name == "key"`))
			Expect(client.getIDs).To(ConsistOf("key-id"))
		})
	})
})

var _ = Describe("ClusterOrder phase transition time", func() {
	It("stamps the time when the phase changes", func() {
		instance := &v1alpha1.ClusterOrder{Status: v1alpha1.ClusterOrderStatus{
			Phase: v1alpha1.ClusterOrderPhaseProgressing,
		}}

		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseReady)

		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
		Expect(instance.Status.PhaseTransitionTime).NotTo(BeNil())
	})

	It("stamps the first phase of a new order", func() {
		instance := &v1alpha1.ClusterOrder{}

		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)

		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
		Expect(instance.Status.PhaseTransitionTime).NotTo(BeNil())
	})

	It("keeps the time while the phase is unchanged", func() {
		stamped := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
		instance := &v1alpha1.ClusterOrder{Status: v1alpha1.ClusterOrderStatus{
			Phase:               v1alpha1.ClusterOrderPhaseReady,
			PhaseTransitionTime: &stamped,
		}}

		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseReady)

		Expect(instance.Status.PhaseTransitionTime.Time).To(Equal(stamped.Time))
	})
})

var _ = Describe("current management-cluster readiness", func() {
	currentControlPlane := func() (*hypershiftv1beta1.HostedCluster, *hypershiftv1beta1.HostedControlPlane) {
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{Generation: 3}}
		hc.Status.Conditions = []metav1.Condition{
			{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue, ObservedGeneration: 3},
			{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse, ObservedGeneration: 3},
			{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue, ObservedGeneration: 3},
			{Type: string(hypershiftv1beta1.ClusterVersionProgressing), Status: metav1.ConditionFalse, ObservedGeneration: 3},
		}
		hc.Status.Version = &hypershiftv1beta1.ClusterVersionStatus{
			ObservedGeneration: 3,
			Desired:            configv1.Release{Version: "4.18.0"},
			History: []configv1.UpdateHistory{{
				Version: "4.18.0", State: configv1.CompletedUpdate,
			}},
		}
		hc.Status.ControlPlaneVersion = hypershiftv1beta1.ControlPlaneVersionStatus{
			ObservedGeneration: 3,
			Desired:            configv1.Release{Version: "4.18.0"},
			History: []hypershiftv1beta1.ControlPlaneUpdateHistory{{
				Version: "4.18.0", State: configv1.CompletedUpdate,
			}},
		}
		return hc, &hypershiftv1beta1.HostedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Generation: 3},
		}
	}

	controlPlaneAvailable := func(hc *hypershiftv1beta1.HostedCluster,
		hcp *hypershiftv1beta1.HostedControlPlane) bool {
		remote := privatev1.Cluster_builder{Status: privatev1.ClusterStatus_builder{}.Build()}.Build()
		setControlPlaneAvailable(remote, hc, hcp)
		return findClusterCondition(remote,
			privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE).GetStatus() ==
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE
	}

	It("accepts current control-plane health and matching completed histories", func() {
		hc, hcp := currentControlPlane()
		Expect(controlPlaneAvailable(hc, hcp)).To(BeTrue())
	})

	It("uses each version status's owning freshness domain", func() {
		hc, hcp := currentControlPlane()
		hc.Generation = 4
		for i := range hc.Status.Conditions {
			hc.Status.Conditions[i].ObservedGeneration = 4
		}
		hc.Status.Version.ObservedGeneration = 1
		Expect(controlPlaneAvailable(hc, hcp)).To(BeTrue())
	})

	It("rejects control-plane readiness when the HostedControlPlane is missing", func() {
		hc, _ := currentControlPlane()
		Expect(controlPlaneAvailable(hc, nil)).To(BeFalse())
	})

	DescribeTable("rejects a missing, stale, or partial control-plane signal",
		func(change func(*hypershiftv1beta1.HostedCluster)) {
			hc, hcp := currentControlPlane()
			change(hc)
			Expect(controlPlaneAvailable(hc, hcp)).To(BeFalse())
		},
		Entry("Available is absent", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions = hc.Status.Conditions[1:]
		}),
		Entry("Available is false", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions[0].Status = metav1.ConditionFalse
		}),
		Entry("Degraded is true", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions[1].Status = metav1.ConditionTrue
		}),
		Entry("ClusterVersionSucceeding is false", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions[2].Status = metav1.ConditionFalse
		}),
		Entry("ClusterVersionProgressing is true", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions[3].Status = metav1.ConditionTrue
		}),
		Entry("control-plane history is partial", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.ControlPlaneVersion.History[0].State = configv1.PartialUpdate
		}),
		Entry("guest history is partial", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Version.History[0].State = configv1.PartialUpdate
		}),
		Entry("newest histories report different versions", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.ControlPlaneVersion.History[0].Version = "4.19.0"
		}),
		Entry("a required condition is stale", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.Conditions[0].ObservedGeneration = 2
		}),
		Entry("control-plane version status is stale", func(hc *hypershiftv1beta1.HostedCluster) {
			hc.Status.ControlPlaneVersion.ObservedGeneration = 2
		}),
	)

	currentReadyPool := func(nodeSet string, replicas int32) hypershiftv1beta1.NodePool {
		pool := readyClusterOrderNodePool(nodeSet, replicas)
		pool.Generation = 2
		pool.Status.Version = "4.18.0"
		pool.Status.Conditions = []hypershiftv1beta1.NodePoolCondition{
			{Type: hypershiftv1beta1.NodePoolReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 2},
			{Type: hypershiftv1beta1.NodePoolAllMachinesReadyConditionType, Status: corev1.ConditionTrue, ObservedGeneration: 2},
			{Type: hypershiftv1beta1.NodePoolUpdatingVersionConditionType, Status: corev1.ConditionFalse, ObservedGeneration: 2},
		}
		return pool
	}
	workerRequests := func() []v1alpha1.NodeRequest {
		return []v1alpha1.NodeRequest{{
			NodeSet: "compute", NumberOfNodes: 2,
			BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "compute"},
		}}
	}

	It("accepts current worker health, version, and capacity", func() {
		Expect(nodePoolsMatchRequests(workerRequests(),
			[]hypershiftv1beta1.NodePool{currentReadyPool("compute", 2)})).To(BeTrue())
	})

	DescribeTable("rejects a missing, stale, or updating worker signal",
		func(change func(*hypershiftv1beta1.NodePool)) {
			pool := currentReadyPool("compute", 2)
			change(&pool)
			Expect(nodePoolsMatchRequests(workerRequests(), []hypershiftv1beta1.NodePool{pool})).To(BeFalse())
		},
		Entry("status version is empty", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Version = ""
		}),
		Entry("UpdatingVersion is true", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Conditions[2].Status = corev1.ConditionTrue
		}),
		Entry("Ready is false", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Conditions[0].Status = corev1.ConditionFalse
		}),
		Entry("AllMachinesReady is false", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Conditions[1].Status = corev1.ConditionFalse
		}),
		Entry("a required condition is stale", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Conditions[0].ObservedGeneration = 1
		}),
		Entry("observed replicas do not match the request", func(pool *hypershiftv1beta1.NodePool) {
			pool.Status.Replicas = 1
		}),
	)
})

// extraVarsCaptureProvider records the extra variables supplied at launch.
type extraVarsCaptureProvider struct {
	noopProvisioningProvider
	JobID     string
	extraVars map[string]any
	launched  bool
}

func (p *extraVarsCaptureProvider) TriggerProvision(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
	return p.TriggerProvisionWithExtraVars(ctx, resource, nil)
}

func (p *extraVarsCaptureProvider) TriggerProvisionWithExtraVars(_ context.Context, _ client.Object, extraVars map[string]any) (*provisioning.ProvisionResult, error) {
	p.launched = true
	p.extraVars = extraVars
	return &provisioning.ProvisionResult{JobID: p.JobID, InitialState: v1alpha1.JobStatePending}, nil
}

func (p *extraVarsCaptureProvider) GetProvisionStatusWithExtraVars(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatusWithExtraVars, error) {
	return provisioning.ProvisionStatusWithExtraVars{
		ProvisionStatus: provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateRunning},
	}, nil
}

// launchTestKey is a valid public key returned by Fulfillment for transient
// AAP launch input.
const launchTestKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

// stubSSHKeyClient resolves any requested ID to a fixed key or error.
type stubSSHKeyClient struct {
	key          string
	err          error
	listErr      error
	getErr       error
	listResponse *privatev1.SecretsListResponse
	getResponse  *privatev1.SecretsGetResponse
	secretID     string
	filters      []string
	getIDs       []string
}

func (s *stubSSHKeyClient) List(_ context.Context, in *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
	s.filters = append(s.filters, in.GetFilter())
	if err := s.listErr; err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if s.err != nil {
		return nil, status.Error(codes.NotFound, s.err.Error())
	}
	if s.listResponse != nil {
		return s.listResponse, nil
	}
	if s.getResponse != nil && s.getResponse.GetObject() != nil {
		return privatev1.SecretsListResponse_builder{
			Size: 1, Total: 1, Items: []*privatev1.Secret{s.getResponse.GetObject()},
		}.Build(), nil
	}
	return privatev1.SecretsListResponse_builder{
		Size: 1, Total: 1,
		Items: []*privatev1.Secret{privatev1.Secret_builder{
			Id:       s.secretID,
			Metadata: privatev1.Metadata_builder{Name: "key", Tenant: "tenant1", Project: "system"}.Build(),
		}.Build()},
	}.Build(), nil
}

func (s *stubSSHKeyClient) Get(_ context.Context, in *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	s.getIDs = append(s.getIDs, in.GetId())
	if err := s.getErr; err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if s.err != nil {
		return nil, status.Error(codes.NotFound, s.err.Error())
	}
	if s.getResponse != nil {
		return s.getResponse, nil
	}
	return privatev1.SecretsGetResponse_builder{
		Object: privatev1.Secret_builder{
			Id:       in.GetId(),
			Metadata: privatev1.Metadata_builder{Name: "key", Tenant: "tenant1", Project: "system"}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"public_key": []byte(s.key)},
		}.Build(),
	}.Build(), nil
}
