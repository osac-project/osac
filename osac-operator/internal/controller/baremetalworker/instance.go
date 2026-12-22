// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const sharedTenant = "shared"

// workerInstance exposes the Fulfillment identity, interface MACs and deletion
// state used by the shared bare-metal and VM worker lifecycle.
type workerInstance interface {
	GetId() string
	GetMetadata() *privatev1.Metadata
	IsDeleting() bool
	MACAddresses() []string
}

// workerCreateParams contains the ownership and provisioning inputs for a
// worker instance Create request.
type workerCreateParams struct {
	Order       *v1alpha1.ClusterOrder
	Cluster     *privatev1.Cluster
	NodeRequest v1alpha1.NodeRequest
	Name        string
	Image       *privatev1.DiskImageReference
	Ignition    string
}

// workerInstanceClient adapts the typed private Fulfillment APIs to the shared
// worker lifecycle. Each implementation operates on one instance kind.
type workerInstanceClient interface {
	Create(context.Context, workerCreateParams) (workerInstance, error)
	Get(context.Context, string) (workerInstance, error)
	List(context.Context, string) ([]workerInstance, error)
	Delete(context.Context, string) error
}

// instanceClientFor returns the private Fulfillment client for the supplied
// instance kind.
func (r *Reconciler) instanceClientFor(kind v1alpha1.WorkerKind) (workerInstanceClient, error) {
	switch kind {
	case v1alpha1.WorkerKindBareMetalInstance:
		return bareMetalWorkerClient{fulfillment: r.fulfillment, networkingEnabled: r.NetworkingProvisioningEnabled}, nil
	case v1alpha1.WorkerKindComputeInstance:
		return computeWorkerClient{fulfillment: r.fulfillment, networkingEnabled: r.NetworkingProvisioningEnabled}, nil
	default:
		return nil, fmt.Errorf("unsupported worker kind %q", kind)
	}
}

// nodeRequestInstance requires exactly one typed worker specification and
// returns its Fulfillment kind and selected instance-type name.
func nodeRequestInstance(nr v1alpha1.NodeRequest) (v1alpha1.WorkerKind, string, error) {
	switch {
	case nr.BareMetal != nil && nr.VirtualMachine == nil && nr.BareMetal.InstanceType != "":
		return v1alpha1.WorkerKindBareMetalInstance, nr.BareMetal.InstanceType, nil
	case nr.VirtualMachine != nil && nr.BareMetal == nil && nr.VirtualMachine.InstanceType != "":
		return v1alpha1.WorkerKindComputeInstance, nr.VirtualMachine.InstanceType, nil
	default:
		return "", "", fmt.Errorf("node request %q must select exactly one worker instance type", nr.NodeSet)
	}
}

type instanceState struct {
	instance workerInstance
	absent   bool
}

// errInstanceCreateRejected identifies a Create RPC rejected without persisting
// a new instance.
var errInstanceCreateRejected = errors.New("instance create rejected")

// errInstanceCreateFailed means Create failed and the instance may exist.
var errInstanceCreateFailed = errors.New("instance create failed")

// isDefinitiveCreateRejection reports whether err is a terminal fulfillment
// rejection of a BMI Create: the server refused the request and rolled back its
// transaction, so no BMI can exist for the attempt. Transport-class failures
// (Unavailable, DeadlineExceeded, Canceled) and unknown outcomes (Unknown,
// Internal, DataLoss) stay conservative — absence is never inferred from them.
func isDefinitiveCreateRejection(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.NotFound, codes.FailedPrecondition,
		codes.PermissionDenied, codes.ResourceExhausted, codes.OutOfRange, codes.Unimplemented:
		return true
	default:
		return false
	}
}

// ensureInstance sends Create to the selected private Fulfillment API and
// recovers an AlreadyExists response by name. The caller must save
// CreateState=Attempted before calling, then save the returned instance ID and
// return so the next reconciliation observes the instance.
func (r *Reconciler) ensureInstance(
	ctx context.Context, instanceClient workerInstanceClient, params workerCreateParams, filter string,
) (workerInstance, error) {
	created, err := instanceClient.Create(ctx, params)
	if err != nil {
		rpcStatus, ok := status.FromError(err)
		if ok && rpcStatus.Code() == codes.AlreadyExists {
			return r.findInstanceByName(ctx, instanceClient, params.Order, params.Cluster.GetMetadata().GetTenant(), filter, params.Name)
		}
		if ok && isDefinitiveCreateRejection(err) {
			return nil, fmt.Errorf("%w: creating instance %s: %w", errInstanceCreateRejected, params.Name, err)
		}
		return nil, fmt.Errorf("%w: creating instance %s: %w", errInstanceCreateFailed, params.Name, err)
	}
	if created == nil || created.GetId() == "" {
		return nil, fmt.Errorf("%w: instance %s Create returned no identity", errWorkerRecoveryPending, params.Name)
	}
	return created, nil
}

