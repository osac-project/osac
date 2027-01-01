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
	"path/filepath"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("ComputeInstance persistence fidelity", Label("computeinstance-persistence-fidelity"), func() {
	describeDSTPersistenceSemantics(func(_ SpecContext) client.Client { return k8sClient }, false)

	It("checks owned VM resources through the API reader despite stale cache observations", func(ctx SpecContext) {
		name := "dst-fidelity-cleanup"
		ci := &v1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: map[string]string{osacComputeInstanceIDLabel: name},
		}}
		metadata := metav1.ObjectMeta{
			Namespace: "default", Name: name,
			Labels: map[string]string{computeInstanceIDVMLabel: name},
		}
		actions := []client.Object{
			&kubevirtv1.VirtualMachine{ObjectMeta: *metadata.DeepCopy()},
			&kubevirtv1.VirtualMachineInstance{ObjectMeta: *metadata.DeepCopy()},
			&corev1.Pod{ObjectMeta: *metadata.DeepCopy(), Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "guest", Image: "unused"}},
			}},
			&corev1.Secret{ObjectMeta: *metadata.DeepCopy()},
		}
		cluster := &dstCluster{
			cached:        fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).Build(),
			authoritative: k8sClient,
		}
		r := &ComputeInstanceReconciler{mgr: dstManager{target: cluster}, targetCluster: mcmanager.LocalCluster}
		for _, obj := range actions {
			Expect(k8sClient.Create(ctx, obj)).To(Succeed())
			DeferCleanup(func(ctx SpecContext) {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj, client.GracePeriodSeconds(0)))).To(Succeed())
			})
			Expect(r.vmResourcesGone(ctx, ci, metadata.Namespace)).To(BeFalse())
			Expect(k8sClient.Delete(ctx, obj, client.GracePeriodSeconds(0))).To(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj))
			}).Should(BeTrue())
		}
		unaffiliated := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: metadata.Namespace, Name: "dst-fidelity-unaffiliated",
			Labels: map[string]string{computeInstanceIDVMLabel: "another-instance"},
		}}
		Expect(k8sClient.Create(ctx, unaffiliated)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) { Expect(k8sClient.Delete(ctx, unaffiliated)).To(Succeed()) })
		cluster.cached = fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(actions...).Build()
		Expect(r.vmResourcesGone(ctx, ci, metadata.Namespace)).To(BeTrue())
	})
	It("blocks cleanup for an owned DataVolume despite an empty target cache", func(ctx SpecContext) {
		// Keep CDI discovery and storage isolated from the shared suite,
		// which exercises cleanup with the CDI API absent.
		useExistingCluster := false
		env := &envtest.Environment{
			UseExistingCluster:    &useExistingCluster,
			BinaryAssetsDirectory: testEnv.BinaryAssetsDirectory,
			CRDDirectoryPaths: []string{
				filepath.Join("..", "..", "config", "crd", "fakes", "kubevirt.io_virtualmachines.yaml"),
				filepath.Join("..", "..", "config", "crd", "fakes", "kubevirt.io_virtualmachineinstances.yaml"),
			},
			ErrorIfCRDPathMissing: true,
			CRDs: []*apiextensionsv1.CustomResourceDefinition{{
				ObjectMeta: metav1.ObjectMeta{Name: "datavolumes." + dataVolumeListGVK.Group},
				Spec: apiextensionsv1.CustomResourceDefinitionSpec{
					Group: dataVolumeListGVK.Group,
					Scope: apiextensionsv1.NamespaceScoped,
					Names: apiextensionsv1.CustomResourceDefinitionNames{
						Plural: "datavolumes", Kind: "DataVolume", ListKind: dataVolumeListGVK.Kind,
					},
					Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
						Name: dataVolumeListGVK.Version, Served: true, Storage: true,
						Schema: &apiextensionsv1.CustomResourceValidation{
							OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Type: "object"},
						},
					}},
				},
			}},
		}
		// Start waits for the CRDs to appear in discovery. Stopping this
		// control plane also disposes of all resources created by the spec.
		config, err := env.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(env.Stop)
		reader, err := client.New(config, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		cache := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).Build()
		cluster := &dstCluster{cached: cache, authoritative: reader}
		r := &ComputeInstanceReconciler{mgr: dstManager{target: cluster}, targetCluster: mcmanager.LocalCluster}

		const namespace = "default"
		const otherNamespace = "dst-other-tenant"
		const owner = "dst-data-volume-owner"
		ci := &v1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{
			Name: "dst-data-volume-vm", Labels: map[string]string{osacComputeInstanceIDLabel: owner},
		}}
		Expect(reader.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: otherNamespace}})).To(Succeed())
		newDataVolume := func(namespace, name, instanceID string) *unstructured.Unstructured {
			dv := &unstructured.Unstructured{}
			dv.SetGroupVersionKind(dataVolumeListGVK.GroupVersion().WithKind("DataVolume"))
			dv.SetNamespace(namespace)
			dv.SetName(name)
			dv.SetLabels(map[string]string{computeInstanceIDVMLabel: instanceID})
			return dv
		}

		owned := newDataVolume(namespace, "owned", owner)
		Expect(reader.Create(ctx, newDataVolume(namespace, "unrelated", "another-instance"))).To(Succeed())
		Expect(reader.Create(ctx, newDataVolume(otherNamespace, owned.GetName(), owner))).To(Succeed())
		Expect(r.vmResourcesGone(ctx, ci, namespace)).To(BeTrue(), "unrelated or other-namespace DataVolumes blocked cleanup")

		Expect(reader.Create(ctx, owned)).To(Succeed())
		Expect(r.vmResourcesGone(ctx, ci, namespace)).To(BeFalse(), "the empty target cache hid an owned DataVolume")

		Expect(reader.Delete(ctx, owned)).To(Succeed())
		Expect(r.vmResourcesGone(ctx, ci, namespace)).To(BeTrue(), "cleanup remained blocked after the owned DataVolume was deleted")
	})

})

