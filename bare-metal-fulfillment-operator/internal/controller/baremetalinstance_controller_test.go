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
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
	opv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

// mockInventoryClient implements inventory.Client for testing
type mockInventoryClient struct {
	findFreeHostFunc             func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error)
	assignHostFunc               func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error)
	unassignHostFunc             func(ctx context.Context, inventoryHostID, bareMetalInstanceID string, labels []string) error
	getHostNICsFunc              func(ctx context.Context, inventoryHostID string) ([]inventory.HostNIC, error)
	getHostNICsCalled            int
	getHostLogicalPortMACsFunc   func(ctx context.Context, inventoryHostID string) (map[string]string, error)
	getHostLogicalPortMACsCalled int
}

func (m *mockInventoryClient) FindFreeHost(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
	if m.findFreeHostFunc != nil {
		return m.findFreeHostFunc(ctx, matchExpressions)
	}
	return nil, nil
}

func (m *mockInventoryClient) AssignHost(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
	if m.assignHostFunc != nil {
		return m.assignHostFunc(ctx, inventoryHostID, bareMetalInstanceID, labels)
	}
	return nil, nil
}

func (m *mockInventoryClient) UnassignHost(ctx context.Context, inventoryHostID, bareMetalInstanceID string, labels []string) error {
	if m.unassignHostFunc != nil {
		return m.unassignHostFunc(ctx, inventoryHostID, bareMetalInstanceID, labels)
	}
	return nil
}

func (m *mockInventoryClient) GetHostNICs(ctx context.Context, inventoryHostID string) ([]inventory.HostNIC, error) {
	m.getHostNICsCalled++
	if m.getHostNICsFunc != nil {
		return m.getHostNICsFunc(ctx, inventoryHostID)
	}
	return []inventory.HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}, nil
}

func (m *mockInventoryClient) GetHostLogicalPortMACs(ctx context.Context, inventoryHostID string) (map[string]string, error) {
	m.getHostLogicalPortMACsCalled++
	if m.getHostLogicalPortMACsFunc != nil {
		return m.getHostLogicalPortMACsFunc(ctx, inventoryHostID)
	}
	return map[string]string{}, nil
}

func boolPtr(b bool) *bool { return &b }

// mockManagementClient implements management.Client for testing
type mockManagementClient struct {
	getPowerStateFunc     func(ctx context.Context, hostID string) (*management.PowerStatus, error)
	setPowerStateFunc     func(ctx context.Context, hostID string, target management.PowerState) error
	triggerRestartFunc    func(ctx context.Context, hostID string) error
	isRestartCompleteFunc func(ctx context.Context, hostID string) (bool, error)
	capabilities          management.ProviderCapabilities
	capabilitiesCalls     int
}

func (m *mockManagementClient) GetPowerState(ctx context.Context, hostID string) (*management.PowerStatus, error) {
	if m.getPowerStateFunc != nil {
		return m.getPowerStateFunc(ctx, hostID)
	}
	return &management.PowerStatus{State: management.PowerOff}, nil
}

func (m *mockManagementClient) SetPowerState(ctx context.Context, hostID string, target management.PowerState) error {
	if m.setPowerStateFunc != nil {
		return m.setPowerStateFunc(ctx, hostID, target)
	}
	return nil
}

func (m *mockManagementClient) TriggerRestart(ctx context.Context, hostID string) error {
	if m.triggerRestartFunc != nil {
		return m.triggerRestartFunc(ctx, hostID)
	}
	return nil
}

func (m *mockManagementClient) IsRestartComplete(ctx context.Context, hostID string) (bool, error) {
	if m.isRestartCompleteFunc != nil {
		return m.isRestartCompleteFunc(ctx, hostID)
	}
	return true, nil
}

func (m *mockManagementClient) Capabilities() management.ProviderCapabilities {
	m.capabilitiesCalls++
	return m.capabilities
}

// mockProvisioningProvider implements provisioning.ProvisioningProvider for testing
type mockProvisioningProvider struct {
	triggerProvisionFunc     func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error)
	getProvisionStatusFunc   func(ctx context.Context, resource client.Object, jobID string) (provisioning.ProvisionStatus, error)
	triggerDeprovisionFunc   func(ctx context.Context, resource client.Object, provisionJobs []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error)
	getDeprovisionStatusFunc func(ctx context.Context, resource client.Object, jobID string) (provisioning.ProvisionStatus, error)
	nameFunc                 func() string
}

type oneShotGetErrorReader struct {
	client.Reader
	key           client.ObjectKey
	err           error
	returnedError bool
}

// staleBMIReadClient serves one old BMI snapshot while all writes go to envtest.
type staleBMIReadClient struct {
	client.Client
	snapshot *v1alpha1.BareMetalInstance
}

// gvkRestoringClient mimics the informer cache reader, which restores TypeMeta
// on Get; direct API reads leave it empty.
type gvkRestoringClient struct {
	client.Client
}

func (c *gvkRestoringClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if bmi, ok := obj.(*v1alpha1.BareMetalInstance); ok {
		bmi.TypeMeta = metav1.TypeMeta{Kind: "BareMetalInstance", APIVersion: v1alpha1.GroupVersion.String()}
	}
	return nil
}

