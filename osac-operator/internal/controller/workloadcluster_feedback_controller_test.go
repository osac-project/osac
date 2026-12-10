/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type workloadClusterFeedbackTestClient struct {
	privatev1.WorkloadClustersClient
	object     *privatev1.WorkloadCluster
	update     *privatev1.WorkloadClustersUpdateRequest
	signalCall int
}

func (c *workloadClusterFeedbackTestClient) Get(context.Context, *privatev1.WorkloadClustersGetRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersGetResponse, error) {
	return privatev1.WorkloadClustersGetResponse_builder{Object: proto.Clone(c.object).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *workloadClusterFeedbackTestClient) Update(_ context.Context, request *privatev1.WorkloadClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersUpdateResponse, error) {
	c.update = proto.Clone(request).(*privatev1.WorkloadClustersUpdateRequest)
	return privatev1.WorkloadClustersUpdateResponse_builder{Object: proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *workloadClusterFeedbackTestClient) Signal(context.Context, *privatev1.WorkloadClustersSignalRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersSignalResponse, error) {
	c.signalCall++
	return privatev1.WorkloadClustersSignalResponse_builder{}.Build(), nil
}

func TestWorkloadClusterFeedbackWritesOnlyStatusToFulfillment(t *testing.T) {
	transition := metav1.NewTime(time.Date(2026, 12, 2, 15, 10, 11, 0, time.UTC))
	cr := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "registration-id", Namespace: "osac",
			Labels: map[string]string{workloadClusterIDLabel: "registration-id"},
		},
		Status: v1alpha1.WorkloadClusterStatus{Conditions: []v1alpha1.WorkloadClusterCondition{{
			Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
			Message: "ManagedCluster is available.", LastTransitionTime: transition,
		}}, ManagedClusterIdentity: "cluster-identity-1"},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	stored := privatev1.WorkloadCluster_builder{
		Id: "registration-id",
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
		}.Build(),
	}.Build()
	fulfillmentClient := &workloadClusterFeedbackTestClient{object: stored}
	reconciler := newWorkloadClusterFeedbackReconciler(kubeClient, fulfillmentClient, "osac")

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: "osac", Name: "registration-id",
	}})
	require.NoError(t, err)
	require.NotNil(t, fulfillmentClient.update)
	require.True(t, fulfillmentClient.update.GetLock(), "reject feedback if the registration changed after the read")
	require.Equal(t, []string{"status.conditions", "status.managed_cluster_identity"}, fulfillmentClient.update.GetUpdateMask().GetPaths())
	require.Equal(t, "ManagedClusterAvailable", fulfillmentClient.update.GetObject().GetStatus().GetConditions()[0].GetReason())
	require.Equal(t, "cluster-identity-1", fulfillmentClient.update.GetObject().GetStatus().GetManagedClusterIdentity())
	require.True(t, timestamppb.New(transition.Time).AsTime().Equal(
		fulfillmentClient.update.GetObject().GetStatus().GetConditions()[0].GetLastTransitionTime().AsTime(),
	))
	require.Equal(t, stored.GetSpec(), fulfillmentClient.update.GetObject().GetSpec())
	require.Zero(t, fulfillmentClient.signalCall, "the committed update already publishes an event")
}

func TestWorkloadClusterFeedbackPreservesStoredStatusWhenProjectedCRHasNoObservation(t *testing.T) {
	cr := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "registration-id", Namespace: "osac",
			Labels: map[string]string{workloadClusterIDLabel: "registration-id"},
		},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	stored := privatev1.WorkloadCluster_builder{
		Id: "registration-id",
		Status: privatev1.WorkloadClusterStatus_builder{
			ManagedClusterIdentity: "identity-pinned",
			Conditions: []*privatev1.WorkloadClusterCondition{{
				Type: "Available", Status: "False", Reason: "ManagedClusterNotFound",
			}},
		}.Build(),
	}.Build()
	fulfillmentClient := &workloadClusterFeedbackTestClient{object: stored}
	reconciler := newWorkloadClusterFeedbackReconciler(kubeClient, fulfillmentClient, "osac")

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: "osac", Name: "registration-id",
	}})
	require.NoError(t, err)
	require.Nil(t, fulfillmentClient.update)
	require.Zero(t, fulfillmentClient.signalCall)
}

