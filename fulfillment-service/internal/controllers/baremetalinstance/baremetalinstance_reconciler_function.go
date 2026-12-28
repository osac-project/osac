/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalinstance

//go:generate mockgen -destination=bare_metal_instances_client_mock.go -package=baremetalinstance github.com/osac-project/osac/proto/gen/osac/private/v1 BareMetalInstancesClient
//go:generate mockgen -destination=fabric_domains_client_mock.go -package=baremetalinstance github.com/osac-project/osac/proto/gen/osac/private/v1 FabricDomainsClient
//go:generate mockgen -destination=secrets_client_mock.go -package=baremetalinstance github.com/osac-project/osac/proto/gen/osac/private/v1 SecretsClient
//go:generate mockgen -destination=disk_images_client_mock.go -package=baremetalinstance github.com/osac-project/osac/proto/gen/osac/private/v1 DiskImagesClient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const objectPrefix = "bmi-"

const userDataSecretSuffix = controllers.UserDataSecretSuffix

// Curated tenant-facing condition messages.
const (
	messageProvisioned                 = "Infrastructure has been allocated and provisioned."
	messageReady                       = "The instance is ready."
	messageStepHostAllocation          = "Host allocation is in progress."
	messageStepProvisioning            = "OS provisioning is in progress."
	messageStepProvisioningRetrying    = "Provisioning is retrying after an unsuccessful attempt."
	messageStepNetworkSetupAttachment  = "Network attachment is in progress."
	messageStepNetworkSetupHandoff     = "Network handoff is in progress."
	messageStepNetworkSetupIPDiscovery = "IP address discovery is in progress."
	messageStepReadyPowerSync          = "Power synchronization is in progress."
	messageNetworkSetupProgressing     = "Network setup is in progress."
	messageNetworkSetupComplete        = "Network setup is complete."
	messageNetworkSetupFailed          = "Network setup did not complete."
	messageNetworkHandoffFailed        = "Network handoff did not complete."
	messageNetworkCleanupProgressing   = "Network cleanup is in progress."
	messageNetworkCleanupFailed        = "Network cleanup did not complete."
	messageNetworkingDisabled          = "Provider networking is disabled; this operation was skipped."

	// Curated failure messages — exact strings, one per FailureClassification.
	messageFailureNoMatchingHosts       = "No bare metal host matched the requested profile."
	messageFailureHostAllocation        = "Host allocation failed."
	messageFailureSecureBootEnforcement = "The provider cannot satisfy the requested Secure Boot policy."
	messageFailureImageUnsupported      = "The selected disk image is not compatible with the requested instance type."
	messageFailureProvisionJob          = "OS installation and configuration did not complete; the provisioning job failed."
	messageFailureNetworkAttachment     = "Network attachment did not complete."
	messageFailureNetworkHandoff        = "Network handoff (reboot) did not complete."
	messageFailureIPDiscovery           = "IP address discovery did not complete."
	messageFailureReadyTimeout          = "The instance did not reach its powered-on ready state."

	// Controller-side failures that never reach the operator's lifecycle.
	messageFailureSSHKey   = "The registered SSH-key Secret could not be resolved."
	messageFailureUserData = "The user-data Secret could not be resolved."
)

// FunctionBuilder contains the data and logic needed to build a function that reconciles bare metal instances.
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

type function struct {
	logger                           *slog.Logger
	hubCache                         controllers.HubCache
	networkingHubReader              controllers.NetworkingHubReader
	networkingCleanup                controllers.WorkloadNetworkingCleanup
	bareMetalInstancesClient         privatev1.BareMetalInstancesClient
	fabricDomainsClient              privatev1.FabricDomainsClient
	bareMetalInstanceTypesClient     privatev1.BareMetalInstanceTypesClient
	bareMetalInstanceTemplatesClient privatev1.BareMetalInstanceTemplatesClient
	hubsClient                       privatev1.HubsClient
	secretsClient                    privatev1.SecretsClient
	diskImagesClient                 privatev1.DiskImagesClient
	maskCalculator                   *masks.Calculator
}

type task struct {
	r                  *function
	bareMetalInstance  *privatev1.BareMetalInstance
	sshPublicKey       string
	hubId              string
	hubNamespace       string
	hubClient          clnt.Client
	userDataSecretName string
}

// NewFunction creates a new builder that can then be used to create a new bare metal instance reconciler function.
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

// Build uses the information stored in the builder to create a new bare metal instance reconciler.
func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.BareMetalInstance], err error) {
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

	object := &function{
		logger:                           b.logger,
		networkingCleanup:                controllers.NewWorkloadNetworkingCleanup(b.connection),
		bareMetalInstancesClient:         privatev1.NewBareMetalInstancesClient(b.connection),
		fabricDomainsClient:              privatev1.NewFabricDomainsClient(b.connection),
		bareMetalInstanceTypesClient:     privatev1.NewBareMetalInstanceTypesClient(b.connection),
		bareMetalInstanceTemplatesClient: privatev1.NewBareMetalInstanceTemplatesClient(b.connection),
		hubsClient:                       privatev1.NewHubsClient(b.connection),
		secretsClient:                    privatev1.NewSecretsClient(b.connection),
		diskImagesClient:                 privatev1.NewDiskImagesClient(b.connection),
		hubCache:                         b.hubCache,
		maskCalculator:                   masks.NewCalculator().Build(),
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

func (r *function) run(ctx context.Context, bareMetalInstance *privatev1.BareMetalInstance) error {
	oldBareMetalInstance := proto.Clone(bareMetalInstance).(*privatev1.BareMetalInstance)
	t := task{
		r:                 r,
		bareMetalInstance: bareMetalInstance,
	}
	var err error
	if bareMetalInstance.HasMetadata() && bareMetalInstance.GetMetadata().HasDeletionTimestamp() {
		err = t.delete(ctx)
	} else {
		err = t.update(ctx)
	}
	var reconcileRetryErr error
	if secretErr, ok := errors.AsType[*controllers.SSHKeyResolutionError](err); ok {
		if !secretErr.Permanent() {
			// Retryable lookup failure: keep the prior status and wrap the error
			// so the shared reconciler schedules a bounded retry with backoff.
			return controllers.RequeueAfter(err, controllers.SSHKeyResolutionRetryDelay)
		}
		t.setSecretResolutionFailed(oldBareMetalInstance, secretErr.Reason, messageFailureSSHKey)
	} else if userDataErr, ok := errors.AsType[*controllers.UserDataResolutionError](err); ok {
		if !userDataErr.Permanent() {
			// Retryable lookup failure: keep the prior status and wrap the error
			// so the shared reconciler schedules a bounded retry with backoff.
			return controllers.RequeueAfter(err, controllers.UserDataResolutionRetryDelay)
		}
		t.setSecretResolutionFailed(oldBareMetalInstance, userDataErr.Reason, messageFailureUserData)
	} else if err != nil {
		handled, retry := controllers.HandleResourceNetworkingHubResolutionError(err, t.setPending, t.setFailed)
		if !handled {
			if !controllers.IsRequeueable(err) {
				return err
			}
			reconcileRetryErr = err
		} else if retry {
			reconcileRetryErr = err
		}
	}
	updateMask := r.maskCalculator.Calculate(oldBareMetalInstance, bareMetalInstance)

	_, err = r.bareMetalInstancesClient.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
		Object:     bareMetalInstance,
		UpdateMask: updateMask,
	}.Build())
	if err != nil {
		return err
	}
	return reconcileRetryErr
}

