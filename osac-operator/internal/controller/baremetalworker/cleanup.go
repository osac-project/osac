// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var errReplacementAgentPending = errors.New("replacement Agent association pending")
var errConflictingAgentPending = errors.New("conflicting Agent association pending")

// cleanupWorker verifies instance ownership and the associated Agent, waits for
// owner-driven Agent detach, and deletes the Agent before requesting instance
// deletion through Fulfillment. It returns true for a cancellable Reserved entry
// or after both resources are confirmed absent. The caller saves changes to w
// in ClusterOrder.status.workers before the next cleanup call.
func (r *Reconciler) cleanupWorker(ctx context.Context, co *v1alpha1.ClusterOrder, w *v1alpha1.WorkerStatus) (bool, error) {
	adapter, err := r.instanceAdapterFor(w.Kind)
	if err != nil {
		return false, err
	}
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return false, err
	}
	// Reserved allows cancellation before Create or after a confirmed Create
	// rejection. Recheck the saved kind and complete instance reference before
	// releasing this worker entry.
	if w.Instance.ID == "" && w.CreateState == v1alpha1.WorkerCreateStateReserved {
		recorded := workerByName(co.Status.Workers, w.Name)
		if recorded == nil || recorded.CreateState != v1alpha1.WorkerCreateStateReserved ||
			recorded.Kind != w.Kind || recorded.Instance != w.Instance || w.Instance.Name == "" {
			return false, errWorkerObservationChanged
		}
		return true, nil
	}
	tenant, err := r.authoritativeWorkerTenant(ctx, co)
	if err != nil {
		return false, err
	}
	if w.Instance.ID == "" {
		return false, r.recoverCleanupInstance(ctx, adapter, co, tenant, w)
	}
	state, err := r.readCleanupInstance(ctx, adapter, co, tenant, w.Instance)
	if err != nil {
		return false, err
	}
	agent, adopted, err := r.cleanupAgent(ctx, co, *w, state.instance)
	if err != nil {
		return false, err
	}
	if agent != nil {
		if adopted {
			uid := string(agent.GetUID())
			if uid == "" {
				return false, fmt.Errorf("cleanup Agent %s has no UID for durable association", agent.GetName())
			}
			// A re-registered replacement is a different incarnation. Persist
			// its identity before any detach or delete side effect.
			w.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: uid}
			return false, nil
		}
		if co.Spec.SupportsAutomaticCaaSEndpoints && w.Agent == nil {
			uid := string(agent.GetUID())
			if uid == "" {
				return false, fmt.Errorf("cleanup Agent %s has no UID for durable association", agent.GetName())
			}
			w.Agent = &v1alpha1.WorkerAgentReference{Name: agent.GetName(), UID: uid}
			// Return so the caller saves the Agent name and UID before deletion.
			return false, nil
		}
		return false, r.requestCleanupAgent(ctx, co, w, agent)
	}
	// The Agent is absent. Retain the instance ID until Get confirms instance
	// removal, including while provider deletion is still in progress.
	if w.Phase == workerPhaseUnbinding {
		w.Phase = workerPhaseDeleting
	}
	if state.absent {
		return true, nil
	}
	if state.instance.IsDeleting() {
		return false, nil
	}
	return false, adapter.Delete(ctx, w.Instance.ID)
}

// ID-less reservations may hide an accepted Create with a lost response. Even
// empty List is not proof of absence. Recover the exact owned name and persist
// its ID at a separate boundary before making any external mutation.
func (r *Reconciler) recoverCleanupInstance(ctx context.Context, adapter workerInstanceAdapter, co *v1alpha1.ClusterOrder, tenant string, w *v1alpha1.WorkerStatus) error {
	if w.Instance.Name == "" {
		return fmt.Errorf("worker %s has no recorded instance name", w.Name)
	}
	filter := fmt.Sprintf(`this.metadata.labels["%s"] == "%s"`, clusterOrderLabel, co.Name)
	instances, err := adapter.List(ctx, filter)
	if err != nil {
		return err
	}
	instance, err := indexWorkerInstances(adapter, instances).exactOwnedName(co, tenant, w.Instance.Name)
	if err != nil {
		return r.rejectWorkerIdentity(co, err.Error())
	}
	if instance == nil {
		return fmt.Errorf("%w: worker %s instance reservation absence is unconfirmed", errWorkerRecoveryPending, w.Name)
	}
	candidate := w.Instance
	candidate.ID = instance.GetId()
	state, err := r.readCleanupInstance(ctx, adapter, co, tenant, candidate)
	if err != nil {
		return err
	}
	if state.absent {
		return fmt.Errorf("%w: worker %s instance vanished during name recovery", errWorkerRecoveryPending, w.Name)
	}
	w.Instance.ID = candidate.ID
	return nil
}

