/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("upgrade attempt projection", func() {
	It("projects one shared ID for every component", func() {
		cluster := privatev1.Cluster_builder{
			Spec: privatev1.ClusterSpec_builder{
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"compute": {}, "gpu": {},
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{UpgradeAttemptId: "cluster-id"}.Build(),
		}.Build()
		values := map[string]string{annotations.Tenant: "tenant-1"}
		setUpgradeAttemptAnnotations(values, cluster.GetStatus())
		Expect(values[osacv1alpha1.UpgradeAttemptIDAnnotation]).To(Equal("cluster-id"))
		Expect(values[annotations.Tenant]).To(Equal("tenant-1"))
		setUpgradeAttemptAnnotations(values, &privatev1.ClusterStatus{})
		Expect(values).To(Equal(map[string]string{annotations.Tenant: "tenant-1"}))
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		t := &task{
			cluster: privatev1.Cluster_builder{
				Id: "test-cluster",
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-1",
				}.Build(),
			}.Build(),
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		t := &task{
			cluster: privatev1.Cluster_builder{
				Id: "test-cluster",
				Metadata: privatev1.Metadata_builder{
					Tenant: "",
				}.Build(),
			}.Build(),
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		t := &task{
			cluster: privatev1.Cluster_builder{
				Id: "test-cluster",
			}.Build(),
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("update tenant annotation", func() {
	const (
		clusterID    = "test-cluster-id"
		tenantName   = "my-tenant"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
	)

	var (
		ctx             context.Context
		ctrl            *gomock.Controller
		orderNameClient *MockClustersClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		orderNameClient = NewMockClustersClient(ctrl)
		orderNameClient.EXPECT().ReserveOrderName(gomock.Any(), gomock.Any()).
			Return(privatev1.ClustersReserveOrderNameResponse_builder{Name: "order-bcdfg"}.Build(), nil).
			AnyTimes()
	})

	resolvedSelection := func() *privatev1.AddOnOperatorReferenceList {
		return privatev1.AddOnOperatorReferenceList_builder{Items: []*privatev1.AddOnOperatorReference{
			privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
			privatev1.AddOnOperatorReference_builder{Id: "operator-2", Name: "operator-two"}.Build(),
		}}.Build()
	}
	wantResolvedNames := []string{"operator-one", "operator-two"}

	DescribeTable("creates a ClusterOrder only with a reserved name", func(reservationErr error, repairFailedCluster bool, selection *privatev1.AddOnOperatorReferenceList, wantNames []string) {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
					Subnet:         &privatev1.SubnetLocalReference{Name: "created-subnet"},
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{{Name: "created-security-group"}},
				}.Build(),
				AddOnOperators: selection,
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		var observedNames []string
		var activeName string
		syncErr := errors.New("activity synchronization failed")
		failSync := repairFailedCluster
		t := &task{
			r: &function{
				logger:              logger,
				clustersClient:      orderNameClient,
				networkingHubReader: readyClusterNetworkingHubReader(hubID, hubNamespace, fakeClient),
				maskCalculator:      nil,
				recordOrderActivity: func(ctx context.Context, id, name string) error {
					Expect(id).To(Equal(clusterID))
					observedNames = append(observedNames, name)
					if name != "" {
						// An order is active only after its create reaches Kubernetes.
						if err := fakeClient.Get(ctx, clnt.ObjectKey{Namespace: hubNamespace, Name: name},
							&osacv1alpha1.ClusterOrder{}); err != nil {
							return err
						}
						if failSync {
							failSync = false
							return syncErr
						}
					}
					activeName = name
					return nil
				},
			},
			cluster: cluster,
		}
		if reservationErr != nil {
			client := NewMockClustersClient(ctrl)
			client.EXPECT().ReserveOrderName(gomock.Any(), gomock.Any()).Return(nil, reservationErr)
			t.r.clustersClient = client
		}

		err := t.update(ctx)
		if repairFailedCluster {
			Expect(errors.Is(err, syncErr)).To(BeTrue())
			Expect(activeName).To(BeEmpty())
			hubCache := controllers.NewMockHubCache(ctrl)
			hubCache.EXPECT().Get(gomock.Any(), hubID).
				Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil)
			t.r.hubCache = hubCache
			cluster.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_FAILED)
			cluster.GetSpec().SetAddOnOperators(nil)
			Expect(t.update(ctx)).To(Succeed())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}

		// Verify the ClusterOrder CR was created with the tenant annotation
		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		if reservationErr != nil {
			Expect(list.Items).To(BeEmpty())
			Expect(observedNames).To(Equal([]string{""}))
			Expect(cluster.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_FAILED))
			return
		}
		Expect(list.Items).To(HaveLen(1))

		createdCR := list.Items[0]
		if repairFailedCluster {
			Expect(observedNames).To(Equal([]string{"", createdCR.Name, createdCR.Name}))
		} else {
			Expect(observedNames).To(Equal([]string{"", createdCR.Name}))
		}
		Expect(activeName).To(Equal(createdCR.Name))
		Expect(createdCR.Name).To(Equal("order-bcdfg"))
		Expect(createdCR.GenerateName).To(BeEmpty())
		Expect(createdCR.GetAnnotations()).To(HaveKeyWithValue(annotations.Tenant, tenantName))
		Expect(createdCR.GetAnnotations()).NotTo(HaveKey("osac.openshift.io/fulfillment-trust-enabled"))
		Expect(createdCR.GetLabels()).To(HaveKeyWithValue(labels.ClusterOrderUuid, clusterID))
		Expect(createdCR.Spec.AddOnOperators).To(HaveExactElements(wantNames))
		Expect(createdCR.Spec.NetworkAttachment).To(Equal(&osacv1alpha1.ClusterNetworkAttachment{
			SubnetRef:         "created-subnet",
			SecurityGroupRefs: []string{"created-security-group"},
		}))
	},
		Entry("preserving tenant identity without trust opt-in and projecting resolved operators", nil, false, resolvedSelection(), wantResolvedNames),
		Entry("reporting exhausted allocation without creating an order", status.Error(codes.ResourceExhausted, "no unused name"), false, resolvedSelection(), wantResolvedNames),
		Entry("repairing activity without changing the order after a failed cluster transition", nil, true, resolvedSelection(), wantResolvedNames),
		Entry("projects no operators for an explicit empty selection", nil, false, &privatev1.AddOnOperatorReferenceList{}, []string{}),
	)

	It("should serialize catalog-item template node sets into ClusterOrder node requests", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "osac.templates.ocp_ci_small"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"ci-worker": privatev1.ClusterNodeSet_builder{
						HostType: &privatev1.HostTypeReference{Name: "ci-worker"},
						Size:     proto.Int32(1),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       hubCache,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.NodeRequests).To(HaveLen(1))
		Expect(list.Items[0].Spec.NodeRequests[0].ResourceClass).To(Equal("ci-worker"))
		Expect(list.Items[0].Spec.NodeRequests[0].NumberOfNodes).To(Equal(1))
	})

	It("should update ClusterOrder when node set size changes on a ready cluster", func() {
		// Create an existing ClusterOrder with size 3:
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID: "test-template",
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "gpu-gb200",
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
						NumberOfNodes: 3,
					},
				},
			},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{Image: "quay.io/ocp/release:4.17.0"}.Build(),
				}.Build(),
			}.Build(), nil)

		// Create a cluster in READY state with updated node set size (5):
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"gpu-gb200": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(5),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				UpgradeAttemptId: "shared-id",
				State:            privatev1.ClusterState_CLUSTER_STATE_READY,
				Hub:              hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"gpu-gb200": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id"},
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: clusterVersionsClient,
				maskCalculator:        nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Verify the ClusterOrder was patched with the new size:
		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		updatedCR := list.Items[0]
		Expect(updatedCR.Spec.NodeRequests).To(HaveLen(1))
		Expect(updatedCR.Spec.NodeRequests[0].BareMetal.InstanceType).To(Equal("gpu.gb200"))
		Expect(updatedCR.Spec.NodeRequests[0].NumberOfNodes).To(Equal(5))
	})

	It("preserves the existing network attachment while patching a node set update", func() {
		storedAttachment := &osacv1alpha1.ClusterNetworkAttachment{
			SubnetRef:         "stored-subnet-private",
			SecurityGroupRefs: []string{"stored-security-group-private"},
		}
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-network-immutable",
			Namespace: hubNamespace,
			Labels:    map[string]string{labels.ClusterOrderUuid: clusterID},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID:        "test-template",
				NetworkAttachment: storedAttachment,
				NodeRequests: []osacv1alpha1.NodeRequest{{
					NodeSet:       "gpu-gb200",
					BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
					NumberOfNodes: 3,
				}},
			},
		}
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existingOrder).Build()
		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{Image: "quay.io/ocp/release:4.17.0"}.Build(),
				}.Build(),
			}.Build(), nil)
		var logOutput bytes.Buffer
		t := &task{
			r: &function{
				logger:                slog.New(slog.NewTextHandler(&logOutput, nil)),
				networkingHubReader:   readyClusterNetworkingHubReader(hubID, hubNamespace, fakeClient),
				clusterVersionsClient: clusterVersionsClient,
			},
			cluster: privatev1.Cluster_builder{
				Id: clusterID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
					Tenant:     tenantName,
				}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
					Version:  &privatev1.ClusterVersionReference{Id: "version-id"},
					NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
						Subnet:         &privatev1.SubnetLocalReference{Name: "requested-subnet"},
						SecurityGroups: []*privatev1.SecurityGroupLocalReference{{Name: "requested-security-group"}},
					}.Build(),
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"gpu-gb200": privatev1.ClusterNodeSet_builder{
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
							Size:      proto.Int32(5),
						}.Build(),
					},
				}.Build(),
				Status: privatev1.ClusterStatus_builder{
					State: privatev1.ClusterState_CLUSTER_STATE_READY,
					Hub:   hubID,
					NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
						"gpu-gb200": privatev1.ClusterNodeSetStatus_builder{
							Version: &privatev1.ClusterVersionReference{Id: "version-id"},
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		Expect(t.update(ctx)).To(Succeed())
		updatedOrder := &osacv1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(existingOrder), updatedOrder)).To(Succeed())
		Expect(updatedOrder.Spec.NetworkAttachment).To(Equal(storedAttachment))
		Expect(updatedOrder.Spec.NodeRequests).To(HaveLen(1))
		Expect(updatedOrder.Spec.NodeRequests[0].NumberOfNodes).To(Equal(5))
		Expect(logOutput.String()).To(ContainSubstring("preserving stored network attachment"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-subnet-private"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-security-group-private"))
	})

	It("should update ClusterOrder when node set size changes on a progressing cluster", func() {
		// Create an existing ClusterOrder with size 3:
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID: "test-template",
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "gpu-gb200",
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
						NumberOfNodes: 3,
					},
				},
			},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{Image: "quay.io/ocp/release:4.17.0"}.Build(),
				}.Build(),
			}.Build(), nil)

		// Create a cluster in PROGRESSING state with updated node set size (5):
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"gpu-gb200": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(5),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"gpu-gb200": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id"},
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: clusterVersionsClient,
				maskCalculator:        nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Verify the ClusterOrder was patched with the new size:
		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		updatedCR := list.Items[0]
		Expect(updatedCR.Spec.NodeRequests).To(HaveLen(1))
		Expect(updatedCR.Spec.NodeRequests[0].BareMetal.InstanceType).To(Equal("gpu.gb200"))
		Expect(updatedCR.Spec.NodeRequests[0].NumberOfNodes).To(Equal(5))
	})

	It("should not update ClusterOrder when cluster is in failed state", func() {
		// Create an existing ClusterOrder with size 3:
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID: "test-template",
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "gpu-gb200",
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
						NumberOfNodes: 3,
					},
				},
			},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		// No hubCache expectation — the reconciler should return before touching the hub.

		// Create a cluster in FAILED state with updated node set size (5):
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"gpu-gb200": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(5),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_FAILED,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       nil,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Verify the ClusterOrder was NOT patched — size should still be 3:
		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		unchangedCR := list.Items[0]
		Expect(unchangedCR.Spec.NodeRequests).To(HaveLen(1))
		Expect(unchangedCR.Spec.NodeRequests[0].NumberOfNodes).To(Equal(3))
	})

	It("should map explicit cluster fields to ClusterOrder CR spec", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		versionName := "4-17-0"
		resolvedImage := "quay.io/openshift-release-dev/ocp-release:4.17.0-multi"
		podCIDR := "10.128.0.0/14"
		serviceCIDR := "172.30.0.0/16"

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{
						Image: resolvedImage,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template:                       &privatev1.ClusterTemplateReference{Name: "test-template"},
				SshKey:                         privatev1.SecretReference_builder{Id: "canonical-key-id"}.Build(),
				Version:                        &privatev1.ClusterVersionReference{Id: "version-id", Name: versionName},
				SupportsAutomaticCaasEndpoints: true,
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"workers": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "bm.large"}}.Build(),
						Size:      proto.Int32(2),
					}.Build(),
				},
				Network: privatev1.ClusterNetwork_builder{
					PodCidr:     &podCIDR,
					ServiceCidr: &serviceCIDR,
				}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"workers": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id", Name: versionName},
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: clusterVersionsClient,
				clustersClient:        orderNameClient,
				maskCalculator:        nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Verify the ClusterOrder CR spec contains the explicit fields
		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		createdCR := list.Items[0]
		Expect(createdCR.Spec.SSHKey).NotTo(BeNil())
		Expect(createdCR.Spec.SSHKey.ID).To(Equal("canonical-key-id"))
		Expect(createdCR.Spec.SupportsAutomaticCaaSEndpoints).To(BeTrue())
		Expect(createdCR.Spec.ReleaseImage).To(Equal(resolvedImage))
		Expect(createdCR.Spec.NodeRequests).To(HaveLen(1))
		Expect(createdCR.Spec.NodeRequests[0].ReleaseImage).To(Equal(resolvedImage))
		Expect(createdCR.Spec.Network).ToNot(BeNil())
		Expect(createdCR.Spec.Network.PodCIDR).To(Equal(podCIDR))
		Expect(createdCR.Spec.Network.ServiceCIDR).To(Equal(serviceCIDR))
	})

	It("should map network_attachment to ClusterOrder networkAttachment", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{
						Name: "my-subnet",
					}.Build(),
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{Name: "sg-allow-ssh"}.Build(),
						privatev1.SecurityGroupLocalReference_builder{Name: "sg-allow-http"}.Build(),
					},
				}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:              logger,
				clustersClient:      orderNameClient,
				networkingHubReader: readyClusterNetworkingHubReader(hubID, hubNamespace, fakeClient),
				maskCalculator:      nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		createdCR := list.Items[0]
		Expect(createdCR.Spec.NetworkAttachment).ToNot(BeNil())
		Expect(createdCR.Spec.NetworkAttachment.SubnetRef).To(Equal("my-subnet"))
		Expect(createdCR.Spec.NetworkAttachment.SecurityGroupRefs).To(Equal([]string{"sg-allow-ssh", "sg-allow-http"}))
	})

	It("should use the canonical ID for SubnetRef and SecurityGroupRefs when both are set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{
						Id:   "subnet-uuid-1234",
						Name: "my-subnet",
					}.Build(),
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{
							Id:   "sg-uuid-1111",
							Name: "sg-allow-ssh",
						}.Build(),
						privatev1.SecurityGroupLocalReference_builder{
							Id:   "sg-uuid-2222",
							Name: "sg-allow-http",
						}.Build(),
					},
				}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyClusterNetworkingHubReader(hubID, hubNamespace, fakeClient),
				clustersClient:      orderNameClient,
				maskCalculator:      nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		createdCR := list.Items[0]
		Expect(createdCR.Spec.NetworkAttachment).ToNot(BeNil())
		// BMaaS keys attachments and leases by the Fulfillment API ID.
		Expect(createdCR.Spec.NetworkAttachment.SubnetRef).To(Equal("subnet-uuid-1234"))
		Expect(createdCR.Spec.NetworkAttachment.SecurityGroupRefs).To(Equal([]string{"sg-uuid-1111", "sg-uuid-2222"}))
	})

	It("should leave ClusterOrder networkAttachment nil when network_attachment is absent", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				// No network_attachment set
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       hubCache,
				clustersClient: orderNameClient,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		createdCR := list.Items[0]
		Expect(createdCR.Spec.NetworkAttachment).To(BeNil())
	})

	It("should resolve pull_secret_secret into ClusterOrder spec.pullSecret", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		resolvedPullSecret := `{"auths":{"quay.io":{"auth":"dXNlcjpwYXNz"}}}`
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.SecretsGetResponse_builder{
				Object: privatev1.Secret_builder{
					Id: "pull-secret-id",
					Data: map[string][]byte{
						dockerConfigJSONKey: []byte(resolvedPullSecret),
					},
				}.Build(),
			}.Build(), nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				PullSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "pull-secret-id",
				}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       hubCache,
				secretsClient:  secretsClient,
				clustersClient: orderNameClient,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.PullSecret).To(Equal(resolvedPullSecret))
	})

	It("should project the ssh_key Secret ID into ClusterOrder spec.sshKey", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				SshKey:   privatev1.SecretReference_builder{Id: "canonical-key-id"}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       hubCache,
				clustersClient: orderNameClient,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.SSHKey).NotTo(BeNil())
		Expect(list.Items[0].Spec.SSHKey.ID).To(Equal("canonical-key-id"))

		// The serialized ClusterOrder must never contain key material, only
		// the canonical Secret ID.
		encoded, err := json.Marshal(list.Items[0].Spec)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(encoded)).To(ContainSubstring(`"sshKey":{"id":"canonical-key-id"}`))
	})

	It("should omit ClusterOrder spec.sshKey when the Cluster has no reference", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:         logger,
				hubCache:       hubCache,
				clustersClient: orderNameClient,
				maskCalculator: nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.SSHKey).To(BeNil())
	})

	It("should resolve ReleaseImage via ClusterVersion on every reconcile", func() {
		resolvedImage := "quay.io/openshift-release-dev/ocp-release:4.17.0-multi"
		versionName := "4-17-0"

		// Existing ClusterOrder has size 3 and a previously resolved ReleaseImage:
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID:   "test-template",
				ReleaseImage: resolvedImage,
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "gpu-gb200",
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
						NumberOfNodes: 3,
					},
				},
			},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{
						Image: resolvedImage,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		// Cluster spec has updated node-set size (5), simulating a resize:
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id", Name: versionName},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"gpu-gb200": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(5),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"gpu-gb200": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id"},
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: clusterVersionsClient,
				maskCalculator:        nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		patchedCR := list.Items[0]
		Expect(patchedCR.Spec.ReleaseImage).To(Equal(resolvedImage))
		Expect(patchedCR.Spec.NodeRequests).To(HaveLen(1))
		Expect(patchedCR.Spec.NodeRequests[0].NumberOfNodes).To(Equal(5))
		Expect(patchedCR.Spec.NodeRequests[0].ReleaseImage).To(Equal(resolvedImage))
	})

	It("should update ReleaseImage when version changes", func() {
		oldImage := "quay.io/openshift-release-dev/ocp-release:4.17.0-multi"
		newImage := "quay.io/openshift-release-dev/ocp-release:4.18.0-multi"
		otherImage := "quay.io/openshift-release-dev/ocp-release:4.16.0-multi"
		newVersionName := "4-18-0"

		// Existing ClusterOrder was created with the old version:
		existingOrder := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID:   "test-template",
				ReleaseImage: oldImage,
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "gpu-gb200",
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "gpu.gb200"},
						NumberOfNodes: 3,
					},
				},
			},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		// Mock resolves each requested version independently:
		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ClusterVersionsGetRequest,
				_ ...grpc.CallOption) (*privatev1.ClusterVersionsGetResponse, error) {
				images := map[string]string{
					"version-id-4-18": newImage,
					"version-id-4-17": oldImage,
					"version-id-4-16": otherImage,
				}
				image, ok := images[req.GetId()]
				Expect(ok).To(BeTrue(), "unexpected version ID: %s", req.GetId())
				return privatev1.ClusterVersionsGetResponse_builder{
					Object: privatev1.ClusterVersion_builder{
						Spec: privatev1.ClusterVersionSpec_builder{Image: image}.Build(),
					}.Build(),
				}.Build(), nil
			}).AnyTimes()

		// Cluster spec now references the new version:
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id-4-18", Name: newVersionName},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"gpu-gb200": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(3),
					}.Build(),
					"batch": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "gpu.gb200"}}.Build(),
						Size:      proto.Int32(2),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"gpu-gb200": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id-4-17", Name: "4-17-0"},
					}.Build(),
					"batch": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "version-id-4-16", Name: "4-16-0"},
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: clusterVersionsClient,
				maskCalculator:        nil,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		patchedCR := list.Items[0]
		Expect(patchedCR.Spec.ReleaseImage).To(Equal(newImage))
		images := map[string]string{}
		for _, request := range patchedCR.Spec.NodeRequests {
			images[request.NodeSet] = request.ReleaseImage
		}
		Expect(images).To(Equal(map[string]string{
			"gpu-gb200": oldImage,
			"batch":     otherImage,
		}))
	})
})

