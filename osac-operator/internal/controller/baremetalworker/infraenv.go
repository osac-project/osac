// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/assistedservice"
	operatorSSHKey "github.com/osac-project/osac/osac-operator/internal/sshkey"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/secretreference"
)

const (
	infraEnvNameSuffix   = assistedservice.InfraEnvNameSuffix
	pullSecretNameSuffix = "-pull-secret"
	// ignitionSizeWarningThreshold is 75% of the 64 KiB BMI user data limit; above it the controller
	// warns that discovery ignition is approaching that ceiling.
	ignitionSizeWarningThreshold     = 48 * 1024
	infraEnvRequeueInterval          = 30 * time.Second
	eventReasonIgnitionSizeWarning   = "DiscoveryIgnitionSizeWarning"
	reasonInfraEnvReady              = "InfraEnvReady"
	reasonIgnitionPending            = "IgnitionPending"
	reasonIgnitionInvalid            = "IgnitionInvalid"
	reasonIgnitionPendingMessage     = "waiting for discovery ignition URL"
	reasonIgnitionPublishedMessage   = "discovery ignition URL is published; awaiting validated fetch"
	infraEnvUIDAnnotation            = "osac.openshift.io/infraenv-uid"
	eventReasonStaleIgnition         = "StaleIgnition"
	reasonInfraEnvRecreated          = "InfraEnvRecreated"
	reasonStaleIgnitionWorkersMarked = "StaleIgnitionWorkersMarked"
	sshKeyResolutionRetry            = time.Minute

	// clusterOrderUIDAnnotation records the owning ClusterOrder incarnation on
	// infrastructure objects that carry no owner reference (remote mode).
	clusterOrderUIDAnnotation = "osac.openshift.io/clusterorder-uid"
)

var errPullSecretMissing = errors.New("neither spec.pullSecret nor templateParameters.pull_secret is available")
var errSSHKeyDataMissing = errors.New("no public_key data")
var errInfraEnvUIDWriteRejected = errors.New("InfraEnv UID write rejected")

// infraEnvEvidence is the invocation-local result of the single InfraEnv
// observation. object is nil only when absence was authoritative (an uncached
// read confirmed NotFound). err is an unknown result or a missing creation
// prerequisite and is never treated as absence: it can hold the invocation's
// error for the caller to merge after prerequisite-free work has converged.
type infraEnvEvidence struct {
	object *unstructured.Unstructured
	err    error
}

// observeInfraEnvEvidence checks the ClusterOrder's InfraEnv. It creates a
// missing InfraEnv when the pull secret and any configured SSH public key are
// available. If the InfraEnv was replaced, it marks workers in WaitingForAgent
// as Failed because their boot configuration came from the old InfraEnv. It
// records the InfraEnv UID in the ClusterOrder annotation osac.openshift.io/infraenv-uid.
func (r *Reconciler) observeInfraEnvEvidence(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
) (infraEnvEvidence, ctrl.Result, bool, error) {
	infraEnv, err := r.observeInfraEnvObject(ctx, co)
	if err != nil {
		// Unknown existence or ownership is not absence and never authorizes a
		// Create; prerequisite-free existing-worker work still converges.
		return infraEnvEvidence{err: err}, ctrl.Result{}, false, nil
	}
	if infraEnv == nil {
		return r.createMissingInfraEnv(ctx, co, cluster)
	}
	// Current artifact evidence replaces a stale Ready claim and clears the
	// pending condition once the URL appears. A published URL is not itself a
	// claim: only the create stage's validated fetch reports Ready. A
	// condition-only write is not a boundary: the object is refreshed
	// authoritatively and the invocation continues.
	if err := r.deriveInfraEnvCondition(ctx, co, infraEnv); err != nil {
		return infraEnvEvidence{object: infraEnv, err: err}, ctrl.Result{}, false, nil
	}
	uid := string(infraEnv.GetUID())
	if uid == "" {
		return infraEnvEvidence{object: infraEnv}, ctrl.Result{}, false, nil
	}
	changed, _, err := r.detectStaleIgnitionWorkers(ctx, co, uid)
	if err != nil {
		return infraEnvEvidence{object: infraEnv}, ctrl.Result{}, false, err
	}
	if changed {
		return infraEnvEvidence{object: infraEnv}, workerBoundaryRequeue(), true, nil
	}
	if err := r.trackInfraEnvUID(ctx, co, uid); err != nil {
		if errors.Is(err, errInfraEnvUIDWriteRejected) {
			return infraEnvEvidence{object: infraEnv, err: err}, ctrl.Result{}, false, nil
		}
		return infraEnvEvidence{object: infraEnv}, ctrl.Result{}, false, err
	}
	return infraEnvEvidence{object: infraEnv}, ctrl.Result{}, false, nil
}

