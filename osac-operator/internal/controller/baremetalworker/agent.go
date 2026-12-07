// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/assistedservice"
)

const (
	agentInstallAPIVersion = assistedservice.AgentInstallAPIVersion

	agentBareMetalRoleLabel = "agentBareMetal"
	workerNameLabel         = "osac.openshift.io/worker-name"
	infraEnvAgentLabel      = "infraenvs.agent-install.openshift.io"
	agentInstanceTypeLabel  = "osac.openshift.io/instance_type"
	agentNodeSetLabel       = "osac.openshift.io/node-set"

	agentRegistrationTimeout = 30 * time.Minute
	agentRequeueInterval     = 30 * time.Second

	eventReasonAgentCorrelated          = "AgentCorrelated"
	eventReasonAgentRegistrationTimeout = "AgentRegistrationTimeout"
	eventReasonWorkerReady              = "WorkerReady"
	eventReasonInstallationFailed       = "InstallationFailed"
)

var agentGVK = schema.GroupVersionKind{
	Group: assistedservice.AgentInstallAPIGroup, Version: agentInstallAPIVersion, Kind: "Agent",
}

// reconcileObservedAgents performs Agent actions against the invocation snapshot:
// it matches and prepares unbound Agents, then enforces the registration timeout.
// Phase projection already happened once in observeExistingWorkers; this stage
// never re-derives phases from the Agent list, and after a patch or delete it
// leaves further observation to the next explicit invocation. Status persistence
// remains in the caller.
func (r *Reconciler) reconcileObservedAgents(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, o *workerObservation,
) ([]v1alpha1.WorkerStatus, ctrl.Result, error) {
	workers = append([]v1alpha1.WorkerStatus(nil), workers...)
	if o.agents != nil {
		if _, err := r.matchAndBindAgents(ctx, co, o.agents, workers, r.workerMACResolver(o)); err != nil {
			return nil, ctrl.Result{}, err
		}
	}
	workers = r.checkAgentRegistrationTimeout(ctx, co, workers, time.Now())

	if countWorkersInPhase(workers, workerPhaseWaitingForAgent) > 0 {
		return workers, ctrl.Result{RequeueAfter: agentRequeueInterval}, nil
	}
	return workers, ctrl.Result{}, nil
}

// observeAgentReadiness reports an actual Binding -> Ready transition from the
// single projection pass. Workers are matched by name because the projection may
// have removed entries; a missing previous entry is not a transition.
func (r *Reconciler) observeAgentReadiness(
	ctx context.Context, co *v1alpha1.ClusterOrder, previous, observed []v1alpha1.WorkerStatus,
) {
	for i := range observed {
		if observed[i].Phase != workerPhaseReady {
			continue
		}
		before := workerByName(previous, observed[i].Name)
		if before == nil || before.Phase != workerPhaseBinding {
			continue
		}
		ctrllog.FromContext(ctx).Info("worker ready", "worker", observed[i].Name)
		observeProvisioningDuration(tenantOf(co), observed[i])
		r.recorder.Eventf(co, nil, corev1.EventTypeNormal, eventReasonWorkerReady, "AdvanceWorker",
			"worker %s is ready", observed[i].Name)
	}
}

// observeAgentInstallationFailures is diagnostic only: Installed=False does not
// enter worker recovery or replace the journal's previous provisioning failure.
func (r *Reconciler) observeAgentInstallationFailures(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, agents *unstructured.UnstructuredList,
) {
	if agents == nil {
		return
	}
	for _, w := range planWorkerSlotsFor(co, workers).selected {
		if !eligibleForAgentObservation(w) {
			continue
		}
		association := associateEstablishedAgent(agents.Items, co, w.Name)
		if association.state != agentEstablished || !boundAgentInstallationFailed(association.agent, co, w.Name) {
			continue
		}
		agent := association.agent
		// Confirm the incarnation, binding and uniqueness without trusting cache
		// omission. Read uncertainty suppresses only the diagnostic.
		current := &unstructured.UnstructuredList{}
		current.SetGroupVersionKind(agentGVK.GroupVersion().WithKind("AgentList"))
		if err := r.apiReader.List(ctx, current, client.InNamespace(co.Namespace), client.MatchingLabels{workerNameLabel: w.Name}); err != nil {
			continue
		}
		confirmed := associateEstablishedAgent(current.Items, co, w.Name)
		if confirmed.state != agentEstablished || confirmed.agent.GetUID() != agent.GetUID() {
			continue
		}
		// Recheck the live condition and binding below; unrelated Agent updates
		// must not hide a current failure just because the informer lags.
		latest := co.DeepCopy()
		if err := r.readAuthoritativeOrder(ctx, latest); err != nil || !sameCapacityPlan(co, latest) ||
			latest.Annotations[managementStateAnnotation] == managementStateUnmanaged ||
			!boundAgentInstallationFailed(confirmed.agent, latest, w.Name) {
			continue
		}
		// The broadcaster keys series by object references, including resource
		// version. Stable UID references aggregate repeat observations across
		// updates; Related separates workers' Agents on the same ClusterOrder.
		regarding := &corev1.ObjectReference{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "ClusterOrder",
			Namespace: co.Namespace, Name: co.Name, UID: co.UID,
		}
		related := &corev1.ObjectReference{
			APIVersion: agentGVK.GroupVersion().String(), Kind: agentGVK.Kind,
			Namespace: agent.GetNamespace(), Name: agent.GetName(), UID: agent.GetUID(),
		}
		r.recorder.Eventf(regarding, related, corev1.EventTypeWarning, eventReasonInstallationFailed, "ObserveWorker",
			"worker %s: InstallationFailed", w.Name)
	}
}