var _ = Describe("whole-cluster node-set scheduling", func() {
	const (
		clusterID    = "test-cluster-id"
		tenantName   = "my-tenant"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	newAggregateEntry := func(state privatev1.ClusterUpgradeState) *privatev1.ClusterUpgradeHistoryEntry {
		return privatev1.ClusterUpgradeHistoryEntry_builder{
			AttemptId:           "shared-id",
			SourceVersion:       "4.17.0",
			TargetVersion:       "4.18.0",
			AcceptedTime:        timestamppb.New(time.Unix(1000, 0)),
			StateTransitionTime: timestamppb.New(time.Unix(1100, 0)),
			State:               state,
		}.Build()
	}

	newNodeSetState := func(name string, state privatev1.ClusterUpgradeState) *privatev1.ClusterUpgradeNodeSetState {
		return privatev1.ClusterUpgradeNodeSetState_builder{
			NodeSetId:           name,
			TimeoutNodeCount:    3,
			State:               state,
			StateTransitionTime: timestamppb.New(time.Unix(1200, 0)),
		}.Build()
	}

	newActiveUpgradeAttempt := func() *privatev1.ClusterUpgradeAttemptState {
		return privatev1.ClusterUpgradeAttemptState_builder{
			ControlPlane: privatev1.ClusterUpgradeControlPlaneState_builder{
				State:               privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
				AcceptedTime:        timestamppb.New(time.Unix(1000, 0)),
				StateTransitionTime: timestamppb.New(time.Unix(1100, 0)),
			}.Build(),
			NodeSets: []*privatev1.ClusterUpgradeNodeSetState{
				newNodeSetState("compute", privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING),
				newNodeSetState("gpu", privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED),
			},
			NodeSetsScheduledTime: timestamppb.New(time.Unix(1200, 0)),
		}.Build()
	}

	newUpgradeCluster := func() *privatev1.Cluster {
		return privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id-4-18", Name: "4-18-0"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "bm.large"}}.Build(),
						Size:      proto.Int32(3),
					}.Build(),
					"gpu": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: &privatev1.BareMetalInstanceTypeReference{Name: "bm.gpu"}}.Build(),
						Size:      proto.Int32(2),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				UpgradeAttemptId: "shared-id",
				State:            privatev1.ClusterState_CLUSTER_STATE_READY,
				Hub:              hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"compute": privatev1.ClusterNodeSetStatus_builder{
						ObservedVersion: "4.17.0", Version: &privatev1.ClusterVersionReference{Id: "version-id-4-18", Name: "4-18-0"},
					}.Build(),
					"gpu": privatev1.ClusterNodeSetStatus_builder{
						ObservedVersion: "4.18.0", Version: &privatev1.ClusterVersionReference{Id: "version-id-4-18", Name: "4-18-0"},
					}.Build(),
				},
				ActiveUpgradeAttempt: newActiveUpgradeAttempt(),
				UpgradeHistory: []*privatev1.ClusterUpgradeHistoryEntry{
					newAggregateEntry(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING),
				},
			}.Build(),
		}.Build()
	}

	newExistingOrder := func() *osacv1alpha1.ClusterOrder {
		return &osacv1alpha1.ClusterOrder{
			Name:      "order-upgrade",
			Namespace: hubNamespace,
			Labels:    map[string]string{labels.ClusterOrderUuid: clusterID},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID:   "test-template",
				ReleaseImage: "quay.io/ocp/release:4.17.0",
				NodeRequests: []osacv1alpha1.NodeRequest{
					{NodeSet: "compute", BareMetal: &osacv1alpha1.BareMetalNodeSpec{InstanceType: "bm.large"}, NumberOfNodes: 3},
					{NodeSet: "gpu", BareMetal: &osacv1alpha1.BareMetalNodeSpec{InstanceType: "bm.gpu"}, NumberOfNodes: 2},
				},
			},
		}
	}

	newVersionClient := func(image string) *MockClusterVersionsClient {
		client := NewMockClusterVersionsClient(ctrl)
		client.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(privatev1.ClusterVersionsGetResponse_builder{
				Object: privatev1.ClusterVersion_builder{
					Spec: privatev1.ClusterVersionSpec_builder{Image: image}.Build(),
				}.Build(),
			}.Build(), nil).
			AnyTimes()
		return client
	}

	It("projects every node-set image in one update after control-plane success", func() {
		order := newExistingOrder()
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		patchCalls := 0
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(order).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, patch clnt.Patch, opts ...clnt.PatchOption) error {
					patchCalls++
					return client.Patch(ctx, obj, patch, opts...)
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()
		cluster := newUpgradeCluster()
		t := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: newVersionClient("quay.io/ocp/release:4.18.0"),
			},
			cluster: cluster,
		}

		Expect(t.update(ctx)).To(Succeed())

		Expect(patchCalls).To(Equal(1))
		updated := &osacv1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(order), updated)).To(Succeed())
		Expect(updated.Spec.ReleaseImage).To(Equal("quay.io/ocp/release:4.18.0"))
		Expect(updated.Annotations[osacv1alpha1.UpgradeAttemptIDAnnotation]).To(Equal("shared-id"))
		for _, request := range updated.Spec.NodeRequests {
			Expect(request.ReleaseImage).To(Equal("quay.io/ocp/release:4.18.0"))
		}
		Expect(cluster.GetStatus().GetNodeSets()["compute"].GetVersion().GetName()).To(Equal("4-18-0"))
		Expect(cluster.GetStatus().GetNodeSets()["gpu"].GetVersion().GetName()).To(Equal("4-18-0"))
		active := cluster.GetStatus().GetActiveUpgradeAttempt()
		Expect(cluster.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(cluster.GetStatus().GetUpgradeHistory()[0].GetAttemptId()).To(Equal("shared-id"))
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		Expect(active.GetNodeSets()).To(HaveLen(2))
		Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
		Expect(active.GetNodeSets()[0].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		Expect(active.GetNodeSets()[1].GetNodeSetId()).To(Equal("gpu"))
		Expect(active.GetNodeSets()[1].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))

		specAfterFirstUpdate := updated.Spec
		Expect(t.update(ctx)).To(Succeed())
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(order), updated)).To(Succeed())
		Expect(updated.Spec).To(Equal(specAfterFirstUpdate))
		Expect(cluster.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
	})

	It("keeps scheduled state while image resolution fails and retries after recovery", func() {
		order := newExistingOrder()
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(order).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()
		cluster := newUpgradeCluster()
		emptyVersionClient := NewMockClusterVersionsClient(ctrl)
		emptyVersionClient.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.NotFound, "cluster version not found")).
			AnyTimes()
		var persisted *privatev1.Cluster
		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				persisted = req.GetObject()
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			Times(1)
		f := &function{
			logger:                logger,
			hubCache:              hubCache,
			clustersClient:        clustersClient,
			clusterVersionsClient: emptyVersionClient,
			maskCalculator:        masks.NewCalculator().Build(),
		}
		originalActive := proto.Clone(cluster.GetStatus().GetActiveUpgradeAttempt()).(*privatev1.ClusterUpgradeAttemptState)

		Expect(f.run(ctx, cluster)).To(Succeed())
		Expect(persisted).NotTo(BeNil())
		Expect(proto.Equal(persisted.GetStatus().GetActiveUpgradeAttempt(), originalActive)).To(BeTrue())
		Expect(persisted.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(persisted.GetStatus().GetUpgradeHistory()[0].GetAttemptId()).To(Equal("shared-id"))
		Expect(persisted.GetStatus().GetUpgradeHistory()[0].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
		Expect(persisted.GetStatus().GetNodeSets()["compute"].GetVersion().GetName()).To(Equal("4-18-0"))
		Expect(persisted.GetStatus().GetNodeSets()["gpu"].GetVersion().GetName()).To(Equal("4-18-0"))
		unchanged := &osacv1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(order), unchanged)).To(Succeed())
		Expect(unchanged.Spec.NodeRequests[0].ReleaseImage).To(BeEmpty())

		retryTask := &task{
			r: &function{
				logger:                logger,
				hubCache:              hubCache,
				clusterVersionsClient: newVersionClient("quay.io/ocp/release:4.18.0"),
			},
			cluster: persisted,
		}
		Expect(retryTask.update(ctx)).To(Succeed())
		recovered := &osacv1alpha1.ClusterOrder{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(order), recovered)).To(Succeed())
		Expect(recovered.Spec.NodeRequests[0].ReleaseImage).To(Equal("quay.io/ocp/release:4.18.0"))
		Expect(recovered.Spec.NodeRequests[1].ReleaseImage).To(Equal("quay.io/ocp/release:4.18.0"))
		Expect(proto.Equal(persisted.GetStatus().GetActiveUpgradeAttempt(), originalActive)).To(BeTrue())
		Expect(persisted.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(persisted.GetStatus().GetUpgradeHistory()[0].GetAttemptId()).To(Equal("shared-id"))
		Expect(persisted.GetStatus().GetUpgradeHistory()[0].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
	})
})

