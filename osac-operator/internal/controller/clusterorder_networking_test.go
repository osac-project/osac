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
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	hypershiftipnet "github.com/openshift/hypershift/api/util/ipnet"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type failDNSHoldReleaseOnceClient struct {
	client.Client
	attachmentName string
	failed         bool
}

type externalIPReadyThenNotReadyClient struct {
	client.Client
	externalIPLists int
}

var _ = Describe("ClusterOrder DNS publication identity", func() {
	It("recovers a legacy ingress base domain from ConsoleURL", func() {
		order := &v1alpha1.ClusterOrder{Status: v1alpha1.ClusterOrderStatus{
			ConsoleURL: "https://console-openshift-console.apps.cluster.example.test",
		}}
		Expect(clusterEndpointDNSBaseDomainFromStatus(order)).To(Equal("example.test"))
	})
})

func (c *externalIPReadyThenNotReadyClient) List(
	ctx context.Context, list client.ObjectList, options ...client.ListOption,
) error {
	if err := c.Client.List(ctx, list, options...); err != nil {
		return err
	}
	if ips, ok := list.(*v1alpha1.ExternalIPList); ok {
		c.externalIPLists++
		if c.externalIPLists == 2 {
			for i := range ips.Items {
				ips.Items[i].Status.Conditions = []metav1.Condition{{
					Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionFalse,
					Reason: "ProviderUnavailable", LastTransitionTime: metav1.Now(),
				}}
			}
		}
	}
	return nil
}

func (c *failDNSHoldReleaseOnceClient) Patch(
	ctx context.Context,
	obj client.Object,
	patch client.Patch,
	options ...client.PatchOption,
) error {
	if !c.failed {
		attachment, ok := obj.(*v1alpha1.ExternalIPAttachment)
		if ok && attachment.Name == c.attachmentName {
			keepsDNSHold := false
			for _, finalizer := range attachment.Finalizers {
				if finalizer == clusterEndpointDNSFinalizer {
					keepsDNSHold = true
					break
				}
			}
			if !keepsDNSHold {
				c.failed = true
				return fmt.Errorf("simulated DNS hold release failure")
			}
		}
	}
	return c.Client.Patch(ctx, obj, patch, options...)
}

