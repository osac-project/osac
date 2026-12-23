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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	getCalls   int
}

func (c *workloadClusterFeedbackTestClient) Get(_ context.Context, req *privatev1.WorkloadClustersGetRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersGetResponse, error) {
	c.getCalls++
	if c.object == nil || req.GetId() != c.object.GetId() {
		return nil, status.Error(codes.NotFound, "unknown registration")
	}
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
		Status: v1alpha1.WorkloadClusterStatus{
			Conditions: []v1alpha1.WorkloadClusterCondition{{
				Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
				Message: "ManagedCluster is available.", LastTransitionTime: transition,
			}},
			MaaSSpokeStatus: &v1alpha1.MaaSSpokeStatus{ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{Identity: "cluster-identity-1"}},
		},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	stored := privatev1.WorkloadCluster_builder{
		Id:       "registration-id",
		Metadata: privatev1.Metadata_builder{Version: 7}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes:    []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{}.Build(),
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
	require.EqualValues(t, 7, fulfillmentClient.update.GetObject().GetMetadata().GetVersion(),
		"observer status feedback must carry the fetched registration version")
	require.Equal(t, []string{
		"status.conditions", "status.maas_spoke_status",
	}, fulfillmentClient.update.GetUpdateMask().GetPaths())
	require.Equal(t, "ManagedClusterAvailable", fulfillmentClient.update.GetObject().GetStatus().GetConditions()[0].GetReason())
	require.Equal(t, "cluster-identity-1", registeredManagedClusterIdentity(fulfillmentClient.update.GetObject().GetStatus()))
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
			MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
				Identity: "identity-pinned",
			}.Build()}.Build(),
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
		MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
			Identity: "identity-pinned",
		}.Build()}.Build(),
		Conditions: []*privatev1.WorkloadClusterCondition{{
			Type: "Available", Status: "False", Reason: "ManagedClusterNotFound",
		}},
	}.Build()

	identityOnly := &v1alpha1.WorkloadCluster{Status: v1alpha1.WorkloadClusterStatus{
		MaaSSpokeStatus: &v1alpha1.MaaSSpokeStatus{ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{Identity: "identity-observed"}},
	}}
	remote := privatev1.WorkloadCluster_builder{Status: proto.Clone(stored).(*privatev1.WorkloadClusterStatus)}.Build()
	require.NoError(t, syncWorkloadClusterStatus(context.Background(), identityOnly, remote))
	require.Equal(t, "identity-pinned", registeredManagedClusterIdentity(remote.GetStatus()),
		"partial feedback must not replace an established ManagedCluster identity pin")
	require.Equal(t, "ManagedClusterNotFound", remote.GetStatus().GetConditions()[0].GetReason())

	conditionsOnly := &v1alpha1.WorkloadCluster{Status: v1alpha1.WorkloadClusterStatus{
		Conditions: []v1alpha1.WorkloadClusterCondition{{
			Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
		}},
	}}
	require.NoError(t, syncWorkloadClusterStatus(context.Background(), conditionsOnly, remote))
	require.Equal(t, "identity-pinned", registeredManagedClusterIdentity(remote.GetStatus()),
		"condition-only feedback must preserve the established ManagedCluster identity pin")
	require.Equal(t, "ManagedClusterAvailable", remote.GetStatus().GetConditions()[0].GetReason())
}

func TestWorkloadClusterFeedbackDoesNotPromoteObservationAfterReadFailure(t *testing.T) {
	registration := testMaaSSpokeRegistration("registration-id", "identity-pinned")
	projected := testProjectedSpokeForRegistration(t, registration, "identity-pinned")
	projected.Generation = 3
	projected.Status.ObservedGeneration = 3
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "OFFLINE"
	projected.Status.MaaSSpokeStatus.ManagedCluster.Role = "inference"
	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: "ManagedClusterReconciled", Status: metav1.ConditionUnknown,
		Reason: managedClusterReadFailed, Message: "ACM read failed",
	}}
	registration.SetStatus(privatev1.WorkloadClusterStatus_builder{
		MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
			Identity: "identity-pinned", State: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, Role: "inference",
		}.Build()}.Build(),
	}.Build())

	require.NoError(t, syncWorkloadClusterStatus(t.Context(), projected, registration))
	observed := registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
	require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, observed.GetState())
	require.Equal(t, "inference", observed.GetRole(), "failed reads must not replace Fulfillment data with an older observation")
	require.Equal(t, managedClusterReadFailed, registration.GetStatus().GetConditions()[0].GetReason(),
		"the fresh read failure condition still reaches Fulfillment")
}

