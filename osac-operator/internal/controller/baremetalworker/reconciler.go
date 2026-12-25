/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalworker

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mc "sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/proto/secretreference"
)

const (
	// managementStateAnnotation / managementStateUnmanaged mirror the values the other osac
	// controllers honor (controller.ManagementStateUnmanaged = "unmanaged"; the annotation const
	// there is unexported). Kept in sync by the management-state skip test.
	managementStateAnnotation = "osac.openshift.io/management-state"
	managementStateUnmanaged  = "unmanaged"
	bmWorkerFinalizer         = "osac.openshift.io/baremetalworker-finalizer"
)

// Reconciler is the bare-metal worker reconciler (BareMetalWorkerReconciler). It watches
// ClusterOrder resources with bare-metal node sets, ensures a cluster-specific InfraEnv exists,
// creates BMIs, correlates registered Agents by MAC, and converges NodePool replicas.
type Reconciler struct {
	client.Client
	apiReader             client.Reader
	scheme                *runtime.Scheme
	fulfillment           FulfillmentClient
	ignition              IgnitionFetcher
	recorder              events.EventRecorder
	clusterOrderNamespace string
	networkingNamespace   string
	secrets               SecretsClient
	// NetworkingProvisioningEnabled reflects global.networking.provisioningEnabled.
	NetworkingProvisioningEnabled bool
	// AgentRegistrationTimeout is the window a bare-metal worker has to
	// register an Agent before the registration gate fails it. A positive
	// value overrides DefaultAgentRegistrationTimeout (45m); zero or
	// negative uses the default.
	AgentRegistrationTimeout time.Duration
	// WorkerNetworkConfigGate requires a bare-metal Agent's NMStateConfig before approval.
	WorkerNetworkConfigGate bool
	// The cluster hosting the InfraEnv, its pull secret, the Agents and the
	// NodePools (SetTargetCluster); unset, the local cluster.
	targetMgr     mcmanager.Manager
	targetCluster mc.ClusterName
}

// SecretsClient is the private API subset used to resolve a registered SSH key
// when creating an InfraEnv.
type SecretsClient = secretreference.SecretsReader

// NewReconciler builds the bare-metal worker reconciler.
func NewReconciler(
	c client.Client,
	apiReader client.Reader,
	scheme *runtime.Scheme,
	fulfillment FulfillmentClient,
	ignition IgnitionFetcher,
	recorder events.EventRecorder,
	clusterOrderNamespace string,
) *Reconciler {
	r := &Reconciler{
		Client:                        c,
		apiReader:                     apiReader,
		scheme:                        scheme,
		fulfillment:                   fulfillment,
		ignition:                      ignition,
		recorder:                      recorder,
		clusterOrderNamespace:         clusterOrderNamespace,
		networkingNamespace:           clusterOrderNamespace,
		NetworkingProvisioningEnabled: true,
	}
	return r
}

// SetNetworkingNamespace sets the namespace that holds the OSAC NetworkAttachment CRs
// the worker reconciler observes. It defaults to the ClusterOrder namespace for older
// deployments.
func (r *Reconciler) SetNetworkingNamespace(namespace string) {
	if namespace != "" {
		r.networkingNamespace = namespace
	}
}

// SetSecretsClient sets the client used to resolve the Cluster's registered
// SSH-key Secret through the fulfillment private API. The resolved material
// feeds only the InfraEnv's authorized key; child BMIs receive the Secret
// reference, never the bytes. When nil, a referenced key holds InfraEnv
// creation with an SSHKeyResolutionPending condition.
func (r *Reconciler) SetSecretsClient(client SecretsClient) {
	r.secrets = client
}

// SetWorkerNetworkConfigGate controls whether bare-metal Agent approval requires
// an associated NMStateConfig.
func (r *Reconciler) SetWorkerNetworkConfigGate(enabled bool) {
	r.WorkerNetworkConfigGate = enabled
}

// SetTargetCluster wires the cluster that hosts the workers' infrastructure.
func (r *Reconciler) SetTargetCluster(mgr mcmanager.Manager, target mc.ClusterName) {
	r.targetMgr = mgr
	r.targetCluster = target
}

