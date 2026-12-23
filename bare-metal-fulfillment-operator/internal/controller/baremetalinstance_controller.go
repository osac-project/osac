/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package controller implements the controller logic
package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/recorder"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
	opv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

// BareMetalInstanceReconciler reconciles a BareMetalInstance object
type BareMetalInstanceReconciler struct {
	client.Client
	// APIReader is a direct, uncached reader (mgr.GetAPIReader) used when
	// reconciliation needs to bypass the informer cache. Set in SetupWithManager.
	APIReader            client.Reader
	EventRecorder        recorder.EventRecorder
	Scheme               *runtime.Scheme
	InventoryClient      inventory.Client
	ManagementClient     management.Client
	ProvisioningProvider provisioning.ProvisioningProvider
	// NetworkingEnabled reports whether BMF attaches hosts to tenant networks
	// through NetworkAttachments, which it creates next to each
	// BareMetalInstance.
	NetworkingEnabled                    bool
	NoFreeHostsPollIntervalDuration      time.Duration
	TryLockFailPollIntervalDuration      time.Duration
	ManagementRecheckIntervalDuration    time.Duration
	ProvisionPollIntervalDuration        time.Duration
	HostAvailabilityPollIntervalDuration time.Duration
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=subnets,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkattachments,verbs=get;create;patch;delete

func NewBareMetalInstanceReconciler(
	client client.Client,
	scheme *runtime.Scheme,
	inventoryClient inventory.Client,
	managementClient management.Client,
	provisioningProvider provisioning.ProvisioningProvider,
	networkingEnabled bool,
	noFreeHostsPollIntervalDuration time.Duration,
	tryLockFailPollIntervalDuration time.Duration,
	managementRecheckIntervalDuration time.Duration,
	provisionPollIntervalDuration time.Duration,
	hostAvailabilityPollIntervalDuration time.Duration,
) *BareMetalInstanceReconciler {
	if noFreeHostsPollIntervalDuration <= 0 {
		noFreeHostsPollIntervalDuration = DefaultNoFreeHostsPollIntervalDuration
	}

	if tryLockFailPollIntervalDuration <= 0 {
		tryLockFailPollIntervalDuration = DefaultTryLockFailPollIntervalDuration
	}

	if managementRecheckIntervalDuration <= 0 {
		managementRecheckIntervalDuration = DefaultManagementRecheckIntervalDuration
	}

	if provisionPollIntervalDuration <= 0 {
		provisionPollIntervalDuration = DefaultProvisionPollIntervalDuration
	}

	if hostAvailabilityPollIntervalDuration <= 0 {
		hostAvailabilityPollIntervalDuration = DefaultHostAvailabilityPollIntervalDuration
	}

	return &BareMetalInstanceReconciler{
		Client:                               client,
		Scheme:                               scheme,
		InventoryClient:                      inventoryClient,
		NoFreeHostsPollIntervalDuration:      noFreeHostsPollIntervalDuration,
		TryLockFailPollIntervalDuration:      tryLockFailPollIntervalDuration,
		ManagementClient:                     managementClient,
		ProvisioningProvider:                 provisioningProvider,
		NetworkingEnabled:                    networkingEnabled,
		ManagementRecheckIntervalDuration:    managementRecheckIntervalDuration,
		ProvisionPollIntervalDuration:        provisionPollIntervalDuration,
		HostAvailabilityPollIntervalDuration: hostAvailabilityPollIntervalDuration,
	}
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=baremetalinstances,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=baremetalinstances/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=baremetalinstances/finalizers,verbs=update
// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=create;delete;get;list;watch;update;patch
// +kubebuilder:rbac:groups=metal3.io,resources=hardwaredata,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=subnets,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkclasses,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the instance closer to the desired state.
func (r *BareMetalInstanceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	log.Info("BareMetalInstance reconcile start")

	bareMetalInstance := &v1alpha1.BareMetalInstance{}
	err := r.Get(ctx, req.NamespacedName, bareMetalInstance)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !bareMetalInstance.DeletionTimestamp.IsZero() {
		// A cached deletion snapshot can predate a recorded deprovision attempt.
		// Use current status and finalizers for the entire teardown pass.
		latest := &v1alpha1.BareMetalInstance{}
		if err := r.apiReaderOrClient().Get(ctx, req.NamespacedName, latest); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		if latest.UID != bareMetalInstance.UID {
			return ctrl.Result{}, nil
		}
		// Direct API reads leave TypeMeta empty, but the AAP provider derives
		// deprovision template names from the Kind.
		latest.TypeMeta = bareMetalInstance.TypeMeta
		bareMetalInstance = latest
	}

	oldstatus := bareMetalInstance.Status.DeepCopy()

	var result ctrl.Result
	if !bareMetalInstance.DeletionTimestamp.IsZero() {
		result, err = r.handleDeletion(ctx, bareMetalInstance)
	} else {
		result, err = r.handleUpdate(ctx, bareMetalInstance)
	}

	if !equality.Semantic.DeepEqual(bareMetalInstance.Status, *oldstatus) {
		log.Info("Updating BareMetalInstance status")
		if statusErr := r.updateStatusWithRetry(ctx, bareMetalInstance, oldstatus.ProvisioningJobs); client.IgnoreNotFound(statusErr) != nil {
			return result, statusErr
		}
	}

	log.Info("BareMetalInstance reconcile end")
	return result, err
}

// SetupWithManager sets up the controller with the Manager.
func (r *BareMetalInstanceReconciler) SetupWithManager(mgr ctrl.Manager, maxConcurrentReconciles int) error {
	r.APIReader = mgr.GetAPIReader()
	r.EventRecorder = mgr.GetEventRecorder("baremetalinstance-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.BareMetalInstance{}).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: maxConcurrentReconciles,
		}).
		Named("baremetalinstance").
		Complete(r)
}

// apiReaderOrClient returns the uncached API reader, falling back to the client
// when no direct reader is configured (e.g. unit tests).
func (r *BareMetalInstanceReconciler) apiReaderOrClient() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// updateStatusWithRetry updates the BMI status with retry on conflict.
// The feedback controller may concurrently modify the resource (e.g. adding
// its finalizer), changing the resourceVersion. A plain Status().Update would
// fail with a conflict, causing the provisioning job to go unrecorded and a
// duplicate to be triggered on the next reconcile.
func (r *BareMetalInstanceReconciler) updateStatusWithRetry(ctx context.Context, bmi *v1alpha1.BareMetalInstance, previousJobs []opv1alpha1.JobStatus) error {
	key := client.ObjectKeyFromObject(bmi)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &v1alpha1.BareMetalInstance{}
		if err := r.apiReaderOrClient().Get(ctx, key, latest); err != nil {
			return err
		}
		if latest.UID != bmi.UID {
			return nil
		}
		status := bmi.Status
		status.ProvisioningJobs = mergeBMIJobHistory(previousJobs, status.ProvisioningJobs, latest.Status.ProvisioningJobs)
		if !latest.DeletionTimestamp.IsZero() {
			// A provision reconcile may finish after Kubernetes has accepted a
			// delete. Keep its job history so deletion can cancel or clean up the
			// provider operation, but never publish its stale Ready/Progressing phase.
			status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
		}
		latest.Status = status
		return r.Status().Update(ctx, latest)
	})
}

// mergeBMIJobHistory applies the reconcile's job changes without replacing a
// newer result or dropping an attempt that was recorded since the first read.
func mergeBMIJobHistory(previous, desired, current []opv1alpha1.JobStatus) []opv1alpha1.JobStatus {
	if equality.Semantic.DeepEqual(previous, current) {
		return desired
	}
	appended := false
	for _, job := range desired {
		before := provisioning.FindJobByID(previous, job.JobID)
		stored := provisioning.FindJobByID(current, job.JobID)
		switch {
		case before == nil && stored == nil:
			current = append(current, job)
			appended = true
		case before != nil && stored != nil && equality.Semantic.DeepEqual(*before, *stored):
			*stored = job
		}
	}
	if appended {
		// The other writer may have recorded a later attempt. Keep history
		// ordered by launch time for the lifecycle's backoff calculation.
		slices.SortStableFunc(current, func(a, b opv1alpha1.JobStatus) int {
			return a.Timestamp.Time.Compare(b.Timestamp.Time)
		})
		if len(current) > provisioning.DefaultMaxJobHistory {
			current = current[len(current)-provisioning.DefaultMaxJobHistory:]
		}
	}
	return current
}

