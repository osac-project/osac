// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/host"

	scenario "github.com/osac-project/osac/tests/integration/caas/internal/simulator/scenario"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

const (
	managedEndpointSuccessID      = "managed-caas-endpoint-lifecycle"
	managedEndpointRetryID        = "managed-caas-ingress-dns-retry"
	managedEndpointCancellationID = "managed-caas-partial-publication-cancel"
	managedEndpointRejectionID    = "managed-caas-policy-rejection"
	managedEndpointPlaybook       = "osac-aap/playbook_osac_cluster_endpoints.yml"
	guestIngressTask              = "configure_guest_ingress"
	apiDNSTask                    = "publish_public_dns_api"
	ingressDNSTask                = "publish_public_dns_ingress"
	managedEndpointBaseDomain     = "caas-it.test"
	autoCreatedLabel              = "osac.openshift.io/auto-created"
	autoCreatedForLabel           = "osac.openshift.io/auto-created-for"
	autoCreatedKindLabel          = "osac.openshift.io/auto-created-kind"
	autoCreatedEndpoint           = "osac.openshift.io/auto-created-endpoint"
	externalIPIDLabel             = "osac.openshift.io/externalip-uuid"
)

// Management publication and API DNS must complete before workers are allocated.
const managedEndpointWorkerAllocationTimeout = 12 * time.Minute

type managedEndpointExecutions struct {
	guestIngress *awx.AWXExecutionEvidence
	apiDNS       *awx.AWXExecutionEvidence
	ingressDNS   *awx.AWXExecutionEvidence
}

type managedEndpointResources struct {
	apiIP             *osacv1.ExternalIP
	apiAttachment     *osacv1.ExternalIPAttachment
	ingressIP         *osacv1.ExternalIP
	ingressAttachment *osacv1.ExternalIPAttachment
}

type managedEndpointReadiness struct {
	executions managedEndpointExecutions
	resources  managedEndpointResources
}

