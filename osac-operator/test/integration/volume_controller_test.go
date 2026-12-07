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

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	corev1 "k8s.io/api/core/v1"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	"github.com/osac-project/osac/osac-operator/test/utils"
)

const topoLVMLogicalVolumesCRD = "logicalvolumes.topolvm.io"
const kubectlCommandTimeout = 10 * time.Second

var _ = Describe("VM disk RBAC", Serial, Label("rbac"), func() {
	It("lets the deployed operator manage a DataVolume in a VM namespace", func() {
		targetContext := mgmtKubeContext()
		current, err := runKubectl("config", "current-context")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(current))).To(Equal(targetContext))
		pod := currentOperatorPod()
		identity := fmt.Sprintf("system:serviceaccount:%s:%s", pod.Namespace, pod.Spec.ServiceAccountName)

		const crd = "datavolumes.cdi.kubevirt.io"
		installed, err := runMgmtKubectl("get", "crd", crd, "--ignore-not-found", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		if strings.TrimSpace(string(installed)) == "" {
			out, err := runMgmtKubectl("create", "-f", "test/integration/testdata/datavolumes.yaml",
				"-o", "jsonpath={.metadata.uid}")
			Expect(err).NotTo(HaveOccurred())
			uid := lastNonEmptyLine(string(out))
			Expect(uid).NotTo(BeEmpty())
			DeferCleanup(deleteMgmtObjectByUID, "apiextensions.k8s.io/v1", "CustomResourceDefinition", "", crd, uid)
			_, err = kubectl("", "--context="+targetContext, "wait", "--for=condition=Established", "crd/"+crd, "--timeout=30s")
			Expect(err).NotTo(HaveOccurred())
		}

		namespace := "vm-disk-" + uniqueSuffix()
		_, err = runMgmtKubectl("create", "namespace", namespace)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := runMgmtKubectl("delete", "namespace", namespace, "--wait=false")
			Expect(err).NotTo(HaveOccurred())
		})

		const disk = `apiVersion: cdi.kubevirt.io/v1beta1
kind: DataVolume
metadata:
  name: disk
spec:
  source:
    blank: {}
  storage:
    accessModes: [ReadWriteOnce]
    resources:
      requests:
        storage: 1Gi
`
		_, err = runKubectlWithStdin("", disk, "--as", identity, "-n", namespace, "create", "-f", "-")
		Expect(err).NotTo(HaveOccurred())
		_, err = kubectl("", "--context="+targetContext, "--as", identity, "-n", namespace, "delete", crd, "disk")
		Expect(err).NotTo(HaveOccurred())

		for _, verb := range []string{"get", "list", "watch"} {
			_, err := runMgmtKubectl("auth", "can-i", verb, "storageclasses.storage.k8s.io",
				"--all-namespaces", "--as", identity, "--quiet")
			Expect(err).NotTo(HaveOccurred(), "%s storageclasses", verb)
		}
		for _, verb := range []string{"create", "update", "patch", "delete"} {
			out, err := runMgmtKubectl("auth", "can-i", verb, "storageclasses.storage.k8s.io",
				"--all-namespaces", "--as", identity)
			Expect(err).To(HaveOccurred(), "expected %s storageclasses to be denied", verb)
			Expect(lastNonEmptyLine(string(out))).To(Equal("no"))
		}
		for _, verb := range []string{"get", "list", "watch"} {
			_, err := runMgmtKubectl("auth", "can-i", verb, "persistentvolumeclaims",
				"-n", namespace, "--as", identity, "--quiet")
			Expect(err).NotTo(HaveOccurred(), "%s PVCs", verb)
		}
	})
})