var _ = Describe("ClusterOrder marker-aware endpoint DNS", func() {
	It("recognizes rejected BIND launch data as a pre-write failure", func() {
		job := &v1alpha1.NetworkJobStatus{
			Attempt: 1, State: v1alpha1.NetworkJobStateFailed,
			Message: endpointDNSInvalidInputPrewriteRejection,
		}
		Expect(endpointDNSPublishRejectedBeforeWrite(job)).To(BeTrue())

		job.Attempt = 2
		Expect(endpointDNSPublishRejectedBeforeWrite(job)).To(BeFalse(),
			"a later failed attempt could follow a partial DNS write")
	})

	var h *netHarness
	var r *ClusterOrderReconciler
	var order *v1alpha1.ClusterOrder
	var attachment *v1alpha1.ExternalIPAttachment
	var hc *hypershiftv1beta1.HostedCluster
	var fakeClock *clocktesting.FakeClock

	const initTask = "initialize_public_dns_api"
	const publishTask = "publish_public_dns_api"
	const revokeTask = "remove_public_dns_api"

	step := func() bool {
		GinkgoHelper()
		ready, _, _, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		return ready
	}
	cleanup := func() {
		GinkgoHelper()
		_, err := r.cleanupMarkerDNSEndpoint(ctx, order, order.Status.APIDNS)
		Expect(err).NotTo(HaveOccurred())
	}
	held := func() bool {
		GinkgoHelper()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		for _, finalizer := range attachment.Finalizers {
			if finalizer == clusterEndpointDNSFinalizer {
				return true
			}
		}
		return false
	}
	finish := func(task, proof string, failed bool, mutate func(map[string]any)) {
		GinkgoHelper()
		vars := h.aap.latest(task, "none").vars["dns_endpoint"].(map[string]any)
		result := map[string]any{"kind": vars["kind"], "operation": vars["operation"],
			"generation": vars["generation"], "attempt_id": vars["attempt_id"], "status": proof}
		if mutate != nil {
			mutate(result)
		}
		status := "successful"
		artifacts := map[string]any{"osac_result": map[string]any{"dns_endpoint": result}}
		if failed {
			status = "failed"
			artifacts = map[string]any{
				"osac_dns_rejection": result,
				"osac_error":         map[string]any{"message": "unsupported domain", "retryable": false},
			}
		}
		raw, err := json.Marshal(artifacts)
		Expect(err).NotTo(HaveOccurred())
		h.aap.finish(task, "none", status, string(raw))
	}
	restart := func() {
		GinkgoHelper()
		r = &ClusterOrderReconciler{Client: k8sClient, apiReader: k8sClient, NetworkingNamespace: h.ns,
			Engine: networktask.New(k8sClient, k8sClient, h.aap, networktask.Config{
				TemplatePrefix: "osac", Organization: "osac", ProvisioningEnabled: true,
			}).WithClock(fakeClock)}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(order), order)).To(Succeed())
	}
	BeforeEach(func() {
		h = newNetHarness(true)
		fakeClock = clocktesting.NewFakeClock(time.Now())
		order = createClusterOrderForIngress(h, "marker-order", "unused")
		order.Annotations = map[string]string{networktask.TenantAnnotation: "test-tenant"}
		order.Spec.SupportsAutomaticCaaSEndpoints = true
		Expect(k8sClient.Update(ctx, order)).To(Succeed())
		id := order.Labels[osacClusterOrderIDLabel]
		labels := map[string]string{autoCreatedLabel: labelValueTrue, autoCreatedForLabel: id,
			autoCreatedEndpointLabel: "api", autoCreatedKindLabel: autoCreatedKindCluster, osacExternalIPIDLabel: "marker-ip"}
		annotations := map[string]string{networktask.TenantAnnotation: "test-tenant", ownerReferenceAnnotation: id}
		ip := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{Name: "marker-ip", Namespace: h.ns,
			Labels: labels, Annotations: annotations}, Spec: v1alpha1.ExternalIPSpec{Pool: "test-pool"}}
		Expect(k8sClient.Create(ctx, ip)).To(Succeed())
		ready := []metav1.Condition{{Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now()}}
		ip.Status.Address, ip.Status.Conditions = "203.0.113.71", ready
		Expect(k8sClient.Status().Update(ctx, ip)).To(Succeed())
		attachment = &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{Name: "marker-attach", Namespace: h.ns,
			Labels: labels, Annotations: annotations, Finalizers: []string{"test.provider/finalizer"}},
			Spec: v1alpha1.ExternalIPAttachmentSpec{ExternalIP: "marker-ip", Cluster: &id,
				TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointAPI)}}
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		attachment.Status.Conditions = ready
		Expect(k8sClient.Status().Update(ctx, attachment)).To(Succeed())
		hc = &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{Name: order.Name}}
		hc.Spec.DNS.BaseDomain = "example.test"
		restart()
		r.MarkerAwareEndpointDNS = true
	})

	It("reserves DNS without persisting provisional cluster readiness", func() {
		order.Status.Phase = v1alpha1.ClusterOrderPhaseProgressing
		Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())

		// Provisioning can tentatively set Ready before the endpoint gate
		// runs. Observe the API state after reservation, without that gate.
		order.Status.Phase = v1alpha1.ClusterOrderPhaseReady
		order.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
		Expect(step()).To(BeFalse())
		Expect(order.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))

		persisted := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(order), persisted)).To(Succeed())
		Expect(persisted.Status.APIDNS).NotTo(BeNil())
		Expect(persisted.Status.APIDNS.Phase).To(Equal(dnsReserved))
		Expect(persisted.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
		Expect(apimeta.FindStatusCondition(persisted.Status.Conditions, v1alpha1.ConditionProgressing)).To(BeNil())
	})

	It("persists activation across restart and cancels publication without waiting to revoke", func() {
		Expect(step()).To(BeFalse())
		Expect(order.Status.APIDNS.Generation).To(Equal(int64(1)))
		Expect(h.aap.tasks("")).To(BeEmpty())
		restart()
		Expect(step()).To(BeFalse())
		Expect(held()).To(BeTrue())
		Expect(step()).To(BeFalse())
		attempt := order.Status.APIDNS.AttemptID
		Expect(attempt).NotTo(BeEmpty())
		restart()
		Expect(step()).To(BeFalse())
		Expect(h.aap.tasks("")).To(Equal([]string{initTask + "/none"}))
		Expect(order.Status.APIDNS.AttemptID).To(Equal(attempt))
		finish(initTask, "active", false, nil)
		Expect(step()).To(BeFalse())
		restart()
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsActive))
		Expect(step()).To(BeFalse())
		Expect(h.aap.latest(publishTask, "none").vars["external_ip"]).To(HaveKeyWithValue("address", "203.0.113.71"))

		cleanup()
		cleanup()
		Expect(h.aap.cancelledJobs()).To(ContainElement(h.aap.latest(publishTask, "none").id))
		Expect(h.aap.latest(revokeTask, "none").vars).NotTo(HaveKey("external_ip"))
		finish(revokeTask, "cleanup_verified", false, func(result map[string]any) { result["attempt_id"] = attempt })
		cleanup()
		Expect(held()).To(BeTrue())
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsDeleting))
		fakeClock.Step(31 * time.Minute)
		cleanup()
		h.aap.succeed(revokeTask, "none")
		cleanup()
		Expect(held()).To(BeTrue(), "a successful job without verification still holds the address")
		fakeClock.Step(31 * time.Minute)
		cleanup()
		finish(revokeTask, "cleanup_verified", false, nil)
		cleanup()
		Expect(held()).To(BeTrue(), "proof is persisted before release")
		cleanup()
		Expect(held()).To(BeFalse())
	})

	DescribeTable("holds bootstrap ingress DNS through endpoint deletion", func(withAttachment bool) {
		apiIP := &v1alpha1.ExternalIP{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "marker-ip"}, apiIP)).To(Succeed())
		ingress := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Namespace: h.ns, Name: "bootstrap", Labels: apiIP.Labels, Annotations: apiIP.Annotations,
		}, Spec: apiIP.Spec}
		ingress.Labels[autoCreatedEndpointLabel] = autoCreatedEndpointIngress
		ingress.Labels[osacExternalIPIDLabel] = "bootstrap"
		Expect(k8sClient.Create(ctx, ingress)).To(Succeed())
		ingress.Status = apiIP.Status
		Expect(k8sClient.Status().Update(ctx, ingress)).To(Succeed())
		bootstrap := func() bool {
			GinkgoHelper()
			ready, _, _, err := r.publishClusterIngressBootstrapDNS(ctx, order, hc)
			Expect(err).NotTo(HaveOccurred())
			return ready
		}
		for range 3 {
			Expect(bootstrap()).To(BeFalse())
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingress), ingress)).To(Succeed())
		Expect(ingress.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer))
		finish("initialize_public_dns_ingress", "active", false, nil)
		Expect(bootstrap()).To(BeFalse())
		Expect(bootstrap()).To(BeFalse())
		finish(publishPublicDNSIngressTask, "published", false, nil)
		Expect(bootstrap()).To(BeFalse())
		Expect(bootstrap()).To(BeTrue())
		ready, _, _, err := r.publishClusterIngressEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(order.Status.ConsoleURL).To(BeEmpty())

		var deleting client.Object = ingress
		if withAttachment {
			ingressAttachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
				Namespace: h.ns, Name: "bootstrap-attachment", Labels: ingress.Labels, Annotations: ingress.Annotations,
			}, Spec: v1alpha1.ExternalIPAttachmentSpec{
				ExternalIP: "bootstrap", Cluster: ptr.To(order.Labels[osacClusterOrderIDLabel]),
				TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointIngress),
			}}
			Expect(k8sClient.Create(ctx, ingressAttachment)).To(Succeed())
			ingressAttachment.Status.Conditions = ingress.Status.Conditions
			Expect(k8sClient.Status().Update(ctx, ingressAttachment)).To(Succeed())
			ready, _, _, err := r.publishClusterIngressEndpointDNS(ctx, order, hc)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse(), "the attachment must be checkpointed before adding its hold")
			restart()
			Expect(order.Status.IngressDNS.AttachmentUID).To(Equal(string(ingressAttachment.UID)))
			ready, _, _, err = r.publishClusterIngressEndpointDNS(ctx, order, hc)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeTrue())
			Expect(order.Status.ConsoleURL).NotTo(BeEmpty())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressAttachment), ingressAttachment)).To(Succeed())
			ingressAttachment.Status.Conditions = nil
			Expect(k8sClient.Status().Update(ctx, ingressAttachment)).To(Succeed())
			ready, _, _, err = r.publishClusterIngressEndpointDNS(ctx, order, hc)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(order.Status.ConsoleURL).To(BeEmpty(), "the console URL must not outlive attachment readiness")
			deleting = ingressAttachment
		}
		// A pass where final ingress publication cannot run at all, for
		// example because the HostedCluster vanished, must also drop the URL.
		order.Status.ConsoleURL = "https://console.example.test"
		Expect(r.reconcileClusterEndpointLifecycle(ctx, order, nil, true)).To(Succeed())
		Expect(order.Status.ConsoleURL).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, deleting)).To(Succeed())
		for range 2 {
			handled, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeTrue())
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(deleting), deleting)).To(Succeed())
		Expect(deleting.GetFinalizers()).To(ContainElement(clusterEndpointDNSFinalizer))
		finish(removePublicDNSIngressTask, "cleanup_verified", false, nil)
		for range 2 {
			handled, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeTrue())
		}
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(deleting), deleting))).To(BeTrue())
		if withAttachment {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingress), ingress)).To(Succeed())
			Expect(bootstrap()).To(BeFalse())
			Expect(order.Status.IngressDNS.Predecessor).To(Equal(int64(1)))
			Expect(order.Status.IngressDNS.Generation).To(Equal(int64(2)))
			Expect(bootstrap()).To(BeFalse())
			Expect(bootstrap()).To(BeFalse())
			vars := h.aap.latest("activate_replacement_public_dns_ingress", "none").vars["dns_endpoint"].(map[string]any)
			Expect(vars).To(HaveKeyWithValue("predecessor_generation", float64(1)))
		}
	},
		Entry("before the attachment exists", false),
		Entry("after pinning an attachment on the same ExternalIP", true),
	)

	It("keeps previously published endpoints on the legacy path when marker mode is enabled", func() {
		order.Status.Jobs = []v1alpha1.NetworkJobStatus{
			{Task: publishPublicDNSAPITask, Manager: v1alpha1.NetworkJobManagerNone, State: v1alpha1.NetworkJobStateSucceeded},
			{Task: publishPublicDNSIngressTask, Manager: v1alpha1.NetworkJobManagerNone, State: v1alpha1.NetworkJobStateSucceeded},
		}
		setEndpointDNSInputAddress(order, publishPublicDNSAPITask, "203.0.113.71")
		ready, _, _, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(order.Status.APIDNS).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())

		order.Status.ConsoleURL = "https://console.example.test"
		Expect(r.reconcileClusterEndpointLifecycle(ctx, order, nil, true)).To(Succeed())
		Expect(order.Status.ConsoleURL).To(Equal("https://console.example.test"))
		Expect(order.Status.IngressDNS).To(BeNil())
	})

	It("revokes before first dispatch and persists proof before releasing the exact hold", func() {
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(held()).To(BeTrue())
		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		reconcileDelete := func() {
			handled, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeTrue())
		}
		reconcileDelete()
		Expect(step()).To(BeFalse())
		reconcileDelete()
		Expect(h.aap.tasks("")).To(Equal([]string{revokeTask + "/none"}))
		finish(revokeTask, "cleanup_verified", false, nil)
		reconcileDelete()
		Expect(held()).To(BeTrue())
		restart()
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsVerified))
		reconcileDelete()
		Expect(held()).To(BeFalse())
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsReleased))
		Expect(order.Status.APIDNS.ActivationConfirmed).To(BeFalse())
	})

	It("revokes a reservation whose attachment disappeared before the hold was installed", func() {
		Expect(step()).To(BeFalse())
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsReserved))
		Expect(held()).To(BeFalse())
		Expect(h.aap.tasks("")).To(BeEmpty())

		replacement := &v1alpha1.ExternalIPAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: attachment.Name, Namespace: attachment.Namespace,
				Labels: attachment.Labels, Annotations: attachment.Annotations},
			Spec: attachment.Spec,
		}
		conditions := attachment.Status.Conditions
		attachment.Finalizers = nil
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		restart()
		reconcileDelete := func() {
			GinkgoHelper()
			handled, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeTrue())
		}
		reconcileDelete()
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsDeleting))

		Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
		replacement.Status.Conditions = conditions
		Expect(k8sClient.Status().Update(ctx, replacement)).To(Succeed())
		reconcileDelete()
		Expect(h.aap.tasks("")).To(Equal([]string{revokeTask + "/none"}))
		finish(revokeTask, "cleanup_verified", false, nil)
		reconcileDelete()
		reconcileDelete()
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsReleased))
		ready, reason, message, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(reason).To(Equal(endpointReasonDNSPublishFailed))
		Expect(message).To(ContainSubstring("fresh cluster name"))
		Expect(h.aap.tasks("")).To(Equal([]string{revokeTask + "/none"}))
	})

	It("advances only a released and activated predecessor", func() {
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		finish(initTask, "active", false, nil)
		Expect(step()).To(BeFalse())
		cleanup()
		cleanup()
		oldAttempt := h.aap.latest(revokeTask, "none").vars["dns_endpoint"].(map[string]any)["attempt_id"]
		finish(revokeTask, "cleanup_verified", false, nil)
		cleanup()
		Expect(step()).To(BeFalse())
		Expect(held()).To(BeTrue())
		Expect(h.aap.tasks("")).NotTo(ContainElement("activate_replacement_public_dns_api/none"))
		// A concurrent order update conflicts with the Released status write
		// but does not prevent removal of the attachment's DNS hold.
		latest := order.DeepCopy()
		latest.Annotations["test.example/release-conflict"] = "true"
		Expect(k8sClient.Update(ctx, latest)).To(Succeed())
		_, err := r.cleanupMarkerDNSEndpoint(ctx, order, order.Status.APIDNS)
		Expect(apierrors.IsConflict(err)).To(BeTrue())
		Expect(held()).To(BeFalse())

		replacement := &v1alpha1.ExternalIPAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: attachment.Name, Namespace: attachment.Namespace,
				Labels: attachment.Labels, Annotations: attachment.Annotations},
			Spec: attachment.Spec, Status: attachment.Status,
		}
		attachment.Finalizers = nil
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		restart()
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsVerified))
		handled, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsReleased))
		Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
		replacement.Status.Conditions = attachment.Status.Conditions
		Expect(k8sClient.Status().Update(ctx, replacement)).To(Succeed())
		attachment = replacement
		Expect(step()).To(BeFalse())
		Expect(order.Status.APIDNS.Generation).To(Equal(int64(2)))
		Expect(order.Status.APIDNS.AttachmentUID).To(Equal(string(replacement.UID)))
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		vars := h.aap.latest("activate_replacement_public_dns_api", "none").vars["dns_endpoint"].(map[string]any)
		Expect(vars).To(HaveKeyWithValue("predecessor_generation", float64(1)))
		cleanup()
		cleanup()
		finish(revokeTask, "cleanup_verified", false, func(result map[string]any) {
			result["generation"], result["attempt_id"] = 1, oldAttempt
		})
		cleanup()
		Expect(held()).To(BeTrue())
	})

	It("does not claim a marker for a custom HostedCluster name", func() {
		hc.Name = "custom"
		Expect(step()).To(BeFalse())
		Expect(order.Status.APIDNS).To(BeNil())
		Expect(held()).To(BeFalse())
		Expect(h.aap.tasks("")).To(BeEmpty())
	})

	It("starts revocation on order deletion even when launch lookup finds nothing", func() {
		order.Finalizers = []string{osacFinalizer}
		Expect(k8sClient.Update(ctx, order)).To(Succeed())
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		launch := h.aap.latest(initTask, "none")
		h.aap.mu.Lock()
		delete(h.aap.jobs, launch.id)
		delete(h.aap.jobLabel, launch.id)
		h.aap.mu.Unlock()
		// AAP received the request but the response and label lookup are lost.
		order.Status.Jobs[0].JobID = ""
		Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())
		Expect(k8sClient.Delete(ctx, order)).To(Succeed())
		restart()

		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(order)}
		for range 2 {
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(h.aap.tasks("")).To(Equal([]string{initTask + "/none", revokeTask + "/none"}))
		Expect(held()).To(BeTrue())
		Expect(k8sClient.Get(ctx, req.NamespacedName, order)).To(Succeed())
		Expect(order.Status.APIDNS.Phase).To(Equal(dnsDeleting))
	})

	DescribeTable("checks initialization before revoking without waiting for AAP",
		func(rejected, recoverByLabel bool, readFailures int) {
			order.Finalizers = []string{osacFinalizer}
			Expect(k8sClient.Update(ctx, order)).To(Succeed())
			Expect(step()).To(BeFalse())
			Expect(step()).To(BeFalse())
			Expect(step()).To(BeFalse())
			initAttempt := order.Status.APIDNS.AttemptID
			Expect(order.Status.APIDNS.FirstInitAttemptID).To(Equal(initAttempt))
			if rejected {
				finish(initTask, "pre_write_rejected", true, nil)
			}
			if recoverByLabel {
				// Lose the launch response, but leave the job discoverable by label.
				order.Status.Jobs[0].JobID = ""
				Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())
			}
			jobID := h.aap.latest(initTask, "none").id
			h.aap.mu.Lock()
			h.aap.readFailures[jobID] = readFailures
			h.aap.mu.Unlock()
			Expect(k8sClient.Delete(ctx, order)).To(Succeed())
			restart()

			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(order)}
			for range 2 {
				_, err := r.Reconcile(ctx, req)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(k8sClient.Get(ctx, req.NamespacedName, order)).To(Succeed())
			Expect(held()).To(BeTrue(), "the checkpoint must be persisted before releasing the hold")
			if rejected && readFailures < 2 {
				Expect(order.Status.APIDNS.Phase).To(Equal(dnsRejected))
				Expect(h.aap.tasks("")).To(Equal([]string{initTask + "/none"}))
				cleanup()
				Expect(held()).To(BeFalse())
			} else {
				Expect(order.Status.APIDNS.Phase).To(Equal(dnsDeleting))
				Expect(h.aap.tasks("")).To(Equal([]string{initTask + "/none", revokeTask + "/none"}))
			}
			h.aap.mu.Lock()
			remainingFailures := h.aap.readFailures[jobID]
			h.aap.mu.Unlock()
			Expect(remainingFailures).To(Equal(max(0, readFailures-2)))
			if rejected && readFailures >= 2 {
				revokeAttempt := order.Status.APIDNS.AttemptID
				Expect(revokeAttempt).NotTo(Equal(initAttempt))
				Expect(order.Status.APIDNS.FirstInitPreWriteRejected).To(BeFalse())

				// A later reconcile can see the rejection, but revoke may
				// already have written a marker using its own attempt ID.
				h.aap.mu.Lock()
				h.aap.readFailures[jobID] = 0
				h.aap.mu.Unlock()
				cleanup()
				restart()
				Expect(order.Status.APIDNS.FirstInitAttemptID).To(Equal(initAttempt))
				Expect(order.Status.APIDNS.FirstInitPreWriteRejected).To(BeTrue())
				Expect(order.Status.APIDNS.AttemptID).To(Equal(revokeAttempt))
				Expect(order.Status.APIDNS.Phase).To(Equal(dnsDeleting))
				Expect(held()).To(BeTrue())

				finish(revokeTask, "cleanup_verified", false, nil)
				cleanup()
				cleanup()
				Expect(held()).To(BeFalse())
			}
		},
		Entry("uses an already failed job's rejection after label recovery", true, true, 0),
		Entry("retries a transient read after label recovery", true, true, 1),
		Entry("retries a transient read of a recorded job", true, false, 1),
		Entry("revokes after two unsuccessful reads following label recovery", true, true, 3),
		Entry("revokes after two unsuccessful reads", true, false, 3),
		Entry("does not wait for a running job after label recovery", false, true, 0),
	)

	DescribeTable("reports provider failures instead of waiting for API endpoint DNS",
		func(failAttachment bool) {
			condition := metav1.Condition{Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionFalse,
				Reason: v1alpha1.ReasonFailed, Message: "provider rejected the endpoint", LastTransitionTime: metav1.Now()}
			if failAttachment {
				attachment.Status.Conditions = []metav1.Condition{condition}
				Expect(k8sClient.Status().Update(ctx, attachment)).To(Succeed())
			} else {
				ip := &v1alpha1.ExternalIP{}
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "marker-ip"}, ip)).To(Succeed())
				ip.Status.Conditions = []metav1.Condition{condition}
				Expect(k8sClient.Status().Update(ctx, ip)).To(Succeed())
				Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
			}
			ready, reason, message, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(reason).To(Equal(endpointReasonExternalAccessFailed))
			Expect(message).To(Equal(condition.Message))
			Expect(order.Status.APIDNS).To(BeNil())
		},
		Entry("when the attachment fails", true),
		Entry("when the address fails before an attachment exists", false),
	)

	DescribeTable("checks the console hostname before reserving API DNS", func(extra int) {
		// Each domain label is valid and both marker owners still fit.
		max := 253 - len("console-openshift-console.apps.") - len(hc.Name) - 1
		length := max + extra
		hc.Spec.DNS.BaseDomain = strings.Repeat("a.", (length-1)/2) + strings.Repeat("a", 1+(length-1)%2) + "."
		ready, reason, message, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		if extra == 0 {
			Expect(reason).To(Equal(endpointReasonProgressing))
			Expect(order.Status.APIDNS).NotTo(BeNil())
		} else {
			Expect(reason).To(Equal(endpointReasonDNSPublishFailed))
			Expect(message).To(ContainSubstring("base domain is too long"))
			Expect(order.Status.APIDNS).To(BeNil())
		}
		Expect(held()).To(BeFalse())
		Expect(h.aap.tasks("")).To(BeEmpty())
	},
		Entry("allows a 253-character console hostname", 0),
		Entry("rejects a 254-character console hostname", 1),
	)

	It("fails closed when the automatic attachment is not provably owned", func() {
		attachment.Annotations[ownerReferenceAnnotation] = "another-cluster"
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		_, reason, _, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).To(MatchError(ContainSubstring("cannot prove ownership of the automatic api attachment")))
		Expect(reason).To(Equal(endpointReasonProgressing))
		Expect(order.Status.APIDNS).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())

		// The referenced ExternalIP is checked with the same ownership rules.
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		attachment.Annotations[ownerReferenceAnnotation] = order.Labels[osacClusterOrderIDLabel]
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		ip := &v1alpha1.ExternalIP{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "marker-ip"}, ip)).To(Succeed())
		ip.Annotations[ownerReferenceAnnotation] = "another-cluster"
		Expect(k8sClient.Update(ctx, ip)).To(Succeed())
		_, _, _, err = r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).To(MatchError(ContainSubstring("cannot prove ownership of the automatic api address")))
		Expect(order.Status.APIDNS).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())
	})

	It("fails closed when the DNS hold vanished after a launch was authorized", func() {
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(order.Status.APIDNS.AttemptID).NotTo(BeEmpty())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		attachment.Finalizers = []string{"test.provider/finalizer"}
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		ready, reason, _, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(reason).To(Equal(endpointReasonDNSPublishFailed))
		launches := len(h.aap.tasks(""))
		Expect(launches).To(Equal(1), "no new job may launch while the hold is missing")
	})

	It("rejects a predecessor this order did not activate", func() {
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		finish(initTask, "active", false, nil)
		cleanup()
		cleanup()
		finish(revokeTask, "cleanup_verified", false, nil)
		cleanup()
		cleanup()
		Expect(held()).To(BeFalse())
		// Recreate the attachment with a new UID, then simulate a checkpoint
		// whose revocation was verified but whose activation cannot be
		// attributed to this order.
		replacement := &v1alpha1.ExternalIPAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: attachment.Name, Namespace: attachment.Namespace,
				Labels: attachment.Labels, Annotations: attachment.Annotations},
			Spec: attachment.Spec, Status: attachment.Status,
		}
		attachment.Finalizers = nil
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		Expect(k8sClient.Create(ctx, replacement)).To(Succeed())
		replacement.Status.Conditions = attachment.Status.Conditions
		Expect(k8sClient.Status().Update(ctx, replacement)).To(Succeed())
		order.Status.APIDNS.ActivationConfirmed = false
		Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())
		restart()
		ready, reason, _, err := r.publishClusterAPIEndpointDNS(ctx, order, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(reason).To(Equal(endpointReasonDNSPublishFailed))
		Expect(order.Status.APIDNS.Phase).NotTo(Equal(dnsActive))
		Expect(h.aap.tasks("")).NotTo(ContainElement("activate_replacement_public_dns_api/none"))
	})

	It("refuses to clean up another order's DNS checkpoint", func() {
		Expect(step()).To(BeFalse())
		Expect(step()).To(BeFalse())
		order.Status.APIDNS.OrderUID = "unknown-order"
		Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())
		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		_, _, err := r.reconcileDeletingAutomaticEndpointDNS(ctx, order)
		Expect(err).To(MatchError(ContainSubstring("cannot prove ownership of the persisted api DNS endpoint")))
		Expect(h.aap.tasks("")).NotTo(ContainElement(revokeTask + "/none"))
	})

	DescribeTable("releases without revocation only for a sole first-init rejection",
		func(lost bool) {
			Expect(step()).To(BeFalse())
			Expect(step()).To(BeFalse())
			Expect(step()).To(BeFalse())
			initial := order.Status.APIDNS.AttemptID
			if lost {
				launch := h.aap.latest(initTask, "none")
				h.aap.mu.Lock()
				delete(h.aap.jobs, launch.id)
				delete(h.aap.jobLabel, launch.id)
				h.aap.mu.Unlock()
				order.Status.Jobs[0].JobID = ""
				Expect(k8sClient.Status().Update(ctx, order)).To(Succeed())
				restart()
				Expect(step()).To(BeFalse())
				fakeClock.Step(networktask.LostLaunchTimeout + time.Second)
				Expect(step()).To(BeFalse())
				Expect(step()).To(BeFalse())
				Expect(order.Status.APIDNS.AttemptID).NotTo(Equal(initial))
			}
			finish(initTask, "pre_write_rejected", true, nil)
			Expect(step()).To(BeFalse())
			restart()
			cleanup()
			Expect(held()).To(Equal(lost))
			if lost {
				cleanup()
				Expect(h.aap.tasks("")).To(ContainElement(revokeTask + "/none"))
			} else {
				Expect(h.aap.tasks("")).NotTo(ContainElement(revokeTask + "/none"))
			}
		},
		Entry("when no other launch was possible", false),
		Entry("when an earlier launch was lost", true),
	)
})