// observeInfraEnvObject performs the one InfraEnv Get of an invocation. A cached
// omission is confirmed with an uncached read before it is treated as absence, and
// a present object must be controlled by this ClusterOrder before its UID or boot
// artifacts are consumed as evidence.
func (r *Reconciler) observeInfraEnvObject(ctx context.Context, co *v1alpha1.ClusterOrder) (*unstructured.Unstructured, error) {
	key := client.ObjectKey{Name: assistedservice.InfraEnvName(co.Name), Namespace: co.Namespace}
	infrastructureClient, err := r.infrastructureClient(ctx)
	if err != nil {
		return nil, err
	}
	cached := assistedservice.NewInfraEnvObject()
	err = infrastructureClient.Get(ctx, key, cached)
	if err == nil {
		return cached, ValidateInfraEnvOwner(co, cached, r.remoteInfrastructure())
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("getting infraenv %s: %w", key, err)
	}
	// Cache omission is not absence: an existing or recreated object must be
	// confirmed gone before a Create is authorized.
	reader, err := r.infrastructureReader(ctx)
	if err != nil {
		return nil, err
	}
	current := assistedservice.NewInfraEnvObject()
	switch err := reader.Get(ctx, key, current); {
	case err == nil:
		return current, ValidateInfraEnvOwner(co, current, r.remoteInfrastructure())
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("getting infraenv %s: %w", key, err)
	}
	return nil, nil
}

// ValidateInfraEnvOwner rejects a same-name InfraEnv this ClusterOrder does not
// control. A foreign object (including one left by an earlier ClusterOrder
// incarnation) is an error, not permission to recreate or to consume its UID and
// boot artifacts. Local mode checks the controller reference. Remote mode cannot
// carry one (see Reconciler.remoteInfrastructure), so it checks the correlation
// markers setInfrastructureOwnership records instead.
func ValidateInfraEnvOwner(co *v1alpha1.ClusterOrder, infraEnv *unstructured.Unstructured, remote bool) error {
	if infraEnv.GetNamespace() != co.Namespace {
		return fmt.Errorf("infraenv %s/%s is not in ClusterOrder namespace %s",
			infraEnv.GetNamespace(), infraEnv.GetName(), co.Namespace)
	}
	if remote {
		if !remoteInfraObjectOwnedBy(co, infraEnv) {
			return fmt.Errorf("infraenv %s/%s is not owned by ClusterOrder %s",
				infraEnv.GetNamespace(), infraEnv.GetName(), co.Name)
		}
		return nil
	}
	owner := metav1.GetControllerOf(infraEnv)
	if owner == nil || owner.Kind != "ClusterOrder" || owner.Name != co.Name {
		return fmt.Errorf("infraenv %s/%s is not controlled by ClusterOrder %s",
			infraEnv.GetNamespace(), infraEnv.GetName(), co.Name)
	}
	if co.UID != "" && owner.UID != co.UID {
		return fmt.Errorf("infraenv %s/%s is not controlled by ClusterOrder %s incarnation %s",
			infraEnv.GetNamespace(), infraEnv.GetName(), co.Name, co.UID)
	}
	return nil
}