func (t *task) update(ctx context.Context) error {
	if t.addFinalizer() {
		return nil
	}

	t.setDefaults()

	if err := t.validateTenant(); err != nil {
		return err
	}

	if err := t.selectHub(ctx); err != nil {
		return err
	}

	t.bareMetalInstance.GetStatus().SetHub(t.hubId)

	object, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	existingObject := object != nil
	if err := t.resolveSSHKey(ctx, object); err != nil {
		return fmt.Errorf("failed to resolve ssh key: %w", err)
	}

	source := t.bareMetalInstance.GetSpec().GetUserDataSource()
	if source.WhichSource() != privatev1.UserDataSource_Source_not_set_case {
		t.userDataSecretName = fmt.Sprintf("%s%s", t.bareMetalInstance.GetId(), userDataSecretSuffix)
	}

	if object == nil {
		object = &bmfov1alpha1.BareMetalInstance{
			Namespace: t.hubNamespace,
			Name:      fmt.Sprintf("%s%s", objectPrefix, t.bareMetalInstance.GetId()),
		}
	}
	storedNetworkAttachments := slices.Clone(object.Spec.NetworkAttachments)

	result, err := controllerutil.CreateOrPatch(ctx, t.hubClient, object, func() error {
		if err := t.mutateBMI(ctx, object); err != nil {
			return err
		}
		if existingObject {
			if !equalNetworkAttachments(storedNetworkAttachments, object.Spec.NetworkAttachments) {
				t.r.logger.WarnContext(ctx, "Private and stored network attachments differ; preserving stored network attachments on existing BareMetalInstance",
					slog.String("namespace", object.GetNamespace()), slog.String("name", object.GetName()))
			}
			object.Spec.NetworkAttachments = storedNetworkAttachments
		}
		return nil
	})
	if err != nil {
		return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
	}
	t.r.logger.DebugContext(
		ctx,
		fmt.Sprintf("%s bare metal instance", result),
		slog.String("namespace", object.GetNamespace()),
		slog.String("name", object.GetName()),
	)

	t.syncStatus(object)

	if err := t.ensureUserDataSecret(ctx, object); err != nil {
		return err
	}

	return nil
}

func materializedBareMetalSSHKey(object *bmfov1alpha1.BareMetalInstance) string {
	if object == nil || object.Spec.TemplateParameters == "" {
		return ""
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(object.Spec.TemplateParameters), &params); err != nil {
		return ""
	}
	value, _ := params["sshPublicKey"].(string)
	return value
}

func (t *task) resolveSSHKey(ctx context.Context, object *bmfov1alpha1.BareMetalInstance) error {
	ref := t.bareMetalInstance.GetSpec().GetSshKey()
	if ref == nil {
		t.sshPublicKey = ""
		return nil
	}
	if materialized := materializedBareMetalSSHKey(object); materialized != "" {
		t.sshPublicKey = materialized
		return nil
	}
	key, err := controllers.ResolveSSHKey(ctx, t.r.secretsClient, ref,
		t.bareMetalInstance.GetMetadata().GetTenant())
	if err != nil {
		return err
	}
	t.sshPublicKey = key
	return nil
}

func (t *task) setDefaults() {
	if !t.bareMetalInstance.HasStatus() {
		t.bareMetalInstance.SetStatus(&privatev1.BareMetalInstanceStatus{})
	}
	if t.bareMetalInstance.GetStatus().GetState() == privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_UNSPECIFIED {
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING, nil)
	}
	for value := range privatev1.BareMetalInstanceConditionType_name {
		if value != 0 {
			t.setConditionDefaults(privatev1.BareMetalInstanceConditionType(value))
		}
	}
}