// cleanupAgent reads Agents in the ClusterOrder namespace through the uncached
// Kubernetes client and returns one matching Agent. Conflicting or ambiguous
// associations are errors. When adopted is true, the caller must save the
// replacement Agent's name and UID before deleting it.
func (r *Reconciler) cleanupAgent(ctx context.Context, co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus, instance workerInstance) (*unstructured.Unstructured, bool, error) {
	agents := &unstructured.UnstructuredList{}
	agents.SetGroupVersionKind(agentGVK.GroupVersion().WithKind("AgentList"))
	reader, err := r.infrastructureReader(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := reader.List(ctx, agents, client.InNamespace(co.Namespace)); err != nil {
		return nil, false, fmt.Errorf("observing cleanup Agents: %w", err)
	}
	var macs []string
	switch instance := instance.(type) {
	case computeInstance:
		if mac := computeWorkerInterface(instance.ComputeInstance, r.NetworkingProvisioningEnabled).GetMacAddress(); mac != "" {
			macs = []string{mac}
		}
	case bareMetalInstance:
		macs = nicMACs(instance.BareMetalInstance)
	}
	var matched *unstructured.Unstructured
	var matchErr error
	// Check every Agent so a second match or conflicting association blocks cleanup.
	for i := range agents.Items {
		agent := &agents.Items[i]
		associated, err := cleanupAgentMatches(agent, co, w, macs)
		if err != nil {
			return nil, false, err
		}
		if !associated {
			continue
		}
		if matched, matchErr = recordCleanupMatch(matched, agent, w.Name); matchErr != nil {
			return nil, false, matchErr
		}
	}
	return matched, matched != nil && w.Agent != nil && string(matched.GetUID()) != w.Agent.UID, nil
}

// verifyAgentCleanupBinding rejects an Agent that belongs to another cluster,
// worker or tenant; cleanup may only act on an unbound match.
func verifyAgentCleanupBinding(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, w *v1alpha1.WorkerStatus) error {
	if err := verifyAgentBinding(agent, co, w); err != nil {
		return err
	}
	if tenant := agent.GetAnnotations()[tenantAnnotationKey]; tenant != "" && tenant != tenantOf(co) {
		return fmt.Errorf("agent %s belongs to another tenant", agent.GetName())
	}
	return nil
}

// recordCleanupMatch keeps the single Agent cleanup may act on and rejects a
// second match instead of picking one.
func recordCleanupMatch(matched, agent *unstructured.Unstructured, workerName string) (*unstructured.Unstructured, error) {
	if matched != nil {
		return nil, fmt.Errorf("ambiguous cleanup Agents for worker %s", workerName)
	}
	return agent, nil
}

// A replacement incarnation must never authorize cleanup on its own. It is a
// cleanup target only when Assisted reports it detached and unbound, and it
// carries no other cluster, worker or tenant binding. The uncached list is
// authoritative, so a same-name Agent with a different UID is a new
// incarnation of a recorded identity that is confirmed gone.
func verifyReplacementCleanupTarget(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, workerName string) error {
	state, _, err := unstructured.NestedString(agent.Object, "status", "debugInfo", "state")
	if err != nil || state != agentStateKnownUnbound || !isDetachedKnownUnbound(agent, state) {
		return fmt.Errorf("%w: replacement Agent %s with UID %s is bound to a cluster or machine",
			errReplacementAgentPending, agent.GetName(), agent.GetUID())
	}
	if err := agentBindingConflict(agent, co, workerName); err != nil {
		return fmt.Errorf("%w: %v", errReplacementAgentPending, err)
	}
	if tenant := agent.GetAnnotations()[tenantAnnotationKey]; tenant != "" && tenant != tenantOf(co) {
		return fmt.Errorf("%w: replacement Agent %s belongs to another tenant", errReplacementAgentPending, agent.GetName())
	}
	return nil
}

// cleanupAgentMatches matches an Agent against the worker's saved Agent
// reference, worker-name label or instance MAC addresses. It rejects a
// different matching Agent when the worker already has an Agent reference.
// Missing MACs leave cleanup pending for Agents whose association is unknown.
// It checks binding and tenant; a same-name replacement must be detached and unbound.
func cleanupAgentMatches(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus, macs []string) (bool, error) {
	sameName := w.Agent != nil && agent.GetName() == w.Agent.Name
	if sameName && string(agent.GetUID()) == w.Agent.UID {
		return true, verifyAgentCleanupBinding(agent, co, &w)
	}
	labels := agent.GetLabels()
	labelled := labels[workerNameLabel] == w.Name
	differentName := w.Agent != nil && !sameName
	var inventoryErr error
	// Require inventory from Agents labelled for this ClusterOrder or its
	// InfraEnv when MAC matching is needed. A different-name Agent also needs
	// this check because it may conflict with the saved Agent reference.
	if cleanupAgentInScope(agent, co) && (differentName || !labelled) {
		inventoryErr = validateCleanupInventory(agent)
	}
	if inventoryErr != nil {
		if sameName {
			return false, fmt.Errorf("%w: replacement Agent %s inventory is unavailable", errReplacementAgentPending, agent.GetName())
		}
		return false, inventoryErr
	}
	if !labelled && !macsIntersect(extractAgentMACs(agent), macs) {
		otherWorker := labels[workerNameLabel] != ""
		otherOrder := !cleanupAgentInScope(agent, co) &&
			(labels[clusterOrderLabel] != "" || labels[infraEnvAgentLabel] != "")
		if len(macs) == 0 && (sameName || (!otherWorker && !otherOrder)) {
			return false, fmt.Errorf("%w: worker %s cannot exclude Agent %s without instance MACs",
				errWorkerRecoveryPending, w.Name, agent.GetName())
		}
		return false, nil
	}
	if differentName {
		return false, fmt.Errorf("%w: a different Agent %s is associated with worker %s; cleanup is not authorized",
			errConflictingAgentPending, agent.GetName(), w.Name)
	}
	if sameName {
		return true, verifyReplacementCleanupTarget(agent, co, w.Name)
	}
	return true, verifyAgentCleanupBinding(agent, co, &w)
}

// Scoped inventory that cannot be interpreted is unknown association, never
// evidence that no old Agent exists. Do not reuse the best-effort projection
// parser's silent omission rules for a destructive decision.
func validateCleanupInventory(agent *unstructured.Unstructured) error {
	interfaces, found, err := unstructured.NestedSlice(agent.Object, "status", "inventory", "interfaces")
	if err != nil {
		return fmt.Errorf("cleanup Agent %s inventory is malformed", agent.GetName())
	}
	if !found || len(interfaces) == 0 {
		return fmt.Errorf("%w: cleanup Agent %s has no inventory interfaces", errWorkerRecoveryPending, agent.GetName())
	}
	if !found || len(interfaces) == 0 {
		return fmt.Errorf("%w: cleanup Agent %s has no inventory interfaces", errWorkerRecoveryPending, agent.GetName())
	}
	// Require a MAC on every reported interface before excluding this Agent.
	for _, raw := range interfaces {
		iface, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("cleanup Agent %s has a malformed inventory interface", agent.GetName())
		}
		mac, found, err := unstructured.NestedString(iface, "macAddress")
		if err != nil {
			return fmt.Errorf("cleanup Agent %s inventory interface has a malformed MAC", agent.GetName())
		}
		if !found || mac == "" {
			return fmt.Errorf("%w: cleanup Agent %s inventory interface has no MAC", errWorkerRecoveryPending, agent.GetName())
		}
	}
	return nil
}

