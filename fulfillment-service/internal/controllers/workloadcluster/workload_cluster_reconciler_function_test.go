/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestWorkloadClusterSpecProjectsAutoDiscovered(t *testing.T) {
	spec := privatev1.WorkloadClusterSpec_builder{
		MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			AutoDiscovered: true,
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
				Name: proto.String("site-a"),
				Labels: map[string]string{
					"ai-grid/enabled": "true",
					"ai-grid/role":    "inference",
					"location":        "west",
				},
				Annotations: map[string]string{"ai-grid/site-name": "west"},
			}.Build(),
		}.Build(),
	}.Build()
	spec.GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)

	projected := workloadClusterSpec(spec, "spoke-registration")
	if projected.MaasSpokeConfig == nil || !projected.MaasSpokeConfig.AutoDiscovered {
		t.Fatal("auto-discovered setting was not projected to the WorkloadCluster CR")
	}
	require.Equal(t, "site-a", projected.MaasSpokeConfig.ManagedCluster.Name)
	require.Equal(t, map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west"}, projected.MaasSpokeConfig.ManagedCluster.Labels)
	require.Equal(t, map[string]string{"ai-grid/site-name": "west"}, projected.MaasSpokeConfig.ManagedCluster.Annotations)
	require.NotNil(t, projected.MaasSpokeConfig.ManagedCluster.HubAcceptsClient)
	require.False(t, *projected.MaasSpokeConfig.ManagedCluster.HubAcceptsClient)

	unset := workloadClusterSpec(privatev1.WorkloadClusterSpec_builder{
		MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{}.Build(),
	}.Build(), "spoke-registration")
	require.Nil(t, unset.MaasSpokeConfig.ManagedCluster, "empty ManagedCluster configuration is not projected")
}

func TestManualPreIdentityAcceptanceProjectsRegistrationNameAsSelection(t *testing.T) {
	spec := privatev1.WorkloadClusterSpec_builder{
		MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{}.Build(),
		}.Build(),
	}.Build()
	spec.GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)

	projected := workloadClusterSpec(spec, "spoke-registration")
	require.Equal(t, "spoke-registration", projected.MaasSpokeConfig.ManagedCluster.Name)
	require.True(t, *projected.MaasSpokeConfig.ManagedCluster.HubAcceptsClient)
}

func TestAutoDiscoveredSpokeProjectsRegistrationNameWithoutChangingSelection(t *testing.T) {
	spec := privatev1.WorkloadClusterSpec_builder{
		MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			AutoDiscovered: true,
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
				Labels: map[string]string{"ai-grid/enabled": "true"},
			}.Build(),
		}.Build(),
	}.Build()

	projected := workloadClusterSpec(spec, "discovered-site")
	require.True(t, projected.MaasSpokeConfig.AutoDiscovered)
	require.Equal(t, "discovered-site", projected.MaasSpokeConfig.ManagedCluster.Name,
		"the fallback matches the operator's existing registration-name selection for discovered spokes")
}

func TestWorkloadClusterSpecProjectsMaaSHubConfigMarker(t *testing.T) {
	spec := privatev1.WorkloadClusterSpec_builder{
		ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
	}.Build()

	projected := workloadClusterSpec(spec, "hub-registration")
	require.NotNil(t, projected.MaasHubConfig)
}

func TestEnsureCRLeavesObservedStatusOwnedByTheHubOperator(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).Build()
	registration := privatev1.WorkloadCluster_builder{
		Id:       "registration-id",
		Metadata: privatev1.Metadata_builder{Name: "registration"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "source-hub-id"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
					Labels: map[string]string{"ai-grid/role": "inference"},
				}.Build(),
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
			{Type: "Available", Status: "Unknown", Reason: "ObservationPending"},
		}}.Build(),
	}.Build()

	reconciler := &function{}
	ctx := context.Background()
	require.NoError(t, reconciler.ensureCR(ctx, client, "osac", registration))

	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(ctx, types.NamespacedName{Name: registration.GetId(), Namespace: "osac"}, projected))
	require.Empty(t, projected.Status.Conditions, "Fulfillment must not project database status onto the operator-owned CR status")

	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: "Available", Status: metav1.ConditionTrue, Reason: "Reachable", Message: "Observed by the Hub operator",
	}}
	require.NoError(t, client.Status().Update(ctx, projected))
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{"ai-grid/role": "ingress"})
	require.NoError(t, reconciler.ensureCR(ctx, client, "osac", registration))
	require.NoError(t, client.Get(ctx, types.NamespacedName{Name: registration.GetId(), Namespace: "osac"}, projected))
	require.Equal(t, "ingress", projected.Spec.MaasSpokeConfig.ManagedCluster.Labels["ai-grid/role"])
	require.Len(t, projected.Status.Conditions, 1)
	require.Equal(t, "Available", projected.Status.Conditions[0].Type)
	require.Equal(t, metav1.ConditionTrue, projected.Status.Conditions[0].Status)
}