var _ = Describe("addNodeReleaseImages", func() {
	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("resolves canonical node-set version references by ID", func() {
		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request *privatev1.ClusterVersionsGetRequest, _ ...grpc.CallOption) (*privatev1.ClusterVersionsGetResponse, error) {
				Expect(request.GetId()).To(Equal("node-version-id"))
				return privatev1.ClusterVersionsGetResponse_builder{
					Object: privatev1.ClusterVersion_builder{
						Spec: privatev1.ClusterVersionSpec_builder{
							Image: "quay.io/ocp/release:4.17.0",
						}.Build(),
					}.Build(),
				}.Build(), nil
			}).
			Times(1)

		cluster := privatev1.Cluster_builder{
			Status: privatev1.ClusterStatus_builder{
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"compute": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "node-version-id"},
					}.Build(),
					"gpu": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "node-version-id"},
					}.Build(),
				},
			}.Build(),
		}.Build()
		spec := &osacv1alpha1.ClusterOrderSpec{
			NodeRequests: []osacv1alpha1.NodeRequest{
				{NodeSet: "compute"}, {NodeSet: "gpu"},
			},
		}
		t := &task{
			r:       &function{clusterVersionsClient: clusterVersionsClient},
			cluster: cluster,
		}

		Expect(t.addNodeReleaseImages(ctx, spec)).To(Succeed())
		Expect(spec.NodeRequests[0].ReleaseImage).To(Equal("quay.io/ocp/release:4.17.0"))
		Expect(spec.NodeRequests[1].ReleaseImage).To(Equal("quay.io/ocp/release:4.17.0"))
	})

	It("returns cluster-version-not-found for a gRPC NotFound response", func() {
		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.NotFound, "cluster version not found"))

		t := &task{
			r: &function{clusterVersionsClient: clusterVersionsClient},
		}

		_, err := t.resolveVersionImageByID(ctx, "missing-node-version-id")
		Expect(err).To(MatchError(fmt.Errorf(
			"%w: %q", errClusterVersionNotFound, "missing-node-version-id",
		)))
	})

	It("wraps non-NotFound gRPC failures without classifying them as missing", func() {
		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.Unavailable, "connection refused"))

		t := &task{
			r: &function{clusterVersionsClient: clusterVersionsClient},
		}

		_, err := t.resolveVersionImageByID(ctx, "node-version-id")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to get cluster version \"node-version-id\""))
		Expect(errors.Is(err, errClusterVersionNotFound)).To(BeFalse())
	})
})

