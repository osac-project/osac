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
	"fmt"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The installer's DNS publisher Service admission policy (osac chart,
// templates/networking/dns-service-admission-policy.yaml) on a real API
// server. Unlike the networking CR policy above, this one is installed by
// the umbrella chart itself; these specs only read it and never apply or
// delete it. The reserved-label contract is exercised in two temporary
// namespaces outside the release namespace through every identity the
// policy distinguishes: a test writer with Service RBAC, the deployed
// operator, a same-named service account in another namespace, the suite
// admin and the garbage collector. OSAC_IT_DNS_ADMISSION=1 selects the
// specs on a cluster deployed with the current umbrella chart; without the
// switch they skip so bare operator installations still run the rest of
// the suite. The specs run serially.

const (
	dnsAdmissionEnv       = "OSAC_IT_DNS_ADMISSION"
	dnsPublisherLabel     = "osac.openshift.io/dns-publisher"
	dnsHostnameAnnotation = "external-dns.alpha.kubernetes.io/hostname"
	dnsTargetAnnotation   = "external-dns.alpha.kubernetes.io/target"
	dnsAdmissionMessage   = "OSAC protects DNS publisher Services"
	gcIdentity            = "system:serviceaccount:kube-system:generic-garbage-collector"
	dnsPolicyName         = operatorNamespace + "-osac-dns-services"
)

// dnsService builds a valid headless, selectorless Service in ns carrying
// synthetic hostname and target annotations.
func dnsService(ns, name string, labels map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      name,
			"namespace": ns,
			"annotations": map[string]any{
				dnsHostnameAnnotation: name + ".dns-it.example.com.",
				dnsTargetAnnotation:   "192.0.2.10",
			},
		},
		"spec": map[string]any{
			"clusterIP": "None",
			"ports": []any{
				map[string]any{"port": int64(53), "protocol": "TCP"},
			},
		},
	}}
	if labels != nil {
		obj.SetLabels(labels)
	}
	return obj
}

// dnsGetService reads a Service in ns through the deadline-bounded kubectl
// helper.
func dnsGetService(ns, name string) (*unstructured.Unstructured, error) {
	output, err := kubectl("", "get", "service", name, "-n", ns, "-o", "json")
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON([]byte(output)); err != nil {
		return nil, err
	}
	return obj, nil
}

