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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"

	scenario "github.com/osac-project/osac/tests/integration/caas/internal/simulator/scenario"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

const (
	managedEndpointScenarioID = "managed-caas-api-dns-prewrite-rejection"
	managedEndpointPlaybook   = "osac-aap/playbook_osac_cluster_endpoints.yml"
	clusterEndpointTask       = "publish_public_dns_api"
	autoCreatedLabel          = "osac.openshift.io/auto-created"
	autoCreatedForLabel       = "osac.openshift.io/auto-created-for"
	autoCreatedKindLabel      = "osac.openshift.io/auto-created-kind"
	autoCreatedEndpoint       = "osac.openshift.io/auto-created-endpoint"
	externalIPIDLabel         = "osac.openshift.io/externalip-uuid"
)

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

	It("waits for API addressing and attachment before rejecting unsupported DNS, then cleans up", func(ctx SpecContext) {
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

		By("observing real endpoint automation after the API ExternalIP and attachment are ready")
		s.awaitManagedAPIEndpointDNSRejection(ctx)

		By("deleting naturally through Fulfillment and waiting for endpoint resources to disappear")
		s.deleteClusterAndVerify(ctx)
		s.awaitAutomaticAPIEndpointResourcesGone(ctx)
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

		Eventually(func(g Gomega) {
			var attachments osacv1.NetworkAttachmentList

			g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace))).To(Succeed())

			for item := range attachments.Items {
				candidate := &attachments.Items[item]
				if candidate.Spec.Target.ID == targetID && candidate.Spec.Interface.Type == osacv1.NetworkInterfacePhysical {
					attachment = candidate.DeepCopy()
					return
				}
			}

			g.Expect(attachment).NotTo(BeNil(), "the worker's physical NetworkAttachment must exist")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(time.Minute).Should(Succeed())

		if attachment == nil {
			return
		}

		var taskInput struct {
			IPAM struct {
				PhysicalIPv4CIDRs []string `json:"physical_ipv4_cidrs"`
			} `json:"ipam"`
		}

		Expect(attachment.Status.TaskInput).NotTo(BeNil())
		Expect(json.Unmarshal(attachment.Status.TaskInput.Raw, &taskInput)).To(Succeed())
		Expect(taskInput.IPAM.PhysicalIPv4CIDRs).NotTo(BeEmpty())

		ipAddress, err := fixtureLeaseAddress(taskInput.IPAM.PhysicalIPv4CIDRs[0], index)
		Expect(err).NotTo(HaveOccurred())
		Expect(fixtures.SeedNetrisFixtureDHCPLease(ctx, environment, attachment.Spec.Subnet,
			workerName, attachment.Spec.Interface.MACAddress, ipAddress)).To(Succeed())
	}
}

// fixtureLeaseAddress selects a deterministic usable address from a physical CIDR.
func fixtureLeaseAddress(cidr string, offset int) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", err
	}

	if !prefix.Addr().Is4() {
		return "", fmt.Errorf("physical fixture CIDR must use IPv4")
	}

	address := prefix.Masked().Addr()
	for range offset + 1 {
		address = address.Next()
	}

	if !prefix.Contains(address) {
		return "", fmt.Errorf("physical fixture CIDR %s has no address at offset %d", cidr, offset)
	}

	return address.String(), nil
}

// awaitManagedAPIEndpointDNSRejection correlates the rejected endpoint job with ready API resources.
func (s *clusterFixture) awaitManagedAPIEndpointDNSRejection(ctx context.Context) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()

	var (
		apiIP      *osacv1.ExternalIP
		attachment *osacv1.ExternalIPAttachment
		evidence   *awx.AWXExecutionEvidence
	)

	Eventually(func(g Gomega) {
		order, err := getClusterOrder(ctx, environment, s.order.Name)
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		s.order = order
		expectManagedEndpointDNSRejected(g, order, s.requestedWorkers)

		job := findEndpointJob(order.Status.Jobs, clusterEndpointTask)

		if job == nil || job.State != osacv1.NetworkJobStateFailed {
			return
		}

		g.Expect(job.Manager).To(Equal(osacv1.NetworkJobManagerNone))
		g.Expect(job.State).To(Equal(osacv1.NetworkJobStateFailed))
		g.Expect(job.Message).To(ContainSubstring("rejected before DNS writes"))

		apiIP, attachment = s.readyAutomaticAPIEndpoint(ctx, g)
		if apiIP == nil || attachment == nil {
			return
		}

		if !expectAutomaticAPIEndpointInput(g, order, apiIP, attachment) {
			return
		}

		evidence = observeFailedEndpointExecution(ctx, g, order, job, s.jobPods)
		if evidence == nil {
			return
		}

		attachmentJob := findEndpointJob(attachment.Status.Jobs, "attach_external_ip")
		g.Expect(attachmentJob).NotTo(BeNil())

		if attachmentJob == nil {
			return
		}

		g.Expect(attachmentJob.State).To(Equal(osacv1.NetworkJobStateSucceeded))
	}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
		"API endpoint DNS must be rejected only after the API attachment is ready and real AWX execution fails")

	Expect(evidence).NotTo(BeNil())
	AddReportEntry("Managed API endpoint playbook execution", evidence)
	Expect(apiIP).NotTo(BeNil())
	Expect(attachment).NotTo(BeNil())

	if apiIP == nil || attachment == nil {
		return
	}

	s.recordManagedEndpointProviderEvidence(ctx, apiIP, attachment)
}