// deriveInfraEnvCondition reconciles InfraEnvReady against the observed
// InfraEnv's discovery ignition URL. When the URL is absent it replaces a stale
// Ready claim with current pending evidence. When the URL appears it clears the
// exact pending condition this function writes, moving it to Unknown so worker
// feedback stops reporting a stale blocker while the validated fetch is still
// outstanding. A present URL is not a Ready claim: only the create stage's
// validated fetch reports Ready, so a stable order never fetches discovery
// ignition for status alone. The condition write is a one-shot worker-owned
// patch, not a boundary: the object is refreshed authoritatively so later
// optimistic patches do not build on a stale snapshot, and repeating the same
// evidence writes nothing.
func (r *Reconciler) deriveInfraEnvCondition(
	ctx context.Context, co *v1alpha1.ClusterOrder, infraEnv *unstructured.Unstructured,
) error {
	key := client.ObjectKeyFromObject(infraEnv)
	ignitionURL, _, err := assistedservice.DiscoveryIgnitionURL(infraEnv)
	if err != nil {
		return fmt.Errorf("reading infraenv %s ignition URL: %w", key, err)
	}
	cond := apimeta.FindStatusCondition(co.Status.Conditions, v1alpha1.ConditionInfraEnvReady)
	if ignitionURL != "" {
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != reasonIgnitionPending ||
			cond.Message != reasonIgnitionPendingMessage {
			return nil
		}
		if err := r.clearStaleInfraEnvPending(ctx, co); err != nil {
			return err
		}
		return r.readAuthoritativeOrder(ctx, co)
	}
	if cond != nil && cond.Status == metav1.ConditionFalse && cond.Reason == reasonIgnitionPending &&
		cond.Message == reasonIgnitionPendingMessage {
		return nil
	}
	if err := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, reasonIgnitionPending,
		reasonIgnitionPendingMessage); err != nil {
		return err
	}
	return r.readAuthoritativeOrder(ctx, co)
}

// clearStaleInfraEnvPending moves the exact pending condition this file writes
// to Unknown once the discovery ignition URL is published. The observation that
// produced the pending evidence may be stale, so the authoritative order is
// re-checked inside the status mutation: a newer validated result wins and the
// write becomes a no-op.
func (r *Reconciler) clearStaleInfraEnvPending(ctx context.Context, co *v1alpha1.ClusterOrder) error {
	return r.patchStatus(ctx, co, func(latest *v1alpha1.ClusterOrder) {
		cond := apimeta.FindStatusCondition(latest.Status.Conditions, v1alpha1.ConditionInfraEnvReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != reasonIgnitionPending ||
			cond.Message != reasonIgnitionPendingMessage {
			return
		}
		latest.SetStatusCondition(v1alpha1.ConditionInfraEnvReady, metav1.ConditionUnknown,
			reasonIgnitionPublishedMessage, reasonIgnitionPending)
	})
}

// createMissingInfraEnv reacts to authoritative absence. A recorded Ready claim is
// cleared first, so a replacement object never inherits a stale success and the
// reset survives a missing pull secret. The pull secret and the owned,
// deterministically named InfraEnv are then created; that Create is the durable
// boundary. A missing prerequisite returns a wait without ending existing-worker work.
func (r *Reconciler) createMissingInfraEnv(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
) (infraEnvEvidence, ctrl.Result, bool, error) {
	key := client.ObjectKey{Name: assistedservice.InfraEnvName(co.Name), Namespace: co.Namespace}
	if apimeta.IsStatusConditionTrue(co.Status.Conditions, v1alpha1.ConditionInfraEnvReady) {
		ctrllog.FromContext(ctx).Info("InfraEnv deleted while InfraEnvReady=True, resetting condition", "infraenv", key)
		if err := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, reasonInfraEnvRecreated,
			"InfraEnv was deleted; recreating"); err != nil {
			return infraEnvEvidence{}, ctrl.Result{}, false, err
		}
		// The reset advanced the object's resource version; refresh before the
		// remaining work so later optimistic patches are not based on a stale
		// snapshot.
		if err := r.readAuthoritativeOrder(ctx, co); err != nil {
			return infraEnvEvidence{}, ctrl.Result{}, false, err
		}
	}
	if err := r.ensurePullSecret(ctx, co); err != nil {
		if errors.Is(err, errPullSecretMissing) {
			if condErr := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, "PullSecretMissing", err.Error()); condErr != nil {
				return infraEnvEvidence{}, ctrl.Result{}, false, condErr
			}
			return infraEnvEvidence{}, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, false, nil
		}
		return infraEnvEvidence{err: fmt.Errorf("ensuring pull secret: %w", err)}, ctrl.Result{}, false, nil
	}
	// Resolve the Cluster's registered SSH-key Secret only now, immediately
	// before the InfraEnv Create. Key material goes into the InfraEnv spec and
	// nowhere else. A resolution failure holds creation with a recoverable
	// condition identifying the Secret by ID only.
	sshAuthorizedKey, keyErr := r.resolveClusterSSHAuthorizedKey(ctx, co, cluster)
	if keyErr != nil {
		if condErr := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, v1alpha1.ReasonSSHKeyResolutionPending,
			keyErr.Error()); condErr != nil {
			return infraEnvEvidence{}, ctrl.Result{}, false, condErr
		}
		if status.Code(keyErr) == codes.NotFound || errors.Is(keyErr, errSSHKeyDataMissing) {
			return infraEnvEvidence{}, ctrl.Result{RequeueAfter: sshKeyResolutionRetry}, false, nil
		}
		return infraEnvEvidence{err: keyErr}, ctrl.Result{}, false, nil
	}
	infraEnv, err := r.buildInfraEnv(co, key.Name, sshAuthorizedKey)
	if err != nil {
		return infraEnvEvidence{err: err}, ctrl.Result{}, false, nil
	}
	infrastructureClient, err := r.infrastructureClient(ctx)
	if err != nil {
		return infraEnvEvidence{err: err}, ctrl.Result{}, false, nil
	}
	if err := infrastructureClient.Create(ctx, infraEnv); err != nil && !apierrors.IsAlreadyExists(err) {
		return infraEnvEvidence{err: fmt.Errorf("creating infraenv %s: %w", key, err)}, ctrl.Result{}, false, nil
	}
	ctrllog.FromContext(ctx).Info("created InfraEnv", "infraenv", key.String())
	if err := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, reasonIgnitionPending,
		reasonIgnitionPendingMessage); err != nil {
		return infraEnvEvidence{}, ctrl.Result{}, true, err
	}
	return infraEnvEvidence{}, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, true, nil
}