// handleUpdate assigns an inventory node to the BareMetalInstance CR and marks it as acquired.
func (r *BareMetalInstanceReconciler) handleUpdate(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	log.Info("Updating BareMetalInstance")

	allocated := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionAllocated)
	if allocated != nil && allocated.Reason == v1alpha1.HostConditionReasonSelectedPortMACUnavailable {
		// Keep the allocated host associated with the terminal MAC failure so
		// operators can identify the affected host. The inventory finalizer
		// releases it if the BareMetalInstance is deleted.
		return ctrl.Result{}, nil
	}

	if bareMetalInstance.Spec.SecureBoot != v1alpha1.SecureBootUnspecified &&
		bareMetalInstance.Status.SecureBootRequested == nil {
		decision, rejection := resolveSecureBoot(
			bareMetalInstance.Spec.SecureBoot,
			r.ManagementClient.Capabilities().SecureBoot,
		)
		if rejection != nil {
			log.Error(nil, "Rejecting Secure Boot request before backend reconciliation",
				"secureBoot", bareMetalInstance.Spec.SecureBoot,
				"reason", rejection.Reason)
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionAllocated,
				metav1.ConditionFalse,
				rejection.Reason,
				rejection.Message,
			)
			return ctrl.Result{}, nil
		}

		bareMetalInstance.Status.SecureBootRequested = decision
		log.Info("Resolved Secure Boot provider request", "secureBootRequested", *decision)
		return ctrl.Result{}, nil
	}

	if bareMetalInstance.Spec.TemplateID != "" && bareMetalInstance.Spec.TemplateID != shared.OsacNoopTemplate && r.ProvisioningProvider == nil {
		log.Error(nil, "Provisioning provider not configured", "templateID", bareMetalInstance.Spec.TemplateID)
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		if bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionAllocated) {
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionProvisionTemplateComplete,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonTemplateFailed,
				"Provisioning provider not configured",
			)
		} else {
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionAllocated,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonTemplateFailed,
				"Provisioning provider not configured",
			)
		}
		return ctrl.Result{}, nil
	}

	if bareMetalInstance.Spec.HostClass == "" {
		return r.reconcileInventory(ctx, bareMetalInstance)
	}

	return r.reconcileManagement(ctx, bareMetalInstance)
}

// terminateAllocation records a terminal allocation failure on the
// BareMetalInstance status and reports whether err was terminal. Terminal
// errors cannot succeed on retry, so callers stop reconciling without
// requeue.
func terminateAllocation(bareMetalInstance *v1alpha1.BareMetalInstance, err error) bool {
	reason := ""
	switch {
	case errors.Is(err, inventory.ErrInvalidSelector):
		reason = v1alpha1.HostConditionReasonInvalidSelector
	case errors.Is(err, inventory.ErrInvalidInventoryLabels):
		reason = v1alpha1.HostConditionReasonInvalidInventoryLabels
	default:
		return false
	}
	bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionAllocated,
		metav1.ConditionFalse,
		reason,
		err.Error(),
	)
	return true
}

func (r *BareMetalInstanceReconciler) reconcileInventory(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	log.Info("Reconciling inventory")

	bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseAllocating
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionAllocated,
		metav1.ConditionFalse,
		v1alpha1.HostConditionReasonProgressing,
		"Allocating BareMetalInstance",
	)

	if controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer) {
		if err := r.Update(ctx, bareMetalInstance); err != nil {
			log.Error(err, "Failed to add finalizer")
			return ctrl.Result{}, err
		}
		log.Info("Added finalizer")
		return ctrl.Result{}, nil
	}

	if bareMetalInstance.Spec.ExternalHostID == "" {
		// Validate that Selector.HostSelector is non-empty. This is a defensive
		// check — the fulfillment-service API requires a non-empty host label
		// selector and the CRD enforces MinProperties=1 — so an empty selector is
		// an unrecoverable spec error. Treat it as terminal (Phase=Failed, nil
		// error) rather than returning an error that would only back off
		// exponentially without ever self-resolving.
		if len(bareMetalInstance.Spec.Selector.HostSelector) == 0 {
			log.Error(nil, "HostSelector is required for label-based host selection")
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionAllocated,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonInvalidSelector,
				"HostSelector is required for host selection",
			)
			return ctrl.Result{}, nil
		}

		// Clone selector labels without additional fields
		matchExpressions := maps.Clone(bareMetalInstance.Spec.Selector.HostSelector)

		inventoryHost, err := r.InventoryClient.FindFreeHost(ctx, matchExpressions)
		if err != nil {
			if terminateAllocation(bareMetalInstance, err) {
				return ctrl.Result{}, nil
			}
			log.Error(err, "Failed to find a free host", "matchExpressions", matchExpressions)
			return ctrl.Result{}, err
		}
		if inventoryHost == nil {
			log.Info("No matching hosts available", "matchExpressions", matchExpressions)
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionAllocated,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonNoMatchingHosts,
				"No matching hosts available",
			)
			return ctrl.Result{RequeueAfter: r.NoFreeHostsPollIntervalDuration}, nil
		}

		bareMetalInstance.Spec.ExternalHostID = inventoryHost.InventoryHostID
		// The Fabric Manager identifies the host by its inventory name.
		bareMetalInstance.Spec.ExternalHostName = inventoryHost.Name
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionAllocated,
			metav1.ConditionTrue,
			"Allocated",
			"Host allocated successfully",
		)
		if err := r.Update(ctx, bareMetalInstance); err != nil {
			log.Error(err, "Failed to update BareMetalInstance CR with ExternalHostID", "InventoryHostID", inventoryHost.InventoryHostID)
			return ctrl.Result{}, err
		}

		log.Info("Successfully updated BareMetalInstance with inventory host id")
		return ctrl.Result{}, nil
	}

	hostID := bareMetalInstance.Spec.ExternalHostID
	if !inventory.TryLock(hostID) {
		log.Info("Lock is currently held, retrying", "InventoryHostID", hostID)
		return ctrl.Result{RequeueAfter: r.TryLockFailPollIntervalDuration}, nil
	}
	defer inventory.Unlock(hostID)

	claimLabels := make(map[string]string)
	maps.Copy(claimLabels, bareMetalInstance.Spec.InventoryLabels)
	// Persistent labels override non-persistent labels with the same key.
	maps.Copy(claimLabels, bareMetalInstance.Spec.InventoryPersistentLabels)

	inventoryHost, err := r.InventoryClient.AssignHost(
		ctx,
		bareMetalInstance.Spec.ExternalHostID,
		string(bareMetalInstance.UID),
		claimLabels,
	)
	if err != nil {
		if terminateAllocation(bareMetalInstance, err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "Failed to assign host", "InventoryHostID", bareMetalInstance.Spec.ExternalHostID)
		return ctrl.Result{}, err
	}
	if inventoryHost == nil {
		log.Info("Host is acquired by a different BareMetalInstance, unsetting ExternalHostID", "InventoryHostID", hostID)
		bareMetalInstance.Spec.ExternalHostID = ""
		if err = r.Update(ctx, bareMetalInstance); err != nil {
			log.Error(err, "Failed to update BareMetalInstance CR")
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if r.NetworkingEnabled && r.networkingRequested(bareMetalInstance) {
		attachment := primaryNetworkAttachment(bareMetalInstance)
		if attachment == nil {
			return ctrl.Result{}, fmt.Errorf("BareMetalInstance %s has no primary network attachment", bareMetalInstance.Name)
		}
		r.initNetworkAttachmentStatuses(bareMetalInstance)
		status := networkAttachmentStatusFor(bareMetalInstance, attachment.SubnetRef)
		if status == nil {
			return ctrl.Result{}, fmt.Errorf("network attachment status for subnet %s was not initialized", attachment.SubnetRef)
		}
		if status.MACAddress == "" {
			mac, macErr := r.selectedPortMAC(ctx, bareMetalInstance, attachment.Interface)
			if errors.Is(macErr, errSelectedPortMACUnavailable) {
				bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionAllocated,
					metav1.ConditionFalse,
					v1alpha1.HostConditionReasonSelectedPortMACUnavailable,
					macErr.Error(),
				)
				r.recordBMIEvent(bareMetalInstance, corev1.EventTypeWarning,
					v1alpha1.HostConditionReasonSelectedPortMACUnavailable, macErr.Error())
				return ctrl.Result{}, nil
			}
			if macErr != nil {
				return ctrl.Result{}, macErr
			}
			status.MACAddress = mac
		}
		if inventoryHost.Name != "" {
			bareMetalInstance.Spec.ExternalHostName = inventoryHost.Name
		}
	}

	// The host is reserved but the inventory backend may report it as not yet
	// available for provisioning (e.g. underlying hardware still completing
	// registration/inspection). Keep the instance in Allocating (don't set
	// HostClass/Allocated yet) and requeue until the host reports Available.
	if !inventoryHost.Available {
		log.V(1).Info("Host reserved but not available yet, requeuing",
			"InventoryHostID", bareMetalInstance.Spec.ExternalHostID)
		return ctrl.Result{RequeueAfter: r.HostAvailabilityPollIntervalDuration}, nil
	}

	bareMetalInstance.Spec.HostClass = inventoryHost.HostClass
	if err = r.Update(ctx, bareMetalInstance); err != nil {
		log.Error(err, "Failed to update BareMetalInstance CR with HostClass", "HostClass", inventoryHost.HostClass)
		return ctrl.Result{}, err
	}

	// Update status to indicate successful allocation
	bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionAllocated,
		metav1.ConditionTrue,
		"Allocated",
		fmt.Sprintf("BareMetalInstance allocated a host (%s) from %s", bareMetalInstance.Spec.ExternalHostID, inventoryHost.HostClass),
	)

	log.Info("Successfully fulfilled BareMetalInstance", "InventoryHostID", bareMetalInstance.Spec.ExternalHostID)
	return ctrl.Result{}, nil
}

