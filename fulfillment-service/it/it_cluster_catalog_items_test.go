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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe("Cluster Catalog Items", Label("catalog-items"), func() {
	Context("Provisioning and field governance", func() {
		It("resolves typed fields and atomic node maps from the request or catalog policy", func(ctx context.Context) {
			By("authoring a tenant offering with network and node-set policies")
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			secret := createCatalogItemPullSecretFixture(ctx, usersGroup)
			sshKeySecret := createCatalogItemSSHKeySecretFixture(ctx, usersGroup)
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			extraBmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			version := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			overrideVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.0")
			template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
				Network: privatev1.ClusterNetwork_builder{PodCidr: new("10.128.0.0/14"), ServiceCidr: new("172.30.0.0/16")}.Build(),
			}.Build(), clusterCatalogItemParameterDefinitions())
			fields := publicv1.ClusterCatalogItemFields_builder{
				Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
					Editable: publicv1.EditableClusterVersionReferenceField_builder{
						DefaultValue: publicv1.ClusterVersionReference_builder{Id: version, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
				SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{
					Editable: publicv1.EditableFullSecretReferenceField_builder{
						DefaultValue: publicv1.SecretReference_builder{Id: sshKeySecret}.Build(),
					}.Build(),
				}.Build(),
				PullSecretSecret: publicv1.SecretReferenceFieldPolicy_builder{
					Locked: publicv1.SecretLocalReference_builder{Id: secret}.Build(),
				}.Build(),
				Network: publicv1.ClusterNetworkFieldPolicies_builder{
					PodCidr: publicv1.StringFieldPolicy_builder{Locked: new("10.132.1.1/14")}.Build(),
					ServiceCidr: publicv1.StringFieldPolicy_builder{
						Editable: publicv1.EditableStringField_builder{DefaultValue: new("172.31.0.0/16")}.Build(),
					}.Build(),
				}.Build(),
				NetworkAttachment: publicv1.ClusterNetworkAttachmentFieldPolicy_builder{Locked: network.clusterAttachment()}.Build(),

				NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{
					Editable: publicv1.EditableClusterNodeSetMap_builder{
						DefaultValue: publicv1.ClusterNodeSetMap_builder{
							Items: map[string]*publicv1.ClusterCatalogNodeSet{
								"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 4,
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
				AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
			}.Build()

			items := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:           publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:           publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published:          true,
				Fields:             fields,
				TemplateParameters: catalogItemParameterPolicies(),
			}.Build())
			Expect(item.GetFields().GetNetwork().GetPodCidr().GetLocked()).To(Equal("10.132.0.0/14"))
			Expect(item.GetFields().GetNodeSets().GetEditable().GetDefaultValue().GetItems()["workers"].GetBareMetal().GetInstanceType().GetId()).To(Equal(bmit))

			By("creating a cluster with caller-selected version and node set")
			request := publicv1.ClusterSpec_builder{
				Version:     publicv1.ClusterVersionReference_builder{Id: overrideVersion, Tenant: "shared"}.Build(),
				CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				Network:     publicv1.ClusterNetwork_builder{ServiceCidr: new("172.32.0.0/16")}.Build(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{
					"extra": publicv1.ClusterNodeSet_builder{
						BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: extraBmit, Tenant: "shared"}.Build()}.Build(),
						Size:      new(int32(3)),
					}.Build(),
				},
				TemplateParameters: map[string]*anypb.Any{"size": catalogItemParameterValue(wrapperspb.Int32(0))},
			}.Build()
			created, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), request)
			Expect(e).NotTo(HaveOccurred())

			By("checking that request NodeSets override the catalog default")
			client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
			persisted, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			spec := persisted.GetObject().GetSpec()
			Expect(spec.GetVersion().GetId()).To(Equal(overrideVersion))

			Expect(spec.GetNetwork().GetPodCidr()).To(Equal("10.132.0.0/14"))
			Expect(spec.GetNetwork().GetServiceCidr()).To(Equal("172.32.0.0/16"))
			Expect(spec.GetSshKey().GetId()).To(Equal(sshKeySecret))
			Expect(spec.GetPullSecretSecret().GetId()).To(Equal(secret))
			Expect(spec.GetNetworkAttachment().GetSubnet().GetId()).To(Equal(network.subnetID))
			Expect(spec.GetNetworkAttachment().GetSecurityGroups()[0].GetId()).To(Equal(network.securityGroupID))
			Expect(spec.GetNodeSets()).To(HaveLen(1))
			Expect(spec.GetNodeSets()["extra"].GetBareMetal().GetInstanceType().GetId()).To(Equal(extraBmit))
			Expect(spec.GetNodeSets()).NotTo(HaveKey("workers"))
			Expect(spec.HasAutoExternalIpAttachment()).To(BeTrue())
			Expect(spec.GetAutoExternalIpAttachment()).To(BeFalse())
			Expect(spec.GetTemplate().GetId()).To(Equal(template))
			Expect(proto.Equal(spec.GetTemplateParameters()["enabled"], catalogItemParameterValue(wrapperspb.Bool(false)))).To(BeTrue())
			Expect(proto.Equal(spec.GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(0)))).To(BeTrue())
			Expect(proto.Equal(spec.GetTemplateParameters()["ordinary"], catalogItemParameterValue(wrapperspb.String("template")))).To(BeTrue())
			By("materializing the catalog NodeSet default without template hardware")
			defaulted, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NodeSets:    map[string]*publicv1.ClusterNodeSet{},
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			persistedDefaults, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: defaulted.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			defaulted = persistedDefaults.GetObject()
			Expect(defaulted.GetSpec().GetVersion().GetId()).To(Equal(version))
			Expect(proto.Equal(defaulted.GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(20)))).To(BeTrue())
			Expect(defaulted.GetSpec().GetNodeSets()["workers"].GetSize()).To(Equal(int32(4)))
			Expect(defaulted.GetSpec().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetId()).To(Equal(bmit))

			By("rejecting caller inputs that conflict with locked policies or lack hardware")
			type invalidInput struct {
				name string
				set  func(*publicv1.ClusterSpec)
			}
			inputs := []invalidInput{
				{
					name: "identical locked CIDR",
					set: func(s *publicv1.ClusterSpec) {
						s.GetNetwork().SetPodCidr("10.132.0.0/14")
					},
				},
				{
					name: "identical locked Secret",
					set: func(s *publicv1.ClusterSpec) {
						s.SetPullSecretSecret(publicv1.SecretLocalReference_builder{Id: secret}.Build())
					},
				},
				{
					name: "identical locked attachment",
					set: func(s *publicv1.ClusterSpec) {
						s.SetNetworkAttachment(network.clusterAttachment())
					},
				},
				{
					name: "explicit false",
					set: func(s *publicv1.ClusterSpec) {
						s.SetAutoExternalIpAttachment(false)
					},
				},
				{
					name: "new key missing bare metal instance type",
					set: func(s *publicv1.ClusterSpec) {
						s.SetNodeSets(map[string]*publicv1.ClusterNodeSet{
							"extra": publicv1.ClusterNodeSet_builder{Size: new(int32(3))}.Build(),
						})
					},
				},
				{
					name: "invalid numeric zero",
					set: func(s *publicv1.ClusterSpec) {
						s.GetNodeSets()["extra"].SetSize(0)
					},
				},
				{
					name: "locked parameter",
					set: func(s *publicv1.ClusterSpec) {
						s.GetTemplateParameters()["enabled"] = catalogItemParameterValue(wrapperspb.Bool(false))
					},
				},
			}
			for _, input := range inputs {
				By(input.name)
				s := proto.Clone(request).(*publicv1.ClusterSpec)
				input.set(s)
				_, e = createClusterFixture(ctx, tool.ExternalView().UserConn(), s)
				expectCatalogItemStatusCode(e, codes.InvalidArgument)
			}
			By("switching the whole-map policy to locked and rejecting identical caller input")
			locked := publicv1.ClusterNodeSetMap_builder{
				Items: map[string]*publicv1.ClusterCatalogNodeSet{
					"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 4,
						BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
					}.Build(),
				},
			}.Build()
			_, e = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ClusterCatalogItemFields_builder{
						NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{Locked: locked}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.node_sets"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			_, e = createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{
					"workers": publicv1.ClusterNodeSet_builder{Size: new(int32(4))}.Build(),
				},
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)

			By("replacing the network policies and reading back both CIDRs")
			_, e = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ClusterCatalogItemFields_builder{
						Network: publicv1.ClusterNetworkFieldPolicies_builder{
							PodCidr:     publicv1.StringFieldPolicy_builder{Editable: publicv1.EditableStringField_builder{}.Build()}.Build(),
							ServiceCidr: publicv1.StringFieldPolicy_builder{Locked: new("172.31.0.0/16")}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.network"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			changed, e := items.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(changed.GetObject().GetFields().GetNetwork().GetPodCidr().GetEditable()).NotTo(BeNil())
			Expect(changed.GetObject().GetFields().GetNetwork().GetPodCidr().GetEditable().HasDefaultValue()).To(BeFalse())
			Expect(changed.GetObject().GetFields().GetNetwork().GetServiceCidr().GetLocked()).To(Equal("172.31.0.0/16"))

			By("clearing the network policies without changing the node-set policy")
			_, e = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: item.GetId(), Fields: publicv1.ClusterCatalogItemFields_builder{}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.network"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			changed, e = items.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(changed.GetObject().GetFields().GetNetwork()).To(BeNil())
			Expect(changed.GetObject().GetFields().GetNodeSets().GetLocked()).NotTo(BeNil())
		})
		It("writes a catalog item's default version image to the ClusterOrder", func(ctx context.Context) {
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			templateVersion := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			catalogVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.0")
			template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
				Version: privatev1.ClusterVersionReference_builder{Id: templateVersion, Tenant: "shared"}.Build(),
			}.Build(), nil)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
						Editable: publicv1.EditableClusterVersionReferenceField_builder{
							DefaultValue: publicv1.ClusterVersionReference_builder{Id: catalogVersion, Tenant: "shared"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			created, err := createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachment: network.clusterAttachment(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
					Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
				}.Build()},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			stored, err := publicv1.NewClustersClient(tool.ExternalView().UserConn()).Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal(catalogVersion))

			By("checking that Fulfillment wrote the catalog version's image to the ClusterOrder")
			Eventually(func(g Gomega) {
				orders := &osacv1alpha1.ClusterOrderList{}
				g.Expect(tool.KubeClient().List(ctx, orders, crclient.MatchingLabels{labels.ClusterOrderUuid: created.GetId()})).To(Succeed())
				g.Expect(orders.Items).To(HaveLen(1))
				g.Expect(orders.Items[0].Spec.TemplateID).To(Equal(template))
				g.Expect(orders.Items[0].Spec.ReleaseImage).To(Equal("quay.io/openshift-release-dev/ocp-release:4.21.0-multi"))
			}, time.Minute, time.Second).Should(Succeed())
		})
		It("falls through to Template and system values and supports dry-run and direct creation", func(ctx context.Context) {
			By("authoring a shared offering with Template and catalog defaults")
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			version := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			sshKeySecret := createCatalogItemSSHKeySecretFixture(ctx, usersGroup)
			template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
				Version: privatev1.ClusterVersionReference_builder{Id: version, Tenant: "shared"}.Build(),
				SshKey:  privatev1.SecretReference_builder{Id: sshKeySecret}.Build(),
			}.Build(), nil, usersGroup)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: usersGroup}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
						Editable: publicv1.EditableClusterVersionReferenceField_builder{}.Build(),
					}.Build(),
					PullSecretSecret: publicv1.SecretReferenceFieldPolicy_builder{
						Editable: publicv1.EditableSecretReferenceField_builder{}.Build(),
					}.Build(),
					AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{
						Editable: publicv1.EditableBoolField_builder{DefaultValue: new(true)}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			secret := createCatalogItemPullSecretFixture(ctx, usersGroup)
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
			networks := privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn())
			subnets := privatev1.NewSubnetsClient(tool.InternalView().AdminConn())
			beforeNetworks, err := networks.List(ctx, privatev1.VirtualNetworksListRequest_builder{}.Build())
			Expect(err).NotTo(HaveOccurred())
			beforeSubnets, err := subnets.List(ctx, privatev1.SubnetsListRequest_builder{}.Build())
			Expect(err).NotTo(HaveOccurred())
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			name := catalogItemFixtureName()
			By("validating a dry-run cluster without storing network resources")
			result, e := client.Create(dry, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						PullSecretSecret:  publicv1.SecretLocalReference_builder{Id: secret}.Build(),
						NetworkAttachment: network.clusterAttachment(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
							Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
						}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(result.GetObject().GetSpec().GetVersion().GetId()).To(Equal(version))
			Expect(result.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(sshKeySecret))
			Expect(result.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal(secret))
			Expect(result.GetObject().GetSpec().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetId()).To(Equal(bmit))
			listed, e := client.List(ctx, publicv1.ClustersListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			afterNetworks, err := networks.List(ctx, privatev1.VirtualNetworksListRequest_builder{}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(afterNetworks.GetTotal()).To(Equal(beforeNetworks.GetTotal()))
			afterSubnets, err := subnets.List(ctx, privatev1.SubnetsListRequest_builder{}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(afterSubnets.GetTotal()).To(Equal(beforeSubnets.GetTotal()))
			By("rejecting a request that names both the catalog item and its Template")
			_, e = client.Create(dry, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template:    publicv1.ClusterTemplateReference_builder{Id: template, Tenant: usersGroup}.Build(),
						CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
			By("rejecting creation without a Catalog Item or Template")
			_, e = client.Create(dry, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
					Spec:     publicv1.ClusterSpec_builder{}.Build(),
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
			By("creating directly from a Template with its version default")

			direct, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				Template:          publicv1.ClusterTemplateReference_builder{Id: template, Tenant: usersGroup}.Build(),
				NetworkAttachment: network.clusterAttachment(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
					Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
				}.Build()},
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(direct.GetSpec().HasCatalogItem()).To(BeFalse())
			Expect(direct.GetSpec().GetVersion().GetId()).To(Equal(version))
			By("falling back to the system version without an authored default")
			systemTemplate := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			system, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				Template:          publicv1.ClusterTemplateReference_builder{Id: systemTemplate, Tenant: "shared"}.Build(),
				NetworkAttachment: network.clusterAttachment(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
					Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
				}.Build()},
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(system.GetSpec().GetVersion().GetId()).NotTo(BeEmpty())
		})

		It("validates caller compatibility and checks readiness again after policy materialization", func(ctx context.Context) {
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			other := createCatalogItemNetworkInClassFixture(ctx, usersGroup, "", network.networkClassID)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					NetworkAttachment: publicv1.ClusterNetworkAttachmentFieldPolicy_builder{
						Editable: publicv1.EditableClusterNetworkAttachmentField_builder{DefaultValue: network.clusterAttachment()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			bad := network.clusterAttachment()
			bad.SetSecurityGroups([]*publicv1.SecurityGroupLocalReference{
				publicv1.SecurityGroupLocalReference_builder{Id: other.securityGroupID}.Build(),
			})
			client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
			request := publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						NetworkAttachment: bad,
						NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
							Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
						}.Build()},
					}.Build(),
				}.Build(),
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			_, err := client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			request.GetObject().GetSpec().ClearNetworkAttachment()
			setCatalogItemSubnetFixtureState(ctx, network.subnetID, privatev1.SubnetState_SUBNET_STATE_PENDING)
			_, err = client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
		})
	})
	Context("Template parameters", func() {
		It("distinguishes editable required input from Template defaults and invalid values", func(ctx context.Context) {
			By("publishing a cluster offering with a required editable parameter")
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, clusterCatalogItemParameterDefinitions())
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				TemplateParameters: map[string]*publicv1.TemplateParameterPolicy{
					"enabled": publicv1.TemplateParameterPolicy_builder{
						Editable: publicv1.EditableTemplateParameter_builder{}.Build(),
					}.Build(),
					"size": publicv1.TemplateParameterPolicy_builder{
						Editable: publicv1.EditableTemplateParameter_builder{}.Build(),
					}.Build(),
				},
			}.Build())
			client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
			request := publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						NetworkAttachment: network.clusterAttachment(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
							Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
						}.Build()},
					}.Build(),
				}.Build(),
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")

			By("rejecting a cluster request that omits the required parameter")
			_, err := client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)

			By("accepting caller input and applying the Template size default")
			request.GetObject().GetSpec().SetTemplateParameters(map[string]*anypb.Any{
				"enabled":  catalogItemParameterValue(wrapperspb.Bool(false)),
				"ordinary": catalogItemParameterValue(wrapperspb.String("user")),
			})
			response, err := client.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(response.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(10)))).To(BeTrue())
			Expect(proto.Equal(response.GetObject().GetSpec().GetTemplateParameters()["ordinary"], catalogItemParameterValue(wrapperspb.String("user")))).To(BeTrue())

			By("rejecting malformed and unknown Template parameters")
			for _, tc := range []struct {
				name       string
				parameters map[string]*anypb.Any
			}{
				{
					name: "wrong parameter type",
					parameters: map[string]*anypb.Any{
						"enabled": catalogItemParameterValue(wrapperspb.String("false")),
					},
				},
				{
					name: "unknown parameter",
					parameters: map[string]*anypb.Any{
						"enabled": catalogItemParameterValue(wrapperspb.Bool(false)),
						"unknown": catalogItemParameterValue(wrapperspb.Bool(true)),
					},
				},
			} {
				By(tc.name)
				request.GetObject().GetSpec().SetTemplateParameters(tc.parameters)
				_, err = client.Create(dry, request)
				expectCatalogItemStatusCode(err, codes.InvalidArgument)
			}
		})
	})

	Context("Authoring and publication", func() {
		It("lets a Tenant Admin publish governed items for members of that tenant", func(ctx context.Context) {
			By("creating an unpublished catalog item as a tenant admin")
			version := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
				Version: privatev1.ClusterVersionReference_builder{Id: version, Tenant: "shared"}.Build(),
			}.Build(), nil)
			tenant, conn := createCatalogItemTenantAdminFixture(ctx)
			items := publicv1.NewClusterCatalogItemsClient(conn)
			owned := createClusterCatalogItemFixture(ctx, conn, publicv1.ClusterCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
				Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			Expect(owned.GetMetadata().GetTenant()).To(Equal(tenant), "catalog item should belong to the tenant admin's tenant")

			By("publishing governed fields for members of the tenant")
			memberConn := createCatalogItemMemberFixture(ctx, tenant)
			memberItems := publicv1.NewClusterCatalogItemsClient(memberConn)
			tenantSSHKeySecret := createCatalogItemSSHKeySecretFixture(ctx, tenant)
			_, err := items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{Id: owned.GetId(), Published: true,
					Fields: publicv1.ClusterCatalogItemFields_builder{
						SshKey:                   publicv1.FullSecretReferenceFieldPolicy_builder{Editable: publicv1.EditableFullSecretReferenceField_builder{DefaultValue: publicv1.SecretReference_builder{Id: tenantSSHKeySecret}.Build()}.Build()}.Build(),
						AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
					}.Build(),
				}.Build(), UpdateMask: catalogItemUpdateMask("published", "fields"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			visible, err := memberItems.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(visible.GetObject().GetFields().GetSshKey().GetEditable().GetDefaultValue().GetId()).To(Equal(tenantSSHKeySecret))
			Expect(visible.GetObject().GetFields().GetAutoExternalIpAttachment().HasLocked()).To(BeTrue())
			Expect(visible.GetObject().GetFields().GetAutoExternalIpAttachment().GetLocked()).To(BeFalse())

			By("provisioning a cluster as a member with an editable override")
			network := createCatalogItemNetworkFixture(ctx, tenant, "")
			memberSSHKeySecret := createCatalogItemSSHKeySecretFixture(ctx, tenant)
			spec := publicv1.ClusterSpec_builder{
				CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: owned.GetId(), Tenant: owned.GetMetadata().GetTenant()}.Build(),
				SshKey:            publicv1.SecretReference_builder{Id: memberSSHKeySecret}.Build(),
				NetworkAttachment: network.clusterAttachment(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
					Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
				}.Build()},
			}.Build()
			created, err := createClusterFixture(ctx, memberConn, spec)
			Expect(err).NotTo(HaveOccurred())
			objects := publicv1.NewClustersClient(memberConn)
			stored, err := objects.Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(stored.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(memberSSHKeySecret))
			Expect(stored.GetObject().GetSpec().HasAutoExternalIpAttachment()).To(BeTrue())
			Expect(stored.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeFalse())

			By("hiding the tenant catalog item from an unrelated tenant")
			outsider := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().UserConn())
			_, err = outsider.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			hidden, err := outsider.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(hidden.GetItems()).To(BeEmpty())
			_, err = createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
				CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: owned.GetId(), Tenant: owned.GetMetadata().GetTenant()}.Build(),
			}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)

			By("denying catalog deletion to a tenant member")
			_, err = memberItems.Delete(ctx, publicv1.ClusterCatalogItemsDeleteRequest_builder{Id: owned.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.PermissionDenied)

			By("stopping new member provisioning after unpublishing")
			_, err = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: owned.GetId(), Published: false}.Build(),
				UpdateMask: catalogItemUpdateMask("published"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = createClusterFixture(ctx, memberConn, spec)
			expectCatalogItemStatusCode(err, codes.NotFound)
			_, err = memberItems.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			unpublished, err := memberItems.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(unpublished.GetItems()).To(HaveLen(1))
			published, err := memberItems.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(published.GetItems()).To(BeEmpty())
		})

		It("lists shared published items and protects provider authoring", func(ctx context.Context) {
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			_, conn := createCatalogItemTenantAdminFixture(ctx)
			items := publicv1.NewClusterCatalogItemsClient(conn)
			user := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().UserConn())
			shared := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
				Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			Expect(shared.GetMetadata().GetTenant()).To(Equal("shared"))
			_, err := user.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: shared.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			unpublished, err := user.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + shared.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(unpublished.GetItems()).To(HaveLen(1))
			_, err = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: shared.GetId(), Title: "Foreign edit"}.Build(),
				UpdateMask: catalogItemUpdateMask("title"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.PermissionDenied)
			listed, err := user.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + shared.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			provider := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			_, err = provider.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: shared.GetId(), Published: true}.Build(),
				UpdateMask: catalogItemUpdateMask("published"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			listed, err = user.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + shared.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
		})
		It("updates a catalog item title and removes the item on deletion", func(ctx context.Context) {
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			name := catalogItemFixtureName()
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Title:    name,
			}.Build())
			client := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			listed, err := client.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + item.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			Expect(listed.GetItems()[0].GetTitle()).To(Equal(name))

			By("updating the title and reading it back")
			_, err = client.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: item.GetId(), Title: "Updated cluster catalog item"}.Build(),
				UpdateMask: catalogItemUpdateMask("title"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			titled, err := client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(titled.GetObject().GetTitle()).To(Equal("Updated cluster catalog item"))

			By("deleting the catalog item and checking that it cannot be found")
			_, err = client.Delete(ctx, publicv1.ClusterCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			deleted, err := client.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.id == '" + item.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(deleted.GetItems()).To(BeEmpty())
		})
		It("keeps unmasked policies and atomically rejects invalid merged candidates", func(ctx context.Context) {
			By("authoring an offering with two field policies")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			sshKeySecret := createCatalogItemSSHKeySecretFixture(ctx, usersGroup)
			replacementSSHKeySecret := createCatalogItemSSHKeySecretFixture(ctx, usersGroup)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					SshKey:                   publicv1.FullSecretReferenceFieldPolicy_builder{Locked: publicv1.SecretReference_builder{Id: sshKeySecret}.Build()}.Build(),
					AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())

			By("editing one policy while retaining the other")
			_, err := client.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ClusterCatalogItemFields_builder{
						SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{
							Editable: publicv1.EditableFullSecretReferenceField_builder{
								DefaultValue: publicv1.SecretReference_builder{Id: replacementSSHKeySecret}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.ssh_key"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			before, err := client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(before.GetObject().GetFields().GetAutoExternalIpAttachment().HasLocked()).To(BeTrue())
			Expect(before.GetObject().GetFields().GetAutoExternalIpAttachment().GetLocked()).To(BeFalse())
			Expect(before.GetObject().GetFields().GetSshKey().HasLocked()).To(BeFalse())
			Expect(before.GetObject().GetFields().GetSshKey().GetEditable().GetDefaultValue().GetId()).To(Equal(replacementSSHKeySecret))

			By("rejecting an invalid policy without changing the catalog item title")
			_, err = client.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id:    item.GetId(),
					Title: "must not persist",
					Fields: publicv1.ClusterCatalogItemFields_builder{
						SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("title",
					"fields.ssh_key"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			after, err := client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())

			By("clearing all field policies explicitly")
			_, err = client.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id:     item.GetId(),
					Fields: publicv1.ClusterCatalogItemFields_builder{}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			after, err = client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(after.GetObject().GetFields().GetSshKey()).To(BeNil())
			Expect(after.GetObject().GetFields().GetAutoExternalIpAttachment()).To(BeNil())
		})
		DescribeTable("rejects invalid governed node maps without changing the stored catalog item", func(ctx context.Context, invalidPolicy func(context.Context) *publicv1.ClusterNodeSetMapPolicy) {
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{
						Locked: publicv1.ClusterNodeSetMap_builder{
							Items: map[string]*publicv1.ClusterCatalogNodeSet{
								"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 4,
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			before, err := client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = client.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id: item.GetId(), Title: "must not persist",
					Fields: publicv1.ClusterCatalogItemFields_builder{NodeSets: invalidPolicy(ctx)}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("title", "fields.node_sets"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			after, err := client.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
		},
			Entry("empty locked map", func(context.Context) *publicv1.ClusterNodeSetMapPolicy {
				return publicv1.ClusterNodeSetMapPolicy_builder{Locked: publicv1.ClusterNodeSetMap_builder{}.Build()}.Build()
			}),
			Entry("empty editable default map", func(context.Context) *publicv1.ClusterNodeSetMapPolicy {
				return publicv1.ClusterNodeSetMapPolicy_builder{
					Editable: publicv1.EditableClusterNodeSetMap_builder{DefaultValue: publicv1.ClusterNodeSetMap_builder{}.Build()}.Build(),
				}.Build()
			}),
			Entry("zero node count", func(context.Context) *publicv1.ClusterNodeSetMapPolicy {
				return publicv1.ClusterNodeSetMapPolicy_builder{
					Locked: publicv1.ClusterNodeSetMap_builder{
						Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 0}.Build(),
						},
					}.Build(),
				}.Build()
			}),
			Entry("missing BareMetalInstanceType object", func(context.Context) *publicv1.ClusterNodeSetMapPolicy {
				return publicv1.ClusterNodeSetMapPolicy_builder{
					Locked: publicv1.ClusterNodeSetMap_builder{
						Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"workers": publicv1.ClusterCatalogNodeSet_builder{
								Size:      3,
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Name: "missing-type", Tenant: "shared"}.Build()}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build()
			}),
			Entry("additional key without BareMetalInstanceType", func(context.Context) *publicv1.ClusterNodeSetMapPolicy {
				return publicv1.ClusterNodeSetMapPolicy_builder{
					Locked: publicv1.ClusterNodeSetMap_builder{
						Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"extra": publicv1.ClusterCatalogNodeSet_builder{Size: 3}.Build(),
						},
					}.Build(),
				}.Build()
			}),
		)

		DescribeTable("rejects pull secret policies that reference another tenant's secret", func(ctx context.Context, catalogTenant, secretTenant string, useEditableDefault bool) {
			secret := createCatalogItemPullSecretFixture(ctx, secretTenant)
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			ref := publicv1.SecretLocalReference_builder{Id: secret}.Build()
			policy := publicv1.SecretReferenceFieldPolicy_builder{Locked: ref}.Build()
			if useEditableDefault {
				policy = publicv1.SecretReferenceFieldPolicy_builder{
					Editable: publicv1.EditableSecretReferenceField_builder{DefaultValue: ref}.Build(),
				}.Build()
			}
			client := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			name := catalogItemFixtureName()
			_, err := client.Create(ctx, publicv1.ClusterCatalogItemsCreateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Metadata: publicv1.Metadata_builder{Name: name, Tenant: catalogTenant}.Build(),
					Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					Fields:   publicv1.ClusterCatalogItemFields_builder{PullSecretSecret: policy}.Build(),
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			listed, err := client.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
		},
			Entry("a tenant catalog item cannot lock another tenant's secret", usersGroup, "development", false),
			Entry("a shared catalog item cannot lock a tenant's secret", "", usersGroup, false),
			Entry("rejects a tenant-owned pull secret as the default for a shared catalog item", "", usersGroup, true),
		)
	})
	Context("Referenced objects", func() {
		It("protects its immutable Template in a draft and releases it on catalog item deletion", func(ctx context.Context) {
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
				Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			templates := privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
			_, err := templates.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: template}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
			_, err = publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn()).Delete(ctx, publicv1.ClusterCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = templates.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: template}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
		It("protects referenced objects through publication and policy changes", func(ctx context.Context) {
			By("authoring a published cluster offering with a locked dependency")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			id := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			items := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			dependencies := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
						Locked: publicv1.ClusterVersionReference_builder{Id: id, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())

			By("blocking deletion while the dependency is locked")
			_, err := dependencies.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: id}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("retaining protection after unpublishing and switching to an editable default")
			_, err = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id:        item.GetId(),
					Published: false,
					Fields: publicv1.ClusterCatalogItemFields_builder{
						Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
							Editable: publicv1.EditableClusterVersionReferenceField_builder{
								DefaultValue: publicv1.ClusterVersionReference_builder{Id: id, Tenant: "shared"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("published", "fields.version"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = dependencies.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: id}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("clearing the dependency policy")
			_, err = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{Id: item.GetId()}.Build(), UpdateMask: catalogItemUpdateMask("fields.version"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			By("releasing the dependency after the last policy reference is cleared")
			_, err = dependencies.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		It("prevents deleting a pull secret and BareMetalInstanceType used by an unpublished catalog item", func(ctx context.Context) {
			By("creating an unpublished catalog item with a pull secret and a BareMetalInstanceType used only by its policy")
			catalogType := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			secret := createCatalogItemPullSecretFixture(ctx, usersGroup)
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
				Template: publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Fields: publicv1.ClusterCatalogItemFields_builder{
					PullSecretSecret: publicv1.SecretReferenceFieldPolicy_builder{Locked: publicv1.SecretLocalReference_builder{Id: secret}.Build()}.Build(),
					NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{Locked: publicv1.ClusterNodeSetMap_builder{
						Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"extra": publicv1.ClusterCatalogNodeSet_builder{Size: 3,
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: catalogType, Tenant: "shared"}.Build()}.Build(),
							}.Build(),
						},
					}.Build()}.Build(),
				}.Build(),
			}.Build())
			By("rejecting deletion of both referenced resources")
			secrets := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
			types := privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
			_, err := secrets.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: secret}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
			_, err = types.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{Id: catalogType}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("clearing both policies and deleting the resources")
			_, err = publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn()).Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: item.GetId()}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.pull_secret_secret", "fields.node_sets"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = secrets.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: secret}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = types.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{Id: catalogType}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
	})
	Context("Lifecycle independence", func() {
		It("applies policy edits only to future clusters and permits ordinary version updates after catalog item deletion", func(ctx context.Context) {
			By("creating a cluster from the original version policy")
			network := createCatalogItemNetworkFixture(ctx, usersGroup, "")
			firstVersion := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
			secondVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.0")
			// Ordinary updates must remain strictly newer than the stored version.
			thirdVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.1")
			fourthVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.2")
			fifthVersion := createCatalogItemClusterVersionFixture(ctx, "4.21.3")
			bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
			template := createCatalogItemClusterTemplateFixture(ctx, nil, nil)
			items := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
			item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName()}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
						Locked: publicv1.ClusterVersionReference_builder{Id: firstVersion, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			request := publicv1.ClusterSpec_builder{
				CatalogItem:       publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachment: network.clusterAttachment(),
				NodeSets: map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
					Size: new(int32(2)), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
				}.Build()},
			}.Build()
			first, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), request)
			Expect(e).NotTo(HaveOccurred())
			By("changing the policy and checking that only new clusters receive it")
			_, e = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object: publicv1.ClusterCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ClusterCatalogItemFields_builder{
						Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
							Locked: publicv1.ClusterVersionReference_builder{Id: secondVersion, Tenant: "shared"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			second, e := createClusterFixture(ctx, tool.ExternalView().UserConn(), request)
			Expect(e).NotTo(HaveOccurred())
			client := publicv1.NewClustersClient(tool.ExternalView().UserConn())
			persistedSecond, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: second.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			second = persistedSecond.GetObject()
			Expect(second.GetSpec().GetVersion().GetId()).To(Equal(secondVersion))
			stored, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal(firstVersion))
			By("updating the original cluster through its ordinary version field")
			privateClient := privatev1.NewClustersClient(tool.InternalView().AdminConn())
			completeUpgrade := func(clusterID string) {
				// Control-plane success schedules the frozen NodePool batch; the
				// second feedback update completes that scheduled batch.
				for phase := 0; phase < 2; phase++ {
					current, e := privateClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
					Expect(e).NotTo(HaveOccurred())
					object := current.GetObject()
					active := object.GetStatus().GetActiveUpgradeAttempt()
					if active == nil {
						return
					}
					if phase == 0 {
						if controlPlane := active.GetControlPlane(); controlPlane != nil {
							controlPlane.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
							controlPlane.SetStateTransitionTime(timestamppb.New(
								controlPlane.GetStateTransitionTime().AsTime().Add(time.Second)))
						}
					} else {
						for _, nodeSet := range active.GetNodeSets() {
							nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
							nodeSet.SetStateTransitionTime(timestamppb.New(
								nodeSet.GetStateTransitionTime().AsTime().Add(time.Second)))
						}
					}
					_, e = privateClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: object,
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
							"status.active_upgrade_attempt", "status.upgrade_attempt_id",
						}},
					}.Build())
					Expect(e).NotTo(HaveOccurred())
					_, e = privateClient.Signal(ctx, privatev1.ClustersSignalRequest_builder{Id: clusterID}.Build())
					Expect(e).NotTo(HaveOccurred())
				}
			}

			openUpgradeGate := func(clusterID string) {
				current, e := privateClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
				Expect(e).NotTo(HaveOccurred())
				object := current.GetObject()
				if object.GetStatus().GetStateTransitionTime() == nil ||
					object.GetStatus().GetState() != privatev1.ClusterState_CLUSTER_STATE_PROGRESSING {
					object.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
				}
				object.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
				conditions := make([]*privatev1.ClusterCondition, 0, len(object.GetStatus().GetConditions())+2)
				for _, condition := range object.GetStatus().GetConditions() {
					if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE &&
						condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY {
						conditions = append(conditions, condition)
					}
				}
				now := timestamppb.New(time.Now().Add(time.Second))
				conditions = append(conditions,
					privatev1.ClusterCondition_builder{
						Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE,
						Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						LastTransitionTime: now,
					}.Build(),
					privatev1.ClusterCondition_builder{
						Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY,
						Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						LastTransitionTime: now,
					}.Build())
				object.GetStatus().SetConditions(conditions)
				observedVersion := object.GetStatus().GetObservedVersion()
				Expect(observedVersion).NotTo(BeEmpty())
				nodeSetStatuses := make(map[string]*privatev1.ClusterNodeSetStatus, len(object.GetSpec().GetNodeSets()))
				for name, nodeSet := range object.GetSpec().GetNodeSets() {
					status := &privatev1.ClusterNodeSetStatus{}
					if existing := object.GetStatus().GetNodeSets()[name]; existing != nil {
						status.SetVersion(existing.GetVersion())
					}
					status.SetObservedVersion(observedVersion)
					status.SetSize(nodeSet.GetSize())
					nodeSetStatuses[name] = status
				}
				object.GetStatus().SetNodeSets(nodeSetStatuses)
				response, e := privateClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.state", "status.state_transition_time", "status.conditions",
						"status.observed_version", "status.node_sets",
					}},
				}.Build())
				Expect(e).NotTo(HaveOccurred())
				updated := response.GetObject()
				Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
				Expect(updated.GetStatus().GetObservedVersion()).To(Equal(observedVersion))
				Expect(updated.GetStatus().GetNodeSets()).To(HaveLen(len(object.GetSpec().GetNodeSets())))
				for name, nodeSet := range object.GetSpec().GetNodeSets() {
					status := updated.GetStatus().GetNodeSets()[name]
					Expect(status).NotTo(BeNil())
					Expect(status.GetObservedVersion()).To(Equal(observedVersion))
					Expect(status.GetSize()).To(Equal(nodeSet.GetSize()))
				}
				var gate *privatev1.ClusterCondition
				for _, condition := range updated.GetStatus().GetConditions() {
					if condition.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
						gate = condition
					}
				}
				Expect(gate).NotTo(BeNil())
				Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
				Expect(gate.GetReason()).To(Equal("Admissible"))
			}

			current, e := privateClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			current.GetObject().GetStatus().SetObservedVersion("4.20.0")
			_, e = privateClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object:     current.GetObject(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.observed_version"}},
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			completeUpgrade(first.GetId())
			openUpgradeGate(first.GetId())
			_, e = client.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object:     publicv1.Cluster_builder{Id: first.GetId(), Spec: publicv1.ClusterSpec_builder{Version: publicv1.ClusterVersionReference_builder{Id: secondVersion, Tenant: "shared"}.Build()}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.version"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			liveUpdate, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(liveUpdate.GetObject().GetSpec().GetVersion().GetId()).To(Equal(secondVersion))

			By("unpublishing the catalog item while keeping the existing cluster usable")
			_, e = items.Update(ctx, publicv1.ClusterCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ClusterCatalogItem_builder{Id: item.GetId(), Published: false}.Build(),
				UpdateMask: catalogItemUpdateMask("published"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			_, e = createClusterFixture(ctx, tool.ExternalView().UserConn(), request)
			expectCatalogItemStatusCode(e, codes.NotFound)
			completeUpgrade(first.GetId())
			openUpgradeGate(first.GetId())
			_, e = client.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object:     publicv1.Cluster_builder{Id: first.GetId(), Spec: publicv1.ClusterSpec_builder{Version: publicv1.ClusterVersionReference_builder{Id: thirdVersion, Tenant: "shared"}.Build()}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.version"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			liveAfterUnpublish, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(liveAfterUnpublish.GetObject().GetSpec().GetVersion().GetId()).To(Equal(thirdVersion))

			By("updating through the public API after catalog deletion")
			// The stored catalog reference is provenance; ordinary updates use the materialized inputs.
			_, e = items.Delete(ctx, publicv1.ClusterCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			completeUpgrade(first.GetId())
			openUpgradeGate(first.GetId())
			_, e = client.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: first.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						Version:     publicv1.ClusterVersionReference_builder{Id: fourthVersion, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item",
					"spec.version"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			updated, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetVersion().GetId()).To(Equal(fourthVersion))

			internal := privatev1.NewClustersClient(tool.InternalView().AdminConn())
			By("updating through the private API after catalog deletion")
			completeUpgrade(first.GetId())
			openUpgradeGate(first.GetId())
			_, e = internal.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: first.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						Version:     privatev1.ClusterVersionReference_builder{Id: fifthVersion, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item",
					"spec.version"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			privateUpdated, e := internal.Get(ctx, privatev1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(privateUpdated.GetObject().GetSpec().GetVersion().GetId()).To(Equal(fifthVersion))

			By("rejecting provenance mutation through the public API")
			_, e = client.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: first.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: "different"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item"),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
			By("rejecting provenance clearing through the public API")
			_, e = client.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id:   first.GetId(),
					Spec: publicv1.ClusterSpec_builder{}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item"),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)

			By("rejecting provenance mutation and clearing through the private API")
			for _, tc := range []struct {
				name      string
				reference *privatev1.ClusterCatalogItemReference
			}{
				{"different catalog item", privatev1.ClusterCatalogItemReference_builder{Id: "different"}.Build()},
				{"cleared catalog item", nil},
			} {
				By(tc.name)
				_, e = internal.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:   first.GetId(),
						Spec: privatev1.ClusterSpec_builder{CatalogItem: tc.reference}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask("spec.catalog_item"),
				}.Build())
				expectCatalogItemStatusCode(e, codes.InvalidArgument)
			}
			persisted, e := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(proto.Equal(persisted.GetObject().GetSpec().GetCatalogItem(), first.GetSpec().GetCatalogItem())).To(BeTrue())
			Expect(persisted.GetObject().GetSpec().GetTemplate().GetId()).To(Equal(template))

		})
	})
})

