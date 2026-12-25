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
	"encoding/json"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Manager resolution by the deployed operator from the chart-rendered
// registration ConfigMaps (contract §4.2). The installer's provisioning-enabled
// operator phase deploys global.networking.fabricManager=netris and
// k8sManager=cudn_evpn and runs these specs with the networkmanagers label.

const (
	// netrisRegistration is the ConfigMap the osac chart renders for the
	// Netris Fabric Manager (global.networking.fabricManager=netris).
	netrisRegistration = "osac-network-fabric-manager-netris"
	// cudnEVPNRegistration is the ConfigMap the osac chart renders for the
	// cudn_evpn Kubernetes Manager (global.networking.k8sManager=cudn_evpn).
	cudnEVPNRegistration = "osac-network-k8s-manager-cudn-evpn"
	// managerChangedPrefix starts the startup refusal of an operator whose
	// fabricManager differs from the one existing resources recorded.
	managerChangedPrefix = "global.networking.fabricManager cannot change while networking resources exist: "
	// refusalTimeout bounds how long the one-shot operator pod may take to
	// start and exit.
	refusalTimeout = 3 * time.Minute
)

// skipUnlessManagersResolved skips on an operator deployed with provider
// networking disabled: it reads no registration then.
func skipUnlessManagersResolved() {
	if operatorDeploymentEnv("OSAC_PROVISIONING_ENABLED") == "false" {
		Skip("provider networking is disabled: the operator does not resolve manager registrations")
	}
}

var _ = Describe("Network manager registrations on the deployed operator",
	Label("networking", "networkmanagers"), func() {
		BeforeEach(skipUnlessManagersResolved)

		It("resolves the chart-rendered netris and cudn_evpn registrations for a VirtualNetwork", func() {
			name := "vn-mgr-" + uniqueSuffix()
			mustCreate(withAPIID(newObject("VirtualNetwork", name,
				map[string]any{"ipv4Cidr": "10.231.0.0/16"}), name))
			// No AAP serves this phase, so the create task never finishes:
			// clear the finalizer at the end.
			DeferCleanup(func() { forceDelete("VirtualNetwork", name) })
			expectRecordedManagers(name)
		})

		It("refuses to start with another fabricManager while a VirtualNetwork records netris", func() {
			name := "vn-mgr-pin-" + uniqueSuffix()
			mustCreate(withAPIID(newObject("VirtualNetwork", name,
				map[string]any{"ipv4Cidr": "10.232.0.0/16"}), name))
			DeferCleanup(func() { forceDelete("VirtualNetwork", name) })
			expectRecordedManagers(name)

			// A second refusal proves the first one changed nothing it reads.
			for attempt := 1; attempt <= 2; attempt++ {
				expectOperatorCopyRefuses(attempt, "refusal-other-"+uniqueSuffix())
			}
			expectRecordedManagers(name)
		})

		It("rejects data changes to the chart-rendered registrations because they are immutable", func() {
			for _, configMap := range []string{netrisRegistration, cudnEVPNRegistration} {
				By(fmt.Sprintf("changing the ansible_role of %s", configMap))
				output, err := kubectl("", "patch", "configmap", configMap, "-n", operatorNamespace,
					"--type=merge", "-p", `{"data":{"ansible_role":"acme.other.role"}}`)
				Expect(err).To(HaveOccurred(), "an immutable registration must not change: %s", output)
				Expect(strings.ToLower(output)).To(ContainSubstring("immutable"))
				after, err := kubectl("", "get", "configmap", configMap, "-n", operatorNamespace,
					"-o", "jsonpath={.data.ansible_role}")
				Expect(err).NotTo(HaveOccurred(), after)
				Expect(after).NotTo(Equal("acme.other.role"))
			}
		})
	})

// expectRecordedManagers waits until the deployed operator records the
// chart-rendered netris and cudn_evpn managers on a VirtualNetwork.
func expectRecordedManagers(name string) {
	By(fmt.Sprintf("waiting for the operator to record the resolved managers on %s", name))
	Eventually(func(g Gomega) {
		vn, err := getObject("VirtualNetwork", name)
		g.Expect(err).NotTo(HaveOccurred())
		for _, condition := range []string{"Ready", "Progressing"} {
			c := findNetworkingCondition(vn, condition)
			message, _ := c["message"].(string)
			g.Expect(message).NotTo(HavePrefix("waiting for network managers"),
				"%s condition: %v", condition, c)
		}
		managers, _, _ := unstructured.NestedMap(vn.Object, "status", "networkManagers")
		g.Expect(managers).To(HaveKeyWithValue("fabric",
			map[string]any{"name": "netris", "ansibleRole": "osac.templates.netris"}),
			"status.networkManagers: %v", managers)
		g.Expect(managers).To(HaveKeyWithValue("kubernetes",
			map[string]any{"name": "cudn_evpn", "ansibleRole": "osac.templates.cudn_evpn"}),
			"status.networkManagers: %v", managers)
		networkType, _, _ := unstructured.NestedString(vn.Object, "status", "networkType")
		g.Expect(networkType).To(Equal("evpn"))
	}, readyTimeout, time.Second).Should(Succeed(), func() string {
		logObject("VirtualNetwork", name)
		return fmt.Sprintf("VirtualNetwork %s did not record the chart-rendered managers", name)
	})
}