func networkAttachmentStatusFor(
	bmi *v1alpha1.BareMetalInstance, subnetRef string,
) *v1alpha1.BareMetalNetworkAttachmentStatus {
	for i := range bmi.Status.NetworkAttachmentStatuses {
		if bmi.Status.NetworkAttachmentStatuses[i].SubnetRef == subnetRef {
			return &bmi.Status.NetworkAttachmentStatuses[i]
		}
	}
	return nil
}

func inventoryLabelsToRemove(bmi *v1alpha1.BareMetalInstance) []string {
	var labels []string
	if bmi.Spec.InventoryLabels != nil {
		labels = make([]string, 0, len(bmi.Spec.InventoryLabels))
		for key := range bmi.Spec.InventoryLabels {
			labels = append(labels, key)
		}
	}
	return labels
}

func (r *BareMetalInstanceReconciler) reconcileManagement(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	if controllerutil.AddFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer) {
		if err := r.Update(ctx, bareMetalInstance); err != nil {
			log.Error(err, "Failed to add management finalizer, will retry")
			return ctrl.Result{}, err
		}
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return ctrl.Result{}, nil
	}

	if result, err := r.reconcileNetworkProvisionAndDiscovery(ctx, bareMetalInstance); err != nil || !result.IsZero() {
		return result, err
	}
	// Stop only for terminal network-provision failures. A stale Failed phase from
	// a retryable power-status error must not block GetPowerState on the next pass.
	if isTerminalNetworkProvisionFailure(bareMetalInstance) {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		return ctrl.Result{}, nil
	}
	// A retrying provision attempt is still in flight: power management and
	// the Ready phase must wait until provisioning succeeds or fails for good
	// (OSAC-1700). Without this guard the failure-observing reconcile returns
	// a zero result and falls through to the Ready transition.
	if v1alpha1.IsProvisionRetrying(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)) {
		return ctrl.Result{}, nil
	}

	// Capture whether power was synced before this reconciliation modifies conditions.
	// Used to detect stale power state reads during rapid stop/start cycles.
	// Nil (never set) is treated as synced — the guard only triggers when a prior
	// reconciliation explicitly set PowerSynced=False (indicating an active transition).
	prevPowerSynced := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
	powerWasPreviouslySynced := prevPowerSynced == nil || prevPowerSynced.Status == metav1.ConditionTrue

	// Handle restart trigger right after provisioning
	if result, err := r.reconcileRestartTrigger(ctx, bareMetalInstance); err != nil || !result.IsZero() {
		if err != nil {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		} else {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		}
		return result, err
	}

	powerStatus, err := r.ManagementClient.GetPowerState(ctx, bareMetalInstance.Spec.ExternalHostID)
	if err != nil {
		log.Error(err, "failed to get power state", "nodeID", bareMetalInstance.Spec.ExternalHostID)
		r.syncBareMetalInstanceStatus(bareMetalInstance, nil, err, log)
		return ctrl.Result{}, err
	}
	if powerStatus == nil {
		err := fmt.Errorf("management backend returned nil power status for host %s", bareMetalInstance.Spec.ExternalHostID)
		log.Error(err, "unexpected nil power status", "nodeID", bareMetalInstance.Spec.ExternalHostID)
		r.syncBareMetalInstanceStatus(bareMetalInstance, nil, err, log)
		return ctrl.Result{}, err
	}
	log.V(1).Info("Host power state", "nodeID", bareMetalInstance.Spec.ExternalHostID, "power_state", powerStatus.State)

	powerNeedsRequeue := false
	if bareMetalInstance.Spec.RunStrategy != v1alpha1.RunStrategyUnspecified {
		powerNeedsRequeue, err = r.reconcilePower(ctx, bareMetalInstance, powerStatus, log)
		if err != nil {
			r.syncBareMetalInstanceStatus(bareMetalInstance, nil, err, log)
			return ctrl.Result{}, err
		}

		powerStatus, err = r.ManagementClient.GetPowerState(ctx, bareMetalInstance.Spec.ExternalHostID)
		if err != nil {
			log.Error(err, "failed to refresh power state after reconciliation", "nodeID", bareMetalInstance.Spec.ExternalHostID)
			r.syncBareMetalInstanceStatus(bareMetalInstance, nil, err, log)
			return ctrl.Result{}, err
		}
		if powerStatus == nil {
			err := fmt.Errorf("management backend returned nil power status for host %s", bareMetalInstance.Spec.ExternalHostID)
			log.Error(err, "unexpected nil power status after reconciliation", "nodeID", bareMetalInstance.Spec.ExternalHostID)
			r.syncBareMetalInstanceStatus(bareMetalInstance, nil, err, log)
			return ctrl.Result{}, err
		}
	}

	r.syncBareMetalInstanceStatus(bareMetalInstance, powerStatus, nil, log)

	if bareMetalInstance.Spec.RunStrategy != v1alpha1.RunStrategyUnspecified {
		desiredOn := bareMetalInstance.Spec.RunStrategy == v1alpha1.RunStrategyAlways
		if powerNeedsRequeue || powerStatus.IsTransitioning || desiredOn != (powerStatus.State == management.PowerOn) {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
			return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
		}

		// Guard against stale power state reads during rapid stop/start cycles.
		// If the previous reconciliation had PowerSynced=False (transition in progress),
		// requeue once more to verify the current "converged" read is accurate.
		if !powerWasPreviouslySynced {
			log.Info("Power appears converged but was recently transitioning, requeueing to verify",
				"runStrategy", bareMetalInstance.Spec.RunStrategy, "powerState", powerStatus.State)
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
			return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
		}
	}

	if err := r.reconcileNICMetadata(ctx, bareMetalInstance); err != nil {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return ctrl.Result{}, err
	}

	bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseReady
	log.Info("BareMetalInstance reconcile completed; status changes pending persistence", "bareMetalInstance", bareMetalInstance.Name)
	return ctrl.Result{}, nil
}

func (r *BareMetalInstanceReconciler) reconcileNICMetadata(ctx context.Context, bmi *v1alpha1.BareMetalInstance) error {
	if bmi.Status.Hardware != nil {
		return nil
	}
	nics, err := r.InventoryClient.GetHostNICs(ctx, bmi.Spec.ExternalHostID)
	if err != nil {
		// Preserve the backend error identity so callers can classify it
		// (transient, permanent, auth, etc.); add context only.
		return fmt.Errorf("failed to get host NICs: %w", err)
	}
	if err := inventory.ValidateHostNICs(nics); err != nil {
		return fmt.Errorf("failed to validate host NICs for %s: %w", bmi.Spec.ExternalHostID, err)
	}
	hw := &v1alpha1.BareMetalHardware{}
	for _, n := range nics {
		hw.NICs = append(hw.NICs, v1alpha1.BareMetalNICStatus{MAC: n.MAC})
	}
	bmi.Status.Hardware = hw
	return nil
}

// reconcilePower drives the host's power state toward the desired RunStrategy.
// It returns (needsRequeue, error) — needsRequeue is true when a power action was
// taken or the host is mid-transition, signaling the caller to re-check after a delay.
func (r *BareMetalInstanceReconciler) reconcilePower(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance, powerStatus *management.PowerStatus, log logr.Logger) (bool, error) {
	currentlyOn := powerStatus.State == management.PowerOn
	desiredOn := bareMetalInstance.Spec.RunStrategy == v1alpha1.RunStrategyAlways

	if powerStatus.IsTransitioning {
		log.V(1).Info("Node is transitioning, skipping power action",
			"nodeID", bareMetalInstance.Spec.ExternalHostID)
		return true, nil
	}

	needsPowerUpdate := desiredOn != currentlyOn
	if !needsPowerUpdate {
		log.Info("Power state already matches desired", "runStrategy", bareMetalInstance.Spec.RunStrategy, "power_state", powerStatus.State)
		if err := r.clearPendingPower(ctx, bareMetalInstance, powerStatus); err != nil {
			log.Info("failed to clear pending power record", "nodeID", bareMetalInstance.Spec.ExternalHostID, "error", err.Error())
		}
		return false, nil
	}

	targetState := management.PowerOff
	action := "off"
	if desiredOn {
		targetState = management.PowerOn
		action = "on"
	}

	// The durable record must exist before the write: an unpersisted
	// fire-and-forget command is invisible to restart recovery and release.
	if err := r.setPendingPower(ctx, bareMetalInstance, targetState); err != nil {
		log.Info("failed to record pending power request", "nodeID", bareMetalInstance.Spec.ExternalHostID, "error", err.Error())
		return false, err
	}

	log.Info("Powering "+action+" node", "nodeID", bareMetalInstance.Spec.ExternalHostID)
	if err := r.ManagementClient.SetPowerState(management.WithOwnerUID(ctx, string(bareMetalInstance.UID)), bareMetalInstance.Spec.ExternalHostID, targetState); err != nil {
		if errors.Is(err, management.ErrTransitioning) {
			log.Info("Node is transitioning (conflict), will retry",
				"nodeID", bareMetalInstance.Spec.ExternalHostID)
			return true, nil
		}
		log.Error(err, "failed to power "+action+" node", "nodeID", bareMetalInstance.Spec.ExternalHostID)
		return false, err
	}

	return true, nil
}

