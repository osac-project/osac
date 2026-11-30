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
	"testing"

	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/providers/single"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// The hub and target clients have independent stores. The real single-cluster
// provider resolves the target in the same way as the deployed reconciler.
type diskTestHub struct {
	manager.Manager
	hub client.Client
}

func (h diskTestHub) GetAPIReader() client.Reader { return h.hub }
func (h diskTestHub) Add(manager.Runnable) error  { return nil }

func TestDataVolumeCreateOrAdopt(t *testing.T) {
	const id = "vol-a"
	const registryURL = "docker://registry.test/os:boot"
	const annotation = "osac.openshift.io/storage-volume-id"
	for _, tc := range []struct {
		name, existingID string
		race, conflict   bool
	}{
		{name: "resume import", existingID: id},
		{name: "foreign disk", existingID: "vol-b", conflict: true},
		{name: "unannotated disk", conflict: true},
		{name: "matching create race", existingID: id, race: true},
		{name: "foreign create race", existingID: "vol-b", race: true, conflict: true},
		{name: "unannotated create race", race: true, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			scheme := runtime.NewScheme()
			g.Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			g.Expect(cdiv1.AddToScheme(scheme)).To(Succeed())
			vol := &osacv1alpha1.Volume{
				ObjectMeta: metav1.ObjectMeta{
					Name: "disk", Namespace: "hub", Labels: map[string]string{osacVolumeIDLabel: id},
					Annotations: map[string]string{osacTenantKey: "tenant-a"},
				},
				Spec: osacv1alpha1.VolumeSpec{
					SizeGiB: 1, StorageTier: "gold", AccessMode: osacv1alpha1.VolumeAccessModeReadWriteOnce,
					ComputeInstance: &osacv1alpha1.ComputeInstanceLocalReference{ID: "vm"},
					DiskKey:         "boot",
					DiskImage:       &osacv1alpha1.DiskImageReference{ID: "image"},
				},
			}
			tenant := &osacv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", Namespace: "tenants"}}
			tenant.Status.Phase = osacv1alpha1.TenantPhaseReady
			tenant.Status.Namespace = "vm-ns"
			tenant.Status.StorageClasses = []osacv1alpha1.ResolvedStorageClass{{Name: "fast", Tier: "gold"}}
			hub := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(vol).WithObjects(vol, tenant).Build()
			target := fake.NewClientBuilder().WithScheme(scheme).Build()
			disk := &cdiv1.DataVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "ci-vm-boot", Namespace: "vm-ns", UID: "import-uid"},
				Spec: cdiv1.DataVolumeSpec{Source: &cdiv1.DataVolumeSource{
					Registry: &cdiv1.DataVolumeSourceRegistry{ImageStream: ptr.To("cdi-mutated")},
				}},
				Status: cdiv1.DataVolumeStatus{Phase: cdiv1.ImportInProgress},
			}
			if tc.existingID != "" {
				disk.Annotations = map[string]string{annotation: tc.existingID}
			}
			creates := 0
			clientWithRace := interceptor.NewClient(target, interceptor.Funcs{Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				creates++
				g.Expect(tc.race).To(BeTrue(), "unexpected Create on an existing disk")
				desired := obj.(*cdiv1.DataVolume)
				g.Expect(client.ObjectKeyFromObject(desired)).To(Equal(client.ObjectKeyFromObject(disk)))
				g.Expect(desired.Annotations).To(HaveKeyWithValue(annotation, id))
				g.Expect(desired.Spec.Source.Registry.URL).To(HaveValue(Equal(registryURL)))
				g.Expect(desired.Spec.Storage.StorageClassName).To(HaveValue(Equal("fast")))
				g.Expect(cl.Create(ctx, disk)).To(Succeed())
				return cl.Create(ctx, obj, opts...)
			}})
			mgr, err := mcmanager.WithMultiCluster(diskTestHub{hub: hub}, single.New("remote", &testRemoteCluster{client: clientWithRace}))
			g.Expect(err).NotTo(HaveOccurred())
			r := &VolumeReconciler{Client: hub, mgr: mgr, targetCluster: "remote", tenantNamespace: "tenants"}
			catalogCalls := 0
			r.DiskImagesClient = diskImageCatalog{get: func(_ string) (*privatev1.DiskImagesGetResponse, error) {
				catalogCalls++
				if !tc.race {
					return nil, fmt.Errorf("catalog offline")
				}
				spec := privatev1.DiskImageSpec_builder{SourceRef: registryURL}.Build()
				return privatev1.DiskImagesGetResponse_builder{Object: privatev1.DiskImage_builder{Spec: spec}.Build()}.Build(), nil
			}}
			if !tc.race {
				g.Expect(target.Create(ctx, disk)).To(Succeed())
			}
			req := storageReconcileRequest(client.ObjectKeyFromObject(vol))
			_, err = r.Reconcile(ctx, req)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(hub.Get(ctx, req.NamespacedName, vol)).To(Succeed())
			g.Expect(vol.Finalizers).To(ConsistOf("osac.openshift.io/volume-datavolume"))
			_, err = r.Reconcile(ctx, req)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(creates).To(BeZero())
			g.Expect(catalogCalls).To(BeZero())
			_, err = r.Reconcile(ctx, req)
			if tc.conflict {
				g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
			} else {
				g.Expect(err).NotTo(HaveOccurred())
			}
			if tc.race {
				g.Expect(creates).To(Equal(1))
				g.Expect(catalogCalls).To(Equal(1))
			} else {
				g.Expect(creates).To(BeZero())
				g.Expect(catalogCalls).To(BeZero())
			}
			stored := &cdiv1.DataVolume{}
			g.Expect(target.Get(ctx, client.ObjectKeyFromObject(disk), stored)).To(Succeed())
			g.Expect(stored.UID).To(Equal(disk.UID))
			g.Expect(stored.ResourceVersion).To(Equal(disk.ResourceVersion))
			g.Expect(stored.Spec).To(Equal(disk.Spec))
			g.Expect(stored.Status).To(Equal(disk.Status))
		})
	}
}
