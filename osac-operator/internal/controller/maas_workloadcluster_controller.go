/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	maasHubHealthCheckInterval        = 5 * time.Minute
	maasReconciliationTimeout         = 30 * time.Second
	maasHubProbeTimeout               = 10 * time.Second
	maasSpokeRequestTimeout           = 10 * time.Second
	managedClusterReadFailed          = "ManagedClusterReadFailed"
	maasSpokeUnreachableReason        = "Unreachable"
	maasHubObserverFinalizer          = "osac.openshift.io/maas-hub-observer"
	aiGridEnabledLabel                = "ai-grid/enabled"
	aiGridRoleLabel                   = "ai-grid/role"
	aiGridRoleInference               = "inference"
	aiGridRoleIngress                 = "ingress"
	aiGridRoleCombined                = "combined"
	workloadClusterStatusTrue         = "True"
	workloadClusterStatusFalse        = "False"
	maasHubRegistrationsPageSize      = 200
	sharedTenant                      = "shared"
	metadataField                     = "metadata"
	maasCredentialsUnavailableMessage = "Could not load the registered MaaS Hub credentials."
	maasHubUnavailableMessage         = "Could not query the registered MaaS Hub."
	maasSpokeUnavailableMessage       = "Could not read the registered ManagedCluster from the MaaS Hub."
	managedClusterIdentityClaim       = "id.k8s.io"
	maasHubWatchUnavailableReason     = "MaaSHubWatchUnavailable"
	maasHubWatchUnavailableMessage    = "OSAC cannot maintain a watch on the MaaS Hub ManagedCluster API."
)

var managedClusterGVR = schema.GroupVersionResource{
	Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters",
}

// MaaSWorkloadClusterReconciler owns MaaS observation on the OSAC Hub. A MaaS
// Hub is checked periodically; its ManagedCluster informer drives all spoke
// updates, including manual registrations and label-based discovery.
type MaaSWorkloadClusterReconciler struct {
	Client                 clnt.Client
	SecretsClient          privatev1.SecretsClient
	WorkloadClustersClient privatev1.WorkloadClustersClient
	namespace              string

	// informer lifecycle is serialized by MaxConcurrentReconciles=1. Event
	// callbacks do not read or mutate this map.
	watchContext context.Context
	stopWatchers context.CancelFunc
	watchers     map[string]maasHubWatcher
}

type maasHubWatcher struct {
	cancel           context.CancelFunc
	secretVersion    int32
	kubeconfigDigest [sha256.Size]byte
	queue            workqueue.TypedRateLimitingInterface[maasQueueKey]
}

func NewMaaSWorkloadClusterReconciler(
	client clnt.Client, conn grpc.ClientConnInterface, namespace string,
) *MaaSWorkloadClusterReconciler {
	return &MaaSWorkloadClusterReconciler{
		Client:                 client,
		SecretsClient:          privatev1.NewSecretsClient(conn),
		WorkloadClustersClient: privatev1.NewWorkloadClustersClient(conn),
		namespace:              namespace,
		watchers:               make(map[string]maasHubWatcher),
	}
}

func (r *MaaSWorkloadClusterReconciler) setupWatcherLifecycle(mgr mcmanager.Manager) error {
	local := mgr.GetLocalManager()
	if local == nil {
		return errors.New("local manager is nil")
	}
	r.watchContext, r.stopWatchers = context.WithCancel(context.Background())
	if err := local.Add(manager.RunnableFunc(func(ctx context.Context) error {
		<-ctx.Done()
		r.stopWatchers()
		return nil
	})); err != nil {
		r.stopWatchers()
		return fmt.Errorf("register MaaS Hub watcher lifecycle: %w", err)
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, maasReconciliationTimeout)
	defer cancel()

	registration := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, request.NamespacedName, registration); err != nil {
		return ctrl.Result{}, clnt.IgnoreNotFound(err)
	}
	return r.reconcileRegistration(ctx, registration)
}

func (r *MaaSWorkloadClusterReconciler) reconcileRegistration(
	ctx context.Context, registration *v1alpha1.WorkloadCluster,
) (ctrl.Result, error) {
	if registration.Namespace != r.namespace {
		return ctrl.Result{}, nil
	}
	isHub := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSHub)
	isSpoke := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSSpoke)
	if registration.DeletionTimestamp != nil {
		if slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
			r.stopWatcher(registration.Name)
			registration.Finalizers = slices.DeleteFunc(registration.Finalizers, func(value string) bool {
				return value == maasHubObserverFinalizer
			})
			if err := r.Client.Update(ctx, registration); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}
	if registration.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		if isHub {
			r.stopWatcher(registration.Name)
		}
		return ctrl.Result{}, nil
	}
	if !isHub && !isSpoke {
		return ctrl.Result{}, nil
	}
	response, err := r.WorkloadClustersClient.Get(ctx,
		privatev1.WorkloadClustersGetRequest_builder{Id: registration.Name}.Build())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("verify Fulfillment WorkloadCluster registration: %w", err)
	}
	if !workloadClusterMatchesRegistration(registration, response.GetObject()) {
		return ctrl.Result{}, nil
	}
	if !isHub {
		r.enqueueRegisteredSpoke(response.GetObject())
		return ctrl.Result{}, nil
	}
	if !slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
		registration.Finalizers = append(registration.Finalizers, maasHubObserverFinalizer)
		if err := r.Client.Update(ctx, registration); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	probeCtx, cancelProbe := context.WithTimeout(ctx, maasHubProbeTimeout)
	secretVersion, kubeconfigDigest, remote, err := r.remoteClient(probeCtx, registration)
	if err != nil {
		cancelProbe()
		r.stopWatcher(registration.Name)
		statusErr := r.reportHubObservation(ctx, registration, false, "CredentialsUnavailable", maasCredentialsUnavailableMessage, time.Now())
		spokesErr := r.markSpokesUnreachable(ctx, registration.Name, "MaaSHubUnreachable", "selected MaaS Hub is unreachable")
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, spokesErr)
	}
	_, err = remote.Resource(managedClusterGVR).List(probeCtx, metav1.ListOptions{Limit: 1})
	cancelProbe()
	if err != nil {
		r.stopWatcher(registration.Name)
		statusErr := r.reportHubObservation(ctx, registration, false, "MaaSHubUnreachable", maasHubUnavailableMessage, time.Now())
		spokesErr := r.markSpokesUnreachable(ctx, registration.Name, "MaaSHubUnreachable", "selected MaaS Hub is unreachable")
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, spokesErr)
	}
	if err := r.ensureInformer(registration, secretVersion, kubeconfigDigest, remote); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, err
	}
	if err := r.reportCatalogApplications(ctx, registration.Name, remote); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, err
	}
	return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, nil
}

