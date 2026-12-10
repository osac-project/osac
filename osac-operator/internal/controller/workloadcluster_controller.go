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
	"errors"
	"slices"

	"google.golang.org/grpc"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// WorkloadClusterReconciler dispatches projected registrations to their
// type-specific observer. MaaS observation is implemented here; other types
// remain stored and projected without acquiring MaaS behavior.
type WorkloadClusterReconciler struct {
	Client    clnt.Client
	namespace string
	maas      *MaaSWorkloadClusterReconciler
}

func NewWorkloadClusterReconciler(client clnt.Client, conn grpc.ClientConnInterface, namespace string) *WorkloadClusterReconciler {
	return &WorkloadClusterReconciler{
		Client: client, namespace: namespace,
		maas: NewMaaSWorkloadClusterReconciler(client, conn, namespace),
	}
}

func (r *WorkloadClusterReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.namespace == "" {
		return errors.New("WorkloadCluster controller namespace is required")
	}
	if err := r.maas.setupWatcherLifecycle(mgr); err != nil {
		return err
	}
	local := mgr.GetLocalManager()
	if local == nil {
		return errors.New("local manager is nil")
	}
	changed := predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldObject, oldOK := e.ObjectOld.(*v1alpha1.WorkloadCluster)
			newObject, newOK := e.ObjectNew.(*v1alpha1.WorkloadCluster)
			if !oldOK || !newOK {
				return true
			}
			return oldObject.Generation != newObject.Generation ||
				!slices.Equal(oldObject.Finalizers, newObject.Finalizers) ||
				oldObject.Annotations[osacManagementStateAnnotation] != newObject.Annotations[osacManagementStateAnnotation] ||
				(oldObject.DeletionTimestamp == nil) != (newObject.DeletionTimestamp == nil)
		},
	}
	projectedNamespace := predicate.NewPredicateFuncs(func(object clnt.Object) bool {
		return object.GetNamespace() == r.namespace
	})
	return ctrl.NewControllerManagedBy(local).
		Named("workloadcluster").
		For(&v1alpha1.WorkloadCluster{}, builder.WithPredicates(changed, projectedNamespace)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Complete(r)
}

func (r *WorkloadClusterReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, maasReconciliationTimeout)
	defer cancel()
	if request.Namespace != r.namespace {
		return ctrl.Result{}, nil
	}
	registration := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, request.NamespacedName, registration); err != nil {
		if apierrors.IsNotFound(err) {
			r.maas.forgetHub(request.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	switch {
	case registration.DeletionTimestamp != nil && slices.Contains(registration.Finalizers, maasHubObserverFinalizer),
		hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSHub),
		hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSSpoke):
		return r.maas.reconcileRegistration(ctx, registration)
	default:
		r.maas.forgetHub(registration.Name)
		return ctrl.Result{}, nil
	}
}