func (t *task) setConditionDefaults(value privatev1.BareMetalInstanceConditionType) {
	exists := false
	for _, current := range t.bareMetalInstance.GetStatus().GetConditions() {
		if current.GetType() == value {
			exists = true
			break
		}
	}
	if !exists {
		t.updateCondition(value, privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
	}
}

func (t *task) validateTenant() error {
	if !t.bareMetalInstance.HasMetadata() || t.bareMetalInstance.GetMetadata().GetTenant() == "" {
		return errors.New("BareMetalInstance must have a tenant assigned")
	}
	return nil
}

func (t *task) delete(ctx context.Context) (err error) {
	// Do nothing if we don't know the hub yet:
	t.hubId = t.bareMetalInstance.GetStatus().GetHub()
	if t.hubId == "" {
		if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.bareMetalInstance.GetId()); err != nil {
			return err
		}
		t.removeFinalizer()
		return nil
	}

	err = t.getHub(ctx)
	if err != nil {
		if errors.Is(err, controllers.ErrHubNotFound) {
			if err = t.rejectDeleteIfProjectedHostReferenced(ctx); err != nil {
				return controllers.RequeueAfter(err, time.Second)
			}
			t.setDeleting()
			if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.bareMetalInstance.GetId()); err != nil {
				return err
			}
			controllers.RemoveFinalizerOnDecommissionedHub(ctx, t.r.logger, t.hubId, "bare_metal_instance_id", t.bareMetalInstance.GetId(), t.removeFinalizer)
			return nil
		}
		return
	}

	object, err := t.getKubeObject(ctx)
	if err != nil {
		return
	}
	if object == nil {
		if err = t.rejectDeleteIfProjectedHostReferenced(ctx); err != nil {
			return controllers.RequeueAfter(err, time.Second)
		}
		t.setDeleting()
		t.r.logger.DebugContext(
			ctx,
			"Bare metal instance doesn't exist",
			slog.String("id", t.bareMetalInstance.GetId()),
		)
		if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.bareMetalInstance.GetId()); err != nil {
			return err
		}
		t.removeFinalizer()
		return
	}
	t.syncNetworkReady(object)
	// Recheck the live CR host before DELETING. The API already rejects deletes
	// when the host is projected; this covers the race where delete is accepted
	// before status projection catches up. Stay out of DELETING while a
	// FabricDomain still lists the host so the tenant can delete the
	// FabricDomain and retry without a billing DELETING state. BMF assigns
	// ExternalHostName once and does not reassign after failure.
	if err = t.rejectDeleteIfFabricDomainReferencesHost(ctx, object); err != nil {
		return controllers.RequeueAfter(err, time.Second)
	}
	t.setDeleting()
	if err = controllers.ReconcileWorkloadNetworkingCleanup(ctx, t.r.networkingCleanup, t.bareMetalInstance.GetId()); err != nil {
		return err
	}
	if object.GetDeletionTimestamp() == nil {
		// Fence an empty-to-assigned host update that races with the check above.
		resourceVersion := object.GetResourceVersion()
		err = t.hubClient.Delete(ctx, object, clnt.Preconditions{
			ResourceVersion: &resourceVersion,
		})
		if err != nil {
			// k8s Conflict is not a gRPC Aborted conflict; wrap so the reconciler
			// schedules a retry instead of waiting for sync/watch alone.
			if apierrors.IsConflict(err) {
				return controllers.RequeueAtInterval(err, time.Second)
			}
			return
		}
		t.r.logger.DebugContext(
			ctx,
			"Deleted bare metal instance",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		t.r.logger.DebugContext(
			ctx,
			"Bare metal instance is still being deleted, waiting for K8s finalizers",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	// Kubernetes deletion is asynchronous, and the fulfillment event stream does
	// not observe the BMFO object's finalizer progress. Keep this BMI queued until
	// getKubeObject reports that the BMFO object is gone, then remove the
	// fulfillment finalizer on the next reconciliation.
	return controllers.RequeueAfterKubernetesDeletion("bare metal instance")
}

// rejectDeleteIfFabricDomainReferencesHost checks the live host before deleting
// the operator object. The API already rejects deletes for projected hosts.
func (t *task) rejectDeleteIfFabricDomainReferencesHost(
	ctx context.Context, object *bmfov1alpha1.BareMetalInstance,
) error {
	host := object.Spec.ExternalHostName
	if host == "" {
		return nil
	}
	if err := t.rejectDeleteIfHostReferenced(ctx, host); err != nil {
		// Project the live host so a retry hits the API guard immediately.
		t.bareMetalInstance.GetStatus().SetExternalHostName(host)
		return err
	}
	return nil
}

func (t *task) rejectDeleteIfProjectedHostReferenced(ctx context.Context) error {
	host := t.bareMetalInstance.GetStatus().GetExternalHostName()
	if host == "" {
		return nil
	}
	return t.rejectDeleteIfHostReferenced(ctx, host)
}

func (t *task) rejectDeleteIfHostReferenced(ctx context.Context, host string) error {
	metadata := t.bareMetalInstance.GetMetadata()
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.project == %q && %q in this.spec.servers",
		metadata.GetTenant(), metadata.GetProject(), host)
	limit := int32(1)
	response, err := t.r.fabricDomainsClient.List(ctx, privatev1.FabricDomainsListRequest_builder{
		Filter: &filter,
		Limit:  &limit,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to check FabricDomain references for BareMetalInstance %q: %w",
			t.bareMetalInstance.GetId(), err)
	}
	if len(response.GetItems()) == 0 {
		return nil
	}
	message := fmt.Sprintf("Deletion is waiting for FabricDomain %q to release the host.",
		response.GetItems()[0].GetId())
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "FabricDomainReference", message)
	return errors.New(message)
}

func (t *task) selectHub(ctx context.Context) error {
	t.hubId = t.bareMetalInstance.GetStatus().GetHub()
	if len(t.bareMetalInstance.GetSpec().GetNetworkAttachments()) > 0 {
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
	t.hubId = t.bareMetalInstance.GetStatus().GetHub()
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return err
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

func (t *task) getKubeObject(ctx context.Context) (result *bmfov1alpha1.BareMetalInstance, err error) {
	list := &bmfov1alpha1.BareMetalInstanceList{}
	err = t.hubClient.List(
		ctx, list,
		clnt.InNamespace(t.hubNamespace),
		clnt.MatchingLabels{
			labels.BareMetalInstanceUuid: t.bareMetalInstance.GetId(),
		},
	)
	if err != nil {
		return
	}
	items := list.Items
	count := len(items)
	if count > 1 {
		err = fmt.Errorf(
			"expected at most one bare metal instance with identifier '%s' but found %d",
			t.bareMetalInstance.GetId(), count,
		)
		return
	}
	if count > 0 {
		result = &items[0]
	}
	return
}

func (t *task) addFinalizer() bool {
	if !t.bareMetalInstance.HasMetadata() {
		t.bareMetalInstance.SetMetadata(&privatev1.Metadata{})
	}
	list := t.bareMetalInstance.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.bareMetalInstance.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	if !t.bareMetalInstance.HasMetadata() {
		return
	}
	list := t.bareMetalInstance.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.bareMetalInstance.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) setDeleting() {
	t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING, nil)
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")

	// Provisioning progress is no longer active after deletion is accepted.
	// Preserve successful and terminal outcomes, but do not present an in-flight
	// provisioning stage while deprovisioning keeps the record in DELETING.
	for _, condition := range t.bareMetalInstance.GetStatus().GetConditions() {
		if condition.GetType() != privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED ||
			condition.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE {
			continue
		}
		switch condition.GetReason() {
		case string(bmfov1alpha1.StageHostAllocation),
			string(bmfov1alpha1.StageProvisioning),
			string(bmfov1alpha1.StageNetworkSetup):
			t.updateCondition(condition.GetType(), condition.GetStatus(), "", "")
		}
		return
	}
}

func (t *task) setFailed(err error) {
	if !t.bareMetalInstance.HasStatus() {
		t.bareMetalInstance.SetStatus(&privatev1.BareMetalInstanceStatus{})
	}
	t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED, nil)
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ValidationFailed",
		err.Error(),
	)
}