func TestWorkloadClusterFeedbackPreservesVerifiedObservationOnIdentityFailure(t *testing.T) {
	for _, test := range []struct {
		reason        string
		wantLastState bool
	}{
		{reason: "ManagedClusterIdentityUnavailable", wantLastState: true},
		{reason: "ManagedClusterIdentityMismatch", wantLastState: true},
		{reason: managedClusterNotFoundReason},
	} {
		t.Run(test.reason, func(t *testing.T) {
			registration := testMaaSSpokeRegistration("registration-id", "identity-pinned")
			registration.SetStatus(privatev1.WorkloadClusterStatus_builder{
				MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
					Identity: "identity-pinned", State: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, Role: "inference",
					Gpus: privatev1.MaasGPUInventory_builder{Total: 2}.Build(),
				}.Build()}.Build(),
			}.Build())
			projected := testProjectedSpokeForRegistration(t, registration, "identity-pinned")
			projected.Generation = 3
			projected.Status.ObservedGeneration = 3
			projected.Status.MaaSSpokeStatus.ManagedCluster = &v1alpha1.MaaSManagedClusterStatus{Identity: "identity-pinned"}
			projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
				Type: managedClusterReconciledCondition, Status: metav1.ConditionUnknown, Reason: test.reason,
			}}

			require.NoError(t, syncWorkloadClusterStatus(t.Context(), projected, registration))

			observed := registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
			if test.wantLastState {
				require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, observed.GetState())
				require.Equal(t, "inference", observed.GetRole())
				require.Equal(t, int32(2), observed.GetGpus().GetTotal())
			} else {
				require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED, observed.GetState(), "confirmed NotFound keeps its existing clear-observation behavior")
				require.Empty(t, observed.GetRole())
				require.Nil(t, observed.GetGpus())
			}
			require.Equal(t, test.reason, registration.GetStatus().GetConditions()[0].GetReason(),
				"the current identity failure condition still reaches Fulfillment")
		})
	}
}

func TestWorkloadClusterFeedbackClearsUnboundObservationWhenPinningIdentity(t *testing.T) {
	registration := testMaaSSpokeRegistration("registration-id", "")
	registration.SetStatus(privatev1.WorkloadClusterStatus_builder{
		MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
			State: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, Role: "inference",
			Gpus: privatev1.MaasGPUInventory_builder{Total: 2}.Build(),
		}.Build()}.Build(),
	}.Build())
	projected := testProjectedSpokeForRegistration(t, registration, "identity-b")
	projected.Generation = 3
	projected.Status.ObservedGeneration = 3
	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: managedClusterReconciledCondition, Status: metav1.ConditionUnknown,
		Reason: "ManagedClusterIdentityUnavailable",
	}}

	require.NoError(t, syncWorkloadClusterStatus(t.Context(), projected, registration))

	observed := registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
	require.Equal(t, "identity-b", observed.GetIdentity())
	require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED, observed.GetState(), "an unbound observation must not be associated with the newly pinned identity")
	require.Empty(t, observed.GetRole())
	require.Nil(t, observed.GetGpus())
	require.Equal(t, "ManagedClusterIdentityUnavailable", registration.GetStatus().GetConditions()[0].GetReason())
}

func TestWorkloadClusterFeedbackDoesNotPromoteObservationAfterHubProbeFailure(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity-pinned")
	registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetState(privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY)
	projected := testProjectedSpokeForRegistration(t, registration, "identity-pinned")
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "OFFLINE"
	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: "ManagedClusterReconciled", Status: metav1.ConditionUnknown, Reason: maasHubUnreachableReason,
	}}

	err := syncWorkloadClusterStatus(t.Context(), projected, registration)

	require.NoError(t, err)
	require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster().GetState(),
		"a failed Hub probe must keep the last Fulfillment observation")
	require.Equal(t, maasHubUnreachableReason, registration.GetStatus().GetConditions()[0].GetReason(),
		"the probe failure condition still reaches Fulfillment")
}

func TestWorkloadClusterFeedbackPreservesLegacyManagedClusterIdentity(t *testing.T) {
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "registration-id"},
		Status: v1alpha1.WorkloadClusterStatus{
			//nolint:staticcheck // Exercise status persisted by the previous CRD during upgrade.
			ManagedClusterIdentity: "pinned-identity",
			Conditions: []v1alpha1.WorkloadClusterCondition{{
				Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
			}},
		},
	}
	registration := privatev1.WorkloadCluster_builder{
		Id: "registration-id", Status: privatev1.WorkloadClusterStatus_builder{}.Build(),
	}.Build()

	require.NoError(t, syncWorkloadClusterStatus(context.Background(), projected, registration))
	require.Equal(t, "pinned-identity", registeredManagedClusterIdentity(registration.GetStatus()))
	require.Equal(t, "ManagedClusterAvailable", registration.GetStatus().GetConditions()[0].GetReason())
}