// expectManagedEndpointDNSRejected verifies the order's DNS failure and ready worker prerequisites.
func expectManagedEndpointDNSRejected(g Gomega, order *osacv1.ClusterOrder, requestedWorkers int32) {
	GinkgoHelper()
	condition := meta.FindStatusCondition(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady))
	g.Expect(condition).NotTo(BeNil())

	if condition == nil {
		return
	}

	g.Expect(condition.Reason).To(Equal("DNSPublishFailed"))
	g.Expect(condition.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(condition.Message).To(ContainSubstring("rejected before DNS writes"))
	g.Expect(order.Status.Phase).To(Equal(osacv1.ClusterOrderPhaseProgressing))
	g.Expect(order.Status.ApiEndpoint).NotTo(BeEmpty())
	g.Expect(order.Status.APIURL).To(BeEmpty(), "API DNS must not be published after the pre-write rejection")
	g.Expect(order.Status.ConsoleURL).To(BeEmpty(), "ingress DNS must not be published after API DNS rejection")
	g.Expect(order.Status.APIDNSRecordsPublishedTime).To(BeNil())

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

// expectAutomaticAPIEndpointInput checks that the rejected DNS task used a ready API attachment.
func expectAutomaticAPIEndpointInput(
	g Gomega,
	order *osacv1.ClusterOrder,
	apiIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) bool {
	GinkgoHelper()
	g.Expect(attachment.Spec.ExternalIP).To(Equal(apiIP.Labels[externalIPIDLabel]))
	g.Expect(order.Status.EndpointDNSInputAddresses).To(HaveKeyWithValue(clusterEndpointTask, apiIP.Status.Address))
	g.Expect(attachment.Spec.TargetEndpoint).NotTo(BeNil())

	if attachment.Spec.TargetEndpoint == nil {
		return false
	}

	g.Expect(*attachment.Spec.TargetEndpoint).To(Equal(osacv1.ExternalIPAttachmentTargetEndpointAPI))

	return true
}

// observeFailedEndpointExecution correlates the failed task with its real AWX job and execution image.
func observeFailedEndpointExecution(
	ctx context.Context,
	g Gomega,
	order *osacv1.ClusterOrder,
	status *osacv1.NetworkJobStatus,
	jobPods *awx.JobPodObserver,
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

	job := jobs[len(jobs)-1]
	g.Expect(job.Status).To(Equal("failed"))

	if job.Status != "failed" {
		return nil
	}

	var endpointInputs struct {
		Vars struct {
			Task string `json:"task"`
		} `json:"osac_job_vars"`
	}

	g.Expect(json.Unmarshal([]byte(job.ExtraVars), &endpointInputs)).To(Succeed())
	g.Expect(endpointInputs.Vars.Task).To(Equal(clusterEndpointTask))
	g.Expect(status.JobID).To(Equal(strconv.Itoa(job.ID)))

	evidence, err := executions.CheckExecution(job, order, managedEndpointPlaybook, jobPods)
	g.Expect(err).NotTo(HaveOccurred(), "the failed DNS task must retain production AWX execution evidence")

	return evidence
}

// recordManagedEndpointProviderEvidence checks the selected manager, jobs, backend state, and cleanup identities.
func (s *clusterFixture) recordManagedEndpointProviderEvidence(
	ctx context.Context,
	apiIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) {
	GinkgoHelper()
	Expect(apiIP.Status.NetworkManagers).NotTo(BeNil())

	if apiIP.Status.NetworkManagers == nil {
		return
	}

	Expect(apiIP.Status.NetworkManagers.Fabric).NotTo(BeNil())

	if apiIP.Status.NetworkManagers.Fabric == nil {
		return
	}

	manager := apiIP.Status.NetworkManagers.Fabric.Name
	Expect(manager).NotTo(BeEmpty())
	Expect(attachment.Status.NetworkManagers).NotTo(BeNil())

	if attachment.Status.NetworkManagers == nil {
		return
	}

	Expect(attachment.Status.NetworkManagers.Fabric).NotTo(BeNil())

	if attachment.Status.NetworkManagers.Fabric == nil {
		return
	}

	Expect(attachment.Status.NetworkManagers.Fabric.Name).To(Equal(manager))
	fixtures.ExpectNetworkManagerJobs(ctx, executions, apiIP)
	fixtures.ExpectSuccessfulJobs(ctx, executions, apiIP,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectSuccessfulJobs(ctx, executions, attachment,
		"osac-aap/playbook_osac_network_task.yml", s.jobPods)
	fixtures.ExpectManagedEndpointProviderState(ctx, environment, manager, apiIP, attachment)
	s.managedAPIExternalIP = apiIP.DeepCopy()
	s.managedAPIAttachment = attachment.DeepCopy()
	s.managedEndpointFabricManager = manager
}

// readyAutomaticAPIEndpoint returns the one ready API ExternalIP and its ready automatic attachment.
func (s *clusterFixture) readyAutomaticAPIEndpoint(
	ctx context.Context,
	g Gomega,
) (*osacv1.ExternalIP, *osacv1.ExternalIPAttachment) {
	GinkgoHelper()
	labels := map[string]string{
		autoCreatedLabel: "true", autoCreatedForLabel: s.clusterID,
		autoCreatedEndpoint: "api",
	}

	var ips osacv1.ExternalIPList

	g.Expect(environment.Client.List(ctx, &ips, client.InNamespace(environment.Namespace),
		client.MatchingLabels(labels))).To(Succeed())
	g.Expect(ips.Items).To(HaveLen(1))

	if len(ips.Items) != 1 {
		return nil, nil
	}

	apiIP := ips.Items[0].DeepCopy()
	g.Expect(apiIP.Labels[autoCreatedKindLabel]).To(Equal("cluster"))
	g.Expect(apiIP.Status.Address).NotTo(BeEmpty())
	g.Expect(apiIP.Status.Attached).To(BeTrue())
	g.Expect(meta.IsStatusConditionTrue(apiIP.Status.Conditions, "Ready")).To(BeTrue())

	var attachments osacv1.ExternalIPAttachmentList

	g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace),
		client.MatchingLabels(labels))).To(Succeed())
	g.Expect(attachments.Items).To(HaveLen(1))

	if len(attachments.Items) != 1 {
		return nil, nil
	}

	attachment := attachments.Items[0].DeepCopy()
	g.Expect(meta.IsStatusConditionTrue(attachment.Status.Conditions, "Ready")).To(BeTrue())

	return apiIP, attachment
}

// awaitAutomaticAPIEndpointResourcesGone checks the operator API and provider after natural deletion.
func (s *clusterFixture) awaitAutomaticAPIEndpointResourcesGone(ctx context.Context) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	Eventually(func(g Gomega) {
		var ips osacv1.ExternalIPList

		g.Expect(environment.Client.List(ctx, &ips, client.InNamespace(environment.Namespace),
			client.MatchingLabels{autoCreatedForLabel: s.clusterID, autoCreatedEndpoint: "api"})).To(Succeed())
		g.Expect(ips.Items).To(BeEmpty())

		var attachments osacv1.ExternalIPAttachmentList

		g.Expect(environment.Client.List(ctx, &attachments, client.InNamespace(environment.Namespace),
			client.MatchingLabels{autoCreatedForLabel: s.clusterID, autoCreatedEndpoint: "api"})).To(Succeed())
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
}

// findEndpointJob returns the latest status entry for one endpoint task.
func findEndpointJob(jobs []osacv1.NetworkJobStatus, task string) *osacv1.NetworkJobStatus {
	for i := range jobs {
		if jobs[i].Task == task {
			return &jobs[i]
		}
	}

	return nil
}
