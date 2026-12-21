/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cluster

//go:generate mockgen -destination=clusters_client_mock.go -package=cluster github.com/osac-project/osac/proto/gen/osac/private/v1 ClustersClient
//go:generate mockgen -destination=cluster_versions_client_mock.go -package=cluster github.com/osac-project/osac/proto/gen/osac/private/v1 ClusterVersionsClient
//go:generate mockgen -destination=secrets_client_mock.go -package=cluster github.com/osac-project/osac/proto/gen/osac/private/v1 SecretsClient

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

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// dockerConfigJSONKey is the Secret data key that holds a Kubernetes dockerconfigjson payload.
const dockerConfigJSONKey = ".dockerconfigjson"

// Coordinate keys for hub secrets.
const (
	coordinateHubID      = "hub_id"
	coordinateNamespace  = "namespace"
	coordinateSecretName = "secret_name"
	coordinateKey        = "key"
)

const systemCreator = "system"

// errClusterVersionNotFound indicates the requested ClusterVersion does not exist.
var errClusterVersionNotFound = errors.New("cluster version not found")

// errPullSecretResolution indicates the cluster's pull_secret_secret could not be resolved.
var errPullSecretResolution = errors.New("failed to resolve pull secret reference")

// FunctionBuilder contains the data and logic needed to build a function that reconciles clustes.
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

type function struct {
	logger                *slog.Logger
	hubCache              controllers.HubCache
	networkingHubReader   controllers.NetworkingHubReader
	networkingCleanup     controllers.ClusterNetworkingCleanup
	clustersClient        privatev1.ClustersClient
	recordOrderActivity   func(context.Context, string, string) error
	orderNameInventory    *orderNameInventory
	hubsClient            privatev1.HubsClient
	clusterVersionsClient privatev1.ClusterVersionsClient
	securityGroupsClient  securityGroupsLister
	secretsClient         privatev1.SecretsClient
	maskCalculator        *masks.Calculator
}

type securityGroupsLister interface {
	List(context.Context, *privatev1.SecurityGroupsListRequest, ...grpc.CallOption) (*privatev1.SecurityGroupsListResponse, error)
}

type task struct {
	r            *function
	cluster      *privatev1.Cluster
	hubId        string
	hubNamespace string
	hubClient    clnt.Client
}

// NewFunction creates a new builder that can then be used to create a new cluster reconciler function.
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