// dnsServiceAbsent reports whether a Service in ns no longer exists, without
// treating NotFound as an error.
func dnsServiceAbsent(ns, name string) (bool, error) {
	output, err := kubectl("", "get", "service", name, "-n", ns,
		"--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return len(strings.TrimSpace(output)) == 0, nil
}

// dnsGetExternalIP reads an ExternalIP CR in ns through the deadline-bounded
// kubectl helper.
func dnsGetExternalIP(ns, name string) (*unstructured.Unstructured, error) {
	output, err := kubectl("", "get", resourceOf("ExternalIP"), name, "-n", ns, "-o", "json")
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON([]byte(output)); err != nil {
		return nil, err
	}
	return obj, nil
}

// dnsStatusConditionType returns the type of the first status condition of
// a Service, or "" when it has none.
func dnsStatusConditionType(obj *unstructured.Unstructured) string {
	conditions, _, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || len(conditions) == 0 {
		return ""
	}
	condition, ok := conditions[0].(map[string]any)
	if !ok {
		return ""
	}
	conditionType, _ := condition["type"].(string)
	return conditionType
}

// dnsExternalIPAbsent reports whether an ExternalIP CR in ns is gone.
func dnsExternalIPAbsent(ns, name string) (bool, error) {
	output, err := kubectl("", "get", resourceOf("ExternalIP"), name, "-n", ns,
		"--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return len(strings.TrimSpace(output)) == 0, nil
}

// expectDNSDenied requires a denial that names the DNS policy and its
// stable message, distinguishing the policy from RBAC and schema errors.
func expectDNSDenied(output string, err error, what string) {
	Expect(err).To(HaveOccurred(), "the DNS admission policy must deny %s", what)
	Expect(output).To(ContainSubstring(dnsPolicyName),
		"%s must be attributed to %s, not denied by RBAC or schema validation", what, dnsPolicyName)
	Expect(output).To(ContainSubstring(dnsAdmissionMessage),
		"%s must carry the DNS policy message", what)
}

// dnsPatch applies a patch to a Service in ns as identity (empty for the
// suite's own credentials).
func dnsPatch(identity, ns, name, patchType, patch string, extra ...string) (string, error) {
	args := append([]string{"patch", "service", name, "-n", ns, "--type=" + patchType, "-p", patch}, extra...)
	if identity != "" {
		args = append(args, "--as="+identity)
	}
	return kubectl("", args...)
}

// dnsDelete deletes a Service in ns as identity.
func dnsDelete(identity, ns, name string, extra ...string) (string, error) {
	args := append([]string{"delete", "service", name, "-n", ns}, extra...)
	if identity != "" {
		args = append(args, "--as="+identity)
	}
	return kubectl("", args...)
}

// dnsReplace replaces a Service in ns as identity with a full PUT.
func dnsReplace(identity string, obj *unstructured.Unstructured) (string, error) {
	args := []string{"replace", "-f", "-"}
	if identity != "" {
		args = append(args, "--as="+identity)
	}
	return kubectl(toJSON(obj), args...)
}

// dnsRBAC builds a Role and RoleBinding that bind the fixture Service
// verbs to the given service accounts in ns. The status subresource is
// included because the Service status strategy persists label changes.
func dnsRBAC(binding, ns string, subjects ...[2]string) string {
	role := `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: dns-it-services
  namespace: %[1]s
rules:
- apiGroups: [""]
  resources: ["services"]
  verbs: ["get", "create", "update", "patch", "delete"]
- apiGroups: [""]
  resources: ["services/status"]
  verbs: ["get", "update", "patch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: %[2]s
  namespace: %[1]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: dns-it-services
subjects:
`
	bindingYAML := role
	for _, subject := range subjects {
		bindingYAML += fmt.Sprintf("- kind: ServiceAccount\n  name: %s\n  namespace: %s\n", subject[0], subject[1])
	}
	return fmt.Sprintf(bindingYAML, ns, binding)
}

// grantDNSFixtureWrites binds only fixture Service verbs in ns to the test
// writer and the deployed operator, and registers cleanup of the RBAC.
// It never widens production permissions: everything lives in the
// disposable test namespace.
func grantDNSFixtureWrites(ns, writer, operator string) {
	writerNS := strings.Split(writer, ":")[2]
	writerSA := strings.Split(writer, ":")[3]
	operatorSA := strings.Split(operator, ":")[3]
	rbac := dnsRBAC("dns-it-services", ns,
		[2]string{writerSA, writerNS},
		[2]string{operatorSA, operatorNamespace},
	)
	output, err := kubectl(rbac, "apply", "-f", "-")
	Expect(err).NotTo(HaveOccurred(), output)
	DeferCleanup(func(manifest string) error {
		_, err := kubectl(manifest, "delete", "-f", "-", "--ignore-not-found")
		return err
	}, rbac)
}

var _ = Describe("Installer DNS publisher Service admission policy", Ordered, Serial,
	Label("networking", "admission", "dns-service-admission"), func() {
		var (
			sfx, operator, writer, shadow string
			nss                           []string
		)

		BeforeAll(func() {
			if os.Getenv(dnsAdmissionEnv) != "1" {
				Skip(dnsAdmissionEnv + " is not set; deploy the current umbrella chart on " +
					"dedicated Kind and set it to run the DNS admission specs")
			}
			sfx = uniqueSuffix()
			operator = operatorIdentity()
			_, _ = fmt.Fprintf(GinkgoWriter, "operator identity: %s\n", operator)

			By("reading the chart-installed policy and binding " + dnsPolicyName)
			output, err := kubectl("", "get", "validatingadmissionpolicy", dnsPolicyName, "-o", "json")
			Expect(err).NotTo(HaveOccurred(),
				"the installed DNS admission policy %s must exist; deploy the current umbrella chart first", dnsPolicyName)
			policy := &unstructured.Unstructured{}
			Expect(policy.UnmarshalJSON([]byte(output))).To(Succeed())

			output, err = kubectl("", "get", "validatingadmissionpolicybinding", dnsPolicyName, "-o", "json")
			Expect(err).NotTo(HaveOccurred(),
				"the installed DNS admission binding %s must exist; deploy the current umbrella chart first", dnsPolicyName)
			binding := &unstructured.Unstructured{}
			Expect(binding.UnmarshalJSON([]byte(output))).To(Succeed())
			boundPolicy, _, _ := unstructured.NestedString(binding.Object, "spec", "policyName")
			Expect(boundPolicy).To(Equal(dnsPolicyName))
			actions, _, _ := unstructured.NestedStringSlice(binding.Object, "spec", "validationActions")
			Expect(actions).To(Equal([]string{"Deny"}))
			if matchResources, found, _ := unstructured.NestedMap(binding.Object, "spec", "matchResources"); found {
				Expect(matchResources).NotTo(HaveKey("namespaceSelector"),
					"the DNS admission binding must cover every watched namespace")
				Expect(matchResources).NotTo(HaveKey("objectSelector"),
					"the DNS admission binding must not select objects")
			}

			By("waiting until the policy status catches up and checking expression warnings")
			Eventually(func(g Gomega) {
				output, err := kubectl("", "get", "validatingadmissionpolicy", dnsPolicyName, "-o", "json")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(policy.UnmarshalJSON([]byte(output))).To(Succeed())
				generation, _, _ := unstructured.NestedInt64(policy.Object, "metadata", "generation")
				observed, found, _ := unstructured.NestedInt64(policy.Object, "status", "observedGeneration")
				g.Expect(found).To(BeTrue(), "the policy status must report observedGeneration")
				g.Expect(observed).To(Equal(generation), "the policy status must catch up with its generation")
			}, time.Minute, time.Second).Should(Succeed())
			if warnings, found, err := unstructured.NestedSlice(policy.Object,
				"status", "typeChecking", "expressionWarnings"); err != nil {
				Fail("failed to decode status.typeChecking.expressionWarnings: " + err.Error())
			} else if found {
				Expect(warnings).To(BeEmpty(), "the DNS admission policy must type-check without warnings")
			} else {
				fmt.Fprintf(GinkgoWriter, "status.typeChecking not reported by this API server\n")
			}

			By("creating two temporary namespaces outside the release namespace")
			nss = []string{
				fmt.Sprintf("dns-it-%s-a", sfx),
				fmt.Sprintf("dns-it-%s-b", sfx),
			}
			for _, ns := range nss {
				output, err := kubectl("", "create", "namespace", ns)
				Expect(err).NotTo(HaveOccurred(), output)
				DeferCleanup(func(namespace string) error {
					// Never the release namespace: the per-object and RBAC
					// cleanups above have removed every selected Service, so
					// the namespace controller only deletes ordinary content.
					_, err := kubectl("", "delete", "namespace", namespace, "--ignore-not-found", "--wait=false")
					return err
				}, ns)
			}

			By("creating the test writer and same-named shadow service accounts")
			writerSA := "dns-it-writer-" + sfx
			output, err = kubectl("", "create", "serviceaccount", writerSA, "-n", nss[0])
			Expect(err).NotTo(HaveOccurred(), output)
			writer = fmt.Sprintf("system:serviceaccount:%s:%s", nss[0], writerSA)
			operatorSA := strings.Split(operator, ":")[3]
			output, err = kubectl("", "create", "serviceaccount", operatorSA, "-n", nss[1])
			Expect(err).NotTo(HaveOccurred(), output)
			shadow = fmt.Sprintf("system:serviceaccount:%s:%s", nss[1], operatorSA)

			By("binding fixture Service verbs in both namespaces")
			for _, ns := range nss {
				grantDNSFixtureWrites(ns, writer, operator)
				gcRBAC := dnsRBAC("dns-it-gc", ns, [2]string{"generic-garbage-collector", "kube-system"})
				output, err := kubectl(gcRBAC, "apply", "-f", "-")
				Expect(err).NotTo(HaveOccurred(), output)
				DeferCleanup(func(manifest string) error {
					_, err := kubectl(manifest, "delete", "-f", "-", "--ignore-not-found")
					return err
				}, gcRBAC)
			}
			shadowRBAC := dnsRBAC("dns-it-shadow", nss[1], [2]string{operatorSA, nss[1]})
			output, err = kubectl(shadowRBAC, "apply", "-f", "-")
			Expect(err).NotTo(HaveOccurred(), output)
			DeferCleanup(func(manifest string) error {
				_, err := kubectl(manifest, "delete", "-f", "-", "--ignore-not-found")
				return err
			}, shadowRBAC)

			By("waiting until the authorizer observes every fixture grant before any write")
			// A successful apply does not mean the RBAC authorizer has
			// observed the binding: it reads through informer-backed
			// listers, so poll instead of asserting once.
			for _, ns := range nss {
				for _, grant := range []struct {
					identity, subresource, verb string
				}{
					{writer, "", "get"}, {writer, "", "create"}, {writer, "", "update"},
					{writer, "", "patch"}, {writer, "", "delete"}, {writer, "status", "update"},
					{writer, "status", "patch"},
					{operator, "", "get"}, {operator, "", "create"}, {operator, "", "update"},
					{operator, "", "patch"}, {operator, "", "delete"}, {operator, "status", "update"},
					{operator, "status", "patch"},
					{gcIdentity, "", "create"}, {gcIdentity, "", "update"}, {gcIdentity, "", "delete"},
				} {
					grant := grant
					Eventually(func(g Gomega) {
						allowed, reason := subjectAccessReview(grant.identity, ns, "",
							"services", grant.subresource, grant.verb)
						g.Expect(allowed).To(BeTrue(),
							"%s must be allowed to %s services/%s in %s: %s",
							grant.identity, grant.verb, grant.subresource, ns, reason)
					}, time.Minute, time.Second).Should(Succeed())
				}
			}
			Eventually(func(g Gomega) {
				allowed, reason := subjectAccessReview(shadow, nss[1], "", "services", "", "create")
				g.Expect(allowed).To(BeTrue(),
					"the shadow service account must be allowed to create services in %s: %s", nss[1], reason)
			}, time.Minute, time.Second).Should(Succeed())

			By("waiting until the policy denies a selected dry-run create in both namespaces")
			for _, ns := range nss {
				Eventually(func(g Gomega) {
					output, err := createAs(writer,
						dnsService(ns, "dns-it-poll-"+sfx, map[string]string{dnsPublisherLabel: "poll"}),
						"--dry-run=server")
					g.Expect(err).To(HaveOccurred())
					g.Expect(output).To(ContainSubstring(dnsPolicyName))
					g.Expect(output).To(ContainSubstring(dnsAdmissionMessage))
				}, time.Minute, time.Second).Should(Succeed(), "the DNS policy was not enforced in "+ns)
			}
		})

		It("protects selected writes in both namespaces", func() {
			for _, ns := range nss {
				By("letting the writer manage ordinary Services in " + ns)
				ordinary := dnsService(ns, "dns-it-ordinary-"+sfx, nil)
				output, err := createAs(writer, ordinary)
				expectAllowed(output, err, "the writer's unlabelled create in "+ns)
				DeferCleanup(func(namespace, name string) error {
					_, err := kubectl("", "delete", "service", name, "-n", namespace, "--ignore-not-found")
					return err
				}, ns, ordinary.GetName())

				unrelated := dnsService(ns, "dns-it-unrelated-"+sfx, map[string]string{"app": "dns-it"})
				output, err = createAs(writer, unrelated)
				expectAllowed(output, err, "the writer's unrelated-label create in "+ns)
				DeferCleanup(func(namespace, name string) error {
					_, err := kubectl("", "delete", "service", name, "-n", namespace, "--ignore-not-found")
					return err
				}, ns, unrelated.GetName())

				output, err = dnsPatch(writer, ns, ordinary.GetName(), "merge",
					fmt.Sprintf(`{"metadata":{"annotations":{"it":"%s"}}}`, sfx))
				expectAllowed(output, err, "the writer's annotation patch on an ordinary Service in "+ns)

				output, err = dnsPatch(writer, ns, ordinary.GetName(), "merge",
					`{"status":{"conditions":[{"type":"ItStatus","status":"True","reason":"It"}]}}`,
					"--subresource=status")
				expectAllowed(output, err, "the writer's status write on an ordinary Service in "+ns)
				stored, err := dnsGetService(ns, ordinary.GetName())
				Expect(err).NotTo(HaveOccurred())
				Expect(dnsStatusConditionType(stored)).To(Equal("ItStatus"),
					"the ordinary status write must persist")

				output, err = dnsDelete(writer, ns, unrelated.GetName())
				expectAllowed(output, err, "the writer's delete of an ordinary Service in "+ns)
				gone, err := dnsServiceAbsent(ns, unrelated.GetName())
				Expect(err).NotTo(HaveOccurred())
				Expect(gone).To(BeTrue(), "an ordinary delete must succeed")

				By("denying selected creates to the writer in " + ns)
				for _, selected := range []struct {
					name  string
					value string
				}{
					{"dns-it-empty-" + sfx, ""},
					{"dns-it-selected-" + sfx, "publisher-a"},
				} {
					obj := dnsService(ns, selected.name, map[string]string{dnsPublisherLabel: selected.value})
					output, err = createAs(writer, obj)
					expectDNSDenied(output, err,
						fmt.Sprintf("the writer's selected create with value %q in %s", selected.value, ns))
					gone, err = dnsServiceAbsent(ns, selected.name)
					Expect(err).NotTo(HaveOccurred())
					Expect(gone).To(BeTrue(), "a denied create must leave nothing behind")
				}

				By("denying a writer-supplied owner reference on a selected create in " + ns)
				cm := &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "v1",
					"kind":       "ConfigMap",
					"metadata":   map[string]any{"name": "dns-it-owner-" + sfx, "namespace": ns},
					"data":       map[string]any{"owner": "writer"},
				}}
				output, err = createAs("", cm)
				expectAllowed(output, err, "the fixture owner ConfigMap create in "+ns)
				DeferCleanup(func(namespace, name string) error {
					_, err := kubectl("", "delete", "configmap", name, "-n", namespace, "--ignore-not-found")
					return err
				}, ns, cm.GetName())
				created := &unstructured.Unstructured{}
				Expect(created.UnmarshalJSON([]byte(output))).To(Succeed())
				owned := dnsService(ns, "dns-it-owned-ref-"+sfx, map[string]string{dnsPublisherLabel: "publisher-a"})
				owned.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
					"apiVersion": "v1",
					"kind":       "ConfigMap",
					"name":       cm.GetName(),
					"uid":        string(created.GetUID()),
					"controller": true,
				}}
				output, err = createAs(writer, owned)
				expectDNSDenied(output, err, "the writer's owner-referenced selected create in "+ns)
				gone, err = dnsServiceAbsent(ns, owned.GetName())
				Expect(err).NotTo(HaveOccurred())
				Expect(gone).To(BeTrue(), "a denied create must leave nothing behind")

				By("seeding a protected Service as the operator in " + ns)
				protectedName := "dns-it-protected-" + sfx
				protected := dnsService(ns, protectedName, map[string]string{dnsPublisherLabel: "publisher-a"})
				output, err = createAs(operator, protected)
				expectAllowed(output, err, "the operator's selected create in "+ns)
				DeferCleanup(func(namespace, name string) error {
					_, err := dnsDelete(operator, namespace, name, "--ignore-not-found")
					return err
				}, ns, protectedName)
				Expect(created.UnmarshalJSON([]byte(output))).To(Succeed())
				protectedUID := created.GetUID()

				expectProtectedUnchanged := func() {
					obj, err := dnsGetService(ns, protectedName)
					Expect(err).NotTo(HaveOccurred(), "a denied mutation must not delete the protected Service")
					Expect(obj.GetName()).To(Equal(protectedName))
					Expect(obj.GetUID()).To(Equal(protectedUID))
					Expect(obj.GetLabels()[dnsPublisherLabel]).To(Equal("publisher-a"),
						"a denied mutation must not change the reserved label")
					hostname, _, _ := unstructured.NestedString(obj.Object, "metadata", "annotations", dnsHostnameAnnotation)
					target, _, _ := unstructured.NestedString(obj.Object, "metadata", "annotations", dnsTargetAnnotation)
					Expect(hostname).To(Equal(protectedName+".dns-it.example.com."),
						"a denied mutation must not change the hostname annotation")
					Expect(target).To(Equal("192.0.2.10"),
						"a denied mutation must not change the target annotation")
					Expect(dnsStatusConditionType(obj)).To(BeEmpty(),
						"a denied mutation must not change the protected Service's status")
					Expect(obj.GetDeletionTimestamp()).To(BeNil(), "a denied delete must not mark the protected Service")
				}

				attempts := []struct {
					what  string
					write func() (string, error)
				}{
					{"the reserved key added to an ordinary Service", func() (string, error) {
						return dnsPatch(writer, ns, ordinary.GetName(), "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":"writer"}}}`, dnsPublisherLabel))
					}},
					{"the publisher value changed", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":"publisher-b"}}}`, dnsPublisherLabel))
					}},
					{"only the reserved key removed", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":null}}}`, dnsPublisherLabel))
					}},
					{"every label cleared", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge", `{"metadata":{"labels":null}}`)
					}},
					{"the whole label map replaced", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "json",
							`[{"op":"replace","path":"/metadata/labels","value":{"app":"writer"}}]`)
					}},
					{"the reserved key added to an ordinary Service through the status subresource", func() (string, error) {
						return dnsPatch(writer, ns, ordinary.GetName(), "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":"writer"}}}`, dnsPublisherLabel),
							"--subresource=status")
					}},
					{"the publisher value changed through the status subresource", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":"publisher-b"}}}`, dnsPublisherLabel),
							"--subresource=status")
					}},
					{"the reserved key removed through the status subresource", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"labels":{"%s":null}}}`, dnsPublisherLabel),
							"--subresource=status")
					}},
					{"the protected Service's status written through the status subresource", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							`{"status":{"conditions":[{"type":"ItStatus","status":"True","reason":"It"}]}}`,
							"--subresource=status")
					}},
					{"the hostname annotation changed", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"annotations":{"%s":"changed.dns-it.example.com."}}}`, dnsHostnameAnnotation))
					}},
					{"the target annotation changed", func() (string, error) {
						return dnsPatch(writer, ns, protectedName, "merge",
							fmt.Sprintf(`{"metadata":{"annotations":{"%s":"192.0.2.99"}}}`, dnsTargetAnnotation))
					}},
					{"a full PUT with a fresh resourceVersion", func() (string, error) {
						obj, err := dnsGetService(ns, protectedName)
						Expect(err).NotTo(HaveOccurred())
						obj.SetLabels(map[string]string{"app": "writer"})
						return dnsReplace(writer, obj)
					}},
					{"the protected Service deleted", func() (string, error) {
						return dnsDelete(writer, ns, protectedName)
					}},
				}
				for _, attempt := range attempts {
					By("denying the writer " + attempt.what + " in " + ns)
					output, err = attempt.write()
					expectDNSDenied(output, err, attempt.what+" in "+ns)
					expectProtectedUnchanged()
				}

				obj, err := dnsGetService(ns, ordinary.GetName())
				Expect(err).NotTo(HaveOccurred())
				Expect(obj.GetLabels()).NotTo(HaveKey(dnsPublisherLabel),
					"a denied patch must not add the reserved key to an ordinary Service")
			}
		})

		It("admits only the deployed controller for protected writes", func() {
			for i, ns := range nss {
				By("exercising the operator's protected writes in " + ns)
				name := "dns-it-operator-" + sfx
				output, err := createAs(operator, dnsService(ns, name, map[string]string{dnsPublisherLabel: "publisher-a"}))
				expectAllowed(output, err, "the operator's selected create in "+ns)
				DeferCleanup(func(namespace, svc string) error {
					_, err := dnsDelete(operator, namespace, svc, "--ignore-not-found")
					return err
				}, ns, name)

				output, err = dnsPatch(operator, ns, name, "merge",
					fmt.Sprintf(`{"metadata":{"annotations":{"%s":"repaired.dns-it.example.com."}}}`, dnsHostnameAnnotation))
				expectAllowed(output, err, "the operator's annotation patch in "+ns)
				patched, err := dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				hostname, _, _ := unstructured.NestedString(patched.Object, "metadata", "annotations", dnsHostnameAnnotation)
				Expect(hostname).To(Equal("repaired.dns-it.example.com."))

				output, err = dnsPatch(operator, ns, name, "merge",
					fmt.Sprintf(`{"metadata":{"labels":{"%s":"publisher-b"}}}`, dnsPublisherLabel))
				expectAllowed(output, err, "the operator's label exchange in "+ns)
				patched, err = dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				Expect(patched.GetLabels()[dnsPublisherLabel]).To(Equal("publisher-b"),
					"the label exchange must store the new publisher value")

				output, err = dnsPatch(operator, ns, name, "merge",
					`{"status":{"conditions":[{"type":"OperatorStatus","status":"True","reason":"It"}]}}`,
					"--subresource=status")
				expectAllowed(output, err, "the operator's status write in "+ns)
				patched, err = dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				Expect(dnsStatusConditionType(patched)).To(Equal("OperatorStatus"),
					"the operator's status write must persist")
				output, err = dnsPatch(operator, ns, name, "merge",
					fmt.Sprintf(`{"metadata":{"labels":{"%s":null}}}`, dnsPublisherLabel))
				expectAllowed(output, err, "the operator's label removal in "+ns)
				patched, err = dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				Expect(patched.GetLabels()).NotTo(HaveKey(dnsPublisherLabel),
					"the operator's label removal must persist")
				output, err = dnsPatch(operator, ns, name, "merge",
					fmt.Sprintf(`{"metadata":{"labels":{"%s":"publisher-c"}}}`, dnsPublisherLabel))
				expectAllowed(output, err, "the operator's label re-add in "+ns)
				patched, err = dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				Expect(patched.GetLabels()[dnsPublisherLabel]).To(Equal("publisher-c"))

				output, err = dnsDelete(operator, ns, name)
				expectAllowed(output, err, "the operator's explicit delete in "+ns)
				gone, err := dnsServiceAbsent(ns, name)
				Expect(err).NotTo(HaveOccurred())
				Expect(gone).To(BeTrue(), "the operator's explicit delete must succeed")

				By("denying the suite admin's selected dry-run create in " + ns)
				output, err = createAs("", dnsService(ns, "dns-it-admin-"+sfx, map[string]string{dnsPublisherLabel: "publisher-a"}),
					"--dry-run=server")
				expectDNSDenied(output, err, "the suite admin's selected create in "+ns)

				if i == 1 {
					// The shadow service account and its binding exist only in
					// the second namespace.
					By("denying a same-named service account from another namespace in " + ns)
					shadowObj := dnsService(ns, "dns-it-shadow-"+sfx, map[string]string{dnsPublisherLabel: "publisher-a"})
					output, err = createAs(shadow, shadowObj)
					expectDNSDenied(output, err, "the same-named service account's selected create in "+ns)
					gone, err = dnsServiceAbsent(ns, shadowObj.GetName())
					Expect(err).NotTo(HaveOccurred())
					Expect(gone).To(BeTrue())
				}

				By("denying every garbage-collector write except an owned delete in " + ns)
				unowned := "dns-it-gc-" + sfx
				output, err = createAs(operator, dnsService(ns, unowned, map[string]string{dnsPublisherLabel: "publisher-a"}))
				expectAllowed(output, err, "the operator's unowned selected create in "+ns)
				DeferCleanup(func(namespace, svc string) error {
					_, err := dnsDelete(operator, namespace, svc, "--ignore-not-found")
					return err
				}, ns, unowned)

				output, err = createAs(gcIdentity,
					dnsService(ns, "dns-it-gc-create-"+sfx, map[string]string{dnsPublisherLabel: "publisher-a"}),
					"--dry-run=server")
				expectDNSDenied(output, err, "the garbage collector's selected create in "+ns)
				output, err = dnsPatch(gcIdentity, ns, unowned, "merge",
					fmt.Sprintf(`{"metadata":{"annotations":{"%s":"gc.dns-it.example.com."}}}`, dnsHostnameAnnotation),
					"--dry-run=server")
				expectDNSDenied(output, err, "the garbage collector's unauthorized selected update in "+ns)
				output, err = dnsDelete(gcIdentity, ns, unowned, "--dry-run=server")
				expectDNSDenied(output, err, "the garbage collector's unowned selected delete in "+ns)

				stored, err := dnsGetService(ns, unowned)
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetDeletionTimestamp()).To(BeNil(), "a denied dry-run delete must not mark the Service")
			}
		})

		It("garbage collects only the owned DNS Service", func() {
			ns := nss[0]
			selected := map[string]string{dnsPublisherLabel: "publisher-a"}

			By("creating an unmanaged hub ExternalIP as the fixture admin in " + ns)
			eipName := "dns-it-eip-" + sfx
			parent := unmanaged(newObject("ExternalIP", eipName, sampleSpec("ExternalIP")))
			parent.SetNamespace(ns)
			output, err := createAs("", parent)
			expectAllowed(output, err, "the fixture admin's ExternalIP create")
			DeferCleanup(func(namespace, name string) error {
				_, err := kubectl("", "delete", resourceOf("ExternalIP"), name,
					"-n", namespace, "--ignore-not-found", "--wait=false")
				return err
			}, ns, eipName)
			storedParent, err := dnsGetExternalIP(ns, eipName)
			Expect(err).NotTo(HaveOccurred(), "the stored parent must be readable")
			parentUID := storedParent.GetUID()
			Expect(parentUID).NotTo(BeEmpty())

			ownedChild := func(name string) *unstructured.Unstructured {
				child := dnsService(ns, name, selected)
				child.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
					"apiVersion": osacAPIVersion,
					"kind":       "ExternalIP",
					"name":       eipName,
					"uid":        string(parentUID),
					"controller": true,
				}}
				return child
			}

			By("creating two owned selected children as the operator")
			explicitChild := "dns-it-child-a-" + sfx
			collectedChild := "dns-it-child-b-" + sfx
			for _, name := range []string{explicitChild, collectedChild} {
				output, err = createAs(operator, ownedChild(name))
				expectAllowed(output, err, "the operator's owned child create in "+ns)
				DeferCleanup(func(namespace, svc string) error {
					_, err := dnsDelete(operator, namespace, svc, "--ignore-not-found")
					return err
				}, ns, name)
				stored, err := dnsGetService(ns, name)
				Expect(err).NotTo(HaveOccurred())
				refs := stored.GetOwnerReferences()
				Expect(refs).To(HaveLen(1), "the child must carry exactly one owner reference")
				Expect(refs[0].APIVersion).To(Equal(osacAPIVersion))
				Expect(refs[0].Kind).To(Equal("ExternalIP"))
				Expect(refs[0].Name).To(Equal(eipName))
				Expect(refs[0].UID).To(Equal(parentUID))
				Expect(refs[0].Controller).NotTo(BeNil())
				Expect(*refs[0].Controller).To(BeTrue(), "the owner reference must be the controller")
			}

			By("keeping an unowned selected control")
			unownedCtl := "dns-it-gcctl-" + sfx
			output, err = createAs(operator, dnsService(ns, unownedCtl, selected))
			expectAllowed(output, err, "the operator's unowned control create in "+ns)
			DeferCleanup(func(namespace, svc string) error {
				_, err := dnsDelete(operator, namespace, svc, "--ignore-not-found")
				return err
			}, ns, unownedCtl)
			storedCtl, err := dnsGetService(ns, unownedCtl)
			Expect(err).NotTo(HaveOccurred())
			controlUID := storedCtl.GetUID()

			By("denying the writer deletion of an owned child despite its valid ownership")
			output, err = dnsDelete(writer, ns, collectedChild)
			expectDNSDenied(output, err, "the writer's delete of the owned child")
			stored, err := dnsGetService(ns, collectedChild)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetDeletionTimestamp()).To(BeNil(), "a denied delete must not mark the child")

			By("deleting one owned child explicitly as the operator and proving the parent remains")
			output, err = dnsDelete(operator, ns, explicitChild)
			expectAllowed(output, err, "the operator's explicit delete of the owned child")
			gone, err := dnsServiceAbsent(ns, explicitChild)
			Expect(err).NotTo(HaveOccurred())
			Expect(gone).To(BeTrue())
			_, err = dnsGetExternalIP(ns, eipName)
			Expect(err).NotTo(HaveOccurred(), "the parent must survive an explicit child delete")

			By("denying the garbage collector a selected child with a wrong-kind owner")
			cm := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "v1",
				"kind":       "ConfigMap",
				"metadata":   map[string]any{"name": "dns-it-wrong-owner-" + sfx, "namespace": ns},
				"data":       map[string]any{"owner": "configmap"},
			}}
			output, err = createAs("", cm)
			expectAllowed(output, err, "the wrong-owner ConfigMap create in "+ns)
			DeferCleanup(func(namespace, name string) error {
				_, err := kubectl("", "delete", "configmap", name, "-n", namespace, "--ignore-not-found")
				return err
			}, ns, cm.GetName())
			createdCM := &unstructured.Unstructured{}
			Expect(createdCM.UnmarshalJSON([]byte(output))).To(Succeed())
			wrongKind := dnsService(ns, "dns-it-wrongkind-"+sfx, selected)
			wrongKind.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
				"apiVersion": "v1",
				"kind":       "ConfigMap",
				"name":       cm.GetName(),
				"uid":        string(createdCM.GetUID()),
				"controller": true,
			}}
			output, err = createAs(operator, wrongKind)
			expectAllowed(output, err, "the operator's wrong-kind-owner child create in "+ns)
			DeferCleanup(func(namespace, svc string) error {
				_, err := dnsDelete(operator, namespace, svc, "--ignore-not-found")
				return err
			}, ns, wrongKind.GetName())
			output, err = dnsDelete(gcIdentity, ns, wrongKind.GetName(), "--dry-run=server")
			expectDNSDenied(output, err, "the garbage collector's delete of a wrong-kind-owned child")

			By("deleting only the ExternalIP with background propagation")
			output, err = kubectl("", "delete", resourceOf("ExternalIP"), eipName,
				"-n", ns, "--cascade=background", "--wait=false")
			Expect(err).NotTo(HaveOccurred(), output)

			By("waiting for the garbage collector to remove the owned child and the parent")
			Eventually(func(g Gomega) {
				gone, err := dnsServiceAbsent(ns, collectedChild)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(gone).To(BeTrue(), "the owned child must be garbage-collected")
			}, readyTimeout, time.Second).Should(Succeed(),
				"the owned child was not garbage-collected; check the generic-garbage-collector "+
					"identity and admission evidence before adding any fallback account")
			gone, err = dnsExternalIPAbsent(ns, eipName)
			Expect(err).NotTo(HaveOccurred())
			Expect(gone).To(BeTrue(), "the parent must be gone after background deletion")

			By("the unowned control survives and the policy stays active")
			storedCtl, err = dnsGetService(ns, unownedCtl)
			Expect(err).NotTo(HaveOccurred())
			Expect(storedCtl.GetUID()).To(Equal(controlUID),
				"garbage collection must not touch the unowned selected control")
			output, err = createAs(writer, dnsService(ns, "dns-it-after-gc-"+sfx, selected),
				"--dry-run=server")
			expectDNSDenied(output, err, "the writer's selected create after garbage collection")
		})
	})
