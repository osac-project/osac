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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The deployed operator's networking permissions, asked of the real
// authorizer with SubjectAccessReviews for its ServiceAccount (inventory item
// I5: NetworkAttachment, NetworkClass, the BareMetalInstance watch of the
// NetworkAttachment controller, and the registration ConfigMaps).

// pluralOf returns the resource name of an OSAC kind.
func pluralOf(kind string) string {
	return strings.SplitN(resourceOf(kind), ".", 2)[0]
}

// subjectAccessReview asks the API server whether user (a ServiceAccount)
// may do verb on group/resource[/subresource] in namespace.
func subjectAccessReview(user, namespace, group, resource, subresource, verb string) (bool, string) {
	groups := []any{"system:authenticated"}
	if strings.HasPrefix(user, "system:serviceaccount:") {
		parts := strings.Split(user, ":")
		groups = append(groups, "system:serviceaccounts", "system:serviceaccounts:"+parts[2])
	}
	attributes := map[string]any{"namespace": namespace, "group": group, "resource": resource, "verb": verb}
	if subresource != "" {
		attributes["subresource"] = subresource
	}
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SubjectAccessReview",
		"spec":       map[string]any{"user": user, "groups": groups, "resourceAttributes": attributes},
	}}
	output, err := kubectl(toJSON(review), "create", "-f", "-", "-o", "json")
	Expect(err).NotTo(HaveOccurred(), output)
	result := &unstructured.Unstructured{}
	Expect(result.UnmarshalJSON([]byte(output))).To(Succeed())
	allowed, _, _ := unstructured.NestedBool(result.Object, "status", "allowed")
	reason, _, _ := unstructured.NestedString(result.Object, "status", "reason")
	return allowed, reason
}

// serviceRBACArgs returns kubectl impersonation flags for identity
// (system:serviceaccount:NAMESPACE:NAME) carrying the ServiceAccount's actual
// groups, matching what subjectAccessReview sends.
func serviceRBACArgs(identity string) []string {
	parts := strings.Split(identity, ":")
	Expect(parts).To(HaveLen(4), "identity must be system:serviceaccount:NAMESPACE:NAME: %s", identity)
	for i, part := range parts {
		Expect(part).NotTo(BeEmpty(), "identity part %d of %s must not be empty", i, identity)
	}
	Expect(parts[0]).To(Equal("system"), "identity must start with system: %s", identity)
	Expect(parts[1]).To(Equal("serviceaccount"), "identity must name a service account: %s", identity)
	return []string{
		"--as=" + identity,
		"--as-group=system:authenticated",
		"--as-group=system:serviceaccounts",
		"--as-group=system:serviceaccounts:" + parts[2],
	}
}

