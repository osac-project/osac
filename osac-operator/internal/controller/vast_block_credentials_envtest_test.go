/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"errors"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/api/volumecontext"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("VAST block backend selection", Label("vast-block-selection"), func() {
	var (
		vol                *v1alpha1.Volume
		backendA, backendB *corev1.Secret
		alias              *corev1.Secret
		catalogEndpoint    string
		backends           *mockStorageBackendsClient
	)

	newReconciler := func(kubeClient client.Client, csiClient *fakeCSIClient) *VolumeReconciler {
		provisioner := &VastVendorProvisioner{
			reader: k8sClient, configNamespace: "default", endpoints: perProtocolEndpoints(),
			dial: func(context.Context, string, v1alpha1.VolumeProtocol) (vendorCSIClient, func() error, error) {
				csiClient.dials++
				return csiClient, func() error { return nil }, nil
			},
		}
		return &VolumeReconciler{
			Client: kubeClient, BackendsClient: backends,
			VendorProvisioners: VendorProvisionerRegistry{"vast": provisioner},
		}
	}

	newSecret := func(backendID, endpoint string) *corev1.Secret {
		secret := fullSecret()
		secret.Namespace = "default"
		secret.Name = "vast-tenant-backend-config-acme-" + backendID
		secret.Labels = map[string]string{
			osacTenantKey: "acme", "osac.openshift.io/storage-provider": "vast",
			"osac.openshift.io/storage-backend-id": backendID,
		}
		secret.Data[secretKeyVastEndpoint] = []byte(endpoint)
		secret.Data["storage_provider_type"] = []byte("vast")
		secret.Data["vast_tenant_id"] = []byte("42")
		secret.Data[secretKeyTenantUIDHash] = []byte("abc12300")
		return secret
	}

	BeforeEach(func() {
		backendA = newSecret("be-a", "array-a.example")
		backendB = newSecret("be-b", "array-b.example")
		alias = fullSecret()
		alias.Namespace = "default"
		alias.Labels = map[string]string{"osac.openshift.io/storage-config-alias": "true", "osac.openshift.io/storage-backend-id": "be-b"}
		alias.Data[secretKeyVastEndpoint] = []byte("array-b.example")
		for _, secret := range []*corev1.Secret{backendA, backendB, alias} {
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed())
			})
		}
		catalogEndpoint = "https://array-a.example/"
		backends = &mockStorageBackendsClient{getFunc: func(_ context.Context, req *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
			Expect(req.GetId()).To(Equal("be-a"))
			return privatev1.StorageBackendsGetResponse_builder{Object: privatev1.StorageBackend_builder{
				Id: req.GetId(), Spec: privatev1.StorageBackendSpec_builder{Provider: "vast", Endpoint: catalogEndpoint}.Build(),
			}.Build()}.Build(), nil
		}}

		vol = &v1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "bound-block-", Namespace: "default", Annotations: map[string]string{osacTenantKey: "acme"}},
			Spec:       v1alpha1.VolumeSpec{StorageTier: "gold", SizeGiB: 10, AccessMode: v1alpha1.VolumeAccessModeReadWriteOnce},
		}
		Expect(k8sClient.Create(ctx, vol)).To(Succeed())
		DeferCleanup(func() {
			current := &v1alpha1.Volume{}
			key := client.ObjectKeyFromObject(vol)
			if err := k8sClient.Get(ctx, key, current); err == nil {
				current.Finalizers = nil
				Expect(k8sClient.Update(ctx, current)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, current))).To(Succeed())
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}
		})
		vol.Status.Provider = "vast"
		vol.Status.Protocol = v1alpha1.VolumeProtocolBlock
		vol.Status.VendorContext = map[string]string{
			volumecontext.BackendSelection: "be-a/" + volumecontext.Fingerprint(catalogEndpoint, "acme"),
		}
		Expect(k8sClient.Status().Update(ctx, vol)).To(Succeed())
	})

	DescribeTable("provisions with the selected Secret and persists the handle and binding through a conflict and restart", func(hasAlias bool) {
		if !hasAlias {
			Expect(k8sClient.Delete(ctx, alias)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(alias), &corev1.Secret{}))).To(BeTrue())
		}
		tempClient := &conflictOnceStatusClient{Client: k8sClient}
		csiClient := &fakeCSIClient{createResp: &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "vendor-handle"}}}
		r := newReconciler(tempClient, csiClient)
		key := client.ObjectKeyFromObject(vol)
		req := storageReconcileRequest(key)
		_, err := r.Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(csiClient.createReq.GetSecrets()["endpoint"]).To(Equal("array-a.example"))
		Expect(csiClient.createReq.GetParameters()).To(HaveLen(3))
		Expect(csiClient.createReq.GetSecrets()).To(HaveLen(4))
		Expect(csiClient.dials).To(Equal(1))
		Expect(tempClient.statusUpdates.Load()).To(BeNumerically(">=", 2))

		Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
		Expect(vol.Status.VendorVolumeID).To(Equal("vendor-handle"))
		Expect(vol.Status.VendorContext[volumecontext.BackendBinding]).ToNot(BeEmpty())
		remote := privatev1.Volume_builder{Status: &privatev1.VolumeStatus{}}.Build()
		Expect(syncVolumeVendorFields(vol, remote)).To(Succeed())
		Expect(remote.GetStatus().GetVendorContext()).To(Equal(csiClient.createReq.GetParameters()))

		if hasAlias {
			alias.Data[secretKeyVastEndpoint] = []byte("array-c.example")
			Expect(k8sClient.Update(ctx, alias)).To(Succeed())
		} else {
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(alias), &corev1.Secret{}))).To(BeTrue())
		}
		Expect(k8sClient.Delete(ctx, vol)).To(Succeed())

		deleteClient := &fakeCSIClient{}
		r = newReconciler(k8sClient, deleteClient)
		_, err = r.Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		_, err = r.Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteClient.createReq).To(BeNil())
		Expect(deleteClient.deleteReq.GetVolumeId()).To(Equal("vendor-handle"))
		Expect(deleteClient.deleteReq.GetSecrets()["endpoint"]).To(Equal("array-a.example"))
		Expect(deleteClient.deleteReq.GetSecrets()["tenant"]).To(Equal("acme"))
		Expect(deleteClient.deleteReq.GetSecrets()).To(HaveLen(4))
	}, Entry("with a stale compatibility alias", true), Entry("without a compatibility alias", false))

	It("preserves an existing handle and binding if provisioning is entered again", func() {
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		vol.Status.VendorVolumeID = "existing-handle"
		vol.Status.VendorContext[volumecontext.BackendBinding] = "existing-binding"
		Expect(k8sClient.Status().Update(ctx, vol)).To(Succeed())
		key := client.ObjectKeyFromObject(vol)
		csiClient := &fakeCSIClient{}
		r := newReconciler(k8sClient, csiClient)
		_, err := r.Reconcile(ctx, storageReconcileRequest(key))
		Expect(err).ToNot(HaveOccurred())
		Expect(csiClient.dials).To(BeZero())
		Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
		Expect(vol.Status.VendorVolumeID).To(Equal("existing-handle"))
		Expect(vol.Status.VendorContext[volumecontext.BackendBinding]).To(Equal("existing-binding"))
	})

	It("allows deletion without a CSI request when only the selection was recorded", func() {
		vol.Finalizers = []string{osacVolumeFinalizer}
		Expect(k8sClient.Update(ctx, vol)).To(Succeed())
		Expect(k8sClient.Delete(ctx, vol)).To(Succeed())
		key := client.ObjectKeyFromObject(vol)
		req := storageReconcileRequest(key)
		csiClient := &fakeCSIClient{}
		r := newReconciler(k8sClient, csiClient)
		for range 3 {
			_, err := r.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
		}
		Expect(csiClient.dials).To(BeZero())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, vol))).To(BeTrue())
	})

	DescribeTable("retains a bound Volume when the original target cannot be verified",
		func(change func(*VastVendorProvisioner), reason string) {
			csiClient := &fakeCSIClient{createResp: &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "vendor-handle"}}}
			r := newReconciler(k8sClient, csiClient)
			key := client.ObjectKeyFromObject(vol)
			req := storageReconcileRequest(key)
			_, err := r.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
			Expect(vol.Status.VendorVolumeID).To(Equal("vendor-handle"))

			Expect(k8sClient.Delete(ctx, vol)).To(Succeed())
			deleteClient := &fakeCSIClient{}
			r = newReconciler(k8sClient, deleteClient)
			change(r.VendorProvisioners["vast"].(*VastVendorProvisioner))
			_, err = r.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			_, err = r.Reconcile(ctx, req)
			Expect(err).To(MatchError(ContainSubstring(reason)))
			Expect(deleteClient.dials).To(BeZero())
			Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
			Expect(vol.Status.VendorVolumeID).To(Equal("vendor-handle"))
			Expect(vol.Status.VendorContext[volumecontext.BackendBinding]).ToNot(BeEmpty())
			Expect(vol.Finalizers).To(ContainElement(osacVolumeFinalizer))
		},
		Entry("the catalog and Secret point to a replacement endpoint", func(_ *VastVendorProvisioner) {
			catalogEndpoint = "array-b.example"
			backendA.Data[secretKeyVastEndpoint] = []byte(catalogEndpoint)
			Expect(k8sClient.Update(ctx, backendA)).To(Succeed())
		}, "no longer matches the original selection"),
		Entry("the catalog record is unavailable", func(_ *VastVendorProvisioner) {
			backends.getFunc = func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
				return nil, errors.New("fixture backend unavailable")
			}
		}, "cannot read the selected VAST block storage backend"),
		Entry("the selected Secret has been recreated with the same labels", func(_ *VastVendorProvisioner) {
			Expect(k8sClient.Delete(ctx, backendA)).To(Succeed())
			replacement := newSecret("be-a", "array-a.example")
			Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
			Expect(replacement.UID).NotTo(Equal(backendA.UID))
		}, errVASTBlockBinding.Error()),
		Entry("the configured block controller route changes", func(p *VastVendorProvisioner) {
			p.endpoints["vast/block"] = "replacement.svc:50051"
		}, errVASTBlockBinding.Error()),
	)

	It("retains the original selection if persisting a successful create fails", func() {
		csiClient := &fakeCSIClient{createResp: &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "vendor-handle"}}}
		r := newReconciler(rejectVolumeStatusWrite{Client: k8sClient}, csiClient)
		key := client.ObjectKeyFromObject(vol)
		req := storageReconcileRequest(key)
		_, err := r.Reconcile(ctx, req)
		Expect(err).To(MatchError("fixture status write failed"))
		Expect(csiClient.createReq.GetSecrets()["endpoint"]).To(Equal("array-a.example"))
		Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
		Expect(vol.Status.VendorVolumeID).To(BeEmpty())
		Expect(vol.Status.VendorContext).To(HaveLen(1))

		// The catalog can change while a successful but unpersisted result is
		// missing. Never issue an automatic attempt to the reassigned endpoint.
		catalogEndpoint = "array-b.example"
		restartClient := &fakeCSIClient{}
		r = newReconciler(k8sClient, restartClient)
		_, err = r.Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(restartClient.dials).To(BeZero())
		Expect(k8sClient.Get(ctx, key, vol)).To(Succeed())
		Expect(vol.Status.Phase).To(Equal(v1alpha1.VolumePhaseFailed))
	})
})

type rejectVolumeStatusWrite struct{ client.Client }

func (c rejectVolumeStatusWrite) Status() client.SubResourceWriter {
	return rejectVolumeStatusUpdate{c.Client.Status()}
}

type rejectVolumeStatusUpdate struct{ client.SubResourceWriter }

func (rejectVolumeStatusUpdate) Update(context.Context, client.Object, ...client.SubResourceUpdateOption) error {
	return errors.New("fixture status write failed")
}
