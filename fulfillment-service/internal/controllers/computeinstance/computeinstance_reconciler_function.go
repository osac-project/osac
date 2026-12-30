/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package computeinstance

//go:generate mockgen -destination=compute_instances_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 ComputeInstancesClient
//go:generate mockgen -destination=external_ips_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 ExternalIPsClient
//go:generate mockgen -destination=external_ip_attachments_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 ExternalIPAttachmentsClient
//go:generate mockgen -destination=instance_types_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 InstanceTypesClient
//go:generate mockgen -destination=disk_images_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 DiskImagesClient
//go:generate mockgen -destination=secrets_client_mock.go -package=computeinstance github.com/osac-project/osac/proto/gen/osac/private/v1 SecretsClient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/computeinstancespec"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// objectPrefix is the prefix that will be used in the `generateName` field of the resources created in the hub.
const objectPrefix = "vm-"

// userDataSecretSuffix is appended to the compute instance ID to form the user data Secret name.
const userDataSecretSuffix = controllers.UserDataSecretSuffix

// errTransientK8sError marks errors from Kubernetes Create/Patch calls that are not permanent
// validation failures. Reconciliation errors are normally recorded as a FAILED state via
// setReconciliationFailed, but transient errors should just be retried, leaving the compute
// instance's state untouched so it doesn't look like a permanent failure while it is retried.
var errTransientK8sError = errors.New("transient kubernetes error")

// Registration errors retain their private detail for the retry log, while the
// public PROVISIONED condition is derived separately from persisted state.
var errDiskRegistrationRetry = errors.New("disk registration retry")
var errStaleDiskRegistrationSnapshot = status.Error(codes.Aborted, "ComputeInstance changed during disk registration")

func diskRegistrationRetry(err error) error {
	if err != nil {
		err = fmt.Errorf("%w: %w", errDiskRegistrationRetry, err)
	} else {
		err = errDiskRegistrationRetry
	}
	return controllers.RequeueAfter(err, time.Second)
}

// SecretResolutionError classifies a failure while resolving the Secret referenced
// by the ComputeInstance SSH key field.
type SecretResolutionError struct {
	Permanent bool
	Reason    string
	Err       error
}

func (e *SecretResolutionError) Error() string {
	return fmt.Sprintf("failed to resolve SSH public key Secret: %v", e.Err)
}

func (e *SecretResolutionError) Unwrap() error {
	return e.Err
}

// FunctionBuilder contains the data and logic needed to build a function that reconciles compute instances.
type FunctionBuilder struct {
	logger           *slog.Logger
	connection       *grpc.ClientConn
	hubCache         controllers.HubCache
	registrationHold RegistrationHold
}

type function struct {
	registrationHold            RegistrationHold
	logger                      *slog.Logger
	hubCache                    controllers.HubCache
	networkingHubReader         controllers.NetworkingHubReader
	networkingCleanup           controllers.WorkloadNetworkingCleanup
	computeInstancesClient      privatev1.ComputeInstancesClient
	volumesClient               privatev1.VolumesClient
	storageTiersClient          privatev1.StorageTiersClient
	storageBackendsClient       privatev1.StorageBackendsClient
	externalIPsClient           privatev1.ExternalIPsClient
	externalIPAttachmentsClient privatev1.ExternalIPAttachmentsClient
	hubsClient                  privatev1.HubsClient
	instanceTypesClient         privatev1.InstanceTypesClient
	diskImagesClient            privatev1.DiskImagesClient
	secretsClient               privatev1.SecretsClient
	maskCalculator              *masks.Calculator
}

type task struct {
	r                      *function
	computeInstance        *privatev1.ComputeInstance
	savedDiskHandoffStatus *privatev1.ComputeInstanceStatus
	diskHandoffRead        *privatev1.ComputeInstance
	diskHandoffSaveFailed  bool
	heldConditionPersisted *privatev1.ComputeInstanceStatus
	hubId                  string
	hubNamespace           string
	hubClient              clnt.Client
	materializedSSHKey     string
	userDataSecretFailed   bool
}

// NewFunction creates a new builder that can then be used to create a new compute instance reconciler function.
func NewFunction() *FunctionBuilder {
	return &FunctionBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

// SetConnection sets the gRPC client connection. This is mandatory.
func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

// SetHubCache sets the cache of hubs. This is mandatory.
func (b *FunctionBuilder) SetHubCache(value controllers.HubCache) *FunctionBuilder {
	b.hubCache = value
	return b
}

// SetRegistrationHold enables an optional initial-registration test gate.
func (b *FunctionBuilder) SetRegistrationHold(value RegistrationHold) *FunctionBuilder {
	b.registrationHold = value
	return b
}

// Build uses the information stored in the builder to create a new compute instance reconciler.
func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.ComputeInstance], err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("client is mandatory")
		return
	}
	if b.hubCache == nil {
		err = errors.New("hub cache is mandatory")
		return
	}

	// Create and populate the object:
	object := &function{
		registrationHold:            b.registrationHold,
		logger:                      b.logger,
		networkingCleanup:           controllers.NewWorkloadNetworkingCleanup(b.connection),
		computeInstancesClient:      privatev1.NewComputeInstancesClient(b.connection),
		volumesClient:               privatev1.NewVolumesClient(b.connection),
		storageTiersClient:          privatev1.NewStorageTiersClient(b.connection),
		storageBackendsClient:       privatev1.NewStorageBackendsClient(b.connection),
		externalIPsClient:           privatev1.NewExternalIPsClient(b.connection),
		externalIPAttachmentsClient: privatev1.NewExternalIPAttachmentsClient(b.connection),
		hubsClient:                  privatev1.NewHubsClient(b.connection),
		instanceTypesClient:         privatev1.NewInstanceTypesClient(b.connection),
		diskImagesClient:            privatev1.NewDiskImagesClient(b.connection),
		secretsClient:               privatev1.NewSecretsClient(b.connection),
		hubCache:                    b.hubCache,
		maskCalculator:              masks.NewCalculator().Build(),
	}
	object.networkingHubReader, err = controllers.NewNetworkingHubReader().
		SetNetworkClassesClient(privatev1.NewNetworkClassesClient(b.connection)).
		SetHubCache(b.hubCache).
		Build()
	if err != nil {
		return nil, err
	}
	result = object.run
	return
}