var _ = Describe("update version resolution failure", func() {
	const (
		clusterID    = "test-cluster-id"
		tenantName   = "my-tenant"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("should set ResourcesUnavailable condition when cluster version is not found", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil)

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.NotFound, "cluster version not found"))

		var updateReq *privatev1.ClustersUpdateRequest
		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				updateReq = req
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			Times(1)

		versionName := "nonexistent-version"
		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id", Name: versionName},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			hubCache:              hubCache,
			clustersClient:        clustersClient,
			clusterVersionsClient: clusterVersionsClient,
			maskCalculator:        nil,
		}

		err := f.run(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())

		Expect(updateReq).ToNot(BeNil(), "Update should have been called")
		conditions := updateReq.GetObject().GetStatus().GetConditions()
		found := false
		for _, c := range conditions {
			if c.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING {
				Expect(c.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
				Expect(c.GetReason()).To(Equal("ResourcesUnavailable"))
				Expect(c.GetMessage()).To(ContainSubstring("cluster version not found"))
				found = true
			}
		}
		Expect(found).To(BeTrue(), "should have set ResourcesUnavailable condition")
	})

	It("should set ResourcesUnavailable condition when a canonical node-set version is not found", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()

		clusterVersionsClient := NewMockClusterVersionsClient(ctrl)
		clusterVersionsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request *privatev1.ClusterVersionsGetRequest,
				_ ...grpc.CallOption) (*privatev1.ClusterVersionsGetResponse, error) {
				if request.GetId() != "version-id-4-17" {
					return nil, status.Error(codes.NotFound, "cluster version not found")
				}
				return privatev1.ClusterVersionsGetResponse_builder{
					Object: privatev1.ClusterVersion_builder{
						Spec: privatev1.ClusterVersionSpec_builder{
							Image: "quay.io/ocp/release:4.17.0",
						}.Build(),
					}.Build(),
				}.Build(), nil
			}).
			AnyTimes()

		var updateReq *privatev1.ClustersUpdateRequest
		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				updateReq = req
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			Times(1)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				Version:  &privatev1.ClusterVersionReference{Id: "version-id-4-17", Name: "4-17-0"},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(1)}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
				NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
					"compute": privatev1.ClusterNodeSetStatus_builder{
						Version: &privatev1.ClusterVersionReference{Id: "missing-node-version-id"},
					}.Build(),
				},
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			hubCache:              hubCache,
			clustersClient:        clustersClient,
			clusterVersionsClient: clusterVersionsClient,
			maskCalculator:        masks.NewCalculator().Build(),
		}

		Expect(f.run(ctx, cluster)).To(Succeed())
		Expect(updateReq).NotTo(BeNil(), "Update should have been called")

		found := false
		for _, condition := range updateReq.GetObject().GetStatus().GetConditions() {
			if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING {
				continue
			}
			Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(condition.GetReason()).To(Equal("ResourcesUnavailable"))
			Expect(condition.GetMessage()).To(ContainSubstring("cluster version not found: \"missing-node-version-id\""))
			found = true
		}
		Expect(found).To(BeTrue(), "should have set ResourcesUnavailable condition")
	})
})

