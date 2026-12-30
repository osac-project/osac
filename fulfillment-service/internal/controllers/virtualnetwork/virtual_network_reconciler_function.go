/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package virtualnetwork

//go:generate mockgen -destination=virtual_networks_client_mock.go -package=virtualnetwork github.com/osac-project/osac/proto/gen/osac/private/v1 VirtualNetworksClient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// objectPrefix is the prefix that will be used in the `generateName` field of the resources created in the hub.
const objectPrefix = "virtualnetwork-"

// retryDelay is the initial delay before retrying a reconciliation that failed with a transient error. The
// reconciler doubles it after each failed retry, up to one minute.
const retryDelay = time.Second

const hubResolutionRetryDelay = 2 * time.Second

// FunctionBuilder contains the data and logic needed to build a function that reconciles virtual networks.
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

type function struct {
	logger                *slog.Logger
	hubCache              controllers.HubCache
	virtualNetworksClient privatev1.VirtualNetworksClient
	networkingHubReader   controllers.NetworkingHubReader
	maskCalculator        *masks.Calculator
}

type task struct {
	r              *function
	virtualNetwork *privatev1.VirtualNetwork
	hubId          string
	hubNamespace   string
	hubClient      clnt.Client
}

// NewFunction creates a new builder that can then be used to create a new virtual network reconciler function.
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

// Build uses the information stored in the builder to create a new virtual network reconciler.
func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.VirtualNetwork], err error) {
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

	// Create the read-only canonical networking Hub reader. NetworkClass status is owned by the
	// NetworkClass reconciler; VirtualNetwork reconciliation only consumes the persisted binding.
	networkingHubReader, err := controllers.NewNetworkingHubReader().
		SetNetworkClassesClient(privatev1.NewNetworkClassesClient(b.connection)).
		SetHubCache(b.hubCache).
		Build()
	if err != nil {
		return nil, err
	}

	// Create and populate the object:
	object := &function{
		logger:                b.logger,
		virtualNetworksClient: privatev1.NewVirtualNetworksClient(b.connection),
		hubCache:              b.hubCache,
		networkingHubReader:   networkingHubReader,
		maskCalculator:        masks.NewCalculator().Build(),
	}
	result = object.run
	return
}

func (r *function) run(ctx context.Context, virtualNetwork *privatev1.VirtualNetwork) error {
	id := virtualNetwork.GetId()
	isDefault := virtualNetwork.GetMetadata().GetLabels()["osac.openshift.io/default"] == "true"
	r.logger.DebugContext(ctx, "VN run: started",
		slog.String("id", id),
		slog.String("tenant", virtualNetwork.GetMetadata().GetTenant()),
		slog.Bool("is_default", isDefault),
		slog.String("state", virtualNetwork.GetStatus().GetState().String()),
		slog.String("hub", virtualNetwork.GetStatus().GetHub()),
		slog.Any("finalizers", virtualNetwork.GetMetadata().GetFinalizers()),
	)

	oldVirtualNetwork := proto.Clone(virtualNetwork).(*privatev1.VirtualNetwork)
	t := task{r: r, virtualNetwork: virtualNetwork}
	var err error
	if virtualNetwork.HasMetadata() && virtualNetwork.GetMetadata().HasDeletionTimestamp() {
		err = t.delete(ctx)
	} else {
		err = t.update(ctx)
	}
	var hubResolutionRetryErr error
	if err != nil {
		handled, retry := controllers.HandleResourceNetworkingHubResolutionError(err, t.setPending, t.setFailed)
		if handled {
			if retry {
				hubResolutionRetryErr = err
			}
			err = nil
		}
	}
	if err != nil {
		r.logger.ErrorContext(ctx, "VN run: update/delete returned error",
			slog.String("id", id),
			slog.Bool("is_default", isDefault),
			slog.Any("error", err),
		)
		return err
	}

	updateMask := r.maskCalculator.Calculate(oldVirtualNetwork, virtualNetwork)
	if len(updateMask.GetPaths()) == 0 {
		r.logger.DebugContext(ctx, "VN run: completed (no changes to persist)",
			slog.String("id", id),
			slog.Bool("is_default", isDefault),
		)
		return hubResolutionRetryErr
	}

	r.logger.DebugContext(ctx, "VN run: calling virtualNetworksClient.Update",
		slog.String("id", id),
		slog.Bool("is_default", isDefault),
		slog.Any("mask_paths", updateMask.GetPaths()),
	)
	_, err = r.virtualNetworksClient.Update(ctx, privatev1.VirtualNetworksUpdateRequest_builder{
		Object:     virtualNetwork,
		UpdateMask: updateMask,
	}.Build())
	if err != nil {
		r.logger.ErrorContext(ctx, "VN run: virtualNetworksClient.Update failed",
			slog.String("id", id),
			slog.Bool("is_default", isDefault),
			slog.Any("error", err),
		)
	} else {
		r.logger.DebugContext(ctx, "VN run: completed",
			slog.String("id", id),
			slog.Bool("is_default", isDefault),
		)
	}
	if err != nil {
		return controllers.RequeueAfter(err, retryDelay)
	}
	return hubResolutionRetryErr
}

