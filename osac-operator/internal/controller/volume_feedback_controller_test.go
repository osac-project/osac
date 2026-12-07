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
	"net"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("VolumeFeedbackController", func() {
	const (
		volName      = "test-vol"
		volNamespace = "test-namespace"
		volID        = "vol-123"
	)

	var (
		ctx        context.Context
		fakeK8s    client.Client
		mockServer *mockVolumesServer
		reconciler *VolumeFeedbackReconciler
		grpcServer *grpc.Server
		listener   *bufconn.Listener
		grpcConn   *grpc.ClientConn
	)

	BeforeEach(func() {
		ctx = context.Background()

		scheme := runtime.NewScheme()
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeK8s = fake.NewClientBuilder().WithScheme(scheme).Build()

		mockServer = &mockVolumesServer{
			volumes: make(map[string]*privatev1.Volume),
			updates: make([]*privatev1.Volume, 0),
			signals: make([]string, 0),
		}
		listener = bufconn.Listen(1024 * 1024)
		grpcServer = grpc.NewServer()
		privatev1.RegisterVolumesServer(grpcServer, mockServer)

		go func() {
			_ = grpcServer.Serve(listener)
		}()

		var err error
		grpcConn, err = grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, s string) (net.Conn, error) {
				return listener.Dial()
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		Expect(err).NotTo(HaveOccurred())

		reconciler = NewVolumeFeedbackReconciler(fakeK8s, grpcConn, volNamespace)
	})

	AfterEach(func() {
		if grpcConn != nil {
			_ = grpcConn.Close()
		}
		if grpcServer != nil {
			grpcServer.Stop()
		}
		if listener != nil {
			_ = listener.Close()
		}
	})

	Context("phase-to-state mapping", func() {
		It("should sync Phase=Ready to state=AVAILABLE", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING)
			remote.GetStatus().SetMessage("stale provisioning error")
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Status.VendorVolumeID = "vast-001"
			cr.Status.Provider = "vast"
			cr.Status.Protocol = v1alpha1.VolumeProtocolBlock
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			updated := mockServer.updates[0]
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_AVAILABLE))
			Expect(updated.GetStatus().GetMessage()).To(BeEmpty())
			Expect(updated.GetStatus().GetVendorVolumeId()).To(Equal("vast-001"))
			Expect(updated.GetStatus().GetProvider()).To(Equal("vast"))

			// Signal should not be called on non-delete reconciles
			Expect(mockServer.signals).To(BeEmpty())

			updatedCR := &v1alpha1.Volume{}
			Expect(fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, updatedCR)).To(Succeed())
			Expect(controllerutil.ContainsFinalizer(updatedCR, osacVolumeFeedbackFinalizer)).To(BeTrue())
		})

		It("should reject Phase=Ready without a vendor volume ID", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Status.Protocol = v1alpha1.VolumeProtocolBlock
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).To(MatchError(ContainSubstring("cannot report AVAILABLE without vendor volume ID")))
			Expect(mockServer.updates).To(BeEmpty())
		})

		It("should sync Phase=Progressing to state=CREATING", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseProgressing, nil)
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_CREATING))
			Expect(mockServer.signals).To(BeEmpty())
		})

		It("should sync Phase=Failed to state=FAILED", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			conditionMessage := "rpc error: code = ResourceExhausted desc = no enough space left on VG: free=53435432960, requested=858993459200"
			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed, nil)
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionVendorProvisioned),
				Status:  metav1.ConditionFalse,
				Reason:  "ProvisioningFailed",
				Message: conditionMessage,
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal(conditionMessage))
			Expect(mockServer.updateMasks).To(HaveLen(1))
			Expect(mockServer.updateMasks[0]).To(ContainElement("status.message"))
			Expect(mockServer.signals).To(BeEmpty())
		})

		It("should fall back to the generic message when no VendorProvisioned condition exists", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed, nil)
			cr.Status.Conditions = []metav1.Condition{{
				Type:    "UnrelatedCondition",
				Status:  metav1.ConditionFalse,
				Reason:  "Unrelated",
				Message: "unrelated failed condition",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal("volume provisioning failed"))
		})

		It("should fall back to the generic message when the VendorProvisioned condition is not False", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed, nil)
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionVendorProvisioned),
				Status:  metav1.ConditionTrue,
				Reason:  "Provisioned",
				Message: "Volume provisioned on vendor storage array",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal("volume provisioning failed"))
		})

		It("should fall back to the generic message when the VendorProvisioned condition message is empty", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed, nil)
			cr.Status.Conditions = []metav1.Condition{{
				Type:   string(v1alpha1.VolumeConditionVendorProvisioned),
				Status: metav1.ConditionFalse,
				Reason: "ProvisioningFailed",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal("volume provisioning failed"))
		})

		It("should sync Phase=Deleted to state=DELETED", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_DELETING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseDeleted, nil)
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace}})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETED))
		})
	})

	Context("DataVolume status mapping", func() {
		It("should sync an empty phase to state=PENDING", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_PENDING)
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, "", nil)
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			// The remote record already holds PENDING: the bridge must not
			// churn a Save for a state it did not change.
			Expect(mockServer.updates).To(BeEmpty())
		})

		It("should record PENDING when the CR has no phase yet", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, "", nil)
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_PENDING))
		})

		It("should sync Phase=Ready to AVAILABLE for a ComputeInstance-owned volume without a vendor volume ID", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Spec.ComputeInstance = &v1alpha1.ComputeInstanceLocalReference{ID: "ci-1"}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_AVAILABLE))
		})

		It("should carry the DataVolumeProvisioned message while CREATING", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_PENDING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseProgressing, nil)
			cr.Spec.ComputeInstance = &v1alpha1.ComputeInstanceLocalReference{ID: "ci-1"}
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionDataVolumeProvisioned),
				Status:  metav1.ConditionTrue,
				Reason:  "Created",
				Message: "ImportScheduled: no PersistentVolume matches the StorageClass",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			updated := mockServer.updates[0]
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_CREATING))
			Expect(updated.GetStatus().GetMessage()).To(Equal("ImportScheduled: no PersistentVolume matches the StorageClass"))
		})

		It("should carry the DataVolumeProvisioned message on FAILED", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed, nil)
			cr.Spec.ComputeInstance = &v1alpha1.ComputeInstanceLocalReference{ID: "ci-1"}
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionDataVolumeProvisioned),
				Status:  metav1.ConditionTrue,
				Reason:  "Created",
				Message: "Unauthorized: registry denied",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			updated := mockServer.updates[0]
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(updated.GetStatus().GetMessage()).To(ContainSubstring("Unauthorized"))
			Expect(updated.GetStatus().GetMessage()).To(ContainSubstring("registry denied"))
		})

		It("should clear the DataVolumeProvisioned message once Ready", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING)
			remote.GetStatus().SetMessage("ImportScheduled: stalled")
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Spec.ComputeInstance = &v1alpha1.ComputeInstanceLocalReference{ID: "ci-1"}
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionDataVolumeProvisioned),
				Status:  metav1.ConditionTrue,
				Reason:  "Created",
				Message: "ImportScheduled: stalled",
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(BeEmpty())
		})
	})

	Context("vendor field syncing", func() {
		It("should sync vendorVolumeID, provider, and protocol to remote", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Status.VendorVolumeID = "netapp-vol-42"
			cr.Status.Provider = "netapp"
			cr.Status.Protocol = v1alpha1.VolumeProtocolNFS
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			updated := mockServer.updates[0]
			Expect(updated.GetStatus().GetVendorVolumeId()).To(Equal("netapp-vol-42"))
			Expect(updated.GetStatus().GetProvider()).To(Equal("netapp"))
			Expect(updated.GetStatus().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS))
		})

		It("should map Block protocol correctly", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Status.VendorVolumeID = "vast-001"
			cr.Status.Provider = "vast"
			cr.Status.Protocol = v1alpha1.VolumeProtocolBlock
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
		})

		It("should not overwrite remote fields when CR fields are empty", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING)
			remote.GetStatus().SetVendorVolumeId("existing-id")
			remote.GetStatus().SetProvider("existing-provider")
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseProgressing, nil)
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			// Progressing maps to CREATING, which the remote already reports, and the CR
			// carries no vendor fields. Nothing changes, so no Update RPC is sent.
			Expect(mockServer.updates).To(BeEmpty())
		})
	})

	Context("label and identity handling", func() {
		It("should skip CRs without volume-uuid label", func() {
			cr := &v1alpha1.Volume{
				ObjectMeta: metav1.ObjectMeta{
					Name:      volName,
					Namespace: volNamespace,
					Labels:    map[string]string{},
				},
				Spec: v1alpha1.VolumeSpec{
					StorageTier: "gold",
					SizeGiB:     100,
					AccessMode:  v1alpha1.VolumeAccessModeReadWriteOnce,
				},
				Status: v1alpha1.VolumeStatus{
					Phase: v1alpha1.VolumePhaseReady,
				},
			}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockServer.updates).To(BeEmpty())
		})
	})

	Context("deletion handling", func() {
		It("should sync Phase=Deleting to state=DELETING during deletion", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
			remote.GetStatus().SetMessage("stale provisioning error")
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseDeleting,
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETING))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(BeEmpty())

			// Signal should NOT be called when other finalizers remain
			Expect(mockServer.signals).To(BeEmpty())

			// Feedback finalizer should remain (other finalizers still present)
			updatedCR := &v1alpha1.Volume{}
			Expect(fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, updatedCR)).To(Succeed())
			Expect(controllerutil.ContainsFinalizer(updatedCR, osacVolumeFeedbackFinalizer)).To(BeTrue())
		})

		It("should sync Phase=Failed to state=FAILED during deletion", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed,
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal("volume provisioning failed"))
		})

		It("should copy the VendorProvisioned condition message during deletion", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			conditionMessage := "rpc error: code = ResourceExhausted desc = no enough space left on VG: free=53435432960, requested=858993459200"
			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseFailed,
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(v1alpha1.VolumeConditionVendorProvisioned),
				Status:  metav1.ConditionFalse,
				Reason:  "ProvisioningFailed",
				Message: conditionMessage,
			}}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_FAILED))
			Expect(mockServer.updates[0].GetStatus().GetMessage()).To(Equal(conditionMessage))
		})

		It("should report DELETING dated at the deletion timestamp for a volume deleted before any status write", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, "",
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			deleted := &v1alpha1.Volume{}
			Expect(fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, deleted)).To(Succeed())
			Expect(deleted.GetDeletionTimestamp()).NotTo(BeNil())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETING))
			Expect(mockServer.updates[0].GetStatus().GetStateTransitionTime().AsTime().Equal(deleted.GetDeletionTimestamp().Time)).To(BeTrue())
		})

		It("should report DELETING without a stored remote time for a volume deleted before any status write", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_CREATING)
			remote.GetStatus().StateTransitionTime = nil
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, "",
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			deleted := &v1alpha1.Volume{}
			Expect(fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, deleted)).To(Succeed())
			Expect(deleted.GetDeletionTimestamp()).NotTo(BeNil())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETING))
			Expect(mockServer.updates[0].GetStatus().GetStateTransitionTime().AsTime().Equal(deleted.GetDeletionTimestamp().Time)).To(BeTrue())
		})

		It("should report DELETING for a phase the resource controller has not moved to Deleting yet", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady,
				[]string{osacVolumeFeedbackFinalizer, osacVolumeFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETING))
		})

		It("should remove finalizer and signal when feedback finalizer is the last one", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseDeleting,
				[]string{osacVolumeFeedbackFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(HaveLen(1))
			Expect(mockServer.updates[0].GetStatus().GetState()).To(Equal(privatev1.VolumeState_VOLUME_STATE_DELETING))
			Expect(mockServer.signals).To(HaveLen(1))
			Expect(mockServer.signals[0]).To(Equal(volID))

			// CR should be gone (last finalizer removed)
			updatedCR := &v1alpha1.Volume{}
			err = fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, updatedCR)
			Expect(err).To(HaveOccurred())
		})

		It("should still remove finalizer when signal fails", func() {
			mockServer.addVolume(newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE))
			mockServer.signalErr = fmt.Errorf("signal unavailable")

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseDeleting,
				[]string{osacVolumeFeedbackFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			// CR should still be gone (finalizer removed despite signal failure)
			updatedCR := &v1alpha1.Volume{}
			err = fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, updatedCR)
			Expect(err).To(HaveOccurred())
		})

		It("should remove feedback finalizer when remote record is NotFound during deletion", func() {
			// Don't add volume to mock server (simulates archived record)
			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseDeleting,
				[]string{osacVolumeFeedbackFinalizer})
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())
			Expect(fakeK8s.Delete(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockServer.updates).To(BeEmpty())
			Expect(mockServer.signals).To(BeEmpty())

			// CR should be gone
			updatedCR := &v1alpha1.Volume{}
			err = fakeK8s.Get(ctx, types.NamespacedName{Name: volName, Namespace: volNamespace}, updatedCR)
			Expect(err).To(HaveOccurred())
		})
	})

	Context("idempotency", func() {
		It("should not call Update when remote state already matches", func() {
			remote := newRemoteVolume(volID, privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
			remote.GetStatus().SetVendorVolumeId("vast-001")
			remote.GetStatus().SetProvider("vast")
			mockServer.addVolume(remote)

			cr := newVolumeFeedbackCR(volName, volNamespace, volID, v1alpha1.VolumePhaseReady, nil)
			cr.Status.VendorVolumeID = "vast-001"
			cr.Status.Provider = "vast"
			// Pre-seed the feedback finalizer so the reconciler doesn't add it (which triggers an update)
			cr.Finalizers = []string{osacVolumeFeedbackFinalizer}
			Expect(fakeK8s.Create(ctx, cr)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: volName, Namespace: volNamespace},
			})
			Expect(err).NotTo(HaveOccurred())

			// No Update RPC called since remote already matches
			Expect(mockServer.updates).To(BeEmpty())
		})
	})
})

