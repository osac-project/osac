// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/assistedservice"
	"github.com/osac-project/osac/osac-operator/internal/controller/registryprobe"
)

const (
	agentInstallAPIVersion = assistedservice.AgentInstallAPIVersion

	agentBareMetalRoleLabel = "agentBareMetal"
	workerNameLabel         = "osac.openshift.io/worker-name"
	infraEnvAgentLabel      = "infraenvs.agent-install.openshift.io"
	agentInstanceTypeLabel  = "osac.openshift.io/instance_type"
	agentNodeSetLabel       = "osac.openshift.io/node-set"
	agentUIDAnnotation      = "osac.openshift.io/agent-uid"

	agentRegistrationTimeout = 30 * time.Minute
	// A CaaS worker must not wait forever when network evidence never becomes
	// observable. This safety cap is longer than the normal registration window;
	// once prerequisites are observed, RegistrationDeadline remains authoritative.
	agentPrerequisiteTimeout = 2 * agentRegistrationTimeout
	agentRequeueInterval     = 30 * time.Second

	// registrationReasonPrerequisitesNotObservable reports a worker that kept its
	// host because its prerequisites never became observable before the cap.
	registrationReasonPrerequisitesNotObservable = "PrerequisitesNotObservable"
	// registrationReasonBindingPrerequisitePrefix prefixes the gate that keeps an
	// observed Agent unbound.
	registrationReasonBindingPrerequisitePrefix = "BindingPrerequisiteUnmet:"

	eventReasonAgentCorrelated           = "AgentCorrelated"
	eventReasonAgentRegistrationTimeout  = "AgentRegistrationTimeout"
	eventReasonRegistryAccessFailed      = "RegistryAccessFailed"
	eventReasonRegistryAccessTimeout     = "RegistryAccessTimeout"
	eventReasonWorkerRegistrationStalled = "WorkerRegistrationStalled"
	eventReasonWorkerReady               = "WorkerReady"
)

var errAgentLeaseChanged = errors.New("agent lease changed before binding")

var agentGVK = schema.GroupVersionKind{
	Group: assistedservice.AgentInstallAPIGroup, Version: agentInstallAPIVersion, Kind: "Agent",
}

// reconcileObservedAgents performs Agent actions against the invocation snapshot:
// it matches and binds unbound Agents, then enforces the registration timeout.
// Phase projection already happened once in observeExistingWorkers; this stage
// never re-derives phases from the Agent list, and after a bind or delete it
// leaves further observation to the next explicit invocation. Status persistence
// remains in the caller.
func (r *Reconciler) reconcileObservedAgents(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, o *workerObservation,
) ([]v1alpha1.WorkerStatus, ctrl.Result, error) {
	workers = append([]v1alpha1.WorkerStatus(nil), workers...)
	if o.networkAttachmentListErr != nil {
		// Agent correlation and approval consume the complete attachment index.
		// Keep them fail-closed, but still apply the stored durable deadline.
		workers = r.checkAgentRegistrationTimeout(ctx, co, workers, o, time.Now())
		return workers, ctrl.Result{}, o.networkAttachmentListErr
	}
	var proofErr error
	expiryChanged := false
	if co.Spec.SupportsAutomaticCaaSEndpoints {
		changed := false
		workers, changed, proofErr = r.extendRegistrationDeadlines(ctx, co, workers, o)
		if proofErr != nil {
			// Apply the stored bounds without an extension, so a persistent read
			// failure cannot postpone the replacement decision or hide a stall.
			// Agent matching still runs below: a failed proof read for one worker
			// must not stop another worker's unambiguous Agent from binding.
			var expired bool
			workers, expired = r.expireWaitingWorkers(ctx, co, workers, o)
			expiryChanged = expired
			changed = changed || expired
			if changed {
				ctrllog.FromContext(ctx).Info(
					"worker network proof failed; persisted progress before retry", "error", proofErr)
			}
		}
		if changed {
			return workers, workerBoundaryRequeue(), nil
		}
	}
	// Apply the bounds before considering a newly arrived Agent, so a worker
	// that has to be replaced is not bound in the same pass. A CaaS worker whose
	// host presented an Agent is stalled rather than replaced, and its late
	// registration stays eligible for approval below.
	var expired bool
	workers, expired = r.expireWaitingWorkers(ctx, co, workers, o)
	expiryChanged = expiryChanged || expired
	if o.agents != nil {
		beforeBind := append([]v1alpha1.WorkerStatus(nil), workers...)
		if _, err := r.matchAndBindAgents(ctx, co, o.agents, workers, r.workerMACResolver(o), o); err != nil {
			if expiryChanged || !workerSlicesEqual(beforeBind, workers) {
				return workers, workerBoundaryRequeue(), nil
			}
			if proofErr != nil {
				return nil, ctrl.Result{}, errors.Join(proofErr, err)
			}
			return nil, ctrl.Result{}, err
		}
		if !workerSlicesEqual(beforeBind, workers) {
			return workers, workerBoundaryRequeue(), nil
		}
	}
	workers, expired = r.expireWaitingWorkers(ctx, co, workers, o)
	expiryChanged = expiryChanged || expired

	if proofErr != nil {
		if expiryChanged {
			// Expiry in this pass must reach the status write; surface the read
			// failure on the next invocation instead.
			ctrllog.FromContext(ctx).Info(
				"worker network proof failed; persisted progress before retry", "error", proofErr)
			return workers, workerBoundaryRequeue(), nil
		}
		// Nothing durable was recorded in this pass: surface the read failure so
		// the reconcile is retried instead of silently reporting success.
		return workers, ctrl.Result{}, proofErr
	}
	if countWorkersInPhase(workers, workerPhaseWaitingForAgent) > 0 {
		return workers, ctrl.Result{RequeueAfter: agentRequeueInterval}, nil
	}
	return workers, ctrl.Result{}, nil
}