// PendingPowerAnnotation records an outstanding Machine power request so the
// release flow (OSAC-8778) can wait until the provider can no longer apply it.
const PendingPowerAnnotation = shared.OsacPrefix + "/pending-power"

// updateMetadataPreservingStatus updates the BMI and restores the in-memory
// status that r.Update's response overwrites with the cluster's stored copy.
func (r *BareMetalInstanceReconciler) updateMetadataPreservingStatus(ctx context.Context, bmi *v1alpha1.BareMetalInstance) error {
	status := *bmi.Status.DeepCopy()
	if err := r.Update(ctx, bmi); err != nil {
		return err
	}
	bmi.Status = status
	return nil
}

// setPendingPower records the outstanding power target so release can wait
// until the provider can no longer apply the change.
func (r *BareMetalInstanceReconciler) setPendingPower(ctx context.Context, bmi *v1alpha1.BareMetalInstance, target management.PowerState) error {
	value := string(target)
	if bmi.Annotations[PendingPowerAnnotation] == value {
		return nil
	}
	if bmi.Annotations == nil {
		bmi.Annotations = map[string]string{}
	}
	bmi.Annotations[PendingPowerAnnotation] = value
	return r.updateMetadataPreservingStatus(ctx, bmi)
}

// clearPendingPower removes the record only once the request can no longer
// act: the observation settled on the recorded target with nothing pending
// behind it (powerReadingSettled). The release flow waits on the record, so
// clearing it earlier would silently disable that wait.
func (r *BareMetalInstanceReconciler) clearPendingPower(ctx context.Context, bmi *v1alpha1.BareMetalInstance, powerStatus *management.PowerStatus) error {
	recorded, present := bmi.Annotations[PendingPowerAnnotation]
	if !present || string(powerStatus.State) != recorded || !powerReadingSettled(powerStatus) {
		return nil
	}
	delete(bmi.Annotations, PendingPowerAnnotation)
	return r.updateMetadataPreservingStatus(ctx, bmi)
}

// powerReadingSettled reports whether a power reading proves the provider has
// nothing outstanding for the host: the observation is settled and the
// provider reports no pending change behind it. Backends without a
// pending-change signal rely on the observation alone.
func powerReadingSettled(powerStatus *management.PowerStatus) bool {
	return powerStatus != nil && !powerStatus.IsTransitioning &&
		(powerStatus.PendingChange == nil || !*powerStatus.PendingChange)
}

// powerWaitMessage is the condition message the release gate reports while
// it holds deletion for an outstanding power request; the message matches
// the hold log line.
const powerWaitMessage = "Waiting for the outstanding power request to settle before release"

// powerDrainedMessage replaces powerWaitMessage once the hold ends, so a
// deleting BMI does not keep reporting a power wait that already finished.
const powerDrainedMessage = "Outstanding power request settled"

// clearPowerWaitCondition retires the gate's waiting condition when the hold
// ends. Only the condition carrying powerWaitMessage is replaced — like
// clearDeprovisionWaitCondition's message check, a PowerSynced state written
// by another path stays unchanged.
func clearPowerWaitCondition(bmi *v1alpha1.BareMetalInstance) {
	cond := bmi.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
	if cond == nil || cond.Message != powerWaitMessage {
		return
	}
	bmi.SetStatusCondition(v1alpha1.HostConditionPowerSynced, metav1.ConditionFalse,
		v1alpha1.HostConditionReasonProgressing, powerDrainedMessage)
}

// reconcilePendingPowerRelease holds the deletion finalizers while an
// outstanding power request can still act on the Machine. The request was
// recorded (setPendingPower) because a write timed out, and the provider may
// have accepted it and apply it after a controller restart; the record lives
// on the CR, so the hold survives restarts.
func (r *BareMetalInstanceReconciler) reconcilePendingPowerRelease(ctx context.Context, bmi *v1alpha1.BareMetalInstance) (ctrl.Result, bool, error) {
	log := logf.FromContext(ctx)
	target, present := bmi.Annotations[PendingPowerAnnotation]
	if !present {
		return ctrl.Result{}, true, nil
	}

	// Recorded before a host was assigned; the request has no Machine to act on.
	if bmi.Spec.ExternalHostID == "" {
		log.Info("Clearing outstanding power request: no host is assigned", "target", target)
		delete(bmi.Annotations, PendingPowerAnnotation)
		clearPowerWaitCondition(bmi)
		return ctrl.Result{}, true, r.updateMetadataPreservingStatus(ctx, bmi)
	}

	if !r.outstandingPowerDrained(ctx, bmi, target) {
		// Surface the hold like the deprovision wait does, so a stuck
		// deletion explains itself on the BMI instead of only in logs.
		bmi.SetStatusCondition(v1alpha1.HostConditionPowerSynced, metav1.ConditionFalse,
			v1alpha1.HostConditionReasonProgressing, powerWaitMessage)
		interval := r.ManagementRecheckIntervalDuration
		if interval <= 0 {
			interval = DefaultManagementRecheckIntervalDuration
		}
		return ctrl.Result{RequeueAfter: interval}, false, nil
	}

	log.Info("Outstanding power request drained; continuing release",
		"nodeID", bmi.Spec.ExternalHostID, "target", target)
	delete(bmi.Annotations, PendingPowerAnnotation)
	clearPowerWaitCondition(bmi)
	return ctrl.Result{}, true, r.updateMetadataPreservingStatus(ctx, bmi)
}

// outstandingPowerDrained reports whether the recorded request can no longer
// act on the Machine, logging why an unconfirmed reading keeps the release
// waiting.
func (r *BareMetalInstanceReconciler) outstandingPowerDrained(ctx context.Context, bmi *v1alpha1.BareMetalInstance, target string) bool {
	log := logf.FromContext(ctx)
	if r.ManagementClient == nil {
		log.Error(nil, "Outstanding power request cannot be observed: management client is not configured",
			"nodeID", bmi.Spec.ExternalHostID, "target", target)
		return false
	}
	powerStatus, err := r.ManagementClient.GetPowerState(ctx, bmi.Spec.ExternalHostID)
	if err != nil {
		log.Info("Waiting for a confirmed power reading before release",
			"nodeID", bmi.Spec.ExternalHostID, "target", target, "reason", err.Error())
		return false
	}
	if !powerReadingSettled(powerStatus) {
		log.Info("Waiting for the outstanding power request to settle before release",
			"nodeID", bmi.Spec.ExternalHostID, "target", target)
		return false
	}
	return true
}

// provisionRetryMessagePrefix is the operator-facing prefix for retryable
// provision failures; the latest backend error is appended for diagnostics.
const provisionRetryMessagePrefix = "Provisioning retry scheduled after failed attempt: "

// markProvisionRetrying stamps the retryable-failure state on the instance:
// phase Progressing with the Retrying condition reason, preserving the latest
// backend error in the condition message (OSAC-1700).
func markProvisionRetrying(bareMetalInstance *v1alpha1.BareMetalInstance, backendError string) {
	bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionProvisionTemplateComplete,
		metav1.ConditionFalse,
		v1alpha1.HostConditionReasonRetrying,
		provisionRetryMessagePrefix+backendError,
	)
}

func (r *BareMetalInstanceReconciler) reconcileNetworkProvisionAndDiscovery(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// 1) Provisioning runs FIRST, while the server is still on the provisioning
	//    network segment (the initial provisioning-network attach done at bootstrap). Networking must
	//    NOT run before provisioning — the tenant must not reach a half-built host.
	//
	//    NOTE: The handoff (provision → move → reboot → discovery) protects INITIAL
	//    provisioning only. NetworkHandoffComplete is never reset, so an in-place
	//    re-provision after Ready (if the provisioning config-version changes) would
	//    run over the tenant network. This is a known short-term limitation; re-provision
	//    handoff-reset is deferred to the long-term design.
	if bareMetalInstance.Spec.TemplateID != "" && bareMetalInstance.Spec.TemplateID != shared.OsacNoopTemplate {
		result, provErr := r.reconcileProvisioning(ctx, bareMetalInstance)
		if provErr != nil {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			return result, provErr
		}
		if !result.IsZero() {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
			return result, nil
		}
		provisionCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
		if provisionCond != nil && provisionCond.Status != metav1.ConditionTrue {
			if v1alpha1.IsProvisionRetrying(provisionCond) {
				bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
				return ctrl.Result{}, nil
			}
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			return ctrl.Result{}, nil
		}
	}

	if !r.NetworkingEnabled {
		// Single disabled-mode gate for attach, handoff, and IP discovery.
		// provisioningEnabled is fixed at install, so acquired-status preservation
		// for a mid-life flip is out of scope.
		setNetworkingProvisioningDisabled(bareMetalInstance)
		return ctrl.Result{}, nil
	}

	if !r.networkingRequested(bareMetalInstance) {
		return ctrl.Result{}, nil
	}

	// 2) Move the fabric port provisioning network -> tenant network (post-provision).
	result, netErr := r.reconcileNetworking(ctx, bareMetalInstance)
	if netErr != nil {
		// Reconcile errors are retryable; a terminal attachment failure is
		// reported through NetworkAttachmentsReady below.
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return result, netErr
	}
	if !result.IsZero() {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return result, nil
	}
	// Phase is retained status and can be stale after a retryable error. Use the
	// current attachment condition, rather than the old phase, to detect failure.
	netCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady)
	if netCond == nil || netCond.Status != metav1.ConditionTrue {
		if netCond != nil && isFinalNetworkAttachmentFailure(netCond.Reason) {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			return ctrl.Result{}, nil
		}
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return ctrl.Result{RequeueAfter: r.ProvisionPollIntervalDuration}, nil
	}
	// 3) Power-cycle so the OS re-DHCPs on the tenant network (single default route).
	result, rbErr := r.reconcileNetworkHandoffPowerCycle(ctx, bareMetalInstance)
	if rbErr != nil {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		return result, rbErr
	}
	if !result.IsZero() {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return result, nil
	}
	handoffCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
	if handoffCond != nil && handoffCond.Reason == v1alpha1.HostConditionReasonNetworkHandoffFailed {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		return ctrl.Result{}, nil
	}

	// 4) Discover the tenant-network DHCP lease (only after handoff reboot).
	result, ipErr := r.reconcileIPDiscovery(ctx, bareMetalInstance)
	if ipErr != nil {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		return result, ipErr
	}
	if !result.IsZero() {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return result, nil
	}
	ipCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionIPDiscoveryComplete)
	if ipCond == nil || ipCond.Status != metav1.ConditionTrue {
		if ipCond != nil && (ipCond.Reason == v1alpha1.HostConditionReasonTemplateFailed ||
			ipCond.Reason == v1alpha1.HostConditionReasonIPDiscoveryFailed) {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
			return ctrl.Result{}, nil
		}
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseProgressing
		return ctrl.Result{RequeueAfter: r.ProvisionPollIntervalDuration}, nil
	}
	log.Info("Network handoff and IP discovery complete", "bmi", bareMetalInstance.Name)
	return ctrl.Result{}, nil
}