func (c *staleBMIReadClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if bmi, ok := obj.(*v1alpha1.BareMetalInstance); ok && c.snapshot != nil && key == client.ObjectKeyFromObject(c.snapshot) {
		c.snapshot.DeepCopyInto(bmi)
		c.snapshot = nil
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (r *oneShotGetErrorReader) Get(
	ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
) error {
	if !r.returnedError && key == r.key {
		r.returnedError = true
		return r.err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (m *mockProvisioningProvider) TriggerProvision(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
	if m.triggerProvisionFunc != nil {
		return m.triggerProvisionFunc(ctx, resource)
	}
	return &provisioning.ProvisionResult{
		JobID:        "test-job-id",
		InitialState: opv1alpha1.JobStatePending,
		Message:      "Provision triggered",
	}, nil
}

func (m *mockProvisioningProvider) GetProvisionStatus(ctx context.Context, resource client.Object, jobID string) (provisioning.ProvisionStatus, error) {
	if m.getProvisionStatusFunc != nil {
		return m.getProvisionStatusFunc(ctx, resource, jobID)
	}
	return provisioning.ProvisionStatus{
		JobID:   jobID,
		State:   opv1alpha1.JobStateSucceeded,
		Message: "Provision completed",
	}, nil
}

func (m *mockProvisioningProvider) TriggerDeprovision(ctx context.Context, resource client.Object, provisionJobs []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
	if m.triggerDeprovisionFunc != nil {
		return m.triggerDeprovisionFunc(ctx, resource, provisionJobs)
	}
	return &provisioning.DeprovisionResult{
		Action:                 provisioning.DeprovisionTriggered,
		JobID:                  "test-deprovision-job-id",
		BlockDeletionOnFailure: false,
	}, nil
}

func (m *mockProvisioningProvider) GetDeprovisionStatus(ctx context.Context, resource client.Object, jobID string) (provisioning.ProvisionStatus, error) {
	if m.getDeprovisionStatusFunc != nil {
		return m.getDeprovisionStatusFunc(ctx, resource, jobID)
	}
	return provisioning.ProvisionStatus{
		JobID:   jobID,
		State:   opv1alpha1.JobStateSucceeded,
		Message: "Deprovision completed",
	}, nil
}

func (m *mockProvisioningProvider) Name() string {
	if m.nameFunc != nil {
		return m.nameFunc()
	}
	return "mock-provider"
}

var _ = Describe("BareMetalInstance Controller", func() {
	var (
		ctx               context.Context
		reconciler        *BareMetalInstanceReconciler
		mockK8sClient     *mockClient
		mockInvClient     *mockInventoryClient
		mockMgmtClient    *mockManagementClient
		mockProvProvider  *mockProvisioningProvider
		bareMetalInstance *v1alpha1.BareMetalInstance

		namespace string
		hostType  string
		hostClass string
	)

	BeforeEach(func() {
		ctx = context.Background()
		mockK8sClient = &mockClient{Client: k8sClient}
		mockInvClient = &mockInventoryClient{}
		mockMgmtClient = &mockManagementClient{}
		mockProvProvider = nil

		namespace = "default"
		hostType = "fc430"
		hostClass = "external-mgmt"

		reconciler = NewBareMetalInstanceReconciler(
			mockK8sClient,
			k8sClient.Scheme(),
			mockInvClient,
			mockMgmtClient,
			mockProvProvider,
			false,
			0,
			0,
			0,
			0,
			0,
		)
	})

	Describe("NewBareMetalInstanceReconciler", func() {
		Context("when interval duration parameters are zero or negative", func() {
			BeforeEach(func() {
				reconciler = NewBareMetalInstanceReconciler(
					mockK8sClient,
					k8sClient.Scheme(),
					mockInvClient,
					mockMgmtClient,
					mockProvProvider,
					false,
					-1*time.Second,
					0,
					-5*time.Second,
					0,
					-1*time.Second,
				)
			})

			It("should set them to the default values", func() {
				Expect(reconciler.NoFreeHostsPollIntervalDuration).To(Equal(DefaultNoFreeHostsPollIntervalDuration))
				Expect(reconciler.TryLockFailPollIntervalDuration).To(Equal(DefaultTryLockFailPollIntervalDuration))
				Expect(reconciler.ManagementRecheckIntervalDuration).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(reconciler.ProvisionPollIntervalDuration).To(Equal(DefaultProvisionPollIntervalDuration))
				Expect(reconciler.HostAvailabilityPollIntervalDuration).To(Equal(DefaultHostAvailabilityPollIntervalDuration))
			})
		})

		Context("when interval duration parameters are positive", func() {
			It("should use the provided values", func() {
				customReconciler := NewBareMetalInstanceReconciler(
					mockK8sClient,
					k8sClient.Scheme(),
					mockInvClient,
					mockMgmtClient,
					mockProvProvider,
					false,
					45*time.Second,
					2*time.Second,
					15*time.Second,
					60*time.Second,
					90*time.Second,
				)

				Expect(customReconciler.NoFreeHostsPollIntervalDuration).To(Equal(45 * time.Second))
				Expect(customReconciler.TryLockFailPollIntervalDuration).To(Equal(2 * time.Second))
				Expect(customReconciler.ManagementRecheckIntervalDuration).To(Equal(15 * time.Second))
				Expect(customReconciler.ProvisionPollIntervalDuration).To(Equal(60 * time.Second))
				Expect(customReconciler.HostAvailabilityPollIntervalDuration).To(Equal(90 * time.Second))
			})
		})
	})

	Describe("updateStatusWithRetry", func() {
		It("does not publish Ready when a provision update races with deletion", func() {
			instance := &v1alpha1.BareMetalInstance{
				Name:       "late-provision-delete-race",
				Namespace:  namespace,
				Finalizers: []string{"test/hold-deletion"},
				Spec: v1alpha1.BareMetalInstanceSpec{
					Selector:   v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
			DeferCleanup(func(cleanupCtx context.Context) {
				latest := &v1alpha1.BareMetalInstance{}
				if err := k8sClient.Get(cleanupCtx, client.ObjectKeyFromObject(instance), latest); err == nil {
					latest.Finalizers = nil
					Expect(k8sClient.Update(cleanupCtx, latest)).To(Succeed())
				}
			})

			Expect(k8sClient.Delete(ctx, instance)).To(Succeed())
			latest := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), latest)).To(Succeed())
			Expect(latest.DeletionTimestamp.IsZero()).To(BeFalse())

			// A reconcile that started before Delete can finish provisioning later.
			// Preserve the provider job history for cleanup, but suppress its stale Ready phase.
			instance.Status = v1alpha1.BareMetalInstanceStatus{
				Phase: v1alpha1.BareMetalInstancePhaseReady,
				ProvisioningJobs: []opv1alpha1.JobStatus{{
					JobID: "provision-in-flight", Type: opv1alpha1.JobTypeProvision,
					State: opv1alpha1.JobStateSucceeded, Timestamp: metav1.Now(),
				}},
			}
			reconciler.Client = k8sClient
			Expect(reconciler.updateStatusWithRetry(ctx, instance, nil)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), latest)).To(Succeed())
			Expect(latest.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseDeleting))
			Expect(latest.Status.ProvisioningJobs).To(HaveLen(1))
			Expect(latest.Status.ProvisioningJobs[0].JobID).To(Equal("provision-in-flight"))
		})

		It("preserves newer job results when a same-UID status write conflicts", func() {
			instance := &v1alpha1.BareMetalInstance{
				GenerateName: "deprovision-status-conflict-", Namespace: namespace,
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "test-host",
					Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
					TemplateID:     "test_template",
				},
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
			DeferCleanup(k8sClient.Delete, instance)
			key := client.ObjectKeyFromObject(instance)
			job := opv1alpha1.JobStatus{
				JobID: "in-progress", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStatePending,
				Timestamp: metav1.NewTime(time.Now().UTC().Truncate(time.Second)),
			}
			instance.Status.ProvisioningJobs = []opv1alpha1.JobStatus{job}
			Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
			job = instance.Status.ProvisioningJobs[0]
			previousJobs := instance.Status.DeepCopy().ProvisioningJobs
			fresh := instance.DeepCopy()
			fresh.Status.ProvisioningJobs[0].State = opv1alpha1.JobStateSucceeded
			newJob := job
			newJob.JobID = "already-recorded"
			fresh.Status.ProvisioningJobs = append(fresh.Status.ProvisioningJobs, newJob)
			instance.Status.ProvisioningJobs[0].State = opv1alpha1.JobStateRunning
			localJob := job
			localJob.JobID = "locally-recorded"
			instance.Status.ProvisioningJobs = append(instance.Status.ProvisioningJobs, localJob)

			var writes int
			reconciler.APIReader = k8sClient
			mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				writes++
				if writes == 1 {
					Expect(k8sClient.Status().Update(ctx, fresh)).To(Succeed())
				}
				err := k8sClient.Status().Update(ctx, obj, opts...)
				if writes == 1 {
					Expect(apierrors.IsConflict(err)).To(BeTrue())
				}
				return err
			}
			Expect(reconciler.updateStatusWithRetry(ctx, instance, previousJobs)).To(Succeed())
			Expect(writes).To(Equal(2))
			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
			Expect(persisted.Status.ProvisioningJobs).To(Equal(append(fresh.Status.ProvisioningJobs, localJob)))
		})
	})

	It("ignores stale deletion work and status for a replaced BareMetalInstance UID", func() {
		deletingAt := metav1.Now()
		replacement := &v1alpha1.BareMetalInstance{
			Name: "replaced-deleting-bmi", Namespace: namespace, UID: "replacement-uid",
			DeletionTimestamp: &deletingAt,
			Finalizers:        []string{BareMetalInstanceManagementFinalizer},
			Spec:              v1alpha1.BareMetalInstanceSpec{ExternalHostID: "test-host", TemplateID: "test_template"},
		}
		old := replacement.DeepCopy()
		old.UID = "original-uid"
		old.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
		apiClient := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).
			WithStatusSubresource(replacement).WithObjects(replacement).Build()
		reconciler.Client = &staleBMIReadClient{Client: apiClient, snapshot: old}
		reconciler.APIReader = apiClient
		launches := 0
		reconciler.ProvisioningProvider = &mockProvisioningProvider{
			triggerDeprovisionFunc: func(context.Context, client.Object, []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
				launches++
				return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionSkipped}, nil
			},
		}

		key := client.ObjectKeyFromObject(replacement)
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(launches).To(BeZero())
		Expect(reconciler.updateStatusWithRetry(ctx, old, nil)).To(Succeed())
		persisted := &v1alpha1.BareMetalInstance{}
		Expect(apiClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.UID).To(Equal(replacement.UID))
		Expect(persisted.Status).To(Equal(replacement.Status))
	})

	DescribeTable("deprovisioning with a stale informer read",
		func(name string, retryFailedJob bool) {
			bmi := &v1alpha1.BareMetalInstance{
				Name: name, Namespace: namespace,
				Finalizers: []string{BareMetalInstanceManagementFinalizer, BareMetalInstanceInventoryFinalizer},
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "test-host",
					Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
					TemplateID:     "test_template",
				},
			}
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			key := client.ObjectKeyFromObject(bmi)
			DeferCleanup(func(cleanupCtx context.Context) {
				remaining := &v1alpha1.BareMetalInstance{}
				if err := k8sClient.Get(cleanupCtx, key, remaining); !apierrors.IsNotFound(err) {
					Expect(err).NotTo(HaveOccurred())
					remaining.Finalizers = nil
					Expect(k8sClient.Update(cleanupCtx, remaining)).To(Succeed())
					Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, remaining))).To(Succeed())
				}
			})
			history := []opv1alpha1.JobStatus{{
				JobID: "provision", Type: opv1alpha1.JobTypeProvision, State: opv1alpha1.JobStateSucceeded,
				Timestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour).Truncate(time.Second)),
			}}
			if retryFailedJob {
				history = append(history, opv1alpha1.JobStatus{
					JobID: "failed-attempt", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStateFailed,
					Timestamp: metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second)), BlockDeletionOnFailure: true,
				})
			}
			bmi.Status.ProvisioningJobs = history
			Expect(k8sClient.Status().Update(ctx, bmi)).To(Succeed())
			Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
			readBMI := func() *v1alpha1.BareMetalInstance {
				latest := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, key, latest)).To(Succeed())
				return latest
			}
			beforeLaunch := readBMI()
			Expect(beforeLaunch.DeletionTimestamp.IsZero()).To(BeFalse())
			Expect(beforeLaunch.Status.ProvisioningJobs).To(Equal(history))

			cachedClient := &staleBMIReadClient{Client: k8sClient}
			reconciler.Client = cachedClient
			reconciler.APIReader = k8sClient
			launches := 0
			var polledJobs []string
			state := opv1alpha1.JobStateRunning
			reconciler.ProvisioningProvider = &mockProvisioningProvider{
				triggerDeprovisionFunc: func(context.Context, client.Object, []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					launches++
					return &provisioning.DeprovisionResult{
						Action: provisioning.DeprovisionTriggered, JobID: fmt.Sprintf("deprovision-%d", launches), BlockDeletionOnFailure: true,
					}, nil
				},
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					polledJobs = append(polledJobs, jobID)
					return provisioning.ProvisionStatus{State: state}, nil
				},
			}
			inventoryAttempts := 0
			inventoryErr := errors.New("inventory temporarily unavailable")
			mockInvClient.unassignHostFunc = func(_ context.Context, hostID, ownerID string, _ []string) error {
				Expect(hostID).To(Equal(bmi.Spec.ExternalHostID))
				Expect(ownerID).To(Equal(string(bmi.UID)))
				inventoryAttempts++
				if inventoryAttempts == 1 {
					return inventoryErr
				}
				return nil
			}

			req := ctrl.Request{NamespacedName: key}
			result, err := reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(reconciler.ProvisionPollIntervalDuration))
			Expect(launches).To(Equal(1))
			Expect(polledJobs).To(BeEmpty())
			persisted := readBMI()
			Expect(persisted.ResourceVersion).NotTo(Equal(beforeLaunch.ResourceVersion))
			jobs := persisted.Status.ProvisioningJobs
			Expect(jobs).To(HaveLen(len(history) + 1))
			Expect(jobs[:len(history)]).To(Equal(history))
			Expect(jobs[len(history)].JobID).To(Equal("deprovision-1"))
			Expect(jobs[len(history)].State).To(Equal(opv1alpha1.JobStatePending))

			cachedClient.snapshot = beforeLaunch
			result, err = reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(cachedClient.snapshot).To(BeNil())
			Expect(launches).To(Equal(1), "a persisted deprovision attempt must not be launched again after a stale cache read")
			Expect(polledJobs).To(Equal([]string{"deprovision-1"}))
			Expect(result.RequeueAfter).To(Equal(reconciler.ProvisionPollIntervalDuration))
			Expect(inventoryAttempts).To(BeZero())
			persisted = readBMI()
			Expect(persisted.Finalizers).To(ConsistOf(BareMetalInstanceManagementFinalizer, BareMetalInstanceInventoryFinalizer))
			jobs[len(history)].State = opv1alpha1.JobStateRunning
			jobs[len(history)].Message = ""
			Expect(persisted.Status.ProvisioningJobs).To(Equal(jobs))

			state = opv1alpha1.JobStateSucceeded
			_, err = reconciler.Reconcile(ctx, req)
			Expect(err).To(MatchError(inventoryErr))
			persisted = readBMI()
			Expect(persisted.Finalizers).To(ConsistOf(BareMetalInstanceInventoryFinalizer))
			jobs[len(history)].State = opv1alpha1.JobStateSucceeded
			Expect(persisted.Status.ProvisioningJobs).To(Equal(jobs))

			result, err = reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(launches).To(Equal(1))
			Expect(polledJobs).To(Equal([]string{"deprovision-1", "deprovision-1"}))
			Expect(inventoryAttempts).To(Equal(2))
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &v1alpha1.BareMetalInstance{}))).To(BeTrue())
		},
		Entry("polls the persisted initial attempt", "stale-deprovision-initial", false),
		Entry("polls the persisted retry and keeps the failed attempt", "stale-deprovision-retry", true),
	)

	DescribeTable("deletion with an earlier recorded deprovision job",
		func(newestState opv1alpha1.JobState, managementPending bool) {
			const hold = "test.example/hold"
			finalizers := []string{BareMetalInstanceInventoryFinalizer, hold}
			if managementPending {
				finalizers = append(finalizers, BareMetalInstanceManagementFinalizer)
			}
			bmi := &v1alpha1.BareMetalInstance{
				GenerateName: "recorded-deprovision-", Namespace: namespace, Finalizers: finalizers,
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "test-host",
					Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
					TemplateID:     "test_template",
				},
			}
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			key := client.ObjectKeyFromObject(bmi)
			DeferCleanup(func(cleanupCtx context.Context) {
				remaining := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(cleanupCtx, key, remaining)).To(Succeed())
				remaining.Finalizers = nil
				Expect(k8sClient.Update(cleanupCtx, remaining)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, remaining))).To(Succeed())
			})
			bmi.Status.ProvisioningJobs = []opv1alpha1.JobStatus{
				{JobID: "earlier", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStateRunning,
					Timestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)), BlockDeletionOnFailure: true},
				{JobID: "newest", Type: opv1alpha1.JobTypeDeprovision, State: newestState,
					Timestamp: metav1.NewTime(time.Now().Add(-time.Hour)), BlockDeletionOnFailure: true},
			}
			Expect(k8sClient.Status().Update(ctx, bmi)).To(Succeed())
			Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
			reconciler.APIReader = k8sClient
			state := opv1alpha1.JobStateRunning
			var polls []string
			launches, releases := 0, 0
			reconciler.ProvisioningProvider = &mockProvisioningProvider{
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					polls = append(polls, jobID)
					return provisioning.ProvisionStatus{State: state}, nil
				},
				triggerDeprovisionFunc: func(context.Context, client.Object, []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					launches++
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "retry"}, nil
				},
			}
			mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
				releases++
				return nil
			}

			req := ctrl.Request{NamespacedName: key}
			result, err := reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(launches).To(BeZero(), "retry must wait for the earlier recorded job")
			Expect(releases).To(BeZero(), "inventory release must wait for the earlier recorded job")
			Expect(polls).To(Equal([]string{"earlier"}))
			Expect(result.RequeueAfter).To(Equal(reconciler.ProvisionPollIntervalDuration))
			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
			Expect(persisted.Finalizers).To(ConsistOf(finalizers))

			state = opv1alpha1.JobStateFailed
			_, err = reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
			Expect(polls).To(Equal([]string{"earlier", "earlier"}))
			jobs := persisted.Status.ProvisioningJobs
			Expect(jobs[0].JobID).To(Equal("earlier"))
			Expect(jobs[0].State).To(Equal(opv1alpha1.JobStateFailed))
			Expect(jobs[1].JobID).To(Equal("newest"))
			Expect(jobs[1].State).To(Equal(newestState))
			if newestState == opv1alpha1.JobStateFailed {
				Expect(launches).To(Equal(1))
				Expect(releases).To(BeZero())
				Expect(jobs).To(HaveLen(3))
				Expect(jobs[2].JobID).To(Equal("retry"))
				Expect(persisted.Finalizers).To(ConsistOf(finalizers))
			} else {
				Expect(launches).To(BeZero())
				Expect(releases).To(Equal(1))
				Expect(persisted.Finalizers).To(ConsistOf(hold))
				cond := meta.FindStatusCondition(persisted.Status.Conditions, string(v1alpha1.HostConditionDeprovisionTemplateComplete))
				if managementPending {
					Expect(cond.Status).To(Equal(metav1.ConditionTrue))
				} else {
					// No lifecycle run replaces the gate's waiting condition.
					Expect(cond.Message).To(Equal("Recorded deprovision jobs finished"))
				}
			}
		},
		Entry("waits before management and inventory cleanup", opv1alpha1.JobStateSucceeded, true),
		Entry("waits before retrying the newest failure", opv1alpha1.JobStateFailed, true),
		Entry("waits when only the inventory finalizer remains", opv1alpha1.JobStateSucceeded, false),
	)

	It("records the newest deprovision job while waiting for an earlier one", func() {
		const hold = "test.example/hold"
		bmi := &v1alpha1.BareMetalInstance{
			GenerateName: "gate-polls-newest-",
			Namespace:    namespace,
			Finalizers:   []string{BareMetalInstanceInventoryFinalizer, BareMetalInstanceManagementFinalizer, hold},
			Spec: v1alpha1.BareMetalInstanceSpec{
				ExternalHostID: "test-host",
				Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
				TemplateID:     "test_template",
			},
		}
		Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
		key := client.ObjectKeyFromObject(bmi)
		DeferCleanup(func(cleanupCtx context.Context) {
			remaining := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(cleanupCtx, key, remaining)).To(Succeed())
			remaining.Finalizers = nil
			Expect(k8sClient.Update(cleanupCtx, remaining)).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, remaining))).To(Succeed())
		})
		bmi.Status.ProvisioningJobs = []opv1alpha1.JobStatus{
			{JobID: "earlier", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStateRunning,
				Timestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)), BlockDeletionOnFailure: true},
			{JobID: "newest", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStateRunning,
				Timestamp: metav1.NewTime(time.Now().Add(-time.Hour)), BlockDeletionOnFailure: true},
		}
		Expect(k8sClient.Status().Update(ctx, bmi)).To(Succeed())
		Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
		reconciler.APIReader = k8sClient
		var polls []string
		launches, releases := 0, 0
		newestPolled := false
		earlierRunning := true
		reconciler.ProvisioningProvider = &mockProvisioningProvider{
			getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
				polls = append(polls, jobID)
				switch jobID {
				case "earlier":
					if earlierRunning {
						return provisioning.ProvisionStatus{State: opv1alpha1.JobStateRunning}, nil
					}
					return provisioning.ProvisionStatus{State: opv1alpha1.JobStateFailed}, nil
				case "newest":
					// Succeeded on the first observation; a later poll would
					// only see a purged job with an unknown outcome.
					if !newestPolled {
						newestPolled = true
						return provisioning.ProvisionStatus{State: opv1alpha1.JobStateSucceeded}, nil
					}
					return provisioning.ProvisionStatus{State: opv1alpha1.JobStateUnknown, Message: "purged"}, nil
				}
				return provisioning.ProvisionStatus{}, nil
			},
			triggerDeprovisionFunc: func(context.Context, client.Object, []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
				launches++
				return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "retry"}, nil
			},
		}
		mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
			releases++
			return nil
		}

		req := ctrl.Request{NamespacedName: key}
		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		// The gate must observe the newest job too while it holds on the earlier one.
		Expect(polls).To(Equal([]string{"earlier", "newest"}))
		persisted := &v1alpha1.BareMetalInstance{}
		Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.Status.ProvisioningJobs[1].State).To(Equal(opv1alpha1.JobStateSucceeded))
		Expect(launches).To(BeZero())
		Expect(releases).To(BeZero())

		// The earlier job finishes: the recorded success lets the lifecycle
		// finish without polling the now-purged newest job again.
		earlierRunning = false
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(polls).To(Equal([]string{"earlier", "newest", "earlier"}))
		Expect(launches).To(BeZero())
		Expect(releases).To(Equal(1))
		Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.Finalizers).To(ConsistOf(hold))
	})

	It("preserves a confirmed teardown completion when inventory release retries", func() {
		const hold = "test.example/hold"
		bmi := &v1alpha1.BareMetalInstance{
			GenerateName: "teardown-done-unassign-retry-",
			Namespace:    namespace,
			Finalizers:   []string{BareMetalInstanceInventoryFinalizer, BareMetalInstanceManagementFinalizer, hold},
			Spec: v1alpha1.BareMetalInstanceSpec{
				ExternalHostID: "test-host",
				Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
				TemplateID:     "test_template",
			},
		}
		Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
		key := client.ObjectKeyFromObject(bmi)
		DeferCleanup(func(cleanupCtx context.Context) {
			remaining := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(cleanupCtx, key, remaining)).To(Succeed())
			remaining.Finalizers = nil
			Expect(k8sClient.Update(cleanupCtx, remaining)).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, remaining))).To(Succeed())
		})
		bmi.Status.ProvisioningJobs = []opv1alpha1.JobStatus{
			{JobID: "newest", Type: opv1alpha1.JobTypeDeprovision, State: opv1alpha1.JobStateSucceeded,
				Timestamp: metav1.NewTime(time.Now().Add(-time.Hour)), BlockDeletionOnFailure: true},
		}
		Expect(k8sClient.Status().Update(ctx, bmi)).To(Succeed())
		Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
		reconciler.APIReader = k8sClient
		unassignAttempts := 0
		unassignErr := errors.New("inventory unavailable")
		mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
			unassignAttempts++
			if unassignAttempts == 1 {
				return unassignErr
			}
			return nil
		}

		req := ctrl.Request{NamespacedName: key}
		_, err := reconciler.Reconcile(ctx, req)
		// Teardown completed; the inventory release failed and is retried.
		Expect(err).To(MatchError(unassignErr))
		persisted := &v1alpha1.BareMetalInstance{}
		Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.IsStatusConditionTrue(v1alpha1.HostConditionDeprovisionTemplateComplete)).To(BeTrue())

		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(unassignAttempts).To(Equal(2))
		Expect(k8sClient.Get(ctx, key, persisted)).To(Succeed())
		cond := persisted.GetStatusCondition(v1alpha1.HostConditionDeprovisionTemplateComplete)
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Message).To(Equal("Deprovision job completed successfully"))
		Expect(persisted.Finalizers).To(ConsistOf(hold))
	})

	It("keeps the resource Kind when refreshing a deleting BareMetalInstance", func() {
		const hold = "test.example/hold"
		bmi := &v1alpha1.BareMetalInstance{
			GenerateName: "deletion-kind-",
			Namespace:    namespace,
			Finalizers:   []string{BareMetalInstanceInventoryFinalizer, BareMetalInstanceManagementFinalizer, hold},
			Spec: v1alpha1.BareMetalInstanceSpec{
				ExternalHostID: "test-host",
				Selector:       v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"type": hostType}},
				TemplateID:     "test_template",
			},
		}
		Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
		key := client.ObjectKeyFromObject(bmi)
		DeferCleanup(func(cleanupCtx context.Context) {
			remaining := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(cleanupCtx, key, remaining)).To(Succeed())
			remaining.Finalizers = nil
			Expect(k8sClient.Update(cleanupCtx, remaining)).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, remaining))).To(Succeed())
		})
		Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
		reconciler.Client = &gvkRestoringClient{Client: k8sClient}
		reconciler.APIReader = k8sClient
		var capturedKind string
		reconciler.ProvisioningProvider = &mockProvisioningProvider{
			triggerDeprovisionFunc: func(_ context.Context, resource client.Object, _ []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
				capturedKind = resource.GetObjectKind().GroupVersionKind().Kind
				return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "102"}, nil
			},
		}

		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		// The AAP provider derives the deprovision template name from the
		// Kind; the uncached deletion re-read must not lose it.
		Expect(capturedKind).To(Equal("BareMetalInstance"))
	})

	Describe("reconcileInventory", func() {
		BeforeEach(func() {
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "reconcileInventory-bareMetalInstance",
				Namespace: namespace,
				UID:       "test-uid-123",
				Finalizers: []string{
					BareMetalInstanceInventoryFinalizer,
				},
				Spec: v1alpha1.BareMetalInstanceSpec{
					Selector: v1alpha1.HostSelectorSpec{
						HostSelector: map[string]string{"type": hostType},
					},
				},
			}
		})

		Context("when the finalizer is missing", func() {
			BeforeEach(func() {
				Expect(controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeTrue())
			})

			It("should add the finalizer and requeue", func() {
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(controllerutil.ContainsFinalizer(hl, BareMetalInstanceInventoryFinalizer)).To(BeTrue())
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseAllocating))
			})
		})

		Context("when no free hosts are available", func() {
			BeforeEach(func() {
				mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
					return nil, nil
				}
			})

			It("should set phase to Failed and requeue after poll interval", func() {
				mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(DefaultNoFreeHostsPollIntervalDuration))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			})
		})

		Context("when a free host is found", func() {
			BeforeEach(func() {
				mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
					Expect(matchExpressions).To(Equal(map[string]string{"type": hostType}))
					return &inventory.Host{
						InventoryHostID: "host-abc-123",
						HostClass:       hostClass,
						ManagedBy:       shared.OsacDefaultManagedByValue,
						ProvisionState:  shared.OsacDefaultProvisionStateValue,
					}, nil
				}
			})

			It("should update ExternalHostID and requeue", func() {
				updateCalled := false
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					updateCalled = true
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(hl.Spec.ExternalHostID).To(Equal("host-abc-123"))
					return nil
				}
				mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(updateCalled).To(BeTrue())
			})

			It("selects by the type selector, then reads the selected port MAC after assignment", func() {
				reconciler.NetworkingEnabled = true
				bareMetalInstance.Spec.NetworkAttachments = []v1alpha1.BareMetalNetworkAttachment{{
					SubnetRef: "subnet-1", Interface: "data-0", Primary: true,
				}}
				mockInvClient.findFreeHostFunc = func(_ context.Context, selector map[string]string) (*inventory.Host, error) {
					Expect(selector).To(Equal(map[string]string{"type": hostType}))
					return &inventory.Host{InventoryHostID: "host-from-selector", Name: "host-a"}, nil
				}
				mockInvClient.getHostLogicalPortMACsFunc = func(_ context.Context, hostID string) (map[string]string, error) {
					Expect(hostID).To(Equal("host-from-selector"))
					return map[string]string{"data-0": "AA-BB-CC-DD-EE-FF"}, nil
				}
				mockInvClient.assignHostFunc = func(_ context.Context, hostID, _ string, _ map[string]string) (*inventory.Host, error) {
					return &inventory.Host{InventoryHostID: hostID, Name: "host-a", HostClass: hostClass, Available: true}, nil
				}
				mockK8sClient.updateFunc = func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error { return nil }

				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockInvClient.getHostLogicalPortMACsCalled).To(BeZero(), "candidate selection does not inspect MACs")

				_, err = reconciler.reconcileInventory(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockInvClient.getHostLogicalPortMACsCalled).To(Equal(1), "the selected host MAC is read after assignment")
				Expect(networkAttachmentStatusFor(bareMetalInstance, "subnet-1").MACAddress).To(Equal("aa:bb:cc:dd:ee:ff"))
			})
		})

		Context("when selector overrides default managedBy and provisionState", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.Selector = v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{
						"managedBy":      "agent",
						"provisionState": "active",
					},
				}
				mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
					Expect(matchExpressions["managedBy"]).To(Equal("agent"))
					Expect(matchExpressions["provisionState"]).To(Equal("active"))
					return nil, nil
				}
			})

			It("should forward the user-specified selector values to FindFreeHost", func() {
				mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					return nil
				}
				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when selector contains empty string values", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.Selector = v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{
						"managedBy":      "",
						"provisionState": "",
					},
				}
				mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
					Expect(matchExpressions).To(Equal(map[string]string{
						"managedBy":      "",
						"provisionState": "",
					}))
					return nil, nil
				}
			})

			It("should forward empty selector values unchanged (backend applies defaults)", func() {
				mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					return nil
				}
				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when assigning an ExternalHostID", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.ExternalHostID = "host-xyz-456"
				mockInvClient.assignHostFunc = func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
					Expect(inventoryHostID).To(Equal("host-xyz-456"))
					Expect(bareMetalInstanceID).To(Equal("test-uid-123"))
					return &inventory.Host{
						InventoryHostID: inventoryHostID,
						HostClass:       hostClass,
						Available:       true,
					}, nil
				}
			})

			It("should assign the host and update HostClass", func() {
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(hl.Spec.HostClass).To(Equal(hostClass))
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})

			It("marks the BMI failed when the provider rejects the claim labels", func() {
				mockInvClient.assignHostFunc = func(context.Context, string, string, map[string]string) (*inventory.Host, error) {
					return nil, fmt.Errorf("%w: up to 10 key/value pairs can be specified in labels", inventory.ErrInvalidInventoryLabels)
				}

				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionAllocated)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonInvalidInventoryLabels))
			})

			It("marks the BMI failed when claim labels are invalid", func() {
				mockInvClient.assignHostFunc = func(context.Context, string, string, map[string]string) (*inventory.Host, error) {
					return nil, fmt.Errorf("%w: inventory label \"bmi-uid\" is reserved", inventory.ErrInvalidSelector)
				}

				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionAllocated)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonInvalidSelector))
			})

			It("records the selected interface MAC after assignment without filtering candidates", func() {
				reconciler.NetworkingEnabled = true
				bareMetalInstance.Spec.NetworkAttachments = []v1alpha1.BareMetalNetworkAttachment{{
					SubnetRef: "subnet-1", Interface: "data-0", Primary: true,
				}}
				mockInvClient.getHostLogicalPortMACsFunc = func(_ context.Context, hostID string) (map[string]string, error) {
					Expect(hostID).To(Equal("host-xyz-456"))
					return map[string]string{"data-0": "AA-BB-CC-DD-EE-FF", "data-1": "00:11:22:33:44:55"}, nil
				}
				mockInvClient.assignHostFunc = func(_ context.Context, _, _ string, _ map[string]string) (*inventory.Host, error) {
					return &inventory.Host{InventoryHostID: "host-xyz-456", Name: "host-a", HostClass: hostClass, Available: true}, nil
				}
				mockK8sClient.updateFunc = func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
					updated := obj.(*v1alpha1.BareMetalInstance)
					Expect(updated.Spec.HostClass).To(Equal(hostClass))
					Expect(updated.Spec.ExternalHostName).To(Equal("host-a"))
					return nil
				}

				_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(bareMetalInstance.Spec.ExternalHostName).To(Equal("host-a"))
				Expect(bareMetalInstance.Status.NetworkAttachmentStatuses).To(ConsistOf(v1alpha1.BareMetalNetworkAttachmentStatus{
					SubnetRef: "subnet-1", Interface: "data-0", MACAddress: "aa:bb:cc:dd:ee:ff", Primary: true,
				}))
			})

			It("keeps the host assigned after a terminal selected-port MAC failure", func() {
				reconciler.NetworkingEnabled = true
				bareMetalInstance.Spec.NetworkAttachments = []v1alpha1.BareMetalNetworkAttachment{{
					SubnetRef: "subnet-1", Interface: "data-0", Primary: true,
				}}
				bareMetalInstance.Spec.ExternalHostID = "host-xyz-456"
				bareMetalInstance.Spec.TemplateID = shared.OsacNoopTemplate
				bareMetalInstance.Name = ""
				bareMetalInstance.GenerateName = "selected-mac-failure-"
				bareMetalInstance.UID = ""
				Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
				DeferCleanup(func(cleanupCtx context.Context) {
					latest := &v1alpha1.BareMetalInstance{}
					if err := k8sClient.Get(cleanupCtx, client.ObjectKeyFromObject(bareMetalInstance), latest); err == nil {
						latest.Finalizers = nil
						Expect(k8sClient.Update(cleanupCtx, latest)).To(Succeed())
						Expect(k8sClient.Delete(cleanupCtx, latest)).To(Succeed())
					} else {
						Expect(apierrors.IsNotFound(err)).To(BeTrue())
					}
				})
				mockInvClient.getHostLogicalPortMACsFunc = func(_ context.Context, _ string) (map[string]string, error) {
					return map[string]string{"data-0": "not-a-mac"}, nil
				}
				unassignCalls := 0
				mockInvClient.unassignHostFunc = func(_ context.Context, _, _ string, _ []string) error {
					unassignCalls++
					return nil
				}
				assignCalls := 0
				mockInvClient.assignHostFunc = func(_ context.Context, _, _ string, _ map[string]string) (*inventory.Host, error) {
					assignCalls++
					return &inventory.Host{InventoryHostID: "host-xyz-456", Name: "host-a", HostClass: hostClass, Available: true}, nil
				}
				managementCalls := 0
				mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
					managementCalls++
					return &management.PowerStatus{State: management.PowerOff}, nil
				}
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					managementCalls++
					return nil
				}
				mockMgmtClient.triggerRestartFunc = func(_ context.Context, _ string) error {
					managementCalls++
					return nil
				}
				mockMgmtClient.isRestartCompleteFunc = func(_ context.Context, _ string) (bool, error) {
					managementCalls++
					return true, nil
				}
				recorder := events.NewFakeRecorder(1)
				reconciler.EventRecorder = recorder

				request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bareMetalInstance)}
				result, err := reconciler.Reconcile(ctx, request)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}), "a terminal MAC error must not retry")
				Expect(bareMetalInstance.Spec.ExternalHostID).To(Equal("host-xyz-456"))
				Expect(<-recorder.Events).To(ContainSubstring("Warning SelectedPortMACUnavailable"))

				persisted := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bareMetalInstance), persisted)).To(Succeed())
				Expect(persisted.Spec.ExternalHostID).To(Equal("host-xyz-456"))
				Expect(persisted.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
				cond := persisted.GetStatusCondition(v1alpha1.HostConditionAllocated)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Reason).To(Equal("SelectedPortMACUnavailable"))

				result, err = reconciler.Reconcile(ctx, request)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}), "the terminal failure must not schedule a retry")
				Expect(assignCalls).To(Equal(1), "do not retry host assignment")
				Expect(unassignCalls).To(BeZero())
				Expect(mockInvClient.getHostLogicalPortMACsCalled).To(Equal(1))
				Expect(bareMetalInstance.Spec.ExternalHostID).To(Equal("host-xyz-456"))
				Expect(managementCalls).To(BeZero(), "no power management calls after terminal MAC failure")
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bareMetalInstance), persisted)).To(Succeed())
				Expect(persisted.Spec.ExternalHostID).To(Equal("host-xyz-456"))
				Expect(persisted.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			})

			It("should requeue without setting HostClass when the host is not ready", func() {
				mockInvClient.assignHostFunc = func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
					return &inventory.Host{
						InventoryHostID: inventoryHostID,
						HostClass:       hostClass,
						Available:       false,
					}, nil
				}
				// When the host is not ready the controller must requeue *before*
				// writing HostClass — so Update must never be called on this path.
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					Fail("Update must not be called while the host is not ready")
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(reconciler.HostAvailabilityPollIntervalDuration))
			})
		})

		Context("when the host is already assigned to another BareMetalInstance", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.ExternalHostID = "host-taken-789"
				mockInvClient.assignHostFunc = func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
					return nil, nil
				}
			})

			It("should unset ExternalHostID and requeue", func() {
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(hl.Spec.ExternalHostID).To(Equal(""))
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
			})
		})

		Context("when Selector.HostSelector has labels (label-based selection)", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.Selector = v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{
						"gpu": "nvidia-a100",
						"cpu": "intel-xeon",
					},
				}
			})

			Context("and a matching host is found", func() {
				BeforeEach(func() {
					mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
						// Verify labels are passed directly without additional fields
						Expect(matchExpressions).To(Equal(map[string]string{
							"gpu": "nvidia-a100",
							"cpu": "intel-xeon",
						}))
						return &inventory.Host{
							InventoryHostID: "host-abc-123",
							HostClass:       hostClass,
						}, nil
					}
					mockInvClient.assignHostFunc = func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
						return &inventory.Host{
							InventoryHostID: "host-abc-123",
							HostClass:       hostClass,
						}, nil
					}
				})

				It("should set HostConditionAllocated to True and persist ExternalHostID", func() {
					mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
						hl := obj.(*v1alpha1.BareMetalInstance)
						Expect(hl.Spec.ExternalHostID).To(Equal("host-abc-123"))

						// Verify HostConditionAllocated condition is set to True
						condition := hl.GetStatusCondition(v1alpha1.HostConditionAllocated)
						Expect(condition).NotTo(BeNil())
						Expect(condition.Status).To(Equal(metav1.ConditionTrue))
						return nil
					}

					result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
				})
			})

			Context("and no matching hosts are found", func() {
				BeforeEach(func() {
					mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
						// Verify labels are passed correctly
						Expect(matchExpressions).To(Equal(map[string]string{
							"gpu": "nvidia-a100",
							"cpu": "intel-xeon",
						}))
						return nil, nil
					}
				})

				It("should set HostConditionAllocated to False with reason NoMatchingHosts", func() {
					result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(DefaultNoFreeHostsPollIntervalDuration))

					// Verify HostConditionAllocated condition is set to False with correct reason
					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionAllocated)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionFalse))
					Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonNoMatchingHosts))
				})
			})
		})

		Context("when Selector.HostSelector is empty (validation failure)", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.Selector = v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{},
				}
			})

			It("should terminate as Failed without requeuing", func() {
				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				// An empty selector is an unrecoverable spec error, so the
				// reconcile terminates (Phase=Failed, no error, no requeue)
				// rather than returning an error that would only back off.
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))

				// Verify HostConditionAllocated condition is set to False
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionAllocated)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonInvalidSelector))
			})
		})

		Context("when resuming from persisted host ID", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.ExternalHostID = "existing-host-123"
				bareMetalInstance.Spec.Selector = v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{
						"gpu": "nvidia-a100",
					},
				}
				mockInvClient.assignHostFunc = func(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*inventory.Host, error) {
					Expect(inventoryHostID).To(Equal("existing-host-123"))
					return &inventory.Host{
						InventoryHostID: "existing-host-123",
						HostClass:       hostClass,
						Available:       true,
					}, nil
				}
			})

			It("should proceed to AssignHost without calling FindFreeHost", func() {
				var findFreeHostCalled bool
				mockInvClient.findFreeHostFunc = func(ctx context.Context, matchExpressions map[string]string) (*inventory.Host, error) {
					findFreeHostCalled = true
					return nil, nil
				}

				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					return nil
				}

				result, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(findFreeHostCalled).To(BeFalse())
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})
		})
	})

	Describe("reconcileManagement", func() {
		BeforeEach(func() {
			ctx = context.Background()
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "reconcile-management-bmi",
				Namespace: namespace,
				UID:       "test-uid-123",
				Finalizers: []string{
					BareMetalInstanceInventoryFinalizer,
					BareMetalInstanceManagementFinalizer,
				},
				Spec: v1alpha1.BareMetalInstanceSpec{
					Selector: v1alpha1.HostSelectorSpec{
						HostSelector: map[string]string{"type": hostType},
					},
					TemplateID: shared.OsacNoopTemplate,
				},
			}
			Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
			DeferCleanup(func(cleanupCtx context.Context) {
				controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)
				controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
				Expect(k8sClient.Update(cleanupCtx, bareMetalInstance)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(cleanupCtx, bareMetalInstance))).To(Succeed())
			})
		})

		Context("when the finalizer is missing", func() {
			BeforeEach(func() {
				Expect(controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeTrue())
			})

			It("should add the finalizer", func() {
				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(controllerutil.ContainsFinalizer(hl, BareMetalInstanceManagementFinalizer)).To(BeTrue())
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})
		})

		Context("when RunStrategy is unspecified", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyUnspecified
			})

			It("should skip reconcilePower", func() {
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOff}, nil
				}

				setPowerStateCalled := false
				mockMgmtClient.setPowerStateFunc = func(ctx context.Context, hostID string, target management.PowerState) error {
					setPowerStateCalled = true
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(setPowerStateCalled).To(BeFalse())

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyHalted))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerOff))
			})
		})

		Context("when RunStrategy is Halted", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
			})

			It("should update status", func() {
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOff}, nil
				}

				setPowerStateCalled := false
				mockMgmtClient.setPowerStateFunc = func(ctx context.Context, hostID string, target management.PowerState) error {
					setPowerStateCalled = true
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(setPowerStateCalled).To(BeFalse())

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyHalted))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerOff))
			})
		})

		Context("when power is not yet converged", func() {
			It("should requeue to be turned on", func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways

				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOff}, nil
				}

				setPowerStateCalled := false
				mockMgmtClient.setPowerStateFunc = func(ctx context.Context, hostID string, target management.PowerState) error {
					setPowerStateCalled = true
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(setPowerStateCalled).To(BeTrue())
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})

			It("should requeue to be turned off", func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted

				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				setPowerStateCalled := false
				mockMgmtClient.setPowerStateFunc = func(ctx context.Context, hostID string, target management.PowerState) error {
					setPowerStateCalled = true
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(setPowerStateCalled).To(BeTrue())
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})
		})

		Context("when power state appears converged but was recently transitioning (OSAC-2467)", func() {
			It("should requeue to verify stale read after rapid stop/start", func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways

				// Simulate state from previous reconciliation: PowerSynced was False/Progressing
				// (set during the Halted reconciliation that initiated a power-off)
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionPowerSynced,
					metav1.ConditionFalse,
					v1alpha1.HostConditionReasonProgressing,
					"node power state is transitioning",
				)

				// Management backend returns stale state: reports PowerOn even though
				// a power-off was just initiated by a previous reconciliation
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				setPowerStateCalled := false
				mockMgmtClient.setPowerStateFunc = func(ctx context.Context, hostID string, target management.PowerState) error {
					setPowerStateCalled = true
					return nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				// Should NOT call SetPowerState (stale read says already on, matches Always)
				Expect(setPowerStateCalled).To(BeFalse())
				// Must requeue to verify the stale read
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})

			It("should reach Ready when PowerSynced was previously True", func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways

				// Simulate verified convergence from previous reconciliation
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionPowerSynced,
					metav1.ConditionTrue,
					v1alpha1.HostConditionReasonPowerOn,
					"",
				)

				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
			})
		})

		Context("when reconcilePower detects transitioning", func() {
			It("should requeue even if second power read appears converged", func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways

				callCount := 0
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					callCount++
					if callCount == 1 {
						// First read: transitioning (spec.Online=false, status.PoweredOn=true)
						return &management.PowerStatus{State: management.PowerOn, IsTransitioning: true}, nil
					}
					// Second read: Metal3 caught up fast, now shows converged
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})
		})

		Context("rapid stop/start lifecycle (OSAC-2467 regression)", func() {
			It("should not get stuck when runStrategy changes Always→Halted→Always", func() {
				// Step 1: Start in steady state — RunStrategy=Always, power on, PowerSynced=True
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionPowerSynced,
					metav1.ConditionTrue,
					v1alpha1.HostConditionReasonPowerOn,
					"",
				)

				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))

				// Step 2: User sets RunStrategy=Halted (stop). Power is still on.
				// reconcilePower should call SetPowerState(off) and signal requeue.
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
				setPowerTarget := management.PowerState("")
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
					setPowerTarget = target
					return nil
				}
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(setPowerTarget).To(Equal(management.PowerOff))
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))

				// After syncBareMetalInstanceStatus: spec=Halted, status=Always (power still on),
				// so PowerSynced=False/Progressing
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))

				// Step 3: Before power-off completes, user switches back to Always (start).
				// Management backend still reports PowerOn (stale — the power-off hasn't taken effect).
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
				mockMgmtClient.setPowerStateFunc = nil // Should NOT be called — stale read says already on

				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				// The stale-read guard detects PowerSynced was False and requeues to verify
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))

				// Step 4: On the verification requeue, management backend has settled.
				// PowerSynced is now True (set by syncBareMetalInstanceStatus in step 3
				// because spec=Always matches status=Always), so the guard passes.
				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
			})

			It("should recover when power-off completes before start is requested", func() {
				// Start with Halted in progress — power-off was initiated but hasn't completed
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionPowerSynced,
					metav1.ConditionFalse,
					v1alpha1.HostConditionReasonProgressing,
					"waiting for node power state to converge",
				)

				// Power-off completes: backend now reports PowerOff
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOff}, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				// Stale-read guard fires because PowerSynced was False
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))

				// Verification requeue: power is still off, matches Halted
				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))

				// User changes to Always: should power on and eventually reach Ready
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
				setPowerTarget := management.PowerState("")
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
					setPowerTarget = target
					return nil
				}

				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(setPowerTarget).To(Equal(management.PowerOn))
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))

				// Power on completes
				mockMgmtClient.getPowerStateFunc = func(ctx context.Context, hostID string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOn}, nil
				}

				// Stale-read guard fires (PowerSynced was False from the power-on transition)
				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(DefaultManagementRecheckIntervalDuration))

				// Verification requeue: reaches Ready
				result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
			})
		})

		Context("NIC metadata — error and recovery paths through reconcileManagement", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyUnspecified
				mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
					return &management.PowerStatus{State: management.PowerOff}, nil
				}
			})

			It("returns the backend error unchanged and keeps Phase=Progressing", func() {
				backendErr := errors.New("inventory backend unavailable")
				mockInvClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return nil, backendErr
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).To(MatchError(ContainSubstring("inventory backend unavailable")))
				Expect(errors.Is(err, backendErr)).To(BeTrue())
				Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeFalse())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})

			It("returns error and keeps Phase=Progressing when GetHostNICs returns no NICs", func() {
				mockInvClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return nil, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).To(MatchError(ContainSubstring("no NIC inventory")))
				Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeTrue())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
				Expect(bareMetalInstance.Status.Hardware).To(BeNil())
			})

			It("sets Phase=Ready and populates hardware when GetHostNICs succeeds", func() {
				mockInvClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return []inventory.HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}, nil
				}

				result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
				Expect(bareMetalInstance.Status.Hardware).NotTo(BeNil())
				Expect(bareMetalInstance.Status.Hardware.NICs).To(HaveLen(1))
				Expect(bareMetalInstance.Status.Hardware.NICs[0].MAC).To(Equal("aa:bb:cc:dd:ee:01"))
			})
		})
	})

	Describe("reconcileProvisioning", func() {
		BeforeEach(func() {
			ctx = context.Background()
			mockProvProvider = &mockProvisioningProvider{}
			reconciler.ProvisioningProvider = mockProvProvider
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "reconcileProvisioning-bareMetalInstance",
				Namespace: namespace,
				UID:       "test-uid-123",
				Finalizers: []string{
					BareMetalInstanceInventoryFinalizer,
					BareMetalInstanceManagementFinalizer,
				},
				Spec: v1alpha1.BareMetalInstanceSpec{
					Selector: v1alpha1.HostSelectorSpec{
						HostSelector: map[string]string{"type": hostType},
					},
					ExternalHostID: "host-123",
					HostClass:      hostClass,
					TemplateID:     "image-provision",
				},
			}
		})

		Context("when a successful provision job exists", func() {
			BeforeEach(func() {
				bareMetalInstance.Status.ProvisioningJobs = []opv1alpha1.JobStatus{
					{
						JobID:     "123",
						Type:      opv1alpha1.JobTypeProvision,
						State:     opv1alpha1.JobStateSucceeded,
						Message:   "successful",
						Timestamp: metav1.Now(),
					},
				}
			})

			It("should not re-trigger provisioning", func() {
				triggerCalled := false
				mockProvProvider.triggerProvisionFunc = func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					triggerCalled = true
					return nil, nil
				}

				result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(triggerCalled).To(BeFalse())
				Expect(bareMetalInstance.Status.ProvisioningJobs).To(HaveLen(1))
			})
		})

		It("keeps a failed provisioning attempt active while retrying", func() {
			const providerError = "AAP workflow failed: inventory service unavailable"
			mockProvProvider.getProvisionStatusFunc = func(
				_ context.Context, _ client.Object, jobID string,
			) (provisioning.ProvisionStatus, error) {
				return provisioning.ProvisionStatus{
					JobID:   jobID,
					State:   opv1alpha1.JobStateFailed,
					Message: providerError,
				}, nil
			}

			// Trigger the first attempt, then poll it to observe the provider failure.
			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeFalse())

			result, err = reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue(), "the failed attempt status update triggers the next reconcile")
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))

			condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonRetrying))
			Expect(condition.Message).To(Equal(
				"Provisioning retry scheduled after failed attempt: " + providerError))

			// The scheduled reconcile must enter the lifecycle's exponential backoff.
			result, err = reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
		})

		It("migrates a retained template failure to retrying during backoff", func() {
			const providerError = "legacy AAP workflow failure"

			// Trigger once to record a job with the current desired config version.
			result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeFalse())
			Expect(bareMetalInstance.Status.ProvisioningJobs).To(HaveLen(1))

			bareMetalInstance.Status.ProvisioningJobs[0].State = opv1alpha1.JobStateFailed
			bareMetalInstance.Status.ProvisioningJobs[0].Message = providerError
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionProvisionTemplateComplete,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonTemplateFailed,
				providerError,
			)

			result, err = reconciler.reconcileProvisioning(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonRetrying))
			Expect(condition.Message).To(Equal(
				"Provisioning retry scheduled after failed attempt: " + providerError))
		})
	})

	Describe("syncBareMetalInstanceStatus", func() {
		var log logr.Logger

		BeforeEach(func() {
			log = logr.Discard()
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "syncBareMetalInstanceStatus-bareMetalInstance",
				Namespace: namespace,
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "host-123",
					HostClass:      hostClass,
				},
			}
		})

		Context("when there is an error", func() {
			It("should set PowerSynced to False", func() {
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, nil, errors.New("ironic connection failed"), log)

				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonIronicAPIFailure))
				Expect(condition.Message).To(Equal("failed to sync power status"))
			})
		})

		Context("when node is on", func() {
			It("should set PowerSynced to True", func() {
				powerStatus := &management.PowerStatus{State: management.PowerOn}
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, powerStatus, nil, log)

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyAlways))

				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerOn))
			})
		})

		Context("when node is off", func() {
			It("should set PowerSynced to True", func() {
				powerStatus := &management.PowerStatus{State: management.PowerOff}
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, powerStatus, nil, log)

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyHalted))

				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerOff))
			})
		})

		Context("when power state does not match desired", func() {
			BeforeEach(func() {
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should set PowerSynced to False", func() {
				powerStatus := &management.PowerStatus{State: management.PowerOff}
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, powerStatus, nil, log)

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyHalted))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
			})
		})

		Context("when node is transitioning", func() {
			It("should set PowerSynced to False", func() {
				powerStatus := &management.PowerStatus{State: management.PowerOff, IsTransitioning: true}
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, powerStatus, nil, log)

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyHalted))
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
				Expect(condition.Message).To(Equal("node power state is transitioning"))
			})
		})

		Context("when powerStatus is nil and no error", func() {
			It("should not modify status", func() {
				reconciler.syncBareMetalInstanceStatus(bareMetalInstance, nil, nil, log)

				Expect(bareMetalInstance.Status.RunStrategy).To(Equal(v1alpha1.RunStrategyUnspecified))
				Expect(bareMetalInstance.Status.Conditions).To(BeEmpty())
			})
		})
	})

	Describe("reconcilePower", func() {
		var log logr.Logger
		var powerStatus *management.PowerStatus

		BeforeEach(func() {
			log = logr.Discard()
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "reconcile-power-bmi",
				Namespace: namespace,
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "host-123",
					TemplateID:     shared.OsacNoopTemplate,
					Selector: v1alpha1.HostSelectorSpec{
						HostSelector: map[string]string{"type": hostType},
					},
				},
			}
			Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
			DeferCleanup(func(cleanupCtx context.Context) {
				Expect(k8sClient.Delete(cleanupCtx, bareMetalInstance)).To(Succeed())
			})
		})

		Context("when its currently off and should be on", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should power on and signal requeue", func() {
				var calledTarget management.PowerState
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
					calledTarget = target
					return nil
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(calledTarget).To(Equal(management.PowerOn))
				Expect(needsRequeue).To(BeTrue())
			})
		})

		Context("when its currently on and should be off", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOn}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
			})

			It("should power off and signal requeue", func() {
				var calledTarget management.PowerState
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
					calledTarget = target
					return nil
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(calledTarget).To(Equal(management.PowerOff))
				Expect(needsRequeue).To(BeTrue())
			})
		})

		Context("when the observation matches the recorded target", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOn}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
				bareMetalInstance.Annotations = map[string]string{PendingPowerAnnotation: string(management.PowerOn)}
				Expect(k8sClient.Update(ctx, bareMetalInstance)).To(Succeed())
			})

			DescribeTable("keeps or clears the record per the provider signal",
				func(pendingChange *bool, wantCleared bool) {
					powerStatus.PendingChange = pendingChange

					_, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
					Expect(err).NotTo(HaveOccurred())

					latest := &v1alpha1.BareMetalInstance{}
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bareMetalInstance), latest)).To(Succeed())
					if wantCleared {
						Expect(latest.Annotations).NotTo(HaveKey(PendingPowerAnnotation))
					} else {
						Expect(latest.Annotations).To(HaveKey(PendingPowerAnnotation))
					}
				},
				Entry("clears once the provider reports convergence", boolPtr(false), true),
				Entry("clears for backends without a pending-change signal", nil, true),
				Entry("preserves while the provider still has a pending change", boolPtr(true), false),
			)
		})

		Context("when recording the pending power request fails", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
				mockK8sClient.updateFunc = func(context.Context, client.Object, ...client.UpdateOption) error {
					return errors.New("metadata update failed")
				}
			})

			It("should not send the power command", func() {
				called := false
				mockMgmtClient.setPowerStateFunc = func(context.Context, string, management.PowerState) error {
					called = true
					return nil
				}

				_, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).To(HaveOccurred())
				Expect(called).To(BeFalse(), "no power command without the durable pending record")
			})
		})

		Context("when power state already matches desired on", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOn}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should not call SetPowerState and not signal requeue", func() {
				called := false
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					called = true
					return nil
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(called).To(BeFalse())
				Expect(needsRequeue).To(BeFalse())
			})
		})

		Context("when power state already matches desired off", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
			})

			It("should not call SetPowerState and not signal requeue", func() {
				called := false
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					called = true
					return nil
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(called).To(BeFalse())
				Expect(needsRequeue).To(BeFalse())
			})
		})

		Context("when node is transitioning", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff, IsTransitioning: true}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should skip SetPowerState and signal requeue", func() {
				called := false
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					called = true
					return nil
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(called).To(BeFalse())
				Expect(needsRequeue).To(BeTrue())
			})
		})

		Context("when SetPowerState returns ErrTransitioning", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should not return error and signal requeue", func() {
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					return management.ErrTransitioning
				}

				needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).NotTo(HaveOccurred())
				Expect(needsRequeue).To(BeTrue())
			})
		})

		Context("when setting the power on fails", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOff}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways
			})

			It("should return error", func() {
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					return errors.New("ironic API error")
				}

				_, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("ironic API error"))
			})
		})

		Context("when setting the power off fails", func() {
			BeforeEach(func() {
				powerStatus = &management.PowerStatus{State: management.PowerOn}
				bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyHalted
			})

			It("should return error", func() {
				mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
					return errors.New("ironic API error")
				}

				_, err := reconciler.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("ironic API error"))
			})
		})
	})

	Describe("handleDeletion", func() {
		BeforeEach(func() {
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:              "handleDeletion-bareMetalInstance",
				Namespace:         namespace,
				UID:               "bmi-123",
				DeletionTimestamp: &metav1.Time{Time: time.Now()},
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "host-to-delete",
				},
			}
		})

		Context("when inventory finalizer is present", func() {
			BeforeEach(func() {
				controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)
			})

			It("should unassign the host and remove finalizer", func() {
				unassignCalled := false
				mockInvClient.unassignHostFunc = func(ctx context.Context, inventoryHostID, bareMetalInstanceID string, labels []string) error {
					unassignCalled = true
					Expect(inventoryHostID).To(Equal("host-to-delete"))
					Expect(bareMetalInstanceID).To(Equal("bmi-123"))
					return nil
				}

				mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
					hl := obj.(*v1alpha1.BareMetalInstance)
					Expect(controllerutil.ContainsFinalizer(hl, BareMetalInstanceInventoryFinalizer)).To(BeFalse())
					return nil
				}

				result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(unassignCalled).To(BeTrue())
			})

			It("keeps the inventory finalizer while unassign is pending", func() {
				cleanupErr := errors.New("cleanup pending")
				mockInvClient.unassignHostFunc = func(_ context.Context, _, _ string, _ []string) error {
					return cleanupErr
				}

				result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

				Expect(err).To(MatchError(cleanupErr))
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeTrue())
			})

			Context("when ExternalHostID is empty", func() {
				BeforeEach(func() {
					bareMetalInstance.Spec.ExternalHostID = ""
				})

				It("should remove finalizer without unassigning", func() {
					unassignCalled := false
					mockInvClient.unassignHostFunc = func(ctx context.Context, inventoryHostID, bareMetalInstanceID string, labels []string) error {
						unassignCalled = true
						return nil
					}

					mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
						return nil
					}

					result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					Expect(unassignCalled).To(BeFalse())
				})
			})

			Context("when management finalizer is present", func() {
				BeforeEach(func() {
					controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
					mockProvProvider = &mockProvisioningProvider{}
					reconciler.ProvisioningProvider = mockProvProvider
				})

				Context("when TemplateID is empty", func() {
					BeforeEach(func() {
						bareMetalInstance.Spec.TemplateID = ""
					})

					It("should skip deprovision and remove management finalizer", func() {
						mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
							hl := obj.(*v1alpha1.BareMetalInstance)
							Expect(controllerutil.ContainsFinalizer(hl, BareMetalInstanceManagementFinalizer)).To(BeFalse())
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
					})
				})

				Context("when TemplateID is noop", func() {
					BeforeEach(func() {
						bareMetalInstance.Spec.TemplateID = shared.OsacNoopTemplate
					})

					It("should skip deprovision and remove management finalizer", func() {
						mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
							hl := obj.(*v1alpha1.BareMetalInstance)
							Expect(controllerutil.ContainsFinalizer(hl, BareMetalInstanceManagementFinalizer)).To(BeFalse())
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
					})
				})

				It("should skip deprovision when no host is assigned", func() {
					bareMetalInstance.Spec.TemplateID = "os-provision"
					bareMetalInstance.Spec.ExternalHostID = ""
					controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)
					deprovisionCalled := false
					unassignCalled := false
					mockProvProvider.triggerDeprovisionFunc = func(
						_ context.Context, _ client.Object, _ []opv1alpha1.JobStatus,
					) (*provisioning.DeprovisionResult, error) {
						deprovisionCalled = true
						return nil, nil
					}
					mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
						unassignCalled = true
						return nil
					}
					mockK8sClient.updateFunc = func(context.Context, client.Object, ...client.UpdateOption) error {
						return nil
					}

					result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					Expect(deprovisionCalled).To(BeFalse())
					Expect(unassignCalled).To(BeFalse())
					Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).
						To(BeFalse())
				})

				It("should trigger deprovision and requeue", func() {
					bareMetalInstance.Spec.TemplateID = "os-provision"

					mockK8sClient.statusUpdateFunc = func(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
						return nil
					}

					result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(DefaultProvisionPollIntervalDuration))
				})

				It("waits for an in-flight provision job to be cancelled before releasing finalizers", func() {
					bareMetalInstance.Spec.TemplateID = "os-provision"
					bareMetalInstance.Status.ProvisioningJobs = []opv1alpha1.JobStatus{{
						JobID: "provision-in-flight", Type: opv1alpha1.JobTypeProvision,
						State: opv1alpha1.JobStateRunning, Timestamp: metav1.Now(),
					}}
					var observedProvisionJobs []opv1alpha1.JobStatus
					mockProvProvider.triggerDeprovisionFunc = func(_ context.Context, _ client.Object,
						jobs []opv1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
						observedProvisionJobs = append([]opv1alpha1.JobStatus(nil), jobs...)
						return &provisioning.DeprovisionResult{
							Action: provisioning.DeprovisionWaiting,
							ProvisionJobStatus: &provisioning.ProvisionStatus{
								State: opv1alpha1.JobStateFailed, Message: "cancelled by delete",
							},
						}, nil
					}
					unassignCalled := false
					mockInvClient.unassignHostFunc = func(_ context.Context, _, _ string, _ []string) error {
						unassignCalled = true
						return nil
					}

					result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(DefaultProvisionPollIntervalDuration))
					Expect(observedProvisionJobs).To(HaveLen(1))
					Expect(observedProvisionJobs[0].JobID).To(Equal("provision-in-flight"))
					Expect(bareMetalInstance.Status.ProvisioningJobs[0].State).To(Equal(opv1alpha1.JobStateFailed))
					Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeTrue())
					Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeTrue())
					Expect(unassignCalled).To(BeFalse(), "host cleanup must wait for provider create cancellation")
					Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseDeleting))
					Expect(bareMetalInstance.Status.Phase).NotTo(Equal(v1alpha1.BareMetalInstancePhaseReady))
					Expect(bareMetalInstance.Status.ProvisioningJobs).To(HaveLen(1), "deletion must retain the create job ID so a later reconcile can clean it up")
				})

				Context("when ProvisioningProvider is nil for a non-noop template", func() {
					BeforeEach(func() {
						reconciler.ProvisioningProvider = nil
						bareMetalInstance.Spec.TemplateID = "os-provision"
					})

					It("should leave the management finalizer stuck", func() {
						// this is so that every provision action is paired with a deprovision action
						updateCalled := false
						mockK8sClient.updateFunc = func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
							updateCalled = true
							bmi := obj.(*v1alpha1.BareMetalInstance)
							Expect(controllerutil.ContainsFinalizer(bmi, BareMetalInstanceManagementFinalizer)).To(BeFalse())
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
						Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
						Expect(updateCalled).To(BeFalse())
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeTrue())
					})
				})

				Context("when an outstanding power request is recorded", func() {
					BeforeEach(func() {
						bareMetalInstance.Spec.TemplateID = shared.OsacNoopTemplate
						if bareMetalInstance.Annotations == nil {
							bareMetalInstance.Annotations = map[string]string{}
						}
						bareMetalInstance.Annotations[PendingPowerAnnotation] = string(management.PowerOn)
					})

					expectHeld := func(result ctrl.Result, err error) {
						Expect(err).NotTo(HaveOccurred())
						Expect(result.RequeueAfter).To(BeNumerically(">", 0))
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeTrue())
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeTrue())
						Expect(bareMetalInstance.Annotations).To(HaveKey(PendingPowerAnnotation))
						cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
						Expect(cond).NotTo(BeNil())
						Expect(cond.Status).To(Equal(metav1.ConditionFalse))
						Expect(cond.Message).To(Equal(powerWaitMessage))
					}

					It("holds the finalizers while the reading is transitional", func() {
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOn, IsTransitioning: true}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						expectHeld(result, err)
						Expect(unassignCalled).To(BeFalse())
					})

					It("holds the finalizers while an accepted change has not converged", func() {
						// The settled reading is the previous state; NICo still has the
						// recorded command stored as an unconverged power policy.
						pending := true
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOn, PendingChange: &pending}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						expectHeld(result, err)
						Expect(unassignCalled).To(BeFalse())
					})

					It("preserves a converged-but-pending record through reconciliation and retains the claim on deletion", func() {
						// The recorded request reached its target, but the provider
						// accepted another change that has not applied: the record
						// must survive normal reconciliation so deletion still waits.
						pending := true
						bareMetalInstance.Spec.RunStrategy = v1alpha1.RunStrategyAlways

						needsRequeue, err := reconciler.reconcilePower(ctx, bareMetalInstance,
							&management.PowerStatus{State: management.PowerOn, PendingChange: &pending}, logr.Discard())
						Expect(err).NotTo(HaveOccurred())
						Expect(needsRequeue).To(BeFalse())
						Expect(bareMetalInstance.Annotations).To(HaveKey(PendingPowerAnnotation),
							"reconciliation must preserve the record while the provider has a pending change")

						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOn, PendingChange: &pending}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						expectHeld(result, err)
						Expect(unassignCalled).To(BeFalse())
					})

					It("holds the finalizers while the reading is unavailable", func() {
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return nil, errors.New("nico power state is not confirmed")
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						expectHeld(result, err)
						Expect(unassignCalled).To(BeFalse())
					})

					It("holds the finalizers when no management client is configured", func() {
						reconciler.ManagementClient = nil

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						expectHeld(result, err)
					})

					It("releases once a request that outlived a timeout settles", func() {
						// First pass: the tray still shows the transition the
						// outstanding request drives. Second pass, as after a
						// controller restart: the request drained and settled.
						transitioning := true
						converged := false
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOn, IsTransitioning: transitioning, PendingChange: &converged}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(_ context.Context, hostID, uid string, _ []string) error {
							Expect(hostID).To(Equal("host-to-delete"))
							Expect(uid).To(Equal("bmi-123"))
							Expect(bareMetalInstance.Annotations).NotTo(HaveKey(PendingPowerAnnotation),
								"release must observe the settled power before clearing the claim")
							unassignCalled = true
							return nil
						}
						mockK8sClient.updateFunc = func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
							Expect(obj.(*v1alpha1.BareMetalInstance).Annotations).NotTo(HaveKey(PendingPowerAnnotation))
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)
						expectHeld(result, err)

						transitioning = false
						result, err = reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeFalse())
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeFalse())
						Expect(unassignCalled).To(BeTrue())
						// The wait message must not outlive the hold: if a later
						// step fails, deletion must not keep reporting a power wait.
						drainedCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
						Expect(drainedCond).NotTo(BeNil())
						Expect(drainedCond.Message).To(Equal(powerDrainedMessage))
					})

					It("releases for backends without a pending-change signal", func() {
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOn}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}
						mockK8sClient.updateFunc = func(context.Context, client.Object, ...client.UpdateOption) error {
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
						Expect(bareMetalInstance.Annotations).NotTo(HaveKey(PendingPowerAnnotation))
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeFalse())
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeFalse())
						Expect(unassignCalled).To(BeTrue())
					})

					It("releases a superseded request that settles opposite the recorded target", func() {
						// The recorded On never reached the provider: the stored policy
						// still agrees with the observation, so nothing can act later.
						converged := false
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							return &management.PowerStatus{State: management.PowerOff, PendingChange: &converged}, nil
						}
						unassignCalled := false
						mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
							unassignCalled = true
							return nil
						}
						mockK8sClient.updateFunc = func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error {
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
						Expect(bareMetalInstance.Annotations).NotTo(HaveKey(PendingPowerAnnotation))
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeFalse())
						Expect(unassignCalled).To(BeTrue())
					})

					It("clears the record without observing power when no host is assigned", func() {
						bareMetalInstance.Spec.ExternalHostID = ""
						observed := false
						mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
							observed = true
							return &management.PowerStatus{State: management.PowerOn}, nil
						}
						updateCalled := false
						mockK8sClient.updateFunc = func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
							updateCalled = true
							Expect(obj.(*v1alpha1.BareMetalInstance).Annotations).NotTo(HaveKey(PendingPowerAnnotation))
							return nil
						}

						result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

						Expect(err).NotTo(HaveOccurred())
						Expect(result).To(Equal(ctrl.Result{}))
						Expect(observed).To(BeFalse())
						Expect(updateCalled).To(BeTrue())
						Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)).To(BeFalse())
					})
				})

				It("completes release without any power action when networking is not provisioned", func() {
					bareMetalInstance.Spec.TemplateID = shared.OsacNoopTemplate
					mockMgmtClient.getPowerStateFunc = func(context.Context, string) (*management.PowerStatus, error) {
						return &management.PowerStatus{State: management.PowerOn}, nil
					}
					setPowerCalls := 0
					mockMgmtClient.setPowerStateFunc = func(context.Context, string, management.PowerState) error {
						setPowerCalls++
						return nil
					}
					mockK8sClient.updateFunc = func(context.Context, client.Object, ...client.UpdateOption) error {
						return nil
					}
					unassignCalled := false
					mockInvClient.unassignHostFunc = func(context.Context, string, string, []string) error {
						unassignCalled = true
						return nil
					}

					result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					Expect(setPowerCalls).To(BeZero(), "release must skip the offboard power-off when networking is not provisioned")
					Expect(unassignCalled).To(BeTrue())
					Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)).To(BeFalse())
				})
			})
		})

		Context("when inventory finalizer is not present", func() {
			It("should return immediately", func() {
				result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
			})
		})
	})

	Describe("reconcileRestartTrigger", func() {
		var bareMetalInstance *v1alpha1.BareMetalInstance
		var ctx context.Context

		BeforeEach(func() {
			ctx = context.Background()
			bareMetalInstance = &v1alpha1.BareMetalInstance{
				Name:      "restart-test-instance",
				Namespace: namespace,
				UID:       "test-uid-restart",
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "test-host-123",
					RestartTrigger: 1,
				},
				Status: v1alpha1.BareMetalInstanceStatus{
					RestartTrigger: 0, // Different from spec, should trigger restart
				},
			}
		})

		Context("when restart trigger matches status", func() {
			BeforeEach(func() {
				bareMetalInstance.Status.RestartTrigger = 1 // Same as spec
			})

			It("should not trigger restart and preserve existing PowerSynced condition", func() {
				// Pre-set a PowerSynced condition to verify it's not overwritten
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionPowerSynced,
					metav1.ConditionFalse,
					v1alpha1.HostConditionReasonProgressing,
					"node power state is transitioning",
				)

				result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))

				// PowerSynced condition must NOT be overwritten — preserves transition signal
				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
			})
		})

		// A halted instance cannot be restarted: either the spec says so, or the
		// host is still off while the spec already says Always (start-from-halted).
		// Acknowledge the trigger and leave power reconciliation to start the host.
		DescribeTable("when restart trigger differs from status and the instance is halted",
			func(specRunStrategy, statusRunStrategy v1alpha1.BareMetalInstanceRunStrategy) {
				bareMetalInstance.Spec.RunStrategy = specRunStrategy
				bareMetalInstance.Status.RunStrategy = statusRunStrategy
				triggerRestartCalled := false
				mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
					triggerRestartCalled = true
					return nil
				}

				result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(triggerRestartCalled).To(BeFalse())

				// Status should be synced to spec
				Expect(bareMetalInstance.Status.RestartTrigger).To(Equal(int64(1)))

				condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal("Completed"))
			},
			Entry("spec run strategy is halted", v1alpha1.RunStrategyHalted, v1alpha1.BareMetalInstanceRunStrategy("")),
			Entry("started from halted (spec Always, status Halted)", v1alpha1.RunStrategyAlways, v1alpha1.RunStrategyHalted),
		)

		Context("when restart trigger differs from status", func() {
			Context("and no restart is in progress", func() {
				It("should trigger restart and set in progress condition", func() {
					triggerRestartCalled := false
					mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
						triggerRestartCalled = true
						Expect(hostID).To(Equal("test-host-123"))
						return nil
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(reconciler.ManagementRecheckIntervalDuration))
					Expect(triggerRestartCalled).To(BeTrue())

					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionFalse))
					Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
				})

				It("should handle trigger restart failure", func() {
					expectedErr := errors.New("restart failed")
					mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
						return expectedErr
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).To(MatchError(ContainSubstring("failed to trigger restart")))
					Expect(result).To(Equal(ctrl.Result{}))

					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionFalse))
					Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerSyncFailed))
				})

				It("should handle transitioning error", func() {
					mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
						return management.ErrTransitioning
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(reconciler.ManagementRecheckIntervalDuration))

					// Benign backpressure (host busy, nothing triggered yet): the condition
					// reports PowerSyncRequired — a benign in-progress reason that is NOT a
					// failure and, unlike Progressing, does not mark a restart as already in
					// flight (so the next reconcile re-triggers rather than polling).
					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionFalse))
					Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonPowerSyncRequired))
				})

				It("should re-trigger (not poll) on the reconcile after transitioning backpressure", func() {
					// Regression guard for the benign-backpressure state machine: after a
					// transitioning error stamps PowerSyncRequired, the *next* reconcile must
					// re-enter the trigger path (guard keys on Progressing, not
					// PowerSyncRequired) rather than adopting a possibly-unrelated transition
					// via IsRestartComplete. A mistaken switch back to Progressing here would
					// route reconcile #2 into the poll branch and silently skip the restart.
					triggerCalls := 0
					mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
						triggerCalls++
						if triggerCalls == 1 {
							return management.ErrTransitioning // host busy, nothing triggered
						}
						return nil // host idle now, restart actually initiated
					}
					pollCalled := false
					mockMgmtClient.isRestartCompleteFunc = func(ctx context.Context, hostID string) (bool, error) {
						pollCalled = true
						return true, nil
					}

					// Reconcile #1: transitioning backpressure.
					_, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)
					Expect(err).NotTo(HaveOccurred())
					Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced).Reason).
						To(Equal(v1alpha1.HostConditionReasonPowerSyncRequired))

					// Reconcile #2: must re-trigger (not poll for completion).
					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)
					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(reconciler.ManagementRecheckIntervalDuration))
					Expect(triggerCalls).To(Equal(2), "reconcile #2 should re-trigger the restart")
					Expect(pollCalled).To(BeFalse(), "reconcile #2 must not poll IsRestartComplete")

					// The restart is now genuinely in flight → Progressing.
					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
					Expect(condition.Status).To(Equal(metav1.ConditionFalse))
					Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
				})
			})

			Context("and restart is already in progress", func() {
				BeforeEach(func() {
					// Set the condition to indicate restart is in progress
					bareMetalInstance.SetStatusCondition(
						v1alpha1.HostConditionPowerSynced,
						metav1.ConditionFalse,
						v1alpha1.HostConditionReasonProgressing,
						"Restart in progress",
					)
				})

				It("should check completion and requeue if not complete", func() {
					isRestartCompleteCalled := false
					mockMgmtClient.isRestartCompleteFunc = func(ctx context.Context, hostID string) (bool, error) {
						isRestartCompleteCalled = true
						Expect(hostID).To(Equal("test-host-123"))
						return false, nil // Not complete
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(reconciler.ManagementRecheckIntervalDuration))
					Expect(isRestartCompleteCalled).To(BeTrue())
				})

				It("should update status when restart completes", func() {
					mockMgmtClient.isRestartCompleteFunc = func(ctx context.Context, hostID string) (bool, error) {
						return true, nil // Complete
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))

					// Status should match spec
					Expect(bareMetalInstance.Status.RestartTrigger).To(Equal(bareMetalInstance.Spec.RestartTrigger))

					condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionTrue))
					Expect(condition.Reason).To(Equal("Completed"))
				})

				It("should handle completion check failure", func() {
					expectedErr := errors.New("completion check failed")
					mockMgmtClient.isRestartCompleteFunc = func(ctx context.Context, hostID string) (bool, error) {
						return false, expectedErr
					}

					result, err := reconciler.reconcileRestartTrigger(ctx, bareMetalInstance)

					Expect(err).To(HaveOccurred())
					Expect(err).To(Equal(expectedErr))
					Expect(result).To(Equal(ctrl.Result{}))
				})
			})
		})
	})

	Describe("reconcileNICMetadata", func() {
		var (
			ctx               context.Context
			bmi               *v1alpha1.BareMetalInstance
			reconcilerForNICs *BareMetalInstanceReconciler
			invClient         *mockInventoryClient
		)

		BeforeEach(func() {
			ctx = context.Background()
			invClient = &mockInventoryClient{}
			reconcilerForNICs = NewBareMetalInstanceReconciler(
				k8sClient,
				k8sClient.Scheme(),
				invClient,
				&mockManagementClient{},
				nil, false,
				0, 0, 0, 0, 0,
			)
			bmi = &v1alpha1.BareMetalInstance{
				Name:      "nic-test-bmi",
				Namespace: "default",
				Spec: v1alpha1.BareMetalInstanceSpec{
					ExternalHostID: "test-ns/test-host",
					HostClass:      "metal3",
					Selector: v1alpha1.HostSelectorSpec{
						HostSelector: map[string]string{"osac.openshift.io/host-type": "gpu-node"},
					},
					TemplateID: shared.OsacNoopTemplate,
				},
			}
		})

		Context("when GetHostNICs returns NICs", func() {
			It("populates Status.Hardware.NICs from the inventory client response", func() {
				invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return []inventory.HostNIC{
						{MAC: "aa:bb:cc:dd:ee:01"},
						{MAC: "ff:00:11:22:33:44"},
					}, nil
				}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(err).NotTo(HaveOccurred())
				Expect(bmi.Status.Hardware).NotTo(BeNil())
				Expect(bmi.Status.Hardware.NICs).To(HaveLen(2))
				Expect(bmi.Status.Hardware.NICs[0].MAC).To(Equal("aa:bb:cc:dd:ee:01"))
				Expect(bmi.Status.Hardware.NICs[1].MAC).To(Equal("ff:00:11:22:33:44"))
			})
		})

		Context("when GetHostNICs returns no NICs", func() {
			DescribeTable("returns ErrNoNICInventory and leaves Hardware nil",
				func(nics []inventory.HostNIC) {
					invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
						return nics, nil
					}

					err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

					Expect(err).To(MatchError(ContainSubstring("no NIC inventory")))
					Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeTrue())
					Expect(bmi.Status.Hardware).To(BeNil())
				},
				Entry("nil slice", nil),
				Entry("empty non-nil slice", []inventory.HostNIC{}),
			)
		})

		Context("when GetHostNICs returns an error", func() {
			It("returns the backend error unchanged and leaves Hardware nil", func() {
				backendErr := errors.New("inventory backend unavailable")
				invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return nil, backendErr
				}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(err).To(MatchError(ContainSubstring("inventory backend unavailable")))
				Expect(errors.Is(err, backendErr)).To(BeTrue())
				Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeFalse())
				Expect(bmi.Status.Hardware).To(BeNil())
			})

			It("returns ErrNoNICInventory unchanged", func() {
				invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return nil, fmt.Errorf("%w: host test-host has no NIC inventory", inventory.ErrNoNICInventory)
				}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeTrue())
				Expect(bmi.Status.Hardware).To(BeNil())
			})

			It("leaves Status.Phase as Progressing (not Ready)", func() {
				invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return nil, errors.New("transient error")
				}
				bmi.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing

				_ = reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(bmi.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
			})
		})

		Context("when Hardware is already set", func() {
			It("skips GetHostNICs when Hardware has NICs (idempotency guard)", func() {
				bmi.Status.Hardware = &v1alpha1.BareMetalHardware{
					NICs: []v1alpha1.BareMetalNICStatus{{MAC: "aa:bb:cc:dd:ee:01"}},
				}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(err).NotTo(HaveOccurred())
				Expect(invClient.getHostNICsCalled).To(Equal(0))
				Expect(bmi.Status.Hardware.NICs).To(HaveLen(1))
			})

			It("skips GetHostNICs when Hardware is set but NICs is empty (e.g. BCM backend)", func() {
				bmi.Status.Hardware = &v1alpha1.BareMetalHardware{}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)

				Expect(err).NotTo(HaveOccurred())
				Expect(invClient.getHostNICsCalled).To(Equal(0))
			})
		})

		Context("when NIC data becomes available after a transient failure", func() {
			It("leaves Hardware unset, then populates it on retry", func() {
				attempts := 0
				unavailableErr := errors.New("BMH is not ready")
				invClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					attempts++
					if attempts == 1 {
						return nil, unavailableErr
					}
					return []inventory.HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}, nil
				}

				err := reconcilerForNICs.reconcileNICMetadata(ctx, bmi)
				Expect(err).To(MatchError(ContainSubstring("BMH is not ready")))
				Expect(errors.Is(err, unavailableErr)).To(BeTrue())
				Expect(errors.Is(err, inventory.ErrNoNICInventory)).To(BeFalse())
				Expect(bmi.Status.Hardware).To(BeNil())

				err = reconcilerForNICs.reconcileNICMetadata(ctx, bmi)
				Expect(err).NotTo(HaveOccurred())
				Expect(attempts).To(Equal(2))
				Expect(bmi.Status.Hardware).NotTo(BeNil())
				Expect(bmi.Status.Hardware.NICs).To(HaveLen(1))
			})
		})
	})
})