// operatorPodSpec returns the pod spec of the deployed operator Deployment.
// The console proxy Deployment also carries app.kubernetes.io/name=operator,
// so the selector needs the control-plane label too.
func operatorPodSpec() map[string]any {
	output, err := kubectl("", "get", "deployments",
		"-l", "control-plane=controller-manager,app.kubernetes.io/name=operator",
		"-n", operatorNamespace, "-o", "json")
	Expect(err).NotTo(HaveOccurred(), output)
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec map[string]any `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	Expect(json.Unmarshal([]byte(output), &deployments)).To(Succeed())
	Expect(deployments.Items).To(HaveLen(1), "expected one operator Deployment")
	return deployments.Items[0].Spec.Template.Spec
}

// refusalPodSpec turns the operator pod spec into a run-to-completion spec
// with only the manager container, its probes removed and
// OSAC_NETWORKING_FABRIC_MANAGER set to fabricManager.
func refusalPodSpec(spec map[string]any, fabricManager string) map[string]any {
	var manager map[string]any
	containers, _ := spec["containers"].([]any)
	for _, c := range containers {
		if ctr, ok := c.(map[string]any); ok && ctr["name"] == "manager" {
			manager = ctr
		}
	}
	Expect(manager).NotTo(BeNil(), "the operator Deployment has no manager container")
	env, _ := manager["env"].([]any)
	replaced := false
	for _, e := range env {
		if v, ok := e.(map[string]any); ok && v["name"] == "OSAC_NETWORKING_FABRIC_MANAGER" {
			v["value"] = fabricManager
			replaced = true
		}
	}
	Expect(replaced).To(BeTrue(), "the manager container does not set OSAC_NETWORKING_FABRIC_MANAGER")
	for _, probe := range []string{"livenessProbe", "readinessProbe", "startupProbe"} {
		delete(manager, probe)
	}
	spec["containers"] = []any{manager}
	spec["restartPolicy"] = "Never"
	delete(spec, "terminationGracePeriodSeconds")
	return spec
}

// expectOperatorCopyRefuses runs a one-shot copy of the deployed operator's
// manager container with another fabricManager and expects it to exit
// non-zero with the recorded-managers refusal. The pod carries none of the
// Deployment's labels, so no Service or suite selector picks it up, and it
// has no probes, so nothing restarts it.
func expectOperatorCopyRefuses(attempt int, fabricManager string) {
	podName := fmt.Sprintf("it-manager-refusal-%d-%s", attempt, uniqueSuffix())
	pod := map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":      podName,
			"namespace": operatorNamespace,
			"labels":    map[string]any{"app.kubernetes.io/name": "it-manager-refusal"},
		},
		"spec": refusalPodSpec(operatorPodSpec(), fabricManager),
	}
	By(fmt.Sprintf("attempt %d: starting one-shot operator pod %s with fabricManager %s",
		attempt, podName, fabricManager))
	output, err := kubectl(mustJSON(pod), "apply", "-f", "-")
	Expect(err).NotTo(HaveOccurred(), output)
	DeferCleanup(func() {
		_, _ = kubectl("", "delete", "pod", podName, "-n", operatorNamespace,
			"--ignore-not-found", "--wait=false")
	})

	var phase string
	Eventually(func(g Gomega) {
		out, err := kubectl("", "get", "pod", podName, "-n", operatorNamespace,
			"-o", "jsonpath={.status.phase}")
		g.Expect(err).NotTo(HaveOccurred(), out)
		phase = strings.TrimSpace(out)
		g.Expect(phase).To(BeElementOf("Succeeded", "Failed"))
	}, refusalTimeout, 3*time.Second).Should(Succeed(), "pod %s did not exit", podName)

	code, err := kubectl("", "get", "pod", podName, "-n", operatorNamespace, "-o",
		"jsonpath={.status.containerStatuses[0].state.terminated.exitCode}")
	Expect(err).NotTo(HaveOccurred(), code)
	logs, err := kubectl("", "logs", podName, "-n", operatorNamespace)
	Expect(err).NotTo(HaveOccurred(), logs)
	Expect(phase).To(Equal("Failed"), "the operator copy must exit non-zero")
	Expect(strings.TrimSpace(code)).NotTo(BeElementOf("", "0"), "exit code of the operator copy")
	Expect(logs).To(ContainSubstring(managerChangedPrefix))
	Expect(logs).To(MatchRegexp(`(VirtualNetwork|ExternalIPPool) \S+ records netris`))
}