// fetchDiscoveryIgnition is the create stage's input reader: it fetches and
// validates the observed InfraEnv's discovery ignition and reports Ready only for
// bytes it actually verified. A missing URL reports pending evidence and waits.
// Invalid JSON also waits for the artifact to be repaired. Fetch and status-write
// failures remain errors.
func (r *Reconciler) fetchDiscoveryIgnition(
	ctx context.Context, co *v1alpha1.ClusterOrder, infraEnv *unstructured.Unstructured,
) ([]byte, ctrl.Result, error) {
	key := client.ObjectKeyFromObject(infraEnv)
	ignitionURL, _, err := assistedservice.DiscoveryIgnitionURL(infraEnv)
	if err != nil {
		return nil, ctrl.Result{}, fmt.Errorf("reading infraenv %s ignition URL: %w", key, err)
	}
	if ignitionURL == "" {
		if condErr := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, reasonIgnitionPending,
			reasonIgnitionPendingMessage); condErr != nil {
			return nil, ctrl.Result{}, condErr
		}
		return nil, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, nil
	}

	ignition, err := r.ignition.FetchIgnition(ctx, ignitionURL)
	if err != nil {
		return nil, ctrl.Result{}, fmt.Errorf("fetching discovery ignition for %s: %w", key, err)
	}
	if !json.Valid(ignition) {
		if err := r.setInfraEnvReady(ctx, co, metav1.ConditionFalse, reasonIgnitionInvalid,
			"discovery ignition is not valid JSON"); err != nil {
			return nil, ctrl.Result{}, err
		}
		return nil, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, nil
	}
	if len(ignition) > ignitionSizeWarningThreshold {
		r.recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonIgnitionSizeWarning, "FetchIgnition",
			"discovery ignition is %d bytes, exceeding the %d byte warning threshold", len(ignition), ignitionSizeWarningThreshold)
	}
	if !apimeta.IsStatusConditionTrue(co.Status.Conditions, v1alpha1.ConditionInfraEnvReady) {
		if err := r.setInfraEnvReady(ctx, co, metav1.ConditionTrue, reasonInfraEnvReady,
			"discovery ignition fetched"); err != nil {
			return nil, ctrl.Result{}, err
		}
	}
	return ignition, ctrl.Result{}, nil
}

