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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// mockComputeInstancesClient is a mock implementation of ComputeInstancesClient for testing.
type mockComputeInstancesClient struct {
	getResponse    *privatev1.ComputeInstancesGetResponse
	getError       error
	updateResponse *privatev1.ComputeInstancesUpdateResponse
	updateError    error
	updateCalled   bool
	updateCount    int
	lastUpdate     *privatev1.ComputeInstance
	lastUpdateMask *fieldmaskpb.FieldMask
	lastUpdateLock bool
	signalCalled   bool
	signalCount    int
	signalID       string
	signalError    error
}

func (m *mockComputeInstancesClient) List(ctx context.Context, in *privatev1.ComputeInstancesListRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesListResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockComputeInstancesClient) Get(ctx context.Context, in *privatev1.ComputeInstancesGetRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesGetResponse, error) {
	if m.getError != nil {
		return nil, m.getError
	}
	return m.getResponse, nil
}

func (m *mockComputeInstancesClient) Create(ctx context.Context, in *privatev1.ComputeInstancesCreateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesCreateResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockComputeInstancesClient) Delete(ctx context.Context, in *privatev1.ComputeInstancesDeleteRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesDeleteResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockComputeInstancesClient) Update(ctx context.Context, in *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
	m.updateCalled = true
	m.updateCount++
	m.lastUpdate = in.GetObject()
	m.lastUpdateMask = in.GetUpdateMask()
	m.lastUpdateLock = in.GetLock()
	if m.updateError != nil {
		return nil, m.updateError
	}
	return m.updateResponse, nil
}

func (m *mockComputeInstancesClient) Signal(ctx context.Context, in *privatev1.ComputeInstancesSignalRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesSignalResponse, error) {
	m.signalCalled = true
	m.signalCount++
	m.signalID = in.GetId()
	if m.signalError != nil {
		return nil, m.signalError
	}
	return &privatev1.ComputeInstancesSignalResponse{}, nil
}

