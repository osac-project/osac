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
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	corev1 "k8s.io/api/core/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func verifyNotFound(g Gomega, err error) {
	g.Expect(err).To(HaveOccurred())
	st, ok := grpcstatus.FromError(err)
	g.Expect(ok).To(BeTrue())
	g.Expect(st.Code()).To(Equal(grpccodes.NotFound))
}

var _ = Describe("Cluster reconciler", Label("area:caas"), func() {
	var (
		ctx                          context.Context
		clustersClient               publicv1.ClustersClient
		privateClustersClient        privatev1.ClustersClient
		bareMetalInstanceTypesClient privatev1.BareMetalInstanceTypesClient
		vmInstanceTypesClient        privatev1.InstanceTypesClient
		bareMetalInstanceTypeName    string
		vmInstanceTypeName           string
		templatesClient              privatev1.ClusterTemplatesClient
		templateId                   string
		network                      resourceNetworkFixture
	)

	makeAny := func(value proto.Message) *anypb.Any {
		result, err := anypb.New(value)
		Expect(err).ToNot(HaveOccurred())
		return result
	}

	BeforeEach(func() {
		// Create a context:
		ctx = context.Background()

		// Create the clients:
		clustersClient = publicv1.NewClustersClient(tool.ExternalView().UserConn())
		privateClustersClient = privatev1.NewClustersClient(tool.InternalView().AdminConn())
		bareMetalInstanceTypesClient = privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
		vmInstanceTypesClient = privatev1.NewInstanceTypesClient(tool.InternalView().AdminConn())
		templatesClient = privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
		network = createNetworkFixture(ctx, usersGroup, "")

		// Create a bare metal instance type for testing:
		bareMetalInstanceTypeName = fmt.Sprintf("test-bmit-%s", uuid.New()[24:32])
		_, err := bareMetalInstanceTypesClient.Create(ctx, privatev1.BareMetalInstanceTypesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceType_builder{
				Metadata: privatev1.Metadata_builder{
					Name: bareMetalInstanceTypeName, Tenant: "shared",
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

		DeferCleanup(func(cleanupCtx context.Context) {
			_, err := bareMetalInstanceTypesClient.Delete(cleanupCtx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{
				Id: bareMetalInstanceTypeName,
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		// Create a virtual machine instance type for testing:
		vmInstanceTypeName = fmt.Sprintf("test-vmit-%s", uuid.New()[24:32])
		_, err = vmInstanceTypesClient.Create(ctx, privatev1.InstanceTypesCreateRequest_builder{
			Object: privatev1.InstanceType_builder{
				Metadata: privatev1.Metadata_builder{
					Name: vmInstanceTypeName, Tenant: "shared",
				}.Build(),
				Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(cleanupCtx context.Context) {
			_, err := vmInstanceTypesClient.Delete(cleanupCtx, privatev1.InstanceTypesDeleteRequest_builder{
				Id: vmInstanceTypeName,
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		// Create a template for testing:
		templateId = newTemplateID("my_template")
		_, err = templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:          templateId,
				Title:       "My template %s",
				Description: "My template.",
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-tmpl-%s", uuid.New()[24:32]),
				}.Build(),
				Parameters: []*privatev1.ClusterTemplateParameterDefinition{
					privatev1.ClusterTemplateParameterDefinition_builder{
						Name:        "my",
						Type:        "type.googleapis.com/google.protobuf.StringValue",
						Title:       "My required parameter",
						Description: "My required parameter.",
						Required:    true,
					}.Build(),
					privatev1.ClusterTemplateParameterDefinition_builder{
						Name:        "your",
						Type:        "type.googleapis.com/google.protobuf.StringValue",
						Title:       "Your optional parameter",
						Description: "Your optional parameter.",
						Required:    false,
						Default:     makeAny(wrapperspb.String("your_default")),
					}.Build(),
				},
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

	prepareWorkers := func(workers *publicv1.ClusterNodeSet) *publicv1.ClusterNodeSet {
		GinkgoHelper()
		workers = proto.Clone(workers).(*publicv1.ClusterNodeSet)
		switch {
		case workers.HasVirtualMachine():
			workers.GetVirtualMachine().SetInstanceType(publicv1.InstanceTypeReference_builder{
				Id: vmInstanceTypeName, Tenant: "shared",
			}.Build())
		case workers.HasBareMetal():
			workers.GetBareMetal().SetInstanceType(publicv1.BareMetalInstanceTypeReference_builder{
				Id: bareMetalInstanceTypeName, Tenant: "shared",
			}.Build())
		}
		return workers
	}

	DescribeTable("Creates the Kubernetes object when a cluster is created", func(workers *publicv1.ClusterNodeSet) {
		workers = prepareWorkers(workers)
		nodeSets := map[string]*publicv1.ClusterNodeSet{"my-node-set": workers}
		operatorsClient := privatev1.NewAddOnOperatorsClient(tool.InternalView().AdminConn())
		operatorID := fmt.Sprintf("test-operator-%s", uuid.New())
		operatorName := fmt.Sprintf("test-operator-%s", uuid.New()[24:32])
		_, err := operatorsClient.Create(ctx, privatev1.AddOnOperatorsCreateRequest_builder{
			Object: privatev1.AddOnOperator_builder{
				Id: operatorID,
				Metadata: privatev1.Metadata_builder{
					Name: operatorName,
				}.Build(),
				Title:       "Test operator",
				Description: "Test operator.",
				Published:   proto.Bool(true),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := operatorsClient.Delete(ctx, privatev1.AddOnOperatorsDeleteRequest_builder{
				Id: operatorID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Create the cluster
		response, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          nodeSets,
					AddOnOperators: []*publicv1.AddOnOperatorReference{
						publicv1.AddOnOperatorReference_builder{Id: operatorID, Tenant: "shared"}.Build(),
					},
					TemplateParameters: map[string]*anypb.Any{
						"my": makeAny(wrapperspb.String("my_value")),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := response.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, privateClustersClient, object.GetId())).To(Succeed())
		})

		version, err := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn()).Get(ctx,
			privatev1.ClusterVersionsGetRequest_builder{Id: object.GetSpec().GetVersion().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		releaseImage := version.GetObject().GetSpec().GetImage()
		Expect(releaseImage).NotTo(BeEmpty())

		// Check that the Kubernetes object is eventually created:
		kubeClient := tool.KubeClient()
		clusterOrderList := &osacv1alpha1.ClusterOrderList{}
		Eventually(func(g Gomega) {
			err := kubeClient.List(ctx, clusterOrderList, crclient.MatchingLabels{
				labels.ClusterOrderUuid: object.GetId(),
			})
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(clusterOrderList.Items).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())
		kubeObject := &clusterOrderList.Items[0]

		// Check that namespace is correct:
		Expect(kubeObject.GetNamespace()).To(Equal(hubNamespace))

		// Verify that the request NodeSets are reflected in the Kubernetes object:
		Expect(kubeObject.Spec.NodeRequests).To(HaveLen(1))
		request := kubeObject.Spec.NodeRequests[0]
		Expect(request.NodeSet).To(Equal("my-node-set"))
		Expect(request.NumberOfNodes).To(Equal(3))
		Expect(request.ReleaseImage).To(Equal(releaseImage))
		switch {
		case workers.HasVirtualMachine():
			Expect(request.BareMetal).To(BeNil())
			Expect(request.VirtualMachine).To(Equal(&osacv1alpha1.VirtualMachineNodeSpec{
				InstanceType: vmInstanceTypeName,
			}))
		case workers.HasBareMetal():
			Expect(request.VirtualMachine).To(BeNil())
			Expect(request.BareMetal).To(Equal(&osacv1alpha1.BareMetalNodeSpec{
				InstanceType: bareMetalInstanceTypeName, FabricInterface: "eth0",
			}))
		}
		Expect(kubeObject.Spec.AddOnOperators).To(Equal([]string{operatorName}))

		// Verify that the template parameters are reflected in the Kubernetes object:
		Expect(kubeObject.Spec.TemplateParameters).To(MatchJSON(`{
			"my": "my_value",
			"your": "your_default"
		}`))
	},
		Entry("bare metal", publicv1.ClusterNodeSet_builder{
			Size: proto.Int32(3), BareMetal: publicv1.ClusterBareMetalWorkers_builder{}.Build(),
		}.Build()),
		Entry("virtual machine", publicv1.ClusterNodeSet_builder{
			Size: proto.Int32(3), VirtualMachine: publicv1.ClusterVirtualMachineWorkers_builder{}.Build(),
		}.Build()),
	)

	It("Rejects unpublished add-on operators through the public cluster API", func() {
		operatorsClient := privatev1.NewAddOnOperatorsClient(tool.InternalView().AdminConn())
		operatorID := fmt.Sprintf("test-unpublished-operator-%s", uuid.New())
		_, err := operatorsClient.Create(ctx, privatev1.AddOnOperatorsCreateRequest_builder{
			Object: privatev1.AddOnOperator_builder{
				Id: operatorID,
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-unpublished-operator-%s", uuid.New()[24:32]),
				}.Build(),
				Title:       "Test unpublished operator",
				Description: "Test unpublished operator.",
				Published:   proto.Bool(false),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := operatorsClient.Delete(ctx, privatev1.AddOnOperatorsDeleteRequest_builder{
				Id: operatorID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		_, err = clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-unpublished-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					AddOnOperators: []*publicv1.AddOnOperatorReference{
						publicv1.AddOnOperatorReference_builder{Id: operatorID, Tenant: "shared"}.Build(),
					},
					TemplateParameters: map[string]*anypb.Any{
						"my": makeAny(wrapperspb.String("my_value")),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("Deletes the Kubernetes object when a cluster is deleted", func() {
		// Create the cluster
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          testClusterNodeSets(bareMetalInstanceTypeName, 3),
					TemplateParameters: map[string]*anypb.Any{
						"my": makeAny(wrapperspb.String("my_value")),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()

		// Wait for the corresponding Kubernetes object to be created:
		kubeClient := tool.KubeClient()
		clusterOrderList := &osacv1alpha1.ClusterOrderList{}
		var clusterOrderObj *osacv1alpha1.ClusterOrder
		Eventually(
			func(g Gomega) {
				err := kubeClient.List(ctx, clusterOrderList, crclient.MatchingLabels{
					labels.ClusterOrderUuid: object.GetId(),
				})
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(clusterOrderList.Items).To(HaveLen(1))
				clusterOrderObj = &clusterOrderList.Items[0]
			},
			time.Minute,
			time.Second,
		).Should(Succeed())

		// Delete the cluster:
		_, err = clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
			Id: object.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Verify that the corresponding Kubernetes object is eventually deleted:
		clusterOrderKey := crclient.ObjectKey{
			Namespace: clusterOrderObj.GetNamespace(),
			Name:      clusterOrderObj.GetName(),
		}
		Eventually(
			func(g Gomega) {
				err := kubeClient.Get(ctx, clusterOrderKey, clusterOrderObj)
				if err != nil {
					g.Expect(kubeerrors.IsNotFound(err)).To(BeTrue())
				} else {
					g.Expect(clusterOrderObj.GetDeletionTimestamp()).ToNot(BeNil())
				}
			},
			time.Minute,
			time.Second,
		).Should(Succeed())
	})

	DescribeTable("Updates the Kubernetes object when a cluster node set size is changed", func(workers *publicv1.ClusterNodeSet) {
		workers = prepareWorkers(workers)
		nodeSets := map[string]*publicv1.ClusterNodeSet{"my-node-set": workers}
		// Create the cluster with initial node set size:
		createResponse, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					TemplateParameters: map[string]*anypb.Any{
						"my": makeAny(wrapperspb.String("my_value")),
					},
					NodeSets: nodeSets,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupClusterFixture(cleanupCtx, clustersClient, privateClustersClient, object.GetId())).To(Succeed())
		})

		// Wait for the corresponding Kubernetes object to be created:
		kubeClient := tool.KubeClient()
		clusterOrderList := &osacv1alpha1.ClusterOrderList{}
		Eventually(func(g Gomega) {
			err := kubeClient.List(ctx, clusterOrderList, crclient.MatchingLabels{
				labels.ClusterOrderUuid: object.GetId(),
			})
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(clusterOrderList.Items).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())
		clusterOrderObj := &clusterOrderList.Items[0]

		// Verify the initial node set size in the Kubernetes object:
		Expect(clusterOrderObj.Spec.NodeRequests).To(HaveLen(1))
		Expect(clusterOrderObj.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3))
		orderUID := clusterOrderObj.UID
		expectedRequest := clusterOrderObj.Spec.NodeRequests[0].DeepCopy()
		expectedRequest.NumberOfNodes = 5

		// Update the cluster to change the node set size
		workers.SetSize(5)
		_, err = clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id:   object.GetId(),
				Spec: publicv1.ClusterSpec_builder{NodeSets: nodeSets}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"spec.node_sets",
			}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Verify that the ClusterOrder is updated to reflect the new size
		clusterOrderKey := crclient.ObjectKey{
			Namespace: clusterOrderObj.GetNamespace(),
			Name:      clusterOrderObj.GetName(),
		}
		Eventually(func(g Gomega) {
			g.Expect(kubeClient.Get(ctx, clusterOrderKey, clusterOrderObj)).To(Succeed())
			g.Expect(clusterOrderObj.Spec.NodeRequests).To(HaveLen(1))
			g.Expect(clusterOrderObj.Spec.NodeRequests[0].NumberOfNodes).To(Equal(5))
		}, time.Minute, time.Second).Should(Succeed())
		Expect(clusterOrderObj.UID).To(Equal(orderUID))
		Expect(clusterOrderObj.Spec.NodeRequests[0]).To(Equal(*expectedRequest))
	},
		Entry("bare metal", publicv1.ClusterNodeSet_builder{
			Size: proto.Int32(3), BareMetal: publicv1.ClusterBareMetalWorkers_builder{}.Build(),
		}.Build()),
		Entry("virtual machine", publicv1.ClusterNodeSet_builder{
			Size: proto.Int32(3), VirtualMachine: publicv1.ClusterVirtualMachineWorkers_builder{}.Build(),
		}.Build()),
	)
	Describe("Manages secrets as part of the cluster lifecycle", func() {
		var (
			secretsClient publicv1.SecretsClient
		)
		BeforeEach(func() {
			secretsClient = publicv1.NewSecretsClient(tool.ExternalView().UserConn())
		})

		It("Creates and deletes hub secrets when a cluster is created and deleted", func() {
			// Create the cluster
			response, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-cluster-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template:          publicv1.ClusterTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
						NetworkAttachment: network.clusterAttachment(),
						NodeSets:          testClusterNodeSets(bareMetalInstanceTypeName, 3),
						TemplateParameters: map[string]*anypb.Any{
							"my": makeAny(wrapperspb.String("my_value")),
						}}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			DeferCleanup(func() {
				_, err := clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err == nil || grpcstatus.Code(err) == grpccodes.NotFound).To(BeTrue())
			})

			// Arrange the HyperShift resources that a real provisioner would create.
			kubeClient := tool.KubeClient()
			clusterOrderList := &osacv1alpha1.ClusterOrderList{}
			var clusterOrderObj *osacv1alpha1.ClusterOrder
			Eventually(func(g Gomega) {
				err := kubeClient.List(ctx, clusterOrderList, crclient.MatchingLabels{
					labels.ClusterOrderUuid: object.GetId(),
				})
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(clusterOrderList.Items).To(HaveLen(1))
				clusterOrderObj = &clusterOrderList.Items[0]
			}, time.Minute, time.Second).Should(Succeed())

			hostedClusterNamespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: clusterOrderObj.GetName()},
			}
			err = kubeClient.Create(ctx, hostedClusterNamespace)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() {
				err := kubeClient.Delete(ctx, hostedClusterNamespace)
				Expect(err == nil || kubeerrors.IsNotFound(err)).To(BeTrue())
			})

			kubeconfigSecretObj := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: hostedClusterNamespace.GetName(),
					Name:      "kubeconfig",
				},
				Data: map[string][]byte{"kubeconfig": []byte("my-kubeconfig")},
			}
			passwordSecretObj := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: hostedClusterNamespace.GetName(),
					Name:      "kubeadmin-password",
				},
				Data: map[string][]byte{"password": []byte("my-password")},
			}
			Expect(kubeClient.Create(ctx, kubeconfigSecretObj)).To(Succeed())
			Expect(kubeClient.Create(ctx, passwordSecretObj)).To(Succeed())

			hostedClusterObj := &unstructured.Unstructured{}
			hostedClusterObj.SetGroupVersionKind(gvks.HostedCluster)
			hostedClusterObj.SetNamespace(hostedClusterNamespace.GetName())
			hostedClusterObj.SetName(clusterOrderObj.GetName())
			Expect(kubeClient.Create(ctx, hostedClusterObj)).To(Succeed())

			hostedClusterUpdate := hostedClusterObj.DeepCopy()
			hostedClusterUpdate.Object["status"] = map[string]any{
				"kubeconfig":        map[string]any{"name": kubeconfigSecretObj.GetName()},
				"kubeadminPassword": map[string]any{"name": passwordSecretObj.GetName()},
			}
			Expect(kubeClient.Status().Patch(
				ctx, hostedClusterUpdate, crclient.MergeFrom(hostedClusterObj),
			)).To(Succeed())

			clusterOrderUpdate := clusterOrderObj.DeepCopy()
			clusterOrderUpdate.Status.Phase = osacv1alpha1.ClusterOrderPhaseReady
			clusterOrderUpdate.Status.ClusterReference = &osacv1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hostedClusterObj.GetNamespace(),
				HostedClusterName: hostedClusterObj.GetName(),
			}
			Expect(kubeClient.Status().Patch(
				ctx, clusterOrderUpdate, crclient.MergeFrom(clusterOrderObj),
			)).To(Succeed())

			privateClustersClient := privatev1.NewClustersClient(tool.InternalView().AdminConn())
			privateClusterResponse, err := privateClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			privateCluster := privateClusterResponse.GetObject()
			privateCluster.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_READY)
			privateCluster.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now()))
			// Mask out the finalizers, which the reconciler may change after the read.
			_, err = privateClustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privateCluster,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.state", "status.state_transition_time",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			_, err = privateClustersClient.Signal(ctx, privatev1.ClustersSignalRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// The secret references should be populated in the cluster status:
			var kubeconfigID, passwordID string
			Eventually(func(g Gomega) {
				cluster, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				kubeconfigID = cluster.GetObject().GetStatus().GetKubeconfigSecret().GetId()
				passwordID = cluster.GetObject().GetStatus().GetPasswordSecret().GetId()
				g.Expect(kubeconfigID).ToNot(BeEmpty())
				g.Expect(passwordID).ToNot(BeEmpty())
			}, time.Minute, time.Second).Should(Succeed())

			// Make sure the secrets exist:
			configSecret, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: kubeconfigID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(configSecret.GetObject().GetData()).To(HaveKey("kubeconfig"))

			passwordSecret, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: passwordID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(passwordSecret.GetObject().GetData()).To(HaveKey("password"))

			// Delete the cluster:
			_, err = clustersClient.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			err = kubeClient.Delete(ctx, clusterOrderObj)
			Expect(err == nil || kubeerrors.IsNotFound(err)).To(BeTrue())

			Eventually(func(g Gomega) {
				_, err := privateClustersClient.Signal(ctx, privatev1.ClustersSignalRequest_builder{
					Id: object.GetId(),
				}.Build())
				if err != nil {
					g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				}

				_, err = secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
					Id: kubeconfigID,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				verifyNotFound(g, err)
				_, err = secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
					Id: passwordID,
				}.Build())
				verifyNotFound(g, err)
			}, time.Minute, time.Second).Should(Succeed())
		})
	})
})