var _ = Describe("crdProtocolToProto", func() {
	// allVolumeProtocols must list every v1alpha1.VolumeProtocol enum value.
	// Keep it in sync with the CRD enum in api/v1alpha1/volume_types.go and the
	// switch in crdProtocolToProto. The coverage spec below fails if any listed
	// protocol maps to UNSPECIFIED, i.e. a value was added to the enum without a
	// matching case in the switch.
	allVolumeProtocols := []v1alpha1.VolumeProtocol{
		v1alpha1.VolumeProtocolBlock,
		v1alpha1.VolumeProtocolNFS,
	}

	DescribeTable("maps known CRD protocols to their proto enum",
		func(in v1alpha1.VolumeProtocol, expected privatev1.StorageProtocol) {
			Expect(crdProtocolToProto(in)).To(Equal(expected))
		},
		Entry("Block", v1alpha1.VolumeProtocolBlock, privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK),
		Entry("NFS", v1alpha1.VolumeProtocolNFS, privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS),
		Entry("unrecognized value", v1alpha1.VolumeProtocol("iSCSI"), privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED),
		Entry("empty value", v1alpha1.VolumeProtocol(""), privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED),
	)

	It("maps every VolumeProtocol enum value to a defined proto protocol", func() {
		for _, protocol := range allVolumeProtocols {
			Expect(crdProtocolToProto(protocol)).ToNot(
				Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED),
				"VolumeProtocol %q maps to UNSPECIFIED; add a case to crdProtocolToProto", protocol,
			)
		}
	})
})