func isFinalNetworkAttachmentFailure(reason string) bool {
	return reason == v1alpha1.HostConditionReasonTemplateFailed ||
		reason == v1alpha1.HostConditionReasonNetworkAttachmentFailed
}

// isTerminalNetworkProvisionFailure reports a durable provision/networking
// failure that must keep the instance Failed. Power-sync failures are excluded
// so a recovered management backend can clear a stale Failed phase.
func isTerminalNetworkProvisionFailure(bmi *v1alpha1.BareMetalInstance) bool {
	provision := bmi.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
	if provision != nil && provision.Status != metav1.ConditionTrue &&
		!v1alpha1.IsProvisionRetrying(provision) {
		return true
	}
	handoff := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
	if handoff != nil && handoff.Reason == v1alpha1.HostConditionReasonNetworkHandoffFailed {
		return true
	}
	netCond := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady)
	if netCond != nil && netCond.Status != metav1.ConditionTrue &&
		isFinalNetworkAttachmentFailure(netCond.Reason) {
		return true
	}
	ipCond := bmi.GetStatusCondition(v1alpha1.HostConditionIPDiscoveryComplete)
	if ipCond != nil && ipCond.Status != metav1.ConditionTrue &&
		(ipCond.Reason == v1alpha1.HostConditionReasonTemplateFailed ||
			ipCond.Reason == v1alpha1.HostConditionReasonIPDiscoveryFailed) {
		return true
	}
	allocated := bmi.GetStatusCondition(v1alpha1.HostConditionAllocated)
	if allocated != nil && allocated.Status != metav1.ConditionTrue &&
		allocated.Reason == v1alpha1.HostConditionReasonSelectedPortMACUnavailable {
		return true
	}
	return false
}

func (r *BareMetalInstanceReconciler) recordBMIEvent(
	bmi *v1alpha1.BareMetalInstance, eventType, reason, message string,
) {
	if r.EventRecorder != nil {
		r.EventRecorder.Eventf(bmi, nil, eventType, reason, "Reconcile", "%s", message)
	}
}

func (r *BareMetalInstanceReconciler) reconcileProvisioning(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	desiredVersion, err := provisioning.ComputeDesiredConfigVersion(struct {
		ExternalHostID            string
		ExternalHostName          string
		HostClass                 string
		Selector                  v1alpha1.HostSelectorSpec
		InventoryLabels           map[string]string
		InventoryPersistentLabels map[string]string
		TemplateID                string
		TemplateParameters        string
	}{
		bareMetalInstance.Spec.ExternalHostID,
		bareMetalInstance.Spec.ExternalHostName,
		bareMetalInstance.Spec.HostClass,
		bareMetalInstance.Spec.Selector,
		bareMetalInstance.Spec.InventoryLabels,
		bareMetalInstance.Spec.InventoryPersistentLabels,
		bareMetalInstance.Spec.TemplateID,
		bareMetalInstance.Spec.TemplateParameters,
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to compute desired config version: %w", err)
	}
	bareMetalInstance.Status.DesiredConfigVersion = desiredVersion
	previousJobs := slices.Clone(bareMetalInstance.Status.ProvisioningJobs)
	secureBootRequested := false
	if bareMetalInstance.Status.SecureBootRequested != nil {
		secureBootRequested = *bareMetalInstance.Status.SecureBootRequested
	}
	ctx = provisioning.WithAAPExtraVars(ctx, map[string]any{
		"secure_boot_requested": secureBootRequested,
	})

	result, err := provisioning.RunProvisioningLifecycle(ctx, r.ProvisioningProvider, bareMetalInstance,
		&provisioning.State{Jobs: &bareMetalInstance.Status.ProvisioningJobs, DesiredConfigVersion: desiredVersion},
		provisioning.DefaultMaxJobHistory, r.ProvisionPollIntervalDuration,
		&provisioning.PollCallbacks{
			OnFailed: func(message string) {
				markProvisionRetrying(bareMetalInstance, message)
			},
			OnSuccess: func(_ provisioning.ProvisionStatus) {
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionProvisionTemplateComplete,
					metav1.ConditionTrue,
					"Succeeded",
					"Provision job completed successfully",
				)
			},
		},
		func() bool {
			return provisioning.CheckAPIServerForNonTerminalProvisionJob(
				ctx, r.apiReaderOrClient(), client.ObjectKeyFromObject(bareMetalInstance), &v1alpha1.BareMetalInstance{},
				func(obj client.Object) []opv1alpha1.JobStatus {
					return obj.(*v1alpha1.BareMetalInstance).Status.ProvisioningJobs
				},
			)
		},
		func() error {
			return r.updateStatusWithRetry(ctx, bareMetalInstance, previousJobs)
		},
	)
	if err != nil {
		return result, err
	}

	// Set a progressing condition while provisioning is in-flight. Migrate a
	// retained pre-OSAC-1700 failure to retrying without losing its backend error.
	provisionCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
	if result.RequeueAfter > 0 {
		switch {
		case provisionCond != nil && provisionCond.Reason == v1alpha1.HostConditionReasonTemplateFailed:
			markProvisionRetrying(bareMetalInstance, provisionCond.Message)
		case provisionCond == nil || provisionCond.Reason != v1alpha1.HostConditionReasonRetrying:
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionProvisionTemplateComplete,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonProgressing,
				"Provisioning job in progress",
			)
		}
	}

	return result, nil
}

const (
	networkHandoffTimeout = 15 * time.Minute
	networkRetryInterval  = 30 * time.Second
)

func networkHandoffPowerStep(reason string) (management.PowerState, string, bool) {
	switch reason {
	case v1alpha1.HostConditionReasonPoweringOff:
		return management.PowerOff, v1alpha1.HostConditionReasonPoweringOff, true
	case v1alpha1.HostConditionReasonPoweringOn:
		return management.PowerOn, v1alpha1.HostConditionReasonPoweringOn, true
	default:
		return "", "", false
	}
}

func networkHandoffPendingMessage(
	target management.PowerState,
	setErr error,
	powerStatus *management.PowerStatus,
	getErr error,
) string {
	if errors.Is(setErr, management.ErrTransitioning) {
		return "Management backend reports a power transition in progress"
	}
	if getErr != nil {
		return fmt.Sprintf("GetPowerState failed while waiting for %s: %v", target, getErr)
	}
	if powerStatus == nil {
		return "Management backend returned no power status"
	}
	if powerStatus.IsTransitioning {
		return fmt.Sprintf("Host is transitioning; waiting for %s", target)
	}
	if powerStatus.State != target {
		return fmt.Sprintf("Waiting for %s; observed %s", target, powerStatus.State)
	}
	return fmt.Sprintf("Waiting to observe host power state %s", target)
}

func networkHandoffTimeoutDiagnostic(
	target management.PowerState,
	powerStatus *management.PowerStatus,
	getErr error,
) string {
	diagnostic := fmt.Sprintf("handoff did not observe %s within 15 minutes", target)
	if getErr != nil {
		return diagnostic + fmt.Sprintf(": GetPowerState failed: %v", getErr)
	}
	if powerStatus == nil {
		return diagnostic + ": management backend returned no power status"
	}
	return diagnostic + fmt.Sprintf(": observed %s transitioning=%t", powerStatus.State, powerStatus.IsTransitioning)
}