func TestWorkloadClusterFeedbackKeepsLegacyIdentityWhenReplacingCurrentObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("registration-id", "pinned-identity")
	projected := testProjectedSpokeForRegistration(t, registration, "pinned-identity")
	projected.Generation = 4
	projected.Status.ObservedGeneration = 4
	// Simulate an upgraded CR whose old identity field remains while newer
	// nested observation fields have been written without the nested identity.
	//nolint:staticcheck // Exercise status persisted by the previous CRD during upgrade.
	projected.Status.ManagedClusterIdentity = "pinned-identity"
	projected.Status.MaaSSpokeStatus = &v1alpha1.MaaSSpokeStatus{
		ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{State: "READY"},
	}
	remote := proto.Clone(registration).(*privatev1.WorkloadCluster)
	require.True(t, workloadClusterMatchesRegistration(projected, remote))

	require.NoError(t, syncWorkloadClusterStatus(t.Context(), projected, remote))

	require.Equal(t, "pinned-identity", registeredManagedClusterIdentity(remote.GetStatus()))
	require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, remote.GetStatus().GetMaasSpokeStatus().GetManagedCluster().GetState())
}

func TestWorkloadClusterFeedbackSkipsMismatchedAndUnmanagedProjections(t *testing.T) {
	for _, unmanaged := range []bool{false, true} {
		for _, deleting := range []bool{false, true} {
			cr := &v1alpha1.WorkloadCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "osac", Labels: map[string]string{workloadClusterIDLabel: "b"}},
				Status: v1alpha1.WorkloadClusterStatus{MaaSSpokeStatus: &v1alpha1.MaaSSpokeStatus{
					ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{Identity: "a-identity"},
				}},
			}
			if unmanaged {
				cr.Labels[workloadClusterIDLabel] = cr.Name
				cr.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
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
			require.Zero(t, service.getCalls)
			require.Nil(t, service.update)
			require.Zero(t, service.signalCall)
			if deleting {
				require.True(t, apierrors.IsNotFound(kube.Get(t.Context(), key, cr)))
			}
		}
	}
}

func TestWorkloadClusterFeedbackWaitsForCurrentLabelObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("site-a", "")
	registration.SetStatus(privatev1.WorkloadClusterStatus_builder{
		Conditions: []*privatev1.WorkloadClusterCondition{
			{Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending"},
			{Type: "ManagedClusterReconciled", Status: "Unknown", Reason: "ObservationPending"},
		},
	}.Build())
	cr := testProjectedSpoke(registration.GetId(), "")
	cr.Generation = 2
	cr.Status.ObservedGeneration = 2
	cr.Status.Conditions = []v1alpha1.WorkloadClusterCondition{
		{Type: "LabelsReconciled", Status: metav1.ConditionTrue, Reason: "LabelsApplied"},
		{Type: "ManagedClusterReconciled", Status: metav1.ConditionTrue, Reason: "ConfigurationApplied"},
		{Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable"},
	}
	desired := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
	check := func(t *testing.T, cr *v1alpha1.WorkloadCluster, reg *privatev1.WorkloadCluster, wantStatus, wantReason string) {
		t.Helper()
		require.NoError(t, syncWorkloadClusterStatus(t.Context(), cr, reg))
		conditions := map[string][2]string{}
		for _, c := range reg.GetStatus().GetConditions() {
			conditions[c.GetType()] = [2]string{c.GetStatus(), c.GetReason()}
		}
		managedClusterReason := "ObservationPending"
		if wantStatus == "True" {
			managedClusterReason = "ConfigurationApplied"
		}
		require.Equal(t, map[string][2]string{
			"Available":                {"True", "ManagedClusterAvailable"},
			"LabelsReconciled":         {wantStatus, wantReason},
			"ManagedClusterReconciled": {wantStatus, managedClusterReason},
		}, conditions)
	}

	t.Run("edit waiting for projection", func(t *testing.T) {
		reg := proto.CloneOf(registration)
		reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{"location": "east"})
		check(t, cr, reg, "Unknown", "ObservationPending")
		reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "ingress", "location": "west",
		})
		check(t, cr, reg, "Unknown", "ObservationPending")
	})

	t.Run("projected edit waiting for observation", func(t *testing.T) {
		reg := proto.CloneOf(registration)
		reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "ingress", "location": "west",
		})
		projected := cr.DeepCopy()
		projected.Spec.MaasSpokeConfig.ManagedCluster.Labels = map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "ingress", "location": "west",
		}
		projected.Generation++
		check(t, projected, reg, "Unknown", "ObservationPending")
		projected.Status.ObservedGeneration = projected.Generation
		check(t, projected, reg, "True", "LabelsApplied")
	})

	t.Run("revert before projection reuses the observation", func(t *testing.T) {
		reg := proto.CloneOf(registration)
		managed := reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
		managed.SetLabels(map[string]string{"location": "east"})
		check(t, cr, reg, "Unknown", "ObservationPending")
		managed.SetLabels(desired.GetLabels())
		check(t, cr, reg, "True", "LabelsApplied")
	})

	t.Run("partial observation preserves pending labels", func(t *testing.T) {
		partial := cr.DeepCopy()
		partial.Status.Conditions = partial.Status.Conditions[2:]
		check(t, partial, proto.CloneOf(registration), "Unknown", "ObservationPending")
	})
}

