/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type mockClustersClient struct {
	getResponse    *privatev1.ClustersGetResponse
	getError       error
	getCount       int
	updateResponse *privatev1.ClustersUpdateResponse
	updateError    error
	updateCalled   bool
	updateCount    int
	lastUpdate     *privatev1.Cluster
	lastUpdateMask *fieldmaskpb.FieldMask
	signalCalled   bool
	signalCount    int
	signalID       string
	signalError    error
}

func (m *mockClustersClient) List(_ context.Context, _ *privatev1.ClustersListRequest, _ ...grpc.CallOption) (*privatev1.ClustersListResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) Get(_ context.Context, _ *privatev1.ClustersGetRequest, _ ...grpc.CallOption) (*privatev1.ClustersGetResponse, error) {
	m.getCount++
	if m.getError != nil {
		return nil, m.getError
	}
	return m.getResponse, nil
}

func (m *mockClustersClient) Create(_ context.Context, _ *privatev1.ClustersCreateRequest, _ ...grpc.CallOption) (*privatev1.ClustersCreateResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) ReserveOrderName(_ context.Context, _ *privatev1.ClustersReserveOrderNameRequest, _ ...grpc.CallOption) (*privatev1.ClustersReserveOrderNameResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) SyncOrderNameActivity(_ context.Context, _ *privatev1.ClustersSyncOrderNameActivityRequest, _ ...grpc.CallOption) (*privatev1.ClustersSyncOrderNameActivityResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) OrderNameInventory(_ context.Context, _ *privatev1.ClustersOrderNameInventoryRequest, _ ...grpc.CallOption) (*privatev1.ClustersOrderNameInventoryResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) Delete(_ context.Context, _ *privatev1.ClustersDeleteRequest, _ ...grpc.CallOption) (*privatev1.ClustersDeleteResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *mockClustersClient) Update(_ context.Context, in *privatev1.ClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.ClustersUpdateResponse, error) {
	m.updateCalled = true
	m.updateCount++
	m.lastUpdate = in.GetObject()
	m.lastUpdateMask = in.GetUpdateMask()
	if m.updateError != nil {
		return nil, m.updateError
	}
	return m.updateResponse, nil
}

func (m *mockClustersClient) Signal(_ context.Context, in *privatev1.ClustersSignalRequest, _ ...grpc.CallOption) (*privatev1.ClustersSignalResponse, error) {
	m.signalCalled = true
	m.signalCount++
	m.signalID = in.GetId()
	if m.signalError != nil {
		return nil, m.signalError
	}
	return &privatev1.ClustersSignalResponse{}, nil
}

