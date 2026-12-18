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
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/feedback"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	workloadClusterIDLabel           = "osac.openshift.io/workload-cluster-id"
	workloadClusterFeedbackFinalizer = "osac.openshift.io/workloadcluster-feedback"
	workloadClusterFeedbackTimeout   = 30 * time.Second
)

// WorkloadClusterFeedbackReconciler reports projected WorkloadCluster CR
// status to Fulfillment. Desired spec remains owned by Fulfillment.
type WorkloadClusterFeedbackReconciler struct {
	bridge    *feedback.Bridge[*v1alpha1.WorkloadCluster, *privatev1.WorkloadCluster]
	namespace string
}

func NewWorkloadClusterFeedbackReconciler(
	hubClient clnt.Client, grpcConn grpc.ClientConnInterface, namespace string,
) *WorkloadClusterFeedbackReconciler {
	return newWorkloadClusterFeedbackReconciler(hubClient, privatev1.NewWorkloadClustersClient(grpcConn), namespace)
}

func newWorkloadClusterFeedbackReconciler(
	hubClient clnt.Client, client privatev1.WorkloadClustersClient, namespace string,
) *WorkloadClusterFeedbackReconciler {
	r := &WorkloadClusterFeedbackReconciler{namespace: namespace}
	r.bridge = &feedback.Bridge[*v1alpha1.WorkloadCluster, *privatev1.WorkloadCluster]{
		Client: hubClient, Finalizer: workloadClusterFeedbackFinalizer,
		IDLabel: workloadClusterIDLabel, Kind: "WorkloadCluster", IDKey: "workloadClusterID",
		SkipReason: func(cr *v1alpha1.WorkloadCluster, id string) string {
			if cr.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
				return "unmanaged"
			}
			// Fulfillment names each projection with its registration ID. A stale or
			// copied ID label must never direct feedback to another registration.
			if cr.Name != id {
				return "ID label does not match the CR name"
			}
			return ""
		},
		NewObject: func() *v1alpha1.WorkloadCluster { return &v1alpha1.WorkloadCluster{} },
		Fetch: func(ctx context.Context, id string) (*privatev1.WorkloadCluster, error) {
			response, err := client.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: id}.Build())
			if err != nil {
				return nil, err
			}
			object := response.GetObject()
			if object == nil {
				return nil, errors.New("fulfillment returned a nil WorkloadCluster")
			}
			if !object.HasStatus() {
				object.SetStatus(&privatev1.WorkloadClusterStatus{})
			}
			return object, nil
		},
		Save: func(ctx context.Context, object *privatev1.WorkloadCluster) error {
			_, err := client.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
				Object: object, Lock: true, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.conditions", "status.maas_spoke_status",
				}},
			}.Build())
			// The WorkloadCluster database trigger enqueues the update for Fulfillment
			// reconciliation in the same transaction as the status write.
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := client.Signal(ctx, privatev1.WorkloadClustersSignalRequest_builder{Id: id}.Build())
			return err
		},
		SyncUpdate: syncWorkloadClusterStatus,
		SyncDelete: syncWorkloadClusterStatus,
	}
	return r
}

func (r *WorkloadClusterFeedbackReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.namespace == "" {
		return errors.New("WorkloadCluster feedback namespace is required")
	}
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return errors.New("local manager is nil")
	}
	return ctrl.NewControllerManagedBy(localMgr).
		Named("workloadcluster-feedback").
		For(&v1alpha1.WorkloadCluster{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(object clnt.Object) bool {
			return object.GetNamespace() == r.namespace
		}))).
		Complete(r)
}

func (r *WorkloadClusterFeedbackReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, workloadClusterFeedbackTimeout)
	defer cancel()
	return r.bridge.Reconcile(ctx, request)
}

