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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mc "sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kubevirtv1 "kubevirt.io/api/core/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

const (
	// defaultPreconditionRequeueInterval is the requeue delay when a precondition for
	// reconciliation is not yet met (e.g. parent resource not found, configuration
	// not populated, or dependent resource not in a ready state)
	defaultPreconditionRequeueInterval = 10 * time.Second

	// computeInstanceProvisionTask and computeInstanceDeprovisionTask are the
	// status.jobs tasks of the ocp_virt_vm jobs (VMaaS design; manager none).
	computeInstanceProvisionTask   = "provision"
	computeInstanceDeprovisionTask = "deprovision"

	// computeInstanceIDVMLabel is the label ocp_virt_vm sets on the VM template,
	// DataVolumes and Secrets (VMaaS design, VM construction). The Kubernetes
	// Manager selects the VM pod by it.
	computeInstanceIDVMLabel = "osac.openshift.io/compute-instance-id"

	// vmNetworkTenant is the name of the VM's primary interface and its pod network
	// with provider networking enabled; vmNetworkDefault the fallback with it disabled.
	vmNetworkTenant  = "tenant"
	vmNetworkDefault = "default"

	// ipAddressNotFoundDelay is how long a Running VMI may report no address
	// before the IPAddressNotFound Warning event.
	ipAddressNotFoundDelay = 10 * time.Minute

	eventReasonNetworkAttached         = "NetworkAttached"
	eventReasonNetworkAttachmentFailed = "NetworkAttachmentFailed"
	eventReasonIPAddressNotFound       = "IPAddressNotFound"
	eventReasonIPAddressChanged        = "IPAddressChanged"
)

// dataVolumeListGVK is the CDI DataVolume list kind, read as unstructured so
// the operator needs no CDI API dependency.
var dataVolumeListGVK = schema.GroupVersionKind{Group: "cdi.kubevirt.io", Version: "v1beta1", Kind: "DataVolumeList"}

// ComputeInstanceReconciler reconciles a ComputeInstance object (VMaaS
// networking design): it creates one NetworkAttachment per VM interface, runs the
// ocp_virt_vm provision and deprovision jobs through the network task engine
// (status.jobs, manager none), discovers the VM's addresses and reports NetworkReady.
type ComputeInstanceReconciler struct {
	client.Client
	// APIReader reads from the API server where a stale cache must not be used.
	APIReader                client.Reader
	Scheme                   *runtime.Scheme
	Recorder                 events.EventRecorder
	mgr                      mcmanager.Manager
	ComputeInstanceNamespace string
	TenantNamespace          string
	NetworkingNamespace      string
	// Engine launches and tracks the provision and deprovision jobs. Its
	// ProvisioningEnabled is global.networking.provisioningEnabled.
	Engine *networktask.Engine
	// ProvisionTemplate and DeprovisionTemplate are the ocp_virt_vm job templates.
	ProvisionTemplate   string
	DeprovisionTemplate string
	// StatusPollInterval is how often waiting steps are checked again.
	StatusPollInterval time.Duration
	targetCluster      mc.ClusterName
	// TiersClient and BackendsClient query the fulfillment service Tier API for
	// JIT storage provisioning extra_vars. When nil, tier/backend context
	// injection is skipped — backward compatible with environments without a
	// fulfillment service connection. See resolveAndPartitionTierContext.
	TiersClient    StorageTiersLister
	BackendsClient StorageBackendsClient
	// SecretsClient resolves a storage backend's password from a referenced Secret
	// when the backend supplies password_secret instead of an inline password. When
	// nil, backends that rely on password_secret are skipped. See resolveAndPartitionTierContext.
	SecretsClient SecretsClient

	now func() time.Time

	// ipNotFoundEvents records the VMIs (by UID) that already got the
	// IPAddressNotFound event, so it is emitted once per VMI.
	ipNotFoundMu     sync.Mutex
	ipNotFoundEvents map[types.UID]bool
}

func NewComputeInstanceReconciler(
	mgr mcmanager.Manager,
	computeInstanceNamespace string,
	tenantNamespace string,
	networkingNamespace string,
	engine *networktask.Engine,
	provisionTemplate string,
	deprovisionTemplate string,
	statusPollInterval time.Duration,
	targetCluster mc.ClusterName,
) *ComputeInstanceReconciler {
	if mgr == nil {
		panic("mgr must not be nil")
	}

	if computeInstanceNamespace == "" {
		computeInstanceNamespace = defaultComputeInstanceNamespace
	}

	if statusPollInterval <= 0 {
		statusPollInterval = provisioning.DefaultStatusPollInterval
	}

	return &ComputeInstanceReconciler{
		Client:                   mgr.GetLocalManager().GetClient(),
		APIReader:                mgr.GetLocalManager().GetAPIReader(),
		Scheme:                   mgr.GetLocalManager().GetScheme(),
		Recorder:                 mgr.GetLocalManager().GetEventRecorder(computeInstanceControllerName),
		mgr:                      mgr,
		ComputeInstanceNamespace: computeInstanceNamespace,
		TenantNamespace:          tenantNamespace,
		NetworkingNamespace:      networkingNamespace,
		Engine:                   engine,
		ProvisionTemplate:        provisionTemplate,
		DeprovisionTemplate:      deprovisionTemplate,
		StatusPollInterval:       statusPollInterval,
		targetCluster:            targetCluster,
	}
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=computeinstances,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=computeinstances/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=computeinstances/finalizers,verbs=update
// +kubebuilder:rbac:groups=osac.openshift.io,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkattachments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=externalipattachments;externalips;subnets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets;pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=kubevirt.io,resources=virtualmachines;virtualmachineinstances,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=cdi.kubevirt.io,resources=datavolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *ComputeInstanceReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	instance := &v1alpha1.ComputeInstance{}
	err := r.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	val, exists := instance.Annotations[osacComputeInstanceManagementStateAnnotation]
	if instance.ObjectMeta.DeletionTimestamp.IsZero() && exists && val == ManagementStateUnmanaged {
		log.Info("ignoring ComputeInstance due to management-state annotation", "management-state", val)
		return ctrl.Result{}, nil
	}

	log.Info("start reconcile")

	oldstatus := instance.Status.DeepCopy()

	var res ctrl.Result
	if instance.ObjectMeta.DeletionTimestamp.IsZero() {
		res, err = r.handleUpdate(ctx, req.Request, instance)
	} else {
		res, err = r.handleDelete(ctx, req.Request, instance)
	}
	if err != nil {
		// A failed step (including a status write conflict of the task
		// engine) leaves the in-memory object stale: write nothing.
		return res, err
	}

	if !equality.Semantic.DeepEqual(instance.Status, *oldstatus) {
		log.Info("status requires update")
		// The update is conditional on the resourceVersion read (or written)
		// in this reconcile, so a stale object never overwrites status.jobs.
		if err := r.Status().Update(ctx, instance); err != nil {
			return res, err
		}
	}

	log.Info("end reconcile")
	return res, nil
}

func ComputeInstanceNamespacePredicate(namespace string) predicate.Predicate {
	return predicate.NewPredicateFuncs(
		func(obj client.Object) bool {
			return obj.GetNamespace() == namespace
		},
	)
}

// tenantAnnotationIndexField is the field path used for cache index and List MatchingFields.
var tenantAnnotationIndexField = fmt.Sprintf("metadata.annotations.%s", osacTenantKey)

// SetupWithManager sets up the controller with the Manager.
func (r *ComputeInstanceReconciler) SetupWithManager(mgr mcmanager.Manager) error {

	// Index tenant annotation in order to list compute instances by tenant
	ctx := context.Background()
	localMgr := mgr.GetLocalManager()
	if err := localMgr.GetFieldIndexer().IndexField(ctx, &v1alpha1.ComputeInstance{}, tenantAnnotationIndexField,
		func(obj client.Object) []string {
			if v, ok := obj.GetAnnotations()[osacTenantKey]; ok {
				return []string{v}
			}
			return nil
		}); err != nil {
		return fmt.Errorf("failed to index ComputeInstance by tenant annotation: %w", err)
	}

	labelPredicate, err := predicate.LabelSelectorPredicate(metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      osacComputeInstanceNameLabel,
				Operator: metav1.LabelSelectorOpExists,
			},
		},
	})
	if err != nil {
		return err
	}

	return mcbuilder.ControllerManagedBy(mgr).
		For(&v1alpha1.ComputeInstance{},
			mcbuilder.WithPredicates(ComputeInstanceNamespacePredicate(r.ComputeInstanceNamespace)),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false)).
		Watches(
			&kubevirtv1.VirtualMachine{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapObjectToComputeInstance),
			mcbuilder.WithPredicates(labelPredicate),
		).
		Watches(
			&kubevirtv1.VirtualMachineInstance{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapObjectToComputeInstance),
			mcbuilder.WithPredicates(labelPredicate),
		).
		Watches(
			&v1alpha1.Tenant{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapTenantToComputeInstances),
			mcbuilder.WithPredicates(ComputeInstanceNamespacePredicate(r.ComputeInstanceNamespace)),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		Watches(
			&v1alpha1.NetworkAttachment{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapNetworkAttachmentToComputeInstance),
			mcbuilder.WithPredicates(ComputeInstanceNamespacePredicate(r.NetworkingNamespace)),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		Complete(r)
}

// mapObjectToComputeInstance maps an event for a watched object to the associated
// ComputeInstance resource.
func (r *ComputeInstanceReconciler) mapObjectToComputeInstance(ctx context.Context, obj client.Object) []reconcile.Request {
	log := ctrllog.FromContext(ctx)

	computeInstanceName, exists := obj.GetLabels()[osacComputeInstanceNameLabel]
	if !exists {
		return nil
	}

	// Verify that the referenced ComputeInstance exists in this controller's namespace
	// to filter out notifications for resources managed by other controller instances
	computeInstance := &v1alpha1.ComputeInstance{}
	key := client.ObjectKey{
		Name:      computeInstanceName,
		Namespace: r.ComputeInstanceNamespace,
	}
	if err := r.Get(ctx, key, computeInstance); err != nil {
		// ComputeInstance doesn't exist in our namespace, ignore this notification
		log.V(2).Info("ignoring notification for resource not managed by this controller instance",
			"kind", obj.GetObjectKind().GroupVersionKind().Kind,
			"namespace", obj.GetNamespace(),
			"name", obj.GetName(),
			"computeinstance", computeInstanceName,
			"controller_namespace", r.ComputeInstanceNamespace,
		)
		return nil
	}

	log.Info("mapped change notification",
		"kind", obj.GetObjectKind().GroupVersionKind().Kind,
		"namespace", obj.GetNamespace(),
		"name", obj.GetName(),
		"computeinstance", computeInstanceName,
	)

	return []reconcile.Request{
		{
			NamespacedName: key,
		},
	}
}

// mapNetworkAttachmentToComputeInstance maps a NetworkAttachment event to the
// ComputeInstance it targets (by the API ID label).
func (r *ComputeInstanceReconciler) mapNetworkAttachmentToComputeInstance(ctx context.Context, obj client.Object) []reconcile.Request {
	na, ok := obj.(*v1alpha1.NetworkAttachment)
	if !ok || na.Spec.Target.Kind != v1alpha1.NetworkAttachmentTargetComputeInstance || na.Spec.Target.ID == "" {
		return nil
	}
	list := &v1alpha1.ComputeInstanceList{}
	if err := r.List(ctx, list, client.InNamespace(r.ComputeInstanceNamespace),
		client.MatchingLabels{osacComputeInstanceIDLabel: na.Spec.Target.ID}); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to list compute instances for a NetworkAttachment", "networkattachment", na.Name)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return requests
}

func (r *ComputeInstanceReconciler) mapTenantToComputeInstances(ctx context.Context, obj client.Object) []reconcile.Request {
	log := ctrllog.FromContext(ctx)

	// Get all compute instances matching the tenant reference
	computeInstances := &v1alpha1.ComputeInstanceList{}
	err := r.List(ctx,
		computeInstances,
		client.InNamespace(r.ComputeInstanceNamespace),
		client.MatchingFields{tenantAnnotationIndexField: obj.GetName()})
	if err != nil {
		log.Error(err, "failed to list compute instances", "annotationKey", tenantAnnotationIndexField, "tenant", obj.GetName())
		return nil
	}

	requests := []reconcile.Request{}
	for _, computeInstance := range computeInstances.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: client.ObjectKey{
				Namespace: computeInstance.GetNamespace(),
				Name:      computeInstance.GetName(),
			},
		})
	}

	log.Info("mapped change notification",
		"kind", obj.GetObjectKind().GroupVersionKind().Kind,
		"namespace", obj.GetNamespace(),
		"name", obj.GetName(),
		"computeinstances", computeInstances.Items,
	)
	return requests
}

