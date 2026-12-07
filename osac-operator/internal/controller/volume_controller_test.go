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
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type diskImageCatalog struct {
	privatev1.DiskImagesClient
	get func(string) (*privatev1.DiskImagesGetResponse, error)
}

func (c diskImageCatalog) Get(_ context.Context, req *privatev1.DiskImagesGetRequest, _ ...grpc.CallOption) (*privatev1.DiskImagesGetResponse, error) {
	return c.get(req.GetId())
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

	Context("VM disk provisioning", func() {
		var tenant *osacv1alpha1.Tenant
		diskKey := client.ObjectKey{Namespace: "default", Name: "ci-123-boot"}
		reconcileDisk := func() error {
			_, err := reconciler.Reconcile(testCtx, storageReconcileRequest(client.ObjectKeyFromObject(vol)))
			return err
		}
		expectNoDisk := func() {
			err := k8sClient.Get(testCtx, diskKey, &cdiv1.DataVolume{})
			ExpectWithOffset(1, errors.IsNotFound(err)).To(BeTrue(), "target GET returned %v", err)
		}
		createFinalizedVolume := func() {
			vol.Finalizers = []string{"osac.openshift.io/volume-datavolume"}
			ExpectWithOffset(1, k8sClient.Create(testCtx, vol)).To(Succeed())
		}
		BeforeEach(func() {
			vol.Labels = map[string]string{osacVolumeIDLabel: "vol-a"}
			vol.Annotations = map[string]string{osacTenantKey: "vm-tenant"}
			vol.Spec.ComputeInstance = &osacv1alpha1.ComputeInstanceLocalReference{ID: "123"}
			vol.Spec.DiskKey = "boot"
			reconciler.targetCluster = mcmanager.LocalCluster
			reconciler.tenantNamespace = "default"
			tenant = &osacv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "vm-tenant", Namespace: "default"}}
			Expect(k8sClient.Create(testCtx, tenant)).To(Succeed())
			DeferCleanup(k8sClient.Delete, testCtx, tenant)
			tenant.Status.Phase = osacv1alpha1.TenantPhaseReady
			tenant.Status.Namespace = diskKey.Namespace
			tenant.Status.StorageClasses = []osacv1alpha1.ResolvedStorageClass{{Name: "tenant-fast", Tier: "gold"}}
			Expect(k8sClient.Status().Update(testCtx, tenant)).To(Succeed())

		})

		It("leaves cluster-owned volumes untouched", func() {
			vol.Spec.ComputeInstance = nil
			vol.Spec.Cluster = &osacv1alpha1.ClusterLocalReference{ID: "cluster-id"}
			vol.Finalizers = []string{"example.com/hold"}
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			stampProviderProtocol(vol)

			checkUnchanged := func() {
				ExpectWithOffset(1, k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
				version := vol.ResourceVersion
				ExpectWithOffset(1, reconcileDisk()).To(Succeed())
				ExpectWithOffset(1, k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
				ExpectWithOffset(1, vol.ResourceVersion).To(Equal(version))
				expectNoDisk()
			}
			checkUnchanged()
			Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
			checkUnchanged()
		})

		It("persists the disk finalizer on the hub before creating storage", func() {
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			_, err := reconciler.Reconcile(testCtx, storageReconcileRequest(client.ObjectKeyFromObject(vol)))
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Finalizers).To(ConsistOf("osac.openshift.io/volume-datavolume"))
			Expect(vol.Status.VMNamespace).To(BeEmpty())
			expectNoDisk()
		})
		AfterEach(func() {
			Expect(mockProv.CreateCallCount()).To(BeZero())
			Expect(mockProv.DeleteCallCount()).To(BeZero())
			Expect(client.IgnoreNotFound(k8sClient.Delete(testCtx, &cdiv1.DataVolume{ObjectMeta: metav1.ObjectMeta{
				Namespace: diskKey.Namespace, Name: diskKey.Name,
			}}))).To(Succeed())
		})

		DescribeTable("creates the requested disk using the tenant's tier", func(source, expectedURL string) {
			if source != "" {
				vol.Spec.DiskImage = &osacv1alpha1.DiskImageReference{ID: "catalog-123"}
				reconciler.DiskImagesClient = diskImageCatalog{get: func(id string) (*privatev1.DiskImagesGetResponse, error) {
					Expect(id).To(Equal("catalog-123"))
					spec := privatev1.DiskImageSpec_builder{SourceRef: source}.Build()
					return privatev1.DiskImagesGetResponse_builder{Object: privatev1.DiskImage_builder{Spec: spec}.Build()}.Build(), nil
				}}
			}
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			expectNoDisk()
			Expect(reconcileDisk()).To(Succeed())
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Status.VMNamespace).To(Equal(diskKey.Namespace))
			expectNoDisk()
			Expect(reconcileDisk()).To(Succeed())
			disk := &cdiv1.DataVolume{}
			Expect(k8sClient.Get(testCtx, diskKey, disk)).To(Succeed())
			Expect(disk.Annotations).To(HaveKeyWithValue("osac.openshift.io/storage-volume-id", "vol-a"))
			Expect(disk.Spec.Storage.StorageClassName).To(HaveValue(Equal("tenant-fast")))
			if source != "" {
				Expect(disk.Spec.Source.Registry.URL).To(HaveValue(Equal(expectedURL)))
			} else {
				Expect(disk.Spec.Source.Blank).NotTo(BeNil())
			}
		},
			Entry("blank data disk without a catalog client", "", ""),
			Entry("bare registry reference with a port", "registry.example.test:5000/images/rhel:boot", "docker://registry.example.test:5000/images/rhel:boot"),
			Entry("Docker registry URL", "docker://registry.example.test/images/rhel:boot", "docker://registry.example.test/images/rhel:boot"),
			Entry("OCI archive URL", "oci-archive:/images/rhel.tar", "oci-archive:/images/rhel.tar"),
		)

		It("creates the disk on the configured remote API server despite a same-name disk on the hub", func() {
			remoteEnv := &envtest.Environment{
				BinaryAssetsDirectory: testEnv.BinaryAssetsDirectory,
				CRDDirectoryPaths:     []string{filepath.Join("..", "..", "test", "integration", "testdata", "datavolumes.yaml")},
				ErrorIfCRDPathMissing: true,
			}
			remoteCfg, err := remoteEnv.Start()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(remoteEnv.Stop)
			remote, err := client.New(remoteCfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			reconciler.mgr = newRemoteTestMcManager(remote)
			reconciler.targetCluster = "remote"

			decoy := &cdiv1.DataVolume{ObjectMeta: metav1.ObjectMeta{Namespace: diskKey.Namespace, Name: diskKey.Name,
				Annotations: map[string]string{"osac.openshift.io/storage-volume-id": "another-volume"},
			}}
			Expect(k8sClient.Create(testCtx, decoy)).To(Succeed())
			hubVersion := decoy.ResourceVersion
			tenant.Status.StorageClasses = nil
			Expect(k8sClient.Status().Update(testCtx, tenant)).To(Succeed())
			sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "remote-gold",
				Labels: map[string]string{osacTenantKey: tenant.Name, osacStorageTierLabel: "gold"},
			}, Provisioner: "kubernetes.io/no-provisioner"}
			Expect(remote.Create(testCtx, sc)).To(Succeed())
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())

			disk := &cdiv1.DataVolume{}
			Expect(remote.Get(testCtx, diskKey, disk)).To(Succeed())
			Expect(disk.Annotations).To(HaveKeyWithValue("osac.openshift.io/storage-volume-id", "vol-a"))
			Expect(disk.Spec.Storage.StorageClassName).To(HaveValue(Equal(sc.Name)))
			Expect(k8sClient.Get(testCtx, diskKey, decoy)).To(Succeed())
			Expect(decoy.ResourceVersion).To(Equal(hubVersion))

			By("resuming an existing disk without re-applying the original spec")
			disk.Spec.Source = &cdiv1.DataVolumeSource{PVC: &cdiv1.DataVolumeSourcePVC{
				Namespace: disk.Namespace, Name: "cdi-import",
			}}
			Expect(remote.Update(testCtx, disk)).To(Succeed())
			importing := disk.DeepCopy()
			Expect(reconcileDisk()).To(Succeed())
			Expect(remote.Get(testCtx, diskKey, disk)).To(Succeed())
			Expect(disk.UID).To(Equal(importing.UID))
			Expect(disk.ResourceVersion).To(Equal(importing.ResourceVersion))
			Expect(disk.Spec).To(Equal(importing.Spec))
		})

		It("leaves the target untouched if the hub finalizer write fails", func() {
			hub, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			reconciler.Client = interceptor.NewClient(hub, interceptor.Funcs{
				Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
					return fmt.Errorf("hub update unavailable")
				},
			})
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			Expect(reconcileDisk()).To(MatchError(ContainSubstring("hub update unavailable")))
			expectNoDisk()
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Finalizers).To(BeEmpty())
		})

		It("leaves storage absent when the namespace status write fails", func() {
			hub, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			reconciler.Client = interceptor.NewClient(hub, interceptor.Funcs{
				SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
					return fmt.Errorf("hub status update unavailable")
				},
			})
			createFinalizedVolume()
			Expect(reconcileDisk()).To(MatchError(ContainSubstring("hub status update unavailable")))
			expectNoDisk()
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Status.VMNamespace).To(BeEmpty())
		})

		It("pins the namespace from the owning ComputeInstance's accepted NetworkAttachment", func() {
			const namespace = "volume-network-namespace"
			Expect(k8sClient.Create(testCtx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
			reconciler.networkingEnabled = true
			reconciler.networkingNamespace = "default"
			createFinalizedVolume()

			waitAndCheckStatus := func() {
				GinkgoHelper()
				result, err := reconciler.Reconcile(testCtx, storageReconcileRequest(client.ObjectKeyFromObject(vol)))
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
				Expect(vol.Status.VMNamespace).To(BeEmpty())
				expectNoDisk()
			}
			waitAndCheckStatus()

			ownerID := vol.Spec.ComputeInstance.ID
			target := osacv1alpha1.NetworkAttachmentTarget{Kind: osacv1alpha1.NetworkAttachmentTargetComputeInstance, ID: ownerID}
			attachment := &osacv1alpha1.NetworkAttachment{
				ObjectMeta: metav1.ObjectMeta{
					Name:        osacv1alpha1.NetworkAttachmentName(target.Kind, target.ID, ""),
					Namespace:   reconciler.networkingNamespace,
					Annotations: map[string]string{osacTenantKey: "other-tenant"},
				},
				Spec: osacv1alpha1.NetworkAttachmentSpec{
					Target: target, Subnet: "vm-subnet", SecurityGroups: []string{"vm-security-group"},
					Interface: osacv1alpha1.NetworkAttachmentInterface{Type: osacv1alpha1.NetworkInterfaceOverlay},
				},
			}
			Expect(k8sClient.Create(testCtx, attachment)).To(Succeed())
			DeferCleanup(k8sClient.Delete, testCtx, attachment)
			Expect(reconcileDisk()).To(MatchError(ContainSubstring("does not match the owner and tenant")))
			attachment.Annotations[osacTenantKey] = tenant.Name
			Expect(k8sClient.Update(testCtx, attachment)).To(Succeed())
			waitAndCheckStatus()

			attachment.Status.VMAttachment = &osacv1alpha1.NetworkAttachmentVMAttachment{Namespace: namespace}
			Expect(k8sClient.Status().Update(testCtx, attachment)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Status.VMNamespace).To(Equal(namespace))
			disk := &cdiv1.DataVolume{}
			key := client.ObjectKey{Namespace: namespace, Name: diskKey.Name}
			Expect(errors.IsNotFound(k8sClient.Get(testCtx, key, disk))).To(BeTrue())

			attachment.Status.VMAttachment.Namespace = diskKey.Namespace
			Expect(k8sClient.Status().Update(testCtx, attachment)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			Expect(k8sClient.Get(testCtx, key, disk)).To(Succeed())
			DeferCleanup(k8sClient.Delete, testCtx, disk)
			expectNoDisk()
		})

		It("skips a deleting VM disk even with a persisted finalizer", func() {
			createFinalizedVolume()
			Expect(k8sClient.Delete(testCtx, vol)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			expectNoDisk()
		})

		It("leaves an unmanaged VM volume untouched", func() {
			vol.Annotations[osacManagementStateAnnotation] = ManagementStateUnmanaged
			Expect(k8sClient.Create(testCtx, vol)).To(Succeed())
			Expect(reconcileDisk()).To(Succeed())
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(vol), vol)).To(Succeed())
			Expect(vol.Finalizers).To(BeEmpty())
			expectNoDisk()
		})

		DescribeTable("rejects missing provisioning identity", func(change func()) {
			change()
			createFinalizedVolume()
			Expect(reconcileDisk()).To(HaveOccurred())
			expectNoDisk()
		}, Entry("missing fulfillment ID", func() { delete(vol.Labels, osacVolumeIDLabel) }),
			Entry("missing tenant", func() { delete(vol.Annotations, osacTenantKey) }),
			Entry("missing disk key", func() { vol.Spec.DiskKey = "" }))

		It("requires the requested tier in authoritative tenant status", func() {
			tenant.Status.StorageClasses = []osacv1alpha1.ResolvedStorageClass{{Name: "silver-class", Tier: "silver"}}
			Expect(k8sClient.Status().Update(testCtx, tenant)).To(Succeed())
			createFinalizedVolume()
			Expect(reconcileDisk()).To(Succeed())
			Expect(reconcileDisk()).To(MatchError(ContainSubstring("no unique StorageClass")))
			expectNoDisk()
		})

		It("rejects ambiguous tenant-labeled StorageClasses on the target", func() {
			tenant.Status.StorageClasses = nil
			Expect(k8sClient.Status().Update(testCtx, tenant)).To(Succeed())
			for range 2 {
				sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{
					GenerateName: "vm-gold-", Labels: map[string]string{osacTenantKey: tenant.Name, osacStorageTierLabel: "gold"},
				}, Provisioner: "kubernetes.io/no-provisioner"}
				Expect(k8sClient.Create(testCtx, sc)).To(Succeed())
				DeferCleanup(k8sClient.Delete, testCtx, sc)
			}
			createFinalizedVolume()
			Expect(reconcileDisk()).To(Succeed())
			Expect(reconcileDisk()).To(MatchError(ContainSubstring("no unique StorageClass")))
			expectNoDisk()
		})

		DescribeTable("leaves an image-backed disk absent when the catalog cannot resolve it", func(catalog privatev1.DiskImagesClient) {
			vol.Spec.DiskImage = &osacv1alpha1.DiskImageReference{ID: "image-a"}
			reconciler.DiskImagesClient = catalog
			createFinalizedVolume()
			Expect(reconcileDisk()).To(Succeed())
			Expect(reconcileDisk()).To(HaveOccurred())
			expectNoDisk()
		}, Entry("no catalog connection", nil),
			Entry("catalog lookup fails", diskImageCatalog{get: func(string) (*privatev1.DiskImagesGetResponse, error) { return nil, fmt.Errorf("catalog unavailable") }}),
			Entry("empty catalog response", diskImageCatalog{get: func(string) (*privatev1.DiskImagesGetResponse, error) { return &privatev1.DiskImagesGetResponse{}, nil }}))

	})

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