func (r *function) run(ctx context.Context, computeInstance *privatev1.ComputeInstance) error {
	oldComputeInstance := proto.Clone(computeInstance).(*privatev1.ComputeInstance)
	t := task{
		r:               r,
		computeInstance: computeInstance,
	}
	var reconcileErr error
	if computeInstance.HasMetadata() && computeInstance.GetMetadata().HasDeletionTimestamp() {
		reconcileErr = t.delete(ctx)
	} else {
		reconcileErr = t.update(ctx)
	}
	if errors.Is(reconcileErr, errStaleDiskRegistrationSnapshot) {
		return reconcileErr
	}
	// The handoff is attempted once per task, so success and failure are mutually exclusive.
	if t.savedDiskHandoffStatus != nil {
		// Advance the baseline for status saved or observed before the Kubernetes
		// handoff, so the outer save sends only changes made after that handoff.
		if !oldComputeInstance.HasStatus() {
			oldComputeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
		}
		oldComputeInstance.GetStatus().SetConditions(t.savedDiskHandoffStatus.GetConditions())
		oldComputeInstance.GetStatus().SetState(t.savedDiskHandoffStatus.GetState())
		oldComputeInstance.GetStatus().SetStateTransitionTime(t.savedDiskHandoffStatus.GetStateTransitionTime())
	} else if t.diskHandoffSaveFailed {
		// A rejected handoff must not escape through the unguarded outer save.
		// Restore its status fields, leaving unrelated changes such as hub intact.
		computeInstance.GetStatus().SetConditions(oldComputeInstance.GetStatus().GetConditions())
		computeInstance.GetStatus().SetState(oldComputeInstance.GetStatus().GetState())
		computeInstance.GetStatus().SetStateTransitionTime(oldComputeInstance.GetStatus().GetStateTransitionTime())
	}
	if t.heldConditionPersisted != nil {
		// The held condition was persisted through a fresh, versioned write.
		// Keep both copies identical to the persisted conditions so the
		// unguarded outer save cannot replay stale conditions over newer
		// feedback from another replica.
		if !oldComputeInstance.HasStatus() {
			oldComputeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
		}
		oldComputeInstance.GetStatus().SetConditions(t.heldConditionPersisted.GetConditions())
		computeInstance.GetStatus().SetConditions(t.heldConditionPersisted.GetConditions())
	}
	var hubResolutionRetryErr error
	if reconcileErr != nil {
		handled, retry := controllers.HandleResourceNetworkingHubResolutionError(reconcileErr, t.setPending, t.setFailed)
		if handled {
			if retry {
				hubResolutionRetryErr = reconcileErr
			}
			reconcileErr = nil
		}
	}
	if t.userDataSecretFailed {
		if !oldComputeInstance.HasStatus() {
			oldComputeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
		}
		savedStatus, err := t.persistUserDataSecretFailure(ctx)
		if err != nil {
			// Exclude the failure fields, but still attempt to save unrelated
			// changes such as the hub where the Kubernetes CI was just created.
			savedStatus = oldComputeInstance.GetStatus()
			reconcileErr = controllers.RequeueAfter(errors.Join(reconcileErr, err), time.Second)
		}
		// Keep the failure fields identical in both copies. After success this
		// advances their baseline; after failure it excludes them from the outer
		// save. Neither path can replay stale status over newer feedback.
		for _, object := range []*privatev1.ComputeInstance{oldComputeInstance, computeInstance} {
			failureStatus := proto.Clone(savedStatus).(*privatev1.ComputeInstanceStatus)
			object.GetStatus().SetConditions(failureStatus.GetConditions())
			object.GetStatus().SetState(failureStatus.GetState())
			object.GetStatus().SetStateTransitionTime(failureStatus.GetStateTransitionTime())
			if err == nil {
				// Placement was saved or observed with the failure. Do not replay
				// the locally selected hub through the outer save.
				object.GetStatus().SetHub(failureStatus.GetHub())
			}
		}
	} else if reconcileErr != nil {
		if secretErr, ok := errors.AsType[*controllers.SSHKeyResolutionError](reconcileErr); ok {
			if secretErr.Permanent() {
				t.setReconciliationFailedWithReason(secretErr.Err, secretErr.Reason)
			} else {
				// Resolution failures are retried without changing API status or creating
				// a Kubernetes object. Restore the input so defaults and hub selection do
				// not turn a retryable lookup failure into a persisted mutation, and wrap
				// the error so the shared reconciler schedules a bounded retry.
				proto.Reset(computeInstance)
				proto.Merge(computeInstance, oldComputeInstance)
				reconcileErr = controllers.RequeueAfter(reconcileErr, controllers.SSHKeyResolutionRetryDelay)
			}
		} else if !errors.Is(reconcileErr, errTransientK8sError) &&
			!errors.Is(reconcileErr, errDiskRegistrationRetry) && !controllers.IsRequeueable(reconcileErr) {
			t.setReconciliationFailed(reconcileErr)
		}
	}
	// Calculate which fields the reconciler actually modified and use a field mask
	// to update only those fields. This prevents overwriting concurrent user changes.
	// Disk registration persists status through separate API calls. If this pass
	// started without status, compare against an empty status so the mask names
	// only our changed fields instead of replacing all of status with this stale
	// copy and erasing the newly persisted Volume IDs.
	if !oldComputeInstance.HasStatus() && computeInstance.HasStatus() {
		oldComputeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	updateMask := r.maskCalculator.Calculate(oldComputeInstance, computeInstance)

	// Only send an update if there are actual changes
	var updateErr error
	if len(updateMask.GetPaths()) > 0 {
		_, updateErr = r.computeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
			Object:     computeInstance,
			UpdateMask: updateMask,
			// Conditions are replaced as a list, even when only adding a default.
			// Reject stale lists so reconciliation retries against fresh feedback.
			Lock: slices.Contains(updateMask.GetPaths(), "status.conditions"),
		}.Build())
	}

	if reconcileErr != nil {
		// Return the write error too, so the reconciler loop can retry a conflict.
		if updateErr != nil {
			return errors.Join(reconcileErr, updateErr)
		}
		return reconcileErr
	}
	if updateErr != nil {
		return updateErr
	}
	return hubResolutionRetryErr
}