// provisioningEnabled reports global.networking.provisioningEnabled.
func (r *ComputeInstanceReconciler) provisioningEnabled() bool {
	return r.Engine.ProvisioningEnabled()
}

func (r *ComputeInstanceReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// attachmentInterfaceName is the interface name in the NetworkAttachment of the
// network attachment at index i of the stored list: none for the primary
// interface, which is always first, and net<i> for a secondary one.
func attachmentInterfaceName(i int) string {
	if i == 0 {
		return ""
	}
	return fmt.Sprintf("net%d", i)
}

// vmInterfaceName is the name of the same interface in the VM.
func vmInterfaceName(i int) string {
	if i == 0 {
		return vmNetworkTenant
	}
	return attachmentInterfaceName(i)
}

// vmNetwork is the ocp_virt_vm networking input (VMaaS design, VM
// construction): the namespace, one network and one interface per
// NetworkAttachment in stored order, and the API ID label. With provider
// networking disabled the VM has one interface, on the cluster default pod
// network with masquerade.
func vmNetwork(namespace, id string, enabled bool, nas []*v1alpha1.NetworkAttachment) map[string]any {
	name := vmNetworkTenant
	iface := map[string]any{fieldName: name, "binding": map[string]any{fieldName: "l2bridge"}}
	if !enabled {
		name = vmNetworkDefault
		iface = map[string]any{fieldName: name, "masquerade": map[string]any{}}
	}
	networks := []any{map[string]any{fieldName: name, "pod": map[string]any{}}}
	interfaces := []any{iface}
	for i, na := range nas {
		// The primary interface is already listed. A secondary one has no
		// network only on a delete whose NetworkAttachment was lost.
		if i == 0 || na == nil || na.Status.VMAttachment == nil {
			continue
		}
		networks = append(networks, map[string]any{fieldName: vmInterfaceName(i),
			"multus": map[string]any{"networkName": na.Status.VMAttachment.Network}})
		interfaces = append(interfaces, map[string]any{fieldName: vmInterfaceName(i), "bridge": map[string]any{}})
	}
	return map[string]any{
		"namespace":  namespace,
		"networks":   networks,
		"interfaces": interfaces,
		"labels":     map[string]any{computeInstanceIDVMLabel: id},
	}
}

func (r *ComputeInstanceReconciler) handleUpdate(ctx context.Context, _ reconcile.Request, instance *v1alpha1.ComputeInstance) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	if controllerutil.AddFinalizer(instance, osacComputeInstanceFinalizer) {
		// r.Update returns the server object: the in-memory status is the stored
		// one again, so status changes are made only after this call.
		if err := r.Update(ctx, instance); err != nil {
			return ctrl.Result{}, err
		}
	}

	r.initializeStatusConditions(instance)
	clearWithdrawnRestartProgress(instance)
	// Initialize phase to Starting for brand-new CIs (Phase is empty until first set).
	// Overridden by determinePhaseFromPrintableStatus() once a KubeVirt VM exists.
	if instance.Status.Phase == "" {
		setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseStarting)
	}

	// Get the tenant (on local cluster)
	tenant, err := r.getTenant(ctx, instance)
	if err != nil {
		tenantName := instance.GetAnnotations()[osacTenantKey]
		log.Info("tenant does not exist or is being deleted, requeueing", "tenant", tenantName)
		return ctrl.Result{}, err
	}

	if err := r.handleDesiredConfigVersion(ctx, instance); err != nil {
		return ctrl.Result{}, err
	}

	// If the tenant is not ready, requeue
	if tenant.Status.Phase != v1alpha1.TenantPhaseReady {
		msg := formatTenantNotReadyMessage(tenant)
		oldReason := conditionReason(instance, v1alpha1.ComputeInstanceConditionProvisioned)
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, msg, v1alpha1.ReasonTenantNotReady)
		if oldReason != v1alpha1.ReasonTenantNotReady {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonTenantNotReady, eventActionReconcile, "%s", msg)
		}
		log.Info("tenant is not ready, requeueing", "tenant", tenant.GetName())
		return ctrl.Result{RequeueAfter: defaultPreconditionRequeueInterval}, nil
	}

	targetClient, err := getTargetClient(ctx, r.mgr, r.targetCluster)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The VM's namespace: the accepted vm_attachment of its primary
	// NetworkAttachment, or the Tenant namespace with provider networking disabled.
	var nas []*v1alpha1.NetworkAttachment
	vmNamespace := ""
	if r.provisioningEnabled() {
		var wait bool
		nas, wait, err = r.reconcileNetworkAttachments(ctx, instance)
		if err != nil || wait {
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, err
		}
		vmNamespace = nas[0].Status.VMAttachment.Namespace
	} else {
		vmNamespace = tenant.Status.Namespace
		if vmNamespace == "" {
			vmNamespace = tenant.GetName()
		}
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionNetworkReady, metav1.ConditionTrue,
			networktask.MessageNetworkingDisabled, v1alpha1.ReasonProvisioningDisabled)
	}

	// The VM recorded in status. A job launched below cannot have created it
	// yet: the VM watch reconciles again when it appears.
	var kv *kubevirtv1.VirtualMachine
	if instance.Status.VirtualMachineReference != nil {
		kv, err = r.findKubeVirtVMs(ctx, targetClient, instance, instance.Status.VirtualMachineReference.Namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	// Capture the persisted reason of the condition that records a storage
	// readiness gate before this reconcile overwrites it, so the TenantNotReady
	// event fires only when the gate is first hit.
	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
	gateCondition := storageGateCondition(kv, entry != nil && entry.State == v1alpha1.NetworkJobStateRetrying)
	priorGateReason := conditionReason(instance, gateCondition)

	// Decided once for the pass: only a pass that may launch resolves the
	// storage context, and only such a pass launches (see handleProvisioning).
	launch := r.willTriggerProvisioning(instance)
	gateMessage := ""
	if launch {
		ctx, gateMessage, err = r.prepareStorageContext(ctx, targetClient, instance, tenant)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	// A gated pass starts no job and preserves job state and retry timing; the status
	// steps below still run, with the zero Outcome: the job they would report
	// on is the one that waits, not a failed one.
	var provision networktask.Outcome
	result := ctrl.Result{RequeueAfter: defaultPreconditionRequeueInterval}
	if gateMessage == "" {
		provision, err = r.handleProvisioning(ctx, instance, vmNamespace, nas, launch)
		if err != nil {
			return ctrl.Result{}, err
		}
		result = ctrl.Result{RequeueAfter: provision.RequeueAfter}
	}

	if kv != nil {
		r.handleKubeVirtVM(ctx, instance, kv)
		setComputeInstancePhase(&instance.Status, determinePhaseFromPrintableStatus(ctx, kv, instance.Status.Phase))
	} else {
		// No KubeVirt VM exists yet: infrastructure is being provisioned.
		setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseStarting)
		if !provision.Failed() {
			instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, "VirtualMachine not yet created, waiting for provisioning", v1alpha1.ReasonWaitingForVM)
		}
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartRequired, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
	}
	if provision.Failed() {
		// A failed provision job is final until the spec changes: a new spec runs the job again
		// as the next attempt (see handleProvisioning); the same spec stays failed (VMaaS design,
		// Create step 5).
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse,
			"Provisioning failed; no retry is scheduled.", v1alpha1.ReasonProvisioningFailed)
		if kv == nil {
			setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseFailed)
		}
	}

	requeue, err := r.reconcileNetworkStatus(ctx, instance, nas, kv)
	if err != nil {
		return ctrl.Result{}, err
	}
	result = mergeReconcileResult(result, requeue)
	r.reconcileReadyCondition(instance, kv)

	r.reconcileConfigAndRestart(ctx, instance)

	if slices.ContainsFunc(nas, networkAttachmentFailed) {
		setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseFailed)
	}

	recordRunningConfig(instance)

	// Record the gate after ordinary progress writers so the next pass can
	// distinguish a continuing storage wait from a new transition.
	if gateMessage != "" {
		r.deferProvisioningForStorage(ctx, instance, tenant, gateCondition, priorGateReason, gateMessage)
	}
	if provision.Entry.Task == "" {
		if entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone); entry != nil {
			provision.Entry = *entry
			provision.LastFailure = entry.LastFailure
		}
	}
	updateComputeInstanceProvisioningStatus(instance, provision)
	return result, nil
}

func formatTenantNotReadyMessage(tenant *v1alpha1.Tenant) string {
	msg := fmt.Sprintf("Tenant '%s' is not ready (phase: %s)", tenant.GetName(), tenant.Status.Phase)
	if srCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady); srCond != nil && srCond.Message != "" {
		msg = fmt.Sprintf("%s. %s: %s", msg, srCond.Type, srCond.Message)
	}
	if scCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady); scCond != nil && scCond.Message != "" {
		msg = fmt.Sprintf("%s. %s: %s", msg, scCond.Type, scCond.Message)
	}
	return msg
}

// prepareStorageContext resolves the storage context of a job that this pass
// would launch. It returns the context for the job, and a non-empty message
// when the job must wait for tenant storage: the caller then launches nothing
// and records the message with deferProvisioningForStorage.
func (r *ComputeInstanceReconciler) prepareStorageContext(
	ctx context.Context,
	targetClient client.Client,
	instance *v1alpha1.ComputeInstance,
	tenant *v1alpha1.Tenant,
) (context.Context, string, error) {
	log := ctrllog.FromContext(ctx)

	reqTiers := requestedStorageTiers(instance)

	// Resolve and partition storage tier definitions and backend connections.
	// OSAC-managed tiers and connections are injected into ctx for JIT storage
	// provisioning (OSAC-1992), while CSP-managed tiers and skipped tiers are
	// inspected to gate VM provisioning on StorageReady and Tenant.status.storageClasses
	// (OSAC-6596). Requested tiers that already map to a StorageClass need
	// neither, so the catalog and backend lookups are skipped for them.
	var osacTiers, cspTiers []provisioning.TierDefinition
	var skippedTiers bool
	var tierErr error
	if !storageClassesCoverRequestedTiers(tenant, reqTiers) {
		ctx, osacTiers, cspTiers, skippedTiers, tierErr = resolveAndPartitionTierContext(ctx, r.TiersClient, r.BackendsClient, r.SecretsClient, "computeInstance", instance.GetName())
		if tierErr != nil {
			log.Error(tierErr, "tier resolution failed", "computeInstance", instance.GetName())
		}
	}

	reqCSPTiers := requestedCSPTiers(tenant, reqTiers, osacTiers, cspTiers)
	unresolvedTiers := unresolvedRequestedTiers(reqTiers, osacTiers, cspTiers, skippedTiers)
	cspRequested := len(reqCSPTiers) > 0 || len(unresolvedTiers) > 0
	cspStoragePresent := cspRequested || len(cspTiers) > 0 || tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady) != nil

	// Every job this pass would trigger runs the AAP tier validation, so gate
	// day-2 jobs on an existing VM as well as initial provisioning.
	if ready, msg := checkStorageReadiness(tenant, reqTiers, reqCSPTiers, unresolvedTiers, tierErr); !ready {
		return ctx, msg, nil
	}

	// Inject tenant storage classes into context for AAP extra_vars.
	// Prefer Tenant.status.storageClasses (populated by the storage controller);
	// fall back to resolving labeled StorageClasses on the target cluster only
	// when the ClusterStorageReady and StorageReady conditions are absent and no
	// CSP tiers are present (storage controller disabled or hasn't reconciled
	// this tenant yet).
	if len(tenant.Status.StorageClasses) > 0 {
		scs := tenant.Status.StorageClasses
		if cspStoragePresent {
			scs = filterStorageClassesToRequestedTiers(scs, reqTiers)
		}
		if len(scs) > 0 {
			ctx = provisioning.WithTenantStorageClasses(ctx, scs)
		}
	} else if tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady) == nil &&
		!cspStoragePresent {
		tenantName := tenant.GetName()
		resolution, err := getTenantStorageClasses(ctx, targetClient, tenantName)
		if err != nil {
			return ctx, "", fmt.Errorf("failed to resolve tenant storage classes from target cluster for tenant %s: %w", tenantName, err)
		}

		for _, msg := range resolution.duplicateMessages {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonDuplicateStorageClass, eventActionDetectDuplicate, "%s", msg)
		}
		// Without the tier catalog there is no JIT provisioning, so every requested
		// tier needs a StorageClass already on the target cluster.
		if tierErr != nil {
			if unmapped := tiersWithoutStorageClass(reqTiers, countStorageClassNamesByTier(resolution.resolved)); len(unmapped) > 0 {
				return ctx, fmt.Sprintf("Tenant '%s' storage tier catalog resolution failed and requested tier(s) have no StorageClass on the target cluster: %s",
					tenantName, strings.Join(unmapped, ", ")), nil
			}
		}
		if len(resolution.resolved) > 0 {
			log.Info("resolved tenant storage classes from target cluster (status was empty)", "tenant", tenantName, "storageClasses", resolution.resolved)
			ctx = provisioning.WithTenantStorageClasses(ctx, resolution.resolved)
		} else if len(resolution.ambiguousTiers) > 0 {
			log.Info("no tenant storage classes resolved; all matched tiers are ambiguous (multiple StorageClasses per tier)", "tenant", tenantName, "ambiguousTiers", resolution.ambiguousTiers)
			r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonDuplicateStorageClass, eventActionDetectDuplicate,
				"no tenant storage classes resolved for tenant %s; all matched tiers are ambiguous — check StorageClass labels", tenantName)
		} else {
			log.Info("no tenant storage classes resolved from target cluster", "tenant", tenantName)
		}
	}

	return ctx, "", nil
}

