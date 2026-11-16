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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Annotations", func() {
	var (
		ctx                       context.Context
		clustersClient            publicv1.ClustersClient
		publicAdminClustersClient publicv1.ClustersClient
		adminClustersClient       privatev1.ClustersClient
		instanceTypesClient       privatev1.BareMetalInstanceTypesClient
		templatesClient           privatev1.ClusterTemplatesClient
		bmitName                  string
		templateId                string
		network                   catalogItemNetworkFixture
	)

	BeforeEach(func() {
		ctx = context.Background()

		clustersClient = publicv1.NewClustersClient(tool.ExternalView().UserConn())
		publicAdminClustersClient = publicv1.NewClustersClient(tool.ExternalView().AdminConn())
		adminClustersClient = privatev1.NewClustersClient(tool.InternalView().AdminConn())
		instanceTypesClient = privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
		templatesClient = privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
		network = createCatalogItemNetworkFixture(ctx, usersGroup, "")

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

		templateId = newTemplateID("my_template")
		_, err = templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				SpecDefaults: testClusterSpecDefaults(ctx),
				Id:           templateId,
				Title:        "My template %s",
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("my-template-%s", uuid.New()[24:32]),
				}.Build(),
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

	It("Can create a cluster with annotations", func() {
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("annotations-test-%s", uuid.New()[24:32]),
					Annotations: map[string]string{
						"example.com/annotation": "my-annotation",
						"simple":                 "value",
					},
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, adminClustersClient, object.GetId())).To(Succeed())
		})
		annotations := object.GetMetadata().GetAnnotations()
		Expect(annotations).To(HaveKeyWithValue("example.com/annotation", "my-annotation"))
		Expect(annotations).To(HaveKeyWithValue("simple", "value"))

		getResponse, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = getResponse.GetObject()
		annotations = object.GetMetadata().GetAnnotations()
		Expect(annotations).To(HaveKeyWithValue("example.com/annotation", "my-annotation"))
		Expect(annotations).To(HaveKeyWithValue("simple", "value"))
	})

	It("Can update a cluster with annotations", func() {
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("annotations-test-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, adminClustersClient, object.GetId())).To(Succeed())
		})

		updateResponse, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: object.GetId(),
				Metadata: publicv1.Metadata_builder{
					Name: object.GetMetadata().GetName(),
					Annotations: map[string]string{
						"example.com/updated": "updated-annotation",
						"another":             "second",
					},
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: object.GetSpec().GetNetworkAttachment(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.annotations"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = updateResponse.GetObject()
		annotations := object.GetMetadata().GetAnnotations()
		Expect(annotations).To(HaveKeyWithValue("example.com/updated", "updated-annotation"))
		Expect(annotations).To(HaveKeyWithValue("another", "second"))

		getResponse, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = getResponse.GetObject()
		annotations = object.GetMetadata().GetAnnotations()
		Expect(annotations).To(HaveKeyWithValue("example.com/updated", "updated-annotation"))
		Expect(annotations).To(HaveKeyWithValue("another", "second"))
	})

	It("preserves the latest stored reserved annotations during public replacement updates", func() {
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("annotations-reserved-test-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          testClusterNodeSets(bmitName, 3),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, adminClustersClient, object.GetId())).To(Succeed())
		})

		_, err = adminClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
			Object: privatev1.Cluster_builder{
				Id: object.GetId(),
				Metadata: privatev1.Metadata_builder{
					Annotations: map[string]string{
						"admin.osac.openshift.io/provider":        "old-system-value",
						"operator.admin.osac.openshift.io/remove": "removed-by-writer",
						"ordinary": "stored-before-public-update",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.annotations"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		_, err = adminClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
			Object: privatev1.Cluster_builder{
				Id: object.GetId(),
				Metadata: privatev1.Metadata_builder{
					Annotations: map[string]string{
						"admin.osac.openshift.io/provider":       "latest-system-value",
						"operator.admin.osac.openshift.io/added": "added-by-writer",
						"ordinary":                               "stored-before-public-update",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.annotations"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		updateResponse, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: object.GetId(),
				Metadata: publicv1.Metadata_builder{
					Name: object.GetMetadata().GetName(),
					Annotations: map[string]string{
						"public": "replacement",
					},
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template: publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.annotations"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResponse.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"public": "replacement",
		}))

		privateResponse, err := adminClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(privateResponse.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"admin.osac.openshift.io/provider":       "latest-system-value",
			"operator.admin.osac.openshift.io/added": "added-by-writer",
			"public":                                 "replacement",
		}))
		adminPublicResponse, err := publicAdminClustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(adminPublicResponse.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"public": "replacement",
		}))
	})

	DescribeTable(
		"Rejects invalid annotations on create and update",
		func(key string, expected string) {
			By("Creating a cluster with an invalid annotation key", func() {
				_, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("annotations-test-%s", uuid.New()[24:32]),
							Annotations: map[string]string{
								key: "",
							},
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							NetworkAttachment: network.clusterAttachment(),
							Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(expected))
			})

			By("Updating a cluster with the same invalid annotation key", func() {
				createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("annotations-test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
							NetworkAttachment: network.clusterAttachment(),
							NodeSets:          testClusterNodeSets(bmitName, 3),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()
				DeferCleanup(func(cleanupCtx context.Context) {
					Expect(cleanupClusterFixture(cleanupCtx, clustersClient, adminClustersClient, object.GetId())).To(Succeed())
				})
				_, err = clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
					Object: publicv1.Cluster_builder{
						Id: object.GetId(),
						Metadata: publicv1.Metadata_builder{
							Name: object.GetMetadata().GetName(),
							Annotations: map[string]string{
								key: "",
							},
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.annotations"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(expected))
			})
		},
		Entry(
			"Invalid annotation name character",
			"bad^annotation",
			"field 'metadata.annotations' key 'bad^annotation' name must only contain lowercase letters "+
				"(a-z), digits (0-9), hyphens (-), underscores (_) or dots (.), but contains '^' at position 3",
		),
		Entry(
			"Invalid annotation prefix character",
			"bad_prefix/annotation",
			"field 'metadata.annotations' key 'bad_prefix/annotation' prefix segment must only contain "+
				"lowercase letters (a-z), digits (0-9) and hyphens (-), but contains '_' at position 3",
		),
		Entry(
			"Reserved administrator namespace",
			"provider.admin.osac.openshift.io/id",
			"Label or annotation is reserved for use by the system.",
		),
	)
})