func (r *MaaSWorkloadClusterReconciler) enqueueRegisteredSpoke(registration *privatev1.WorkloadCluster) {
	config := registration.GetSpec().GetMaasSpokeConfig()
	if watcher, ok := r.watchers[config.GetMaasHub().GetId()]; ok {
		watcher.queue.Add(maasQueueKey{spoke: effectiveManagedClusterName(registration)})
	}
	// If the hub has no watcher, its recovery snapshot picks up the registration.
}

func (r *MaaSWorkloadClusterReconciler) enqueueSpokeSnapshot(
	ctx context.Context, hubID string, managedClusters []unstructured.Unstructured,
	queue workqueue.TypedRateLimitingInterface[maasQueueKey],
) error {
	registrations, err := r.listRegistrations(ctx, hubID, "")
	if err != nil {
		return fmt.Errorf("list registered MaaS spokes: %w", err)
	}
	for i := range managedClusters {
		if err := ctx.Err(); err != nil {
			return err
		}
		if name := managedClusters[i].GetName(); name != "" {
			queue.Add(maasQueueKey{spoke: name})
		}
	}
	// The queue deduplicates names. The per-spoke Get confirms whether a
	// registered cluster absent from the snapshot is still missing.
	for _, registration := range registrations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if registration.GetSpec().GetMaasSpokeConfig().GetMaasHub().GetId() != hubID {
			continue
		}
		if name := effectiveManagedClusterName(registration); name != "" {
			queue.Add(maasQueueKey{spoke: name})
		}
	}
	return ctx.Err()
}

func effectiveManagedClusterName(registration *privatev1.WorkloadCluster) string {
	name := registration.GetSpec().GetMaasSpokeConfig().GetManagedClusterName()
	if name == "" {
		return registration.GetMetadata().GetName()
	}
	return name
}

func workloadClusterMatchesRegistration(cr *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster) bool {
	metadata := registration.GetMetadata()
	if cr.Name != registration.GetId() || metadata.GetTenant() != sharedTenant {
		return false
	}
	spec := registration.GetSpec()
	if cr.Spec.SourceHub != spec.GetSourceHub().GetId() || cr.Spec.Secret != spec.GetSecret().GetId() ||
		!workloadClusterTypesMatch(cr.Spec.ClusterTypes, spec.GetClusterTypes()) {
		return false
	}
	if (cr.Spec.MaasHubConfig == nil) != (spec.GetMaasHubConfig() == nil) {
		return false
	}
	if config := spec.GetMaasHubConfig(); config != nil && cr.Spec.MaasHubConfig.Namespace != config.GetNamespace() {
		return false
	}
	if (cr.Spec.MaasSpokeConfig == nil) != (spec.GetMaasSpokeConfig() == nil) {
		return false
	}
	if config := spec.GetMaasSpokeConfig(); config != nil {
		role := v1alpha1.AIGridRoleInference
		switch config.GetRole() {
		case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
			role = v1alpha1.AIGridRoleIngress
		case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
			role = v1alpha1.AIGridRoleCombined
		}
		if cr.Spec.MaasSpokeConfig.MaasHub != config.GetMaasHub().GetId() ||
			cr.Spec.MaasSpokeConfig.Role != role ||
			cr.Spec.MaasSpokeConfig.ManagedClusterName != config.GetManagedClusterName() ||
			cr.Spec.MaasSpokeConfig.AutoDiscovered != config.GetAutoDiscovered() ||
			!maps.Equal(cr.Spec.MaasSpokeConfig.ManagedClusterLabels, config.GetManagedClusterLabels()) {
			return false
		}
	}
	return true
}

func workloadClusterTypesMatch(actual []v1alpha1.WorkloadClusterType, desired []privatev1.ClusterType) bool {
	if len(actual) != len(desired) {
		return false
	}
	for index, clusterType := range desired {
		var expected v1alpha1.WorkloadClusterType
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			expected = v1alpha1.WorkloadClusterTypeMaaSHub
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			expected = v1alpha1.WorkloadClusterTypeMaaSSpoke
		case privatev1.ClusterType_CLUSTER_TYPE_VMAAS:
			expected = v1alpha1.WorkloadClusterTypeVMaaS
		case privatev1.ClusterType_CLUSTER_TYPE_CLAAS:
			expected = v1alpha1.WorkloadClusterTypeCLaaS
		default:
			return false
		}
		if actual[index] != expected {
			return false
		}
	}
	return true
}

func hasWorkloadClusterType(object *v1alpha1.WorkloadCluster, wanted v1alpha1.WorkloadClusterType) bool {
	for _, clusterType := range object.Spec.ClusterTypes {
		if clusterType == wanted {
			return true
		}
	}
	return false
}

func (r *MaaSWorkloadClusterReconciler) remoteClient(
	ctx context.Context, hub *v1alpha1.WorkloadCluster,
) (int32, [sha256.Size]byte, dynamic.Interface, error) {
	if hub.Spec.Secret == "" {
		return 0, [sha256.Size]byte{}, nil, errors.New("MaaS Hub has no kubeconfig Secret reference")
	}
	response, err := r.SecretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: hub.Spec.Secret}.Build())
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, fmt.Errorf("read MaaS Hub kubeconfig Secret: %w", err)
	}
	secret := response.GetObject()
	if secret == nil || len(secret.GetData()["kubeconfig"]) == 0 {
		return 0, [sha256.Size]byte{}, nil, errors.New("MaaS Hub kubeconfig Secret has no kubeconfig data")
	}
	kubeconfig := secret.GetData()["kubeconfig"]
	decoded, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, fmt.Errorf("decode MaaS Hub kubeconfig: %w", err)
	}
	if err := rejectMaaSKubeconfigFileReferences(decoded); err != nil {
		return 0, [sha256.Size]byte{}, nil, err
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, fmt.Errorf("parse MaaS Hub kubeconfig: %w", err)
	}
	if err := validateMaaSKubeconfigCredentials(config); err != nil {
		return 0, [sha256.Size]byte{}, nil, err
	}
	remote, err := dynamic.NewForConfig(config)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, fmt.Errorf("create MaaS Hub client: %w", err)
	}
	return secret.GetMetadata().GetVersion(), sha256.Sum256(kubeconfig), remote, nil
}