// Build uses the information stored in the buidler to create a new cluster reconciler.
func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.Cluster], err error) {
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
		logger:                b.logger,
		networkingCleanup:     controllers.NewClusterNetworkingCleanup(b.connection),
		clustersClient:        privatev1.NewClustersClient(b.connection),
		hubsClient:            privatev1.NewHubsClient(b.connection),
		clusterVersionsClient: privatev1.NewClusterVersionsClient(b.connection),
		securityGroupsClient:  privatev1.NewSecurityGroupsClient(b.connection),
		secretsClient:         privatev1.NewSecretsClient(b.connection),
		hubCache:              b.hubCache,
		maskCalculator:        masks.NewCalculator().Build(),
	}
	object.recordOrderActivity = func(ctx context.Context, clusterID, name string) error {
		_, err := object.clustersClient.SyncOrderNameActivity(ctx, privatev1.ClustersSyncOrderNameActivityRequest_builder{
			ClusterId:  clusterID,
			ActiveName: name,
		}.Build())
		return err
	}
	object.orderNameInventory = &orderNameInventory{
		hubs: object.hubsClient, hubCache: b.hubCache, record: object.recordOrderActivity,
		checkpoint: func(ctx context.Context, markComplete bool) (bool, error) {
			reply, err := object.clustersClient.OrderNameInventory(ctx,
				privatev1.ClustersOrderNameInventoryRequest_builder{MarkComplete: markComplete}.Build())
			return reply.GetComplete(), err
		},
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

func (r *function) run(ctx context.Context, cluster *privatev1.Cluster) error {
	oldCluster := proto.Clone(cluster).(*privatev1.Cluster)
	t := task{
		r:       r,
		cluster: cluster,
	}
	var err error
	if cluster.GetMetadata().HasDeletionTimestamp() {
		err = t.delete(ctx)
	} else {
		err = t.update(ctx)
	}
	var hubResolutionRetryErr error
	if err != nil {
		handled, retry := controllers.HandleResourceNetworkingHubResolutionError(err, t.setPending, t.setFailed)
		if !handled {
			if !controllers.IsRequeueable(err) {
				return err
			}
			hubResolutionRetryErr = err
		} else if retry {
			hubResolutionRetryErr = err
		}
		err = nil
	}
	// Calculate which fields the reconciler actually modified and use a field mask
	// to update only those fields. This prevents overwriting concurrent user changes
	// to fields like spec.node_sets. The mask can't merge list fields such as
	// status.conditions, so the lock rejects the update instead of losing a concurrent change.
	updateMask := r.maskCalculator.Calculate(oldCluster, cluster)

	// Only send an update if there are actual changes
	if len(updateMask.GetPaths()) > 0 {
		_, err = r.clustersClient.Update(ctx, privatev1.ClustersUpdateRequest_builder{
			Object:     cluster,
			UpdateMask: updateMask,
			Lock:       true,
		}.Build())
	}
	if err != nil {
		return err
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

	// Failed clusters can still repair name activity, but must not create or
	// update an order. Only progressing and ready clusters sync the spec.
	state := t.cluster.GetStatus().GetState()
	if state == privatev1.ClusterState_CLUSTER_STATE_FAILED {
		return t.syncFailedClusterOrderNameActivity(ctx)
	}
	if state != privatev1.ClusterState_CLUSTER_STATE_PROGRESSING &&
		state != privatev1.ClusterState_CLUSTER_STATE_READY {
		return nil
	}

	// Select the hub and return immediately if it was just selected. This ensures the hub is
	// persisted before any Kubernetes objects are created.
	hubJustSelected := t.cluster.GetStatus().GetHub() == ""
	err := t.selectHub(ctx)
	if err != nil {
		if t.hasNetworkAttachments() {
			return err
		}
		t.r.logger.ErrorContext(
			ctx,
			"Failed to select hub",
			slog.String("error", err.Error()),
		)
		t.updateCondition(
			privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING,
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ResourcesUnavailable",
			"The cluster cannot be created because there are no resources available to fulfill the "+
				"request.",
		)
		return nil
	}
	t.cluster.GetStatus().SetHub(t.hubId)
	if hubJustSelected {
		return nil
	}

	// Get the K8S object:
	object, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	if err := t.syncOrderNameActivity(ctx, object); err != nil {
		return err
	}

	// Prepare the changes to the spec:
	spec, err := t.buildSpec(ctx, object == nil)
	if err != nil {
		if errors.Is(err, errClusterVersionNotFound) {
			t.r.logger.ErrorContext(
				ctx,
				"Cluster version not found",
				slog.String("error", err.Error()),
			)
			t.updateCondition(
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"ResourcesUnavailable",
				fmt.Sprintf(
					"The cluster cannot be provisioned: %s.",
					err,
				),
			)
			return nil
		}
		if errors.Is(err, errPullSecretResolution) {
			t.r.logger.ErrorContext(
				ctx,
				"Failed to resolve pull secret reference",
				slog.String("error", err.Error()),
			)
			t.updateCondition(
				privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				"SecretResolutionFailed",
				fmt.Sprintf(
					"The cluster cannot be provisioned: %s.",
					err,
				),
			)
			return nil
		}
		return err
	}

	// Create or update the Kubernetes object:
	if object == nil {
		reservation, reserveErr := t.r.reserveOrderName(ctx, t.cluster.GetId())
		if status.Code(reserveErr) == codes.ResourceExhausted {
			t.setFailed(reserveErr)
			return nil
		}
		if reserveErr != nil {
			return fmt.Errorf("reserve ClusterOrder name: %w", reserveErr)
		}
		name := reservation.GetName()
		if name == "" {
			return errors.New("ClusterOrder name reservation returned an empty name")
		}
		orderAnnotations := map[string]string{
			annotations.Tenant: t.cluster.GetMetadata().GetTenant(),
		}
		setUpgradeAttemptAnnotations(orderAnnotations, t.cluster.GetStatus())
		object := &osacv1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: t.hubNamespace,
				Name:      name,
				Labels: map[string]string{
					labels.ClusterOrderUuid: t.cluster.GetId(),
				},
				Annotations: orderAnnotations,
			},
			Spec: spec,
		}
		err = t.hubClient.Create(ctx, object)
		if err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		if err := t.syncOrderNameActivity(ctx, object); err != nil {
			return err
		}
		t.r.logger.DebugContext(
			ctx,
			"Created cluster order",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	} else {
		automaticSecurityGroupID := ""
		automaticSecurityGroupLookupOK := true
		if t.cluster.GetSpec().GetSupportsAutomaticCaasEndpoints() {
			// The automatic group is deliberately omitted from buildSpec on an
			// existing order. Resolve its canonical ID only for the diagnostic;
			// lookup failure must not make an otherwise valid update fail.
			var lookupErr error
			automaticSecurityGroupID, lookupErr = t.automaticClusterSecurityGroupID(ctx)
			if lookupErr != nil {
				automaticSecurityGroupLookupOK = false
				t.r.logger.WarnContext(ctx, "Skipping automatic SecurityGroup drift diagnostic",
					slog.Any("error", lookupErr))
			}
		}
		if automaticSecurityGroupLookupOK &&
			!equivalentNetworkAttachment(object.Spec.NetworkAttachment, spec.NetworkAttachment, automaticSecurityGroupID) {
			t.r.logger.WarnContext(ctx, "Private and stored network attachments differ; preserving stored network attachment on existing ClusterOrder",
				slog.String("namespace", object.GetNamespace()), slog.String("name", object.GetName()))
		}
		if object.Spec.NetworkAttachment != nil {
			spec.NetworkAttachment = object.Spec.NetworkAttachment.DeepCopy()
		} else {
			spec.NetworkAttachment = nil
		}
		update := object.DeepCopy()
		update.Spec = spec
		if update.Annotations == nil {
			update.Annotations = map[string]string{}
		}
		setUpgradeAttemptAnnotations(update.Annotations, t.cluster.GetStatus())
		err = t.hubClient.Patch(ctx, update, clnt.MergeFrom(object))
		if err != nil {
			return controllers.HandleK8sWriteError(ctx, t.r.logger, err, t.setFailed)
		}
		t.r.logger.DebugContext(
			ctx,
			"Updated cluster order",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()),
		)
	}

	if state == privatev1.ClusterState_CLUSTER_STATE_READY && object != nil {
		if secretErr := t.ensureClusterSecrets(ctx, object); secretErr != nil {
			t.r.logger.ErrorContext(ctx, "Failed to ensure cluster secrets",
				slog.String("cluster_id", t.cluster.GetId()),
				slog.Any("error", secretErr),
			)
		}
	}

	return err
}