// Each case uses its own scenario settings and DNS record owner.
var _ = Describe("managed CaaS endpoints", Label("caas-it", "managed-endpoint"), func() {
	var s *clusterFixture

	BeforeEach(func(ctx SpecContext) {
		class := fixtures.ExpectNetworkClassReady(ctx, environment)
		Expect(environment.NetworkingEnabled).To(BeTrue(),
			"managed endpoint scenarios require a networking-enabled profile")

		kubernetesManager := class.Spec.K8sManager
		if kubernetesManager == "" {
			kubernetesManager = "none"
		}

		AddReportEntry("Managed endpoint profile row", map[string]string{
			"fabric":     class.Spec.FabricManager,
			"kubernetes": kubernetesManager,
		})
		config, err := environment.Kube.CoreV1().ConfigMaps(environment.Namespace).Get(ctx,
			"cluster-fulfillment-ig", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(config.Data["DNS_CLASS"]).To(BeElementOf("dns.rfc2136.dns", "dns.route53.dns"))

		s = newClusterFixture(ctx, scenario.ControlPlaneStalled, defaultGroup, 1)
		s.managedEndpointFabricManager = class.Spec.FabricManager
		s.managedEndpointDNSClass = config.Data["DNS_CLASS"]
		AddReportEntry("Managed endpoint DNS class", s.managedEndpointDNSClass)
	}, NodeTimeout(5*time.Minute))

	It("publishes and naturally cleans up managed endpoints", func(ctx SpecContext) {
		AddReportEntry("Scenario ID", managedEndpointSuccessID)

		By("creating a standard managed CaaS cluster through Fulfillment")
		spec, err := fixtures.ClusterSpecWithTemplate(s.group, s.requestedWorkers, fixtures.ManagedClusterTemplateID)
		Expect(err).NotTo(HaveOccurred())
		spec.SetAutoExternalIpAttachment(true)
		Expect(s.createClusterWithSpec(ctx, spec)).To(Succeed())
		readyObserver, err := observeManagedEndpointReady(ctx, environment, s.clusterID)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(readyObserver.Close)

		s.awaitProvisioningJob(ctx)
		s.awaitWorkerInputs(ctx)
		s.awaitProvisioningSuccess(ctx)

		By("holding control-plane availability before endpoint publication")
		Consistently(func(g Gomega) {
			s.expectManagedEndpointPublicationBlocked(ctx, g, readyObserver)
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(stateHoldDuration).Should(Succeed())

		By("restoring the guest control plane and completing worker handoff")
		Expect(s.settings.SetProfile(ctx, scenario.Normal)).To(Succeed())
		s.beforeRegisterHosts = s.seedManagedWorkerLeases
		s.awaitWorkerHandoffWithAllocationTimeout(ctx, managedEndpointWorkerAllocationTimeout)
		s.awaitInstalledWorkers(ctx)
		s.expectManagedWorkerNetworking(ctx)

		By("waiting for guest ingress and API and ingress DNS to become ready")
		s.awaitManagedEndpointReadiness(ctx, readyObserver)
		publishedDNS := expectPublishedDNSRecords(ctx, s)
		AddReportEntry("Published authoritative DNS state", publishedDNS)

		By("holding worker detach while Fulfillment removes public endpoints")
		Expect(s.settings.SetProfile(ctx, scenario.DetachStalled)).To(Succeed())
		s.requestDelete(ctx)
		s.awaitAutomaticAPIEndpointResourcesGone(ctx)
		cleanupDNS := expectRemovedDNSRecords(ctx, s, publishedDNS)
		AddReportEntry("Cleaned authoritative DNS state", cleanupDNS)
		s.awaitConsumerDeletion(ctx)

		By("requiring the original ingress claim to remain until worker cleanup completes")
		Consistently(func(g Gomega) {
			s.expectManagedEndpointTeardownHeld(ctx, g)
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(stateHoldDuration).Should(Succeed())

		By("allowing worker detach and repeated deletion to finish")
		Expect(s.settings.SetProfile(ctx, scenario.Normal)).To(Succeed())
		s.deleteClusterAndVerify(ctx)
		s.expectManagedWorkerNetworkingCleanup(ctx)
		s.expectManagedEndpointJob(ctx, "remove_public_dns_api")
		s.expectManagedEndpointJob(ctx, "remove_public_dns_ingress")
	}, SpecTimeout(35*time.Minute))

	It("rejects disabling automatic access for a managed endpoint template", func(ctx SpecContext) {
		AddReportEntry("Scenario ID", managedEndpointRejectionID)

		By("submitting an incompatible endpoint policy through the public Cluster API")
		spec, err := fixtures.ClusterSpecWithTemplate(s.group, s.requestedWorkers, fixtures.ManagedClusterTemplateID)
		Expect(err).NotTo(HaveOccurred())
		spec.SetAutoExternalIpAttachment(false)

		created, err := s.clusters.Create(ctx, publicv1.ClustersCreateRequest_builder{Object: publicv1.Cluster_builder{
			Metadata: publicv1.Metadata_builder{Name: s.runID, Tenant: tenantID}.Build(),
			Spec:     spec,
		}.Build()}.Build())
		Expect(created).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err).To(MatchError(ContainSubstring("auto_external_ip_attachment must be omitted or true")))

		listed, err := s.clusters.List(ctx, publicv1.ClustersListRequest_builder{
			Filter: new(fmt.Sprintf(`this.metadata.tenant == %q && this.metadata.name == %q`, tenantID, s.runID)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(BeEmpty(), "a rejected policy must not persist a Cluster")
	}, SpecTimeout(2*time.Minute))

	It("retries ingress DNS failure before publishing endpoints", func(ctx SpecContext) {
		AddReportEntry("Scenario ID", managedEndpointRetryID)

		By("creating a managed cluster while the guest control plane is held")
		spec, err := fixtures.ClusterSpecWithTemplate(s.group, s.requestedWorkers, fixtures.ManagedClusterTemplateID)
		Expect(err).NotTo(HaveOccurred())
		spec.SetAutoExternalIpAttachment(true)
		Expect(s.createClusterWithSpec(ctx, spec)).To(Succeed())
		readyObserver, err := observeManagedEndpointReady(ctx, environment, s.clusterID)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(readyObserver.Close)
		s.awaitProvisioningJob(ctx)
		s.awaitWorkerInputs(ctx)
		s.awaitProvisioningSuccess(ctx)

		By("making only this cluster's ingress DNS writes fail")
		ingressOwner := "*.apps." + s.order.Name + "." + managedEndpointBaseDomain + "."
		Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, true)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, false)).To(Succeed())
		})

		By("allowing workers and guest ingress to proceed into the DNS fault")
		Expect(s.settings.SetProfile(ctx, scenario.Normal)).To(Succeed())
		s.beforeRegisterHosts = s.seedManagedWorkerLeases
		s.awaitWorkerHandoffWithAllocationTimeout(ctx, managedEndpointWorkerAllocationTimeout)
		s.awaitInstalledWorkers(ctx)
		s.expectManagedWorkerNetworking(ctx)

		Eventually(func(g Gomega) {
			order, err := getClusterOrder(ctx, environment, s.order.Name)
			g.Expect(err).NotTo(HaveOccurred())
			job := findEndpointJob(order.Status.Jobs, ingressDNSTask)
			g.Expect(job).NotTo(BeNil())

			if job != nil {
				g.Expect(job.Attempt).To(BeNumerically(">=", 2),
					"the DNS fault must cause a production job retry")
			}

			firstReady, watchErr := readyObserver.snapshot()
			g.Expect(watchErr).NotTo(HaveOccurred())
			g.Expect(firstReady).To(BeNil(), "a failed DNS job must not publish EndpointsReady")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(6 * time.Minute).Should(Succeed())

		Consistently(func(g Gomega) {
			firstReady, watchErr := readyObserver.snapshot()
			g.Expect(watchErr).NotTo(HaveOccurred())
			g.Expect(firstReady).To(BeNil(), "EndpointsReady must remain false while ingress DNS fails")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(stateHoldDuration).Should(Succeed())

		state, err := fixtures.ReadRFC2136FixtureState(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		Expect(state.FailedWrites).To(ContainElement(ingressOwner))
		expectARecordAbsent(state, ingressOwner)
		failedExecution := expectFailedIngressDNSExecution(ctx, s)
		AddReportEntry("Failed ingress DNS playbook execution", failedExecution)

		By("restoring the DNS provider and requiring a real AWX retry")
		Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, false)).To(Succeed())
		state, err = fixtures.ReadRFC2136FixtureState(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		Expect(state.FailedWrites).NotTo(ContainElement(ingressOwner))
		s.awaitManagedEndpointReadiness(ctx, readyObserver)
		current, err := getClusterOrder(ctx, environment, s.order.Name)
		Expect(err).NotTo(HaveOccurred())
		job := findEndpointJob(current.Status.Jobs, ingressDNSTask)
		Expect(job).NotTo(BeNil())
		Expect(job.Attempt).To(BeNumerically(">=", 2))
		publishedDNS := expectPublishedDNSRecords(ctx, s)

		By("deleting the recovered cluster and all endpoint resources")
		s.requestDelete(ctx)
		s.awaitAutomaticAPIEndpointResourcesGone(ctx)
		expectRemovedDNSRecords(ctx, s, publishedDNS)
		s.deleteClusterAndVerify(ctx)
		s.expectManagedWorkerNetworkingCleanup(ctx)
		s.expectManagedEndpointJob(ctx, "remove_public_dns_api")
		s.expectManagedEndpointJob(ctx, "remove_public_dns_ingress")
	}, SpecTimeout(35*time.Minute))

	It("cancels while ingress DNS publication is retrying", func(ctx SpecContext) {
		AddReportEntry("Scenario ID", managedEndpointCancellationID)

		By("creating a managed cluster while the guest control plane is held")
		spec, err := fixtures.ClusterSpecWithTemplate(s.group, s.requestedWorkers, fixtures.ManagedClusterTemplateID)
		Expect(err).NotTo(HaveOccurred())
		spec.SetAutoExternalIpAttachment(true)
		Expect(s.createClusterWithSpec(ctx, spec)).To(Succeed())
		readyObserver, err := observeManagedEndpointReady(ctx, environment, s.clusterID)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(readyObserver.Close)
		s.awaitProvisioningJob(ctx)
		s.awaitWorkerInputs(ctx)
		s.awaitProvisioningSuccess(ctx)

		By("failing only this cluster's ingress DNS writes")
		ingressOwner := "*.apps." + s.order.Name + "." + managedEndpointBaseDomain + "."
		Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, true)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, false)).To(Succeed())
		})

		By("allowing workers and guest ingress to proceed into the DNS retry")
		Expect(s.settings.SetProfile(ctx, scenario.Normal)).To(Succeed())
		s.beforeRegisterHosts = s.seedManagedWorkerLeases
		s.awaitWorkerHandoffWithAllocationTimeout(ctx, managedEndpointWorkerAllocationTimeout)
		s.awaitInstalledWorkers(ctx)
		s.expectManagedWorkerNetworking(ctx)

		By("requiring attached endpoints while ingress DNS remains incomplete")

		var (
			apiIP             *osacv1.ExternalIP
			apiAttachment     *osacv1.ExternalIPAttachment
			ingressIP         *osacv1.ExternalIP
			ingressAttachment *osacv1.ExternalIPAttachment
		)

		Eventually(func(g Gomega) {
			apiIP, apiAttachment = s.readyAutomaticAPIEndpoint(ctx, g)
			g.Expect(apiIP).NotTo(BeNil())
			g.Expect(apiAttachment).NotTo(BeNil())
			ingressIP, ingressAttachment = s.readyAutomaticEndpoint(ctx, g, "ingress")
			g.Expect(ingressIP).NotTo(BeNil())
			g.Expect(ingressAttachment).NotTo(BeNil())

			order, err := getClusterOrder(ctx, environment, s.order.Name)
			g.Expect(err).NotTo(HaveOccurred())
			apiJob := findEndpointJob(order.Status.Jobs, apiDNSTask)
			ingressJob := findEndpointJob(order.Status.Jobs, ingressDNSTask)

			g.Expect(apiJob).NotTo(BeNil())
			g.Expect(ingressJob).NotTo(BeNil())

			if apiJob != nil {
				g.Expect(apiJob.State).To(Equal(osacv1.NetworkJobStateSucceeded))
			}

			if ingressJob != nil {
				g.Expect(ingressJob.Attempt).To(BeNumerically(">=", 2))
			}

			g.Expect(meta.IsStatusConditionTrue(order.Status.Conditions,
				string(osacv1.ClusterOrderConditionEndpointsReady))).To(BeFalse())
			firstReady, watchErr := readyObserver.snapshot()
			g.Expect(watchErr).NotTo(HaveOccurred())
			g.Expect(firstReady).To(BeNil(), "the failed DNS job must not publish EndpointsReady")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(6 * time.Minute).Should(Succeed())
		s.recordManagedEndpointProviderEvidence(ctx, apiIP, apiAttachment)
		s.recordManagedIngressProviderEvidence(ctx, ingressIP, ingressAttachment)
		s.expectManagedEndpointJob(ctx, apiDNSTask)
		failedExecution := expectFailedIngressDNSExecution(ctx, s)
		AddReportEntry("Failed ingress DNS playbook execution before cancellation", failedExecution)
		publishedDNS, err := fixtures.ReadRFC2136FixtureState(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		Expect(publishedDNS.FailedWrites).To(ContainElement(ingressOwner))
		cluster := s.order.Name + "." + managedEndpointBaseDomain + "."
		expectRFC2136Record(publishedDNS, "api."+cluster, "A", apiIP.Status.Address)
		expectRFC2136Record(publishedDNS, "api-int."+cluster, "A", apiIP.Status.Address)
		expectARecordAbsent(publishedDNS, ingressOwner)
		AddReportEntry("Partially published authoritative DNS state", publishedDNS)

		Consistently(func(g Gomega) {
			firstReady, watchErr := readyObserver.snapshot()
			g.Expect(watchErr).NotTo(HaveOccurred())
			g.Expect(firstReady).To(BeNil(), "EndpointsReady must remain false while ingress DNS fails")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(stateHoldDuration).Should(Succeed())

		By("deleting the cluster before the failed DNS publication can recover")
		s.requestDelete(ctx)
		Eventually(func(g Gomega) {
			stored, err := privatev1.NewClustersClient(tool.InternalView().AdminConn()).Get(ctx,
				privatev1.ClustersGetRequest_builder{Id: s.clusterID}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(time.Minute).Should(Succeed())
		Expect(s.settings.SetDNSWriteFailure(ctx, ingressOwner, false)).To(Succeed())
		s.awaitAutomaticAPIEndpointResourcesGone(ctx)
		expectRemovedDNSRecords(ctx, s, publishedDNS)
		s.deleteClusterAndVerify(ctx)
		s.expectManagedWorkerNetworkingCleanup(ctx)
		s.expectManagedEndpointJob(ctx, "remove_public_dns_api")
		s.expectManagedEndpointJob(ctx, "remove_public_dns_ingress")
	}, SpecTimeout(35*time.Minute))
})

// expectManagedEndpointTeardownHeld checks the claim and workers after endpoint cleanup.
func (s *clusterFixture) expectManagedEndpointTeardownHeld(ctx context.Context, g Gomega) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, stateCheckTimeout)
	defer cancel()

	s.checkDetachStalled(ctx, g)
	order, err := getClusterOrder(ctx, environment, s.order.Name)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(meta.IsStatusConditionTrue(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionClusterTeardownReady))).To(BeTrue(),
		"worker deletion must wait for endpoint cleanup to finish")

	stored, err := privatev1.NewClustersClient(tool.InternalView().AdminConn()).Get(ctx,
		privatev1.ClustersGetRequest_builder{Id: s.clusterID}.Build())
	g.Expect(err).NotTo(HaveOccurred())

	if err == nil {
		g.Expect(stored.GetObject().GetSpec().GetIngressAllocatedAddress()).
			To(Equal(s.order.Spec.IngressAllocatedAddress),
				"Fulfillment must retain the ingress allocation while workers remain")
	}
}

// seedManagedWorkerLeases models DHCP leases for this scenario's fake Netris inventory.
func (s *clusterFixture) seedManagedWorkerLeases(ctx context.Context) {
	GinkgoHelper()

	if !environment.NetworkingEnabled || s.managedEndpointFabricManager != "netris" {
		return
	}

	workerNames := make([]string, 0, len(s.workers))
	for name := range s.workers {
		workerNames = append(workerNames, name)
	}

	sort.Strings(workerNames)

	for index, workerName := range workerNames {
		worker := s.workers[workerName]
		targetID := worker.instance.Labels["osac.openshift.io/baremetalinstance-uuid"]

		var attachment *osacv1.NetworkAttachment

		var taskInput struct {
			IPAM struct {
				PhysicalIPv4CIDRs []string `json:"physical_ipv4_cidrs"`
			} `json:"ipam"`
		}

		Eventually(func(g Gomega) {
			var attachments osacv1.NetworkAttachmentList

			attachment = nil

			g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace))).To(Succeed())

			for item := range attachments.Items {
				candidate := &attachments.Items[item]
				if candidate.Spec.Target.ID == targetID && candidate.Spec.Interface.Type == osacv1.NetworkInterfacePhysical {
					attachment = candidate.DeepCopy()
					break
				}
			}

			g.Expect(attachment).NotTo(BeNil(), "the worker's physical NetworkAttachment must exist")

			if attachment == nil {
				return
			}

			g.Expect(attachment.Status.TaskInput).NotTo(BeNil(), "the physical attachment task input must be ready")

			if attachment.Status.TaskInput == nil {
				return
			}

			g.Expect(json.Unmarshal(attachment.Status.TaskInput.Raw, &taskInput)).To(Succeed())
			g.Expect(taskInput.IPAM.PhysicalIPv4CIDRs).NotTo(BeEmpty())
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(4 * time.Minute).Should(Succeed())

		if attachment == nil {
			return
		}

		ipAddress, err := fixtureLeaseAddress(taskInput.IPAM.PhysicalIPv4CIDRs[0], index)
		Expect(err).NotTo(HaveOccurred())
		Expect(fixtures.SeedNetrisFixtureDHCPLease(ctx, environment, attachment.Spec.Subnet,
			workerName, attachment.Spec.Interface.MACAddress, ipAddress.Addr().String())).To(Succeed())
		worker.dhcpLeases = []host.DHCPLease{{
			MACAddress: attachment.Spec.Interface.MACAddress,
			Prefix:     ipAddress,
		}}
	}
}

// expectManagedWorkerNetworking checks the physical attachment and DHCP job
// that the real BMF handoff needs before a worker becomes usable.
func (s *clusterFixture) expectManagedWorkerNetworking(ctx context.Context) {
	GinkgoHelper()

	for workerName, worker := range s.workers {
		targetID := worker.instance.Labels["osac.openshift.io/baremetalinstance-uuid"]
		Expect(targetID).NotTo(BeEmpty())

		var attachment *osacv1.NetworkAttachment

		Eventually(func(g Gomega) {
			attachment = findManagedWorkerAttachment(ctx, g, workerName, targetID)
			if attachment != nil {
				expectPhysicalWorkerAttachmentReady(g, attachment)
			}
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(4 * time.Minute).Should(Succeed())

		s.managedWorkerAttachments[workerName] = attachment
		fixtures.ExpectSuccessfulJobs(ctx, executions, attachment,
			"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	}
}

// findManagedWorkerAttachment selects the one native physical attachment for a worker.
func findManagedWorkerAttachment(
	ctx context.Context, g Gomega, workerName, targetID string,
) *osacv1.NetworkAttachment {
	GinkgoHelper()

	var attachments osacv1.NetworkAttachmentList

	g.Expect(environment.Client.List(ctx, &attachments,
		client.InNamespace(environment.Namespace))).To(Succeed())

	matching := make([]*osacv1.NetworkAttachment, 0, 1)

	for i := range attachments.Items {
		candidate := &attachments.Items[i]
		if candidate.Spec.Target.ID == targetID && candidate.Spec.Interface.Type == osacv1.NetworkInterfacePhysical {
			matching = append(matching, candidate)
		}
	}

	g.Expect(matching).To(HaveLen(1), "worker %s must have one physical attachment", workerName)

	if len(matching) != 1 {
		return nil
	}

	return matching[0].DeepCopy()
}

// expectPhysicalWorkerAttachmentReady checks Fabric apply, DHCP lookup and
// the lease accepted by the production NetworkAttachment controller.
func expectPhysicalWorkerAttachmentReady(g Gomega, attachment *osacv1.NetworkAttachment) {
	GinkgoHelper()
	g.Expect(meta.IsStatusConditionTrue(attachment.Status.Conditions, "Ready")).To(BeTrue())
	g.Expect(attachment.Status.DHCPLease).NotTo(BeNil())

	if attachment.Status.DHCPLease != nil {
		g.Expect(attachment.Status.DHCPLease.MACAddress).To(Equal(attachment.Spec.Interface.MACAddress))
		address, err := netip.ParseAddr(attachment.Status.DHCPLease.IPAddress)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(address.Is4()).To(BeTrue())
	}

	for _, task := range []string{"apply_network_attachment", "query_dhcp_lease"} {
		job := findEndpointJob(attachment.Status.Jobs, task)
		g.Expect(job).NotTo(BeNil(), "%s must have a real network job", task)

		if job != nil {
			g.Expect(job.State).To(Equal(osacv1.NetworkJobStateSucceeded))
			g.Expect(job.Manager).To(Equal(osacv1.NetworkJobManagerFabric))
		}
	}
}

// expectManagedWorkerNetworkingCleanup requires a production Fabric detach job
// and removal of every physical attachment observed before cluster deletion.
func (s *clusterFixture) expectManagedWorkerNetworkingCleanup(ctx context.Context) {
	GinkgoHelper()
	Expect(s.managedWorkerAttachments).To(HaveLen(int(s.requestedWorkers)))

	for workerName, attachment := range s.managedWorkerAttachments {
		Eventually(func(g Gomega) {
			current := &osacv1.NetworkAttachment{}
			err := environment.Client.Get(ctx, client.ObjectKeyFromObject(attachment), current)
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "worker %s attachment must be removed", workerName)

			jobs, err := executions.JobsForResource(ctx, attachment,
				"osac-aap/playbook_osac_network_task.yml")
			g.Expect(err).NotTo(HaveOccurred())

			deleted := false

			for _, job := range jobs {
				var input struct {
					Vars struct {
						Task string `json:"task"`
					} `json:"osac_job_vars"`
				}

				g.Expect(json.Unmarshal([]byte(job.ExtraVars), &input)).To(Succeed())

				if input.Vars.Task == "delete_network_attachment" && job.Status == "successful" {
					deleted = true
				}
			}

			g.Expect(deleted).To(BeTrue(), "worker %s must have a successful Fabric detach job", workerName)
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

		fixtures.ExpectSuccessfulJobs(ctx, executions, attachment,
			"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	}
}

// expectManagedEndpointPublicationBlocked checks endpoint status while control-plane availability is held.
func (s *clusterFixture) expectManagedEndpointPublicationBlocked(
	ctx context.Context, g Gomega, readyObserver *managedEndpointReadyObserver,
) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, stateCheckTimeout)
	defer cancel()

	order, err := getClusterOrder(ctx, environment, s.order.Name)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(order.UID).To(Equal(s.order.UID))
	g.Expect(meta.IsStatusConditionTrue(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))).To(BeFalse())
	g.Expect(order.Status.Phase).NotTo(Equal(osacv1.ClusterOrderPhaseReady))
	g.Expect(order.Status.IngressEndpoint).To(BeEmpty())
	firstReady, watchErr := readyObserver.snapshot()
	g.Expect(watchErr).NotTo(HaveOccurred())
	g.Expect(firstReady).To(BeNil(), "EndpointsReady must never become true during the control-plane hold")

	var attachments osacv1.ExternalIPAttachmentList

	g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace),
		client.MatchingLabels{
			autoCreatedForLabel: s.clusterID, autoCreatedEndpoint: "ingress",
		})).To(Succeed())
	g.Expect(attachments.Items).To(BeEmpty(), "ingress attachment must wait for endpoint publication")

	state, err := fixtures.ReadRFC2136FixtureState(ctx, environment)
	g.Expect(err).NotTo(HaveOccurred())

	if err != nil {
		return
	}

	cluster := order.Name + "." + managedEndpointBaseDomain + "."
	for _, record := range state.Records {
		g.Expect(record.Name).NotTo(Equal("*.apps."+cluster),
			"ingress bootstrap DNS must wait for management publication")
	}
}

// fixtureLeaseAddress selects a deterministic usable address from a physical CIDR.
func fixtureLeaseAddress(cidr string, offset int) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, err
	}

	if !prefix.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("physical fixture CIDR must use IPv4")
	}

	address := prefix.Masked().Addr()
	for range offset + 1 {
		address = address.Next()
	}

	if !prefix.Contains(address) {
		return netip.Prefix{}, fmt.Errorf("physical fixture CIDR %s has no address at offset %d", cidr, offset)
	}

	return netip.PrefixFrom(address, prefix.Bits()), nil
}

// awaitManagedEndpointReadiness correlates ready endpoints with real AWX execution and resources.
func (s *clusterFixture) awaitManagedEndpointReadiness(
	ctx context.Context, readyObserver *managedEndpointReadyObserver,
) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()

	var firstReady *osacv1.ClusterOrder

	Eventually(func(g Gomega) {
		order, err := readyObserver.snapshot()
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(order).NotTo(BeNil())
		firstReady = order
	}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
		"managed endpoints must become ready")

	// The first Ready event is checked once. A later reconcile cannot repair an
	// early publication and make this case pass.
	readiness := s.observeManagedEndpointReadiness(ctx, Default, firstReady)
	Expect(readiness).NotTo(BeNil(),
		"endpoints became ready before ingress automation, attachments, and DNS tasks succeeded")

	if readiness == nil {
		return
	}

	AddReportEntry("Guest ingress playbook execution", readiness.executions.guestIngress)
	AddReportEntry("Managed API DNS playbook execution", readiness.executions.apiDNS)
	AddReportEntry("Managed ingress DNS playbook execution", readiness.executions.ingressDNS)

	if s.managedEndpointDNSClass == "dns.rfc2136.dns" {
		s.expectManagedEndpointJob(ctx, "initialize_public_dns_api")
		s.expectManagedEndpointJob(ctx, "initialize_public_dns_ingress")
	}

	s.recordManagedEndpointProviderEvidence(ctx, readiness.resources.apiIP, readiness.resources.apiAttachment)
	s.recordManagedIngressProviderEvidence(ctx, readiness.resources.ingressIP, readiness.resources.ingressAttachment)

	// EndpointsReady is published before the overall phase is reconciled. Check
	// the phase and worker count after validating the first endpoint transition.
	Eventually(func(g Gomega) {
		current, err := getClusterOrder(ctx, environment, s.order.Name)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(current.Status.Phase).To(Equal(osacv1.ClusterOrderPhaseReady))
		g.Expect(meta.IsStatusConditionTrue(current.Status.Conditions,
			string(osacv1.ClusterOrderConditionEndpointsReady))).To(BeTrue())
		g.Expect(current.Status.ReadyWorkers).NotTo(BeNil())

		if current.Status.ReadyWorkers != nil {
			g.Expect(*current.Status.ReadyWorkers).To(Equal(s.requestedWorkers))
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

func (s *clusterFixture) observeManagedEndpointReadiness(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
) *managedEndpointReadiness {
	g.Expect(order.UID).To(Equal(s.order.UID))
	s.order = order

	condition := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))
	if condition == nil || condition.Status != metav1.ConditionTrue {
		return nil
	}

	expectManagedEndpointsReady(g, order)

	readyAt := condition.LastTransitionTime.Time

	executions := s.observeManagedEndpointExecutions(ctx, g, order, readyAt)
	if executions == nil {
		return nil
	}

	resources := s.observeManagedEndpointResources(ctx, g, order, readyAt)
	if resources == nil {
		return nil
	}

	return &managedEndpointReadiness{executions: *executions, resources: *resources}
}

func (s *clusterFixture) observeManagedEndpointExecutions(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
	readyAt time.Time,
) *managedEndpointExecutions {
	ingressJob := findEndpointJob(order.Status.Jobs, guestIngressTask)
	if ingressJob == nil || ingressJob.State != osacv1.NetworkJobStateSucceeded {
		return nil
	}

	g.Expect(ingressJob.Manager).To(Equal(osacv1.NetworkJobManagerNone))

	guestIngress := observeSuccessfulEndpointExecution(ctx, g, order, ingressJob, s.jobPods, guestIngressTask, readyAt)
	if guestIngress == nil {
		return nil
	}

	apiDNSJob := findEndpointJob(order.Status.Jobs, apiDNSTask)
	ingressDNSJob := findEndpointJob(order.Status.Jobs, ingressDNSTask)
	if apiDNSJob == nil || apiDNSJob.State != osacv1.NetworkJobStateSucceeded ||
		ingressDNSJob == nil || ingressDNSJob.State != osacv1.NetworkJobStateSucceeded {
		return nil
	}

	g.Expect(apiDNSJob.Manager).To(Equal(osacv1.NetworkJobManagerNone))
	g.Expect(ingressDNSJob.Manager).To(Equal(osacv1.NetworkJobManagerNone))

	apiDNS := observeSuccessfulEndpointExecution(ctx, g, order, apiDNSJob, s.jobPods, apiDNSTask, readyAt)
	ingressDNS := observeSuccessfulEndpointExecution(ctx, g, order, ingressDNSJob, s.jobPods, ingressDNSTask, readyAt)
	if apiDNS == nil || ingressDNS == nil {
		return nil
	}

	return &managedEndpointExecutions{guestIngress: guestIngress, apiDNS: apiDNS, ingressDNS: ingressDNS}
}

func (s *clusterFixture) observeManagedEndpointResources(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
	readyAt time.Time,
) *managedEndpointResources {
	apiIP, apiAttachment := s.readyAutomaticAPIEndpoint(ctx, g)
	if apiIP == nil || apiAttachment == nil {
		return nil
	}

	ingressIP, ingressAttachment := s.readyAutomaticEndpoint(ctx, g, "ingress")
	if ingressIP == nil || ingressAttachment == nil {
		return nil
	}

	for _, conditions := range [][]metav1.Condition{
		apiIP.Status.Conditions, apiAttachment.Status.Conditions,
		ingressIP.Status.Conditions, ingressAttachment.Status.Conditions,
	} {
		condition := meta.FindStatusCondition(conditions, "Ready")
		g.Expect(condition).NotTo(BeNil())

		if condition != nil {
			g.Expect(condition.LastTransitionTime.Time.After(readyAt)).To(BeFalse(),
				"endpoint resources must be ready before EndpointsReady")
		}
	}

	// IngressEndpoint is the guest MetalLB VIP; public ingress DNS uses the
	// separately allocated ExternalIP address recorded on the attachment.

	if !expectAutomaticEndpointDNSInput(g, order, apiIP, apiAttachment, "api") ||
		!expectAutomaticEndpointDNSInput(g, order, ingressIP, ingressAttachment, "ingress") {
		return nil
	}

	for _, endpointAttachment := range []*osacv1.ExternalIPAttachment{apiAttachment, ingressAttachment} {
		attachmentJob := findEndpointJob(endpointAttachment.Status.Jobs, "attach_external_ip")
		g.Expect(attachmentJob).NotTo(BeNil())

		if attachmentJob == nil {
			return nil
		}

		g.Expect(attachmentJob.State).To(Equal(osacv1.NetworkJobStateSucceeded))
	}

	return &managedEndpointResources{
		apiIP: apiIP, apiAttachment: apiAttachment, ingressIP: ingressIP, ingressAttachment: ingressAttachment,
	}
}

// expectManagedEndpointsReady verifies endpoint feedback, DNS publication, and worker readiness.
func expectManagedEndpointsReady(g Gomega, order *osacv1.ClusterOrder) {
	GinkgoHelper()
	condition := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))
	g.Expect(condition).NotTo(BeNil())

	if condition == nil {
		return
	}

	g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(condition.Message).To(ContainSubstring("API and ingress endpoints are attached and published"))
	g.Expect(order.Status.ApiEndpoint).NotTo(BeEmpty())
	g.Expect(order.Status.IngressEndpoint).NotTo(BeEmpty())
	g.Expect(order.Spec.IngressAllocatedAddress).NotTo(BeEmpty())

	allocatedIngress, err := netip.ParseAddr(order.Spec.IngressAllocatedAddress)
	g.Expect(err).NotTo(HaveOccurred())

	if err == nil {
		g.Expect(allocatedIngress.Is4()).To(BeTrue())
		g.Expect(order.Status.IngressEndpoint).To(Equal(allocatedIngress.String()))
	}

	g.Expect(order.Status.APIURL).To(ContainSubstring(managedEndpointBaseDomain))
	g.Expect(order.Status.ConsoleURL).To(ContainSubstring(managedEndpointBaseDomain))
	g.Expect(order.Status.APIDNSRecordsPublishedTime).NotTo(BeNil())

	if order.Status.APIDNSRecordsPublishedTime != nil {
		g.Expect(order.Status.APIDNSRecordsPublishedTime.Time.After(condition.LastTransitionTime.Time)).To(BeFalse(),
			"API DNS must be published before EndpointsReady")
	}

	management := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionManagementPublicationReady))
	g.Expect(management).NotTo(BeNil())

	if management == nil {
		return
	}

	g.Expect(management.Status).To(Equal(metav1.ConditionTrue))
}

