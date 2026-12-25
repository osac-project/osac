// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const eventReasonWorkerCreated = "WorkerCreated"

// eventReasonBMICreateRejected is both the rejection checkpoint's failure
// reason and its warning-event reason, mirroring the registration-timeout
// reason's dual use.
const eventReasonBMICreateRejected = "BMICreateRejected"

// reconcileWorkerLifecycle saves worker retirement before external actions.
// A status change ends the pass so later stages read the saved worker plan.
func (r *Reconciler) reconcileWorkerLifecycle(
	ctx context.Context, co *v1alpha1.ClusterOrder,
) (ctrl.Result, error) {
	// Refresh the resource version for the status patch. A changed worker plan
	// requires a new pass.
	expected := co.DeepCopy()
	if err := r.readAuthoritativeOrder(ctx, co); err != nil {
		return ctrl.Result{}, err
	}
	if !sameCapacityPlan(expected, co) {
		return ctrl.Result{}, errWorkerObservationChanged
	}
	if err := ValidateNodeSets(co); err != nil {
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
	return ctrl.Result{}, nil
}

// workerCreationInputs holds the ClusterVersion disk-image reference and the
// InfraEnv's discovery Ignition for an instance Create.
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

// reconcileWorkerCreation reserves, creates or retries the next due worker.
// A true first result ends the pass. A false result permits cleanup of
// other workers, even when an error is returned.
func (r *Reconciler) reconcileWorkerCreation(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster, observed *workerObservation, infra infraEnvEvidence, infraWait ctrl.Result,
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
			return errors.Is(err, errWorkerStatusUpdateFailed), res, err
		}
		// A retry becoming due during refresh needs a fresh pass to resolve its inputs.
		if err := r.reconcileIdleWorkerCapacity(ctx, co); err != nil {
			return true, ctrl.Result{}, err
		}
		return false, infraWait, nil
	}
	if !infraWait.IsZero() {
		return false, infraWait, nil
	}
	// Resolve boot data only for a due reservation or Create.
	expected := co.DeepCopy()
	inputs, res, err := r.resolveWorkerCreationInputs(ctx, co, infra)
	// Input resolution can persist prerequisite conditions; refresh before any
	// later optimistic patch, including on the deferred path.
	if refreshErr := r.readAuthoritativeOrder(ctx, co); refreshErr != nil {
		return true, ctrl.Result{}, refreshErr
	}
	if !sameCapacityPlan(expected, co) {
		return true, ctrl.Result{}, errWorkerObservationChanged
	}
	if err != nil || !res.IsZero() {
		return errors.Is(err, errWorkerStatusUpdateFailed), res, err
	}
	if current, due := selectDueSlot(co, time.Now()); due != nil &&
		initialNodeSet != "" && current.NodeSet != initialNodeSet {
		return false, workerBoundaryRequeue(), nil
	}
	return r.reconcileDueWorkerCapacity(ctx, co, cluster, inputs, observed)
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
		return true, ctrl.Result{}, err
	}
	if added {
		return true, workerBoundaryRequeue(), nil
	}
	nr, prev := selectDueSlot(co, time.Now())
	if prev == nil {
		err := r.reconcileIdleWorkerCapacity(ctx, co)
		return err != nil, ctrl.Result{}, err
	}
	return r.createSelectedWorker(ctx, co, cluster, nr, prev, inputs, observed)
}

func (r *Reconciler) reconcileIdleWorkerCapacity(ctx context.Context, co *v1alpha1.ClusterOrder) error {
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return err
	}
	if apimeta.IsStatusConditionTrue(co.Status.Conditions, v1alpha1.ConditionFulfillmentServiceUnavailable) {
		return r.setFulfillmentServiceUnavailable(ctx, co, metav1.ConditionFalse,
			reasonFulfillmentAvailable, "fulfillment service recovered")
	}
	return nil
}

