/*
Copyright 2026 Red Hat Inc.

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

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type vastBlockStatusFault struct {
	client.Client
	dropPin bool
}

func (c vastBlockStatusFault) Status() client.SubResourceWriter {
	return vastBlockStatusFaultWriter{SubResourceWriter: c.Client.Status(), dropPin: c.dropPin}
}

type vastBlockStatusFaultWriter struct {
	client.SubResourceWriter
	dropPin bool
}

func (w vastBlockStatusFaultWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	vol := obj.(*v1alpha1.Volume)
	if vol.Status.Phase == v1alpha1.VolumePhaseReady {
		return errors.New("simulated lost final status write")
	}
	if w.dropPin {
		vol.Status.VASTBlockCreate = nil
	}
	return w.SubResourceWriter.Update(ctx, obj, opts...)
}

var _ = Describe("VAST block controller recovery", func() {
	DescribeTable("reconciles VAST block requests", func(failure string) {
		ctx := context.Background()
		var fixture *vastBlockFixture
		var renew, rotate func()
		if failure == "escalation" {
			fixture, renew, rotate = startRotatingVASTBlockFixture(GinkgoT())
		} else {
			fixture = startVASTBlockFixture(GinkgoT())
		}
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		checkpointTime := now
		vol := &v1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pvc-1", Namespace: "default", Annotations: map[string]string{osacTenantKey: "acme"},
			},
			Spec: v1alpha1.VolumeSpec{
				StorageTier: "gold", SizeGiB: 1, AccessMode: v1alpha1.VolumeAccessModeReadWriteOnce,
			},
		}
		if failure == "oversize" {
			vol.Spec.SizeGiB = maxCapacityGiB + 1
		}
		Expect(k8sClient.Create(ctx, vol)).To(Succeed())
		key := client.ObjectKeyFromObject(vol)
		DeferCleanup(func() {
			current := &v1alpha1.Volume{}
			if err := k8sClient.Get(ctx, key, current); apierrors.IsNotFound(err) {
				return
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			current.Finalizers = nil
			Expect(client.IgnoreNotFound(k8sClient.Update(ctx, current))).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, current))).To(Succeed())
		})
		vol.Status.Provider, vol.Status.Protocol = storageProviderVAST, v1alpha1.VolumeProtocolBlock
		Expect(k8sClient.Status().Update(ctx, vol)).To(Succeed())
		primary := backendBlockSecret("be-001", fixture.host)
		primary.Namespace = vol.Namespace
		primary.UID = ""
		if failure == "malformed-tenant-id" {
			primary.Data[secretKeyVASTTenantID] = []byte("invalid-fixture-value")
		}
		createSecret := func(secret *corev1.Secret) {
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() error { return client.IgnoreNotFound(k8sClient.Delete(ctx, secret)) })
		}
		if failure != "missing-secret" {
			createSecret(primary)
		}
		if failure == "missing-secret" {
			alias := primary.DeepCopy()
			alias.Name = "vast-tenant-config-acme"
			createSecret(alias)
			other := backendBlockSecret("be-002", fixture.host)
			other.Namespace, other.UID = vol.Namespace, ""
			createSecret(other)
		}
		if failure == "ambiguous-secret" {
			duplicate := backendBlockSecret("be-001", fixture.host)
			duplicate.Name, duplicate.Namespace, duplicate.UID = "duplicate-fixture", vol.Namespace, ""
			createSecret(duplicate)
		}

		request := mcreconcile.Request{Request: reconcile.Request{NamespacedName: key}}
		tier := privatev1.StorageTier_builder{
			Metadata: privatev1.Metadata_builder{Name: "gold"}.Build(),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: "be-001"}.Build()},
			}.Build(),
		}.Build()
		tiers := &preparationTestTiers{items: []*privatev1.StorageTier{tier}}
		current := &v1alpha1.Volume{}
		first := &fakeCSIClient{
			createResp: &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "pvc-1@fixture"}},
			onCreate: func() {
				Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				Expect(current.Status.VASTBlockCreate).NotTo(BeNil())
				Expect(current.Status.VASTBlockCreate.ViewID).To(Equal(int64(70)))
				Expect(current.Status.VASTBlockCreate.Name).To(Equal("pvc-1"))
				Expect(current.Status.VASTBlockCreate.ProviderName).To(Equal("pvc-1"))
				Expect(current.Status.VASTBlockCreate.BackendID).To(Equal("be-001"))
				Expect(current.Status.VASTBlockCreate.SecretUID).To(Equal(string(primary.UID)))
				Expect(current.Status.VASTBlockCreate.EndpointKey).To(Equal(vastEndpointKey(fixture.host)))
				Expect(current.Status.VASTBlockCreate.Tenant).To(Equal("acme"))
				Expect(current.Status.VASTBlockCreate.TenantID).To(Equal(int64(42)))
				Expect(current.Status.VASTBlockCreate.Subsystem).To(Equal("view-acme-abc123-gold"))
				Expect(current.Status.VASTBlockCreate.SizeBytes).To(Equal(int64(bytesPerGiB)))
				Expect(current.Status.VASTBlockCreate.ViewNQN).To(Equal("nqn.2026-01.test:array1.view70"))
				Expect(current.Status.VASTBlockCreate.TLSKey).To(MatchRegexp("^[a-f0-9]{64}$"))
				Expect(current.Status.VendorVolumeID).To(BeEmpty())
				Expect(current.Status.VendorContext).To(BeEmpty())
				condition := apimeta.FindStatusCondition(current.Status.Conditions, vastBlockUnresolvedCondition)
				Expect(condition).NotTo(BeNil())
				Expect(condition.LastTransitionTime.Time.Equal(checkpointTime)).To(BeTrue())
			},
		}
		writer := k8sClient
		localFailure := ""
		switch failure {
		case "malformed-tenant-id":
			localFailure = "VAST block hub Secret key vast_tenant_id must be a positive 64-bit integer"
		case "ambiguous-secret":
			localFailure = "multiple VAST block backend Secrets match the volume"
		case "oversize":
			localFailure = "requested capacity 8589934592 GiB is outside the supported range"
		case "provider", "escalation":
			first.createErr = grpcstatus.Error(codes.Unavailable, "fixture RPC result unavailable")
		case "provider-dial-sentinel":
			first.createErr = ErrVendorControllerUnreachable
		case "status", "pruned":
			writer = vastBlockStatusFault{Client: k8sClient, dropPin: failure == "pruned"}
		}
		unreachableEndpoint := ""
		dialUnavailable := failure == "unreachable-controller"
		if dialUnavailable {
			unreachableEndpoint = closedLocalEndpoint(GinkgoTB())
		}
		newReconciler := func(c client.Client, vendor *fakeCSIClient, enableRecovery bool) *VolumeReconciler {
			endpoints := perProtocolEndpoints()
			if unreachableEndpoint != "" {
				endpoints["vast/block"] = unreachableEndpoint
			}
			provisioner, err := NewVastVendorProvisioner(k8sClient, vol.Namespace, endpoints)
			Expect(err).NotTo(HaveOccurred())
			if enableRecovery {
				Expect(provisioner.ConfigureBlockRecovery("be-001="+fixture.host, fixture.caFile)).To(Succeed())
			}
			provisioner.dial = func(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error) {
				vendor.dials++
				if dialUnavailable {
					return dialVendorController(ctx, endpoint)
				}
				return vendor, func() error { return nil }, nil
			}
			return &VolumeReconciler{
				Client: c, mgr: testMcManager, TiersClient: tiers,
				VendorProvisioners: VendorProvisionerRegistry{storageProviderVAST: provisioner},
				vastBlockNow:       func() time.Time { return now },
			}
		}
		if failure == "missing-secret" {
			reconciler := newReconciler(writer, first, true)
			for range 2 {
				result, err := reconciler.Reconcile(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(vastBlockLookupInterval))
				Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseProgressing))
				Expect(current.Status.VASTBlockCreate).To(BeNil())
				Expect(current.Status.VendorVolumeID).To(BeEmpty())
				Expect(apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockSecretMissing"))
			}
			Expect(first.dials).To(BeZero())
			Expect(first.createReq).To(BeNil())
			Expect(fixture.authCalls.Load()).To(BeZero())
			Expect(fixture.volumeGets.Load()).To(BeZero())
			createSecret(primary)
		}
		if failure == "unreachable-controller" {
			result, err := newReconciler(writer, first, true).Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(vastBlockLookupInterval))
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseProgressing))
			Expect(current.Status.VASTBlockCreate).To(BeNil())
			Expect(current.Status.VendorVolumeID).To(BeEmpty())
			Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
			Expect(apimeta.FindStatusCondition(current.Status.Conditions, vastBlockUnresolvedCondition)).To(BeNil())
			condition := apimeta.FindStatusCondition(current.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Reason).To(Equal("VASTBlockControllerUnreachable"))
			Expect(first.dials).To(Equal(1))
			Expect(first.createReq).To(BeNil())
			Expect(fixture.authCalls.Load()).To(BeZero())
			Expect(fixture.volumeGets.Load()).To(BeZero())
			dialUnavailable = false
		}

		if localFailure != "" {
			// A malformed tenant ID must fail even without direct VMS recovery.
			first.onCreate = nil
			_, err := newReconciler(writer, first, false).Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.Status.VASTBlockCreate).To(BeNil())
			Expect(current.Status.VendorVolumeID).To(BeEmpty())
			Expect(current.Status.VendorContext).To(BeEmpty())
			Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseFailed))
			condition := apimeta.FindStatusCondition(current.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Reason).To(Equal("ProvisioningFailed"))
			Expect(condition.Message).To(Equal(localFailure))
			Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
			Expect(k8sClient.Delete(ctx, current)).To(Succeed())
			reconciler := newReconciler(k8sClient, first, true)
			for range 3 {
				_, err := reconciler.Reconcile(ctx, request)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, current))).To(BeTrue())
			Expect(first.dials).To(BeZero())
			Expect(first.createReq).To(BeNil())
			Expect(first.deleteReq).To(BeNil())
			Expect(fixture.authCalls.Load()).To(BeZero())
			Expect(fixture.volumeGets.Load()).To(BeZero())
			return
		}

		if failure == "in-flight" {
			fixture.setVolumes("[]")
			restartedCSI := &fakeCSIClient{}
			restarted := newReconciler(k8sClient, restartedCSI, true)
			checkpoint := first.onCreate
			first.onCreate = func() {
				checkpoint()
				Expect(k8sClient.Delete(ctx, current)).To(Succeed())
				_, err := restarted.Reconcile(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				result, err := restarted.Reconcile(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(vastBlockLookupInterval))
				Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
				Expect(current.Status.VendorVolumeID).To(BeEmpty())
				Expect(apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockNotObserved"))
				Expect(restartedCSI.createReq).To(BeNil())
				Expect(restartedCSI.deleteReq).To(BeNil())
			}
			_, err := newReconciler(writer, first, true).Reconcile(ctx, request)
			Expect(err).To(MatchError(ContainSubstring("changed during provisioning")))
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.Status.VendorVolumeID).To(BeEmpty())
			return
		}

		_, err := newReconciler(writer, first, true).Reconcile(ctx, request)
		if failure == "pruned" {
			Expect(err).To(MatchError(ContainSubstring("did not retain")))
			Expect(first.createReq).To(BeNil())
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.Status.VASTBlockCreate).To(BeNil())
			stale := apimeta.FindStatusCondition(current.Status.Conditions, vastBlockUnresolvedCondition)
			Expect(stale.LastTransitionTime.Time.Equal(checkpointTime)).To(BeTrue())
			// A newer CRD can retain the first usable checkpoint. Its clock must
			// start there even if the earlier status write left a condition.
			now = checkpointTime.Add(2 * vastBlockInvestigationAfter)
			checkpointTime = now
			_, err = newReconciler(k8sClient, first, true).Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(first.createReq).NotTo(BeNil())
			return
		}
		if failure == "status" {
			Expect(err).To(MatchError(ContainSubstring("lost final status write")))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(first.createReq).NotTo(BeNil())

		if failure == "success" || failure == "missing-secret" || failure == "unreachable-controller" {
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.UID).To(Equal(vol.UID))
			Expect(current.Status.VendorVolumeID).To(Equal("pvc-1@fixture"))
			Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseReady))
			Expect(current.Status.VASTBlockCreate.BackendID).To(Equal("be-001"))
			Expect(apimeta.FindStatusCondition(current.Status.Conditions, vastBlockUnresolvedCondition)).To(BeNil())
			if failure == "missing-secret" {
				Expect(k8sClient.Delete(ctx, primary)).To(Succeed())
			}
			Expect(k8sClient.Delete(ctx, current)).To(Succeed())
			reconciler := newReconciler(k8sClient, first, true)
			_, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			_, err = reconciler.Reconcile(ctx, request)
			if failure == "missing-secret" {
				Expect(errors.Is(err, errVASTBlockSecretMissing)).To(BeTrue())
				Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseDeleting))
				Expect(current.Status.VendorVolumeID).To(Equal("pvc-1@fixture"))
				Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
				Expect(apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VendorDeleteFailed"))
				Expect(first.dials).To(Equal(1))
				Expect(first.deleteReq).To(BeNil())
				Expect(fixture.authCalls.Load()).To(Equal(int32(1)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(first.deleteReq.GetVolumeId()).To(Equal("pvc-1@fixture"))
			Expect(first.deleteReq.GetSecrets()["endpoint"]).To(Equal(fixture.host))
			Expect(fixture.volumeGets.Load()).To(BeZero())
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseDeleted))
			_, err = reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, current))).To(BeTrue())
			return
		}
		if failure == "escalation" {
			fixture.setVolumes("[]")
			observer := &fakeCSIClient{}
			assertObservation := func(lookupReason, unresolvedReason string) {
				result, err := newReconciler(k8sClient, observer, true).Reconcile(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(vastBlockLookupInterval))
				Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
				Expect(current.Status.VendorVolumeID).To(BeEmpty())
				Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
				Expect(apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal(lookupReason))
				condition := apimeta.FindStatusCondition(current.Status.Conditions, vastBlockUnresolvedCondition)
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(unresolvedReason))
				Expect(condition.LastTransitionTime.Time.Equal(checkpointTime)).To(BeTrue())
			}
			now = checkpointTime.Add(vastBlockInvestigationAfter - time.Second)
			assertObservation("VASTBlockNotObserved", "AwaitingCSIResult")
			Expect(k8sClient.Delete(ctx, current)).To(Succeed())
			_, err := newReconciler(k8sClient, observer, true).Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			now = checkpointTime.Add(vastBlockInvestigationAfter)
			assertObservation("VASTBlockNotObserved", "ManualInvestigationRequired")
			auth := fixture.authCalls.Load()
			rotate()
			assertObservation(vastBlockTLSKeyMismatchReason, "ManualInvestigationRequired")
			Expect(fixture.authCalls.Load()).To(Equal(auth))
			renew()
			fixture.setVolumes("[" + vmsFixtureVolume + "]")
			assertObservation("VASTBlockPresenceVerified", "AwaitingCSIResult")
			Expect(observer.dials).To(BeZero())
			Expect(observer.createReq).To(BeNil())
			Expect(observer.deleteReq).To(BeNil())
			return
		}
		Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
		Expect(current.Status.VASTBlockCreate).NotTo(BeNil())
		checkpoint := *current.Status.VASTBlockCreate
		if failure == "provider" || failure == "provider-dial-sentinel" {
			Expect(apimeta.FindStatusCondition(current.Status.Conditions,
				string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockCreateUncertain"))
		}

		second := backendBlockSecret("be-002", "other.example.test")
		second.Namespace = vol.Namespace
		second.UID = ""
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		DeferCleanup(func() error { return client.IgnoreNotFound(k8sClient.Delete(ctx, second)) })
		tier.GetSpec().SetBackends([]*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: "be-002"}.Build()})

		restartedCSI := &fakeCSIClient{}
		restarted := newReconciler(k8sClient, restartedCSI, true)
		res, err := restarted.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(vastBlockLookupInterval))
		Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
		Expect(current.Status.VendorVolumeID).To(BeEmpty())
		Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseProgressing))
		Expect(current.Status.VASTBlockCreate).To(HaveValue(Equal(checkpoint)))
		Expect(apimeta.FindStatusCondition(current.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockPresenceVerified"))
		Expect(k8sClient.Delete(ctx, current)).To(Succeed())
		_, err = restarted.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())

		fixture.setVolumes("[]")
		res, err = restarted.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(vastBlockLookupInterval))
		Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
		Expect(current.Status.Phase).To(Equal(v1alpha1.VolumePhaseDeleting))
		Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(apimeta.FindStatusCondition(current.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockNotObserved"))

		fixture.setVolumes("[" + vmsFixtureVolume + "]")
		_, err = restarted.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
		Expect(current.Finalizers).To(ContainElement(osacVolumeFinalizer))
		Expect(apimeta.FindStatusCondition(current.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned)).Reason).To(Equal("VASTBlockPresenceVerified"))
		Expect(current.Status.VASTBlockCreate).To(HaveValue(Equal(checkpoint)))
		Expect(restartedCSI.dials).To(BeZero())
		Expect(restartedCSI.createReq).To(BeNil())
		Expect(restartedCSI.deleteReq).To(BeNil())
		Expect(fixture.volumeGets.Load()).To(Equal(int32(3)))
		Expect(tiers.listCalls).To(HaveLen(1))
	},
		Entry("after a successful CSI response loses its status write", "status"),
		Entry("after an uncertain CSI RPC response", "provider"),
		Entry("guards the checkpoint if the RPC returns a dial sentinel", "provider-dial-sentinel"),
		Entry("when an older CRD prunes the checkpoint before CSI", "pruned"),
		Entry("when deletion starts before the original CSI call finishes", "in-flight"),
		Entry("when CSI returns a durable handle and the volume is deleted normally", "success"),
		Entry("retries an unreachable controller before checkpointing and provisions the same volume", "unreachable-controller"),
		Entry("waits for a scoped Secret before create and retains bound deletion protection", "missing-secret"),
		Entry("rejects ambiguous scoped Secrets before create", "ambiguous-secret"),
		Entry("flags aged uncertainty across restarts and preserves late exact presence", "escalation"),
		Entry("locally rejects a malformed tenant ID before create", "malformed-tenant-id"),
		Entry("locally rejects capacity above the CSI byte conversion limit", "oversize"),
	)
})