func boundAgentInstallationFailed(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, workerName string) bool {
	if agent.GetUID() == "" || !agent.GetDeletionTimestamp().IsZero() || agentBindingConflict(agent, co, workerName) != nil {
		return false
	}
	labels := agent.GetLabels()
	if labels[workerNameLabel] != workerName ||
		(labels[clusterOrderLabel] != co.Name && labels["osac.openshift.io/clusterorder"] != co.Name) {
		return false
	}
	if tenant := agent.GetAnnotations()[tenantAnnotationKey]; tenant != "" && tenant != tenantOf(co) {
		return false
	}
	name, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	namespace, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	if (name != co.Name || namespace != co.Namespace) && !isCAPAgentWorkerBinding(agent, co, workerName) {
		return false
	}
	state, _, _ := unstructured.NestedString(agent.Object, "status", "debugInfo", "state")
	if state == agentUnbindingState || state == agentKnownUnboundState {
		return false
	}
	conditions, _, _ := unstructured.NestedSlice(agent.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]interface{})
		if ok && condition["type"] == "Installed" {
			return condition["status"] == "False" && condition["reason"] == eventReasonInstallationFailed
		}
	}
	return false
}

// matchAndBindAgents correlates unbound Agents to BMIs by MAC and prepares them for CAP-Agent.
// It requires a unique unbound compatible candidate in both directions before patching: an
// Agent matching several workers and several Agents matching one worker are both ambiguous and
// are left untouched. Incompatible candidates return an error so the blocker is observable.
// Returns the number of workers moved to Binding.
func (r *Reconciler) matchAndBindAgents(
	ctx context.Context, co *v1alpha1.ClusterOrder,
	agents *unstructured.UnstructuredList, workers []v1alpha1.WorkerStatus, macs MACResolver,
) (int, error) {
	log := ctrllog.FromContext(ctx)
	associations := matchUnboundAgents(ctx, co, agents.Items, workers, macs)
	bound := 0
	for i := range workers {
		w := &workers[i]
		association, ok := associations[w.Name]
		if !ok || association.state == agentAbsent {
			continue
		}
		if err := association.err(); err != nil {
			return bound, err
		}
		if association.state == agentAmbiguous {
			log.Info("ambiguous Agent association, skipping bind", "worker", w.Name, "reason", association.reason)
			continue
		}
		if err := r.bindAgent(ctx, co, association.agent, w); err != nil {
			return bound, err
		}
		w.Phase = workerPhaseBinding
		observeCorrelationDuration(tenantOf(co), *w)
		log.Info("agent correlated", "agent", association.agent.GetName(), "worker", w.Name)
		r.recorder.Eventf(co, nil, corev1.EventTypeNormal, eventReasonAgentCorrelated, "CorrelateAgent",
			"agent %s correlated to worker %s", association.agent.GetName(), w.Name)
		bound++
	}
	return bound, nil
}