var _ = Describe("Cluster Catalog Item add-on operator policies", Label("catalog-items"), func() {
	It("returns a shared operator policy and applies locked references to the cluster spec", func(ctx context.Context) {
		// The catalog item sets no network attachment, so the Cluster resolves
		// the tenant defaults, and Create requires them to be READY.
		ensureTenantDefaultNetworkingFixture(ctx, usersGroup, "")
		operator := createCatalogItemAddOnOperatorFixture(ctx, catalogItemFixtureName())
		bmit := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
		version := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
		template := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{}.Build(), clusterCatalogItemParameterDefinitions())
		item := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ClusterCatalogItem_builder{
			Metadata:  publicv1.Metadata_builder{Name: catalogItemFixtureName(), Tenant: usersGroup}.Build(),
			Template:  publicv1.ClusterTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			Published: true,
			Fields: publicv1.ClusterCatalogItemFields_builder{
				Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
					Editable: publicv1.EditableClusterVersionReferenceField_builder{
						DefaultValue: publicv1.ClusterVersionReference_builder{Id: version, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
				NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{
					Editable: publicv1.EditableClusterNodeSetMap_builder{
						DefaultValue: publicv1.ClusterNodeSetMap_builder{Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"workers": publicv1.ClusterCatalogNodeSet_builder{
								Size:      1,
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmit, Tenant: "shared"}.Build()}.Build(),
							}.Build(),
						}}.Build(),
					}.Build(),
				}.Build(),
				AddOnOperators: publicv1.AddOnOperatorReferenceListFieldPolicy_builder{
					Locked: publicv1.AddOnOperatorReferenceList_builder{
						Items: []*publicv1.AddOnOperatorReference{
							publicv1.AddOnOperatorReference_builder{Id: operator.GetId(), Tenant: "shared"}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
			TemplateParameters: catalogItemParameterPolicies(),
		}.Build())

		catalogClient := publicv1.NewClusterCatalogItemsClient(tool.ExternalView().AdminConn())
		read, err := catalogClient.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		storedReference := read.GetObject().GetFields().GetAddOnOperators().GetLocked().GetItems()[0]
		Expect(storedReference.GetId()).To(Equal(operator.GetId()))
		Expect(storedReference.GetName()).To(Equal(operator.GetMetadata().GetName()))
		listed, err := catalogClient.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{
			Filter: new("this.id == '" + item.GetId() + "'"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		listedReference := listed.GetItems()[0].GetFields().GetAddOnOperators().GetLocked().GetItems()[0]
		Expect(listedReference.GetId()).To(Equal(operator.GetId()))
		Expect(listedReference.GetName()).To(Equal(operator.GetMetadata().GetName()))

		created, err := createClusterFixture(ctx, tool.ExternalView().UserConn(), publicv1.ClusterSpec_builder{
			CatalogItem: publicv1.ClusterCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		clusters := publicv1.NewClustersClient(tool.ExternalView().UserConn())
		persisted, err := clusters.Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		selected := persisted.GetObject().GetSpec().GetAddOnOperators()
		Expect(selected).To(HaveLen(1))
		Expect(selected[0].GetId()).To(Equal(operator.GetId()))
		Expect(selected[0].GetName()).To(Equal(operator.GetMetadata().GetName()))

		By("checking that the downstream ClusterOrder receives the stable operator name")
		Eventually(func(g Gomega) {
			orders := &osacv1alpha1.ClusterOrderList{}
			g.Expect(tool.KubeClient().List(ctx, orders, crclient.MatchingLabels{labels.ClusterOrderUuid: created.GetId()})).To(Succeed())
			g.Expect(orders.Items).To(HaveLen(1))
			g.Expect(orders.Items[0].Spec.AddOnOperators).To(Equal([]string{operator.GetMetadata().GetName()}))
		}, time.Minute, time.Second).Should(Succeed())
	})
})