// extendRegistrationDeadlines starts the registration clock from currently
// observed network prerequisites and records the resulting deadline on every
// waiting worker. A proof read failure is returned alongside the workers so the
// caller can still enforce stored deadlines instead of suspending expiry.
func (r *Reconciler) extendRegistrationDeadlines(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, o *workerObservation,
) ([]v1alpha1.WorkerStatus, bool, error) {
	managementReady, managementOK := workerManagementPublicationReady(co)
	var apiRecordsTime *time.Time
	if r.NetworkingProvisioningEnabled && workerAPIRecordsPublished(co) {
		published := co.Status.APIDNSRecordsPublishedTime.Time
		apiRecordsTime = &published
	}
	changed := false
	var firstProofErr error
	for i := range workers {
		w := &workers[i]
		if !eligibleForAgentObservation(*w) || w.Phase != workerPhaseWaitingForAgent ||
			w.BareMetalInstance.ID == "" || !managementOK {
			continue
		}
		proof, ready, err := r.workerNetworkProof(ctx, co, *w, o)
		if err != nil {
			if firstProofErr == nil {
				firstProofErr = err
			}
			continue
		}
		if !ready {
			continue
		}
		deadline := registrationDeadline(*w, proof, managementReady, apiRecordsTime,
			r.NetworkingProvisioningEnabled)
		if deadline != nil && (w.RegistrationDeadline == nil || deadline.After(w.RegistrationDeadline.Time)) {
			w.RegistrationDeadline = deadline
			changed = true
		}
	}
	return workers, changed, firstProofErr
}