var _ = Describe("ClusterOrder networking lifecycle", func() {
	It("uses the in-hub kube-apiserver Service FQDN and frontend port for guest API access", func() {
		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "guest", Namespace: "hosted"},
			Status: hypershiftv1beta1.HostedClusterStatus{
				ControlPlaneEndpoint: hypershiftv1beta1.APIEndpoint{Port: 6443},
			},
		}
		service := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver", Namespace: hostedControlPlaneNamespace(hc)},
			Spec: corev1.ServiceSpec{
				Type:  corev1.ServiceTypeLoadBalancer,
				Ports: []corev1.ServicePort{{Port: 6443}},
			},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
				Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.44"}},
			}},
		}

		server, ready := serviceNetworkAPIServerURL(hc, service)
		Expect(ready).To(BeTrue())
		Expect(server).To(Equal("https://kube-apiserver.hosted-guest.svc:6443"))
	})

	It("passes the in-hub kube-apiserver Service FQDN to the guest ingress job", func() {
		h := newNetHarness(true)
		vn := h.readyVirtualNetwork("ingress-job-vn", false)
		subnet := h.readySubnet("ingress-job-subnet", vn.Name, false, testPlan)
		subnet.Labels[osacSubnetIDLabel] = "ingress-job-subnet-api-id"
		Expect(k8sClient.Update(ctx, subnet)).To(Succeed())
		prefix, err := netip.ParsePrefix(subnet.Status.IPAM.LBVIPIPv4CIDRs[0])
		Expect(err).NotTo(HaveOccurred())
		instance := &v1alpha1.ClusterOrder{
			ObjectMeta: h.meta(kindClusterOrder, "ingress-job"),
			Spec: v1alpha1.ClusterOrderSpec{
				TemplateID:              "test",
				NetworkAttachment:       &v1alpha1.ClusterNetworkAttachment{SubnetRef: "ingress-job-subnet-api-id"},
				IngressAllocatedAddress: prefix.Addr().String(),
			},
		}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())

		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "guest", Namespace: "hosted"},
			Status: hypershiftv1beta1.HostedClusterStatus{
				ControlPlaneEndpoint: hypershiftv1beta1.APIEndpoint{Port: 6443},
			},
		}
		namespace := hostedControlPlaneNamespace(hc)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
		apiService := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver", Namespace: namespace},
			Spec: corev1.ServiceSpec{
				Type:  corev1.ServiceTypeLoadBalancer,
				Ports: []corev1.ServicePort{{Port: 6443}},
			},
		}
		Expect(k8sClient.Create(ctx, apiService)).To(Succeed())
		apiService.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "192.0.2.44"}}
		Expect(k8sClient.Status().Update(ctx, apiService)).To(Succeed())

		reconciler := &ClusterOrderReconciler{Client: k8sClient, NetworkingNamespace: h.ns, Engine: h.engine}
		configured, err := reconciler.reconcileClusterGuestIngress(ctx, instance, hc, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(configured).To(BeFalse())
		launch := h.aap.latest("configure_guest_ingress", "none")
		Expect(launch.vars["hosted_control_plane_api_server_url"]).To(Equal(
			"https://kube-apiserver." + namespace + ".svc:6443"))
	})

	It("uses the configured AAP prefix for cluster endpoint jobs", func() {
		h := newNetHarness(true)
		h.engine = networktask.New(k8sClient, k8sClient, h.aap, networktask.Config{
			TemplatePrefix: "tenant-osac", Organization: "osac", ProvisioningEnabled: true,
		})
		instance := createClusterOrderForIngress(h, "endpoint-template-prefix", "unused-subnet")
		reconciler := &ClusterOrderReconciler{Client: k8sClient, Engine: h.engine}

		_, err := reconciler.runClusterEndpointJob(ctx, instance, "publish_public_dns_api",
			map[string]any{"cluster_order": map[string]any{"id": "cluster-1"}}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(h.aap.latest("publish_public_dns_api", "none").template).To(Equal("tenant-osac-cluster-endpoints"))
	})

	It("waits for service-network kubeconfig data but reports malformed data", func() {
		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "workload", Name: "guest"},
			Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
				{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
				{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
			}},
		}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "workload-guest", Name: serviceNetworkKubeconfig}}
		r := &ClusterOrderReconciler{Client: fake.NewClientBuilder().WithObjects(secret).Build()}
		guest, ready, usable, err := r.guestClusterClient(ctx, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(guest).To(BeNil())
		Expect(ready).To(BeFalse())
		Expect(usable).To(BeFalse())

		Expect(r.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		secret.Data = map[string][]byte{"kubeconfig": []byte("not a kubeconfig")}
		Expect(r.Update(ctx, secret)).To(Succeed())
		_, _, _, err = r.guestClusterClient(ctx, hc)
		Expect(err).To(MatchError(ContainSubstring("parse HostedControlPlane service-network kubeconfig")))
	})

	It("classifies guest API transport failures as not usable", func() {
		Expect(isGuestAPITransportError(&url.Error{Op: "Get", URL: "https://guest.example.test", Err: fmt.Errorf("connection refused")})).To(BeTrue())
		Expect(isGuestAPITransportError(context.DeadlineExceeded)).To(BeTrue())
		Expect(isGuestAPITransportError(fmt.Errorf("permission denied"))).To(BeFalse())
	})

	It("treats transient guest API Service lookup failures as progressing", func() {
		for _, scenario := range []struct {
			name       string
			requestErr error
			cancel     bool
			wantErr    string
		}{
			{name: "service unavailable", requestErr: apierrors.NewServiceUnavailable("temporarily unavailable")},
			{name: "request timeout", requestErr: apierrors.NewTimeoutError("request timed out", 1)},
			{name: "transport failure", requestErr: &url.Error{
				Op: "Get", URL: "https://guest.example.test", Err: fmt.Errorf("connection reset"),
			}},
			{name: "client request deadline", requestErr: context.DeadlineExceeded},
			{name: "caller cancellation", requestErr: context.Canceled, cancel: true, wantErr: context.Canceled.Error()},
			{name: "other API error", requestErr: fmt.Errorf("permission denied"), wantErr: "get guest external-ingress Service"},
		} {
			By(scenario.name)
			guestClient := k8sfake.NewSimpleClientset()
			guestClient.PrependReactor("get", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, scenario.requestErr
			})
			requestContext := context.Background()
			if scenario.cancel {
				var cancel context.CancelFunc
				requestContext, cancel = context.WithCancel(requestContext)
				cancel()
			}

			address, err := guestIngressServiceAddress(requestContext, guestClient)
			Expect(address).To(BeEmpty())
			if scenario.wantErr == "" {
				Expect(err).NotTo(HaveOccurred())
			} else if scenario.cancel {
				Expect(err).To(MatchError(context.Canceled))
			} else {
				Expect(err).To(MatchError(ContainSubstring(scenario.wantErr)))
			}
		}
	})

	It("reports disabled provisioning without launching endpoint jobs", func() {
		h := newNetHarness(false)
		instance := &v1alpha1.ClusterOrder{}
		reconciler := &ClusterOrderReconciler{Engine: h.engine}

		Expect(reconciler.reconcileClusterEndpointLifecycle(ctx, instance, nil, true)).To(Succeed())
		condition := apimeta.FindStatusCondition(instance.Status.Conditions, string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		Expect(condition.Reason).To(Equal(endpointReasonProvisioningDisabled))
		Expect(h.aap.tasks("")).To(BeEmpty())
	})

	It("reaches Ready in disabled mode without the endpoint gate or a networking job", func() {
		h := newNetHarness(false)
		const clusterID = "disabled-continuity-cluster"
		instance := &v1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				Name:      crdTestName("disabled-continuity"),
				Namespace: h.ns,
				Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
			},
			Spec: v1alpha1.ClusterOrderSpec{
				TemplateID:                     standardCaaSTemplateID,
				SupportsAutomaticCaaSEndpoints: true,
				NodeRequests: []v1alpha1.NodeRequest{{
					NodeSet:       "worker",
					NumberOfNodes: 1,
					BareMetal:     &v1alpha1.BareMetalNodeSpec{InstanceType: "worker"},
				}},
			},
		}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, instance) })
		// Status subresources are dropped on Create; persist the ready worker
		// summary and the succeeded provisioning job that precede this reconcile.
		instance.Status = v1alpha1.ClusterOrderStatus{
			Phase:          v1alpha1.ClusterOrderPhaseProgressing,
			DesiredWorkers: ptr.To(int32(1)),
			CurrentWorkers: ptr.To(int32(1)),
			ReadyWorkers:   ptr.To(int32(1)),
			ProvisioningJobs: []v1alpha1.JobStatus{{
				Type:      v1alpha1.JobTypeProvision,
				State:     v1alpha1.JobStateSucceeded,
				Timestamp: metav1.Now(),
			}},
		}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())

		nodePool := readyClusterOrderNodePool("worker", 1)
		nodePool.ObjectMeta = metav1.ObjectMeta{
			Name:      crdTestName("disabled-continuity-worker"),
			Namespace: h.ns,
			Labels: map[string]string{
				agentNodeSetLabel:         "worker",
				agentInstanceTypeLabel:    "worker",
				osacClusterOrderNameLabel: instance.Name,
			},
		}
		Expect(k8sClient.Create(ctx, &nodePool)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &nodePool) })
		status := nodePool.DeepCopy()
		status.Status = readyClusterOrderNodePool("worker", 1).Status
		Expect(k8sClient.Status().Update(ctx, status)).To(Succeed())

		// A ready HostedCluster without a published controlPlaneEndpoint: the
		// disabled endpoint lifecycle must not wait for management publication.
		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "disabled-continuity-hosted", Namespace: h.ns},
			Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
				{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
				{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
				{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
				{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
			}},
		}
		reconciler := &ClusterOrderReconciler{
			Client:                        k8sClient,
			apiReader:                     k8sClient,
			Engine:                        h.engine,
			NetworkingProvisioningEnabled: false,
			ClustersClient: &mockClustersClient{
				getResponse: privatev1.ClustersGetResponse_builder{
					Object: privatev1.Cluster_builder{
						Id: clusterID,
						Spec: privatev1.ClusterSpec_builder{
							AutoExternalIpAttachment: ptr.To(true),
						}.Build(),
					}.Build(),
				}.Build(),
			},
			ProvisioningProvider: noopProvisioningProvider{},
			MaxJobHistory:        10,
			StatusPollInterval:   time.Second,
		}

		Expect(reconciler.handleHostedClusterWithClusterLookup(ctx, instance, hc, nil)).To(Succeed())
		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
		Expect(instance.IsStatusConditionTrue(v1alpha1.ConditionClusterAvailable)).To(BeTrue())
		endpoints := apimeta.FindStatusCondition(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(endpoints).NotTo(BeNil())
		Expect(endpoints.Status).To(Equal(metav1.ConditionTrue))
		Expect(endpoints.Reason).To(Equal(endpointReasonProvisioningDisabled))
		publication := apimeta.FindStatusCondition(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
		Expect(publication).NotTo(BeNil())
		Expect(publication.Status).To(Equal(metav1.ConditionFalse),
			"disabled readiness must not depend on management publication")
		Expect(instance.Status.Jobs).To(BeEmpty())
		Expect(h.aap.tasks("")).To(BeEmpty(), "disabled mode must launch no networking job")

		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		stored := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), stored)).To(Succeed())
		Expect(stored.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
		storedEndpoints := apimeta.FindStatusCondition(stored.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(storedEndpoints).NotTo(BeNil())
		Expect(storedEndpoints.Reason).To(Equal(endpointReasonProvisioningDisabled))
	})

	It("waits for the HostedCluster before checking required automatic access", func() {
		h := newNetHarness(true)
		instance := &v1alpha1.ClusterOrder{}
		reconciler := &ClusterOrderReconciler{Engine: h.engine}

		Expect(reconciler.reconcileClusterEndpointLifecycle(ctx, instance, nil, false)).To(Succeed())
		condition := apimeta.FindStatusCondition(instance.Status.Conditions, string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Reason).To(Equal(endpointReasonProgressing))
		Expect(h.aap.tasks("")).To(BeEmpty())
	})

	It("does not treat an unresolved CaaS Fulfillment Cluster as a legacy order", func() {
		for _, scenario := range []struct {
			name   string
			client automaticClustersGetter
		}{
			{name: "client is unset"},
			{
				name: "Fulfillment returns NotFound",
				client: &mockClustersClient{
					getError: status.Error(codes.NotFound, "cluster not found"),
				},
			},
		} {
			By(scenario.name)
			h := newNetHarness(true)
			instance := &v1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "unresolved-caas-cluster",
					Namespace: h.ns,
					Labels:    map[string]string{osacClusterOrderIDLabel: "caas-cluster-id"},
					Annotations: map[string]string{
						osacAPIEndpointAnnotation:     "192.0.2.10",
						osacIngressEndpointAnnotation: "192.0.2.11",
					},
				},
				Spec: v1alpha1.ClusterOrderSpec{
					TemplateID:                     standardCaaSTemplateID,
					SupportsAutomaticCaaSEndpoints: true,
				},
				Status: v1alpha1.ClusterOrderStatus{
					Phase: v1alpha1.ClusterOrderPhaseProgressing,
				},
			}
			hc := &hypershiftv1beta1.HostedCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "hosted-caas", Namespace: h.ns},
				Status: hypershiftv1beta1.HostedClusterStatus{Conditions: []metav1.Condition{
					{Type: string(hypershiftv1beta1.KubeAPIServerAvailable), Status: metav1.ConditionTrue},
					{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
					{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
					{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
				}},
			}
			reconciler := &ClusterOrderReconciler{
				Client: k8sClient, apiReader: k8sClient, Engine: h.engine,
				ClustersClient: scenario.client, StatusPollInterval: time.Second,
			}

			Expect(reconciler.handleHostedCluster(ctx, instance, hc)).To(Succeed())
			Expect(instance.Status.ApiEndpoint).To(BeEmpty(),
				"an unresolved Cluster must not select annotation-backed endpoint discovery")
			Expect(instance.Status.IngressEndpoint).To(BeEmpty())
			endpointCondition := apimeta.FindStatusCondition(instance.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionEndpointsReady))
			Expect(endpointCondition).NotTo(BeNil())
			Expect(endpointCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing),
				"CaaS readiness remains gated until automatic endpoint access is confirmed")
		}
	})

	It("validates the Fulfillment-assigned ingress address against recorded Subnet IPAM", func() {
		subnet := &v1alpha1.Subnet{
			Spec: v1alpha1.SubnetSpec{IPv4CIDR: "10.0.0.0/24"},
			Status: v1alpha1.SubnetStatus{IPAM: &v1alpha1.SubnetIPAM{
				GatewayIPv4:    "10.0.0.1",
				LBVIPIPv4CIDRs: []string{"10.0.0.192/26"},
			}},
		}
		Expect(validateCommittedClusterIngressAddress("10.0.0.193", subnet)).To(Succeed())
		Expect(validateCommittedClusterIngressAddress("10.0.0.1", subnet)).To(HaveOccurred())
		Expect(validateCommittedClusterIngressAddress("10.0.0.64", subnet)).To(HaveOccurred())
		Expect(validateCommittedClusterIngressAddress("10.0.0.193/32", subnet)).To(HaveOccurred())
	})

	It("requires the ClusterOrder, Subnet, and VirtualNetwork to share a tenant", func() {
		h := newNetHarness(true)
		vn := h.readyVirtualNetwork("tenant-vn", false)
		subnet := h.readySubnet("tenant-subnet", "tenant-vn", false, testPlan)
		subnet.Labels[osacSubnetIDLabel] = "tenant-subnet-api-id"
		Expect(k8sClient.Update(ctx, subnet)).To(Succeed())
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{networktask.TenantAnnotation: "tenant-a"},
		}}
		reconciler := &ClusterOrderReconciler{Client: k8sClient, NetworkingNamespace: h.ns}

		_, gotVN, err := reconciler.clusterEndpointSubnet(ctx, instanceWithSubnet(instance, "tenant-subnet-api-id"))
		Expect(err).NotTo(HaveOccurred())
		Expect(gotVN.Name).To(Equal(vn.Name))

		vn.Annotations[networktask.TenantAnnotation] = "tenant-b"
		Expect(k8sClient.Update(ctx, vn)).To(Succeed())
		_, _, err = reconciler.clusterEndpointSubnet(ctx, instanceWithSubnet(instance, subnet.Name))
		Expect(err).To(HaveOccurred())
		Expect(isClusterEndpointTenantMismatch(err)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("must belong to the same tenant"))

		mismatchedInstance := instanceWithSubnet(instance, subnet.Name)
		configured, err := reconciler.reconcileClusterGuestIngress(ctx, mismatchedInstance, nil, nil, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(configured).To(BeFalse())
		condition := apimeta.FindStatusCondition(mismatchedInstance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Reason).To(Equal(endpointReasonExternalAccessFailed))
		Expect(condition.Message).To(ContainSubstring("must belong to the same tenant"))
	})

	It("resolves the legacy tenant default subnet reference", func() {
		h := newNetHarness(true)
		vn := h.readyVirtualNetwork("legacy-default-vn", false)
		subnet := h.readySubnet("legacy-default-subnet", "legacy-default-vn", false, testPlan)
		subnet.Labels["osac.openshift.io/default"] = labelValueTrue
		Expect(k8sClient.Update(ctx, subnet)).To(Succeed())
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{networktask.TenantAnnotation: "tenant-a"},
		}}
		reconciler := &ClusterOrderReconciler{Client: k8sClient, NetworkingNamespace: h.ns}

		gotSubnet, gotVN, err := reconciler.clusterEndpointSubnet(ctx,
			instanceWithSubnet(instance, "default-ipv4"))
		Expect(err).NotTo(HaveOccurred())
		Expect(gotSubnet).NotTo(BeNil())
		Expect(gotSubnet.Name).To(Equal(subnet.Name))
		Expect(gotVN).NotTo(BeNil())
		Expect(gotVN.Name).To(Equal(vn.Name))
	})

	It("reports endpoint tenant mismatches as a management failure", func() {
		h := newNetHarness(true)
		vn := h.readyVirtualNetwork("tenant-check-vn", false)
		subnet := h.readySubnet("tenant-check-subnet", "tenant-check-vn", false, testPlan)
		vn.Annotations[networktask.TenantAnnotation] = "tenant-b"
		Expect(k8sClient.Update(ctx, vn)).To(Succeed())
		subnet.Annotations[networktask.TenantAnnotation] = "tenant-a"
		Expect(k8sClient.Update(ctx, subnet)).To(Succeed())

		_, podNetwork, err := net.ParseCIDR("10.128.0.0/14")
		Expect(err).NotTo(HaveOccurred())
		_, serviceNetwork, err := net.ParseCIDR("172.31.0.0/16")
		Expect(err).NotTo(HaveOccurred())
		instance := &v1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
				networktask.TenantAnnotation: "tenant-a",
			}},
			Spec: v1alpha1.ClusterOrderSpec{
				NetworkAttachment: &v1alpha1.ClusterNetworkAttachment{SubnetRef: subnet.Name},
			},
		}
		hc := &hypershiftv1beta1.HostedCluster{Spec: hypershiftv1beta1.HostedClusterSpec{
			Networking: hypershiftv1beta1.ClusterNetworking{
				ClusterNetwork: []hypershiftv1beta1.ClusterNetworkEntry{{CIDR: hypershiftipnet.IPNet(*podNetwork)}},
				ServiceNetwork: []hypershiftv1beta1.ServiceNetworkEntry{{CIDR: hypershiftipnet.IPNet(*serviceNetwork)}},
			},
		}}
		reconciler := &ClusterOrderReconciler{Client: k8sClient, NetworkingNamespace: h.ns}

		_, check, err := reconciler.managementClusterCIDRs(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(check.ready).To(BeFalse())
		Expect(check.reason).To(Equal(managementPublicationFailed))
		Expect(check.message).To(ContainSubstring("must belong to the same tenant"))
	})

	It("waits for the automatic ExternalIP and attachment before publishing an endpoint", func() {
		h := newNetHarness(true)
		clusterID := "2f5d7294-6ca8-473a-8a7f-919acdeb5712"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "endpoint-ready-order",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
		}}
		ip := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name: "endpoint-api-eip", Namespace: h.ns,
			Labels: map[string]string{
				osacExternalIPIDLabel:    "endpoint-api-eip",
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "pool"}}
		Expect(k8sClient.Create(ctx, ip)).To(Succeed())
		ip.Status.Address = "203.0.113.10"
		ip.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, ip)).To(Succeed())
		reconciler := &ClusterOrderReconciler{Client: k8sClient, NetworkingNamespace: h.ns}

		ready, address, failure, err := reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(ready).To(BeFalse())
		Expect(address).To(Equal("203.0.113.10"))

		attachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
			Name: "endpoint-api-eipa", Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
			Finalizers: []string{"test.provider/finalizer"},
		}, Spec: v1alpha1.ExternalIPAttachmentSpec{
			ExternalIP: "endpoint-api-eip", Cluster: ptr.To(clusterID),
			TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointAPI),
		}}
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		attachment.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, attachment)).To(Succeed())

		ready, address, failure, err = reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(ready).To(BeTrue())
		Expect(address).To(Equal("203.0.113.10"))

		reconciler.Client = &externalIPReadyThenNotReadyClient{Client: k8sClient}
		ready, address, failure, err = reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(ready).To(BeFalse(), "a second ExternalIP read that is no longer Ready must fail closed")
		Expect(address).To(Equal("203.0.113.10"))
		reconciler.Client = k8sClient

		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		Expect(attachment.DeletionTimestamp.IsZero()).To(BeFalse())
		ready, address, failure, err = reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(ready).To(BeFalse())
		Expect(address).To(BeEmpty(), "a deleting attachment must not republish DNS")
		attachment.Finalizers = nil
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
	})

	It("publishes ingress bootstrap DNS from the reserved ExternalIP before an attachment exists", func() {
		h := newNetHarness(true)
		clusterID := "07d97e19-702b-4daf-ad5c-16e299dce748"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-bootstrap-dns",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
			Annotations: map[string]string{
				networktask.TenantAnnotation: "tenant-a",
			},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			NetworkAttachment:              &v1alpha1.ClusterNetworkAttachment{SubnetRef: "subnet-id"},
			SupportsAutomaticCaaSEndpoints: true,
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
		instance.SetClusterReferenceNamespace("ingress-bootstrap-workload")

		ingressIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-bootstrap-eip",
			Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointIngress,
			},
			Annotations: map[string]string{
				ownerReferenceAnnotation:     clusterID,
				networktask.TenantAnnotation: "tenant-a",
			},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "ingress-bootstrap-pool"}}
		Expect(k8sClient.Create(ctx, ingressIP)).To(Succeed())
		ingressIP.Status = v1alpha1.ExternalIPStatus{
			Address: "203.0.113.46",
			Conditions: []metav1.Condition{{
				Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
				Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
			}},
		}
		Expect(k8sClient.Status().Update(ctx, ingressIP)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "ingress-bootstrap-hosted"},
			Spec:       hypershiftv1beta1.HostedClusterSpec{DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"}},
		}
		reconciler := &ClusterOrderReconciler{
			Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns,
		}
		// The engine also writes status after launching. Read the object from the
		// API inside the launch to prove the identity was persisted before AAP
		// could start the publish task.
		h.aap.onLaunch = func(launch netLaunch) {
			if launch.vars["task"] != "publish_public_dns_ingress" {
				return
			}
			atLaunch := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), atLaunch)).To(Succeed())
			Expect(atLaunch.Status.IngressDNSHostedClusterName).To(Equal(hc.Name),
				"the HostedCluster name must be persisted before the publish job starts")
			Expect(atLaunch.Status.IngressDNSBaseDomain).To(Equal(hc.Spec.DNS.BaseDomain),
				"the base domain must be persisted before the publish job starts")
		}

		ready, reason, _, err := reconciler.publishClusterIngressBootstrapDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(reason).To(Equal(endpointReasonProgressing))
		storedIP := &v1alpha1.ExternalIP{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), storedIP)).To(Succeed())
		Expect(storedIP.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
			"the ExternalIP must remain allocated while its bootstrap DNS record exists")
		Expect(h.aap.latest("publish_public_dns_ingress", "none").vars["external_ip"].(map[string]any)[fieldAddress]).
			To(Equal("203.0.113.46"))
		ingressJob := networktask.FindJob(instance.Status.Jobs,
			"publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone)
		Expect(ingressJob).NotTo(BeNil())
		Expect(ingressJob.State).To(Equal(v1alpha1.NetworkJobStateRunning))

		storedIdentity := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), storedIdentity)).To(Succeed())
		Expect(storedIdentity.Status.IngressDNSHostedClusterName).To(Equal(hc.Name),
			"the HostedCluster name must be persisted before the publish job can run")
		Expect(storedIdentity.Status.IngressDNSBaseDomain).To(Equal(hc.Spec.DNS.BaseDomain),
			"the base domain must be persisted before the publish job can run")

		h.aap.succeed("publish_public_dns_ingress", "none")
		ready, reason, _, err = reconciler.publishClusterIngressBootstrapDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(reason).To(Equal(endpointReasonAsExpected))
		Expect(instance.Status.IngressDNSHostedClusterName).To(Equal(hc.Name))
		Expect(instance.Status.ConsoleURL).To(BeEmpty(),
			"bootstrap DNS does not report the guest console endpoint ready")
	})

	It("removes bootstrap ingress DNS before releasing the automatic ExternalIP", func() {
		h := newNetHarness(true)
		clusterID := "7386946d-7084-4aef-96a4-ff941c5ea789"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-bootstrap-cleanup",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
			Annotations: map[string]string{
				networktask.TenantAnnotation: "tenant-a",
			},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			NetworkAttachment:              &v1alpha1.ClusterNetworkAttachment{SubnetRef: "subnet-id"},
			SupportsAutomaticCaaSEndpoints: true,
		}, Status: v1alpha1.ClusterOrderStatus{
			APIURL:                      "https://api.ingress-bootstrap-cleanup.example.test:6443",
			IngressDNSHostedClusterName: "ingress-bootstrap-hosted",
			Jobs: []v1alpha1.NetworkJobStatus{{
				Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "5100",
			}},
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.APIURL = "https://api.ingress-bootstrap-cleanup.example.test:6443"
		instance.Status.IngressDNSHostedClusterName = "ingress-bootstrap-hosted"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{{
			Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
			State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "5100",
		}}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		storedOrder := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), storedOrder)).To(Succeed())
		Expect(networktask.FindJob(storedOrder.Status.Jobs,
			"publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone)).NotTo(BeNil())
		Expect(networktask.FindJob(storedOrder.Status.Jobs,
			"publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone).State).
			To(Equal(v1alpha1.NetworkJobStateSucceeded))
		ingressIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-bootstrap-cleanup-eip",
			Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointIngress,
			},
			Annotations: map[string]string{
				ownerReferenceAnnotation:     clusterID,
				networktask.TenantAnnotation: "tenant-a",
			},
			Finalizers: []string{clusterEndpointDNSFinalizer},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "ingress-bootstrap-pool"}}
		Expect(k8sClient.Create(ctx, ingressIP)).To(Succeed())
		h.aap.mu.Lock()
		h.aap.jobs[5100] = &aap.Job{ID: 5100, Status: "successful"}
		h.aap.mu.Unlock()
		Expect(k8sClient.Delete(ctx, ingressIP)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), ingressIP)).To(Succeed())
		Expect(ingressIP.DeletionTimestamp.IsZero()).To(BeFalse())

		reconciler := &ClusterOrderReconciler{
			Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns,
			StatusPollInterval: time.Second,
		}
		handled, result, err := reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{"remove_public_dns_ingress/none"}))
		heldIP := &v1alpha1.ExternalIP{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), heldIP)).To(Succeed())
		Expect(heldIP.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
			"the ExternalIP remains held while DNS removal is pending")

		h.aap.succeed("remove_public_dns_ingress", "none")
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		latestIP := &v1alpha1.ExternalIP{}
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), latestIP)
		if err == nil {
			Expect(latestIP.Finalizers).NotTo(ContainElement(clusterEndpointDNSFinalizer))
		} else {
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}
	})

	It("keeps the ingress ExternalIP hold when a publish finishes after the removal", func() {
		h := newNetHarness(true)
		clusterID := "b7a0e1f4-6c2d-4d8a-9f3e-2d6c8a4b1e57"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-late-publish",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
			Annotations: map[string]string{
				networktask.TenantAnnotation: "tenant-a",
			},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			NetworkAttachment:              &v1alpha1.ClusterNetworkAttachment{SubnetRef: "subnet-id"},
			SupportsAutomaticCaaSEndpoints: true,
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.APIURL = "https://api.ingress-late-publish.example.test:6443"
		instance.Status.IngressDNSHostedClusterName = "ingress-late-hosted"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{{
			Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
			State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "5100",
		}}
		instance.Status.EndpointDNSInputAddresses = map[string]string{
			"publish_public_dns_ingress": "192.0.2.10",
		}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		ingressIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-late-publish-eip",
			Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointIngress,
			},
			Annotations: map[string]string{
				ownerReferenceAnnotation:     clusterID,
				networktask.TenantAnnotation: "tenant-a",
			},
			Finalizers: []string{clusterEndpointDNSFinalizer},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "ingress-late-pool"}}
		Expect(k8sClient.Create(ctx, ingressIP)).To(Succeed())
		h.aap.mu.Lock()
		h.aap.jobs[5100] = &aap.Job{ID: 5100, Status: "successful"}
		h.aap.jobLabel[5100] = "osac-publish_public_dns_ingress-none-" + clusterID + "-1"
		h.aap.mu.Unlock()
		Expect(k8sClient.Delete(ctx, ingressIP)).To(Succeed())

		reconciler := &ClusterOrderReconciler{
			Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns,
			StatusPollInterval: time.Second,
		}
		held := func() bool {
			current := &v1alpha1.ExternalIP{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), current); err != nil {
				return false
			}
			for _, finalizer := range current.Finalizers {
				if finalizer == clusterEndpointDNSFinalizer {
					return true
				}
			}
			return false
		}

		handled, _, err := reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{"remove_public_dns_ingress/none"}))
		Expect(held()).To(BeTrue(), "the ExternalIP remains held while DNS removal is pending")

		// A duplicate publish of the same attempt finishes after the removal
		// started and rewrites the record the cleanup deleted.
		h.aap.finishJob(5100, "successful")
		h.aap.succeed("remove_public_dns_ingress", "none")
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(held()).To(BeTrue(), "a publish that finished after the removal keeps the hold")
		Expect(networktask.FindJob(instance.Status.Jobs, "remove_public_dns_ingress",
			v1alpha1.NetworkJobManagerNone).State).To(Equal(v1alpha1.NetworkJobStateRetrying))

		// The removal runs again and the hold is released only after the later
		// removal started after the last publish finished.
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{
			"remove_public_dns_ingress/none", "remove_public_dns_ingress/none"}))
		h.aap.succeed("remove_public_dns_ingress", "none")
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(held()).To(BeFalse(), "the hold is released after a clean removal")
	})

	It("keeps the ingress ExternalIP hold when a late-visible publish ends between the scans", func() {
		h := newNetHarness(true)
		clusterID := "4a6c9ea1-8f3b-4c50-9d24-7e1b0f5a2c13"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-late-visible-publish",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
			Annotations: map[string]string{
				networktask.TenantAnnotation: "tenant-a",
			},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			NetworkAttachment:              &v1alpha1.ClusterNetworkAttachment{SubnetRef: "subnet-id"},
			SupportsAutomaticCaaSEndpoints: true,
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.APIURL = "https://api.ingress-late-visible-publish.example.test:6443"
		instance.Status.IngressDNSHostedClusterName = "ingress-late-visible-hosted"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{{
			Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
			State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "5100",
		}}
		instance.Status.EndpointDNSInputAddresses = map[string]string{
			"publish_public_dns_ingress": "192.0.2.11",
		}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		ingressIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name:      "ingress-late-visible-publish-eip",
			Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointIngress,
			},
			Annotations: map[string]string{
				ownerReferenceAnnotation:     clusterID,
				networktask.TenantAnnotation: "tenant-a",
			},
			Finalizers: []string{clusterEndpointDNSFinalizer},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "ingress-late-visible-pool"}}
		Expect(k8sClient.Create(ctx, ingressIP)).To(Succeed())
		label := "osac-publish_public_dns_ingress-none-" + clusterID + "-1"
		h.aap.mu.Lock()
		h.aap.jobs[5100] = &aap.Job{ID: 5100, Status: "successful"}
		h.aap.jobLabel[5100] = label
		// A duplicate of the same attempt that AAP only exposes to the label
		// listing after four scans, so the first timing check misses it.
		h.aap.jobs[7000] = &aap.Job{ID: 7000, Status: "running"}
		h.aap.jobLabel[7000] = label
		h.aap.skipListings[7000] = 4
		h.aap.mu.Unlock()
		Expect(k8sClient.Delete(ctx, ingressIP)).To(Succeed())

		reconciler := &ClusterOrderReconciler{
			Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns,
			StatusPollInterval: time.Second,
		}
		held := func() bool {
			current := &v1alpha1.ExternalIP{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(ingressIP), current); err != nil {
				return false
			}
			for _, finalizer := range current.Finalizers {
				if finalizer == clusterEndpointDNSFinalizer {
					return true
				}
			}
			return false
		}

		handled, _, err := reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		h.aap.succeed("remove_public_dns_ingress", "none")
		h.aap.finishJob(7000, "successful")

		// The duplicate becomes visible only at the final scan, after every
		// earlier timing check and cancellation scan skipped it. Its finish is
		// later than the removal start, so the removal must run again.
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(held()).To(BeTrue(), "a late-visible publish that finished after the removal keeps the hold")
		Expect(networktask.FindJob(instance.Status.Jobs, "remove_public_dns_ingress",
			v1alpha1.NetworkJobManagerNone).State).To(Equal(v1alpha1.NetworkJobStateRetrying))

		// The second removal starts after the duplicate finished, so the next
		// clean check releases the hold.
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{
			"remove_public_dns_ingress/none", "remove_public_dns_ingress/none"}))
		h.aap.succeed("remove_public_dns_ingress", "none")
		handled, _, err = reconciler.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(held()).To(BeFalse(), "the hold is released after a removal that started later")
	})

	It("publishes the API URL with the HostedCluster API port", func() {
		h := newNetHarness(true)
		clusterID := "3f4bba29-e7ec-4d98-b810-1c4dd4a6e221"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "api-url-order",
			Namespace: h.ns,
			Labels:    map[string]string{osacClusterOrderIDLabel: clusterID},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			SupportsAutomaticCaaSEndpoints: true,
		}}
		apiIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name: "api-url-eip", Namespace: h.ns,
			Labels: map[string]string{
				osacExternalIPIDLabel:    "api-url-eip",
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "api-url-pool"}}
		attachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
			Name: "api-url-eipa", Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
		}, Spec: v1alpha1.ExternalIPAttachmentSpec{
			ExternalIP: "api-url-eip", Cluster: ptr.To(clusterID),
			TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointAPI),
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		Expect(k8sClient.Create(ctx, apiIP)).To(Succeed())
		apiIP.Status.Address = "203.0.113.10"
		apiIP.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, apiIP)).To(Succeed())
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		attachment.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, attachment)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "api-url-cluster"},
			Spec: hypershiftv1beta1.HostedClusterSpec{
				DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"},
			},
			Status: hypershiftv1beta1.HostedClusterStatus{
				ControlPlaneEndpoint: hypershiftv1beta1.APIEndpoint{Port: 6443},
			},
		}
		reconciler := &ClusterOrderReconciler{
			Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns,
		}
		apiReady, address, failure, err := reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(apiReady).To(BeTrue())
		Expect(address).To(Equal("203.0.113.10"))

		ready, _, _, err := reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		orderVars := h.aap.latest("publish_public_dns_api", "none").vars["cluster_order"].(map[string]any)
		resource := h.aap.latest("publish_public_dns_api", "none").vars["resource"].(map[string]any)
		Expect(resource["metadata"].(map[string]any)["uid"]).To(Equal(string(instance.UID)))
		clusterReference := orderVars["status"].(map[string]any)["clusterReference"].(map[string]any)
		Expect(clusterReference["hostedClusterName"]).To(Equal(hc.Name))
		Expect(h.aap.latest("publish_public_dns_api", "none").vars["hosted_cluster_name"]).To(Equal(hc.Name))
		latestAttachment := &v1alpha1.ExternalIPAttachment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), latestAttachment)).To(Succeed())
		Expect(latestAttachment.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
			"the attachment must be held before the publish job starts")
		h.aap.succeed("publish_public_dns_api", "none")

		ready, _, _, err = reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(instance.Status.APIURL).To(Equal("https://api.api-url-cluster.example.test:6443"))
	})

	It("holds automatic endpoint addresses until DNS cleanup succeeds", func() {
		h := newNetHarness(true)
		clk := clocktesting.NewFakeClock(time.Now())
		h.engine.WithClock(clk)
		clusterID := "fb4d3d80-65ad-43d2-9fa0-c26c81467f9c"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-order", Namespace: h.ns,
			Labels:      map[string]string{osacClusterOrderIDLabel: clusterID},
			Annotations: map[string]string{tenantAnnotation: "tenant-a"},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			SupportsAutomaticCaaSEndpoints: true,
			ReleaseImage:                   "registry.example.test/ocp/release:4.22.0",
		}, Status: v1alpha1.ClusterOrderStatus{Conditions: []metav1.Condition{{
			Type: registryAccessReadyCondition, Status: metav1.ConditionTrue,
			Reason: "ManagementImagePulled", Message: managementRegistryProbeReadyMessage("registry.example.test/ocp/release:4.22.0"),
		}}}}
		apiIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-eip", Namespace: h.ns,
			Labels: map[string]string{
				osacExternalIPIDLabel:    "dns-hold-eip",
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "dns-hold-pool"}}
		attachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-eipa", Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
			Finalizers: []string{"test.provider/finalizer"},
		}, Spec: v1alpha1.ExternalIPAttachmentSpec{
			ExternalIP: "dns-hold-eip", Cluster: ptr.To(clusterID),
			TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointAPI),
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.Conditions = []metav1.Condition{{
			Type: registryAccessReadyCondition, Status: metav1.ConditionTrue,
			LastTransitionTime: metav1.Now(),
			Reason:             "ManagementImagePulled", Message: managementRegistryProbeReadyMessage("registry.example.test/ocp/release:4.22.0"),
		}}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		Expect(k8sClient.Create(ctx, apiIP)).To(Succeed())
		apiIP.Status = v1alpha1.ExternalIPStatus{
			Address: "203.0.113.44",
			Conditions: []metav1.Condition{{
				Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
				Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
			}},
		}
		Expect(k8sClient.Status().Update(ctx, apiIP)).To(Succeed())
		Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
		attachment.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, attachment)).To(Succeed())
		workloadNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "dns-hold-cluster",
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}}
		Expect(k8sClient.Create(ctx, workloadNamespace)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-cluster", Namespace: workloadNamespace.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		},
			Spec: hypershiftv1beta1.HostedClusterSpec{DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"}},
			Status: hypershiftv1beta1.HostedClusterStatus{
				Conditions: []metav1.Condition{
					{Type: string(hypershiftv1beta1.HostedClusterAvailable), Status: metav1.ConditionTrue},
					{Type: string(hypershiftv1beta1.HostedClusterDegraded), Status: metav1.ConditionFalse},
					{Type: string(hypershiftv1beta1.ClusterVersionSucceeding), Status: metav1.ConditionTrue},
				},
				ControlPlaneEndpoint: hypershiftv1beta1.APIEndpoint{Port: 6443},
			}}
		Expect(k8sClient.Create(ctx, hc)).To(Succeed())
		// The test HostedCluster CRD omits spec.dns, so the API server prunes it
		// on Create. Restore the field on this in-memory object for publication.
		hc.Spec.DNS.BaseDomain = "example.test"
		hc.Status.ControlPlaneEndpoint.Port = 6443
		clustersClient := &mockClustersClient{getError: status.Error(codes.NotFound, "cluster not found")}
		reconciler := &ClusterOrderReconciler{
			Client:                        k8sClient,
			apiReader:                     k8sClient,
			Scheme:                        k8sClient.Scheme(),
			Engine:                        h.engine,
			NetworkingNamespace:           h.ns,
			NetworkingProvisioningEnabled: true,
			ClustersClient:                clustersClient,
			ProvisioningProvider:          noopProvisioningProvider{},
			MaxJobHistory:                 10,
			StatusPollInterval:            time.Second,
		}

		apiReady, address, failure, err := reconciler.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
		Expect(err).NotTo(HaveOccurred())
		Expect(failure).To(BeEmpty())
		Expect(apiReady).To(BeTrue())
		Expect(address).To(Equal("203.0.113.44"))
		ready, _, _, err := reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		Expect(attachment.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer))
		h.aap.succeed("publish_public_dns_api", "none")
		ready, _, _, err = reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(instance.Status.APIURL).To(Equal("https://api.dns-hold-cluster.example.test:6443"))
		Expect(instance.Status.APIDNSHostedClusterName).To(Equal(hc.Name))
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseReady)
		instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse,
			"Cluster is ready", v1alpha1.ReasonAsExpected)
		setClusterEndpointCondition(instance, metav1.ConditionTrue, endpointReasonAsExpected,
			"API DNS records are published")
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		storedOrder := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), storedOrder)).To(Succeed())
		Expect(storedOrder.Status.APIURL).To(Equal("https://api.dns-hold-cluster.example.test:6443"))
		baseDomain, err := reconciler.clusterEndpointDNSBaseDomain(ctx, storedOrder)
		Expect(err).NotTo(HaveOccurred())
		Expect(baseDomain).To(Equal("example.test"))

		Expect(k8sClient.Delete(ctx, attachment)).To(Succeed())
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(h.aap.tasks(clusterID)).To(ContainElement("remove_public_dns_api/none"))
		removeOrderVars := h.aap.latest("remove_public_dns_api", "none").vars["cluster_order"].(map[string]any)
		removeClusterReference := removeOrderVars["status"].(map[string]any)["clusterReference"].(map[string]any)
		Expect(removeClusterReference["hostedClusterName"]).To(Equal(hc.Name))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		Expect(attachment.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(apiIP), &v1alpha1.ExternalIP{})).To(Succeed(),
			"the ExternalIP remains while DNS removal is pending")

		h.aap.finish("remove_public_dns_api", "none", "failed", "")
		result, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		Expect(attachment.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
			"a failed cleanup attempt must retain the DNS hold")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
		Expect(instance.Status.APIURL).To(Equal("https://api.dns-hold-cluster.example.test:6443"),
			"published status remains while DNS cleanup is still failing")
		Expect(instance.Status.APIDNSRecordsPublishedTime).NotTo(BeNil())
		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing),
			"normal reconciliation continues and reports progress while an endpoint attachment is replaced")
		progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
		Expect(progressing).NotTo(BeNil())
		Expect(progressing.Status).To(Equal(metav1.ConditionTrue))

		clk.Step(3 * time.Minute)
		result, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		h.aap.succeed("remove_public_dns_api", "none")
		removeLaunchesBeforeHoldRelease := h.aap.tasks(clusterID)
		reconciler.Client = &failDNSHoldReleaseOnceClient{Client: k8sClient, attachmentName: attachment.Name}
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).To(MatchError(ContainSubstring("simulated DNS hold release failure")))
		Expect(h.aap.tasks(clusterID)).To(Equal(removeLaunchesBeforeHoldRelease),
			"DNS removal has completed, so releasing the hold must not relaunch it")
		latestOrder := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), latestOrder)).To(Succeed())
		Expect(latestOrder.Status.APIDNSHostedClusterName).To(BeEmpty(),
			"the cleared DNS identity must be persisted before the hold release fails")
		removeEntry := networktask.FindJob(latestOrder.Status.Jobs, "remove_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(removeEntry).NotTo(BeNil())
		Expect(removeEntry.State).To(Equal(v1alpha1.NetworkJobStateSucceeded))
		latestOrder.SetClusterReferenceHostedClusterName("dns-hold-recreated-hosted")
		Expect(k8sClient.Status().Update(ctx, latestOrder)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(h.aap.tasks(clusterID)).To(Equal(removeLaunchesBeforeHoldRelease),
			"a retry after hold-release failure must not delete DNS using a replacement HostedCluster name")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)).To(Succeed())
		Expect(attachment.Finalizers).NotTo(ContainElement(clusterEndpointDNSFinalizer))
		Expect(attachment.Finalizers).To(ContainElement("test.provider/finalizer"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(apiIP), &v1alpha1.ExternalIP{})).To(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
		Expect(instance.Status.APIURL).To(BeEmpty())
		Expect(instance.Status.APIDNSRecordsPublishedTime).To(BeNil())
		Expect(instance.Status.APIDNSHostedClusterName).To(BeEmpty(),
			"the cleared DNS identity must be persisted before hold release")
		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseProgressing))
		progressing = apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
		Expect(progressing).NotTo(BeNil())
		Expect(progressing.Status).To(Equal(metav1.ConditionTrue))
		endpointReady := apimeta.FindStatusCondition(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionEndpointsReady))
		Expect(endpointReady).NotTo(BeNil())
		Expect(endpointReady.Status).To(Equal(metav1.ConditionFalse))
		Expect(endpointReady.Reason).To(Equal(endpointReasonProgressing))
		publishEntry := networktask.FindJob(instance.Status.Jobs, "publish_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(publishEntry).NotTo(BeNil())
		Expect(publishEntry.State).To(Equal(v1alpha1.NetworkJobStateCancelled))
		removeEntry = networktask.FindJob(instance.Status.Jobs, "remove_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(removeEntry).NotTo(BeNil())
		Expect(removeEntry.State).To(Equal(v1alpha1.NetworkJobStateSucceeded),
			"completed cleanup must stay terminal until a new publication starts")

		// Keep the old attachment in provider cleanup without rerunning DNS
		// removal or allowing the endpoint lifecycle to recreate it.
		lookupsBeforeProviderWait := clustersClient.getCount
		launchesBeforeWait := h.aap.tasks(clusterID)
		result, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(clustersClient.getCount).To(Equal(lookupsBeforeProviderWait+1),
			"normal ClusterOrder updates must continue while the provider finalizer holds the old attachment")
		Expect(h.aap.tasks(clusterID)).To(Equal(launchesBeforeWait))

		attachment.Finalizers = nil
		Expect(k8sClient.Update(ctx, attachment)).To(Succeed())
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(attachment), attachment)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the provider can now finish deleting the old attachment")
		Expect(k8sClient.Delete(ctx, apiIP)).To(Succeed())

		replacementIP := &v1alpha1.ExternalIP{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-replacement-eip", Namespace: h.ns,
			Labels: map[string]string{
				osacExternalIPIDLabel:    "dns-hold-replacement-eip",
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedKindLabel:     autoCreatedKindCluster,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
		}, Spec: v1alpha1.ExternalIPSpec{Pool: "dns-hold-pool"}}
		Expect(k8sClient.Create(ctx, replacementIP)).To(Succeed())
		replacementIP.Status = v1alpha1.ExternalIPStatus{
			Address: "203.0.113.45",
			Conditions: []metav1.Condition{{
				Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
				Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
			}},
		}
		Expect(k8sClient.Status().Update(ctx, replacementIP)).To(Succeed())
		replacementAttachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-hold-replacement-eipa", Namespace: h.ns,
			Labels: map[string]string{
				autoCreatedLabel:         labelValueTrue,
				autoCreatedForLabel:      clusterID,
				autoCreatedEndpointLabel: autoCreatedEndpointAPI,
			},
			Finalizers: []string{"test.provider/finalizer"},
		}, Spec: v1alpha1.ExternalIPAttachmentSpec{
			ExternalIP: replacementIP.Name, Cluster: ptr.To(clusterID),
			TargetEndpoint: ptr.To(v1alpha1.ExternalIPAttachmentTargetEndpointAPI),
		}}
		Expect(k8sClient.Create(ctx, replacementAttachment)).To(Succeed())
		replacementAttachment.Status.Conditions = []metav1.Condition{{
			Type: v1alpha1.NetworkConditionReady, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReasonSucceeded, LastTransitionTime: metav1.Now(),
		}}
		Expect(k8sClient.Status().Update(ctx, replacementAttachment)).To(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
		hc.Name = "dns-hold-recreated-hosted"
		clk.Step(10 * time.Minute)
		ready, _, _, err = reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		entry := networktask.FindJob(instance.Status.Jobs, "publish_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(entry.Attempt).To(Equal(int32(2)))
		Expect(entry.State).To(Equal(v1alpha1.NetworkJobStateRunning))
		publishedVars := h.aap.latest("publish_public_dns_api", "none").vars["external_ip"].(map[string]any)
		Expect(publishedVars["address"]).To(Equal("203.0.113.45"))
		Expect(h.aap.latest("publish_public_dns_api", "none").vars[fieldHostedClusterName]).To(Equal(hc.Name))
		Expect(h.aap.latest("publish_public_dns_api", "none").vars["hosted_cluster_base_domain"]).To(Equal(hc.Spec.DNS.BaseDomain))
		h.aap.succeed("publish_public_dns_api", "none")
		ready, _, _, err = reconciler.publishClusterAPIEndpointDNS(ctx, instance, hc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(instance.Status.APIURL).To(Equal("https://api.dns-hold-recreated-hosted.example.test:6443"))

		removed, _, err := reconciler.removePublishedClusterDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(BeFalse())
		Expect(h.aap.latest("remove_public_dns_api", "none").vars["hosted_cluster_base_domain"]).To(Equal(hc.Spec.DNS.BaseDomain))
		entry = networktask.FindJob(instance.Status.Jobs, "remove_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(entry.Attempt).To(Equal(int32(3)))
		Expect(entry.State).To(Equal(v1alpha1.NetworkJobStateRunning))
	})

	It("attempts DNS cleanup after a partial publish attempt", func() {
		h := newNetHarness(true)
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-partial", Namespace: h.ns,
			Labels: map[string]string{osacClusterOrderIDLabel: "99d510e5-2666-4a53-a52a-09007a5e3812"},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			SupportsAutomaticCaaSEndpoints: true,
		}}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.APIURL = "https://api.dns-partial.example.test:6443"
		instance.SetClusterReferenceNamespace("dns-partial-workload")
		instance.SetClusterReferenceHostedClusterName("replacement-hosted")
		instance.Status.APIDNSHostedClusterName = "dns-partial-hosted"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{
			{
				Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateFailed, Message: "DNS provider failed after a partial write",
			},
			{
				Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateFailed, Message: endpointDNSPrewriteRejection + ": unsupported domain",
			},
		}
		workloadNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "dns-partial-workload",
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}}
		Expect(k8sClient.Create(ctx, workloadNamespace)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: "replacement-hosted", Namespace: workloadNamespace.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}, Spec: hypershiftv1beta1.HostedClusterSpec{
			DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"},
		}}
		Expect(k8sClient.Create(ctx, hc)).To(Succeed())
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		reconciler := &ClusterOrderReconciler{Client: k8sClient, Engine: h.engine}
		_, nameError := endpointDNSHostedClusterNameForPublication(instance, hc, autoCreatedEndpointAPI)
		Expect(nameError).To(ContainSubstring("HostedCluster name changed"))
		Expect(instance.Status.APIDNSHostedClusterName).To(Equal("dns-partial-hosted"),
			"a replacement HostedCluster must not overwrite the name needed to clean partial DNS records")

		done, _, err := reconciler.removePublishedClusterDNS(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(h.aap.tasks(instance.Labels[osacClusterOrderIDLabel])).To(Equal(
			[]string{"remove_public_dns_api/none"},
		), "cleanup is needed after a possible partial write, but not after a confirmed pre-write rejection")
		removeOrderVars := h.aap.latest("remove_public_dns_api", "none").vars["cluster_order"].(map[string]any)
		removeClusterReference := removeOrderVars["status"].(map[string]any)["clusterReference"].(map[string]any)
		Expect(removeClusterReference["hostedClusterName"]).To(Equal("replacement-hosted"))
		Expect(h.aap.latest("remove_public_dns_api", "none").vars["hosted_cluster_name"]).To(Equal("dns-partial-hosted"),
			"DNS cleanup must use the HostedCluster name recorded for the partial publish")

		ingressJob := networktask.FindJob(instance.Status.Jobs,
			"publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone)
		ingressJob.Attempt = 2
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		done, _, err = reconciler.removePublishedClusterDNSForEndpoints(ctx, instance, autoCreatedEndpointIngress)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(h.aap.tasks(instance.Labels[osacClusterOrderIDLabel])).To(Equal(
			[]string{"remove_public_dns_api/none", "remove_public_dns_ingress/none"},
		), "a later rejected attempt must clean up after the earlier attempt may have written records")
	})

	It("cleans live DNS only for the endpoint whose attachment is deleting", func() {
		h := newNetHarness(true)
		clusterID := "4c43a7a5-17da-4f2c-8aef-1ecf8ee7f1a2"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-endpoint-scope", Namespace: h.ns,
			Labels: map[string]string{osacClusterOrderIDLabel: clusterID},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			SupportsAutomaticCaaSEndpoints: true,
		}, Status: v1alpha1.ClusterOrderStatus{
			Phase: v1alpha1.ClusterOrderPhaseFailed,
			Jobs: []v1alpha1.NetworkJobStatus{
				{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
					State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "1001"},
				{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
					State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "1002"},
			},
		}}
		workloadNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   instance.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}}
		Expect(k8sClient.Create(ctx, workloadNamespace)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: instance.Name, Namespace: workloadNamespace.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}, Spec: hypershiftv1beta1.HostedClusterSpec{
			DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"},
		}}
		Expect(k8sClient.Create(ctx, hc)).To(Succeed())
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.Phase = v1alpha1.ClusterOrderPhaseFailed
		instance.Status.APIURL = "https://api.dns-endpoint-scope.example.test:6443"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{
			{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "1001"},
			{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateSucceeded, Attempt: 1, JobID: "1002"},
		}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		h.aap.mu.Lock()
		h.aap.jobs[1001] = &aap.Job{ID: 1001, Status: "successful"}
		h.aap.jobs[1002] = &aap.Job{ID: 1002, Status: "successful"}
		h.aap.mu.Unlock()

		attachments := map[string]*v1alpha1.ExternalIPAttachment{}
		for _, endpoint := range []struct {
			name   string
			target v1alpha1.ExternalIPAttachmentTargetEndpoint
		}{
			{name: autoCreatedEndpointAPI, target: v1alpha1.ExternalIPAttachmentTargetEndpointAPI},
			{name: autoCreatedEndpointIngress, target: v1alpha1.ExternalIPAttachmentTargetEndpointIngress},
		} {
			attachment := &v1alpha1.ExternalIPAttachment{ObjectMeta: metav1.ObjectMeta{
				Name: endpoint.name + "-dns-eipa", Namespace: h.ns,
				Labels: map[string]string{
					autoCreatedLabel:         labelValueTrue,
					autoCreatedForLabel:      clusterID,
					autoCreatedEndpointLabel: endpoint.name,
				},
				Finalizers: []string{"test.provider/finalizer", clusterEndpointDNSFinalizer},
			}, Spec: v1alpha1.ExternalIPAttachmentSpec{
				ExternalIP: endpoint.name + "-dns-eip", Cluster: ptr.To(clusterID),
				TargetEndpoint: ptr.To(endpoint.target),
			}}
			Expect(k8sClient.Create(ctx, attachment)).To(Succeed())
			attachments[endpoint.name] = attachment
		}
		var foundAttachments v1alpha1.ExternalIPAttachmentList
		Expect(k8sClient.List(ctx, &foundAttachments,
			client.InNamespace(h.ns), client.MatchingLabels{autoCreatedLabel: labelValueTrue, autoCreatedForLabel: clusterID},
		)).To(Succeed())
		Expect(foundAttachments.Items).To(HaveLen(2))

		Expect(k8sClient.Delete(ctx, attachments[autoCreatedEndpointIngress])).To(Succeed())
		deletingIngress := &v1alpha1.ExternalIPAttachment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachments[autoCreatedEndpointIngress]), deletingIngress)).To(Succeed())
		Expect(deletingIngress.DeletionTimestamp.IsZero()).To(BeFalse())
		reconciler := &ClusterOrderReconciler{
			Client:               k8sClient,
			apiReader:            k8sClient,
			Engine:               h.engine,
			NetworkingNamespace:  h.ns,
			ProvisioningProvider: noopProvisioningProvider{},
			MaxJobHistory:        10,
			StatusPollInterval:   time.Second,
		}
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{"remove_public_dns_ingress/none"}))

		h.aap.succeed("remove_public_dns_ingress", "none")
		result, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		Expect(h.aap.tasks(clusterID)).To(Equal([]string{"remove_public_dns_ingress/none"}))

		latestAPI := &v1alpha1.ExternalIPAttachment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachments[autoCreatedEndpointAPI]), latestAPI)).To(Succeed())
		Expect(latestAPI.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
			"the API address remains held while only ingress is being replaced")
		latestIngress := &v1alpha1.ExternalIPAttachment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(attachments[autoCreatedEndpointIngress]), latestIngress)).To(Succeed())
		Expect(latestIngress.Finalizers).NotTo(ContainElement(clusterEndpointDNSFinalizer))
		Expect(latestIngress.Finalizers).To(ContainElement("test.provider/finalizer"))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
		Expect(instance.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseFailed),
			"deleting an endpoint must not revive a terminally failed ClusterOrder")
		apiPublish := networktask.FindJob(instance.Status.Jobs, "publish_public_dns_api", v1alpha1.NetworkJobManagerNone)
		Expect(apiPublish).NotTo(BeNil())
		Expect(apiPublish.State).To(Equal(v1alpha1.NetworkJobStateSucceeded))
		Expect(networktask.FindJob(instance.Status.Jobs, "remove_public_dns_api", v1alpha1.NetworkJobManagerNone)).To(BeNil())
		for _, task := range []string{"publish_public_dns_ingress", "remove_public_dns_ingress"} {
			entry := networktask.FindJob(instance.Status.Jobs, task, v1alpha1.NetworkJobManagerNone)
			Expect(entry).NotTo(BeNil())
			if task == "publish_public_dns_ingress" {
				Expect(entry.State).To(Equal(v1alpha1.NetworkJobStateCancelled))
			} else {
				Expect(entry.State).To(Equal(v1alpha1.NetworkJobStateSucceeded),
					"completed ingress cleanup must remain terminal until another publish starts")
			}
		}
	})

	It("cancels only the DNS publish job for the deleting endpoint", func() {
		h := newNetHarness(true)
		clusterID := "a1651997-c724-42c9-a36d-828f5f2b8a08"
		instance := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name: "dns-cancel-scope", Namespace: h.ns,
			Labels: map[string]string{osacClusterOrderIDLabel: clusterID},
		}, Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:                     standardCaaSTemplateID,
			SupportsAutomaticCaaSEndpoints: true,
		}, Status: v1alpha1.ClusterOrderStatus{
			Jobs: []v1alpha1.NetworkJobStatus{
				{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
					State: v1alpha1.NetworkJobStateRunning, Attempt: 1, JobID: "2001"},
				{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
					State: v1alpha1.NetworkJobStateRunning, Attempt: 1, JobID: "2002"},
			},
		}}
		workloadNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   instance.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}}
		Expect(k8sClient.Create(ctx, workloadNamespace)).To(Succeed())
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: instance.Name, Namespace: workloadNamespace.Name,
			Labels: map[string]string{osacClusterOrderNameLabel: instance.Name},
		}, Spec: hypershiftv1beta1.HostedClusterSpec{
			DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"},
		}}
		Expect(k8sClient.Create(ctx, hc)).To(Succeed())
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		instance.Status.APIURL = "https://api.dns-cancel-scope.example.test:6443"
		instance.Status.Jobs = []v1alpha1.NetworkJobStatus{
			{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateRunning, Attempt: 1, JobID: "2001"},
			{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateRunning, Attempt: 1, JobID: "2002"},
		}
		Expect(k8sClient.Status().Update(ctx, instance)).To(Succeed())
		Expect(instance.Status.Jobs).To(HaveLen(2))
		h.aap.mu.Lock()
		h.aap.jobs[2001] = &aap.Job{ID: 2001, Status: "running"}
		h.aap.jobs[2002] = &aap.Job{ID: 2002, Status: "running"}
		h.aap.mu.Unlock()
		reconciler := &ClusterOrderReconciler{Client: k8sClient, Engine: h.engine, StatusPollInterval: time.Second}
		Expect(networktask.Started(instance, "publish_public_dns_api", v1alpha1.NetworkJobManagerNone)).To(BeTrue())
		Expect(networktask.Started(instance, "publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone)).To(BeTrue())

		done, retryAfter, err := reconciler.cancelClusterEndpointJobsForDelete(ctx, instance, autoCreatedEndpointIngress)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(retryAfter).To(BeNumerically(">", 0))
		Expect(h.aap.cancelledJobs()).To(Equal([]int{2002}))
	})
})