func cleanupAgentInScope(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder) bool {
	labels := agent.GetLabels()
	return labels[clusterOrderLabel] == co.Name || labels[infraEnvAgentLabel] == co.Name+infraEnvNameSuffix
}

func (r *Reconciler) requestCleanupAgent(ctx context.Context, co *v1alpha1.ClusterOrder, w *v1alpha1.WorkerStatus, agent *unstructured.Unstructured) error {
	state, _, err := unstructured.NestedString(agent.Object, "status", "debugInfo", "state")
	if err != nil {
		return fmt.Errorf("reading Agent %s detach state: %w", agent.GetName(), err)
	}
	if (state != agentUnbindingState && state != agentStateKnownUnbound && state != agentStateReclaiming) ||
		!isDetachedAgent(agent) {
		if w.Phase != workerPhaseFailed {
			r.checkUnbindingTimeout(co, w, agent, time.Now())
		}
		r.recorder.Eventf(co, nil, corev1.EventTypeNormal, "WorkerCleanupBlocked", "WaitForDetach", "worker %s waits for Agent %s owner-driven detach", w.Name, agent.GetName())
		return nil
	}
	if !agent.GetDeletionTimestamp().IsZero() {
		return nil
	}
	uid := agent.GetUID()
	if uid == "" {
		return fmt.Errorf("agent %s has no UID for safe deletion", agent.GetName())
	}
	// Require the observed resource version as well as the UID so deletion
	// uses the same detach and binding state that cleanup checked.
	rv := agent.GetResourceVersion()
	infrastructureClient, err := r.infrastructureClient(ctx)
	if err != nil {
		return err
	}
	return infrastructureClient.Delete(ctx, agent, client.Preconditions{UID: &uid, ResourceVersion: &rv})
}
