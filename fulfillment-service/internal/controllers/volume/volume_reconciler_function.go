/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package volume

//go:generate mockgen -destination=volumes_client_mock.go -package=volume github.com/osac-project/osac/proto/gen/osac/private/v1 VolumesClient
//go:generate mockgen -destination=hubs_client_mock.go -package=volume github.com/osac-project/osac/proto/gen/osac/private/v1 HubsClient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const objectPrefix = "vol-"

// requeueOwnerHubDelay is the retry delay used while the owning workload's
// hub cannot be resolved yet.
const requeueOwnerHubDelay = time.Second

// errOwnerScopeMismatch signals that a volume's owner belongs to another
// tenant or project. The condition is permanent, so the reconcile marks the
// volume FAILED instead of requeueing.
var errOwnerScopeMismatch = errors.New("volume owner belongs to a different tenant or project")

// FunctionBuilder contains the data and logic needed to build a function that
// reconciles volumes. It follows the same builder pattern as other reconciler
// functions (NATGateway, ComputeInstance, etc.).
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

// function holds long-lived clients shared across all reconcile invocations.
type function struct {
	logger                 *slog.Logger
	hubCache               controllers.HubCache
	volumesClient          privatev1.VolumesClient
	computeInstancesClient privatev1.ComputeInstancesClient
	hubsClient             privatev1.HubsClient
	maskCalculator         *masks.Calculator
}

// task carries per-reconciliation state for a single Volume object.
type task struct {
	r            *function
	volume       *privatev1.Volume
	hubId        string
	hubNamespace string
	hubClient    clnt.Client
}

// NewFunction creates a new builder for the volume reconciler function.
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

// Build uses the information stored in the builder to create a new volume
// reconciler function. The returned function maps fulfillment-service Volume
// proto objects to Volume CRs on a hub cluster.
func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.Volume], err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("connection is mandatory")
		return
	}
	if b.hubCache == nil {
		err = errors.New("hub cache is mandatory")
		return
	}

	object := &function{
		logger:                 b.logger,
		volumesClient:          privatev1.NewVolumesClient(b.connection),
		computeInstancesClient: privatev1.NewComputeInstancesClient(b.connection),
		hubsClient:             privatev1.NewHubsClient(b.connection),
		hubCache:               b.hubCache,
		maskCalculator:         masks.NewCalculator().Build(),
	}
	result = object.run
	return
}

// run is the ReconcilerFunction entry point. It clones the proto object before
// reconciling, then diffs before/after to compute a FieldMask for a targeted
// gRPC Update that avoids overwriting concurrent changes.
func (r *function) run(ctx context.Context, volume *privatev1.Volume) error {
	oldVolume := proto.Clone(volume).(*privatev1.Volume)
	t := task{
		r:      r,
		volume: volume,
	}
	var err error
	if volume.HasMetadata() && volume.GetMetadata().HasDeletionTimestamp() {
		err = t.delete(ctx)
	} else {
		err = t.update(ctx)
	}
	if err != nil {
		return err
	}
	updateMask := r.maskCalculator.Calculate(oldVolume, volume)
	if len(updateMask.GetPaths()) == 0 {
		return nil
	}

	_, err = r.volumesClient.Update(ctx, privatev1.VolumesUpdateRequest_builder{
		Object:     volume,
		UpdateMask: updateMask,
	}.Build())
	return err
}