func (t *task) setPending(err error) {
	if !t.bareMetalInstance.HasStatus() {
		t.bareMetalInstance.SetStatus(&privatev1.BareMetalInstanceStatus{})
	}
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ResourcesUnavailable",
		err.Error(),
	)
}

// setSecretResolutionFailed discards the partial changes of a failed pass and
// persists only the terminal failure status. It is shared by the SSH-key and
// user-data resolution paths.
func (t *task) setSecretResolutionFailed(old *privatev1.BareMetalInstance, reason, message string) {
	proto.Reset(t.bareMetalInstance)
	proto.Merge(t.bareMetalInstance, old)
	t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED, nil)
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		reason, message)
	t.updateCondition(
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
}

func (t *task) updateCondition(conditionType privatev1.BareMetalInstanceConditionType, status privatev1.ConditionStatus,
	reason string, message string) {
	t.setCondition(conditionType, status, reason, message, nil)
}

// mirrorCondition projects an operator condition, keeping the source transition
// time when it is the newest observation of that condition.
func (t *task) mirrorCondition(
	conditionType privatev1.BareMetalInstanceConditionType, source *metav1.Condition,
) {
	if source == nil {
		return
	}
	t.setCondition(conditionType, mapConditionStatus(source.Status), source.Reason,
		sanitizeConditionMessage(bmfov1alpha1.BareMetalInstanceConditionType(source.Type), source.Status),
		&source.LastTransitionTime)
}

// setCondition sets a condition. The transition time is preserved while the
// status is unchanged; when the status changes it is taken from the reporting
// source if one is given, otherwise from the current time.
func (t *task) setCondition(conditionType privatev1.BareMetalInstanceConditionType,
	status privatev1.ConditionStatus, reason string, message string, source *metav1.Time) {
	conditions := t.bareMetalInstance.GetStatus().GetConditions()
	for i, condition := range conditions {
		if condition.GetType() == conditionType {
			transition := condition.GetLastTransitionTime()
			if condition.GetStatus() != status {
				transition = transitionTimestamp(source)
			} else {
				// A re-provisioned instance can move the source condition
				// True -> False -> True between syncs; the newest observation
				// stays authoritative even when the mirrored status is unchanged.
				transition = latestTransition(transition, source)
			}
			conditions[i] = privatev1.BareMetalInstanceCondition_builder{
				Type:               conditionType,
				Status:             status,
				Reason:             &reason,
				Message:            &message,
				LastTransitionTime: transition,
			}.Build()
			t.bareMetalInstance.GetStatus().SetConditions(conditions)
			return
		}
	}
	conditions = append(conditions, privatev1.BareMetalInstanceCondition_builder{
		Type:               conditionType,
		Status:             status,
		Reason:             &reason,
		Message:            &message,
		LastTransitionTime: transitionTimestamp(source),
	}.Build())
	t.bareMetalInstance.GetStatus().SetConditions(conditions)
}

// latestTransition returns the newest of two observation times, falling back to
// the current time when neither is available.
func latestTransition(current *timestamppb.Timestamp, source *metav1.Time) *timestamppb.Timestamp {
	var latest time.Time
	if current != nil && current.IsValid() {
		latest = current.AsTime()
	}
	if source != nil && !source.IsZero() && source.After(latest) {
		return transitionTimestamp(source)
	}
	if latest.IsZero() {
		return transitionTimestamp(nil)
	}
	return current
}

func transitionTimestamp(source *metav1.Time) *timestamppb.Timestamp {
	if source != nil && !source.IsZero() {
		return timestamppb.New(source.Time)
	}
	return controllers.NowTruncated()
}

func (t *task) removeCondition(conditionType privatev1.BareMetalInstanceConditionType) {
	conditions := t.bareMetalInstance.GetStatus().GetConditions()
	filtered := make([]*privatev1.BareMetalInstanceCondition, 0, len(conditions))
	for _, condition := range conditions {
		if condition.GetType() != conditionType {
			filtered = append(filtered, condition)
		}
	}
	if len(filtered) != len(conditions) {
		t.bareMetalInstance.GetStatus().SetConditions(filtered)
	}
}