// bindAgent approves and labels an Agent for CAP-Agent to claim. CAP-Agent
// selects unbound Agents and sets the ClusterDeployment reference together with
// the Ignition settings.
func (r *Reconciler) bindAgent(
	ctx context.Context, co *v1alpha1.ClusterOrder,
	agent *unstructured.Unstructured, worker *v1alpha1.WorkerStatus,
) error {
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	latest := &unstructured.Unstructured{}
	latest.SetGroupVersionKind(agentGVK)
	if err := reader.Get(ctx, client.ObjectKeyFromObject(agent), latest); err != nil {
		return err
	}
	if latest.GetUID() != agent.GetUID() {
		return errWorkerObservationChanged
	}
	if err := verifyAgentBinding(latest, co, worker); err != nil {
		return err
	}
	// CAP-Agent may have claimed the established worker since our discovery
	// snapshot. Its deployment/ignition binding is authoritative; do not undo it.
	if isCAPAgentWorkerBinding(latest, co, worker.Name) {
		return nil
	}
	base := latest.DeepCopy()

	if err := unstructured.SetNestedField(latest.Object, true, "spec", "approved"); err != nil {
		return fmt.Errorf("setting agent approved: %w", err)
	}

	labels := latest.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	workerName := ""
	if worker != nil {
		workerName = worker.Name
		labels[agentNodeSetLabel] = worker.NodeSet
		if worker.InstanceType != "" {
			labels[agentInstanceTypeLabel] = worker.InstanceType
		}
	}
	labels[workerNameLabel] = workerName
	labels[agentBareMetalRoleLabel] = "true"
	labels[clusterOrderLabel] = co.Name
	labels["osac.openshift.io/clusterorder"] = co.Name
	latest.SetLabels(labels)

	return r.Patch(ctx, latest, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// verifyAgentBinding prevents reassigning an Agent, including when its binding
// changed after the reconcile snapshot or during an optimistic-lock conflict.
func verifyAgentBinding(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) error {
	if worker == nil {
		return fmt.Errorf("agent %s has no eligible worker in the cluster namespace", agent.GetName())
	}
	return agentBindingConflict(agent, co, worker.Name)
}

// agentBindingConflict reports why an Agent may not be associated with the named worker, or nil
// when the ownership/binding contract permits it. Observation, late binding and cleanup share it
// so every consumer applies the same namespace, cluster and binding scope rules.
func agentBindingConflict(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, workerName string) error {
	if agent.GetNamespace() != co.Namespace {
		return fmt.Errorf("agent %s is outside cluster namespace %s", agent.GetName(), co.Namespace)
	}
	labels := agent.GetLabels()
	for _, key := range []string{clusterOrderLabel, "osac.openshift.io/clusterorder"} {
		if labels[key] != "" && labels[key] != co.Name {
			return fmt.Errorf("agent %s belongs to another cluster", agent.GetName())
		}
	}
	if labels[workerNameLabel] != "" && labels[workerNameLabel] != workerName {
		return fmt.Errorf("agent %s belongs to another worker", agent.GetName())
	}
	name, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	namespace, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	if (name != "" && name != co.Name) || (namespace != "" && namespace != co.Namespace) {
		if !isCAPAgentWorkerBinding(agent, co, workerName) {
			return fmt.Errorf("agent %s is bound to another cluster deployment", agent.GetName())
		}
	}
	return nil
}

// isCAPAgentWorkerBinding recognizes the exact HyperShift handoff of an already
// OSAC-associated worker. CAP-Agent's ClusterDeployment has the HostedCluster's
// name and lives in its hosted-control-plane namespace, not the Agent namespace.
// A reference alone is never ownership evidence for initial MAC discovery.
func isCAPAgentWorkerBinding(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, workerName string) bool {
	ref := co.Status.ClusterReference
	if ref == nil || ref.Namespace == "" || ref.HostedClusterName == "" || workerName == "" {
		return false
	}
	labels := agent.GetLabels()
	if labels[workerNameLabel] != workerName ||
		(labels[clusterOrderLabel] != co.Name && labels["osac.openshift.io/clusterorder"] != co.Name) {
		return false
	}
	name, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	namespace, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	return name == ref.HostedClusterName && namespace == ref.Namespace+"-"+ref.HostedClusterName
}

// checkAgentRegistrationTimeout transitions workers stuck in WaitingForAgent past the timeout
// to Failed with reason AgentRegistrationTimeout. The clock is the durable per-attempt origin,
// never the parent ClusterOrder age or an unrelated failure timestamp. Emitting a VM worker or
// an ID-less reservation is not eligible, so it is never timed out. now is captured at the
// orchestration boundary and passed in for deterministic policy evaluation.
func (r *Reconciler) checkAgentRegistrationTimeout(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, now time.Time,
) []v1alpha1.WorkerStatus {
	log := ctrllog.FromContext(ctx)

	for i := range workers {
		w := &workers[i]
		if !eligibleForAgentObservation(*w) || w.Phase != workerPhaseWaitingForAgent || w.AttemptStartedAt == nil {
			continue
		}
		if now.Sub(w.AttemptStartedAt.Time) < agentRegistrationTimeout {
			continue
		}
		w.Phase = workerPhaseFailed
		w.LastFailureReason = eventReasonAgentRegistrationTimeout
		w.LastFailureMessage = fmt.Sprintf("no agent registered within %s", agentRegistrationTimeout)
		failTime := metav1.NewTime(now)
		w.LastFailureTime = &failTime
		observeProvisioningFailure(tenantOf(co), *w)
		log.Info("agent registration timeout", "worker", w.Name)
		r.recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonAgentRegistrationTimeout, "CheckTimeout",
			"worker %s: no agent registered within %s", w.Name, agentRegistrationTimeout)
	}
	return workers
}
