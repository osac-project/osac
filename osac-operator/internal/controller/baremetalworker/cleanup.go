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
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var errReplacementAgentPending = errors.New("replacement Agent association pending")
var errConflictingAgentPending = errors.New("conflicting Agent association pending")

// cleanupWorker retains the incarnation until both its old Agent and BMI are
// authoritatively absent. A successful Delete is pending, never completion.
// Failed callers keep their disposition; retiring callers advance to Deleting.
func (r *Reconciler) cleanupWorker(ctx context.Context, co *v1alpha1.ClusterOrder, w *v1alpha1.WorkerStatus) (bool, error) {
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return false, err
	}
	// A reservation has not authorized a BMI Create. Confirm the slot is still
	// the one this observation selected before releasing it.
	if w.BareMetalInstance.ID == "" && w.BMICreateState == v1alpha1.WorkerBMICreateStateReserved {
		recorded := workerByName(co.Status.Workers, w.Name)
		if recorded == nil || recorded.BMICreateState != v1alpha1.WorkerBMICreateStateReserved ||
			recorded.BareMetalInstance != w.BareMetalInstance || w.BareMetalInstance.Name == "" {
			return false, errWorkerObservationChanged
		}
		return true, nil
	}
	tenant, err := r.authoritativeWorkerTenant(ctx, co)
	if err != nil {
		return false, err
	}
	if w.BareMetalInstance.ID == "" {
		return false, r.recoverCleanupBMI(ctx, co, tenant, w)
	}
	state, err := r.readCleanupBMI(ctx, co, tenant, *w)
	if err != nil {
		return false, err
	}
	agent, adopted, err := r.cleanupAgent(ctx, co, *w, state.bmi)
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
			// Persist the exact Agent identity before detach or delete side effects.
			return false, nil
		}
		return false, r.requestCleanupAgent(ctx, co, w, agent)
	}
	if w.Phase == workerPhaseUnbinding {
		w.Phase = workerPhaseDeleting
	}
	if state.absent {
		return true, nil
	}
	if bmiDeleting(state.bmi) {
		return false, nil
	}
	return false, r.fulfillment.DeleteBareMetalInstance(ctx, w.BareMetalInstance.ID)
}

// ID-less reservations may hide an accepted Create with a lost response. Even
// empty List is not proof of absence. Recover the exact owned name and persist
// its ID at a separate boundary before making any external mutation.
func (r *Reconciler) recoverCleanupBMI(ctx context.Context, co *v1alpha1.ClusterOrder, tenant string, w *v1alpha1.WorkerStatus) error {
	if w.BareMetalInstance.Name == "" {
		return fmt.Errorf("worker %s has no recorded BMI name", w.Name)
	}
	filter := fmt.Sprintf(`this.metadata.labels["%s"] == "%s"`, clusterOrderLabel, co.Name)
	bmis, err := r.fulfillment.ListBareMetalInstances(ctx, filter)
	if err != nil {
		return err
	}
	bmi, err := indexWorkerBMIs(bmis).exactOwnedName(co, tenant, w.BareMetalInstance.Name)
	if err != nil {
		return r.rejectWorkerIdentity(co, err.Error())
	}
	if bmi == nil {
		return fmt.Errorf("%w: worker %s BMI reservation absence is unconfirmed", errWorkerRecoveryPending, w.Name)
	}
	candidate := *w
	candidate.BareMetalInstance.ID = bmi.GetId()
	state, err := r.readCleanupBMI(ctx, co, tenant, candidate)
	if err != nil {
		return err
	}
	if state.absent {
		return fmt.Errorf("%w: worker %s BMI vanished during name recovery", errWorkerRecoveryPending, w.Name)
	}
	w.BareMetalInstance.ID = candidate.BareMetalInstance.ID
	return nil
}