var _ = Describe("BareMetalInstance duplicate-job guard reader", func() {
	It("apiReaderOrClient returns the direct APIReader when set", func() {
		apiReader := fake.NewClientBuilder().Build()
		cached := fake.NewClientBuilder().Build()
		r := &BareMetalInstanceReconciler{Client: cached, APIReader: apiReader}

		Expect(r.apiReaderOrClient()).To(BeIdenticalTo(client.Reader(apiReader)))
	})

	It("apiReaderOrClient falls back to the client when APIReader is nil", func() {
		cached := fake.NewClientBuilder().Build()
		r := &BareMetalInstanceReconciler{Client: cached}

		Expect(r.apiReaderOrClient()).To(BeIdenticalTo(client.Reader(cached)))
	})
})

var _ = Describe("BareMetalInstance network handoff reboot (OSAC-1448)", func() {
	var (
		ctx               context.Context
		reconciler        *BareMetalInstanceReconciler
		mockMgmtClient    *mockManagementClient
		bareMetalInstance *v1alpha1.BareMetalInstance

		triggerRestartCallCount int
	)

	BeforeEach(func() {
		ctx = context.Background()
		mockMgmtClient = &mockManagementClient{}

		triggerRestartCallCount = 0

		mockMgmtClient.triggerRestartFunc = func(ctx context.Context, hostID string) error {
			triggerRestartCallCount++
			return nil
		}

		reconciler = NewBareMetalInstanceReconciler(
			k8sClient,
			k8sClient.Scheme(),
			nil,
			mockMgmtClient,
			nil,
			false,
			0,
			0,
			5*time.Second,
			5*time.Second,
			0,
		)

		bareMetalInstance = &v1alpha1.BareMetalInstance{
			Name:      "handoff-test-bmi",
			Namespace: "default",
			UID:       "test-uid-handoff",
			Spec: v1alpha1.BareMetalInstanceSpec{
				ExternalHostID: "test-host-123",
				Selector: v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{"type": "fc430"},
				},
				HostClass:  "metal3",
				TemplateID: shared.OsacNoopTemplate,
				NetworkAttachments: []v1alpha1.BareMetalNetworkAttachment{
					{
						SubnetRef: "subnet-tenant-1",
						Interface: "eth0",
						Primary:   true,
					},
				},
			},
		}
	})

	It("recovers network handoff and DHCP discovery after a transient attachment read error", func() {
		const bmiID = "stale-failed-phase-recovery"
		bareMetalInstance.Name = "stale-failed-phase-recovery-bmi"
		bareMetalInstance.Labels = map[string]string{bareMetalInstanceIDLabel: bmiID}
		bareMetalInstance.Spec.TemplateID = "noop"
		bareMetalInstance.Spec.NetworkAttachments[0].SubnetRef = "subnet-1"
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
		reconciler.NetworkingEnabled = true
		reconciler.InventoryClient = &mockInventoryClient{}

		attachmentKey := client.ObjectKey{
			Namespace: bareMetalInstance.Namespace,
			Name:      opv1alpha1.NetworkAttachmentName(opv1alpha1.NetworkAttachmentTargetBareMetalInstance, bmiID, "eth0"),
		}
		attachment := newTestNetworkAttachment(bareMetalInstance.Namespace, bmiID, "eth0")
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		})
		attachment.Status.DHCPLease = &opv1alpha1.NetworkAttachmentDHCPLease{
			IPAddress:  "192.0.2.42",
			MACAddress: "aa:bb:cc:dd:ee:ff",
		}
		setTestNetworkAttachmentReady(ctx, attachment)

		transientErr := errors.New("temporary API read failure")
		reconciler.APIReader = &oneShotGetErrorReader{
			Reader: k8sClient,
			key:    attachmentKey,
			err:    transientErr,
		}
		result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
		Expect(errors.Is(err, transientErr)).To(BeTrue())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing),
			"a retryable NetworkAttachment read error must remain in progress")

		// Reproduce a Failed phase already persisted by the prior behavior.
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		powerState := management.PowerOff
		mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
			powerState = target
			return nil
		}
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: powerState}, nil
		}

		// Handoff is False/PoweringOff → False/PoweringOn → True (no Unknown bridge).
		requeues := 0
		for range 4 {
			result, err = reconciler.reconcileManagement(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			if result.IsZero() {
				break
			}
			requeues++
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseProgressing))
		}

		Expect(requeues).To(BeNumerically(">=", 1))
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
		Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkHandoffComplete)).To(BeTrue())
		Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionIPDiscoveryComplete)).To(BeTrue())
		Expect(bareMetalInstance.Status.NetworkAttachmentStatuses).To(HaveLen(1))
		Expect(bareMetalInstance.Status.NetworkAttachmentStatuses[0].SubnetRef).To(Equal("subnet-1"))
		Expect(bareMetalInstance.Status.NetworkAttachmentStatuses[0].MACAddress).To(Equal("aa:bb:cc:dd:ee:ff"))
		Expect(bareMetalInstance.Status.NetworkAttachmentStatuses[0].IPAddress).To(Equal("192.0.2.42"))
	})

	Describe("reconcileNetworkHandoffPowerCycle", func() {
		BeforeEach(func() {
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionNetworkAttachmentsReady,
				metav1.ConditionTrue,
				"Succeeded",
				"NetworkAttachment ready",
			)
		})

		It("starts PoweringOff and issues SetPower(Off) in the same pass", func() {
			reconciler.NetworkingEnabled = true
			var setCalls []management.PowerState
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
				setCalls = append(setCalls, target)
				return nil
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOn}, nil
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(5 * time.Second))
			Expect(setCalls).To(Equal([]management.PowerState{management.PowerOff}))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonPoweringOff))
		})

		It("observes OFF then ON before completing, without changing PowerSynced", func() {
			reconciler.NetworkingEnabled = true
			var setCalls []management.PowerState
			var setOwners []string
			mockMgmtClient.setPowerStateFunc = func(ctx context.Context, _ string, target management.PowerState) error {
				setCalls = append(setCalls, target)
				owner, _ := management.OwnerUIDFromContext(ctx)
				setOwners = append(setOwners, owner)
				return nil
			}
			observed := management.PowerOff
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: observed}, nil
			}

			_, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonPoweringOn))
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Message).To(Equal("Waiting for host power-on to complete"))
			Expect(setCalls).To(Equal([]management.PowerState{management.PowerOff, management.PowerOn}),
				"issue SetPower(Off) and SetPower(On) once Off is observed")
			Expect(setOwners).To(Equal([]string{"test-uid-handoff", "test-uid-handoff"}),
				"handoff power writes must carry the requesting BMI UID")

			observed = management.PowerOn
			_, err = reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			cond = bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(setCalls).To(Equal([]management.PowerState{
				management.PowerOff, management.PowerOn, management.PowerOn,
			}))
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)).To(BeNil())
			Expect(triggerRestartCallCount).To(BeZero())
		})

		It("interrupts in-flight handoff and completes offboard when the host is already off", func() {
			reconciler.NetworkingEnabled = true
			var setCalls []management.PowerState
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
				setCalls = append(setCalls, target)
				return nil
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOff}, nil
			}
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn,
				"Waiting for host power-on to complete")

			result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(setCalls).To(BeEmpty())
			Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkOffboardComplete)).To(BeTrue())
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
		})

		It("interrupts in-flight handoff then powers off when the host is on", func() {
			reconciler.NetworkingEnabled = true
			var setCalls []management.PowerState
			observed := management.PowerOn
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
				setCalls = append(setCalls, target)
				return nil
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: observed}, nil
			}
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn,
				"Waiting for host power-on to complete")

			result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
			Expect(setCalls).To(Equal([]management.PowerState{management.PowerOff}))
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))

			observed = management.PowerOff
			result, err = reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkOffboardComplete)).To(BeTrue())
		})

		It("keeps ErrTransitioning and observed transitions pending", func() {
			reconciler.NetworkingEnabled = true
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOff, "retry OFF")
			setCalls := 0
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
				setCalls++
				return management.ErrTransitioning
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOff, IsTransitioning: true}, nil
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(5 * time.Second))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonPoweringOff))

			_, err = reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(setCalls).To(Equal(2), "retry the persisted power target while transitioning")
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonPoweringOff))

			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOff}, nil
			}
			_, err = reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonPoweringOn))
		})

		It("fails immediately for a non-transitioning SetPowerState error", func() {
			reconciler.NetworkingEnabled = true
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOff, "retry OFF")
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
				return errors.New("BMC rejected power request")
			}
			recorder := events.NewFakeRecorder(1)
			reconciler.EventRecorder = recorder

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
			Expect(cond.Message).To(ContainSubstring("BMC rejected power request"))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			Expect(<-recorder.Events).To(ContainSubstring("Warning NetworkHandoffFailed"))
		})

		It("keeps GetPowerState errors pending before the persisted deadline", func() {
			reconciler.NetworkingEnabled = true
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOff, "retry OFF")
			setCalls := 0
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
				setCalls++
				return nil
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return nil, errors.New("BMC unavailable")
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(5 * time.Second))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonPoweringOff))
			Expect(cond.Message).To(ContainSubstring("BMC unavailable"))

			_, err = reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(setCalls).To(Equal(2), "retry the persisted power target when observation fails")
		})

		It("fails handoff when the deadline elapses while waiting for power-on", func() {
			reconciler.NetworkingEnabled = true
			ready := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady)
			ready.LastTransitionTime = metav1.NewTime(time.Now().Add(-16 * time.Minute))
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn, "Waiting for host power-on to complete")
			recorder := events.NewFakeRecorder(1)
			reconciler.EventRecorder = recorder
			setCalls := 0
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
				setCalls++
				Expect(target).To(Equal(management.PowerOn))
				return nil
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOff}, nil
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(setCalls).To(Equal(1))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
			Expect(cond.Message).To(ContainSubstring("handoff did not observe power on within 15 minutes"))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			Expect(<-recorder.Events).To(ContainSubstring("Warning NetworkHandoffFailed"))
		})

		It("fails handoff when SetPowerState(On) fails", func() {
			reconciler.NetworkingEnabled = true
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn, "Waiting for host power-on to complete")
			setCalls := 0
			mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
				setCalls++
				Expect(target).To(Equal(management.PowerOn))
				return errors.New("BMC rejected power request")
			}
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOff}, nil
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(setCalls).To(Equal(1))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
			Expect(cond.Message).To(ContainSubstring("BMC rejected power request"))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
		})

		It("fails handoff when the management client is missing", func() {
			reconciler.NetworkingEnabled = true
			reconciler.ManagementClient = nil
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn, "Waiting for host power-on to complete")

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
			Expect(cond.Message).To(Equal("management client is not configured"))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
		})

		It("accepts a confirmed ON observation even after the handoff deadline", func() {
			reconciler.NetworkingEnabled = true
			ready := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady)
			ready.LastTransitionTime = metav1.NewTime(time.Now().Add(-16 * time.Minute))
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn, "retry ON")
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				return &management.PowerStatus{State: management.PowerOn}, nil
			}

			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal("Succeeded"))
		})
	})

	Describe("reconcileIPDiscovery gating", func() {
		It("does not run before the handoff power cycle completes", func() {
			// Handoff is NOT complete
			Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkHandoffComplete)).To(BeFalse())

			// IP discovery should requeue without running
			result, err := reconciler.reconcileIPDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(5 * time.Second))
		})

		It("marks provisioning disabled from the provision path when networking is off", func() {
			bareMetalInstance.Spec.TemplateID = "noop"
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionProvisionTemplateComplete,
				metav1.ConditionTrue, "Succeeded", "Provisioning complete",
			)

			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			for _, conditionType := range []v1alpha1.BareMetalInstanceConditionType{
				v1alpha1.HostConditionNetworkAttachmentsReady,
				v1alpha1.HostConditionNetworkHandoffComplete,
				v1alpha1.HostConditionIPDiscoveryComplete,
			} {
				cond := bareMetalInstance.GetStatusCondition(conditionType)
				Expect(cond).NotTo(BeNil(), string(conditionType))
				Expect(cond.Status).To(Equal(metav1.ConditionTrue), string(conditionType))
				Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonProvisioningDisabled), string(conditionType))
			}
		})
	})

	Describe("reconcileManagement power recovery after networking", func() {
		It("retries GetPowerState after a stale Failed phase when networking is complete", func() {
			bareMetalInstance.Spec.TemplateID = "noop"
			bareMetalInstance.Labels = map[string]string{bareMetalInstanceIDLabel: "power-recover-bmi"}
			controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
			controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
			Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
			defer func() {
				bareMetalInstance.Finalizers = nil
				_ = k8sClient.Update(ctx, bareMetalInstance)
				_ = k8sClient.Delete(ctx, bareMetalInstance)
			}()

			reconciler.NetworkingEnabled = true
			reconciler.InventoryClient = &mockInventoryClient{
				getHostNICsFunc: func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
					return []inventory.HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}, nil
				},
			}
			attachment := newTestNetworkAttachment(bareMetalInstance.Namespace, "power-recover-bmi", "eth0")
			Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
			defer func() { _ = k8sClient.Delete(ctx, attachment) }()
			attachment.Status.DHCPLease = &opv1alpha1.NetworkAttachmentDHCPLease{
				IPAddress: "192.0.2.10", MACAddress: "aa:bb:cc:dd:ee:ff",
			}
			setTestNetworkAttachmentReady(ctx, attachment)

			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady,
				metav1.ConditionTrue, "Succeeded", "Network attachment is ready")
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionTrue, "Succeeded", "Handoff complete")
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionIPDiscoveryComplete,
				metav1.ConditionTrue, "Succeeded", "Lease discovery complete")
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionPowerSynced,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonIronicAPIFailure, "failed to sync power status")

			getCalls := 0
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				getCalls++
				return &management.PowerStatus{State: management.PowerOn}, nil
			}

			result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(getCalls).To(BeNumerically(">=", 1), "a stale Failed phase must not skip power status reads")
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
		})

		It("keeps Failed when provisioning failed for good", func() {
			bmi := &v1alpha1.BareMetalInstance{}
			bmi.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bmi.SetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonTemplateFailed, "image pull failed")

			Expect(isTerminalNetworkProvisionFailure(bmi)).To(BeTrue())
			Expect(isTerminalNetworkProvisionFailure(&v1alpha1.BareMetalInstance{})).To(BeFalse())
		})
	})

	Describe("reconcileNetworkProvisionAndDiscovery handoff failure", func() {
		It("keeps phase Failed when reconciling again after NetworkHandoffFailed is saved", func() {
			bareMetalInstance.Spec.TemplateID = "noop"
			bareMetalInstance.Labels = map[string]string{bareMetalInstanceIDLabel: "handoff-fail-bmi"}
			controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
			Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
			defer func() {
				bareMetalInstance.Finalizers = nil
				_ = k8sClient.Update(ctx, bareMetalInstance)
				_ = k8sClient.Delete(ctx, bareMetalInstance)
			}()

			reconciler.NetworkingEnabled = true
			attachment := newTestNetworkAttachment(bareMetalInstance.Namespace, "handoff-fail-bmi", "eth0")
			Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
			defer func() { _ = k8sClient.Delete(ctx, attachment) }()
			setTestNetworkAttachmentReady(ctx, attachment)

			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonNetworkHandoffFailed,
				"SetPowerState(off) failed: BMC rejected power request",
			)

			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed),
				"a stored NetworkHandoffFailed must not revert to Progressing on the next reconcile")
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
		})
	})

	Describe("reconcileNetworkProvisionAndDiscovery IP discovery gate", func() {
		It("sets phase Failed when the query_dhcp_lease job of the NetworkAttachment failed", func() {
			bareMetalInstance.Spec.TemplateID = "noop"
			bareMetalInstance.Labels = map[string]string{bareMetalInstanceIDLabel: "ip-fail-bmi"}
			controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
			Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
			defer func() {
				bareMetalInstance.Finalizers = nil
				_ = k8sClient.Update(ctx, bareMetalInstance)
				_ = k8sClient.Delete(ctx, bareMetalInstance)
			}()

			reconciler.NetworkingEnabled = true
			attachment := newTestNetworkAttachment(bareMetalInstance.Namespace, "ip-fail-bmi", "eth0")
			Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
			defer func() { _ = k8sClient.Delete(ctx, attachment) }()
			setTestNetworkAttachmentReady(ctx, attachment, opv1alpha1.NetworkJobStatus{
				Task: "query_dhcp_lease", Manager: opv1alpha1.NetworkJobManagerFabric, Attempt: 1,
				State: opv1alpha1.NetworkJobStateFailed, Message: "no lease",
			})

			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionTrue,
				"Succeeded",
				"Handoff complete",
			)

			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			ipCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionIPDiscoveryComplete)
			Expect(ipCond).NotTo(BeNil())
			Expect(ipCond.Reason).To(Equal(v1alpha1.HostConditionReasonIPDiscoveryFailed))
			Expect(ipCond.Message).To(Equal("no lease"))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed),
				"phase must be Failed when IPDiscoveryComplete has a final failure reason")
		})
	})
})