var _ = Describe("update pull secret resolution failure", func() {
	const (
		clusterID    = "test-cluster-id"
		tenantName   = "my-tenant"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		secretID     = "pull-secret-id"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	setupCluster := func() *privatev1.Cluster {
		return privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
				PullSecretSecret: privatev1.SecretLocalReference_builder{
					Id: secretID,
				}.Build(),
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()
	}

	runWithSecretError := func(getErr error, getResp *privatev1.SecretsGetResponse) *privatev1.ClustersUpdateRequest {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil)

		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(getResp, getErr)

		var updateReq *privatev1.ClustersUpdateRequest
		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				updateReq = req
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			Times(1)

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			secretsClient:  secretsClient,
			maskCalculator: nil,
		}

		err := f.run(ctx, setupCluster())
		Expect(err).ToNot(HaveOccurred())
		Expect(updateReq).ToNot(BeNil(), "Update should have been called")

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty(), "ClusterOrder should not be created when secret resolution fails")

		return updateReq
	}

	assertSecretResolutionFailed := func(updateReq *privatev1.ClustersUpdateRequest, messageSubstring string) {
		conditions := updateReq.GetObject().GetStatus().GetConditions()
		found := false
		for _, c := range conditions {
			if c.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING {
				Expect(c.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
				Expect(c.GetReason()).To(Equal("SecretResolutionFailed"))
				Expect(c.GetMessage()).To(ContainSubstring(messageSubstring))
				found = true
			}
		}
		Expect(found).To(BeTrue(), "SecretResolutionFailed condition should be set")
	}

	It("should set SecretResolutionFailed when the referenced secret is not found", func() {
		updateReq := runWithSecretError(status.Error(codes.NotFound, "not found"), nil)
		assertSecretResolutionFailed(updateReq, "not found")
	})

	It("should set SecretResolutionFailed when secret get is unauthorized", func() {
		updateReq := runWithSecretError(status.Error(codes.PermissionDenied, "forbidden"), nil)
		assertSecretResolutionFailed(updateReq, "not authorized")
	})

	It("should set SecretResolutionFailed when secret is missing .dockerconfigjson", func() {
		updateReq := runWithSecretError(nil, privatev1.SecretsGetResponse_builder{
			Object: privatev1.Secret_builder{
				Id:   secretID,
				Data: map[string][]byte{"other": []byte("value")},
			}.Build(),
		}.Build())
		assertSecretResolutionFailed(updateReq, dockerConfigJSONKey)
	})
})

// newTaskForDelete creates a task configured for testing delete() with hub-dependent paths.
func newTaskForDelete(clusterID, hubID string, hubCache controllers.HubCache) *task {
	cluster := privatev1.Cluster_builder{
		Id: clusterID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.ClusterStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:            logger,
		hubCache:          hubCache,
		networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true, externalAccessComplete: true},
	}

	return &task{
		r:       f,
		cluster: cluster,
	}
}

type fakeWorkloadNetworkingCleanup struct {
	complete               bool
	externalAccessComplete bool
	calls                  int
	externalAccessCalls    int
	workloadID             string
	err                    error
}

func (f *fakeWorkloadNetworkingCleanup) CleanupExternalAccess(_ context.Context, workloadID string) (bool, error) {
	f.externalAccessCalls++
	f.workloadID = workloadID
	return f.externalAccessComplete, f.err
}

