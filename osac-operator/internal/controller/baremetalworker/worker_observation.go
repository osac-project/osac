// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

type instanceGetResult struct {
	instance workerInstance
	err      error
}

// workerObservation stores resource reads for one reconciliation. Each instance
// API has its own observation so identical IDs and names remain separate.
type workerObservation struct {
	instances map[v1alpha1.WorkerKind]*instanceObservation
	agents    *unstructured.UnstructuredList
}

// instanceObservation contains identity indexes, an observer and cached reads
// for one instance kind. Lookups reuse List data or cache one Get result per ID,
// including errors. Create and Delete leave the snapshot unchanged.
type instanceObservation struct {
	adapter  workerInstanceAdapter
	observer workerInstanceObserver
	byID     map[string]workerInstance
	byName   map[string][]workerInstance
	gets     map[string]instanceGetResult
}

func indexWorkerInstances(adapter workerInstanceAdapter, instances []workerInstance) *instanceObservation {
	o := &instanceObservation{
		adapter: adapter,
		byID:    make(map[string]workerInstance),
		byName:  make(map[string][]workerInstance),
		gets:    make(map[string]instanceGetResult),
	}
	for _, instance := range instances {
		o.byID[instance.GetId()] = instance
		name := instance.GetMetadata().GetName()
		o.byName[name] = append(o.byName[name], instance)
	}
	return o
}

func (o *instanceObservation) getInstance(ctx context.Context, id string) (workerInstance, error) {
	if instance, ok := o.byID[id]; ok {
		return instance, nil
	}
	if got, ok := o.gets[id]; ok {
		return got.instance, got.err
	}
	instance, err := o.adapter.Get(ctx, id)
	o.gets[id] = instanceGetResult{instance: instance, err: err}
	return instance, err
}

// facts returns observations for an instance ID. Missing instances produce zero
// facts; read errors are returned unchanged.
func (o *instanceObservation) facts(ctx context.Context, id string) (workerFacts, error) {
	instance, err := o.getInstance(ctx, id)
	if err != nil || instance == nil {
		return workerFacts{}, err
	}
	return o.observer.Facts(instance), nil
}

func (o *instanceObservation) exactOwnedName(co *v1alpha1.ClusterOrder, tenant, name string) (workerInstance, error) {
	candidates := o.byName[name]
	if len(candidates) > 1 {
		return nil, fmt.Errorf("ambiguous instance name %q", name)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	instance := candidates[0]
	if err := checkWorkerInstance(co, tenant, name, instance); err != nil {
		return nil, err
	}
	return instance, nil
}

// observeWorkerResources collects worker instances, Agents and related network
// resources for one reconciliation.
func (r *Reconciler) observeWorkerResources(ctx context.Context, co *v1alpha1.ClusterOrder) (*workerObservation, ctrl.Result, error) {
	if err := validateWorkerInstanceReferences(co); err != nil {
		return nil, ctrl.Result{}, err
	}
	kinds := make(map[v1alpha1.WorkerKind]bool)
	for _, nr := range co.Spec.NodeRequests {
		kind, _, err := NodeRequestInstance(nr)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		kinds[kind] = true
	}
	// Include workers whose node request was removed so cleanup still reads
	// the API that owns their instances.
	for _, worker := range co.Status.Workers {
		kinds[worker.Kind] = true
	}
	filter := fmt.Sprintf(`this.metadata.labels["%s"] == "%s"`, clusterOrderLabel, co.Name)
	o := &workerObservation{instances: make(map[v1alpha1.WorkerKind]*instanceObservation)}
	for _, kind := range []v1alpha1.WorkerKind{v1alpha1.WorkerKindBareMetalInstance, v1alpha1.WorkerKindComputeInstance} {
		if !kinds[kind] {
			continue
		}
		adapter, err := r.instanceAdapterFor(kind)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		instances, err := adapter.List(ctx, filter)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("observing worker %s: %w", kind, err)
		}
		indexed := indexWorkerInstances(adapter, instances)
		indexed.observer, err = adapter.NewObserver(ctx, co)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		o.instances[kind] = indexed
	}
	var err error
	o.agents, err = r.listAgents(ctx, co)
	return o, ctrl.Result{}, err
}

// observeWorkerMACs returns discovery MACs keyed by worker slot name.
func (r *Reconciler) observeWorkerMACs(ctx context.Context, workers []v1alpha1.WorkerStatus, o *workerObservation) map[string][]string {
	macs := make(map[string][]string)
	for _, w := range workers {
		if !eligibleForAgentObservation(w) || w.Phase != workerPhaseWaitingForAgent {
			continue
		}
		instances := o.instances[w.Kind]
		if instances == nil {
			continue
		}
		facts, err := instances.facts(ctx, w.Instance.ID)
		if err != nil {
			ctrllog.FromContext(ctx).Error(err, "observing worker discovery MACs", "worker", w.Name)
			continue
		}
		macs[w.Name] = facts.discoveryMACs
	}
	return macs
}