func (r *function) reserveOrderName(ctx context.Context, clusterID string) (*privatev1.ClustersReserveOrderNameResponse, error) {
	if r.orderNameInventory != nil {
		if err := r.orderNameInventory.ensure(ctx); err != nil {
			return nil, err
		}
	}
	return r.clustersClient.ReserveOrderName(ctx, privatev1.ClustersReserveOrderNameRequest_builder{ClusterId: clusterID}.Build())
}

func (t *task) syncFailedClusterOrderNameActivity(ctx context.Context) error {
	if t.r.recordOrderActivity == nil || t.cluster.GetStatus().GetHub() == "" {
		return nil
	}
	if err := t.getHub(ctx); err != nil {
		if errors.Is(err, controllers.ErrHubNotFound) {
			// A decommissioned hub is not proof that its order was deleted.
			return nil
		}
		return err
	}
	order, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	return t.syncOrderNameActivity(ctx, order)
}

func setUpgradeAttemptAnnotations(values map[string]string, status *privatev1.ClusterStatus) {
	delete(values, osacv1alpha1.UpgradeAttemptIDAnnotation)
	if id := status.GetUpgradeAttemptId(); id != "" {
		values[osacv1alpha1.UpgradeAttemptIDAnnotation] = id
	}
}

func (t *task) setDefaults() {
	if !t.cluster.HasStatus() {
		t.cluster.SetStatus(&privatev1.ClusterStatus{})
	}
	if t.cluster.GetStatus().GetState() == privatev1.ClusterState_CLUSTER_STATE_UNSPECIFIED {
		t.cluster.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		t.cluster.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
	for value := range privatev1.ClusterConditionType_name {
		if value != 0 {
			t.setConditionDefaults(privatev1.ClusterConditionType(value))
		}
	}
}

func (t *task) setConditionDefaults(value privatev1.ClusterConditionType) {
	exists := false
	for _, current := range t.cluster.GetStatus().GetConditions() {
		if current.GetType() == value {
			exists = true
			break
		}
	}
	if !exists {
		conditions := t.cluster.GetStatus().GetConditions()
		conditions = append(conditions, privatev1.ClusterCondition_builder{
			Type:   value,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		}.Build())
		t.cluster.GetStatus().SetConditions(conditions)
	}
}

func (t *task) validateTenant() error {
	if !t.cluster.HasMetadata() || t.cluster.GetMetadata().GetTenant() == "" {
		return errors.New("Cluster must have a tenant assigned") //nolint:staticcheck // ST1005: Cluster is an API resource name
	}
	return nil
}

// buildSpec constructs the spec for the Kubernetes ClusterOrder object based on the
// cluster from the database.
func (t *task) buildSpec(ctx context.Context, includeAutomaticSecurityGroup bool) (osacv1alpha1.ClusterOrderSpec, error) {
	templateParameters, err := utils.ConvertTemplateParametersToJSON(t.cluster.GetSpec().GetTemplateParameters())
	if err != nil {
		return osacv1alpha1.ClusterOrderSpec{}, err
	}
	operatorNames := make([]string, 0, len(t.cluster.GetSpec().GetAddOnOperators()))
	for _, operator := range t.cluster.GetSpec().GetAddOnOperators() {
		operatorNames = append(operatorNames, operator.GetName())
	}
	spec := osacv1alpha1.ClusterOrderSpec{
		TemplateID:                     controllers.RefKeyStr(t.cluster.GetSpec().GetTemplate()),
		TemplateParameters:             templateParameters,
		NodeRequests:                   t.prepareNodeRequests(),
		AddOnOperators:                 operatorNames,
		SupportsAutomaticCaaSEndpoints: t.cluster.GetSpec().GetSupportsAutomaticCaasEndpoints(),
		IngressAllocatedAddress:        t.cluster.GetSpec().GetIngressAllocatedAddress(),
	}

	// Add explicit spec fields if present:
	if err = t.addExplicitFields(ctx, &spec, includeAutomaticSecurityGroup); err != nil {
		return osacv1alpha1.ClusterOrderSpec{}, err
	}
	if err = t.addNodeReleaseImages(ctx, &spec); err != nil {
		return osacv1alpha1.ClusterOrderSpec{}, err
	}

	return spec, nil
}

func (t *task) addNodeReleaseImages(ctx context.Context, spec *osacv1alpha1.ClusterOrderSpec) error {
	versionImages := map[string]string{}
	if versionRef := t.cluster.GetSpec().GetVersion(); versionRef != nil {
		versionImages[versionRef.GetId()] = spec.ReleaseImage
	}
	for i := range spec.NodeRequests {
		request := &spec.NodeRequests[i]
		versionID := t.cluster.GetStatus().GetNodeSets()[request.NodeSet].GetVersion().GetId()

		image, ok := versionImages[versionID]
		if !ok {
			var err error
			image, err = t.resolveVersionImageByID(ctx, versionID)
			if err != nil {
				return fmt.Errorf("failed to resolve node set %q version: %w", request.NodeSet, err)
			}
			versionImages[versionID] = image
		}
		request.ReleaseImage = image
	}
	return nil
}

func equalNetworkAttachment(left, right *osacv1alpha1.ClusterNetworkAttachment) bool {
	return apiequality.Semantic.DeepEqual(left, right)
}

// equivalentNetworkAttachment treats an automatically persisted Cluster
// SecurityGroup as equivalent when buildSpec omits it on a later update. The
// stored attachment is still preserved below; this comparison only controls
// the drift warning.
func equivalentNetworkAttachment(left, right *osacv1alpha1.ClusterNetworkAttachment, automaticSecurityGroupID string) bool {
	if equalNetworkAttachment(left, right) {
		return true
	}
	if left == nil || right == nil || left.SubnetRef != right.SubnetRef {
		return false
	}
	if automaticSecurityGroupID == "" || len(left.SecurityGroupRefs) != len(right.SecurityGroupRefs)+1 {
		return false
	}
	for i, ref := range right.SecurityGroupRefs {
		if left.SecurityGroupRefs[i] != ref {
			return false
		}
	}
	// The automatic group is appended after the caller-supplied groups.
	return left.SecurityGroupRefs[len(left.SecurityGroupRefs)-1] == automaticSecurityGroupID
}

func (t *task) addExplicitFields(ctx context.Context, spec *osacv1alpha1.ClusterOrderSpec, includeAutomaticSecurityGroup bool) error {
	clusterSpec := t.cluster.GetSpec()
	if clusterSpec.HasPullSecretSecret() {
		pullSecret, err := t.resolvePullSecret(ctx, clusterSpec.GetPullSecretSecret())
		if err != nil {
			return err
		}
		spec.PullSecret = pullSecret
	}
	if clusterSpec.GetSshKey() != nil {
		spec.SSHKey = &osacv1alpha1.FulfillmentSecretReference{
			ID: clusterSpec.GetSshKey().GetId(),
		}
	}
	// Resolve the canonical version reference to a release image.
	if versionRef := clusterSpec.GetVersion(); versionRef != nil {
		image, err := t.resolveVersionImageByID(ctx, versionRef.GetId())
		if err != nil {
			return err
		}
		spec.ReleaseImage = image
	}
	if clusterSpec.HasNetwork() {
		network := &osacv1alpha1.ClusterNetworkSpec{}
		hasFields := false
		if clusterSpec.GetNetwork().HasPodCidr() {
			network.PodCIDR = clusterSpec.GetNetwork().GetPodCidr()
			hasFields = true
		}
		if clusterSpec.GetNetwork().HasServiceCidr() {
			network.ServiceCIDR = clusterSpec.GetNetwork().GetServiceCidr()
			hasFields = true
		}
		if hasFields {
			spec.Network = network
		}
	}
	if clusterSpec.HasNetworkAttachment() {
		na := clusterSpec.GetNetworkAttachment()
		cna := &osacv1alpha1.ClusterNetworkAttachment{}
		if subnet := na.GetSubnet(); subnet != nil {
			cna.SubnetRef = controllers.RefKeyStr(subnet)
		}
		for _, sg := range na.GetSecurityGroups() {
			cna.SecurityGroupRefs = append(cna.SecurityGroupRefs, controllers.RefKeyStr(sg))
		}
		if cna.SubnetRef != "" {
			if clusterSpec.GetSupportsAutomaticCaasEndpoints() && includeAutomaticSecurityGroup {
				securityGroupID, err := t.automaticClusterSecurityGroupID(ctx)
				if err != nil {
					return fmt.Errorf("resolving automatic Cluster SecurityGroup: %w", err)
				}
				cna.SecurityGroupRefs = append(cna.SecurityGroupRefs, securityGroupID)
			}
			spec.NetworkAttachment = cna
		}
	}
	return nil
}

func (t *task) automaticClusterSecurityGroupID(ctx context.Context) (string, error) {
	if t.r.securityGroupsClient == nil {
		return "", errors.New("SecurityGroups client is not configured")
	}
	name := "auto-sg-" + t.cluster.GetId()
	filter := fmt.Sprintf("this.metadata.name == %q && this.metadata.tenant == %q", name,
		t.cluster.GetMetadata().GetTenant())
	response, err := t.r.securityGroupsClient.List(ctx, privatev1.SecurityGroupsListRequest_builder{
		Filter: &filter,
	}.Build())
	if err != nil {
		switch status.Code(err) {
		case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
			return "", controllers.RequeueAfter(err, time.Second)
		}
		return "", err
	}
	if len(response.GetItems()) != 1 {
		return "", fmt.Errorf("expected one automatic SecurityGroup named %q, found %d",
			name, len(response.GetItems()))
	}
	group := response.GetItems()[0]
	labels := group.GetMetadata().GetLabels()
	if group.GetMetadata().GetCreator() != systemCreator || labels["osac.openshift.io/auto-created"] != "true" ||
		labels["osac.openshift.io/auto-created-for"] != t.cluster.GetId() ||
		labels["osac.openshift.io/auto-created-kind"] != "cluster" {
		return "", fmt.Errorf("SecurityGroup %q does not have the expected Cluster ownership metadata", group.GetId())
	}
	return group.GetId(), nil
}

// resolvePullSecret fetches the referenced Secret via the private API and returns the
// dockerconfigjson payload. Controller credentials on the gRPC connection provide auth.
func (t *task) resolvePullSecret(ctx context.Context, ref *privatev1.SecretLocalReference) (string, error) {
	id := ref.GetId()
	if id == "" {
		return "", fmt.Errorf("%w: pull_secret_secret has no id", errPullSecretResolution)
	}
	response, err := t.r.secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{
		Id: id,
	}.Build())
	if err != nil {
		if st, ok := status.FromError(err); ok {
			switch st.Code() {
			case codes.NotFound:
				return "", fmt.Errorf("%w: secret '%s' not found", errPullSecretResolution, id)
			case codes.Unauthenticated, codes.PermissionDenied:
				return "", fmt.Errorf("%w: not authorized to read secret '%s'", errPullSecretResolution, id)
			}
		}
		return "", fmt.Errorf("%w: failed to get secret '%s': %w", errPullSecretResolution, id, err)
	}
	object := response.GetObject()
	if object == nil {
		return "", fmt.Errorf("%w: secret '%s' not found", errPullSecretResolution, id)
	}
	raw, ok := object.GetData()[dockerConfigJSONKey]
	if !ok || len(raw) == 0 {
		return "", fmt.Errorf(
			"%w: secret '%s' is missing %s key",
			errPullSecretResolution, id, dockerConfigJSONKey,
		)
	}
	return string(raw), nil
}