// expireWaitingWorkers applies the registration bounds and reports whether any
// waiting worker changed. The comparison snapshot lives here so a bound transition
// is still persisted when a later stage of the pass fails.
func (r *Reconciler) expireWaitingWorkers(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, o *workerObservation,
) ([]v1alpha1.WorkerStatus, bool) {
	before := append([]v1alpha1.WorkerStatus(nil), workers...)
	workers = r.checkAgentRegistrationTimeout(ctx, co, workers, o, time.Now())
	return workers, !workerSlicesEqual(before, workers)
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

// matchAndBindAgents correlates unbound Agents to BMIs by MAC and performs late binding.
// It requires a unique unbound compatible candidate in both directions before patching: an
// Agent matching several workers and several Agents matching one worker are both ambiguous and
// bind nothing. Incompatible candidates are returned as an error so the blocker is observable.
// Returns the number of newly bound workers.
func (r *Reconciler) matchAndBindAgents(
	ctx context.Context, co *v1alpha1.ClusterOrder,
	agents *unstructured.UnstructuredList, workers []v1alpha1.WorkerStatus, macs MACResolver,
	o *workerObservation,
) (int, error) {
	log := ctrllog.FromContext(ctx)
	associations := matchUnboundAgents(ctx, co, agents.Items, workers, macs)
	bound := 0
	var firstErr error
	recordError := func(worker string, err error) {
		if firstErr == nil {
			firstErr = err
		}
		log.Info("skipping worker after Agent binding error; continuing with other workers",
			"worker", worker, "error", err)
	}
	for i := range workers {
		w := &workers[i]
		association, ok := associations[w.Name]
		if !ok || association.state == agentAbsent {
			continue
		}
		if err := association.err(); err != nil {
			recordError(w.Name, err)
			continue
		}
		if association.state == agentAmbiguous {
			log.Info("ambiguous Agent association, skipping bind", "worker", w.Name, "reason", association.reason)
			continue
		}
		if co.Spec.SupportsAutomaticCaaSEndpoints {
			ready, err := r.caasAgentReadyForBinding(ctx, co, w, association.agent, o)
			if err != nil {
				if w.Phase == workerPhaseFailed && w.LastFailureReason == eventReasonRegistryAccessFailed {
					// The terminal probe result is already recorded on the worker.
					// Persist that transition before retrying guest-side cleanup.
					log.Info("deferring registry probe cleanup after terminal failure", "worker", w.Name)
					continue
				}
				recordError(w.Name, err)
				continue
			}
			if !ready {
				continue
			}
		}
		if co.Spec.SupportsAutomaticCaaSEndpoints && w.Agent == nil {
			// The correlation snapshot may be stale by the time status is
			// persisted. Re-read the candidate before recording its first UID so
			// an Agent that began deletion in that window cannot fence a healthy
			// replacement.
			latest := &unstructured.Unstructured{}
			latest.SetGroupVersionKind(agentGVK)
			reader := r.apiReader
			if reader == nil {
				reader = r.Client
			}
			if err := reader.Get(ctx, client.ObjectKeyFromObject(association.agent), latest); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				// One candidate's read failure must not stop other workers from
				// recording their Agent identity in this pass.
				recordError(w.Name, err)
				continue
			}
			if latest.GetUID() != association.agent.GetUID() || !latest.GetDeletionTimestamp().IsZero() {
				continue
			}
			// The re-read confirms identity and liveness only. A candidate that
			// gained a conflicting worker label or deployment reference after it
			// matched must not be pinned as the worker's identity: the later bind
			// rejects it, but the recorded UID would keep the real Agent out until
			// the registration deadline.
			if err := verifyAgentBinding(latest, co, w); err != nil {
				continue
			}
			uid := string(latest.GetUID())
			if uid == "" {
				return bound, fmt.Errorf("agent %s has no UID for durable worker correlation", association.agent.GetName())
			}
			w.Agent = &v1alpha1.WorkerAgentReference{Name: latest.GetName(), UID: uid}
			continue
		}
		if w.Agent != nil && (w.Agent.Name != association.agent.GetName() || w.Agent.UID != string(association.agent.GetUID())) {
			log.Info("recorded Agent identity differs from candidate; skipping bind",
				"worker", w.Name, "recordedAgent", w.Agent.Name, "candidateAgent", association.agent.GetName())
			continue
		}
		if err := r.bindAgent(ctx, co, association.agent, w, o); err != nil {
			if errors.Is(err, errAgentLeaseChanged) {
				log.Info("Agent lease changed before binding, waiting for a fresh observation",
					"agent", association.agent.GetName(), "worker", w.Name)
				continue
			}
			if errors.Is(err, errWorkerObservationChanged) {
				return bound, err
			}
			recordError(w.Name, err)
			continue
		}
		w.Phase = workerPhaseBinding
		observeCorrelationDuration(tenantOf(co), *w)
		log.Info("agent correlated", "agent", association.agent.GetName(), "worker", w.Name)
		r.recorder.Eventf(co, nil, corev1.EventTypeNormal, eventReasonAgentCorrelated, "CorrelateAgent",
			"agent %s correlated to worker %s", association.agent.GetName(), w.Name)
		bound++
	}
	return bound, firstErr
}