// reconcileNetworkHandoffPowerCycle powers the host off and back on after its
// port moves to the tenant network. Both steps are persisted in the handoff
// condition and complete only after a matching, non-transitioning observation.
func (r *BareMetalInstanceReconciler) reconcileNetworkHandoffPowerCycle(
	ctx context.Context, bmi *v1alpha1.BareMetalInstance,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	handoffCond := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
	if handoffCond != nil && handoffCond.Status == metav1.ConditionTrue {
		return ctrl.Result{}, nil
	}
	if handoffCond != nil && handoffCond.Reason == v1alpha1.HostConditionReasonNetworkHandoffFailed {
		return ctrl.Result{}, nil
	}

	target, stepReason, validStep := management.PowerOff, v1alpha1.HostConditionReasonPoweringOff, false
	if handoffCond != nil && handoffCond.Status == metav1.ConditionFalse {
		target, stepReason, validStep = networkHandoffPowerStep(handoffCond.Reason)
	}
	if !validStep {
		// Persist PoweringOff and issue SetPower(Off) in this same pass.
		bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
			metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOff,
			"Starting the network handoff power cycle")
		target, stepReason = management.PowerOff, v1alpha1.HostConditionReasonPoweringOff
		handoffCond = bmi.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
	}

	if r.ManagementClient == nil {
		r.failNetworkHandoff(bmi, "management client is not configured")
		return ctrl.Result{}, nil
	}

	setErr := r.ManagementClient.SetPowerState(management.WithOwnerUID(ctx, string(bmi.UID)), bmi.Spec.ExternalHostID, target)
	if setErr != nil && !errors.Is(setErr, management.ErrTransitioning) {
		r.failNetworkHandoff(bmi, fmt.Sprintf("SetPowerState(%s) failed: %v", target, setErr))
		return ctrl.Result{}, nil
	}

	powerStatus, getErr := r.ManagementClient.GetPowerState(ctx, bmi.Spec.ExternalHostID)
	if getErr == nil && powerStatus != nil && !powerStatus.IsTransitioning && powerStatus.State == target {
		if target == management.PowerOff {
			// Off confirmed: request On now, then wait on the next pass for On.
			onErr := r.ManagementClient.SetPowerState(management.WithOwnerUID(ctx, string(bmi.UID)), bmi.Spec.ExternalHostID, management.PowerOn)
			if onErr != nil && !errors.Is(onErr, management.ErrTransitioning) {
				r.failNetworkHandoff(bmi, fmt.Sprintf("SetPowerState(%s) failed: %v", management.PowerOn, onErr))
				return ctrl.Result{}, nil
			}
			message := "Waiting for host power-on to complete"
			if errors.Is(onErr, management.ErrTransitioning) {
				message = networkHandoffPendingMessage(management.PowerOn, onErr, nil, nil)
			}
			bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
				metav1.ConditionFalse, v1alpha1.HostConditionReasonPoweringOn, message)
			return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
		}
		bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
			metav1.ConditionTrue, "Succeeded", "Host power cycle onto the tenant network completed")
		return ctrl.Result{}, nil
	}

	deadline := networkHandoffDeadline(bmi, handoffCond)
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		r.failNetworkHandoff(bmi, networkHandoffTimeoutDiagnostic(target, powerStatus, getErr))
		return ctrl.Result{}, nil
	}

	message := networkHandoffPendingMessage(target, setErr, powerStatus, getErr)
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionFalse, stepReason, message)
	log.V(1).Info("Network handoff power step is pending", "host", bmi.Spec.ExternalHostID, "target", target)
	return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
}

func networkHandoffDeadline(bmi *v1alpha1.BareMetalInstance, handoffCond *metav1.Condition) time.Time {
	readyCond := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkAttachmentsReady)
	if readyCond != nil && !readyCond.LastTransitionTime.IsZero() {
		return readyCond.LastTransitionTime.Add(networkHandoffTimeout)
	}
	if handoffCond != nil && !handoffCond.LastTransitionTime.IsZero() {
		return handoffCond.LastTransitionTime.Add(networkHandoffTimeout)
	}
	return time.Time{}
}

func (r *BareMetalInstanceReconciler) failNetworkHandoff(bmi *v1alpha1.BareMetalInstance, diagnostic string) {
	bmi.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionFalse,
		v1alpha1.HostConditionReasonNetworkHandoffFailed, diagnostic)
	r.recordBMIEvent(bmi, corev1.EventTypeWarning, v1alpha1.HostConditionReasonNetworkHandoffFailed, diagnostic)
}

// interruptNetworkHandoffForDeletion clears an in-flight handoff so deletion
// only waits for the host to be off, not for a create-path power-on to finish.
func interruptNetworkHandoffForDeletion(bmi *v1alpha1.BareMetalInstance) {
	handoff := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete)
	if handoff == nil || handoff.Status == metav1.ConditionTrue {
		return
	}
	if handoff.Reason == v1alpha1.HostConditionReasonNetworkHandoffFailed {
		return
	}
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkHandoffComplete,
		metav1.ConditionFalse, v1alpha1.HostConditionReasonNetworkHandoffFailed,
		"Network handoff was interrupted by deletion")
}

// reconcileNetworkOffboardShutdown powers off the host during deletion BEFORE
// the fabric port moves back to the provisioning network. This ensures tenant
// workloads never run on the provisioning network — the workload stops while
// the port is still on the tenant network, and by the time anything boots on
// provisioning network it is the bare-metal management backend's cleaning image, not the tenant OS.
func (r *BareMetalInstanceReconciler) reconcileNetworkOffboardShutdown(
	ctx context.Context, bmi *v1alpha1.BareMetalInstance,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	offboardCond := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)

	if offboardCond != nil && offboardCond.Status == metav1.ConditionTrue {
		return ctrl.Result{}, nil
	}

	interruptNetworkHandoffForDeletion(bmi)

	if r.ManagementClient == nil {
		return r.failNetworkOffboardPowerOff(ctx, bmi, errors.New("management client is not configured"))
	}

	powerStatus, err := r.ManagementClient.GetPowerState(ctx, bmi.Spec.ExternalHostID)
	if err != nil {
		log.Error(err, "Could not observe host power state during network offboarding", "host", bmi.Spec.ExternalHostID)
		return r.waitForNetworkOffboardPowerState(bmi)
	}
	if powerStatus == nil {
		log.Info("Management backend returned no power status during network offboarding", "host", bmi.Spec.ExternalHostID)
		return r.waitForNetworkOffboardPowerState(bmi)
	}
	if powerStatus.State == management.PowerOff && !powerStatus.IsTransitioning {
		bmi.SetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete,
			metav1.ConditionTrue, "Succeeded",
			"Host powered off; safe to move port to provisioning network")
		log.Info("Offboard shutdown complete", "host", bmi.Spec.ExternalHostID)
		return ctrl.Result{}, nil
	}

	if powerStatus.IsTransitioning || powerStatus.State != management.PowerOn {
		log.Info("Host power state is not yet safe for network cleanup", "host", bmi.Spec.ExternalHostID)
		return r.waitForNetworkOffboardPowerState(bmi)
	}

	if err := r.ManagementClient.SetPowerState(management.WithOwnerUID(ctx, string(bmi.UID)), bmi.Spec.ExternalHostID, management.PowerOff); err != nil {
		if errors.Is(err, management.ErrTransitioning) {
			return r.waitForNetworkOffboardPowerState(bmi)
		}
		return r.failNetworkOffboardPowerOff(ctx, bmi, err)
	}
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete,
		metav1.ConditionFalse, v1alpha1.HostConditionReasonProgressing,
		"Powering off host before moving port to provisioning network")
	log.Info("Triggered offboard shutdown", "host", bmi.Spec.ExternalHostID)
	return ctrl.Result{RequeueAfter: networkRetryInterval}, nil
}

func (r *BareMetalInstanceReconciler) waitForNetworkOffboardPowerState(
	bmi *v1alpha1.BareMetalInstance,
) (ctrl.Result, error) {
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete,
		metav1.ConditionFalse, v1alpha1.HostConditionReasonProgressing,
		"Waiting for a stable host power state before network cleanup")
	return ctrl.Result{RequeueAfter: networkRetryInterval}, nil
}

func (r *BareMetalInstanceReconciler) failNetworkOffboardPowerOff(
	ctx context.Context, bmi *v1alpha1.BareMetalInstance, diagnostic error,
) (ctrl.Result, error) {
	logf.FromContext(ctx).Error(diagnostic, "Failed to request host power off for network offboarding",
		"host", bmi.Spec.ExternalHostID)
	previous := bmi.GetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete)
	if previous == nil || previous.Reason != v1alpha1.HostConditionReasonPowerOffFailed {
		r.recordBMIEvent(bmi, corev1.EventTypeWarning, v1alpha1.HostConditionReasonPowerOffFailed,
			"Power off failed; retrying network offboarding")
	}
	bmi.SetStatusCondition(v1alpha1.HostConditionNetworkOffboardComplete,
		metav1.ConditionFalse, v1alpha1.HostConditionReasonPowerOffFailed,
		"Power off failed; retrying network offboarding")
	return ctrl.Result{RequeueAfter: networkRetryInterval}, nil
}