func (t *task) syncStatus(object *bmfov1alpha1.BareMetalInstance) {
	if object == nil {
		return
	}
	if object.Status.SecureBootRequested == nil {
		t.bareMetalInstance.GetStatus().ClearSecureBootRequested()
	} else {
		t.bareMetalInstance.GetStatus().SetSecureBootRequested(*object.Status.SecureBootRequested)
	}
	// BMF assigns ExternalHostName once. Project it when present; keep the last
	// value if the CR briefly reports empty during allocation.
	if object.Spec.ExternalHostName != "" {
		t.bareMetalInstance.GetStatus().SetExternalHostName(object.Spec.ExternalHostName)
	}

	powerSynced := object.GetStatusCondition(bmfov1alpha1.HostConditionPowerSynced)

	t.syncState(object, powerSynced)

	// Derive PROVISIONED and READY from the operator's lifecycle conditions. The
	// Deleting phase is guarded: conditions may still indicate a ready instance, but
	// provisioning progress is not meaningful while the instance is being deleted.
	deleting := object.Status.Phase == bmfov1alpha1.BareMetalInstancePhaseDeleting ||
		object.GetDeletionTimestamp() != nil
	if !deleting {
		progress := bmfov1alpha1.DeriveProvisioningProgress(object.Status.Conditions)
		switch progress.State {
		case bmfov1alpha1.StateInProgress:
			stage := progress.Step.Stage()
			message := stepMessage(progress.Step)
			if progress.Retrying {
				message = messageStepProvisioningRetrying
			}
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				string(stage), message)
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
		case bmfov1alpha1.StateProvisioned:
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				string(bmfov1alpha1.StateProvisioned), messageProvisioned)
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				string(bmfov1alpha1.StageReady), stepMessage(bmfov1alpha1.StepReadyPowerSync))
		case bmfov1alpha1.StateReady:
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				string(bmfov1alpha1.StateProvisioned), messageProvisioned)
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
				privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				string(bmfov1alpha1.StateReady), messageReady)
		case bmfov1alpha1.StateFailed:
			if progress.Step == bmfov1alpha1.StepReadyPowerSync {
				// Ready-axis failure: provisioning completed; the host did not reach its
				// desired power state. PROVISIONED stays True; READY carries the failure.
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					string(bmfov1alpha1.StateProvisioned), messageProvisioned)
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					string(progress.Failure), failureMessage(progress.Failure))
			} else {
				// Provisioning-axis failure. PROVISIONED carries the failure reason;
				// READY is False (provisioning never completed).
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					string(progress.Failure), failureMessage(progress.Failure))
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
			}
		}
	} else {
		t.updateCondition(
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
	}

	t.syncNetworkReady(object)
	t.syncNetworkStageTimes(object)

	protoStatuses := make([]*privatev1.BareMetalNetworkAttachmentStatus, 0, len(object.Status.NetworkAttachmentStatuses))
	for _, nas := range object.Status.NetworkAttachmentStatuses {
		protoStatuses = append(protoStatuses, privatev1.BareMetalNetworkAttachmentStatus_builder{
			Interface:  nas.Interface,
			SubnetRef:  nas.SubnetRef,
			IpAddress:  nas.IPAddress,
			Primary:    nas.Primary,
			MacAddress: strings.ToLower(nas.MACAddress),
		}.Build())
	}
	t.bareMetalInstance.GetStatus().SetNetworkAttachmentStatuses(protoStatuses)

	if hw := object.Status.Hardware; hw != nil {
		protoNICs := make([]*privatev1.BareMetalNICStatus, 0, len(hw.NICs))
		for _, n := range hw.NICs {
			protoNICs = append(protoNICs, privatev1.BareMetalNICStatus_builder{
				Mac: strings.ToLower(n.MAC),
			}.Build())
		}
		t.bareMetalInstance.GetStatus().SetHardware(privatev1.BareMetalHardware_builder{
			Nics: protoNICs,
		}.Build())
	} else {
		t.bareMetalInstance.GetStatus().ClearHardware()
	}

	restartPending := t.bareMetalInstance.GetSpec().GetRestartTrigger() != t.bareMetalInstance.GetStatus().GetRestartTrigger()

	for _, cond := range object.Status.Conditions {
		condType := bmfov1alpha1.BareMetalInstanceConditionType(cond.Type)

		switch condType {
		case bmfov1alpha1.HostConditionProvisionTemplateComplete:
			t.mirrorCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED, &cond)
		case bmfov1alpha1.HostConditionPowerSynced:
			if !restartPending {
				continue
			}
			if cond.Status == metav1.ConditionFalse && cond.Reason == bmfov1alpha1.HostConditionReasonProgressing {
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE, cond.Reason, "Restart in progress")
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
			} else if cond.Status == metav1.ConditionFalse {
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE, "PowerSyncFailed", "Restart failed")
				t.updateCondition(
					privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
			} else if cond.Status == metav1.ConditionTrue {
				if object.Spec.RestartTrigger == object.Status.RestartTrigger {
					t.updateCondition(
						privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS,
						privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
					t.updateCondition(
						privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
						privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
					t.bareMetalInstance.GetStatus().SetRestartTrigger(
						t.bareMetalInstance.GetSpec().GetRestartTrigger())
				} else {
					t.updateCondition(
						privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS,
						privatev1.ConditionStatus_CONDITION_STATUS_TRUE, cond.Reason, "Restart in progress")
					t.updateCondition(
						privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
						privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "", "")
				}
			}
		}
	}
}