func rejectMaaSKubeconfigFileReferences(config *clientcmdapi.Config) error {
	for _, cluster := range config.Clusters {
		if cluster.CertificateAuthority != "" {
			return errors.New("MaaS Hub kubeconfig cannot reference a CA file")
		}
	}
	for _, authInfo := range config.AuthInfos {
		switch {
		case authInfo.ClientCertificate != "":
			return errors.New("MaaS Hub kubeconfig cannot reference a client certificate file")
		case authInfo.ClientKey != "":
			return errors.New("MaaS Hub kubeconfig cannot reference a client key file")
		case authInfo.TokenFile != "":
			return errors.New("MaaS Hub kubeconfig cannot reference a bearer token file")
		}
	}
	return nil
}

func validateMaaSKubeconfigCredentials(config *rest.Config) error {
	switch {
	case config.ExecProvider != nil:
		return errors.New("MaaS Hub kubeconfig cannot use an exec credential plugin")
	case config.AuthProvider != nil:
		return errors.New("MaaS Hub kubeconfig cannot use an auth provider")
	case config.BearerTokenFile != "":
		return errors.New("MaaS Hub kubeconfig cannot reference a bearer token file")
	case config.TLSClientConfig.CertFile != "":
		return errors.New("MaaS Hub kubeconfig cannot reference a client certificate file")
	case config.TLSClientConfig.KeyFile != "":
		return errors.New("MaaS Hub kubeconfig cannot reference a client key file")
	case config.TLSClientConfig.CAFile != "":
		return errors.New("MaaS Hub kubeconfig cannot reference a CA file")
	default:
		return nil
	}
}

func (r *MaaSWorkloadClusterReconciler) ensureInformer(
	hub *v1alpha1.WorkloadCluster, secretVersion int32, kubeconfigDigest [sha256.Size]byte, remote dynamic.Interface,
) error {
	if r.watchContext == nil {
		return errors.New("MaaS Hub watcher context is not initialized")
	}
	current, replacing := r.watchers[hub.Name]
	if replacing && current.secretVersion == secretVersion && current.kubeconfigDigest == kubeconfigDigest {
		return nil
	}
	r.stopWatcher(hub.Name)
	watchCtx, cancel := context.WithCancel(r.watchContext)
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
	health := &maasWatchHealth{queue: queue}
	listWatch := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return remote.Resource(managedClusterGVR).List(ctx, options)
		},
		WatchFuncWithContext: health.watch(remote.Resource(managedClusterGVR).Watch),
	}
	informer := cache.NewSharedIndexInformer(
		cache.ToListWatcherWithWatchListSemantics(listWatch, remote),
		&unstructured.Unstructured{}, 0, cache.Indexers{},
	)
	if err := informer.SetWatchErrorHandlerWithContext(func(ctx context.Context, _ *cache.Reflector, err error) {
		ctrl.Log.Error(err, "MaaS Hub ManagedCluster watch failed")
		health.unavailable(ctx, 0)
	}); err != nil {
		cancel()
		queue.ShutDown()
		return fmt.Errorf("configure MaaS ManagedCluster watch health: %w", err)
	}
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(object any) { enqueueManagedCluster(queue, object) },
		UpdateFunc: func(_, object any) { enqueueManagedCluster(queue, object) },
		DeleteFunc: func(object any) { enqueueManagedCluster(queue, object) },
	}); err != nil {
		cancel()
		queue.ShutDown()
		return fmt.Errorf("watch MaaS ManagedClusters: %w", err)
	}
	r.watchers[hub.Name] = maasHubWatcher{
		cancel: cancel, secretVersion: secretVersion, kubeconfigDigest: kubeconfigDigest, queue: queue,
	}
	go func() {
		<-watchCtx.Done()
		queue.ShutDown()
	}()
	if replacing {
		// The worker retries this write independently until the new watch reports health.
		queue.Add(maasQueueKey{health: watchCtx, rotated: true, observedAt: time.Now()})
	}
	go informer.RunWithContext(watchCtx)
	go r.runManagedClusterQueue(hub, remote, queue)
	return nil
}

// The reflector calls Stop when it finishes consuming an established stream,
// including a normal EOF that never reaches its watch-error handler.
type maasManagedClusterStream struct {
	watch.Interface
	events <-chan watch.Event
	onStop func()
}

func (s *maasManagedClusterStream) ResultChan() <-chan watch.Event {
	return s.events
}

// A streaming list delivers its initial objects as watch events. Forward them
// to the reflector before starting recovery at the initial-events-end bookmark.
func watchListEvents(ctx context.Context, events <-chan watch.Event, synced func()) <-chan watch.Event {
	result := make(chan watch.Event)
	go func() {
		defer close(result)
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-events:
				if !ok {
					return
				}
				var initialEventsEnd bool
				if synced != nil && event.Type == watch.Bookmark {
					obj, ok := event.Object.(metav1.Object)
					initialEventsEnd = ok && obj.GetAnnotations()[metav1.InitialEventsAnnotationKey] == "true"
				}
				select {
				case <-ctx.Done():
					return
				case result <- event:
				}
				if initialEventsEnd {
					synced()
					synced = nil
				}
			}
		}
	}()
	return result
}

func (s *maasManagedClusterStream) Stop() {
	s.onStop()
	s.Interface.Stop()
}

// Spoke keys are deduplicated by name. A health event carries a context that
// expires on the next transition or when the hub watcher stops.
type maasQueueKey struct {
	spoke      string
	health     context.Context
	rotated    bool
	recovery   *maasWatchRecovery
	observedAt time.Time
}

// A watch renewal gets one grace interval, including its recovery List.
// Only a completed snapshot starts a new interval on the next close.
type maasWatchRecovery struct {
	deadline time.Time
	complete atomic.Bool
}

type maasWatchHealth struct {
	queue     workqueue.TypedRateLimitingInterface[maasQueueKey]
	current   context.Context
	cancel    context.CancelFunc
	recoverBy time.Time
}

func (h *maasWatchHealth) transition(ctx context.Context) context.Context {
	if h.cancel != nil {
		h.cancel()
	}
	h.current, h.cancel = context.WithCancel(ctx)
	return h.current
}

func (h *maasWatchHealth) unavailable(ctx context.Context, delay time.Duration) {
	h.recoverBy = time.Now().Add(max(delay, 0))
	lifetime := h.transition(ctx)
	h.queue.AddAfter(maasQueueKey{health: lifetime, observedAt: h.recoverBy}, delay)
}