func (t *task) update(ctx context.Context) error {
	// Add the finalizer and return immediately if it was added. This ensures the finalizer is persisted before any
	// other work is done, reducing the chance of the object being deleted before the finalizer is saved.
	if t.addFinalizer() {
		return nil
	}

	// Set the default values:
	t.setDefaults()

	// Validate that exactly one tenant is assigned:
	if err := t.validateTenant(); err != nil {
		return err
	}

	// Resolve the hub. The CR is created (or adopted by its label) before status.hub is written, at the end of the
	// run, so a restart between the two never creates a second CR.
	if err := t.selectHub(ctx); err != nil {
		return err
	}
	t.computeInstance.GetStatus().SetHub(t.hubId)

	// Get the K8S object:
	object, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	workloadExists := object != nil
	if workloadExists {
		// SSH-key injection is initial-only. Preserve the key already materialized
		// on the immutable CR instead of depending on the registry entry forever.
		t.materializedSSHKey = object.Spec.SSHKey
	}
	ready, err := t.reconcileDiskRegistrationForWorkload(ctx, !workloadExists)
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}

	// Prepare the changes to the spec:
	spec, err := t.buildSpecWithNetworkAttachments(ctx, !workloadExists)
	if err != nil {
		return err
	}

	// Create or update the Kubernetes object:
	if !workloadExists {
		objectLabels := map[string]string{
			labels.ComputeInstanceUuid: t.computeInstance.GetId(),
		}
		if instanceTypeName := t.computeInstance.GetSpec().GetInstanceType(); instanceTypeName != nil {
			objectLabels[labels.InstanceTypeName] = instanceTypeName.GetName()
		}
		object = &osacv1alpha1.ComputeInstance{
			Namespace:    t.hubNamespace,
			GenerateName: objectPrefix,
			Labels:       objectLabels,
			Annotations: map[string]string{
				annotations.Tenant:  t.computeInstance.GetMetadata().GetTenant(),
				annotations.Project: t.computeInstance.GetMetadata().GetProject(),
			},
			Spec: spec,
		}
		if t.diskHandoffRead != nil {
			// Save the disk handoff only after spec preparation succeeds, and
			// before creating the Kubernetes CI enables operator feedback.
			if err = t.persistDiskHandoff(ctx); err != nil {
				t.diskHandoffSaveFailed = true
				return diskRegistrationRetry(err)
			}
			t.savedDiskHandoffStatus = proto.Clone(t.computeInstance.GetStatus()).(*privatev1.ComputeInstanceStatus)
		}
		err = t.hubClient.Create(ctx, object)
		if err != nil {
			if err := controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed); err != nil {
				return fmt.Errorf("%w: %w", errTransientK8sError, err)
			}
			return nil
		}
		t.r.logger.DebugContext(
			ctx,
			"Created compute instance",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		var desiredNetworkSpec osacv1alpha1.ComputeInstanceSpec
		if networkErr := t.buildSpecNetworkAttachments(ctx, &desiredNetworkSpec); networkErr != nil {
			t.r.logger.WarnContext(ctx, "Failed to resolve private network attachments; preserving stored network attachments on existing ComputeInstance",
				slog.String("namespace", object.GetNamespace()), slog.String("name", object.GetName()), slog.Any("error", networkErr))
		} else if !equalNetworkAttachments(object.Spec.NetworkAttachments, desiredNetworkSpec.NetworkAttachments) {
			t.r.logger.WarnContext(ctx, "Private and stored network attachments differ; preserving stored network attachments on existing ComputeInstance",
				slog.String("namespace", object.GetNamespace()), slog.String("name", object.GetName()))
		}
		spec.NetworkAttachments = object.Spec.NetworkAttachments
		update := object.DeepCopy()
		update.Spec = spec
		// Keep the instance-type-name label in sync with the spec being patched so it
		// always names the type the CR was reconciled toward. The operator's feedback
		// controller gates the running-type stamp on this label; updating it atomically
		// with the spec prevents a requested resize from being billed before the CR
		// actually carries the new configuration.
		if instanceType := t.computeInstance.GetSpec().GetInstanceType(); instanceType != nil {
			if update.Labels == nil {
				update.Labels = map[string]string{}
			}
			update.Labels[labels.InstanceTypeName] = instanceType.GetName()
		}
		err = t.hubClient.Patch(ctx, update, clnt.MergeFrom(object))
		if err != nil {
			if err := controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed); err != nil {
				return fmt.Errorf("%w: %w", errTransientK8sError, err)
			}
			return nil
		}
		t.r.logger.DebugContext(
			ctx,
			"Updated compute instance",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	// Create the user data Secret with owner reference to the CR (immutable, created once):
	if err := t.ensureUserDataSecret(ctx, object); err != nil {
		t.userDataSecretFailed = true
		return err
	}
	if workloadExists {
		if err := t.syncOwnedVolumeIDs(ctx); err != nil {
			return controllers.RequeueAfter(err, time.Second)
		}
	}

	return nil
}

// persistDiskHandoff saves conditions and initializes unset state using the final
// registration read and its matching version. Conflicts return to the reconciler
// loop so the next attempt starts from fresh state.
func (t *task) persistDiskHandoff(ctx context.Context) error {
	var desired *privatev1.ComputeInstanceCondition
	for _, condition := range t.computeInstance.GetStatus().GetConditions() {
		if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
			desired = condition
			break
		}
	}
	if desired == nil {
		return errors.New("disk handoff condition is missing")
	}
	latest := t.diskHandoffRead
	if !proto.Equal(latest.GetSpec(), t.computeInstance.GetSpec()) {
		return status.Error(codes.Aborted, "ComputeInstance spec changed during disk handoff")
	}
	handoffStatus := privatev1.ComputeInstanceStatus_builder{
		Conditions: t.computeInstance.GetStatus().GetConditions(),
	}.Build()
	paths := []string{"status.conditions"}
	state := latest.GetStatus().GetState()
	transitionTime := latest.GetStatus().GetStateTransitionTime()
	if state == privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_UNSPECIFIED {
		state = privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING
		transitionTime = t.computeInstance.GetStatus().GetStateTransitionTime()
		handoffStatus.SetState(state)
		handoffStatus.SetStateTransitionTime(transitionTime)
		paths = append(paths, "status.state", "status.state_transition_time")
	}
	response, err := t.r.computeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
		Object: privatev1.ComputeInstance_builder{
			Id:       t.computeInstance.GetId(),
			Metadata: privatev1.Metadata_builder{Version: latest.GetMetadata().GetVersion()}.Build(),
			Status:   handoffStatus,
		}.Build(),
		UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
		Lock:       true,
	}.Build())
	if err == nil {
		t.computeInstance.GetMetadata().SetVersion(response.GetObject().GetMetadata().GetVersion())
		t.computeInstance.GetStatus().SetState(state)
		t.computeInstance.GetStatus().SetStateTransitionTime(transitionTime)
	}
	return err
}