// observeExistingWorkers verifies all recorded IDs, including protected lifecycle
// states, then combines identity repair and quiet early Agent projection in one pass.
// The returned slice is a complete replacement calculated from co's authoritative
// invocation snapshot; it is never merged into a newer status object.
func (r *Reconciler) observeExistingWorkers(ctx context.Context, co *v1alpha1.ClusterOrder, tenant string, o *workerObservation) ([]v1alpha1.WorkerStatus, error) {
	if err := validateWorkerInstanceReferences(co); err != nil {
		return nil, err
	}
	now := time.Now()
	workers := append([]v1alpha1.WorkerStatus(nil), co.Status.Workers...)
	for i := 0; i < len(workers); i++ {
		w := workers[i]
		var state instanceState
		var err error
		if w.Instance.ID != "" || eligibleForInstanceRecovery(w) {
			instances := o.instances[w.Kind]
			if instances == nil {
				return nil, errWorkerObservationChanged
			}
			state, err = r.verifyRecordedInstance(ctx, co, tenant, w, instances)
		}
		if err != nil {
			return nil, err
		}
		candidate := reconcileInstance(w, state)
		if candidate == nil {
			// Revisit this index after removing the worker whose instance is absent.
			workers = append(workers[:i], workers[i+1:]...)
			i--
			continue
		}
		if candidate.AttemptStartedAt != nil || !eligibleForAgentObservation(*candidate) {
			workers[i] = *candidate
			continue
		}
		// Set AttemptStartedAt once to keep the worker's registration start time
		// stable across reconciliations.
		origin, fromInstance := attemptOrigin(state.instance, now)
		candidate.AttemptStartedAt = &origin
		if !fromInstance {
			ctrllog.FromContext(ctx).Info("recorded worker attempt start",
				"worker", candidate.Name, "reason", "no usable instance creation timestamp")
		}
		workers[i] = *candidate
	}
	// The pure helper is the single Agent-phase projection owner; this stage only
	// supplies the snapshot and never re-derives phases elsewhere.
	if o.agents != nil {
		var err error
		workers, err = projectAgentWorkerPhases(co, workers, o.agents)
		if err != nil {
			return nil, err
		}
	}
	if err := observeProvisioningFailures(ctx, workers, o, now); err != nil {
		return nil, err
	}
	projectReadySince(workers, now)
	// Readiness telemetry belongs to this single projection boundary. It is
	// emitted only for an actual Binding -> Ready observation; the caller
	// persists the projection afterwards or returns a conflict without
	// pretending the transition happened.
	r.observeAgentReadiness(ctx, co, co.Status.Workers, workers)
	return workers, nil
}

// observeProvisioningFailures marks waiting workers without an associated Agent
// as Failed after a confirmed provisioning or network failure.
func observeProvisioningFailures(
	ctx context.Context, workers []v1alpha1.WorkerStatus, o *workerObservation, now time.Time,
) error {
	for i := range workers {
		w := &workers[i]
		if w.Phase != workerPhaseWaitingForAgent || w.Instance.ID == "" || w.Agent != nil {
			continue
		}
		facts, err := o.instances[w.Kind].facts(ctx, w.Instance.ID)
		if err != nil {
			return err
		}
		if facts.failure == nil {
			continue
		}
		w.Phase = workerPhaseFailed
		w.LastFailureReason = facts.failure.reason
		w.LastFailureMessage = facts.failure.message
		failedAt := metav1.NewTime(now)
		w.LastFailureTime = &failedAt
		clearWorkerStall(w)
	}
	return nil
}

// attemptOrigin returns the durable registration origin to backfill for a
// pre-existing worker. The backing BMI's creation timestamp is used when it is
// plausible; otherwise the supplied observation time is used and the boolean
// reports that a compatibility fallback happened.
func attemptOrigin(instance workerInstance, now time.Time) (metav1.Time, bool) {
	if instance != nil {
		if ts := instance.GetMetadata().GetCreationTimestamp(); ts != nil && ts.GetSeconds() > 0 && ts.CheckValid() == nil {
			return metav1.NewTime(ts.AsTime()), true
		}
	}
	return metav1.NewTime(now), false
}

// observeDeletionWorkers recovers names in every lifecycle state, verifies all
// recorded IDs, and changes only identity. It never resets history, projects
// Agent phases, reserves capacity or provisions resources.
func (r *Reconciler) observeDeletionWorkers(ctx context.Context, co *v1alpha1.ClusterOrder, tenant string, o *workerObservation) ([]v1alpha1.WorkerStatus, error) {
	if err := validateWorkerInstanceReferences(co); err != nil {
		return nil, err
	}
	workers := append([]v1alpha1.WorkerStatus(nil), co.Status.Workers...)
	for i := range workers {
		instances := o.instances[workers[i].Kind]
		if instances == nil {
			return nil, errWorkerObservationChanged
		}
		state, err := r.verifyRecordedInstance(ctx, co, tenant, workers[i], instances)
		if err != nil {
			return nil, err
		}
		if workers[i].Instance.ID == "" && state.instance != nil {
			workers[i].Instance.ID = state.instance.GetId()
		}
	}
	return workers, nil
}