func (t *task) update(ctx context.Context) error {
	id := t.virtualNetwork.GetId()
	isDefault := t.virtualNetwork.GetMetadata().GetLabels()["osac.openshift.io/default"] == "true"

	// Pass 1: add finalizer.
	t.r.logger.DebugContext(ctx, "VN update: pass 1 — addFinalizer",
		slog.String("id", id), slog.Bool("is_default", isDefault))
	if t.addFinalizer() {
		t.r.logger.DebugContext(ctx, "VN update: pass 1 done — finalizer added, returning early",
			slog.String("id", id), slog.Bool("is_default", isDefault))
		return nil
	}
	t.r.logger.DebugContext(ctx, "VN update: pass 1 done — finalizer already present",
		slog.String("id", id), slog.Bool("is_default", isDefault))

	t.setDefaults()

	if err := t.validateTenant(); err != nil {
		return err
	}

	// Pass 2: select hub.
	t.r.logger.DebugContext(ctx, "VN update: pass 2 — selectHub",
		slog.String("id", id), slog.Bool("is_default", isDefault))
	if err := t.selectHub(ctx); err != nil {
		t.r.logger.ErrorContext(ctx, "VN update: pass 2 — selectHub failed",
			slog.String("id", id), slog.Bool("is_default", isDefault), slog.Any("error", err))
		return err
	}
	t.virtualNetwork.GetStatus().SetHub(t.hubId)
	t.r.logger.DebugContext(ctx, "VN update: pass 2 done — hub already set",
		slog.String("id", id), slog.Bool("is_default", isDefault), slog.String("hub", t.hubId))

	// Pass 3: create/update K8s CR.
	t.r.logger.DebugContext(ctx, "VN update: pass 3 — getKubeObject",
		slog.String("id", id), slog.Bool("is_default", isDefault),
		slog.String("hub_namespace", t.hubNamespace))
	object, err := t.getKubeObject(ctx)
	if err != nil {
		t.r.logger.ErrorContext(ctx, "VN update: pass 3 — getKubeObject failed",
			slog.String("id", id), slog.Bool("is_default", isDefault), slog.Any("error", err))
		return err
	}
	t.r.logger.DebugContext(ctx, "VN update: pass 3 — getKubeObject done",
		slog.String("id", id), slog.Bool("is_default", isDefault),
		slog.Bool("cr_exists", object != nil))

	spec := t.buildSpec()

	if object == nil {
		kubeObj := &osacv1alpha1.VirtualNetwork{
			Namespace:    t.hubNamespace,
			GenerateName: objectPrefix,
			Labels:       map[string]string{labels.VirtualNetworkUuid: id},
			Annotations:  map[string]string{annotations.Tenant: t.virtualNetwork.GetMetadata().GetTenant()},
			Spec:         spec,
		}
		t.r.logger.DebugContext(ctx, "VN update: pass 3 — calling hubClient.Create",
			slog.String("id", id), slog.Bool("is_default", isDefault),
			slog.String("hub_namespace", t.hubNamespace))
		err = t.hubClient.Create(ctx, kubeObj)
		if err != nil {
			t.r.logger.ErrorContext(ctx, "VN update: pass 3 — hubClient.Create failed",
				slog.String("id", id), slog.Bool("is_default", isDefault), slog.Any("error", err))
			return controllers.RequeueAfter(controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed), retryDelay)
		}
		t.r.logger.DebugContext(ctx, "VN update: pass 3 done — K8s CR created",
			slog.String("id", id), slog.Bool("is_default", isDefault),
			slog.String("namespace", kubeObj.GetNamespace()),
			slog.String("name", kubeObj.GetName()))
	} else {
		update := object.DeepCopy()
		// The role is immutable in the CR, and a CR created before the field existed keeps it unset.
		spec.InterfaceRole = object.Spec.InterfaceRole
		update.Spec = spec
		t.r.logger.DebugContext(ctx, "VN update: pass 3 — calling hubClient.Patch",
			slog.String("id", id), slog.Bool("is_default", isDefault))
		err = t.hubClient.Patch(ctx, update, clnt.MergeFrom(object))
		if err != nil {
			t.r.logger.ErrorContext(ctx, "VN update: pass 3 — hubClient.Patch failed",
				slog.String("id", id), slog.Bool("is_default", isDefault), slog.Any("error", err))
			return controllers.RequeueAfter(controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed), retryDelay)
		}
		t.r.logger.DebugContext(ctx, "VN update: pass 3 done — K8s CR patched",
			slog.String("id", id), slog.Bool("is_default", isDefault),
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()))
	}

	return err
}