// expectAutomaticEndpointDNSInput checks that the DNS task used its matching ready attachment.
func expectAutomaticEndpointDNSInput(
	g Gomega,
	order *osacv1.ClusterOrder,
	ip *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
	endpoint string,
) bool {
	GinkgoHelper()
	task := apiDNSTask
	target := osacv1.ExternalIPAttachmentTargetEndpointAPI

	if endpoint == "ingress" {
		task = ingressDNSTask
		target = osacv1.ExternalIPAttachmentTargetEndpointIngress
	}

	g.Expect(attachment.Spec.ExternalIP).To(Equal(ip.Labels[externalIPIDLabel]))
	g.Expect(order.Status.EndpointDNSInputAddresses).To(HaveKeyWithValue(task, ip.Status.Address))
	g.Expect(attachment.Spec.TargetEndpoint).NotTo(BeNil())

	if attachment.Spec.TargetEndpoint == nil {
		return false
	}

	g.Expect(*attachment.Spec.TargetEndpoint).To(Equal(target))

	return true
}

// observeSuccessfulEndpointExecution correlates one completed endpoint task with its real AWX job.
func observeSuccessfulEndpointExecution(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
	status *osacv1.NetworkJobStatus,
	jobPods *awx.JobPodObserver,
	task string,
	readyAt time.Time,
) *awx.AWXExecutionEvidence {
	GinkgoHelper()
	jobs, err := executions.JobsForResource(ctx, order, managedEndpointPlaybook)
	g.Expect(err).NotTo(HaveOccurred())

	if err != nil {
		return nil
	}

	g.Expect(jobs).NotTo(BeEmpty())

	if len(jobs) == 0 {
		return nil
	}

	var matching *aap.Job

	for i := range jobs {
		var input struct {
			Vars struct {
				Task string `json:"task"`
			} `json:"osac_job_vars"`
		}

		g.Expect(json.Unmarshal([]byte(jobs[i].ExtraVars), &input)).To(Succeed())

		if input.Vars.Task == task && strconv.Itoa(jobs[i].ID) == status.JobID {
			matching = &jobs[i]
			break
		}
	}

	g.Expect(matching).NotTo(BeNil(), "successful %s status must point to its AWX job", task)

	if matching == nil {
		return nil
	}

	g.Expect(matching.Status).To(Equal("successful"))
	g.Expect(matching.Finished.IsZero()).To(BeFalse())
	// Kubernetes condition transition times are stored to whole seconds.
	g.Expect(matching.Finished.Truncate(time.Second).After(readyAt)).To(BeFalse(),
		"%s must finish before EndpointsReady", task)
	evidence, err := executions.CheckExecution(*matching, order, managedEndpointPlaybook, jobPods)
	g.Expect(err).NotTo(HaveOccurred(), "successful %s execution must retain production AWX evidence", task)

	return evidence
}

