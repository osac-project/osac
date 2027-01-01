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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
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
	output, err := kubectlOut(toJSON(review), "create", "-f", "-", "-o", "json")
	Expect(err).NotTo(HaveOccurred(), output)
	result := &unstructured.Unstructured{}
	Expect(result.UnmarshalJSON([]byte(output))).To(Succeed())
	allowed, found, err := unstructured.NestedBool(result.Object, "status", "allowed")
	Expect(err).NotTo(HaveOccurred(), "malformed SubjectAccessReview response: %s", output)
	Expect(found).To(BeTrue(), "SubjectAccessReview response lacks status.allowed: %s", output)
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

// kubectlOut runs kubectl with stdin as the harness identity, returning clean
// stdout so stderr warnings cannot contaminate parsed JSON or absence checks.
// The full output still reaches GinkgoWriter, and errors carry both streams.
func kubectlOut(stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), networkingCommandWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	_, _ = fmt.Fprintf(GinkgoWriter, "$ kubectl %s\n%s%s\n", strings.Join(args, " "), stdout.String(), stderr.String())
	if err != nil {
		return stdout.String() + stderr.String(), fmt.Errorf(
			"kubectl %s: %w: %s", strings.Join(args, " "), err, stderr.String())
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

// impersonatedCoreClient returns a core/v1 clientset acting as identity.
// kubectl patch fetches the object before patching, so identities without
// Service read rights need direct API calls to prove their patch authority.
func impersonatedCoreClient(identity string) *kubernetes.Clientset {
	parts := strings.Split(identity, ":")
	Expect(parts).To(HaveLen(4), "identity must be system:serviceaccount:NAMESPACE:NAME: %s", identity)
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{})
	restCfg, err := loader.ClientConfig()
	Expect(err).NotTo(HaveOccurred(), "loading the ambient kubeconfig failed")
	restCfg.Timeout = networkingCommandWait
	restCfg.Impersonate = rest.ImpersonationConfig{
		UserName: identity,
		Groups: []string{
			"system:authenticated",
			"system:serviceaccounts",
			"system:serviceaccounts:" + parts[2],
		},
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	Expect(err).NotTo(HaveOccurred())
	return clientset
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
			// The NetworkAttachment controller checks the network of a secondary interface.
			permission{group: "k8s.cni.cncf.io", resource: "network-attachment-definitions", verbs: []string{"get"}},
			// The network task engine holds the physical-attachment slot in a Lease.
			permission{group: "coordination.k8s.io", resource: "leases", verbs: []string{"get", "create", "update"}},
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
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "namespace", otherNamespace, "--ignore-not-found=true", "--wait=false")
			return err
		})
		output, err := kubectl("", "create", "namespace", otherNamespace)
		Expect(err).NotTo(HaveOccurred(), output)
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
		// The cleanup is registered before the create: a request that persists
		// the Service but fails before returning must not leak it.
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "service", name, "-n", operatorNamespace,
				"--ignore-not-found=true", "--wait=false")
			return err
		})
		fixtureJSON := serviceFixtureJSON(operatorNamespace, name)
		createdOutput, err := kubectlAs(identity, fixtureJSON, "create", "-f", "-", "-o", "json")
		Expect(err).NotTo(HaveOccurred(), "creating Service %s as %s must be accepted:\n%s", name, identity, createdOutput)
		created := &unstructured.Unstructured{}
		Expect(created.UnmarshalJSON([]byte(createdOutput))).To(Succeed())
		uid, _, err := unstructured.NestedString(created.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(uid).NotTo(BeEmpty())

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
		verifyOutput, err := kubectlOut("", "get", "service", name, "-n", operatorNamespace, "-o", "json")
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

	It("keeps the namespaced Service grant isolated from other identities", func() {
		const patchAnnotation = "networking.osac.test/patched"
		patchBytes := fmt.Sprintf(`{"metadata":{"annotations":{%q:"true"}}}`, patchAnnotation)
		denied := func(identity, namespace, verb, subresource string) {
			allowed, reason := subjectAccessReview(identity, namespace, "", "services", subresource, verb)
			Expect(allowed).To(BeFalse(),
				"%s must not be allowed to %s services/%s in %s, but the authorizer allowed it: %s",
				identity, verb, subresource, namespace, reason)
		}
		allowedReview := func(identity, namespace, verb, subresource string) {
			allowed, reason := subjectAccessReview(identity, namespace, "", "services", subresource, verb)
			Expect(allowed).To(BeTrue(),
				"%s must be allowed to %s services/%s in %s: %s",
				identity, verb, subresource, namespace, reason)
		}
		expectCreateForbidden := func(identity, namespace, name string) {
			// Registered before the create: an unexpectedly accepted request
			// must be cleaned up (or the failure reported) even when a later
			// assertion aborts the spec first.
			DeferCleanup(func() error {
				_, err := kubectl("", "delete", "service", name, "-n", namespace,
					"--ignore-not-found=true", "--wait=false")
				return err
			})
			output, err := kubectlAs(identity, serviceFixtureJSON(namespace, name), "create", "-f", "-")
			Expect(err).To(HaveOccurred(), "%s must not create Services in %s:\n%s", identity, namespace, output)
			Expect(output).To(ContainSubstring("Forbidden"), output)
			Expect(output).To(ContainSubstring(identity), output)
			Expect(output).To(ContainSubstring("cannot create"), output)
			Expect(output).To(ContainSubstring(namespace), output)
		}
		expectMutationForbidden := func(err error, identity, verb, namespace string) {
			Expect(err).To(HaveOccurred(), "%s must not be able to %s Services in %s", identity, verb, namespace)
			Expect(apierrors.IsForbidden(err)).To(BeTrue(),
				"%s must be forbidden (not admission, NotFound or invalid) to %s Services in %s: %v",
				identity, verb, namespace, err)
			Expect(err.Error()).To(ContainSubstring("cannot "+verb), err.Error())
			Expect(err.Error()).To(ContainSubstring(identity), err.Error())
			Expect(err.Error()).To(ContainSubstring(namespace), err.Error())
		}

		By("resolving the installed networking-services Role through its RoleBinding")
		bindingsOutput, err := kubectlOut("", "get", "rolebindings", "-n", operatorNamespace, "-o", "json")
		Expect(err).NotTo(HaveOccurred(), bindingsOutput)
		bindings := &unstructured.UnstructuredList{}
		Expect(bindings.UnmarshalJSON([]byte(bindingsOutput))).To(Succeed())
		installedBinding := map[string]any{}
		found := false
		for i := range bindings.Items {
			if strings.HasSuffix(bindings.Items[i].GetName(), "-networking-services") {
				Expect(found).To(BeFalse(),
					"exactly one networking-services RoleBinding must exist in %s", operatorNamespace)
				installedBinding = bindings.Items[i].Object
				found = true
			}
		}
		Expect(found).To(BeTrue(), "no networking-services RoleBinding in %s", operatorNamespace)
		roleRefKind, _, err := unstructured.NestedString(installedBinding, "roleRef", "kind")
		Expect(err).NotTo(HaveOccurred())
		Expect(roleRefKind).To(Equal("Role"))
		roleRefGroup, _, err := unstructured.NestedString(installedBinding, "roleRef", "apiGroup")
		Expect(err).NotTo(HaveOccurred())
		Expect(roleRefGroup).To(Equal("rbac.authorization.k8s.io"))
		roleName, _, err := unstructured.NestedString(installedBinding, "roleRef", "name")
		Expect(err).NotTo(HaveOccurred())
		operatorAccount := strings.SplitN(operatorIdentity(), ":", 4)[3]
		subjects, _, err := unstructured.NestedSlice(installedBinding, "subjects")
		Expect(err).NotTo(HaveOccurred())
		Expect(subjects).To(Equal([]any{
			map[string]any{"kind": "ServiceAccount", "name": operatorAccount, "namespace": operatorNamespace},
		}), "the installed RoleBinding must carry the operator as its sole subject: %v", subjects)

		roleOutput, err := kubectlOut("", "get", "role", roleName, "-n", operatorNamespace, "-o", "json")
		Expect(err).NotTo(HaveOccurred(), roleOutput)
		installedRole := &unstructured.Unstructured{}
		Expect(installedRole.UnmarshalJSON([]byte(roleOutput))).To(Succeed())
		rules, _, err := unstructured.NestedSlice(installedRole.Object, "rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(rules).To(HaveLen(1), "the installed Role must carry exactly one rule: %s", roleOutput)
		rule, ok := rules[0].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(rule["apiGroups"]).To(Equal([]any{""}))
		Expect(rule["resources"]).To(Equal([]any{"services"}))
		Expect(rule["verbs"]).To(ConsistOf("create", "patch", "delete"))

		By("creating a disposable namespace with probe and tenant ServiceAccounts")
		fixtureNamespace := "svc-rbac-iso-" + uniqueSuffix()
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "namespace", fixtureNamespace, "--ignore-not-found=true", "--wait=false")
			return err
		})
		nsOutput, err := kubectl("", "create", "namespace", fixtureNamespace)
		Expect(err).NotTo(HaveOccurred(), nsOutput)
		probeName := "probe-" + uniqueSuffix()
		tenantName := "tenant-" + uniqueSuffix()
		for _, serviceAccount := range []string{probeName, tenantName} {
			saOutput, err := kubectl("", "create", "serviceaccount", serviceAccount, "-n", fixtureNamespace)
			Expect(err).NotTo(HaveOccurred(), saOutput)
		}
		probeIdentity := fmt.Sprintf("system:serviceaccount:%s:%s", fixtureNamespace, probeName)
		tenantIdentity := fmt.Sprintf("system:serviceaccount:%s:%s", fixtureNamespace, tenantName)

		By("checking the probe's baseline Service denials in both namespaces")
		allVerbs := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}
		for _, namespace := range []string{operatorNamespace, fixtureNamespace} {
			for _, verb := range allVerbs {
				denied(probeIdentity, namespace, verb, "")
			}
			denied(probeIdentity, namespace, "patch", "status")
			denied(probeIdentity, namespace, "update", "status")
		}

		By("granting the tenant only local Service create in the fixture namespace")
		tenantRoleName := "tenant-create-" + uniqueSuffix()
		tenantRole := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "Role",
			"metadata":   map[string]any{"name": tenantRoleName, "namespace": fixtureNamespace},
			"rules": []any{map[string]any{
				"apiGroups": []any{""}, "resources": []any{"services"}, "verbs": []any{"create"},
			}},
		}}
		tenantRoleOutput, err := kubectl(toJSON(tenantRole), "create", "-f", "-")
		Expect(err).NotTo(HaveOccurred(), tenantRoleOutput)
		tenantBinding := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "RoleBinding",
			"metadata":   map[string]any{"name": tenantRoleName, "namespace": fixtureNamespace},
			"roleRef": map[string]any{
				"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": tenantRoleName,
			},
			"subjects": []any{map[string]any{
				"kind": "ServiceAccount", "name": tenantName, "namespace": fixtureNamespace,
			}},
		}}
		tenantBindingOutput, err := kubectl(toJSON(tenantBinding), "create", "-f", "-")
		Expect(err).NotTo(HaveOccurred(), tenantBindingOutput)

		By("proving the tenant control with a real Service creation")
		Eventually(func() bool {
			allowed, _ := subjectAccessReview(tenantIdentity, fixtureNamespace, "", "services", "", "create")
			return allowed
		}, networkingCommandWait, 250*time.Millisecond).Should(BeTrue(),
			"the tenant must gain local Service create once its fixture RoleBinding exists")
		tenantServiceName := "tenant-svc-" + uniqueSuffix()
		tenantCreatedOutput, err := kubectlAs(tenantIdentity,
			serviceFixtureJSON(fixtureNamespace, tenantServiceName), "create", "-f", "-", "-o", "json")
		Expect(err).NotTo(HaveOccurred(),
			"the tenant must create an ordinary Service in %s:\n%s", fixtureNamespace, tenantCreatedOutput)
		tenantService := &unstructured.Unstructured{}
		Expect(tenantService.UnmarshalJSON([]byte(tenantCreatedOutput))).To(Succeed())
		tenantServiceUID, _, err := unstructured.NestedString(tenantService.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(tenantServiceUID).NotTo(BeEmpty())

		By("binding the installed Role to the probe with a temporary RoleBinding")
		testBindingName := "svc-rbac-it-" + uniqueSuffix()
		testBinding := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "RoleBinding",
			"metadata":   map[string]any{"name": testBindingName, "namespace": operatorNamespace},
			"roleRef": map[string]any{
				"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": roleName,
			},
			"subjects": []any{map[string]any{
				"kind": "ServiceAccount", "name": probeName, "namespace": fixtureNamespace,
			}},
		}}
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "rolebinding", testBindingName, "-n", operatorNamespace,
				"--ignore-not-found=true", "--wait=false")
			return err
		})
		testBindingOutput, err := kubectl(toJSON(testBinding), "create", "-f", "-")
		Expect(err).NotTo(HaveOccurred(), testBindingOutput)
		Eventually(func() bool {
			allowed, _ := subjectAccessReview(probeIdentity, operatorNamespace, "", "services", "", "create")
			return allowed
		}, networkingCommandWait, 250*time.Millisecond).Should(BeTrue(),
			"the probe must gain Service create once the temporary RoleBinding exists")

		By("requiring the probe's granted mutations and no reads in the managed namespace")
		allowedReview(probeIdentity, operatorNamespace, "create", "")
		allowedReview(probeIdentity, operatorNamespace, "patch", "")
		allowedReview(probeIdentity, operatorNamespace, "delete", "")
		for _, verb := range []string{"get", "list", "watch", "update", "deletecollection"} {
			denied(probeIdentity, operatorNamespace, verb, "")
		}
		denied(probeIdentity, operatorNamespace, "patch", "status")
		denied(probeIdentity, operatorNamespace, "update", "status")

		By("creating, patching and deleting a Service as the probe")
		probeServiceName := "probe-svc-" + uniqueSuffix()
		// Registered before the create so a persisted-but-unreported Service
		// cannot leak into the managed namespace.
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "service", probeServiceName, "-n", operatorNamespace,
				"--ignore-not-found=true", "--wait=false")
			return err
		})
		probeCreatedOutput, err := kubectlAs(probeIdentity,
			serviceFixtureJSON(operatorNamespace, probeServiceName), "create", "-f", "-", "-o", "json")
		Expect(err).NotTo(HaveOccurred(),
			"the probe must create a Service through the installed Role:\n%s", probeCreatedOutput)
		probeService := &unstructured.Unstructured{}
		Expect(probeService.UnmarshalJSON([]byte(probeCreatedOutput))).To(Succeed())
		probeUID, _, err := unstructured.NestedString(probeService.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(probeUID).NotTo(BeEmpty())

		probeClient := impersonatedCoreClient(probeIdentity)
		_, err = probeClient.CoreV1().Services(operatorNamespace).Patch(
			context.Background(), probeServiceName, types.MergePatchType, []byte(patchBytes), metav1.PatchOptions{})
		Expect(err).NotTo(HaveOccurred(), "the probe must patch its Service through the installed Role")

		By("verifying the probe's patch independently because the Role grants no reads")
		verifyOutput, err := kubectlOut("", "get", "service", probeServiceName, "-n", operatorNamespace, "-o", "json")
		Expect(err).NotTo(HaveOccurred(), verifyOutput)
		verified := &unstructured.Unstructured{}
		Expect(verified.UnmarshalJSON([]byte(verifyOutput))).To(Succeed())
		verifiedUID, _, err := unstructured.NestedString(verified.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		Expect(verifiedUID).To(Equal(probeUID))
		verifiedValue, foundAnnotation, err := unstructured.NestedString(
			verified.Object, "metadata", "annotations", patchAnnotation)
		Expect(err).NotTo(HaveOccurred())
		Expect(foundAnnotation).To(BeTrue(), "the patched Service must carry %s: %s", patchAnnotation, verifyOutput)
		Expect(verifiedValue).To(Equal("true"))

		err = probeClient.CoreV1().Services(operatorNamespace).Delete(
			context.Background(), probeServiceName, metav1.DeleteOptions{})
		Expect(err).NotTo(HaveOccurred(), "the probe must delete its Service through the installed Role")
		Eventually(func(g Gomega) {
			absent, err := kubectlOut("", "get", "service", probeServiceName, "-n", operatorNamespace,
				"--ignore-not-found=true", "-o", "name")
			g.Expect(err).NotTo(HaveOccurred(), absent)
			g.Expect(absent).To(BeEmpty())
		}, readyTimeout, time.Second).Should(Succeed())

		By("denying the probe every Service operation outside the managed namespace")
		for _, verb := range allVerbs {
			denied(probeIdentity, fixtureNamespace, verb, "")
		}
		denied(probeIdentity, fixtureNamespace, "patch", "status")
		denied(probeIdentity, fixtureNamespace, "update", "status")
		probeDeniedName := "probe-denied-" + uniqueSuffix()
		expectCreateForbidden(probeIdentity, fixtureNamespace, probeDeniedName)
		_, err = probeClient.CoreV1().Services(fixtureNamespace).Patch(
			context.Background(), tenantServiceName, types.MergePatchType, []byte(patchBytes), metav1.PatchOptions{})
		expectMutationForbidden(err, probeIdentity, "patch", fixtureNamespace)
		err = probeClient.CoreV1().Services(fixtureNamespace).Delete(
			context.Background(), tenantServiceName, metav1.DeleteOptions{})
		expectMutationForbidden(err, probeIdentity, "delete", fixtureNamespace)

		By("denying the tenant every Service operation in the managed namespace")
		for _, verb := range allVerbs {
			denied(tenantIdentity, operatorNamespace, verb, "")
		}
		controlName := "tenant-control-" + uniqueSuffix()
		// Registered before the create so the control Service cannot leak
		// into the managed namespace on a failed create response.
		DeferCleanup(func() error {
			_, err := kubectl("", "delete", "service", controlName, "-n", operatorNamespace,
				"--ignore-not-found=true", "--wait=false")
			return err
		})
		controlJSON := serviceFixtureJSON(operatorNamespace, controlName)
		controlOutput, err := kubectlOut(controlJSON, "create", "-f", "-", "-o", "json")
		Expect(err).NotTo(HaveOccurred(), controlOutput)
		control := &unstructured.Unstructured{}
		Expect(control.UnmarshalJSON([]byte(controlOutput))).To(Succeed())
		controlUID, _, err := unstructured.NestedString(control.Object, "metadata", "uid")
		Expect(err).NotTo(HaveOccurred())
		tenantDeniedName := "tenant-denied-" + uniqueSuffix()
		expectCreateForbidden(tenantIdentity, operatorNamespace, tenantDeniedName)
		tenantClient := impersonatedCoreClient(tenantIdentity)
		_, err = tenantClient.CoreV1().Services(operatorNamespace).Patch(
			context.Background(), controlName, types.MergePatchType, []byte(patchBytes), metav1.PatchOptions{})
		expectMutationForbidden(err, tenantIdentity, "patch", operatorNamespace)
		err = tenantClient.CoreV1().Services(operatorNamespace).Delete(
			context.Background(), controlName, metav1.DeleteOptions{})
		expectMutationForbidden(err, tenantIdentity, "delete", operatorNamespace)

		By("verifying the denial targets are unchanged and the denied creates left nothing")
		for _, check := range []struct{ namespace, name, uid string }{
			{fixtureNamespace, tenantServiceName, tenantServiceUID},
			{operatorNamespace, controlName, controlUID},
		} {
			checkOutput, err := kubectlOut("", "get", "service", check.name, "-n", check.namespace, "-o", "json")
			Expect(err).NotTo(HaveOccurred(), checkOutput)
			current := &unstructured.Unstructured{}
			Expect(current.UnmarshalJSON([]byte(checkOutput))).To(Succeed())
			currentUID, _, err := unstructured.NestedString(current.Object, "metadata", "uid")
			Expect(err).NotTo(HaveOccurred())
			Expect(currentUID).To(Equal(check.uid), "%s/%s must keep its UID", check.namespace, check.name)
			Expect(current.GetDeletionTimestamp()).To(BeNil(),
				"%s/%s must not be marked for deletion", check.namespace, check.name)
			annotations := current.GetAnnotations()
			Expect(annotations).NotTo(HaveKey(patchAnnotation),
				"a denied patch must not reach %s/%s", check.namespace, check.name)
		}
		for _, left := range []struct{ namespace, name string }{
			{fixtureNamespace, probeDeniedName},
			{operatorNamespace, tenantDeniedName},
		} {
			absentOutput, err := kubectlOut("", "get", "service", left.name, "-n", left.namespace,
				"--ignore-not-found=true", "-o", "name")
			Expect(err).NotTo(HaveOccurred(), absentOutput)
			Expect(absentOutput).To(BeEmpty(), "a denied create must leave no object in %s", left.namespace)
		}

		By("removing the temporary RoleBinding and verifying the probe loses the mutations")
		removeOutput, err := kubectl("", "delete", "rolebinding", testBindingName, "-n", operatorNamespace)
		Expect(err).NotTo(HaveOccurred(), removeOutput)
		Eventually(func() bool {
			allowed, _ := subjectAccessReview(probeIdentity, operatorNamespace, "", "services", "", "create")
			return allowed
		}, networkingCommandWait, 250*time.Millisecond).Should(BeFalse(),
			"the probe must lose Service create once the temporary RoleBinding is gone")
		expectCreateForbidden(probeIdentity, operatorNamespace, "probe-revoked-"+uniqueSuffix())
	})
})
