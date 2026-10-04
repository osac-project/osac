/*
Copyright 2025.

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
	"crypto/x509"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	controllerutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	operatorSSHKey "github.com/osac-project/osac/osac-operator/internal/sshkey"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/secretreference"
)

// NewComponentFn is the type of a function that creates a required component
type NewComponentFn func(context.Context, *v1alpha1.ClusterOrder) (*appResource, error)

type appResource struct {
	object   client.Object
	mutateFn controllerutil.MutateFn
}

type component struct {
	name string
	fn   NewComponentFn
}

func (r *ClusterOrderReconciler) components() []component {
	return []component{
		{"Namespace", r.newNamespace},
		{"ServiceAccount", r.newServiceAccount},
		{"RoleBinding", r.newAdminRoleBinding},
		{"HubAccessRoleBinding", r.newHubAccessRoleBinding},
	}
}

// ClusterOrderReconciler reconciles a ClusterOrder object
type ClusterOrderReconciler struct {
	client.Client
	apiReader             client.Reader
	Scheme                *runtime.Scheme
	ClusterOrderNamespace string
	AgentNamespace        string
	NetworkingNamespace   string
	// NetworkingProvisioningEnabled is global.networking.provisioningEnabled.
	NetworkingProvisioningEnabled bool
	// MarkerAwareEndpointDNS opts new endpoints into the BIND generation
	// lifecycle. Existing checkpoints always use generation-aware cleanup.
	MarkerAwareEndpointDNS      bool
	ClustersClient              automaticClustersGetter
	ExternalIPAttachmentsClient automaticExternalIPAttachmentsClient
	managementProbe             managementEndpointProbe
	ManagementRootCAs           *x509.CertPool
	Engine                      *networktask.Engine
	ProvisioningProvider        provisioning.ProvisioningProvider
	StatusPollInterval          time.Duration
	MaxJobHistory               int
	StallThresholds             ClusterOrderStallThresholds
	Recorder                    events.EventRecorder
	// SecretsClient resolves the Cluster's registered SSH-key Secret through
	// the fulfillment private API. The resolved material is passed only as an
	// AAP launch variable; it is never persisted on the ClusterOrder.
	SecretsClient secretreference.SecretsReader
	now           func() time.Time
}

const (
	defaultPreparingInfrastructureStallThreshold = 15 * time.Minute
	defaultControlPlaneStartingStallThreshold    = 30 * time.Minute
	defaultWorkersJoiningStallThreshold          = 20 * time.Minute
	sshKeySystemProjectName                      = "system"
)

// ClusterOrderStallThresholds configures the maximum time a ClusterOrder may spend
// in each provisioning stage before it is reported as stalled.
type ClusterOrderStallThresholds struct {
	PreparingInfrastructure      time.Duration
	ControlPlaneStarting         time.Duration
	WorkersJoining               time.Duration
	WorkersJoiningByInstanceType map[string]time.Duration
}

// DefaultClusterOrderStallThresholds returns the production-safe stall thresholds.
func DefaultClusterOrderStallThresholds() ClusterOrderStallThresholds {
	return ClusterOrderStallThresholds{
		PreparingInfrastructure:      defaultPreparingInfrastructureStallThreshold,
		ControlPlaneStarting:         defaultControlPlaneStartingStallThreshold,
		WorkersJoining:               defaultWorkersJoiningStallThreshold,
		WorkersJoiningByInstanceType: map[string]time.Duration{},
	}
}

func NewClusterOrderReconciler(
	client client.Client,
	apiReader client.Reader,
	scheme *runtime.Scheme,
	clusterOrderNamespace string,
	networkingNamespace string,
	provisioningProvider provisioning.ProvisioningProvider,
	statusPollInterval time.Duration,
	maxJobHistory int,
) *ClusterOrderReconciler {

	if clusterOrderNamespace == "" {
		clusterOrderNamespace = defaultClusterOrderNamespace
	}

	if statusPollInterval <= 0 {
		statusPollInterval = provisioning.DefaultStatusPollInterval
	}

	if maxJobHistory <= 0 {
		maxJobHistory = provisioning.DefaultMaxJobHistory
	}

	return &ClusterOrderReconciler{
		Client:                        client,
		apiReader:                     apiReader,
		Scheme:                        scheme,
		ClusterOrderNamespace:         clusterOrderNamespace,
		NetworkingNamespace:           networkingNamespace,
		NetworkingProvisioningEnabled: true,
		ProvisioningProvider:          provisioningProvider,
		StatusPollInterval:            statusPollInterval,
		MaxJobHistory:                 maxJobHistory,
		StallThresholds:               DefaultClusterOrderStallThresholds(),
		Recorder:                      nil,
		now:                           time.Now,
	}
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces;serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=rolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hypershift.openshift.io,resources=hostedclusters;nodepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=hypershift.openshift.io,resources=hostedcontrolplanes,verbs=get
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list
// +kubebuilder:rbac:groups=osac.openshift.io,resources=subnets,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=externalipattachments,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=externalips,verbs=get;list;watch;delete;patch;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *ClusterOrderReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	instance := &v1alpha1.ClusterOrder{}
	err := r.Client.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	val, exists := instance.Annotations[osacManagementStateAnnotation]
	if instance.ObjectMeta.DeletionTimestamp.IsZero() && exists && val == ManagementStateUnmanaged {
		log.Info("ignoring ClusterOrder due to management-state annotation", "management-state", val)
		return ctrl.Result{}, nil
	}
	if instance.DeletionTimestamp.IsZero() && instance.HasVirtualMachineNodeSet() {
		log.Info("VM worker provisioning is pending implementation")
		return ctrl.Result{}, nil
	}
	if instance.ObjectMeta.DeletionTimestamp.IsZero() {
		for i, request := range instance.Spec.NodeRequests {
			if request.BareMetal == nil || request.BareMetal.InstanceType == "" {
				return ctrl.Result{}, fmt.Errorf("spec.nodeRequests[%d].bareMetal.instanceType is required", i)
			}
		}
	}

	log.Info("start reconcile")

	oldstatus := instance.Status.DeepCopy()

	if instance.ObjectMeta.DeletionTimestamp.IsZero() {
		if err := r.syncWorkerSecurityGroupsUnfilteredCondition(ctx, instance); err != nil {
			return ctrl.Result{}, fmt.Errorf("sync WorkerSecurityGroupsUnfiltered condition: %w", err)
		}
	}

	var res ctrl.Result
	var clusterLookup *fulfillmentClusterLookup
	reconcileAutomaticAttachments := false
	if instance.ObjectMeta.DeletionTimestamp.IsZero() {
		clusterLookup = &fulfillmentClusterLookup{}
		var handled bool
		handled, res, err = r.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		if err == nil {
			updateResult, pollOnly, updateErr := r.handleUpdateWithClusterLookup(ctx, req, instance, clusterLookup)
			res = mergeReconcileResult(res, updateResult)
			err = updateErr
			// Keep normal ClusterOrder updates running while the provider removes
			// the old attachment, but wait to create its replacement until then.
			reconcileAutomaticAttachments = !handled && !pollOnly
		}
	} else {
		res, err = r.handleDelete(ctx, req, instance)
	}

	if err == nil {
		if err := r.persistStatusAndRecordTransitionEvents(ctx, req.NamespacedName, instance, oldstatus); err != nil {
			return res, err
		}
	}
	if err == nil && instance.DeletionTimestamp.IsZero() && reconcileAutomaticAttachments {
		autoAttachmentResult, autoAttachmentErr := r.reconcileAutomaticExternalIPAttachmentsWithLookup(
			ctx, instance, clusterLookup,
		)
		if autoAttachmentErr != nil {
			return res, autoAttachmentErr
		}
		res = mergeReconcileResult(res, autoAttachmentResult)
	}

	log.Info("end reconcile")
	return res, err
}

func (r *ClusterOrderReconciler) persistStatusAndRecordTransitionEvents(
	ctx context.Context,
	key client.ObjectKey,
	instance *v1alpha1.ClusterOrder,
	oldStatus *v1alpha1.ClusterOrderStatus,
) error {
	var transition *statusTransition
	if !equality.Semantic.DeepEqual(instance.Status, *oldStatus) {
		ctrllog.FromContext(ctx).Info("status requires update")
		var err error
		transition, err = r.patchStatusWithRetry(ctx, key, instance.Status)
		if err != nil {
			return err
		}
	}
	if transition != nil {
		r.recordTransitionEventsForStatus(instance, &transition.oldStatus, &transition.newStatus)
	}
	return nil
}

const (
	clusterOrderCreatedEventReason      = v1alpha1.ReasonCreated
	clusterOrderCreatedEventAction      = "Created"
	clusterOrderReadyEventReason        = v1alpha1.ReasonReady
	clusterOrderReadyEventAction        = "Ready"
	clusterOrderProvisioningEventAction = "Provisioning"
	clusterOrderDeletingEventReason     = v1alpha1.ReasonDeleting
	clusterOrderDeletingEventAction     = "Deleting"
	clusterOrderFailedEventAction       = "Failed"
)

// progressingReasonEvents are the Progressing reasons that warrant a Warning event in their
// own right. Unlike the provisioning milestones they have no backing condition, so they are
// detected by a change of reason on the persisted Progressing condition.
var progressingReasonEvents = []struct {
	reason         string
	defaultMessage string
}{
	{v1alpha1.ReasonStalled, "ClusterOrder provisioning stalled"},
	{v1alpha1.ReasonStageUnknown, stageUnknownMessage},
}

func (r *ClusterOrderReconciler) recordTransitionEventsForStatus(instance *v1alpha1.ClusterOrder,
	oldStatus, newStatus *v1alpha1.ClusterOrderStatus) {
	if r.Recorder == nil {
		return
	}

	oldProgressing := apimeta.FindStatusCondition(oldStatus.Conditions, v1alpha1.ConditionProgressing)
	newProgressing := apimeta.FindStatusCondition(newStatus.Conditions, v1alpha1.ConditionProgressing)
	if oldStatus.Phase == "" && len(oldStatus.Conditions) == 0 &&
		(newStatus.Phase != "" || len(newStatus.Conditions) > 0) {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, clusterOrderCreatedEventReason,
			clusterOrderCreatedEventAction, "ClusterOrder created")
	}

	// Each provisioning stage condition emits exactly one event, on the status patch that
	// first persists it as True. The persisted condition is the dedup key: a later reconcile
	// that recomputes the same status produces no patch, so no transition and no event.
	for _, stage := range provisioningStageConditions {
		if apimeta.IsStatusConditionTrue(newStatus.Conditions, stage) &&
			!apimeta.IsStatusConditionTrue(oldStatus.Conditions, stage) {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, stage,
				clusterOrderProvisioningEventAction, "ClusterOrder reached %s",
				humanizeConditionName(stage))
		}
	}

	// Stalled and StageUnknown have no condition of their own -- each is surfaced only as the
	// Progressing condition's reason -- so they are detected by reason change rather than by
	// the stage diff above. The persisted reason is the dedup key, so re-entering the same
	// reason without an intervening change produces no patch and no repeat event.
	for _, reasonEvent := range progressingReasonEvents {
		if newProgressing == nil || newProgressing.Reason != reasonEvent.reason ||
			(oldProgressing != nil && oldProgressing.Reason == reasonEvent.reason) ||
			isRecoveredStallTransition(oldProgressing, newProgressing) {
			continue
		}
		message := newProgressing.Message
		if message == "" {
			message = reasonEvent.defaultMessage
		}
		r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, reasonEvent.reason,
			clusterOrderProvisioningEventAction, "%s", message)
	}

	if oldStatus.Phase != v1alpha1.ClusterOrderPhaseFailed &&
		newStatus.Phase == v1alpha1.ClusterOrderPhaseFailed {
		reason := v1alpha1.ReasonFailed
		message := "ClusterOrder provisioning failed"
		if newProgressing != nil {
			if newProgressing.Reason != "" {
				reason = newProgressing.Reason
			}
			if newProgressing.Message != "" {
				message = fmt.Sprintf("ClusterOrder provisioning failed: %s", newProgressing.Message)
			}
		}
		r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, reason,
			clusterOrderFailedEventAction, "%s", message)
	}

	oldReady := oldStatus.Phase == v1alpha1.ClusterOrderPhaseReady && oldProgressing != nil &&
		oldProgressing.Status == metav1.ConditionFalse
	newReady := newStatus.Phase == v1alpha1.ClusterOrderPhaseReady && newProgressing != nil &&
		newProgressing.Status == metav1.ConditionFalse
	if newReady && !oldReady {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, clusterOrderReadyEventReason,
			clusterOrderReadyEventAction, "ClusterOrder is ready")
	}

	oldDeleting := apimeta.IsStatusConditionTrue(oldStatus.Conditions, v1alpha1.ConditionDeleting)
	newDeleting := apimeta.IsStatusConditionTrue(newStatus.Conditions, v1alpha1.ConditionDeleting)
	// ConditionDeleting must be set alongside Phase=Deleting (see handleDelete).
	if newDeleting && !oldDeleting {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, clusterOrderDeletingEventReason,
			clusterOrderDeletingEventAction, "ClusterOrder entered deleting phase")
	}
}

func isRecoveredStallTransition(oldProgressing, newProgressing *metav1.Condition) bool {
	return oldProgressing != nil && newProgressing != nil &&
		oldProgressing.Reason == v1alpha1.ReasonStageUnknown &&
		newProgressing.Reason == v1alpha1.ReasonStalled
}

type statusTransition struct {
	oldStatus v1alpha1.ClusterOrderStatus
	newStatus v1alpha1.ClusterOrderStatus
}

// clusterOrderConditionsRemovableWhenAbsent are ClusterOrder conditions the
// controller owns and may drop. Their absence in the computed status deletes
// them from the persisted status, rather than leaving the last-known value.
var clusterOrderConditionsRemovableWhenAbsent = []string{
	string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered),
}

// setClusterOrderPhase records the phase and, when it changes, the time of the change, so
// metering can bill the state transition from the moment it happened rather than from when
// feedback noticed it. The time is stamped once per phase change and kept while the phase is
// unchanged, the same pattern as ComputeInstance's RunningConfigSince.
func setClusterOrderPhase(status *v1alpha1.ClusterOrderStatus, phase v1alpha1.ClusterOrderPhaseType) {
	if status.Phase == phase {
		return
	}
	status.Phase = phase
	now := metav1.Now()
	status.PhaseTransitionTime = &now
}

func (r *ClusterOrderReconciler) patchStatusWithRetry(ctx context.Context, key client.ObjectKey, computed v1alpha1.ClusterOrderStatus) (*statusTransition, error) {
	var transition *statusTransition
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &v1alpha1.ClusterOrder{}
		if err := r.apiReader.Get(ctx, key, latest); err != nil {
			return err
		}
		base := latest.DeepCopy()
		deleting := !latest.DeletionTimestamp.IsZero()
		terminalPhase := latest.Status.Phase == v1alpha1.ClusterOrderPhaseFailed ||
			latest.Status.Phase == v1alpha1.ClusterOrderPhaseDeleting || deleting
		workerUnavailable := apimeta.IsStatusConditionTrue(latest.Status.Conditions,
			v1alpha1.ConditionFulfillmentServiceUnavailable)
		workerPending := !terminalPhase && computed.Phase == v1alpha1.ClusterOrderPhaseReady &&
			latest.HasBareMetalNodeSet() && (workerUnavailable || !bareMetalWorkersReady(latest))
		switch {
		case deleting:
			latest.Status.Phase = v1alpha1.ClusterOrderPhaseDeleting
		case terminalPhase:
			// A stale reconcile must not revive a terminal order.
		case workerPending:
			setClusterOrderPhase(&latest.Status, v1alpha1.ClusterOrderPhaseProgressing)
		default:
			setClusterOrderPhase(&latest.Status, computed.Phase)
		}
		latest.Status.ClusterReference = computed.ClusterReference
		latest.Status.ObservedVersion = computed.ObservedVersion
		latest.Status.UpgradeObservation = computed.UpgradeObservation
		latest.Status.NodeRequests = computed.NodeRequests
		latest.Status.ProvisioningJobs = computed.ProvisioningJobs
		latest.Status.DesiredConfigVersion = computed.DesiredConfigVersion
		latest.Status.ApiEndpoint = computed.ApiEndpoint
		latest.Status.IngressEndpoint = computed.IngressEndpoint
		latest.Status.APIURL = computed.APIURL
		latest.Status.ConsoleURL = computed.ConsoleURL
		latest.Status.APIDNSRecordsPublishedTime = computed.APIDNSRecordsPublishedTime
		latest.Status.IngressDNSBaseDomain = computed.IngressDNSBaseDomain
		// Workers[] and its aggregate counts are owned by the BareMetalWorkerReconciler.
		// Leave them from the fresh read so a concurrent worker status update is preserved.
		for _, conditionType := range clusterOrderConditionsRemovableWhenAbsent {
			// A condition this controller may remove must also disappear from the
			// persisted status; merging computed conditions only ever sets them.
			if apimeta.FindStatusCondition(computed.Conditions, conditionType) == nil {
				apimeta.RemoveStatusCondition(&latest.Status.Conditions, conditionType)
			}
		}
		for _, c := range computed.Conditions {
			if c.Type == v1alpha1.ConditionFulfillmentServiceUnavailable {
				// This condition is owned by the worker reconciler. Preserve the
				// value from the fresh read in both directions; a stale computed
				// snapshot must not reintroduce or clear a transport outage.
				continue
			}
			if c.Type == v1alpha1.ConditionWorkersFailed || c.Type == v1alpha1.ConditionWorkersStalled ||
				(terminalPhase && c.Type == v1alpha1.ConditionProgressing) ||
				(deleting && c.Type == v1alpha1.ConditionDeleting) ||
				c.Type == string(v1alpha1.ClusterOrderConditionAddOnOperatorsReady) {
				continue
			}
			apimeta.SetStatusCondition(&latest.Status.Conditions, c)
		}
		if deleting {
			latest.SetStatusCondition(v1alpha1.ConditionDeleting, metav1.ConditionTrue,
				"ClusterOrder is being deleted", v1alpha1.ReasonDeleting)
		}
		if workerPending {
			latest.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
				humanizeConditionName(v1alpha1.ReasonWorkersJoining), v1alpha1.ReasonWorkersJoining)
		}
		if equality.Semantic.DeepEqual(base.Status, latest.Status) {
			return nil
		}
		if err := r.Status().Patch(ctx, latest, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		transition = &statusTransition{oldStatus: base.Status, newStatus: latest.Status}
		return nil
	})
	return transition, err
}

func NamespacePredicate(namespace string) predicate.Predicate {
	return predicate.NewPredicateFuncs(
		func(obj client.Object) bool {
			return obj.GetNamespace() == namespace
		},
	)
}

// SetupWithManager sets up the controller with the Manager.
func (r *ClusterOrderReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	labelPredicate, err := predicate.LabelSelectorPredicate(metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      osacClusterOrderNameLabel,
				Operator: metav1.LabelSelectorOpExists,
			},
		},
	})
	if err != nil {
		return err
	}

	// Get the local manager from the multicluster manager
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return fmt.Errorf("local manager is nil")
	}

	// Management endpoint probes are synchronous and can take several seconds.
	// Keep slow probes for one order from blocking unrelated ClusterOrders.
	return ctrl.NewControllerManagedBy(localMgr).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: 4}).
		For(&v1alpha1.ClusterOrder{}, builder.WithPredicates(NamespacePredicate(r.ClusterOrderNamespace))).
		Watches(
			&corev1.Namespace{},
			handler.EnqueueRequestsFromMapFunc(r.mapObjectToCluster),
			builder.WithPredicates(labelPredicate),
		).
		Watches(
			&corev1.ServiceAccount{},
			handler.EnqueueRequestsFromMapFunc(r.mapObjectToCluster),
			builder.WithPredicates(labelPredicate),
		).
		Watches(
			&rbacv1.RoleBinding{},
			handler.EnqueueRequestsFromMapFunc(r.mapObjectToCluster),
			builder.WithPredicates(labelPredicate),
		).
		Watches(
			&hypershiftv1beta1.HostedCluster{},
			handler.EnqueueRequestsFromMapFunc(r.mapObjectToCluster),
			builder.WithPredicates(labelPredicate),
		).
		Watches(
			&hypershiftv1beta1.NodePool{},
			handler.EnqueueRequestsFromMapFunc(r.mapObjectToCluster),
			builder.WithPredicates(labelPredicate),
		).
		Watches(
			&corev1.Service{},
			handler.EnqueueRequestsFromMapFunc(r.mapControlPlaneServiceToCluster),
		).
		Watches(
			&v1alpha1.Subnet{},
			handler.EnqueueRequestsFromMapFunc(r.mapSubnetToCluster),
			builder.WithPredicates(NetworkingNamespacePredicate(r.NetworkingNamespace)),
		).
		Watches(
			&v1alpha1.NetworkClass{},
			handler.EnqueueRequestsFromMapFunc(r.mapNetworkClassToClusters),
			builder.WithPredicates(NetworkingNamespacePredicate(r.NetworkingNamespace)),
		).
		Watches(
			&v1alpha1.ExternalIPAttachment{},
			handler.EnqueueRequestsFromMapFunc(r.mapAutomaticAttachmentToCluster),
			builder.WithPredicates(NetworkingNamespacePredicate(r.NetworkingNamespace)),
		).
		Watches(
			&v1alpha1.ExternalIP{},
			handler.EnqueueRequestsFromMapFunc(r.mapAutomaticExternalIPToCluster),
			builder.WithPredicates(NetworkingNamespacePredicate(r.NetworkingNamespace)),
		).
		Complete(r)
}

// mapObjectToClusterOrder maps a labeled management-cluster object to the
// ClusterOrder in the controller's namespace. It is shared by controllers that
// need to reconcile from HostedCluster and NodePool changes.
func mapObjectToClusterOrder(ctx context.Context, obj client.Object,
	reader client.Reader, namespace string) []reconcile.Request {
	log := ctrllog.FromContext(ctx)

	clusterOrderName, exists := obj.GetLabels()[osacClusterOrderNameLabel]
	if !exists {
		return nil
	}

	// Verify that the referenced ClusterOrder exists in this controller's namespace
	// to filter out notifications for resources managed by other controller instances
	clusterOrder := &v1alpha1.ClusterOrder{}
	key := client.ObjectKey{
		Name:      clusterOrderName,
		Namespace: namespace,
	}
	if err := reader.Get(ctx, key, clusterOrder); err != nil {
		// ClusterOrder doesn't exist in our namespace, ignore this notification
		log.V(2).Info("ignoring notification for resource not managed by this controller instance",
			"kind", obj.GetObjectKind().GroupVersionKind().Kind,
			"namespace", obj.GetNamespace(),
			"name", obj.GetName(),
			"clusterorder", clusterOrderName,
			"controller_namespace", namespace,
		)
		return nil
	}

	log.Info("mapped change notification",
		"kind", obj.GetObjectKind().GroupVersionKind().Kind,
		"namespace", obj.GetNamespace(),
		"name", obj.GetName(),
		"clusterorder", clusterOrderName,
	)

	return []reconcile.Request{
		{
			NamespacedName: key,
		},
	}
}

// mapObjectToCluster maps an event for a watched object to the associated
// ClusterOrder resource.
func (r *ClusterOrderReconciler) mapObjectToCluster(ctx context.Context, obj client.Object) []reconcile.Request {
	return mapObjectToClusterOrder(ctx, obj, r.Client, r.ClusterOrderNamespace)
}

func (r *ClusterOrderReconciler) mapControlPlaneServiceToCluster(
	ctx context.Context, obj client.Object,
) []reconcile.Request {
	service, ok := obj.(*corev1.Service)
	if !ok || service.Name != "kube-apiserver" {
		return nil
	}
	hostedClusters := &hypershiftv1beta1.HostedClusterList{}
	if err := r.List(ctx, hostedClusters); err != nil {
		return nil
	}
	for i := range hostedClusters.Items {
		hc := &hostedClusters.Items[i]
		if hostedControlPlaneNamespace(hc) == service.Namespace {
			return r.mapObjectToCluster(ctx, hc)
		}
	}
	return nil
}

func (r *ClusterOrderReconciler) mapSubnetToCluster(ctx context.Context, obj client.Object) []reconcile.Request {
	subnet, ok := obj.(*v1alpha1.Subnet)
	if !ok || subnet.Namespace != r.NetworkingNamespace {
		return nil
	}
	orders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, orders, client.InNamespace(r.ClusterOrderNamespace)); err != nil {
		return nil
	}
	requests := make([]reconcile.Request, 0, 1)
	subnetID := subnet.Labels[osacSubnetIDLabel]
	for i := range orders.Items {
		order := &orders.Items[i]
		if order.Spec.NetworkAttachment == nil {
			continue
		}
		ref := order.Spec.NetworkAttachment.SubnetRef
		// New ClusterOrders carry the immutable Fulfillment Subnet ID. Keep the
		// name comparison for older orders that predate that API contract.
		if ref == subnetID || ref == subnet.Name {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(order)})
		}
	}
	return requests
}

// mapNetworkClassToClusters enqueues the namespace's ClusterOrders when the
// deployment's NetworkClass changes, because WorkerSecurityGroupsUnfiltered is
// derived from its status.
func (r *ClusterOrderReconciler) mapNetworkClassToClusters(ctx context.Context, obj client.Object) []reconcile.Request {
	if _, ok := obj.(*v1alpha1.NetworkClass); !ok || obj.GetNamespace() != r.NetworkingNamespace {
		return nil
	}
	orders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, orders, client.InNamespace(r.ClusterOrderNamespace)); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to map NetworkClass to ClusterOrders")
		return nil
	}
	requests := make([]reconcile.Request, 0, len(orders.Items))
	for i := range orders.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&orders.Items[i])})
	}
	return requests
}

func (r *ClusterOrderReconciler) mapAutomaticAttachmentToCluster(ctx context.Context, obj client.Object) []reconcile.Request {
	attachment, ok := obj.(*v1alpha1.ExternalIPAttachment)
	if !ok || attachment.Spec.Cluster == nil || attachment.Labels[autoCreatedLabel] != labelValueTrue {
		return nil
	}
	clusterID := attachment.Labels[autoCreatedForLabel]
	if clusterID == "" {
		return nil
	}
	orders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, orders, client.InNamespace(r.ClusterOrderNamespace),
		client.MatchingLabels{osacClusterOrderIDLabel: clusterID}); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to map automatic attachment to ClusterOrder",
			"attachment", attachment.Name, "clusterID", clusterID)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(orders.Items))
	for i := range orders.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&orders.Items[i])})
	}
	return requests
}

func (r *ClusterOrderReconciler) mapAutomaticExternalIPToCluster(ctx context.Context, obj client.Object) []reconcile.Request {
	ip, ok := obj.(*v1alpha1.ExternalIP)
	if !ok || ip.Labels[autoCreatedLabel] != labelValueTrue ||
		ip.Labels[autoCreatedKindLabel] != autoCreatedKindCluster ||
		ip.Labels[autoCreatedEndpointLabel] != autoCreatedEndpointIngress {
		return nil
	}
	clusterID := ip.Labels[autoCreatedForLabel]
	tenant := ip.Annotations[networktask.TenantAnnotation]
	if clusterID == "" || tenant == "" || ip.Annotations[ownerReferenceAnnotation] != clusterID {
		return nil
	}
	orders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, orders, client.InNamespace(r.ClusterOrderNamespace),
		client.MatchingLabels{osacClusterOrderIDLabel: clusterID}); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to map automatic ExternalIP to ClusterOrder",
			"externalIP", ip.Name, "clusterID", clusterID)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(orders.Items))
	for i := range orders.Items {
		order := &orders.Items[i]
		if order.Annotations[networktask.TenantAnnotation] != tenant {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(order)})
	}
	return requests
}

func (r *ClusterOrderReconciler) handleUpdate(ctx context.Context, req reconcile.Request, instance *v1alpha1.ClusterOrder) (ctrl.Result, error) {
	result, _, err := r.handleUpdateWithClusterLookup(ctx, req, instance, nil)
	return result, err
}

func (r *ClusterOrderReconciler) handleUpdateWithClusterLookup(
	ctx context.Context,
	_ reconcile.Request,
	instance *v1alpha1.ClusterOrder,
	clusterLookup *fulfillmentClusterLookup,
) (ctrl.Result, bool, error) {
	log := ctrllog.FromContext(ctx)
	if clusterOrderUsesEndpointLifecycle(instance) {
		cluster, err := r.lookupFulfillmentCluster(ctx, instance, clusterLookup)
		if err != nil {
			if result, handled, pollErr := r.handleFulfillmentLookupFailure(ctx, instance); handled || pollErr != nil {
				return result, handled && pollErr == nil, pollErr
			}
			return ctrl.Result{}, false, fmt.Errorf("get Fulfillment Cluster for deletion gate: %w", err)
		}
		if cluster != nil && cluster.GetMetadata() != nil && cluster.GetMetadata().HasDeletionTimestamp() {
			// Fulfillment may have reclaimed an unmanaged order before deleting
			// its ExternalIP children. Keep DNS cleanup ahead of any normal
			// component/provisioning reconciliation while that deletion drains.
			handled, result, cleanupErr := r.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
			if cleanupErr != nil {
				return result, false, cleanupErr
			}
			if handled {
				return result, false, nil
			}
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, false, nil
		}
	}

	r.initializeStatusConditions(instance)
	if instance.Status.Phase == "" {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
	}
	if instance.Status.Phase == v1alpha1.ClusterOrderPhaseProgressing {
		r.initializeProgressingStage(instance)
	}

	if !controllerutil.ContainsFinalizer(instance, osacFinalizer) {
		base := instance.DeepCopy()
		controllerutil.AddFinalizer(instance, osacFinalizer)
		if err := r.Patch(ctx, instance, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, false, err
		}
	}

	for _, component := range r.components() {
		log.Info("handling component", "component", component.name)

		resource, err := component.fn(ctx, instance)
		if err != nil {
			log.Error(err, "failed to mutate resource", "component", component.name)
			return ctrl.Result{}, false, err
		}

		result, err := controllerutil.CreateOrUpdate(ctx, r.Client, resource.object, resource.mutateFn)
		if err != nil {
			log.Error(err, "failed to create or update component", "component", component.name)
			return ctrl.Result{}, false, err
		}
		switch result {
		case controllerutil.OperationResultCreated:
			log.Info("created component", "component", component.name)
		case controllerutil.OperationResultUpdated:
			log.Info("updated component", "component", component.name)
		}
	}

	instance.SetStatusCondition(v1alpha1.ConditionNamespaceCreated, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)

	// Compute config version from spec
	if err := r.handleDesiredConfigVersion(instance); err != nil {
		return ctrl.Result{}, false, err
	}

	// Handle provisioning via provider (hybrid approach: job tracking + HC watching)
	provisionResult, err := r.handleProvisioning(ctx, instance)
	if err != nil {
		return ctrl.Result{}, false, err
	}

	ns, err := r.findNamespace(ctx, instance)
	if err != nil {
		return ctrl.Result{}, false, err
	}

	hc, err := r.findHostedCluster(ctx, instance, ns.GetName())
	if err != nil {
		return ctrl.Result{}, false, err
	}
	if hc != nil {
		if err := r.handleHostedClusterWithClusterLookup(ctx, instance, hc, clusterLookup); err != nil {
			return ctrl.Result{}, false, err
		}
	} else if instance.Status.Phase != v1alpha1.ClusterOrderPhaseFailed &&
		instance.Status.Phase != v1alpha1.ClusterOrderPhaseDeleting {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
		r.setProgressingStage(instance, v1alpha1.ReasonControlPlaneStarting)
	}

	// If provision job needs polling, requeue for status updates.
	result := r.withStallRequeue(instance, provisionResult)
	if clusterOrderUsesEndpointLifecycle(instance) {
		// Management publication is rechecked even after it becomes ready, and
		// route/InfraEnv status changes do not all have dedicated watches.
		result = mergeReconcileResult(result, ctrl.Result{RequeueAfter: r.StatusPollInterval})
	}
	return result, false, nil
}

func (r *ClusterOrderReconciler) handleFulfillmentLookupFailure(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (ctrl.Result, bool, error) {
	latest := provisioning.FindLatestJobByType(instance.Status.ProvisioningJobs, v1alpha1.JobTypeProvision)
	if latest == nil || latest.State.IsTerminal() || !provisioning.HasJobID(latest) {
		return ctrl.Result{}, false, nil
	}
	// Keep polling an already-launched job, but do not run the normal path that
	// could launch a new job or publish endpoint state during the outage.
	result, err := r.pollExistingProvisionJob(ctx, instance, latest)
	if err != nil {
		return result, true, err
	}
	// Leave the status transition in memory. Reconcile's normal status pass
	// persists it and records the corresponding event against oldstatus; writing
	// it here first would make that transition invisible to the event recorder.
	return result, true, nil
}

func (r *ClusterOrderReconciler) pollExistingProvisionJob(
	ctx context.Context, instance *v1alpha1.ClusterOrder, latest *v1alpha1.JobStatus,
) (ctrl.Result, error) {
	result, err := provisioning.PollJob(ctx, r.ProvisioningProvider, instance,
		r.provisionState(instance), latest, r.StatusPollInterval, r.provisioningCallbacks(instance))
	if err != nil {
		return result, err
	}
	return result, nil
}

func (r *ClusterOrderReconciler) handleHostedCluster(ctx context.Context, instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster) error {
	return r.handleHostedClusterWithClusterLookup(ctx, instance, hc, nil)
}

func (r *ClusterOrderReconciler) handleHostedClusterWithClusterLookup(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
	clusterLookup *fulfillmentClusterLookup,
) error {

	log := ctrllog.FromContext(ctx)
	priorPhase := instance.Status.Phase

	name := hc.GetName()
	instance.SetClusterReferenceHostedClusterName(name)
	instance.SetStatusCondition(v1alpha1.ConditionControlPlaneCreated, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)

	if hostedClusterControlPlaneIsAvailable(hc) {
		log.Info("hosted control plane is available", "clusterorder", instance.GetName())
		instance.SetStatusCondition(v1alpha1.ConditionControlPlaneAvailable, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
	}

	if instance.Status.Phase == v1alpha1.ClusterOrderPhaseProgressing {
		// The milestone conditions above are sticky, so they keep describing the furthest
		// point ever observed. The Progressing reason is deliberately not sticky: when the
		// HostedCluster reports nothing we cannot claim any stage is in flight, so the
		// reason reports StageUnknown until a signal comes back.
		if hostedClusterSignalsAreUnavailable(hc) {
			r.setProgressingStageUnknown(instance)
		} else {
			r.advanceProgressingStage(instance)
		}
	}

	usesCaaSEndpointLifecycle := clusterOrderUsesEndpointLifecycle(instance)
	autoExternalAccess := false
	fulfillmentDeleting := false
	if usesCaaSEndpointLifecycle {
		cluster, err := r.lookupFulfillmentCluster(ctx, instance, clusterLookup)
		if err != nil {
			return fmt.Errorf("get Fulfillment Cluster for endpoint lifecycle: %w", err)
		}
		if cluster != nil {
			autoExternalAccess = cluster.GetSpec().GetAutoExternalIpAttachment()
			if metadata := cluster.GetMetadata(); metadata != nil {
				fulfillmentDeleting = metadata.HasDeletionTimestamp()
			}
			// Only a confirmed Cluster with the legacy flag disabled selects
			// annotation-backed endpoint discovery. A missing lookup keeps the
			// CaaS lifecycle active so endpoint readiness fails closed.
			usesCaaSEndpointLifecycle = clusterOrderUsesAutomaticEndpointLifecycle(
				instance, autoExternalAccess,
			)
		}
	}

	// Fetch the node pools and handle them:
	nodePools := &hypershiftv1beta1.NodePoolList{}
	if err := r.List(ctx, nodePools, client.InNamespace(hc.Namespace), labelSelectorFromInstance(instance)); err != nil {
		return err
	}
	if err := r.handleNodePools(ctx, instance, nodePools); err != nil {
		return err
	}
	workersReady := nodePoolsMatchRequests(instance.Spec.NodeRequests, nodePools.Items)
	if workersReady {
		instance.SetStatusCondition(v1alpha1.ConditionWorkersReady, metav1.ConditionTrue,
			"All requested workers are ready.", v1alpha1.ReasonAsExpected)
	} else {
		instance.SetStatusCondition(v1alpha1.ConditionWorkersReady, metav1.ConditionFalse,
			"Workers are still joining.", v1alpha1.ReasonWorkersJoining)
	}
	hcp, err := fetchHostedControlPlane(ctx, r.Client, hc)
	if err != nil {
		return err
	}
	recordObservedClusterVersions(instance, hc, hcp, nodePools.Items)
	recordUpgradeObservations(instance, hc, nodePools.Items)
	if usesCaaSEndpointLifecycle {
		if err := r.reconcileClusterEndpointLifecycle(ctx, instance, hc, autoExternalAccess, fulfillmentDeleting); err != nil {
			return err
		}
	} else {
		reconcileVIPEndpoints(instance)
	}
	// Endpoint jobs persist ClusterOrder status as they run. Do not compute
	// Ready until those writes are done and the final readiness gate can run.
	finalizeReadyIfProvisioned(log, instance, hc, nodePools.Items)
	r.reconcileClusterOrderReadiness(instance, hc, usesCaaSEndpointLifecycle, priorPhase)
	return nil
}

func bareMetalWorkersReady(instance *v1alpha1.ClusterOrder) bool {
	if instance == nil {
		return false
	}
	if !instance.HasBareMetalNodeSet() {
		return true
	}
	if instance.Status.DesiredWorkers == nil ||
		instance.Status.CurrentWorkers == nil ||
		instance.Status.ReadyWorkers == nil {
		return false
	}
	if apimeta.IsStatusConditionTrue(instance.Status.Conditions, v1alpha1.ConditionWorkersFailed) {
		return false
	}
	// An unknown observation must not promote readiness from a stale ready
	// summary: the worker controller leaves the last-known counts in place while
	// the fulfillment service is unavailable.
	if apimeta.IsStatusConditionTrue(instance.Status.Conditions, v1alpha1.ConditionFulfillmentServiceUnavailable) {
		return false
	}
	requestedWorkers := int32(0)
	for _, nodeRequest := range instance.Spec.NodeRequests {
		if !nodeRequest.IsBareMetal() {
			continue
		}
		if nodeRequest.NumberOfNodes <= 0 {
			return false
		}
		if int(requestedWorkers) > math.MaxInt32-nodeRequest.NumberOfNodes {
			return false
		}
		requestedWorkers += int32(nodeRequest.NumberOfNodes)
	}
	if requestedWorkers <= 0 || *instance.Status.DesiredWorkers != requestedWorkers {
		return false
	}
	return *instance.Status.ReadyWorkers >= *instance.Status.DesiredWorkers &&
		*instance.Status.CurrentWorkers >= *instance.Status.DesiredWorkers
}

func (r *ClusterOrderReconciler) reconcileClusterOrderReadiness(
	instance *v1alpha1.ClusterOrder,
	hostedCluster *hypershiftv1beta1.HostedCluster,
	requiresEndpointLifecycle bool,
	priorPhase v1alpha1.ClusterOrderPhaseType,
) {
	if hostedCluster == nil {
		return
	}
	if instance.Status.Phase == v1alpha1.ClusterOrderPhaseFailed ||
		instance.Status.Phase == v1alpha1.ClusterOrderPhaseDeleting {
		return
	}
	if !hostedClusterControlPlaneIsAvailable(hostedCluster) || !hostedClusterIsReady(hostedCluster) {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
		r.setProgressingStage(instance, deriveProvisioningSubStage(hostedCluster))
		return
	}

	instance.SetStatusCondition(v1alpha1.ConditionClusterAvailable, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
	if requiresEndpointLifecycle && r.Engine != nil && r.Engine.ProvisioningEnabled() &&
		!apimeta.IsStatusConditionTrue(instance.Status.Conditions, string(v1alpha1.ClusterOrderConditionEndpointsReady)) &&
		!r.clusterOrderHasTransientEndpointProbeFailure(instance, priorPhase) {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
		instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
			humanizeConditionName(endpointReasonProgressing), endpointReasonProgressing)
		return
	}

	if instance.HasBareMetalNodeSet() && !bareMetalWorkersReady(instance) {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
		instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
			humanizeConditionName(v1alpha1.ReasonWorkersJoining), v1alpha1.ReasonWorkersJoining)
		return
	}

	setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseReady)
	instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
}

func (r *ClusterOrderReconciler) endpointProbeFailureGracePeriod() time.Duration {
	pollInterval := r.StatusPollInterval
	if pollInterval <= 0 {
		pollInterval = provisioning.DefaultStatusPollInterval
	}
	return time.Duration(endpointProbeGracePollIntervals) * pollInterval
}

func (r *ClusterOrderReconciler) clusterOrderHasTransientEndpointProbeFailure(
	instance *v1alpha1.ClusterOrder,
	priorPhase v1alpha1.ClusterOrderPhaseType,
) bool {
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	return clusterOrderHasTransientEndpointProbeFailure(
		instance, priorPhase, now, r.endpointProbeFailureGracePeriod(),
	)
}

func (r *ClusterOrderReconciler) setProgressingStage(instance *v1alpha1.ClusterOrder, stage string) {
	instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
		humanizeConditionName(stage), stage)
}

func (r *ClusterOrderReconciler) initializeProgressingStage(instance *v1alpha1.ClusterOrder) {
	progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
	if progressing == nil || progressing.Reason == "" || progressing.Reason == v1alpha1.ReasonProgressing {
		r.setProgressingStage(instance, v1alpha1.ConditionAccepted)
	}
}

// provisioningStageConditions are the ClusterOrder conditions that each mark a provisioning
// milestone, in the order they are reached. They double as the provisioning event vocabulary:
// reaching one emits a single event named after the condition.
var provisioningStageConditions = []string{
	v1alpha1.ConditionAccepted,
	v1alpha1.ConditionControlPlaneCreated,
	v1alpha1.ConditionControlPlaneAvailable,
	v1alpha1.ConditionClusterAvailable,
}

// stageUnknownMessage explains why no provisioning stage can be named. It is the
// Progressing condition message and the body of the StageUnknown event.
const stageUnknownMessage = "Provisioning stage unknown: HostedCluster signals are unavailable"

// hostedClusterSignalsAreUnavailable reports whether the HostedCluster carries no status
// signal at all, which happens while the management cluster is unreachable or before
// HyperShift has published any condition. An empty condition set is not evidence that
// provisioning is at an early stage -- it is evidence that the stage cannot be read.
func hostedClusterSignalsAreUnavailable(hc *hypershiftv1beta1.HostedCluster) bool {
	return len(hc.Status.Conditions) == 0
}

// setProgressingStageUnknown overrides the current stage reason while the provider signals
// are unreadable. It overrides rather than preserves the prior stage so an observability
// outage is never reported as continued progress; recovery happens on the next reconcile
// that sees signals, when advanceProgressingStage restores the furthest milestone.
func (r *ClusterOrderReconciler) setProgressingStageUnknown(instance *v1alpha1.ClusterOrder) {
	instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
		stageUnknownMessage, v1alpha1.ReasonStageUnknown)
}

func (r *ClusterOrderReconciler) advanceProgressingStage(instance *v1alpha1.ClusterOrder) {
	furthest := ""
	for _, cond := range provisioningStageConditions {
		if apimeta.IsStatusConditionTrue(instance.Status.Conditions, cond) {
			furthest = cond
		}
	}
	if furthest != "" {
		r.setProgressingStage(instance, furthest)
	}
}

func (r *ClusterOrderReconciler) withStallRequeue(instance *v1alpha1.ClusterOrder, result ctrl.Result) ctrl.Result {
	stallResult := r.detectProvisioningStall(instance)
	if stallResult.RequeueAfter > 0 &&
		(result.RequeueAfter == 0 || stallResult.RequeueAfter < result.RequeueAfter) {
		result.RequeueAfter = stallResult.RequeueAfter
	}
	return result
}

// detectProvisioningStall updates the Progressing condition once the current
// provisioning stage exceeds its threshold and returns the precise next check time.
func (r *ClusterOrderReconciler) detectProvisioningStall(instance *v1alpha1.ClusterOrder) ctrl.Result {
	if instance.Status.Phase != v1alpha1.ClusterOrderPhaseProgressing {
		return ctrl.Result{}
	}

	progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
	if progressing == nil || progressing.Status != metav1.ConditionTrue {
		return ctrl.Result{}
	}

	stageStartedAt, threshold, found := r.provisioningStageTiming(instance, progressing.Reason)
	if !found || stageStartedAt.IsZero() {
		return ctrl.Result{}
	}

	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	elapsed := now.Sub(stageStartedAt)
	if elapsed >= threshold {
		instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
			fmt.Sprintf("Stalled at %s", humanizeConditionName(progressing.Reason)), v1alpha1.ReasonStalled)
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}
	}

	return ctrl.Result{RequeueAfter: threshold - elapsed}
}

func (r *ClusterOrderReconciler) provisioningStageTiming(instance *v1alpha1.ClusterOrder, stage string) (time.Time, time.Duration, bool) {
	thresholds := r.StallThresholds
	if thresholds.PreparingInfrastructure <= 0 {
		thresholds.PreparingInfrastructure = defaultPreparingInfrastructureStallThreshold
	}
	if thresholds.ControlPlaneStarting <= 0 {
		thresholds.ControlPlaneStarting = defaultControlPlaneStartingStallThreshold
	}
	if thresholds.WorkersJoining <= 0 {
		thresholds.WorkersJoining = defaultWorkersJoiningStallThreshold
	}

	// A stage names the milestone reached; the condition below names the milestone the
	// clock starts from. They are usually the same, but not always -- see the shared
	// case for the workers-joining window.
	conditionType := ""
	threshold := time.Duration(0)
	switch stage {
	case v1alpha1.ConditionAccepted:
		conditionType = v1alpha1.ConditionAccepted
		threshold = thresholds.PreparingInfrastructure
	case v1alpha1.ConditionControlPlaneCreated:
		conditionType = v1alpha1.ConditionControlPlaneCreated
		threshold = thresholds.ControlPlaneStarting
	case v1alpha1.ConditionControlPlaneAvailable, v1alpha1.ConditionClusterAvailable:
		// Both stages cover the same in-flight work: workers joining. That work starts
		// when the API server becomes reachable (ControlPlaneAvailable), so the clock is
		// anchored there for both. ClusterAvailable is the control plane's own version
		// rollout completing -- a milestone on a parallel axis that restarts nothing, so
		// it must not restart the budget either.
		conditionType = v1alpha1.ConditionControlPlaneAvailable
		threshold = thresholds.workersJoiningThreshold(instance.Spec.NodeRequests)
	default:
		return time.Time{}, 0, false
	}

	condition := apimeta.FindStatusCondition(instance.Status.Conditions, conditionType)
	if condition == nil {
		return time.Time{}, 0, false
	}
	return condition.LastTransitionTime.Time, threshold, true
}

func (thresholds ClusterOrderStallThresholds) workersJoiningThreshold(nodeRequests []v1alpha1.NodeRequest) time.Duration {
	baseThreshold := thresholds.WorkersJoining
	if baseThreshold <= 0 {
		baseThreshold = defaultWorkersJoiningStallThreshold
	}
	if len(nodeRequests) == 0 {
		return baseThreshold
	}

	// A cluster cannot finish joining until every node set does. Use the longest
	// effective threshold among its requested instance types.
	threshold := time.Duration(0)
	for _, nodeRequest := range nodeRequests {
		effectiveThreshold := baseThreshold
		if nodeRequest.BareMetal == nil {
			continue
		}
		if override, found := thresholds.WorkersJoiningByInstanceType[nodeRequest.BareMetal.InstanceType]; found && override > 0 {
			effectiveThreshold = override
		}
		if effectiveThreshold > threshold {
			threshold = effectiveThreshold
		}
	}
	return threshold
}

func (r *ClusterOrderReconciler) handleNodePools(ctx context.Context, instance *v1alpha1.ClusterOrder,
	nodePools *hypershiftv1beta1.NodePoolList) error {
	present := make(map[string]bool, len(nodePools.Items))
	for i := range len(nodePools.Items) {
		if name, ok := nodePoolNodeSet(&nodePools.Items[i]); ok {
			present[name] = true
		}
		err := r.handleNodePool(ctx, instance, &nodePools.Items[i])
		if err != nil {
			return fmt.Errorf("failed to handle node pool %d: %w", i, err)
		}
	}
	desired := make(map[string]bool, len(instance.Spec.NodeRequests))
	for _, request := range instance.Spec.NodeRequests {
		desired[request.NodeSet] = true
	}
	retained := instance.Status.NodeRequests[:0]
	for _, request := range instance.Status.NodeRequests {
		if desired[request.NodeSet] || present[request.NodeSet] {
			retained = append(retained, request)
		}
	}
	instance.Status.NodeRequests = retained
	return nil
}

func (r *ClusterOrderReconciler) handleNodePool(ctx context.Context, instance *v1alpha1.ClusterOrder,
	nodePool *hypershiftv1beta1.NodePool) error {
	log := ctrllog.FromContext(ctx)

	log.Info("processing nodepool", "nodepool", nodePool.GetName())
	nodeSet, ok := nodePoolNodeSet(nodePool)
	if !ok {
		log.Info("node pool has no NodeSet label, will ignore it", "node_pool", nodePool.Name)
		return nil
	}
	instanceType, ok := nodePoolInstanceType(nodePool)
	if !ok {
		log.Info("node pool has no instance type label, will ignore it", "node_pool", nodePool.Name)
		return nil
	}

	index := slices.IndexFunc(instance.Spec.NodeRequests, func(request v1alpha1.NodeRequest) bool {
		return request.NodeSet == nodeSet
	})
	if index < 0 {
		log.Info("node pool has no requested NodeSet, will ignore it", "node_pool", nodePool.Name)
		return nil
	}
	request := &instance.Spec.NodeRequests[index]

	var requestedInstanceType string
	switch {
	case request.IsBareMetal():
		requestedInstanceType = request.BareMetal.InstanceType
	case request.IsVirtualMachine():
		requestedInstanceType = request.VirtualMachine.InstanceType
	}
	if requestedInstanceType != instanceType {
		log.Info("node pool instance type does not match the request", "node_pool", nodePool.Name)
		return nil
	}

	// Skip the status update while observed replicas is zero.
	// A newly created NodePool reports Status.Replicas == 0
	// before any node joins.  Publishing zero would violate the
	// fulfillment ClusterNodeSet.size > 0 constraint.  An
	// existing ClusterOrder status entry retains its last
	// positive value until a new positive observation arrives.
	//
	// Spec.Replicas is intentionally not checked: it is nil when
	// autoscaling is active (HyperShift enforces Replicas XOR
	// AutoScaling), yet Status.Replicas still reflects the
	// actual observed count and should be reported.
	if nodePool.Status.Replicas == 0 {
		// Remove a pre-existing zero-valued entry so the feedback
		// controller does not forward it to fulfillment where
		// ClusterNodeSet.size > 0 would reject it.  Older operator
		// versions wrote NumberOfNodes = 0 for newly created
		// NodePools; this cleans them up on upgrade.  Positive
		// entries are preserved (last-known-value).
		for i, nr := range instance.Status.NodeRequests {
			if nr.NodeSet == nodeSet && nr.NumberOfNodes == 0 {
				instance.Status.NodeRequests = append(
					instance.Status.NodeRequests[:i],
					instance.Status.NodeRequests[i+1:]...)
				break
			}
		}
		return nil
	}

	// Find the matching item inside the `nodeRequests` field of the
	// status, or create a new one if there is no matching item yet.
	var nodeRequestStatus *v1alpha1.NodeRequestStatus
	for i, nodeRequestsItem := range instance.Status.NodeRequests {
		if nodeRequestsItem.NodeSet == nodeSet {
			nodeRequestStatus = &instance.Status.NodeRequests[i]
		}
	}
	if nodeRequestStatus == nil {
		instance.Status.NodeRequests = append(
			instance.Status.NodeRequests,
			v1alpha1.NodeRequestStatus{NodeSet: nodeSet},
		)
		nodeRequestStatus = &instance.Status.NodeRequests[len(instance.Status.NodeRequests)-1]
	}

	nodeRequestStatus.BareMetal = request.BareMetal.DeepCopy()
	nodeRequestStatus.VirtualMachine = request.VirtualMachine.DeepCopy()

	// Update the selected `nodeRequests` item with the NodePool's
	// observed replica count.  The zero-guard above ensures this
	// value is always positive, satisfying the fulfillment proto's
	// ClusterNodeSet.size > 0 constraint.
	oldValue := nodeRequestStatus.NumberOfNodes
	newValue := int(nodePool.Status.Replicas)
	if newValue != oldValue {
		log.Info(
			"updating number of nodes from node pool",
			"node_pool", nodePool.Name,
			"instance_type", instanceType,
			"old_value", oldValue,
			"new_value", newValue,
		)
		nodeRequestStatus.NumberOfNodes = newValue
	}

	return nil
}

func hostedClusterControlPlaneIsAvailable(hc *hypershiftv1beta1.HostedCluster) bool {
	return (apimeta.IsStatusConditionTrue(hc.Status.Conditions, string(hypershiftv1beta1.HostedClusterAvailable)) &&
		apimeta.IsStatusConditionFalse(hc.Status.Conditions, string(hypershiftv1beta1.HostedClusterDegraded)))
}

func hostedClusterIsReady(hc *hypershiftv1beta1.HostedCluster) bool {
	return (apimeta.IsStatusConditionTrue(hc.Status.Conditions, string(hypershiftv1beta1.ClusterVersionSucceeding)) &&
		apimeta.IsStatusConditionFalse(hc.Status.Conditions, string(hypershiftv1beta1.HostedClusterDegraded)))
}

func hostedClusterAndNodePoolsAreReady(instance *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster,
	nodePools []hypershiftv1beta1.NodePool) bool {
	if !hostedClusterControlPlaneIsAvailable(hc) ||
		!apimeta.IsStatusConditionTrue(hc.Status.Conditions, string(hypershiftv1beta1.KubeAPIServerAvailable)) ||
		!hostedClusterIsReady(hc) {
		return false
	}
	return nodePoolsMatchRequests(instance.Spec.NodeRequests, nodePools)
}

func nodePoolsMatchRequests(requests []v1alpha1.NodeRequest, nodePools []hypershiftv1beta1.NodePool) bool {
	if len(requests) == 0 || len(nodePools) == 0 {
		return false
	}
	if nodeRequestsContainDuplicateNodeSets(requests) {
		return false
	}
	expectedReplicas := expectedNodePoolReplicas(requests)
	if len(expectedReplicas) != len(nodePools) {
		return false
	}

	seen := sets.New[string]()
	for i := range nodePools {
		nodeSet, ok := nodePoolNodeSet(&nodePools[i])
		if !ok {
			return false
		}
		expected, ok := expectedReplicas[nodeSet]
		if !ok {
			return false
		}
		if seen.Has(nodeSet) || !nodePoolMatchesRequest(&nodePools[i], expected) {
			return false
		}
		seen.Insert(nodeSet)
	}
	return len(seen) == len(expectedReplicas)
}

func nodeRequestsContainDuplicateNodeSets(requests []v1alpha1.NodeRequest) bool {
	seen := sets.New[string]()
	for _, request := range requests {
		if request.NodeSet == "" || request.BareMetal == nil || request.BareMetal.InstanceType == "" || seen.Has(request.NodeSet) {
			return true
		}
		seen.Insert(request.NodeSet)
	}
	return false
}

func expectedNodePoolReplicas(requests []v1alpha1.NodeRequest) map[string]int {
	expected := make(map[string]int, len(requests))
	for _, request := range requests {
		if request.BareMetal != nil && request.BareMetal.InstanceType != "" {
			expected[request.NodeSet] = request.NumberOfNodes
		}
	}
	return expected
}

func nodePoolNodeSet(nodePool *hypershiftv1beta1.NodePool) (string, bool) {
	key := nodePool.Labels[agentNodeSetLabel]
	return key, key != ""
}

func nodePoolInstanceType(nodePool *hypershiftv1beta1.NodePool) (string, bool) {
	instanceType, ok := nodePool.Labels[agentInstanceTypeLabel]
	return instanceType, ok && instanceType != ""
}

func nodePoolMatchesRequest(nodePool *hypershiftv1beta1.NodePool, expectedReplicas int) bool {
	if nodePool == nil || nodePool.Status.Version == "" {
		return false
	}
	return currentNodePoolConditionStatus(nodePool,
		hypershiftv1beta1.NodePoolUpdatingVersionConditionType, corev1.ConditionFalse) &&
		currentNodePoolConditionStatus(nodePool,
			hypershiftv1beta1.NodePoolAllMachinesReadyConditionType, corev1.ConditionTrue) &&
		currentNodePoolConditionStatus(nodePool,
			hypershiftv1beta1.NodePoolReadyConditionType, corev1.ConditionTrue) &&
		int(nodePool.Status.Replicas) == expectedReplicas
}

func provisioningJobSucceeded(instance *v1alpha1.ClusterOrder) bool {
	job := provisioning.FindLatestJobByType(instance.Status.ProvisioningJobs, v1alpha1.JobTypeProvision)
	return job != nil && job.State == v1alpha1.JobStateSucceeded
}

func finalizeReadyIfProvisioned(log logr.Logger, instance *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster,
	nodePools []hypershiftv1beta1.NodePool) bool {
	if !provisioningJobSucceeded(instance) {
		return false
	}
	if nodeRequestsContainDuplicateNodeSets(instance.Spec.NodeRequests) {
		log.Info("node pool readiness blocked by missing or duplicate NodeSet keys in node requests")
		return false
	}
	if !hostedClusterAndNodePoolsAreReady(instance, hc, nodePools) {
		return false
	}
	// ClusterAvailable is the full-cluster milestone. Do not derive it from
	// HostedCluster control-plane/version conditions alone because workers may
	// still be joining at that point.
	instance.SetStatusCondition(v1alpha1.ConditionClusterAvailable, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
	setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseReady)
	instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
	return true
}

func (r *ClusterOrderReconciler) findHostedCluster(ctx context.Context, instance *v1alpha1.ClusterOrder, nsName string) (*hypershiftv1beta1.HostedCluster, error) {
	log := ctrllog.FromContext(ctx)

	var hostedClusterList hypershiftv1beta1.HostedClusterList
	if err := r.List(ctx, &hostedClusterList, client.InNamespace(nsName), labelSelectorFromInstance(instance)); err != nil {
		log.Error(err, "failed to list hosted clusters")
		return nil, err
	}

	if len(hostedClusterList.Items) > 1 {
		return nil, fmt.Errorf("found too many (%d) matching hosted clusters for %s", len(hostedClusterList.Items), instance.GetName())
	}

	if len(hostedClusterList.Items) == 0 {
		return nil, nil
	}

	return &hostedClusterList.Items[0], nil
}

func (r *ClusterOrderReconciler) findNamespace(ctx context.Context, instance *v1alpha1.ClusterOrder) (*corev1.Namespace, error) {
	log := ctrllog.FromContext(ctx)

	var namespaceList corev1.NamespaceList
	if err := r.List(ctx, &namespaceList, labelSelectorFromInstance(instance)); err != nil {
		log.Error(err, "failed to list namespaces")
		return nil, err
	}

	if len(namespaceList.Items) > 1 {
		return nil, fmt.Errorf("found too many (%d) matching namespaces for %s", len(namespaceList.Items), instance.GetName())
	}

	if len(namespaceList.Items) == 0 {
		return nil, nil
	}

	return &namespaceList.Items[0], nil
}

func (r *ClusterOrderReconciler) handleDelete(ctx context.Context, _ reconcile.Request, instance *v1alpha1.ClusterOrder) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	log.Info("deleting clusterorder")
	usesCaaSEndpointLifecycle := clusterOrderUsesEndpointLifecycle(instance)

	setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseDeleting)
	instance.SetStatusCondition(v1alpha1.ConditionDeleting, metav1.ConditionTrue,
		"ClusterOrder is being deleted", v1alpha1.ReasonDeleting)
	if usesCaaSEndpointLifecycle && apimeta.FindStatusCondition(instance.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionClusterTeardownReady)) == nil {
		instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterTeardownReady),
			metav1.ConditionFalse, "Waiting for endpoint cleanup", "CleanupPending")
	}
	if result, handled, err := r.prepareClusterOrderDeletion(ctx, instance, usesCaaSEndpointLifecycle); handled || err != nil {
		return result, err
	}
	// Persist the endpoint teardown gate before either the core delete job or
	// worker cleanup can proceed. Returning here lets Reconcile write the status
	// condition before the next pass starts either cleanup path.
	if usesCaaSEndpointLifecycle && !apimeta.IsStatusConditionTrue(instance.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionClusterTeardownReady)) {
		instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterTeardownReady),
			metav1.ConditionTrue, "Endpoint resources and cancelled endpoint jobs are cleaned up", "CleanupComplete")
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	// Handle deprovisioning via provider
	// Waits for provision job termination and polls deprovision job if needed
	deprovisionResult, err := r.handleDeprovisioning(ctx, instance)
	if err != nil {
		return ctrl.Result{}, err
	}
	// If deprovision job is still running, requeue and wait
	if deprovisionResult.RequeueAfter > 0 {
		return deprovisionResult, nil
	}

	ns, err := r.findNamespace(ctx, instance)
	if err != nil {
		return ctrl.Result{}, err
	}

	if ns != nil {
		hc, err := r.findHostedCluster(ctx, instance, ns.GetName())
		if err != nil {
			return ctrl.Result{}, err
		}

		// We expect AAP to delete the hosted cluster, so we wait for that
		// to happen before deleting the containing namespace.
		if hc != nil {
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
	}

	// The worker controller retains its finalizer until every Agent and BMI is
	// authoritatively gone.
	if len(instance.Status.Workers) > 0 {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	if ns != nil {
		log.Info("deleting cluster namespace", "namespace", ns.GetName())
		if err := r.Client.Delete(ctx, ns); err != nil {
			log.Error(err, "failed to delete namespace", "namespace", ns.GetName(), "error", err)
			return ctrl.Result{}, err
		}
	} else {
		// If we get this far, we are no longer monitoring any Kubernetes
		// resources. Allow Kubernetes to delete the ClusterOrder.
		if controllerutil.ContainsFinalizer(instance, osacFinalizer) {
			if controllerutil.RemoveFinalizer(instance, osacFinalizer) {
				if err := r.Update(ctx, instance); err != nil {
					return ctrl.Result{}, err
				}
			}
		}
	}

	return ctrl.Result{}, nil
}

// prepareClusterOrderDeletion completes the endpoint and job cleanup gates that
// must precede provider deprovisioning. It returns handled=true when deletion
// should stop and be retried or when an error should be returned to the caller.
func (r *ClusterOrderReconciler) prepareClusterOrderDeletion(
	ctx context.Context, instance *v1alpha1.ClusterOrder, usesCaaSEndpointLifecycle bool,
) (ctrl.Result, bool, error) {
	if usesCaaSEndpointLifecycle && r.NetworkingProvisioningEnabled {
		done, result, err := r.cleanupManagementRegistryProbe(ctx, instance)
		if err != nil || !done {
			return result, true, err
		}
	}

	// The add-on controller gets one deletion pass through its finalizer to
	// cancel active jobs. Job state itself must not block ClusterOrder teardown.
	if controllerutil.ContainsFinalizer(instance, osacAddOnOperatorFinalizer) {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, true, nil
	}

	// Stop any in-flight endpoint or Fabric Manager work before starting cleanup.
	// Cleanup tasks are intentionally left running by CancelForDelete.
	markerDNSRemoved := true
	for _, spec := range clusterEndpointDNSJobSpecs() {
		if state := *markerDNSSlot(instance, spec.endpoint); state != nil {
			done, err := r.cleanupMarkerDNSEndpoint(ctx, instance, state)
			if err != nil {
				return ctrl.Result{}, true, err
			}
			markerDNSRemoved = markerDNSRemoved && done
		}
	}
	cancelled, retryAfter, err := r.cancelClusterEndpointJobsForDelete(ctx, instance)
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if !cancelled {
		return ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, true, nil
	}
	if !markerDNSRemoved {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, true, nil
	}

	// DNS points at the automatic ExternalIP resources, so remove records before
	// detaching or releasing those addresses.
	dnsRemoved, dnsResult, err := r.removePublishedClusterDNS(ctx, instance)
	if err != nil || !dnsRemoved {
		return dnsResult, true, err
	}
	// A publish job can become label-visible while DNS removal is running.
	// Fence once more before releasing the ExternalIP/attachment holds.
	cancelled, retryAfter, err = r.cancelClusterEndpointJobsForDelete(ctx, instance)
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if !cancelled {
		return ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, true, nil
	}
	if err := r.releaseAutomaticEndpointDNSHolds(ctx, instance); err != nil {
		return ctrl.Result{}, true, err
	}
	// Release DNS holds from deleting automatic endpoint ExternalIPs as well as
	// attachments. Fulfillment may remove an attachment before this pass sees
	// it, so the ExternalIP finalizer must be handled from the ClusterOrder
	// deletion path directly.
	if usesCaaSEndpointLifecycle {
		handled, endpointResult, endpointErr := r.reconcileDeletingAutomaticEndpointDNS(ctx, instance)
		if endpointErr != nil || handled {
			return endpointResult, true, endpointErr
		}
	}

	// Delete auto-provisioned ExternalIPAttachments then ExternalIPs before deprovisioning.
	done, cleanupResult, err := r.reconcileAutoExternalIPCleanup(ctx, instance)
	if err != nil || !done {
		return cleanupResult, true, err
	}
	return ctrl.Result{}, false, nil
}

// reconcileAutoExternalIPCleanup deletes automatically created ExternalIPAttachments and
// ExternalIPs for this ClusterOrder in phase order: EIAs first, then EIPs. Returns
// (done=true) when cleanup is complete or not applicable, (done=false) with a requeue
// result when resources still exist.
func (r *ClusterOrderReconciler) reconcileAutoExternalIPCleanup(ctx context.Context, instance *v1alpha1.ClusterOrder) (bool, ctrl.Result, error) {
	return reconcileAutoExternalIPCleanup(ctx, r.Client, r.NetworkingNamespace, autoExternalIPOwner{
		kind: clusterOrderOwner,
		id:   instance.GetLabels()[osacClusterOrderIDLabel],
	}, r.StatusPollInterval)
}

func (r *ClusterOrderReconciler) reconcileAutomaticExternalIPAttachmentsWithLookup(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	clusterLookup *fulfillmentClusterLookup,
) (ctrl.Result, error) {
	if !r.NetworkingProvisioningEnabled || r.Engine == nil || !r.Engine.ProvisioningEnabled() ||
		r.ClustersClient == nil ||
		r.ExternalIPAttachmentsClient == nil || r.NetworkingNamespace == "" {
		return ctrl.Result{}, nil
	}
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	if clusterID == "" {
		return ctrl.Result{}, nil
	}
	cluster, err := r.lookupFulfillmentCluster(ctx, instance, clusterLookup)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get Fulfillment Cluster %q for automatic ExternalIPAttachment: %w", clusterID, err)
	}
	if cluster == nil || !cluster.GetSpec().GetAutoExternalIpAttachment() {
		return ctrl.Result{}, nil
	}
	if cluster.GetMetadata() != nil && cluster.GetMetadata().HasDeletionTimestamp() {
		return ctrl.Result{}, nil
	}

	target := automaticExternalIPAttachmentTarget{
		owner:     autoExternalIPOwner{kind: clusterOrderOwner, id: clusterID},
		kind:      clusterOrderOwner,
		kindLabel: autoExternalIPKindLabel(clusterOrderOwner),
		tenant:    cluster.GetMetadata().GetTenant(),
		endpoints: []string{autoCreatedEndpointAPI, autoCreatedEndpointIngress},
		availableEndpoints: map[string]bool{
			autoCreatedEndpointAPI: clusterAPIEndpointAvailableForAttachment(instance),
			// Fulfillment requires the observed guest ingress endpoint before
			// creating an ingress attachment. Bootstrap DNS uses the ExternalIP
			// directly and does not need this attachment yet.
			autoCreatedEndpointIngress: instance.Status.IngressEndpoint != "",
		},
	}
	return reconcileAutomaticExternalIPAttachments(ctx, r.Client, r.NetworkingNamespace,
		r.ExternalIPAttachmentsClient, r.StatusPollInterval, target)
}

func (r *ClusterOrderReconciler) provisionState(instance *v1alpha1.ClusterOrder) *provisioning.State {
	return &provisioning.State{
		Jobs:                 &instance.Status.ProvisioningJobs,
		DesiredConfigVersion: instance.Status.DesiredConfigVersion,
	}
}

func (r *ClusterOrderReconciler) provisioningCallbacks(instance *v1alpha1.ClusterOrder) *provisioning.PollCallbacks {
	return &provisioning.PollCallbacks{
		OnFailed: func(message string) {
			// Only set Failed if the HostedCluster was never created. When the HC already
			// exists, the provisioning lifecycle will keep retrying via backoff — Phase
			// stays Progressing and the failed job is visible in status.provisioningJobs.
			if instance.Status.ClusterReference == nil ||
				instance.Status.ClusterReference.HostedClusterName == "" {
				setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseFailed)
				instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionFalse, message, v1alpha1.ReasonProvisioningFailed)
			}
		},
		OnSuccess: func(_ provisioning.ProvisionStatus) {
			if instance.Status.Phase != v1alpha1.ClusterOrderPhaseProgressing {
				return
			}
			if instance.HasBareMetalNodeSet() && !bareMetalWorkersReady(instance) {
				instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
					humanizeConditionName(v1alpha1.ReasonWorkersJoining), v1alpha1.ReasonWorkersJoining)
				return
			}
			progressing := apimeta.FindStatusCondition(instance.Status.Conditions, v1alpha1.ConditionProgressing)
			if progressing == nil || progressing.Status != metav1.ConditionTrue {
				instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue, "", v1alpha1.ReasonProgressing)
			}
		},
	}
}

func (r *ClusterOrderReconciler) handleProvisioning(ctx context.Context, instance *v1alpha1.ClusterOrder) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	var probeResult ctrl.Result

	val, exists := instance.Annotations[osacManagementStateAnnotation]
	if exists && val == ManagementStateManual {
		log.Info("skipping provisioning due to management-state annotation", "management-state", val)
		return ctrl.Result{}, nil
	}
	if clusterOrderUsesEndpointLifecycle(instance) && r.NetworkingProvisioningEnabled {
		latest := provisioning.FindLatestJobByType(instance.Status.ProvisioningJobs, v1alpha1.JobTypeProvision)
		ready, result, err := r.reconcileManagementRegistryProbe(ctx, instance)
		probeResult = result
		if err != nil {
			// A probe failure gates a new launch, but must not prevent polling
			// an already-running provisioning job with a persisted ID.
			if latest == nil || latest.State.IsTerminal() || !provisioning.HasJobID(latest) {
				return result, err
			}
			log.Error(err, "management registry probe failed while polling an active provision job")
		}
		if !ready {
			// The registry probe gates launching a new provisioning attempt, not
			// polling an attempt that is already running. This matters when the
			// ClusterVersion release image changes while AAP is still reporting
			// the previous job: keep recording that job's terminal result before
			// the next launch waits for the new image probe.
			if latest == nil || latest.State.IsTerminal() || !provisioning.HasJobID(latest) {
				return result, nil
			}
		}
	}

	provisionResult, err := provisioning.RunProvisioningLifecycleWithPrepareTrigger(ctx, r.ProvisioningProvider, instance,
		r.provisionState(instance),
		r.MaxJobHistory, r.StatusPollInterval,
		r.provisioningCallbacks(instance),
		func() bool {
			return provisioning.CheckAPIServerForNonTerminalProvisionJob(ctx, r.apiReader, client.ObjectKeyFromObject(instance), &v1alpha1.ClusterOrder{}, func(obj client.Object) []v1alpha1.JobStatus {
				return obj.(*v1alpha1.ClusterOrder).Status.ProvisioningJobs
			})
		},
		func() error {
			transition, err := r.patchStatusWithRetry(ctx, client.ObjectKeyFromObject(instance), instance.Status)
			if err != nil {
				return err
			}
			if transition != nil {
				r.recordTransitionEventsForStatus(instance, &transition.oldStatus, &transition.newStatus)
			}
			return nil
		},
		r.prepareSSHKeyLaunch(ctx, instance),
	)
	return mergeReconcileResult(provisionResult, probeResult), err
}

// sshKeyResolutionRetry bounds the requeue delay while the Cluster's SSH-key
// Secret cannot be resolved. The controller-runtime backoff provides the
// retry loop; this delay only prevents a hot loop.
const sshKeyResolutionRetry = time.Minute

// prepareSSHKeyLaunch resolves the Cluster's registered SSH-key Secret only
// when a new provisioning job is about to be launched. The resolved material
// is supplied as a trigger-only AAP variable and never persisted. A nil or
// empty reference yields no variable so the provider default remains
// available. A resolution failure holds provisioning with a recoverable
// condition. Tenant-visible status omits Secret IDs; details stay in operator logs.
func (r *ClusterOrderReconciler) prepareSSHKeyLaunch(ctx context.Context, instance *v1alpha1.ClusterOrder) provisioning.PrepareTriggerFunc {
	return func() (map[string]any, bool, time.Duration) {
		orderReference := instance.Spec.SSHKey
		if orderReference == nil || orderReference.ID == "" {
			return nil, true, 0
		}
		if r.SecretsClient == nil {
			r.setSSHKeyResolutionPending(instance, "ssh key secret resolution is not configured")
			return nil, false, sshKeyResolutionRetry
		}
		cluster, err := r.lookupFulfillmentCluster(ctx, instance, nil)
		if err != nil {
			r.setSSHKeyResolutionPending(instance, fmt.Sprintf("failed to load the owning Cluster: %v", err))
			return nil, false, sshKeyResolutionRetry
		}
		if cluster == nil {
			r.setSSHKeyResolutionPending(instance, "the owning Cluster is unavailable")
			return nil, false, sshKeyResolutionRetry
		}
		if cluster.GetId() != instance.GetLabels()[osacClusterOrderIDLabel] {
			r.setSSHKeyResolutionPending(instance, "the resolved Cluster does not match the ClusterOrder owner")
			return nil, false, sshKeyResolutionRetry
		}
		tenant := instance.GetAnnotations()[networktask.TenantAnnotation]
		clusterMetadata := cluster.GetMetadata()
		if tenant == "" || clusterMetadata.GetTenant() != tenant {
			r.setSSHKeyResolutionPending(instance, "the owning Cluster does not belong to the ClusterOrder tenant")
			return nil, false, sshKeyResolutionRetry
		}
		ref := cluster.GetSpec().GetSshKey()
		if ref == nil || ref.GetId() == "" || ref.GetId() != orderReference.ID {
			r.setSSHKeyResolutionPending(instance, "the ClusterOrder SSH key does not match the stored Cluster reference")
			return nil, false, sshKeyResolutionRetry
		}
		secret, err := r.resolveClusterOrderSSHKey(ctx, tenant, ref)
		if err != nil {
			ctrllog.FromContext(ctx).Error(err, "failed to resolve SSH key Secret", "secretID", ref.GetId())
			r.setSSHKeyResolutionPending(instance, "the SSH key Secret could not be resolved")
			return nil, false, sshKeyResolutionRetry
		}
		key := strings.TrimSpace(string(secret.GetData()["public_key"]))
		if key == "" {
			ctrllog.FromContext(ctx).Info("SSH key Secret has no public_key data", "secretID", ref.GetId())
			r.setSSHKeyResolutionPending(instance, "the SSH key Secret has no public_key data")
			return nil, false, sshKeyResolutionRetry
		}
		if err := operatorSSHKey.ValidateOpenSSHPublicKey(key); err != nil {
			ctrllog.FromContext(ctx).Error(err, "SSH key Secret contains invalid public_key data", "secretID", ref.GetId())
			r.setSSHKeyResolutionPending(instance, "the SSH key Secret contains invalid public_key data")
			return nil, false, sshKeyResolutionRetry
		}
		return map[string]any{"ssh_public_key": key}, true, 0
	}
}

func (r *ClusterOrderReconciler) resolveClusterOrderSSHKey(
	ctx context.Context,
	tenant string,
	reference *privatev1.SecretReference,
) (*privatev1.Secret, error) {
	if (reference.GetTenant() != "" && reference.GetTenant() != tenant) || reference.GetShared() {
		return nil, fmt.Errorf("SSH key Secret %q does not select the Cluster tenant", reference.GetId())
	}
	project := reference.GetProject()
	protected := project == sshKeySystemProjectName || strings.HasPrefix(project, sshKeySystemProjectName+".")
	var secret *privatev1.Secret
	if reference.GetName() != "" {
		var err error
		secret, err = secretreference.Resolve(ctx, r.SecretsClient, tenant, reference)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve SSH key Secret %q in its Cluster scope: %w", reference.GetId(), err)
		}
	} else {
		if protected {
			return nil, fmt.Errorf("SSH key Secret %q has no name for owner-scoped lookup", reference.GetId())
		}
		listed, err := secretreference.ResolveIDMetadata(ctx, r.SecretsClient, reference.GetId(), tenant)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve SSH key Secret %q metadata: %w", reference.GetId(), err)
		}
		metadata := listed.GetMetadata()
		if isProtectedSSHKeyProject(metadata.GetProject()) {
			return nil, fmt.Errorf("SSH key Secret %q is protected and requires a full reference", reference.GetId())
		}
		if metadata.GetProject() != project {
			return nil, fmt.Errorf("SSH key Secret %q is outside the Cluster tenant's selected project", reference.GetId())
		}
		response, err := r.SecretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: reference.GetId()}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to get SSH key Secret %q: %w", reference.GetId(), err)
		}
		if response == nil || response.GetObject() == nil {
			return nil, fmt.Errorf("SSH key Secret %q was not found", reference.GetId())
		}
		secret = response.GetObject()
		if secret.GetId() != reference.GetId() || !matchesClusterSSHKeySecret(
			secret, tenant, metadata.GetProject(), metadata.GetName()) {
			return nil, fmt.Errorf("SSH key Secret %q is outside the Cluster tenant's selected project", reference.GetId())
		}
	}
	if secret.GetType() != privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
		return nil, fmt.Errorf("secret %q is not an SSH public key", reference.GetId())
	}
	return secret, nil
}

func matchesClusterSSHKeySecret(secret *privatev1.Secret, tenant, project, name string) bool {
	metadata := secret.GetMetadata()
	return metadata != nil && metadata.GetTenant() == tenant && metadata.GetProject() == project &&
		(name == "" || metadata.GetName() == name)
}

func isProtectedSSHKeyProject(project string) bool {
	return project == sshKeySystemProjectName || strings.HasPrefix(project, sshKeySystemProjectName+".")
}

// setSSHKeyResolutionPending records a recoverable SSH-key resolution failure
// on the ClusterOrder. The condition never carries key material.
func (r *ClusterOrderReconciler) setSSHKeyResolutionPending(instance *v1alpha1.ClusterOrder, message string) {
	instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
		message, v1alpha1.ReasonSSHKeyResolutionPending)
}

func (r *ClusterOrderReconciler) handleDesiredConfigVersion(instance *v1alpha1.ClusterOrder) error {
	version, err := provisioning.ComputeDesiredConfigVersion(instance.Spec)
	if err != nil {
		return err
	}
	instance.Status.DesiredConfigVersion = version
	return nil
}

// handleDeprovisioning manages the deprovisioning job lifecycle for ClusterOrder.
// Waits for provision job termination if needed, then triggers deprovision job.
func (r *ClusterOrderReconciler) handleDeprovisioning(ctx context.Context, instance *v1alpha1.ClusterOrder) (ctrl.Result, error) {
	val, exists := instance.Annotations[osacManagementStateAnnotation]
	if exists && val == ManagementStateManual {
		ctrllog.FromContext(ctx).Info("skipping deprovisioning due to management-state annotation", "management-state", val)
		return ctrl.Result{}, nil
	}
	if r.ProvisioningProvider == nil {
		ctrllog.FromContext(ctx).Info("no provisioning provider configured, skipping deprovisioning")
		return ctrl.Result{}, nil
	}
	result, done, err := provisioning.RunDeprovisioningLifecycle(ctx, r.ProvisioningProvider, instance,
		&instance.Status.ProvisioningJobs, r.MaxJobHistory, r.StatusPollInterval)
	if err != nil || !done {
		return result, err
	}
	return ctrl.Result{}, nil
}

// initializeStatusConditions initializes the conditions that haven't already been initialized.
func (r *ClusterOrderReconciler) initializeStatusConditions(instance *v1alpha1.ClusterOrder) {
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionAccepted,
		metav1.ConditionTrue,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionDeleting,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionProgressing,
		metav1.ConditionTrue,
		v1alpha1.ReasonProgressing,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionNamespaceCreated,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionControlPlaneCreated,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionControlPlaneAvailable,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ConditionWorkersReady,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
}

// initializeStatusCondition initializes a condition, but only it is not already initialized.
func (r *ClusterOrderReconciler) initializeStatusCondition(instance *v1alpha1.ClusterOrder,
	conditionType string, status metav1.ConditionStatus, reason string) {
	if instance.Status.Conditions == nil {
		instance.Status.Conditions = []metav1.Condition{}
	}
	condition := apimeta.FindStatusCondition(instance.Status.Conditions, conditionType)
	if condition != nil {
		return
	}
	_ = apimeta.SetStatusCondition(
		&instance.Status.Conditions,
		metav1.Condition{
			Type:   conditionType,
			Status: status,
			Reason: reason,
		},
	)
}

func labelSelectorFromInstance(instance *v1alpha1.ClusterOrder) client.MatchingLabels {
	return client.MatchingLabels{
		osacClusterOrderNameLabel: instance.GetName(),
	}
}