var _ = Describe("syncVolumeVendorFields", func() {
	It("does not overwrite an existing remote protocol with an unrecognized value", func() {
		remote := newRemoteVolume("vol-1", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		remote.GetStatus().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK)

		obj := &v1alpha1.Volume{}
		obj.Status.Protocol = v1alpha1.VolumeProtocol("iSCSI") // not known to the switch

		Expect(syncVolumeVendorFields(obj, remote)).To(HaveOccurred())

		// The previously recorded protocol must be preserved, not clobbered.
		Expect(remote.GetStatus().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
	})

	It("syncs a recognized protocol to the remote", func() {
		remote := newRemoteVolume("vol-2", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)

		obj := &v1alpha1.Volume{}
		obj.Status.Protocol = v1alpha1.VolumeProtocolNFS

		Expect(syncVolumeVendorFields(obj, remote)).To(Succeed())

		Expect(remote.GetStatus().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS))
	})
})

var _ = Describe("syncVolumeStateTransitionTime", func() {
	It("preserves the authoritative remote timestamp when CR status is absent", func() {
		remote := newRemoteVolume("vol-timestamp", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		original := timestamppb.Now()
		remote.GetStatus().SetStateTransitionTime(original)

		Expect(syncVolumeStateTransitionTime(&v1alpha1.Volume{}, remote)).To(Succeed())

		Expect(proto.Equal(remote.GetStatus().GetStateTransitionTime(), original)).To(BeTrue())
	})

	It("rejects a missing CR and remote timestamp", func() {
		remote := newRemoteVolume("vol-missing-timestamp", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		remote.GetStatus().StateTransitionTime = nil

		Expect(syncVolumeStateTransitionTime(&v1alpha1.Volume{}, remote)).To(MatchError(ContainSubstring("no state transition time")))
	})
})

var _ = Describe("syncVolumeDelete", func() {
	It("dates a failed volume's report at the CR's recorded transition time", func() {
		remote := newRemoteVolume("vol-del-failed", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		recorded := metav1.NewTime(time.Unix(1000, 0))
		deletedAt := metav1.NewTime(time.Unix(2000, 0))
		cr := &v1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deletedAt},
			Status:     v1alpha1.VolumeStatus{Phase: v1alpha1.VolumePhaseFailed, StateTransitionTime: &recorded},
		}

		Expect(syncVolumeDelete(context.Background(), cr, remote)).To(Succeed())

		Expect(remote.GetStatus().GetStateTransitionTime().AsTime().Equal(recorded.Time)).To(BeTrue())
	})

	It("dates the forced DELETING of a pre-deletion phase at the deletion timestamp", func() {
		// The recorded time dates the Ready phase, not the deletion: reporting
		// DELETING at it would end billing at the Ready time and erase the span
		// up to the deletion.
		remote := newRemoteVolume("vol-del-ready", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		recorded := metav1.NewTime(time.Unix(1000, 0))
		deletedAt := metav1.NewTime(time.Unix(2000, 0))
		cr := &v1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deletedAt},
			Status:     v1alpha1.VolumeStatus{Phase: v1alpha1.VolumePhaseReady, StateTransitionTime: &recorded},
		}

		Expect(syncVolumeDelete(context.Background(), cr, remote)).To(Succeed())

		Expect(remote.GetStatus().GetStateTransitionTime().AsTime().Equal(deletedAt.Time)).To(BeTrue())
	})

	It("dates the change at the deletion timestamp when the CR status carries no time", func() {
		remote := newRemoteVolume("vol-del-fallback", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		deletedAt := metav1.NewTime(time.Unix(2000, 0))
		cr := &v1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deletedAt},
			Status:     v1alpha1.VolumeStatus{Phase: v1alpha1.VolumePhaseReady},
		}

		Expect(syncVolumeDelete(context.Background(), cr, remote)).To(Succeed())

		Expect(remote.GetStatus().GetStateTransitionTime().AsTime().Equal(deletedAt.Time)).To(BeTrue())
	})

	It("keeps the remote's stored time when neither the CR nor its deletion carries one", func() {
		remote := newRemoteVolume("vol-del-remote", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		original := timestamppb.Now()
		remote.GetStatus().SetStateTransitionTime(original)

		Expect(syncVolumeDelete(context.Background(), &v1alpha1.Volume{}, remote)).To(Succeed())

		Expect(proto.Equal(remote.GetStatus().GetStateTransitionTime(), original)).To(BeTrue())
	})

	It("rejects a volume with no time anywhere", func() {
		remote := newRemoteVolume("vol-del-none", privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		remote.GetStatus().StateTransitionTime = nil

		Expect(syncVolumeDelete(context.Background(), &v1alpha1.Volume{}, remote)).To(
			MatchError(ContainSubstring("no state transition time")),
		)
	})
})

// Helper to create a Volume CR for feedback controller tests.
func newVolumeFeedbackCR(name, namespace, id string, phase v1alpha1.VolumePhaseType, finalizers []string) *v1alpha1.Volume {
	cr := &v1alpha1.Volume{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				osacVolumeIDLabel: id,
			},
		},
		Spec: v1alpha1.VolumeSpec{
			StorageTier: "gold",
			SizeGiB:     100,
			AccessMode:  v1alpha1.VolumeAccessModeReadWriteOnce,
		},
		Status: v1alpha1.VolumeStatus{
			Phase: phase,
		},
	}
	if len(finalizers) > 0 {
		cr.Finalizers = finalizers
	}
	return cr
}