func (t *task) syncNetworkReady(object *bmfov1alpha1.BareMetalInstance) {
	if status, reason, message, ok := networkReadyCondition(object); ok {
		t.updateCondition(
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
			status, reason, message)
		return
	}

	if t.bareMetalInstance.GetStatus().GetState() !=
		privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING {
		t.removeCondition(privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
	}
}

// syncNetworkStageTimes projects the completion times of the networking stages
// that CaaS worker binding needs. They are private: NETWORK_READY remains the
// user-visible signal.
func (t *task) syncNetworkStageTimes(object *bmfov1alpha1.BareMetalInstance) {
	status := t.bareMetalInstance.GetStatus()
	if at := conditionTransitionTime(object, bmfov1alpha1.HostConditionNetworkHandoffComplete); at != nil {
		status.SetNetworkHandoffCompleteAt(timestamppb.New(at.Time))
	}
	if at := conditionTransitionTime(object, bmfov1alpha1.HostConditionIPDiscoveryComplete); at != nil {
		status.SetIpDiscoveryCompleteAt(timestamppb.New(at.Time))
	}
}

func conditionTransitionTime(object *bmfov1alpha1.BareMetalInstance,
	conditionType bmfov1alpha1.BareMetalInstanceConditionType,
) *metav1.Time {
	condition := object.GetStatusCondition(conditionType)
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.LastTransitionTime.IsZero() {
		return nil
	}
	return &condition.LastTransitionTime
}

func networkReadyCondition(object *bmfov1alpha1.BareMetalInstance) (
	privatev1.ConditionStatus, string, string, bool,
) {
	deleting := object.Status.Phase == bmfov1alpha1.BareMetalInstancePhaseDeleting ||
		object.DeletionTimestamp != nil
	if deleting {
		offboard := object.GetStatusCondition(bmfov1alpha1.HostConditionNetworkOffboardComplete)
		if offboard != nil && offboard.Status == metav1.ConditionTrue {
			return privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"Deleting", messageNetworkCleanupProgressing, true
		}
	}

	conditionOrder := []bmfov1alpha1.BareMetalInstanceConditionType{
		bmfov1alpha1.HostConditionNetworkOffboardComplete,
		bmfov1alpha1.HostConditionNetworkAttachmentsReady,
		bmfov1alpha1.HostConditionNetworkHandoffComplete,
		bmfov1alpha1.HostConditionIPDiscoveryComplete,
	}
	for _, conditionType := range conditionOrder {
		condition := object.GetStatusCondition(conditionType)
		if condition == nil || condition.Status == metav1.ConditionTrue {
			continue
		}
		reason, message := networkReadyReasonMessage(
			bmfov1alpha1.BareMetalInstanceConditionType(condition.Type), condition.Reason)
		return mapConditionStatus(condition.Status), reason, message, true
	}

	if networkPhasesComplete(object) {
		if providerNetworkingDisabled(object) {
			return privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				"ProvisioningDisabled", messageNetworkingDisabled, true
		}
		return privatev1.ConditionStatus_CONDITION_STATUS_TRUE, "IPDiscovered", messageNetworkSetupComplete, true
	}

	if object.Status.Phase == bmfov1alpha1.BareMetalInstancePhaseProgressing {
		return privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "Progressing", messageNetworkSetupProgressing, true
	}
	return privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED, "", "", false
}

func networkPhasesComplete(object *bmfov1alpha1.BareMetalInstance) bool {
	for _, conditionType := range []bmfov1alpha1.BareMetalInstanceConditionType{
		bmfov1alpha1.HostConditionNetworkAttachmentsReady,
		bmfov1alpha1.HostConditionNetworkHandoffComplete,
		bmfov1alpha1.HostConditionIPDiscoveryComplete,
	} {
		condition := object.GetStatusCondition(conditionType)
		if condition == nil || condition.Status != metav1.ConditionTrue {
			return false
		}
	}
	return true
}

func providerNetworkingDisabled(object *bmfov1alpha1.BareMetalInstance) bool {
	for _, conditionType := range []bmfov1alpha1.BareMetalInstanceConditionType{
		bmfov1alpha1.HostConditionNetworkAttachmentsReady,
		bmfov1alpha1.HostConditionNetworkHandoffComplete,
		bmfov1alpha1.HostConditionIPDiscoveryComplete,
	} {
		condition := object.GetStatusCondition(conditionType)
		if condition == nil || condition.Status != metav1.ConditionTrue {
			continue
		}
		if condition.Reason == "ProvisioningDisabled" ||
			(condition.Reason == "Skipped" && condition.Message == "Networking provisioning disabled") {
			return true
		}
	}
	return false
}

func networkReadyReasonMessage(conditionType bmfov1alpha1.BareMetalInstanceConditionType, reason string) (string, string) {
	switch reason {
	case bmfov1alpha1.HostConditionReasonNetworkAttachmentFailed:
		return reason, messageFailureNetworkAttachment
	case bmfov1alpha1.HostConditionReasonNetworkHandoffFailed:
		return reason, messageNetworkHandoffFailed
	case bmfov1alpha1.HostConditionReasonIPDiscoveryFailed:
		return reason, messageFailureIPDiscovery
	case bmfov1alpha1.HostConditionReasonPoweringOff, bmfov1alpha1.HostConditionReasonPoweringOn:
		return reason, messageStepNetworkSetupHandoff
	case bmfov1alpha1.HostConditionReasonLeasePending:
		return reason, messageStepNetworkSetupIPDiscovery
	case "Offboarding", "NetworkDetaching":
		return reason, messageNetworkCleanupProgressing
	case "PowerOffFailed":
		return reason, messageNetworkCleanupFailed
	case "ProvisioningDisabled":
		return reason, messageNetworkingDisabled
	case bmfov1alpha1.HostConditionReasonProgressing:
		switch conditionType {
		case bmfov1alpha1.HostConditionNetworkAttachmentsReady:
			return reason, messageStepNetworkSetupAttachment
		case bmfov1alpha1.HostConditionNetworkHandoffComplete:
			return reason, messageStepNetworkSetupHandoff
		case bmfov1alpha1.HostConditionIPDiscoveryComplete:
			return reason, messageStepNetworkSetupIPDiscovery
		case bmfov1alpha1.HostConditionNetworkOffboardComplete:
			return reason, messageNetworkCleanupProgressing
		}
	}

	return "NetworkSetupFailed", messageNetworkSetupFailed
}

func (t *task) syncState(object *bmfov1alpha1.BareMetalInstance, powerSynced *metav1.Condition) {
	if object.Status.Phase == bmfov1alpha1.BareMetalInstancePhaseDeleting || object.GetDeletionTimestamp() != nil {
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING, nil)
		return
	}
	if object.Status.Phase == bmfov1alpha1.BareMetalInstancePhaseFailed {
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED, nil)
		return
	}

	if powerSynced == nil {
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING, nil)
		return
	}

	switch {
	case powerSynced.Status == metav1.ConditionTrue && powerSynced.Reason == bmfov1alpha1.HostConditionReasonPowerOn:
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING, &powerSynced.LastTransitionTime)
	case powerSynced.Status == metav1.ConditionTrue && powerSynced.Reason == bmfov1alpha1.HostConditionReasonPowerOff:
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPED, &powerSynced.LastTransitionTime)
	case powerSynced.Status == metav1.ConditionFalse && powerSynced.Reason == bmfov1alpha1.HostConditionReasonProgressing:
		if object.Spec.RunStrategy == bmfov1alpha1.RunStrategyHalted {
			t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPING, &powerSynced.LastTransitionTime)
		} else {
			t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STARTING, &powerSynced.LastTransitionTime)
		}
	case powerSynced.Status == metav1.ConditionFalse:
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED, &powerSynced.LastTransitionTime)
	default:
		t.setState(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING, &powerSynced.LastTransitionTime)
	}
}

func (t *task) setState(state privatev1.BareMetalInstanceState, transitionTime *metav1.Time) {
	if !t.bareMetalInstance.HasStatus() {
		t.bareMetalInstance.SetStatus(&privatev1.BareMetalInstanceStatus{})
	}
	status := t.bareMetalInstance.GetStatus()
	if status.GetState() == state {
		return
	}
	status.SetState(state)
	if transitionTime != nil && !transitionTime.IsZero() {
		status.SetStateTransitionTime(timestamppb.New(transitionTime.Time))
	} else {
		status.SetStateTransitionTime(controllers.NowTruncated())
	}
}