func (r *Reconciler) caasAgentReadyForBinding(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus,
	agent *unstructured.Unstructured, observation *workerObservation,
) (bool, error) {
	log := ctrllog.FromContext(ctx)
	_, managementReady := workerManagementPublicationReady(co)
	if !managementReady || (r.NetworkingProvisioningEnabled && !workerAPIRecordsPublished(co)) {
		return false, nil
	}
	proof, networkReady, err := r.workerNetworkProof(ctx, co, *worker, observation)
	if err != nil {
		return false, err
	}
	if !networkReady || !proof.bmiReady {
		return false, nil
	}
	if r.NetworkingProvisioningEnabled &&
		(!proof.bindingReady || !agentMatchesWorkerLease(agent, proof.mac, proof.leaseAddress)) {
		return false, nil
	}
	if r.WorkerNetworkConfigGate {
		ready, err := r.workerNetworkConfigReady(ctx, co, agent)
		if err != nil {
			return false, err
		}
		if !ready {
			log.Info("waiting for MAC-driven worker NMStateConfig before Agent approval",
				"worker", worker.Name, "agent", agent.GetName())
			return false, nil
		}
	}
	if r.NetworkingProvisioningEnabled && worker.RegistryProbePrepared {
		image := registryprobe.Image(co, worker)
		if image == "" {
			return false, fmt.Errorf("ClusterOrder has no ClusterVersion release image for worker %s registry probe", worker.Name)
		}
		registryReady, err := r.registryProbes().ReconcileResult(ctx, co, worker, image)
		if err != nil {
			return false, err
		}
		if !registryReady {
			return false, nil
		}
	}
	return true, nil
}

var nmStateConfigListGVK = schema.GroupVersionKind{
	Group: assistedservice.AgentInstallAPIGroup, Version: agentInstallAPIVersion, Kind: "NMStateConfigList",
}

func (r *Reconciler) workerNetworkConfigReady(
	ctx context.Context, co *v1alpha1.ClusterOrder, agent *unstructured.Unstructured,
) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(nmStateConfigListGVK)
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	err := reader.List(ctx, list, client.InNamespace(co.Namespace), client.MatchingLabels{
		legacyClusterOrderLabel: co.Name,
	})
	if err != nil {
		// Older installations may not have the NMStateConfig CRD. Preserve the
		// legacy approval path there; CaaS deployments install the CRD and use
		// the gate.
		if meta.IsNoMatchError(err) {
			return true, nil
		}
		return false, err
	}
	wanted := co.Name + "-" + agent.GetName() + "-network"
	if agent.GetUID() == "" {
		return false, nil
	}
	for i := range list.Items {
		if list.Items[i].GetName() == wanted &&
			list.Items[i].GetDeletionTimestamp().IsZero() &&
			list.Items[i].GetAnnotations()[agentUIDAnnotation] == string(agent.GetUID()) {
			return true, nil
		}
	}
	return false, nil
}

