/*
Copyright (c) 2026 Red Hat, Inc.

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

// Package registrationpause manages an explicitly authorized disposable-controller fixture.
package registrationpause

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
)

const ownerLabel = "test.osac.openshift.io/registration-run"
const flagPrefix = "--test-volume-registration-hold="

// Options requires explicit deployment identities; Save must durably journal every state.
type Options struct {
	Client                                           clnt.Client
	Namespace, Deployment, Container, ServiceAccount string
	RunID, Tenant, Project, VMName                   string
	Lifetime                                         time.Duration
	Now                                              func() time.Time
	Save                                             func(State) error
}

// State is a private ownership journal. It contains no authentication material.
type State struct {
	Namespace      string               `json:"namespace"`
	Deployment     string               `json:"deployment"`
	Container      string               `json:"container"`
	ServiceAccount string               `json:"serviceAccount"`
	DeploymentUID  types.UID            `json:"deploymentUID"`
	RunID          string               `json:"runID"`
	LeaseName      string               `json:"leaseName"`
	LeaseUID       types.UID            `json:"leaseUID"`
	LeaseJSON      string               `json:"leaseJSON"`
	Flag           string               `json:"flag"`
	FlagInstalled  bool                 `json:"flagInstalled"`
	VMID           string               `json:"vmID"`
	ObjectUIDs     map[string]types.UID `json:"objectUIDs"`
}

// leaseDocument shares the controller's lease schema so both sides always
// agree on the JSON encoding and its content-addressed name.
type leaseDocument = computeinstance.TestRegistrationLease

type Fixture struct {
	client clnt.Client
	save   func(State) error
	now    func() time.Time
	state  State
}

// Snapshot returns the identities needed for abort recovery and subsequent release.
func (f *Fixture) Snapshot() State {
	state := f.state
	state.ObjectUIDs = maps.Clone(state.ObjectUIDs)
	return state
}

func (f *Fixture) checkpoint() error { return f.save(f.Snapshot()) }

// Install never changes the controller image. The caller must check VM-name absence
// through the tenant public API before calling Install and wait for Ready before Create.
// A non-nil fixture returned with an error supports release/cleanup of partial setup.
func Install(ctx context.Context, options Options) (*Fixture, error) {
	if options.Client == nil || options.Save == nil || options.Now == nil || options.Namespace == "" ||
		options.Deployment == "" || options.Container == "" || options.ServiceAccount == "" ||
		options.RunID == "" || options.Tenant == "" || options.VMName == "" {
		return nil, errors.New("explicit fixture identities, client, clock and journal are required")
	}
	if len(validation.IsValidLabelValue(options.RunID)) != 0 {
		return nil, errors.New("fixture run ID must be a valid Kubernetes label value")
	}
	if options.Lifetime == 0 {
		options.Lifetime = computeinstance.DefaultTestRegistrationHoldLifetime
	}
	if options.Lifetime <= 0 || options.Lifetime > computeinstance.MaxTestRegistrationHoldLifetime {
		return nil, errors.New("fixture lifetime must be positive and at most ten minutes")
	}
	armed := options.Now().UTC().Truncate(time.Second)
	data, err := json.Marshal(leaseDocument{Version: 1, RunID: options.RunID, Tenant: options.Tenant,
		Project: options.Project, VMName: options.VMName, ArmedAt: armed, ExpiresAt: armed.Add(options.Lifetime)})
	if err != nil {
		return nil, errors.New("cannot encode fixture reservation")
	}
	name, err := computeinstance.TestRegistrationHoldName(string(data))
	if err != nil {
		return nil, err
	}
	f := &Fixture{client: options.Client, save: options.Save, now: options.Now, state: State{
		Namespace: options.Namespace, Deployment: options.Deployment, Container: options.Container,
		ServiceAccount: options.ServiceAccount, RunID: options.RunID, LeaseName: name, LeaseJSON: string(data),
		ObjectUIDs: map[string]types.UID{},
	}}
	if err = f.preflight(ctx); err != nil {
		return nil, err
	}
	deployment, index, err := f.deployment(ctx)
	if err != nil {
		return nil, err
	}
	for _, arg := range deployment.Spec.Template.Spec.Containers[index].Args {
		if strings.HasPrefix(arg, "--test-volume-registration-hold") {
			return nil, errors.New("controller already has a registration fixture")
		}
	}
	f.state.DeploymentUID = deployment.UID
	if err = f.checkpoint(); err != nil {
		return nil, err
	}
	for _, object := range f.objects() {
		kind := object.GetObjectKind().GroupVersionKind().Kind
		if err := f.client.Create(ctx, object); err != nil {
			// The journal already records the intent; name the kind and the
			// cause so the operator can distinguish a conflict from an RBAC
			// or quota rejection before deciding how to recover.
			return f, fmt.Errorf("cannot create %s fixture object; release and inspect journal before retrying: %w", kind, err)
		}
		f.state.ObjectUIDs[kind] = object.GetUID()
		if kind == "ConfigMap" {
			f.state.LeaseUID = object.GetUID()
		}
		if err = f.checkpoint(); err != nil {
			return f, f.rollbackCreated(ctx, object)
		}
	}
	f.state.Flag = flagPrefix + f.state.Namespace + "/" + name + "@" + string(f.state.LeaseUID)
	if err = f.checkpoint(); err != nil {
		return f, err
	}
	if err = f.patchFlag(ctx, true); err != nil {
		return f, err
	}
	f.state.FlagInstalled = true
	if err = f.checkpoint(); err != nil {
		return f, err
	}
	return f, nil
}

// rollbackCreated removes a just-created object whose ownership checkpoint
// failed; each outcome preserves the journal as the recovery path.
func (f *Fixture) rollbackCreated(ctx context.Context, object clnt.Object) error {
	// OSAC-9440: a failed checkpoint may have left the previous journal in place.
	// Do not delete an object that was replaced or changed after creation.
	uid, rv := object.GetUID(), object.GetResourceVersion()
	if uid != "" && rv != "" {
		deleteErr := f.client.Delete(ctx, object, clnt.Preconditions{UID: &uid, ResourceVersion: &rv})
		if deleteErr == nil || apierrors.IsNotFound(deleteErr) {
			getErr := f.client.Get(ctx, clnt.ObjectKeyFromObject(object), object)
			if apierrors.IsNotFound(getErr) {
				return errors.New("cannot persist fixture checkpoint; created object removal confirmed; use the same journal to clean up earlier objects")
			}
		}
	}
	// A retry can preserve the original UID for normal, ownership-verified cleanup.
	if uid != "" && f.checkpoint() == nil {
		return errors.New("cannot persist fixture checkpoint; object removal unconfirmed; use the same journal for cleanup")
	}
	return errors.New("cannot persist fixture checkpoint; object removal and ownership checkpoint unconfirmed; preserve the journal and request ownership-verified operator inspection")
}

// Restore reuses only the exact deployment and resource identities in a saved journal.
func Restore(options Options, state State) (*Fixture, error) {
	if options.Client == nil || options.Save == nil || options.Now == nil || state.DeploymentUID == "" || state.RunID == "" ||
		state.Namespace != options.Namespace || state.Deployment != options.Deployment || state.Container != options.Container || state.ServiceAccount != options.ServiceAccount {
		return nil, errors.New("fixture journal does not match explicit deployment target")
	}
	name, err := computeinstance.TestRegistrationHoldName(state.LeaseJSON)
	if err != nil || name != state.LeaseName {
		return nil, errors.New("invalid fixture journal reservation")
	}
	if state.LeaseUID != "" && state.Flag != "" && state.Flag != flagPrefix+state.Namespace+"/"+state.LeaseName+"@"+string(state.LeaseUID) {
		return nil, errors.New("fixture journal flag does not match lease identity")
	}
	state.ObjectUIDs = maps.Clone(state.ObjectUIDs)
	return &Fixture{client: options.Client, save: options.Save, now: options.Now, state: state}, nil
}

func (f *Fixture) preflight(ctx context.Context) error {
	checks := []struct {
		group, resource, name string
		verbs                 []string
	}{
		{"apps", "deployments", f.state.Deployment, []string{"get", "patch"}},
		{"", "pods", "", []string{"list"}},
		{"", "serviceaccounts", f.state.ServiceAccount, []string{"get"}},
		{"", "configmaps", f.state.LeaseName, []string{"get", "create", "update", "delete"}},
		{"rbac.authorization.k8s.io", "roles", f.state.LeaseName, []string{"get", "create", "delete"}},
		{"rbac.authorization.k8s.io", "rolebindings", f.state.LeaseName, []string{"get", "create", "delete"}},
	}
	for _, check := range checks {
		for _, verb := range check.verbs {
			review := &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
				Namespace: f.state.Namespace, Group: check.group, Resource: check.resource, Name: check.name, Verb: verb,
			}}}
			if f.client.Create(ctx, review) != nil || !review.Status.Allowed {
				return errors.New("fixture setup permission check denied or unavailable")
			}
		}
	}
	return nil
}

func (f *Fixture) objects() []clnt.Object {
	metadata := metav1.ObjectMeta{Namespace: f.state.Namespace, Name: f.state.LeaseName, Labels: map[string]string{ownerLabel: f.state.RunID}}
	return []clnt.Object{
		&corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metadata,
			Data: map[string]string{"lease.json": f.state.LeaseJSON}},
		&rbacv1.Role{TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "Role"}, ObjectMeta: metadata,
			Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{f.state.LeaseName}, Verbs: []string{"get", "update"}}}},
		&rbacv1.RoleBinding{TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "RoleBinding"}, ObjectMeta: metadata,
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: f.state.LeaseName},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: f.state.ServiceAccount, Namespace: f.state.Namespace}}},
	}
}

func (f *Fixture) deployment(ctx context.Context) (*appsv1.Deployment, int, error) {
	object := &appsv1.Deployment{}
	if f.client.Get(ctx, clnt.ObjectKey{Namespace: f.state.Namespace, Name: f.state.Deployment}, object) != nil {
		return nil, 0, errors.New("cannot read fixture controller Deployment")
	}
	accountName := object.Spec.Template.Spec.ServiceAccountName
	if accountName == "" {
		accountName = "default"
	}
	if object.UID == "" || (f.state.DeploymentUID != "" && object.UID != f.state.DeploymentUID) ||
		accountName != f.state.ServiceAccount || object.Spec.Replicas == nil || *object.Spec.Replicas < 1 {
		return nil, 0, errors.New("fixture controller Deployment identity mismatch")
	}
	account := &corev1.ServiceAccount{}
	if f.client.Get(ctx, clnt.ObjectKey{Namespace: f.state.Namespace, Name: f.state.ServiceAccount}, account) != nil {
		return nil, 0, errors.New("cannot verify controller ServiceAccount")
	}
	for i, container := range object.Spec.Template.Spec.Containers {
		if container.Name == f.state.Container {
			return object, i, nil
		}
	}
	return nil, 0, errors.New("fixture controller container not found")
}

func (f *Fixture) patchFlag(ctx context.Context, install bool) error {
	deployment, index, err := f.deployment(ctx)
	if err != nil {
		return err
	}
	args := slices.Clone(deployment.Spec.Template.Spec.Containers[index].Args)
	if install {
		for _, arg := range args {
			if strings.HasPrefix(arg, "--test-volume-registration-hold") {
				return errors.New("conflicting controller fixture argument")
			}
		}
		args = append(args, f.state.Flag)
	} else {
		count := 0
		foreign := false
		for _, arg := range args {
			if arg == f.state.Flag {
				count++
			} else if strings.HasPrefix(arg, "--test-volume-registration-hold") {
				foreign = true
			}
		}
		// Another live run's flag only blocks cleanup when ours was installed:
		// a replaced flag is preserved for inspection, but a run that never
		// installed its flag owns nothing on the Deployment and must still
		// remove its own objects.
		if count == 0 {
			if foreign && f.state.FlagInstalled {
				return errors.New("controller fixture argument changed; refusing cleanup")
			}
			return nil
		}
		if foreign {
			return errors.New("controller fixture argument changed; refusing cleanup")
		}
		if count != 1 {
			return errors.New("ambiguous controller fixture arguments")
		}
		args = slices.DeleteFunc(args, func(arg string) bool { return arg == f.state.Flag })
	}
	path := "/spec/template/spec/containers/" + strconv.Itoa(index) + "/args"
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": f.state.DeploymentUID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": deployment.ResourceVersion},
		{"op": "add", "path": path, "value": args},
	})
	if err != nil {
		return errors.New("cannot encode controller fixture patch")
	}
	if f.client.Patch(ctx, deployment, clnt.RawPatch(types.JSONPatchType, patch)) != nil {
		return errors.New("controller fixture patch failed; re-read before retrying")
	}
	return nil
}

func (f *Fixture) ownedLease(ctx context.Context) (*corev1.ConfigMap, *leaseDocument, error) {
	object := &corev1.ConfigMap{}
	err := f.client.Get(ctx, clnt.ObjectKey{Namespace: f.state.Namespace, Name: f.state.LeaseName}, object)
	if apierrors.IsNotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, errors.New("cannot read fixture lease")
	}
	if f.state.LeaseUID == "" || object.UID != f.state.LeaseUID || object.Labels[ownerLabel] != f.state.RunID {
		return nil, nil, errors.New("fixture lease ownership mismatch")
	}
	name, err := computeinstance.TestRegistrationHoldName(object.Data["lease.json"])
	if err != nil || name != f.state.LeaseName {
		return nil, nil, errors.New("fixture reservation changed")
	}
	var lease leaseDocument
	if json.Unmarshal([]byte(object.Data["lease.json"]), &lease) != nil || lease.RunID != f.state.RunID || (f.state.VMID != "" && lease.VMID != f.state.VMID) {
		return nil, nil, errors.New("fixture VM binding changed")
	}
	return object, &lease, nil
}

// Bind records only the VM identity already durably bound by the deployed controller.
func (f *Fixture) Bind(ctx context.Context, vmID string) error {
	_, lease, err := f.ownedLease(ctx)
	if err != nil {
		return err
	}
	if lease == nil || vmID == "" || lease.VMID != vmID {
		return errors.New("controller has not bound the expected fixture VM")
	}
	f.state.VMID = vmID
	return f.checkpoint()
}

// Release is idempotent, including when no owned lease remains after cleanup.
func (f *Fixture) Release(ctx context.Context) error {
	if _, _, err := f.deployment(ctx); err != nil {
		return err
	}
	// releaseAttempts bounds optimistic lease-update retries; conflicts past
	// the last attempt surface as an error instead of looping.
	const releaseAttempts = 3
	for range releaseAttempts {
		object, lease, err := f.ownedLease(ctx)
		if err != nil || lease == nil || lease.Released {
			return err
		}
		lease.Released = true
		data, err := json.Marshal(lease)
		if err != nil {
			return errors.New("cannot encode fixture release")
		}
		object.Data["lease.json"] = string(data)
		err = f.client.Update(ctx, object)
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("fixture release failed: %w", err)
		}
		return nil
	}
	return errors.New("fixture release conflicted; retry using the same journal")
}

// Cleanup releases first and removes only the recorded argument and UID-owned objects.
// Call only after deleting and verifying absence of the run-owned VM and Volumes.
func (f *Fixture) Cleanup(ctx context.Context) error {
	if err := f.Release(ctx); err != nil {
		return err
	}
	if err := f.patchFlag(ctx, false); err != nil {
		return err
	}
	ready, err := f.Ready(ctx, false)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("controller rollout is incomplete; retry cleanup before removing fixture objects")
	}
	objects := f.objects()
	slices.Reverse(objects)
	for _, object := range objects {
		kind := object.GetObjectKind().GroupVersionKind().Kind
		err := f.client.Get(ctx, clnt.ObjectKeyFromObject(object), object)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return errors.New("cannot inspect fixture object for cleanup")
		}
		uid, found := f.state.ObjectUIDs[kind]
		if !found || uid == "" || object.GetUID() != uid || object.GetLabels()[ownerLabel] != f.state.RunID {
			return errors.New("fixture object ownership mismatch; preserving object")
		}
		if !f.unchanged(object) {
			return errors.New("fixture object content changed; preserving object")
		}
		rv := object.GetResourceVersion()
		if err := f.client.Delete(ctx, object, clnt.Preconditions{UID: &uid, ResourceVersion: &rv}); err != nil {
			return fmt.Errorf("fixture object deletion failed: %w", err)
		}
		if err = f.client.Get(ctx, clnt.ObjectKeyFromObject(object), object); !apierrors.IsNotFound(err) {
			return errors.New("fixture object deletion not confirmed")
		}
	}
	return nil
}

func (f *Fixture) unchanged(object clnt.Object) bool {
	if !maps.Equal(object.GetLabels(), map[string]string{ownerLabel: f.state.RunID}) ||
		len(object.GetAnnotations()) != 0 || len(object.GetOwnerReferences()) != 0 || len(object.GetFinalizers()) != 0 {
		return false
	}
	switch current := object.(type) {
	case *corev1.ConfigMap:
		return f.unchangedLease(current)
	case *rbacv1.Role:
		role, _ := f.expectedObject("Role").(*rbacv1.Role)
		return role != nil && equality.Semantic.DeepEqual(current.Rules, role.Rules)
	case *rbacv1.RoleBinding:
		binding, _ := f.expectedObject("RoleBinding").(*rbacv1.RoleBinding)
		return binding != nil && equality.Semantic.DeepEqual(current.RoleRef, binding.RoleRef) &&
			equality.Semantic.DeepEqual(current.Subjects, binding.Subjects)
	}
	return false
}

// unchangedLease verifies the lease ConfigMap against the journaled lease
// identity: released, single-key and still naming this reservation.
func (f *Fixture) unchangedLease(current *corev1.ConfigMap) bool {
	name, err := computeinstance.TestRegistrationHoldName(current.Data["lease.json"])
	var lease leaseDocument
	return err == nil && name == f.state.LeaseName && len(current.Data) == 1 &&
		len(current.BinaryData) == 0 && (current.Immutable == nil || !*current.Immutable) &&
		json.Unmarshal([]byte(current.Data["lease.json"]), &lease) == nil && lease.Released &&
		(f.state.VMID == "" || lease.VMID == f.state.VMID)
}

// expectedObject returns the fixture definition of the named kind.
func (f *Fixture) expectedObject(kind string) clnt.Object {
	for _, expected := range f.objects() {
		if expected.GetObjectKind().GroupVersionKind().Kind == kind {
			return expected
		}
	}
	return nil
}

// Ready also waits for old controller Pods to disappear, not just Deployment availability.
func (f *Fixture) Ready(ctx context.Context, installed bool) (bool, error) {
	var expiresAt time.Time
	if installed {
		_, lease, err := f.ownedLease(ctx)
		if err != nil {
			return false, err
		}
		if lease == nil || lease.Released || f.now().Before(lease.ArmedAt) || !f.now().Before(lease.ExpiresAt) {
			return false, errors.New("fixture reservation is not active; do not admit the VM")
		}
		expiresAt = lease.ExpiresAt
	}
	deployment, index, err := f.deployment(ctx)
	if err != nil {
		return false, err
	}
	if slices.Contains(deployment.Spec.Template.Spec.Containers[index].Args, f.state.Flag) != installed {
		return false, nil
	}
	count := *deployment.Spec.Replicas
	status := deployment.Status
	if status.ObservedGeneration < deployment.Generation || status.UpdatedReplicas != count || status.ReadyReplicas != count || status.Replicas != count {
		return false, nil
	}
	selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
	if err != nil || selector.Empty() {
		return false, errors.New("controller Deployment requires a nonempty Pod selector")
	}
	pods := &corev1.PodList{}
	if f.client.List(ctx, pods, clnt.InNamespace(f.state.Namespace), clnt.MatchingLabelsSelector{Selector: selector}) != nil {
		return false, errors.New("cannot verify controller Pods")
	}
	live := int32(0)
	for _, pod := range pods.Items {
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if !pod.DeletionTimestamp.IsZero() {
			return false, nil
		}
		matched := false
		for _, container := range pod.Spec.Containers {
			if container.Name == f.state.Container {
				matched = slices.Contains(container.Args, f.state.Flag) == installed
			}
		}
		if !matched {
			return false, nil
		}
		live++
	}
	if live != count {
		return false, nil
	}
	// The rollout reads above can outlast the reservation; never admit past its deadline.
	if installed && !f.now().Before(expiresAt) {
		return false, errors.New("fixture reservation is not active; do not admit the VM")
	}
	return true, nil
}