func (r *BareMetalInstanceReconciler) syncBareMetalInstanceStatus(bareMetalInstance *v1alpha1.BareMetalInstance, powerStatus *management.PowerStatus, reconcileErr error, log logr.Logger) {
	if reconcileErr != nil {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionPowerSynced,
			metav1.ConditionFalse,
			v1alpha1.HostConditionReasonIronicAPIFailure,
			"failed to sync power status",
		)
		log.Error(reconcileErr, "Failed to sync BareMetalInstance power status", "phase", bareMetalInstance.Status.Phase, "condition", v1alpha1.HostConditionPowerSynced)
		return
	}

	if powerStatus == nil {
		return
	}

	poweredOn := powerStatus.State == management.PowerOn
	if poweredOn {
		bareMetalInstance.Status.RunStrategy = v1alpha1.RunStrategyAlways
	} else {
		bareMetalInstance.Status.RunStrategy = v1alpha1.RunStrategyHalted
	}

	if powerStatus.IsTransitioning {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionPowerSynced,
			metav1.ConditionFalse,
			v1alpha1.HostConditionReasonProgressing,
			"node power state is transitioning",
		)
		return
	}

	if bareMetalInstance.Spec.RunStrategy != v1alpha1.RunStrategyUnspecified && bareMetalInstance.Spec.RunStrategy != bareMetalInstance.Status.RunStrategy {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionPowerSynced,
			metav1.ConditionFalse,
			v1alpha1.HostConditionReasonProgressing,
			"waiting for node power state to converge",
		)
	} else if poweredOn {
		bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionPowerSynced, metav1.ConditionTrue,
			v1alpha1.HostConditionReasonPowerOn, "")
		log.Info("BareMetalInstance power status synced", "runStrategy", bareMetalInstance.Status.RunStrategy, "condition", v1alpha1.HostConditionPowerSynced, "conditionStatus", metav1.ConditionTrue, "reason", v1alpha1.HostConditionReasonPowerOn)
	} else {
		bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionPowerSynced, metav1.ConditionTrue,
			v1alpha1.HostConditionReasonPowerOff, "")
		log.Info("BareMetalInstance power status synced", "runStrategy", bareMetalInstance.Status.RunStrategy, "condition", v1alpha1.HostConditionPowerSynced, "conditionStatus", metav1.ConditionTrue, "reason", v1alpha1.HostConditionReasonPowerOff)
	}
}

func (r *BareMetalInstanceReconciler) reconcileRestartTrigger(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Check if restart trigger has changed
	if bareMetalInstance.Spec.RestartTrigger == bareMetalInstance.Status.RestartTrigger {
		return ctrl.Result{}, nil
	}

	log.Info("Restart trigger changed",
		"spec", bareMetalInstance.Spec.RestartTrigger,
		"status", bareMetalInstance.Status.RestartTrigger,
		"hostID", bareMetalInstance.Spec.ExternalHostID)

	// If run strategy is halted, just update the status without triggering restart.
	// status.runStrategy echoes the host's actual power state, so this also covers
	// starting a halted instance and bumping the restart trigger in the same update:
	// spec.runStrategy is already Always while the host is still off. A restart
	// cannot complete before the host is powered on, so acknowledge the trigger and
	// let reconcilePower power the host on.
	if bareMetalInstance.Spec.RunStrategy == v1alpha1.RunStrategyHalted ||
		bareMetalInstance.Status.RunStrategy == v1alpha1.RunStrategyHalted {
		log.Info("RunStrategy is halted, updating restart trigger without restart",
			"trigger", bareMetalInstance.Spec.RestartTrigger,
			"statusRunStrategy", bareMetalInstance.Status.RunStrategy)
		bareMetalInstance.Status.RestartTrigger = bareMetalInstance.Spec.RestartTrigger
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionPowerSynced,
			metav1.ConditionTrue,
			"Completed",
			"Restart trigger updated (instance halted)",
		)
		return ctrl.Result{}, nil
	}

	// Check if restart is already in progress
	restartCond := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionPowerSynced)
	if restartCond != nil && restartCond.Status == metav1.ConditionFalse && restartCond.Reason == v1alpha1.HostConditionReasonProgressing {
		// Check if restart has completed
		if completed, err := r.ManagementClient.IsRestartComplete(ctx, bareMetalInstance.Spec.ExternalHostID); err != nil {
			log.Error(err, "Failed to check restart completion", "hostID", bareMetalInstance.Spec.ExternalHostID)
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionPowerSynced,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonPowerSyncFailed,
				fmt.Sprintf("Failed to check restart completion: %v", err),
			)
			return ctrl.Result{}, err
		} else if completed {
			log.Info("Restart completed successfully", "hostID", bareMetalInstance.Spec.ExternalHostID)
			// Restart completed, update status and continue
		} else {
			// Still in progress, requeue
			log.Info("Restart still in progress", "hostID", bareMetalInstance.Spec.ExternalHostID)
			return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
		}
	} else {
		// No restart in progress, trigger new restart
		result, err := r.triggerRestart(ctx, bareMetalInstance)
		if err != nil {
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionPowerSynced,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonPowerSyncFailed,
				fmt.Sprintf("Failed to trigger restart: %v", err),
			)
			return result, err
		}
		if !result.IsZero() {
			return result, nil
		}
	}

	// Update status to match spec (indicating restart completion)
	bareMetalInstance.Status.RestartTrigger = bareMetalInstance.Spec.RestartTrigger
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionPowerSynced,
		metav1.ConditionTrue,
		"Completed",
		"Restart trigger updated",
	)

	log.Info("Restart trigger reconciled",
		"trigger", bareMetalInstance.Spec.RestartTrigger,
		"hostID", bareMetalInstance.Spec.ExternalHostID)

	return ctrl.Result{}, nil
}

func (r *BareMetalInstanceReconciler) triggerRestart(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	hostID := bareMetalInstance.Spec.ExternalHostID

	// Trigger restart through management backend
	if err := r.ManagementClient.TriggerRestart(management.WithOwnerUID(ctx, string(bareMetalInstance.UID)), hostID); err != nil {
		if errors.Is(err, management.ErrTransitioning) {
			// The host is busy transitioning; the restart was NOT triggered. This is
			// benign backpressure, not a failure — we swallow the error and requeue to
			// retry once the host is idle. Two things must hold for the reason we stamp:
			//   1. It must not be a hard-failure reason (PowerSyncFailed), which would be
			//      surfaced to users as a power-sync failure while we are still retrying.
			//   2. It must NOT be Progressing: reconcileRestartTrigger treats
			//      PowerSynced=False/Progressing as "a restart I already triggered is in
			//      flight — poll IsRestartComplete instead of re-triggering". Nothing was
			//      triggered here, so using Progressing would make the next reconcile poll
			//      for a completion that will never come from us, and on backends where
			//      ErrTransitioning reflects an unrelated power transition it could adopt
			//      that transition as "the restart" and report success with no reboot.
			// PowerSyncRequired satisfies both: it is in the derivation's benign denylist
			// (reported as non-failure) and leaves the in-progress guard false, so the
			// next reconcile re-triggers until a real restart is actually initiated.
			log.Info("Host is already transitioning, will retry restart when host becomes idle", "hostID", hostID)
			bareMetalInstance.SetStatusCondition(
				v1alpha1.HostConditionPowerSynced,
				metav1.ConditionFalse,
				v1alpha1.HostConditionReasonPowerSyncRequired,
				"Host is transitioning, will retry restart when host becomes idle",
			)
			return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
		}
		log.Error(err, "Failed to trigger restart", "hostID", hostID)
		return ctrl.Result{}, fmt.Errorf("failed to trigger restart: %w", err)
	}

	log.Info("Successfully triggered restart", "hostID", hostID)
	bareMetalInstance.SetStatusCondition(
		v1alpha1.HostConditionPowerSynced,
		metav1.ConditionFalse,
		v1alpha1.HostConditionReasonProgressing,
		"Restart operation initiated",
	)

	// Requeue to check for restart completion
	return ctrl.Result{RequeueAfter: r.ManagementRecheckIntervalDuration}, nil
}