func mapConditionStatus(status metav1.ConditionStatus) privatev1.ConditionStatus {
	switch status {
	case metav1.ConditionTrue:
		return privatev1.ConditionStatus_CONDITION_STATUS_TRUE
	case metav1.ConditionFalse:
		return privatev1.ConditionStatus_CONDITION_STATUS_FALSE
	default:
		return privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED
	}
}

// sanitizeConditionMessage returns a tenant-facing message for a given condition type and status,
// replacing internal implementation details from the bare-metal-fulfillment-operator.
func sanitizeConditionMessage(condType bmfov1alpha1.BareMetalInstanceConditionType,
	status metav1.ConditionStatus) string {
	if status == metav1.ConditionTrue {
		switch condType {
		case bmfov1alpha1.HostConditionAllocated:
			return "BareMetalInstance successfully provisioned"
		case bmfov1alpha1.HostConditionProvisionTemplateComplete:
			return "Configuration successfully applied"
		case bmfov1alpha1.HostConditionAvailable:
			return "BareMetalInstance is ready"
		}
	}
	return ""
}

// stepMessage returns the curated tenant-facing in-progress message for the given
// provisioning step. Returns "" for an unrecognized step so callers never panic on
// future step additions before this switch is updated.
func stepMessage(step bmfov1alpha1.ProvisioningStep) string {
	switch step {
	case bmfov1alpha1.StepHostAllocation:
		return messageStepHostAllocation
	case bmfov1alpha1.StepProvisioning:
		return messageStepProvisioning
	case bmfov1alpha1.StepNetworkSetupAttachment:
		return messageStepNetworkSetupAttachment
	case bmfov1alpha1.StepNetworkSetupHandoff:
		return messageStepNetworkSetupHandoff
	case bmfov1alpha1.StepNetworkSetupIPDiscovery:
		return messageStepNetworkSetupIPDiscovery
	case bmfov1alpha1.StepReadyPowerSync:
		return messageStepReadyPowerSync
	default:
		return ""
	}
}

// failureMessage returns the curated tenant-facing message for the given
// failure classification. Returns "" for an unrecognized classification so
// callers never panic on future additions before this switch is updated.
func failureMessage(failure bmfov1alpha1.FailureClassification) string {
	switch failure {
	case bmfov1alpha1.FailureNoMatchingHosts:
		return messageFailureNoMatchingHosts
	case bmfov1alpha1.FailureHostAllocation:
		return messageFailureHostAllocation
	case bmfov1alpha1.FailureSecureBootEnforcement:
		return messageFailureSecureBootEnforcement
	case bmfov1alpha1.FailureImageUnsupported:
		return messageFailureImageUnsupported
	case bmfov1alpha1.FailureProvisionJob:
		return messageFailureProvisionJob
	case bmfov1alpha1.FailureNetworkAttachment:
		return messageFailureNetworkAttachment
	case bmfov1alpha1.FailureNetworkHandoff:
		return messageFailureNetworkHandoff
	case bmfov1alpha1.FailureIPDiscovery:
		return messageFailureIPDiscovery
	case bmfov1alpha1.FailureReadyTimeout:
		return messageFailureReadyTimeout
	default:
		return ""
	}
}

func mapSecureBootPolicy(
	policy privatev1.BareMetalInstanceSecureBootIntention,
) (bmfov1alpha1.BareMetalInstanceSecureBoot, error) {
	switch policy {
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED:
		return bmfov1alpha1.SecureBootDisabled, nil
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED:
		return bmfov1alpha1.SecureBootPreferred, nil
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED:
		return bmfov1alpha1.SecureBootRequired, nil
	default:
		return bmfov1alpha1.SecureBootUnspecified,
			fmt.Errorf("unknown stored Secure Boot policy %q", policy)
	}
}

