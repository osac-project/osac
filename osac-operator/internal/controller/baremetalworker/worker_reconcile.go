// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// workerReadError allows cleanup of other workers after a failed read.
// Cleanup proceeds only when this error is returned directly.
type workerReadError struct{ error }

func (e workerReadError) Unwrap() error { return e.error }

func isWorkerReadError(err error) bool {
	_, ok := err.(workerReadError)
	return ok
}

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
	if errors.Is(infra.err, errWorkerStatusUpdateFailed) {
		return ctrl.Result{}, infra.err
	}

	// Persist retirement before Agent approval, creation or cleanup.
	lifecycleRes, err := r.reconcileWorkerLifecycle(ctx, co)
	if err != nil || !lifecycleRes.IsZero() {
		return lifecycleRes, err
	}

	// Apply NodePool capacity before waiting for retiring Agents to detach.
	npRes, err := r.reconcileNodePoolReplicas(ctx, co)
	if err != nil {
		return r.finishWorkerReadError(ctx, co, err)
	}
	// Approve and label retained Agents so cleanup can exclude them.
	workers, agentRes, err := r.reconcileObservedAgents(ctx, co, co.Status.Workers, observed)
	if err != nil {
		return r.finishWorkerReadError(ctx, co, err)
	}
	// Save Agent progress before another action uses the updated workers.
	if !workerSlicesEqual(co.Status.Workers, workers) {
		if err := r.updateWorkerStatusWithAgent(ctx, co, workers); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}

	// Send at most one BareMetalInstance Create request per pass. For a new
	// worker, save the name in status.workers[].instance.name and
	// return before sending the request.
	creationStart := time.Now()
	stop, creationRes, creationErr := r.reconcileWorkerCreation(ctx, co, cluster, observed, infra, infraRes)
	if stop {
		return creationRes, creationErr
	}

	// Continue cleanup while creation waits for prerequisites.
	// Cleanup runs last because it can delete Agents or instances.
	finishRes, err := r.finishWorkerConvergence(ctx, co)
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
	return mergeWorkerWaits(npRes, agentRes, infraRes, creationRes, finishRes, r.workerRecheckDeadline(co.Status.Workers, creationStart)), nil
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

func (r *Reconciler) finishWorkerReadError(ctx context.Context, co *v1alpha1.ClusterOrder, err error) (ctrl.Result, error) {
	if !isWorkerReadError(err) {
		return ctrl.Result{}, err
	}
	if _, cleanupErr := r.finishWorkerConvergence(ctx, co); cleanupErr != nil {
		return ctrl.Result{}, cleanupErr
	}
	return ctrl.Result{}, err
}

func (r *Reconciler) finishWorkerConvergence(ctx context.Context, co *v1alpha1.ClusterOrder) (ctrl.Result, error) {
	// Refresh status and annotations written by earlier stages.
	// Deletion must enter the endpoint teardown gate on the next pass;
	// a changed worker plan also requires a fresh observation before cleanup.
	expected := co.DeepCopy()
	if err := r.readAuthoritativeOrder(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	if !co.DeletionTimestamp.IsZero() || !sameCapacityPlan(expected, co) {
		return ctrl.Result{}, errWorkerObservationChanged
	}
	// Keep cleanup changes separate until their status checkpoint is saved.
	failed := co.DeepCopy()
	cleanupErr := r.handleFailedWorkers(ctx, failed)
	workersChanged := !workerSlicesEqual(co.Status.Workers, failed.Status.Workers)
	// Save cleanup progress and summaries even when cleanup returns an error.
	if cleanupErr != nil || workersChanged {
		if err := r.updateWorkerStatusWithAgent(ctx, co, failed.Status.Workers); err != nil {
			return ctrl.Result{}, err
		}
	}
	if cleanupErr != nil {
		return ctrl.Result{}, cleanupErr
	}
	if workersChanged {
		return workerBoundaryRequeue(), nil
	}
	// Teardown can delete Agents or instances. The next pass observes those
	// changes before Agent convergence resumes.
	stop, err := r.reconcileWorkerTeardown(ctx, co)
	if err != nil {
		return ctrl.Result{}, err
	}
	if stop {
		return ctrl.Result{RequeueAfter: teardownRequeueInterval}, nil
	}
	// Refresh counts and clear retry history after sustained readiness.
	if err := r.updateWorkerStatusWithAgent(ctx, co, co.Status.Workers); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}