func createClusterOrderForIngress(h *netHarness, id, subnetName string) *v1alpha1.ClusterOrder {
	instance := &v1alpha1.ClusterOrder{
		ObjectMeta: h.meta(kindClusterOrder, id),
		Spec: v1alpha1.ClusterOrderSpec{
			TemplateID:        "test",
			NetworkAttachment: &v1alpha1.ClusterNetworkAttachment{SubnetRef: subnetName},
		},
	}
	Expect(k8sClient.Create(ctx, instance)).To(Succeed())
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
	return instance
}

func instanceWithSubnet(instance *v1alpha1.ClusterOrder, subnetName string) *v1alpha1.ClusterOrder {
	copy := instance.DeepCopy()
	copy.Spec.NetworkAttachment = &v1alpha1.ClusterNetworkAttachment{SubnetRef: subnetName}
	return copy
}

var _ = Describe("ClusterOrder delete dependency sequence", func() {
	It("persists the teardown gate before waiting for workers when there are no endpoints", func() {
		ctx := context.Background()
		name := crdTestName("delete-without-ingress")
		deletionTimestamp := metav1.Now()
		instance := &v1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: crdTestName("orders"),
				DeletionTimestamp: &deletionTimestamp,
				Finalizers:        []string{osacFinalizer, "osac.openshift.io/baremetalworker-finalizer"},
			},
			Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
			Status: v1alpha1.ClusterOrderStatus{
				Workers: []v1alpha1.WorkerStatus{{Name: "worker-0"}},
			},
		}
		fakeClient := fake.NewClientBuilder().
			WithScheme(k8sClient.Scheme()).
			WithStatusSubresource(instance).
			WithObjects(instance).
			Build()
		aap := newNetFakeAAP()
		engine := networktask.New(fakeClient, fakeClient, aap, networktask.Config{
			TemplatePrefix: "osac", Organization: "osac", ProvisioningEnabled: true,
		})
		reconciler := &ClusterOrderReconciler{
			Client: fakeClient, apiReader: fakeClient, Engine: engine, StatusPollInterval: time.Second,
		}

		result, err := reconciler.Reconcile(ctx, reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(instance),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		Expect(aap.tasks("")).To(BeEmpty())

		latest := &v1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(instance), latest)).To(Succeed())
		Expect(latest.Status.Workers).To(HaveLen(1), "worker cleanup remains owned by its finalizer")
		Expect(latest.Finalizers).To(ContainElement("osac.openshift.io/baremetalworker-finalizer"))
		Expect(apimeta.IsStatusConditionTrue(latest.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady))).To(BeTrue())
	})

	It("removes DNS and waits for HostedCluster and workers", func() {
		ctx := context.Background()
		name := crdTestName("delete-ingress")
		orderNamespace := crdTestName("orders")
		networkingNamespace := crdTestName("networking")
		workloadNamespace := crdTestName("cluster")
		clusterID := "7a9306c1-30a2-48b8-a58a-139193cd0279"
		instance := &v1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: orderNamespace, UID: "delete-ingress-uid",
				Labels: map[string]string{
					osacClusterOrderIDLabel:   clusterID,
					osacClusterOrderNameLabel: name,
				},
			},
			Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
			Status: v1alpha1.ClusterOrderStatus{
				APIURL:     "https://api.cluster.example.test:6443",
				ConsoleURL: "https://console-openshift-console.apps.cluster.example.test",
				Jobs: []v1alpha1.NetworkJobStatus{
					{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
						State: v1alpha1.NetworkJobStateSucceeded},
					{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
						State: v1alpha1.NetworkJobStateSucceeded},
				},
			},
		}
		clusterNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: workloadNamespace, Labels: map[string]string{osacClusterOrderNameLabel: name},
		}}
		attachments := make([]*v1alpha1.ExternalIPAttachment, 0, 2)
		for _, endpoint := range []struct {
			name   string
			target v1alpha1.ExternalIPAttachmentTargetEndpoint
		}{
			{name: autoCreatedEndpointAPI, target: v1alpha1.ExternalIPAttachmentTargetEndpointAPI},
			{name: autoCreatedEndpointIngress, target: v1alpha1.ExternalIPAttachmentTargetEndpointIngress},
		} {
			attachments = append(attachments, &v1alpha1.ExternalIPAttachment{
				ObjectMeta: metav1.ObjectMeta{
					Name: endpoint.name + "-endpoint-eipa", Namespace: networkingNamespace,
					Labels: map[string]string{
						autoCreatedLabel:         labelValueTrue,
						autoCreatedForLabel:      clusterID,
						autoCreatedEndpointLabel: endpoint.name,
					},
					Finalizers: []string{clusterEndpointDNSFinalizer},
				},
				Spec: v1alpha1.ExternalIPAttachmentSpec{
					ExternalIP: endpoint.name + "-endpoint-eip", Cluster: ptr.To(clusterID),
					TargetEndpoint: ptr.To(endpoint.target),
				},
			})
		}
		hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: "cluster", Namespace: workloadNamespace,
			Labels: map[string]string{osacClusterOrderNameLabel: name},
		}, Spec: hypershiftv1beta1.HostedClusterSpec{
			DNS: hypershiftv1beta1.DNSSpec{BaseDomain: "example.test"},
		}}
		objects := make([]client.Object, 0, 3+len(attachments))
		objects = append(objects, instance, clusterNamespace, hc)
		for _, attachment := range attachments {
			objects = append(objects, attachment)
		}
		fakeClient := fake.NewClientBuilder().
			WithScheme(k8sClient.Scheme()).
			WithStatusSubresource(instance, hc).
			WithIndex(&v1alpha1.ExternalIPAttachment{}, autoExternalIPAttachmentOwnerIndexField,
				func(obj client.Object) []string {
					attachment, ok := obj.(*v1alpha1.ExternalIPAttachment)
					if !ok {
						return nil
					}
					return autoExternalIPAttachmentOwnerIndexValues(attachment)
				}).
			WithObjects(objects...).
			Build()
		Expect(fakeClient.Status().Update(ctx, instance)).To(Succeed())
		aap := newNetFakeAAP()
		engine := networktask.New(fakeClient, fakeClient, aap, networktask.Config{
			TemplatePrefix: "osac", Organization: "osac", ProvisioningEnabled: true,
		})
		reconciler := &ClusterOrderReconciler{
			Client: fakeClient, apiReader: fakeClient, Engine: engine,
			NetworkingNamespace: networkingNamespace,
			StatusPollInterval:  time.Second,
		}

		result, err := reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(aap.tasks(clusterID)).To(Equal([]string{"remove_public_dns_api/none"}))
		for _, attachment := range attachments {
			latest := &v1alpha1.ExternalIPAttachment{}
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(attachment), latest)).To(Succeed())
			Expect(latest.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer),
				"keep endpoint attachments held until both DNS cleanup tasks succeed")
		}
		aap.succeed("remove_public_dns_api", "none")

		result, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(aap.tasks(clusterID)).To(Equal([]string{
			"remove_public_dns_api/none", "remove_public_dns_ingress/none",
		}))
		for _, attachment := range attachments {
			latest := &v1alpha1.ExternalIPAttachment{}
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(attachment), latest)).To(Succeed())
			Expect(latest.Finalizers).To(ContainElement(clusterEndpointDNSFinalizer))
		}
		aap.succeed("remove_public_dns_ingress", "none")

		result, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		Expect(aap.tasks(clusterID)).To(HaveLen(2), "endpoint cleanup must not launch Fabric ingress tasks")
		Expect(apimeta.IsStatusConditionTrue(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady))).To(BeFalse(),
			"teardown cannot be ready while endpoint attachments still exist")
		for _, attachment := range attachments {
			latest := &v1alpha1.ExternalIPAttachment{}
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(attachment), latest)).To(Succeed())
			Expect(latest.Finalizers).NotTo(ContainElement(clusterEndpointDNSFinalizer),
				"release DNS holds before Fulfillment removes the attachment")
			Expect(fakeClient.Delete(ctx, latest)).To(Succeed(),
				"Fulfillment, not the ClusterOrder controller, deletes the automatic attachment")
		}
		attachmentList := &v1alpha1.ExternalIPAttachmentList{}
		Expect(fakeClient.List(ctx, attachmentList, client.InNamespace(networkingNamespace))).To(Succeed())
		Expect(attachmentList.Items).To(BeEmpty(), "delete attachments only after successful DNS cleanup")
		oldStatus := instance.Status.DeepCopy()
		for attempts := 0; !apimeta.IsStatusConditionTrue(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady)); attempts++ {
			if attempts >= 3 {
				Fail("ClusterTeardownReady did not become true after endpoint resources disappeared")
			}
			result, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		}
		Expect(reconciler.persistStatusAndRecordTransitionEvents(ctx,
			client.ObjectKeyFromObject(instance), instance, oldStatus)).To(Succeed())
		stored := &v1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(instance), stored)).To(Succeed())
		Expect(apimeta.IsStatusConditionTrue(stored.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady))).To(BeTrue(),
			"the controller's status write must persist the teardown gate")
		stored.DeepCopyInto(instance)
		result, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second), "must wait for the HostedCluster")

		Expect(fakeClient.Delete(ctx, hc)).To(Succeed())
		instance.Status.Workers = []v1alpha1.WorkerStatus{{Name: "worker-0"}}
		Expect(fakeClient.Status().Update(ctx, instance)).To(Succeed())
		result, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second))
		Expect(aap.tasks(clusterID)).To(HaveLen(2), "must wait for workers before releasing ingress")

		instance.Status.Workers = nil
		Expect(fakeClient.Status().Update(ctx, instance)).To(Succeed())
		_, err = reconciler.handleDelete(ctx, reconcile.Request{}, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(aap.tasks(clusterID)).To(Equal([]string{
			"remove_public_dns_api/none", "remove_public_dns_ingress/none",
		}))
	})

	It("completes a disabled delete without provider cleanup or a release claim", func() {
		recordedJobs := []v1alpha1.NetworkJobStatus{
			{Task: "publish_public_dns_api", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateSucceeded},
			{Task: "publish_public_dns_ingress", Manager: v1alpha1.NetworkJobManagerNone,
				State: v1alpha1.NetworkJobStateSucceeded},
		}
		fixture := newDisabledEndpointDeleteFixture(recordedJobs)

		oldStatus := fixture.order.Status.DeepCopy()
		result, err := fixture.reconciler.handleDelete(ctx, reconcile.Request{}, fixture.order)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Second),
			"the teardown gate is persisted before the core teardown completes")
		Expect(fixture.aap.tasks(fixture.clusterID)).To(BeEmpty(),
			"disabled delete must not launch DNS or Fabric ingress tasks")
		Expect(fixture.aap.cancelledJobs()).To(BeEmpty(),
			"terminal recorded jobs need no cancellation")

		Expect(fixture.order.Status.Jobs).To(Equal(recordedJobs),
			"recorded provider jobs must stay untouched")
		Expect(networktask.FindJob(fixture.order.Status.Jobs, "remove_public_dns_api",
			v1alpha1.NetworkJobManagerNone)).To(BeNil())
		Expect(networktask.FindJob(fixture.order.Status.Jobs, "remove_public_dns_ingress",
			v1alpha1.NetworkJobManagerNone)).To(BeNil())
		Expect(fixture.order.Status.APIDNSHostedClusterName).To(Equal("recorded-api-hosted"))
		Expect(fixture.order.Status.IngressDNSHostedClusterName).To(Equal("recorded-ingress-hosted"))
		Expect(apimeta.IsStatusConditionTrue(fixture.order.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady))).To(BeTrue())
		Expect(fixture.reconciler.persistStatusAndRecordTransitionEvents(ctx,
			client.ObjectKeyFromObject(fixture.order), fixture.order, oldStatus)).To(Succeed())
		stored := &v1alpha1.ClusterOrder{}
		Expect(fixture.client.Get(ctx, client.ObjectKeyFromObject(fixture.order), stored)).To(Succeed())
		Expect(apimeta.IsStatusConditionTrue(stored.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionClusterTeardownReady))).To(BeTrue(),
			"the persisted order carries the teardown gate the worker controller waits on")
		stored.DeepCopyInto(fixture.order)

		_, err = fixture.reconciler.handleDelete(ctx, reconcile.Request{}, fixture.order)
		Expect(err).NotTo(HaveOccurred())

		latest := &v1alpha1.ClusterOrder{}
		Expect(fixture.client.Get(ctx, client.ObjectKeyFromObject(fixture.order), latest)).To(Succeed())
		Expect(latest.Finalizers).NotTo(ContainElement(osacFinalizer),
			"disabled delete still completes core ClusterOrder teardown")
	})
})

