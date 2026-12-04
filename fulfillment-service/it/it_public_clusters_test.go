/*
Copyright (c) 2025 Red Hat Inc.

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
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public clusters", func() {
	var (
		ctx                   context.Context
		clustersClient        publicv1.ClustersClient
		privateClustersClient privatev1.ClustersClient
		instanceTypesClient   privatev1.BareMetalInstanceTypesClient
		templatesClient       privatev1.ClusterTemplatesClient
		networkClassID        string
		bmitName              string
		templateId            string
		network               catalogItemNetworkFixture
	)

	BeforeEach(func() {
		// Create a context:
		ctx = context.Background()
		// Public cluster requests validate the canonical networking Hub even when
		// the request does not specify a subnet or SecurityGroup.
		networkClassID = createCatalogItemNetworkClassFixture(ctx)

		// Create the clients:
		clustersClient = publicv1.NewClustersClient(tool.ExternalView().UserConn())
		privateClustersClient = privatev1.NewClustersClient(tool.InternalView().AdminConn())
		instanceTypesClient = privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
		templatesClient = privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
		network = createCatalogItemNetworkInClassFixture(ctx, usersGroup, "", networkClassID)

		// Create a bare metal instance type for testing:
		bmitName = fmt.Sprintf("test-bmit-%s", uuid.New()[24:32])
		_, err := instanceTypesClient.Create(ctx, privatev1.BareMetalInstanceTypesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceType_builder{
				Metadata: privatev1.Metadata_builder{
					Name: bmitName,
				}.Build(),
				Spec: privatev1.BareMetalInstanceTypeSpec_builder{
					Hardware: privatev1.BareMetalHardwareSpec_builder{
						Cpu:    privatev1.BareMetalCPUSpec_builder{Cores: 32, Architecture: "amd64", ThreadsPerCore: 2}.Build(),
						Memory: privatev1.BareMetalMemorySpec_builder{TotalGb: 128}.Build(),
						NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
							privatev1.BareMetalNetworkPortSpec_builder{
								Name:  "eth0",
								Role:  "fabric",
								Type:  "Ethernet",
								Speed: "10Gbps",
							}.Build(),
						},
					}.Build(),
					HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
						MatchLabels: map[string]string{"hardware.profile": "compute"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := instanceTypesClient.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{
				Id: bmitName,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Create a template for testing:
		templateId = newTemplateID("my_template")
		_, err = templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-tmpl-%s", uuid.New()[24:32]),
				}.Build(),
				Id:          templateId,
				Title:       "My template %s",
				Description: "My template.",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := templatesClient.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
				Id: templateId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})
	})

	It("Can get a specific cluster", func() {
		// Create the cluster
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()

		// Delete the cluster after the test:
		deferClusterDeletion(object.GetId(), tool.ExternalView().UserConn())

		// Get the cluster and verify that the returned data is correct
		response, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = response.GetObject()
		metadata := object.GetMetadata()
		Expect(metadata).ToNot(BeNil())
		Expect(metadata.HasCreationTimestamp()).To(BeTrue())
		Expect(metadata.HasDeletionTimestamp()).To(BeFalse())
		spec := object.GetSpec()
		Expect(spec).ToNot(BeNil())
		Expect(spec.GetTemplate().GetId()).To(Equal(templateId))
	})

	It("Can get the list of clusters", func() {
		// Create a cluster
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, privateClustersClient, object.GetId())).To(Succeed())
		})

		// Get the list of clusters and verify that it isn't empty:
		listResponse, err := clustersClient.List(ctx, publicv1.ClustersListRequest_builder{}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse).ToNot(BeNil())
		items := listResponse.GetItems()
		Expect(items).ToNot(BeNil())
	})

	DescribeTable("rejects shared tenant creation by an administrator without persisting a cluster",
		func(tenant string) {
			// Use an administrator so assignable-tenant authorization cannot mask
			// the resource type's reserved-tenant restriction. An omitted tenant
			// must also be rejected: administrators default to shared.
			adminClient := publicv1.NewClustersClient(tool.ExternalView().AdminConn())
			name := fmt.Sprintf("shared-cluster-%s", uuid.New()[24:32])
			request := publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
						NodeSets: testClusterNodeSets(bmitName, 1),
					}.Build(),
				}.Build(),
			}.Build()
			original := proto.Clone(request)
			response, err := adminClient.Create(ctx, request)
			if response.GetObject().GetId() != "" {
				deferClusterDeletion(response.GetObject().GetId(), tool.ExternalView().AdminConn())
			}
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			Expect(grpcstatus.Convert(err).Message()).To(Equal("objects cannot be placed in the 'shared' tenant"))
			Expect(response).To(BeNil())
			Expect(proto.Equal(request, original)).To(BeTrue())
			listed, err := adminClient.List(ctx, publicv1.ClustersListRequest_builder{
				Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			Expect(listed.GetTotal()).To(BeZero())
		},
		Entry("explicit shared tenant", "shared"),
		Entry("omitted tenant defaults to shared", ""),
	)

	It("Can create a cluster", func() {
		// Create the cluster:
		response, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response).ToNot(BeNil())
		object := response.GetObject()
		deferClusterDeletion(object.GetId(), tool.ExternalView().UserConn())

		// Verify that the cluster has been created correctly:
		Expect(object).ToNot(BeNil())
		metadata := object.GetMetadata()
		Expect(metadata).ToNot(BeNil())
		Expect(metadata.GetTenant()).To(Equal(usersGroup))
		Expect(metadata.HasCreationTimestamp()).To(BeTrue())
		Expect(metadata.HasDeletionTimestamp()).To(BeFalse())
		spec := object.GetSpec()
		Expect(spec).ToNot(BeNil())
		Expect(spec.GetTemplate().GetId()).To(Equal(templateId))
	})

	It("Can update a cluster", func() {
		// Create the cluster
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, privateClustersClient, object.GetId())).To(Succeed())
		})

		// Update the cluster:
		updateResponse, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: object.GetId(),
				Metadata: publicv1.Metadata_builder{
					Name: object.GetMetadata().GetName(),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: object.GetSpec().GetNetworkAttachment(),
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"my-node-set": {
							Worker: &publicv1.ClusterNodeSet_BareMetal{BareMetal: publicv1.ClusterBareMetalWorkers_builder{
								InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmitName, Tenant: "shared"}.Build(),
							}.Build()},
							Size: proto.Int32(4),
						},
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = updateResponse.GetObject()
		nodeSet := object.GetSpec().GetNodeSets()["my-node-set"]
		Expect(nodeSet).ToNot(BeNil())
		Expect(nodeSet.GetSize()).To(BeNumerically("==", 4))

		// Get the cluster and verify that the returned data is correct
		getResponse, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = getResponse.GetObject()
		nodeSet = object.GetSpec().GetNodeSets()["my-node-set"]
		Expect(nodeSet).ToNot(BeNil())
		Expect(nodeSet.GetSize()).To(BeNumerically("==", 4))
	})

	It("rejects public updates that change the network attachment", func() {
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		object := createResponse.GetObject()
		privateClustersClient := privatev1.NewClustersClient(tool.InternalView().AdminConn())
		DeferCleanup(func(cleanupCtx context.Context) {
			cleanupErr := cleanupNetworkFixtureResource(cleanupCtx,
				func(ctx context.Context) error {
					_, err := clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{Id: object.GetId()}.Build())
					return err
				},
				func(ctx context.Context) (*privatev1.Metadata, error) {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
					if err != nil {
						return nil, err
					}
					return response.GetObject().GetMetadata(), nil
				},
				func(ctx context.Context) error {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
					if err != nil {
						return err
					}
					cluster := response.GetObject()
					cluster.GetMetadata().SetFinalizers(nil)
					_, err = privateClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: cluster, UpdateMask: catalogItemUpdateMask("metadata.finalizers"), Lock: true,
					}.Build())
					return err
				},
			)
			Expect(cleanupErr).NotTo(HaveOccurred())
		})

		originalAttachment := proto.Clone(object.GetSpec().GetNetworkAttachment()).(*publicv1.ClusterNetworkAttachment)
		candidate := proto.Clone(object).(*publicv1.Cluster)
		candidate.GetSpec().GetNetworkAttachment().SetSecurityGroups(nil)
		mask := catalogItemUpdateMask("spec.network_attachment")
		_, err = clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{Object: candidate, UpdateMask: mask}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

		persisted, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(proto.Equal(persisted.GetObject().GetSpec().GetNetworkAttachment(), originalAttachment)).To(BeTrue())

		_, err = clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object:     persisted.GetObject(),
			UpdateMask: mask,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	})

	It("Can delete a cluster", func() {
		// Create the cluster
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		deferClusterDeletion(object.GetId(), tool.ExternalView().UserConn())
		_, err = clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Trying to get the deleted object should either fail if the object has been completely deleted and
		// archived, or return an object that has the deletion timestamp set.
		getResponse, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		if err != nil {
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		} else {
			object = getResponse.GetObject()
			metadata := object.GetMetadata()
			Expect(metadata.HasDeletionTimestamp()).To(BeTrue())
		}
	})

	It("Returns not found error when getting cluster that doesn't exist", func() {
		_, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: "does-not-exist",
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))
	})

	It("Returns not found error when updating cluster that doesn't exist", func() {
		_, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: "does-not-exist",
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("my-name-%s", uuid.New()[24:32]),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))
	})

	It("Returns not found error when deleting cluster that doesn't exist", func() {
		_, err := clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
			Id: "does-not-exist",
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))
	})

	It("rejects a shared ClusterVersion without a disk image without persisting a cluster", func() {
		versions := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
		versionName := catalogItemFixtureName()
		created, err := versions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: versionName, Tenant: "shared"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version: nextCVVersion(), Image: "quay.io/openshift-release-dev/ocp-release:4.22.0-multi",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := versions.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(created.GetObject().GetSpec().GetDiskImage()).To(BeNil())

		name := catalogItemFixtureName()
		response, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template: publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					Version:  publicv1.ClusterVersionReference_builder{Name: versionName, Tenant: "shared"}.Build(),
					NodeSets: testClusterNodeSets(bmitName, 1),
				}.Build(),
			}.Build(),
		}.Build())
		if response.GetObject().GetId() != "" {
			deferClusterDeletion(response.GetObject().GetId(), tool.ExternalView().UserConn())
		}
		expectCatalogItemStatusCode(err, grpccodes.FailedPrecondition)
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(versionName))
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("does not have a disk image attached"))
		listed, err := clustersClient.List(ctx, publicv1.ClustersListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(BeEmpty())
	})

	It("Can create a cluster with explicit version", func() {
		// Bare-metal workers require the selected version to have a DiskImage.
		image := createCatalogItemDiskImageFixture(ctx, "shared", catalogItemFixtureName())
		network := createCatalogItemNetworkInClassFixture(ctx, usersGroup, "", networkClassID)
		cvClient := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
		version := nextCVVersion()
		cvResponse, err := cvClient.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-cv-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version:   version,
					Image:     fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", version),
					DiskImage: privatev1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		cvObject := cvResponse.GetObject()
		cvName := cvObject.GetMetadata().GetName()
		Expect(cvName).ToNot(BeEmpty(), "ClusterVersion should have a metadata.name assigned")
		DeferCleanup(func() {
			_, err := cvClient.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: cvObject.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Create a cluster specifying that version:
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					Version:           publicv1.ClusterVersionReference_builder{Name: cvName, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		privateClustersClient := privatev1.NewClustersClient(tool.InternalView().AdminConn())
		DeferCleanup(func(cleanupCtx context.Context) {
			cleanupErr := cleanupNetworkFixtureResource(cleanupCtx,
				func(ctx context.Context) error {
					_, err := clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{Id: object.GetId()}.Build())
					return err
				},
				func(ctx context.Context) (*privatev1.Metadata, error) {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
					if err != nil {
						return nil, err
					}
					return response.GetObject().GetMetadata(), nil
				},
				func(ctx context.Context) error {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
					if err != nil {
						return err
					}
					cluster := response.GetObject()
					cluster.GetMetadata().SetFinalizers(nil)
					_, err = privateClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: cluster, UpdateMask: catalogItemUpdateMask("metadata.finalizers"), Lock: true,
					}.Build())
					return err
				})
			Expect(cleanupErr).NotTo(HaveOccurred())
		})

		// Verify the cluster has the correct version:
		Expect(object.GetSpec().GetVersion().GetName()).To(Equal(cvName))

		// An active cluster reference must protect the ClusterVersion from deletion.
		_, err = cvClient.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
			Id: cvObject.GetId(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(cvName))

		// Verify via Get as well:
		getResponse, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		storedSpec := getResponse.GetObject().GetSpec()
		Expect(storedSpec.GetVersion().GetName()).To(Equal(cvName))
		Expect(storedSpec.GetNetworkAttachment().GetSubnet().GetId()).To(Equal(network.subnetID))
		Expect(storedSpec.GetNetworkAttachment().GetSecurityGroups()).To(HaveLen(1))
		Expect(storedSpec.GetNetworkAttachment().GetSecurityGroups()[0].GetId()).To(Equal(network.securityGroupID))
	})

	DescribeTable("describes any referenced version", func(state privatev1.ClusterVersionState, enabled bool, expectedState string) {
		image := createCatalogItemDiskImageFixture(ctx, "shared", catalogItemFixtureName())
		versionsClient := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
		version := nextCVVersion()
		versionResponse, err := versionsClient.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-cv-%s", uuid.New()[24:32])}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version:   version,
					Image:     fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", version),
					DiskImage: privatev1.DiskImageReference_builder{Id: image.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		versionObject := versionResponse.GetObject()
		DeferCleanup(func() {
			_, err := versionsClient.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: versionObject.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		clusterResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32])}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId}.Build(),
					Version:           publicv1.ClusterVersionReference_builder{Name: versionObject.GetMetadata().GetName()}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 1),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		cluster := clusterResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			cleanupErr := cleanupNetworkFixtureResource(cleanupCtx,
				func(ctx context.Context) error {
					_, err := clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{Id: cluster.GetId()}.Build())
					return err
				},
				func(ctx context.Context) (*privatev1.Metadata, error) {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					if err != nil {
						return nil, err
					}
					return response.GetObject().GetMetadata(), nil
				},
				func(ctx context.Context) error {
					response, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					if err != nil {
						return err
					}
					object := response.GetObject()
					object.GetMetadata().SetFinalizers(nil)
					_, err = privateClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: object, UpdateMask: catalogItemUpdateMask("metadata.finalizers"), Lock: true,
					}.Build())
					return err
				})
			Expect(cleanupErr).NotTo(HaveOccurred())
		})

		_, err = versionsClient.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Id: versionObject.GetId(),
				Spec: privatev1.ClusterVersionSpec_builder{
					State:   state,
					Enabled: proto.Bool(enabled),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state", "spec.enabled"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, homeDir, adminUsername, adminsPassword)
		Expect(code).To(Equal(0), "login failed: %s", stderr)

		output, stderr, code := tool.RunCLI(ctx, homeDir, "describe", "cluster", cluster.GetId())
		Expect(code).To(Equal(0), "describe cluster failed: %s", stderr)
		Expect(stderr).NotTo(ContainSubstring("Warning: failed to resolve cluster version"))
		Expect(output).To(ContainSubstring(versionObject.GetMetadata().GetName()))
		Expect(output).To(ContainSubstring(version))
		Expect(output).To(ContainSubstring(expectedState))
	},
		Entry("active and enabled", privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE, true, "ACTIVE"),
		Entry("deprecated and enabled", privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED, true, "DEPRECATED"),
		Entry("obsolete and enabled", privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE, true, "OBSOLETE"),
		Entry("obsolete and disabled", privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE, false, "OBSOLETE"),
	)

	DescribeTable("Rejects create with an unusable explicit version", func(suffix string, invalidSpec *privatev1.ClusterVersionSpec, expectedMessage string) {
		cvClient := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
		versionName := fmt.Sprintf("does-not-exist-%s", uuid.New()[24:32])
		if invalidSpec != nil {
			version := nextCVVersion()
			spec := privatev1.ClusterVersionSpec_builder{
				Version: version,
				Image:   fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", version),
			}.Build()
			proto.Merge(spec, invalidSpec)
			response, err := cvClient.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-cv-invalid-%s-%s", suffix, uuid.New()[24:32]),
					}.Build(),
					Spec: spec,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			DeferCleanup(func() {
				_, err := cvClient.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			versionName = object.GetMetadata().GetName()
		}

		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-invalid-version-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template: publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					Version:  publicv1.ClusterVersionReference_builder{Name: versionName, Tenant: "shared"}.Build(),
					NodeSets: testClusterNodeSets(bmitName, 1),
				}.Build(),
			}.Build(),
		}.Build())
		if createResponse != nil {
			if object := createResponse.GetObject(); object != nil && object.GetId() != "" {
				clusterID := object.GetId()
				// Clean up an unexpectedly created cluster before asserting the expected error.
				deferClusterDeletion(clusterID, tool.ExternalView().UserConn())
			}
		}
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(expectedMessage))
	},
		Entry("disabled version", "disabled", privatev1.ClusterVersionSpec_builder{
			Enabled: proto.Bool(false),
		}.Build(), "disabled"),
		Entry("obsolete version", "obsolete", privatev1.ClusterVersionSpec_builder{
			State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
		}.Build(), "obsolete"),
		Entry("non-existent version", "", (*privatev1.ClusterVersionSpec)(nil), "not found"),
	)

	It("Sets creator to the ID of the user when creating a cluster", func() {
		// Look up the user to get their ID:
		usersClient := privatev1.NewUsersClient(tool.InternalView().AdminConn())
		listResponse, err := usersClient.List(ctx, privatev1.UsersListRequest_builder{
			Filter: new(fmt.Sprintf("this.spec.username == %q", userUsername)),
			Limit:  new(int32(1)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetSize()).To(Equal(int32(1)))
		user := listResponse.GetItems()[0]
		userID := user.GetId()

		// Create the cluster using the client connection:
		response, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
					NetworkAttachment: network.clusterAttachment(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response).ToNot(BeNil())
		object := response.GetObject()
		deferClusterDeletion(object.GetId(), tool.ExternalView().UserConn())

		// Verify that the creator is set to the ID of the authenticated user:
		Expect(object).ToNot(BeNil())
		metadata := object.GetMetadata()
		Expect(metadata).ToNot(BeNil())
		Expect(metadata.GetCreator()).To(Equal(userID))
	})
})