// Read the complete namespace through the uncached reader: selector/cache
// omission cannot authorize infrastructure deletion. Association is strict and
// includes unlabelled, not-yet-bound Agents matching the recorded BMI NICs.
// adopted reports a recorded identity that is confirmed gone and replaced by a
// same-name, detached Agent, which must be recorded before it is acted on.
func (r *Reconciler) cleanupAgent(ctx context.Context, co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus, bmi *privatev1.BareMetalInstance) (*unstructured.Unstructured, bool, error) {
	agents := &unstructured.UnstructuredList{}
	agents.SetGroupVersionKind(agentGVK.GroupVersion().WithKind("AgentList"))
	if err := r.apiReader.List(ctx, agents, client.InNamespace(co.Namespace)); err != nil {
		return nil, false, fmt.Errorf("observing cleanup Agents: %w", err)
	}
	var matched *unstructured.Unstructured
	var matchErr error
	for i := range agents.Items {
		agent := &agents.Items[i]
		replacementIdentity := w.Agent != nil && agent.GetName() == w.Agent.Name && string(agent.GetUID()) != w.Agent.UID
		if w.Agent != nil && agent.GetName() != w.Agent.Name {
			if err := verifyForeignCleanupAgent(agent, co, w, bmi, replacementIdentity); err != nil {
				return nil, false, err
			}
			continue
		}
		if w.Agent != nil && !replacementIdentity {
			if err := verifyAgentCleanupBinding(agent, co, &w); err != nil {
				return nil, false, err
			}
			if matched, matchErr = recordCleanupMatch(matched, agent, w.Name); matchErr != nil {
				return nil, false, matchErr
			}
			continue
		}
		associated := agent.GetLabels()[workerNameLabel] == w.Name
		if !associated && cleanupAgentInScope(agent, co) {
			if err := validateCleanupInventory(agent); err != nil {
				if replacementIdentity {
					return nil, false, fmt.Errorf("%w: replacement Agent %s inventory is unavailable", errReplacementAgentPending, agent.GetName())
				}
				return nil, false, err
			}
		}
		if !associated && !macsIntersect(extractAgentMACs(agent), nicMACs(bmi)) {
			continue
		}
		if replacementIdentity {
			if err := verifyReplacementCleanupTarget(agent, co, w.Name); err != nil {
				return nil, false, err
			}
			if matched, matchErr = recordCleanupMatch(matched, agent, w.Name); matchErr != nil {
				return nil, false, matchErr
			}
			continue
		}
		if err := verifyAgentCleanupBinding(agent, co, &w); err != nil {
			return nil, false, err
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

// verifyForeignCleanupAgent rejects an Agent that carries this worker's name
// or BMI NICs without being the recorded identity: deleting it would act on
// infrastructure this worker does not own.
func verifyForeignCleanupAgent(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus, bmi *privatev1.BareMetalInstance, replacementIdentity bool) error {
	if cleanupAgentInScope(agent, co) {
		if err := validateCleanupInventory(agent); err != nil {
			if replacementIdentity {
				return fmt.Errorf("%w: replacement Agent %s inventory is unavailable", errReplacementAgentPending, agent.GetName())
			}
			return err
		}
	}
	if agent.GetLabels()[workerNameLabel] == w.Name || macsIntersect(extractAgentMACs(agent), nicMACs(bmi)) {
		return fmt.Errorf("%w: a different Agent %s is associated with worker %s; cleanup is not authorized",
			errConflictingAgentPending, agent.GetName(), w.Name)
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
	for _, raw := range interfaces {
		iface, ok := raw.(map[string]interface{})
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
	if (state != agentUnbindingState && state != agentStateKnownUnbound) || !isDetachedKnownUnbound(agent, agentStateKnownUnbound) {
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
	// Also protect detach/binding changes between observation and deletion.
	rv := agent.GetResourceVersion()
	return r.Delete(ctx, agent, client.Preconditions{UID: &uid, ResourceVersion: &rv})
}