// infrastructureClient returns the client for the workers' infrastructure.
func (r *Reconciler) infrastructureClient(ctx context.Context) (client.Client, error) {
	if r.targetMgr == nil {
		return r.Client, nil
	}
	cluster, err := r.targetMgr.GetCluster(ctx, r.targetCluster)
	if err != nil {
		return nil, err
	}
	return cluster.GetClient(), nil
}

// infrastructureReader returns the uncached reader for the workers' infrastructure.
func (r *Reconciler) infrastructureReader(ctx context.Context) (client.Reader, error) {
	if r.targetMgr == nil {
		if r.apiReader != nil {
			return r.apiReader, nil
		}
		return r.Client, nil
	}
	cluster, err := r.targetMgr.GetCluster(ctx, r.targetCluster)
	if err != nil {
		return nil, err
	}
	return cluster.GetAPIReader(), nil
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;delete
// +kubebuilder:rbac:groups=agent-install.openshift.io,resources=infraenvs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agent-install.openshift.io,resources=agents,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=agent-install.openshift.io,resources=nmstateconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=networkattachments,verbs=get;list;watch
// +kubebuilder:rbac:groups=hypershift.openshift.io,resources=nodepools,verbs=get;list;watch;patch;update

// Reconcile ensures the InfraEnv for a bare-metal ClusterOrder exists, creates BMIs, correlates
// registered Agents by MAC, and converges NodePool replicas.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	co := &v1alpha1.ClusterOrder{}
	if err := r.apiReader.Get(ctx, req.NamespacedName, co); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !co.DeletionTimestamp.IsZero() {
		res, err := r.handleVerifiedClusterDeletion(ctx, co)
		if err != nil {
			return r.handleWorkerError(ctx, co, err)
		}
		return res, nil
	}
	if v, ok := co.Annotations[managementStateAnnotation]; ok && v == managementStateUnmanaged {
		return ctrl.Result{}, nil
	}
	if !co.HasBareMetalNodeSet() {
		return ctrl.Result{}, nil
	}
	if err := validateBareMetalNodeSets(co); err != nil {
		return ctrl.Result{}, err
	}
	cluster, err := r.authoritativeWorkerCluster(ctx, co)
	if err != nil {
		return r.handleWorkerError(ctx, co, err)
	}

	// Refresh the worker gauges from the full ClusterOrder set at the end of every
	// bare-metal reconcile, so desired/ready/failed converge as status changes.
	defer r.syncWorkerGauges(ctx)

	if controllerutil.AddFinalizer(co, bmWorkerFinalizer) {
		if err := r.Update(ctx, co); err != nil {
			return ctrl.Result{}, err
		}
		return workerBoundaryRequeue(), nil
	}

	res, err := r.reconcileWorkers(ctx, co, cluster)
	if err != nil {
		return r.handleWorkerError(ctx, co, err)
	}
	return res, nil
}

func namespacePredicate(namespace string) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetNamespace() == namespace
	})
}

// workerClusterOrderChangedPredicate admits worker inputs and lifecycle changes.
// Worker condition and count writes complete in the current invocation or use
// explicit requeues to continue convergence.
func workerClusterOrderChangedPredicate() predicate.Predicate {
	return predicate.Or(predicate.GenerationChangedPredicate{}, predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			old := e.ObjectOld.(*v1alpha1.ClusterOrder)
			current := e.ObjectNew.(*v1alpha1.ClusterOrder)
			return clusterOrderLifecycleChanged(old, current) ||
				clusterOrderPrerequisitesChanged(old, current) ||
				clusterOrderInputsChanged(old, current) ||
				clusterOrderPublicationChanged(old, current) ||
				clusterOrderWorkersChanged(old, current)
		},
	})
}

// clusterOrderLifecycleChanged reports teardown transitions: entering or leaving
// deletion, finalizer changes, and the late-bound Cluster ID label.
func clusterOrderLifecycleChanged(old, current *v1alpha1.ClusterOrder) bool {
	return !old.DeletionTimestamp.Equal(current.DeletionTimestamp) ||
		!reflect.DeepEqual(old.Finalizers, current.Finalizers) ||
		old.Labels[clusterOrderIDLabel] != current.Labels[clusterOrderIDLabel]
}