func (h *maasWatchHealth) watch(open cache.WatchFuncWithContext) cache.WatchFuncWithContext {
	return func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
		streamCtx, cancel := context.WithCancel(ctx)
		// Bound the handshake, then let the reflector own the stream lifetime.
		timer := time.AfterFunc(maasHubProbeTimeout, cancel)
		stream, err := open(streamCtx, options)
		if !timer.Stop() {
			if stream != nil {
				stream.Stop()
			}
			err = context.DeadlineExceeded
		}
		if err != nil {
			cancel()
			h.unavailable(ctx, 0)
			return nil, err
		}
		lifetime := h.transition(ctx)
		if h.recoverBy.IsZero() {
			h.recoverBy = time.Now().Add(maasHubProbeTimeout)
		}
		recovery := &maasWatchRecovery{deadline: h.recoverBy}
		enqueueRecovery := func() { h.queue.Add(maasQueueKey{health: lifetime, recovery: recovery}) }
		events := stream.ResultChan()
		if ptr.Deref(options.SendInitialEvents, false) {
			events = watchListEvents(lifetime, events, enqueueRecovery)
		} else {
			enqueueRecovery()
		}
		delay := max(time.Until(recovery.deadline), 0)
		h.queue.AddAfter(maasQueueKey{health: lifetime, observedAt: time.Now().Add(delay)}, delay)
		return &maasManagedClusterStream{Interface: stream, events: events, onStop: func() {
			if h.current == lifetime {
				delay := time.Until(recovery.deadline)
				if recovery.complete.Load() {
					delay = maasHubProbeTimeout
				}
				h.unavailable(ctx, delay)
			}
			cancel()
		}}, nil
	}
}

func enqueueManagedCluster(queue workqueue.TypedRateLimitingInterface[maasQueueKey], object any) {
	if deleted, ok := object.(cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	} else if deleted, ok := object.(*cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	}
	managedCluster, ok := object.(*unstructured.Unstructured)
	if ok && managedCluster.GetName() != "" {
		queue.Add(maasQueueKey{spoke: managedCluster.GetName()})
	}
}

func (r *MaaSWorkloadClusterReconciler) runManagedClusterQueue(
	hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, queue workqueue.TypedRateLimitingInterface[maasQueueKey],
) {
	var ready context.Context
	var outagePublished bool
	for {
		key, shutdown := queue.Get()
		if shutdown {
			return
		}
		lifetime := key.health
		if lifetime == nil {
			lifetime = ready
		}
		if lifetime == nil || lifetime.Err() != nil {
			queue.Forget(key)
			queue.Done(key)
			continue
		}
		ctx, cancel := context.WithTimeout(lifetime, maasReconciliationTimeout)
		var err error
		switch {
		case key.rotated:
			if ready == nil && !outagePublished {
				err = r.reportHubObservation(ctx, hub, false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage, key.observedAt)
			}
		case key.recovery != nil:
			if ready == lifetime {
				break
			}
			snapshotCtx := ctx
			cancelSnapshot := func() {}
			if !outagePublished {
				// Once grace expires, yield to the queued outage before doing more remote I/O.
				snapshotCtx, cancelSnapshot = context.WithDeadline(ctx, key.recovery.deadline)
			}
			var snapshot *unstructured.UnstructuredList
			if err = snapshotCtx.Err(); err == nil {
				snapshot, err = remote.Resource(managedClusterGVR).List(snapshotCtx, metav1.ListOptions{})
			}
			if err == nil {
				err = r.enqueueSpokeSnapshot(snapshotCtx, hub.Name, snapshot.Items, queue)
			}
			if err == nil {
				err = r.reportHubObservation(snapshotCtx, hub, true, "Reachable", "MaaS Hub and ManagedCluster watch are reachable.", time.Now())
			}
			if err == nil {
				err = snapshotCtx.Err()
			}
			cancelSnapshot()
			if err != nil {
				err = fmt.Errorf("reconcile MaaS Hub state after watch recovery: %w", err)
			} else if ctx.Err() == nil {
				key.recovery.complete.Store(true)
				ready = lifetime
				outagePublished = false
			}
		case key.health != nil:
			// A successful snapshot supersedes the queued renewal deadline.
			if ready != lifetime {
				hubErr := r.reportHubObservation(ctx, hub, false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage, key.observedAt)
				outagePublished = outagePublished || hubErr == nil
				err = errors.Join(hubErr,
					r.markSpokesUnreachable(ctx, hub.Name, maasHubWatchUnavailableReason,
						"selected MaaS Hub watch is unavailable"),
				)
			}
		default:
			err = r.reconcileSpoke(ctx, hub, remote, key.spoke)
		}
		if err == nil {
			err = ctx.Err()
		}
		cancel()
		if err != nil && lifetime.Err() == nil {
			ctrl.Log.Error(err, "failed to reconcile MaaS ManagedCluster", "spoke", key.spoke)
			queue.AddRateLimited(key)
		} else {
			queue.Forget(key)
		}
		queue.Done(key)
	}
}

func (r *MaaSWorkloadClusterReconciler) stopWatcher(hubID string) {
	if current, ok := r.watchers[hubID]; ok {
		current.cancel()
		if current.queue != nil {
			current.queue.ShutDown()
		}
		delete(r.watchers, hubID)
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileSpoke(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, name string,
) error {
	getCtx, cancel := context.WithTimeout(ctx, maasSpokeRequestTimeout)
	mc, err := remote.Resource(managedClusterGVR).Get(getCtx, name, metav1.GetOptions{})
	cancel()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		return r.reconcileManagedCluster(ctx, hub.Namespace, hub, remote, mc, true)
	case apierrors.IsForbidden(err):
		return errors.Join(err, r.reportSpokeReadFailure(ctx, hub.Name, name, maasSpokeUnreachableReason,
			"MaaS credentials are not authorized to read the registered ACM ManagedCluster."))
	case apierrors.IsNotFound(err):
		return r.reportSpokeReadFailure(ctx, hub.Name, name, "ManagedClusterNotFound", "ACM ManagedCluster was not found")
	default:
		return errors.Join(err, r.reportSpokeReadFailure(ctx, hub.Name, name, managedClusterReadFailed, maasSpokeUnavailableMessage))
	}
}

func (r *MaaSWorkloadClusterReconciler) reportSpokeReadFailure(ctx context.Context, hubID, name, reason, message string) error {
	registrations, err := r.listRegistrations(ctx, hubID, name)
	if err != nil {
		return fmt.Errorf("list WorkloadClusters for ManagedCluster %q: %w", name, err)
	}
	for _, registration := range registrations {
		if !matchesManagedClusterSpoke(registration, hubID, name) {
			continue
		}
		if err := r.updateSpokeFailure(ctx, registration.GetId(), reason, message, false); err != nil {
			return fmt.Errorf("report ManagedCluster %q registration %q: %w", name, registration.GetId(), err)
		}
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedCluster(
	ctx context.Context, namespace string, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, allowDiscovery bool,
) error {
	managedClusterName := managedCluster.GetName()
	registrations, err := r.listRegistrations(ctx, hub.Name, managedClusterName)
	if err != nil {
		return err
	}
	var matched *privatev1.WorkloadCluster
	for _, registration := range registrations {
		if matchesManagedClusterSpoke(registration, hub.Name, managedClusterName) {
			matched = registration
			break
		}
	}
	if matched == nil {
		if !allowDiscovery || !eligibleForDiscovery(managedCluster.GetLabels()) {
			return nil
		}
		return r.createDiscoveredSpoke(ctx, hub, managedCluster)
	}
	projected := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: matched.GetId(), Namespace: namespace}, projected); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("read projected spoke %q before reconciling labels: %w", matched.GetId(), err)
	}
	if projected.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		return nil
	}
	return r.updateRegistrationObservation(ctx, matched, remote, managedCluster)
}

