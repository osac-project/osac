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

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestWorkloadClusterReconcilerDispatchesToMaaSObserverByType(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	cr := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub: "source-id", Secret: "secret-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub, v1alpha1.WorkloadClusterTypeVMaaS},
			MaasHubConfig: &v1alpha1.MaasHubConfig{Namespace: "ai-grid"},
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	registration := privatev1.WorkloadCluster_builder{
		Id:       "hub-id",
		Metadata: privatev1.Metadata_builder{Name: "maas-hub", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub: privatev1.HubLocalReference_builder{Id: "source-id"}.Build(),
			Secret:    privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes: []privatev1.ClusterType{
				privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB,
				privatev1.ClusterType_CLUSTER_TYPE_VMAAS,
			},
			MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
		}.Build(),
	}.Build()
	fulfillment := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{"hub-id": registration},
	}
	reconciler := &WorkloadClusterReconciler{
		Client: kubeClient, namespace: "osac",
		maas: &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: fulfillment, namespace: "osac",
		},
	}

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: "osac", Name: "hub-id",
	}})
	require.NoError(t, err)
	require.Equal(t, 1, fulfillment.getCalls)
	updated := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: "hub-id"}, updated))
	require.Contains(t, updated.Finalizers, maasHubObserverFinalizer)
}

func TestWorkloadClusterReconcilerDoesNotApplyMaaSBehaviorToVMaaSOnly(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	cr := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "vmaas-id", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeVMaaS},
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	fulfillment := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &WorkloadClusterReconciler{
		Client: kubeClient, namespace: "osac",
		maas: &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: fulfillment, namespace: "osac",
		},
	}

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: "osac", Name: "vmaas-id",
	}})
	require.NoError(t, err)
	require.Zero(t, fulfillment.getCalls)

	key := types.NamespacedName{Namespace: cr.Namespace, Name: cr.Name}
	require.NoError(t, kubeClient.Get(t.Context(), key, cr))
	cr.Finalizers = []string{maasHubObserverFinalizer}
	require.NoError(t, kubeClient.Update(t.Context(), cr))
	require.NoError(t, kubeClient.Delete(t.Context(), cr))
	_, err = reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	require.True(t, apierrors.IsNotFound(kubeClient.Get(t.Context(), key, cr)))
	require.Zero(t, fulfillment.getCalls)
}