// clusterOrderPrerequisitesChanged reports the publication facts the worker gate
// reads: API DNS record publication and its fabric jobs.
func clusterOrderPrerequisitesChanged(old, current *v1alpha1.ClusterOrder) bool {
	return !reflect.DeepEqual(old.Status.APIDNSRecordsPublishedTime, current.Status.APIDNSRecordsPublishedTime) ||
		!reflect.DeepEqual(old.Status.Jobs, current.Status.Jobs)
}

// clusterOrderInputsChanged reports the annotations the worker flow consumes.
func clusterOrderInputsChanged(old, current *v1alpha1.ClusterOrder) bool {
	for _, key := range []string{tenantAnnotationKey, managementStateAnnotation, infraEnvUIDAnnotation} {
		if old.Annotations[key] != current.Annotations[key] {
			return true
		}
	}
	return false
}

// clusterOrderPublicationChanged reports the conditions published outside this
// controller that gate worker progress. Other condition updates stay filtered, so
// the worker flow converges on explicit requeues.
func clusterOrderPublicationChanged(old, current *v1alpha1.ClusterOrder) bool {
	for _, conditionType := range []string{
		string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		string(v1alpha1.ClusterOrderConditionClusterTeardownReady),
	} {
		if !reflect.DeepEqual(
			apimeta.FindStatusCondition(old.Status.Conditions, conditionType),
			apimeta.FindStatusCondition(current.Status.Conditions, conditionType),
		) {
			return true
		}
	}
	return false
}

// enqueueLocalNetworkAttachmentRequests keys NetworkAttachment events under the
// local cluster: NetworkAttachments are hub objects watched like ClusterOrders.
func enqueueLocalNetworkAttachmentRequests(
	mapFunc handler.MapFunc,
) mchandler.TypedEventHandlerFunc[client.Object, mcreconcile.Request] {
	return func(mc.ClusterName, cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
		return mchandler.TypedForCluster[client.Object](
			handler.EnqueueRequestsFromMapFunc(mapFunc), mcmanager.LocalCluster,
		)
	}
}

// clusterOrderWorkersChanged reports the external cluster reference and the worker
// journal this controller owns.
func clusterOrderWorkersChanged(old, current *v1alpha1.ClusterOrder) bool {
	return !reflect.DeepEqual(old.Status.ClusterReference, current.Status.ClusterReference) ||
		!workerSlicesEqual(old.Status.Workers, current.Status.Workers)
}

// SetupWithManager registers the reconciler, watching ClusterOrder in the configured namespace.
// Agent and NodePool watches are gated on CRD presence to avoid hard startup dependencies.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return fmt.Errorf("local manager is nil")
	}

	log := ctrl.Log.WithName("baremetalworker")
	// ClusterOrders are hub objects: they stay on the local cluster. Agents
	// and NodePools are infrastructure: with a provider configured their
	// watches engage the provider cluster.
	bld := mcbuilder.ControllerManagedBy(mgr).
		Named("baremetalworker").
		For(&v1alpha1.ClusterOrder{}, mcbuilder.WithPredicates(
			namespacePredicate(r.clusterOrderNamespace), workerClusterOrderChangedPredicate(),
		), mcbuilder.WithEngageWithLocalCluster(true), mcbuilder.WithEngageWithProviderClusters(false))

	agentCRD, err := r.crdExists(mgr, agentGVK)
	if err != nil {
		return err
	}
	if agentCRD {
		agentObj := &unstructured.Unstructured{}
		agentObj.SetGroupVersionKind(agentGVK)
		bld = bld.Watches(agentObj, mchandler.EnqueueRequestsFromMapFunc(r.agentToClusterOrderMapper()))
		log.Info("watching Agent CRs for MAC correlation")
	} else {
		log.Info("Agent CRD not found, skipping Agent watch")
	}

	networkAttachmentGVK := v1alpha1.GroupVersion.WithKind("NetworkAttachment")
	naCRD, err := r.crdExists(mgr, networkAttachmentGVK)
	if err != nil {
		return err
	}
	if naCRD {
		bld = bld.Watches(&v1alpha1.NetworkAttachment{}, enqueueLocalNetworkAttachmentRequests(
			r.networkAttachmentToClusterOrderMapper()))
		log.Info("watching NetworkAttachment CRs for worker network readiness")
	}

	npGVK := schema.GroupVersionKind{Group: "hypershift.openshift.io", Version: v1beta1APIVersion, Kind: "NodePool"}
	nodePoolCRD, err := r.crdExists(mgr, npGVK)
	if err != nil {
		return err
	}
	if nodePoolCRD {
		npObj := &unstructured.Unstructured{}
		npObj.SetGroupVersionKind(npGVK)
		bld = bld.Watches(npObj, mchandler.EnqueueRequestsFromMapFunc(r.labelToClusterOrderMapper("osac.openshift.io/clusterorder")))
		log.Info("watching NodePool CRs for replica convergence")
	} else {
		log.Info("NodePool CRD not found, skipping NodePool watch")
	}

	return bld.Complete(reconcile.TypedFunc[mcreconcile.Request](r.reconcileLocalRequest))
}