// ensurePullSecret ensures the pull secret K8s Secret referenced by the InfraEnv exists.
// It checks co.Spec.PullSecret first, then falls back to extracting the pull_secret key
// from co.Spec.TemplateParameters (a JSON-encoded map).
func (r *Reconciler) ensurePullSecret(ctx context.Context, co *v1alpha1.ClusterOrder) error {
	secretName := co.Name + pullSecretNameSuffix
	key := client.ObjectKey{Name: secretName, Namespace: co.Namespace}

	infrastructureClient, err := r.infrastructureClient(ctx)
	if err != nil {
		return err
	}
	existing := &corev1.Secret{}
	if err := infrastructureClient.Get(ctx, key, existing); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("checking pull secret %s: %w", key, err)
	}

	pullSecret := co.Spec.PullSecret
	if pullSecret == "" && co.Spec.TemplateParameters != "" {
		var params map[string]any
		if err := json.Unmarshal([]byte(co.Spec.TemplateParameters), &params); err == nil {
			if ps, ok := params["pull_secret"].(string); ok {
				pullSecret = ps
			}
		}
	}
	if pullSecret == "" {
		return errPullSecretMissing
	}

	secret := &corev1.Secret{
		Name:      secretName,
		Namespace: co.Namespace,
		Type:      corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			corev1.DockerConfigJsonKey: []byte(pullSecret),
		},
	}
	if err := r.setInfrastructureOwnership(co, secret); err != nil {
		return fmt.Errorf("setting pull secret ownership: %w", err)
	}
	if err := infrastructureClient.Create(ctx, secret); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return fmt.Errorf("creating pull secret %s: %w", key, err)
	}
	ctrllog.FromContext(ctx).Info("created pull secret for InfraEnv", "secret", key.String())
	return nil
}

// resolveClusterSSHAuthorizedKey resolves the Cluster's registered SSH-key
// Secret through the fulfillment private API and returns its public-key
// material for the InfraEnv. The tenant comes from the ClusterOrder
// annotation. A nil Cluster reference or an empty Secret ID returns an empty
// string so the provider default remains available. Resolution failures are
// returned so the caller can hold creation with a recoverable condition; error
// messages identify the Secret by ID only and never carry key material.
func (r *Reconciler) resolveClusterSSHAuthorizedKey(
	ctx context.Context, co *v1alpha1.ClusterOrder, cluster *privatev1.Cluster,
) (string, error) {
	if cluster == nil {
		return "", nil
	}
	reference := cluster.GetSpec().GetSshKey()
	if reference.GetId() == "" {
		return "", nil
	}
	if r.secrets == nil {
		return "", fmt.Errorf("ssh key secret resolution is not configured")
	}
	id := reference.GetId()
	tenant := tenantOf(co)
	if tenant == "" || cluster.GetMetadata().GetTenant() != tenant {
		return "", fmt.Errorf("SSH key Secret %q is outside the ClusterOrder tenant", id)
	}
	if reference.GetShared() || (reference.GetTenant() != "" && reference.GetTenant() != tenant) {
		return "", fmt.Errorf("SSH key Secret %q does not select the ClusterOrder tenant", id)
	}
	project := reference.GetProject()
	protected := project == "system" || strings.HasPrefix(project, "system.")
	var secret *privatev1.Secret
	if reference.GetName() != "" {
		resolved, err := secretreference.Resolve(ctx, r.secrets, tenant, reference)
		if err != nil {
			return "", fmt.Errorf("failed to resolve SSH key Secret %q in its Cluster scope: %w", id, err)
		}
		secret = resolved
	} else {
		if protected {
			return "", fmt.Errorf("SSH key Secret %q has no name for owner-scoped lookup", id)
		}
		listed, err := secretreference.ResolveIDMetadata(ctx, r.secrets, id, tenant)
		if err != nil {
			return "", fmt.Errorf("failed to resolve SSH key Secret %q metadata: %w", id, err)
		}
		metadata := listed.GetMetadata()
		if isProtectedWorkerSSHKeyProject(metadata.GetProject()) {
			return "", fmt.Errorf("SSH key Secret %q is protected and requires a full reference", id)
		}
		if metadata.GetProject() != project {
			return "", fmt.Errorf("SSH key Secret %q is outside the ClusterOrder tenant's selected project", id)
		}
		response, err := r.secrets.Get(ctx, privatev1.SecretsGetRequest_builder{Id: id}.Build())
		if err != nil {
			return "", err
		}
		if response == nil || response.GetObject() == nil {
			return "", fmt.Errorf("SSH key Secret %q was not found", id)
		}
		secret = response.GetObject()
		if secret.GetId() != id || !matchesWorkerSSHKeySecret(secret, tenant, metadata.GetProject(), metadata.GetName()) {
			return "", fmt.Errorf("SSH key Secret %q is outside the ClusterOrder tenant's selected project", id)
		}
	}
	if secret.GetType() != privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
		return "", fmt.Errorf("SSH key Secret %q has the wrong Secret type", id)
	}
	key := strings.TrimSpace(string(secret.GetData()["public_key"]))
	if key == "" {
		return "", fmt.Errorf("SSH key Secret %q: %w", id, errSSHKeyDataMissing)
	}
	if err := operatorSSHKey.ValidateOpenSSHPublicKey(key); err != nil {
		return "", fmt.Errorf("SSH key Secret %q contains invalid public_key data", id)
	}
	return key, nil
}