var _ = Describe("BareMetalInstance network offboard shutdown (OSAC-1448)", func() {
	var (
		ctx               context.Context
		reconciler        *BareMetalInstanceReconciler
		mockMgmtClient    *mockManagementClient
		bareMetalInstance *v1alpha1.BareMetalInstance

		setPowerCallCount int
		setPowerTarget    management.PowerState
		setPowerOwner     string
	)

	BeforeEach(func() {
		ctx = context.Background()
		mockMgmtClient = &mockManagementClient{}

		setPowerCallCount = 0

		mockMgmtClient.setPowerStateFunc = func(ctx context.Context, _ string, target management.PowerState) error {
			setPowerCallCount++
			setPowerTarget = target
			setPowerOwner, _ = management.OwnerUIDFromContext(ctx)
			return nil
		}

		reconciler = NewBareMetalInstanceReconciler(
			k8sClient,
			k8sClient.Scheme(),
			nil,
			mockMgmtClient,
			nil,
			false,
			0,
			0,
			5*time.Second,
			5*time.Second,
			0,
		)

		bareMetalInstance = &v1alpha1.BareMetalInstance{
			Name:      "offboard-test-bmi",
			Namespace: "default",
			UID:       "test-uid-offboard",
			Labels:    map[string]string{bareMetalInstanceIDLabel: "offboard-test-bmi-id"},
			Spec: v1alpha1.BareMetalInstanceSpec{
				ExternalHostID: "test-host-offboard",
				Selector: v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{"type": "fc430"},
				},
				HostClass:  "metal3",
				TemplateID: shared.OsacNoopTemplate,
				NetworkAttachments: []v1alpha1.BareMetalNetworkAttachment{
					{SubnetRef: "subnet-1", Interface: "eth0", Primary: true},
				},
			},
		}
	})

	It("powers off a running host and sets Progressing", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn, IsTransitioning: false}, nil
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		Expect(setPowerCallCount).To(Equal(1))
		Expect(setPowerTarget).To(Equal(management.PowerOff))
		Expect(setPowerOwner).To(Equal("test-uid-offboard"),
			"offboard power writes must carry the requesting BMI UID")

		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
	})

	It("completes immediately for a powered-off host", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOff, IsTransitioning: false}, nil
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(setPowerCallCount).To(Equal(0))

		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("Succeeded"))
	})

	It("requeues when power state is transitioning", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOff, IsTransitioning: true}, nil
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		Expect(setPowerCallCount).To(Equal(0))

		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
	})

	It("keeps power-state read errors pending", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return nil, errors.New("management backend unavailable")
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		Expect(setPowerCallCount).To(BeZero())
		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
		Expect(cond.Message).NotTo(ContainSubstring("management backend unavailable"))
	})

	It("keeps an unrecognized power state pending", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerState("Unknown")}, nil
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		Expect(setPowerCallCount).To(BeZero())
		Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete).Reason).
			To(Equal(v1alpha1.HostConditionReasonProgressing))
	})

	It("keeps a transitioning power-off request pending", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn}, nil
		}
		mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
			return management.ErrTransitioning
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonProgressing))
	})

	It("marks non-transition power-off errors and retries after 30 seconds", func() {
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn}, nil
		}
		mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, _ management.PowerState) error {
			return errors.New("backend private diagnostic")
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(networkRetryInterval))
		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonPowerOffFailed))
		Expect(cond.Message).NotTo(ContainSubstring("backend private diagnostic"))

		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOff}, nil
		}
		result, err = reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkOffboardComplete)).To(BeTrue())
	})

	It("interrupts a pending handoff power-on and finishes offboard when the host is off", func() {
		bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
			metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn,
			"human text can vary")
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOff}, nil
		}

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(setPowerCallCount).To(BeZero())
		Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkOffboardComplete)).To(BeTrue())
		Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete).Reason).
			To(Equal(v1alpha1.HostConditionReasonNetworkHandoffFailed))
	})

	It("is a no-op when already complete", func() {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionNetworkOffboardComplete,
			metav1.ConditionTrue, "Succeeded", "done",
		)

		result, err := reconciler.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(setPowerCallCount).To(Equal(0))
	})

	It("runs before networking deletion in handleDeletion", func() {
		reconciler.NetworkingEnabled = true
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)
		Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
		attachment := newTestNetworkAttachment("default", "offboard-test-bmi-id", "eth0",
			BareMetalInstanceNetworkingFinalizer, "osac.openshift.io/networkattachment")
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		attachmentKey := client.ObjectKeyFromObject(attachment)
		defer func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, bareMetalInstance))).To(Succeed())
		}()
		defer func() {
			stored := &opv1alpha1.NetworkAttachment{}
			if k8sClient.Get(ctx, attachmentKey, stored) == nil {
				stored.Finalizers = nil
				Expect(client.IgnoreNotFound(k8sClient.Update(ctx, stored))).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, stored))).To(Succeed())
			}
		}()
		var reads []client.ObjectKey
		reconciler.APIReader = networkAttachmentReadRecorder{Reader: k8sClient, keys: &reads}

		now := metav1.Now()
		bareMetalInstance.DeletionTimestamp = &now

		powerState := management.PowerOn
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: powerState, IsTransitioning: false}, nil
		}

		result, err := reconciler.handleDeletion(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseDeleting))
		Expect(reads).To(Equal([]client.ObjectKey{attachmentKey}), "one attachment observation per pass")

		cond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(setPowerCallCount).To(Equal(1))
		Expect(setPowerTarget).To(Equal(management.PowerOff))

		Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)).
			To(BeTrue(), "networking finalizer should still be present — shutdown runs before networking deletion")
		stored := &opv1alpha1.NetworkAttachment{}
		Expect(k8sClient.Get(ctx, attachmentKey, stored)).To(Succeed())
		Expect(stored.DeletionTimestamp).To(BeNil(), "the attachment is not deleted while the host is on")

		// After observing the host off, this pass deletes its observed attachment.
		powerState = management.PowerOff
		reads = nil
		result, err = reconciler.handleDeletion(ctx, bareMetalInstance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(reads).To(Equal([]client.ObjectKey{attachmentKey}), "one attachment observation per pass")
		Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionNetworkOffboardComplete)).To(BeTrue())
		Expect(k8sClient.Get(ctx, attachmentKey, stored)).To(Succeed())
		Expect(stored.DeletionTimestamp).NotTo(BeNil())
		Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)).To(BeTrue())
	})

	It("powers off before releasing networking ownership when the attachment is absent", func() {
		reconciler.NetworkingEnabled = true
		bareMetalInstance.Name = "offboard-no-attachment-test-bmi"
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
		Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
		defer func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, bareMetalInstance))).To(Succeed())
		}()

		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn, IsTransitioning: false}, nil
		}

		result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(setPowerCallCount).To(Equal(1))
		Expect(setPowerTarget).To(Equal(management.PowerOff))
		Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)).NotTo(BeNil())
		Expect(controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)).
			To(BeTrue(), "networking finalizer remains until offboard completes")
	})

	It("still offboards when networking provisioning is disabled but cleanup is owned", func() {
		Expect(reconciler.NetworkingEnabled).To(BeFalse(), "precondition: networking must be disabled")
		bareMetalInstance.Name = "offboard-disabled-networking-bmi"
		controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer)
		Expect(k8sClient.Create(ctx, bareMetalInstance)).To(Succeed())
		defer func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, bareMetalInstance))).To(Succeed())
		}()

		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn, IsTransitioning: false}, nil
		}

		result, err := reconciler.handleDeletion(ctx, bareMetalInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(setPowerCallCount).To(Equal(1), "owned networking cleanup still powers off when the flag is off")
		Expect(setPowerTarget).To(Equal(management.PowerOff))
	})
})