func (f *fakeWorkloadNetworkingCleanup) Cleanup(_ context.Context, workloadID string) (bool, error) {
	f.calls++
	f.workloadID = workloadID
	return f.complete, f.err
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the cluster.
func hasFinalizer(cluster *privatev1.Cluster) bool {
	return slices.Contains(cluster.GetMetadata().GetFinalizers(), finalizers.Controller)
}

var _ = Describe("delete", func() {
	const (
		clusterID = "cluster-delete-id"
		hubID     = "test-hub"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("should remove the finalizer when the cluster was deleted before hub assignment", func() {
		// Without a persisted hub, there cannot be a ClusterOrder or hub secrets to delete.
		t := newTaskForDelete(clusterID, "", nil)
		Expect(hasFinalizer(t.cluster)).To(BeTrue())

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.cluster)).To(BeFalse())
	})

	It("should retain the Cluster until the ClusterOrder finalizers finish cleanup", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		order := &osacv1alpha1.ClusterOrder{
			Name:       "order-delete-id",
			Namespace:  "test-ns",
			Labels:     map[string]string{labels.ClusterOrderUuid: clusterID},
			Finalizers: []string{"osac.openshift.io/baremetalworker-finalizer"},
		}
		hubClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(order).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).AnyTimes().Return(&controllers.HubEntry{
			Namespace: "test-ns",
			Client:    hubClient,
		}, nil)
		t := newTaskForDelete(clusterID, hubID, hubCache)
		var observedNames []string
		t.r.recordOrderActivity = func(_ context.Context, id, name string) error {
			Expect(id).To(Equal(clusterID))
			observedNames = append(observedNames, name)
			return nil
		}
		t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{Id: "kubeconfig-id"})
		t.cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{Id: "password-id"})
		secretsClient := NewMockSecretsClient(ctrl)
		t.r.secretsClient = secretsClient
		var deleted []string
		secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).AnyTimes().
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				deleted = append(deleted, req.GetId())
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		Expect(t.delete(ctx)).To(Succeed())
		Expect(deleted).To(BeEmpty(), "feedback still needs both Secret references while the order exists")
		Expect(hasFinalizer(t.cluster)).To(BeTrue(), "the worker must still be able to verify its Cluster")
		remaining := &osacv1alpha1.ClusterOrder{}
		Expect(hubClient.Get(ctx, clnt.ObjectKeyFromObject(order), remaining)).To(Succeed())
		Expect(remaining.DeletionTimestamp).NotTo(BeNil())

		// Repeated reconciles while the order is terminating must also preserve the Secrets.
		Expect(t.delete(ctx)).To(Succeed())
		Expect(deleted).To(BeEmpty())
		Expect(observedNames).To(Equal([]string{order.Name, order.Name}))

		Expect(hubClient.Get(ctx, clnt.ObjectKeyFromObject(order), remaining)).To(Succeed())
		remaining.Finalizers = nil
		Expect(hubClient.Update(ctx, remaining)).To(Succeed())
		Expect(t.delete(ctx)).To(Succeed())
		Expect(deleted).To(Equal([]string{"kubeconfig-id", "password-id"}))
		Expect(observedNames).To(Equal([]string{order.Name, order.Name, ""}))
		Expect(hasFinalizer(t.cluster)).To(BeFalse())
	})

	It("should retain the finalizer and retry Secret cleanup after the order disappears", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).AnyTimes().Return(&controllers.HubEntry{
			Namespace: "test-ns", Client: hubClient,
		}, nil)
		t := newTaskForDelete(clusterID, hubID, hubCache)
		t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{Id: "kubeconfig-id"})
		t.cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{Id: "password-id"})
		secretsClient := NewMockSecretsClient(ctrl)
		t.r.secretsClient = secretsClient
		firstDelete := secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(req.GetId()).To(Equal("kubeconfig-id"))
				return nil, status.Error(codes.Unavailable, "temporary failure")
			})
		secondDelete := secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).After(firstDelete).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(req.GetId()).To(Equal("kubeconfig-id"))
				return nil, status.Error(codes.NotFound, "already deleted")
			})
		secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).After(secondDelete).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(req.GetId()).To(Equal("password-id"))
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		Expect(t.delete(ctx)).To(MatchError(ContainSubstring("failed to delete hub secret")))
		Expect(hasFinalizer(t.cluster)).To(BeTrue())
		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.cluster)).To(BeFalse())
	})

	It("should clean up Secrets when the ClusterOrder is already absent", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: "test-ns", Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
		}, nil)
		t := newTaskForDelete(clusterID, hubID, hubCache)
		t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{Id: "kubeconfig-id"})
		t.cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{Id: "password-id"})
		secretsClient := NewMockSecretsClient(ctrl)
		t.r.secretsClient = secretsClient
		var deleted []string
		secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Times(2).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(hasFinalizer(t.cluster)).To(BeTrue())
				deleted = append(deleted, req.GetId())
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		Expect(t.delete(ctx)).To(Succeed())
		Expect(deleted).To(Equal([]string{"kubeconfig-id", "password-id"}))
		Expect(hasFinalizer(t.cluster)).To(BeFalse())
	})

	It("should retain the finalizer while automatic networking resources are terminating", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		order := &osacv1alpha1.ClusterOrder{
			Name:       "order-delete-id",
			Namespace:  "test-ns",
			Labels:     map[string]string{labels.ClusterOrderUuid: clusterID},
			Finalizers: []string{"osac.openshift.io/external-access"},
		}
		hubClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(order).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: "test-ns", Client: hubClient,
		}, nil)
		t := newTaskForDelete(clusterID, hubID, hubCache)
		cleanup := &fakeWorkloadNetworkingCleanup{externalAccessComplete: false}
		t.r.networkingCleanup = cleanup
		var activeNames []string
		t.r.recordOrderActivity = func(_ context.Context, id, name string) error {
			Expect(id).To(Equal(clusterID))
			Expect(cleanup.externalAccessCalls).To(BeZero(), "sync before waiting on external access")
			activeNames = append(activeNames, name)
			return nil
		}

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(activeNames).To(Equal([]string{order.Name}))
		Expect(cleanup.externalAccessCalls).To(Equal(1))
		Expect(cleanup.calls).To(Equal(0), "the ClusterOrder must remain until external access is gone")
		Expect(cleanup.workloadID).To(Equal(clusterID))
		Expect(hasFinalizer(t.cluster)).To(BeTrue())
		remaining := &osacv1alpha1.ClusterOrder{}
		Expect(hubClient.Get(ctx, clnt.ObjectKeyFromObject(order), remaining)).To(Succeed())
		Expect(remaining.DeletionTimestamp).To(BeNil())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		// This test verifies the core behavior: when a hub is decommissioned/deleted,
		// the reconciler removes its finalizer to allow the cluster to be archived.
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(clusterID, hubID, hubCache)
		t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{Id: "kubeconfig-id"})
		t.cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{Id: "password-id"})
		secretsClient := NewMockSecretsClient(ctrl)
		t.r.secretsClient = secretsClient
		var deleted []string
		secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Times(2).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(hasFinalizer(t.cluster)).To(BeTrue())
				deleted = append(deleted, req.GetId())
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		Expect(t.delete(ctx)).To(Succeed())
		Expect(deleted).To(Equal([]string{"kubeconfig-id", "password-id"}))
		Expect(hasFinalizer(t.cluster)).To(BeFalse())
	})

	It("should retain the finalizer if Secret cleanup fails on a decommissioned hub", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(nil, controllers.ErrHubNotFound)
		t := newTaskForDelete(clusterID, hubID, hubCache)
		t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{Id: "kubeconfig-id"})
		secretsClient := NewMockSecretsClient(ctrl)
		t.r.secretsClient = secretsClient
		secretsClient.EXPECT().Delete(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.Unavailable, "temporary failure"))

		Expect(t.delete(ctx)).To(MatchError(ContainSubstring("failed to delete hub secret")))
		Expect(hasFinalizer(t.cluster)).To(BeTrue())
	})
})

var _ = Describe("deleteClusterSecrets", func() {
	const (
		clusterID   = "cluster-secret-cleanup-id"
		clusterName = "my-cluster"
		tenantName  = "test-tenant"
		hubID       = "test-hub"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	makeCluster := func() *privatev1.Cluster {
		return privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Name:       clusterName,
				Tenant:     tenantName,
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				Hub: hubID,
			}.Build(),
		}.Build()
	}

	It("should delete both kubeconfig and password secrets", func() {
		cluster := makeCluster()
		// Set status fields with secret references
		cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
			Id:   "secret-kubeconfig-id",
			Name: clusterName + "-kubeconfig",
		})
		cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{
			Id:   "secret-password-id",
			Name: clusterName + "-password",
		})

		secretsClient := NewMockSecretsClient(ctrl)

		// Expect Delete to be called for both secrets
		kubeconfigDeleteCall := secretsClient.EXPECT().
			Delete(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(req.GetId()).To(Equal("secret-kubeconfig-id"))
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		secretsClient.EXPECT().
			Delete(gomock.Any(), gomock.Any()).
			After(kubeconfigDeleteCall).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsDeleteRequest, _ ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
				Expect(req.GetId()).To(Equal("secret-password-id"))
				return &privatev1.SecretsDeleteResponse{}, nil
			})

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.deleteClusterSecrets(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should succeed when no secret references exist", func() {
		cluster := makeCluster()
		// No status fields set — refs are nil

		secretsClient := NewMockSecretsClient(ctrl)
		// No expectations — no Delete calls should happen

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.deleteClusterSecrets(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should treat NotFound on Delete as success", func() {
		cluster := makeCluster()
		cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
			Id:   "secret-kubeconfig-id",
			Name: clusterName + "-kubeconfig",
		})

		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Delete(gomock.Any(), gomock.Any()).
			Return(nil, status.Errorf(codes.NotFound, "secret not found"))

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.deleteClusterSecrets(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should propagate transient Delete errors", func() {
		cluster := makeCluster()
		cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
			Id:   "secret-kubeconfig-id",
			Name: clusterName + "-kubeconfig",
		})

		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Delete(gomock.Any(), gomock.Any()).
			Return(nil, status.Errorf(codes.Internal, "database error"))

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.deleteClusterSecrets(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to delete hub secret"))
	})
})