func matchesManagedClusterSpoke(registration *privatev1.WorkloadCluster, hubID, managedClusterName string) bool {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	if spoke == nil || spoke.GetMaasHub().GetId() != hubID {
		return false
	}
	name := spoke.GetManagedClusterName()
	if name == "" {
		name = registration.GetMetadata().GetName()
	}
	return name == managedClusterName
}

func eligibleForDiscovery(labels map[string]string) bool {
	_, ok := roleFromLabels(labels)
	return ok
}

func (r *MaaSWorkloadClusterReconciler) createDiscoveredSpoke(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, managedCluster *unstructured.Unstructured,
) error {
	// Wait for the same ACM observation to supply both the labels and a
	// trusted identity. A later informer event retries pending clusters.
	accepted, _, _ := managedClusterAcceptance(managedCluster)
	identity, found := managedClusterIdentity(managedCluster)
	if !accepted || !found {
		return nil
	}
	role, _ := roleFromLabels(managedCluster.GetLabels())
	name := autoSpokeName(hub.Name, managedCluster.GetName())
	spoke := privatev1.WorkloadCluster_builder{
		Status: privatev1.WorkloadClusterStatus_builder{ManagedClusterIdentity: identity}.Build(),
		Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: "shared",
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: hub.Spec.SourceHub}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build(),
				Role:    role, ManagedClusterName: ptr.To(managedCluster.GetName()), AutoDiscovered: true,
				ManagedClusterLabels: desiredManagedClusterLabelsFromObserved(managedCluster.GetLabels()),
			}.Build(),
		}.Build(),
	}.Build()
	_, err := r.WorkloadClustersClient.Create(ctx,
		privatev1.WorkloadClustersCreateRequest_builder{Object: spoke}.Build())
	if err != nil {
		return fmt.Errorf("register discovered ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	return nil
}

func autoSpokeName(hubID, managedClusterName string) string {
	name := strings.ToLower(managedClusterName)
	name = strings.NewReplacer(".", "-", "_", "-", "/", "-").Replace(name)
	name = strings.Trim(name, "-")
	if len(name) > 42 {
		name = name[:42]
	}
	sum := sha256.Sum256([]byte(hubID + "/" + managedClusterName))
	return "spoke-" + name + "-" + hex.EncodeToString(sum[:5])
}

func (r *MaaSWorkloadClusterReconciler) listRegistrations(
	ctx context.Context, hubID, managedClusterName string,
) ([]*privatev1.WorkloadCluster, error) {
	var result []*privatev1.WorkloadCluster
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, managedClusterName, offset)
		if err != nil {
			return nil, err
		}
		result = append(result, response.GetItems()...)
		if int32(len(result)) >= response.GetTotal() || len(response.GetItems()) == 0 {
			return result, nil
		}
		offset += int32(len(response.GetItems()))
	}
}

func (r *MaaSWorkloadClusterReconciler) listRegistrationPage(
	ctx context.Context, hubID, managedClusterName string, offset int32,
) (*privatev1.WorkloadClustersListResponse, error) {
	filter := fmt.Sprintf(
		`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`, hubID,
	)
	if managedClusterName != "" {
		filter += fmt.Sprintf(
			` && ((has(this.spec.maas_spoke_config.managed_cluster_name) && this.spec.maas_spoke_config.managed_cluster_name == %q) || (!has(this.spec.maas_spoke_config.managed_cluster_name) && this.metadata.name == %q))`,
			managedClusterName, managedClusterName,
		)
	}
	return r.WorkloadClustersClient.List(ctx, privatev1.WorkloadClustersListRequest_builder{
		Filter: &filter, Offset: ptr.To(offset), Limit: ptr.To(int32(maasHubRegistrationsPageSize)),
	}.Build())
}

func (r *MaaSWorkloadClusterReconciler) updateRegistrationObservation(
	ctx context.Context, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured,
) error {
	accepted, acceptanceReason, acceptanceMessage := managedClusterAcceptance(managedCluster)
	if !accepted {
		return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			setFailureConditions(statusObject, acceptanceReason, acceptanceMessage, false,
				"Capability checks are not implemented.", time.Now())
			setCondition(statusObject, "LabelsReconciled", workloadClusterStatusFalse, acceptanceReason,
				"Desired labels were not applied because the ACM Hub has not accepted this ManagedCluster.")
		})
	}
	identity, identityFound := managedClusterIdentity(managedCluster)
	registeredIdentity := registration.GetStatus().GetManagedClusterIdentity()
	if registeredIdentity == "" {
		projected := &v1alpha1.WorkloadCluster{}
		if err := r.Client.Get(ctx, types.NamespacedName{
			Name: registration.GetId(), Namespace: r.namespace,
		}, projected); err != nil {
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("read projected WorkloadCluster identity: %w", err)
			}
		} else {
			registeredIdentity = projected.Status.ManagedClusterIdentity
		}
	}
	if !identityFound {
		return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, registeredIdentity, "ManagedClusterIdentityUnavailable",
				"ACM ManagedCluster does not report the id.k8s.io cluster identity claim")
		})
	}
	if registeredIdentity != "" && identity != registeredIdentity {
		return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, registeredIdentity, "ManagedClusterIdentityMismatch",
				"ACM ManagedCluster identity changed for this registered name; desired labels were not applied")
		})
	}
	if registeredIdentity == "" && registration.GetSpec().GetMaasSpokeConfig().GetAutoDiscovered() {
		// An older discovered registration may predate identity capture. Its
		// labels cannot be attributed to the cluster currently using the name.
		return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, "", "ManagedClusterIdentityUnavailable",
				"No ManagedCluster identity was recorded at discovery; desired labels were not applied")
		})
	}
	if registeredIdentity == "" {
		if err := r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			statusObject.SetManagedClusterIdentity(identity)
		}); err != nil {
			return err
		}
	}
	// Even after slow reads, leave time to record a failed remote patch.
	patchBudget := maasSpokeRequestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		patchBudget = min(patchBudget, time.Until(deadline)/2)
	}
	patchCtx, cancelPatch := context.WithTimeout(ctx, patchBudget)
	err := patchManagedClusterLabels(patchCtx, remote, managedCluster, registration)
	cancelPatch()
	if err != nil {
		reason, message := managedClusterLabelsFailure(err)
		statusErr := r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
			statusObject.SetManagedClusterIdentity(identity)
			setObservationConditions(statusObject, managedCluster)
			setCondition(statusObject, "LabelsReconciled", workloadClusterStatusFalse, reason, message)
		})
		return errors.Join(statusErr, err)
	}
	return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
		statusObject.SetManagedClusterIdentity(identity)
		setObservationConditions(statusObject, managedCluster)
		setCondition(statusObject, "LabelsReconciled", workloadClusterStatusTrue, "LabelsApplied",
			"Desired labels are applied to the ACM ManagedCluster.")
	})
}

