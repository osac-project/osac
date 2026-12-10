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
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/test/utils"
)

const secureBootRequiredPolicy = "Required"

type secureBootInstance struct {
	Spec struct {
		ExternalHostID string `json:"externalHostID"`
		SecureBoot     string `json:"secureBoot"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Reason string `json:"reason"`
			Type   string `json:"type"`
		} `json:"conditions"`
		Phase               string            `json:"phase"`
		ProvisioningJobs    []json.RawMessage `json:"provisioningJobs"`
		SecureBootRequested *bool             `json:"secureBootRequested"`
	} `json:"status"`
}

var _ = Describe("BareMetalInstance Secure Boot", func() {
	It("round trips policy and optional decision values through the installed CRD", func() {
		policies := []string{"Disabled", "Preferred", secureBootRequiredPolicy}
		for _, policy := range policies {
			name := secureBootResourceName("policy")
			createSecureBootBareMetalInstance(name, namespace, name, &policy)
			DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

			instance := getSecureBootBareMetalInstance(name)
			Expect(instance.Spec.SecureBoot).To(Equal(policy))
		}

		name := secureBootResourceName("legacy")
		createSecureBootBareMetalInstance(name, namespace, name, nil)
		DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

		instance := getSecureBootBareMetalInstance(name)
		Expect(instance.Spec.SecureBoot).To(BeEmpty())
		Expect(instance.Status.SecureBootRequested).To(BeNil())

		patchSecureBootStatus(name, true)
		Expect(getSecureBootBareMetalInstance(name).Status.SecureBootRequested).To(HaveValue(BeTrue()))
		patchSecureBootStatus(name, false)
		Expect(getSecureBootBareMetalInstance(name).Status.SecureBootRequested).To(HaveValue(BeFalse()))
	})

	It("rejects an unknown policy value at the installed CRD", func() {
		name := secureBootResourceName("invalid")
		policy := "Enabled"
		cmd := exec.Command("kubectl", "create", "-f", "-")
		cmd.Stdin = createSecureBootBareMetalInstanceYAML(name, namespace, name, &policy)
		output, err := utils.Run(cmd)
		Expect(err).To(HaveOccurred())
		Expect(output).To(ContainSubstring("secureBoot"))
	})

	It("rejects changing an immutable policy after creation", func() {
		name := secureBootResourceName("immutable")
		policy := secureBootRequiredPolicy
		createSecureBootBareMetalInstance(name, namespace, name, &policy)
		DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

		output, err := runKubectl(
			"patch", "baremetalinstance", name, "-n", namespace,
			"--type=merge", "-p", `{"spec":{"secureBoot":"Disabled"}}`,
		)
		Expect(err).To(HaveOccurred())
		Expect(output).To(ContainSubstring("secureBoot is immutable"))
	})

	DescribeTable("persists the RequestOnly provider decision before allocation",
		func(policy string, expected bool) {
			name := secureBootResourceName("decision")
			createSecureBootBareMetalInstance(name, namespace, name, &policy)
			DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

			Eventually(func() (*bool, error) {
				instance, err := getSecureBootBareMetalInstanceWithError(name)
				if err != nil {
					return nil, err
				}
				if instance.Status.SecureBootRequested == nil {
					return nil, fmt.Errorf("Secure Boot decision has not been persisted")
				}
				Expect(instance.Spec.ExternalHostID).To(BeEmpty())
				return instance.Status.SecureBootRequested, nil
			}, 2*time.Minute, time.Second).Should(HaveValue(Equal(expected)))

			Consistently(func() (*secureBootInstance, error) {
				return getSecureBootBareMetalInstanceWithError(name)
			}, 15*time.Second, time.Second).Should(SatisfyAll(
				HaveField("Status.SecureBootRequested", HaveValue(Equal(expected))),
				HaveField("Spec.ExternalHostID", BeEmpty()),
			))
		},
		Entry("Disabled", "Disabled", false),
		Entry("Preferred", "Preferred", true),
	)

	It("rejects Required before allocation when the deployed provider is RequestOnly", func() {
		name := secureBootResourceName("required")
		policy := secureBootRequiredPolicy
		createSecureBootBareMetalInstance(name, namespace, name, &policy)
		DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

		Eventually(func() (string, error) {
			instance, err := getSecureBootBareMetalInstanceWithError(name)
			if err != nil {
				return "", err
			}
			for _, condition := range instance.Status.Conditions {
				if condition.Type == "Allocated" {
					return condition.Reason, nil
				}
			}
			return "", fmt.Errorf("Allocated condition has not been written")
		}, 2*time.Minute, time.Second).Should(Equal("SecureBootEnforcementUnsupported"))

		Consistently(func() (*secureBootInstance, error) {
			return getSecureBootBareMetalInstanceWithError(name)
		}, 15*time.Second, time.Second).Should(SatisfyAll(
			HaveField("Status.Phase", Equal("Failed")),
			HaveField("Status.SecureBootRequested", BeNil()),
			HaveField("Spec.ExternalHostID", BeEmpty()),
			HaveField("Status.ProvisioningJobs", BeEmpty()),
		))
	})

	It("preserves legacy absence without writing a Secure Boot decision", func() {
		name := secureBootResourceName("legacy-reconcile")
		createSecureBootBareMetalInstance(name, namespace, name, nil)
		DeferCleanup(func() { cleanupBMFDelete("BareMetalInstance", name) })

		Eventually(func() (string, error) {
			instance, err := getSecureBootBareMetalInstanceWithError(name)
			if err != nil {
				return "", err
			}
			for _, condition := range instance.Status.Conditions {
				if condition.Type == "Allocated" {
					return condition.Reason, nil
				}
			}
			return "", fmt.Errorf("Allocated condition has not been written")
		}, 2*time.Minute, time.Second).ShouldNot(BeEmpty())

		Consistently(func() (*secureBootInstance, error) {
			return getSecureBootBareMetalInstanceWithError(name)
		}, 15*time.Second, time.Second).Should(SatisfyAll(
			HaveField("Spec.SecureBoot", BeEmpty()),
			HaveField("Status.SecureBootRequested", BeNil()),
			HaveField("Spec.ExternalHostID", BeEmpty()),
			HaveField("Status.ProvisioningJobs", BeEmpty()),
		))
	})
})

func secureBootResourceName(suffix string) string {
	return fmt.Sprintf("secure-boot-%s-%d", suffix, time.Now().UnixNano())
}

func createSecureBootBareMetalInstance(name, ns, hostType string, policy *string) {
	cmd := exec.Command("kubectl", "create", "-f", "-")
	cmd.Stdin = createSecureBootBareMetalInstanceYAML(name, ns, hostType, policy)
	output, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), output)
}

func createSecureBootBareMetalInstanceYAML(name, ns, hostType string, policy *string) *strings.Reader {
	secureBoot := ""
	if policy != nil {
		secureBoot = fmt.Sprintf("  secureBoot: %s\n", *policy)
	}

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
  runStrategy: Halted
%s`, name, ns, hostType, secureBoot)
	return strings.NewReader(yaml)
}

func patchSecureBootStatus(name string, requested bool) {
	payload := fmt.Sprintf(`{"status":{"secureBootRequested":%t}}`, requested)
	output, err := runKubectl(
		"patch", "baremetalinstance", name, "-n", namespace,
		"--type=merge", "--subresource=status", "-p", payload,
	)
	Expect(err).NotTo(HaveOccurred(), output)
}

func getSecureBootBareMetalInstance(name string) *secureBootInstance {
	instance, err := getSecureBootBareMetalInstanceWithError(name)
	Expect(err).NotTo(HaveOccurred())
	return instance
}

func getSecureBootBareMetalInstanceWithError(name string) (*secureBootInstance, error) {
	output, err := runKubectl("get", "baremetalinstance", name, "-n", namespace, "-o", "json")
	if err != nil {
		return nil, err
	}

	instance := &secureBootInstance{}
	if err := json.Unmarshal([]byte(output), instance); err != nil {
		return nil, err
	}
	return instance, nil
}
