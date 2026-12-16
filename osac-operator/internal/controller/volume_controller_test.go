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
	"encoding/json"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type routeValidatingTestProvisioner struct {
	VendorProvisioner
	routeErr error
}

func (p *routeValidatingTestProvisioner) ValidateRoute(string, osacv1alpha1.VolumeProtocol) error {
	return p.routeErr
}

var _ = Describe("VolumeReconciler", func() {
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

	// stampProviderProtocol simulates the fulfillment-service stamping
	// status.provider and status.protocol on the Volume CR after creation.
	stampProviderProtocol := func(v *osacv1alpha1.Volume) {
		fresh := &osacv1alpha1.Volume{}
		ExpectWithOffset(1, k8sClient.Get(testCtx, types.NamespacedName{Name: v.Name, Namespace: v.Namespace}, fresh)).To(Succeed())
		fresh.Status.Provider = "vast-primary"
		fresh.Status.Protocol = osacv1alpha1.VolumeProtocolBlock
		ExpectWithOffset(1, k8sClient.Status().Update(testCtx, fresh)).To(Succeed())
	}

	AfterEach(func() {
		volKey := types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}
		existingVol := &osacv1alpha1.Volume{}
		if err := k8sClient.Get(testCtx, volKey, existingVol); err == nil {
			existingVol.Finalizers = nil
			_ = k8sClient.Update(testCtx, existingVol)
			_ = k8sClient.Delete(testCtx, existingVol)
		}
	})

	DescribeTable("adds the TopoLVM watch only when an LVMS provisioner is registered",
		func(provisioners VendorProvisionerRegistry, expected bool) {
			reconciler.VendorProvisioners = provisioners
			Expect(reconciler.hasLVMSProvisioner()).To(Equal(expected))
		},
		Entry("no vendor provisioners", VendorProvisionerRegistry{}, false),
		Entry("a network provider only", VendorProvisionerRegistry{"vast-primary": NewMockVendorProvisioner()}, false),
		Entry("LVMS registered", VendorProvisionerRegistry{lvmsProvider: NewLvmsVendorProvisioner(nil, nil)}, true),
		Entry("LVMS entry without an implementation", VendorProvisionerRegistry{lvmsProvider: nil}, false),
	)

	It("should add finalizer on first reconcile", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
	})

	It("should ignore unmanaged volumes", func() {
		vol.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(BeEmpty())
		Expect(updated.Status.Phase).To(BeEmpty())
	})

	It("should persist pending vendor state and requeue", func() {
		mockProv.Pending = true
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.VendorContext).To(Equal(map[string]string{"pending": "true"}))
		Expect(updated.Status.VendorVolumeID).To(BeEmpty())
	})

	It("should reach Ready on first reconcile when the mock provisioner succeeds", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		// Phase should be Ready because the mock provisioner succeeds immediately
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
	})

	DescribeTable("rejects invalid vendor responses before Ready", func(response VendorCreateVolumeResponse, message string) {
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = response
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).NotTo(HaveOccurred())
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		Expect(updated.Status.VendorVolumeID).To(BeEmpty())
		Expect(updated.Status.Conditions[0].Message).To(ContainSubstring(message))
	},
		Entry("empty ID", VendorCreateVolumeResponse{Protocol: "Block"}, "empty volume ID"),
	)

	It("accepts an NFS vendor response without making it billable", func() {
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "vendor-nfs", Protocol: "NFS"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast-primary"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).NotTo(HaveOccurred())
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.Protocol).To(Equal(osacv1alpha1.VolumeProtocolNFS))
	})

	It("rejects a vendor identity replacement", func() {
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "vendor-new", Protocol: "Block"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		current.Status.VendorVolumeID = "vendor-old"
		current.Status.Phase = osacv1alpha1.VolumePhaseProgressing
		Expect(k8sClient.Status().Update(testCtx, current)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		Expect(current.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		Expect(current.Status.VendorVolumeID).To(Equal("vendor-old"))
	})

	It("should provision volume and set status fields on success", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// A single reconcile adds the finalizer and provisions to Ready:
		// handleUpdate adds the finalizer, then falls through to
		// handleProvisioning in the same pass.
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		// A second reconcile is idempotent (phase is already Ready).
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())

		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.VendorVolumeID).To(HavePrefix("mock-"))
		Expect(updated.Status.Provider).To(Equal("vast-primary"))
		Expect(updated.Status.Protocol).To(Equal(osacv1alpha1.VolumeProtocolBlock))
		Expect(mockProv.CreateCallCount()).To(BeNumerically(">=", 1))

		cond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(cond).ToNot(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("Provisioned"))
	})

	It("should retry a conflicting status update without re-provisioning", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		reconciler.Client = &conflictOnceStatusClient{Client: k8sClient}

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.VendorVolumeID).To(Equal("mock-1"))
		Expect(mockProv.CreateCallCount()).To(Equal(int64(1)))
	})

	It("preserves vendor state persisted during a conflicting status update", func() {
		mockProv.Pending = true
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)
		reconciler.Client = &conflictOnceStatusClient{
			Client: k8sClient,
			beforeConflict: func(ctx context.Context, obj client.Object) {
				current := &osacv1alpha1.Volume{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), current)).To(Succeed())
				current.Status.VendorContext = map[string]string{"pending": "newer"}
				Expect(k8sClient.Status().Update(ctx, current)).To(Succeed())
			},
		}

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(vol),
		}})
		Expect(err).To(HaveOccurred())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), current)).To(Succeed())
		Expect(current.Status.VendorContext).To(Equal(map[string]string{"pending": "newer"}))
	})

	DescribeTable("refuses a provisioning result for a changed Volume lifecycle", func(recreate bool) {
		mockProv.Pending = true
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)
		reconciler.Client = &conflictOnceStatusClient{
			Client: k8sClient,
			beforeConflict: func(ctx context.Context, obj client.Object) {
				current := &osacv1alpha1.Volume{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), current)).To(Succeed())
				if recreate {
					current.Finalizers = nil
					Expect(k8sClient.Update(ctx, current)).To(Succeed())
				}
				Expect(k8sClient.Delete(ctx, current)).To(Succeed())
				if recreate {
					replacement := &osacv1alpha1.Volume{
						ObjectMeta: metav1.ObjectMeta{Name: vol.Name, Namespace: vol.Namespace},
						Spec:       vol.Spec,
					}
					Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
					stampProviderProtocol(replacement)
				}
			},
		}

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(vol),
		}})
		Expect(err).To(HaveOccurred())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), current)).To(Succeed())
		Expect(current.Status.VendorContext).To(BeEmpty())
		if recreate {
			Expect(current.UID).NotTo(Equal(vol.UID))
		} else {
			Expect(current.DeletionTimestamp.IsZero()).To(BeFalse())
		}
	},
		Entry("deletion starts during provisioning", false),
		Entry("a same-name resource has a different UID", true),
	)

	It("should set phase to Failed when vendor provisioning fails", func() {
		mockProv.CreateErr = fmt.Errorf("vendor array unreachable")

		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// A single reconcile adds the finalizer and attempts provisioning,
		// which fails and transitions the phase to Failed (no error returned;
		// the failure is recorded in the condition).
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())

		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))

		cond := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(cond).ToNot(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("ProvisioningFailed"))
		Expect(cond.Message).To(ContainSubstring("vendor array unreachable"))
	})

	It("does not auto-retry provisioning once Failed (terminal phase)", func() {
		mockProv.CreateErr = fmt.Errorf("vendor array unreachable")

		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// First reconcile provisions, fails, and lands in Failed.
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		countAfterFailure := mockProv.CreateCallCount()

		// Clear the vendor error: a later reconcile must NOT retry provisioning,
		// because Failed is terminal (recovery requires recreating the Volume).
		mockProv.CreateErr = nil
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		Expect(mockProv.CreateCallCount()).To(Equal(countAfterFailure))
	})

	It("should not re-provision when already Ready", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// Reconcile until Ready
		for range 3 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		countBefore := mockProv.CreateCallCount()

		// One more reconcile should be a no-op
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(mockProv.CreateCallCount()).To(Equal(countBefore))
	})

	It("should handle deletion with vendor deprovisioning", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// Reconcile to Ready
		for range 3 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		// Delete
		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(mockProv.DeleteCallCount()).To(BeNumerically(">=", 1))

		// Volume should be gone after finalizer removal
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).ToNot(HaveOccurred())
		deleted := &osacv1alpha1.Volume{}
		err = k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, deleted)
		Expect(errors.IsNotFound(err)).To(BeTrue())
	})

	It("should return error and keep finalizer when vendor deprovisioning fails", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// Reconcile to Ready
		for range 3 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		// Inject vendor delete failure
		mockProv.DeleteErr = fmt.Errorf("storage array unavailable")

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).To(HaveOccurred())

		// Finalizer must still be present — the volume was not deprovisioned
		still := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, still)).To(Succeed())
		Expect(still.Finalizers).To(ContainElement(osacVolumeFinalizer))
		// Phase must be Deleting so the feedback controller syncs VOLUME_STATE_DELETING
		Expect(still.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseDeleting))
	})

	It("should keep finalizer when provisioned but no VendorProvisioner is configured", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// Reconcile to Ready so the volume has a VendorVolumeID.
		for range 3 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		// Simulate a misconfigured restart: provisioner is gone but the volume
		// was already provisioned on the array.
		reconciler.VendorProvisioners = nil

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		// Must error and retain the finalizer so the backend volume is not leaked.
		Expect(err).To(HaveOccurred())

		still := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, still)).To(Succeed())
		Expect(still.Finalizers).To(ContainElement(osacVolumeFinalizer))
	})

	It("should pass tenant, tier, protocol, and provider through to the vendor create request", func() {
		// The controller derives the vendor create request from the CR: tenant
		// from the annotation, tier from the spec, provider/protocol from the
		// status stamped by fulfillment-service. A regression that drops or
		// mis-maps any of these would silently provision on the wrong
		// provider/tenant, so assert every field the controller populates.
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		vol.Spec.Topology = &osacv1alpha1.VolumeTopology{
			Segments: map[string]string{"osac.io/node": "worker-1"},
		}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		// Stamp the provider/protocol that fulfillment-service resolves before
		// the operator provisions.
		vol.Status.Provider = "vast-primary"
		vol.Status.Protocol = osacv1alpha1.VolumeProtocolBlock
		Expect(k8sClient.Status().Update(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		Expect(mockProv.CreateCallCount()).To(BeNumerically(">=", 1))
		req := mockProv.LastCreateReq
		Expect(req.Name).To(Equal("test-vol"))
		Expect(req.Provider).To(Equal("vast-primary"))
		Expect(req.Tenant).To(Equal("acme"))
		Expect(req.Tier).To(Equal("gold"))
		Expect(req.SizeGiB).To(Equal(int64(100)))
		Expect(req.AccessMode).To(Equal(osacv1alpha1.VolumeAccessModeReadWriteOnce))
		Expect(req.Protocol).To(Equal(osacv1alpha1.VolumeProtocolBlock))
		Expect(req.Topology.Segments).To(Equal(map[string]string{"osac.io/node": "worker-1"}))
	})

	It("uses SecretsService preparation for endpoint-only VAST NFS create and delete", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		secrets := &preparationTestSecrets{items: []*privatev1.Secret{{
			Id:       "secret-a",
			Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "acme--vast-east"}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
		}}}
		reconciler.TiersClient = &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		reconciler.BackendsClient = &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{
				"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east"),
			},
			calls: make(map[string]int),
		}
		reconciler.SecretsClient = secrets
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "vast-nfs-volume-1", Protocol: "NFS"}

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		Expect(reconcileCurrent().RequeueAfter).To(Equal(statusStampPollInterval))
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateStarted"))
		Expect(mockProv.CreateCallCount()).To(BeZero())

		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.VendorVolumeID).To(Equal("vast-nfs-volume-1"))
		Expect(mockProv.CreateCallCount()).To(Equal(int64(1)))
		Expect(mockProv.LastCreateReq.VASTNFSConfig).NotTo(BeNil())
		Expect(mockProv.LastCreateReq.VASTNFSConfig.NFSAddress).To(Equal("acme-nfs.example.com"))
		Expect(mockProv.LastCreateReq.VASTNFSConfig.StorageTenant).To(Equal("acme-on-vast"))
		serializedStatus, err := json.Marshal(updated.Status)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(serializedStatus)).NotTo(ContainSubstring("prepared-password"))

		Expect(k8sClient.Delete(testCtx, updated)).To(Succeed())
		// First delete pass records Deleting; the next pass calls the vendor.
		reconcileCurrent()
		reconcileCurrent()
		Expect(mockProv.DeleteCallCount()).To(Equal(int64(1)))
		Expect(mockProv.LastDeleteReq.VendorVolumeID).To(Equal("vast-nfs-volume-1"))
		Expect(mockProv.LastDeleteReq.VASTNFSConfig).NotTo(BeNil())
		Expect(mockProv.LastDeleteReq.VASTNFSConfig.StorageTenant).To(Equal("acme-on-vast"))
	})

	It("explains and retries deletion when VAST NFS preparation is missing", func() {
		recorder := events.NewFakeRecorder(10)
		reconciler.Recorder = recorder
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		vol.Finalizers = []string{osacVolumeFinalizer}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		stamped.Status.Phase = osacv1alpha1.VolumePhaseReady
		stamped.Status.VendorVolumeID = "vast-nfs-volume-1"
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		reconciler.TiersClient = &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		reconciler.BackendsClient = &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{
				"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east"),
			},
			calls: make(map[string]int),
		}
		reconciler.SecretsClient = &preparationTestSecrets{}
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
		request := mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}}
		_, err := reconciler.Reconcile(testCtx, request)
		Expect(err).NotTo(HaveOccurred()) // records the Deleting phase

		result, err := reconciler.Reconcile(testCtx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVASTNFSPreparationReady))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(vastNFSReasonPreparationMissingDuringDelete))
		Expect(condition.Message).To(ContainSubstring("Recreate the tenant/backend Secret"))
		Expect(recorder.Events).To(Receive(And(
			ContainSubstring("Warning PreparationMissingDuringDelete"),
			ContainSubstring("Recreate the tenant/backend Secret"),
		)))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("reports invalid VAST NFS cleanup configuration and retains the finalizer", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		vol.Finalizers = []string{osacVolumeFinalizer}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		stamped.Status.Phase = osacv1alpha1.VolumePhaseReady
		stamped.Status.VendorVolumeID = "vast-nfs-volume-1"
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		backend := endpointOnlyVASTBackend("backend-a", "vast-east")
		backend.GetSpec().SetCredentials(privatev1.StorageBackendCredentials_builder{Username: "legacy-admin"}.Build())
		reconciler.TiersClient = &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		reconciler.BackendsClient = &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{"backend-a": backend},
			calls: make(map[string]int),
		}
		reconciler.SecretsClient = &preparationTestSecrets{}
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
		request := mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}}
		_, err := reconciler.Reconcile(testCtx, request)
		Expect(err).NotTo(HaveOccurred()) // records the Deleting phase
		result, err := reconciler.Reconcile(testCtx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(vastNFSRetryInterval))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(vastNFSReasonDeletionConfigInvalid))
		Expect(condition.Message).To(ContainSubstring("backend-wide credentials"))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("checks the VAST NFS route before recording a possible create", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		tiers := &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		backends := &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{
				"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east"),
			},
			calls: make(map[string]int),
		}
		secrets := &preparationTestSecrets{items: []*privatev1.Secret{{
			Id:       "secret-a",
			Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "acme--vast-east"}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
		}}}
		reconciler.TiersClient = tiers
		reconciler.BackendsClient = backends
		reconciler.SecretsClient = secrets
		routeProvider := &routeValidatingTestProvisioner{
			VendorProvisioner: mockProv,
			routeErr:          ErrVendorControllerEndpointNotConfigured,
		}
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": routeProvider}

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		Expect(tiers.listCalls).To(BeEmpty(), "route validation should happen before the remote tier lookup")
		Expect(backends.calls["backend-a"]).To(BeZero(), "route validation should happen before the remote backend lookup")
		Expect(secrets.listCalls).To(BeZero(), "route validation should happen before the SecretsService lookup")
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(vastNFSReasonVendorControllerNotConfigured))
		Expect(vastNFSCreateMayHaveReachedVendor(updated)).To(BeFalse())
		Expect(mockProv.CreateCallCount()).To(BeZero())

		setVendorProvisionedCondition(&updated.Status.Conditions, metav1.ConditionFalse, "CreateStarted",
			"VAST NFS create may have started; the operator will retry with the same volume name.")
		Expect(k8sClient.Status().Update(testCtx, updated)).To(Succeed())
		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateStarted"), "a missing route must not erase evidence of a possibly accepted create")
		Expect(mockProv.CreateCallCount()).To(BeZero())

		routeProvider.routeErr = nil
		mockProv.CreateErr = grpcstatus.Error(codes.InvalidArgument, "request rejected")
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition = apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("ProvisioningFailed"), "a definitive first CSI rejection must not be retried as uncertain")
		Expect(mockProv.CreateCallCount()).To(Equal(int64(1)))
	})

	It("keeps VAST NFS progressing until a missing preparation is corrected", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		tiers := &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		backends := &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east")},
			calls: make(map[string]int),
		}
		secrets := &preparationTestSecrets{}
		reconciler.TiersClient = tiers
		reconciler.BackendsClient = backends
		reconciler.SecretsClient = secrets
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVASTNFSPreparationReady))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Message).NotTo(ContainSubstring("password"))
		Expect(mockProv.CreateCallCount()).To(BeZero())

		secrets.items = []*privatev1.Secret{{
			Id:       "secret-a",
			Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "acme--vast-east"}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
		}}
		Expect(reconcileCurrent().RequeueAfter).To(Equal(statusStampPollInterval))
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(mockProv.CreateCallCount()).To(Equal(int64(1)))
	})

	It("fails VAST NFS creation immediately when the preparation is invalid", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		reconciler.TiersClient = &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		reconciler.BackendsClient = &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{
				"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east"),
			},
			calls: make(map[string]int),
		}
		reconciler.SecretsClient = &preparationTestSecrets{
			items: []*privatev1.Secret{{
				Id:       "secret-a",
				Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "acme--vast-east"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}},
			payload: "schema_version: 1\nprovider: vast\n",
		}
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}

		result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Message).To(ContainSubstring("requires storage_tenant"))
		Expect(mockProv.CreateCallCount()).To(BeZero())
	})

	It("retries an uncertain VAST NFS create using the current tier backend", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold", Tenant: "shared"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: "backend-a"}.Build(),
				},
			}.Build(),
		}.Build()
		secrets := &preparationTestSecrets{items: []*privatev1.Secret{{
			Id:       "secret-a",
			Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "acme--vast-east"}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
		}}}
		reconciler.TiersClient = &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		reconciler.BackendsClient = &preparationTestBackends{
			items: map[string]*privatev1.StorageBackend{
				"backend-a": endpointOnlyVASTBackend("backend-a", "vast-east"),
			},
			calls: make(map[string]int),
		}
		reconciler.SecretsClient = secrets
		reconciler.VendorProvisioners = VendorProvisionerRegistry{"vast": mockProv}
		mockProv.CreateErr = grpcstatus.Error(codes.Unavailable, "temporary vendor error")

		reconcileCurrent := func() ctrl.Result {
			result, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}

		Expect(reconcileCurrent().RequeueAfter).To(Equal(statusStampPollInterval))
		Expect(reconcileCurrent().RequeueAfter).To(Equal(vastNFSRetryInterval))
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.VendorVolumeID).To(BeEmpty())
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CreateOutcomeUnknown"))
		Expect(condition.Message).NotTo(ContainSubstring("temporary vendor error"))

		mockProv.CreateErr = nil
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "vast-nfs-volume-1", Protocol: "NFS"}
		Expect(reconcileCurrent().RequeueAfter).To(BeZero())
		Expect(mockProv.CreateCallCount()).To(Equal(int64(2)))
		Expect(mockProv.LastCreateReq.VASTNFSConfig).NotTo(BeNil())
		Expect(mockProv.LastCreateReq.VASTNFSConfig.ManagementEndpoint).To(Equal("vast-manager.example.com"))
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		Expect(updated.Status.VendorVolumeID).To(Equal("vast-nfs-volume-1"))
	})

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

	It("retains the finalizer when a VAST NFS create may have succeeded without an ID", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		vol.Status.Provider = "vast"
		vol.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		current := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, current)).To(Succeed())
		current.Status.Provider = "vast"
		current.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		setVendorProvisionedCondition(&current.Status.Conditions, metav1.ConditionFalse, "CreateStarted",
			"VAST NFS create may have started; the operator will retry with the same volume name.")
		Expect(k8sClient.Status().Update(testCtx, current)).To(Succeed())
		Expect(k8sClient.Delete(testCtx, current)).To(Succeed())

		reconcileCurrent := func() {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			}})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
		}
		reconcileCurrent() // phase transition to Deleting
		reconcileCurrent() // uncertain vendor identity blocks finalizer removal

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Finalizers).To(ContainElement(osacVolumeFinalizer))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal("CleanupBlocked"))
		Expect(mockProv.DeleteCallCount()).To(BeZero())
	})

	It("should pass tenant, provider, and vendor volume ID through to the vendor delete request", func() {
		vol.Annotations = map[string]string{osacTenantKey: "acme"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		// Reconcile to Ready so the volume has a VendorVolumeID and provider.
		for range 3 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		provisioned := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, provisioned)).To(Succeed())
		Expect(provisioned.Status.VendorVolumeID).To(HavePrefix("mock-"))
		provisioned.Status.VendorContext = map[string]string{"logicalvolume": "pvc-test-vol-abc"}
		Expect(k8sClient.Status().Update(testCtx, provisioned)).To(Succeed())

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		Expect(mockProv.DeleteCallCount()).To(BeNumerically(">=", 1))
		req := mockProv.LastDeleteReq
		Expect(req.Tenant).To(Equal("acme"))
		Expect(req.Provider).To(Equal(provisioned.Status.Provider))
		Expect(req.VendorVolumeID).To(Equal(provisioned.Status.VendorVolumeID))
		Expect(req.VendorContext).To(Equal(provisioned.Status.VendorContext))
		Expect(req.Protocol).To(Equal(osacv1alpha1.VolumeProtocolBlock))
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

	It("reports a fixed reason and keeps retrying when the VAST NFS deletion fallback is misconfigured", func() {
		// Provider vast-primary keeps this on the hub Secret path, where the
		// delete error is returned rather than requeued.
		mockProv.UseCreateResponse = true
		mockProv.CreateResponse = VendorCreateVolumeResponse{VendorVolumeID: "nfs-vol", Protocol: "NFS"}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "vast-primary"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolNFS
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())
		for range 3 {
			Expect(reconcileVolume()).To(Succeed())
		}

		mockProv.DeleteErr = fmt.Errorf("vendor DeleteVolume for vendor-secret-marker: %w", ErrVendorNFSDeletionFallbackConfig)
		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
		Expect(reconcileVolume()).To(Succeed())
		Expect(reconcileVolume()).To(HaveOccurred())

		Expect(mockProv.LastDeleteReq.Protocol).To(Equal(osacv1alpha1.VolumeProtocolNFS))
		before := mockProv.DeleteCallCount()
		Expect(before).To(BeNumerically(">=", 1))
		still := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, still)).To(Succeed())
		Expect(still.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(still.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseDeleting))
		cond := vendorProvisionedCondition()
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("VendorNFSDeletionConfigInvalid"))
		Expect(cond.Message).To(Equal(vastNFSDeletionFallbackConfigMessage))
		Expect(cond.Message).NotTo(ContainSubstring("vendor-secret-marker"))

		mockProv.DeleteErr = nil
		for range 4 {
			Expect(reconcileVolume()).To(Succeed())
		}
		gone := &osacv1alpha1.Volume{}
		err := k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, gone)
		Expect(errors.IsNotFound(err)).To(BeTrue(), "volume should be gone after the retried delete, got %v", err)
		Expect(mockProv.DeleteCallCount()).To(BeNumerically(">", before))
	})

	It("reports a generic delete-failure reason without the vendor message", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)
		for range 3 {
			Expect(reconcileVolume()).To(Succeed())
		}

		mockProv.DeleteErr = fmt.Errorf("storage array unavailable: vendor-secret-marker")
		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
		Expect(reconcileVolume()).To(Succeed())
		Expect(reconcileVolume()).To(HaveOccurred())

		still := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, still)).To(Succeed())
		Expect(still.Finalizers).To(ContainElement(osacVolumeFinalizer))
		cond := vendorProvisionedCondition()
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("VendorDeleteFailed"))
		Expect(cond.Message).To(Equal("Vendor volume deletion failed; see operator logs"))
	})

	It("dispatches by provider and does not call another registered provider", func() {
		otherProv := NewMockVendorProvisioner()
		reconciler.VendorProvisioners = VendorProvisionerRegistry{
			"vast-primary": mockProv,
			"other":        otherProv,
		}
		vol.Spec.Topology = &osacv1alpha1.VolumeTopology{
			Segments: map[string]string{"osac.io/node": "worker-2"},
		}
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "other"
		stamped.Status.Protocol = osacv1alpha1.VolumeProtocolBlock
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		Expect(otherProv.CreateCallCount()).To(Equal(int64(1)))
		Expect(mockProv.CreateCallCount()).To(Equal(int64(0)))
		Expect(otherProv.LastCreateReq.Provider).To(Equal("other"))
		Expect(otherProv.LastCreateReq.Topology.Segments).To(Equal(map[string]string{"osac.io/node": "worker-2"}))
	})

	It("fails clearly when the resolved provider is not registered", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		stamped := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, stamped)).To(Succeed())
		stamped.Status.Provider = "netapp"
		Expect(k8sClient.Status().Update(testCtx, stamped)).To(Succeed())

		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, string(osacv1alpha1.VolumeConditionVendorProvisioned))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Reason).To(Equal("ProviderNotImplemented"))
		Expect(condition.Message).To(ContainSubstring(`provider "netapp" is not implemented`))
		Expect(mockProv.CreateCallCount()).To(Equal(int64(0)))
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

	It("should stay in Progressing (not crash) when no VendorProvisioner is configured", func() {
		// Most setups (LVMS/dev) run with no vendor backend configured. The
		// controller must not dereference a nil provisioner; it leaves the volume
		// in Progressing and does not error, so the operator stays healthy.
		reconciler.VendorProvisioners = nil

		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
		stampProviderProtocol(vol)

		for range 2 {
			_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
				Request: reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
				},
			})
			Expect(err).ToNot(HaveOccurred())
		}

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		Expect(updated.Status.VendorVolumeID).To(BeEmpty())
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

	It("should delete cleanly when never provisioned and no VendorProvisioner is configured", func() {
		// A volume that never provisioned has no VendorVolumeID, so deletion must
		// remove the finalizer without needing a provisioner — nothing leaks on
		// the array because nothing was created.
		reconciler.VendorProvisioners = nil

		vol.Finalizers = []string{osacVolumeFinalizer}
		vol.Status.Phase = osacv1alpha1.VolumePhaseProgressing
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).ToNot(HaveOccurred())
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{Request: reconcile.Request{
			NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
		}})
		Expect(err).ToNot(HaveOccurred())

		deleted := &osacv1alpha1.Volume{}
		err = k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, deleted)
		Expect(errors.IsNotFound(err)).To(BeTrue())
	})

	It("should return not-found gracefully when volume is already deleted", func() {
		_, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "nonexistent", Namespace: "default"},
			},
		})
		Expect(err).ToNot(HaveOccurred())
	})

	It("should requeue without writing status when provider is empty", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		// First reconcile adds finalizer but provider/protocol are empty so it
		// should requeue without setting Phase — no status mutations at all.
		res, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(BeEmpty())
		Expect(mockProv.CreateCallCount()).To(Equal(int64(0)))
	})

	It("should requeue without writing status when protocol is empty", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		// Stamp only provider, leave protocol empty.
		vol.Status.Provider = "vast-primary"
		Expect(k8sClient.Status().Update(testCtx, vol)).To(Succeed())

		res, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(BeEmpty())
		Expect(mockProv.CreateCallCount()).To(Equal(int64(0)))
	})

	It("should provision once provider and protocol are populated", func() {
		Expect(k8sClient.Create(testCtx, vol)).To(Succeed())

		// First reconcile: provider/protocol empty → requeue.
		res, err := reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(mockProv.CreateCallCount()).To(Equal(int64(0)))

		// Simulate FS stamping provider/protocol.
		updated := &osacv1alpha1.Volume{}
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		updated.Status.Provider = "vast-primary"
		updated.Status.Protocol = osacv1alpha1.VolumeProtocolBlock
		Expect(k8sClient.Status().Update(testCtx, updated)).To(Succeed())

		// Second reconcile: provider/protocol present → provisions.
		_, err = reconciler.Reconcile(testCtx, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(mockProv.CreateCallCount()).To(BeNumerically(">=", 1))

		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: vol.Name, Namespace: vol.Namespace}, updated)).To(Succeed())
		Expect(updated.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
	})

})