func managedClusterLabelsFailure(err error) (string, string) {
	if apierrors.IsForbidden(err) {
		return "LabelPatchForbidden", "MaaS credentials are not authorized to patch ManagedCluster labels."
	}
	return "LabelReconciliationFailed", "Could not apply desired labels to the ACM ManagedCluster."
}

func managedClusterIdentity(managedCluster *unstructured.Unstructured) (string, bool) {
	claims, found, err := unstructured.NestedSlice(managedCluster.Object, "status", "clusterClaims")
	if err != nil || !found {
		return "", false
	}
	for _, claim := range claims {
		fields, ok := claim.(map[string]any)
		if !ok || fields["name"] != managedClusterIdentityClaim {
			continue
		}
		identity, ok := fields["value"].(string)
		if ok && identity != "" {
			return identity, true
		}
	}
	return "", false
}

func managedClusterAcceptance(managedCluster *unstructured.Unstructured) (bool, string, string) {
	conditions, found, err := unstructured.NestedSlice(managedCluster.Object, "status", "conditions")
	if err != nil || !found {
		return false, "ManagedClusterAcceptanceMissing", "ACM Hub acceptance condition is not present."
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok || condition["type"] != "HubAcceptedManagedCluster" {
			continue
		}
		message, _ := condition["message"].(string)
		if message == "" {
			message = "ACM Hub has not accepted the ManagedCluster."
		}
		if condition["status"] == workloadClusterStatusTrue {
			return true, "HubAccepted", message
		}
		reason, _ := condition["reason"].(string)
		if reason == "" {
			reason = "ManagedClusterNotAccepted"
		}
		return false, reason, message
	}
	return false, "ManagedClusterAcceptanceMissing", "ACM Hub acceptance condition is not present."
}

func setManagedClusterIdentityFailure(
	statusObject *privatev1.WorkloadClusterStatus, identity, reason, message string,
) {
	if identity != "" {
		statusObject.SetManagedClusterIdentity(identity)
	}
	setFailureConditions(statusObject, reason, message, false, "Capability checks are not implemented.", time.Now())
	setCondition(statusObject, "LabelsReconciled", workloadClusterStatusFalse, reason,
		"Desired labels were not applied because the ManagedCluster identity could not be verified.")
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeFailure(
	ctx context.Context, id, reason, message string, hubUnreachable bool,
) error {
	object := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: id, Namespace: r.namespace}, object); err != nil {
		return fmt.Errorf("get projected WorkloadCluster %q for failure status update: %w", id, err)
	}
	if object.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		return nil
	}
	// Outage sweeps can retry completed spokes. A Get that confirms absence
	// is a fresh observation even when the conditions have not transitioned.
	if hubUnreachable && hasSpokeOutageConditions(privateWorkloadClusterStatus(object.Status), reason) {
		return nil
	}
	return r.updateWorkloadClusterStatusObject(ctx, object, func(statusObject *privatev1.WorkloadClusterStatus) {
		readFailed := reason == managedClusterReadFailed || reason == maasSpokeUnreachableReason
		setFailureConditions(statusObject, reason, message, hubUnreachable || readFailed, "Capability checks are not implemented.", time.Now())
		if readFailed {
			setCondition(statusObject, "LabelsReconciled", string(metav1.ConditionUnknown), reason, message)
		} else if reason == "ManagedClusterNotFound" {
			setCondition(statusObject, "LabelsReconciled", workloadClusterStatusFalse, reason,
				"The ACM ManagedCluster was not found, so its desired labels could not be applied.")
		} else if hubUnreachable {
			setCondition(statusObject, "LabelsReconciled", string(metav1.ConditionUnknown), reason,
				"Cannot verify desired labels while the MaaS Hub is unreachable.")
		}
	})
}