func clearWithdrawnRestartProgress(instance *v1alpha1.ComputeInstance) {
	if instance.Spec.RestartRequestedAt == nil && instance.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionRestartInProgress) {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartInProgress, metav1.ConditionFalse, "Restart request withdrawn", v1alpha1.ReasonAsExpected)
	}
}

func (r *ComputeInstanceReconciler) reconcileConfigAndRestart(ctx context.Context, instance *v1alpha1.ComputeInstance) {
	log := ctrllog.FromContext(ctx)
	if computeInstanceConfigApplied(instance) {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionConfigurationApplied, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
		if instance.Spec.RestartRequestedAt != nil {
			if instance.Status.LastRestartedAt == nil || instance.Spec.RestartRequestedAt.After(instance.Status.LastRestartedAt.Time) {
				log.Info("restart completed via provisioning", "restartRequestedAt", instance.Spec.RestartRequestedAt)
				instance.Status.LastRestartedAt = instance.Spec.RestartRequestedAt.DeepCopy()
				instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartInProgress, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
			}
		}
	} else {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionConfigurationApplied, metav1.ConditionFalse, "Applying configuration", v1alpha1.ReasonAsExpected)
		if instance.Spec.RestartRequestedAt != nil {
			if instance.Status.LastRestartedAt == nil || instance.Spec.RestartRequestedAt.After(instance.Status.LastRestartedAt.Time) {
				instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartInProgress, metav1.ConditionTrue,
					fmt.Sprintf("Restart initiated at %s", instance.Spec.RestartRequestedAt.UTC().Format(time.RFC3339)),
					"RestartInProgress")
			}
		}
	}
}

// networkAttachmentFailed reports whether a NetworkAttachment is Ready=False, reason Failed.
func networkAttachmentFailed(na *v1alpha1.NetworkAttachment) bool {
	ready := meta.FindStatusCondition(na.Status.Conditions, v1alpha1.NetworkConditionReady)
	return ready != nil && ready.Status == metav1.ConditionFalse && ready.Reason == v1alpha1.ReasonFailed
}

// networkAttachmentReadyMessage returns the message of the Ready condition of a NetworkAttachment.
func networkAttachmentReadyMessage(na *v1alpha1.NetworkAttachment) string {
	if ready := meta.FindStatusCondition(na.Status.Conditions, v1alpha1.NetworkConditionReady); ready != nil {
		return ready.Message
	}
	return ""
}

func (r *ComputeInstanceReconciler) setNetworkReady(instance *v1alpha1.ComputeInstance, status metav1.ConditionStatus, reason, message string) {
	instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionNetworkReady, status, message, reason)
}

// networkAttachmentPrepared reports whether the Kubernetes Manager's
// vm_attachment result was accepted, so the VM can use the interface.
func networkAttachmentPrepared(na *v1alpha1.NetworkAttachment) bool {
	return na.Status.VMAttachment != nil && na.Status.VMAttachment.Namespace != ""
}

// reconcileNetworkAttachments creates the NetworkAttachment of each VM
// interface when missing and sets NetworkReady while they are not all usable
// yet (VMaaS design, Create steps 3 to 6). It returns them in stored order and
// whether the VM must still wait (one has no accepted vm_attachment).
func (r *ComputeInstanceReconciler) reconcileNetworkAttachments(ctx context.Context, instance *v1alpha1.ComputeInstance) ([]*v1alpha1.NetworkAttachment, bool, error) {
	id := instance.Labels[osacComputeInstanceIDLabel]
	if id == "" {
		return nil, true, fmt.Errorf("compute instance %s has no %s label", instance.Name, osacComputeInstanceIDLabel)
	}
	attachments := instance.Spec.NetworkAttachments
	if len(attachments) == 0 || slices.ContainsFunc(attachments, func(attachment v1alpha1.ComputeNetworkAttachment) bool {
		return len(attachment.SecurityGroupRefs) == 0
	}) {
		r.markNetworkAttachmentFailed(instance, "the ComputeInstance needs network attachments that each have a Subnet and SecurityGroups")
		return nil, true, nil
	}

	nas, err := r.existingNetworkAttachments(ctx, instance)
	if err != nil {
		return nil, true, err
	}
	for i, na := range nas {
		if na != nil {
			continue
		}
		if nas[i], err = r.createNetworkAttachment(ctx, instance, id, i); err != nil {
			return nil, true, err
		}
	}
	if len(instance.Status.ComputeNetworkAttachmentStatuses) != len(attachments) {
		instance.Status.ComputeNetworkAttachmentStatuses = make([]v1alpha1.ComputeNetworkAttachmentStatus, len(attachments))
		for i, attachment := range attachments {
			instance.Status.ComputeNetworkAttachmentStatuses[i].SubnetRef = attachment.SubnetRef
		}
	}

	unprepared := slices.IndexFunc(nas, func(na *v1alpha1.NetworkAttachment) bool { return !networkAttachmentPrepared(na) })
	if failed := slices.IndexFunc(nas, networkAttachmentFailed); failed >= 0 {
		r.markNetworkAttachmentFailed(instance, networkAttachmentReadyMessage(nas[failed]))
		// After a Kubernetes apply failure no VM is created; after a Fabric
		// apply failure the VM stays and its status is still reported.
		return nas, unprepared >= 0, nil
	}
	if unprepared >= 0 {
		message := networkAttachmentReadyMessage(nas[unprepared])
		if message == "" {
			message = "waiting for the network attachment"
		}
		r.setNetworkReady(instance, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentProgressing, message)
	}
	return nas, unprepared >= 0, nil
}

// existingNetworkAttachments returns the NetworkAttachment of each stored
// network attachment, by its fixed name and in stored order; nil for a missing one.
func (r *ComputeInstanceReconciler) existingNetworkAttachments(ctx context.Context, instance *v1alpha1.ComputeInstance) ([]*v1alpha1.NetworkAttachment, error) {
	nas := make([]*v1alpha1.NetworkAttachment, len(instance.Spec.NetworkAttachments))
	for i := range nas {
		na := &v1alpha1.NetworkAttachment{}
		key := r.networkAttachmentKey(instance.Labels[osacComputeInstanceIDLabel], i)
		if err := r.Get(ctx, key, na); err == nil {
			nas[i] = na
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get NetworkAttachment %s: %w", key.Name, err)
		}
	}
	return nas, nil
}

// networkAttachmentKey is the key of the NetworkAttachment of the network
// attachment at index i of the stored list. The list is immutable, so the
// name never changes.
func (r *ComputeInstanceReconciler) networkAttachmentKey(id string, i int) client.ObjectKey {
	return client.ObjectKey{Namespace: r.NetworkingNamespace,
		Name: v1alpha1.NetworkAttachmentName(v1alpha1.NetworkAttachmentTargetComputeInstance, id, attachmentInterfaceName(i))}
}

func (r *ComputeInstanceReconciler) createNetworkAttachment(ctx context.Context, instance *v1alpha1.ComputeInstance, id string, i int) (*v1alpha1.NetworkAttachment, error) {
	attachment := instance.Spec.NetworkAttachments[i]
	key := r.networkAttachmentKey(id, i)
	annotations := map[string]string{osacTenantKey: instance.Annotations[osacTenantKey]}
	if cluster := instance.Annotations[vmClusterAnnotation]; cluster != "" {
		annotations[vmClusterAnnotation] = cluster
	}
	na := &v1alpha1.NetworkAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        key.Name,
			Namespace:   key.Namespace,
			Finalizers:  []string{osacComputeInstanceFinalizer},
			Annotations: annotations,
		},
		Spec: v1alpha1.NetworkAttachmentSpec{
			Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetComputeInstance, ID: id},
			Subnet:         attachment.SubnetRef,
			Interface:      v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfaceOverlay, Name: attachmentInterfaceName(i)},
			SecurityGroups: attachment.SecurityGroupRefs,
		},
	}
	// Create only if missing; AlreadyExists counts as created (VMaaS edge
	// case "Restart between creating the VM's several NetworkAttachments").
	if err := r.Create(ctx, na); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create NetworkAttachment %s: %w", key.Name, err)
	}
	return na, nil
}

// markNetworkAttachmentFailed sets NetworkReady=False NetworkAttachmentFailed,
// phase Failed, and emits the event once.
func (r *ComputeInstanceReconciler) markNetworkAttachmentFailed(instance *v1alpha1.ComputeInstance, message string) {
	if conditionReason(instance, v1alpha1.ComputeInstanceConditionNetworkReady) != v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonNetworkAttachmentFailed, eventActionReconcile, "%s", message)
	}
	r.setNetworkReady(instance, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed, message)
	setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseFailed)
}