var _ = Describe("Volume controller startup", func() {
	It("runs without the TopoLVM CRD when LVMS is not configured", func() {
		crdOutput, err := runKubectl(
			"get", "crd", topoLVMLogicalVolumesCRD, "--ignore-not-found", "-o", "name",
		)
		Expect(err).NotTo(HaveOccurred())
		if strings.TrimSpace(string(crdOutput)) != "" {
			Skip("TopoLVM CRD is installed; this case covers the LVMS-disabled configuration")
		}

		vendorControllers := operatorDeploymentEnv("OSAC_VENDOR_CONTROLLERS")
		if strings.Contains(vendorControllers, "lvms=") {
			Skip("LVMS is configured; this case covers the LVMS-disabled configuration")
		}
		Expect(operatorDeploymentEnv("OSAC_ENABLE_VOLUME_CONTROLLER")).To(Equal("true"))

		Eventually(func() error {
			output, err := runKubectl(
				"get", "pods",
				"-l", "control-plane=controller-manager,app.kubernetes.io/name=operator",
				"-n", operatorNamespace,
				"-o", "jsonpath={.items[0].status.containerStatuses[0].ready}",
			)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(output)) != "true" {
				return fmt.Errorf("operator container is not ready: %q", strings.TrimSpace(string(output)))
			}
			return nil
		}, 30*time.Second, time.Second).Should(Succeed())
	})
})

// Called with the two-Kind fixture's deployed operator and a resolved tenant tier.
func verifyRemoteVolumeProvisioning(remoteKubeconfig, tenant, tenantUID, class string) {
	name := "vm-disk-" + uniqueSuffix()
	diskName := "ci-" + name + "-data-1"
	out, err := runKubectlWithKubeconfig(remoteKubeconfig, "get", "namespace", tenant, "-o", "json")
	Expect(err).NotTo(HaveOccurred())
	var namespace corev1.Namespace
	Expect(json.Unmarshal(out, &namespace)).To(Succeed())
	Expect(namespace.Labels).To(HaveKeyWithValue(osacTenantUIDLabel, tenantUID))

	uid, err := createMgmtFixtureFromYAML(fmt.Sprintf(`apiVersion: osac.openshift.io/v1alpha1
kind: Volume
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    osac.openshift.io/volume-uuid: %[1]s
  annotations:
    osac.openshift.io/tenant: %[3]s
spec:
  storageTier: gold
  sizeGiB: 1
  accessMode: ReadWriteOnce
  computeInstance: {id: %[1]s}
  diskKey: data-1
`, name, operatorNamespace, tenant))
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() {
		Expect(removeMgmtResourceFinalizers("volumes.osac.openshift.io", name, uid)).To(Succeed())
		Expect(deleteMgmtObjectByUID("osac.openshift.io/v1alpha1", "Volume", operatorNamespace, name, uid)).To(Succeed())
	})

	Eventually(func(g Gomega) {
		out, err := runKubectlWithKubeconfig(
			remoteKubeconfig, "get", "datavolumes.cdi.kubevirt.io", diskName, "-n", tenant, "-o", "json",
		)
		g.Expect(err).NotTo(HaveOccurred())
		var disk cdiv1.DataVolume
		g.Expect(json.Unmarshal(out, &disk)).To(Succeed())
		g.Expect(disk.Annotations).To(HaveKeyWithValue("osac.openshift.io/storage-volume-id", name))
		g.Expect(disk.Spec.Source.Blank).NotTo(BeNil())
		g.Expect(disk.Spec.Storage.StorageClassName).To(HaveValue(Equal(class)))
	}, time.Minute, time.Second).Should(Succeed())
}

func operatorDeploymentEnv(name string) string {
	path := fmt.Sprintf(`{.items[0].spec.template.spec.containers[0].env[?(@.name=="%s")].value}`, name)
	output, err := runKubectl(
		"get", "deployments",
		"-l", "app.kubernetes.io/name=operator",
		"-n", operatorNamespace,
		"-o", "jsonpath="+path,
	)
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(string(output))
}

func runKubectl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), kubectlCommandTimeout)
	defer cancel()
	return utils.Run(exec.CommandContext(ctx, "kubectl", args...))
}