func patchManagedClusterLabels(
	ctx context.Context, remote dynamic.Interface, managedCluster *unstructured.Unstructured,
	registration *privatev1.WorkloadCluster,
) error {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	desired := maps.Clone(spoke.GetManagedClusterLabels())
	if desired == nil {
		desired = make(map[string]string)
	}
	desired[aiGridRoleLabel] = roleLabelValue(spoke.GetRole())
	patch := managedClusterLabelsPatch(managedCluster.GetLabels(), desired)
	if len(patch) == 0 {
		return nil
	}
	metadataPatch := map[string]any{"labels": patch}
	if resourceVersion := managedCluster.GetResourceVersion(); resourceVersion != "" {
		metadataPatch["resourceVersion"] = resourceVersion
	}
	body, err := json.Marshal(map[string]any{metadataField: metadataPatch})
	if err != nil {
		return fmt.Errorf("marshal desired ManagedCluster label patch: %w", err)
	}
	_, err = remote.Resource(managedClusterGVR).Patch(ctx, managedCluster.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("apply desired labels to existing ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	return nil
}

func managedClusterLabelsPatch(current, desired map[string]string) map[string]any {
	patch := make(map[string]any)
	for key := range current {
		if isMaaSManagedLabel(key) {
			if _, exists := desired[key]; !exists {
				patch[key] = nil
			}
		}
	}
	for key, value := range desired {
		currentValue, exists := current[key]
		if !exists || currentValue != value {
			patch[key] = value
		}
	}
	return patch
}

func isMaaSManagedLabel(key string) bool {
	return strings.HasPrefix(key, "ai-grid/") || key == "location"
}

func desiredManagedClusterLabelsFromObserved(observed map[string]string) map[string]string {
	desired := make(map[string]string)
	for key, value := range observed {
		if isMaaSManagedLabel(key) && key != aiGridRoleLabel {
			desired[key] = value
		}
	}
	return desired
}

func roleLabelValue(role privatev1.AIGridRole) string {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return aiGridRoleIngress
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return aiGridRoleCombined
	default:
		return aiGridRoleInference
	}
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatus(
	ctx context.Context, id string, update func(*privatev1.WorkloadClusterStatus),
) error {
	object := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: id, Namespace: r.namespace}, object); err != nil {
		return fmt.Errorf("get projected WorkloadCluster %q for status update: %w", id, err)
	}
	return r.updateWorkloadClusterStatusObject(ctx, object, update)
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatusObject(
	ctx context.Context, object *v1alpha1.WorkloadCluster, update func(*privatev1.WorkloadClusterStatus),
) error {
	base := object.DeepCopy()
	before := object.Status
	statusObject := privateWorkloadClusterStatus(object.Status)
	update(statusObject)
	object.Status = kubernetesWorkloadClusterStatus(statusObject)
	if reflect.DeepEqual(before, object.Status) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.Client.Status().Patch(ctx, object, clnt.MergeFrom(base)); err != nil {
		return fmt.Errorf("update projected WorkloadCluster %q status: %w", object.Name, err)
	}
	return nil
}

func privateWorkloadClusterStatus(statusObject v1alpha1.WorkloadClusterStatus) *privatev1.WorkloadClusterStatus {
	result := privatev1.WorkloadClusterStatus_builder{
		ManagedClusterIdentity: statusObject.ManagedClusterIdentity,
	}.Build()
	if spoke := statusObject.MaasSpoke; spoke != nil {
		result.SetMaasSpoke(privatev1.MaasSpokeObservation_builder{
			AiGridEnabled: spoke.AIGridEnabled,
			AiGridRole:    aiGridRoleToProto(spoke.AIGridRole),
			Location:      spoke.Location,
			Site:          spoke.Site,
		}.Build())
	}
	for _, condition := range statusObject.Conditions {
		converted := privatev1.WorkloadClusterCondition_builder{
			Type: condition.Type, Status: string(condition.Status), Reason: condition.Reason, Message: condition.Message,
		}.Build()
		if !condition.LastTransitionTime.IsZero() {
			converted.SetLastTransitionTime(timestamppb.New(condition.LastTransitionTime.Time))
		}
		if !condition.LastObservedTime.IsZero() {
			converted.SetLastObservedTime(timestamppb.New(condition.LastObservedTime.Time))
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func kubernetesWorkloadClusterStatus(statusObject *privatev1.WorkloadClusterStatus) v1alpha1.WorkloadClusterStatus {
	result := v1alpha1.WorkloadClusterStatus{ManagedClusterIdentity: statusObject.GetManagedClusterIdentity()}
	if spoke := statusObject.GetMaasSpoke(); spoke != nil {
		result.MaasSpoke = &v1alpha1.MaasSpokeObservation{
			AIGridEnabled: spoke.GetAiGridEnabled(),
			AIGridRole:    aiGridRoleFromProto(spoke.GetAiGridRole()),
			Location:      spoke.GetLocation(),
			Site:          spoke.GetSite(),
		}
	}
	for _, condition := range statusObject.GetConditions() {
		converted := v1alpha1.WorkloadClusterCondition{
			Type: condition.GetType(), Status: metav1.ConditionStatus(condition.GetStatus()),
			Reason: condition.GetReason(), Message: condition.GetMessage(),
		}
		if condition.GetLastTransitionTime() != nil {
			converted.LastTransitionTime = metav1.NewTime(condition.GetLastTransitionTime().AsTime())
		}
		if condition.GetLastObservedTime() != nil {
			converted.LastObservedTime = metav1.NewTime(condition.GetLastObservedTime().AsTime())
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func hasOutageConditions(statusObject *privatev1.WorkloadClusterStatus, reason string) bool {
	availableFound, unreachableFound := false, false
	for _, condition := range statusObject.GetConditions() {
		switch condition.GetType() {
		case "Available":
			availableFound = true
			if condition.GetStatus() != workloadClusterStatusFalse || condition.GetReason() != reason {
				return false
			}
		case "Unreachable":
			unreachableFound = true
			if condition.GetStatus() != workloadClusterStatusTrue || condition.GetReason() != reason {
				return false
			}
		}
	}
	return availableFound && unreachableFound
}

func hasSpokeOutageConditions(statusObject *privatev1.WorkloadClusterStatus, reason string) bool {
	if !hasOutageConditions(statusObject, reason) {
		return false
	}
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == "LabelsReconciled" {
			return condition.GetStatus() == string(metav1.ConditionUnknown) && condition.GetReason() == reason
		}
	}
	return false
}

func (r *MaaSWorkloadClusterReconciler) reportHubObservation(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, reachable bool, reason, message string, observedAt time.Time,
) error {
	// Projected conditions use metav1.Time, which serializes to whole seconds.
	observedAt = observedAt.UTC().Truncate(time.Second)
	err := r.updateWorkloadClusterStatus(ctx, hub.Name, func(statusObject *privatev1.WorkloadClusterStatus) {
		if reachable {
			setConditionAt(statusObject, "Available", workloadClusterStatusTrue, "Reachable", message, observedAt)
			setConditionAt(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.", observedAt)
			setConditionAt(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.", observedAt)
		} else {
			setFailureConditions(statusObject, reason, message, true, "MaaS capabilities could not be checked.", observedAt)
		}
	})
	if err != nil {
		return fmt.Errorf("report MaaS Hub observation: %w", err)
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) markSpokesUnreachable(ctx context.Context, hubID, reason, message string) error {
	var failures []error
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, "", offset)
		if err != nil {
			failures = append(failures, fmt.Errorf("list spokes for MaaS Hub %q outage: %w", hubID, err))
			return errors.Join(failures...)
		}
		for _, registration := range response.GetItems() {
			spoke := registration.GetSpec().GetMaasSpokeConfig()
			if spoke != nil && spoke.GetMaasHub().GetId() == hubID {
				// The Fulfillment database can lag the projected CR status. The CR
				// is the progress record for this outage sweep; updateSpokeFailure
				// skips a spoke only after its projected conditions are complete.
				if err := r.updateSpokeFailure(ctx, registration.GetId(), reason, message, true); err != nil {
					failures = append(failures, fmt.Errorf("mark spoke %q unreachable: %w", registration.GetId(), err))
				}
			}
		}
		if len(response.GetItems()) == 0 || offset+int32(len(response.GetItems())) >= response.GetTotal() {
			return errors.Join(failures...)
		}
		offset += int32(len(response.GetItems()))
	}
}

func setObservationConditions(statusObject *privatev1.WorkloadClusterStatus, managedCluster *unstructured.Unstructured) {
	available, reason, message := managedClusterAvailability(managedCluster)
	setCondition(statusObject, "Available", available, reason, message)
	setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
	setCondition(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.")
	labels := managedCluster.GetLabels()
	statusObject.SetMaasSpoke(privatev1.MaasSpokeObservation_builder{
		AiGridEnabled: labels[aiGridEnabledLabel] == "true",
		AiGridRole:    aiGridRoleToProto(aiGridRoleFromLabel(labels[aiGridRoleLabel])),
		Location:      labels["location"],
		Site:          labels["ai-grid/site"],
	}.Build())
}

func aiGridRoleFromLabel(label string) v1alpha1.AIGridRole {
	switch label {
	case aiGridRoleInference:
		return v1alpha1.AIGridRoleInference
	case aiGridRoleIngress:
		return v1alpha1.AIGridRoleIngress
	case aiGridRoleCombined:
		return v1alpha1.AIGridRoleCombined
	default:
		return ""
	}
}

func aiGridRoleToProto(role v1alpha1.AIGridRole) privatev1.AIGridRole {
	switch role {
	case v1alpha1.AIGridRoleInference:
		return privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE
	case v1alpha1.AIGridRoleIngress:
		return privatev1.AIGridRole_AI_GRID_ROLE_INGRESS
	case v1alpha1.AIGridRoleCombined:
		return privatev1.AIGridRole_AI_GRID_ROLE_COMBINED
	default:
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED
	}
}

func aiGridRoleFromProto(role privatev1.AIGridRole) v1alpha1.AIGridRole {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE:
		return v1alpha1.AIGridRoleInference
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return v1alpha1.AIGridRoleIngress
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return v1alpha1.AIGridRoleCombined
	default:
		return ""
	}
}

func setFailureConditions(
	statusObject *privatev1.WorkloadClusterStatus, reason, message string, unreachable bool, capabilityMessage string, observedAt time.Time,
) {
	available := workloadClusterStatusFalse
	if reason == managedClusterReadFailed {
		available = string(metav1.ConditionUnknown)
	}
	setConditionAt(statusObject, "Available", available, reason, message, observedAt)
	if unreachable {
		setConditionAt(statusObject, "Unreachable", workloadClusterStatusTrue, reason, message, observedAt)
	} else {
		setConditionAt(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.", observedAt)
	}
	setConditionAt(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", capabilityMessage, observedAt)
}

func setCondition(statusObject *privatev1.WorkloadClusterStatus, conditionType, conditionStatus, reason, message string) {
	setConditionAt(statusObject, conditionType, conditionStatus, reason, message, time.Now())
}

func setConditionAt(statusObject *privatev1.WorkloadClusterStatus, conditionType, conditionStatus, reason, message string, observedAt time.Time) {
	var existing *privatev1.WorkloadClusterCondition
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == conditionType {
			existing = condition
			break
		}
	}
	transition := observedAt
	if existing != nil && existing.GetStatus() == conditionStatus && existing.GetReason() == reason {
		if existing.GetLastTransitionTime() != nil {
			transition = existing.GetLastTransitionTime().AsTime()
		}
	}
	updated := privatev1.WorkloadClusterCondition_builder{
		Type: conditionType, Status: conditionStatus, Reason: reason, Message: message,
		LastTransitionTime: timestamppb.New(transition), LastObservedTime: timestamppb.New(observedAt),
	}.Build()
	conditions := make([]*privatev1.WorkloadClusterCondition, 0, len(statusObject.GetConditions())+1)
	replaced := false
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == conditionType {
			conditions = append(conditions, updated)
			replaced = true
		} else {
			conditions = append(conditions, condition)
		}
	}
	if !replaced {
		conditions = append(conditions, updated)
	}
	statusObject.SetConditions(conditions)
}

func managedClusterAvailability(object *unstructured.Unstructured) (string, string, string) {
	conditions, found, err := unstructured.NestedSlice(object.Object, "status", "conditions")
	if err != nil {
		return string(metav1.ConditionUnknown), "ManagedClusterConditionsMalformed", "ACM ManagedCluster conditions are malformed."
	}
	if !found {
		return string(metav1.ConditionUnknown), "ManagedClusterConditionMissing", "ManagedCluster availability condition is not present."
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok {
			continue
		}
		conditionType, _ := condition["type"].(string)
		if conditionType != "ManagedClusterConditionAvailable" && conditionType != "Available" {
			continue
		}
		conditionStatus, _ := condition["status"].(string)
		reason, _ := condition["reason"].(string)
		message, _ := condition["message"].(string)
		switch conditionStatus {
		case workloadClusterStatusTrue:
			return workloadClusterStatusTrue, "ManagedClusterAvailable", message
		case workloadClusterStatusFalse, string(metav1.ConditionUnknown):
			// Preserve the reason and message reported by ACM.
		default:
			return string(metav1.ConditionUnknown), "ManagedClusterConditionsMalformed", "ACM ManagedCluster availability status is invalid."
		}
		if reason == "" {
			reason = "ManagedClusterUnavailable"
		}
		if message == "" {
			message = "ACM reports the ManagedCluster is unavailable."
		}
		return conditionStatus, reason, message
	}
	return string(metav1.ConditionUnknown), "ManagedClusterConditionMissing", "ManagedCluster availability condition is not present."
}

func roleFromLabels(labels map[string]string) (privatev1.AIGridRole, bool) {
	if labels[aiGridEnabledLabel] != labelValueTrue {
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED, false
	}
	switch labels[aiGridRoleLabel] {
	case aiGridRoleInference:
		return privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, true
	case aiGridRoleIngress:
		return privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, true
	case aiGridRoleCombined:
		return privatev1.AIGridRole_AI_GRID_ROLE_COMBINED, true
	default:
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED, false
	}
}