func TestWorkloadClusterFeedbackMergesPartialStatusFields(t *testing.T) {
	stored := privatev1.WorkloadClusterStatus_builder{
		ManagedClusterIdentity: "identity-pinned",
		Conditions: []*privatev1.WorkloadClusterCondition{{
			Type: "Available", Status: "False", Reason: "ManagedClusterNotFound",
		}},
	}.Build()

	identityOnly := &v1alpha1.WorkloadCluster{Status: v1alpha1.WorkloadClusterStatus{
		ManagedClusterIdentity: "identity-observed",
	}}
	remote := privatev1.WorkloadCluster_builder{Status: proto.Clone(stored).(*privatev1.WorkloadClusterStatus)}.Build()
	require.NoError(t, syncWorkloadClusterStatus(context.Background(), identityOnly, remote))
	require.Equal(t, "identity-observed", remote.GetStatus().GetManagedClusterIdentity())
	require.Equal(t, "ManagedClusterNotFound", remote.GetStatus().GetConditions()[0].GetReason())

	conditionsOnly := &v1alpha1.WorkloadCluster{Status: v1alpha1.WorkloadClusterStatus{
		Conditions: []v1alpha1.WorkloadClusterCondition{{
			Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
		}},
	}}
	require.NoError(t, syncWorkloadClusterStatus(context.Background(), conditionsOnly, remote))
	require.Equal(t, "identity-observed", remote.GetStatus().GetManagedClusterIdentity())
	require.Equal(t, "ManagedClusterAvailable", remote.GetStatus().GetConditions()[0].GetReason())
}

func TestWorkloadClusterFeedbackIgnoresMismatchedID(t *testing.T) {
	for _, deleting := range []bool{false, true} {
		cr := &v1alpha1.WorkloadCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "osac", Labels: map[string]string{workloadClusterIDLabel: "b"}},
			Status:     v1alpha1.WorkloadClusterStatus{ManagedClusterIdentity: "a-identity"},
		}
		if deleting {
			now := metav1.Now()
			cr.DeletionTimestamp = &now
			cr.Finalizers = []string{workloadClusterFeedbackFinalizer}
		}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
		service := &workloadClusterFeedbackTestClient{}
		reconciler := newWorkloadClusterFeedbackReconciler(kube, service, cr.Namespace)
		key := types.NamespacedName{Namespace: cr.Namespace, Name: cr.Name}
		_, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.Nil(t, service.update)
		require.Zero(t, service.signalCall)
		if deleting {
			require.True(t, apierrors.IsNotFound(kube.Get(t.Context(), key, cr)))
		}
	}
}

func TestWorkloadClusterFeedbackWaitsForCurrentLabelObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("site-a", "")
	registration.SetStatus(privatev1.WorkloadClusterStatus_builder{
		Conditions: []*privatev1.WorkloadClusterCondition{{Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending"}},
	}.Build())
	cr := &v1alpha1.WorkloadCluster{}
	kube := projectedSpokeTestClient(t, registration.GetId())
	require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, cr))
	cr.Generation = 2
	cr.Status.ObservedGeneration = 2
	cr.Status.Conditions = []v1alpha1.WorkloadClusterCondition{
		{Type: "LabelsReconciled", Status: metav1.ConditionTrue, Reason: "LabelsApplied"},
		{Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable"},
	}
	registration.GetSpec().GetMaasSpokeConfig().SetManagedClusterLabels(map[string]string{"location": "east"})
	check := func(expected string) {
		t.Helper()
		require.NoError(t, syncWorkloadClusterStatus(t.Context(), cr, registration))
		reasons := map[string]string{}
		for _, condition := range registration.GetStatus().GetConditions() {
			reasons[condition.GetType()] = condition.GetReason()
		}
		require.Equal(t, map[string]string{"LabelsReconciled": expected, "Available": "ManagedClusterAvailable"}, reasons)
	}
	all := cr.Status.Conditions
	cr.Status.Conditions = all[1:]
	check("ObservationPending")
	cr.Status.Conditions = all
	check("ObservationPending")
	cr.Spec.MaasSpokeConfig.ManagedClusterLabels = map[string]string{"location": "east"}
	cr.Generation++
	require.True(t, workloadClusterMatchesRegistration(cr, registration))
	check("ObservationPending")
	cr.Status.ObservedGeneration = cr.Generation
	check("LabelsApplied")
}
