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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/host"

	scenario "github.com/osac-project/osac/tests/integration/caas/internal/simulator/scenario"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

const (
	managedEndpointScenarioID = "managed-caas-managed-endpoint-successful-lifecycle"
	managedEndpointPlaybook   = "osac-aap/playbook_osac_cluster_endpoints.yml"
	guestIngressTask          = "configure_guest_ingress"
	apiDNSTask                = "publish_public_dns_api"
	ingressDNSTask            = "publish_public_dns_ingress"
	managedEndpointBaseDomain = "caas-it.test"
	autoCreatedLabel          = "osac.openshift.io/auto-created"
	autoCreatedForLabel       = "osac.openshift.io/auto-created-for"
	autoCreatedKindLabel      = "osac.openshift.io/auto-created-kind"
	autoCreatedEndpoint       = "osac.openshift.io/auto-created-endpoint"
	externalIPIDLabel         = "osac.openshift.io/externalip-uuid"
)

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

var _ = Describe("managed CaaS endpoints", Label("caas-it", "managed-endpoint"), func() {
	var s *clusterFixture

	BeforeEach(func(ctx SpecContext) {
		class := fixtures.ExpectNetworkClassReady(ctx, environment)
		if !environment.NetworkingEnabled {
			Skip("managed endpoint scenarios require a networking-enabled profile")
		}

		kubernetesManager := class.Spec.K8sManager
		if kubernetesManager == "" {
			kubernetesManager = "none"
		}

		AddReportEntry("Scenario ID", managedEndpointScenarioID)
		AddReportEntry("Managed endpoint profile row", map[string]string{
			"fabric":     class.Spec.FabricManager,
			"kubernetes": kubernetesManager,
		})

		s = newClusterFixture(ctx, scenario.Normal, defaultGroup, 1)
		s.managedEndpointFabricManager = class.Spec.FabricManager
	}, NodeTimeout(5*time.Minute))

	It("publishes and naturally cleans up managed endpoints", func(ctx SpecContext) {
		By("creating a standard managed CaaS cluster through Fulfillment")
		spec, err := fixtures.ClusterSpecWithTemplate(s.group, s.requestedWorkers, fixtures.ManagedClusterTemplateID)
		Expect(err).NotTo(HaveOccurred())
		spec.SetAutoExternalIpAttachment(true)
		Expect(s.createClusterWithSpec(ctx, spec)).To(Succeed())
		s.awaitProvisioningJob(ctx)
		s.awaitWorkerInputs(ctx)
		s.beforeRegisterHosts = s.seedManagedWorkerLeases
		s.awaitWorkerHandoff(ctx)
		s.awaitProvisioningSuccess(ctx)
		s.awaitInstalledWorkers(ctx)

		By("waiting for guest ingress and API and ingress DNS to become ready")
		s.awaitManagedEndpointReadiness(ctx)
		publishedDNS := expectPublishedDNSRecords(ctx, s)
		AddReportEntry("Published RFC 2136 DNS state", publishedDNS)

		By("deleting naturally through Fulfillment and waiting for DNS and endpoint resources to disappear")
		s.deleteClusterAndVerify(ctx)
		s.awaitAutomaticAPIEndpointResourcesGone(ctx)
		cleanupDNS := expectRemovedDNSRecords(ctx, s, publishedDNS)
		AddReportEntry("Cleaned RFC 2136 DNS state", cleanupDNS)
	}, SpecTimeout(35*time.Minute))
})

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
func (s *clusterFixture) awaitManagedEndpointReadiness(ctx context.Context) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()

	var readiness *managedEndpointReadiness

	Eventually(func(g Gomega) {
		readiness = s.observeManagedEndpointReadiness(ctx, g)
		g.Expect(readiness).NotTo(BeNil())
	}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
		"endpoints must be ready only after real ingress automation, attachments, and DNS tasks succeed")

	Expect(readiness).NotTo(BeNil())

	if readiness == nil {
		return
	}

	AddReportEntry("Guest ingress playbook execution", readiness.executions.guestIngress)
	AddReportEntry("Managed API DNS playbook execution", readiness.executions.apiDNS)
	AddReportEntry("Managed ingress DNS playbook execution", readiness.executions.ingressDNS)
	s.recordManagedEndpointProviderEvidence(ctx, readiness.resources.apiIP, readiness.resources.apiAttachment)
	s.recordManagedIngressProviderEvidence(ctx, readiness.resources.ingressIP, readiness.resources.ingressAttachment)
}

