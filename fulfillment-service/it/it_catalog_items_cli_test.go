/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe("Catalog Item CLI", Label("catalog-items", "cli"), func() {
	DescribeTable("creates a VM with the CLI from a catalog item or a Template", Label("area:vmaas"), func(ctx context.Context, createFromCatalogItem bool) {
		home, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, home, userUsername, usersPassword)
		Expect(code).To(Equal(0), stderr)

		network := createNetworkFixture(ctx, usersGroup, "")
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
			Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
			Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			Published: true,
		}.Build())
		// The ComputeInstance reconciler resolves the API subnet and security group
		// to their Hub CR names before it creates the ComputeInstance CR.
		Eventually(func(g Gomega) {
			subnets := &osacv1alpha1.SubnetList{}
			g.Expect(tool.KubeClient().List(ctx, subnets,
				crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.SubnetUuid: network.subnetID},
			)).To(Succeed())
			g.Expect(subnets.Items).To(HaveLen(1))

			securityGroups := &osacv1alpha1.SecurityGroupList{}
			g.Expect(tool.KubeClient().List(ctx, securityGroups,
				crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.SecurityGroupUuid: network.securityGroupID},
			)).To(Succeed())
			g.Expect(securityGroups.Items).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())

		sourceFlag, sourceID := "--template", template
		if createFromCatalogItem {
			sourceFlag, sourceID = "--catalog-item", item.GetId()
		}
		name := resourceFixtureName()
		_, stderr, code = tool.RunCLI(ctx, home, "create", "computeinstance", sourceFlag, sourceID,
			"--name", name, "--network-attachment",
			"subnet="+network.subnetID+",security-groups="+network.securityGroupID)
		Expect(code).To(Equal(0), stderr)
		client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
		listed, err := client.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		created := listed.GetItems()[0]
		deferComputeInstanceDeletion(created.GetId(), tool.ExternalView().UserConn())
		Expect(created.GetSpec().GetTemplate().GetId()).To(Equal(template))
		if createFromCatalogItem {
			Expect(created.GetSpec().GetCatalogItem().GetId()).To(Equal(item.GetId()))
			Eventually(func(g Gomega) {
				objects := &osacv1alpha1.ComputeInstanceList{}
				g.Expect(tool.KubeClient().List(ctx, objects, crclient.MatchingLabels{labels.ComputeInstanceUuid: created.GetId()})).To(Succeed())
				g.Expect(objects.Items).To(HaveLen(1))
				g.Expect(objects.Items[0].Spec.TemplateID).To(Equal(template))
			}, time.Minute, time.Second).Should(Succeed())
		} else {
			Expect(created.GetSpec().HasCatalogItem()).To(BeFalse())
		}
	},
		Entry("from a published catalog item", true),
		Entry("directly from a Template", false),
	)

	It("shows the boot volume minimum error for both VM launch sources", Label("area:vmaas"), func(ctx context.Context) {
		home, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, home, userUsername, usersPassword)
		Expect(code).To(Equal(0), stderr)

		network := createNetworkFixture(ctx, usersGroup, "")
		image := registerBootVolumeImageFixture(ctx, new(int32(30)))
		template := createComputeInstanceBootDiskTemplateFixture(ctx, image.GetId(), 40, nil)
		item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
			Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
			Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			Published: true,
			Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
				BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: publicv1.Int32FieldPolicy_builder{Editable: publicv1.EditableInt32Field_builder{}.Build()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())

		for _, source := range []struct{ flag, id string }{
			{flag: "--template", id: template},
			{flag: "--catalog-item", id: item.GetId()},
		} {
			_, stderr, code = tool.RunCLI(ctx, home, "create", "computeinstance", source.flag, source.id,
				"--name", resourceFixtureName(), "--boot-disk-size", "20", "--network-attachment",
				"subnet="+network.subnetID+",security-groups="+network.securityGroupID)
			Expect(code).NotTo(Equal(0), "launch with %s", source.flag)
			Expect(stderr).To(ContainSubstring("Error: failed to create compute instance: rpc error: code = InvalidArgument desc = "+
				"This disk image requires at least 30 GiB. The boot volume is set to 20 GiB."), "launch with %s", source.flag)
		}
	})

	It("creates a cluster with the CLI from a catalog item and writes a ClusterOrder", Label("area:caas"), func(ctx context.Context) {
		home, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, home, userUsername, usersPassword)
		Expect(code).To(Equal(0), stderr)

		sshKeySecretName := createCatalogItemSSHKeySecretNameFixture(ctx, usersGroup)

		bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
		version := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
		template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
			Version: privatev1.ClusterVersionReference_builder{Id: version, Tenant: "shared"}.Build(),
		}.Build(), nil)
		network := createNetworkFixture(ctx, usersGroup, "")
		item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
			Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
			Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			Published: true,
			Fields: publicv1.ClusterCatalogItemFields_builder{
				NetworkAttachment: publicv1.ClusterNetworkAttachmentFieldPolicy_builder{Locked: network.clusterAttachment()}.Build(),
				NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{Locked: publicv1.ClusterNodeSetMap_builder{
					Items: map[string]*publicv1.ClusterCatalogNodeSet{
						"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 2,
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
						}.Build(),
					},
				}.Build()}.Build(),
			}.Build(),
		}.Build())
		name := resourceFixtureName()
		_, stderr, code = tool.RunCLI(ctx, home, "create", "cluster", "--catalog-item", item.GetId(), "--name", name,
			"--ssh-key", "no-such-ssh-key")
		Expect(code).ToNot(Equal(0), "unregistered Secret name must fail: %s", stderr)
		Expect(stderr).To(ContainSubstring("SSH key Secret was not found or is not visible in the selected project"))

		_, stderr, code = tool.RunCLI(ctx, home, "create", "cluster", "--catalog-item", item.GetId(), "--name", name,
			"--ssh-key", sshKeySecretName)
		Expect(code).To(Equal(0), stderr)

		client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
		listed, err := client.List(ctx, publicv1.ClustersListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		created := listed.GetItems()[0]
		deferClusterDeletion(created.GetId(), tool.ExternalView().UserConn())
		Expect(created.GetSpec().GetCatalogItem().GetId()).To(Equal(item.GetId()))
		Expect(created.GetSpec().GetTemplate().GetId()).To(Equal(template))
		Expect(created.GetSpec().GetSshKey().GetName()).To(Equal(sshKeySecretName),
			"the CLI --ssh-key flag must send a registered Secret reference")
		Expect(created.GetSpec().GetSshKey().GetId()).NotTo(BeEmpty(),
			"the reference must be canonicalized to the Secret ID")
		Eventually(func(g Gomega) {
			orders := &osacv1alpha1.ClusterOrderList{}
			g.Expect(tool.KubeClient().List(ctx, orders, crclient.MatchingLabels{labels.ClusterOrderUuid: created.GetId()})).To(Succeed())
			g.Expect(orders.Items).To(HaveLen(1))
			g.Expect(orders.Items[0].Spec.TemplateID).To(Equal(template))
		}, time.Minute, time.Second).Should(Succeed())
	})
})