// persistUserDataSecretFailure applies the failure to freshly read status, so
// conditions observed after the Kubernetes handoff are preserved. Conflicts
// return to the reconciler loop for a fresh attempt.
func (t *task) persistUserDataSecretFailure(ctx context.Context) (*privatev1.ComputeInstanceStatus, error) {
	response, err := t.r.computeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
		Id: t.computeInstance.GetId(),
	}.Build())
	if err != nil {
		return nil, err
	}
	latest := response.GetObject()
	if latest == nil {
		return nil, errors.New("ComputeInstances Get returned no object while recording user data Secret failure")
	}
	failure := task{computeInstance: latest}
	// Kubernetes errors can contain rejected values. Keep those details out
	// of public status; the original error is returned to the caller.
	failure.setReconciliationFailed(errors.New("failed to create user data Secret"))
	paths := []string{"status.conditions", "status.state", "status.state_transition_time"}
	if latest.GetStatus().GetHub() == "" {
		// Record the workload's placement together with the failure, so a
		// later reconciliation can find it even if the outer save fails.
		latest.GetStatus().SetHub(t.hubId)
		paths = append(paths, "status.hub")
	}
	_, err = t.r.computeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
		Object: privatev1.ComputeInstance_builder{
			Id: latest.GetId(),
			Metadata: privatev1.Metadata_builder{
				Version: latest.GetMetadata().GetVersion(),
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				Hub:                 latest.GetStatus().GetHub(),
				Conditions:          latest.GetStatus().GetConditions(),
				State:               latest.GetStatus().GetState(),
				StateTransitionTime: latest.GetStatus().GetStateTransitionTime(),
			}.Build(),
		}.Build(),
		UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
		Lock:       true,
	}.Build())
	if err != nil {
		return nil, err
	}
	return latest.GetStatus(), nil
}

// persistHeldCondition writes the held condition against a freshly read
// ComputeInstance and its current version, so registration or provisioning
// status that another replica published after this reconcile started cannot
// be overwritten by a stale copy. A fresh object that already moved past
// initial registration keeps its newer conditions untouched. Version
// conflicts return to the reconciler loop for a fresh attempt.
func (t *task) persistHeldCondition(ctx context.Context, reason, message string) error {
	latest, err := getComputeInstanceForDiskRegistration(ctx, t.r.computeInstancesClient, t.computeInstance.GetId())
	if err != nil {
		return err
	}
	if !initialDiskRegistration(latest) {
		// Concurrent progress published newer registration or provisioning
		// status; never regress it to the held condition.
		return nil
	}
	// A never-reconciled ComputeInstance has no status yet; the fresh copy
	// bypasses the defaults the outer pass applies to the task's instance.
	if !latest.HasStatus() {
		latest.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	held := task{computeInstance: latest}
	held.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, reason, message)
	_, err = t.r.computeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
		Object: privatev1.ComputeInstance_builder{
			Id:       latest.GetId(),
			Metadata: privatev1.Metadata_builder{Version: latest.GetMetadata().GetVersion()}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				Conditions: latest.GetStatus().GetConditions(),
			}.Build(),
		}.Build(),
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
		Lock:       true,
	}.Build())
	if err != nil {
		return err
	}
	t.heldConditionPersisted = latest.GetStatus()
	return nil
}