type disabledEndpointDeleteFixture struct {
	client     client.Client
	order      *v1alpha1.ClusterOrder
	aap        *netFakeAAP
	reconciler *ClusterOrderReconciler
	clusterID  string
}

// newDisabledEndpointDeleteFixture records provider networking work on a
// ClusterOrder and builds the reconciler and in-memory AAP with provider
// networking disabled. Recorded provider jobs cannot arise on a single
// disabled installation: global.networking.provisioningEnabled is fixed at
// installation and the services refuse to start when it changes. The fixture
// models persisted state from before that guard (restored, migrated, legacy or
// manually edited status) so the delete path has defined behavior for it.
func newDisabledEndpointDeleteFixture(jobs []v1alpha1.NetworkJobStatus) disabledEndpointDeleteFixture {
	name := crdTestName("disabled-delete")
	clusterID := "disabled-delete-" + name
	order := &v1alpha1.ClusterOrder{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: crdTestName("orders"), UID: "disabled-delete-uid",
			Finalizers: []string{osacFinalizer},
			Labels: map[string]string{
				osacClusterOrderIDLabel:   clusterID,
				osacClusterOrderNameLabel: name,
			},
		},
		Spec: v1alpha1.ClusterOrderSpec{SupportsAutomaticCaaSEndpoints: true},
		Status: v1alpha1.ClusterOrderStatus{
			APIURL:                      "https://api.cluster.example.test:6443",
			ConsoleURL:                  "https://console-openshift-console.apps.cluster.example.test",
			APIDNSHostedClusterName:     "recorded-api-hosted",
			IngressDNSHostedClusterName: "recorded-ingress-hosted",
			Jobs:                        append([]v1alpha1.NetworkJobStatus(nil), jobs...),
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(k8sClient.Scheme()).
		WithStatusSubresource(order).
		WithIndex(&v1alpha1.ExternalIPAttachment{}, autoExternalIPAttachmentOwnerIndexField,
			func(obj client.Object) []string {
				attachment, ok := obj.(*v1alpha1.ExternalIPAttachment)
				if !ok {
					return nil
				}
				return autoExternalIPAttachmentOwnerIndexValues(attachment)
			}).
		WithObjects(order).
		Build()
	Expect(fakeClient.Status().Update(ctx, order)).To(Succeed())
	aapServer := newNetFakeAAP()
	engine := networktask.New(fakeClient, fakeClient, aapServer, networktask.Config{
		TemplatePrefix: "osac", Organization: "osac", ProvisioningEnabled: false,
	})
	return disabledEndpointDeleteFixture{
		client: fakeClient,
		order:  order,
		aap:    aapServer,
		reconciler: &ClusterOrderReconciler{
			Client: fakeClient, apiReader: fakeClient, Engine: engine,
			StatusPollInterval: time.Second,
		},
		clusterID: clusterID,
	}
}

var _ = Describe("ClusterOrder WorkerSecurityGroupsUnfiltered condition", func() {
	var (
		h        *netHarness
		instance *v1alpha1.ClusterOrder
	)

	BeforeEach(func() {
		h = newNetHarness(true)
		instance = &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{Name: "order", Namespace: h.ns}}
	})

	reconciler := func() *ClusterOrderReconciler {
		return &ClusterOrderReconciler{
			Client: k8sClient, apiReader: k8sClient, NetworkingNamespace: h.ns, Engine: h.engine,
		}
	}

	setNetworkClassNoop := func(noop *bool) {
		networkClass := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "default"}, networkClass)).To(Succeed())
		networkClass.Status.SecurityGroupPhysicalNoop = noop
		Expect(k8sClient.Status().Update(ctx, networkClass)).To(Succeed())
	}

	condition := func() *metav1.Condition {
		return apimeta.FindStatusCondition(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered))
	}

	It("sets the condition when the Fabric Manager declares the no-op", func() {
		h.networkClass(true, false)
		setNetworkClassNoop(ptr.To(true))
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).NotTo(BeNil())
		Expect(condition().Status).To(Equal(metav1.ConditionTrue))
		Expect(condition().Reason).To(Equal("ProviderPhysicalSecurityGroupNoop"))
		Expect(condition().Message).To(Equal("The provider does not filter worker-port SecurityGroups."))
	})

	It("does not set the condition when the Fabric Manager filters", func() {
		h.networkClass(true, false)
		setNetworkClassNoop(ptr.To(false))
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).To(BeNil())
	})

	It("does not set the condition before the NetworkClass resolves the capability", func() {
		h.networkClass(true, false)
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).To(BeNil())
	})

	It("removes the condition when the NetworkClass no longer declares the no-op", func() {
		h.networkClass(true, false)
		setNetworkClassNoop(ptr.To(true))
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).NotTo(BeNil())

		setNetworkClassNoop(ptr.To(false))
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).To(BeNil())
	})

	It("drops a persisted condition through the controller status write path", func() {
		h.networkClass(true, false)
		setNetworkClassNoop(ptr.To(false))
		stored := &v1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name: crdTestName("condition-removal"), Namespace: h.ns,
		}, Spec: v1alpha1.ClusterOrderSpec{TemplateID: "test.template"}}
		Expect(k8sClient.Create(ctx, stored)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, stored))).To(Succeed()) })
		stored.SetStatusCondition(string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered),
			metav1.ConditionTrue, "ProviderPhysicalSecurityGroupNoop", "stale")
		Expect(k8sClient.Status().Update(ctx, stored)).To(Succeed())
		seeded := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(stored), seeded)).To(Succeed())
		Expect(apimeta.FindStatusCondition(seeded.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered))).NotTo(BeNil(),
			"the seeded condition must exist before the sync removes it")

		oldStatus := stored.Status.DeepCopy()
		Expect(reconciler().syncWorkerSecurityGroupsUnfilteredCondition(ctx, stored)).To(Succeed())
		Expect(reconciler().persistStatusAndRecordTransitionEvents(ctx,
			client.ObjectKeyFromObject(stored), stored, oldStatus)).To(Succeed())

		latest := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(stored), latest)).To(Succeed())
		Expect(apimeta.FindStatusCondition(latest.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered))).To(BeNil(),
			"the persisted status must drop a condition the controller removed")
	})

	It("does not set the condition when provider networking is disabled", func() {
		disabled := newNetHarness(false)
		instance.Namespace = disabled.ns
		disabled.networkClass(true, false)
		disabledClass := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: disabled.ns, Name: "default"},
			disabledClass)).To(Succeed())
		disabledClass.Status.SecurityGroupPhysicalNoop = ptr.To(true)
		Expect(k8sClient.Status().Update(ctx, disabledClass)).To(Succeed())
		instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered),
			metav1.ConditionTrue, "Stale", "Set before provider networking was disabled")
		disabledReconciler := &ClusterOrderReconciler{
			Client: k8sClient, NetworkingNamespace: disabled.ns, Engine: disabled.engine,
		}
		Expect(disabledReconciler.syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance)).To(Succeed())
		Expect(condition()).To(BeNil(),
			"disabled provider networking must remove the condition even when the manager declares the no-op")
	})
})