// mutateBMI sets the fulfillment-service-owned metadata and spec fields, leaving
// operator-managed fields (ExternalHostID, HostClass, etc.) untouched.
func (t *task) mutateBMI(ctx context.Context, object *bmfov1alpha1.BareMetalInstance) error {
	if object.Labels == nil {
		object.Labels = make(map[string]string)
	}
	object.Labels[labels.BareMetalInstanceUuid] = t.bareMetalInstance.GetId()
	if object.Annotations == nil {
		object.Annotations = make(map[string]string)
	}
	object.Annotations[annotations.Tenant] = t.bareMetalInstance.GetMetadata().GetTenant()
	object.Spec.SecureBoot = bmfov1alpha1.SecureBootUnspecified
	if t.bareMetalInstance.GetSpec().HasSecureBootPolicy() {
		secureBoot, err := mapSecureBootPolicy(t.bareMetalInstance.GetSpec().GetSecureBootPolicy())
		if err != nil {
			return err
		}
		object.Spec.SecureBoot = secureBoot
	}

	// The API materializes the Template; the catalog reference is provenance only.
	templateID := t.bareMetalInstance.GetSpec().GetTemplate().GetId()
	if templateID == "" {
		return fmt.Errorf("BareMetalInstance must have a materialized template")
	}

	instanceTypeRef := t.bareMetalInstance.GetSpec().GetInstanceType()
	if instanceTypeRef == nil {
		return fmt.Errorf("BareMetalInstance '%s' has no instance_type", t.bareMetalInstance.GetId())
	}

	// Replace any prior selector so updates cannot retain legacy placement labels.
	object.Spec.Selector.HostSelector = make(map[string]string)
	instanceTypeResp, err := t.r.bareMetalInstanceTypesClient.Get(ctx, privatev1.BareMetalInstanceTypesGetRequest_builder{
		Id: instanceTypeRef.GetId(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to get instance type '%s': %w", instanceTypeRef.GetId(), err)
	}

	instanceType := instanceTypeResp.GetObject()
	if instanceType.GetSpec().HasHostLabelSelector() {
		maps.Copy(object.Spec.Selector.HostSelector, instanceType.GetSpec().GetHostLabelSelector().GetMatchLabels())
	}

	// Validate that HostSelector is non-empty after resolving from instance type or template.
	// The CRD requires MinProperties=1, so an empty selector would fail K8s admission.
	// Return an explicit error here rather than letting K8s reject with a generic validation error.
	if len(object.Spec.Selector.HostSelector) == 0 {
		return fmt.Errorf(
			"instance type '%s' has no host_label_selector - cannot determine host selection",
			instanceTypeRef.GetId(),
		)
	}

	object.Spec.TemplateID = templateID
	object.Spec.TemplateParameters = ""
	object.Spec.RunStrategy = bmfov1alpha1.RunStrategyUnspecified
	object.Spec.RestartTrigger = t.bareMetalInstance.GetSpec().GetRestartTrigger()

	params := map[string]any{}

	userTemplateParams := t.bareMetalInstance.GetSpec().GetTemplateParameters()
	if len(userTemplateParams) > 0 {
		userParamsJSON, err := utils.ConvertTemplateParametersToJSON(userTemplateParams)
		if err != nil {
			return fmt.Errorf("failed to convert template parameters: %w", err)
		}
		if err := json.Unmarshal([]byte(userParamsJSON), &params); err != nil {
			return fmt.Errorf("failed to unmarshal template parameters: %w", err)
		}
	}

	// Only the registered image can declare its delivery format.
	delete(params, "imageFirstBoot")
	// Only a resolved HTTP DiskImage can opt in to URL-based provisioning.
	if params["imageSourceType"] == "http-url" {
		delete(params, "imageSourceType")
	}
	if t.sshPublicKey != "" {
		params["sshPublicKey"] = t.sshPublicKey
	}
	if t.userDataSecretName != "" {
		params["userDataSecret"] = t.userDataSecretName
	} else if t.bareMetalInstance.GetSpec().GetUserDataSource() != nil {
		delete(params, "userDataSecret")
	}
	if diskImageRef := t.bareMetalInstance.GetSpec().GetDiskImage(); diskImageRef != nil {
		diskImageKey := controllers.RefKeyStr(diskImageRef)
		diResp, diErr := t.r.diskImagesClient.Get(ctx, privatev1.DiskImagesGetRequest_builder{
			Id: diskImageKey,
		}.Build())
		if diErr != nil {
			return fmt.Errorf("failed to resolve disk image '%s': %w", diskImageKey, diErr)
		}
		setDiskImageParameters(params, diResp.GetObject().GetSpec())
	}
	if len(params) > 0 {
		paramsJSON, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("failed to marshal template parameters: %w", err)
		}
		object.Spec.TemplateParameters = string(paramsJSON)
	}

	if t.bareMetalInstance.GetSpec().HasRunStrategy() {
		switch t.bareMetalInstance.GetSpec().GetRunStrategy() {
		case privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS:
			object.Spec.RunStrategy = bmfov1alpha1.RunStrategyAlways
		case privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED:
			object.Spec.RunStrategy = bmfov1alpha1.RunStrategyHalted
		}
	}

	protoAttachments := t.bareMetalInstance.GetSpec().GetNetworkAttachments()
	var networkAttachments []bmfov1alpha1.BareMetalNetworkAttachment
	if len(protoAttachments) > 0 {
		networkAttachments = make([]bmfov1alpha1.BareMetalNetworkAttachment, 0, len(protoAttachments))
		for _, att := range protoAttachments {
			secGroupRefs := make([]string, 0, len(att.GetSecurityGroups()))
			for _, sg := range att.GetSecurityGroups() {
				secGroupRefs = append(secGroupRefs, controllers.RefKeyStr(sg))
			}
			primary := att.GetPrimary()
			if len(protoAttachments) == 1 {
				primary = true
			}
			networkAttachments = append(networkAttachments, bmfov1alpha1.BareMetalNetworkAttachment{
				SubnetRef:         controllers.RefKeyStr(att.GetSubnet()),
				SecurityGroupRefs: secGroupRefs,
				Interface:         att.GetInterface(),
				Primary:           primary,
			})
		}
	}
	object.Spec.NetworkAttachments = networkAttachments

	return nil
}

func setDiskImageParameters(params map[string]any, imageSpec *privatev1.DiskImageSpec) {
	params["imageURL"] = imageSpec.GetSourceRef()
	if imageSpec.GetSourceType() == privatev1.SourceType_SOURCE_TYPE_HTTP_URL {
		params["imageChecksum"] = strings.ToLower(imageSpec.GetSha256Digest())
		params["checksumType"] = "sha256"
		params["imageSourceType"] = "http-url"
	} else if imageSpec.GetSourceType() == privatev1.SourceType_SOURCE_TYPE_REGISTRY {
		params["imageSourceType"] = "registry"
	}
	boot := imageSpec.GetFirstBoot()
	switch boot.GetFormat() {
	case privatev1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG:
		params["imageFirstBoot"] = map[string]string{"format": "cloud-config"}
	case privatev1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION:
		params["imageFirstBoot"] = map[string]string{"format": "ignition", "version": boot.GetVersion()}
	}
}

func equalNetworkAttachments(left, right []bmfov1alpha1.BareMetalNetworkAttachment) bool {
	if len(left) == 0 && len(right) == 0 {
		return true
	}
	return apiequality.Semantic.DeepEqual(left, right)
}

// ensureUserDataSecret creates a Kubernetes Secret containing the cloud-init user data
// provided via the fulfillment API. The Secret is owned by the BareMetalInstance CR so that
// Kubernetes garbage collection handles cleanup automatically on deletion.
func (t *task) ensureUserDataSecret(ctx context.Context, owner *bmfov1alpha1.BareMetalInstance) error {
	return controllers.EnsureUserDataSecret(ctx, controllers.UserDataSecretRequest{
		Client:        t.hubClient,
		Logger:        t.r.logger,
		Namespace:     t.hubNamespace,
		Name:          t.userDataSecretName,
		LabelKey:      labels.BareMetalInstanceUuid,
		LabelValue:    t.bareMetalInstance.GetId(),
		Owner:         owner,
		Source:        t.bareMetalInstance.GetSpec().GetUserDataSource(),
		SecretsClient: t.r.secretsClient,
	})
}