func isProtectedWorkerSSHKeyProject(project string) bool {
	return project == "system" || strings.HasPrefix(project, "system.")
}

func matchesWorkerSSHKeySecret(secret *privatev1.Secret, tenant, project, name string) bool {
	metadata := secret.GetMetadata()
	return metadata != nil && metadata.GetTenant() == tenant && metadata.GetProject() == project &&
		metadata.GetName() == name
}

// buildInfraEnv constructs the (unstructured) InfraEnv object: late binding (no clusterRef),
// owned by the ClusterOrder, referencing the cluster pull secret and SSH key.
func (r *Reconciler) buildInfraEnv(co *v1alpha1.ClusterOrder, name, sshAuthorizedKey string) (*unstructured.Unstructured, error) {
	infraEnv := assistedservice.NewInfraEnvObject()
	infraEnv.SetName(name)
	infraEnv.SetNamespace(co.Namespace)

	// The pull-secret Secret is ensured by ensurePullSecret before InfraEnv creation.
	// Leave clusterRef unset so Agents register unbound and CAP-Agent can
	// claim them after OSAC matches their MACs.
	spec := map[string]any{
		"pullSecretRef": map[string]any{jsonNameField: co.Name + pullSecretNameSuffix},
	}
	if sshAuthorizedKey != "" {
		spec["sshAuthorizedKey"] = sshAuthorizedKey
	}
	if err := unstructured.SetNestedMap(infraEnv.Object, spec, "spec"); err != nil {
		return nil, fmt.Errorf("building infraenv spec: %w", err)
	}
	if err := r.setInfrastructureOwnership(co, infraEnv); err != nil {
		return nil, fmt.Errorf("setting infraenv ownership: %w", err)
	}
	return infraEnv, nil
}

// remoteInfrastructure reports whether the workers' infrastructure lives on another
// cluster, where no owner reference can bind it. main always wires a target, so only a
// target other than the local cluster is remote.
func (r *Reconciler) remoteInfrastructure() bool {
	return r.targetMgr != nil && r.targetCluster != mcmanager.LocalCluster
}

// setInfrastructureOwnership records that obj belongs to co: a controller reference
// locally; remotely, where the provider's garbage collector would delete an object owned
// by an absent ClusterOrder at once, a correlation label and annotations instead (the
// worker finalizer deletes those objects, see deleteRemoteInfraEnv).
func (r *Reconciler) setInfrastructureOwnership(co *v1alpha1.ClusterOrder, obj client.Object) error {
	if !r.remoteInfrastructure() {
		return controllerutil.SetControllerReference(co, obj, r.scheme)
	}
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[clusterOrderLabel] = co.Name
	obj.SetLabels(labels)
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ownerReferenceAnnotation] = "ClusterOrder/" + co.Name
	if co.UID != "" {
		annotations[clusterOrderUIDAnnotation] = string(co.UID)
	}
	obj.SetAnnotations(annotations)
	return nil
}