// handleProvisioning runs the ocp_virt_vm provision job (VMaaS design, Create
// step 5): one status.jobs entry, task provision, manager none. The first
// launch records status.virtualMachineReference in the same status write. A
// spec change after a provision that ended, Succeeded or Failed (a restart, a
// run strategy or an instance type change), runs the job again as a new
// attempt (decision 23). BeforeLaunch records the version the attempt runs
// for, so a rerun that fails again stops until the spec changes once more; the
// same spec after a failure stays final (design decision D4).
//
// launch is the willTriggerProvisioning answer the storage context was resolved
// for. Without it the job input has no storage context, so the engine only
// tracks the job and starts nothing (networktask.Request.HoldLaunch).
func (r *ComputeInstanceReconciler) handleProvisioning(ctx context.Context, instance *v1alpha1.ComputeInstance, vmNamespace string,
	nas []*v1alpha1.NetworkAttachment, launch bool) (networktask.Outcome, error) {
	log := ctrllog.FromContext(ctx)

	// Check for ManagementStateManual annotation
	if val, exists := instance.Annotations[osacComputeInstanceManagementStateAnnotation]; exists && val == ManagementStateManual {
		log.Info("skipping provisioning due to management-state annotation", "management-state", val)
		return networktask.Outcome{}, nil
	}

	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)

	if provisionRerunDue(instance, entry) {
		log.Info("configuration changed after the provision job ended; running it again",
			"state", entry.State,
			"provisionConfigVersion", instance.Status.ProvisionConfigVersion,
			"desiredConfigVersion", instance.Status.DesiredConfigVersion)
		r.Engine.MarkForRerun(instance, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
	}

	vars, err := provisioning.JobVars(ctx, instance)
	if err != nil {
		return networktask.Outcome{}, fmt.Errorf("build the provision job input: %w", err)
	}
	vars["vm_network"] = vmNetwork(vmNamespace, instance.Labels[osacComputeInstanceIDLabel], r.provisioningEnabled(), nas)
	desired := instance.Status.DesiredConfigVersion
	return r.Engine.Run(ctx, instance, networktask.Request{
		Task:     computeInstanceProvisionTask,
		Manager:  v1alpha1.NetworkJobManagerNone,
		Kind:     kindComputeInstance,
		Template: r.ProvisionTemplate,
		Vars:     vars,
		// The job input of a pass that may not launch has no storage context.
		HoldLaunch: !launch,
		Supersede: func(job *aap.Job) bool {
			// OSAC-8561: Stop must interrupt the readiness wait of an active
			// start. A job launched with Halted already applies Stop.
			return instance.Spec.RunStrategy == v1alpha1.RunStrategyHalted && provisionJobStartsVM(job)
		},
		BeforeLaunch: func() error {
			instance.Status.VirtualMachineReference = &v1alpha1.VirtualMachineReferenceType{
				Namespace:                  vmNamespace,
				KubeVirtVirtualMachineName: instance.Name,
			}
			instance.Status.ProvisionConfigVersion = desired
			return nil
		},
	})
}

// provisionJobStartsVM reads the strategy the playbook received, including
// the playbook's Always default when an older launch omitted the strategy.
func provisionJobStartsVM(job *aap.Job) bool {
	var launch struct {
		Vars struct {
			Resource struct {
				Spec *struct {
					RunStrategy v1alpha1.RunStrategyType `json:"runStrategy"`
				} `json:"spec"`
			} `json:"resource"`
		} `json:"osac_job_vars"`
	}
	if json.Unmarshal([]byte(job.ExtraVars), &launch) != nil || launch.Vars.Resource.Spec == nil {
		return false
	}
	strategy := launch.Vars.Resource.Spec.RunStrategy
	return strategy == v1alpha1.RunStrategyAlways || strategy == ""
}

// provisionRerunDue reports whether the provision job that ended must run again
// because the spec changed after it ran.
func provisionRerunDue(instance *v1alpha1.ComputeInstance, entry *v1alpha1.NetworkJobStatus) bool {
	return entry != nil && (entry.State == v1alpha1.NetworkJobStateSucceeded || entry.State == v1alpha1.NetworkJobStateFailed) &&
		instance.Status.ProvisionConfigVersion != instance.Status.DesiredConfigVersion
}

// computeInstanceConfigApplied reports whether the provision job succeeded
// with the current desiredConfigVersion.
func computeInstanceConfigApplied(instance *v1alpha1.ComputeInstance) bool {
	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
	return entry != nil && entry.State == v1alpha1.NetworkJobStateSucceeded &&
		instance.Status.ProvisionConfigVersion == instance.Status.DesiredConfigVersion
}

// vmInterface is what address discovery knows of one interface of the VM.
type vmInterface struct {
	name     string
	subnetID string
	// static is true on a static Subnet: the tenant sets the address inside the
	// guest, and OSAC neither reads nor waits for it.
	static bool
	// overlay is the Subnet's overlay range, empty while it is not known.
	overlay []string
	// known is the address in status, accepted by an earlier reconcile.
	known string
}

// accepts reports whether an address the VMI reports is the interface's. The
// guest reports its address, so it is trusted only inside the Subnet's overlay
// range. With no range known (a missing or ambiguous Subnet, or no status.ipam
// yet) the check fails closed: only the address already in status is kept.
func (i vmInterface) accepts(address netip.Addr) bool {
	switch {
	case i.static:
		return false
	case len(i.overlay) == 0:
		return address.String() == i.known
	}
	return addressInCIDRs(address, i.overlay)
}

// missing says what the interface waits for while it has no address.
func (i vmInterface) missing() string {
	if len(i.overlay) == 0 {
		return fmt.Sprintf("the address range of the Subnet %q for the VM interface %s", i.subnetID, i.name)
	}
	return fmt.Sprintf("an IPv4 address in %s on the VM interface %s", strings.Join(i.overlay, ", "), i.name)
}

// vmInterfaces returns the interfaces of the VM in stored order.
func (r *ComputeInstanceReconciler) vmInterfaces(ctx context.Context, instance *v1alpha1.ComputeInstance,
	nas []*v1alpha1.NetworkAttachment) ([]vmInterface, error) {
	interfaces := make([]vmInterface, len(nas))
	for i, na := range nas {
		interfaces[i] = vmInterface{
			name:     vmInterfaceName(i),
			subnetID: instance.Spec.NetworkAttachments[i].SubnetRef,
			static:   na.Status.VMServices != nil && na.Status.VMServices.DHCP == v1alpha1.VMDHCPNone,
			known:    instance.Status.ComputeNetworkAttachmentStatuses[i].IPAddress,
		}
		if interfaces[i].static {
			continue
		}
		overlay, err := r.subnetOverlayCIDRs(ctx, interfaces[i].subnetID)
		if err != nil {
			return nil, err
		}
		interfaces[i].overlay = overlay
	}
	return interfaces, nil
}

// reconcileNetworkStatus discovers the VM's MAC and IP addresses and sets NetworkReady
// (VMaaS design, Network status and address discovery).
func (r *ComputeInstanceReconciler) reconcileNetworkStatus(ctx context.Context, instance *v1alpha1.ComputeInstance,
	nas []*v1alpha1.NetworkAttachment, kv *kubevirtv1.VirtualMachine) (ctrl.Result, error) {
	vmi, err := r.runningVMI(ctx, instance, kv)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !r.provisioningEnabled() {
		instance.Status.ComputeNetworkAttachmentStatuses = nil
		if vmi == nil {
			instance.Status.Interfaces = configuredVMInterfaces(kv, vmNetworkDefault)
		} else {
			instance.Status.Interfaces, _ = observedVMIInterfaces(vmi, vmNetworkDefault, nil)
		}
		return ctrl.Result{}, nil
	}

	failed := slices.ContainsFunc(nas, networkAttachmentFailed)
	statuses := instance.Status.ComputeNetworkAttachmentStatuses
	if vmi == nil {
		for i := range statuses {
			statuses[i].IPAddress = ""
		}
		instance.Status.Interfaces = configuredVMInterfaces(kv, vmNetworkTenant)
		if !failed {
			r.setNetworkReady(instance, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonVMNotRunning, "the VM is not running")
		}
		return ctrl.Result{}, nil
	}

	interfaces, err := r.vmInterfaces(ctx, instance, nas)
	if err != nil {
		return ctrl.Result{}, err
	}
	var addresses map[string]string
	instance.Status.Interfaces, addresses = observedVMIInterfaces(vmi, vmNetworkTenant, func(name string, address netip.Addr) bool {
		i := slices.IndexFunc(interfaces, func(iface vmInterface) bool { return iface.name == name })
		return i >= 0 && interfaces[i].accepts(address)
	})

	result := ctrl.Result{}
	var discovered, waitingFor, waiting []string
	for i, iface := range interfaces {
		address := addresses[iface.name]
		statuses[i].IPAddress = address
		if iface.static {
			continue
		}
		if len(iface.overlay) == 0 {
			// The controller does not watch Subnets: poll until the range arrives.
			result = mergeReconcileResult(result, ctrl.Result{RequeueAfter: r.StatusPollInterval})
		}
		if address == "" {
			waiting = append(waiting, iface.name)
			waitingFor = append(waitingFor, iface.missing())
			continue
		}
		discovered = append(discovered, address)
		if bound := boundIPv4Address(nas[i]); address != iface.known && bound != "" && address != bound {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonIPAddressChanged, eventActionReconcile,
				"the address of the VM interface %s changed from %s to %s; the network attachment keeps %s", iface.name, bound, address, bound)
		}
	}
	if len(waiting) > 0 {
		if !failed {
			r.setNetworkReady(instance, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForIPAddress,
				"waiting for "+strings.Join(waitingFor, ", "))
		}
		return mergeReconcileResult(r.ipAddressNotFound(instance, vmi, waiting), result), nil
	}
	if failed {
		return result, nil
	}

	unbound := slices.IndexFunc(nas, func(na *v1alpha1.NetworkAttachment) bool {
		return !meta.IsStatusConditionTrue(na.Status.Conditions, v1alpha1.NetworkConditionReady)
	})
	if unbound >= 0 {
		message := networkAttachmentReadyMessage(nas[unbound])
		if message == "" {
			message = "waiting for the fabric binding of the VM address"
		}
		r.setNetworkReady(instance, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForFabricBinding, message)
		return result, nil
	}
	if conditionStatus(instance, v1alpha1.ComputeInstanceConditionNetworkReady) != metav1.ConditionTrue {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonNetworkAttached, eventActionReconcile,
			"network attachment ready, IP: %s", strings.Join(discovered, ", "))
	}
	r.setNetworkReady(instance, metav1.ConditionTrue, v1alpha1.ComputeInstanceReasonIPDiscovered, "")
	return result, nil
}

// reconcileReadyCondition sets Ready: a ready VM and NetworkReady=True.
func (r *ComputeInstanceReconciler) reconcileReadyCondition(instance *v1alpha1.ComputeInstance, kv *kubevirtv1.VirtualMachine) {
	oldReadyStatus := conditionStatus(instance, v1alpha1.ComputeInstanceConditionReady)
	vmReady := kv != nil && kvVMHasConditionWithStatus(kv, kubevirtv1.VirtualMachineReady, corev1.ConditionTrue)
	networkReady := instance.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionNetworkReady)
	if vmReady && networkReady {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionReady, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
		if oldReadyStatus != metav1.ConditionTrue {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonReady, eventActionReconcile,
				"VirtualMachine is ready, IP: %s", instance.GetIPAddress())
		}
		return
	}
	message := ""
	if vmReady && !networkReady {
		message = "waiting for the VM network"
	}
	instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionReady, metav1.ConditionFalse, message, v1alpha1.ReasonAsExpected)
}

// runningVMI returns the VM's VirtualMachineInstance when it is Running, or nil.
func (r *ComputeInstanceReconciler) runningVMI(ctx context.Context, instance *v1alpha1.ComputeInstance, kv *kubevirtv1.VirtualMachine) (*kubevirtv1.VirtualMachineInstance, error) {
	if kv == nil {
		return nil, nil
	}
	targetClient, err := getTargetClient(ctx, r.mgr, r.targetCluster)
	if err != nil {
		return nil, err
	}
	vmi := &kubevirtv1.VirtualMachineInstance{}
	if err := targetClient.Get(ctx, types.NamespacedName{Namespace: kv.Namespace, Name: kv.Name}, vmi); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get VirtualMachineInstance %s/%s: %w", kv.Namespace, kv.Name, err)
	}
	if vmi.Status.Phase != kubevirtv1.Running {
		return nil, nil
	}
	return vmi, nil
}

// subnetOverlayCIDRs returns the overlay range of the Subnet with the given
// API ID (Subnet status.ipam, contract §4.8). It returns no range when the ID
// is empty, the Subnet is missing or ambiguous, or status.ipam is not set yet;
// the caller then accepts no address.
func (r *ComputeInstanceReconciler) subnetOverlayCIDRs(ctx context.Context, subnetID string) ([]string, error) {
	if subnetID == "" {
		return nil, nil
	}
	list := &v1alpha1.SubnetList{}
	if err := r.List(ctx, list, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{osacSubnetIDLabel: subnetID}); err != nil {
		return nil, fmt.Errorf("list Subnet %s: %w", subnetID, err)
	}
	if len(list.Items) != 1 || list.Items[0].Status.IPAM == nil {
		return nil, nil
	}
	return list.Items[0].Status.IPAM.OverlayIPv4CIDRs, nil
}

