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
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/gomega" //nolint:revive,staticcheck

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/test/utils"
)

// Nothing in Kind runs a real Metal3 BareMetalOperator/Ironic, so these tests play
// that role directly: a fake BareMetalHost is created "available" up front, and its
// status.poweredOn is patched by hand at the point a real BMO would have finished an
// IPMI/Redfish power action. Everything else -- FindFreeHost/AssignHost/UnassignHost,
// finalizer handling, phase transitions -- is the real reconciler running against a
// real deployed manager, exercised the same way a user would (kubectl against CRs),
// not via in-process Reconcile() calls.

// kubectlTimeout bounds each kubectl invocation so a stalled command cannot
// hang the suite indefinitely.
const kubectlTimeout = 30 * time.Second

func runKubectl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), kubectlTimeout)
	defer cancel()
	return utils.Run(exec.CommandContext(ctx, "kubectl", args...))
}

func kubectlJSONPath(kind, name, ns, path string) (string, error) {
	return runKubectl("get", kind, name, "-n", ns, "-o", fmt.Sprintf("jsonpath=%s", path))
}

func patchBareMetalHostStatus(name, ns, statusJSON string) {
	_, err := runKubectl("patch", "baremetalhost", name,
		"-n", ns, "--type=merge", "--subresource=status", "-p", statusJSON)
	Expect(err).NotTo(HaveOccurred())
}

func createBareMetalHostYAML(name, ns, hostType, interfaceMACsJSON string) *strings.Reader {
	annotations := ""
	if interfaceMACsJSON != "" {
		annotations = fmt.Sprintf("  annotations:\n    osac.openshift.io/interface-macs: '%s'\n", interfaceMACsJSON)
	}
	yaml := fmt.Sprintf(`apiVersion: metal3.io/v1alpha1
kind: BareMetalHost
metadata:
  name: %s
  namespace: %s
  labels:
    osac.openshift.io/host-type: %s
    osac.openshift.io/managed-by: baremetal
%s
spec:
  online: false
`, name, ns, hostType, annotations)
	return strings.NewReader(yaml)
}

// createAvailableBareMetalHost creates a fake BareMetalHost already in the "available,
// operational" state -- the state a real Metal3 BareMetalOperator would reach only
// after successfully inspecting real hardware.
func createAvailableBareMetalHost(name, ns, hostType string) {
	createAvailableBareMetalHostWithInterfaceMACs(name, ns, hostType, "")
}

func createAvailableBareMetalHostWithInterfaceMACs(name, ns, hostType, interfaceMACsJSON string) {
	ctx, cancel := context.WithTimeout(context.Background(), kubectlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "apply", "-f", "-")
	cmd.Stdin = createBareMetalHostYAML(name, ns, hostType, interfaceMACsJSON)
	_, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred())

	patchBareMetalHostStatus(name, ns,
		`{"status":{"operationalStatus":"OK","poweredOn":false,"errorCount":0,`+
			`"errorMessage":"","provisioning":{"ID":"","state":"available"},`+
			`"hardware":{"nics":[{"name":"eth0","model":"virtio",`+
			`"mac":"52:54:00:12:34:56","ip":"192.168.111.20","speedGbps":10,"pxe":true}]}}}`)
}

func deleteBareMetalHost(name, ns string) {
	_, err := runKubectl("delete", "baremetalhost", name, "-n", ns, "--ignore-not-found", "--wait=false")
	Expect(err).NotTo(HaveOccurred())
}

func createBareMetalInstanceYAML(name, ns, hostType, runStrategy string) *strings.Reader {
	yaml := fmt.Sprintf(`apiVersion: osac.openshift.io/v1alpha1
kind: BareMetalInstance
metadata:
  name: %s
  namespace: %s
spec:
  selector:
    hostSelector:
      hostType: %s
  externalHostID: ""
  templateID: noop
  runStrategy: %s
`, name, ns, hostType, runStrategy)
	return strings.NewReader(yaml)
}