var _ = Describe("hub persistence", func() {
	const (
		clusterID    = "test-cluster-hub"
		tenantName   = "test-tenant"
		hubID        = "test-hub-123"
		hubNamespace = "hub-123-ns"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("should select hub and return without creating ClusterOrder", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{
					privatev1.Hub_builder{Id: hubID}.Build(),
				},
			}, nil)

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				Expect(req.GetObject().GetStatus().GetHub()).To(Equal(hubID))
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			hubsClient:     hubsClient,
			maskCalculator: nil,
		}

		err := f.run(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())

		Expect(cluster.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty(), "ClusterOrder should NOT be created on first reconcile")
	})

	It("should skip hub selection if already set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().ReserveOrderName(gomock.Any(), gomock.Any()).
			Return(privatev1.ClustersReserveOrderNameResponse_builder{Name: "order-bcdfg"}.Build(), nil)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			hubsClient:     hubsClient,
			maskCalculator: nil,
		}

		err := f.run(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].GetNamespace()).To(Equal(hubNamespace))
	})

	It("should create ClusterOrder on second reconcile after hub is persisted", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{
					privatev1.Hub_builder{Id: hubID}.Build(),
				},
			}, nil).
			AnyTimes()

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().ReserveOrderName(gomock.Any(), gomock.Any()).
			Return(privatev1.ClustersReserveOrderNameResponse_builder{Name: "order-bcdfg"}.Build(), nil)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.ClustersUpdateResponse{}, nil).
			AnyTimes()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			hubsClient:     hubsClient,
			maskCalculator: nil,
		}

		// First reconcile: hub empty → select hub, return without creating CR
		cluster1 := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   "",
			}.Build(),
		}.Build()

		err := f.run(ctx, cluster1)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ClusterOrderList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty(), "no CR on first reconcile")

		// Second reconcile: hub already set → creates CR
		cluster2 := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		err = f.run(ctx, cluster2)
		Expect(err).ToNot(HaveOccurred())

		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].GetNamespace()).To(Equal(hubNamespace))
	})

	It("should set ResourcesUnavailable condition when no hubs are available", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		_ = fakeClient

		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{},
			}, nil).
			AnyTimes()

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			hubsClient:     hubsClient,
			maskCalculator: nil,
		}

		err := f.run(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())

		conditions := cluster.GetStatus().GetConditions()
		found := false
		for _, c := range conditions {
			if c.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING {
				Expect(c.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
				Expect(c.GetReason()).To(Equal("ResourcesUnavailable"))
				found = true
			}
		}
		Expect(found).To(BeTrue(), "should have set ResourcesUnavailable condition")
	})

	It("should handle cluster with no status without panicking", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{privatev1.Hub_builder{Id: hubID}.Build()},
			}, nil).
			AnyTimes()

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			// No Status field — run() must initialize it without panicking
		}.Build()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			hubsClient:     hubsClient,
			maskCalculator: nil,
		}

		Expect(func() { f.run(ctx, cluster) }).ToNot(Panic())
	})
})

var _ = Describe("Kubernetes validation error handling", func() {
	It("should set state to FAILED when K8s Create returns Invalid error", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		const (
			clusterID    = "cluster-invalid-test"
			tenantName   = "test-tenant"
			hubID        = "hub-1"
			hubNamespace = "test-ns"
		)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ClusterOrder"},
						"order-test",
						field.ErrorList{field.Invalid(field.NewPath("spec", "templateID"), "", "invalid template")},
					)
				},
			}).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil)

		clustersClient := NewMockClustersClient(ctrl)
		clustersClient.EXPECT().ReserveOrderName(gomock.Any(), gomock.Any()).
			Return(privatev1.ClustersReserveOrderNameResponse_builder{Name: "order-bcdfg"}.Build(), nil)
		clustersClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ClustersUpdateRequest, opts ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
				return &privatev1.ClustersUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		cluster := privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:         logger,
			hubCache:       hubCache,
			clustersClient: clustersClient,
			maskCalculator: masks.NewCalculator().Build(),
		}

		err := f.run(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())

		Expect(cluster.GetStatus().GetState()).To(
			Equal(privatev1.ClusterState_CLUSTER_STATE_FAILED),
		)

		conditions := cluster.GetStatus().GetConditions()
		var progressingCondition *privatev1.ClusterCondition
		for _, c := range conditions {
			if c.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING {
				progressingCondition = c
				break
			}
		}
		Expect(progressingCondition).ToNot(BeNil())
		Expect(progressingCondition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(progressingCondition.GetReason()).To(Equal("ValidationFailed"))
		Expect(progressingCondition.GetMessage()).To(ContainSubstring("invalid template"))
	})
})

