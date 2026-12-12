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

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// Pure FlashBlade integration tests verify Volume CR reconciliation with PureVendorProvisioner.
// Uses envtest for CRD validation and status updates, with a fake CSI client for vendor calls.
var _ = Describe("PureVendorProvisioner Integration", func() {
	const (
		testNamespace = "default"
		configNS      = "osac-system"
		tenantName    = "acme"
		providerName  = "pure-primary"
	)

	var (
		reconciler  *VolumeReconciler
		pureSecret  *corev1.Secret
		fakePureCSI *fakeCSIClient
		testCtx     context.Context
		vol         *osacv1alpha1.Volume
		provisioner *PureVendorProvisioner
	)

	BeforeEach(func() {
		testCtx = context.TODO()

		// Create osac-system namespace if it doesn't exist
		ns := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: configNS},
		}
		err := k8sClient.Create(testCtx, ns)
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Fail("Failed to create namespace: " + err.Error())
		}

		// Create hub Secret with Pure FlashBlade configuration
		pureSecret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pure-tenant-config-" + tenantName,
				Namespace: configNS,
			},
			Data: map[string][]byte{
				pureSecretKeyRealmName:             []byte("danni-test-1"),
				pureSecretKeyNFSServer:             []byte("nfs-server"),
				pureSecretKeyNFSPolicy:             []byte("export-policy"),
				pureSecretKeyCSIControllerEndpoint: []byte("pure-csi-abc123.osac-csi-backends.svc:50051"),
				pureSecretKeyTenantUIDHash:         []byte("abc123"),
			},
		}
		Expect(k8sClient.Create(testCtx, pureSecret)).To(Succeed())

		// Create PureVendorProvisioner wired to fake CSI client
		fakePureCSI = &fakeCSIClient{
			createResp: &csi.CreateVolumeResponse{
				Volume: &csi.Volume{VolumeId: "pure-vol-123"},
			},
		}
		provisioner = &PureVendorProvisioner{
			reader:          k8sClient,
			configNamespace: configNS,
			dial: func(_ context.Context, _ string) (vendorCSIClient, func() error, error) {
				return fakePureCSI, func() error { return nil }, nil
			},
		}

		// Create Volume reconciler with Pure provisioner registered
		reconciler = &VolumeReconciler{
			Client:          k8sClient,
			Scheme:          k8sClient.Scheme(),
			mgr:             testMcManager,
			VolumeNamespace: testNamespace,
			VendorProvisioners: VendorProvisionerRegistry{
				providerName: provisioner,
			},
		}

		// Base Volume CR template
		vol = &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pure-vol",
				Namespace: testNamespace,
				Annotations: map[string]string{
					osacTenantKey: tenantName,
				},
			},
			Spec: osacv1alpha1.VolumeSpec{
				StorageTier: "gold",
				SizeGiB:     20,
				AccessMode:  osacv1alpha1.VolumeAccessModeReadWriteMany,
			},
		}
	})

	AfterEach(func() {
		// Clean up Volume. Re-read through RetryOnConflict so a stale copy
		// cannot leave the retained test-pure-vol behind for the next spec.
		volKey := types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}
		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			existingVol := &osacv1alpha1.Volume{}
			if err := k8sClient.Get(testCtx, volKey, existingVol); err != nil {
				return client.IgnoreNotFound(err)
			}
			existingVol.Finalizers = nil
			return k8sClient.Update(testCtx, existingVol)
		})).To(Succeed())
		existingVol := &osacv1alpha1.Volume{}
		err := k8sClient.Get(testCtx, volKey, existingVol)
		if err == nil {
			Expect(client.IgnoreNotFound(k8sClient.Delete(testCtx, existingVol))).To(Succeed())
		} else if !apierrors.IsNotFound(err) {
			Expect(err).ToNot(HaveOccurred())
		}

		// Clean up Secret
		secretKey := types.NamespacedName{Name: pureSecret.Name, Namespace: pureSecret.Namespace}
		existingSecret := &corev1.Secret{}
		err = k8sClient.Get(testCtx, secretKey, existingSecret)
		if err == nil {
			Expect(client.IgnoreNotFound(k8sClient.Delete(testCtx, existingSecret))).To(Succeed())
		} else if !apierrors.IsNotFound(err) {
			Expect(err).ToNot(HaveOccurred())
		}
		// Note: Don't delete osac-system namespace - it's shared across test suite
	})

	// stampProviderProtocol simulates fulfillment-service stamping status.provider
	// and status.protocol after Volume creation.
	stampProviderProtocol := func(v *osacv1alpha1.Volume, provider string, protocol osacv1alpha1.VolumeProtocol) {
		fresh := &osacv1alpha1.Volume{}
		ExpectWithOffset(1, k8sClient.Get(testCtx, types.NamespacedName{Name: v.Name, Namespace: v.Namespace}, fresh)).To(Succeed())
		fresh.Status.Provider = provider
		fresh.Status.Protocol = protocol
		ExpectWithOffset(1, k8sClient.Status().Update(testCtx, fresh)).To(Succeed())
	}

	Context("Volume CR reconciliation flow", func() {
		It("should reconcile NFS volume creation successfully", func() {
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolNFS)

			// First reconcile: adds finalizer
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile: calls CreateVolume
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify Volume status updated
			updated := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
			Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
			Expect(updated.Status.VendorVolumeID).To(Equal("pure-vol-123"))

			// Verify Ready condition
			readyCond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
			Expect(readyCond).ToNot(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))

			// Verify CSI CreateVolume request parameters
			req := fakePureCSI.createReq
			Expect(req.GetParameters()["backend"]).To(Equal("pure_file"))
			Expect(req.GetParameters()["pure_nfs_server"]).To(Equal("nfs-server"))
			Expect(req.GetParameters()["pure_nfs_policy"]).To(Equal("export-policy"))
			Expect(req.GetParameters()["pure_fb_hard_limit_enabled"]).To(Equal("true"))

			// No per-request secrets
			Expect(req.GetSecrets()).To(BeEmpty())

			// Verify NFS volume capability
			cap := req.GetVolumeCapabilities()[0]
			Expect(cap.GetMount()).ToNot(BeNil())
			Expect(cap.GetMount().GetFsType()).To(Equal("nfs"))
			Expect(cap.GetAccessMode().GetMode()).To(Equal(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER))
		})

		It("should reject Block protocol volumes", func() {
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolBlock)

			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile attempts provisioning
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify Volume enters Failed phase with error condition
			updated := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
			Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))

			readyCond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
			Expect(readyCond).ToNot(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCond.Message).To(ContainSubstring("NFS"))
		})

		It("should handle missing hub Secret gracefully", func() {
			// Delete the hub Secret
			Expect(k8sClient.Delete(testCtx, pureSecret)).To(Succeed())

			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolNFS)

			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile attempts provisioning
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify error condition
			updated := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
			Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))

			readyCond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
			Expect(readyCond).ToNot(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
		})

		It("should propagate vendor CSI errors to Volume status", func() {
			fakePureCSI.createErr = errors.New("FlashBlade quota exceeded")

			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolNFS)

			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile attempts provisioning
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify error propagated to status
			updated := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
			Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))

			readyCond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
			Expect(readyCond).ToNot(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCond.Message).To(ContainSubstring("quota exceeded"))
		})
	})

	Context("Volume deletion flow", func() {
		It("should delete volume and remove finalizer", func() {
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolNFS)

			// Reconcile to provision
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify volume created
			provisioned := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, provisioned)).To(Succeed())
			Expect(provisioned.Status.VendorVolumeID).To(Equal("pure-vol-123"))

			// Delete Volume
			Expect(k8sClient.Delete(testCtx, provisioned)).To(Succeed())

			// Reconcile deletion (first reconcile handles deletion and removes finalizer)
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile completes the deletion
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify CSI DeleteVolume called
			Expect(fakePureCSI.deleteReq).ToNot(BeNil())
			Expect(fakePureCSI.deleteReq.GetVolumeId()).To(Equal("pure-vol-123"))
			Expect(fakePureCSI.deleteReq.GetSecrets()).To(BeEmpty())

			// Third reconcile removes the finalizer from the Deleted volume
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify the Volume is actually gone, not merely absent from output
			deleted := &osacv1alpha1.Volume{}
			err = k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, deleted)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected Volume to be deleted, got %v", err)
		})

		It("should treat NotFound delete errors as success", func() {
			fakePureCSI.deleteErr = grpcstatus.Error(codes.NotFound, "volume already deleted")

			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol, providerName, osacv1alpha1.VolumeProtocolNFS)

			// Reconcile to provision
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Delete Volume
			provisioned := &osacv1alpha1.Volume{}
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, provisioned)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, provisioned)).To(Succeed())

			// Reconcile deletion - should succeed despite NotFound (first reconcile)
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Second reconcile completes the deletion
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Third reconcile removes the finalizer from the Deleted volume
			_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}},
			})
			Expect(err).ToNot(HaveOccurred())

			// Verify the Volume is actually gone, not merely absent from output
			deleted := &osacv1alpha1.Volume{}
			err = k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, deleted)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected Volume to be deleted, got %v", err)
		})
	})
})