func syncWorkloadClusterStatus(
	_ context.Context, object *v1alpha1.WorkloadCluster, remote *privatev1.WorkloadCluster,
) error {
	if object.Name != remote.GetId() {
		return nil
	}
	identity := observedManagedClusterIdentity(object.Status)
	if len(object.Status.Conditions) == 0 && identity == "" && object.Status.MaaSSpokeStatus == nil {
		return nil
	}
	status := remote.GetStatus()
	registeredIdentity := registeredManagedClusterIdentity(status)
	currentDesiredObservation := object.Status.ObservedGeneration == object.Generation && workloadClusterMatchesRegistration(object, remote)
	if len(object.Status.Conditions) > 0 {
		conditions := make([]*privatev1.WorkloadClusterCondition, 0, len(object.Status.Conditions))
		observedDesiredConditions := map[string]bool{}
		for _, condition := range object.Status.Conditions {
			if condition.Type == labelsReconciledCondition || condition.Type == managedClusterReconciledCondition {
				if !currentDesiredObservation {
					continue
				}
				observedDesiredConditions[condition.Type] = true
			}
			converted := privatev1.WorkloadClusterCondition_builder{
				Type: condition.Type, Status: string(condition.Status), Reason: condition.Reason, Message: condition.Message,
			}.Build()
			if !condition.LastTransitionTime.IsZero() {
				converted.SetLastTransitionTime(timestamppb.New(condition.LastTransitionTime.Time))
			}
			if condition.LastObservedTime != nil {
				converted.SetLastObservedTime(timestamppb.New(condition.LastObservedTime.Time))
			}
			conditions = append(conditions, converted)
		}
		for _, conditionType := range []string{labelsReconciledCondition, managedClusterReconciledCondition} {
			if observedDesiredConditions[conditionType] {
				continue
			}
			for _, stored := range status.GetConditions() {
				if stored.GetType() == conditionType {
					conditions = append(conditions, stored)
					break
				}
			}
		}
		status.SetConditions(conditions)
	}
	if object.Status.MaaSSpokeStatus != nil {
		if currentDesiredObservation {
			if !maasSpokeReadFailed(object.Status) {
				// The first observation may establish the identity pin. Once pinned,
				// only an observation of that same ManagedCluster can replace its data.
				if registeredIdentity == "" || identity == registeredIdentity {
					spokeStatus := privateMaaSSpokeStatus(object.Status.MaaSSpokeStatus)
					status.SetMaasSpokeStatus(spokeStatus)
					if identity != "" && status.GetMaasSpokeStatus().GetManagedCluster().GetIdentity() == "" {
						setRegisteredManagedClusterIdentity(status, identity)
					}
				}
			}
		} else if identity != "" && registeredIdentity == "" {
			// Auto-discovered registrations carry their pinned identity before the
			// first desired-state observation. Preserve any prior observed data while
			// accepting only that identity from a stale-generation projection.
			spokeStatus := status.GetMaasSpokeStatus()
			if spokeStatus == nil {
				spokeStatus = privatev1.MaasSpokeStatus_builder{}.Build()
			} else {
				spokeStatus = proto.Clone(spokeStatus).(*privatev1.MaasSpokeStatus)
			}
			managedClusterStatus := spokeStatus.GetManagedCluster()
			if managedClusterStatus == nil {
				managedClusterStatus = privatev1.MaasManagedClusterStatus_builder{}.Build()
			} else {
				managedClusterStatus = proto.Clone(managedClusterStatus).(*privatev1.MaasManagedClusterStatus)
			}
			managedClusterStatus.SetIdentity(identity)
			spokeStatus.SetManagedCluster(managedClusterStatus)
			status.SetMaasSpokeStatus(spokeStatus)
		}
	}
	if identity != "" && registeredIdentity == "" {
		// During an upgrade the legacy flat field can be the only copy of the
		// identity pin until the MaaS observer rewrites the nested status.
		setRegisteredManagedClusterIdentity(status, identity)
	}
	return nil
}

func maasSpokeReadFailed(status v1alpha1.WorkloadClusterStatus) bool {
	for _, condition := range status.Conditions {
		if condition.Type != managedClusterReconciledCondition {
			continue
		}
		switch condition.Reason {
		case managedClusterReadFailed, maasSpokeUnreachableReason, maasHubWatchUnavailableReason, maasHubUnreachableReason,
			"ManagedClusterIdentityUnavailable", "ManagedClusterIdentityMismatch":
			return true
		}
	}
	return false
}