var _ = Describe("ComputeInstanceFeedbackReconciler", func() {

	It("reads the Fulfillment ID only from the CSI PV bound to the VM disk", func() {
		name := client.ObjectKey{Namespace: "tenant-ns", Name: "vm-disk-1"}
		instance := &osacv1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{osacComputeInstanceIDLabel: "vm-id"},
			Annotations: map[string]string{osacTenantKey: "tenant-id"},
		}}
		dv := &unstructured.Unstructured{}
		dv.SetAPIVersion("cdi.kubevirt.io/v1beta1")
		dv.SetKind("DataVolume")
		dv.SetName(name.Name)
		dv.SetNamespace(name.Namespace)
		dv.SetUID("dv-uid")
		dv.SetLabels(map[string]string{computeInstanceIDVMLabel: "vm-id"})
		dv.SetAnnotations(map[string]string{osacTenantKey: "tenant-id"})
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: name.Name, Namespace: name.Namespace, UID: "pvc-uid",
				OwnerReferences: []metav1.OwnerReference{{UID: "dv-uid", Kind: "DataVolume", Controller: new(true)}},
			},
			Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-disk", StorageClassName: new("gold")},
		}
		pv := &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-disk"},
			Spec: corev1.PersistentVolumeSpec{
				ClaimRef:         &corev1.ObjectReference{Name: name.Name, Namespace: name.Namespace, UID: pvc.UID},
				StorageClassName: "gold",
				PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
					Driver: osacv1alpha1.OSACCSIProvisioner, VolumeHandle: "fulfillment-volume",
					VolumeAttributes: map[string]string{"osac.volume-id": "vendor-id"},
				}},
			},
		}
		hub := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(dv, pvc, pv).Build()
		id, err := readComputeInstanceCSIVolumeID(ctx, hub, instance, name, "gold")
		Expect(err).NotTo(HaveOccurred())
		Expect(id).To(BeEmpty())

		Expect(hub.Get(ctx, name, pvc)).To(Succeed())
		pvc.Status.Phase = corev1.ClaimBound
		Expect(hub.Status().Update(ctx, pvc)).To(Succeed())
		id, err = readComputeInstanceCSIVolumeID(ctx, hub, instance, name, "gold")
		Expect(err).NotTo(HaveOccurred())
		Expect(id).To(Equal("fulfillment-volume"))

		Expect(hub.Get(ctx, client.ObjectKeyFromObject(pv), pv)).To(Succeed())
		pv.Spec.ClaimRef.UID = "other-pvc"
		Expect(hub.Update(ctx, pv)).To(Succeed())
		_, err = readComputeInstanceCSIVolumeID(ctx, hub, instance, name, "gold")
		Expect(err).To(MatchError(ContainSubstring("is not bound to PVC")))
	})

	It("rejects an ID-only Volume instead of inferring its owner from a later disk report", func() {
		stored := privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build()
		remote := privatev1.ComputeInstance_builder{Status: privatev1.ComputeInstanceStatus_builder{
			Volumes: []*privatev1.ComputeInstanceVolume{stored},
		}.Build()}.Build()
		obj := &osacv1alpha1.ComputeInstance{}
		obj.Status.Volumes = []osacv1alpha1.ComputeInstanceVolumeStatus{
			{DiskKey: "boot", StorageClass: "local", Provisioner: osacv1alpha1.OSACCSIProvisioner},
		}
		Expect(syncComputeInstanceVolumes(obj, remote)).To(MatchError(ContainSubstring("boot")))
		Expect(stored.GetProvisioner()).To(BeEmpty())
		Expect(stored.GetStorageClass()).To(BeEmpty())
	})

	It("reports the provisioners selected for both disks and adds the CSI ID without replacing the direct disk ID", func() {
		directClass := &storagev1.StorageClass{
			ObjectMeta:  metav1.ObjectMeta{GenerateName: "direct-disk-"},
			Provisioner: "topolvm.io",
		}
		csiClass := &storagev1.StorageClass{
			ObjectMeta:  metav1.ObjectMeta{GenerateName: "csi-disk-"},
			Provisioner: osacv1alpha1.OSACCSIProvisioner,
		}
		for _, class := range []*storagev1.StorageClass{directClass, csiClass} {
			Expect(k8sClient.Create(ctx, class)).To(Succeed())
			DeferCleanup(func() error { return k8sClient.Delete(ctx, class) })
		}
		obj := &osacv1alpha1.ComputeInstance{Spec: osacv1alpha1.ComputeInstanceSpec{
			BootDisk:        osacv1alpha1.DiskSpec{StorageTier: "local"},
			AdditionalDisks: []osacv1alpha1.DiskSpec{{StorageTier: "gold"}},
		}}
		mappings := []osacv1alpha1.ResolvedStorageClass{
			{Tier: "local", Name: directClass.Name}, {Tier: "gold", Name: csiClass.Name},
		}
		_, err := resolveComputeInstanceDiskStorage(ctx, k8sClient, obj, mappings[:1])
		Expect(err).To(MatchError(ContainSubstring("disk-1")))
		_, err = resolveComputeInstanceDiskStorage(ctx, k8sClient, obj,
			append(mappings, osacv1alpha1.ResolvedStorageClass{Tier: "gold", Name: directClass.Name}))
		Expect(err).To(MatchError(ContainSubstring("multiple StorageClasses")))
		routes, err := resolveComputeInstanceDiskStorage(ctx, k8sClient, obj, mappings)
		Expect(err).NotTo(HaveOccurred())
		obj.Status.Volumes = routes
		Expect(routes).To(ConsistOf(
			osacv1alpha1.ComputeInstanceVolumeStatus{DiskKey: "boot", StorageClass: directClass.Name, Provisioner: "topolvm.io"},
			osacv1alpha1.ComputeInstanceVolumeStatus{DiskKey: "disk-1", StorageClass: csiClass.Name, Provisioner: osacv1alpha1.OSACCSIProvisioner},
		))

		remote := privatev1.ComputeInstance_builder{Status: privatev1.ComputeInstanceStatus_builder{}.Build()}.Build()
		mock := &mockComputeInstancesClient{}
		bridge := newComputeInstanceFeedbackBridge(k8sClient, mock)
		Expect(bridge.SyncUpdate(ctx, obj, remote)).To(Succeed())
		Expect(bridge.Save(ctx, remote)).To(Succeed())
		Expect(mock.lastUpdateLock).To(BeTrue())
		Expect(mock.lastUpdateMask.GetPaths()).To(ContainElement("status.volumes"))
		reported := mock.lastUpdate.GetStatus().GetVolumes()
		Expect(reported).To(HaveLen(2))
		Expect(reported[0].GetDiskKey()).To(Equal("boot"))
		Expect(reported[0].GetStorageClass()).To(Equal(directClass.Name))
		Expect(reported[0].GetProvisioner()).To(Equal("topolvm.io"))
		Expect(reported[1].GetDiskKey()).To(Equal("disk-1"))
		Expect(reported[1].GetStorageClass()).To(Equal(csiClass.Name))
		Expect(reported[1].GetProvisioner()).To(Equal(osacv1alpha1.OSACCSIProvisioner))
		Expect(reported[1].GetVolumeId()).To(BeEmpty())

		obj.SetStatusCondition(osacv1alpha1.ComputeInstanceConditionDiskRegistrationReady, metav1.ConditionTrue, "", "DiskRegistrationComplete")
		_, message := useResolvedComputeInstanceDiskStorage(ctx, k8sClient, obj)
		Expect(message).To(ContainSubstring(`registered Volume ID for disk "boot"`))
		remote.GetStatus().GetVolumes()[0].SetVolumeId("volume-direct")
		obj.Status.Volumes[0].VolumeID = "volume-direct"
		_, message = useResolvedComputeInstanceDiskStorage(ctx, k8sClient, obj)
		Expect(message).To(BeEmpty())
		obj.Status.Volumes[1].VolumeID = "volume-csi"
		Expect(bridge.SyncUpdate(ctx, obj, remote)).To(Succeed())
		Expect(bridge.SyncUpdate(ctx, obj, remote)).To(Succeed())
		Expect(remote.GetStatus().GetVolumes()).To(HaveLen(2))
		for _, volume := range remote.GetStatus().GetVolumes() {
			Expect(volume.GetVolumeId()).To(Equal(map[string]string{"boot": "volume-direct", "disk-1": "volume-csi"}[volume.GetDiskKey()]))
		}
		obj.Status.Volumes[0].VolumeID = "incorrect-direct-id"
		Expect(bridge.SyncUpdate(ctx, obj, remote)).To(MatchError(ContainSubstring("does not match its Volume ID")))
		Expect(remote.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal("volume-direct"))
	})

	Context("provisioning failure feedback", func() {
		DescribeTable("maps fixed safe failure data and explicitly clears it through update and delete", func(reason string, want privatev1.ComputeInstanceProvisioningFailureReason, message string) {
			observed := metav1.NewTime(time.Date(2026, 11, 24, 8, 30, 0, 0, time.UTC))
			obj := &osacv1alpha1.ComputeInstance{}
			obj.Status.Phase = osacv1alpha1.ComputeInstancePhaseStarting
			obj.SetStatusCondition(osacv1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse,
				"A provisioning retry is running.", "RetryRunning")
			obj.Status.LastProvisioningFailure = &osacv1alpha1.ComputeInstanceProvisioningFailure{
				Reason: reason, Message: message, Attempt: 2, ObservedAt: &observed,
			}
			remote := privatev1.ComputeInstance_builder{Status: privatev1.ComputeInstanceStatus_builder{}.Build()}.Build()
			mock := &mockComputeInstancesClient{}
			bridge := newComputeInstanceFeedbackBridge(k8sClient, mock)
			Expect(bridge.SyncUpdate(context.Background(), obj, remote)).To(Succeed())
			Expect(bridge.Save(context.Background(), remote)).To(Succeed())
			mapped := mock.lastUpdate.GetStatus().GetLastProvisioningFailure()
			Expect(mapped).NotTo(BeNil())
			Expect(mapped.GetReason()).To(Equal(want))
			Expect(mapped.GetMessage()).To(Equal(message))
			Expect(mapped.GetAttempt()).To(Equal(int32(2)))
			Expect(mapped.GetObservedAt().AsTime().Equal(observed.Time)).To(BeTrue())
			Expect(mock.lastUpdateMask.GetPaths()).To(ContainElement("status.last_provisioning_failure"))
			Expect(bridge.SyncUpdate(context.Background(), obj, remote)).To(Succeed())
			Expect(remote.GetStatus().GetLastProvisioningFailure().GetObservedAt().AsTime().Equal(observed.Time)).To(BeTrue())
			obj.Status.LastProvisioningFailure = nil
			Expect(bridge.SyncUpdate(context.Background(), obj, remote)).To(Succeed())
			Expect(remote.GetStatus().HasLastProvisioningFailure()).To(BeFalse())
			mock.updateError = grpcstatus.Error(codes.Aborted, "retry test update")
			Expect(bridge.Save(context.Background(), remote)).To(HaveOccurred())
			mock.updateError = nil
			Expect(bridge.SyncUpdate(context.Background(), obj, remote)).To(Succeed())
			Expect(bridge.Save(context.Background(), remote)).To(Succeed())
			Expect(mock.lastUpdate.GetStatus().HasLastProvisioningFailure()).To(BeFalse())
			Expect(mock.lastUpdateMask.GetPaths()).To(ContainElement("status.last_provisioning_failure"))
			remote.GetStatus().SetLastProvisioningFailure(mapped)
			Expect(bridge.SyncDelete(context.Background(), obj, remote)).To(Succeed())
			Expect(remote.GetStatus().HasLastProvisioningFailure()).To(BeFalse())
		},
			Entry("provider", "ProviderReported", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_REPORTED, "Provisioning failed."),
			Entry("result", "ResultRejected", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_RESULT_REJECTED, "Internal error"),
			Entry("timeout", "TimedOut", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_TIMED_OUT, "The provisioning attempt timed out."),
			Entry("lost", "JobLost", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_JOB_LOST, "Internal error"),
			Entry("not started", "JobNotStarted", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_JOB_NOT_STARTED, "Internal error"),
			Entry("invalid", "InvalidResult", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_INVALID_RESULT, "Internal error"),
			Entry("infrastructure", "ProviderError", privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_ERROR, "Internal error"),
		)
	})
	const (
		resourceName      = "test-ci"
		vmNamespace       = "default"
		ciID              = "test-ci-id"
		computeInstanceNS = "osac-computeinstance"
	)

	var (
		ctx                context.Context
		typeNamespacedName types.NamespacedName
		mockClient         *mockComputeInstancesClient
		reconciler         *ComputeInstanceFeedbackReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		typeNamespacedName = types.NamespacedName{
			Name:      resourceName,
			Namespace: computeInstanceNS,
		}
		mockClient = &mockComputeInstancesClient{}
		reconciler = &ComputeInstanceFeedbackReconciler{
			bridge:                   newComputeInstanceFeedbackBridge(k8sClient, mockClient),
			computeInstanceNamespace: computeInstanceNS,
		}

		// Create the namespace if it doesn't exist
		namespace := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: computeInstanceNS,
			},
		}
		err := k8sClient.Get(ctx, types.NamespacedName{Name: computeInstanceNS}, namespace)
		if err != nil && apierrors.IsNotFound(err) {
			Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
		}
	})

	Context("state transition time feedback", func() {
		remoteWithState := func(state privatev1.ComputeInstanceState, transitionTime *timestamppb.Timestamp) *privatev1.ComputeInstance {
			return privatev1.ComputeInstance_builder{
				Status: privatev1.ComputeInstanceStatus_builder{
					State:               state,
					StateTransitionTime: transitionTime,
				}.Build(),
			}.Build()
		}

		It("copies the CR's phase transition time when the state changes", func() {
			oldStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, oldStamp)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase:               osacv1alpha1.ComputeInstancePhaseFailed,
				PhaseTransitionTime: &phaseStamp,
			}}

			syncCIPhase(ctx, obj, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
			// The copied time is the CR's recorded transition, not the feedback moment:
			// feedback can run long after the phase moved.
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(phaseStamp.Time))
		})

		It("bumps the stored time by one microsecond when the CR stamp equals it", func() {
			// Two phase changes within one second carry the same whole-second CR stamp; the
			// source contract rejects a changed value with a time equal to the stored one,
			// so the write must land past the stored time instead.
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC().Truncate(time.Second))
			stored := timestamppb.New(phaseStamp.Time)
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, stored)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase:               osacv1alpha1.ComputeInstancePhaseFailed,
				PhaseTransitionTime: &phaseStamp,
			}}

			syncCIPhase(ctx, obj, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(
				Equal(phaseStamp.Time.Add(time.Microsecond)))
		})

		It("falls back to the observation time when the CR carries no phase transition time", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, oldStamp)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase: osacv1alpha1.ComputeInstancePhaseFailed,
			}}

			syncCIPhase(ctx, obj, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", oldStamp.AsTime()))
		})

		It("keeps the existing transition time when the state is unchanged", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, oldStamp)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase: osacv1alpha1.ComputeInstancePhaseRunning,
			}}

			syncCIPhase(ctx, obj, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("leaves the state and time untouched for an unknown phase", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, oldStamp)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase: osacv1alpha1.ComputeInstancePhaseType("unexpected"),
			}}

			syncCIPhase(ctx, obj, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})
	})

	Context("delete path feedback", func() {
		remoteWithState := func(state privatev1.ComputeInstanceState, transitionTime *timestamppb.Timestamp) *privatev1.ComputeInstance {
			return privatev1.ComputeInstance_builder{
				Status: privatev1.ComputeInstanceStatus_builder{
					State:               state,
					StateTransitionTime: transitionTime,
				}.Build(),
			}.Build()
		}

		It("copies the CR's phase transition time when the delete path forces DELETING", func() {
			oldStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
			remote := remoteWithState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING, oldStamp)
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase:               osacv1alpha1.ComputeInstancePhaseDeleting,
				PhaseTransitionTime: &phaseStamp,
			}}

			Expect(syncComputeInstanceDelete(ctx, obj, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING))
			// The copied time is the CR's recorded transition, not the feedback moment.
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(phaseStamp.Time))
		})

		It("dates DELETING at the deletionTimestamp when the CR phase has not moved yet", func() {
			// The delete path can sync before the ComputeInstance CR records Phase=Deleting.
			// The CR's PhaseTransitionTime then still belongs to the previous phase, and
			// copying it (or a one-microsecond bump of it) would date DELETING at the old
			// phase's moment, billing the entire RUNNING span as DELETING.
			runningStamp := metav1.NewTime(time.Now().Add(-2 * time.Hour).UTC())
			deletedAt := metav1.NewTime(time.Now().Add(-5 * time.Minute).UTC())
			remote := remoteWithState(
				privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				timestamppb.New(runningStamp.Time))
			obj := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletedAt,
				},
				Status: osacv1alpha1.ComputeInstanceStatus{
					Phase:               osacv1alpha1.ComputeInstancePhaseRunning,
					PhaseTransitionTime: &runningStamp,
				},
			}

			Expect(syncComputeInstanceDelete(ctx, obj, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(deletedAt.Time))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", runningStamp.Time))
		})

		It("stamps an observation-time transition when the deletion carries no timestamp", func() {
			runningStamp := metav1.NewTime(time.Now().Add(-2 * time.Hour).UTC())
			remote := remoteWithState(
				privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				timestamppb.New(runningStamp.Time))
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				Phase:               osacv1alpha1.ComputeInstancePhaseRunning,
				PhaseTransitionTime: &runningStamp,
			}}

			Expect(syncComputeInstanceDelete(ctx, obj, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", runningStamp.Time))
		})
	})

	Context("network attachment IP feedback", func() {
		It("copies attachment Subnet ID and IP into the Fulfillment status", func() {
			obj := &osacv1alpha1.ComputeInstance{Status: osacv1alpha1.ComputeInstanceStatus{
				ComputeNetworkAttachmentStatuses: []osacv1alpha1.ComputeNetworkAttachmentStatus{{
					SubnetRef: "subnet-id-123",
					IPAddress: "10.0.0.42",
				}},
			}}

			remote := privatev1.ComputeInstance_builder{
				Status: privatev1.ComputeInstanceStatus_builder{}.Build(),
			}.Build()
			syncCIIPAddresses(obj, remote)

			statuses := remote.GetStatus().GetComputeNetworkAttachmentStatuses()
			Expect(statuses).To(HaveLen(1))
			Expect(statuses[0].GetSubnetRef()).To(Equal("subnet-id-123"))
			Expect(statuses[0].GetIpAddress()).To(Equal("10.0.0.42"))
		})

		It("clears stale attachment status when the operator reports none", func() {
			obj := &osacv1alpha1.ComputeInstance{}
			remote := privatev1.ComputeInstance_builder{
				Status: privatev1.ComputeInstanceStatus_builder{
					ComputeNetworkAttachmentStatuses: []*privatev1.ComputeNetworkAttachmentStatus{
						privatev1.ComputeNetworkAttachmentStatus_builder{
							SubnetRef: "subnet-id-old",
							IpAddress: "10.0.0.41",
						}.Build(),
					},
				}.Build(),
			}.Build()

			syncCIIPAddresses(obj, remote)

			Expect(remote.GetStatus().GetComputeNetworkAttachmentStatuses()).To(BeEmpty())
		})
	})

	Context("running instance type feedback", func() {
		typeRef := func(id, name string) *privatev1.InstanceTypeReference {
			return privatev1.InstanceTypeReference_builder{Id: id, Name: name}.Build()
		}

		runningCR := func(restartRequired, configApplied bool) *osacv1alpha1.ComputeInstance {
			conditionStatus := func(value bool) metav1.ConditionStatus {
				if value {
					return metav1.ConditionTrue
				}
				return metav1.ConditionFalse
			}
			conditions := []metav1.Condition{
				{
					Type:               string(osacv1alpha1.ComputeInstanceConditionRestartRequired),
					Status:             conditionStatus(restartRequired),
					Reason:             "AsExpected",
					LastTransitionTime: metav1.NewTime(time.Now().UTC()),
				},
				{
					Type:               string(osacv1alpha1.ComputeInstanceConditionConfigurationApplied),
					Status:             conditionStatus(configApplied),
					Reason:             "AsExpected",
					LastTransitionTime: metav1.NewTime(time.Now().UTC()),
				},
			}
			version, err := provisioning.ComputeDesiredConfigVersion(osacv1alpha1.ComputeInstanceSpec{})
			Expect(err).ToNot(HaveOccurred())
			runningSince := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
			return &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						osacComputeInstanceTypeNameLabel: "standard-8-32",
					},
				},
				Status: osacv1alpha1.ComputeInstanceStatus{
					Phase:                   osacv1alpha1.ComputeInstancePhaseRunning,
					DesiredConfigVersion:    version,
					RunningConfigVersion:    version,
					RunningInstanceTypeName: "standard-8-32",
					RunningConfigSince:      &runningSince,
					Conditions:              conditions,
				}}
		}

		remoteWithRequestedType := func(running *privatev1.InstanceTypeReference, transitionTime *timestamppb.Timestamp) *privatev1.ComputeInstance {
			return privatev1.ComputeInstance_builder{
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: typeRef("standard-8-32", "standard-8-32"),
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{
					InstanceType:               running,
					InstanceTypeTransitionTime: transitionTime,
				}.Build(),
			}.Build()
		}

		It("stamps the requested type when the resize completes", func() {
			oldStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)
			cr := runningCR(false, true)

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-8-32"))
			Expect(remote.GetStatus().GetInstanceType().GetName()).To(Equal("standard-8-32"))
			// The transition time is the CR's recorded observation of the running
			// configuration changing, not the time of this reconciliation.
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(cr.Status.RunningConfigSince.Time))
		})

		It("stamps the type on the first running observation", func() {
			remote := remoteWithRequestedType(nil, nil)
			cr := runningCR(false, true)

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-8-32"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(cr.Status.RunningConfigSince.Time))
		})

		It("NameOnlyResizeDoesNotBackdateTheNewType", func() {
			// A name-only resize between types with identical resources: the
			// config hash is unchanged, the label moves, and the
			// ConfigurationApplied condition never flips, so its transition
			// time stays at the original provisioning an hour earlier. The
			// stamp recorded for the new type, and carried through feedback to
			// the fulfillment service, must be the controller's observation of
			// the resize: backdating it would move the preceding hour of usage
			// to the new pricing dimension.
			phaseAt := time.Now().Add(-time.Hour).UTC()
			configAt := phaseAt.Add(20 * time.Second)
			cr := runningInstanceWithTimes(phaseAt, configAt)
			version, err := provisioning.ComputeDesiredConfigVersion(cr.Spec)
			Expect(err).ToNot(HaveOccurred())
			// Identical resources: the recorded config hash survives the resize.
			cr.Status.DesiredConfigVersion = version
			cr.Status.RunningConfigVersion = version
			cr.Status.RunningInstanceTypeName = "standard-8-32"
			oldSince := metav1.NewTime(configAt)
			cr.Status.RunningConfigSince = &oldSince
			// The reconciler applied the new type: only the label moved.
			cr.Labels[osacComputeInstanceTypeNameLabel] = "standard-8-32-compatible"

			// The CR controller records the resize...
			recordRunningConfig(cr)

			Expect(cr.Status.RunningInstanceTypeName).To(Equal("standard-8-32-compatible"))
			Expect(cr.Status.RunningConfigSince.Time).To(BeTemporally(">", configAt))

			// ...and feedback carries that stamp to the fulfillment service,
			// which already ran the previous type since the original
			// provisioning.
			remote := privatev1.ComputeInstance_builder{
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: typeRef("standard-8-32-compatible", "standard-8-32-compatible"),
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{
					InstanceType:               typeRef("standard-8-32", "standard-8-32"),
					InstanceTypeTransitionTime: timestamppb.New(configAt),
				}.Build(),
			}.Build()

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-8-32-compatible"))
			// The transition time is the recorded observation of the resize,
			// not the stale condition time the previous type was stamped with.
			// The stamp is compared as an instant: the recorded metav1.Now()
			// carries a monotonic reading and local zone that the proto
			// round-trip strips.
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(BeTemporally("==", cr.Status.RunningConfigSince.Time))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(BeTemporally(">", configAt))
		})

		It("does not stamp while the CR label still names the previous type", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)
			cr := runningCR(false, true)
			// The reconciler has not yet caught up to the resize: the CR label still
			// names the type the CR spec was last reconciled toward.
			cr.Labels[osacComputeInstanceTypeNameLabel] = "standard-4-16"

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("does not stamp when the CR carries no instance type label", func() {
			remote := remoteWithRequestedType(nil, nil)
			cr := runningCR(false, true)
			cr.Labels = nil

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType()).To(BeNil())
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime()).To(BeNil())
		})

		It("does not stamp when the label is missing and the request carries no name", func() {
			// A request reference without a name and a CR without the label both read as
			// the empty string; comparing them would pass the gate vacuously, without the
			// reconciler ever having recorded the applied type.
			remote := privatev1.ComputeInstance_builder{
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: typeRef("standard-8-32", ""),
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{}.Build(),
			}.Build()
			cr := runningCR(false, true)
			cr.Labels = nil

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType()).To(BeNil())
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime()).To(BeNil())
		})

		It("does not stamp when the restart condition is absent", func() {
			// KubeVirt reports RestartRequired asynchronously: an absent condition
			// vouches for nothing, so the recorded observation cannot confirm the
			// requested type running yet.
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)
			cr := runningCR(false, true)
			cr.Status.Conditions = []metav1.Condition{
				{
					Type:               string(osacv1alpha1.ComputeInstanceConditionConfigurationApplied),
					Status:             metav1.ConditionTrue,
					Reason:             "AsExpected",
					LastTransitionTime: metav1.NewTime(time.Now().UTC()),
				},
			}

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("does not stamp when the restart condition is unknown", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)
			cr := runningCR(false, true)
			cr.Status.Conditions[0].Status = metav1.ConditionUnknown

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("does not stamp while the recorded name lags the label", func() {
			// After the label moves to the new type but before recordRunningConfig
			// records it, the recorded observation still describes the previous type:
			// accepting it would assign the previous type's running time to the new
			// one, and the fulfillment contract would keep the wrong time forever.
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)
			cr := runningCR(false, true)
			cr.Status.RunningInstanceTypeName = "standard-4-16"

			syncCIRunningInstanceType(cr, remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("does not stamp while a restart is still required", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-4-16", "standard-4-16"), oldStamp)

			syncCIRunningInstanceType(runningCR(true, true), remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("does not stamp when the running-config observation carries no time", func() {
			remote := remoteWithRequestedType(nil, nil)
			noSince := runningCR(false, true)
			noSince.Status.RunningConfigSince = nil

			syncCIRunningInstanceType(noSince, remote)

			Expect(remote.GetStatus().GetInstanceType()).To(BeNil())
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime()).To(BeNil())
		})

		It("keeps the existing stamp when already running the requested type", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-8-32", "standard-8-32"), oldStamp)

			syncCIRunningInstanceType(runningCR(false, true), remote)

			Expect(remote.GetStatus().GetInstanceType().GetId()).To(Equal("standard-8-32"))
			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("keeps the stamp when the same type is referenced by id under a different name", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("standard-8-32", "old-name"), oldStamp)

			syncCIRunningInstanceType(runningCR(false, true), remote)

			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("keeps the stamp when the recorded type carries no id and only the name matches", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(typeRef("", "standard-8-32"), oldStamp)

			syncCIRunningInstanceType(runningCR(false, true), remote)

			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("keeps the stamp when only the resolution hints differ", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithRequestedType(privatev1.InstanceTypeReference_builder{
				Id:      "standard-8-32",
				Name:    "standard-8-32",
				Project: "other-project", Tenant: "shared",
			}.Build(), oldStamp)

			syncCIRunningInstanceType(runningCR(false, true), remote)

			Expect(remote.GetStatus().GetInstanceTypeTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("sends the running instance type paths in the update mask", func() {
			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel:       ciID,
						osacComputeInstanceTypeNameLabel: "standard-8-32",
					},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			DeferCleanup(func() {
				updated := &osacv1alpha1.ComputeInstance{}
				err := k8sClient.Get(ctx, typeNamespacedName, updated)
				if apierrors.IsNotFound(err) {
					return
				}
				Expect(err).ToNot(HaveOccurred())
				updated.Finalizers = nil
				Expect(k8sClient.Update(ctx, updated)).To(Succeed())
				Expect(k8sClient.Delete(ctx, updated)).To(Succeed())
			})
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status = runningCR(false, true).Status
			// The desired config version must hash the CR's actual spec, as the CR
			// controller would compute it, and the running-config observation must
			// record that same spec, so the status vouches for this spec.
			version, err := provisioning.ComputeDesiredConfigVersion(vm.Spec)
			Expect(err).ToNot(HaveOccurred())
			vm.Status.DesiredConfigVersion = version
			vm.Status.RunningConfigVersion = version
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: remoteWithRequestedType(nil, nil),
			}
			mockClient.updateResponse = &privatev1.ComputeInstancesUpdateResponse{}

			_, reconcileErr := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(reconcileErr).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.instance_type"))
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.instance_type_transition_time"))
			// The state changes from unspecified to running, so the sync must also stamp the
			// state transition time and its mask path must be sent along.
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.state_transition_time"))
			Expect(mockClient.lastUpdate.GetStatus().GetInstanceType().GetId()).To(Equal("standard-8-32"))
			Expect(mockClient.lastUpdate.GetStatus().GetInstanceTypeTransitionTime()).ToNot(BeNil())
			Expect(mockClient.lastUpdate.GetStatus().GetStateTransitionTime()).ToNot(BeNil())
		})
	})

	Context("When reconciling a resource that doesn't exist", func() {
		It("should return without error and not signal", func() {
			request := reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      "non-existent",
					Namespace: computeInstanceNS,
				},
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	Context("When reconciling a resource without the VM ID label", func() {
		BeforeEach(func() {
			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			if err == nil {
				vm.Finalizers = nil
				_ = k8sClient.Update(ctx, vm)
				_ = k8sClient.Delete(ctx, vm)
			}
		})

		It("should skip reconciliation", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
		})

		It("should remove feedback finalizer from CR without CI ID label being deleted", func() {
			// Add the feedback finalizer and trigger deletion
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Finalizers = []string{osacComputeInstanceFeedbackFinalizer}
			Expect(k8sClient.Update(ctx, vm)).To(Succeed())

			// Delete triggers DeletionTimestamp
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			Expect(k8sClient.Delete(ctx, vm)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())

			// Verify CR is gone (finalizer removed, GC proceeded)
			updated := &osacv1alpha1.ComputeInstance{}
			err = k8sClient.Get(ctx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	feedbackVolumes := func(bootID string) []*privatev1.ComputeInstanceVolume {
		return []*privatev1.ComputeInstanceVolume{
			privatev1.ComputeInstanceVolume_builder{
				DiskKey: "boot", StorageClass: "local", Provisioner: "topolvm.io", VolumeId: bootID,
			}.Build(),
			privatev1.ComputeInstanceVolume_builder{
				DiskKey: "disk-1", StorageClass: "local", Provisioner: "topolvm.io",
			}.Build(),
		}
	}

	expectFeedbackVolumes := func(status *privatev1.ComputeInstanceStatus, bootID string) {
		GinkgoHelper()
		disks := status.GetVolumes()
		Expect(disks).To(HaveLen(2))
		Expect(disks[0].GetDiskKey()).To(Equal("boot"))
		Expect(disks[0].GetVolumeId()).To(Equal(bootID))
		Expect(disks[1].GetDiskKey()).To(Equal("disk-1"))
		Expect(disks[1].GetVolumeId()).To(BeEmpty())
		for _, disk := range disks {
			Expect(disk.GetStorageClass()).To(Equal("local"))
			Expect(disk.GetProvisioner()).To(Equal("topolvm.io"))
		}
		registrations := status.GetVolumeRegistration()
		Expect(registrations).To(HaveLen(2))
		Expect(registrations[0].GetDiskKey()).To(Equal("boot"))
		Expect(registrations[0].GetState()).To(Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))
		Expect(registrations[1].GetDiskKey()).To(Equal("disk-1"))
		Expect(registrations[1].GetState()).To(Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN))
	}

	Context("When reconciling a resource that is being deleted", func() {
		BeforeEach(func() {
			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
					Finalizers: []string{osacComputeInstanceFeedbackFinalizer},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			vm.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{{SizeGiB: 10, StorageTier: "standard"}}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())

			// Set the phase to Deleting (as the main controller would do in handleDelete)
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Volumes = []osacv1alpha1.ComputeInstanceVolumeStatus{
				{DiskKey: "boot", StorageClass: "local", Provisioner: "topolvm.io"},
				{DiskKey: "disk-1", StorageClass: "local", Provisioner: "topolvm.io"},
			}
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseDeleting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			// Delete the CR (sets DeletionTimestamp, CR stays because of finalizer)
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			Expect(k8sClient.Delete(ctx, vm)).To(Succeed())

			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: &privatev1.ComputeInstance{
					Id:   ciID,
					Spec: &privatev1.ComputeInstanceSpec{},
					Status: &privatev1.ComputeInstanceStatus{
						State:   privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
						Volumes: feedbackVolumes("volume-delete-feedback"),
						VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "boot",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
							}.Build(),
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "disk-1",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
							}.Build(),
						},
					},
				},
			}
			mockClient.updateResponse = &privatev1.ComputeInstancesUpdateResponse{}
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			if err == nil {
				// Force delete by removing finalizers
				vm.Finalizers = nil
				Expect(k8sClient.Update(ctx, vm)).To(Succeed())
			}
		})

		It("should sync Deleting state to fulfillment service", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate).NotTo(BeNil())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING))
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.volumes"))
			Expect(mockClient.lastUpdateMask.GetPaths()).ToNot(ContainElement("status.volume_registration"))
			Expect(mockClient.lastUpdateLock).To(BeTrue())
			expectFeedbackVolumes(mockClient.lastUpdate.GetStatus(), "volume-delete-feedback")
		})

		It("should signal and remove finalizer when it's the last one", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeTrue())
			Expect(mockClient.signalID).To(Equal(ciID))

			// CR should be gone (finalizer removed, GC proceeds)
			updated := &osacv1alpha1.ComputeInstance{}
			err = k8sClient.Get(ctx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

		It("should still remove finalizer when Signal fails", func() {
			mockClient.signalError = errors.New("already archived")

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeTrue())

			// Finalizer should still be removed despite Signal error
			updated := &osacv1alpha1.ComputeInstance{}
			err = k8sClient.Get(ctx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

	})

	Context("When reconciling a resource being deleted with multiple finalizers", func() {
		const deletingResourceName = "test-ci-multi-fin"

		var deletingNamespacedName types.NamespacedName

		BeforeEach(func() {
			deletingNamespacedName = types.NamespacedName{
				Name:      deletingResourceName,
				Namespace: computeInstanceNS,
			}

			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      deletingResourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
					Finalizers: []string{osacComputeInstanceFinalizer, osacComputeInstanceFeedbackFinalizer},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, deletingNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseDeleting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, deletingNamespacedName, vm)).To(Succeed())
			Expect(k8sClient.Delete(ctx, vm)).To(Succeed())

			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: &privatev1.ComputeInstance{
					Id:   ciID,
					Spec: &privatev1.ComputeInstanceSpec{},
					Status: &privatev1.ComputeInstanceStatus{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
					},
				},
			}
			mockClient.updateResponse = &privatev1.ComputeInstancesUpdateResponse{}
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, deletingNamespacedName, vm)
			if err == nil {
				vm.Finalizers = nil
				Expect(k8sClient.Update(ctx, vm)).To(Succeed())
			}
		})

		It("should not signal when other finalizers are still present", func() {
			request := reconcile.Request{
				NamespacedName: deletingNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			// Should sync state but NOT signal
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeFalse())

			// Finalizer should still be present
			updated := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, deletingNamespacedName, updated)).To(Succeed())
			Expect(controllerutil.ContainsFinalizer(updated, osacComputeInstanceFeedbackFinalizer)).To(BeTrue())
		})
	})

	Context("When reconciling a resource being deleted without feedback finalizer", func() {
		const deletingResourceName = "test-ci-no-fb-fin"

		var deletingNamespacedName types.NamespacedName

		BeforeEach(func() {
			deletingNamespacedName = types.NamespacedName{
				Name:      deletingResourceName,
				Namespace: computeInstanceNS,
			}

			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      deletingResourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
					Finalizers: []string{osacComputeInstanceFinalizer},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, deletingNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseDeleting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, deletingNamespacedName, vm)).To(Succeed())
			Expect(k8sClient.Delete(ctx, vm)).To(Succeed())

			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: &privatev1.ComputeInstance{
					Id:   ciID,
					Spec: &privatev1.ComputeInstanceSpec{},
					Status: &privatev1.ComputeInstanceStatus{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
					},
				},
			}
			mockClient.updateResponse = &privatev1.ComputeInstancesUpdateResponse{}
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, deletingNamespacedName, vm)
			if err == nil {
				vm.Finalizers = nil
				Expect(k8sClient.Update(ctx, vm)).To(Succeed())
			}
		})

		It("should not add finalizer to CR being deleted without feedback finalizer", func() {
			request := reconcile.Request{
				NamespacedName: deletingNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())

			// Verify feedback finalizer was NOT added
			updated := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, deletingNamespacedName, updated)).To(Succeed())
			Expect(controllerutil.ContainsFinalizer(updated, osacComputeInstanceFeedbackFinalizer)).To(BeFalse())
			// Signal should NOT be called (our finalizer isn't present)
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	Context("When reconciling a resource being deleted and fulfillment-service returns NotFound", func() {
		BeforeEach(func() {
			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
					Finalizers: []string{osacComputeInstanceFeedbackFinalizer},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseDeleting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			Expect(k8sClient.Delete(ctx, vm)).To(Succeed())

			mockClient.getError = grpcstatus.Errorf(codes.NotFound, "object with identifier '%s' not found", ciID)
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			if err == nil {
				vm.Finalizers = nil
				Expect(k8sClient.Update(ctx, vm)).To(Succeed())
			}
		})

		It("should remove feedback finalizer and return without error", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
			Expect(mockClient.signalCalled).To(BeFalse())

			updated := &osacv1alpha1.ComputeInstance{}
			err = k8sClient.Get(ctx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("When fulfillment-service returns NotFound for a resource that is NOT being deleted", func() {
		BeforeEach(func() {
			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
					Finalizers: []string{osacComputeInstanceFeedbackFinalizer},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())

			mockClient.getError = grpcstatus.Errorf(codes.NotFound, "object with identifier '%s' not found", ciID)
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			if err == nil {
				vm.Finalizers = nil
				_ = k8sClient.Update(ctx, vm)
				_ = k8sClient.Delete(ctx, vm)
			}
		})

		It("should propagate the NotFound error", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(codes.NotFound))
		})
	})

	Context("When reconciling a valid resource", func() {
		BeforeEach(func() {
			// Reset mock client state
			mockClient.updateCalled = false
			mockClient.lastUpdate = nil

			vm := &osacv1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: computeInstanceNS,
					Labels: map[string]string{
						osacComputeInstanceIDLabel: ciID,
					},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			vm.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{{SizeGiB: 10, StorageTier: "standard"}}
			Expect(k8sClient.Create(ctx, vm)).To(Succeed())
			// Update status separately since Status is a subresource - need to get fresh copy
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			Expect(err).NotTo(HaveOccurred())
			vm.Status.Volumes = []osacv1alpha1.ComputeInstanceVolumeStatus{
				{DiskKey: "boot", StorageClass: "local", Provisioner: "topolvm.io"},
				{DiskKey: "disk-1", StorageClass: "local", Provisioner: "topolvm.io"},
			}
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseRunning
			vm.Status.Conditions = []metav1.Condition{
				{
					Type:               string(osacv1alpha1.ComputeInstanceConditionConfigurationApplied),
					Status:             metav1.ConditionFalse,
					Reason:             "AsExpected",
					Message:            "Applying configuration",
					LastTransitionTime: metav1.NewTime(time.Now().UTC()),
				},
			}
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			// Setup mock response
			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: &privatev1.ComputeInstance{
					Id:   ciID,
					Spec: &privatev1.ComputeInstanceSpec{},
					Status: &privatev1.ComputeInstanceStatus{
						State:   privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_UNSPECIFIED,
						Volumes: feedbackVolumes("volume-feedback"),
						VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "boot",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
							}.Build(),
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "disk-1",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
							}.Build(),
						},
					},
				},
			}
			mockClient.updateResponse = &privatev1.ComputeInstancesUpdateResponse{}
		})

		AfterEach(func() {
			vm := &osacv1alpha1.ComputeInstance{}
			err := k8sClient.Get(ctx, typeNamespacedName, vm)
			if err == nil {
				// Remove finalizers so the CR can be deleted
				vm.Finalizers = nil
				_ = k8sClient.Update(ctx, vm)
				Expect(k8sClient.Delete(ctx, vm)).To(Succeed())
			}
		})

		It("should add feedback finalizer on first reconcile", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())

			// Verify feedback finalizer was added
			updated := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, updated)).To(Succeed())
			Expect(controllerutil.ContainsFinalizer(updated, osacComputeInstanceFeedbackFinalizer)).To(BeTrue())
		})

		It("should successfully sync conditions, phase, and observed interfaces", func() {
			ci := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, ci)).To(Succeed())
			ci.Status.Interfaces = []osacv1alpha1.ComputeInstanceInterfaceStatus{{
				Name: "tenant", IPAddress: "192.0.2.11", MACAddress: "02:aa:00:00:00:02",
			}}
			Expect(k8sClient.Status().Update(ctx, ci)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate).NotTo(BeNil())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
			Expect(mockClient.lastUpdateMask).NotTo(BeNil())
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.compute_network_attachment_statuses"))
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.interfaces"))
			interfaces := mockClient.lastUpdate.GetStatus().GetInterfaces()
			Expect(interfaces).To(HaveLen(1))
			Expect(interfaces[0].GetName()).To(Equal("tenant"))
			Expect(interfaces[0].GetIpAddress()).To(Equal("192.0.2.11"))
			Expect(interfaces[0].GetMacAddress()).To(Equal("02:aa:00:00:00:02"))
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.volumes"))
			Expect(mockClient.lastUpdateMask.GetPaths()).ToNot(ContainElement("status.volume_registration"))
			Expect(mockClient.lastUpdateLock).To(BeTrue())
			expectFeedbackVolumes(mockClient.lastUpdate.GetStatus(), "volume-feedback")

			By("clearing private interface status when the VMI no longer reports it")
			Expect(k8sClient.Get(ctx, typeNamespacedName, ci)).To(Succeed())
			ci.Status.Interfaces = nil
			Expect(k8sClient.Status().Update(ctx, ci)).To(Succeed())
			_, err = reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCount).To(Equal(2))
			Expect(mockClient.lastUpdate.GetStatus().GetInterfaces()).To(BeEmpty())
		})

		It("should sync ConfigurationApplied condition", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			// Check that the condition was synced
			vm := mockClient.lastUpdate
			found := false
			for _, cond := range vm.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
					Expect(cond.GetMessage()).To(Equal("Applying configuration"))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync Starting phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseStarting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
		})

		It("should sync Failed phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseFailed
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		})

		It("should sync Deleting phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseDeleting
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING))
		})

		It("should update only once when reconciliation is run twice with same data", func() {
			// Reset update count
			mockClient.updateCount = 0
			mockClient.updateCalled = false

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}

			// First reconciliation - should trigger an update
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCount).To(Equal(1))
			Expect(mockClient.updateCalled).To(BeTrue())

			// Second reconciliation with same data - should NOT trigger another update
			// because the VM object in the fulfillment service now matches what we're trying to sync
			// We need to update the mock's getResponse to reflect the state after the first update
			mockClient.getResponse = &privatev1.ComputeInstancesGetResponse{
				Object: mockClient.lastUpdate,
			}

			// Run reconciliation again
			result, err = reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			// Update count should still be 1, not 2, because only the timestamp changed, not the status
			Expect(mockClient.updateCount).To(Equal(1))
		})

		It("should sync lastRestartedAt when set in K8s CR", func() {
			// Get the ComputeInstance and update its status with lastRestartedAt
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())

			// Use time without nanoseconds to match protobuf precision
			restartTime := metav1.NewTime(time.Now().UTC().Truncate(time.Second))
			computeInstance.Status.LastRestartedAt = &restartTime
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate).NotTo(BeNil())

			// Verify lastRestartedAt was synced
			Expect(mockClient.lastUpdate.GetStatus().HasLastRestartedAt()).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetLastRestartedAt().AsTime()).To(Equal(restartTime.Time))
		})

		It("should not set lastRestartedAt when nil in K8s CR", func() {
			// Get the ComputeInstance - lastRestartedAt should be nil by default
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			Expect(computeInstance.Status.LastRestartedAt).To(BeNil())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate).NotTo(BeNil())

			// Verify lastRestartedAt was NOT set (still using default from mock)
			Expect(mockClient.lastUpdate.GetStatus().HasLastRestartedAt()).To(BeFalse())
		})

		It("should sync RestartInProgress condition when set to True", func() {
			// Get the ComputeInstance and add RestartInProgress condition
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())

			restartInProgressMessage := "Restart initiated at 2026-02-01T10:20:58Z"
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionRestartInProgress),
				Status:             metav1.ConditionTrue,
				Reason:             "RestartInProgress",
				Message:            restartInProgressMessage,
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			// Verify RestartInProgress condition was synced
			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
					Expect(cond.GetMessage()).To(Equal(restartInProgressMessage))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync RestartFailed condition when set to True", func() {
			// Get the ComputeInstance and add RestartFailed condition
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())

			restartFailedMessage := "No VirtualMachine reference found"
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionRestartFailed),
				Status:             metav1.ConditionTrue,
				Reason:             "NoVMReference",
				Message:            restartFailedMessage,
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			// Verify RestartFailed condition was synced
			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_RESTART_FAILED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
					Expect(cond.GetMessage()).To(Equal(restartFailedMessage))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync Stopping phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseStopping
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STOPPING))
		})

		It("should sync Stopped phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhaseStopped
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STOPPED))
		})

		It("should sync Paused phase", func() {
			vm := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, vm)).To(Succeed())
			vm.Status.Phase = osacv1alpha1.ComputeInstancePhasePaused
			Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_PAUSED))
		})

		It("should sync Provisioned condition when True", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())

			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionProvisioned),
				Status:             metav1.ConditionTrue,
				Reason:             osacv1alpha1.ReasonInfrastructureReady,
				Message:            "All infrastructure resources provisioned successfully",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
					Expect(cond.GetReason()).To(Equal(osacv1alpha1.ReasonInfrastructureReady))
					Expect(cond.GetMessage()).To(Equal("All infrastructure resources provisioned successfully"))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync Provisioned condition when False", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionProvisioned),
				Status:             metav1.ConditionFalse,
				Reason:             osacv1alpha1.ReasonProvisioningStorage,
				Message:            "Creating DataVolumes for boot disk (20GiB)",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
					Expect(cond.GetMessage()).To(Equal("Creating DataVolumes for boot disk (20GiB)"))
					Expect(cond.GetReason()).To(Equal(osacv1alpha1.ReasonProvisioningStorage))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync Ready condition with Reason", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionReady),
				Status:             metav1.ConditionTrue,
				Reason:             osacv1alpha1.ReasonAsExpected,
				Message:            "",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
					Expect(cond.GetReason()).To(Equal(osacv1alpha1.ReasonAsExpected))
					Expect(cond.GetMessage()).To(Equal(""))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync Ready condition when False with reason and message", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			msg := "VirtualMachine not yet created, waiting for provisioning"
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionReady),
				Status:             metav1.ConditionFalse,
				Reason:             osacv1alpha1.ReasonWaitingForVM,
				Message:            msg,
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
					Expect(cond.GetReason()).To(Equal(osacv1alpha1.ReasonWaitingForVM))
					Expect(cond.GetMessage()).To(Equal(msg))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync RestartRequired condition when True", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionRestartRequired),
				Status:             metav1.ConditionTrue,
				Reason:             "AsExpected",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_RESTART_REQUIRED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync RestartRequired condition when False", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.Conditions = append(computeInstance.Status.Conditions, metav1.Condition{
				Type:               string(osacv1alpha1.ComputeInstanceConditionRestartRequired),
				Status:             metav1.ConditionFalse,
				Reason:             "AsExpected",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			found := false
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_RESTART_REQUIRED {
					Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})

		It("should sync external IP address from status", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.ExternalIPAddress = "10.0.0.100"
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetExternalIpAddress()).To(Equal("10.0.0.100"))
		})

		It("should sync both the external IP and interface addresses when present", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.ExternalIPAddress = "10.0.0.100"
			computeInstance.Status.Interfaces = []osacv1alpha1.ComputeInstanceInterfaceStatus{{
				Name: "tenant", IPAddress: "192.168.1.50",
			}}
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetExternalIpAddress()).To(Equal("10.0.0.100"))
			interfaces := mockClient.lastUpdate.GetStatus().GetInterfaces()
			Expect(interfaces).To(HaveLen(1))
			Expect(interfaces[0].GetIpAddress()).To(Equal("192.168.1.50"))
		})

		It("should clear addresses when neither external IP nor interfaces are set", func() {
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetExternalIpAddress()).To(BeEmpty())
			Expect(mockClient.lastUpdate.GetStatus().GetInterfaces()).To(BeEmpty())
		})

		It("should clear external IP when status field is cleared after detach", func() {
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.ExternalIPAddress = "10.0.0.100"
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.lastUpdate.GetStatus().GetExternalIpAddress()).To(Equal("10.0.0.100"))

			// Simulate detach: clear the status field
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())
			computeInstance.Status.ExternalIPAddress = ""
			Expect(k8sClient.Status().Update(ctx, computeInstance)).To(Succeed())

			mockClient.updateCalled = false
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetExternalIpAddress()).To(BeEmpty())
		})

		It("should not crash when restart conditions are not present", func() {
			// RestartInProgress and RestartFailed conditions should not be present by default
			computeInstance := &osacv1alpha1.ComputeInstance{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, computeInstance)).To(Succeed())

			// Verify conditions don't include restart conditions
			for _, cond := range computeInstance.Status.Conditions {
				Expect(cond.Type).NotTo(Equal(string(osacv1alpha1.ComputeInstanceConditionRestartInProgress)))
				Expect(cond.Type).NotTo(Equal(string(osacv1alpha1.ComputeInstanceConditionRestartFailed)))
			}

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
		})
	})
})