// selectDueSlot returns the first slot that may create or retry an instance in
// spec/retention order. Slots waiting for retry and slots that already hold an
// identity are not due. It returns a nil worker when no create is due.
func selectDueSlot(co *v1alpha1.ClusterOrder, now time.Time) (*v1alpha1.NodeRequest, *v1alpha1.WorkerStatus) {
	plan := planWorkerSlots(co)
	for i := range co.Spec.NodeRequests {
		nr := &co.Spec.NodeRequests[i]
		for _, prev := range plan.selected {
			if prev.NodeSet != nr.NodeSet || prev.Instance.ID != "" ||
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

// createSelectedWorker creates or recovers the selected worker.
// A true first result ends the pass; false permits independent cleanup.
func (r *Reconciler) createSelectedWorker(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	nr *v1alpha1.NodeRequest, prev *v1alpha1.WorkerStatus,
	inputs workerCreationInputs, observed *workerObservation,
) (bool, ctrl.Result, error) {
	kind, instanceType, err := NodeRequestInstance(*nr)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if kind != prev.Kind {
		return true, ctrl.Result{}, errWorkerObservationChanged
	}
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return true, ctrl.Result{}, err
	}
	instances := observed.instances[kind]
	if instances == nil {
		return true, ctrl.Result{}, errWorkerObservationChanged
	}
	// Recover an accepted Create even if the next request would fail validation.
	recovered, err := r.recoverSelectedWorker(ctx, co, cluster, prev, instances)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if recovered {
		return true, workerBoundaryRequeue(), nil
	}
	ignitionRaw := string(inputs.ignition)
	// Validate the selected kind's requirements before saving CreateState=Attempted.
	switch kind {
	case v1alpha1.WorkerKindBareMetalInstance:
		_, res, err := r.resolveNodeSetInstanceType(ctx, co, instanceType)
		if err != nil {
			return false, ctrl.Result{}, err
		}
		if !res.IsZero() {
			// Allow cleanup of other workers while this instance type is unavailable.
			return false, res, nil
		}
		if na := co.Spec.NetworkAttachment; na != nil && na.SubnetRef != "" && nr.BareMetal.FabricInterface == "" {
			return false, ctrl.Result{}, fmt.Errorf("node request %q has no stored fabric interface for network attachment", nr.NodeSet)
		}
	case v1alpha1.WorkerKindComputeInstance:
		if _, err := validateComputeWorkerCreate(workerCreateParams{Cluster: cluster, NodeRequest: *nr, Image: inputs.image, Ignition: ignitionRaw}); err != nil {
			return false, ctrl.Result{}, err
		}
	}
	filter := fmt.Sprintf(`this.metadata.labels["%s"] == "%s"`, clusterOrderLabel, co.Name)
	// Save AttemptStartedAt before Create so registration keeps the same
	// start time after a lost response or a failed instance-ID status write.
	if prev.AttemptStartedAt == nil {
		origin := metav1.NewTime(time.Now())
		prev.AttemptStartedAt = &origin
		if err := r.writeSelectedWorker(ctx, co, prev); err != nil {
			return true, ctrl.Result{}, err
		}
		return true, workerBoundaryRequeue(), nil
	}
	result, err := r.ensureManagementPublicationBeforeCreate(ctx, co)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if !result.IsZero() {
		return false, result, nil
	}
	if err := r.checkCurrentCapacityPlan(ctx, co); err != nil {
		return true, ctrl.Result{}, err
	}
	// Only a rejection from the call that first saves Attempted can restore
	// Reserved. Earlier Create calls may have succeeded without a response.
	wasReserved := prev.CreateState == v1alpha1.WorkerCreateStateReserved
	if err := r.recordInstanceCreateAttempt(ctx, co, prev); err != nil {
		return true, ctrl.Result{}, err
	}
	params := workerCreateParams{
		Order: co, Cluster: cluster, NodeRequest: *nr, Name: prev.Instance.Name, Image: inputs.image, Ignition: ignitionRaw,
	}
	if prev.Phase == workerPhaseFailed {
		err = r.retryFailedWorker(ctx, instances.adapter, params, prev, filter)
	} else {
		var instance workerInstance
		instance, err = r.ensureInstance(ctx, instances.adapter, params, filter)
		if err == nil {
			workerCreated(prev, prev.Instance.Name, instance.GetId())
			r.recorder.Eventf(co, nil, corev1.EventTypeNormal, eventReasonWorkerCreated, "CreateWorker",
				"worker %s: %s %s created", prev.Name, kind, instance.GetId())
		}
	}
	// Save the confirmed rejection as a Failed worker with CreateState=Reserved.
	if wasReserved && errors.Is(err, errInstanceCreateRejected) {
		if recErr := r.recordInstanceCreateRejection(ctx, co, prev, err); recErr != nil {
			return true, ctrl.Result{}, recErr
		}
		return true, workerBoundaryRequeue(), nil
	}
	if err != nil {
		stop := !errors.Is(err, errInstanceCreateFailed) && !errors.Is(err, errInstanceCreateRejected)
		return stop, ctrl.Result{}, err
	}
	if err := r.writeSelectedWorker(ctx, co, prev); err != nil {
		return true, ctrl.Result{}, err
	}
	// Return so the next reconciliation reads the instance after its ID is saved.
	return true, workerBoundaryRequeue(), nil
}

// ensureManagementPublicationBeforeCreate re-reads status before the first
// Create. A status-only publication transition must not authorize an Attempted
// slot to create a BMI after management connectivity was withdrawn.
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

func (r *Reconciler) recoverSelectedWorker(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
	worker *v1alpha1.WorkerStatus, observed *instanceObservation,
) (bool, error) {
	if worker.Instance.ID != "" {
		return false, nil
	}
	instance, nameErr := observed.exactOwnedName(co, cluster.GetMetadata().GetTenant(), worker.Instance.Name)
	if nameErr != nil {
		return false, r.rejectWorkerIdentity(co, nameErr.Error())
	}
	if instance == nil {
		return false, nil
	}
	if err := checkInstanceRecoveryCandidate(instance); err != nil {
		return false, err
	}
	workerCreated(worker, worker.Instance.Name, instance.GetId())
	if err := r.writeSelectedWorker(ctx, co, worker); err != nil {
		return false, err
	}
	return true, nil
}

// recordInstanceCreateAttempt fences Create against cancellation on the same
// resourceVersion. If cancellation/retirement wins, this invocation must not
// issue Create. If intent wins, cleanup retains the possibly accepted instance.
// A crash after the write but before the API call remains an unknown outcome;
// absence cannot be inferred locally, even when a later List is empty.
func (r *Reconciler) recordInstanceCreateAttempt(ctx context.Context, co *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) error {
	if worker.CreateState == v1alpha1.WorkerCreateStateAttempted {
		return nil
	}
	next := co.DeepCopy()
	recorded := workerByName(next.Status.Workers, worker.Name)
	if recorded == nil || !reflect.DeepEqual(*recorded, *worker) {
		return errWorkerObservationChanged
	}
	recorded.CreateState = v1alpha1.WorkerCreateStateAttempted
	if err := r.patchStatusFromBase(ctx, co, next); err != nil {
		return err
	}
	// Confirm that the API stored Attempted before authorizing external Create.
	persisted := workerByName(next.Status.Workers, worker.Name)
	if persisted == nil || persisted.CreateState != v1alpha1.WorkerCreateStateAttempted {
		return fmt.Errorf("instance Create intent was not persisted for worker %s", worker.Name)
	}
	// Use the patch response, not a new snapshot that could hide retirement.
	*co = *next
	*worker = *persisted
	return nil
}

// recordInstanceCreateRejection persists a definitive Create rejection as the
// selected worker's failure checkpoint: Phase=Failed with the journal re-armed
// to Reserved — re-arming cleanupWorker's cancellable-reservation proof — and
// NextRetryTime cleared, because handleFailedWorkers owns backoff re-arming.
// One conditional JSON Patch tests the observed UID and complete worker entry
// before replacing only that worker. Unrelated updates and deletion tolerate a
// stale resourceVersion; target drift or object replacement fails atomically.
// No post-Create read or local retry rebases the completed RPC's evidence.
// The warning event and failure metric follow only a verified response.
func (r *Reconciler) recordInstanceCreateRejection(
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
	setInstanceCreateRejectionCheckpoint(&latest.Status.Workers[index], createErr)
	if err := r.patchInstanceCreateRejection(ctx, latest, index, worker); err != nil {
		return err
	}
	// Confirm that the API retained the rejection state before reporting success.
	persisted := workerByName(latest.Status.Workers, worker.Name)
	if persisted == nil || persisted.Phase != workerPhaseFailed ||
		persisted.CreateState != v1alpha1.WorkerCreateStateReserved ||
		persisted.LastFailureReason != instanceCreateRejectionReason(worker.Kind) {
		return fmt.Errorf("instance Create rejection was not persisted for worker %s", worker.Name)
	}
	*co = *latest
	*worker = *persisted
	observeProvisioningFailure(tenantOf(co), *persisted)
	r.recorder.Eventf(co, nil, corev1.EventTypeWarning, instanceCreateRejectionReason(worker.Kind), "CreateWorker",
		"worker %s: %s create rejected: %s", worker.Name, worker.Kind, createErr)
	return nil
}

func instanceCreateRejectionReason(kind v1alpha1.WorkerKind) string {
	if kind == v1alpha1.WorkerKindBareMetalInstance {
		return eventReasonBMICreateRejected
	}
	return "ComputeInstanceCreateRejected"
}

// setInstanceCreateRejectionCheckpoint re-arms only the rejected reservation, leaving
// attempt history intact for handleFailedWorkers to count and schedule retries.
func setInstanceCreateRejectionCheckpoint(worker *v1alpha1.WorkerStatus, createErr error) {
	now := metav1.Now()
	worker.Phase = workerPhaseFailed
	worker.CreateState = v1alpha1.WorkerCreateStateReserved
	worker.NextRetryTime = nil
	worker.ReadySince = nil
	worker.LastFailureReason = instanceCreateRejectionReason(worker.Kind)
	worker.LastFailureMessage = createErr.Error()
	worker.LastFailureTime = &now
}

// patchInstanceCreateRejection replaces the checkpoint at index only if the API still
// holds the observed UID and complete expected worker. next receives the patch
// response; the caller must verify it before using it or accounting for success.
func (r *Reconciler) patchInstanceCreateRejection(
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
	if err := ValidateNodeSets(co); err != nil {
		return err
	}
	if err := validateWorkerInstanceReferences(co); err != nil {
		return err
	}
	plan := planWorkerSlots(co)
	for _, nr := range co.Spec.NodeRequests {
		kind, instanceType, err := NodeRequestInstance(nr)
		if err != nil {
			return err
		}
		for range plan.missingByNodeSet[nr.NodeSet] {
			name := uuid.NewString()
			now := metav1.Now()
			co.Status.Workers = append(co.Status.Workers, v1alpha1.WorkerStatus{
				NodeSet:           nr.NodeSet,
				InstanceType:      instanceType,
				Name:              name,
				Kind:              kind,
				Instance:          v1alpha1.WorkerInstanceReference{Name: name},
				Phase:             workerPhaseProvisioning,
				CreateState:       v1alpha1.WorkerCreateStateReserved,
				CreationTimestamp: now,
				AttemptStartedAt:  &now,
			})
		}
	}
	return nil
}

// ValidateNodeSets validates typed node requests and their saved worker kinds.
func ValidateNodeSets(co *v1alpha1.ClusterOrder) error {
	kinds := make(map[string]v1alpha1.WorkerKind)
	var orderKind v1alpha1.WorkerKind
	total := 0
	for i, request := range co.Spec.NodeRequests {
		kind, _, err := NodeRequestInstance(request)
		if err != nil {
			return fmt.Errorf("spec.nodeRequests[%d]: %w", i, err)
		}
		if orderKind != "" && orderKind != kind {
			return fmt.Errorf("spec.nodeRequests must use one worker kind")
		}
		orderKind = kind
		if request.NodeSet == "" || kinds[request.NodeSet] != "" {
			return fmt.Errorf("spec.nodeRequests[%d].nodeSet must be nonempty and unique", i)
		}
		if request.NumberOfNodes <= 0 {
			return fmt.Errorf("spec.nodeRequests[%d].numberOfNodes must be positive", i)
		}
		if total > math.MaxInt32-request.NumberOfNodes {
			return errWorkerCountOverflow
		}
		total += request.NumberOfNodes
		kinds[request.NodeSet] = kind
	}
	for _, worker := range co.Status.Workers {
		if kind := kinds[worker.NodeSet]; kind != "" && worker.Kind != kind {
			return fmt.Errorf("worker %q kind %q differs from node set %q kind %q", worker.Name, worker.Kind, worker.NodeSet, kind)
		}
	}
	return nil
}