// update handles the non-delete path: adds the controller finalizer, sets
// default state, validates the tenant, selects a hub, and creates or patches
// the Volume CR on the hub cluster.
func (t *task) update(ctx context.Context) error {
	if t.addFinalizer() {
		return nil
	}

	t.setDefaults()

	if err := t.validateTenant(); err != nil {
		t.setFailed(err)
		return nil
	}

	// For 0.4 only: ticket - OSAC-7670
	// CI disks are inventory while the playbook provisions their DataVolumes.
	// Remove this bypass when storage provisioning takes over those disks.
	inventory, err := computeinstance.IsComputeInstanceVolumeInventory(ctx,
		func(ctx context.Context, id string) (*privatev1.ComputeInstance, error) {
			if t.r.computeInstancesClient == nil {
				return nil, fmt.Errorf("ComputeInstances client is required for disk inventory proof")
			}
			response, err := t.r.computeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			return response.GetObject(), err
		}, t.volume)
	if err != nil {
		return err
	}
	if inventory {
		return nil
	}

	hubJustSelected := t.volume.GetStatus().GetHub() == ""
	if err := t.selectHub(ctx); err != nil {
		if errors.Is(err, errOwnerScopeMismatch) {
			t.setFailed(err)
			return nil
		}
		return err
	}
	t.volume.GetStatus().SetHub(t.hubId)
	if hubJustSelected {
		return nil
	}

	object, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}

	spec := t.buildSpec()

	if object == nil {
		target, err := t.resolveTarget(ctx)
		if err != nil {
			if errors.Is(err, errOwnerScopeMismatch) {
				t.setFailed(err)
				return nil
			}
			return err
		}
		spec.Target = target
		newObject := &osacv1alpha1.Volume{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:    t.hubNamespace,
				GenerateName: objectPrefix,
				Labels: map[string]string{
					labels.VolumeUuid: t.volume.GetId(),
				},
				Annotations: map[string]string{
					annotations.Tenant:  t.volume.GetMetadata().GetTenant(),
					annotations.Project: t.volume.GetMetadata().GetProject(),
				},
			},
			Spec: spec,
		}
		err = t.hubClient.Create(ctx, newObject)
		if err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		if err = t.stampStatus(ctx, newObject); err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		t.r.logger.DebugContext(
			ctx,
			"Created volume",
			slog.String("namespace", newObject.GetNamespace()),
			slog.String("name", newObject.GetName()),
		)
	} else {
		update := object.DeepCopy()
		if update.Annotations == nil {
			update.Annotations = make(map[string]string)
		}
		update.Annotations[annotations.Tenant] = t.volume.GetMetadata().GetTenant()
		update.Annotations[annotations.Project] = t.volume.GetMetadata().GetProject()
		update.Spec = spec
		// The CR target is immutable and no longer carried on the record: keep
		// the placement the CR was created with.
		update.Spec.Target = object.Spec.Target
		err = t.hubClient.Patch(ctx, update, clnt.MergeFrom(object))
		if err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		if err = t.stampStatus(ctx, update); err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		t.r.logger.DebugContext(
			ctx,
			"Updated volume",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	return nil
}

func (t *task) setDefaults() {
	if !t.volume.HasStatus() {
		t.volume.SetStatus(&privatev1.VolumeStatus{})
	}
	if t.volume.GetStatus().GetState() == privatev1.VolumeState_VOLUME_STATE_UNSPECIFIED {
		t.volume.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_PENDING)
		t.volume.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
}

func (t *task) validateTenant() error {
	if !t.volume.HasMetadata() || t.volume.GetMetadata().GetTenant() == "" {
		return errors.New("volume must have a tenant assigned")
	}
	return nil
}

// delete handles the deletion path: looks up the hub, finds the Volume CR,
// and deletes it. Removes the controller finalizer when the CR is gone or
// when the hub has been decommissioned.
func (t *task) delete(ctx context.Context) (err error) {
	t.hubId = t.volume.GetStatus().GetHub()
	if t.hubId == "" {
		t.removeFinalizer()
		return nil
	}
	err = t.getHub(ctx)
	if err != nil {
		if errors.Is(err, controllers.ErrHubNotFound) {
			controllers.RemoveFinalizerOnDecommissionedHub(ctx, t.r.logger, t.hubId, "volume_id", t.volume.GetId(), t.removeFinalizer)
			return nil
		}
		return
	}

	object, err := t.getKubeObject(ctx)
	if err != nil {
		return
	}
	if object == nil {
		t.r.logger.DebugContext(
			ctx,
			"Volume doesn't exist",
			slog.String("id", t.volume.GetId()),
		)
		t.removeFinalizer()
		return
	}

	if object.GetDeletionTimestamp() == nil {
		err = t.hubClient.Delete(ctx, object)
		if err != nil {
			return
		}
		t.r.logger.DebugContext(
			ctx,
			"Deleted volume",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		t.r.logger.DebugContext(
			ctx,
			"Volume is still being deleted, waiting for K8s finalizers",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	return controllers.RequeueAfterKubernetesDeletion("volume")
}

// selectHub assigns a hub to the volume. A volume whose owner is a
// ComputeInstance inherits the hub of the owning instance — its Volume CR is
// co-located with the owner's CR — and the reconcile fails closed while the
// owner's hub cannot be resolved; any hub supplied by the writer is ignored
// for such owners. For every other volume — an owner kind whose hub cannot
// be calculated, or no owner at all — a hub supplied by the writer is
// trusted; without one, the reconciler picks a hub randomly from the
// available hubs (same as ComputeInstance).
func (t *task) selectHub(ctx context.Context) error {
	t.hubId = t.volume.GetStatus().GetHub()
	if t.hubId == "" {
		if owner := t.volume.GetSpec().GetComputeInstance(); owner != nil {
			hubId, err := t.ownerHub(ctx, owner)
			if err != nil {
				return err
			}
			t.hubId = hubId
		} else if supplied := t.volume.GetSpec().GetSuppliedHub(); supplied != "" {
			t.hubId = supplied
		} else {
			response, err := t.r.hubsClient.List(ctx, privatev1.HubsListRequest_builder{}.Build())
			if err != nil {
				return err
			}
			if response == nil || len(response.Items) == 0 {
				return errors.New("no hubs available")
			}
			t.hubId = response.Items[rand.IntN(len(response.Items))].GetId()
		}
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

// ownerHub resolves the hub of the ComputeInstance that owns the volume. It
// returns a retryable error — the reconcile is requeued — when the owner
// cannot be fetched or has no hub assigned yet. An owner that belongs to a
// different tenant or project than the volume fails the reconcile
// permanently: the mismatch never resolves on retry.
func (t *task) ownerHub(ctx context.Context, owner *privatev1.ComputeInstanceLocalReference) (string, error) {
	if t.r.computeInstancesClient == nil {
		return "", fmt.Errorf("ComputeInstances client is required to resolve the owning workload %q", owner.GetId())
	}
	response, err := t.r.computeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
		Id: owner.GetId(),
	}.Build())
	if err != nil {
		return "", controllers.RequeueAfter(
			fmt.Errorf("failed to get the owning compute instance %q: %w", owner.GetId(), err),
			requeueOwnerHubDelay,
		)
	}
	instance := response.GetObject()
	if instance.GetMetadata().GetTenant() != t.volume.GetMetadata().GetTenant() ||
		instance.GetMetadata().GetProject() != t.volume.GetMetadata().GetProject() {
		return "", fmt.Errorf(
			"%w: owning compute instance %q belongs to tenant %q (project %q), but the volume belongs to tenant %q (project %q)",
			errOwnerScopeMismatch,
			owner.GetId(),
			instance.GetMetadata().GetTenant(), instance.GetMetadata().GetProject(),
			t.volume.GetMetadata().GetTenant(), t.volume.GetMetadata().GetProject(),
		)
	}
	hubId := instance.GetStatus().GetHub()
	if hubId == "" {
		return "", controllers.RequeueAfter(
			fmt.Errorf("owning compute instance %q has no hub assigned", owner.GetId()),
			requeueOwnerHubDelay,
		)
	}
	return hubId, nil
}

// resolveTarget calculates the provisioning target stamped on a new Volume
// CR. A volume owned by a ComputeInstance gets its placement from the owner's
// published per-disk placement map — the same owner record the hub came from
// — and the reconcile is requeued until the owner's flow publishes the
// entry for this volume's disk. An owned volume without a disk key fails the
// reconcile permanently: the condition cannot self-heal. Volumes with any
// other owner, or with no owner, carry no target: their placement channel is
// defined by their own owner-kind stories.
func (t *task) resolveTarget(ctx context.Context) (*osacv1alpha1.VolumeTarget, error) {
	owner := t.volume.GetSpec().GetComputeInstance()
	if owner == nil {
		return nil, nil
	}
	diskKey := t.volume.GetSpec().GetDiskKey()
	if !t.volume.GetSpec().HasDiskKey() || diskKey == "" {
		return nil, fmt.Errorf(
			"volume %s has a ComputeInstance owner but no disk key to resolve its placement",
			t.volume.GetId(),
		)
	}
	instance, err := t.getOwnerInstance(ctx, owner)
	if err != nil {
		return nil, err
	}
	for _, placement := range instance.GetStatus().GetVolumePlacements() {
		if placement.GetDiskKey() == diskKey {
			return protoTargetToCRD(placement), nil
		}
	}
	return nil, controllers.RequeueAfter(
		fmt.Errorf("owning compute instance %q has not published the placement of disk %q yet", owner.GetId(), diskKey),
		requeueOwnerHubDelay,
	)
}

// getOwnerInstance fetches the ComputeInstance that owns the volume and
// verifies it belongs to the same tenant and project: the owner reference is
// writer-supplied data, so a scope mismatch fails the reconcile permanently
// rather than trusting a foreign owner's placement.
func (t *task) getOwnerInstance(ctx context.Context, owner *privatev1.ComputeInstanceLocalReference) (*privatev1.ComputeInstance, error) {
	if t.r.computeInstancesClient == nil {
		return nil, fmt.Errorf("ComputeInstances client is required to resolve the owning workload %q", owner.GetId())
	}
	response, err := t.r.computeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
		Id: owner.GetId(),
	}.Build())
	if err != nil {
		return nil, controllers.RequeueAfter(
			fmt.Errorf("failed to get the owning compute instance %q: %w", owner.GetId(), err),
			requeueOwnerHubDelay,
		)
	}
	instance := response.GetObject()
	if instance.GetMetadata().GetTenant() != t.volume.GetMetadata().GetTenant() ||
		instance.GetMetadata().GetProject() != t.volume.GetMetadata().GetProject() {
		return nil, fmt.Errorf(
			"%w: owning compute instance %q belongs to tenant %q (project %q), but the volume belongs to tenant %q (project %q)",
			errOwnerScopeMismatch,
			owner.GetId(),
			instance.GetMetadata().GetTenant(), instance.GetMetadata().GetProject(),
			t.volume.GetMetadata().GetTenant(), t.volume.GetMetadata().GetProject(),
		)
	}
	return instance, nil
}

func (t *task) getHub(ctx context.Context) error {
	t.hubId = t.volume.GetStatus().GetHub()
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return err
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

// getKubeObject finds the Volume CR on the hub cluster by the UUID label.
// Returns nil if no CR exists yet (first reconcile).
func (t *task) getKubeObject(ctx context.Context) (result *osacv1alpha1.Volume, err error) {
	list := &osacv1alpha1.VolumeList{}
	err = t.hubClient.List(
		ctx, list,
		clnt.InNamespace(t.hubNamespace),
		clnt.MatchingLabels{
			labels.VolumeUuid: t.volume.GetId(),
		},
	)
	if err != nil {
		return
	}
	items := list.Items
	count := len(items)
	if count > 1 {
		err = fmt.Errorf(
			"expected at most one volume with identifier '%s' but found %d",
			t.volume.GetId(), count,
		)
		return
	}
	if count > 0 {
		result = &items[0]
	}
	return
}

func (t *task) addFinalizer() bool {
	if !t.volume.HasMetadata() {
		t.volume.SetMetadata(&privatev1.Metadata{})
	}
	list := t.volume.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.volume.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	if !t.volume.HasMetadata() {
		return
	}
	list := t.volume.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.volume.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) setFailed(err error) {
	if !t.volume.HasStatus() {
		t.volume.SetStatus(&privatev1.VolumeStatus{})
	}
	if t.volume.GetStatus().GetState() != privatev1.VolumeState_VOLUME_STATE_FAILED ||
		t.volume.GetStatus().GetStateTransitionTime() == nil {
		t.volume.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
	t.volume.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_FAILED)
	t.volume.GetStatus().SetMessage(err.Error())
}

// buildSpec maps the proto VolumeSpec to the osac-operator CRD VolumeSpec.
// Access mode is converted from the proto enum to the CRD typed string. The
// CR target is not mapped here: it is resolved from the owner's published
// placement when the CR is created, and carried over from the existing CR on
// updates.
func (t *task) buildSpec() osacv1alpha1.VolumeSpec {
	var topology *osacv1alpha1.VolumeTopology
	if source := t.volume.GetSpec().GetTopology(); source != nil {
		segments := make(map[string]string, len(source.GetSegments()))
		for key, value := range source.GetSegments() {
			segments[key] = value
		}
		topology = &osacv1alpha1.VolumeTopology{Segments: segments}
	}

	return osacv1alpha1.VolumeSpec{
		StorageTier:       t.volume.GetSpec().GetStorageTier(),
		SizeGiB:           t.volume.GetSpec().GetSizeGib(),
		AccessMode:        protoAccessModeToCRD(t.volume.GetSpec().GetAccessMode()),
		Topology:          topology,
		ComputeInstance:   protoComputeInstanceRefToCRD(t.volume.GetSpec().GetComputeInstance()),
		Cluster:           protoClusterRefToCRD(t.volume.GetSpec().GetCluster()),
		BareMetalInstance: protoBareMetalInstanceRefToCRD(t.volume.GetSpec().GetBaremetalInstance()),
		DiskImage:         protoDiskImageToCRD(t.volume.GetSpec().GetDiskImage()),
	}
}

// protoComputeInstanceRefToCRD converts the proto ComputeInstanceLocalReference to
// the CRD ComputeInstanceLocalReference, carrying the reference verbatim.
func protoComputeInstanceRefToCRD(source *privatev1.ComputeInstanceLocalReference) *osacv1alpha1.ComputeInstanceLocalReference {
	if source == nil {
		return nil
	}
	return &osacv1alpha1.ComputeInstanceLocalReference{
		ID:   source.GetId(),
		Name: source.GetName(),
	}
}

// protoClusterRefToCRD converts the proto ClusterLocalReference to the CRD
// ClusterLocalReference, carrying the reference verbatim.
func protoClusterRefToCRD(source *privatev1.ClusterLocalReference) *osacv1alpha1.ClusterLocalReference {
	if source == nil {
		return nil
	}
	return &osacv1alpha1.ClusterLocalReference{
		ID:   source.GetId(),
		Name: source.GetName(),
	}
}

// protoBareMetalInstanceRefToCRD converts the proto BareMetalInstanceLocalReference
// to the CRD BareMetalInstanceLocalReference, carrying the reference verbatim.
func protoBareMetalInstanceRefToCRD(source *privatev1.BareMetalInstanceLocalReference) *osacv1alpha1.BareMetalInstanceLocalReference {
	if source == nil {
		return nil
	}
	return &osacv1alpha1.BareMetalInstanceLocalReference{
		ID:   source.GetId(),
		Name: source.GetName(),
	}
}

// protoDiskImageToCRD converts the proto DiskImageReference to the CRD
// DiskImageReference, carrying the reference verbatim.
func protoDiskImageToCRD(source *privatev1.DiskImageReference) *osacv1alpha1.DiskImageReference {
	if source == nil {
		return nil
	}
	return &osacv1alpha1.DiskImageReference{
		ID:      source.GetId(),
		Name:    source.GetName(),
		Project: source.GetProject(),
		Shared:  source.GetShared(),
	}
}

// protoTargetToCRD converts a published ComputeInstance volume placement to
// the CRD VolumeTarget stamped on the Volume CR.
func protoTargetToCRD(source *privatev1.ComputeInstanceVolumePlacement) *osacv1alpha1.VolumeTarget {
	if source == nil {
		return nil
	}
	return &osacv1alpha1.VolumeTarget{
		DiskKey:        source.GetDiskKey(),
		Namespace:      source.GetNamespace(),
		DataVolumeName: source.GetDataVolumeName(),
	}
}

// protoAccessModeToCRD converts the proto VolumeAccessMode enum to the CRD
// VolumeAccessMode typed string.
func protoAccessModeToCRD(mode privatev1.VolumeAccessMode) osacv1alpha1.VolumeAccessMode {
	switch mode {
	case privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE:
		return osacv1alpha1.VolumeAccessModeReadWriteOnce
	case privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_ONLY_MANY:
		return osacv1alpha1.VolumeAccessModeReadOnlyMany
	case privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_MANY:
		return osacv1alpha1.VolumeAccessModeReadWriteMany
	case privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE_POD:
		return osacv1alpha1.VolumeAccessModeReadWriteOncePod
	default:
		return osacv1alpha1.VolumeAccessModeReadWriteOnce
	}
}

// statusStampMaxAttempts is the total number of Status().Update() attempts
// stampStatus makes before giving up and returning the error for a
// controller-runtime requeue.
const statusStampMaxAttempts = 4

// stampStatus ensures the resolved provider and protocol on the hub
// Volume CR match the values in the private Volume proto. It is called on both
// the create and patch-spec branches so that a stamp lost to a concurrent
// operator write (resourceVersion conflict) is recovered on the next reconcile.
// On conflict the method re-fetches the CR and retries, avoiding a full
// reconcile round-trip.
func (t *task) stampStatus(ctx context.Context, object *osacv1alpha1.Volume) error {
	provider := t.volume.GetStatus().GetProvider()
	protocol := protoProtocolToCRD(t.volume.GetStatus().GetProtocol())

	if provider == "" || protocol == "" {
		t.r.logger.WarnContext(ctx, "provider or protocol is empty in proto source, skipping status stamp (incomplete tier resolution)")
		return nil
	}

	if object.Status.Provider == provider && object.Status.Protocol == protocol {
		return nil
	}

	var lastErr error
	for attempt := range statusStampMaxAttempts {
		object.Status.Provider = provider
		object.Status.Protocol = protocol
		lastErr = t.hubClient.Status().Update(ctx, object)
		if lastErr == nil {
			return nil
		}
		if !apierrors.IsConflict(lastErr) {
			return lastErr
		}
		if attempt < statusStampMaxAttempts-1 {
			t.r.logger.DebugContext(ctx, "Status stamp conflict, retrying",
				slog.Int("attempt", attempt+1),
			)
			if err := t.hubClient.Get(ctx, clnt.ObjectKeyFromObject(object), object); err != nil {
				return err
			}
		}
	}
	return lastErr
}

// protoProtocolToCRD maps the resolved storage protocol from the private Volume
// status onto the CRD status protocol. An unspecified protocol maps to the empty
// value, which the operator treats as not-yet-resolved.
func protoProtocolToCRD(protocol privatev1.StorageProtocol) osacv1alpha1.VolumeProtocol {
	switch protocol {
	case privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS:
		return osacv1alpha1.VolumeProtocolNFS
	case privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK:
		return osacv1alpha1.VolumeProtocolBlock
	default:
		return ""
	}
}
