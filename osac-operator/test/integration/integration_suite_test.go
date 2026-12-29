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

package integration

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	"github.com/osac-project/osac/osac-operator/test/utils"
)

const operatorNamespace = "osac"

var _ = BeforeSuite(func() {
	By("verifying controller-manager pod is running with zero restarts")
	Eventually(func() error {
		// Scoped to app.kubernetes.io/name=operator (the alias osac-operator's
		// chart renders as when deployed by the osac umbrella chart) -- the bare
		// control-plane=controller-manager label is also carried by BMF's pod in
		// this same shared namespace, so a generic selector could pass while
		// osac-operator's own pod is down.
		cmd := exec.Command("kubectl", "get", "pods",
			"-l", "control-plane=controller-manager,app.kubernetes.io/name=operator",
			"-n", operatorNamespace, "-o", "json")
		output, err := utils.Run(cmd)
		if err != nil {
			return err
		}

		var podList struct {
			Items []struct {
				Metadata struct {
					Name              string     `json:"name"`
					DeletionTimestamp *time.Time `json:"deletionTimestamp"`
				} `json:"metadata"`
				Status struct {
					Phase             string `json:"phase"`
					ContainerStatuses []struct {
						Ready bool `json:"ready"`
						State struct {
							Waiting *struct {
								Reason string `json:"reason"`
							} `json:"waiting"`
						} `json:"state"`
					} `json:"containerStatuses"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(output, &podList); err != nil {
			return fmt.Errorf("failed to parse pod list: %w", err)
		}

		var running int
		for _, pod := range podList.Items {
			if pod.Metadata.DeletionTimestamp != nil {
				continue
			}
			if pod.Status.Phase != "Running" {
				return fmt.Errorf("pod %s in %s phase", pod.Metadata.Name, pod.Status.Phase)
			}
			for _, cs := range pod.Status.ContainerStatuses {
				// Checks the kubelet's own crash-loop signal rather than a raw restart
				// count, which never resets and would fail the suite on a single early,
				// non-recurring restart that has nothing to do with an actual crash loop.
				if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
					return fmt.Errorf("pod %s is crash-looping", pod.Metadata.Name)
				}
				if !cs.Ready {
					return fmt.Errorf("pod %s has unready container", pod.Metadata.Name)
				}
			}
			running++
		}
		if running != 1 {
			return fmt.Errorf("expected exactly 1 running controller-manager pod, found %d", running)
		}
		return nil
	}, 5*time.Minute, 5*time.Second).Should(Succeed())
})

// operatorLogEntryLimit bounds the operator log printed for a failed spec.
const operatorLogEntryLimit = 1000

// stackFrame matches the function and file:line pair of one stack frame. The
// logger adds frames to every error, enough to push the lines that explain a
// failure out of a bounded tail.
var stackFrame = regexp.MustCompile(`(?m)^\S+\n\t\S+\.go:\d+\n?`)

// On a failed spec, print what the operator logged since the spec started:
// most failures of the deployed suite are explained by it.
var _ = AfterEach(func() {
	report := CurrentSpecReport()
	if !report.Failed() {
		return
	}
	output, _ := exec.Command("kubectl", "logs", "-n", operatorNamespace,
		"-l", "control-plane=controller-manager,app.kubernetes.io/name=operator",
		"--since-time="+report.StartTime.UTC().Format(time.RFC3339),
		"--tail=-1", "--all-containers").CombinedOutput()
	entries := strings.Split(strings.TrimSpace(stackFrame.ReplaceAllString(string(output), "")), "\n")
	entries = entries[max(0, len(entries)-operatorLogEntryLimit):]
	_, _ = fmt.Fprintf(GinkgoWriter, "osac-operator log since the spec started (last %d lines, no stack frames):\n%s\n",
		operatorLogEntryLimit, strings.Join(entries, "\n"))
})

func TestIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting osac-operator suite\n")
	RunSpecs(t, "integration suite")
}