// configuredVMInterfaces reports a MAC explicitly present in the VM template when
// there is no running VMI. A previous VMI's dynamically assigned MAC is not authoritative.
func configuredVMInterfaces(vm *kubevirtv1.VirtualMachine, primary string) []v1alpha1.ComputeInstanceInterfaceStatus {
	if vm == nil || vm.Spec.Template == nil || !vm.DeletionTimestamp.IsZero() {
		return nil
	}
	var statuses []v1alpha1.ComputeInstanceInterfaceStatus
	for _, iface := range vm.Spec.Template.Spec.Domain.Devices.Interfaces {
		if mac := canonicalInterfaceMAC(iface.MacAddress); iface.Name != "" && mac != "" {
			status := v1alpha1.ComputeInstanceInterfaceStatus{Name: iface.Name, MACAddress: mac}
			if iface.Name == primary {
				statuses = slices.Insert(statuses, 0, status)
			} else {
				statuses = append(statuses, status)
			}
		}
	}
	return statuses
}

// observedVMIInterfaces projects named NICs declared in the VMI spec (including the
// OSAC-provisioned primary NIC). Each IP and MAC come from the same VMI status entry.
// The accepted IPs are also returned by interface name for attachment reconciliation.
func observedVMIInterfaces(vmi *kubevirtv1.VirtualMachineInstance, primary string,
	acceptIP func(string, netip.Addr) bool) ([]v1alpha1.ComputeInstanceInterfaceStatus, map[string]string) {
	configured := map[string]bool{primary: true}
	for _, iface := range vmi.Spec.Domain.Devices.Interfaces {
		if iface.Name != "" {
			configured[iface.Name] = true
		}
	}
	var statuses []v1alpha1.ComputeInstanceInterfaceStatus
	addresses := map[string]string{}
	for _, iface := range vmi.Status.Interfaces {
		if !configured[iface.Name] {
			continue
		}
		status := v1alpha1.ComputeInstanceInterfaceStatus{
			Name:       iface.Name,
			IPAddress:  firstIPv4OfInterface(iface, acceptIP),
			MACAddress: canonicalInterfaceMAC(iface.MAC),
		}
		if status.IPAddress == "" && status.MACAddress == "" {
			continue
		}
		delete(configured, iface.Name)
		addresses[iface.Name] = status.IPAddress
		if iface.Name == primary {
			statuses = slices.Insert(statuses, 0, status)
			continue
		}
		statuses = append(statuses, status)
	}
	if !vmi.DeletionTimestamp.IsZero() {
		return nil, addresses
	}
	return statuses, addresses
}

func canonicalInterfaceMAC(value string) string {
	mac, err := net.ParseMAC(value)
	if err != nil || len(mac) != 6 {
		return ""
	}
	return mac.String()
}

// firstIPv4OfInterface selects one canonical IPv4 address, trying the VMI's
// address list first and its scalar IP as a fallback.
func firstIPv4OfInterface(iface kubevirtv1.VirtualMachineInstanceNetworkInterface, acceptIP func(string, netip.Addr) bool) string {
	for _, candidate := range append(slices.Clone(iface.IPs), iface.IP) {
		address, err := netip.ParseAddr(candidate)
		if err != nil || !address.Is4() || address.String() != candidate {
			continue
		}
		if acceptIP == nil || acceptIP(iface.Name, address) {
			return candidate
		}
	}
	return ""
}

func addressInCIDRs(address netip.Addr, cidrs []string) bool {
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(cidr)
		if err == nil && prefix.Contains(address) {
			return true
		}
	}
	return false
}

// boundIPv4Address returns the VM address in the NetworkAttachment's stored
// task input (network_attachment.interface.ipv4_address), or "".
func boundIPv4Address(na *v1alpha1.NetworkAttachment) string {
	if na == nil {
		return ""
	}
	input, err := networktask.LoadInput(na)
	if err != nil || input == nil {
		return ""
	}
	attachment, _ := input["network_attachment"].(map[string]any)
	iface, _ := attachment["interface"].(map[string]any)
	address, _ := iface["ipv4_address"].(string)
	return address
}

// ipAddressNotFound emits IPAddressNotFound once per VMI, 10 minutes after
// its transition to Running, naming the interfaces without an address, and
// returns when to check again.
func (r *ComputeInstanceReconciler) ipAddressNotFound(instance *v1alpha1.ComputeInstance, vmi *kubevirtv1.VirtualMachineInstance, interfaces []string) ctrl.Result {
	runningSince := time.Time{}
	for _, transition := range vmi.Status.PhaseTransitionTimestamps {
		if transition.Phase == kubevirtv1.Running && transition.PhaseTransitionTimestamp.Time.After(runningSince) {
			runningSince = transition.PhaseTransitionTimestamp.Time
		}
	}
	if runningSince.IsZero() {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}
	}
	if wait := runningSince.Add(ipAddressNotFoundDelay).Sub(r.clock()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}
	}
	r.ipNotFoundMu.Lock()
	defer r.ipNotFoundMu.Unlock()
	if r.ipNotFoundEvents == nil {
		r.ipNotFoundEvents = map[types.UID]bool{}
	}
	if !r.ipNotFoundEvents[vmi.UID] {
		r.ipNotFoundEvents[vmi.UID] = true
		r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonIPAddressNotFound, eventActionReconcile,
			"the VM has no usable IPv4 address on interface %s after %s (none reported, or none in the Subnet range)",
			strings.Join(interfaces, ", "), ipAddressNotFoundDelay)
	}
	return ctrl.Result{}
}

func (r *ComputeInstanceReconciler) handleDelete(ctx context.Context, _ reconcile.Request, instance *v1alpha1.ComputeInstance) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	log.Info("deleting compute instance")

	setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseDeleting)
	instance.Status.LastProvisioningFailure = nil
	instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse,
		"ComputeInstance is being deleted", v1alpha1.ReasonDeleting)
	instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionReady, metav1.ConditionFalse,
		"ComputeInstance is being deleted", v1alpha1.ReasonDeleting)

	// Base finalizer has already been removed, cleanup complete
	if !controllerutil.ContainsFinalizer(instance, osacComputeInstanceFinalizer) {
		return ctrl.Result{}, nil
	}

	// Hold until no automatic ExternalIPAttachment or ExternalIP CR remains;
	// the fulfillment service deletes them (VMaaS design, Delete step 2).
	remains, err := automaticExternalAccessRemains(ctx, r.Client, r.NetworkingNamespace,
		autoExternalIPOwner{kind: computeInstanceOwner, id: instance.Labels[osacComputeInstanceIDLabel]})
	if err != nil {
		return ctrl.Result{}, err
	}
	if remains {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	vmGone, result, err := r.removeVM(ctx, instance)
	if err != nil || !vmGone {
		return result, err
	}

	if r.provisioningEnabled() {
		gone, err := r.deleteNetworkAttachments(ctx, instance)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !gone {
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
	}

	// Write the deletion status first; remove the finalizer on a later reconcile.
	if !equality.Semantic.DeepEqual(instance.Status, *r.persistedStatus(ctx, instance)) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if controllerutil.RemoveFinalizer(instance, osacComputeInstanceFinalizer) {
		if err := r.Update(ctx, instance); err != nil {
			return ctrl.Result{}, err
		}
	}
	r.Engine.Forget(instance.UID)
	return ctrl.Result{}, nil
}

// persistedStatus returns the status last read from the cache.
func (r *ComputeInstanceReconciler) persistedStatus(ctx context.Context, instance *v1alpha1.ComputeInstance) *v1alpha1.ComputeInstanceStatus {
	current := &v1alpha1.ComputeInstance{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), current); err != nil {
		return &v1alpha1.ComputeInstanceStatus{}
	}
	return &current.Status
}

// removeVM removes the VM (VMaaS design, Delete step 4): it cancels a running
// provision job and waits for its end, runs the deprovision job when a
// provision job ever started, then waits until the VM, the VMI, the
// virt-launcher pod, the DataVolumes and the Secrets are gone.
func (r *ComputeInstanceReconciler) removeVM(ctx context.Context, instance *v1alpha1.ComputeInstance) (bool, ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	if val, exists := instance.Annotations[osacComputeInstanceManagementStateAnnotation]; exists && val == ManagementStateManual {
		log.Info("skipping deprovisioning due to management-state annotation", "management-state", val)
		return true, ctrl.Result{}, nil
	}

	done, wait, err := r.Engine.CancelForDelete(ctx, instance, kindComputeInstance)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if !done {
		return false, ctrl.Result{RequeueAfter: wait}, nil
	}
	if !networktask.Started(instance, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone) ||
		instance.Status.VirtualMachineReference == nil {
		// No provision job ever started: no VM exists.
		return true, ctrl.Result{}, nil
	}

	namespace := instance.Status.VirtualMachineReference.Namespace
	vars, err := provisioning.JobVars(ctx, instance)
	if err != nil {
		return false, ctrl.Result{}, fmt.Errorf("build the deprovision job input: %w", err)
	}
	var nas []*v1alpha1.NetworkAttachment
	if r.provisioningEnabled() {
		nas, err = r.existingNetworkAttachments(ctx, instance)
		if err != nil {
			return false, ctrl.Result{}, err
		}
	}
	vars["vm_network"] = vmNetwork(namespace, instance.Labels[osacComputeInstanceIDLabel], r.provisioningEnabled(), nas)
	outcome, err := r.Engine.Run(ctx, instance, networktask.Request{
		Task:     computeInstanceDeprovisionTask,
		Manager:  v1alpha1.NetworkJobManagerNone,
		Kind:     kindComputeInstance,
		Template: r.DeprovisionTemplate,
		Vars:     vars,
	})
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if !outcome.Succeeded() {
		return false, ctrl.Result{RequeueAfter: outcome.RequeueAfter}, nil
	}

	gone, err := r.vmResourcesGone(ctx, instance, namespace)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if !gone {
		return false, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}
	return true, ctrl.Result{}, nil
}