// expectManagedEndpointJob requires a selected endpoint task to have run in a
// real AWX worker at the installation's checked-out project revision.
func (s *clusterFixture) expectManagedEndpointJob(
	ctx context.Context, task string,
) {
	GinkgoHelper()

	var evidence *awx.AWXExecutionEvidence

	Eventually(func(g Gomega) {
		jobs, err := executions.JobsForResource(ctx, s.order, managedEndpointPlaybook)
		g.Expect(err).NotTo(HaveOccurred())

		for _, job := range jobs {
			var input struct {
				Vars struct {
					Task string `json:"task"`
				} `json:"osac_job_vars"`
			}

			g.Expect(json.Unmarshal([]byte(job.ExtraVars), &input)).To(Succeed())

			if input.Vars.Task != task || job.Status != "successful" {
				continue
			}

			evidence, err = executions.CheckExecution(job, s.order, managedEndpointPlaybook, s.jobPods)
			g.Expect(err).NotTo(HaveOccurred())

			break
		}

		g.Expect(evidence).NotTo(BeNil(), "%s must run successfully in AWX", task)
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())
	AddReportEntry(task+" playbook execution", evidence)
}

// expectFailedIngressDNSExecution ties the injected DNS fault to an actual
// failed AWX worker rather than only a ClusterOrder retry marker.
func expectFailedIngressDNSExecution(ctx context.Context, s *clusterFixture) *awx.AWXExecutionEvidence {
	GinkgoHelper()

	var failed *awx.AWXExecutionEvidence

	Eventually(func(g Gomega) {
		jobs, err := executions.JobsForResource(ctx, s.order, managedEndpointPlaybook)
		g.Expect(err).NotTo(HaveOccurred())

		for _, job := range jobs {
			var input struct {
				Vars struct {
					Task string `json:"task"`
				} `json:"osac_job_vars"`
			}

			g.Expect(json.Unmarshal([]byte(job.ExtraVars), &input)).To(Succeed())

			if input.Vars.Task != ingressDNSTask || job.Status != "failed" {
				continue
			}

			failed, err = executions.CheckExecution(job, s.order, managedEndpointPlaybook, s.jobPods)
			g.Expect(err).NotTo(HaveOccurred())

			break
		}

		g.Expect(failed).NotTo(BeNil(), "the ingress DNS fault must fail a production AWX worker")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())

	return failed
}

// recordManagedEndpointProviderEvidence checks the selected manager, jobs, backend state, and cleanup identities.
func (s *clusterFixture) recordManagedEndpointProviderEvidence(
	ctx context.Context,
	apiIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) {
	s.managedEndpointFabricManager = s.recordManagedEndpointProviderState(ctx, apiIP, attachment)
	s.managedAPIExternalIP = apiIP.DeepCopy()
	s.managedAPIAttachment = attachment.DeepCopy()
}

// recordManagedIngressProviderEvidence checks ingress provider state and cleanup identity.
func (s *clusterFixture) recordManagedIngressProviderEvidence(
	ctx context.Context,
	ingressIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) {
	s.managedIngressFabricManager = s.recordManagedEndpointProviderState(ctx, ingressIP, attachment)
	s.managedIngressExternalIP = ingressIP.DeepCopy()
	s.managedIngressAttachment = attachment.DeepCopy()
}

// recordManagedEndpointProviderState verifies backend state for one automatic endpoint.
func (s *clusterFixture) recordManagedEndpointProviderState(
	ctx context.Context,
	ip *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) string {
	GinkgoHelper()
	Expect(ip.Status.NetworkManagers).NotTo(BeNil())

	if ip.Status.NetworkManagers == nil {
		return ""
	}

	Expect(ip.Status.NetworkManagers.Fabric).NotTo(BeNil())

	if ip.Status.NetworkManagers.Fabric == nil {
		return ""
	}

	manager := ip.Status.NetworkManagers.Fabric.Name
	Expect(manager).NotTo(BeEmpty())
	Expect(attachment.Status.NetworkManagers).NotTo(BeNil())

	if attachment.Status.NetworkManagers == nil {
		return manager
	}

	Expect(attachment.Status.NetworkManagers.Fabric).NotTo(BeNil())

	if attachment.Status.NetworkManagers.Fabric == nil {
		return manager
	}

	Expect(attachment.Status.NetworkManagers.Fabric.Name).To(Equal(manager))
	fixtures.ExpectNetworkManagerJobs(ctx, executions, ip)
	fixtures.ExpectSuccessfulJobs(ctx, executions, ip,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectSuccessfulJobs(ctx, executions, attachment,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectManagedEndpointProviderState(ctx, environment, manager, ip, attachment)

	return manager
}

// readyAutomaticAPIEndpoint returns the one ready API ExternalIP and its ready automatic attachment.
func (s *clusterFixture) readyAutomaticAPIEndpoint(
	ctx context.Context,
	g Gomega,
) (*osacv1.ExternalIP, *osacv1.ExternalIPAttachment) {
	return s.readyAutomaticEndpoint(ctx, g, "api")
}

// readyAutomaticEndpoint returns one ready automatic endpoint and its attachment.
func (s *clusterFixture) readyAutomaticEndpoint(
	ctx context.Context,
	g Gomega,
	endpoint string,
) (*osacv1.ExternalIP, *osacv1.ExternalIPAttachment) {
	GinkgoHelper()
	labels := map[string]string{
		autoCreatedLabel: "true", autoCreatedForLabel: s.clusterID,
		autoCreatedEndpoint: endpoint,
	}

	var ips osacv1.ExternalIPList

	g.Expect(environment.Client.List(ctx, &ips, client.InNamespace(environment.Namespace),
		client.MatchingLabels(labels))).To(Succeed())
	g.Expect(ips.Items).To(HaveLen(1))

	if len(ips.Items) != 1 {
		return nil, nil
	}

	ip := ips.Items[0].DeepCopy()
	g.Expect(ip.Labels[autoCreatedKindLabel]).To(Equal("cluster"))
	g.Expect(ip.Status.Address).NotTo(BeEmpty())
	g.Expect(ip.Status.Attached).To(BeTrue())
	g.Expect(meta.IsStatusConditionTrue(ip.Status.Conditions, "Ready")).To(BeTrue())

	var attachments osacv1.ExternalIPAttachmentList

	g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace),
		client.MatchingLabels(labels))).To(Succeed())
	g.Expect(attachments.Items).To(HaveLen(1))

	if len(attachments.Items) != 1 {
		return nil, nil
	}

	attachment := attachments.Items[0].DeepCopy()
	g.Expect(meta.IsStatusConditionTrue(attachment.Status.Conditions, "Ready")).To(BeTrue())

	return ip, attachment
}

// awaitAutomaticAPIEndpointResourcesGone checks the operator API and provider after natural deletion.
func (s *clusterFixture) awaitAutomaticAPIEndpointResourcesGone(ctx context.Context) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	Eventually(func(g Gomega) {
		var ips osacv1.ExternalIPList

		g.Expect(environment.Client.List(ctx, &ips, client.InNamespace(environment.Namespace),
			client.MatchingLabels{autoCreatedForLabel: s.clusterID})).To(Succeed())
		g.Expect(ips.Items).To(BeEmpty())

		var attachments osacv1.ExternalIPAttachmentList

		g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace),
			client.MatchingLabels{autoCreatedForLabel: s.clusterID})).To(Succeed())
		g.Expect(attachments.Items).To(BeEmpty())
	}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
		"automatic API ExternalIP and ExternalIPAttachment must be naturally removed")

	Expect(s.managedAPIExternalIP).NotTo(BeNil())
	Expect(s.managedAPIAttachment).NotTo(BeNil())

	if s.managedAPIExternalIP == nil || s.managedAPIAttachment == nil {
		return
	}

	fixtures.ExpectManagedEndpointProviderCleanup(ctx, environment, s.managedEndpointFabricManager,
		s.managedAPIExternalIP, s.managedAPIAttachment)
	fixtures.ExpectSuccessfulJobs(ctx, executions, s.managedAPIAttachment,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectSuccessfulJobs(ctx, executions, s.managedAPIExternalIP,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	Expect(s.managedIngressExternalIP).NotTo(BeNil())
	Expect(s.managedIngressAttachment).NotTo(BeNil())

	if s.managedIngressExternalIP == nil || s.managedIngressAttachment == nil {
		return
	}

	fixtures.ExpectManagedEndpointProviderCleanup(ctx, environment, s.managedIngressFabricManager,
		s.managedIngressExternalIP, s.managedIngressAttachment)
	fixtures.ExpectSuccessfulJobs(ctx, executions, s.managedIngressAttachment,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectSuccessfulJobs(ctx, executions, s.managedIngressExternalIP,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
}

// expectPublishedDNSRecords checks the exact authoritative records after both endpoint jobs succeed.
func expectPublishedDNSRecords(
	ctx context.Context,
	s *clusterFixture,
) *fixtures.RFC2136FixtureState {
	GinkgoHelper()
	state, err := fixtures.ReadRFC2136FixtureState(ctx, environment)
	Expect(err).NotTo(HaveOccurred())

	if err != nil {
		return nil
	}

	cluster := s.order.Name + "." + managedEndpointBaseDomain + "."
	Expect(state.Zone).To(Equal(managedEndpointBaseDomain + "."))
	Expect(state.Updates).To(BeNumerically(">", 0))

	if s.managedEndpointDNSClass == "dns.rfc2136.dns" {
		expectRFC2136Record(state, "_osac-publish-api."+cluster, "TXT", "\"active:1\"")
		expectRFC2136Record(state, "_osac-publish-ingress."+cluster, "TXT", "\"active:1\"")
	}

	expectRFC2136Record(state, "api."+cluster, "A", s.managedAPIExternalIP.Status.Address)
	expectRFC2136Record(state, "api-int."+cluster, "A", s.managedAPIExternalIP.Status.Address)
	expectRFC2136Record(state, "*.apps."+cluster, "A", s.managedIngressExternalIP.Status.Address)

	return state
}

// expectRemovedDNSRecords checks signed cleanup after natural endpoint teardown.
func expectRemovedDNSRecords(
	ctx context.Context,
	s *clusterFixture,
	published *fixtures.RFC2136FixtureState,
) *fixtures.RFC2136FixtureState {
	GinkgoHelper()
	state, err := fixtures.ReadRFC2136FixtureState(ctx, environment)
	Expect(err).NotTo(HaveOccurred())

	if err != nil {
		return nil
	}

	if published != nil {
		Expect(state.Updates).To(BeNumerically(">", published.Updates),
			"natural deletion must issue additional DNS cleanup transactions")
	}

	cluster := s.order.Name + "." + managedEndpointBaseDomain + "."
	expectARecordAbsent(state, "api."+cluster)
	expectARecordAbsent(state, "api-int."+cluster)
	expectARecordAbsent(state, "*.apps."+cluster)

	if s.managedEndpointDNSClass == "dns.rfc2136.dns" {
		expectRFC2136Record(state, "_osac-publish-api."+cluster, "TXT", "\"revoked:1\"")
		expectRFC2136Record(state, "_osac-publish-ingress."+cluster, "TXT", "\"revoked:1\"")
	}

	return state
}

// expectRFC2136Record asserts one exact fixture record value.
func expectRFC2136Record(
	state *fixtures.RFC2136FixtureState,
	name string,
	recordType string,
	value string,
) {
	GinkgoHelper()

	for _, record := range state.Records {
		if record.Name == name && record.Type == recordType {
			Expect(record.Values).To(ConsistOf(value))
			return
		}
	}

	Fail(fmt.Sprintf("expected %s %s record %q", recordType, name, value))
}

// expectARecordAbsent verifies an owner has no authoritative A record.
func expectARecordAbsent(state *fixtures.RFC2136FixtureState, name string) {
	GinkgoHelper()

	for _, record := range state.Records {
		Expect(record.Name == name && record.Type == "A").To(BeFalse(),
			"unexpected A %s record with values %v", name, record.Values)
	}
}

// findEndpointJob returns the latest status entry for one endpoint task.
func findEndpointJob(jobs []osacv1.NetworkJobStatus, task string) *osacv1.NetworkJobStatus {
	for i := len(jobs) - 1; i >= 0; i-- {
		if jobs[i].Task == task {
			return &jobs[i]
		}
	}

	return nil
}