func TestWorkloadClusterFeedbackProjectsObservedMaaSStatusOnlyForCurrentProjection(t *testing.T) {
	registration := testMaaSSpokeRegistration("site-a", "identity")
	observedStatus := &v1alpha1.MaaSSpokeStatus{ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{
		Identity: "identity", AIGridMember: true, State: "READY", Provisioning: "Compliant",
		Role: "inference", Site: "site-a", KubernetesVersion: "v1.34.9",
		Capacity: map[string]string{"cpu": "8", "nvidia.com/gpu": "1"},
	}}

	for _, test := range []struct {
		name               string
		generation         int64
		observedGeneration int64
		changeDesiredRole  bool
		observedIdentity   string
		clearIdentity      bool
		state              string
		wantProjected      bool
	}{
		{name: "matching current projection ready", generation: 2, observedGeneration: 2, state: "READY", wantProjected: true},
		{name: "matching current projection importing", generation: 2, observedGeneration: 2, state: "IMPORTING", wantProjected: true},
		{name: "stale observation", generation: 2, observedGeneration: 1, state: "READY"},
		{name: "stale observation cannot replace identity pin", generation: 2, observedGeneration: 1, observedIdentity: "other-identity", state: "READY"},
		{name: "current observation cannot replace identity pin", generation: 2, observedGeneration: 2, observedIdentity: "other-identity", state: "READY"},
		{name: "current observation cannot clear identity pin", generation: 2, observedGeneration: 2, clearIdentity: true, state: "READY"},
		{name: "desired role changed", generation: 2, observedGeneration: 2, changeDesiredRole: true, state: "READY"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cr := testProjectedSpoke(registration.GetId(), "identity")
			cr.Generation = test.generation
			cr.Status.ObservedGeneration = test.observedGeneration
			cr.Status.MaaSSpokeStatus = observedStatus.DeepCopy()
			if test.observedIdentity != "" {
				cr.Status.MaaSSpokeStatus.ManagedCluster.Identity = test.observedIdentity
			}
			if test.clearIdentity {
				cr.Status.MaaSSpokeStatus.ManagedCluster.Identity = ""
			}
			cr.Status.MaaSSpokeStatus.ManagedCluster.State = test.state
			if test.changeDesiredRole {
				cr.Spec.MaasSpokeConfig.ManagedCluster.Labels["ai-grid/role"] = "ingress"
			}
			remote := proto.Clone(registration).(*privatev1.WorkloadCluster)
			require.NoError(t, syncWorkloadClusterStatus(t.Context(), cr, remote))
			if test.wantProjected {
				require.NotNil(t, remote.GetStatus().GetMaasSpokeStatus())
				managedCluster := remote.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
				require.Equal(t, "identity", managedCluster.GetIdentity())
				require.Equal(t, "v1.34.9", managedCluster.GetKubernetesVersion())
				require.Equal(t, privateManagedClusterState(test.state), managedCluster.GetState())
				require.True(t, managedCluster.GetAiGridMember())
				require.Equal(t, "Compliant", managedCluster.GetProvisioning())
				require.Equal(t, map[string]string{"cpu": "8", "nvidia.com/gpu": "1"}, managedCluster.GetCapacity())
			} else {
				require.Equal(t, "identity", registeredManagedClusterIdentity(remote.GetStatus()))
				require.Equal(t, "identity", remote.GetStatus().GetMaasSpokeStatus().GetManagedCluster().GetIdentity(),
					"feedback must preserve the established identity pin")
				require.Empty(t, remote.GetStatus().GetMaasSpokeStatus().GetManagedCluster().GetKubernetesVersion())
			}
		})
	}
}
