// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// reconcileWorkers reconciles the requested bare-metal capacity for each
// NodeSet in ClusterOrder.spec.nodeRequests. Each entry in
// ClusterOrder.status.workers tracks a Fulfillment BareMetalInstance and,
// after registration, its Assisted Installer Agent.
//
// A pass can save progress and return a requeue result so the next pass
// reads the updated state.
func (r *Reconciler) reconcileWorkers(ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster) (ctrl.Result, error) {
	tenant := cluster.GetMetadata().GetTenant()
	// Use the same BareMetalInstance and Agent data for worker checks in this pass.
	observed, res, err := r.observeWorkerResources(ctx, co)
	if err != nil || !res.IsZero() {
		return res, err
	}
	workers, err := r.observeExistingWorkers(ctx, co, tenant, observed)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Save any changes to status.workers and requeue. The next pass uses the
	// updated entries to decide which workers to add or remove.
	if !workerSlicesEqual(co.Status.Workers, workers) {
		if err := r.updateWorkerStatus(ctx, co, workers); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}

	// Check the InfraEnv and its discovery Ignition URL once per pass. If the
	// check creates the InfraEnv or marks workers that used an old InfraEnv,
	// return so the next pass reads the new state.
	infra, infraRes, infraMutated, infraBoundaryErr := r.observeInfraEnvEvidence(ctx, co, cluster)
	if infraBoundaryErr != nil || infraMutated {
		return infraRes, infraBoundaryErr
	}

	// Mark workers for scale-down and clean up failed workers before checking
	// the inputs needed to create a BareMetalInstance.
	lifecycleRes, err := r.reconcileWorkerLifecycle(ctx, co, tenant)
	if err != nil || !lifecycleRes.IsZero() {
		return lifecycleRes, err
	}

	// Send at most one BareMetalInstance Create request per pass. For a new
	// worker, save the name in status.workers[].bareMetalInstance.name and
	// return before sending the request.
	creationStart := time.Now()
	created, creationRes, creationErr := r.reconcileWorkerCreation(ctx, co, cluster, observed, infra, infraRes)
	if created {
		return creationRes, creationErr
	}

	// Continue worker removal, Agent binding, NodePool updates, and status
	// updates when a new worker must wait for boot data or a disk image.
	finishRes, err := r.finishWorkerConvergence(ctx, co, observed)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Report InfraEnv and Create errors after giving existing workers a chance
	// to make progress.
	if infra.err != nil {
		return ctrl.Result{}, infra.err
	}
	if creationErr != nil {
		return ctrl.Result{}, creationErr
	}
	return mergeWorkerWaits(infraRes, creationRes, finishRes, r.workerRecheckDeadline(co.Status.Workers, creationStart)), nil
}

// mergeWorkerWaits keeps the earliest positive recheck delay, clamped so a
// stalled dependency cannot spin. A zero result means no explicit timer and the
// invocation relies on watches.
func mergeWorkerWaits(results ...ctrl.Result) ctrl.Result {
	wait := time.Duration(0)
	for _, res := range results {
		if res.RequeueAfter <= 0 {
			continue
		}
		if wait == 0 || res.RequeueAfter < wait {
			wait = res.RequeueAfter
		}
	}
	if wait == 0 {
		return ctrl.Result{}
	}
	if wait < time.Second {
		wait = time.Second
	}
	return ctrl.Result{RequeueAfter: wait}
}

// A bounded wakeup does not depend on status-only events or cache freshness.
func workerBoundaryRequeue() ctrl.Result {
	return ctrl.Result{RequeueAfter: time.Second}
}

func (r *Reconciler) finishWorkerConvergence(ctx context.Context, co *v1alpha1.ClusterOrder, observed *workerObservation) (ctrl.Result, error) {
	// Earlier stages may have persisted status or annotations; patch from the
	// successful writes' resource version instead of a stale snapshot.
	if err := r.readAuthoritativeOrder(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	// Teardown mutates Agent/BMI state, so it ends the invocation and the next
	// observation supplies fresh evidence; never project from a mutated snapshot.
	stop, err := r.reconcileWorkerTeardown(ctx, co)
	if err != nil {
		return ctrl.Result{}, err
	}
	if stop {
		return ctrl.Result{RequeueAfter: teardownRequeueInterval}, nil
	}
	workers, res, err := r.reconcileObservedAgents(ctx, co, co.Status.Workers, observed)
	if err != nil {
		return ctrl.Result{}, err
	}

	npRes, npErr := r.reconcileNodePoolReplicas(ctx, co)
	if npErr != nil {
		return ctrl.Result{}, npErr
	}

	if err := r.updateWorkerStatusWithAgent(ctx, co, workers); err != nil {
		return ctrl.Result{}, err
	}

	if !res.IsZero() {
		return res, nil
	}
	if hasTeardownWorkers(workers) {
		return ctrl.Result{RequeueAfter: teardownRequeueInterval}, nil
	}
	return npRes, nil
}