// handleDeletion frees the host in the inventory and removes the finalizer.
func (r *BareMetalInstanceReconciler) handleDeletion(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	log.Info("Deleting BareMetalInstance")
	if controllerutil.ContainsFinalizer(bareMetalInstance, bareMetalInstanceOSACNetworkingFinalizer) {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
		log.Info("Waiting for osac-operator ExternalIP cleanup before host teardown")
		pollInterval := r.ManagementRecheckIntervalDuration
		if pollInterval <= 0 {
			pollInterval = DefaultManagementRecheckIntervalDuration
		}
		return ctrl.Result{RequeueAfter: pollInterval}, nil
	}

	var result ctrl.Result
	var done bool
	var err error

	// Read the attachment once and share it with shutdown and cleanup. NotFound
	// finishes network ownership so deletion can proceed. Late orphans are
	// removed by ownerReference GC after the BMI is gone; the NetworkAttachment
	// controller must not fabric-apply against a deleting or missing BMI.
	observedAttachment, err := r.getNetworkAttachmentForDeletion(ctx, bareMetalInstance)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Power off whenever networking cleanup is still owned and a host is
	// assigned, even if the attachment Get returned NotFound (e.g. Create
	// timed out). That avoids releasing the host while it is still on.
	if controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceNetworkingFinalizer) &&
		bareMetalInstance.Spec.ExternalHostID != "" {
		result, err = r.reconcileNetworkOffboardShutdown(ctx, bareMetalInstance)
		if err != nil {
			return result, err
		}
		if !result.IsZero() {
			bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
			return result, nil
		}
	}

	// Delete the attachment (if observed) only after an assigned host is off.
	result, done, err = r.reconcileNetworkingDeletion(ctx, bareMetalInstance, observedAttachment)
	if err != nil {
		return result, err
	}
	if !done {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
		return result, nil
	}

	hostID := bareMetalInstance.Spec.ExternalHostID
	managementPending := controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
	inventoryPending := controllerutil.ContainsFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer)
	needsDeprovision := hostID != "" && bareMetalInstance.Spec.TemplateID != "" && bareMetalInstance.Spec.TemplateID != shared.OsacNoopTemplate
	useLifecycle := managementPending && needsDeprovision
	anyPending := managementPending || inventoryPending
	if anyPending && r.pollEarlierDeprovisionJobs(ctx, bareMetalInstance, useLifecycle) {
		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting
		bareMetalInstance.SetStatusCondition(v1alpha1.HostConditionDeprovisionTemplateComplete, metav1.ConditionFalse,
			v1alpha1.HostConditionReasonProgressing, deprovisionWaitMessage)
		return ctrl.Result{RequeueAfter: r.ProvisionPollIntervalDuration}, nil
	}
	r.clearDeprovisionWaitCondition(bareMetalInstance, useLifecycle, anyPending)

	// Management cleanup
	if managementPending {
		log.Info("Running management cleanup", "finalizer", BareMetalInstanceManagementFinalizer)

		bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseDeleting

		if needsDeprovision {
			if r.ProvisioningProvider == nil {
				log.Error(nil, "Provisioning provider not configured", "templateID", bareMetalInstance.Spec.TemplateID)
				bareMetalInstance.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
				bareMetalInstance.SetStatusCondition(
					v1alpha1.HostConditionDeprovisionTemplateComplete,
					metav1.ConditionFalse,
					v1alpha1.HostConditionReasonTemplateFailed,
					"Provisioning provider not configured",
				)
				return ctrl.Result{}, nil
			}

			result, done, err := r.reconcileDeprovisioning(ctx, bareMetalInstance)
			if err != nil {
				return result, err
			}
			if !done {
				return result, nil
			}
		}

		// Hold the claim and deletion finalizers while an outstanding
		// power request can still act on the Machine.
		powerResult, powerSettled, err := r.reconcilePendingPowerRelease(ctx, bareMetalInstance)
		if err != nil {
			return powerResult, err
		}
		if !powerSettled {
			return powerResult, nil
		}

		controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceManagementFinalizer)
		if err := r.updateDeletionFinalizers(ctx, bareMetalInstance); err != nil {
			return ctrl.Result{}, err
		}
		log.Info("Management cleanup completed")
	}

	// Inventory cleanup
	if !inventoryPending {
		log.Info("No inventory finalizer present, deletion complete")
		return ctrl.Result{}, nil
	}

	if hostID != "" {
		log.Info("Unassigning host from inventory", "InventoryHostID", bareMetalInstance.Spec.ExternalHostID)

		if !inventory.TryLock(hostID) {
			log.Info("Could not acquire lock for host", "InventoryHostID", hostID)
			return ctrl.Result{RequeueAfter: r.TryLockFailPollIntervalDuration}, nil
		}
		defer inventory.Unlock(hostID)

		err := r.InventoryClient.UnassignHost(ctx, hostID, string(bareMetalInstance.UID), inventoryLabelsToRemove(bareMetalInstance))
		if err != nil {
			log.Error(err, "Failed to unassign host in inventory", "InventoryHostID", hostID)
			return ctrl.Result{}, err
		}
	}

	if controllerutil.RemoveFinalizer(bareMetalInstance, BareMetalInstanceInventoryFinalizer) {
		if err := r.updateDeletionFinalizers(ctx, bareMetalInstance); err != nil {
			log.Error(err, "Failed to remove finalizer")
			return ctrl.Result{}, err
		}
	}

	log.Info("Successfully un-fulfilled BareMetalInstance")
	return ctrl.Result{}, nil
}

// updateDeletionFinalizers preserves the job result for the status write in
// Reconcile. Updating finalizers returns the API server's stored status.
func (r *BareMetalInstanceReconciler) updateDeletionFinalizers(ctx context.Context, bmi *v1alpha1.BareMetalInstance) error {
	status := bmi.Status.DeepCopy()
	err := r.Update(ctx, bmi)
	bmi.Status = *status
	return err
}

// deprovisionWaitMessage is the condition message the earlier-attempt gate
// reports while it holds; clearDeprovisionWaitCondition replaces exactly this
// message and nothing else.
const deprovisionWaitMessage = "Waiting for recorded deprovision jobs to finish"

// clearDeprovisionWaitCondition replaces the gate's waiting condition when no
// lifecycle run will update it, so a stalled cleanup does not keep reporting a
// wait. A confirmed teardown completion is preserved.
func (r *BareMetalInstanceReconciler) clearDeprovisionWaitCondition(bmi *v1alpha1.BareMetalInstance, useLifecycle, finalizerPending bool) {
	if useLifecycle || !finalizerPending ||
		provisioning.FindLatestJobByType(bmi.Status.ProvisioningJobs, opv1alpha1.JobTypeDeprovision) == nil {
		return
	}
	if cond := bmi.GetStatusCondition(v1alpha1.HostConditionDeprovisionTemplateComplete); cond == nil || cond.Message != deprovisionWaitMessage {
		return
	}
	bmi.SetStatusCondition(v1alpha1.HostConditionDeprovisionTemplateComplete, metav1.ConditionFalse,
		v1alpha1.HostConditionReasonProgressing, "Recorded deprovision jobs finished")
}

// pollEarlierDeprovisionJobs waits for recorded attempts that the lifecycle
// would otherwise overlook. If teardown skips the lifecycle, check all attempts
// before allowing inventory release.
func (r *BareMetalInstanceReconciler) pollEarlierDeprovisionJobs(ctx context.Context, bmi *v1alpha1.BareMetalInstance, useLifecycle bool) bool {
	jobs := bmi.Status.ProvisioningJobs
	var lifecycleJobID string
	if useLifecycle {
		if latest := provisioning.FindLatestJobByType(jobs, opv1alpha1.JobTypeDeprovision); latest != nil {
			lifecycleJobID = latest.JobID
		}
	}
	waiting := false
	pollJob := func(job *opv1alpha1.JobStatus) {
		status, err := r.ProvisioningProvider.GetDeprovisionStatus(ctx, bmi, job.JobID)
		if err != nil {
			logf.FromContext(ctx).Error(err, "Failed to poll recorded deprovision job", "jobID", job.JobID)
			return
		}
		job.State = status.State
		job.Message = status.MessageWithDetails()
	}
	for i := range jobs {
		job := &jobs[i]
		if job.Type != opv1alpha1.JobTypeDeprovision || job.Target != "" || job.JobID == "" ||
			job.JobID == lifecycleJobID || job.State.IsTerminal() {
			continue
		}
		if r.ProvisioningProvider == nil {
			return true
		}
		pollJob(job)
		waiting = waiting || !job.State.IsTerminal()
	}
	if waiting && lifecycleJobID != "" {
		// AAP purges terminal jobs. While the gate holds, observe the lifecycle
		// job too so its result is recorded before the lifecycle polls it.
		if job := provisioning.FindJobByID(jobs, lifecycleJobID); job != nil && !job.State.IsTerminal() {
			pollJob(job)
		}
	}
	return waiting
}

func (r *BareMetalInstanceReconciler) reconcileDeprovisioning(ctx context.Context, bareMetalInstance *v1alpha1.BareMetalInstance) (ctrl.Result, bool, error) {
	if bareMetalInstance.Status.ProvisioningJobs == nil {
		bareMetalInstance.Status.ProvisioningJobs = []opv1alpha1.JobStatus{}
	}

	result, done, err := provisioning.RunDeprovisioningLifecycle(
		ctx, r.ProvisioningProvider, bareMetalInstance,
		&bareMetalInstance.Status.ProvisioningJobs, provisioning.DefaultMaxJobHistory, r.ProvisionPollIntervalDuration,
	)
	// DeprovisionSkipped is represented as !done + zero result + nil error; treat as done.
	if !done && result.IsZero() && err == nil {
		done = true
	}
	if err != nil {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionDeprovisionTemplateComplete,
			metav1.ConditionFalse,
			v1alpha1.HostConditionReasonTemplateFailed,
			"Deprovision job failed",
		)
		return result, false, err
	}
	if done {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionDeprovisionTemplateComplete,
			metav1.ConditionTrue,
			"Succeeded",
			"Deprovision job completed successfully",
		)
	} else {
		bareMetalInstance.SetStatusCondition(
			v1alpha1.HostConditionDeprovisionTemplateComplete,
			metav1.ConditionFalse,
			v1alpha1.HostConditionReasonProgressing,
			"Deprovision job in progress",
		)
	}
	return result, done, nil
}
