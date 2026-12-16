// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
)

const (
	virtualNetworkUUIDLabel = "osac.openshift.io/virtualnetwork-uuid"
	subnetUUIDLabel         = "osac.openshift.io/subnet-uuid"
	securityGroupUUIDLabel  = "osac.openshift.io/securitygroup-uuid"
)

// CreateVirtualNetwork creates a tenant VirtualNetwork through the public API.
func CreateVirtualNetwork(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	name, ipv4CIDR string,
) *publicv1.VirtualNetwork {
	GinkgoHelper()

	response, err := publicv1.NewVirtualNetworksClient(tool.ExternalView().UserConn()).Create(
		ctx,
		publicv1.VirtualNetworksCreateRequest_builder{
			Object: publicv1.VirtualNetwork_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec:     publicv1.VirtualNetworkSpec_builder{Ipv4Cidr: &ipv4CIDR}.Build(),
			}.Build(),
		}.Build(),
	)
	Expect(err).NotTo(HaveOccurred())

	return response.GetObject()
}

// WaitVirtualNetworkReady waits for hub projection, AWX jobs (when enabled), and READY, then returns the hub resource.
func WaitVirtualNetworkReady(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	network *publicv1.VirtualNetwork,
) *osacv1.VirtualNetwork {
	GinkgoHelper()

	var resources osacv1.VirtualNetworkList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			virtualNetworkUUIDLabel: network.GetId(),
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "VirtualNetwork must project into the networking hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())

	if executions.NetworkingEnabled {
		ExpectSuccessfulJobs(ctx, executions, &resources.Items[0], networkPlaybook, pods)
	} else {
		Expect(resources.Items[0].Status.Jobs).To(BeEmpty(),
			"networking-disabled must not launch VirtualNetwork manager jobs")
	}

	Eventually(func(g Gomega) {
		observed, err := publicv1.NewVirtualNetworksClient(tool.ExternalView().UserConn()).Get(
			ctx,
			publicv1.VirtualNetworksGetRequest_builder{Id: network.GetId()}.Build(),
		)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(observed.GetObject().GetStatus().GetState()).To(Equal(
			publicv1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
		))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

	return resources.Items[0].DeepCopy()
}

// DeleteVirtualNetwork deletes a VirtualNetwork and waits until Get returns NotFound.
func DeleteVirtualNetwork(ctx SpecContext, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	networks := publicv1.NewVirtualNetworksClient(tool.ExternalView().UserConn())
	_, err := networks.Delete(ctx, publicv1.VirtualNetworksDeleteRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())

	Eventually(func(g Gomega) {
		_, getErr := networks.Get(ctx, publicv1.VirtualNetworksGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

// CreateSubnet creates a Subnet on a READY VirtualNetwork through the public API.
func CreateSubnet(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	name, virtualNetworkID, ipv4CIDR string,
) *publicv1.Subnet {
	GinkgoHelper()

	response, err := publicv1.NewSubnetsClient(tool.ExternalView().UserConn()).Create(
		ctx,
		publicv1.SubnetsCreateRequest_builder{
			Object: publicv1.Subnet_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec: publicv1.SubnetSpec_builder{
					VirtualNetwork: publicv1.VirtualNetworkLocalReference_builder{Id: virtualNetworkID}.Build(),
					Ipv4Cidr:       &ipv4CIDR,
				}.Build(),
			}.Build(),
		}.Build(),
	)
	Expect(err).NotTo(HaveOccurred())

	return response.GetObject()
}

// WaitSubnetReady waits for hub projection, AWX jobs (when enabled), and READY, then returns the hub resource.
//
//nolint:dupl // Subnet and SecurityGroup waits share structure but differ by typed clients/lists.
func WaitSubnetReady(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	subnet *publicv1.Subnet,
) *osacv1.Subnet {
	GinkgoHelper()

	var resources osacv1.SubnetList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			subnetUUIDLabel: subnet.GetId(),
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "Subnet must project into the networking hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())

	if executions.NetworkingEnabled {
		ExpectSuccessfulJobs(ctx, executions, &resources.Items[0], networkPlaybook, pods)
	}

	Eventually(func(g Gomega) {
		observed, err := publicv1.NewSubnetsClient(tool.ExternalView().UserConn()).Get(
			ctx,
			publicv1.SubnetsGetRequest_builder{Id: subnet.GetId()}.Build(),
		)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(observed.GetObject().GetStatus().GetState()).To(Equal(
			publicv1.SubnetState_SUBNET_STATE_READY,
		))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

	return resources.Items[0].DeepCopy()
}

// DeleteSubnet deletes a Subnet and waits until Get returns NotFound.
func DeleteSubnet(ctx SpecContext, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	subnets := publicv1.NewSubnetsClient(tool.ExternalView().UserConn())
	_, err := subnets.Delete(ctx, publicv1.SubnetsDeleteRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())

	Eventually(func(g Gomega) {
		_, getErr := subnets.Get(ctx, publicv1.SubnetsGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

// CreateSecurityGroup creates a SecurityGroup on a READY VirtualNetwork through the public API.
func CreateSecurityGroup(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	name, virtualNetworkID string,
	ingress []*publicv1.SecurityRule,
) *publicv1.SecurityGroup {
	GinkgoHelper()

	response, err := publicv1.NewSecurityGroupsClient(tool.ExternalView().UserConn()).Create(
		ctx,
		publicv1.SecurityGroupsCreateRequest_builder{
			Object: publicv1.SecurityGroup_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec: publicv1.SecurityGroupSpec_builder{
					VirtualNetwork: publicv1.VirtualNetworkLocalReference_builder{Id: virtualNetworkID}.Build(),
					Ingress:        ingress,
				}.Build(),
			}.Build(),
		}.Build(),
	)
	Expect(err).NotTo(HaveOccurred())

	return response.GetObject()
}

// WaitSecurityGroupReady waits for hub projection, AWX jobs (when enabled), and READY, then returns the hub resource.
//
//nolint:dupl // Subnet and SecurityGroup waits share structure but differ by typed clients/lists.
func WaitSecurityGroupReady(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	group *publicv1.SecurityGroup,
) *osacv1.SecurityGroup {
	GinkgoHelper()

	var resources osacv1.SecurityGroupList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			securityGroupUUIDLabel: group.GetId(),
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "SecurityGroup must project into the networking hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())

	if executions.NetworkingEnabled {
		ExpectSuccessfulJobs(ctx, executions, &resources.Items[0], networkPlaybook, pods)
	}

	Eventually(func(g Gomega) {
		observed, err := publicv1.NewSecurityGroupsClient(tool.ExternalView().UserConn()).Get(
			ctx,
			publicv1.SecurityGroupsGetRequest_builder{Id: group.GetId()}.Build(),
		)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(observed.GetObject().GetStatus().GetState()).To(Equal(
			publicv1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
		))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

	return resources.Items[0].DeepCopy()
}

// DeleteSecurityGroup deletes a SecurityGroup and waits until Get returns NotFound.
func DeleteSecurityGroup(ctx SpecContext, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	groups := publicv1.NewSecurityGroupsClient(tool.ExternalView().UserConn())
	_, err := groups.Delete(ctx, publicv1.SecurityGroupsDeleteRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())

	Eventually(func(g Gomega) {
		_, getErr := groups.Get(ctx, publicv1.SecurityGroupsGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

// TCPIngressRule builds a simple TCP ingress SecurityRule.
func TCPIngressRule(cidr string, port int32) *publicv1.SecurityRule {
	return publicv1.SecurityRule_builder{
		Protocol: publicv1.Protocol_PROTOCOL_TCP,
		Ipv4Cidr: &cidr,
		PortFrom: &port,
		PortTo:   &port,
	}.Build()
}

// ProfileOwnsScenario reports whether the installed profile lists the scenario ID.
func ProfileOwnsScenario(profileName, scenarioID string) bool {
	catalog, err := scenarios.Load()
	if err != nil {
		return false
	}

	for _, scenario := range catalog.ForProfile(profileName) {
		if scenario.ID == scenarioID {
			return true
		}
	}

	return false
}

// SkipUnlessScenario skips the current spec when the profile does not own scenarioID.
func SkipUnlessScenario(executions *awx.Installation, scenarioID string) {
	GinkgoHelper()

	if !ProfileOwnsScenario(executions.ProfileName, scenarioID) {
		Skip(fmt.Sprintf("profile %s does not own scenario %s", executions.ProfileName, scenarioID))
	}
}