// vmResourcesGone reports whether the VM and VMI (by name) and the
// virt-launcher pod, DataVolumes and Secrets (by the API ID label) are gone
// from the VM namespace. It reads the API server, not a cache.
func (r *ComputeInstanceReconciler) vmResourcesGone(ctx context.Context, instance *v1alpha1.ComputeInstance, namespace string) (bool, error) {
	cluster, err := r.mgr.GetCluster(ctx, r.targetCluster)
	if err != nil {
		return false, err
	}
	reader := cluster.GetAPIReader()
	key := types.NamespacedName{Namespace: namespace, Name: instance.Name}
	for _, obj := range []client.Object{&kubevirtv1.VirtualMachine{}, &kubevirtv1.VirtualMachineInstance{}} {
		if err := reader.Get(ctx, key, obj); err == nil {
			return false, nil
		} else if !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	selector := client.MatchingLabels{computeInstanceIDVMLabel: instance.Labels[osacComputeInstanceIDLabel]}
	if instance.Labels[osacComputeInstanceIDLabel] == "" {
		return true, nil
	}
	dataVolumes := &unstructured.UnstructuredList{}
	dataVolumes.SetGroupVersionKind(dataVolumeListGVK)
	for _, list := range []client.ObjectList{&corev1.PodList{}, &corev1.SecretList{}, dataVolumes} {
		if err := reader.List(ctx, list, client.InNamespace(namespace), selector); err != nil {
			if meta.IsNoMatchError(err) {
				// CDI is not installed: no DataVolume can exist.
				continue
			}
			return false, err
		}
		if meta.LenList(list) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// deleteNetworkAttachments deletes every NetworkAttachment of the VM, in
// parallel, and reports whether all of them are gone (VMaaS design, Delete
// steps 5 to 7).
func (r *ComputeInstanceReconciler) deleteNetworkAttachments(ctx context.Context, instance *v1alpha1.ComputeInstance) (bool, error) {
	id := instance.Labels[osacComputeInstanceIDLabel]
	if id == "" {
		return true, nil
	}
	allGone := true
	for i := range instance.Spec.NetworkAttachments {
		gone, err := r.deleteNetworkAttachment(ctx, r.networkAttachmentKey(id, i))
		if err != nil {
			return false, err
		}
		allGone = allGone && gone
	}
	return allGone, nil
}

// deleteNetworkAttachment deletes a NetworkAttachment and removes the
// ComputeInstance finalizer from it once only that finalizer remains. It reads
// the API server, not the cache. It returns true when the NetworkAttachment is gone.
func (r *ComputeInstanceReconciler) deleteNetworkAttachment(ctx context.Context, key client.ObjectKey) (bool, error) {
	na := &v1alpha1.NetworkAttachment{}
	if err := r.APIReader.Get(ctx, key, na); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}
	if na.DeletionTimestamp.IsZero() {
		if err := r.Delete(ctx, na); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete NetworkAttachment %s: %w", key.Name, err)
		}
		return false, nil
	}
	if len(na.Finalizers) == 1 && na.Finalizers[0] == osacComputeInstanceFinalizer {
		base := na.DeepCopy()
		controllerutil.RemoveFinalizer(na, osacComputeInstanceFinalizer)
		if err := r.Patch(ctx, na, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	return false, nil
}

// initializeStatusConditions initializes the conditions that haven't already been initialized.
func (r *ComputeInstanceReconciler) initializeStatusConditions(instance *v1alpha1.ComputeInstance) {
	r.initializeStatusCondition(
		instance,
		v1alpha1.ComputeInstanceConditionConfigurationApplied,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ComputeInstanceConditionReady,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ComputeInstanceConditionProvisioned,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
	r.initializeStatusCondition(
		instance,
		v1alpha1.ComputeInstanceConditionRestartRequired,
		metav1.ConditionFalse,
		v1alpha1.ReasonInitialized,
	)
}

// initializeStatusCondition initializes a condition, but only if it is not already initialized.
func (r *ComputeInstanceReconciler) initializeStatusCondition(instance *v1alpha1.ComputeInstance,
	conditionType v1alpha1.ComputeInstanceConditionType, status metav1.ConditionStatus, reason string) {
	if instance.Status.Conditions == nil {
		instance.Status.Conditions = []metav1.Condition{}
	}
	condition := instance.GetStatusCondition(conditionType)
	if condition != nil {
		return
	}
	instance.SetStatusCondition(conditionType, status, "", reason)
}

func (r *ComputeInstanceReconciler) findKubeVirtVMs(ctx context.Context, targetClient client.Client, instance *v1alpha1.ComputeInstance, nsName string) (*kubevirtv1.VirtualMachine, error) {
	log := ctrllog.FromContext(ctx)

	var kubeVirtVMList kubevirtv1.VirtualMachineList
	if err := targetClient.List(ctx, &kubeVirtVMList, client.InNamespace(nsName), labelSelectorFromComputeInstanceInstance(instance)); err != nil {
		log.Error(err, "failed to list KubeVirt VMs")
		return nil, err
	}

	if len(kubeVirtVMList.Items) > 1 {
		return nil, fmt.Errorf("found too many (%d) matching KubeVirt VMs for %s", len(kubeVirtVMList.Items), instance.GetName())
	}

	if len(kubeVirtVMList.Items) == 0 {
		return nil, nil
	}

	return &kubeVirtVMList.Items[0], nil
}

// handleKubeVirtVM records the VM reference and sets the Provisioned and
// RestartRequired conditions from the KubeVirt VM. Ready and the address are
// set by reconcileNetworkStatus and reconcileReadyCondition.
func (r *ComputeInstanceReconciler) handleKubeVirtVM(ctx context.Context, instance *v1alpha1.ComputeInstance,
	kv *kubevirtv1.VirtualMachine) {
	log := ctrllog.FromContext(ctx)

	name := kv.GetName()
	instance.SetVirtualMachineReferenceKubeVirtVirtualMachineName(name)
	instance.SetVirtualMachineReferenceNamespace(kv.GetNamespace())

	// Provisioned reflects whether compute AND storage resources are allocated.
	// While PrintableStatus="Provisioning", KubeVirt is still creating DataVolumes
	// (storage not yet ready). Known error states (DataVolumeError, ErrorPvcNotFound,
	// etc.) indicate provisioning failure. Known operational states (Running, Stopped,
	// etc.) indicate success. Unknown/new statuses default to error to avoid falsely
	// claiming success.
	//
	// Empty PrintableStatus and Unschedulable are transient during VM creation and
	// must NOT set ProvisioningFailed — see determinePhaseFromPrintableStatus for
	// the symmetric phase handling.
	oldProvisionedReason := conditionReason(instance, v1alpha1.ComputeInstanceConditionProvisioned)
	if kv.Status.PrintableStatus == "" {
		// PrintableStatus not yet set by KubeVirt — our watch fires before
		// KubeVirt's controller processes the new VM CR. Preserve the current
		// Provisioned condition to avoid a transient ProvisioningFailed.
		log.Info("KubeVirt PrintableStatus not yet set, skipping provisioned condition update")
	} else if kv.Status.PrintableStatus == kubevirtv1.VirtualMachineStatusProvisioning {
		msg := fmt.Sprintf("Creating DataVolumes for boot disk (%dGiB)", instance.Spec.BootDisk.SizeGiB)
		if len(instance.Spec.AdditionalDisks) > 0 {
			msg = fmt.Sprintf("%s and %d additional disk(s)", msg, len(instance.Spec.AdditionalDisks))
		}
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, msg, v1alpha1.ReasonProvisioningStorage)
		if oldProvisionedReason != v1alpha1.ReasonProvisioningStorage {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonProvisioningStorage, eventActionReconcile, "%s", msg)
		}
	} else if kv.Status.PrintableStatus == kubevirtv1.VirtualMachineStatusUnschedulable {
		// Unschedulable is transient during initial VM boot — the scheduler
		// may need time to find a suitable node. Treat as a non-fatal
		// scheduling wait rather than a provisioning failure.
		msg := schedulingWaitMessage(kv)
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, msg, v1alpha1.ReasonScheduling)
	} else if msg := provisioningErrorMessage(kv); msg != "" {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, msg, v1alpha1.ReasonProvisioningFailed)
		if oldProvisionedReason != v1alpha1.ReasonProvisioningFailed {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonProvisioningFailed, eventActionReconcile, "%s", msg)
		}
	} else if isOperationalStatus(kv.Status.PrintableStatus) {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionTrue, "All infrastructure resources provisioned successfully", v1alpha1.ReasonInfrastructureReady)
		if oldProvisionedReason != v1alpha1.ReasonInfrastructureReady {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonInfrastructureReady, eventActionReconcile, "All infrastructure resources provisioned successfully")
		}
	} else {
		msg := fmt.Sprintf("VM entered unexpected status: %s", kv.Status.PrintableStatus)
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, msg, v1alpha1.ReasonProvisioningFailed)
		if oldProvisionedReason != v1alpha1.ReasonProvisioningFailed {
			r.Recorder.Eventf(instance, nil, corev1.EventTypeWarning, eventReasonProvisioningFailed, eventActionReconcile, "%s", msg)
		}
	}

	// RestartRequired mirrors KubeVirt's RestartRequired condition, which is set when
	// CPU/memory/device changes have been applied to the VM spec but require a reboot.
	if kvVMHasConditionWithStatus(kv, kubevirtv1.VirtualMachineRestartRequired, corev1.ConditionTrue) {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartRequired, metav1.ConditionTrue, "", v1alpha1.ReasonAsExpected)
	} else {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionRestartRequired, metav1.ConditionFalse, "", v1alpha1.ReasonAsExpected)
	}
}

// handleDesiredConfigVersion records the spec hash and invalidates failure data
// from an earlier configuration before readiness gates can defer provisioning.
func (r *ComputeInstanceReconciler) handleDesiredConfigVersion(ctx context.Context, instance *v1alpha1.ComputeInstance) error {
	version, err := provisioning.ComputeDesiredConfigVersion(instance.Spec)
	if err != nil {
		return err
	}
	instance.Status.DesiredConfigVersion = version
	if instance.Annotations[osacComputeInstanceManagementStateAnnotation] == ManagementStateManual {
		return nil
	}
	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
	if instance.Status.ProvisionConfigVersion != version ||
		(entry != nil && entry.State == v1alpha1.NetworkJobStateSucceeded) {
		instance.Status.LastProvisioningFailure = nil
	}
	if entry != nil && (entry.State == v1alpha1.NetworkJobStateRetrying ||
		entry.State == v1alpha1.NetworkJobStateCancelled || entry.State == v1alpha1.NetworkJobStateFailed) &&
		instance.Status.ProvisionConfigVersion != version && entry.LastFailure != nil {
		// Keep the job state and retry tracking; only the old failure is stale.
		entry.LastFailure = nil
		if err := r.Status().Update(ctx, instance); err != nil {
			return fmt.Errorf("clear previous provision configuration failure: %w", err)
		}
	}
	return nil
}

func kvVMGetCondition(vm *kubevirtv1.VirtualMachine, cond kubevirtv1.VirtualMachineConditionType) *kubevirtv1.VirtualMachineCondition {
	if vm == nil {
		return nil
	}
	for _, c := range vm.Status.Conditions {
		if c.Type == cond {
			return &c
		}
	}
	return nil
}

func kvVMHasConditionWithStatus(vm *kubevirtv1.VirtualMachine, cond kubevirtv1.VirtualMachineConditionType, status corev1.ConditionStatus) bool {
	c := kvVMGetCondition(vm, cond)
	return c != nil && c.Status == status
}

// provisioningErrorMessage returns a non-empty error message when the VM's
// PrintableStatus indicates a provisioning failure (DataVolumeError,
// ErrorPvcNotFound, ErrorUnschedulable, etc.). It extracts detail from the VM's
// conditions when available. Returns "" for non-error states.
func provisioningErrorMessage(kv *kubevirtv1.VirtualMachine) string {
	var prefix string
	switch kv.Status.PrintableStatus {
	case kubevirtv1.VirtualMachineStatusDataVolumeError:
		prefix = "Boot disk provisioning failed"
	case kubevirtv1.VirtualMachineStatusPvcNotFound:
		prefix = "Boot disk provisioning failed: PVC not found"
	case kubevirtv1.VirtualMachineStatusCrashLoopBackOff:
		prefix = "VM is in CrashLoopBackOff"
	case kubevirtv1.VirtualMachineStatusErrImagePull,
		kubevirtv1.VirtualMachineStatusImagePullBackOff:
		prefix = "VM image pull failed"
	case kubevirtv1.VirtualMachineStatusTerminating:
		prefix = "VM is terminating unexpectedly"
	default:
		return ""
	}

	// Collect messages from False conditions for additional detail.
	var detail string
	for _, c := range kv.Status.Conditions {
		if c.Status == corev1.ConditionFalse && c.Message != "" {
			detail = c.Message
			break
		}
	}
	if detail != "" {
		return fmt.Sprintf("%s: %s", prefix, detail)
	}
	return prefix
}

// schedulingWaitMessage builds a human-readable message for the Unschedulable
// PrintableStatus, extracting detail from the VM's conditions when available.
func schedulingWaitMessage(kv *kubevirtv1.VirtualMachine) string {
	msg := "VM is waiting for a schedulable node"
	for _, c := range kv.Status.Conditions {
		if c.Status == corev1.ConditionFalse && c.Message != "" {
			return fmt.Sprintf("%s: %s", msg, c.Message)
		}
	}
	return msg
}