// findInstanceByName re-lists instances and returns the one matching the given name.
func (r *Reconciler) findInstanceByName(
	ctx context.Context, instanceClient workerInstanceClient, co *v1alpha1.ClusterOrder, tenant, filter, name string,
) (workerInstance, error) {
	ctrllog.FromContext(ctx).Info("worker Create returned AlreadyExists, re-listing", jsonNameField, name)
	refreshed, err := instanceClient.List(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("re-listing instances after AlreadyExists: %w", err)
	}
	instance, err := indexWorkerInstances(instanceClient, refreshed).exactOwnedName(co, tenant, name)
	if err != nil {
		return nil, r.rejectWorkerIdentity(co, err.Error())
	}
	if instance == nil {
		return nil, fmt.Errorf("%w: instance %s returned AlreadyExists but not found in re-list", errWorkerRecoveryPending, name)
	}
	// Read the listed instance again to check its current ownership and deletion state.
	id := instance.GetId()
	instance, err = instanceClient.Get(ctx, id)
	if status.Code(err) == codes.NotFound {
		return nil, fmt.Errorf("%w: instance %s vanished during verification", errWorkerRecoveryPending, name)
	}
	if err != nil {
		return nil, fmt.Errorf("verifying recovered instance %s: %w", name, err)
	}
	ref := v1alpha1.WorkerInstanceReference{Name: name, ID: id}
	if err := checkRecordedWorkerInstance(co, tenant, ref, instance); err != nil {
		return nil, r.rejectWorkerIdentity(co, err.Error())
	}
	if err := checkInstanceRecoveryCandidate(instance); err != nil {
		return nil, err
	}
	return instance, nil
}

// checkInstanceRecoveryCandidate applies only to creation/name recovery. Existing
// recorded IDs and finalization still need to observe deleting resources.
func checkInstanceRecoveryCandidate(instance workerInstance) error {
	if instance.IsDeleting() {
		return fmt.Errorf("%w: instance %s is deleting; cannot recover a created worker", errWorkerRecoveryPending, instance.GetId())
	}
	return nil
}

// verifyRecordedInstance checks owned identities even in protected lifecycle states.
// List omission requires one memoized authoritative Get. Unknown ownership is
// an error, not the old independent best-effort existence probe's permission to
// continue. Neither this lookup nor reconcileInstance persists status.
func (r *Reconciler) verifyRecordedInstance(ctx context.Context, co *v1alpha1.ClusterOrder, tenant string, w v1alpha1.WorkerStatus, o *instanceObservation) (instanceState, error) {
	if w.Instance.ID == "" {
		instance, err := o.exactOwnedName(co, tenant, w.Instance.Name)
		if err != nil {
			return instanceState{}, r.rejectWorkerIdentity(co, err.Error())
		}
		if instance == nil || !co.DeletionTimestamp.IsZero() || !eligibleForInstanceRecovery(w) {
			return instanceState{instance: instance}, nil
		}
		if err := checkInstanceRecoveryCandidate(instance); err != nil {
			return instanceState{}, err
		}
		return instanceState{instance: instance}, nil
	}
	instance, err := o.getInstance(ctx, w.Instance.ID)
	if status.Code(err) == codes.NotFound {
		return instanceState{absent: true}, nil
	}
	if err != nil {
		return instanceState{}, fmt.Errorf("checking worker %s instance %s: %w", w.Name, w.Instance.ID, err)
	}
	if err := checkRecordedWorkerInstance(co, tenant, w.Instance, instance); err != nil {
		return instanceState{}, r.rejectWorkerIdentity(co, err.Error())
	}
	return instanceState{instance: instance}, nil
}

// reconcileInstance is one worker's identity decision. Nil removes only an active
// slot with confirmed absence; protected states stay owned by retry/teardown.
func reconcileInstance(w v1alpha1.WorkerStatus, state instanceState) *v1alpha1.WorkerStatus {
	if state.absent && eligibleForInstanceAbsence(w) {
		return nil
	}
	if eligibleForInstanceRecovery(w) && state.instance != nil {
		w.Instance.ID = state.instance.GetId()
		if w.Phase == workerPhaseProvisioning {
			workerCreated(&w, w.Instance.Name, state.instance.GetId())
		}
	}
	return &w
}

func eligibleForInstanceRecovery(w v1alpha1.WorkerStatus) bool {
	return w.Instance.ID == "" && w.Phase != workerPhaseUnbinding && w.Phase != workerPhaseDeleting && (w.Phase != workerPhaseFailed || w.NextRetryTime == nil)
}

func eligibleForInstanceAbsence(w v1alpha1.WorkerStatus) bool {
	return w.Instance.ID != "" && w.Phase != workerPhaseFailed && w.Phase != workerPhaseUnbinding && w.Phase != workerPhaseDeleting
}

// Only a fresh Get NotFound proves recorded-incarnation absence. List omission,
// deleting state, Delete success and lookup failures never release the identity.
func (r *Reconciler) readCleanupInstance(ctx context.Context, instanceClient workerInstanceClient, co *v1alpha1.ClusterOrder, tenant string, ref v1alpha1.WorkerInstanceReference) (instanceState, error) {
	instance, err := instanceClient.Get(ctx, ref.ID)
	if status.Code(err) == codes.NotFound {
		return instanceState{absent: true}, nil
	}
	if err != nil {
		return instanceState{}, err
	}
	if err := checkRecordedWorkerInstance(co, tenant, ref, instance); err != nil {
		return instanceState{}, r.rejectWorkerIdentity(co, err.Error())
	}
	return instanceState{instance: instance}, nil
}

func canonicalClusterNetworkRef(value string, reference interface {
	GetId() string
	GetName() string
}) string {
	if reference != nil && (reference.GetId() == value || reference.GetName() == value) && reference.GetId() != "" {
		return reference.GetId()
	}
	return value
}

func findClusterSecurityGroup(cluster *privatev1.Cluster, value string) interface {
	GetId() string
	GetName() string
} {
	if cluster == nil || cluster.GetSpec().GetNetworkAttachment() == nil {
		return nil
	}
	groups := cluster.GetSpec().GetNetworkAttachment().GetSecurityGroups()
	// The private API resolves an id before it falls back to a name, so match
	// ids across every group first. A group named like another group's id must
	// not shadow the group that id actually identifies.
	for _, group := range groups {
		if group.GetId() == value {
			return group
		}
	}
	for _, group := range groups {
		if group.GetName() == value {
			return group
		}
	}
	return nil
}