var _ = Describe("BareMetalInstance networking feature gate (OSAC_ENABLE_NETWORKING_PROVISIONING)", func() {
	var (
		ctx               context.Context
		reconciler        *BareMetalInstanceReconciler
		mockMgmtClient    *mockManagementClient
		bareMetalInstance *v1alpha1.BareMetalInstance

		triggerRestartCallCount int
		powerStateRequests      []management.PowerState
	)

	BeforeEach(func() {
		ctx = context.Background()
		mockMgmtClient = &mockManagementClient{}

		triggerRestartCallCount = 0
		powerStateRequests = nil
		mockMgmtClient.triggerRestartFunc = func(_ context.Context, _ string) error {
			triggerRestartCallCount++
			return nil
		}
		mockMgmtClient.setPowerStateFunc = func(_ context.Context, _ string, target management.PowerState) error {
			powerStateRequests = append(powerStateRequests, target)
			return nil
		}
		mockMgmtClient.isRestartCompleteFunc = func(_ context.Context, _ string) (bool, error) {
			return true, nil
		}
		mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
			return &management.PowerStatus{State: management.PowerOn, IsTransitioning: false}, nil
		}

		bareMetalInstance = &v1alpha1.BareMetalInstance{
			Name:      "feature-gate-test-bmi",
			Namespace: "default",
			UID:       "test-uid-gate",
			Spec: v1alpha1.BareMetalInstanceSpec{
				Selector: v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{"type": "fc430"},
				},
				ExternalHostID: "test-host-gate",
				HostClass:      "metal3",
				TemplateID:     "noop",
				NetworkAttachments: []v1alpha1.BareMetalNetworkAttachment{
					{SubnetRef: "subnet-1", Interface: "eth0", Primary: true},
				},
			},
		}
	})

	Describe("networking disabled (providers nil)", func() {
		BeforeEach(func() {
			reconciler = NewBareMetalInstanceReconciler(
				k8sClient, k8sClient.Scheme(),
				nil, mockMgmtClient,
				nil, false,
				0, 0, 5*time.Second, 5*time.Second, 0,
			)
		})

		It("reports disabled network phases without requesting a handoff power-off", func() {
			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(powerStateRequests).NotTo(ContainElement(management.PowerOff),
				"disabled networking must not request a handoff power-off")

			expectNetworkingProvisioningDisabledConditions(bareMetalInstance)
		})

		It("normalizes legacy True/Skipped network conditions", func() {
			for _, conditionType := range []v1alpha1.BareMetalInstanceConditionType{
				v1alpha1.HostConditionNetworkAttachmentsReady,
				v1alpha1.HostConditionNetworkHandoffComplete,
				v1alpha1.HostConditionIPDiscoveryComplete,
			} {
				bareMetalInstance.SetStatusCondition(conditionType,
					metav1.ConditionTrue, "Skipped", "Networking provisioning disabled")
			}

			result, err := reconciler.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			expectNetworkingProvisioningDisabledConditions(bareMetalInstance)
		})
	})

	Describe("networking enabled (providers configured)", func() {
		BeforeEach(func() {
			reconciler = NewBareMetalInstanceReconciler(
				k8sClient, k8sClient.Scheme(),
				nil, mockMgmtClient,
				nil, true,
				0, 0, 5*time.Second, 5*time.Second, 0,
			)
		})

		It("persists the handoff power-cycle step (not skipped)", func() {
			result, err := reconciler.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())

			handoffCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
			Expect(handoffCond).NotTo(BeNil(), "handoff condition must be set when networking is enabled")
			Expect(handoffCond.Reason).To(Equal(v1alpha1.HostConditionReasonPoweringOff))
			Expect(triggerRestartCallCount).To(BeZero(), "handoff must not use restart APIs")
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		})
	})
})

func expectNetworkingProvisioningDisabledConditions(bareMetalInstance *v1alpha1.BareMetalInstance) {
	for _, expected := range []struct {
		conditionType v1alpha1.BareMetalInstanceConditionType
		message       string
	}{
		{
			conditionType: v1alpha1.HostConditionNetworkAttachmentsReady,
			message:       "Network attachment provisioning is disabled; no attachment was created",
		},
		{
			conditionType: v1alpha1.HostConditionNetworkHandoffComplete,
			message:       "Network handoff is disabled; no host power cycle was requested",
		},
		{
			conditionType: v1alpha1.HostConditionIPDiscoveryComplete,
			message:       "IP lease discovery is disabled; no lease was queried",
		},
	} {
		condition := bareMetalInstance.GetStatusCondition(expected.conditionType)
		Expect(condition).NotTo(BeNil(), string(expected.conditionType))
		Expect(condition.Status).To(Equal(metav1.ConditionTrue), string(expected.conditionType))
		Expect(condition.Reason).To(
			Equal(v1alpha1.HostConditionReasonProvisioningDisabled), string(expected.conditionType))
		Expect(condition.Message).To(Equal(expected.message), string(expected.conditionType))
	}
}
