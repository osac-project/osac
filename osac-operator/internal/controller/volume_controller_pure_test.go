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

// Volume controller specs for the Pure FlashBlade create-outcome rules: the
// create-intent checkpoint, transient-failure retries with the same volume
// identity, and the cleanup block that an unresolved create leaves behind.
// They share the suite's envtest client but keep their own fixtures, so
// volume_controller_test.go stays free of provider-specific cases.

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("VolumeReconciler Pure create outcomes", func() {
	var (
		reconciler *VolumeReconciler
		mockProv   *MockVendorProvisioner
		testCtx    context.Context
		vol        *osacv1alpha1.Volume
	)

	BeforeEach(func() {
		testCtx = context.TODO()
		mockProv = NewMockVendorProvisioner()
		reconciler = &VolumeReconciler{
			Client:          k8sClient,
			Scheme:          k8sClient.Scheme(),
			mgr:             testMcManager,
			VolumeNamespace: "default",
			VendorProvisioners: VendorProvisionerRegistry{
				"vast-primary": mockProv,
			},
		}

		vol = &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-vol",
				Namespace: "default",
			},
			Spec: osacv1alpha1.VolumeSpec{
				StorageTier: "gold",
				SizeGiB:     100,
				AccessMode:  osacv1alpha1.VolumeAccessModeReadWriteOnce,
			},
		}
	})

	AfterEach(func() {
		volKey := types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}
		existingVol := &osacv1alpha1.Volume{}
		if err := k8sClient.Get(testCtx, volKey, existingVol); err == nil {
			existingVol.Finalizers = nil
			_ = k8sClient.Update(testCtx, existingVol)
			_ = k8sClient.Delete(testCtx, existingVol)
		}
	})

	reconcileVolume := func() error {
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		return err
	}

	vendorProvisionedCondition := func() *metav1.Condition {
		current := &osacv1alpha1.Volume{}
		ExpectWithOffset(1, k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		return apimeta.FindStatusCondition(current.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
	}

	It("retries a transient Pure create with the same volume identity", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = storageProviderPure
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		reconciler.VendorProvisioners = VendorProvisionerRegistry{storageProviderPure: mockProv}
		mockProv.CreateErr = grpcstatus.Error(codes.Unavailable, "temporary vendor error")

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		var result ctrl.Result
		for i := 0; i < 3 && mockProv.CreateCallCount() == 0; i++ {
			result = reconcileCurrent()
		}
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))
		// Capture the name used by the first dispatched attempt: the retry must
		// reuse the same identity, not merely converge on it at the end.
		Expect(mockProv.LastCreateReq).NotTo(BeNil())
		firstCreateName := mockProv.LastCreateReq.Name
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.VendorVolumeID).To(BeEmpty())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateOutcomeUnknown"))

		// A transient failure while re-reading the tenant Secret must keep the
		// unresolved outcome instead of replacing it with a terminal failure.
		mockProv.CreateErr = fmt.Errorf("%w: %w", ErrPureTenantConfig,
			errors.NewServiceUnavailable("apiserver unavailable"))
		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateOutcomeUnknown"))

		mockProv.CreateErr = nil
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "pure-volume-1", Protocol: "NFS"}
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(mockProv.CreateCallCount()).To(Equal(int64(3)))
		Expect(firstCreateName).To(Equal(vol.Name), "the first attempt must use the Volume identity")
		Expect(mockProv.LastCreateReq.Name).To(Equal(vol.Name), "the retry must reuse the same identity")
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.VendorVolumeID).To(Equal("pure-volume-1"))
	})

	It("retries a transient Pure configuration read before any CSI call", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = storageProviderPure
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		reconciler.VendorProvisioners = VendorProvisionerRegistry{storageProviderPure: mockProv}
		// The preflight runs before the create-intent checkpoint, so a
		// transient tenant-config read failure is reported without implying a
		// CSI request was ever sent.
		mockProv.ValidateErr = fmt.Errorf("%w: %w", ErrPureTenantConfig,
			errors.NewServiceUnavailable("apiserver unavailable"))

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		var result ctrl.Result
		for i := 0; i < 3 && mockProv.ValidateCallCount() == 0; i++ {
			result = reconcileCurrent()
		}
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))
		Expect(mockProv.CreateCallCount()).To(BeZero())
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("ConfigurationUnavailable"))

		// A permanent validation error with no create in flight stays terminal.
		// The preflight runs before the create-intent checkpoint is recorded,
		// so the Volume fails without leaving a checkpoint that would block its
		// own cleanup.
		mockProv.ValidateErr = fmt.Errorf("%w: missing nfs_policy", ErrPureTenantConfig)
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("ProvisioningFailed"))
	})

	It("keeps the Pure create checkpoint when a later preflight fails", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = storageProviderPure
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		reconciler.VendorProvisioners = VendorProvisionerRegistry{storageProviderPure: mockProv}

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		// First pass records the create-intent checkpoint before any CSI call.
		for i := 0; i < 3; i++ {
			if reconcileCurrent().RequeueAfter == statusStampPollInterval {
				break
			}
		}
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateStarted"))
		Expect(mockProv.CreateCallCount()).To(BeZero())

		// A preflight failure after the checkpoint must not downgrade it: the
		// request may already have reached the array.
		mockProv.CreateErr = fmt.Errorf("%w: %w", ErrPureTenantConfig,
			errors.NewServiceUnavailable("apiserver unavailable"))
		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateStarted"))

		// Deletion must still be blocked while that checkpoint stands.
		Expect(k8sClient.Delete(testCtx, updated)).To(Succeed())
		for i := 0; i < 3; i++ {
			reconcileCurrent()
		}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("blocks cleanup when a Pure retry is rejected after an unconfirmed create", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = storageProviderPure
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		reconciler.VendorProvisioners = VendorProvisionerRegistry{storageProviderPure: mockProv}
		mockProv.CreateErr = grpcstatus.Error(codes.Unavailable, "temporary vendor error")

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		for i := 0; i < 3 && mockProv.CreateCallCount() == 0; i++ {
			reconcileCurrent()
		}
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateOutcomeUnknown"))

		// The retry is definitively rejected. That resolves only this attempt —
		// the earlier unconfirmed create may still have created the filesystem,
		// so cleanup stays blocked rather than failing to ProvisioningFailed.
		mockProv.CreateErr = grpcstatus.Error(codes.PermissionDenied, "realm credential rejected")
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CleanupBlocked"))

		Expect(k8sClient.Delete(testCtx, updated)).To(Succeed())
		for i := 0; i < 3; i++ {
			reconcileCurrent()
		}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("blocks cleanup when Pure reports success without a volume ID", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = storageProviderPure
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		reconciler.VendorProvisioners = VendorProvisionerRegistry{storageProviderPure: mockProv}
		// The CSI call succeeded but returned no volume id: the array may hold a
		// filesystem the operator cannot identify, so the outcome is unresolved.
		mockProv.CreateErr = fmt.Errorf("%w: no volume id", ErrVendorCreateOutcomeUnknown)

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		for i := 0; i < 3 && mockProv.CreateCallCount() == 0; i++ {
			reconcileCurrent()
		}
		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateOutcomeUnknown"))
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))

		Expect(k8sClient.Delete(testCtx, updated)).To(Succeed())
		for i := 0; i < 3; i++ {
			reconcileCurrent()
		}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("retains the finalizer when a Pure create may have succeeded without an ID", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		current.Status.Provider = storageProviderPure
		current.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		setVendorProvisionedCondition(&current.Status.Conditions, metav1.ConditionFalse, "CreateStarted",
			"Pure create may have started; the operator will retry with the same volume name.")
		Expect(k8sClient.Status().Update(testCtx, current)).To(Succeed())
		Expect(k8sClient.Delete(testCtx, current)).To(Succeed())

		reconcileCurrent := func() {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
		}
		reconcileCurrent() // phase transition to Deleting
		reconcileCurrent() // unresolved vendor identity blocks finalizer removal

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CleanupBlocked"))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("keeps the create checkpoint when a registered provider disappears", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		current.Status.Provider = storageProviderPure
		current.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		setVendorProvisionedCondition(&current.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCreateOutcomeUnknown, "Pure has not returned a definitive result for this volume; the operator will retry.")
		Expect(k8sClient.Status().Update(testCtx, current)).To(Succeed())

		// Only the Pure entry is gone: VAST stays registered, so the "no vendor
		// provisioner configured" early return does not apply.
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast-primary": NewMockVendorProvisioner()}

		result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(vastNFSReasonCreateOutcomeUnknown),
			"a missing registry entry must not replace the create checkpoint")

		// Deletion must still honor that checkpoint instead of dropping the
		// finalizer over a filesystem the earlier create may have made.
		Expect(k8sClient.Delete(testCtx, updated)).To(Succeed())
		Expect(reconcileVolume()).To(Succeed()) // phase transition to Deleting
		Expect(reconcileVolume()).To(Succeed()) // checkpoint blocks finalizer removal
		still := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, still)).To(Succeed())
		Expect(still.Finalizers).To(ContainElement(osacVolumeFinalizer))
		blocked := vendorProvisionedCondition()
		Expect(blocked).NotTo(BeNil())
		Expect(blocked.Reason).To(Equal(vastNFSReasonCleanupBlocked))
	})

	It("requeues a create checkpoint when no provisioner is configured at all", func() {
		// An empty registry has nothing to look up, so the missing-provider
		// branch never runs. A checkpoint that may already hold array state must
		// still be retried instead of waiting for an unrelated event.
		reconciler.VendorProvisioners = nil

		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		current.Status.Provider = storageProviderPure
		current.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		setVendorProvisionedCondition(&current.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCreateOutcomeUnknown, "Pure has not returned a definitive result for this volume; the operator will retry.")
		Expect(k8sClient.Status().Update(testCtx, current)).To(Succeed())

		result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(vastNFSReasonCreateOutcomeUnknown))
	})
})
