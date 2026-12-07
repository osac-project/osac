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
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	cdiv1beta1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/datavolume"
)

var _ = Describe("VM disk RBAC", func() {
	It("allows DataVolume management and read-only access to StorageClasses and PVCs", func() {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
		Expect(err).NotTo(HaveOccurred())
		role := &rbacv1.ClusterRole{}
		Expect(yaml.Unmarshal(data, role)).To(Succeed())
		Expect(k8sClient.Create(ctx, role)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, role)

		const username = "vm-disk-rbac-test"
		user, err := testEnv.AddUser(envtest.User{Name: username}, cfg)
		Expect(err).NotTo(HaveOccurred())
		scheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(scheme)).To(Succeed())
		Expect(cdiv1beta1.AddToScheme(scheme)).To(Succeed())
		operator, err := client.New(user.Config(), client.Options{Scheme: scheme})
		Expect(err).NotTo(HaveOccurred())
		binding := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "vm-disk-"},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
			Subjects:   []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: username}},
		}
		Expect(k8sClient.Create(ctx, binding)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, binding)

		// Wait for the authorizer to observe the binding before testing mutations.
		Eventually(func() error {
			return operator.List(ctx, &corev1.PersistentVolumeClaimList{}, client.InNamespace("default"))
		}, 10*time.Second).Should(Succeed())
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "vm-disk", Namespace: "default"}}
		Expect(apierrors.IsForbidden(operator.Create(ctx, pvc))).To(BeTrue())
		Expect(apierrors.IsForbidden(operator.Delete(ctx, pvc))).To(BeTrue())

		sc := &storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "vm-disk-"}, Provisioner: "kubernetes.io/no-provisioner",
		}
		Expect(apierrors.IsForbidden(operator.Create(ctx, sc))).To(BeTrue())
		Expect(k8sClient.Create(ctx, sc)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, sc)
		Expect(operator.Get(ctx, client.ObjectKeyFromObject(sc), &storagev1.StorageClass{})).To(Succeed())
		Expect(operator.List(ctx, &storagev1.StorageClassList{})).To(Succeed())
		Expect(apierrors.IsForbidden(operator.Delete(ctx, sc))).To(BeTrue())

		dv := datavolume.BuildDataVolume(&osacv1alpha1.Volume{Spec: osacv1alpha1.VolumeSpec{
			ComputeInstance: &osacv1alpha1.ComputeInstanceLocalReference{ID: "vm"},
			DiskKey:         "disk-1",
			SizeGiB:         1,
		}}, "default", nil)
		Expect(operator.Create(ctx, dv)).To(Succeed())
		DeferCleanup(func() error { return client.IgnoreNotFound(operator.Delete(ctx, dv)) })
		Expect(operator.Get(ctx, client.ObjectKeyFromObject(dv), dv)).To(Succeed())
		dv.SetLabels(map[string]string{"disk": "updated"})
		Expect(operator.Update(ctx, dv)).To(Succeed())
		patch := client.MergeFrom(dv.DeepCopy())
		dv.SetLabels(map[string]string{"disk": "patched"})
		Expect(operator.Patch(ctx, dv, patch)).To(Succeed())
		Expect(operator.Delete(ctx, dv)).To(Succeed())
	})
})