var _ = Describe("ensureClusterSecrets", func() {
	const (
		clusterID    = "test-cluster-id"
		clusterName  = "my-cluster"
		tenantName   = "my-tenant"
		projectName  = "my-project"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		hcNamespace  = "clusters-ns"
		hcName       = "my-hosted-cluster"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	makeHostedCluster := func(kubeconfigSecret, passwordSecret string) *unstructured.Unstructured {
		hc := &unstructured.Unstructured{}
		hc.SetGroupVersionKind(gvks.HostedCluster)
		hc.SetNamespace(hcNamespace)
		hc.SetName(hcName)
		if kubeconfigSecret != "" {
			Expect(unstructured.SetNestedField(hc.Object, kubeconfigSecret,
				"status", "kubeconfig", "name")).To(Succeed())
		}
		if passwordSecret != "" {
			Expect(unstructured.SetNestedField(hc.Object, passwordSecret,
				"status", "kubeadminPassword", "name")).To(Succeed())
		}
		return hc
	}

	makeCluster := func(state privatev1.ClusterState) *privatev1.Cluster {
		return privatev1.Cluster_builder{
			Id: clusterID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
				Project:    projectName,
				Name:       clusterName,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template: &privatev1.ClusterTemplateReference{Name: "test-template"},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: state,
				Hub:   hubID,
			}.Build(),
		}.Build()
	}

	makeSecret := func(id, name string) *privatev1.Secret {
		return privatev1.Secret_builder{
			Id: id,
			Metadata: privatev1.Metadata_builder{
				Name:   name,
				Tenant: tenantName,
			}.Build(),
			Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
		}.Build()
	}

	makeOrder := func(withRef bool) *osacv1alpha1.ClusterOrder {
		order := &osacv1alpha1.ClusterOrder{
			Name:      "order-abc",
			Namespace: hubNamespace,
			Labels: map[string]string{
				labels.ClusterOrderUuid: clusterID,
			},
			Annotations: map[string]string{
				annotations.Tenant: tenantName,
			},
			Spec: osacv1alpha1.ClusterOrderSpec{
				TemplateID: "test-template",
			},
		}
		if withRef {
			order.Status.ClusterReference = &osacv1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
		}
		return order
	}

	It("should create kubeconfig and password secrets when cluster is READY", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("my-kubeconfig-secret", "my-password-secret")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		kubeconfigCall := secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsCreateRequest,
				_ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
				secret := req.GetObject()
				Expect(secret.GetMetadata().GetName()).To(Equal(clusterName + "-kubeconfig"))
				Expect(secret.GetMetadata().GetTenant()).To(Equal(tenantName))
				Expect(secret.GetMetadata().GetProject()).To(Equal(projectName))
				Expect(secret.GetMetadata().GetLabels()).To(
					HaveKeyWithValue(labels.SecretType, "cluster-kubeconfig"))
				Expect(secret.GetBackend()).To(Equal(privatev1.SecretBackend_SECRET_BACKEND_HUB))
				Expect(secret.GetType()).To(Equal(privatev1.SecretType_SECRET_TYPE_KUBECONFIG))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("hub_id", hubID))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("namespace", hcNamespace))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("secret_name", "my-kubeconfig-secret"))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("key", "kubeconfig"))
				return &privatev1.SecretsCreateResponse{
					Object: makeSecret("kubeconfig-id", clusterName+"-kubeconfig"),
				}, nil
			})

		secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			After(kubeconfigCall).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsCreateRequest,
				_ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
				secret := req.GetObject()
				Expect(secret.GetMetadata().GetName()).To(Equal(clusterName + "-password"))
				Expect(secret.GetMetadata().GetLabels()).To(
					HaveKeyWithValue(labels.SecretType, "cluster-password"))
				Expect(secret.GetType()).To(Equal(privatev1.SecretType_SECRET_TYPE_OPAQUE))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("secret_name", "my-password-secret"))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("key", "password"))
				return &privatev1.SecretsCreateResponse{
					Object: makeSecret("password-id", clusterName+"-password"),
				}, nil
			})

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		// Verify status fields were set
		Expect(cluster.GetStatus().GetKubeconfigSecret()).ToNot(BeNil())
		Expect(cluster.GetStatus().GetKubeconfigSecret().GetId()).To(Equal("kubeconfig-id"))
		Expect(cluster.GetStatus().GetPasswordSecret()).ToNot(BeNil())
		Expect(cluster.GetStatus().GetPasswordSecret().GetId()).To(Equal("password-id"))
	})

	It("should skip secret creation when cluster is PROGRESSING", func() {
		existingOrder := makeOrder(true)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		secretsClient := NewMockSecretsClient(ctrl)

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		t := &task{
			r: &function{
				logger:        logger,
				hubCache:      hubCache,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should handle AlreadyExists gracefully", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("my-kubeconfig-secret", "my-password-secret")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingOrder).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		// First Create returns AlreadyExists, then List returns the existing secret
		kubeconfigCreateCall := secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Errorf(codes.AlreadyExists, "secret already exists"))

		secretsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			After(kubeconfigCreateCall).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
				Expect(req.GetFilter()).To(ContainSubstring("my-cluster-kubeconfig"))
				return &privatev1.SecretsListResponse{
					Items: []*privatev1.Secret{
						makeSecret("existing-kubeconfig-id", clusterName+"-kubeconfig"),
					},
				}, nil
			})

		// Second Create returns AlreadyExists, then List returns the existing secret
		passwordCreateCall := secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, status.Errorf(codes.AlreadyExists, "secret already exists"))

		secretsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			After(passwordCreateCall).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
				Expect(req.GetFilter()).To(ContainSubstring("my-cluster-password"))
				return &privatev1.SecretsListResponse{
					Items: []*privatev1.Secret{
						makeSecret("existing-password-id", clusterName+"-password"),
					},
				}, nil
			})

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		// Verify status fields were set
		Expect(cluster.GetStatus().GetKubeconfigSecret().GetId()).To(Equal("existing-kubeconfig-id"))
		Expect(cluster.GetStatus().GetPasswordSecret().GetId()).To(Equal("existing-password-id"))
	})

	It("should skip when ClusterReference is nil", func() {
		existingOrder := makeOrder(false)

		secretsClient := NewMockSecretsClient(ctrl)

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster: cluster,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should skip when HostedCluster is not found", func() {
		existingOrder := makeOrder(true)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		secretsClient := NewMockSecretsClient(ctrl)

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should skip when HostedCluster kubeconfig and password are not populated", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("", "")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.GetStatus().GetKubeconfigSecret()).To(BeNil())
		Expect(cluster.GetStatus().GetPasswordSecret()).To(BeNil())
	})

	It("should create only kubeconfig when password status is missing", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("my-kubeconfig-secret", "")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsCreateRequest,
				_ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
				secret := req.GetObject()
				Expect(secret.GetMetadata().GetName()).To(Equal(clusterName + "-kubeconfig"))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("secret_name", "my-kubeconfig-secret"))
				return &privatev1.SecretsCreateResponse{
					Object: makeSecret("kubeconfig-id", clusterName+"-kubeconfig"),
				}, nil
			})

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.GetStatus().GetKubeconfigSecret()).ToNot(BeNil())
		Expect(cluster.GetStatus().GetKubeconfigSecret().GetId()).To(Equal("kubeconfig-id"))
		Expect(cluster.GetStatus().GetPasswordSecret()).To(BeNil())
	})

	It("should create only password when kubeconfig status is missing", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("", "my-password-secret")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsCreateRequest,
				_ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
				secret := req.GetObject()
				Expect(secret.GetMetadata().GetName()).To(Equal(clusterName + "-password"))
				Expect(secret.GetCoordinates()).To(HaveKeyWithValue("secret_name", "my-password-secret"))
				return &privatev1.SecretsCreateResponse{
					Object: makeSecret("password-id", clusterName+"-password"),
				}, nil
			})

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.GetStatus().GetKubeconfigSecret()).To(BeNil())
		Expect(cluster.GetStatus().GetPasswordSecret()).ToNot(BeNil())
		Expect(cluster.GetStatus().GetPasswordSecret().GetId()).To(Equal("password-id"))
	})

	It("should skip creation when status references are already populated", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("my-kubeconfig-secret", "my-password-secret")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)
		// No Create calls expected

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
			Id:   "existing-kubeconfig-id",
			Name: clusterName + "-kubeconfig",
		})
		cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{
			Id:   "existing-password-id",
			Name: clusterName + "-password",
		})

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.GetStatus().GetKubeconfigSecret().GetId()).To(Equal("existing-kubeconfig-id"))
		Expect(cluster.GetStatus().GetPasswordSecret().GetId()).To(Equal("existing-password-id"))
	})

	It("should skip kubeconfig but create password when only kubeconfig is already populated", func() {
		existingOrder := makeOrder(true)
		hc := makeHostedCluster("my-kubeconfig-secret", "my-password-secret")

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()
		Expect(fakeClient.Create(ctx, hc)).To(Succeed())

		secretsClient := NewMockSecretsClient(ctrl)

		// Only password Create expected
		secretsClient.EXPECT().
			Create(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecretsCreateRequest,
				_ ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
				secret := req.GetObject()
				Expect(secret.GetMetadata().GetName()).To(Equal(clusterName + "-password"))
				return &privatev1.SecretsCreateResponse{
					Object: makeSecret("password-id", clusterName+"-password"),
				}, nil
			})

		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_READY)
		cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
			Id:   "existing-kubeconfig-id",
			Name: clusterName + "-kubeconfig",
		})

		t := &task{
			r: &function{
				logger:        logger,
				secretsClient: secretsClient,
			},
			cluster:      cluster,
			hubId:        hubID,
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureClusterSecrets(ctx, existingOrder)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.GetStatus().GetKubeconfigSecret().GetId()).To(Equal("existing-kubeconfig-id"))
		Expect(cluster.GetStatus().GetPasswordSecret().GetId()).To(Equal("password-id"))
	})

	It("preserves distinct NodeSet keys sharing the same instance type", func() {
		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		cluster.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
			"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "bm.large"}.Build()}.Build()}.Build(),
			"batch":   privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "bm.large"}.Build()}.Build()}.Build(),
		})
		t := &task{r: &function{logger: logger}, cluster: cluster}
		requests := t.prepareNodeRequests()
		Expect(requests).To(HaveLen(2))
		Expect(requests[0].NodeSet).To(Equal("batch"))
		Expect(requests[0].NumberOfNodes).To(Equal(3))
		Expect(requests[1].NodeSet).To(Equal("compute"))
		Expect(requests[1].NumberOfNodes).To(Equal(2))
		Expect(requests[0].BareMetal.InstanceType).To(Equal("bm.large"))
		Expect(requests[1].BareMetal.InstanceType).To(Equal("bm.large"))
	})

	It("should set only bareMetal.instanceType from BareMetalInstanceType", func() {
		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		cluster.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
			"workers": privatev1.ClusterNodeSet_builder{
				Size: proto.Int32(2),
				BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
					Name: "ci-worker-bm",
				}.Build()}.Build(),
			}.Build(),
		})

		t := &task{
			r: &function{
				logger: logger,
			},
			cluster: cluster,
		}

		nrs := t.prepareNodeRequests()
		Expect(nrs).To(HaveLen(1))
		Expect(nrs[0].NumberOfNodes).To(Equal(2))
		Expect(nrs[0].BareMetal).ToNot(BeNil())
		Expect(nrs[0].BareMetal.InstanceType).To(Equal("ci-worker-bm"))
	})

	It("should pass FabricInterface from nodeSet to NodeRequest", func() {
		cluster := makeCluster(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		cluster.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
			"workers": privatev1.ClusterNodeSet_builder{
				Size: proto.Int32(3),
				BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
					Name: "gpu.gb200",
				}.Build(), FabricInterface: "data-0"}.Build(),
			}.Build(),
		})

		t := &task{
			r: &function{
				logger: logger,
			},
			cluster: cluster,
		}

		nrs := t.prepareNodeRequests()
		Expect(nrs).To(HaveLen(1))
		Expect(nrs[0].BareMetal.FabricInterface).To(Equal("data-0"))
		Expect(nrs[0].BareMetal.InstanceType).To(Equal("gpu.gb200"))
		Expect(nrs[0].NumberOfNodes).To(Equal(3))
	})
})
