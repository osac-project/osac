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

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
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
			ManagedClusterLabels: map[string]string{
				"ai-grid/enabled": "true",
				"location":        "west",
			},
		}.Build(),
	}.Build()

	projected := workloadClusterSpec(spec)
	if projected.MaasSpokeConfig == nil || !projected.MaasSpokeConfig.AutoDiscovered {
		t.Fatal("auto-discovered setting was not projected to the WorkloadCluster CR")
	}
	require.Equal(t, map[string]string{"ai-grid/enabled": "true", "location": "west"}, projected.MaasSpokeConfig.ManagedClusterLabels)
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
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_VMAAS},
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
	require.NoError(t, reconciler.ensureCR(ctx, client, "osac", registration))
	require.NoError(t, client.Get(ctx, types.NamespacedName{Name: registration.GetId(), Namespace: "osac"}, projected))
	require.Equal(t, metav1.ConditionTrue, projected.Status.Conditions[0].Status)
	require.Equal(t, "Reachable", projected.Status.Conditions[0].Reason)
}

func TestProjectionErrorsRetryOnlyForTransientFailures(t *testing.T) {
	require.True(t, isTransientProjectionError(apierrors.NewServiceUnavailable("temporary")))
	require.False(t, isTransientProjectionError(apierrors.NewBadRequest("invalid")))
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