// resolveVersionImageByID returns the release image for a ClusterVersion ID.
func (t *task) resolveVersionImageByID(ctx context.Context, versionID string) (string, error) {
	response, err := t.r.clusterVersionsClient.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
		Id: versionID,
	}.Build())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return "", fmt.Errorf("%w: %q", errClusterVersionNotFound, versionID)
		}
		return "", fmt.Errorf("failed to get cluster version %q: %w", versionID, err)
	}
	return response.GetObject().GetSpec().GetImage(), nil
}

func (t *task) prepareNodeRequests() []osacv1alpha1.NodeRequest {
	nodeSets := t.cluster.GetSpec().GetNodeSets()
	keys := make([]string, 0, len(nodeSets))
	for key := range nodeSets {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	nodeRequests := make([]osacv1alpha1.NodeRequest, 0, len(keys))
	for _, key := range keys {
		nodeRequests = append(nodeRequests, t.prepareNodeRequest(key, nodeSets[key]))
	}
	return nodeRequests
}

func (t *task) prepareNodeRequest(key string, nodeSet *privatev1.ClusterNodeSet) osacv1alpha1.NodeRequest {
	request := osacv1alpha1.NodeRequest{
		NodeSet:       key,
		NumberOfNodes: int(nodeSet.GetSize()),
	}
	switch {
	case nodeSet.HasBareMetal():
		request.BareMetal = &osacv1alpha1.BareMetalNodeSpec{
			InstanceType:    nodeSet.GetBareMetal().GetInstanceType().GetName(),
			FabricInterface: nodeSet.GetBareMetal().GetFabricInterface(),
		}
	case nodeSet.HasVirtualMachine():
		request.VirtualMachine = &osacv1alpha1.VirtualMachineNodeSpec{
			InstanceType: nodeSet.GetVirtualMachine().GetInstanceType().GetName(),
		}
	}
	return request
}

func (t *task) delete(ctx context.Context) (err error) {
	// No hub was assigned, so no ClusterOrder or hub secrets could have been created.
	t.hubId = t.cluster.GetStatus().GetHub()
	if t.hubId == "" {
		if err = controllers.ReconcileClusterNetworkingCleanup(ctx, t.r.networkingCleanup, t.cluster.GetId()); err != nil {
			return err
		}
		t.removeFinalizer()
		return
	}

	err = t.getHub(ctx)
	if err != nil {
		// Check if the hub has been decommissioned (deleted from database)
		if errors.Is(err, controllers.ErrHubNotFound) {
			if err = controllers.ReconcileClusterNetworkingCleanup(ctx, t.r.networkingCleanup, t.cluster.GetId()); err != nil {
				return err
			}
			if err = t.deleteClusterSecrets(ctx); err != nil {
				return err
			}
			controllers.RemoveFinalizerOnDecommissionedHub(ctx, t.r.logger, t.hubId, "cluster_id", t.cluster.GetId(), t.removeFinalizer)
			return nil
		}
		// For transient errors (network, timeout, etc.), continue retrying
		return
	}
	// Fulfillment owns deletion ordering. An unmanaged ClusterOrder is not
	// reconciled by osac-operator, so its DNS hold cannot be released while
	// CleanupExternalAccess waits for the attachment/IP finalizers. Reclaim
	// management on the deletion path and let the next pass perform the normal
	// DNS-before-ExternalIP ordering.
	object, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	if err := t.syncOrderNameActivity(ctx, object); err != nil {
		return err
	}
	initialOrderName := observedClusterOrderName(object)
	if object != nil && t.cluster.GetSpec().GetSupportsAutomaticCaasEndpoints() &&
		object.GetAnnotations()["osac.openshift.io/management-state"] == "unmanaged" &&
		object.GetDeletionTimestamp() == nil {
		base := object.DeepCopy()
		annotations := object.GetAnnotations()
		delete(annotations, "osac.openshift.io/management-state")
		object.SetAnnotations(annotations)
		if patchErr := t.hubClient.Patch(ctx, object,
			clnt.MergeFromWithOptions(base, clnt.MergeFromWithOptimisticLock{})); patchErr != nil {
			if apierrors.IsConflict(patchErr) {
				return controllers.RequeueAtInterval(patchErr, time.Second)
			}
			return patchErr
		}
		return controllers.RequeueAtInterval(errors.New("reclaimed unmanaged ClusterOrder for deletion cleanup"), time.Second)
	}

	// Fulfillment owns automatic ExternalIPAttachment and ExternalIP records.
	// Delete them before the ClusterOrder so its controller can remove DNS holds
	// while the order still exists. The automatic Cluster SecurityGroup remains
	// for the post-ClusterOrder cleanup below.
	externalAccessComplete, cleanupErr := t.r.networkingCleanup.CleanupExternalAccess(ctx, t.cluster.GetId())
	if cleanupErr != nil {
		return controllers.RequeueAfter(cleanupErr, time.Second)
	}
	if !externalAccessComplete {
		return controllers.RequeueAfterNetworkingCleanup()
	}

	// Delete the K8S object:
	object, err = t.getKubeObject(ctx)
	if err != nil {
		return
	}
	if observedClusterOrderName(object) != initialOrderName {
		if err = t.syncOrderNameActivity(ctx, object); err != nil {
			return
		}
	}
	if object == nil {
		t.r.logger.DebugContext(
			ctx,
			"Cluster order doesn't exist",
			slog.String("id", t.cluster.GetId()),
		)
		if err = controllers.ReconcileClusterNetworkingCleanup(ctx, t.r.networkingCleanup, t.cluster.GetId()); err != nil {
			return err
		}
		if err = t.deleteClusterSecrets(ctx); err != nil {
			return err
		}
		t.removeFinalizer()
		return
	}
	err = t.hubClient.Delete(ctx, object)
	if err != nil {
		return
	}
	// Kubernetes deletion is asynchronous when the ClusterOrder has finalizers. Keep
	// the authoritative Cluster record until the baremetalworker has verified
	// ownership and removed its workers. The ClusterOrder feedback controller
	// signals us when its last finalizer is removed; a periodic sync also retries.
	remaining, err := t.getKubeObject(ctx)
	if err != nil {
		return err
	}
	if remaining != nil {
		t.r.logger.DebugContext(ctx, "Waiting for cluster order deletion",
			slog.String("namespace", object.GetNamespace()),
			slog.String("name", object.GetName()))
		return nil
	}
	if err = t.syncOrderNameActivity(ctx, nil); err != nil {
		return err
	}

	if err = controllers.ReconcileClusterNetworkingCleanup(ctx, t.r.networkingCleanup, t.cluster.GetId()); err != nil {
		return err
	}
	if err = t.deleteClusterSecrets(ctx); err != nil {
		return err
	}
	t.removeFinalizer()
	return
}

func (t *task) syncOrderNameActivity(ctx context.Context, order *osacv1alpha1.ClusterOrder) error {
	if t.r.recordOrderActivity == nil {
		return nil
	}
	if err := t.r.recordOrderActivity(ctx, t.cluster.GetId(), observedClusterOrderName(order)); err != nil {
		return fmt.Errorf("sync ClusterOrder name activity: %w", err)
	}
	return nil
}

func observedClusterOrderName(order *osacv1alpha1.ClusterOrder) string {
	if order == nil {
		return ""
	}
	return order.Name
}

func (t *task) selectHub(ctx context.Context) error {
	t.hubId = t.cluster.GetStatus().GetHub()
	if t.hasNetworkAttachments() {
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

func (t *task) hasNetworkAttachments() bool {
	return t.cluster.GetSpec().GetNetworkAttachment() != nil
}

func (t *task) getHub(ctx context.Context) error {
	t.hubId = t.cluster.GetStatus().GetHub()
	hubEntry, err := t.r.hubCache.Get(ctx, t.hubId)
	if err != nil {
		return err
	}
	t.hubNamespace = hubEntry.Namespace
	t.hubClient = hubEntry.Client
	return nil
}

func (t *task) getKubeObject(ctx context.Context) (result *osacv1alpha1.ClusterOrder, err error) {
	list := &osacv1alpha1.ClusterOrderList{}
	err = t.hubClient.List(
		ctx, list,
		clnt.InNamespace(t.hubNamespace),
		clnt.MatchingLabels{
			labels.ClusterOrderUuid: t.cluster.GetId(),
		},
	)
	if err != nil {
		return
	}
	items := list.Items
	count := len(items)
	if count > 1 {
		err = fmt.Errorf(
			"expected at most one cluster order with identifier '%s' but found %d",
			t.cluster.GetId(), count,
		)
		return
	}
	if count > 0 {
		result = &items[0]
	}
	return
}

func (t *task) setFailed(err error) {
	if !t.cluster.HasStatus() {
		t.cluster.SetStatus(&privatev1.ClusterStatus{})
	}
	if t.cluster.GetStatus().GetState() != privatev1.ClusterState_CLUSTER_STATE_FAILED ||
		t.cluster.GetStatus().GetStateTransitionTime() == nil {
		t.cluster.GetStatus().SetStateTransitionTime(controllers.NowTruncated())
	}
	t.cluster.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_FAILED)
	t.updateCondition(
		privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ValidationFailed",
		err.Error(),
	)
}

func (t *task) setPending(err error) {
	if !t.cluster.HasStatus() {
		t.cluster.SetStatus(&privatev1.ClusterStatus{})
	}
	t.updateCondition(
		privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_PROGRESSING,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		"ResourcesUnavailable",
		err.Error(),
	)
}

// updateCondition updates or creates a condition with the specified type, status, reason, and message.
func (t *task) updateCondition(conditionType privatev1.ClusterConditionType, status privatev1.ConditionStatus,
	reason string, message string) {
	conditions := t.cluster.GetStatus().GetConditions()
	updated := false
	for i, condition := range conditions {
		if condition.GetType() == conditionType {
			conditions[i] = privatev1.ClusterCondition_builder{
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
		conditions = append(conditions, privatev1.ClusterCondition_builder{
			Type:    conditionType,
			Status:  status,
			Reason:  &reason,
			Message: &message,
		}.Build())
	}
	t.cluster.GetStatus().SetConditions(conditions)
}

// addFinalizer adds the controller finalizer if it is not already present. Returns true if the finalizer was added,
// false if it was already present.
func (t *task) addFinalizer() bool {
	list := t.cluster.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.cluster.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

func (t *task) removeFinalizer() {
	list := t.cluster.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.cluster.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) ensureClusterSecrets(ctx context.Context, order *osacv1alpha1.ClusterOrder) error {
	clusterRef := order.Status.ClusterReference
	if clusterRef == nil || clusterRef.HostedClusterName == "" {
		return nil
	}

	hc, err := t.getHostedCluster(ctx, clusterRef.Namespace, clusterRef.HostedClusterName)
	if err != nil {
		return err
	}
	if hc == nil {
		return nil
	}

	clusterName := t.cluster.GetMetadata().GetName()

	if t.cluster.GetStatus().GetKubeconfigSecret().GetId() == "" {
		kubeconfigSecretName, found, err := unstructured.NestedString(hc.Object, "status", "kubeconfig", "name")
		if err != nil {
			return err
		}
		if found && kubeconfigSecretName != "" {
			kubeconfigID, err := t.createHubSecret(ctx, clusterName+"-kubeconfig", "cluster-kubeconfig",
				clusterRef.Namespace, kubeconfigSecretName, "kubeconfig",
				privatev1.SecretType_SECRET_TYPE_KUBECONFIG)
			if err != nil {
				return err
			}
			t.cluster.GetStatus().SetKubeconfigSecret(&privatev1.SecretLocalReference{
				Id:   kubeconfigID,
				Name: clusterName + "-kubeconfig",
			})
		}
	}

	if t.cluster.GetStatus().GetPasswordSecret().GetId() == "" {
		passwordSecretName, found, err := unstructured.NestedString(hc.Object, "status", "kubeadminPassword", "name")
		if err != nil {
			return err
		}
		if found && passwordSecretName != "" {
			passwordID, err := t.createHubSecret(ctx, clusterName+"-password", "cluster-password",
				clusterRef.Namespace, passwordSecretName, "password",
				privatev1.SecretType_SECRET_TYPE_OPAQUE)
			if err != nil {
				return err
			}
			t.cluster.GetStatus().SetPasswordSecret(&privatev1.SecretLocalReference{
				Id:   passwordID,
				Name: clusterName + "-password",
			})
		}
	}

	return nil
}

func (t *task) getHostedCluster(ctx context.Context, namespace, name string) (*unstructured.Unstructured, error) {
	object := &unstructured.Unstructured{}
	object.SetGroupVersionKind(gvks.HostedCluster)
	err := t.hubClient.Get(ctx, clnt.ObjectKey{
		Namespace: namespace,
		Name:      name,
	}, object)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return object, nil
}

func (t *task) createHubSecret(ctx context.Context, secretName, secretTypeLabel,
	k8sNamespace, k8sSecretName, k8sKey string, secretType privatev1.SecretType) (string, error) {
	secret := privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{
			Name:    secretName,
			Tenant:  t.cluster.GetMetadata().GetTenant(),
			Project: t.cluster.GetMetadata().GetProject(),
			Labels: map[string]string{
				labels.SecretType: secretTypeLabel,
			},
			Creator: systemCreator,
		}.Build(),
		Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
		Type:    secretType,
		Coordinates: map[string]string{
			coordinateHubID:      t.hubId,
			coordinateNamespace:  k8sNamespace,
			coordinateSecretName: k8sSecretName,
			coordinateKey:        k8sKey,
		},
	}.Build()

	resp, err := t.r.secretsClient.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: secret,
	}.Build())
	if err != nil {
		if isAlreadyExists(err) {
			return t.fetchExistingSecretID(ctx, secretName)
		}
		return "", fmt.Errorf("failed to create hub secret '%s': %w", secretName, err)
	}

	createdID := resp.GetObject().GetId()
	t.r.logger.DebugContext(ctx, "Created hub secret",
		slog.String("secret_name", secretName),
		slog.String("project", t.cluster.GetMetadata().GetProject()),
		slog.String("cluster_id", t.cluster.GetId()),
	)
	return createdID, nil
}

// fetchExistingSecretID fetches the ID of an existing secret with the given name, tenant, and project.
// This is a bit of a "loose" relationship that can exist as a transient state from a previously
// failed reconciler run.  Name + tenant + project should be unique and then we can persist
// the secret ID in the cluster status.
func (t *task) fetchExistingSecretID(ctx context.Context, secretName string) (string, error) {
	filter := fmt.Sprintf(
		`this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q`,
		secretName, t.cluster.GetMetadata().GetTenant(), t.cluster.GetMetadata().GetProject(),
	)
	listResp, listErr := t.r.secretsClient.List(ctx, privatev1.SecretsListRequest_builder{
		Filter: &filter,
		Limit:  new(int32(1)),
	}.Build())
	if listErr != nil {
		return "", fmt.Errorf("failed to resolve existing secret '%s': %w", secretName, listErr)
	}
	if len(listResp.GetItems()) == 0 {
		return "", fmt.Errorf("secret '%s' exists but could not be found", secretName)
	}
	existingID := listResp.GetItems()[0].GetId()
	t.r.logger.DebugContext(ctx, "Hub secret already exists",
		slog.String("secret_name", secretName),
		slog.String("project", t.cluster.GetMetadata().GetProject()),
		slog.String("cluster_id", t.cluster.GetId()),
	)
	return existingID, nil
}

func (t *task) deleteClusterSecrets(ctx context.Context) error {
	refs := []*privatev1.SecretLocalReference{
		t.cluster.GetStatus().GetKubeconfigSecret(),
		t.cluster.GetStatus().GetPasswordSecret(),
	}

	for _, ref := range refs {
		if ref == nil || ref.GetId() == "" {
			continue
		}

		_, err := t.r.secretsClient.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
			Id: ref.GetId(),
		}.Build())
		if err != nil {
			// Treat NotFound as success (idempotent cleanup)
			if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
				t.r.logger.DebugContext(ctx, "Hub secret already deleted",
					slog.String("secret_id", ref.GetId()),
					slog.String("secret_name", ref.GetName()),
					slog.String("cluster_id", t.cluster.GetId()),
				)
				continue
			}
			return fmt.Errorf("failed to delete hub secret '%s' for cluster '%s': %w",
				ref.GetId(), t.cluster.GetId(), err)
		}
		t.r.logger.DebugContext(ctx, "Deleted hub secret",
			slog.String("secret_id", ref.GetId()),
			slog.String("secret_name", ref.GetName()),
			slog.String("cluster_id", t.cluster.GetId()),
		)
	}

	return nil
}

func isAlreadyExists(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.AlreadyExists
}