// isOperationalStatus returns true when the PrintableStatus represents a known
// operational (non-error) state where compute and storage resources are allocated.
// Unknown or new statuses return false so they don't silently claim success —
// mirroring the defensive posture of determinePhaseFromPrintableStatus.
func isOperationalStatus(status kubevirtv1.VirtualMachinePrintableStatus) bool {
	switch status {
	case kubevirtv1.VirtualMachineStatusRunning,
		kubevirtv1.VirtualMachineStatusStopped,
		kubevirtv1.VirtualMachineStatusPaused,
		kubevirtv1.VirtualMachineStatusStarting,
		kubevirtv1.VirtualMachineStatusWaitingForVolumeBinding,
		kubevirtv1.VirtualMachineStatusMigrating,
		kubevirtv1.VirtualMachineStatusWaitingForReceiver,
		kubevirtv1.VirtualMachineStatusStopping,
		kubevirtv1.VirtualMachineStatusUnknown:
		return true
	default:
		return false
	}
}

// determinePhaseFromPrintableStatus maps a KubeVirt VirtualMachine's PrintableStatus
// to a ComputeInstancePhaseType.
//
// Transient startup states (Provisioning, WaitingForVolumeBinding, Unschedulable) map to
// Starting because they are normal steps in the VM creation sequence, not error conditions.
//
// Paused is checked via both PrintableStatus (KubeVirt v1.6.0+) and the VirtualMachinePaused
// condition (older versions where PrintableStatus stayed "Running" when paused).
//
// Migrating and WaitingForReceiver map to Running because the source VM remains accessible
// throughout live migration. OSAC does not trigger live migration but it can be infra-initiated.
//
// Unknown preserves currentPhase: the hypervisor host is temporarily unreachable and the VM
// may still be healthy. The phase clears automatically when the host recovers.
//
// An empty PrintableStatus ("") occurs when our watch fires before KubeVirt's controller
// has processed the new VM CR. Like Unknown, it preserves the current phase to avoid a
// transient Failed.
//
// All remaining values (Terminating, CrashLoopBackOff, ErrorUnschedulable, ErrImagePull,
// ImagePullBackOff, ErrorPvcNotFound, DataVolumeError) map to Failed.
func determinePhaseFromPrintableStatus(ctx context.Context, kv *kubevirtv1.VirtualMachine, currentPhase v1alpha1.ComputeInstancePhaseType) v1alpha1.ComputeInstancePhaseType {
	log := ctrllog.FromContext(ctx)
	log.V(1).Info("mapping KubeVirt PrintableStatus to ComputeInstance phase",
		"printableStatus", kv.Status.PrintableStatus,
		"currentPhase", currentPhase)

	switch kv.Status.PrintableStatus {
	case kubevirtv1.VirtualMachineStatusProvisioning,
		kubevirtv1.VirtualMachineStatusWaitingForVolumeBinding,
		kubevirtv1.VirtualMachineStatusStarting,
		kubevirtv1.VirtualMachineStatusUnschedulable:
		return v1alpha1.ComputeInstancePhaseStarting
	case kubevirtv1.VirtualMachineStatusPaused:
		return v1alpha1.ComputeInstancePhasePaused
	case kubevirtv1.VirtualMachineStatusRunning:
		// Defensive fallback for older KubeVirt versions where PrintableStatus stayed
		// "Running" when the VM was paused.
		if kvVMHasConditionWithStatus(kv, kubevirtv1.VirtualMachinePaused, corev1.ConditionTrue) {
			return v1alpha1.ComputeInstancePhasePaused
		}
		return v1alpha1.ComputeInstancePhaseRunning
	case kubevirtv1.VirtualMachineStatusMigrating,
		kubevirtv1.VirtualMachineStatusWaitingForReceiver:
		return v1alpha1.ComputeInstancePhaseRunning
	case kubevirtv1.VirtualMachineStatusStopping:
		return v1alpha1.ComputeInstancePhaseStopping
	case kubevirtv1.VirtualMachineStatusStopped:
		return v1alpha1.ComputeInstancePhaseStopped
	case kubevirtv1.VirtualMachineStatusUnknown:
		// Host is temporarily unreachable. Preserve the last known phase rather than
		// asserting Failed. Clears automatically when the host recovers.
		log.Info("KubeVirt PrintableStatus is Unknown, preserving current phase",
			"currentPhase", currentPhase)
		return currentPhase
	case "":
		// PrintableStatus not yet set by KubeVirt — race condition at VM creation.
		// Our watch fires before KubeVirt's controller processes the new VM CR.
		// Preserve the current phase (always Starting at this point) to avoid a
		// transient Failed.
		log.Info("KubeVirt PrintableStatus not yet set, preserving current phase",
			"currentPhase", currentPhase)
		return currentPhase
	default:
		// Covers: Terminating, CrashLoopBackOff, ErrImagePull,
		// ImagePullBackOff, ErrorPvcNotFound, DataVolumeError.
		// If a new KubeVirt PrintableStatus is introduced and falls here, update this switch.
		log.Info("unhandled KubeVirt PrintableStatus, defaulting to Failed",
			"printableStatus", kv.Status.PrintableStatus)
		return v1alpha1.ComputeInstancePhaseFailed
	}
}

// recordRunningConfig records the desired config version that is actually running, so the
// running instance type can be billed from when it started running rather than from when
// the change was reported downstream. The stamp follows configRunningSince: the first
// record dates from the phase change, a change of the recorded version or type name from
// the observation. The version is recorded once per configuration: while it is unchanged
// the recorded time stays put. The instance type name is part of the recorded identity:
// two types with identical resources hash to the same config version, and a resize
// between them must still move the stamp.
//
// The record is the CR-side half of crConfirmsRunningType: recording establishes the name and
// time that the predicate later vouches with. A pending restart invalidates any earlier
// observation, so it is cleared; KubeVirt reports RestartRequired asynchronously, so an
// absent or unknown condition vouches for nothing yet, and the record waits for it to become
// explicitly false before it can confirm anything.
func recordRunningConfig(instance *v1alpha1.ComputeInstance) {
	restart, present := restartRequired(instance)
	switch {
	case present && restart == metav1.ConditionTrue:
		clearRecordedRunningConfig(instance)
		return
	case !present || restart != metav1.ConditionFalse:
		return
	}
	label := instance.Labels[osacComputeInstanceTypeNameLabel]
	if label == "" {
		return
	}
	// Steady state: the CR already confirms the labeled type running with the current
	// desired config, so the recorded observation stays put.
	if crConfirmsRunningType(instance, label) &&
		instance.Status.RunningConfigVersion == instance.Status.DesiredConfigVersion {
		return
	}
	if instance.Status.Phase != v1alpha1.ComputeInstancePhaseRunning {
		return
	}
	if !instance.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionConfigurationApplied) {
		return
	}
	// The stamp depends on what is being recorded: the first record of the
	// resource dates from the phase change, a change of the recorded version or
	// type name from this observation. See configRunningSince.
	since := configRunningSince(instance)
	instance.Status.RunningConfigVersion = instance.Status.DesiredConfigVersion
	instance.Status.RunningInstanceTypeName = label
	instance.Status.RunningConfigSince = &since
}

// configRunningSince returns when the recorded config started running.
//
// The first record of a resource, when no version was recorded before, stamps the
// RUNNING phase transition: the type is known from the spec at admission and is
// what the VM booted with, so the record must date from the moment the instance
// started running rather than from when the provisioning job completed and the
// ConfigurationApplied condition turned true, up to tens of seconds later. A VM
// stopped in that window would otherwise keep the gap permanently unbilled under
// the instance_type dimension. A missing phase time falls back to the observation
// time.
//
// A change of the recorded version or type name stamps the observation time. The
// condition time cannot be reused: a name-only resize between types with
// identical resources leaves the condition untouched, so its transition time is
// arbitrarily stale and would backdate the new type, moving the usage between the
// two pricing dimensions. The observation time cannot backdate and lags the
// change by at most one reconcile, a bound the condition-time rule also had since
// the condition was itself set at observation.
func configRunningSince(instance *v1alpha1.ComputeInstance) metav1.Time {
	if instance.Status.RunningConfigVersion == "" {
		if !instance.Status.PhaseTransitionTime.IsZero() {
			return *instance.Status.PhaseTransitionTime
		}
		return metav1.Now()
	}
	return metav1.Now()
}

// crConfirmsRunningType reports whether the CR confirms that the requested instance type is
// the one actually running. All three clauses must hold: the instance-type label exists and
// names the requested type, so the reconciler has applied it; the recorded running-config
// observation names the same type, so recordRunningConfig observed it running; and the
// RestartRequired condition exists and is explicitly false, so no restart is pending that the
// observation would predate. A label that names another type describes a resize the
// reconciler has not applied, a recorded name that lags the label describes the previous
// type, and a missing or unknown restart condition vouches for nothing.
func crConfirmsRunningType(instance *v1alpha1.ComputeInstance, requested string) bool {
	if requested == "" {
		return false
	}
	if instance.Labels[osacComputeInstanceTypeNameLabel] != requested {
		return false
	}
	if instance.Status.RunningInstanceTypeName != requested {
		return false
	}
	restart, present := restartRequired(instance)
	return present && restart == metav1.ConditionFalse
}

// restartRequired reads the RestartRequired condition. The second result is false when the
// condition is absent.
func restartRequired(instance *v1alpha1.ComputeInstance) (metav1.ConditionStatus, bool) {
	condition := meta.FindStatusCondition(instance.Status.Conditions,
		string(v1alpha1.ComputeInstanceConditionRestartRequired))
	if condition == nil {
		return "", false
	}
	return condition.Status, true
}

// clearRecordedRunningConfig drops the recorded running-config observation. Used when a
// pending restart invalidates it: the observation predates the restart and cannot vouch for
// the configuration that runs after it.
func clearRecordedRunningConfig(instance *v1alpha1.ComputeInstance) {
	instance.Status.RunningConfigVersion = ""
	instance.Status.RunningInstanceTypeName = ""
	instance.Status.RunningConfigSince = nil
}

// setComputeInstancePhase records the phase and, when it changes, the time of the change, so
// metering can bill the state transition from the moment it happened rather than from when
// feedback noticed it. The time is stamped once per phase change and kept while the phase is
// unchanged, the same recordRunningConfig pattern as RunningConfigSince.
func setComputeInstancePhase(status *v1alpha1.ComputeInstanceStatus, phase v1alpha1.ComputeInstancePhaseType) {
	if status.Phase == phase {
		return
	}
	status.Phase = phase
	now := metav1.Now()
	status.PhaseTransitionTime = &now
}

func conditionReason(instance *v1alpha1.ComputeInstance, condType v1alpha1.ComputeInstanceConditionType) string {
	cond := instance.GetStatusCondition(condType)
	if cond == nil {
		return ""
	}
	return cond.Reason
}

func conditionStatus(instance *v1alpha1.ComputeInstance, condType v1alpha1.ComputeInstanceConditionType) metav1.ConditionStatus {
	cond := instance.GetStatusCondition(condType)
	if cond == nil {
		return metav1.ConditionUnknown
	}
	return cond.Status
}

// requestedStorageTiers returns the deduplicated, lowercased storage tiers
// requested by a ComputeInstance across its bootDisk and additionalDisks,
// preserving first-seen order.
func requestedStorageTiers(instance *v1alpha1.ComputeInstance) []string {
	if instance == nil {
		return nil
	}
	rawTiers := make([]string, 0, 1+len(instance.Spec.AdditionalDisks))
	rawTiers = append(rawTiers, instance.Spec.BootDisk.StorageTier)
	for _, disk := range instance.Spec.AdditionalDisks {
		rawTiers = append(rawTiers, disk.StorageTier)
	}

	seen := make(map[string]bool, len(rawTiers))
	var out []string
	for _, raw := range rawTiers {
		tier := strings.ToLower(strings.TrimSpace(raw))
		if tier == "" || seen[tier] {
			continue
		}
		seen[tier] = true
		out = append(out, tier)
	}
	return out
}

