// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const eventReasonWorkerCreated = "WorkerCreated"

const maxInlineUserDataBytes = 64 * 1024

// eventReasonBMICreateRejected is both the rejection checkpoint's failure
// reason and its warning-event reason, mirroring the registration-timeout
// reason's dual use.
const eventReasonBMICreateRejected = "BMICreateRejected"

// reconcileWorkerLifecycle performs the existing-worker lifecycle work that
// needs no creation inputs: retirement intent and failed incarnation cleanup. A
// durable status write ends the invocation at its own boundary. Pending
// provider cleanup is not a global gate: it is reported through the final
// scheduling decision so teardown, Agent binding and NodePool replicas still
// converge.
func (r *Reconciler) reconcileWorkerLifecycle(
	ctx context.Context, co *v1alpha1.ClusterOrder, tenant string,
) (ctrl.Result, error) {
	// The observation belongs to the original snapshot and must not absorb new
	// slots. First reject changes to the worker plan, then refresh the object
	// itself so status-only patches made earlier in this invocation (for example,
	// the InfraEnv UID annotation) do not leave the next optimistic patch stale.
	expected := co.DeepCopy()
	if err := r.checkCurrentCapacityPlan(ctx, expected); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.readAuthoritativeOrder(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	if !sameCapacityPlan(expected, co) {
		return ctrl.Result{}, errWorkerObservationChanged
	}
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	// Persist retirement before retry cleanup, so failed excess slots cannot
	// schedule replacements and every destructive action has durable intent.
	plan := planWorkerSlots(co)
	retiring := r.handleScaleDown(ctx, co, plan.selected, plan.excess)
	if !workerStatusesEqual(co.Status.Workers, retiring) {
		if err := r.updateWorkerStatus(ctx, co, retiring); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}
	beforeProbeCleanup := co.DeepCopy()
	if err := r.cleanupRetiringWorkerRegistryProbes(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	if !workerSlicesEqual(beforeProbeCleanup.Status.Workers, co.Status.Workers) {
		if err := r.updateWorkerStatus(ctx, beforeProbeCleanup, co.Status.Workers); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}
	failed := co.DeepCopy()
	if err := r.handleFailedWorkers(ctx, failed); err != nil {
		// Publish failure summaries without advancing to another external action.
		if statusErr := r.updateWorkerStatusWithAgent(ctx, co, failed.Status.Workers); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{}, err
	}
	if !workerSlicesEqual(co.Status.Workers, failed.Status.Workers) {
		if err := r.updateWorkerStatus(ctx, co, failed.Status.Workers); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}
	if hasFailedIncarnations(failed.Status.Workers) {
		// A pending cleanup action is a wait, not a global gate. Publish protected
		// summaries; the caller schedules the bounded cleanup recheck.
		if err := r.updateWorkerStatusWithAgent(ctx, co, co.Status.Workers); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// workerCreationInputs holds the external inputs a BMI create needs. They are
// resolved only after a due slot is selected, so a stable order never fetches
// discovery ignition or resolves disk images on an unrelated event.
type workerCreationInputs struct {
	image    *privatev1.DiskImageReference
	ignition []byte
}

// resolveWorkerCreationInputs resolves the cluster-level inputs for a create from
// the invocation's single InfraEnv observation. A non-zero result is a bounded
// prerequisite wait, for example an InfraEnv whose discovery ignition URL is not
// published yet. Held observation evidence is reported as-is so the caller keeps
// converging prerequisite-free work.
func (r *Reconciler) resolveWorkerCreationInputs(
	ctx context.Context, co *v1alpha1.ClusterOrder, infra infraEnvEvidence,
) (workerCreationInputs, ctrl.Result, error) {
	if infra.err != nil {
		return workerCreationInputs{}, ctrl.Result{}, infra.err
	}
	if infra.object == nil {
		// Authoritative absence was observed and its creation is a separate
		// boundary; this invocation must not resolve inputs against nothing.
		return workerCreationInputs{}, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, nil
	}
	ignition, res, err := r.fetchDiscoveryIgnition(ctx, co, infra.object)
	if err != nil || !res.IsZero() {
		return workerCreationInputs{}, res, err
	}
	image, res, err := r.resolveDiskImage(ctx, co)
	if err != nil || !res.IsZero() {
		return workerCreationInputs{}, res, err
	}
	return workerCreationInputs{image: image, ignition: ignition}, ctrl.Result{}, nil
}

// reconcileWorkerCreation performs the durable reservation and the single
// create/retry for the selected due slot. created reports that a durable
// identity write was persisted, which always ends the invocation. Creation
// inputs are resolved only when a reservation or create is actually due, so a
// stable order never fetches discovery ignition or resolves disk images on an
// unrelated event. A prerequisite wait/error is reported without created so the
// caller can still converge teardown, Agents and NodePool replicas.
func (r *Reconciler) reconcileWorkerCreation(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster, observed *workerObservation, infra infraEnvEvidence,
) (bool, ctrl.Result, error) {
	if co.Spec.SupportsAutomaticCaaSEndpoints &&
		r.NetworkingProvisioningEnabled &&
		(co.Status.ClusterReference == nil || co.Status.APIURL == "" ||
			!apimeta.IsStatusConditionTrue(co.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionManagementPublicationReady))) {
		return false, ctrl.Result{RequeueAfter: agentRequeueInterval}, nil
	}
	initialNodeSet := ""
	if initial, prev := selectDueSlot(co, time.Now()); prev != nil {
		initialNodeSet = initial.NodeSet
	}
	if initialNodeSet == "" && !workerCreationDue(co) {
		res, err := r.refreshWorkerReadiness(ctx, co, infra)
		if err != nil || !res.IsZero() {
			return false, res, err
		}
		// A retry may become due while prerequisite observation is in flight.
		// Do not enter the create path with empty image/ignition inputs; let the
		// next invocation resolve inputs for that newly due attempt.
		if _, due := selectDueSlot(co, time.Now()); due != nil {
			return false, workerBoundaryRequeue(), nil
		}
		res, err = r.reconcileDueWorkerCreationReadiness(ctx, co, cluster, observed)
		return false, res, err
	}
	expected := co.DeepCopy()
	inputs, res, err := r.resolveWorkerCreationInputs(ctx, co, infra)
	// Input resolution can persist prerequisite conditions; refresh before any
	// later optimistic patch, including on the deferred path.
	if refreshErr := r.readAuthoritativeOrder(ctx, co); refreshErr != nil {
		return false, ctrl.Result{}, refreshErr
	}
	if err != nil || !res.IsZero() {
		return false, res, err
	}
	if !sameCapacityPlan(expected, co) {
		return false, ctrl.Result{}, errWorkerObservationChanged
	}
	if current, due := selectDueSlot(co, time.Now()); due != nil &&
		initialNodeSet != "" && current.NodeSet != initialNodeSet {
		return false, workerBoundaryRequeue(), nil
	}
	return r.reconcileDueWorkerCapacity(ctx, co, cluster, inputs, observed)
}

// reconcileDueWorkerCreationReadiness keeps the readiness-only path free of
// external BMI dispatch. A retry can become due at any point after readiness
// observation; it must return to the input-resolving path for every worker
// mode, including BMaaS orders whose image is intentionally optional.
func (r *Reconciler) reconcileDueWorkerCreationReadiness(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	observed *workerObservation,
) (ctrl.Result, error) {
	if _, due := selectDueSlot(co, time.Now()); due != nil {
		return workerBoundaryRequeue(), nil
	}
	return r.reconcileDueWorkerCreation(ctx, co, cluster, workerCreationInputs{}, observed)
}

// refreshWorkerReadiness reports current discovery-ignition evidence for an
// existing worker set when no create needs the bytes, so a published artifact is
// still observed as Ready. It reads the object the invocation already observed
// (never a second lookup) and does not re-fetch a claim that is already True: a
// stable order performs no ignition request for status alone.
func (r *Reconciler) refreshWorkerReadiness(
	ctx context.Context, co *v1alpha1.ClusterOrder, infra infraEnvEvidence,
) (ctrl.Result, error) {
	if infra.err != nil || infra.object == nil {
		return ctrl.Result{}, nil
	}
	if apimeta.IsStatusConditionTrue(co.Status.Conditions, v1alpha1.ConditionInfraEnvReady) {
		return ctrl.Result{}, nil
	}
	if _, res, err := r.fetchDiscoveryIgnition(ctx, co, infra.object); err != nil || !res.IsZero() {
		return res, err
	}
	return ctrl.Result{}, nil
}

// workerCreationDue reports whether the current worker plan still needs a
// durable reservation. It is the reservation counterpart of selectDueSlot: a
// missing slot has no worker yet, so the reservation itself is the due action.
func workerCreationDue(co *v1alpha1.ClusterOrder) bool {
	plan := planWorkerSlots(co)
	for _, missing := range plan.missingByNodeSet {
		if missing > 0 {
			return true
		}
	}
	return false
}

// reconcileDueWorkerCapacity reserves missing slots and then creates at most one
// selected slot using already resolved inputs. A durable reservation is itself a
// status mutation, so it ends the invocation before any external create.
func (r *Reconciler) reconcileDueWorkerCapacity(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	inputs workerCreationInputs, observed *workerObservation,
) (bool, ctrl.Result, error) {
	added, err := r.reserveWorkerSlots(ctx, co)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if added {
		return true, workerBoundaryRequeue(), nil
	}
	nr, prev := selectDueSlot(co, time.Now())
	if prev == nil {
		res, err := r.reconcileDueWorkerCreation(ctx, co, cluster, inputs, observed)
		return false, res, err
	}
	res, err := r.createSelectedWorker(ctx, co, cluster, nr, prev, inputs, observed)
	return true, res, err
}

// reconcileDueWorkerCreation selects the due slot and creates it with already
// resolved inputs. Without a due slot it only revalidates the capacity plan and
// clears a recovered fulfillment-service condition.
func (r *Reconciler) reconcileDueWorkerCreation(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	inputs workerCreationInputs, observed *workerObservation,
) (ctrl.Result, error) {
	nr, prev := selectDueSlot(co, time.Now())
	if prev == nil {
		if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
			return ctrl.Result{}, err
		}
		if apimeta.IsStatusConditionTrue(co.Status.Conditions, v1alpha1.ConditionFulfillmentServiceUnavailable) {
			if err := r.setFulfillmentServiceUnavailable(ctx, co, metav1.ConditionFalse,
				reasonFulfillmentAvailable, "fulfillment service recovered"); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}
	if inputs.image == nil && co.Spec.SupportsAutomaticCaaSEndpoints {
		// A retry can become due after the readiness-only guard ran. Do not
		// dispatch BMI creation without the ClusterVersion image resolved. The
		// CaaS worker path requires the image even when provider networking is
		// disabled (the registry probe is the only networking-specific part).
		return workerBoundaryRequeue(), nil
	}
	return r.createSelectedWorker(ctx, co, cluster, nr, prev, inputs, observed)
}

// selectDueSlot returns the first slot that may create or retry a BMI in
// spec/retention order. Slots waiting for retry and slots that already hold an
// identity are not due. It returns a nil worker when no create is due.
func selectDueSlot(co *v1alpha1.ClusterOrder, now time.Time) (*v1alpha1.NodeRequest, *v1alpha1.WorkerStatus) {
	plan := planWorkerSlots(co)
	for i := range co.Spec.NodeRequests {
		nr := &co.Spec.NodeRequests[i]
		if !nr.IsBareMetal() {
			continue
		}
		for _, prev := range plan.selected {
			if prev.NodeSet != nr.NodeSet || prev.BareMetalInstance.ID != "" ||
				(prev.Phase == workerPhaseFailed &&
					(prev.NextRetryTime == nil || !isRetryDue(prev, now))) {
				continue
			}
			candidate := prev
			return nr, &candidate
		}
	}
	return nil, nil
}

// createSelectedWorker performs the single durable create/retry for an already
// selected slot and persists its identity before returning. It is the only stage
// that consumes image and ignition bytes.
func (r *Reconciler) createSelectedWorker(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	nr *v1alpha1.NodeRequest, prev *v1alpha1.WorkerStatus,
	inputs workerCreationInputs, observed *workerObservation,
) (ctrl.Result, error) {
	_, res, err := r.resolveNodeSetInstanceType(ctx, co, nr.BareMetal.InstanceType)
	if err != nil || !res.IsZero() {
		return res, err
	}
	if na := co.Spec.NetworkAttachment; na != nil && na.SubnetRef != "" && nr.FabricInterface == "" {
		return ctrl.Result{}, fmt.Errorf("node request %q has no stored fabric interface for network attachment", nr.NodeSet)
	}
	filter := fmt.Sprintf(`this.metadata.labels["%s"] == "%s"`, clusterOrderLabel, co.Name)
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	ignitionRaw := string(inputs.ignition)
	// Recover a BMI accepted before its Create response or identity checkpoint
	// was observed. Probe preparation must not block name recovery on the guest
	// API; a prepared attempt retains its durable probe identity.
	recovered, err := r.recoverSelectedWorker(ctx, co, cluster, prev, observed)
	if err != nil {
		return ctrl.Result{}, err
	}
	if recovered {
		return workerBoundaryRequeue(), nil
	}
	// Persist the durable attempt origin before the first external Create for this
	// attempt. A lost acknowledgement or lost identity write then recovers the same
	// clock instead of restarting it, and no provider call happens inside this
	// status write.
	if prev.AttemptStartedAt == nil {
		origin := metav1.NewTime(time.Now())
		prev.AttemptStartedAt = &origin
		if err := r.writeSelectedWorker(ctx, co, prev); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}
	wasReserved := prev.BMICreateState == v1alpha1.WorkerBMICreateStateReserved
	createAttemptRecorded := false
	if co.Spec.SupportsAutomaticCaaSEndpoints && r.NetworkingProvisioningEnabled {
		// Probe preparation creates guest-side resources. Move the durable
		// Create journal to Attempted before that side effect so cleanup cannot
		// mistake a probe-bearing slot for an unissued reservation.
		if err := r.recordBMICreateAttempt(ctx, co, prev); err != nil {
			return ctrl.Result{}, err
		}
		createAttemptRecorded = true
		var result ctrl.Result
		var err error
		ignitionRaw, result, err = r.prepareSelectedWorkerRegistryProbe(ctx, co, prev, nr.FabricInterface, ignitionRaw)
		if err != nil || !result.IsZero() {
			return result, err
		}
	}
	if result, err := r.ensureManagementPublicationBeforeCreate(ctx, co); err != nil || !result.IsZero() {
		return result, err
	}
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	// Only this invocation's Reserved -> Attempted transition can be undone
	// by its rejected RPC. A later rejection says nothing about an earlier
	// unknown outcome (including a legacy slot without an explicit journal).
	if !createAttemptRecorded {
		if err := r.recordBMICreateAttempt(ctx, co, prev); err != nil {
			return ctrl.Result{}, err
		}
	}
	if prev.Phase == workerPhaseFailed {
		res, err = r.retryFailedWorker(ctx, co, cluster, nr, prev, inputs.image, ignitionRaw, filter)
	} else {
		var ws v1alpha1.WorkerStatus
		ws, res, err = r.ensureWorkerBMI(ctx, co, cluster, nr, prev.BareMetalInstance.Name, observed,
			inputs.image, ignitionRaw, filter)
		if err == nil && res.IsZero() {
			workerCreated(prev, ws.BareMetalInstance.Name, ws.BareMetalInstance.ID)
		}
	}
	// A definitive rejection is not an invocation error: record it as the
	// worker's failure checkpoint so teardown and the retry machinery converge
	// from durable state instead of an unknown-outcome journal.
	if wasReserved && errors.Is(err, errBMICreateRejected) {
		if recErr := r.recordBMICreateRejection(ctx, co, prev, err); recErr != nil {
			return ctrl.Result{}, recErr
		}
		return workerBoundaryRequeue(), nil
	}
	if err != nil || !res.IsZero() {
		return res, err
	}
	if err := r.writeSelectedWorker(ctx, co, prev); err != nil {
		return ctrl.Result{}, err
	}
	// Observe the external action next time, even if its response was a no-op.
	return workerBoundaryRequeue(), nil
}

// ensureManagementPublicationBeforeCreate re-reads status after probe
// preparation. A status-only publication transition must not authorize an
// Attempted slot to create a BMI after management connectivity was withdrawn.
func (r *Reconciler) ensureManagementPublicationBeforeCreate(
	ctx context.Context, co *v1alpha1.ClusterOrder,
) (ctrl.Result, error) {
	if !co.Spec.SupportsAutomaticCaaSEndpoints || !r.NetworkingProvisioningEnabled {
		return ctrl.Result{}, nil
	}
	latest := &v1alpha1.ClusterOrder{}
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(co), latest); err != nil {
		return ctrl.Result{}, err
	}
	if latest.Generation != co.Generation || !reflect.DeepEqual(latest.Spec, co.Spec) {
		return ctrl.Result{}, errWorkerObservationChanged
	}
	if _, ready := workerManagementPublicationReady(latest); !ready || !workerAPIRecordsPublished(latest) {
		return workerBoundaryRequeue(), nil
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) prepareSelectedWorkerRegistryProbe(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus,
	interfaceName, ignitionRaw string,
) (string, ctrl.Result, error) {
	image := workerRegistryProbeImage(co, worker)
	if image == "" {
		err := fmt.Errorf("ClusterOrder has no ClusterVersion release image for worker registry probe")
		if writeErr := r.recordRegistryProbePreparationFailure(ctx, co, worker, image, err); writeErr != nil {
			return ignitionRaw, ctrl.Result{}, writeErr
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	if worker.RegistryProbeImage == "" {
		worker.RegistryProbeImage = image
	}
	credentials, result, err := r.prepareWorkerRegistryProbe(ctx, co, worker, image, interfaceName)
	if err != nil {
		if writeErr := r.recordRegistryProbePreparationFailure(ctx, co, worker, image, err); writeErr != nil {
			return ignitionRaw, ctrl.Result{}, writeErr
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	if !result.IsZero() {
		return ignitionRaw, result, nil
	}
	pullSecret, err := workerRegistryPullSecret(co)
	if err != nil {
		if writeErr := r.recordRegistryProbePreparationFailure(ctx, co, worker, image, err); writeErr != nil {
			return ignitionRaw, ctrl.Result{}, writeErr
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	ignitionRaw, err = injectWorkerRegistryProbeIgnition(ignitionRaw, credentials, pullSecret)
	if err != nil {
		if writeErr := r.recordRegistryProbePreparationFailure(ctx, co, worker, image, err); writeErr != nil {
			return ignitionRaw, ctrl.Result{}, writeErr
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	if len(ignitionRaw) > maxInlineUserDataBytes {
		err := fmt.Errorf("expanded discovery ignition is %d bytes, exceeding the %d-byte inline user-data limit",
			len(ignitionRaw), maxInlineUserDataBytes)
		if writeErr := r.recordRegistryProbePreparationFailure(ctx, co, worker, image, err); writeErr != nil {
			return ignitionRaw, ctrl.Result{}, writeErr
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	if !worker.RegistryProbePrepared {
		worker.RegistryProbePrepared = true
		if err := r.writeSelectedWorker(ctx, co, worker); err != nil {
			return ignitionRaw, ctrl.Result{}, err
		}
		return ignitionRaw, workerBoundaryRequeue(), nil
	}
	return ignitionRaw, ctrl.Result{}, nil
}

func (r *Reconciler) recordRegistryProbePreparationFailure(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus,
	image string, cause error,
) error {
	// An Attempted Create with no observed BMI has an unknown provider outcome.
	// Keep that reservation active and retry probe preparation; moving it into
	// failed-incarnation cleanup would treat an empty provider lookup as proof
	// that the Create never happened and permanently strand the slot.
	unknownCreate := worker.BMICreateState == v1alpha1.WorkerBMICreateStateAttempted &&
		worker.BareMetalInstance.ID == ""
	if unknownCreate {
		worker.Phase = workerPhaseProvisioning
		worker.RegistryProbePrepared = false
	} else {
		worker.Phase = workerPhaseFailed
		worker.RegistryProbePrepared = true
	}
	worker.RegistryProbeImage = image
	worker.LastFailureReason = eventReasonRegistryProbePreparationFailed
	worker.LastFailureMessage = cause.Error()
	now := metav1.Now()
	worker.LastFailureTime = &now
	// Keep BMICreateState unchanged: an Attempted state records an unknown
	// external Create outcome and must not be re-armed by probe failure.
	worker.NextRetryTime = nil
	return r.writeSelectedWorker(ctx, co, worker)
}

func (r *Reconciler) recoverSelectedWorker(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	worker *v1alpha1.WorkerStatus, observed *workerObservation,
) (bool, error) {
	if worker.BareMetalInstance.ID != "" {
		return false, nil
	}
	bmi, nameErr := observed.exactOwnedName(co, cluster.GetMetadata().GetTenant(), worker.BareMetalInstance.Name)
	if nameErr != nil {
		return false, r.rejectWorkerIdentity(co, nameErr.Error())
	}
	if bmi == nil {
		return false, nil
	}
	if err := checkBMIRecoveryCandidate(bmi); err != nil {
		return false, err
	}
	workerCreated(worker, worker.BareMetalInstance.Name, bmi.GetId())
	if err := r.writeSelectedWorker(ctx, co, worker); err != nil {
		return false, err
	}
	return true, nil
}

// recordBMICreateAttempt fences Create against cancellation on the same
// resourceVersion. If cancellation/retirement wins, this invocation must not
// issue Create. If intent wins, cleanup retains the possibly accepted BMI.
// A crash after the write but before the API call remains an unknown outcome;
// absence cannot be inferred locally, even when a later List is empty.
func (r *Reconciler) recordBMICreateAttempt(ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) error {
	if worker.BMICreateState == v1alpha1.WorkerBMICreateStateAttempted {
		return nil
	}
	next := co.DeepCopy()
	recorded := workerByName(next.Status.Workers, worker.Name)
	if recorded == nil || !reflect.DeepEqual(*recorded, *worker) {
		return errWorkerObservationChanged
	}
	recorded.BMICreateState = v1alpha1.WorkerBMICreateStateAttempted
	if err := r.patchStatusFromBase(ctx, co, next); err != nil {
		return err
	}
	// Require the API response to retain intent: an older CRD may prune the
	// field. A successful HTTP status alone cannot authorize external Create.
	persisted := workerByName(next.Status.Workers, worker.Name)
	if persisted == nil || persisted.BMICreateState != v1alpha1.WorkerBMICreateStateAttempted {
		return fmt.Errorf("BMI Create intent was not persisted for worker %s", worker.Name)
	}
	// Use the patch response, not a new snapshot that could hide retirement.
	*co = *next
	*worker = *persisted
	return nil
}

// recordBMICreateRejection persists a definitive Create rejection as the
// selected worker's failure checkpoint: Phase=Failed with the journal re-armed
// to Reserved — re-arming cleanupWorker's cancellable-reservation proof — and
// NextRetryTime cleared, because handleFailedWorkers owns backoff re-arming.
// One conditional JSON Patch tests the observed UID and complete worker entry
// before replacing only that worker. Unrelated updates and deletion tolerate a
// stale resourceVersion; target drift or object replacement fails atomically.
// No post-Create read or local retry rebases the completed RPC's evidence.
// The warning event and failure metric follow only a verified response.
func (r *Reconciler) recordBMICreateRejection(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus, createErr error,
) error {
	latest := co.DeepCopy()
	index := -1
	for i := range latest.Status.Workers {
		if latest.Status.Workers[i].Name == worker.Name {
			index = i
			break
		}
	}
	if co.UID == "" || index < 0 || !reflect.DeepEqual(latest.Status.Workers[index], *worker) {
		return errWorkerObservationChanged
	}
	setBMICreateRejectionCheckpoint(&latest.Status.Workers[index], createErr)
	if err := r.patchBMICreateRejection(ctx, latest, index, worker); err != nil {
		return err
	}
	// Require the API response to retain the checkpoint: an older CRD may
	// prune the fields. A successful HTTP status alone cannot authorize
	// cleanup to treat the reservation as never-attempted.
	persisted := workerByName(latest.Status.Workers, worker.Name)
	if persisted == nil || persisted.Phase != workerPhaseFailed ||
		persisted.BMICreateState != v1alpha1.WorkerBMICreateStateReserved ||
		persisted.LastFailureReason != eventReasonBMICreateRejected {
		return fmt.Errorf("BMI Create rejection was not persisted for worker %s", worker.Name)
	}
	*co = *latest
	*worker = *persisted
	observeProvisioningFailure(tenantOf(co), *persisted)
	r.recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonBMICreateRejected, "CreateWorker",
		"worker %s: BMI create rejected: %s", worker.Name, createErr)
	return nil
}

// setBMICreateRejectionCheckpoint re-arms only the rejected reservation, leaving
// attempt history intact for handleFailedWorkers to count and schedule retries.
func setBMICreateRejectionCheckpoint(worker *v1alpha1.WorkerStatus, createErr error) {
	now := metav1.Now()
	worker.Phase = workerPhaseFailed
	worker.BMICreateState = v1alpha1.WorkerBMICreateStateReserved
	worker.NextRetryTime = nil
	worker.ReadySince = nil
	worker.LastFailureReason = eventReasonBMICreateRejected
	worker.LastFailureMessage = createErr.Error()
	worker.LastFailureTime = &now
}

// patchBMICreateRejection replaces the checkpoint at index only if the API still
// holds the observed UID and complete expected worker. next receives the patch
// response; the caller must verify it before using it or accounting for success.
func (r *Reconciler) patchBMICreateRejection(
	ctx context.Context, next *v1alpha1.ClusterOrder, index int, expected *v1alpha1.WorkerStatus,
) error {
	type operation struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	path := fmt.Sprintf("/status/workers/%d", index)
	payload, err := json.Marshal([]operation{
		{Op: "test", Path: "/metadata/uid", Value: next.UID},
		{Op: "test", Path: path, Value: expected},
		{Op: "replace", Path: path, Value: next.Status.Workers[index]},
	})
	if err != nil {
		return err
	}
	return r.Status().Patch(ctx, next, client.RawPatch(types.JSONPatchType, payload))
}

// writeSelectedWorker persists one selected slot's status from the invocation's
// authoritative order. It is used for durable identity and attempt-boundary
// writes and keeps optimistic-lock protection.
func (r *Reconciler) writeSelectedWorker(ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) error {
	next := co.DeepCopy()
	for i := range next.Status.Workers {
		if next.Status.Workers[i].Name == worker.Name {
			next.Status.Workers[i] = *worker
			break
		}
	}
	return r.patchStatusFromBase(ctx, co, next)
}

// reserveWorkerSlots allocates opaque names in authoritative status before any
// external create. added reports actual additions in the successful patch, not
// whether a no-op helper was called or another invocation's slots were refreshed.
func (r *Reconciler) reserveWorkerSlots(ctx context.Context, co *v1alpha1.ClusterOrder) (bool, error) {
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return false, err
	}
	if err := validateBareMetalNodeSets(co); err != nil {
		return false, err
	}
	next := co.DeepCopy()
	before := len(next.Status.Workers)
	if err := allocateMissingWorkerSlots(next); err != nil {
		return false, err
	}
	if len(next.Status.Workers) == before {
		return false, nil
	}
	if err := r.patchStatusFromBase(ctx, co, next); err != nil {
		return false, err
	}
	return true, nil
}

// allocateMissingWorkerSlots fills gaps in each NodeSet's desired capacity in status.
// The caller must persist these reservations before creating any external resources.
func allocateMissingWorkerSlots(co *v1alpha1.ClusterOrder) error {
	if err := validateWorkerBMIReferences(co); err != nil {
		return err
	}
	plan := planWorkerSlots(co)
	for _, nr := range co.Spec.NodeRequests {
		if !nr.IsBareMetal() {
			continue
		}
		for range plan.missingByNodeSet[nr.NodeSet] {
			name := uuid.NewString()
			// newWorkerStatus seeds the attempt origin, so the reservation write
			// records the registration clock before any external Create.
			worker := newWorkerStatus(nr.NodeSet, nr.BareMetal.InstanceType, name, "", workerPhaseProvisioning)
			worker.BMICreateState = v1alpha1.WorkerBMICreateStateReserved
			co.Status.Workers = append(co.Status.Workers, worker)
		}
	}
	return nil
}

// ensureWorkerBMI resumes the persisted name, including after a lost Create
// acknowledgement. Ownership and ambiguity checks use the canonical observation
// index instead of duplicating a second name view.
func (r *Reconciler) ensureWorkerBMI(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	nr *v1alpha1.NodeRequest, workerName string,
	observed *workerObservation,
	image *privatev1.DiskImageReference, ignitionRaw, filter string,
) (v1alpha1.WorkerStatus, ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	tenant := cluster.GetMetadata().GetTenant()
	bmi, nameErr := observed.exactOwnedName(co, tenant, workerName)
	if nameErr != nil {
		return v1alpha1.WorkerStatus{}, ctrl.Result{}, r.rejectWorkerIdentity(co, nameErr.Error())
	}
	if bmi != nil {
		if err := checkBMIRecoveryCandidate(bmi); err != nil {
			return v1alpha1.WorkerStatus{}, ctrl.Result{}, err
		}
		log.Info("worker BMI already exists, skipping create", jsonNameField, workerName)
		return newWorkerStatus(nr.NodeSet, nr.BareMetal.InstanceType, workerName, bmi.GetId(), workerPhaseWaitingForAgent), ctrl.Result{}, nil
	}
	bmi, res, err := r.ensureBMI(ctx, co, cluster, *nr, workerName, image, ignitionRaw, filter)
	if err != nil || !res.IsZero() {
		return v1alpha1.WorkerStatus{}, res, err
	}
	log.Info("created BMI", jsonNameField, workerName, "id", bmi.GetId())
	r.recorder.Eventf(co, nil, corev1.EventTypeNormal, eventReasonWorkerCreated, "CreateWorker",
		"worker %s: BMI %s created", workerName, bmi.GetId())
	return newWorkerStatus(nr.NodeSet, nr.BareMetal.InstanceType, workerName, bmi.GetId(), workerPhaseWaitingForAgent), ctrl.Result{}, nil
}

func validateBareMetalNodeSets(co *v1alpha1.ClusterOrder) error {
	seen := make(map[string]bool)
	for i, request := range co.Spec.NodeRequests {
		if !request.IsBareMetal() {
			continue
		}
		if request.BareMetal.InstanceType == "" {
			return fmt.Errorf("spec.nodeRequests[%d].bareMetal.instanceType is required", i)
		}
		if request.NodeSet == "" || seen[request.NodeSet] {
			return fmt.Errorf("spec.nodeRequests[%d].nodeSet must be nonempty and unique", i)
		}
		seen[request.NodeSet] = true
	}
	return nil
}
