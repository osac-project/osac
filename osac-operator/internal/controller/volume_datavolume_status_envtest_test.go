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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// The hub is the Envtest API server (real status-subresource writes); the VM
// target cluster is a fake client. DataVolume phases are injected as fixture
// status — no CDI import runs and nothing is awaited.

var _ = Describe("VolumeReconciler DataVolume status", func() {
	const (
		volID   = "vol-status-1"
		vmNs    = "vm-ns"
		diskKey = "boot"
	)

	var (
		target  client.Client
		vol     *osacv1alpha1.Volume
		testCtx = context.TODO()
	)

	newReconciler := func() *VolumeReconciler {
		return &VolumeReconciler{
			Client:          k8sClient,
			mgr:             newRemoteTestMcManager(target),
			targetCluster:   "remote",
			VolumeNamespace: "default",
		}
	}

	reconcileVolume := func(r *VolumeReconciler) ctrl.Result {
		result, err := r.Reconcile(testCtx, storageReconcileRequest(client.ObjectKeyFromObject(vol)))
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return result
	}

	fetchVolume := func() *osacv1alpha1.Volume {
		fresh := &osacv1alpha1.Volume{}
		ExpectWithOffset(1, k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), fresh)).To(Succeed())
		return fresh
	}

	targetDataVolume := func(phase cdiv1.DataVolumePhase, conditions ...cdiv1.DataVolumeCondition) *cdiv1.DataVolume {
		return &cdiv1.DataVolume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ci-vm-status-1-" + diskKey,
				Namespace: vmNs,
				Annotations: map[string]string{
					dataVolumeStorageVolumeIDAnnotation: volID,
				},
			},
			Status: cdiv1.DataVolumeStatus{Phase: phase, Conditions: conditions},
		}
	}

	BeforeEach(func() {
		cdiScheme := runtime.NewScheme()
		Expect(cdiv1.AddToScheme(cdiScheme)).To(Succeed())
		target = fake.NewClientBuilder().
			WithScheme(cdiScheme).
			WithStatusSubresource(&cdiv1.DataVolume{}).
			Build()

		vol = &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "owned-vol",
				Namespace: "default",
				Labels:    map[string]string{osacVolumeIDLabel: volID},
			},
			Spec: osacv1alpha1.VolumeSpec{
				StorageTier:     "gold",
				SizeGiB:         10,
				AccessMode:      osacv1alpha1.VolumeAccessModeReadWriteOnce,
				ComputeInstance: &osacv1alpha1.ComputeInstanceLocalReference{ID: "vm-status-1"},
				DiskKey:         diskKey,
			},
		}
	})

	// deleteVolumeFixture removes a Volume CR, clearing finalizers first so
	// the delete completes. Cleanup failures fail the test instead of
	// leaking a terminating fixture into the next spec.
	deleteVolumeFixture := func(key types.NamespacedName) {
		existing := &osacv1alpha1.Volume{}
		err := k8sClient.Get(testCtx, key, existing)
		if apierrors.IsNotFound(err) {
			return
		}
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		if existing.DeletionTimestamp.IsZero() {
			existing.Finalizers = nil
			ExpectWithOffset(1, k8sClient.Update(testCtx, existing)).To(Succeed())
			ExpectWithOffset(1, k8sClient.Delete(testCtx, existing)).To(Succeed())
			return
		}
		// A terminating object disappears once its finalizers are cleared;
		// no separate Delete is needed or possible.
		existing.Finalizers = nil
		ExpectWithOffset(1, k8sClient.Update(testCtx, existing)).To(Succeed())
	}

	AfterEach(func() {
		deleteVolumeFixture(client.ObjectKeyFromObject(vol))
	})

	createOwnedVolume := func(vmNamespace string) {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		if vmNamespace != "" {
			fresh := fetchVolume()
			fresh.Status.VMNamespace = vmNamespace
			Expect(k8sClient.Status().Update(testCtx, fresh)).To(Succeed())
		}
	}

	It("sets Progressing when picking up the Volume CR", func() {
		createOwnedVolume("")

		reconcileVolume(newReconciler())

		updated := fetchVolume()
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.StateTransitionTime).NotTo(BeNil())
	})

	It("stays Progressing while the DataVolume does not exist yet", func() {
		createOwnedVolume(vmNs)

		reconcileVolume(newReconciler())

		updated := fetchVolume()
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
	})

	It("stays Progressing when the DataVolume belongs to another volume", func() {
		createOwnedVolume(vmNs)
		foreign := targetDataVolume(cdiv1.Succeeded)
		foreign.Annotations[dataVolumeStorageVolumeIDAnnotation] = "vol-somebody-else"
		Expect(target.Create(testCtx, foreign)).To(Succeed())

		reconcileVolume(newReconciler())

		Expect(fetchVolume().Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
	})

	DescribeTable("maps the DataVolume phase onto the Volume CR",
		func(dv *cdiv1.DataVolume, wantPhase osacv1alpha1.VolumePhaseType, wantMessage string) {
			createOwnedVolume(vmNs)
			Expect(target.Create(testCtx, dv)).To(Succeed())

			reconcileVolume(newReconciler())

			updated := fetchVolume()
			Expect(updated.Status.Phase).To(Equal(wantPhase))
			condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionDataVolumeProvisioned))
			ExpectWithOffset(1, condition).NotTo(BeNil())
			if wantMessage != "" {
				ExpectWithOffset(1, condition.Message).To(ContainSubstring(wantMessage))
			}
		},
		Entry("import in progress",
			func() *cdiv1.DataVolume {
				return targetDataVolume(cdiv1.ImportInProgress,
					cdiv1.DataVolumeCondition{Reason: "ImportInProgress", Message: "importing 42%"})
			}(),
			osacv1alpha1.VolumePhaseProgressing, "importing 42%"),
		Entry("wait for first consumer",
			targetDataVolume(cdiv1.WaitForFirstConsumer),
			osacv1alpha1.VolumePhaseProgressing, ""),
		Entry("succeeded",
			targetDataVolume(cdiv1.Succeeded),
			osacv1alpha1.VolumePhaseReady, ""),
		Entry("failed with the DataVolume condition detail",
			func() *cdiv1.DataVolume {
				return targetDataVolume(cdiv1.Failed,
					cdiv1.DataVolumeCondition{Reason: "Unauthorized", Message: "registry denied"})
			}(),
			osacv1alpha1.VolumePhaseFailed, "registry denied"),
		Entry("unlisted phase surfaces the raw name",
			targetDataVolume(cdiv1.PendingPopulation),
			osacv1alpha1.VolumePhaseProgressing, "PendingPopulation"),
	)

	It("records Ready directly when the import finished before pickup", func() {
		createOwnedVolume(vmNs)
		Expect(target.Create(testCtx, targetDataVolume(cdiv1.Succeeded))).To(Succeed())

		reconcileVolume(newReconciler())

		updated := fetchVolume()
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.StateTransitionTime).NotTo(BeNil())
	})

	It("keeps observing on later reconciles", func() {
		createOwnedVolume(vmNs)
		Expect(target.Create(testCtx, targetDataVolume(cdiv1.ImportInProgress))).To(Succeed())

		r := newReconciler()
		reconcileVolume(r)
		Expect(fetchVolume().Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))

		stored := &cdiv1.DataVolume{}
		Expect(target.Get(testCtx, types.NamespacedName{Name: "ci-vm-status-1-" + diskKey, Namespace: vmNs}, stored)).To(Succeed())
		stored.Status.Phase = cdiv1.Succeeded
		Expect(target.Status().Update(testCtx, stored)).To(Succeed())

		reconcileVolume(r)
		Expect(fetchVolume().Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
	})

	It("requeues a progressing volume until it reaches a terminal phase", func() {
		createOwnedVolume(vmNs)
		Expect(target.Create(testCtx, targetDataVolume(cdiv1.ImportInProgress))).To(Succeed())

		r := newReconciler()
		Expect(reconcileVolume(r).RequeueAfter).To(Equal(dataVolumeObservationInterval))

		stored := &cdiv1.DataVolume{}
		Expect(target.Get(testCtx, types.NamespacedName{Name: "ci-vm-status-1-" + diskKey, Namespace: vmNs}, stored)).To(Succeed())
		stored.Status.Phase = cdiv1.Succeeded
		Expect(target.Status().Update(testCtx, stored)).To(Succeed())

		Expect(reconcileVolume(r).RequeueAfter).To(BeZero())
		Expect(fetchVolume().Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
	})

	It("marks a deleting owned volume as Deleting", func() {
		createOwnedVolume(vmNs)
		fresh := fetchVolume()
		fresh.Finalizers = []string{osacVolumeFinalizer}
		Expect(k8sClient.Update(testCtx, fresh)).To(Succeed())
		Expect(k8sClient.Delete(testCtx, fresh)).To(Succeed())

		reconcileVolume(newReconciler())

		updated := fetchVolume()
		Expect(updated.DeletionTimestamp).NotTo(BeNil())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseDeleting))
	})

	It("does not rewrite the Deleting phase on repeated reconciles", func() {
		createOwnedVolume(vmNs)
		fresh := fetchVolume()
		fresh.Finalizers = []string{osacVolumeFinalizer}
		Expect(k8sClient.Update(testCtx, fresh)).To(Succeed())
		Expect(k8sClient.Delete(testCtx, fresh)).To(Succeed())

		r := newReconciler()
		reconcileVolume(r)
		stamped := fetchVolume().Status.StateTransitionTime

		reconcileVolume(r)
		Expect(fetchVolume().Status.Phase).To(Equal(osacv1alpha1.VolumePhaseDeleting))
		Expect(fetchVolume().Status.StateTransitionTime).To(Equal(stamped))
	})

	It("maps a DataVolume event to the owning Volume CR", func() {
		createOwnedVolume(vmNs)
		other := &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-vol",
				Namespace: "default",
				Labels:    map[string]string{osacVolumeIDLabel: "vol-status-2"},
			},
			Spec: osacv1alpha1.VolumeSpec{
				StorageTier:     "gold",
				SizeGiB:         10,
				AccessMode:      osacv1alpha1.VolumeAccessModeReadWriteOnce,
				ComputeInstance: &osacv1alpha1.ComputeInstanceLocalReference{ID: "vm-status-2"},
				DiskKey:         diskKey,
			},
		}
		Expect(k8sClient.Create(testCtx, other)).To(Succeed())
		fresh := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(other), fresh)).To(Succeed())
		fresh.Status.VMNamespace = "other-ns"
		Expect(k8sClient.Status().Update(testCtx, fresh)).To(Succeed())
		DeferCleanup(func() {
			deleteVolumeFixture(client.ObjectKeyFromObject(other))
		})

		requests := newReconciler().mapDataVolumeToVolume(testCtx, targetDataVolume(cdiv1.Succeeded))

		Expect(requests).To(HaveLen(1))
		Expect(requests[0].NamespacedName).To(Equal(types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}))
	})

	It("does not map a DataVolume event to ownerless volumes", func() {
		createOwnedVolume(vmNs)
		ownerless := &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "caas-vol",
				Namespace: "default",
				Labels:    map[string]string{osacVolumeIDLabel: "vol-status-3"},
			},
			Spec: osacv1alpha1.VolumeSpec{
				StorageTier: "gold",
				SizeGiB:     10,
				AccessMode:  osacv1alpha1.VolumeAccessModeReadWriteOnce,
			},
		}
		Expect(k8sClient.Create(testCtx, ownerless)).To(Succeed())
		fresh := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(ownerless), fresh)).To(Succeed())
		fresh.Status.VMNamespace = vmNs
		Expect(k8sClient.Status().Update(testCtx, fresh)).To(Succeed())
		DeferCleanup(func() {
			deleteVolumeFixture(client.ObjectKeyFromObject(ownerless))
		})

		requests := newReconciler().mapDataVolumeToVolume(testCtx, targetDataVolume(cdiv1.Succeeded))

		Expect(requests).To(HaveLen(1))
		Expect(requests[0].NamespacedName).To(Equal(types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}))
	})

	It("reports the fetch error and persists the pickup when the target cluster is unreachable", func() {
		createOwnedVolume(vmNs)
		unreachable := fake.NewClientBuilder().
			WithScheme(target.Scheme()).
			WithStatusSubresource(&cdiv1.DataVolume{}).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
					return errors.New("target cluster unreachable")
				},
			}).Build()
		r := &VolumeReconciler{
			Client:          k8sClient,
			mgr:             newRemoteTestMcManager(unreachable),
			targetCluster:   "remote",
			VolumeNamespace: "default",
		}

		_, err := r.Reconcile(testCtx, storageReconcileRequest(client.ObjectKeyFromObject(vol)))
		Expect(err).To(MatchError(ContainSubstring("target cluster unreachable")))

		// The pickup is persisted: the operator holds the volume and is
		// retrying, so fulfillment reports CREATING while the target is
		// unreachable, not PENDING.
		updated := fetchVolume()
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.StateTransitionTime).NotTo(BeNil())
	})
})