// Helper to create a remote Volume proto for the mock server.
func newRemoteVolume(id string, state privatev1.VolumeState) *privatev1.Volume {
	return privatev1.Volume_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name: "test-vol",
		}.Build(),
		Spec: privatev1.VolumeSpec_builder{
			StorageTier: "gold",
			SizeGib:     100,
			AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
		}.Build(),
		Status: privatev1.VolumeStatus_builder{
			State:               state,
			StateTransitionTime: timestamppb.New(time.Unix(0, 0)),
		}.Build(),
	}.Build()
}

// mockVolumesServer implements privatev1.VolumesServer for testing.
type mockVolumesServer struct {
	privatev1.UnimplementedVolumesServer
	mu          sync.Mutex
	volumes     map[string]*privatev1.Volume
	updates     []*privatev1.Volume
	updateMasks [][]string
	signals     []string
	signalErr   error
}

func (m *mockVolumesServer) addVolume(vol *privatev1.Volume) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.volumes[vol.GetId()] = vol
}

func (m *mockVolumesServer) Get(_ context.Context, req *privatev1.VolumesGetRequest) (*privatev1.VolumesGetResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vol, ok := m.volumes[req.GetId()]
	if !ok {
		return nil, grpcstatus.Errorf(codes.NotFound, "object with identifier '%s' not found", req.GetId())
	}

	return privatev1.VolumesGetResponse_builder{
		Object: vol,
	}.Build(), nil
}

func (m *mockVolumesServer) Update(_ context.Context, req *privatev1.VolumesUpdateRequest) (*privatev1.VolumesUpdateResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vol := req.GetObject()
	m.volumes[vol.GetId()] = vol
	m.updates = append(m.updates, vol)
	m.updateMasks = append(m.updateMasks, append([]string(nil), req.GetUpdateMask().GetPaths()...))

	return privatev1.VolumesUpdateResponse_builder{
		Object: vol,
	}.Build(), nil
}

func (m *mockVolumesServer) Signal(_ context.Context, req *privatev1.VolumesSignalRequest) (*privatev1.VolumesSignalResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.signals = append(m.signals, req.GetId())

	if m.signalErr != nil {
		return nil, m.signalErr
	}
	return &privatev1.VolumesSignalResponse{}, nil
}