func (t *task) reconcileDiskRegistrationForWorkload(ctx context.Context, workloadAbsent bool) (bool, error) {
	var required map[string]bool
	if workloadAbsent && t.computeInstance.GetSpec().HasBootDisk() {
		var err error
		required, err = t.diskRegistrationOwners(ctx)
		if err != nil {
			return false, diskRegistrationRetry(err)
		}
		// A run-owned VM may hold its initial disk registration for testing.
		// The owner set resolved, so the disk inputs are valid; the hold
		// pauses the registration itself. Invalid inputs keep the normal
		// registration error path above.
		if t.r.registrationHold != nil && initialDiskRegistration(t.computeInstance) {
			held, err := t.r.registrationHold.Held(ctx, t.computeInstance)
			if err != nil {
				return false, controllers.RequeueAtInterval(err, time.Second)
			}
			if held {
				prepared, err := prepareDiskRegistrations(t.computeInstance)
				if err != nil {
					return false, diskRegistrationRetry(err)
				}
				_, reason, message, err := diskRegistrationProgress(
					t.computeInstance, selectDiskRegistrations(prepared, required))
				if err != nil {
					return false, diskRegistrationRetry(err)
				}
				if err := t.persistHeldCondition(ctx, reason, message); err != nil {
					return false, controllers.RequeueAtInterval(err, time.Second)
				}
				return false, controllers.RequeueAtInterval(errors.New("initial disk registration is held for testing"), time.Second)
			}
		}
	} else if len(t.computeInstance.GetStatus().GetVolumeRegistration()) > 0 {
		// Only the disks Fulfillment actually registered need to be revisited.
		// The live catalog can change after the workload is created.
		required = diskRegistrationIntentKeys(t.computeInstance)
		prepared, err := prepareDiskRegistrations(t.computeInstance)
		if err != nil {
			return false, err
		}
		complete, _, _, err := diskRegistrationProgress(t.computeInstance, selectDiskRegistrations(prepared, required))
		if err != nil {
			return false, err
		}
		if complete {
			return true, nil
		}
	} else {
		return true, nil
	}
	registrationErr := reconcileDiskRegistrations(
		ctx, t.r.computeInstancesClient, t.r.volumesClient, t.computeInstance.GetId(), required)
	latest, err := getComputeInstanceForDiskRegistration(ctx, t.r.computeInstancesClient, t.computeInstance.GetId())
	if err != nil {
		t.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "VolumeRegistrationPending",
			"Disk registration status is unavailable; retrying.")
		return false, diskRegistrationRetry(err)
	}
	if !hasDiskRegistrationFinalizer(latest) || latest.GetMetadata().HasDeletionTimestamp() {
		return false, nil
	}
	// For an existing workload, volume sync still uses the mappings from the
	// start of this pass. Retry rather than pairing them with a newer version.
	if !workloadAbsent && latest.GetMetadata().GetVersion() > t.computeInstance.GetMetadata().GetVersion() {
		return false, errStaleDiskRegistrationSnapshot
	}
	prepared, err := prepareDiskRegistrations(latest)
	if err != nil {
		return false, diskRegistrationRetry(err)
	}
	complete, reason, message, err := diskRegistrationProgress(latest, selectDiskRegistrations(prepared, required))
	if err != nil {
		t.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "VolumeRegistrationPending",
			"Disk registration status is unavailable; retrying.")
		return false, diskRegistrationRetry(err)
	}
	t.diskHandoffRead = latest
	// The registration helper commits IDs and conditions independently. Copy
	// only the latest conditions so the outer field mask cannot resend stale
	// registration state or Volume IDs.
	t.computeInstance.GetStatus().SetConditions(proto.Clone(latest.GetStatus()).(*privatev1.ComputeInstanceStatus).GetConditions())
	t.computeInstance.GetMetadata().SetVersion(latest.GetMetadata().GetVersion())
	t.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, reason, message)
	if registrationErr != nil {
		return false, diskRegistrationRetry(registrationErr)
	}
	if !complete {
		return false, diskRegistrationRetry(nil)
	}
	return true, nil
}

func initialDiskRegistration(instance *privatev1.ComputeInstance) bool {
	if instance.GetSpec().GetBootDisk() == nil || instance.GetMetadata().HasDeletionTimestamp() ||
		!hasDiskRegistrationFinalizer(instance) || len(instance.GetStatus().GetVolumes()) != 0 {
		return false
	}
	for _, registration := range instance.GetStatus().GetVolumeRegistration() {
		if registration.GetState() != privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED {
			return false
		}
	}
	return true
}

func (t *task) setDefaults() {
	if !t.computeInstance.HasStatus() {
		t.computeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	if t.computeInstance.GetStatus().GetState() == privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_UNSPECIFIED {
		t.computeInstance.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING)
		t.computeInstance.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
	for value := range privatev1.ComputeInstanceConditionType_name {
		if value != 0 {
			t.setConditionDefaults(privatev1.ComputeInstanceConditionType(value))
		}
	}
}

func (t *task) setConditionDefaults(value privatev1.ComputeInstanceConditionType) {
	// Check if condition already exists
	exists := false
	for _, current := range t.computeInstance.GetStatus().GetConditions() {
		if current.GetType() == value {
			exists = true
			break
		}
	}
	// Only set default if condition doesn't exist
	if !exists {
		t.updateCondition(value, privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
	}
}

func (t *task) validateTenant() error {
	if !t.computeInstance.HasMetadata() || t.computeInstance.GetMetadata().GetTenant() == "" {
		return errors.New("ComputeInstance must have a tenant assigned")
	}
	return nil
}

func (t *task) delete(ctx context.Context) (err error) {
	// ExternalIPAttachment must finish detaching before its ExternalIP can be released.
	// Keep the ComputeInstance finalizer until both resources are absent, then continue
	// with the Kubernetes ComputeInstance cleanup below.
	cleanedUp, cleanupErr := t.cleanupAutoExternalIPResources(ctx)
	if cleanupErr != nil {
		return cleanupErr
	}
	if !cleanedUp {
		return nil
	}

	// Do nothing if we don't know the hub yet:
	t.hubId = t.computeInstance.GetStatus().GetHub()
	if t.hubId == "" {
		// No hub assigned, nothing to clean up on K8s side.
		if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.computeInstance.GetId()); err != nil {
			return err
		}
		return t.releaseFinalizerAfterVolumeCleanup(ctx, t.removeFinalizer)
	}
	err = t.getHub(ctx)
	if err != nil {
		// Check if the hub has been decommissioned (deleted from database)
		if errors.Is(err, controllers.ErrHubNotFound) {
			if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.computeInstance.GetId()); err != nil {
				return err
			}
			return t.releaseFinalizerAfterVolumeCleanup(ctx, func() {
				controllers.RemoveFinalizerOnDecommissionedHub(
					ctx,
					t.r.logger,
					t.hubId,
					"compute_instance_id",
					t.computeInstance.GetId(),
					t.removeFinalizer,
				)
			})
		}
		// For transient errors (network, timeout, etc.), continue retrying
		return
	}

	// Check if the K8S object still exists:
	object, err := t.getKubeObject(ctx)
	if err != nil {
		return
	}
	if object == nil {
		// K8s object is fully gone (all K8s finalizers processed).
		// Safe to remove our DB finalizer and allow archiving.
		t.r.logger.DebugContext(
			ctx,
			"Compute instance doesn't exist",
			slog.String("id", t.computeInstance.GetId()),
		)
		if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.computeInstance.GetId()); err != nil {
			return err
		}
		return t.releaseFinalizerAfterVolumeCleanup(ctx, t.removeFinalizer)
	}

	// Initiate K8s deletion if not already in progress:
	if object.GetDeletionTimestamp() == nil {
		err = t.hubClient.Delete(ctx, object)
		if err != nil {
			return
		}
		t.r.logger.DebugContext(
			ctx,
			"Deleted compute instance",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		t.r.logger.DebugContext(
			ctx,
			"Compute instance is still being deleted, waiting for K8s finalizers",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	// Don't remove finalizer — K8s object still exists with finalizers being processed.
	return controllers.RequeueAfterKubernetesDeletion("compute instance")
}

func computeInstanceExternalIPAttachmentFilter(ci *privatev1.ComputeInstance) string {
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.spec.compute_instance.id == %q",
		ci.GetMetadata().GetTenant(), ci.GetId(),
	)
	if ci.GetMetadata().GetName() != "" {
		filter += fmt.Sprintf(" || (this.metadata.tenant == %q && this.spec.compute_instance.name == %q)",
			ci.GetMetadata().GetTenant(), ci.GetMetadata().GetName())
	}
	return filter
}

func autoCreatedExternalIPFilter(tenant, ciID string) string {
	return fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.labels[%q] == %q && this.metadata.labels[%q] == %q",
		tenant, labels.AutoCreated, "true", labels.AutoCreatedFor, ciID,
	)
}