var _ = Describe("ComputeInstance modeled persistence", Label(computeInstanceDSTLabel), func() {
	describeDSTPersistenceSemantics(func(ctx SpecContext) client.Client {
		return newDSTSimulation(ctx, "persistence-model", 1, "test").persistence
	}, true)
})

func describeDSTPersistenceSemantics(newClient func(SpecContext) client.Client, simulated bool) {
	newInstance := func(name string, uid types.UID) *v1alpha1.ComputeInstance {
		ci := &v1alpha1.ComputeInstance{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default", Name: name, Annotations: map[string]string{"dst.test/owner": "original"},
			},
			Spec: newTestComputeInstanceSpec("test_template"),
		}
		if simulated {
			ci.UID = uid
		}
		return ci
	}
	cleanup := func(ctx context.Context, c client.Client, key client.ObjectKey) {
		current := &v1alpha1.ComputeInstance{}
		if err := c.Get(ctx, key, current); apierrors.IsNotFound(err) {
			return
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		if len(current.Finalizers) != 0 {
			current.Finalizers = nil
			Expect(c.Update(ctx, current)).To(Succeed())
		}
		Expect(client.IgnoreNotFound(c.Delete(ctx, current))).To(Succeed())
	}

	It("isolates status and metadata and rejects stale writes", func(ctx SpecContext) {
		c := newClient(ctx)
		ci := newInstance("dst-status-fidelity", "fidelity-original")
		Expect(c.Create(ctx, ci)).To(Succeed())
		DeferCleanup(cleanup, c, client.ObjectKeyFromObject(ci))

		stale := ci.DeepCopy()
		ci.Annotations["dst.test/owner"] = "ignored-status-write"
		ci.Status.Phase = v1alpha1.ComputeInstancePhaseRunning
		Expect(c.Status().Update(ctx, ci)).To(Succeed())
		Expect(ci.ResourceVersion).NotTo(Equal(stale.ResourceVersion))
		Expect(ci.Annotations["dst.test/owner"]).To(Equal("original"))

		stale.Status.Phase = v1alpha1.ComputeInstancePhaseFailed
		Expect(apierrors.IsConflict(c.Status().Update(ctx, stale))).To(BeTrue())
		Expect(apierrors.IsConflict(c.Update(ctx, stale))).To(BeTrue())

		ci.Annotations["dst.test/owner"] = "metadata-update"
		ci.Status.Phase = v1alpha1.ComputeInstancePhaseDeleting
		Expect(c.Update(ctx, ci)).To(Succeed())
		Expect(ci.Status.Phase).To(Equal(v1alpha1.ComputeInstancePhaseRunning))
		Expect(ci.Annotations["dst.test/owner"]).To(Equal("metadata-update"))
	})

	It("retains a terminating instance and rejects writes from its old incarnation", func(ctx SpecContext) {
		c := newClient(ctx)
		ci := newInstance("dst-delete-fidelity", "fidelity-original")
		ci.Finalizers = []string{osacComputeInstanceFinalizer}
		Expect(c.Create(ctx, ci)).To(Succeed())
		key := client.ObjectKeyFromObject(ci)
		DeferCleanup(cleanup, c, key)
		Expect(c.Delete(ctx, ci)).To(Succeed())

		terminating := &v1alpha1.ComputeInstance{}
		Expect(c.Get(ctx, key, terminating)).To(Succeed())
		Expect(terminating.DeletionTimestamp.IsZero()).To(BeFalse())
		Expect(terminating.Finalizers).To(ConsistOf(osacComputeInstanceFinalizer))
		Expect(terminating.UID).To(Equal(ci.UID))

		terminating.Status.Phase = v1alpha1.ComputeInstancePhaseDeleting
		Expect(c.Status().Update(ctx, terminating)).To(Succeed())
		stale := terminating.DeepCopy()
		terminating.Finalizers = nil
		Expect(c.Update(ctx, terminating)).To(Succeed())
		Eventually(func() bool { return apierrors.IsNotFound(c.Get(ctx, key, &v1alpha1.ComputeInstance{})) }).Should(BeTrue())

		replacement := newInstance(ci.Name, "fidelity-replacement")
		Expect(c.Create(ctx, replacement)).To(Succeed())
		Expect(replacement.UID).NotTo(Equal(stale.UID))
		// Exercise a model version collision explicitly. On the real API use
		// the genuine stale version from the previous object's lifetime.
		if simulated {
			stale.ResourceVersion = replacement.ResourceVersion
		}
		stale.Finalizers = nil
		stale.Annotations["dst.test/owner"] = "old-incarnation"
		stale.Status.Phase = v1alpha1.ComputeInstancePhaseFailed
		Expect(c.Update(ctx, stale)).NotTo(Succeed())
		Expect(c.Status().Update(ctx, stale)).NotTo(Succeed())

		current := &v1alpha1.ComputeInstance{}
		Expect(c.Get(ctx, key, current)).To(Succeed())
		Expect(current.UID).To(Equal(replacement.UID))
		Expect(current.Annotations["dst.test/owner"]).To(Equal("original"))
		Expect(current.Status.Phase).To(BeEmpty())
	})
}