// bindAgent approves and labels an Agent for CAP-Agent to claim. CAP-Agent
// selects unbound Agents and sets the ClusterDeployment reference together with
// the Ignition settings.
func (r *Reconciler) bindAgent(
	ctx context.Context, co *v1alpha1.ClusterOrder,
	agent *unstructured.Unstructured, worker *v1alpha1.WorkerStatus,
	observations ...*workerObservation,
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
	// The unstructured client may not preserve the GVK on the object returned
	// by an authoritative read. Restore it before Patch so clients and tests
	// that route Agent writes by GVK observe the same identity as the read.
	latest.SetGroupVersionKind(agentGVK)
	if latest.GetUID() != agent.GetUID() {
		return errWorkerObservationChanged
	}
	if err := verifyAgentBinding(latest, co, worker); err != nil {
		return err
	}
	if !latest.GetDeletionTimestamp().IsZero() {
		return errAgentLeaseChanged
	}
	if co.Spec.SupportsAutomaticCaaSEndpoints && r.NetworkingProvisioningEnabled && len(observations) > 0 {
		var proof workerNetworkProof
		var ready bool
		var err error
		if r.fulfillment == nil || r.apiReader == nil {
			proof, ready, err = r.workerNetworkProof(ctx, co, *worker, observations[0])
		} else {
			proof, ready, err = r.freshWorkerNetworkProof(ctx, co, *worker)
		}
		if err != nil {
			return err
		}
		if !ready || !proof.bmiReady || !proof.bindingReady ||
			!agentMatchesWorkerLease(latest, proof.mac, proof.leaseAddress) {
			return errAgentLeaseChanged
		}
	}
	// A CaaS worker past its bound keeps its host when an Agent was observed, so a
	// late registration must still be approved. The bound decides replacement, not
	// approval; only the legacy single-window path refuses it here.
	if !co.Spec.SupportsAutomaticCaaSEndpoints && worker != nil && worker.RegistrationDeadline != nil &&
		!time.Now().Before(worker.RegistrationDeadline.Time) {
		return errAgentLeaseChanged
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
	labels[agentBareMetalRoleLabel] = literalTrue
	labels[clusterOrderLabel] = co.Name
	labels[legacyClusterOrderLabel] = co.Name
	latest.SetLabels(labels)

	return r.Patch(ctx, latest, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// verifyAgentBinding prevents reassigning an Agent, including when its binding
// changed after the reconcile snapshot or during an optimistic-lock conflict.
func verifyAgentBinding(agent *unstructured.Unstructured, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) error {
	if worker == nil {
		return fmt.Errorf("agent %s has no eligible worker in the cluster namespace", agent.GetName())
	}
	if worker.Agent != nil && (worker.Agent.Name != agent.GetName() || worker.Agent.UID != string(agent.GetUID())) {
		return fmt.Errorf("agent %s does not match the recorded Agent identity for worker %s", agent.GetName(), worker.Name)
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
	for _, key := range []string{clusterOrderLabel, legacyClusterOrderLabel} {
		if labels[key] != "" && labels[key] != co.Name {
			return fmt.Errorf("agent %s belongs to another cluster", agent.GetName())
		}
	}
	if labels[workerNameLabel] != "" && labels[workerNameLabel] != workerName {
		return fmt.Errorf("agent %s belongs to another worker", agent.GetName())
	}
	name, _, err := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", jsonNameField)
	if err != nil {
		return fmt.Errorf("agent %s has malformed clusterDeploymentName.name: %w", agent.GetName(), err)
	}
	namespace, _, err := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	if err != nil {
		return fmt.Errorf("agent %s has malformed clusterDeploymentName.namespace: %w", agent.GetName(), err)
	}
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
		(labels[clusterOrderLabel] != co.Name && labels[legacyClusterOrderLabel] != co.Name) {
		return false
	}
	name, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", jsonNameField)
	namespace, _, _ := unstructured.NestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	return name == ref.HostedClusterName && namespace == ref.Namespace+"-"+ref.HostedClusterName
}

// checkAgentRegistrationTimeout applies the registration bounds. A waiting worker
// either loses its host because no Agent was ever observed, or keeps its host and
// reports why it is stalled. Only the first class replaces infrastructure: a new
// host cannot satisfy a binding prerequisite. now is captured at the orchestration
// boundary and passed in for deterministic policy evaluation. Emitting a VM worker
// or an ID-less reservation is not eligible, so it is never bounded.
// A stored RegistrationDeadline is authoritative: it was derived from the observed
// publication prerequisites, so it keeps counting even if they later regress.
func (r *Reconciler) checkAgentRegistrationTimeout(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus,
	o *workerObservation, now time.Time,
) []v1alpha1.WorkerStatus {
	log := ctrllog.FromContext(ctx)
	var associations map[string]agentAssociation
	associationsKnown := false

	for i := range workers {
		w := &workers[i]
		if !eligibleForAgentObservation(*w) || w.Phase != workerPhaseWaitingForAgent {
			clearWorkerStall(w)
			continue
		}
		prerequisitesNeverObservable := false
		var deadline time.Time
		if co.Spec.SupportsAutomaticCaaSEndpoints {
			if w.RegistrationDeadline == nil {
				if w.AttemptStartedAt == nil {
					clearWorkerStall(w)
					continue
				}
				deadline = w.AttemptStartedAt.Add(agentPrerequisiteTimeout)
				prerequisitesNeverObservable = true
			} else {
				deadline = w.RegistrationDeadline.Time
			}
		} else {
			if w.AttemptStartedAt == nil {
				clearWorkerStall(w)
				continue
			}
			deadline = w.AttemptStartedAt.Add(agentRegistrationTimeout)
		}
		if now.Before(deadline) {
			clearWorkerStall(w)
			continue
		}
		observed := w.Agent != nil
		if co.Spec.SupportsAutomaticCaaSEndpoints && !observed {
			if !associationsKnown {
				associations = r.observedAgentAssociations(ctx, co, workers, o)
				associationsKnown = true
			}
			observed = associations[w.Name].state != agentAbsent
		}
		if co.Spec.SupportsAutomaticCaaSEndpoints && (observed || prerequisitesNeverObservable) {
			reason := registrationReasonPrerequisitesNotObservable
			if observed {
				reason = registrationReasonBindingPrerequisitePrefix +
					bindingPrerequisiteReason(co, *w, associations[w.Name], r.NetworkingProvisioningEnabled)
			}
			r.markWorkerRegistrationStalled(ctx, co, w, reason, now)
			continue
		}
		w.Phase = workerPhaseFailed
		clearWorkerStall(w)
		w.LastFailureReason = eventReasonAgentRegistrationTimeout
		w.LastFailureMessage = fmt.Sprintf("no agent registered within %s", agentRegistrationTimeout)
		if r.NetworkingProvisioningEnabled && w.RegistryAccessReady != nil && w.RegistryAccessReady.Status == metav1.ConditionFalse &&
			w.RegistryAccessReady.Reason == "ProbePending" {
			w.LastFailureReason = eventReasonRegistryAccessTimeout
			w.LastFailureMessage = fmt.Sprintf("worker registry probe result was unavailable before timeout: %s",
				w.RegistryAccessReady.Message)
		}
		failTime := metav1.NewTime(now)
		w.LastFailureTime = &failTime
		observeProvisioningFailure(tenantOf(co), *w)
		log.Info("worker registration gate timed out", "worker", w.Name, "reason", w.LastFailureReason)
		if r.recorder != nil {
			r.recorder.Eventf(co, nil, corev1.EventTypeWarning, w.LastFailureReason, "CheckTimeout",
				"worker %s: %s", w.Name, w.LastFailureMessage)
		}
	}
	return workers
}

// observedAgentAssociations reports every waiting worker whose Agent was part of
// the current observation. A unique MAC candidate that cannot bind yet, an
// established worker label and an already recorded identity all mean the host
// presented itself, so the reservation must be kept.
func (r *Reconciler) observedAgentAssociations(
	ctx context.Context, co *v1alpha1.ClusterOrder, workers []v1alpha1.WorkerStatus, o *workerObservation,
) map[string]agentAssociation {
	if o == nil || o.agents == nil {
		return nil
	}
	associations := matchUnboundAgents(ctx, co, o.agents.Items, workers, r.workerMACResolver(o))
	for i := range workers {
		w := &workers[i]
		if associations[w.Name].state != agentAbsent {
			continue
		}
		if established := associateEstablishedAgent(o.agents.Items, co, w.Name); established.state != agentAbsent {
			associations[w.Name] = established
		}
	}
	return associations
}

// bindingPrerequisiteReason names the gate that keeps an observed Agent unbound.
// It reads only the current association and durable ClusterOrder and worker
// status, so reporting a stall never depends on another external read.
func bindingPrerequisiteReason(
	co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus, association agentAssociation, networkingEnabled bool,
) string {
	switch association.state {
	case agentAmbiguous:
		return "AgentAssociationAmbiguous"
	case agentInvalid:
		return "AgentAssociationInvalid"
	}
	if _, ready := workerManagementPublicationReady(co); !ready {
		return "ManagementPublicationPending"
	}
	if networkingEnabled && !workerAPIRecordsPublished(co) {
		return "APIDNSRecordsPending"
	}
	if networkingEnabled && w.RegistryProbePrepared {
		if w.RegistryAccessReady == nil || w.RegistryAccessReady.Status != metav1.ConditionTrue {
			return "RegistryProbePending"
		}
	}
	if w.Agent != nil {
		// The identity was recorded only after the gates passed, so the remaining
		// blocker is the Agent itself installing or reporting readiness.
		return "AgentNotInstalled"
	}
	if networkingEnabled {
		return "NetworkProofPending"
	}
	return "AgentApprovalPending"
}

// markWorkerRegistrationStalled records a worker that exceeded its bound while
// keeping its host. The reason and its start are durable, so the WorkersStalled
// condition is rebuilt without an Agent observation, and the warning event is
// emitted once per attempt and distinct reason.
func (r *Reconciler) markWorkerRegistrationStalled(
	ctx context.Context, co *v1alpha1.ClusterOrder, w *v1alpha1.WorkerStatus, reason string, now time.Time,
) {
	if w.StalledSince == nil {
		stalled := metav1.NewTime(now)
		w.StalledSince = &stalled
	}
	if w.StallReason == reason {
		return
	}
	w.StallReason = reason
	ctrllog.FromContext(ctx).Info("worker registration bound exceeded; keeping the reserved host",
		"worker", w.Name, "reason", reason)
	if r.recorder != nil {
		r.recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonWorkerRegistrationStalled, "CheckTimeout",
			"worker %s is stalled and keeps its host: %s", w.Name, reason)
	}
}

// clearWorkerStall removes a stall report once the worker left the bound state,
// for example because it bound after the bound elapsed.
func clearWorkerStall(w *v1alpha1.WorkerStatus) {
	w.StallReason = ""
	w.StalledSince = nil
}