func (r *Reconciler) networkAttachmentToClusterOrderMapper() handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []ctrl.Request {
		attachment, ok := obj.(*v1alpha1.NetworkAttachment)
		if !ok || attachment.GetNamespace() != r.networkingNamespace ||
			attachment.Spec.Target.Kind != v1alpha1.NetworkAttachmentTargetBareMetalInstance {
			return nil
		}
		return r.mapBMIIDToClusterOrder(ctx, attachment.Spec.Target.ID)
	}
}

func (r *Reconciler) mapBMIIDToClusterOrder(ctx context.Context, bmiID string) []ctrl.Request {
	if bmiID == "" || r.fulfillment == nil {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bmi, err := r.fulfillment.GetBareMetalInstance(lookupCtx, bmiID)
	if err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to map BareMetalInstance event to ClusterOrder", "bareMetalInstanceID", bmiID)
		return nil
	}
	if bmi == nil {
		return nil
	}
	name := bmi.GetMetadata().GetLabels()[clusterOrderLabel]
	if name == "" {
		return nil
	}
	return []ctrl.Request{{Name: name, Namespace: r.clusterOrderNamespace}}
}

// reconcileLocalRequest drops the request's source cluster: the reconciler picks its clients.
func (r *Reconciler) reconcileLocalRequest(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	return r.Reconcile(ctx, req.Request)
}

// crdExists checks whether a CRD for the given GVK is registered in the API
// server that hosts the reconciler's infrastructure: the wired target cluster
// when one is set, otherwise the manager's local cluster.
func (r *Reconciler) crdExists(mgr mcmanager.Manager, gvk schema.GroupVersionKind) (bool, error) {
	mapper := mgr.GetLocalManager().GetRESTMapper()
	if r.targetMgr != nil {
		cluster, err := r.targetMgr.GetCluster(context.Background(), r.targetCluster)
		if err != nil {
			return false, fmt.Errorf("resolving the infrastructure cluster for the %s watch: %w", gvk.Kind, err)
		}
		mapper = cluster.GetRESTMapper()
	}
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	return err == nil, nil
}

// agentToClusterOrderMapper maps Agent events to ClusterOrder reconcile requests.
// Unbound agents carry infraenvs.agent-install.openshift.io: <order>-infraenv,
// while bound agents carry clusterOrderLabel.
func (r *Reconciler) agentToClusterOrderMapper() handler.MapFunc {
	return func(_ context.Context, obj client.Object) []ctrl.Request {
		labels := obj.GetLabels()
		if coName := labels[clusterOrderLabel]; coName != "" {
			return []ctrl.Request{{
				Name: coName, Namespace: r.clusterOrderNamespace,
			}}
		}
		if infraEnv := labels[infraEnvAgentLabel]; infraEnv != "" {
			coName := strings.TrimSuffix(infraEnv, infraEnvNameSuffix)
			return []ctrl.Request{{
				Name: coName, Namespace: r.clusterOrderNamespace,
			}}
		}
		return nil
	}
}

// labelToClusterOrderMapper returns a MapFunc that maps events to ClusterOrder reconcile
// requests by reading a label value as the ClusterOrder name.
func (r *Reconciler) labelToClusterOrderMapper(labelKey string) handler.MapFunc {
	return func(_ context.Context, obj client.Object) []ctrl.Request {
		coName := obj.GetLabels()[labelKey]
		if coName == "" {
			return nil
		}
		return []ctrl.Request{{
			Name: coName, Namespace: r.clusterOrderNamespace,
		}}
	}
}