func (s *clusterFixture) observeManagedEndpointReadiness(
	ctx context.Context,
	g Gomega,
) *managedEndpointReadiness {
	order, err := getClusterOrder(ctx, environment, s.order.Name)
	g.Expect(err).NotTo(HaveOccurred())

	if err != nil {
		return nil
	}

	s.order = order

	condition := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))
	if condition == nil || condition.Status != metav1.ConditionTrue {
		return nil
	}

	expectManagedEndpointsReady(g, order, s.requestedWorkers)

	executions := s.observeManagedEndpointExecutions(ctx, g, order)
	if executions == nil {
		return nil
	}

	resources := s.observeManagedEndpointResources(ctx, g, order)
	if resources == nil {
		return nil
	}

	return &managedEndpointReadiness{executions: *executions, resources: *resources}
}

func (s *clusterFixture) observeManagedEndpointExecutions(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
) *managedEndpointExecutions {
	ingressJob := findEndpointJob(order.Status.Jobs, guestIngressTask)
	if ingressJob == nil || ingressJob.State != osacv1.NetworkJobStateSucceeded {
		return nil
	}

	g.Expect(ingressJob.Manager).To(Equal(osacv1.NetworkJobManagerNone))

	guestIngress := observeSuccessfulEndpointExecution(ctx, g, order, ingressJob, s.jobPods, guestIngressTask)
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

	apiDNS := observeSuccessfulEndpointExecution(ctx, g, order, apiDNSJob, s.jobPods, apiDNSTask)
	ingressDNS := observeSuccessfulEndpointExecution(ctx, g, order, ingressDNSJob, s.jobPods, ingressDNSTask)
	if apiDNS == nil || ingressDNS == nil {
		return nil
	}

	return &managedEndpointExecutions{guestIngress: guestIngress, apiDNS: apiDNS, ingressDNS: ingressDNS}
}

func (s *clusterFixture) observeManagedEndpointResources(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
) *managedEndpointResources {
	apiIP, apiAttachment := s.readyAutomaticAPIEndpoint(ctx, g)
	if apiIP == nil || apiAttachment == nil {
		return nil
	}

	ingressIP, ingressAttachment := s.readyAutomaticEndpoint(ctx, g, "ingress")
	if ingressIP == nil || ingressAttachment == nil {
		return nil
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
func expectManagedEndpointsReady(g Gomega, order *osacv1.ClusterOrder, requestedWorkers int32) {
	GinkgoHelper()
	condition := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))
	g.Expect(condition).NotTo(BeNil())

	if condition == nil {
		return
	}

	g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(condition.Message).To(ContainSubstring("API and ingress endpoints are attached and published"))
	g.Expect(order.Status.Phase).To(Equal(osacv1.ClusterOrderPhaseReady))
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

	management := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionManagementPublicationReady))
	g.Expect(management).NotTo(BeNil())

	if management == nil {
		return
	}

	g.Expect(management.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(order.Status.ReadyWorkers).NotTo(BeNil())

	if order.Status.ReadyWorkers != nil {
		g.Expect(*order.Status.ReadyWorkers).To(Equal(requestedWorkers))
	}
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
	evidence, err := executions.CheckExecution(*matching, order, managedEndpointPlaybook, jobPods)
	g.Expect(err).NotTo(HaveOccurred(), "successful %s execution must retain production AWX evidence", task)

	return evidence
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
	expectRFC2136Record(state, "_osac-publish-api."+cluster, "TXT", "\"active:1\"")
	expectRFC2136Record(state, "api."+cluster, "A", s.managedAPIExternalIP.Status.Address)
	expectRFC2136Record(state, "api-int."+cluster, "A", s.managedAPIExternalIP.Status.Address)
	expectRFC2136Record(state, "_osac-publish-ingress."+cluster, "TXT", "\"active:1\"")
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
	expectRFC2136RecordAbsent(state, "api."+cluster, "A")
	expectRFC2136RecordAbsent(state, "api-int."+cluster, "A")
	expectRFC2136RecordAbsent(state, "*.apps."+cluster, "A")
	expectRFC2136Record(state, "_osac-publish-api."+cluster, "TXT", "\"revoked:1\"")
	expectRFC2136Record(state, "_osac-publish-ingress."+cluster, "TXT", "\"revoked:1\"")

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

// expectRFC2136RecordAbsent verifies an owner has no record of the requested type.
func expectRFC2136RecordAbsent(state *fixtures.RFC2136FixtureState, name, recordType string) {
	GinkgoHelper()

	for _, record := range state.Records {
		Expect(record.Name == name && record.Type == recordType).To(BeFalse(),
			"unexpected %s %s record with values %v", recordType, name, record.Values)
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
