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
	"sigs.k8s.io/controller-runtime/pkg/client"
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

// instanceObservation binds instance and attachment indexes to one selected
// client. Lookups reuse List data or cache one Get result, including errors.
// Create and Delete results leave these indexes unchanged; the next
// reconciliation rebuilds them.
type instanceObservation struct {
	client                 workerInstanceClient
	byID                   map[string]workerInstance
	byName                 map[string][]workerInstance
	gets                   map[string]instanceGetResult
	networkAttachmentsByID map[string][]*v1alpha1.NetworkAttachment
}

func indexWorkerInstances(instanceClient workerInstanceClient, instances []workerInstance) *instanceObservation {
	o := &instanceObservation{
		client:                 instanceClient,
		byID:                   make(map[string]workerInstance),
		byName:                 make(map[string][]workerInstance),
		gets:                   make(map[string]instanceGetResult),
		networkAttachmentsByID: make(map[string][]*v1alpha1.NetworkAttachment),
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
	instance, err := o.client.Get(ctx, id)
	o.gets[id] = instanceGetResult{instance: instance, err: err}
	return instance, err
}

// observeWorkerNetworkAttachments reads OSAC NetworkAttachment objects from
// the networking namespace and indexes them by target instance kind and API ID.
func (r *Reconciler) observeWorkerNetworkAttachments(ctx context.Context, o *workerObservation) error {
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	if reader == nil {
		return fmt.Errorf("worker observation reader is not configured")
	}
	attachments := &v1alpha1.NetworkAttachmentList{}
	if err := reader.List(ctx, attachments, client.InNamespace(r.networkingNamespace)); err != nil {
		return workerReadError{fmt.Errorf("observing worker NetworkAttachments: %w", err)}
	}
	for i := range attachments.Items {
		attachment := &attachments.Items[i]
		kind := v1alpha1.WorkerKind(attachment.Spec.Target.Kind)
		instances := o.instances[kind]
		if instances == nil || attachment.Spec.Target.ID == "" {
			continue
		}
		id := attachment.Spec.Target.ID
		instances.networkAttachmentsByID[id] = append(instances.networkAttachmentsByID[id], attachment)
	}
	return nil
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

// observeWorkerResources lists Fulfillment instances and Kubernetes Agents for
// one reconciliation. Desired node requests and saved worker kinds select the
// private instance APIs. It also reads Kubernetes NetworkAttachments when
// automatic CaaS endpoints and provider networking are enabled.
func (r *Reconciler) observeWorkerResources(ctx context.Context, co *v1alpha1.ClusterOrder) (*workerObservation, ctrl.Result, error) {
	if err := validateWorkerInstanceReferences(co); err != nil {
		return nil, ctrl.Result{}, err
	}
	kinds := make(map[v1alpha1.WorkerKind]bool)
	for _, nr := range co.Spec.NodeRequests {
		kind, _, err := nodeRequestInstance(nr)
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
		instanceClient, err := r.instanceClientFor(kind)
		if err != nil {
			return nil, ctrl.Result{}, err
		}
		instances, err := instanceClient.List(ctx, filter)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("observing worker %s: %w", kind, err)
		}
		o.instances[kind] = indexWorkerInstances(instanceClient, instances)
	}
	if co.Spec.SupportsAutomaticCaaSEndpoints && co.DeletionTimestamp.IsZero() && r.NetworkingProvisioningEnabled {
		if err := r.observeWorkerNetworkAttachments(ctx, o); err != nil {
			return nil, ctrl.Result{}, err
		}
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
		macs[w.Name] = instances.macAddresses(ctx, w.Instance.ID, r.NetworkingProvisioningEnabled)
	}
	return macs
}

func (o *instanceObservation) macAddresses(ctx context.Context, id string, useAttachments bool) []string {
	var macs []string
	// Collect every attachment MAC so Agent discovery is independent of List order.
	for _, attachment := range o.networkAttachmentsByID[id] {
		if mac := attachment.Spec.Interface.MACAddress; mac != "" {
			macs = append(macs, mac)
		}
	}
	if useAttachments && len(macs) > 0 {
		return macs
	}
	instance, err := o.getInstance(ctx, id)
	if err != nil || instance == nil {
		return nil
	}
	return instance.MACAddresses()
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
	projectReadySince(workers, now)
	// Readiness telemetry belongs to this single projection boundary. It is
	// emitted only for an actual Binding -> Ready observation; the caller
	// persists the projection afterwards or returns a conflict without
	// pretending the transition happened.
	r.observeAgentReadiness(ctx, co, co.Status.Workers, workers)
	return workers, nil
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