var _ = Describe("ClusterOrder FeedbackReconciler", func() {
	const (
		resourceName   = "test-cluster-order"
		clusterOrderNS = "osac-orders-test"
		clusterID      = "test-cluster-id"
	)

	var (
		testCtx            context.Context
		typeNamespacedName types.NamespacedName
		mockClient         *mockClustersClient
		reconciler         *FeedbackReconciler
	)

	newClusterGetResponse := func() *privatev1.ClustersGetResponse {
		return &privatev1.ClustersGetResponse{
			Object: &privatev1.Cluster{
				Id:     clusterID,
				Spec:   &privatev1.ClusterSpec{},
				Status: &privatev1.ClusterStatus{},
			},
		}
	}

	BeforeEach(func() {
		testCtx = context.Background()
		typeNamespacedName = types.NamespacedName{
			Name:      resourceName,
			Namespace: clusterOrderNS,
		}
		mockClient = &mockClustersClient{}
		reconciler = &FeedbackReconciler{
			bridge:                newClusterOrderFeedbackBridge(k8sClient, mockClient, FeedbackReconcilerConfig{}),
			clusterOrderNamespace: clusterOrderNS,
		}

		namespace := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: clusterOrderNS,
			},
		}
		err := k8sClient.Get(testCtx, types.NamespacedName{Name: clusterOrderNS}, namespace)
		if err != nil && apierrors.IsNotFound(err) {
			Expect(k8sClient.Create(testCtx, namespace)).To(Succeed())
		}
	})

	DescribeTable("syncs the console URL according to ingress ownership",
		func(markerAware bool, phase osacv1alpha1.ClusterOrderPhaseType, consoleURL, expected string) {
			order := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase: phase, ConsoleURL: consoleURL,
			}}
			if markerAware {
				order.Status.IngressDNS = &osacv1alpha1.ClusterEndpointDNSStatus{Phase: dnsPublished}
			}
			remote := newClusterGetResponse().GetObject()
			remote.GetStatus().SetConsoleUrl("https://old-console.example.test")
			hc := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{Name: "guest"}}
			hc.Spec.DNS.BaseDomain = "example.test"

			syncClusterOrderURLs(order, remote, hc)

			Expect(remote.GetStatus().GetConsoleUrl()).To(Equal(expected))
		},
		Entry("clears a withdrawn marker URL while Ready", true, osacv1alpha1.ClusterOrderPhaseReady, "", ""),
		Entry("clears a withdrawn marker URL after leaving Ready", true, osacv1alpha1.ClusterOrderPhaseProgressing, "", ""),
		Entry("copies an explicit marker URL", true, osacv1alpha1.ClusterOrderPhaseReady,
			"https://published-console.example.test", "https://published-console.example.test"),
		Entry("derives a legacy URL while Ready", false, osacv1alpha1.ClusterOrderPhaseReady,
			"", "https://console-openshift-console.apps.guest.example.test"),
		Entry("retains the legacy URL after leaving Ready", false, osacv1alpha1.ClusterOrderPhaseProgressing,
			"", "https://old-console.example.test"),
	)

	Context("state transition time feedback", func() {
		remoteWithState := func(state privatev1.ClusterState, transitionTime *timestamppb.Timestamp) *privatev1.Cluster {
			return &privatev1.Cluster{
				Id:     clusterID,
				Spec:   &privatev1.ClusterSpec{},
				Status: &privatev1.ClusterStatus{State: state, StateTransitionTime: transitionTime},
			}
		}

		It("copies the CR's phase transition time when the phase changes the state", func() {
			oldStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase:               osacv1alpha1.ClusterOrderPhaseReady,
				PhaseTransitionTime: &phaseStamp,
			}}

			syncClusterOrderPhase(testCtx, clusterOrder, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
			// The copied time is the CR's recorded transition, not the feedback moment:
			// feedback can run long after the phase moved.
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(phaseStamp.Time))
		})

		It("bumps the stored time by one microsecond when the CR stamp equals it", func() {
			// Two phase changes within one second carry the same whole-second CR stamp; the
			// source contract rejects a changed value with a time equal to the stored one,
			// so the write must land past the stored time instead.
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC().Truncate(time.Second))
			stored := timestamppb.New(phaseStamp.Time)
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, stored)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase:               osacv1alpha1.ClusterOrderPhaseReady,
				PhaseTransitionTime: &phaseStamp,
			}}

			syncClusterOrderPhase(testCtx, clusterOrder, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(
				Equal(phaseStamp.Time.Add(time.Microsecond)))
		})

		It("falls back to the observation time when the phase changes and the CR carries no time", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase: osacv1alpha1.ClusterOrderPhaseReady,
			}}

			syncClusterOrderPhase(testCtx, clusterOrder, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", oldStamp.AsTime()))
		})

		It("keeps the existing transition time when the state is unchanged", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_READY, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase: osacv1alpha1.ClusterOrderPhaseReady,
			}}

			syncClusterOrderPhase(testCtx, clusterOrder, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("leaves the state and time untouched for an unknown phase", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase: "unexpected",
			}}

			syncClusterOrderPhase(testCtx, clusterOrder, remote)

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(oldStamp.AsTime()))
		})

		It("copies the CR's phase transition time when the delete path forces DELETING", func() {
			oldStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			phaseStamp := metav1.NewTime(time.Now().Add(-time.Hour).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase:               osacv1alpha1.ClusterOrderPhaseDeleting,
				PhaseTransitionTime: &phaseStamp,
			}}

			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			// The copied time is the CR's recorded transition, not the feedback moment.
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(phaseStamp.Time))
		})

		It("stamps a later transition time when the delete path forces DELETING", func() {
			oldStamp := timestamppb.New(time.Now().Add(-time.Hour))
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, oldStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase: osacv1alpha1.ClusterOrderPhaseDeleting,
			}}

			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", oldStamp.AsTime()))
		})

		It("dates DELETING at the deletionTimestamp when the CR phase has not moved yet", func() {
			// The delete path can sync before the ClusterOrder CR records Phase=Deleting.
			// The CR's PhaseTransitionTime then still belongs to the previous phase, and
			// copying it (or a one-microsecond bump of it) would date DELETING at the old
			// phase's moment, billing the entire READY span as DELETING.
			readyStamp := metav1.NewTime(time.Now().Add(-2 * time.Hour).UTC())
			deletedAt := metav1.NewTime(time.Now().Add(-5 * time.Minute).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_READY, timestamppb.New(readyStamp.Time))
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletedAt,
				},
				Status: osacv1alpha1.ClusterOrderStatus{
					Phase:               osacv1alpha1.ClusterOrderPhaseReady,
					PhaseTransitionTime: &readyStamp,
				},
			}

			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(deletedAt.Time))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", readyStamp.Time))
		})

		It("dates DELETING at the observation time when the CR phase has not moved and carries no deletionTimestamp", func() {
			readyStamp := metav1.NewTime(time.Now().Add(-2 * time.Hour).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_READY, timestamppb.New(readyStamp.Time))
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Phase:               osacv1alpha1.ClusterOrderPhaseReady,
				PhaseTransitionTime: &readyStamp,
			}}

			observed := time.Now()
			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">=", observed))
		})

		It("dates DELETING at the deletionTimestamp when deleting from a PROGRESSING phase", func() {
			// The delete path stamps only DELETING, never an intermediate state derived
			// from the phase the CR still carries.
			progressingStamp := metav1.NewTime(time.Now().Add(-30 * time.Minute).UTC())
			deletedAt := metav1.NewTime(time.Now().Add(-5 * time.Minute).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_READY, timestamppb.New(progressingStamp.Time))
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletedAt,
				},
				Status: osacv1alpha1.ClusterOrderStatus{
					Phase:               osacv1alpha1.ClusterOrderPhaseProgressing,
					PhaseTransitionTime: &progressingStamp,
				},
			}

			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(deletedAt.Time))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally(">", progressingStamp.Time))
		})

		It("bumps the stored time by one microsecond when the deletionTimestamp is not later than it", func() {
			readyStamp := timestamppb.New(time.Now().Add(-2 * time.Hour))
			deletedAt := metav1.NewTime(readyStamp.AsTime().Add(-time.Minute).UTC())
			remote := remoteWithState(privatev1.ClusterState_CLUSTER_STATE_READY, readyStamp)
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletedAt,
				},
				Status: osacv1alpha1.ClusterOrderStatus{
					Phase: osacv1alpha1.ClusterOrderPhaseReady,
				},
			}

			Expect(syncClusterOrderDelete(testCtx, clusterOrder, remote)).To(Succeed())

			Expect(remote.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(remote.GetStatus().GetStateTransitionTime().AsTime()).To(
				Equal(readyStamp.AsTime().Add(time.Microsecond)))
		})
	})

	Context("When reconciling a resource that doesn't exist", func() {
		It("should return without error and not signal", func() {
			request := reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      "non-existent",
					Namespace: clusterOrderNS,
				},
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	Context("When reconciling a resource without the cluster ID label", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				_ = k8sClient.Update(testCtx, clusterOrder)
				_ = k8sClient.Delete(testCtx, clusterOrder)
			}
		})

		It("should skip reconciliation", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
		})

		It("should remove feedback finalizer from CR without cluster ID label being deleted", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Finalizers = []string{osacClusterOrderFeedbackFinalizer}
			Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())

			updated := &osacv1alpha1.ClusterOrder{}
			err = k8sClient.Get(testCtx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	Context("When reconciling a resource that is being deleted", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseDeleting
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should sync Deleting state to fulfillment service", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate).NotTo(BeNil())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
		})

		It("should signal and remove finalizer when it's the last one", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeTrue())
			Expect(mockClient.signalID).To(Equal(clusterID))

			updated := &osacv1alpha1.ClusterOrder{}
			err = k8sClient.Get(testCtx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

		It("should still remove finalizer when Signal fails", func() {
			mockClient.signalError = errors.New("already archived")

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeTrue())

			updated := &osacv1alpha1.ClusterOrder{}
			err = k8sClient.Get(testCtx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("When reconciling a resource deleted while still in Progressing phase", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should force DELETING state even from Progressing phase and remove finalizer", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(mockClient.signalCalled).To(BeTrue())
			Expect(mockClient.signalID).To(Equal(clusterID))

			updated := &osacv1alpha1.ClusterOrder{}
			err = k8sClient.Get(testCtx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("When reconciling a resource deleted while still in Ready phase", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			// The remote still reports READY true: feedback handles the deletion
			// before the resource controller records Phase=Deleting.
			mockClient.getResponse = &privatev1.ClustersGetResponse{
				Object: &privatev1.Cluster{
					Id:   clusterID,
					Spec: &privatev1.ClusterSpec{},
					Status: &privatev1.ClusterStatus{
						State: privatev1.ClusterState_CLUSTER_STATE_READY,
						Conditions: []*privatev1.ClusterCondition{
							{
								Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
								Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
							},
						},
					},
				},
			}
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should clear the READY condition while forcing DELETING", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_DELETING))
			// The reported condition must agree with the reported state: the READY
			// condition cannot stay true while the state is DELETING.
			ready := findExistingClusterCondition(mockClient.lastUpdate,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY)
			Expect(ready).ToNot(BeNil())
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		})
	})

	Context("When reconciling a resource being deleted with multiple finalizers", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacFinalizer, osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseDeleting
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should sync state but NOT signal when other finalizers remain", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeFalse())

			updated := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, updated)).To(Succeed())
			Expect(updated.Finalizers).To(ContainElement(osacClusterOrderFeedbackFinalizer))
		})
	})

	Context("When reconciling a resource being deleted without feedback finalizer", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseDeleting
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should NOT signal when feedback finalizer is absent", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.signalCalled).To(BeFalse())
		})
	})

	Context("When reconciling a resource being deleted and fulfillment-service returns NotFound", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseDeleting
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())

			mockClient.getError = grpcstatus.Errorf(codes.NotFound, "object with identifier '%s' not found", clusterID)
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			}
		})

		It("should remove feedback finalizer and return without error", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeFalse())
			Expect(mockClient.signalCalled).To(BeFalse())

			updated := &osacv1alpha1.ClusterOrder{}
			err = k8sClient.Get(testCtx, typeNamespacedName, updated)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("When fulfillment-service returns NotFound for a resource that is NOT being deleted", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			mockClient.getError = grpcstatus.Errorf(codes.NotFound, "object with identifier '%s' not found", clusterID)
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				_ = k8sClient.Update(testCtx, clusterOrder)
				_ = k8sClient.Delete(testCtx, clusterOrder)
			}
		})

		It("should propagate the NotFound error", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(codes.NotFound))
		})
	})

	Context("When reconciling a valid resource", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				_ = k8sClient.Update(testCtx, clusterOrder)
				_ = k8sClient.Delete(testCtx, clusterOrder)
			}
		})

		It("should add feedback finalizer on first reconcile", func() {
			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			updated := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, updated)).To(Succeed())
			Expect(updated.Finalizers).To(ContainElement(osacClusterOrderFeedbackFinalizer))
		})

		It("requeues while an active upgrade attempt exists", func() {
			active := privatev1.ClusterUpgradeAttemptState_builder{
				ControlPlane: privatev1.ClusterUpgradeControlPlaneState_builder{
					State: privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
				}.Build(),
			}.Build()
			remote := mockClient.getResponse.GetObject()
			remote.GetStatus().SetUpgradeAttemptId("cp-id")
			remote.GetStatus().SetActiveUpgradeAttempt(active)

			result, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Minute))
			Expect(mockClient.getCount).To(Equal(1))
			remote.GetStatus().ClearActiveUpgradeAttempt()
			result, err = reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(mockClient.getCount).To(Equal(2))
		})

		It("sends active attempt feedback without updating server-owned history", func() {
			current := privatev1.ClusterUpgradeHistoryEntry_builder{
				AttemptId: "current-id", SourceVersion: "4.17.0", TargetVersion: "4.18.0",
				AcceptedTime: timestamppb.Now(), State: privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
			}.Build()
			active := privatev1.ClusterUpgradeAttemptState_builder{
				ControlPlane: privatev1.ClusterUpgradeControlPlaneState_builder{
					State: privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
				}.Build(),
			}.Build()
			remote := mockClient.getResponse.GetObject()
			remote.GetStatus().SetUpgradeAttemptId("current-id")
			remote.GetStatus().SetUpgradeHistory([]*privatev1.ClusterUpgradeHistoryEntry{current})
			remote.GetStatus().SetActiveUpgradeAttempt(active)
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			_, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(mockClient.lastUpdate.GetStatus().GetUpgradeAttemptId()).To(Equal("current-id"))
			Expect(mockClient.lastUpdate.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElements(
				"status.active_upgrade_attempt", "status.upgrade_attempt_id"))
			Expect(mockClient.lastUpdateMask.GetPaths()).NotTo(ContainElement("status.upgrade_history"))
		})

		It("should sync Progressing phase", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
		})

		It("should sync Failed phase", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseFailed
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_FAILED))
		})

		It("should sync VIP endpoints to Cluster proto when set in status", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.ApiEndpoint = "10.0.0.1"
			clusterOrder.Status.IngressEndpoint = "10.0.0.2"
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetApiEndpoint()).To(Equal("10.0.0.1"))
			Expect(mockClient.lastUpdate.GetStatus().GetIngressEndpoint()).To(Equal("10.0.0.2"))
		})

		It("should not sync VIP endpoints when status fields are empty", func() {
			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.lastUpdate.GetStatus().GetApiEndpoint()).To(BeEmpty())
			Expect(mockClient.lastUpdate.GetStatus().GetIngressEndpoint()).To(BeEmpty())
		})

		It("should include retry details when all failed workers have pending retries", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			co.Status.DesiredWorkers = ptr.To(int32(5))
			co.Status.Workers = []osacv1alpha1.WorkerStatus{
				{NodeSet: "compute", Name: "bm-w-0", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-1", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-2", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-3", Kind: "BareMetalInstance", Phase: "Failed", AttemptCount: 2, CreationTimestamp: metav1.Now(), LastFailureReason: "AgentRegistrationTimeout", LastFailureMessage: "Agent did not register within 30m"},
				{NodeSet: "compute", Name: "bm-w-4", Kind: "BareMetalInstance", Phase: "Failed", AttemptCount: 1, CreationTimestamp: metav1.Now(), LastFailureReason: "BMICreationFailed", LastFailureMessage: "gRPC error: unavailable"},
			}
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionWorkersFailed, Status: metav1.ConditionTrue,
				Reason: "WorkersRetrying", Message: "internal details here",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			cond := findProtoCondition(mockClient.lastUpdate, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_FAILED)
			Expect(cond).NotTo(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(cond.GetMessage()).To(Equal(
				"2 of 5 worker nodes failed to provision; retry 1: attempt 2, next retry pending; retry 2: attempt 1, next retry pending"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("bm-w-3"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("bm-w-4"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("AgentRegistrationTimeout"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("gRPC"))
		})

		type retryDetailsCase struct {
			desiredWorkers    int32
			workers           []osacv1alpha1.WorkerStatus
			expectedAggregate string
			expectedMessage   string
			forbiddenStrings  []string
		}

		retryAt := func(value time.Time) *metav1.Time {
			retryTime := metav1.NewTime(value)
			return &retryTime
		}
		failedWorker := func(name, resourceID string, attemptCount int32, retryTime *metav1.Time, failureMessage string) osacv1alpha1.WorkerStatus {
			return osacv1alpha1.WorkerStatus{
				NodeSet:            "compute",
				Name:               name,
				Kind:               "BareMetalInstance",
				Instance:           osacv1alpha1.WorkerInstanceReference{Name: name, ID: resourceID},
				Phase:              "Failed",
				AttemptCount:       attemptCount,
				CreationTimestamp:  metav1.Now(),
				LastFailureMessage: failureMessage,
				NextRetryTime:      retryTime,
			}
		}

		DescribeTable("should include tenant-safe retry details in WORKER_PROVISIONING_FAILED message", func(testCase retryDetailsCase) {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			co.Status.DesiredWorkers = ptr.To(testCase.desiredWorkers)
			co.Status.Workers = testCase.workers
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionWorkersFailed, Status: metav1.ConditionTrue,
				Reason: "WorkersRetrying", Message: "internal",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			cond := findProtoCondition(mockClient.lastUpdate, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_FAILED)
			Expect(cond).NotTo(BeNil())
			Expect(cond.GetMessage()).To(ContainSubstring(testCase.expectedAggregate))
			Expect(cond.GetMessage()).To(Equal(testCase.expectedMessage))
			for _, forbidden := range testCase.forbiddenStrings {
				Expect(cond.GetMessage()).NotTo(ContainSubstring(forbidden))
			}
		},
			Entry("two timed retries", retryDetailsCase{
				desiredWorkers: 3,
				workers: []osacv1alpha1.WorkerStatus{
					{NodeSet: "compute", Name: "ready-worker", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
					failedWorker("order-worker-0", "aa:bb:cc:dd:ee:ff", 3, retryAt(time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)), "backend error text"),
					failedWorker("order-worker-1", "11:22:33:44:55:66", 2, retryAt(time.Date(2026, 9, 18, 12, 5, 0, 0, time.UTC)), "backend error text"),
				},
				expectedAggregate: "2 of 3",
				expectedMessage:   "2 of 3 worker nodes failed to provision; retry 1: attempt 3, next retry 2026-09-18T12:00:00Z; retry 2: attempt 2, next retry 2026-09-18T12:05:00Z",
				forbiddenStrings: []string{
					"order-worker-0", "order-worker-1", "aa:bb:cc:dd:ee:ff", "11:22:33:44:55:66", "backend error text",
				},
			}),
			Entry("timed and pending retries", retryDetailsCase{
				desiredWorkers: 5,
				workers: []osacv1alpha1.WorkerStatus{
					{NodeSet: "compute", Name: "ready-worker-0", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
					{NodeSet: "compute", Name: "ready-worker-1", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
					failedWorker("infra-order-worker-a", "de:ad:be:ef:00:01", 4, retryAt(time.Date(2026, 9, 18, 13, 10, 0, 0, time.UTC)), "vendor backend unavailable"),
					failedWorker("infra-order-worker-b", "de:ad:be:ef:00:02", 1, nil, "provider said no"),
					failedWorker("infra-order-worker-c", "de:ad:be:ef:00:03", 6, retryAt(time.Date(2026, 9, 18, 13, 20, 0, 0, time.UTC)), "backend error text"),
				},
				expectedAggregate: "3 of 5",
				expectedMessage:   "3 of 5 worker nodes failed to provision; retry 1: attempt 4, next retry 2026-09-18T13:10:00Z; retry 2: attempt 1, next retry pending; retry 3: attempt 6, next retry 2026-09-18T13:20:00Z",
				forbiddenStrings: []string{
					"infra-order-worker-a", "infra-order-worker-b", "infra-order-worker-c",
					"de:ad:be:ef:00:01", "de:ad:be:ef:00:02", "de:ad:be:ef:00:03",
					"vendor backend unavailable", "provider said no", "backend error text",
				},
			}),
		)

		It("should translate InfraEnvReady=False to WORKER_PROVISIONING_BLOCKED", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionInfraEnvReady, Status: metav1.ConditionFalse,
				Reason: "IgnitionPending", Message: "internal infra detail",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			cond := findProtoCondition(mockClient.lastUpdate, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			Expect(cond).NotTo(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(cond.GetMessage()).To(ContainSubstring("blocked"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("IgnitionPending"))
		})

		It("should translate RHCOSImageNotFound=True to WORKER_PROVISIONING_BLOCKED", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionRHCOSImageNotFound, Status: metav1.ConditionTrue,
				Reason: "NotFound", Message: "DiskImage xyz not found",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			cond := findProtoCondition(mockClient.lastUpdate, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			Expect(cond).NotTo(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(cond.GetMessage()).To(ContainSubstring("blocked"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("DiskImage"))
		})

		It("should translate WorkersStalled=True to WORKER_PROVISIONING_BLOCKED", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionWorkersStalled, Status: metav1.ConditionTrue,
				Reason: "BindingPrerequisiteUnmet:NetworkProofPending", Message: "internal stall detail",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			cond := findProtoCondition(mockClient.lastUpdate, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			Expect(cond).NotTo(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(cond.GetMessage()).To(ContainSubstring("blocked"))
			Expect(cond.GetMessage()).NotTo(ContainSubstring("NetworkProofPending"))
		})

		It("should clear worker conditions when all workers are Ready", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			co.Status.DesiredWorkers = ptr.To(int32(3))
			co.Status.Workers = []osacv1alpha1.WorkerStatus{
				{NodeSet: "compute", Name: "bm-w-0", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-1", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-2", Kind: "BareMetalInstance", Phase: "Ready", AttemptCount: 1, CreationTimestamp: metav1.Now()},
			}
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionInfraEnvReady, Status: metav1.ConditionTrue,
				Reason: "InfraEnvReady", Message: "ready",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			// Pre-set the remote proto with active worker conditions to verify clearing.
			failedCond := findClusterCondition(mockClient.getResponse.GetObject(),
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_FAILED)
			failedCond.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
			blockedCond := findClusterCondition(mockClient.getResponse.GetObject(),
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			blockedCond.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())

			clearedFailed := findProtoCondition(mockClient.lastUpdate,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_FAILED)
			Expect(clearedFailed).NotTo(BeNil())
			Expect(clearedFailed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

			clearedBlocked := findProtoCondition(mockClient.lastUpdate,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			Expect(clearedBlocked).NotTo(BeNil())
			Expect(clearedBlocked.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		})

		It("should handle both WorkersFailed and InfraEnvReady=False simultaneously", func() {
			co := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, co)).To(Succeed())
			co.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			co.Status.DesiredWorkers = ptr.To(int32(2))
			co.Status.Workers = []osacv1alpha1.WorkerStatus{
				{NodeSet: "compute", Name: "bm-w-0", Kind: "BareMetalInstance", Phase: "Failed", AttemptCount: 1, CreationTimestamp: metav1.Now()},
				{NodeSet: "compute", Name: "bm-w-1", Kind: "BareMetalInstance", Phase: "Failed", AttemptCount: 1, CreationTimestamp: metav1.Now()},
			}
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionWorkersFailed, Status: metav1.ConditionTrue,
				Reason: "WorkersRetrying", Message: "internal",
			})
			apimeta.SetStatusCondition(&co.Status.Conditions, metav1.Condition{
				Type: osacv1alpha1.ConditionInfraEnvReady, Status: metav1.ConditionFalse,
				Reason: "IgnitionPending", Message: "internal",
			})
			Expect(k8sClient.Status().Update(testCtx, co)).To(Succeed())

			request := reconcile.Request{NamespacedName: typeNamespacedName}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())

			failedCond := findProtoCondition(mockClient.lastUpdate,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_FAILED)
			Expect(failedCond).NotTo(BeNil())
			Expect(failedCond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

			blockedCond := findProtoCondition(mockClient.lastUpdate,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_PROVISIONING_BLOCKED)
			Expect(blockedCond).NotTo(BeNil())
			Expect(blockedCond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		})

		It("should not call update when reconciled twice with same data", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse.GetObject().GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)

			request := reconcile.Request{
				NamespacedName: typeNamespacedName,
			}
			_, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeFalse())
		})
	})

	Context("When syncing ClusterOrder conditions", func() {
		findRemoteCondition := func(condType privatev1.ClusterConditionType) *privatev1.ClusterCondition {
			for _, cond := range mockClient.lastUpdate.GetStatus().GetConditions() {
				if cond.GetType() == condType {
					return cond
				}
			}
			return nil
		}

		setCRCondition := func(condType string, status metav1.ConditionStatus, reason, message string) {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Conditions = append(clusterOrder.Status.Conditions, metav1.Condition{
				Type:               condType,
				Status:             status,
				Reason:             reason,
				Message:            message,
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())
		}

		setCRPhase := func(phase osacv1alpha1.ClusterOrderPhaseType) {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = phase
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())
		}

		reconcileOnce := func() {
			_, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
		}

		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID: "test_template",
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})

		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if err == nil {
				clusterOrder.Finalizers = nil
				_ = k8sClient.Update(testCtx, clusterOrder)
				_ = k8sClient.Delete(testCtx, clusterOrder)
			}
		})

		It("should map ClusterAvailable to READY with reason preserved (latent bug 1)", func() {
			setCRPhase(osacv1alpha1.ClusterOrderPhaseReady)
			setCRCondition(osacv1alpha1.ConditionClusterAvailable, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "cluster is available")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			ready := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY)
			Expect(ready).NotTo(BeNil())
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(ready.GetReason()).To(Equal(osacv1alpha1.ReasonAsExpected))
			Expect(ready.GetMessage()).To(Equal("cluster is available"))
			Expect(findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)).To(BeNil())
		})

		It("should clear fulfillment READY when the ClusterOrder phase regresses", func() {
			setCRPhase(osacv1alpha1.ClusterOrderPhaseProgressing)
			setCRCondition(osacv1alpha1.ConditionClusterAvailable, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "control plane available")

			ready := findClusterCondition(mockClient.getResponse.Object,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY)
			ready.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
			ready.SetReason(osacv1alpha1.ReasonAsExpected)
			ready.SetMessage("cluster was ready")

			reconcileOnce()

			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
			ready = findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY)
			Expect(ready).NotTo(BeNil())
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		})

		It("should publish WorkerSecurityGroupsUnfiltered with the fixed message", func() {
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered),
				metav1.ConditionTrue, "ProviderPhysicalSecurityGroupNoop", "hub-internal text")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			condition := findRemoteCondition(
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_SECURITY_GROUPS_UNFILTERED)
			Expect(condition).NotTo(BeNil())
			Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(condition.GetReason()).To(Equal("ProviderPhysicalSecurityGroupNoop"))
			Expect(condition.GetMessage()).To(Equal("The provider does not filter worker-port SecurityGroups."))
		})

		It("should remove a stale WorkerSecurityGroupsUnfiltered condition when it no longer applies", func() {
			stale := findClusterCondition(mockClient.getResponse.Object,
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_SECURITY_GROUPS_UNFILTERED)
			stale.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
			stale.SetReason("ProviderPhysicalSecurityGroupNoop")
			stale.SetMessage("The provider does not filter worker-port SecurityGroups.")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(findRemoteCondition(
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKER_SECURITY_GROUPS_UNFILTERED)).To(BeNil())
		})

		It("should take PROGRESSING status from Progressing and forward its sub-stage reason to proto", func() {
			// The resource controller sets Accepted=True and Progressing with a sub-stage
			// reason. PROGRESSING's status comes from Progressing (the installation-status
			// condition), and its reason/message come from Progressing's own Reason field
			// (the sub-stage set by the resource controller). Accepted must not appear as
			// its own fulfillment condition.
			setCRCondition(osacv1alpha1.ConditionAccepted, metav1.ConditionTrue,
				osacv1alpha1.ReasonInitialized, "order accepted")
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ConditionAccepted, "Accepted")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ConditionAccepted))
			Expect(progressing.GetMessage()).To(Equal("Accepted"))
			// Only PROGRESSING is produced; Accepted does not become its own condition.
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(HaveLen(1))
		})

		It("should map Progressing to PROGRESSING preserving False status, reason and message", func() {
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionFalse,
				osacv1alpha1.ReasonProvisioningFailed, "provisioning failed")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ReasonProvisioningFailed))
			Expect(progressing.GetMessage()).To(Equal("provisioning failed"))
		})

		It("should forward Progressing sub-stage reason to proto when installation steps are True", func() {
			// ControlPlaneCreated and ClusterStorageReady are individual installation steps.
			// They confirm the cluster is progressing (at least one stage True), so the
			// feedback controller forwards the Progressing condition's sub-stage reason to
			// the proto. The stage conditions must not become their own fulfillment conditions.
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ConditionControlPlaneAvailable, "Control Plane Available")
			setCRCondition(osacv1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "control plane created")
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionClusterStorageReady), metav1.ConditionTrue,
				osacv1alpha1.TenantReasonFound, "storage discovered")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ConditionControlPlaneAvailable))
			Expect(progressing.GetMessage()).To(Equal("Control Plane Available"))
			// Only PROGRESSING is produced; the installation steps do not add their own conditions.
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(HaveLen(1))
		})

		It("should forward Progressing sub-stage reason regardless of stage condition order", func() {
			// Accepted and ControlPlaneCreated are True in reversed order. The sub-stage
			// reason on the Progressing condition (set by the resource controller) is what
			// drives the proto reason, not the stage condition ordering.
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ConditionControlPlaneCreated, "Control Plane Created")
			setCRCondition(osacv1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "control plane created")
			setCRCondition(osacv1alpha1.ConditionAccepted, metav1.ConditionTrue,
				osacv1alpha1.ReasonInitialized, "order accepted")

			reconcileOnce()

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ConditionControlPlaneCreated))
			Expect(progressing.GetMessage()).To(Equal("Control Plane Created"))
		})

		It("should forward Stalled reason from Progressing CR condition to proto", func() {
			setCRCondition(osacv1alpha1.ConditionAccepted, metav1.ConditionTrue,
				osacv1alpha1.ReasonInitialized, "order accepted")
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ReasonStalled, "Stalled at Accepted")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ReasonStalled))
			Expect(progressing.GetMessage()).To(Equal("Stalled at Accepted"))
		})

		It("should forward StageUnknown reason from Progressing CR condition to proto", func() {
			// A tenant must be able to tell "we cannot read the stage" apart from a healthy
			// in-flight stage, so StageUnknown has to survive the overlay rather than be
			// replaced by the furthest sticky milestone.
			setCRCondition(osacv1alpha1.ConditionAccepted, metav1.ConditionTrue,
				osacv1alpha1.ReasonInitialized, "order accepted")
			setCRCondition(osacv1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "")
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ReasonStageUnknown, "Provisioning stage unknown: HostedCluster signals are unavailable")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ReasonStageUnknown))
			Expect(progressing.GetMessage()).To(ContainSubstring("signals are unavailable"))
		})

		It("should keep PROGRESSING's own reason/message when it is True but no installation stage is reached yet", func() {
			// Progressing is True but none of the installation-step conditions is set
			// (furthest stage is empty). The overlay must leave PROGRESSING's reason/message
			// as copied from the Progressing condition itself, not blank them or panic.
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ReasonProgressing, "installing")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			// No stage reached, so reason/message stay as the Progressing condition set them.
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ReasonProgressing))
			Expect(progressing.GetMessage()).To(Equal("installing"))
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(HaveLen(1))
		})

		It("should surface a blocked management image pull as the PROGRESSING stage", func() {
			// The management registry probe blocks the install before the first
			// provisioning stage, so its reason must win over the furthest stage
			// reached and carry the image and failure to the tenant.
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ReasonPreparingInfrastructure, "Preparing Infrastructure")
			setCRCondition(osacv1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "control plane created")
			setCRCondition(registryAccessReadyCondition, metav1.ConditionFalse,
				"ManagementImagePullFailed",
				"Management image source could not pull registry.example.test/ocp/release:4.22.0: ErrImagePull (unauthorized)")

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(progressing.GetReason()).To(Equal("ManagementImagePullFailed"))
			Expect(progressing.GetMessage()).To(ContainSubstring("registry.example.test/ocp/release:4.22.0"))
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(HaveLen(1))
		})

		It("should keep the furthest stage when the management image pull is not blocking", func() {
			setCRCondition(osacv1alpha1.ConditionProgressing, metav1.ConditionTrue,
				osacv1alpha1.ReasonPreparingInfrastructure, "Preparing Infrastructure")
			setCRCondition(osacv1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue,
				osacv1alpha1.ReasonAsExpected, "control plane created")
			setCRCondition(registryAccessReadyCondition, metav1.ConditionTrue,
				"ManagementImagePulled", "Management image source pulled the release image")

			reconcileOnce()

			progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.GetReason()).To(Equal(osacv1alpha1.ReasonPreparingInfrastructure))
		})

		It("should not create a PROGRESSING condition from a stage when Progressing itself is absent", func() {
			// A stage condition is True but the Progressing condition is missing. The overlay
			// only refines an existing PROGRESSING condition; it must not fabricate one from a
			// stage. Phase forces an update so the (empty) conditions list can be asserted.
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			clusterOrder.Status.Conditions = append(clusterOrder.Status.Conditions, metav1.Condition{
				Type:               osacv1alpha1.ConditionControlPlaneCreated,
				Status:             metav1.ConditionTrue,
				Reason:             osacv1alpha1.ReasonAsExpected,
				Message:            "control plane created",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
			// The stage neither becomes its own condition nor conjures a PROGRESSING one.
			Expect(findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)).To(BeNil())
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(BeEmpty())
		})

		It("should explicitly ignore NamespaceCreated without producing a proto condition", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			clusterOrder.Status.Conditions = append(clusterOrder.Status.Conditions, metav1.Condition{
				Type:               osacv1alpha1.ConditionNamespaceCreated,
				Status:             metav1.ConditionTrue,
				Reason:             osacv1alpha1.ReasonAsExpected,
				Message:            "namespace created",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			reconcileOnce()
			// Phase forces an update so we can assert the conditions list, and confirm
			// the ignored condition did not silently create a proto condition.
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(BeEmpty())
		})

		It("should not surface an unmapped, non-ignored condition as a proto condition (no silent default)", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseProgressing
			clusterOrder.Status.Conditions = append(clusterOrder.Status.Conditions, metav1.Condition{
				Type:               "SomeFutureCondition",
				Status:             metav1.ConditionTrue,
				Reason:             osacv1alpha1.ReasonAsExpected,
				Message:            "a condition with no mapping yet",
				LastTransitionTime: metav1.NewTime(time.Now().UTC()),
			})
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			reconcileOnce()
			// Phase forces an update so we can assert the conditions list: an unknown
			// condition is logged and dropped, never silently mapped to a proto condition.
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING))
			Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(BeEmpty())
		})

		It("should map failed add-on operators to public degradation", func() {
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionFalse,
				"AddOnOperatorsFailed", "Add-on operator installation failed: gpu-operator")

			reconcileOnce()

			degraded := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(degraded.GetReason()).To(Equal("AddOnOperatorsFailed"))
			Expect(degraded.GetMessage()).To(Equal("Add-on operator installation failed: gpu-operator"))
		})

		It("should clear add-on-owned degradation after all operators recover", func() {
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionFalse,
				"AddOnOperatorsFailed", "Add-on operator installation failed: gpu-operator")
			reconcileOnce()

			setCRCondition(string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionTrue,
				"AddOnOperatorsReady", "All add-on operators installed")
			reconcileOnce()

			degraded := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(degraded.GetReason()).To(Equal("AddOnOperatorsRecovered"))
		})

		It("should preserve an unrelated degradation when add-on installation also fails", func() {
			degraded := &privatev1.ClusterCondition{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}
			degraded.SetReason("NodePoolDegraded")
			degraded.SetMessage("node pool is unhealthy")
			mockClient.getResponse.GetObject().GetStatus().SetConditions([]*privatev1.ClusterCondition{degraded})
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionFalse,
				"AddOnOperatorsFailed", "Add-on operator installation failed: gpu-operator")

			reconcileOnce()

			degraded = mockClient.getResponse.GetObject().GetStatus().GetConditions()[0]
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(degraded.GetReason()).To(Equal("NodePoolDegraded"))
			Expect(degraded.GetMessage()).To(Equal("node pool is unhealthy"))
		})

		It("should preserve unrelated degradation when add-on operators are ready", func() {
			degraded := &privatev1.ClusterCondition{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}
			degraded.SetReason("NodePoolDegraded")
			degraded.SetMessage("node pool is unhealthy")
			mockClient.getResponse.GetObject().GetStatus().SetConditions([]*privatev1.ClusterCondition{degraded})
			setCRCondition(string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady), metav1.ConditionTrue,
				"AddOnOperatorsReady", "All add-on operators installed")

			reconcileOnce()

			degraded = mockClient.getResponse.GetObject().GetStatus().GetConditions()[0]
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(degraded.GetReason()).To(Equal("NodePoolDegraded"))
		})

		It("should preserve unrelated degradation when the add-on condition is absent", func() {
			degraded := &privatev1.ClusterCondition{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}
			degraded.SetReason("HyperShiftDegraded")
			degraded.SetMessage("control plane is unhealthy")
			mockClient.getResponse.GetObject().GetStatus().SetConditions([]*privatev1.ClusterCondition{degraded})

			reconcileOnce()

			degraded = mockClient.getResponse.GetObject().GetStatus().GetConditions()[0]
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(degraded.GetReason()).To(Equal("HyperShiftDegraded"))
		})

		It("should clear add-on-owned degradation when the add-on condition is absent", func() {
			degraded := &privatev1.ClusterCondition{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}
			degraded.SetReason("AddOnOperatorsFailed")
			degraded.SetMessage("stale add-on failure")
			mockClient.getResponse.GetObject().GetStatus().SetConditions([]*privatev1.ClusterCondition{degraded})

			reconcileOnce()

			degraded = findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_DEGRADED)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(degraded.GetReason()).To(Equal("AddOnOperatorsRecovered"))
		})

		It("should fill PROGRESSING from Progressing regardless of condition order and not invert once the cluster is available", func() {
			// A finished cluster: Progressing is False, every installation step is True, and
			// the cluster is Available. PROGRESSING must follow Progressing (False) - a
			// completed step must not report the cluster as still installing - and the result
			// must be the same no matter what order the conditions are stored in.
			buildConditions := func() []metav1.Condition {
				now := metav1.NewTime(time.Now().UTC())
				return []metav1.Condition{
					{Type: osacv1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: osacv1alpha1.ReasonInitialized, Message: "accepted", LastTransitionTime: now},
					{Type: osacv1alpha1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: osacv1alpha1.ReasonAsExpected, Message: "installation complete", LastTransitionTime: now},
					{Type: osacv1alpha1.ConditionControlPlaneCreated, Status: metav1.ConditionTrue, Reason: osacv1alpha1.ReasonAsExpected, Message: "control plane created", LastTransitionTime: now},
					{Type: string(osacv1alpha1.ClusterOrderConditionClusterStorageReady), Status: metav1.ConditionTrue, Reason: osacv1alpha1.TenantReasonFound, Message: "storage ready", LastTransitionTime: now},
					{Type: osacv1alpha1.ConditionClusterAvailable, Status: metav1.ConditionTrue, Reason: osacv1alpha1.ReasonAsExpected, Message: "cluster available", LastTransitionTime: now},
					{Type: osacv1alpha1.ConditionNamespaceCreated, Status: metav1.ConditionTrue, Reason: osacv1alpha1.ReasonAsExpected, Message: "namespace created", LastTransitionTime: now},
				}
			}

			setConditions := func(conditions []metav1.Condition) {
				clusterOrder := &osacv1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
				clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseReady
				clusterOrder.Status.Conditions = conditions
				Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())
			}

			assertResult := func() {
				// Two fulfillment conditions: PROGRESSING and READY. Installation steps and
				// NamespaceCreated do not add conditions, and current readiness is sourced
				// separately from the HostedCluster and NodePools.
				Expect(mockClient.lastUpdate.GetStatus().GetConditions()).To(HaveLen(2))

				ready := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY)
				Expect(ready).NotTo(BeNil())
				Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

				progressing := findRemoteCondition(privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING)
				Expect(progressing).NotTo(BeNil())
				// Follows Progressing (False); a completed step never flips it back to True.
				Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
				Expect(progressing.GetMessage()).To(Equal("installation complete"))
			}

			// Stored order.
			setConditions(buildConditions())
			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())
			assertResult()

			// Reversed order - the fulfillment result must be identical. Reset the remote so
			// the second reconcile rebuilds the conditions from an empty cluster.
			reversed := buildConditions()
			slices.Reverse(reversed)
			mockClient.getResponse = newClusterGetResponse()
			mockClient.updateCalled = false
			mockClient.lastUpdate = nil
			setConditions(reversed)
			reconcileOnce()
			Expect(mockClient.updateCalled).To(BeTrue())
			assertResult()
		})
	})

	Context("ClusterOrder condition mapping completeness", func() {
		// Tripwire: every ClusterOrder condition must be handled by exactly one of the five
		// dispositions in feedback_controller.go - mapped to a fulfillment condition, derived from current readiness, listed
		// as a provisioning stage (refines PROGRESSING's reason/message), or explicitly
		// degraded, or unsurfaced. When a new ClusterOrder condition is added to the API, add it here and
		// wire it into one of the four - otherwise this test fails, instead of the condition
		// being silently dropped at runtime.
		knownClusterOrderConditions := []string{
			osacv1alpha1.ConditionAccepted,
			osacv1alpha1.ConditionNamespaceCreated,
			osacv1alpha1.ConditionControlPlaneCreated,
			osacv1alpha1.ConditionControlPlaneAvailable,
			osacv1alpha1.ConditionWorkersReady,
			osacv1alpha1.ConditionClusterAvailable,
			string(osacv1alpha1.ClusterOrderConditionClusterStorageReady),
			string(osacv1alpha1.ClusterOrderConditionAddOnOperatorsReady),
			string(osacv1alpha1.ClusterOrderConditionCSIDriverReady),
			string(osacv1alpha1.ClusterOrderConditionFulfillmentTrustReady),
			string(osacv1alpha1.ClusterOrderConditionManagementPublicationReady),
			string(osacv1alpha1.ClusterOrderConditionEndpointsReady),
			string(osacv1alpha1.ClusterOrderConditionClusterTeardownReady),
			string(osacv1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered),
			osacv1alpha1.ConditionProgressing,
			osacv1alpha1.ConditionDeleting,
		}

		It("handles every known ClusterOrder condition exactly once", func() {
			for _, condition := range knownClusterOrderConditions {
				_, mapped := clusterOrderConditionMappings[condition]
				currentReadiness := condition == osacv1alpha1.ConditionControlPlaneAvailable ||
					condition == osacv1alpha1.ConditionWorkersReady
				stage := slices.Contains(clusterOrderProvisioningStages, condition)
				_, degraded := clusterOrderDegradedConditionSources[condition]
				_, unsurfaced := clusterOrderUnsurfacedConditions[condition]

				handledCount := 0
				for _, handled := range []bool{mapped, currentReadiness, stage, degraded, unsurfaced} {
					if handled {
						handledCount++
					}
				}
				Expect(handledCount).To(Equal(1),
					"condition %q must be handled by exactly one of: mapping, current readiness, provisioning stage, degraded, unsurfaced (got %d)",
					condition, handledCount)
			}
		})

		It("logs only unknown conditions, not current readiness", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{Status: osacv1alpha1.ClusterOrderStatus{
				Conditions: []metav1.Condition{
					{Type: osacv1alpha1.ConditionControlPlaneAvailable},
					{Type: osacv1alpha1.ConditionWorkersReady},
					{Type: "FutureCondition"},
				},
			}}
			remote := &privatev1.Cluster{Status: &privatev1.ClusterStatus{}}
			var logs bytes.Buffer
			ctx := ctrllog.IntoContext(testCtx, zap.New(zap.WriteTo(&logs)))

			syncClusterOrderConditions(ctx, clusterOrder, remote)

			Expect(logs.String()).To(ContainSubstring("FutureCondition"))
			Expect(logs.String()).NotTo(ContainSubstring(osacv1alpha1.ConditionControlPlaneAvailable))
			Expect(logs.String()).NotTo(ContainSubstring(osacv1alpha1.ConditionWorkersReady))
		})

		It("keeps fulfillment trust readiness unsurfaced", func() {
			condition := string(osacv1alpha1.ClusterOrderConditionFulfillmentTrustReady)
			_, unsurfaced := clusterOrderUnsurfacedConditions[condition]
			Expect(unsurfaced).To(BeTrue())

			_, mapped := clusterOrderConditionMappings[condition]
			Expect(mapped).To(BeFalse())
			Expect(slices.Contains(clusterOrderProvisioningStages, condition)).To(BeFalse())
		})

		It("does not reference any unknown ClusterOrder condition", func() {
			known := map[string]struct{}{}
			for _, condition := range knownClusterOrderConditions {
				known[condition] = struct{}{}
			}
			for condition := range clusterOrderConditionMappings {
				_, ok := known[condition]
				Expect(ok).To(BeTrue(), "mapped condition %q is not a known ClusterOrder condition", condition)
			}
			for _, condition := range clusterOrderProvisioningStages {
				_, ok := known[condition]
				Expect(ok).To(BeTrue(), "provisioning-stage condition %q is not a known ClusterOrder condition", condition)
			}
			for condition := range clusterOrderDegradedConditionSources {
				_, ok := known[condition]
				Expect(ok).To(BeTrue(), "degraded condition %q is not a known ClusterOrder condition", condition)
			}
			for condition := range clusterOrderUnsurfacedConditions {
				_, ok := known[condition]
				Expect(ok).To(BeTrue(), "unsurfaced condition %q is not a known ClusterOrder condition", condition)
			}
		})
	})

	Context("When reconciling a ready ClusterOrder with node requests", func() {
		BeforeEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: clusterOrderNS,
					Labels: map[string]string{
						osacClusterOrderIDLabel: clusterID,
					},
					Finalizers: []string{osacClusterOrderFeedbackFinalizer},
				},
				Spec: osacv1alpha1.ClusterOrderSpec{
					TemplateID:     "test_template",
					AddOnOperators: []string{"pending", "running", "installed", "failed", "unknown", "not-started"},
					NodeRequests: []osacv1alpha1.NodeRequest{{NodeSet: "workers",
						NumberOfNodes: 3,
						BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "m5.xlarge"},
					}},
				},
			}
			Expect(k8sClient.Create(testCtx, clusterOrder)).To(Succeed())
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.Phase = osacv1alpha1.ClusterOrderPhaseReady
			clusterOrder.Status.NodeRequests = []osacv1alpha1.NodeRequestStatus{
				{NodeSet: "workers",
					NumberOfNodes: 3,
					BareMetal:     &osacv1alpha1.BareMetalNodeSpec{InstanceType: "m5.xlarge"},
				},
			}
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			mockClient.getResponse = &privatev1.ClustersGetResponse{
				Object: &privatev1.Cluster{
					Id: clusterID,
					Spec: &privatev1.ClusterSpec{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"workers": {
								Worker: &privatev1.ClusterNodeSet_BareMetal{BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "m5.xlarge", Name: "m5.xlarge", Tenant: "shared"}.Build()}.Build()},
							},
						},
					},
					Status: &privatev1.ClusterStatus{},
				},
			}
			mockClient.updateResponse = &privatev1.ClustersUpdateResponse{}
		})
		AfterEach(func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			err := k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)
			if apierrors.IsNotFound(err) {
				return
			}
			Expect(err).NotTo(HaveOccurred())
			clusterOrder.Finalizers = nil
			Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			Expect(k8sClient.Delete(testCtx, clusterOrder)).To(Succeed())
		})

		It("should propagate node set sizes to fulfillment", func() {
			mockClient.getResponse.GetObject().GetSpec().GetNodeSets()["workers"].GetBareMetal().SetFabricInterface("eno2")
			request := reconcile.Request{NamespacedName: typeNamespacedName}
			result, err := reconciler.Reconcile(testCtx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetSize()).To(Equal(int32(3)))
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetName()).To(
				Equal("m5.xlarge"),
			)
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetId()).To(
				Equal("m5.xlarge"),
			)
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetBareMetal().GetFabricInterface()).To(Equal("eno2"))

			hasNodeSetsPath := false
			for _, path := range mockClient.lastUpdateMask.GetPaths() {
				if path == "status.node_sets" {
					hasNodeSetsPath = true
				}
			}
			Expect(hasNodeSetsPath).To(BeTrue())
		})

		It("propagates VM counts and canonical instance-type references", func() {
			instanceType := privatev1.InstanceTypeReference_builder{
				Id: "vm-small", Name: "vm-small", Tenant: "shared",
			}.Build()
			requested := mockClient.getResponse.GetObject().GetSpec().GetNodeSets()["workers"]
			requested.SetSize(3)
			requested.SetVirtualMachine(privatev1.ClusterVirtualMachineWorkers_builder{InstanceType: instanceType}.Build())
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Spec.NodeRequests[0].BareMetal = nil
			clusterOrder.Spec.NodeRequests[0].VirtualMachine = &osacv1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-small"}
			Expect(k8sClient.Update(testCtx, clusterOrder)).To(Succeed())
			clusterOrder.Status.NodeRequests = []osacv1alpha1.NodeRequestStatus{{
				NodeSet: "workers", NumberOfNodes: 2,
				VirtualMachine: &osacv1alpha1.VirtualMachineNodeSpec{InstanceType: "vm-small"},
			}}
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			_, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			observed := mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"]
			Expect(observed.GetSize()).To(Equal(int32(2)))
			Expect(observed.HasBareMetal()).To(BeFalse())
			Expect(proto.Equal(observed.GetVirtualMachine().GetInstanceType(), instanceType)).To(BeTrue())
			Expect(mockClient.lastUpdate.GetSpec().GetNodeSets()["workers"].GetSize()).To(Equal(int32(3)))
			Expect(mockClient.lastUpdateMask.GetPaths()).To(ContainElement("status.node_sets"))
		})

		It("repairs a status node set missing its BMIT reference", func() {
			mockClient.getResponse.GetObject().GetStatus().SetNodeSets(map[string]*privatev1.ClusterNodeSetStatus{
				"workers": privatev1.ClusterNodeSetStatus_builder{Size: ptr.To(int32(3))}.Build(),
			})

			_, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.updateCalled).To(BeTrue())
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetSize()).To(Equal(int32(3)))
			Expect(mockClient.lastUpdate.GetStatus().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetId()).To(
				Equal("m5.xlarge"),
			)
		})

		It("leaves a node set without a BMIT unmatched", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			clusterOrder.Status.NodeRequests = []osacv1alpha1.NodeRequestStatus{{NodeSet: "m5.xlarge", NumberOfNodes: 3, BareMetal: &osacv1alpha1.BareMetalNodeSpec{InstanceType: "m5.xlarge"}}}
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())
			mockClient.getResponse.GetObject().GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{}.Build(),
			})

			_, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(mockClient.getResponse.GetObject().GetStatus().GetNodeSets()).To(BeEmpty())
		})

		It("should propagate add-on operator job states to fulfillment", func() {
			clusterOrder := &osacv1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(testCtx, typeNamespacedName, clusterOrder)).To(Succeed())
			now := time.Now().UTC()
			clusterOrder.Status.AddOnOperatorJobs = []osacv1alpha1.AddOnOperatorJobStatus{
				{Name: "pending", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now), State: osacv1alpha1.JobStatePending}},
				{Name: "running", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now.Add(-time.Minute)), State: osacv1alpha1.JobStateFailed}},
				{Name: "running", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now), State: osacv1alpha1.JobStateRunning}},
				{Name: "installed", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now), State: osacv1alpha1.JobStateSucceeded}},
				{Name: "failed", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now), State: osacv1alpha1.JobStateFailed, Message: "installation failed"}},
				{Name: "unknown", JobStatus: osacv1alpha1.JobStatus{Type: osacv1alpha1.JobTypeProvision, Timestamp: metav1.NewTime(now), State: osacv1alpha1.JobStateUnknown, Message: "provider state not recognized"}},
			}
			Expect(k8sClient.Status().Update(testCtx, clusterOrder)).To(Succeed())

			result, err := reconciler.Reconcile(testCtx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			Expect(mockClient.updateCalled).To(BeTrue())
			statuses := mockClient.lastUpdate.GetStatus().GetAddOnOperators()
			Expect(statuses).To(HaveLen(6))
			Expect(statuses[0].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_INSTALLING))
			Expect(statuses[1].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_INSTALLING))
			Expect(statuses[2].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_INSTALLED))
			Expect(statuses[3].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_FAILED))
			Expect(statuses[3].GetMessage()).To(Equal("installation failed"))
			Expect(statuses[4].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_INSTALLING))
			Expect(statuses[4].GetMessage()).To(Equal("provider state not recognized"))
			Expect(statuses[5].GetName()).To(Equal("not-started"))
			Expect(statuses[5].GetState()).To(Equal(privatev1.AddOnOperatorInstallState_ADD_ON_OPERATOR_INSTALL_STATE_PENDING))

			hasAddOnOperatorsPath := false
			for _, path := range mockClient.lastUpdateMask.GetPaths() {
				if path == "status.add_on_operators" {
					hasAddOnOperatorsPath = true
				}
			}
			Expect(hasAddOnOperatorsPath).To(BeTrue())
		})
	})
})