// requestedCSPTiers returns the subset of requestedTiers that are CSP-managed:
// either explicitly present in cspTiers, or (when CSP storage is active in the
// catalog or on the Tenant via StorageReady) not present in osacTiers.
func requestedCSPTiers(
	tenant *v1alpha1.Tenant,
	requestedTiers []string,
	osacTiers, cspTiers []provisioning.TierDefinition,
) []string {
	if len(requestedTiers) == 0 {
		return nil
	}
	cspSet := tierNameSet(cspTiers)
	osacSet := tierNameSet(osacTiers)
	hasCSPContext := len(cspTiers) > 0 || (tenant != nil && tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady) != nil)

	var out []string
	for _, tier := range requestedTiers {
		_, inCSP := cspSet[tier]
		_, inOSAC := osacSet[tier]
		if inCSP || (hasCSPContext && !inOSAC) {
			out = append(out, tier)
		}
	}
	return out
}

// unresolvedRequestedTiers returns the subset of requestedTiers that are absent
// from both osacTiers and cspTiers when skippedTiers is true (indicating at
// least one catalog tier was skipped due to a missing backend or unready secret).
func unresolvedRequestedTiers(
	requestedTiers []string,
	osacTiers, cspTiers []provisioning.TierDefinition,
	skippedTiers bool,
) []string {
	if !skippedTiers || len(requestedTiers) == 0 {
		return nil
	}
	osacSet := tierNameSet(osacTiers)
	cspSet := tierNameSet(cspTiers)
	var out []string
	for _, tier := range requestedTiers {
		if _, inOSAC := osacSet[tier]; inOSAC {
			continue
		}
		if _, inCSP := cspSet[tier]; inCSP {
			continue
		}
		out = append(out, tier)
	}
	return out
}

// willTriggerProvisioning reports whether handleProvisioning may start the
// provision job on this reconcile pass: it mirrors handleProvisioning and
// Engine.Run. It is true with no job yet, after a job that ended when the spec
// changed since it ran (provisionRerunDue), after a Cancelled job, and when a
// retry is due. It is false with the manual management state, while a job
// runs, during a retry backoff, and after a job that ended for this spec, which
// includes a failed job: that failure is final until the spec changes. When
// false, storage context resolution and readiness gating are skipped so
// steady-state VM/VMI updates, job polls, and active backoff waits make zero
// gRPC or StorageClass API calls, and the pass starts no job (HoldLaunch).
//
// A Running job can also need a new launch, when AAP lost it or it was
// cancelled by hand. Only polling AAP shows that, so the engine ends such an
// entry as Cancelled under HoldLaunch and this reports true on the next pass.
func (r *ComputeInstanceReconciler) willTriggerProvisioning(
	instance *v1alpha1.ComputeInstance,
) bool {
	if val, exists := instance.Annotations[osacComputeInstanceManagementStateAnnotation]; exists && val == ManagementStateManual {
		return false
	}
	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
	return provisionRerunDue(instance, entry) ||
		r.Engine.LaunchDue(instance, computeInstanceProvisionTask, v1alpha1.NetworkJobManagerNone)
}

// Retry progress owns Provisioned during backoff, so its storage gate uses
// ConfigurationApplied, as for a day-2 job, to retain the gate transition.
func storageGateCondition(kv *kubevirtv1.VirtualMachine, retrying bool) v1alpha1.ComputeInstanceConditionType {
	if kv == nil && !retrying {
		return v1alpha1.ComputeInstanceConditionProvisioned
	}
	return v1alpha1.ComputeInstanceConditionConfigurationApplied
}

// deferProvisioningForStorage records that a provisioning job is waiting on
// tenant storage, on the condition returned by storageGateCondition, and emits
// a TenantNotReady event only when the gate is first hit.
func (r *ComputeInstanceReconciler) deferProvisioningForStorage(
	ctx context.Context,
	instance *v1alpha1.ComputeInstance,
	tenant *v1alpha1.Tenant,
	gateCondition v1alpha1.ComputeInstanceConditionType,
	priorGateReason, msg string,
) {
	instance.SetStatusCondition(gateCondition, metav1.ConditionFalse, msg, v1alpha1.ReasonTenantNotReady)
	if priorGateReason != v1alpha1.ReasonTenantNotReady {
		r.Recorder.Eventf(instance, nil, corev1.EventTypeNormal, eventReasonTenantNotReady, eventActionReconcile, "%s", msg)
		ctrllog.FromContext(ctx).Info("tenant storage is not ready for requested tiers, deferring provisioning", "tenant", tenant.GetName(), "reason", msg)
	}
}

// storageClassesCoverRequestedTiers reports whether every requested tier
// already maps to a single StorageClass in Tenant.status.storageClasses and
// Tenant StorageReady, when set, is True. Provisioning can then use the mapped
// classes as-is without tier catalog or backend data: mapped CSP tiers are
// ready, and the JIT ensure step for a mapped OSAC-managed tier finds its
// StorageClass and does nothing.
func storageClassesCoverRequestedTiers(tenant *v1alpha1.Tenant, reqTiers []string) bool {
	if len(reqTiers) == 0 {
		return false
	}
	if sr := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady); sr != nil && sr.Status != metav1.ConditionTrue {
		return false
	}
	return len(tiersWithoutStorageClass(reqTiers, countStorageClassNamesByTier(tenant.Status.StorageClasses))) == 0
}

// checkStorageReadiness reports whether a provisioning job can be triggered
// for the requested storage tiers. A requested tier that already maps to a
// single StorageClass in Tenant.status.storageClasses is usable as-is, so a
// storage tier catalog or backend credential lookup failure blocks only the
// requested tiers that still need catalog data: unmapped OSAC-managed tiers
// need JIT provisioning, and unclassified tiers may be CSP-managed. Requested
// CSP-managed tiers also require StorageReady=True and a single StorageClass
// per tier.
func checkStorageReadiness(
	tenant *v1alpha1.Tenant,
	reqTiers, reqCSPTiers, unresolvedTiers []string,
	tierErr error,
) (bool, string) {
	classCounts := countStorageClassNamesByTier(tenant.Status.StorageClasses)

	if tierErr != nil && tenantStorageClassesAuthoritative(tenant) {
		if unmapped := tiersWithoutStorageClass(reqTiers, classCounts); len(unmapped) > 0 {
			return false, fmt.Sprintf("Tenant '%s' storage tier catalog resolution failed and requested tier(s) have no StorageClass in Tenant status: %s",
				tenant.GetName(), strings.Join(unmapped, ", "))
		}
	}

	if unmapped := tiersWithoutStorageClass(unresolvedTiers, classCounts); len(unmapped) > 0 {
		return false, fmt.Sprintf("Tenant '%s' storage tier catalog has unresolved backend references for requested tier(s): %s",
			tenant.GetName(), strings.Join(unmapped, ", "))
	}

	if len(reqCSPTiers) == 0 {
		return true, ""
	}

	srCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
	if srCond == nil {
		return false, fmt.Sprintf("Tenant '%s' CSP storage onboarding is not complete: %s condition is not set",
			tenant.GetName(), v1alpha1.TenantConditionStorageReady)
	}
	if srCond.Status != metav1.ConditionTrue {
		return false, fmt.Sprintf("Tenant '%s' CSP storage onboarding is not complete (%s=%s, reason=%s): %s",
			tenant.GetName(), v1alpha1.TenantConditionStorageReady, srCond.Status, srCond.Reason, srCond.Message)
	}

	var missing []string
	var ambiguous []string
	for _, tier := range reqCSPTiers {
		switch classCounts[tier] {
		case 0:
			missing = append(missing, tier)
		case 1:
			// Unambiguously resolved.
		default:
			ambiguous = append(ambiguous, tier)
		}
	}

	if len(missing) == 0 && len(ambiguous) == 0 {
		return true, ""
	}

	var details []string
	if len(missing) > 0 {
		details = append(details, fmt.Sprintf("missing tier(s): %s", strings.Join(missing, ", ")))
	}
	if len(ambiguous) > 0 {
		details = append(details, fmt.Sprintf("ambiguous tier(s): %s", strings.Join(ambiguous, ", ")))
	}
	return false, fmt.Sprintf("Tenant '%s' storage classes are not ready for requested CSP-managed tier(s): %s",
		tenant.GetName(), strings.Join(details, "; "))
}

// countStorageClassNamesByTier returns, for each lowercased tier in scs, the
// number of distinct non-empty StorageClass names mapped to it. A count of 1 is
// a usable, unambiguous mapping.
func countStorageClassNamesByTier(scs []v1alpha1.ResolvedStorageClass) map[string]int {
	names := make(map[string]map[string]bool)
	for _, sc := range scs {
		name := strings.TrimSpace(sc.Name)
		tier := strings.ToLower(strings.TrimSpace(sc.Tier))
		if name == "" || tier == "" {
			continue
		}
		if names[tier] == nil {
			names[tier] = make(map[string]bool)
		}
		names[tier][name] = true
	}
	counts := make(map[string]int, len(names))
	for tier, tierNames := range names {
		counts[tier] = len(tierNames)
	}
	return counts
}

// tiersWithoutStorageClass returns the subset of tiers that do not map to
// exactly one StorageClass in classCounts.
func tiersWithoutStorageClass(tiers []string, classCounts map[string]int) []string {
	var out []string
	for _, tier := range tiers {
		if classCounts[tier] != 1 {
			out = append(out, tier)
		}
	}
	return out
}

// tenantStorageClassesAuthoritative reports whether the StorageReconciler
// manages this tenant's storage, making Tenant.status.storageClasses the only
// StorageClass source for provisioning. A requested tier missing from status
// can then only be served by JIT provisioning, which needs the tier catalog.
// Tenants without storage status use the target-cluster StorageClass lookup.
func tenantStorageClassesAuthoritative(tenant *v1alpha1.Tenant) bool {
	if len(tenant.Status.StorageClasses) > 0 ||
		tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady) != nil ||
		tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady) != nil {
		return true
	}
	sbCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
	return sbCond != nil && sbCond.Reason == "TierResolutionFailed"
}

// filterStorageClassesToRequestedTiers returns the subset of scs with a
// non-empty Name whose lowercased Tier is in requestedTiers.
func filterStorageClassesToRequestedTiers(
	scs []v1alpha1.ResolvedStorageClass,
	requestedTiers []string,
) []v1alpha1.ResolvedStorageClass {
	if len(scs) == 0 || len(requestedTiers) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(requestedTiers))
	for _, tier := range requestedTiers {
		wanted[strings.ToLower(strings.TrimSpace(tier))] = true
	}
	var filtered []v1alpha1.ResolvedStorageClass
	for _, sc := range scs {
		if strings.TrimSpace(sc.Name) == "" {
			continue
		}
		if wanted[strings.ToLower(strings.TrimSpace(sc.Tier))] {
			filtered = append(filtered, sc)
		}
	}
	return filtered
}

func updateComputeInstanceProvisioningStatus(instance *v1alpha1.ComputeInstance, provision networktask.Outcome) {
	manual := instance.Annotations[osacComputeInstanceManagementStateAnnotation] == ManagementStateManual
	if !manual {
		instance.Status.LastProvisioningFailure = nil
	}
	if failure := provision.LastFailure; failure != nil && instance.Status.ProvisionConfigVersion == instance.Status.DesiredConfigVersion {
		instance.Status.LastProvisioningFailure = &v1alpha1.ComputeInstanceProvisioningFailure{
			Reason: failure.Reason, Message: failure.Message, Attempt: failure.Attempt,
			ObservedAt: failure.ObservedAt.DeepCopy(),
		}
	}
	reason, message := "", ""
	switch {
	case !manual && provision.Retrying():
		reason, message = "RetryScheduled", "A provisioning attempt failed; another attempt is scheduled."
	case !manual && provision.Entry.State == v1alpha1.NetworkJobStateRunning && instance.Status.LastProvisioningFailure != nil:
		reason, message = "RetryRunning", "A provisioning retry is running."
	case provision.Failed() && instance.Status.ProvisionConfigVersion == instance.Status.DesiredConfigVersion:
		reason, message = v1alpha1.ReasonProvisioningFailed, "Provisioning failed; no retry is scheduled."
	}
	if reason != "" {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, message, reason)
	} else if current := instance.GetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned); current != nil &&
		(current.Reason == "RetryScheduled" || current.Reason == "RetryRunning") {
		instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse,
			"VirtualMachine not yet created, waiting for provisioning", v1alpha1.ReasonWaitingForVM)
	}
}