func TestProjectionWakesFeedbackForRevertedSpokeLabels(t *testing.T) {
	ctx := t.Context()
	reg := privatev1.WorkloadCluster_builder{
		Id: "spoke", Metadata: privatev1.Metadata_builder{Version: 3}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
					Labels: map[string]string{"location": "west"},
				}.Build(),
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
			{Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending"},
		}}.Build(),
	}.Build()
	cr := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: reg.GetId(), Namespace: "osac", Generation: 2},
		Spec:       workloadClusterSpec(reg.GetSpec(), reg.GetId()),
		Status:     v1alpha1.WorkloadClusterStatus{ObservedGeneration: 2},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cr).WithObjects(cr).Build()
	project := func() *v1alpha1.WorkloadCluster {
		t.Helper()
		require.NoError(t, (&function{}).ensureCR(ctx, kube, cr.Namespace, reg))
		got := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(ctx, clnt.ObjectKeyFromObject(cr), got))
		return got
	}
	before := project()
	// Two edits coalesce before projection: west -> east -> west. The database
	// can still be pending from an earlier edit, while the CR already matches.
	reg.GetMetadata().SetVersion(5)
	after := project()
	require.NotEqual(t, before.ResourceVersion, after.ResourceVersion, "feedback needs a CR update event")
	require.Equal(t, before.Spec, after.Spec)
	require.Equal(t, before.Generation, after.Generation)
	require.Equal(t, after.Generation, after.Status.ObservedGeneration)
	require.Equal(t, after.ResourceVersion, project().ResourceVersion, "retrying the same version must be idempotent")

	reg.GetStatus().SetConditions([]*privatev1.WorkloadClusterCondition{
		{Type: "LabelsReconciled", Status: "True", Reason: "LabelsApplied"},
	})
	reg.GetMetadata().SetVersion(6)
	settled := project()
	reg.GetMetadata().SetVersion(7)
	require.Equal(t, settled.ResourceVersion, project().ResourceVersion, "settled labels need no further feedback request")
}

func TestProjectionErrorsRetryOnlyForTransientFailures(t *testing.T) {
	require.True(t, isTransientProjectionError(apierrors.NewServiceUnavailable("temporary")))
	require.False(t, isTransientProjectionError(apierrors.NewBadRequest("invalid")))
	require.False(t, isTransientProjectionError(status.Error(codes.Aborted, "conflict")), "the generic reconciler handles conflicts")
	require.False(t, isTransientProjectionError(status.Error(codes.PermissionDenied, "denied")))
}

func TestCleanupRetriesTemporaryProjectionDeleteFailure(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	cr := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "osac", Name: "registration-id"}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
			return apierrors.NewServiceUnavailable("try again")
		},
	}).Build()
	cache := controllers.NewMockHubCache(gomock.NewController(t))
	cache.EXPECT().Get(gomock.Any(), "source-hub").Return(&controllers.HubEntry{Client: kube, Namespace: cr.Namespace}, nil)
	r := &function{hubCache: cache}
	reg := privatev1.WorkloadCluster_builder{
		Id: cr.Name, Metadata: privatev1.Metadata_builder{
			DeletionTimestamp: timestamppb.Now(), Finalizers: []string{finalizers.Controller},
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{SourceHub: privatev1.HubLocalReference_builder{Id: "source-hub"}.Build()}.Build(),
	}.Build()
	err := r.run(t.Context(), reg)
	require.True(t, apierrors.IsServiceUnavailable(err))
	require.True(t, controllers.IsRequeueable(err))
}

func finalizedRegistration() *privatev1.WorkloadCluster {
	return privatev1.WorkloadCluster_builder{
		Id: "wc", Metadata: privatev1.Metadata_builder{Version: 7, Finalizers: []string{finalizers.Controller, "other"}}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{SourceHub: privatev1.HubLocalReference_builder{Id: "source-hub"}.Build()}.Build(),
	}.Build()
}

func TestProjectionAttemptTimeoutAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := controllers.NewMockHubCache(gomock.NewController(t))
		cache.EXPECT().Get(gomock.Any(), "source-hub").DoAndReturn(func(ctx context.Context, _ string) (*controllers.HubEntry, error) {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.Equal(t, projectionTimeout, time.Until(deadline))
			<-ctx.Done()
			return nil, ctx.Err()
		})
		r := &function{hubCache: cache}
		err := r.run(t.Context(), finalizedRegistration())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.True(t, controllers.IsRequeueable(err))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cache.EXPECT().Get(gomock.Any(), "source-hub").DoAndReturn(func(attempt context.Context, _ string) (*controllers.HubEntry, error) {
			cancel()
			return nil, attempt.Err()
		})
		err = r.run(ctx, finalizedRegistration())
		require.ErrorIs(t, err, context.Canceled)
		require.False(t, controllers.IsRequeueable(err))
	})
}

type finalizerUpdateClient struct {
	privatev1.WorkloadClustersClient
	finalizers []string
}

func (c *finalizerUpdateClient) Update(_ context.Context, req *privatev1.WorkloadClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersUpdateResponse, error) {
	c.finalizers = req.GetObject().GetMetadata().GetFinalizers()
	return nil, status.Error(codes.Unavailable, "temporary failure")
}

func TestProjectionFinalizerRetries(t *testing.T) {
	cache := controllers.NewMockHubCache(gomock.NewController(t))
	update := &finalizerUpdateClient{}
	r := &function{hubCache: cache, client: update}
	reg := finalizedRegistration()
	reg.GetMetadata().SetFinalizers([]string{"other"})
	err := r.run(t.Context(), reg)
	require.True(t, controllers.IsRequeueable(err))
	require.Equal(t, []string{"other", finalizers.Controller}, update.finalizers)

	reg.GetMetadata().SetFinalizers(update.finalizers)
	reg.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
	update.finalizers = nil
	cache.EXPECT().Get(gomock.Any(), "source-hub").Return(nil, controllers.ErrHubNotFound)
	err = r.run(t.Context(), reg)
	require.ErrorIs(t, err, controllers.ErrHubNotFound)
	require.True(t, controllers.IsRequeueable(err))
	require.Nil(t, update.finalizers, "a missing Hub cannot confirm CR cleanup")

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	cache.EXPECT().Get(gomock.Any(), "source-hub").Return(&controllers.HubEntry{Client: kube, Namespace: "osac"}, nil)
	err = r.run(t.Context(), reg)
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.True(t, controllers.IsRequeueable(err))
	require.Equal(t, []string{"other"}, update.finalizers, "Kubernetes confirmed the CR is gone")
}