var _ = Describe("current Fulfillment readiness", func() {
	It("maps HostedCluster and NodePool changes to the owning ClusterOrder", func() {
		order := &osacv1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster-order",
			Namespace: "osac-orders-test",
		}}
		client := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(order).Build()
		hostedCluster := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name:      "hosted-cluster",
			Namespace: "management",
			Labels:    map[string]string{osacClusterOrderNameLabel: "test-cluster-order"},
		}}
		nodePool := &hypershiftv1beta1.NodePool{ObjectMeta: metav1.ObjectMeta{
			Name:      "node-pool",
			Namespace: "management",
			Labels:    map[string]string{osacClusterOrderNameLabel: "test-cluster-order"},
		}}
		expected := []reconcile.Request{{NamespacedName: types.NamespacedName{
			Name:      "test-cluster-order",
			Namespace: "osac-orders-test",
		}}}

		Expect(mapObjectToClusterOrder(context.Background(), hostedCluster, client, "osac-orders-test")).To(Equal(expected))
		Expect(mapObjectToClusterOrder(context.Background(), nodePool, client, "osac-orders-test")).To(Equal(expected))
	})

	It("ignores sticky ClusterOrder readiness conditions when no current HostedCluster exists", func() {
		order := &osacv1alpha1.ClusterOrder{
			Status: osacv1alpha1.ClusterOrderStatus{
				ClusterReference: &osacv1alpha1.ClusterOrderClusterReferenceType{
					Namespace:         "management",
					HostedClusterName: "missing",
				},
				Conditions: []metav1.Condition{
					{Type: osacv1alpha1.ConditionControlPlaneAvailable, Status: metav1.ConditionTrue},
					{Type: osacv1alpha1.ConditionWorkersReady, Status: metav1.ConditionTrue},
				},
			},
		}
		remote := privatev1.Cluster_builder{Status: privatev1.ClusterStatus_builder{}.Build()}.Build()
		hubClient := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).Build()

		_, err := syncCurrentClusterReadiness(context.Background(), hubClient, order, remote)
		Expect(err).NotTo(HaveOccurred())

		controlPlane := findProtoCondition(remote, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE)
		Expect(controlPlane).NotTo(BeNil())
		Expect(controlPlane.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		workers := findProtoCondition(remote, privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY)
		Expect(workers).NotTo(BeNil())
		Expect(workers.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("reuses the HostedCluster and unfiltered NodePool observation for URLs and pruning", func() {
		order := &osacv1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{Name: "order"},
			Status: osacv1alpha1.ClusterOrderStatus{
				Phase: osacv1alpha1.ClusterOrderPhaseReady,
				ClusterReference: &osacv1alpha1.ClusterOrderClusterReferenceType{
					Namespace: "management", HostedClusterName: "hosted",
				},
			},
		}
		hostedCluster := &hypershiftv1beta1.HostedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: "hosted", Namespace: "management",
		}}
		hostedCluster.Status.ControlPlaneEndpoint.Host = "api.example.test"
		hostedCluster.Status.ControlPlaneEndpoint.Port = 6443
		pool := &hypershiftv1beta1.NodePool{
			ObjectMeta: metav1.ObjectMeta{
				Name: "other-pool", Namespace: "management",
				Labels: map[string]string{
					osacClusterOrderNameLabel: "order", agentNodeSetLabel: "retired",
				},
			},
			Spec: hypershiftv1beta1.NodePoolSpec{ClusterName: "other-hosted-cluster"},
		}
		remote := &privatev1.Cluster{
			Spec: &privatev1.ClusterSpec{},
			Status: &privatev1.ClusterStatus{NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
				"retired": {}, "gone": {},
			}},
		}
		var hostedClusterGets, hostedControlPlaneGets, nodePoolLists int
		hubClient := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).
			WithObjects(hostedCluster, pool).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
					opts ...client.GetOption) error {
					switch obj.(type) {
					case *hypershiftv1beta1.HostedCluster:
						hostedClusterGets++
					case *hypershiftv1beta1.HostedControlPlane:
						hostedControlPlaneGets++
					}
					return c.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList,
					opts ...client.ListOption) error {
					if _, ok := list.(*hypershiftv1beta1.NodePoolList); ok {
						nodePoolLists++
					}
					return c.List(ctx, list, opts...)
				},
			}).Build()

		err := newClusterOrderSyncUpdate(hubClient, FeedbackReconcilerConfig{})(context.Background(), order, remote)
		Expect(err).NotTo(HaveOccurred())
		Expect(hostedClusterGets).To(Equal(1))
		Expect(hostedControlPlaneGets).To(Equal(1))
		Expect(nodePoolLists).To(Equal(1))
		Expect(remote.GetStatus().GetApiUrl()).To(Equal("https://api.example.test:6443"))
		Expect(remote.GetStatus().GetNodeSets()).To(HaveKey("retired"))
		Expect(remote.GetStatus().GetNodeSets()).NotTo(HaveKey("gone"))
	})

	It("lists NodePools for pruning when the referenced HostedCluster is missing", func() {
		order := &osacv1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{Name: "order"},
			Status: osacv1alpha1.ClusterOrderStatus{
				Phase: osacv1alpha1.ClusterOrderPhaseReady,
				ClusterReference: &osacv1alpha1.ClusterOrderClusterReferenceType{
					Namespace: "management", HostedClusterName: "missing",
				},
			},
		}
		remote := &privatev1.Cluster{
			Spec: &privatev1.ClusterSpec{},
			Status: &privatev1.ClusterStatus{NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
				"retired": {},
			}},
		}
		var nodePoolLists int
		hubClient := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList,
					opts ...client.ListOption) error {
					if _, ok := list.(*hypershiftv1beta1.NodePoolList); ok {
						nodePoolLists++
					}
					return c.List(ctx, list, opts...)
				},
			}).Build()

		err := newClusterOrderSyncUpdate(hubClient, FeedbackReconcilerConfig{})(context.Background(), order, remote)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePoolLists).To(Equal(1))
		Expect(remote.GetStatus().GetNodeSets()).NotTo(HaveKey("retired"))
	})
})

var _ = Describe("humanizeConditionName", func() {
	DescribeTable("splits a PascalCase condition name into words",
		func(name, expected string) {
			Expect(humanizeConditionName(name)).To(Equal(expected))
		},
		Entry("single word", "Ready", "Ready"),
		Entry("two words", "ClusterStorageReady", "Cluster Storage Ready"),
		Entry("three words", "ControlPlaneCreated", "Control Plane Created"),
		Entry("leading acronym", "CSIDriverReady", "CSI Driver Ready"),
		Entry("trailing acronym", "EnableTLS", "Enable TLS"),
		Entry("acronym-only", "TLS", "TLS"),
		Entry("acronym then word", "TLSReady", "TLS Ready"),
		Entry("empty string", "", ""),
	)
})

func findProtoCondition(cluster *privatev1.Cluster, condType privatev1.ClusterConditionType) *privatev1.ClusterCondition {
	for _, c := range cluster.GetStatus().GetConditions() {
		if c.GetType() == condType {
			return c
		}
	}
	return nil
}