// kubectlAs runs kubectl with stdin and the impersonation flags of identity,
// returning clean stdout so JSON parsing is not contaminated by warnings.
func kubectlAs(identity, stdin string, args ...string) (string, error) {
	full := append(append([]string{}, args...), serviceRBACArgs(identity)...)
	ctx, cancel := context.WithTimeout(context.Background(), networkingCommandWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", full...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	_, _ = fmt.Fprintf(GinkgoWriter, "$ kubectl %s\n%s%s\n", strings.Join(full, " "), stdout.String(), stderr.String())
	if err != nil {
		return stdout.String() + stderr.String(), fmt.Errorf(
			"kubectl %s: %w: %s", strings.Join(full, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// serviceFixtureJSON returns a valid plain core/v1 Service with a single TCP
// port, no selector and no reserved metadata.
func serviceFixtureJSON(namespace, name string) string {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"spec": map[string]any{
			"clusterIP": "None",
			"ports": []any{
				map[string]any{"name": "http", "port": 80, "protocol": "TCP"},
			},
		},
	}}
	return toJSON(obj)
}

var _ = Describe("Deployed operator networking RBAC (SubjectAccessReview)", Label("networking", "rbac"), func() {
	type permission struct {
		group, resource, subresource string
		verbs                        []string
	}
	osac := func(resource, subresource string, verbs ...string) permission {
		return permission{group: "osac.openshift.io", resource: resource, subresource: subresource, verbs: verbs}
	}

	It("grants the operator ServiceAccount what the networking controllers need and nothing it must not have", func() {
		identity := operatorIdentity()
		_, _ = fmt.Fprintf(GinkgoWriter, "operator identity: %s\n", identity)

		managed := []string{"virtualnetworks", "subnets", "securitygroups", "externalippools",
			"externalips", "externalipattachments", "natgateways"}
		granted := make([]permission, 0, 12+3*len(managed))
		granted = append(granted,
			osac("networkattachments", "", "get", "list", "watch", "create", "update", "patch", "delete"),
			osac("networkattachments", "status", "get", "update", "patch"),
			osac("networkattachments", "finalizers", "update"),
			osac("networkclasses", "", "get", "list", "watch", "update", "patch"),
			osac("networkclasses", "status", "get", "update", "patch"),
			osac("networkclasses", "finalizers", "update"),
			// The NetworkAttachment controller watches BareMetalInstances (BMaaS targets).
			osac("baremetalinstances", "", "get", "list", "watch"),
			osac("computeinstances", "", "get", "list", "watch"),
			osac("fabricdomains", "", "get", "list", "watch", "update", "patch"),
			osac("fabricdomains", "status", "get", "update", "patch"),
			osac("fabricdomains", "finalizers", "update"),
			// The NetworkClass controller reads the registrations in its namespace.
			permission{group: "", resource: "configmaps", verbs: []string{"get", "list", "watch"}},
		)
		for _, resource := range managed {
			granted = append(granted,
				osac(resource, "", "get", "list", "watch", "update", "patch"),
				osac(resource, "status", "get", "update", "patch"),
				osac(resource, "finalizers", "update"))
		}
		for _, p := range granted {
			for _, verb := range p.verbs {
				allowed, reason := subjectAccessReview(identity, operatorNamespace, p.group, p.resource, p.subresource, verb)
				Expect(allowed).To(BeTrue(), "%s must be allowed to %s %s/%s in %s: %s",
					identity, verb, p.resource, p.subresource, operatorNamespace, reason)
			}
		}

		By("checking that the operator cannot create or delete NetworkClasses (the fulfillment reconciler owns them)")
		for _, verb := range []string{"create", "delete"} {
			allowed, _ := subjectAccessReview(identity, operatorNamespace, "osac.openshift.io", "networkclasses", "", verb)
			Expect(allowed).To(BeFalse(), "%s must not be allowed to %s networkclasses", identity, verb)
		}
	})
})

var _ = Describe("Deployed operator Service RBAC", Label("networking", "rbac"), func() {
	It("lets the installed operator manage test Services in the networking namespace", func() {
		identity := operatorIdentity()
		_, _ = fmt.Fprintf(GinkgoWriter, "operator identity: %s\n", identity)

		By("requiring all six Service verbs in the managed namespace")
		for _, verb := range []string{"get", "list", "watch", "create", "patch", "delete"} {
			allowed, reason := subjectAccessReview(identity, operatorNamespace, "", "services", "", verb)
			_, _ = fmt.Fprintf(GinkgoWriter, "required review: %s %s services in %s: allowed=%t reason=%q\n",
				identity, verb, operatorNamespace, allowed, reason)
			Expect(allowed).To(BeTrue(), "%s must be allowed to %s services in %s: %s",
				identity, verb, operatorNamespace, reason)
		}

		By("recording the operator's additional Service rights in the managed namespace")
		recordReview := func(namespace, verb, subresource string) bool {
			allowed, reason := subjectAccessReview(identity, namespace, "", "services", subresource, verb)
			_, _ = fmt.Fprintf(GinkgoWriter, "recorded review: %s %s services/%s in %s: allowed=%t reason=%q\n",
				identity, verb, subresource, namespace, allowed, reason)
			return allowed
		}
		var additional []string
		for _, verb := range []string{"update", "deletecollection"} {
			if recordReview(operatorNamespace, verb, "") {
				additional = append(additional, verb)
			}
		}
		for _, verb := range []string{"patch", "update"} {
			if recordReview(operatorNamespace, verb, "status") {
				additional = append(additional, verb+"/status")
			}
		}
		_, _ = fmt.Fprintf(GinkgoWriter, "operator additional managed-namespace Service rights: %v\n", additional)

		By("recording the operator's Service rights outside the managed namespace")
		otherNamespace := "svc-rbac-" + uniqueSuffix()
		output, err := kubectl("", "create", "namespace", otherNamespace)
		Expect(err).NotTo(HaveOccurred(), output)
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "namespace", otherNamespace, "--ignore-not-found=true", "--wait=false")
			return err
		})
		var inherited []string
		for _, verb := range []string{"create", "patch", "delete", "update", "deletecollection"} {
			if recordReview(otherNamespace, verb, "") {
				inherited = append(inherited, verb)
			}
		}
		for _, verb := range []string{"patch", "update"} {
			if recordReview(otherNamespace, verb, "status") {
				inherited = append(inherited, verb+"/status")
			}
		}
		_, _ = fmt.Fprintf(GinkgoWriter, "operator rights in %s: %v\n", otherNamespace, inherited)

		name := "svc-rbac-" + uniqueSuffix()
		By("checking that the harness may impersonate the operator identity")
		_, err = kubectlAs(identity, "", "get", "service", name, "-n", operatorNamespace,
			"--ignore-not-found=true", "-o", "name")
		Expect(err).NotTo(HaveOccurred(),
			"impersonating %s is a failed prerequisite: the harness must be allowed to impersonate users and groups", identity)

		By("creating a Service as the operator")
		fixtureJSON := serviceFixtureJSON(operatorNamespace, name)
		createdOutput, err := kubectlAs(identity, fixtureJSON, "create", "-f", "-", "-o", "json")
		Expect(err).NotTo(HaveOccurred(), "creating Service %s as %s must be accepted:\n%s", name, identity, createdOutput)
		created := &unstructured.Unstructured{}
		Expect(created.UnmarshalJSON([]byte(createdOutput))).To(Succeed())
		uid, _, err := unstructured.NestedString(created.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(uid).NotTo(BeEmpty())
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "service", name, "-n", operatorNamespace,
				"--ignore-not-found=true", "--wait=false")
			return err
		})

		By("reading the Service directly and through a list as the operator")
		getOutput, err := kubectlAs(identity, "", "get", "service", name, "-n", operatorNamespace, "-o", "json")
		Expect(err).NotTo(HaveOccurred(), getOutput)
		fetched := &unstructured.Unstructured{}
		Expect(fetched.UnmarshalJSON([]byte(getOutput))).To(Succeed())
		getUID, _, err := unstructured.NestedString(fetched.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(getUID).To(Equal(uid))

		By("listing the Service with a field selector as the operator")
		// kubectl's aggregated List output drops the collection resourceVersion,
		// so the list comes from the raw API to keep a version the watch can
		// resume from.
		listQuery := url.Values{}
		listQuery.Set("fieldSelector", "metadata.name="+name)
		listPath := fmt.Sprintf("/api/v1/namespaces/%s/services?%s", operatorNamespace, listQuery.Encode())
		listOutput, err := kubectlAs(identity, "", "get", "--raw", listPath)
		Expect(err).NotTo(HaveOccurred(), listOutput)
		list := &unstructured.UnstructuredList{}
		Expect(list.UnmarshalJSON([]byte(listOutput))).To(Succeed())
		Expect(list.Items).To(HaveLen(1), "the field selector must match exactly one Service: %s", listOutput)
		Expect(string(list.Items[0].GetUID())).To(Equal(uid))
		listVersion, _, err := unstructured.NestedString(list.Object, "metadata", "resourceVersion")
		Expect(err).NotTo(HaveOccurred())
		Expect(listVersion).NotTo(BeEmpty())

		const testAnnotation = "networking.osac.test/patched"
		By("patching a test annotation as the operator")
		patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:"true"}}}`, testAnnotation)
		patchOutput, err := kubectlAs(identity, "", "patch", "service", name, "-n", operatorNamespace,
			"--type=merge", "-p", patch)
		Expect(err).NotTo(HaveOccurred(), patchOutput)

		By("verifying the patched annotation and the unchanged UID")
		verifyOutput, err := kubectl("", "get", "service", name, "-n", operatorNamespace, "-o", "json")
		Expect(err).NotTo(HaveOccurred(), verifyOutput)
		patched := &unstructured.Unstructured{}
		Expect(patched.UnmarshalJSON([]byte(verifyOutput))).To(Succeed())
		patchedUID, _, err := unstructured.NestedString(patched.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(patchedUID).To(Equal(uid))
		value, found, err := unstructured.NestedString(patched.Object, "metadata", "annotations", testAnnotation)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue(), "the patched Service must carry %s: %s", testAnnotation, verifyOutput)
		Expect(value).To(Equal("true"))

		By("replaying the watch event for the patch as the operator")
		query := url.Values{}
		query.Set("watch", "true")
		query.Set("fieldSelector", "metadata.name="+name)
		query.Set("resourceVersion", listVersion)
		query.Set("timeoutSeconds", "5")
		rawPath := fmt.Sprintf("/api/v1/namespaces/%s/services?%s", operatorNamespace, query.Encode())
		watchOutput, err := kubectlAs(identity, "", "get", "--raw", rawPath)
		Expect(err).NotTo(HaveOccurred(), "the watch replay failed: %s", watchOutput)

		var modified *unstructured.Unstructured
		events := 0
		decoder := json.NewDecoder(strings.NewReader(watchOutput))
		for {
			var event struct {
				Type   string          `json:"type"`
				Object json.RawMessage `json:"object"`
			}
			decodeErr := decoder.Decode(&event)
			if errors.Is(decodeErr, io.EOF) {
				break
			}
			Expect(decodeErr).NotTo(HaveOccurred(), "malformed watch stream: %q", watchOutput)
			events++
			Expect(event.Type).NotTo(Equal("ERROR"), "the watch stream reported an error event: %q", watchOutput)
			if event.Type == "MODIFIED" {
				eventObject := &unstructured.Unstructured{}
				Expect(eventObject.UnmarshalJSON(event.Object)).To(Succeed())
				if string(eventObject.GetUID()) == uid {
					modified = eventObject
				}
			}
		}
		Expect(events).To(BeNumerically(">", 0), "the watch stream was empty")
		Expect(modified).NotTo(BeNil(),
			"no MODIFIED event for Service %s (uid %s) in the watch stream: %q", name, uid, watchOutput)
		watchUID, _, err := unstructured.NestedString(modified.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(watchUID).To(Equal(uid))
		watchValue, found, err := unstructured.NestedString(modified.Object, "metadata", "annotations", testAnnotation)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue(), "the MODIFIED event must carry %s: %s", testAnnotation, mustJSON(modified.Object))
		Expect(watchValue).To(Equal("true"))

		By("deleting the Service as the operator")
		deleteOutput, err := kubectlAs(identity, "", "delete", "service", name, "-n", operatorNamespace, "--wait=false")
		Expect(err).NotTo(HaveOccurred(), deleteOutput)

		By("waiting for the Service to be gone")
		Eventually(func(g Gomega) {
			absent, err := kubectlAs(identity, "", "get", "service", name, "-n", operatorNamespace,
				"--ignore-not-found=true", "-o", "name")
			g.Expect(err).NotTo(HaveOccurred(), "a Forbidden read is not evidence of absence: %s", absent)
			g.Expect(absent).To(BeEmpty())
		}, readyTimeout, time.Second).Should(Succeed())
	})
})