func (t *task) cleanupAutoExternalIPResources(ctx context.Context) (bool, error) {
	ci := t.computeInstance
	if !ci.GetSpec().GetAutoExternalIpAttachment() {
		return true, nil
	}
	if t.r.externalIPAttachmentsClient == nil || t.r.externalIPsClient == nil {
		return false, errors.New("ExternalIP clients are not configured")
	}

	attachmentFilter := computeInstanceExternalIPAttachmentFilter(ci)
	attachments, err := t.r.externalIPAttachmentsClient.List(ctx, privatev1.ExternalIPAttachmentsListRequest_builder{
		Filter: &attachmentFilter,
		Limit:  new(int32(1000)),
	}.Build())
	if err != nil {
		return false, fmt.Errorf("failed to list ExternalIPAttachments for ComputeInstance '%s': %w", ci.GetId(), err)
	}
	if int(attachments.GetTotal()) > len(attachments.GetItems()) {
		return false, fmt.Errorf("ExternalIPAttachment list for ComputeInstance '%s' was incomplete", ci.GetId())
	}
	for _, attachment := range attachments.GetItems() {
		if attachment.GetMetadata().GetLabels()[labels.AutoCreated] != "true" ||
			attachment.GetMetadata().GetAnnotations()[annotations.OwnerReference] != ci.GetId() {
			t.r.logger.WarnContext(ctx, "ComputeInstance deletion is waiting for a manually managed ExternalIPAttachment",
				slog.String("compute_instance_id", ci.GetId()), slog.String("external_ip_attachment_id", attachment.GetId()))
			return false, nil
		}
	}
	waitingForAttachments := false
	for _, attachment := range attachments.GetItems() {
		if attachment.GetMetadata().HasDeletionTimestamp() {
			waitingForAttachments = true
			continue
		}
		_, deleteErr := t.r.externalIPAttachmentsClient.Delete(ctx, privatev1.ExternalIPAttachmentsDeleteRequest_builder{
			Id: attachment.GetId(),
		}.Build())
		if status.Code(deleteErr) == codes.NotFound {
			continue
		}
		if deleteErr != nil {
			return false, fmt.Errorf("failed to delete ExternalIPAttachment '%s': %w", attachment.GetId(), deleteErr)
		}
		waitingForAttachments = true
	}
	if waitingForAttachments {
		return false, nil
	}

	eipFilter := autoCreatedExternalIPFilter(ci.GetMetadata().GetTenant(), ci.GetId())
	eips, err := t.r.externalIPsClient.List(ctx, privatev1.ExternalIPsListRequest_builder{
		Filter: &eipFilter,
		Limit:  new(int32(1000)),
	}.Build())
	if err != nil {
		return false, fmt.Errorf("failed to list auto-created ExternalIPs for ComputeInstance '%s': %w", ci.GetId(), err)
	}
	if int(eips.GetTotal()) > len(eips.GetItems()) {
		return false, fmt.Errorf("ExternalIP list for ComputeInstance '%s' was incomplete", ci.GetId())
	}
	waitingForEIPs := false
	for _, eip := range eips.GetItems() {
		if eip.GetMetadata().GetLabels()[labels.AutoCreated] != "true" ||
			eip.GetMetadata().GetLabels()[labels.AutoCreatedFor] != ci.GetId() ||
			eip.GetMetadata().GetAnnotations()[annotations.OwnerReference] != ci.GetId() {
			return false, fmt.Errorf("auto-created ExternalIP '%s' is not owned by ComputeInstance '%s'", eip.GetId(), ci.GetId())
		}
		if eip.GetStatus().GetAttached() || eip.GetMetadata().HasDeletionTimestamp() {
			waitingForEIPs = true
			continue
		}
		_, deleteErr := t.r.externalIPsClient.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
			Id: eip.GetId(),
		}.Build())
		if status.Code(deleteErr) == codes.NotFound {
			continue
		}
		if deleteErr != nil {
			return false, fmt.Errorf("failed to delete ExternalIP '%s': %w", eip.GetId(), deleteErr)
		}
		waitingForEIPs = true
	}
	if waitingForEIPs {
		return false, nil
	}
	return true, nil
}