func (t *task) setDefaults() {
	if !t.virtualNetwork.HasStatus() {
		t.virtualNetwork.SetStatus(&privatev1.VirtualNetworkStatus{})
	}
	if t.virtualNetwork.GetStatus().GetState() == privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_UNSPECIFIED {
		t.virtualNetwork.GetStatus().SetState(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING)
	}
}

func (t *task) validateTenant() error {
	if !t.virtualNetwork.HasMetadata() || t.virtualNetwork.GetMetadata().GetTenant() == "" {
		return errors.New("virtual network must have a tenant assigned")
	}
	return nil
}

func (t *task) delete(ctx context.Context) (err error) {
	// Do nothing if we don't know the hub yet:
	t.hubId = t.virtualNetwork.GetStatus().GetHub()
	if t.hubId == "" {
		// The CR may exist without status.hub when the controller restarted between its create and the hub
		// write, so look it up in the canonical hub.
		if selectErr := t.selectHub(ctx); selectErr != nil {
			if errors.Is(selectErr, controllers.ErrHubNotFound) || errors.Is(selectErr, controllers.ErrCanonicalHubNotFound) {
				controllers.RemoveFinalizerOnDecommissionedHub(ctx, t.r.logger, t.hubId, "virtual_network_id", t.virtualNetwork.GetId(), t.removeFinalizer)
				return nil
			}
			return selectErr
		}
	} else {
		err = t.getHub(ctx)
	}
	if err != nil {
		// Check if the hub has been decommissioned (deleted from database)
		if errors.Is(err, controllers.ErrHubNotFound) {
			controllers.RemoveFinalizerOnDecommissionedHub(ctx, t.r.logger, t.hubId, "virtual_network_id", t.virtualNetwork.GetId(), t.removeFinalizer)
			return nil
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
			"Virtual network doesn't exist",
			slog.String("id", t.virtualNetwork.GetId()),
		)
		t.removeFinalizer()
		return
	}

	// Initiate K8s deletion if not already in progress:
	if object.GetDeletionTimestamp() == nil {
		err = t.hubClient.Delete(ctx, object)
		if err != nil {
			err = controllers.RequeueAfter(err, retryDelay)
			return
		}
		t.r.logger.DebugContext(
			ctx,
			"Deleted virtual network",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		t.r.logger.DebugContext(
			ctx,
			"Virtual network is still being deleted, waiting for K8s finalizers",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	// Don't remove finalizer — K8s object still exists with finalizers being processed.
	return controllers.RequeueAfterKubernetesDeletion("virtual network")
}

func (t *task) selectHub(ctx context.Context) error {
	resolution, err := controllers.ResolveResourceNetworkingHub(
		ctx,
		t.r.networkingHubReader,
		t.virtualNetwork.GetStatus().GetHub(),
	)
	if err != nil {
		return controllers.RequeueAfter(err, hubResolutionRetryDelay)
	}
	t.hubId = resolution.HubID
	t.r.logger.DebugContext(
		ctx,
		"Resolved canonical networking hub",
		slog.String("id", t.hubId),
	)
	t.hubNamespace = resolution.Namespace
	t.hubClient = resolution.Client
	return nil
}

func (t *task) getHub(ctx context.Context) error {
	t.hubId = t.virtualNetwork.GetStatus().GetHub()
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return controllers.RequeueAfter(err, retryDelay)
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

func (t *task) getKubeObject(ctx context.Context) (result *osacv1alpha1.VirtualNetwork, err error) {
	list := &osacv1alpha1.VirtualNetworkList{}
	err = t.hubClient.List(
		ctx, list,
		clnt.InNamespace(t.hubNamespace),
		clnt.MatchingLabels{
			labels.VirtualNetworkUuid: t.virtualNetwork.GetId(),
		},
	)
	if err != nil {
		err = controllers.RequeueAfter(err, retryDelay)
		return
	}
	items := list.Items
	count := len(items)
	if count > 1 {
		err = fmt.Errorf(
			"expected at most one virtual network with identifier '%s' but found %d",
			t.virtualNetwork.GetId(), count,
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
	if !t.virtualNetwork.HasMetadata() {
		t.virtualNetwork.SetMetadata(&privatev1.Metadata{})
	}
	list := t.virtualNetwork.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.virtualNetwork.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	if !t.virtualNetwork.HasMetadata() {
		return
	}
	list := t.virtualNetwork.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.virtualNetwork.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) setFailed(err error) {
	if !t.virtualNetwork.HasStatus() {
		t.virtualNetwork.SetStatus(&privatev1.VirtualNetworkStatus{})
	}
	t.virtualNetwork.GetStatus().SetState(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED)
	t.virtualNetwork.GetStatus().SetMessage(err.Error())
}

func (t *task) setPending(err error) {
	if !t.virtualNetwork.HasStatus() {
		t.virtualNetwork.SetStatus(&privatev1.VirtualNetworkStatus{})
	}
	t.virtualNetwork.GetStatus().SetState(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING)
	t.virtualNetwork.GetStatus().SetMessage(err.Error())
}

// buildSpec constructs the spec for the Kubernetes VirtualNetwork object based on the
// virtual network from the database.
func (t *task) buildSpec() osacv1alpha1.VirtualNetworkSpec {
	spec := osacv1alpha1.VirtualNetworkSpec{
		InterfaceRole: osacv1alpha1.InterfaceRolePrimary,
	}
	if t.virtualNetwork.GetSpec().GetInterfaceRole() ==
		privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY {
		spec.InterfaceRole = osacv1alpha1.InterfaceRoleSecondary
	}

	// Add IPv4 CIDR if present:
	if t.virtualNetwork.GetSpec().HasIpv4Cidr() {
		spec.IPv4CIDR = t.virtualNetwork.GetSpec().GetIpv4Cidr()
	}

	return spec
}