// remoteInfraObjectOwnedBy reports whether a provider-cluster object belongs to this
// ClusterOrder: it carries this order's markers (an absent incarnation marker is
// tolerated) or a controller reference to it. Anything else is never consumed or deleted.
func remoteInfraObjectOwnedBy(co *v1alpha1.ClusterOrder, obj client.Object) bool {
	if owner := metav1.GetControllerOf(obj); owner != nil && owner.Kind == "ClusterOrder" &&
		owner.Name == co.Name && (co.UID == "" || owner.UID == co.UID) {
		return true
	}
	if obj.GetLabels()[clusterOrderLabel] != co.Name {
		return false
	}
	if obj.GetAnnotations()[ownerReferenceAnnotation] != "ClusterOrder/"+co.Name {
		return false
	}
	uid := obj.GetAnnotations()[clusterOrderUIDAnnotation]
	return co.UID == "" || uid == "" || uid == string(co.UID)
}

func (r *Reconciler) setInfraEnvReady(
	ctx context.Context, co *v1alpha1.ClusterOrder, status metav1.ConditionStatus, reason, message string,
) error {
	return r.patchStatus(ctx, co, func(latest *v1alpha1.ClusterOrder) {
		latest.SetStatusCondition(v1alpha1.ConditionInfraEnvReady, status, message, reason)
	})
}

// trackInfraEnvUID stores the InfraEnv's UID as an annotation on the ClusterOrder so
// stale ignition can be detected after InfraEnv deletion+recreation.
func (r *Reconciler) trackInfraEnvUID(
	ctx context.Context, co *v1alpha1.ClusterOrder, uid string,
) error {
	if uid == "" || co.Annotations[infraEnvUIDAnnotation] == uid {
		return nil
	}
	base := co.DeepCopy()
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(co), base); err != nil {
		return fmt.Errorf("reading ClusterOrder for InfraEnv UID recording: %w", err)
	}
	if !sameWorkerOrder(co, base) || base.Annotations[infraEnvUIDAnnotation] != co.Annotations[infraEnvUIDAnnotation] {
		return errWorkerObservationChanged
	}
	next := base.DeepCopy()
	if next.Annotations == nil {
		next.Annotations = make(map[string]string)
	}
	next.Annotations[infraEnvUIDAnnotation] = uid
	if err := r.Patch(ctx, next, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			return fmt.Errorf("%w: %w", errInfraEnvUIDWriteRejected, err)
		}
		return fmt.Errorf("recording InfraEnv UID: %w", err)
	}
	return nil
}

// detectStaleIgnitionWorkers checks whether the InfraEnv was recreated since the last
// reconcile. If so, workers in WaitingForAgent phase have stale ignition and are marked
// Failed with AgentRegistrationTimeout so they enter the retry pipeline.
func (r *Reconciler) detectStaleIgnitionWorkers(
	ctx context.Context, co *v1alpha1.ClusterOrder, infraEnvUID string,
) (bool, ctrl.Result, error) {
	workers := classifyStaleIgnition(co, infraEnvUID)
	if workerSlicesEqual(co.Status.Workers, workers) {
		return false, ctrl.Result{}, nil
	}
	changed := make(map[string]v1alpha1.WorkerStatus)
	for i, worker := range co.Status.Workers {
		if workers[i].Phase == workerPhaseFailed && worker.Phase == workerPhaseWaitingForAgent {
			changed[workers[i].Name] = workers[i]
		}
	}
	if err := r.updateWorkerStatus(ctx, co, workers); err != nil {
		return false, ctrl.Result{}, err
	}
	for name := range changed {
		w := workerByName(workers, name)
		if w == nil {
			continue
		}
		observeProvisioningFailure(tenantOf(co), *w)
		r.recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonStaleIgnition, "DetectStaleIgnition",
			"worker %s: marked failed due to stale ignition after InfraEnv recreation", w.Name)
	}
	return true, ctrl.Result{}, nil
}

func classifyStaleIgnition(co *v1alpha1.ClusterOrder, infraEnvUID string) []v1alpha1.WorkerStatus {
	workers := append([]v1alpha1.WorkerStatus(nil), co.Status.Workers...)
	storedUID := co.Annotations[infraEnvUIDAnnotation]
	if storedUID == "" || storedUID == infraEnvUID {
		return workers
	}
	now := metav1.Now()
	for i := range workers {
		if workers[i].Phase != workerPhaseWaitingForAgent {
			continue
		}
		workers[i].Phase = workerPhaseFailed
		workers[i].LastFailureReason = eventReasonAgentRegistrationTimeout
		workers[i].LastFailureMessage = "stale ignition: InfraEnv was recreated"
		workers[i].LastFailureTime = &now
	}
	return workers
}