func (t *task) selectHub(ctx context.Context) error {
	t.hubId = t.computeInstance.GetStatus().GetHub()
	if len(t.computeInstance.GetSpec().GetNetworkAttachments()) > 0 {
		if t.r.networkingHubReader == nil {
			return controllers.ErrCanonicalHubUnavailable
		}
		resolution, err := controllers.ResolveResourceNetworkingHub(ctx, t.r.networkingHubReader, t.hubId)
		if err != nil {
			return err
		}
		t.hubId = resolution.HubID
		t.hubNamespace = resolution.Namespace
		t.hubClient = resolution.Client
		t.r.logger.DebugContext(ctx, "Selected canonical networking hub", slog.String("id", t.hubId))
		return nil
	}
	if t.hubId == "" {
		response, err := t.r.hubsClient.List(ctx, privatev1.HubsListRequest_builder{}.Build())
		if err != nil {
			return err
		}
		if len(response.Items) == 0 {
			return errors.New("there are no hubs")
		}
		t.hubId = response.Items[rand.IntN(len(response.Items))].GetId()
	}
	t.r.logger.DebugContext(
		ctx,
		"Selected hub",
		slog.String("id", t.hubId),
	)
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return err
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

func (t *task) getHub(ctx context.Context) error {
	t.hubId = t.computeInstance.GetStatus().GetHub()
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return err
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

func (t *task) getKubeObject(ctx context.Context) (result *osacv1alpha1.ComputeInstance, err error) {
	list := &osacv1alpha1.ComputeInstanceList{}
	err = t.hubClient.List(
		ctx, list,
		clnt.InNamespace(t.hubNamespace),
		clnt.MatchingLabels{
			labels.ComputeInstanceUuid: t.computeInstance.GetId(),
		},
	)
	if err != nil {
		return
	}
	items := list.Items
	count := len(items)
	if count > 1 {
		err = fmt.Errorf(
			"expected at most one compute instance with identifier '%s' but found %d",
			t.computeInstance.GetId(), count,
		)
		return
	}
	if count > 0 {
		result = &items[0]
	}
	return
}

// addFinalizer adds the controller finalizer if it is not already present. Returns true if the finalizer was added,
// false if it was already present.
func (t *task) addFinalizer() bool {
	if !t.computeInstance.HasMetadata() {
		t.computeInstance.SetMetadata(&privatev1.Metadata{})
	}
	list := t.computeInstance.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.computeInstance.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	if !t.computeInstance.HasMetadata() {
		return
	}
	list := t.computeInstance.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.computeInstance.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) setFailed(err error) {
	if !t.computeInstance.HasStatus() {
		t.computeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	t.computeInstance.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED)
	t.updateCondition(
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ValidationFailed",
		err.Error(),
	)
}

func (t *task) setPending(err error) {
	if !t.computeInstance.HasStatus() {
		t.computeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	t.updateCondition(
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ResourcesUnavailable",
		err.Error(),
	)
}

// updateCondition updates or creates a condition with the specified type, status, reason, and message.
func (t *task) updateCondition(conditionType privatev1.ComputeInstanceConditionType, status privatev1.ConditionStatus,
	reason string, message string) {
	conditions := t.computeInstance.GetStatus().GetConditions()
	updated := false
	for i, condition := range conditions {
		if condition.GetType() == conditionType {
			conditions[i] = privatev1.ComputeInstanceCondition_builder{
				Type:    conditionType,
				Status:  status,
				Reason:  &reason,
				Message: &message,
			}.Build()
			updated = true
			break
		}
	}
	if !updated {
		conditions = append(conditions, privatev1.ComputeInstanceCondition_builder{
			Type:    conditionType,
			Status:  status,
			Reason:  &reason,
			Message: &message,
		}.Build())
	}
	t.computeInstance.GetStatus().SetConditions(conditions)
}

func (t *task) setReconciliationFailed(err error) {
	t.setReconciliationFailedWithReason(err, "ReconciliationFailed")
}

func (t *task) setReconciliationFailedWithReason(err error, reason string) {
	if !t.computeInstance.HasStatus() {
		t.computeInstance.SetStatus(&privatev1.ComputeInstanceStatus{})
	}
	if t.computeInstance.GetStatus().GetState() != privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED ||
		t.computeInstance.GetStatus().GetStateTransitionTime() == nil {
		t.computeInstance.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
	t.computeInstance.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED)
	t.updateCondition(
		privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		reason,
		err.Error(),
	)
}

// buildSpec constructs the spec for the Kubernetes ComputeInstance object based on the
// compute instance from the database.
func (t *task) buildSpec(ctx context.Context) (osacv1alpha1.ComputeInstanceSpec, error) {
	return t.buildSpecWithNetworkAttachments(ctx, true)
}

func (t *task) buildSpecWithNetworkAttachments(ctx context.Context, includeNetworkAttachments bool) (osacv1alpha1.ComputeInstanceSpec, error) {
	templateParameters, err := utils.ConvertTemplateParametersToJSON(t.computeInstance.GetSpec().GetTemplateParameters())
	if err != nil {
		return osacv1alpha1.ComputeInstanceSpec{}, err
	}
	spec := osacv1alpha1.ComputeInstanceSpec{
		TemplateID:         controllers.RefKeyStr(t.computeInstance.GetSpec().GetTemplate()),
		TemplateParameters: templateParameters,
	}

	// Add restartRequestedAt if present:
	if t.computeInstance.GetSpec().HasRestartRequestedAt() {
		restartTime := metav1.NewTime(t.computeInstance.GetSpec().GetRestartRequestedAt().AsTime())
		spec.RestartRequestedAt = &restartTime
	}

	// Add explicit spec fields if present:
	if err := t.addExplicitFields(ctx, &spec); err != nil {
		return osacv1alpha1.ComputeInstanceSpec{}, err
	}

	if includeNetworkAttachments {
		// Handle network_attachments (required)
		err = t.buildSpecNetworkAttachments(ctx, &spec)
		if err != nil {
			return osacv1alpha1.ComputeInstanceSpec{}, err
		}
	}

	return spec, nil
}

func equalNetworkAttachments(left, right []osacv1alpha1.ComputeNetworkAttachment) bool {
	if len(left) == 0 && len(right) == 0 {
		return true
	}
	return apiequality.Semantic.DeepEqual(left, right)
}

// buildSpecNetworkAttachments copies the network attachment field to the CR. The references hold the API IDs of the
// Subnet and SecurityGroups.
func (t *task) buildSpecNetworkAttachments(_ context.Context, spec *osacv1alpha1.ComputeInstanceSpec) error {
	ciSpec := t.computeInstance.GetSpec()
	err := computeinstancespec.ValidateNetworkAttachments(ciSpec.GetNetworkAttachments())
	if err != nil {
		return fmt.Errorf("invalid network_attachments in database: %w", err)
	}
	networkAttachments := make([]osacv1alpha1.ComputeNetworkAttachment, 0, len(ciSpec.GetNetworkAttachments()))
	for _, att := range ciSpec.GetNetworkAttachments() {
		sgRefs := make([]string, 0, len(att.GetSecurityGroups()))
		for _, group := range att.GetSecurityGroups() {
			if group != nil {
				sgRefs = append(sgRefs, controllers.RefKeyStr(group))
			}
		}
		networkAttachments = append(networkAttachments, osacv1alpha1.ComputeNetworkAttachment{
			SubnetRef:         controllers.RefKeyStr(att.GetSubnet()),
			SecurityGroupRefs: sgRefs,
		})
	}
	if len(networkAttachments) > 0 {
		spec.NetworkAttachments = networkAttachments
	}
	return nil
}

func (t *task) addExplicitFields(ctx context.Context, spec *osacv1alpha1.ComputeInstanceSpec) error {
	ciSpec := t.computeInstance.GetSpec()

	instanceTypeRef := ciSpec.GetInstanceType()
	if instanceTypeRef == nil {
		return fmt.Errorf(
			"compute instance '%s' has no instance_type set; cannot resolve compute resources",
			t.computeInstance.GetId(),
		)
	}
	instanceTypeKey := controllers.RefKeyStr(instanceTypeRef)
	response, err := t.r.instanceTypesClient.Get(ctx, privatev1.InstanceTypesGetRequest_builder{
		Id: instanceTypeKey,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to resolve instance type '%s': %w", instanceTypeKey, err)
	}
	itSpec := response.GetObject().GetSpec()
	spec.VCPUs = itSpec.GetVcpus()
	spec.MemoryGiB = itSpec.GetMemoryGib()
	if gpu := itSpec.GetGpu(); gpu != nil {
		spec.Gpu = &osacv1alpha1.GpuSpec{
			PciDeviceSelector: gpu.GetPciDeviceSelector(),
			ResourceName:      gpu.GetResourceName(),
			Count:             gpu.GetCount(),
		}
	}
	if ciSpec.HasRunStrategy() {
		switch ciSpec.GetRunStrategy() {
		case privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS:
			spec.RunStrategy = osacv1alpha1.RunStrategyAlways
		case privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED:
			spec.RunStrategy = osacv1alpha1.RunStrategyHalted
		}
	}
	if sshKeyRef := ciSpec.GetSshKey(); sshKeyRef != nil {
		if t.materializedSSHKey != "" {
			spec.SSHKey = t.materializedSSHKey
		} else {
			publicKey, err := controllers.ResolveSSHKey(ctx, t.r.secretsClient, sshKeyRef,
				t.computeInstance.GetMetadata().GetTenant())
			if err != nil {
				return err
			}
			spec.SSHKey = publicKey
		}
	}
	source := ciSpec.GetUserDataSource()
	if ref := source.GetSecret(); ref != nil {
		if ref.GetId() == "" {
			return errors.New("user_data_source.secret must have an id")
		}
		spec.UserDataFulfillmentSecretRef = &osacv1alpha1.FulfillmentSecretReference{ID: ref.GetId()}
	} else if source.HasInline() {
		spec.UserDataSecretRef = &corev1.LocalObjectReference{
			Name: t.computeInstance.GetId() + userDataSecretSuffix,
		}
	}
	diskImageRef := ciSpec.GetDiskImage()
	if diskImageRef != nil {
		diskImageKey := controllers.RefKeyStr(diskImageRef)
		diResponse, diErr := t.r.diskImagesClient.Get(ctx, privatev1.DiskImagesGetRequest_builder{
			Id: diskImageKey,
		}.Build())
		if diErr != nil {
			return fmt.Errorf("failed to resolve disk image '%s': %w", diskImageKey, diErr)
		}
		diSpec := diResponse.GetObject().GetSpec()
		spec.Image = osacv1alpha1.ImageSpec{
			SourceType:   mapSourceType(diSpec.GetSourceType()),
			SourceRef:    diSpec.GetSourceRef(),
			SHA256Digest: diSpec.GetSha256Digest(),
		}
		spec.GuestOSFamily = mapGuestOSFamily(diSpec.GetGuestOsFamily())
	}
	if ciSpec.HasBootDisk() {
		spec.BootDisk = osacv1alpha1.DiskSpec{
			SizeGiB:     ciSpec.GetBootDisk().GetSizeGib(),
			StorageTier: ciSpec.GetBootDisk().GetStorageTier().GetName(),
		}
	}
	if disks := ciSpec.GetAdditionalDisks().GetItems(); len(disks) > 0 {
		operatorDisks := make([]osacv1alpha1.DiskSpec, 0, len(disks))
		for _, disk := range disks {
			operatorDisks = append(operatorDisks, osacv1alpha1.DiskSpec{
				SizeGiB:     disk.GetSizeGib(),
				StorageTier: disk.GetStorageTier().GetName(),
			})
		}
		spec.AdditionalDisks = operatorDisks
	}
	return nil
}

// ensureUserDataSecret creates a Kubernetes Secret containing the cloud-init user data
// provided via the fulfillment API. The Secret is owned by the ComputeInstance CR so that
// Kubernetes garbage collection handles cleanup automatically on deletion.
func (t *task) ensureUserDataSecret(ctx context.Context, owner *osacv1alpha1.ComputeInstance) error {
	// Secret-backed user data is delivered to the provisioning job as a
	// fulfillment Secret reference, so it is never fetched during reconciliation.
	// Only inline data is materialized into a hub Secret.
	source := t.computeInstance.GetSpec().GetUserDataSource()
	if !source.HasInline() {
		return nil
	}
	return controllers.EnsureUserDataSecret(ctx, controllers.UserDataSecretRequest{
		Client:     t.hubClient,
		Logger:     t.r.logger,
		Namespace:  t.hubNamespace,
		Name:       t.computeInstance.GetId() + userDataSecretSuffix,
		LabelKey:   labels.ComputeInstanceUuid,
		LabelValue: t.computeInstance.GetId(),
		Owner:      owner,
		Source:     source,
	})
}

func mapSourceType(st privatev1.SourceType) osacv1alpha1.ImageSourceType {
	switch st {
	case privatev1.SourceType_SOURCE_TYPE_REGISTRY:
		return osacv1alpha1.ImageSourceTypeRegistry
	case privatev1.SourceType_SOURCE_TYPE_HTTP_URL:
		return osacv1alpha1.ImageSourceTypeHTTPURL
	default:
		return osacv1alpha1.ImageSourceTypeRegistry
	}
}

func mapGuestOSFamily(gof privatev1.GuestOSFamily) string {
	switch gof {
	case privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS:
		return "windows"
	default:
		return "linux"
	}
}
