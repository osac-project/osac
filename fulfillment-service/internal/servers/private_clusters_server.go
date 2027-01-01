/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"

	"github.com/bits-and-blooms/bitset"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/exp/maps"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateClustersServerBuilder struct {
	logger                       *slog.Logger
	attributionLogic             auth.AttributionLogic
	tenancyLogic                 auth.TenancyLogic
	metricsRegisterer            prometheus.Registerer
	filterDesc                   protoreflect.MessageDescriptor
	addOnOperatorResolverFactory addOnOperatorResolverFactory
	networkingSettings           *NetworkingSettings
	secretStore                  vault.SecretStore
}

var _ privatev1.ClustersServer = (*PrivateClustersServer)(nil)

type PrivateClustersServer struct {
	privatev1.UnimplementedClustersServer
	logger                    *slog.Logger
	tenancyLogic              auth.TenancyLogic
	templatesDao              *dao.GenericDAO[*privatev1.ClusterTemplate]
	catalogItemsDao           *dao.GenericDAO[*privatev1.ClusterCatalogItem]
	clusterVersionsDao        *dao.GenericDAO[*privatev1.ClusterVersion]
	networkClassesDao         *dao.GenericDAO[*privatev1.NetworkClass]
	virtualNetworksDao        *dao.GenericDAO[*privatev1.VirtualNetwork]
	subnetsDao                *dao.GenericDAO[*privatev1.Subnet]
	securityGroupsDao         *dao.GenericDAO[*privatev1.SecurityGroup]
	natGatewaysDao            *dao.GenericDAO[*privatev1.NATGateway]
	externalIPPoolDao         *dao.GenericDAO[*privatev1.ExternalIPPool]
	externalIPDao             *dao.GenericDAO[*privatev1.ExternalIP]
	externalIPAttachmentDao   *dao.GenericDAO[*privatev1.ExternalIPAttachment]
	secretsDao                *dao.GenericDAO[*privatev1.Secret]
	clustersDao               *dao.GenericDAO[*privatev1.Cluster]
	addOnOperators            *addOnOperatorResourceResolver
	generic                   *GenericServer[*privatev1.Cluster]
	secretStore               vault.SecretStore
	lifecycle                 *externalIPLifecycle
	bareMetalInstanceTypesDao *dao.GenericDAO[*privatev1.BareMetalInstanceType]
	instanceTypesDao          *dao.GenericDAO[*privatev1.InstanceType]
	tenantsDao                *dao.GenericDAO[*privatev1.Tenant]
	settings                  NetworkingSettings
}

// SetSecretStore sets the store used to load Vault-backed SSH-key Secret data
// during reference validation.
func (b *PrivateClustersServerBuilder) SetSecretStore(value vault.SecretStore) *PrivateClustersServerBuilder {
	b.secretStore = value
	return b
}

func NewPrivateClustersServer() *PrivateClustersServerBuilder {
	return &PrivateClustersServerBuilder{}
}

func (b *PrivateClustersServerBuilder) SetLogger(value *slog.Logger) *PrivateClustersServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateClustersServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateClustersServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateClustersServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateClustersServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer used to register the metrics for the underlying database
// access objects. This is optional. If not set, no metrics will be recorded.
func (b *PrivateClustersServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateClustersServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateClustersServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateClustersServerBuilder {
	b.filterDesc = value
	return b
}

// SetAddOnOperatorResolverFactory sets the resolver policy used with the server-owned DAO.
func (b *PrivateClustersServerBuilder) SetAddOnOperatorResolverFactory(value addOnOperatorResolverFactory) *PrivateClustersServerBuilder {
	b.addOnOperatorResolverFactory = value
	return b
}

// SetNetworkingSettings sets the networking installation settings. This is optional; the default is
// DefaultNetworkingSettings.
func (b *PrivateClustersServerBuilder) SetNetworkingSettings(value NetworkingSettings) *PrivateClustersServerBuilder {
	b.networkingSettings = &value
	return b
}

type addOnOperatorResolverFactory func(*dao.GenericDAO[*privatev1.AddOnOperator]) *addOnOperatorResourceResolver

func (b *PrivateClustersServerBuilder) Build() (result *PrivateClustersServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	networkClassesDao, err := newNetworkClassesDAO(b.logger, b.tenancyLogic, b.metricsRegisterer)
	if err != nil {
		return
	}
	tenantsDao, err := newGuardDAO[*privatev1.Tenant](b.logger)
	if err != nil {
		return
	}

	// Total visibility is required to detect a caller-supplied identifier that
	// already exists, even in another tenant or in a deleting state, before the
	// candidate preparation writes the automatic SecurityGroup and ingress
	// allocation.
	clustersDao, err := newGuardDAO[*privatev1.Cluster](b.logger)
	if err != nil {
		return
	}
	// Create the templates DAO:
	templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the catalog items DAO:
	catalogItemsDao, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the private add-on operators DAO:
	addOnOperatorsDao, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	var addOnOperators *addOnOperatorResourceResolver
	if b.addOnOperatorResolverFactory != nil {
		addOnOperators = b.addOnOperatorResolverFactory(addOnOperatorsDao)
	} else {
		addOnOperators = newScopedAddOnOperatorResourceResolver(addOnOperatorsDao)
	}

	// Create the bare metal instance types DAO:
	bareMetalInstanceTypesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the cluster versions DAO:
	clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the networking resource DAOs:
	virtualNetworksDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	natGatewaysDao, err := dao.NewGenericDAO[*privatev1.NATGateway]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the ExternalIP DAOs:
	externalIPPoolDaoBuilder := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext)
	externalIPPoolDao, err := externalIPPoolDaoBuilder.Build()
	if err != nil {
		return
	}

	// Create the security groups DAO:
	securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	externalIPDaoBuilder := dao.NewGenericDAO[*privatev1.ExternalIP]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext)
	externalIPDao, err := externalIPDaoBuilder.Build()
	if err != nil {
		return
	}

	externalIPAttachmentDaoBuilder := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext)
	externalIPAttachmentDao, err := externalIPAttachmentDaoBuilder.Build()
	if err != nil {
		return
	}

	// Create the secrets DAO:
	secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	generic, err := NewGenericServer[*privatev1.Cluster]().
		SetLogger(b.logger).
		SetService(privatev1.Clusters_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}

	// Create and populate the object:
	result = &PrivateClustersServer{
		logger:                    b.logger,
		tenancyLogic:              b.tenancyLogic,
		templatesDao:              templatesDao,
		catalogItemsDao:           catalogItemsDao,
		bareMetalInstanceTypesDao: bareMetalInstanceTypesDao,
		instanceTypesDao:          instanceTypesDao,
		tenantsDao:                tenantsDao,
		settings:                  resolveNetworkingSettings(b.networkingSettings),
		clusterVersionsDao:        clusterVersionsDao,
		networkClassesDao:         networkClassesDao,
		virtualNetworksDao:        virtualNetworksDao,
		subnetsDao:                subnetsDao,
		securityGroupsDao:         securityGroupsDao,
		natGatewaysDao:            natGatewaysDao,
		externalIPPoolDao:         externalIPPoolDao,
		externalIPDao:             externalIPDao,
		externalIPAttachmentDao:   externalIPAttachmentDao,
		secretsDao:                secretsDao,
		clustersDao:               clustersDao,
		addOnOperators:            addOnOperators,
		generic:                   generic,
		secretStore:               b.secretStore,
	}
	result.lifecycle = newExternalIPLifecycle(
		externalIPDao,
		externalIPAttachmentDao,
		nil,
		externalIPPoolDao,
		nil,
		generic.dao,
		nil,
		nil,
	)
	return
}

func (s *PrivateClustersServer) List(ctx context.Context,
	request *privatev1.ClustersListRequest) (response *privatev1.ClustersListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateClustersServer) Get(ctx context.Context,
	request *privatev1.ClustersGetRequest) (response *privatev1.ClustersGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateClustersServer) Create(ctx context.Context, request *privatev1.ClustersCreateRequest) (response *privatev1.ClustersCreateResponse, err error) {
	// A retried create with a caller-supplied identifier must be refused as a
	// duplicate before the candidate preparation allocates the automatic
	// SecurityGroup and guest ingress address. Otherwise a lost response for a
	// create that used the last ingress address is reported as a networking
	// failure instead of the duplicate it is.
	if object := request.GetObject(); object.GetId() != "" {
		if err = s.rejectExistingClusterID(ctx, object.GetId(), object.GetMetadata().GetName()); err != nil {
			return
		}
	}
	// The CaaS automatic SecurityGroup and ingress allocation are created in
	// prepareCreate, before the generic DAO would normally assign an ID. Assign
	// the server-owned Cluster ID now so all transaction-owned records can use
	// the same stable owner key.
	request = prepareClusterCreateRequest(request)
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _ *privatev1.Cluster, candidate *privatev1.Cluster) error {
		return s.prepareCreate(ctx, candidate)
	})
	if err != nil {
		return
	}
	cluster := response.GetObject()
	if isDryRun(ctx) || !cluster.GetSpec().GetAutoExternalIpAttachment() {
		return
	}
	err = s.autoProvisionExternalIPs(ctx, cluster)
	if err != nil {
		if tx, txErr := database.TxFromContext(ctx); txErr == nil {
			tx.ReportError(&err)
		}
	}
	return
}

// rejectExistingClusterID returns the same duplicate error the generic insert
// would produce, but without running the candidate preparation that writes
// transaction-owned rows. A dry run never inserts, so it keeps returning the
// candidate without a duplicate check.
func (s *PrivateClustersServer) rejectExistingClusterID(ctx context.Context, id, name string) error {
	if isDryRun(ctx) {
		return nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return ConvertDAOErrorToGRPC(err, "create", id)
	}
	var conflict error
	// A missing identifier is the expected case for a normal create. Run the
	// read in a savepoint so the DAO's not-found report doesn't mark the create
	// transaction for rollback.
	err = tx.Savepoint(ctx, func(spCtx context.Context) error {
		_, getErr := s.clustersDao.Get().SetId(id).Do(spCtx)
		if getErr == nil {
			conflict = ConvertDAOErrorToGRPC(&dao.ErrAlreadyExists{
				Kind: dao.KindNameFor(dao.TableNameFor("Cluster")),
				ID:   id,
				Name: name,
			}, "create", id)
			return nil
		}
		if _, notFound := errors.AsType[*dao.ErrNotFound](getErr); notFound {
			return nil
		}
		return getErr
	})
	if err != nil {
		return ConvertDAOErrorToGRPC(err, "create", id)
	}
	return conflict
}

// rejectExistingClusterName returns the duplicate error the name uniqueness
// constraint would produce for a retry that carries no identifier. Such a
// retry gets a fresh identifier from the server, so the identifier check can't
// recognize it, while the uniqueness scope of names is tenant, project and name.
func (s *PrivateClustersServer) rejectExistingClusterName(ctx context.Context, cluster *privatev1.Cluster) error {
	metadata := cluster.GetMetadata()
	name := metadata.GetName()
	if isDryRun(ctx) || name == "" {
		return nil
	}
	response, err := s.clustersDao.List().
		SetFilter(fmt.Sprintf(
			"this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q",
			name, metadata.GetTenant(), metadata.GetProject())).
		SetLimit(1).
		Do(ctx)
	if err != nil {
		return ConvertDAOErrorToGRPC(err, "create", cluster.GetId())
	}
	if len(response.GetItems()) == 0 {
		return nil
	}
	return ConvertDAOErrorToGRPC(&dao.ErrAlreadyExists{
		Kind: dao.KindNameFor(dao.TableNameFor("Cluster")),
		ID:   cluster.GetId(),
		Name: name,
	}, "create", cluster.GetId())
}

func prepareClusterCreateRequest(request *privatev1.ClustersCreateRequest) *privatev1.ClustersCreateRequest {
	request = proto.Clone(request).(*privatev1.ClustersCreateRequest)
	if request.GetObject() == nil {
		request.SetObject(&privatev1.Cluster{})
	}
	if request.GetObject().GetId() == "" {
		request.GetObject().SetId(uuid.New())
	}
	metadata := request.GetObject().GetMetadata()
	if metadata == nil {
		metadata = &privatev1.Metadata{}
		request.GetObject().SetMetadata(metadata)
	}
	if !slices.Contains(metadata.GetFinalizers(), finalizers.Controller) {
		metadata.SetFinalizers(append(metadata.GetFinalizers(), finalizers.Controller))
	}
	return request
}

// prepareCreate fills the new Cluster before it is stored. It selects either a published
// Catalog Item or a direct Template, applies Catalog rules and Template defaults, then
// checks the resulting network, node sets, and other required inputs.
func (s *PrivateClustersServer) prepareCreate(ctx context.Context, candidate *privatev1.Cluster) (err error) {
	// Ensure sane defaults:
	s.setDefaults(candidate)
	if err = validateClusterEndpointAddresses(candidate.GetStatus(), nil); err != nil {
		return
	}
	// Get the spec:
	spec := candidate.GetSpec()
	sshKeyCallerSupplied := spec.GetSshKey() != nil

	// Validate duplicate conditions first:
	err = s.validateNoDuplicateConditions(candidate)
	if err != nil {
		return
	}

	template, catalogItemSSHKey, err := s.resolveCreationSource(ctx, candidate)
	if err != nil {
		return err
	}
	clusterVersion, err := s.applyClusterTemplate(ctx, candidate, template)
	if err != nil {
		return
	}
	supportsAutomaticCAASEndpoints := template.GetCapabilities()[supportsAutomaticCAASEndpointsCapability]
	candidate.GetSpec().SetSupportsAutomaticCaasEndpoints(supportsAutomaticCAASEndpoints)
	if supportsAutomaticCAASEndpoints {
		if spec := candidate.GetSpec(); spec.HasAutoExternalIpAttachment() && !spec.GetAutoExternalIpAttachment() {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"spec.auto_external_ip_attachment must be omitted or true for templates that support automatic CaaS endpoints")
		}
		// The template declares that the cluster uses the automatic CaaS
		// endpoint lifecycle. Persist that contract so the ClusterOrder
		// reconciler creates both endpoints when provider networking is enabled.
		candidate.GetSpec().SetAutoExternalIpAttachment(true)
	}
	if spec.GetSshKey() != nil {
		trustedSSHKey := catalogItemSSHKey
		if !sshKeyCallerSupplied && trustedSSHKey == nil {
			trustedSSHKey = template.GetSpecDefaults().GetSshKey()
		}
		canonical, keyErr := resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(ctx, s.logger, s.secretsDao,
			s.secretStore, s.tenancyLogic, candidate.GetMetadata(), spec.GetSshKey(), trustedSSHKey)
		if keyErr != nil {
			return keyErr
		}
		spec.SetSshKey(canonical)
	}

	if err = s.validateAndExpandAddOnOperators(ctx, candidate, clusterVersion); err != nil {
		return
	}

	if err = s.applyDefaultNetworkAttachment(ctx, candidate); err != nil {
		return
	}

	// Resolve fabric_interface after defaulting the attachment. The value is
	// persisted on create, while attachment-only updates must not re-read or
	// rewrite the selected hardware interface.
	if spec.GetNetworkAttachment() != nil {
		if err = s.resolveFabricInterfaces(ctx, candidate); err != nil {
			return
		}
	}

	if err = s.validateNetworkAttachmentState(ctx, candidate); err != nil {
		return
	}
	if err = s.validateClusterNATGatewayReady(ctx, candidate); err != nil {
		return
	}
	if err = s.prepareAutomaticClusterNetworking(ctx, candidate); err != nil {
		return
	}
	nodeSetStatus := make(map[string]*privatev1.ClusterNodeSetStatus, len(spec.GetNodeSets()))
	for name := range spec.GetNodeSets() {
		status := &privatev1.ClusterNodeSetStatus{}
		status.SetVersion(cloneMessage(spec.GetVersion()))
		nodeSetStatus[name] = status
	}
	candidate.GetStatus().SetNodeSets(nodeSetStatus)
	setClusterUpgradeAdmissible(candidate.GetStatus(), nil, false, clusterUpgradeReasonAwaitingReadiness,
		clusterUpgradeMessageAwaitingReadiness)

	return
}

const supportsAutomaticCAASEndpointsCapability = "supports_automatic_caas_endpoints"

// resolveCreationSource accepts exactly one provisioning source: spec.catalog_item or
// spec.template. For a Catalog Item it finds the item's Template and applies its field rules;
// for a direct Template it resolves that reference under the Cluster's assigned tenant/project.
// It also returns an SSH key supplied by a Catalog Item policy when the caller omitted that field.
func (s *PrivateClustersServer) resolveCreationSource(ctx context.Context,
	candidate *privatev1.Cluster) (*privatev1.ClusterTemplate, *privatev1.SecretReference, error) {
	spec := candidate.GetSpec()
	if spec.GetCatalogItem() != nil && spec.GetTemplate() != nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"catalog_item and template are mutually exclusive")
	}
	if spec.GetCatalogItem() != nil {
		return s.resolveCatalogItem(ctx, candidate)
	}
	if spec.GetTemplate() == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "template is mandatory")
	}
	template, err := resolveAndCanonicalizeReference(ctx, s.templatesDao, candidate.GetMetadata(), spec.GetTemplate(),
		"template", grpccodes.InvalidArgument)
	return template, nil, err
}

// Update validates a partial cluster update and merges accepted
// upgrade feedback.
func (s *PrivateClustersServer) Update(ctx context.Context,
	request *privatev1.ClustersUpdateRequest) (response *privatev1.ClustersUpdateResponse, err error) {
	if err = s.validateNoDuplicateConditions(request.GetObject()); err != nil {
		return
	}
	// Version validation canonicalizes selected references; keep the caller's request intact.
	request = proto.Clone(request).(*privatev1.ClustersUpdateRequest)
	resolvedTarget, err := s.validateClusterUpdateRequest(ctx, request)
	if err != nil {
		return
	}
	// Upgrade-history updates identify the attempt and component, then supply its
	// changed state and transition time.
	// Merge the stored audit fields before validating the completed candidate.
	err = s.generic.updateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context,
		current, candidate *privatev1.Cluster) error {
		// The generic path holds the cluster's row lock here, so the state check and the
		// candidate see the row the update writes:
		if err := validateClusterStateForSpecUpdate(request.GetUpdateMask(), current); err != nil {
			return err
		}
		if err := s.prepareUpdatedCluster(ctx, current, candidate, request, resolvedTarget); err != nil {
			return err
		}
		return warnOrRollback(ctx, s.logger,
			"Failed to enqueue cluster lifecycle notification",
			"failed to enqueue lifecycle notification",
			func() error {
				return enqueueClusterLifecycleNotification(ctx, current, candidate)
			})
	}, true)
	return
}

// validateClusterUpdateRequest validates an update request and returns the
// ClusterVersion resolved during version validation.
func (s *PrivateClustersServer) validateClusterUpdateRequest(ctx context.Context,
	request *privatev1.ClustersUpdateRequest) (*privatev1.ClusterVersion, error) {
	if err := validateNodeSetVersionStatusUpdate(request); err != nil {
		return nil, err
	}
	resolvedTarget, err := s.validateVersionUpdate(ctx, request)
	if err != nil {
		return nil, err
	}
	if err := s.validateAutoExternalIPImmutability(ctx, request); err != nil {
		return nil, err
	}
	if err := s.validateSpecUpdateRequest(request); err != nil {
		return nil, err
	}
	return resolvedTarget, nil
}

// prepareUpdatedCluster applies server-owned defaults and validation to the
// completed update candidate before it is persisted.
func (s *PrivateClustersServer) prepareUpdatedCluster(ctx context.Context, current, candidate *privatev1.Cluster,
	request *privatev1.ClustersUpdateRequest, resolvedTarget *privatev1.ClusterVersion) error {
	if current.GetMetadata().GetTenant() != candidate.GetMetadata().GetTenant() {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'metadata.tenant' is immutable")
	}
	if deleteAlreadyAccepted(current.GetMetadata()) {
		// Feedback can still describe a running ClusterOrder while external access is cleaned up.
		// Keep the deletion state and transition time while merging the other fields.
		if !candidate.HasStatus() {
			candidate.SetStatus(&privatev1.ClusterStatus{})
		}
		candidate.GetStatus().SetState(current.GetStatus().GetState())
		candidate.GetStatus().SetStateTransitionTime(current.GetStatus().GetStateTransitionTime())
		repairClusterDeletingStatus(candidate)
	}
	// An unmasked metadata-only request omits spec. Keep the stored spec so its
	// version and node sets are not interpreted as a metering-relevant change.
	if request.GetUpdateMask() == nil && request.GetObject().GetSpec() == nil && current.GetSpec() != nil {
		candidate.SetSpec(proto.Clone(current.GetSpec()).(*privatev1.ClusterSpec))
	}
	if err := validateClusterEndpointAddresses(candidate.GetStatus(), request.GetUpdateMask()); err != nil {
		return err
	}
	if err := validateClusterNetworkAttachmentImmutability(current, candidate, request.GetUpdateMask()); err != nil {
		return err
	}
	if candidateAddress := candidate.GetSpec().GetIngressAllocatedAddress(); candidateAddress != "" &&
		candidateAddress != current.GetSpec().GetIngressAllocatedAddress() {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"spec.ingress_allocated_address is assigned by Fulfillment and cannot be changed")
	}
	// The address is server-owned and absent from public Cluster specs. Keep
	// the stored value when an update candidate omits it.
	candidate.GetSpec().SetIngressAllocatedAddress(current.GetSpec().GetIngressAllocatedAddress())
	if err := validateClusterTemplateImmutability(current, candidate, request.GetUpdateMask()); err != nil {
		return err
	}
	mask := request.GetUpdateMask()
	sizeOnlyNodeSets := len(mask.GetPaths()) > 0 && s.isUpdatingOnlySizes(mask)
	if err := s.prepareUpdatedClusterNodeSets(ctx, current, candidate, mask, sizeOnlyNodeSets); err != nil {
		return err
	}
	mergeClusterUpgradeHistory(current, candidate, mask,
		request.GetObject().GetStatus().GetUpgradeAttemptId(),
		request.GetObject().GetStatus().GetActiveUpgradeAttempt())
	preserveNodeSetVersions(current, candidate)
	s.initializeAddedNodeSetVersions(current, candidate)
	if err := s.prepareClusterVersionChange(ctx, current, candidate, mask, resolvedTarget); err != nil {
		return err
	}
	advanceClusterUpgradeAfterControlPlaneSuccess(candidate)
	reconcileClusterUpgradeAdmissibility(current, candidate)
	if err := s.validateUpdatedClusterSpec(ctx, current, candidate, mask); err != nil {
		return err
	}
	return s.prepareUpdatedClusterReferences(ctx, current, candidate, mask, sizeOnlyNodeSets)
}

// initializeAddedNodeSetVersions pins newly added node sets to the selected
// ClusterVersion. Their observed version remains empty until operator
// feedback reports the NodePool baseline.
func (s *PrivateClustersServer) initializeAddedNodeSetVersions(current, candidate *privatev1.Cluster) {
	selectedVersion := candidate.GetSpec().GetVersion()
	if selectedVersion == nil {
		return
	}
	for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
		if current.GetSpec().GetNodeSets()[name] != nil || nodeSet == nil {
			continue
		}
		status := ensureClusterNodeSetStatus(candidate, name)
		status.SetVersion(cloneMessage(selectedVersion))
		status.SetObservedVersion("")
	}
}

func (s *PrivateClustersServer) validateUpdatedClusterSpec(ctx context.Context, current, candidate *privatev1.Cluster,
	mask *fieldmaskpb.FieldMask) error {
	if updateIncludesField(mask, "spec.ssh_key") {
		existingKey := current.GetSpec().GetSshKey()
		candidateKey := candidate.GetSpec().GetSshKey()
		if !sameImmutableSSHKeyReference(existingKey, candidateKey, current.GetMetadata().GetTenant()) {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"cannot change spec.ssh_key: ssh_key is immutable after creation")
		}
		if existingKey != nil {
			candidate.GetSpec().SetSshKey(cloneMessage(existingKey))
		}
	}
	const supportsAutomaticCAASEndpointsPath = "spec.supports_automatic_caas_endpoints"
	currentSupportsAutomaticCAASEndpoints := current.GetSpec().GetSupportsAutomaticCaasEndpoints()
	candidateSupportsAutomaticCAASEndpoints := candidate.GetSpec().GetSupportsAutomaticCaasEndpoints()
	if updateIncludesField(mask, supportsAutomaticCAASEndpointsPath) &&
		currentSupportsAutomaticCAASEndpoints != candidateSupportsAutomaticCAASEndpoints &&
		(!isPublicAPIView(ctx) || updateMaskIncludesExactPath(mask, supportsAutomaticCAASEndpointsPath)) {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"cannot change spec.supports_automatic_caas_endpoints: template capability is immutable")
	}
	// The capability is server-owned and absent from public Cluster specs. Keep
	// it when a parent-spec mask or full-object update replaces the public spec.
	candidate.GetSpec().SetSupportsAutomaticCaasEndpoints(currentSupportsAutomaticCAASEndpoints)
	if err := s.validateAddOnOperatorImmutability(current, candidate, mask); err != nil {
		return err
	}
	if err := utils.ValidateClusterSpecFields(candidate.GetSpec()); err != nil {
		return err
	}
	return nil
}

func (s *PrivateClustersServer) prepareUpdatedClusterReferences(ctx context.Context,
	current, candidate *privatev1.Cluster, mask *fieldmaskpb.FieldMask, sizeOnlyNodeSets bool) error {
	if err := s.validateUpdatedClusterNetworkCIDRs(ctx, candidate, mask); err != nil {
		return err
	}
	// An explicit size-only update keeps the existing hardware type and fabric interface.
	// Re-resolving here would prevent scaling legacy clusters with tenant-scoped BMITs.
	if s.updateAffectsNodeSets(mask) && candidate.GetSpec().GetNetworkAttachment() != nil && !sizeOnlyNodeSets {
		if err := s.resolveFabricInterfaces(ctx, candidate); err != nil {
			return err
		}
	}
	if updateIncludesField(mask, "spec.network_attachment.security_groups") {
		if err := s.validateNetworkAttachmentState(ctx, candidate); err != nil {
			return err
		}
	}
	if !proto.Equal(current.GetSpec().GetPullSecretSecret(), candidate.GetSpec().GetPullSecretSecret()) {
		ref := candidate.GetSpec().GetPullSecretSecret()
		allowShared := ref.GetId() != "" && ref.GetId() == current.GetSpec().GetPullSecretSecret().GetId()
		if err := s.validatePullSecretSecret(ctx, candidate, allowShared); err != nil {
			return err
		}
	}
	if (mask == nil || updateIncludesField(mask, "spec.supports_automatic_caas_endpoints") ||
		updateIncludesField(mask, "spec.network_attachment")) &&
		candidate.GetSpec().GetSupportsAutomaticCaasEndpoints() &&
		!current.GetMetadata().HasDeletionTimestamp() {
		attachment := candidate.GetSpec().GetNetworkAttachment()
		if attachment != nil && refKey(attachment.GetSubnet()) != "" {
			subnet, err := resolveNetworkingReference(ctx, s.subnetsDao, candidate.GetMetadata(),
				attachment.GetSubnet(), "subnet", grpccodes.NotFound, false)
			if err != nil {
				return err
			}
			virtualNetworkID := refKey(subnet.GetSpec().GetVirtualNetwork())
			if virtualNetworkID == "" {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"spec.network_attachment.subnet '%s' has no VirtualNetwork", subnet.GetId())
			}
			virtualNetwork, err := lockRecord(ctx, s.virtualNetworksDao, virtualNetworkID)
			if err != nil {
				return err
			}
			if virtualNetwork.GetMetadata().HasDeletionTimestamp() {
				return grpcstatus.Errorf(grpccodes.FailedPrecondition,
					"VirtualNetwork '%s' is being deleted", virtualNetworkID)
			}
			if s.settings.ProvisioningEnabled && virtualNetwork.GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
				return grpcstatus.Errorf(grpccodes.FailedPrecondition,
					"VirtualNetwork '%s' is not READY", virtualNetworkID)
			}
			subnet, err = lockRecord(ctx, s.subnetsDao, subnet.GetId())
			if err != nil {
				return err
			}
			if err := s.createAutomaticClusterSecurityGroup(ctx, candidate, subnet, virtualNetworkID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *PrivateClustersServer) validateUpdatedClusterNetworkCIDRs(
	ctx context.Context, candidate *privatev1.Cluster, mask *fieldmaskpb.FieldMask,
) error {
	if !updateIncludesField(mask, "spec.network.pod_cidr", "spec.network.service_cidr") ||
		updateIncludesField(mask, "spec.network_attachment.security_groups") {
		return nil
	}
	attachment := candidate.GetSpec().GetNetworkAttachment()
	if attachment == nil || refKey(attachment.GetSubnet()) == "" {
		return nil
	}
	subnet, err := resolveNetworkingReference(ctx, s.subnetsDao, candidate.GetMetadata(),
		attachment.GetSubnet(), "subnet", grpccodes.NotFound, false)
	if err != nil {
		return err
	}
	virtualNetworkID := refKey(subnet.GetSpec().GetVirtualNetwork())
	virtualNetwork, err := lockRecord(ctx, s.virtualNetworksDao, virtualNetworkID)
	if err != nil {
		return err
	}
	return rejectClusterCIDROverlap(virtualNetwork, candidate)
}

func rejectClusterCIDROverlap(virtualNetwork *privatev1.VirtualNetwork, cluster *privatev1.Cluster) error {
	virtualNetworkCIDR, err := netip.ParsePrefix(virtualNetwork.GetSpec().GetIpv4Cidr())
	if err != nil {
		return nil
	}
	for _, cidr := range clusterCIDRs(cluster) {
		clusterCIDR, parseErr := netip.ParsePrefix(cidr)
		if parseErr == nil && virtualNetworkCIDR.Overlaps(clusterCIDR) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cluster network CIDR %q overlaps VirtualNetwork '%s' CIDR %q",
				cidr, virtualNetwork.GetId(), virtualNetworkCIDR.String())
		}
	}
	return nil
}

// prepareUpdatedClusterNodeSets allows node sets to be added, removed, or scaled
// while keeping at least one node set and the cluster's original worker kind.
// Worker configurations are checked on the merged object that will be saved.
func (s *PrivateClustersServer) prepareUpdatedClusterNodeSets(
	ctx context.Context, current, candidate *privatev1.Cluster,
	mask *fieldmaskpb.FieldMask, sizeOnlyNodeSets bool,
) error {
	if !s.updateAffectsNodeSets(mask) {
		return nil
	}
	if err := s.validateAtLeastOneNodeSet(candidate.GetSpec().GetNodeSets()); err != nil {
		return err
	}
	for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
		existing := current.GetSpec().GetNodeSets()[name]
		if err := s.prepareUpdatedNodeSetHardware(ctx, name, existing, nodeSet, sizeOnlyNodeSets); err != nil {
			return err
		}
	}
	if clusterHasVirtualMachineWorkers(current) != clusterHasVirtualMachineWorkers(candidate) {
		return grpcstatus.Error(grpccodes.InvalidArgument, "cannot change cluster worker kind: worker kind is immutable")
	}
	return nil
}

func (s *PrivateClustersServer) validateSpecUpdateRequest(request *privatev1.ClustersUpdateRequest) error {
	updateMask := request.GetUpdateMask()
	if updateMask != nil && len(updateMask.GetPaths()) > 0 &&
		updateIncludesField(updateMask, "spec") && request.GetObject().GetSpec() == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "object and spec are required")
	}
	return nil
}

func (s *PrivateClustersServer) Delete(ctx context.Context,
	request *privatev1.ClustersDeleteRequest) (response *privatev1.ClustersDeleteResponse, err error) {
	id := request.GetId()
	if id == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "identifier is mandatory")
	}
	// Cluster updates lock the Cluster before validating and locking the
	// NetworkAttachment Subnet. Delete follows the same order so a concurrent
	// security-group update cannot deadlock while it waits for the Cluster row.
	cluster, err := lockLifecycleResource(auth.ContextForMutationTarget(ctx), s.generic.dao, id, "Cluster")
	if err != nil {
		return
	}
	if deleteAlreadyAccepted(cluster.GetMetadata()) {
		// Repair records accepted before Delete persisted the state, without restarting cleanup.
		if cluster.GetStatus().GetState() != privatev1.ClusterState_CLUSTER_STATE_DELETING {
			repairClusterDeletingStatus(cluster)
			updated, err := s.generic.dao.Update().SetObject(cluster).Do(ctx)
			if err != nil {
				return nil, failWithRollback(ctx, translateLifecycleError(err))
			}
			cluster = updated.GetObject()
		}
		return privatev1.ClustersDeleteResponse_builder{Object: cluster}.Build(), nil
	}
	subnetRef := cluster.GetSpec().GetNetworkAttachment().GetSubnet()
	if subnetID := subnetRef.GetId(); subnetID != "" {
		if _, _, err = lockRecordIfPresent(ctx, s.subnetsDao, subnetID); err != nil {
			return nil, err
		}
	}
	if err = s.lifecycle.rejectManualAttachmentDelete(ctx, "Cluster", id, cluster.GetMetadata()); err != nil {
		return
	}
	if cluster.GetSpec().GetAutoExternalIpAttachment() {
		err = s.autoCleanupExternalIP(ctx, id)
		if err != nil {
			return nil, failWithRollback(ctx, err)
		}
	}
	if err = markDeleting(ctx, s.generic.dao, cluster); err != nil {
		return nil, failWithRollback(ctx, err)
	}
	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return nil, failWithRollback(ctx, err)
	}
	return
}

func repairClusterDeletingStatus(cluster *privatev1.Cluster) {
	if cluster.GetStatus().GetState() == privatev1.ClusterState_CLUSTER_STATE_DELETING {
		return
	}
	setDeletingStatus(cluster)
	// Match the storage trigger's precision so the repair response agrees with a fresh read.
	cluster.GetStatus().GetStateTransitionTime().Nanos = 0
}

func (s *PrivateClustersServer) autoCleanupExternalIP(ctx context.Context, clusterID string) error {
	filter := autoCreatedExternalIPAttachmentFilter(clusterID)
	listResp, err := s.externalIPAttachmentDao.List().SetFilter(filter).Do(ctx)
	if err != nil {
		return fmt.Errorf("auto_external_ip_attachment cleanup: failed to list attachments: %w", err)
	}

	for _, attachment := range listResp.GetItems() {
		attachmentID := attachment.GetId()
		eipRef := attachment.GetSpec().GetExternalIp()
		eipID := refKey(eipRef)

		if eipID != "" {
			err = s.lifecycle.deleteAttachmentAndExternalIP(ctx, attachmentID, eipID)
		} else {
			_, err = s.lifecycle.deleteAttachment(ctx, attachmentID)
		}
		if err != nil {
			return fmt.Errorf("auto_external_ip_attachment cleanup: %w", err)
		}
	}

	if err := s.lifecycle.deleteAutoCreatedExternalIPs(ctx, clusterID); err != nil {
		return fmt.Errorf("auto_external_ip_attachment cleanup: %w", err)
	}

	return nil
}

func (s *PrivateClustersServer) Signal(ctx context.Context,
	request *privatev1.ClustersSignalRequest) (response *privatev1.ClustersSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

func (s *PrivateClustersServer) ReserveOrderName(ctx context.Context, request *privatev1.ClustersReserveOrderNameRequest) (*privatev1.ClustersReserveOrderNameResponse, error) {
	if !auth.IsControllerServiceAccount(ctx) {
		return nil, grpcstatus.Error(grpccodes.PermissionDenied, "only the Fulfillment controller can reserve ClusterOrder names")
	}
	if request.GetClusterId() == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "cluster ID is required")
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to obtain transaction for ClusterOrder name reservation")
	}
	name, err := database.ReserveClusterOrderName(ctx, tx, request.GetClusterId())
	if errors.Is(err, database.ErrClusterOrderNameUnavailable) {
		return nil, grpcstatus.Error(grpccodes.ResourceExhausted, err.Error())
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to reserve ClusterOrder name", "error", err)
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to reserve ClusterOrder name")
	}
	return privatev1.ClustersReserveOrderNameResponse_builder{Name: name}.Build(), nil
}

func (s *PrivateClustersServer) SyncOrderNameActivity(ctx context.Context, request *privatev1.ClustersSyncOrderNameActivityRequest) (*privatev1.ClustersSyncOrderNameActivityResponse, error) {
	if !auth.IsControllerServiceAccount(ctx) {
		return nil, grpcstatus.Error(grpccodes.PermissionDenied, "only the Fulfillment controller can sync ClusterOrder name activity")
	}
	if request.GetClusterId() == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "cluster ID is required")
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to obtain transaction for ClusterOrder name activity")
	}
	if err := database.SyncClusterOrderNameActivity(ctx, tx, request.GetClusterId(), request.GetActiveName()); err != nil {
		s.logger.ErrorContext(ctx, "Failed to sync ClusterOrder name activity", "error", err)
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to sync ClusterOrder name activity")
	}
	return &privatev1.ClustersSyncOrderNameActivityResponse{}, nil
}

func (s *PrivateClustersServer) OrderNameInventory(ctx context.Context, request *privatev1.ClustersOrderNameInventoryRequest) (*privatev1.ClustersOrderNameInventoryResponse, error) {
	if !auth.IsControllerServiceAccount(ctx) {
		return nil, grpcstatus.Error(grpccodes.PermissionDenied, "only the Fulfillment controller can check ClusterOrder name inventory")
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to obtain transaction for ClusterOrder name inventory")
	}
	complete, err := database.ClusterOrderNameInventory(ctx, tx, request.GetMarkComplete())
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to sync ClusterOrder name inventory", "error", err)
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to sync ClusterOrder name inventory")
	}
	return privatev1.ClustersOrderNameInventoryResponse_builder{Complete: complete}.Build(), nil
}

func (s *PrivateClustersServer) setDefaults(cluster *privatev1.Cluster) {
	if !cluster.HasSpec() {
		cluster.SetSpec(&privatev1.ClusterSpec{})
	}
	if !cluster.HasStatus() {
		cluster.SetStatus(&privatev1.ClusterStatus{})
	}
}

func validateClusterEndpointAddresses(status *privatev1.ClusterStatus, updateMask *fieldmaskpb.FieldMask) error {
	for _, field := range []struct {
		path  string
		value string
	}{
		{path: "status.api_endpoint", value: status.GetApiEndpoint()},
		{path: "status.ingress_endpoint", value: status.GetIngressEndpoint()},
	} {
		if updateIncludesField(updateMask, field.path) {
			if err := validateCanonicalIPv4Address(field.path, field.value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *PrivateClustersServer) validatePullSecretSecret(
	ctx context.Context, cluster *privatev1.Cluster, allowShared bool,
) error {
	ref := cluster.GetSpec().GetPullSecretSecret()
	if ref == nil {
		return nil
	}
	if ref.GetId() == "" && ref.GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "pull_secret_secret must specify id or name")
	}
	identifier := refKey(ref)
	metadata := cluster.GetMetadata()
	var secret *privatev1.Secret
	var err error
	if allowShared {
		sharedMetadata := privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build()
		secret, err = resolveAndCanonicalizeReference(ctx, s.secretsDao, sharedMetadata, ref, "pull_secret_secret", grpccodes.NotFound)
		if err != nil && grpcstatus.Code(err) != grpccodes.NotFound {
			return err
		}
	}
	if secret == nil {
		secret, err = resolveAndCanonicalizeReference(ctx, s.secretsDao, metadata, ref, "pull_secret_secret", grpccodes.InvalidArgument)
		if err != nil {
			return err
		}
	}
	return validateResolvedSecretLifecycleAndType(secret, identifier, "pull_secret_secret",
		privatev1.SecretType_SECRET_TYPE_PULL_SECRET)
}

// ensureClusterVersion makes sure the cluster spec has a usable version reference: if the user didn't provide one, it
// resolves the system default.
func (s *PrivateClustersServer) ensureClusterVersion(
	ctx context.Context,
	cluster *privatev1.Cluster,
) (*privatev1.ClusterVersion, error) {
	versionRef := cluster.GetSpec().GetVersion()
	if versionRef != nil {
		version, err := resolveAndCanonicalizeReference(ctx, s.clusterVersionsDao, cluster.GetMetadata(), versionRef, "version", grpccodes.InvalidArgument)
		if err != nil {
			return nil, err
		}
		if err := validateResolvedClusterVersion(version, version.GetMetadata().GetName(), ""); err != nil {
			return nil, err
		}
		return version, nil
	}
	version, err := resolveDefaultClusterVersion(ctx, s.logger, s.clusterVersionsDao)
	if err != nil {
		return nil, err
	}
	cluster.GetSpec().SetVersion(buildClusterVersionReference(version))
	return version, nil
}

// findClusterCondition returns the first condition of the requested type, or nil
// when no such condition exists.
func findClusterCondition(conditions []*privatev1.ClusterCondition,
	conditionType privatev1.ClusterConditionType) *privatev1.ClusterCondition {
	for _, condition := range conditions {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

// conditionIsTrue reports whether a condition explicitly has status TRUE. Both
// FALSE and UNSPECIFIED are treated as not true.
func conditionIsTrue(condition *privatev1.ClusterCondition) bool {
	return condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE
}

func (s *PrivateClustersServer) validateNoDuplicateConditions(object *privatev1.Cluster) error {
	conditions := object.GetStatus().GetConditions()
	if conditions == nil {
		return nil
	}
	conditionTypes := &bitset.BitSet{}
	for _, condition := range conditions {
		conditionType := condition.GetType()
		if conditionTypes.Test(uint(conditionType)) { // #nosec G115 -- proto enum, non-negative
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"condition '%s' is duplicated",
				conditionType.String(),
			)
		}
		conditionTypes.Set(uint(conditionType)) // #nosec G115 -- proto enum, non-negative
	}
	return nil
}

// getExistingCluster fetches the existing cluster from the database.
// Returns the cluster, a boolean indicating if it was found, and any error that occurred.
func (s *PrivateClustersServer) getExistingCluster(ctx context.Context,
	request *privatev1.ClustersUpdateRequest) (*privatev1.Cluster, bool, error) {
	cluster := request.GetObject()
	if cluster == nil {
		return nil, false, nil
	}
	id := cluster.GetId()
	if id == "" {
		return nil, false, nil
	}
	getResponse, err := s.generic.dao.Get().
		SetId(id).
		Do(ctx)
	if err != nil {
		return nil, false, err
	}
	existingCluster := getResponse.GetObject()
	return existingCluster, true, nil
}

// clusterStateAllowsSpecUpdate reports whether the reconciler can process a cluster
// in this state. UNSPECIFIED is included because creation defaults transition it
// to PROGRESSING.
func clusterStateAllowsSpecUpdate(state privatev1.ClusterState) bool {
	return state == privatev1.ClusterState_CLUSTER_STATE_UNSPECIFIED ||
		state == privatev1.ClusterState_CLUSTER_STATE_PROGRESSING ||
		state == privatev1.ClusterState_CLUSTER_STATE_READY
}

// validateClusterStateForSpecUpdate rejects a spec change while the cluster is in a terminal or
// non-reconcilable state. The caller passes the stored cluster, read under the update's row
// lock, so a concurrent status change can't slip under the check before the update writes the
// spec.
func validateClusterStateForSpecUpdate(mask *fieldmaskpb.FieldMask, current *privatev1.Cluster) error {
	if !updateIncludesField(mask, "spec") {
		return nil
	}
	state := current.GetStatus().GetState()
	if !clusterStateAllowsSpecUpdate(state) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot update cluster spec when cluster state is %s",
			state,
		)
	}
	return nil
}

// updateAffectsNodeSets checks if the update mask indicates that node_sets are being modified.
func (s *PrivateClustersServer) updateAffectsNodeSets(updateMask *fieldmaskpb.FieldMask) bool {
	return updateIncludesField(updateMask, "spec.node_sets")
}

// isUpdatingOnlySizes checks if the update mask is only modifying size fields of node sets.
func (s *PrivateClustersServer) isUpdatingOnlySizes(updateMask *fieldmaskpb.FieldMask) bool {
	if len(updateMask.GetPaths()) == 0 {
		return true
	}
	hasSize := false
	for _, path := range updateMask.GetPaths() {
		if path == "spec" || strings.HasPrefix(path, "spec.node_sets") {
			if !strings.HasSuffix(path, ".size") {
				return false
			}
			hasSize = true
		}
	}
	return hasSize
}

// validateAtLeastOneNodeSet ensures that clusters always have at least one node set.
func (s *PrivateClustersServer) validateAtLeastOneNodeSet(nodeSets map[string]*privatev1.ClusterNodeSet) error {
	if len(nodeSets) == 0 {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot remove the last node set: clusters must have at least one node set",
		)
	}
	return nil
}

// validateClusterNodeSetMap checks that a node-set map is nonempty, has one worker kind,
// and has the fields required after defaults and references have been resolved.
func validateClusterNodeSetMap(nodeSets map[string]*privatev1.ClusterNodeSet) error {
	if len(nodeSets) == 0 {
		return fmt.Errorf("must contain at least one node set")
	}
	workerKind := privatev1.ClusterNodeSet_Worker_not_set_case
	for name, nodeSet := range nodeSets {
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return fmt.Errorf("node set name '%s' is not a valid DNS label: %s", name, strings.Join(errs, ", "))
		}
		if nodeSet == nil {
			return fmt.Errorf("node set '%s' must not be null", name)
		}
		if !nodeSet.HasSize() {
			return fmt.Errorf("size for node set '%s' is required", name)
		}
		if nodeSet.GetSize() <= 0 {
			return fmt.Errorf("size for node set '%s' should be greater than zero, but it is %d", name, nodeSet.GetSize())
		}
		switch {
		case nodeSet.HasBareMetal():
			if refKey(nodeSet.GetBareMetal().GetInstanceType()) == "" {
				return fmt.Errorf("bare metal instance type for node set '%s' is required", name)
			}
		case nodeSet.HasVirtualMachine():
			if refKey(nodeSet.GetVirtualMachine().GetInstanceType()) == "" {
				return fmt.Errorf("virtual machine instance type for node set '%s' is required", name)
			}
		default:
			return fmt.Errorf("worker configuration for node set '%s' is required", name)
		}
		if workerKind != privatev1.ClusterNodeSet_Worker_not_set_case && workerKind != nodeSet.WhichWorker() {
			return fmt.Errorf("mixed bare-metal and virtual-machine node sets are not supported")
		}
		workerKind = nodeSet.WhichWorker()
	}
	return nil
}

// validateClusterTemplateImmutability checks that Update keeps the Cluster's original Template
// and parameters. It also preserves the stored spec.catalog_item as history, so a normal Update
// works after that Catalog Item is deleted without reading the deleted item.
func validateClusterTemplateImmutability(current, candidate *privatev1.Cluster, mask *fieldmaskpb.FieldMask) error {
	oldSpec, newSpec := current.GetSpec(), candidate.GetSpec()
	// Preserve the legacy unmasked Update behavior for omitted immutable inputs.
	// An explicit mask, including a parent mask, still makes clearing an error.
	if mask == nil {
		if newSpec == nil {
			newSpec = &privatev1.ClusterSpec{}
			candidate.SetSpec(newSpec)
		}
		if newSpec.GetTemplate() == nil {
			newSpec.SetTemplate(cloneMessage(oldSpec.GetTemplate()))
		}
		if len(newSpec.GetTemplateParameters()) == 0 {
			newSpec.SetTemplateParameters(cloneMessage(oldSpec).GetTemplateParameters())
		}
	}
	if updateIncludesField(mask, "spec.template") && refKey(oldSpec.GetTemplate()) != refKey(newSpec.GetTemplate()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "cannot change spec.template from '%s' to '%s': template is immutable", refKey(oldSpec.GetTemplate()), refKey(newSpec.GetTemplate()))
	}
	if updateIncludesField(mask, "spec.template_parameters") && !maps.EqualFunc(oldSpec.GetTemplateParameters(), newSpec.GetTemplateParameters(), func(a, b *anypb.Any) bool { return proto.Equal(a, b) }) { //nolint:govet // inline: type parameter inference is not supported yet
		return grpcstatus.Error(grpccodes.InvalidArgument, "cannot change spec.template_parameters: template parameters are immutable")
	}
	if updateIncludesField(mask, "spec.catalog_item") {
		ref, err := preserveCatalogItemProvenance(oldSpec.GetCatalogItem(), newSpec.GetCatalogItem(), mask)
		if err != nil {
			return err
		}
		if newSpec != nil {
			newSpec.SetCatalogItem(ref)
		}
	}

	return nil
}

// validateAddOnOperatorImmutability validates and preserves the canonical operator references during updates.
func (s *PrivateClustersServer) validateAddOnOperatorImmutability(
	current, candidate *privatev1.Cluster, mask *fieldmaskpb.FieldMask,
) error {
	currentSelection := current.GetSpec().GetAddOnOperators()
	candidateSelection := candidate.GetSpec().GetAddOnOperators()
	if !updateIncludesField(mask, "spec.add_on_operators") || (mask == nil && candidateSelection == nil) {
		candidate.GetSpec().SetAddOnOperators(cloneMessage(currentSelection))
		return nil
	}
	currentOperators := currentSelection.GetItems()
	candidateOperators := candidateSelection.GetItems()
	if len(currentOperators) != len(candidateOperators) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot change spec.add_on_operators: add-on operators are immutable",
		)
	}

	for i, ref := range candidateOperators {
		stored := currentOperators[i]
		if err := validateImmutableReferenceIdentity(
			stored, ref, fmt.Sprintf("spec.add_on_operators.items[%d]", i), "add-on operators", true,
		); err != nil {
			return err
		}
	}
	candidate.GetSpec().SetAddOnOperators(cloneMessage(currentSelection))
	return nil
}

// validateClusterNetworkAttachmentImmutability rejects changes to the complete
// network attachment after applying the update mask.
func validateClusterNetworkAttachmentImmutability(current, candidate *privatev1.Cluster,
	updateMask *fieldmaskpb.FieldMask) error {
	if !updateIncludesField(updateMask, "spec.network_attachment") {
		return nil
	}
	// The create resolves the attachment, so a maskless update that omits it keeps the stored one.
	if updateMask == nil && !candidate.GetSpec().HasNetworkAttachment() {
		if candidate.HasSpec() && current.GetSpec().HasNetworkAttachment() {
			candidate.GetSpec().SetNetworkAttachment(cloneMessage(current.GetSpec().GetNetworkAttachment()))
		}
		return nil
	}
	existingAttachment := current.GetSpec().GetNetworkAttachment()
	newAttachment := candidate.GetSpec().GetNetworkAttachment()
	existingSubnet := existingAttachment.GetSubnet()
	newSubnet := newAttachment.GetSubnet()

	if refKey(existingSubnet) != refKey(newSubnet) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot change spec.network_attachment.subnet from '%s' to '%s': subnet is immutable",
			refKey(existingSubnet), refKey(newSubnet),
		)
	}
	if err := validateImmutableSecurityGroups(
		existingAttachment.GetSecurityGroups(),
		newAttachment.GetSecurityGroups(),
		"spec.network_attachment.security_groups",
	); err != nil {
		return err
	}

	return nil
}

// resolveTargetTenant returns the tenant from the cluster metadata, falling
// back to the caller's default tenant when not explicitly set.
func (s *PrivateClustersServer) resolveTargetTenant(ctx context.Context, cluster *privatev1.Cluster) (string, error) {
	if t := cluster.GetMetadata().GetTenant(); t != "" {
		return t, nil
	}
	return s.tenancyLogic.DetermineDefaultTenant(ctx)
}

func clusterSecurityGroupsMissing(att *privatev1.ClusterNetworkAttachment) bool {
	return att == nil || len(att.GetSecurityGroups()) == 0
}

// applyDefaultNetworkAttachment completes singular network_attachment at Create time.
// Missing fields come from tenant defaults, while supplied fields are preserved.
func (s *PrivateClustersServer) applyDefaultNetworkAttachment(ctx context.Context,
	cluster *privatev1.Cluster) error {
	tenant, err := s.resolveTargetTenant(ctx, cluster)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to determine target tenant", slog.Any("error", err))
		return grpcstatus.Errorf(grpccodes.Internal, "failed to determine target tenant")
	}
	tenants, err := s.tenantsDao.List().SetFilter(fmt.Sprintf("this.id == %q", tenant)).SetLimit(1).Do(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to check target tenant", slog.Any("error", err))
		return grpcstatus.Errorf(grpccodes.Internal, "failed to check target tenant")
	}
	if len(tenants.GetItems()) == 0 {
		return tenantNotFoundError(tenant)
	}

	spec := cluster.GetSpec()
	project := cluster.GetMetadata().GetProject()
	attachment := spec.GetNetworkAttachment()
	if attachment != nil && refKey(attachment.GetSubnet()) != "" {
		// Catalog/template defaults and older clients may supply local names
		// even when the reference is otherwise complete. Resolve every supplied
		// name and persist the immutable API IDs so the ClusterOrder projection
		// can find the corresponding Kubernetes Subnet by its stable label.
		{
			resolvedSubnet, resolveErr := resolveNetworkingReference(ctx, s.subnetsDao,
				cluster.GetMetadata(), attachment.GetSubnet(), "subnet", grpccodes.NotFound, false)
			if resolveErr != nil {
				if grpcstatus.Code(resolveErr) == grpccodes.NotFound {
					return grpcstatus.Errorf(grpccodes.InvalidArgument,
						"spec.network_attachment: subnet '%s' does not exist", refKey(attachment.GetSubnet()))
				}
				return resolveErr
			}
			if err := requirePrimaryRoleSubnet(ctx, s.logger, s.virtualNetworksDao, resolvedSubnet); err != nil {
				return err
			}
			if err := validateResolvedSubnetReady(resolvedSubnet, refKey(attachment.GetSubnet()), " in spec.network_attachment"); err != nil {
				return err
			}
			attachment.SetSubnet(privatev1.SubnetLocalReference_builder{
				Id: resolvedSubnet.GetId(), Name: resolvedSubnet.GetMetadata().GetName(),
			}.Build())
			virtualNetworkID := refKey(resolvedSubnet.GetSpec().GetVirtualNetwork())
			if err := s.resolveClusterNetworkAttachmentSecurityGroups(ctx, cluster, attachment, virtualNetworkID, false); err != nil {
				return err
			}
		}
		if !clusterSecurityGroupsMissing(attachment) {
			return nil
		}
	}
	if attachment == nil {
		attachment = privatev1.ClusterNetworkAttachment_builder{}.Build()
		spec.SetNetworkAttachment(attachment)
	}

	usedDefaults := false
	var resolvedSubnet *privatev1.Subnet
	var defaultVirtualNetwork *privatev1.VirtualNetwork
	if refKey(attachment.GetSubnet()) == "" {
		resolvedSubnet, defaultVirtualNetwork, err = s.resolveClusterDefaultSubnet(ctx, tenant, project)
		if err != nil {
			return err
		}
		attachment.SetSubnet(privatev1.SubnetLocalReference_builder{
			Id: resolvedSubnet.GetId(), Name: resolvedSubnet.GetMetadata().GetName(),
		}.Build())
		usedDefaults = true
	}
	if resolvedSubnet != nil {
		if err := s.resolveClusterNetworkAttachmentSecurityGroups(ctx, cluster, attachment,
			refKey(resolvedSubnet.GetSpec().GetVirtualNetwork()), false); err != nil {
			return err
		}
	}

	if clusterSecurityGroupsMissing(attachment) {
		if err := s.applyDefaultClusterSecurityGroup(ctx, cluster.GetMetadata(), tenant, project,
			attachment, resolvedSubnet, defaultVirtualNetwork); err != nil {
			return err
		}
		usedDefaults = true
	}

	if usedDefaults {
		if err := requireDefaultNetworkingReady(ctx, s.tenantsDao, tenant); err != nil {
			return err
		}
		s.logger.LogAttrs(ctx, slog.LevelInfo, "auto-injected default network attachment fields",
			slog.String("subnet_id", refKey(attachment.GetSubnet())),
			slog.Any("security_group_ids", attachment.GetSecurityGroups()),
		)
	}
	return nil
}

// resolveClusterNetworkAttachmentSecurityGroups canonicalizes name-only
// security-group references after the subnet has been resolved. This is also
// required on the omitted-subnet defaulting path: the supplied group names
// remain tenant-scoped API references and must be persisted as immutable IDs.
func (s *PrivateClustersServer) resolveClusterNetworkAttachmentSecurityGroups(
	ctx context.Context, cluster *privatev1.Cluster, attachment *privatev1.ClusterNetworkAttachment, virtualNetworkID string,
	locked bool,
) error {
	for i, sgRef := range attachment.GetSecurityGroups() {
		if sgRef.GetId() != "" {
			continue
		}
		sg, err := resolveNetworkingReference(ctx, s.securityGroupsDao,
			cluster.GetMetadata(), sgRef, "security group", grpccodes.NotFound, locked)
		if err != nil {
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"spec.network_attachment.security_groups[%d]: security group '%s' does not exist", i, refKey(sgRef))
			}
			return err
		}
		if err := validateResolvedSecurityGroup(sg, refKey(sgRef),
			fmt.Sprintf(" in spec.network_attachment.security_groups[%d]", i), virtualNetworkID); err != nil {
			return err
		}
		attachment.GetSecurityGroups()[i] = privatev1.SecurityGroupLocalReference_builder{
			Id: sg.GetId(), Name: sg.GetMetadata().GetName(),
		}.Build()
	}
	return nil
}

func (s *PrivateClustersServer) resolveClusterDefaultSubnet(ctx context.Context, tenant, project string) (
	*privatev1.Subnet, *privatev1.VirtualNetwork, error) {
	defaultSubnet, err := findDefaultSubnet(ctx, s.logger, s.subnetsDao, tenant, project)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to look up default subnet", slog.Any("error", err))
		return nil, nil, defaultResourceLookupFailure(err, "subnet")
	}
	if defaultSubnet == nil {
		return nil, nil, grpcstatus.Error(grpccodes.InvalidArgument,
			"spec.network_attachment: subnet is required and no tenant default subnet is available")
	}
	if err := validateResolvedSubnetReady(defaultSubnet, defaultSubnet.GetId(), " in spec.network_attachment"); err != nil {
		return nil, nil, err
	}

	defaultVirtualNetwork, err := s.lookupDefaultVirtualNetwork(ctx, tenant, project)
	if err != nil {
		return nil, nil, err
	}
	if defaultVirtualNetwork == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"tenant default networking is misconfigured: default subnet %q has no default VirtualNetwork",
			defaultSubnet.GetId())
	}
	if err := validateDefaultVirtualNetworkReady(defaultVirtualNetwork); err != nil {
		return nil, nil, err
	}
	defaultVirtualNetworkID := defaultVirtualNetwork.GetId()
	subnetVirtualNetworkID := refKey(defaultSubnet.GetSpec().GetVirtualNetwork())
	if subnetVirtualNetworkID == "" || subnetVirtualNetworkID != defaultVirtualNetworkID {
		return nil, nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"tenant default networking is misconfigured: default subnet %q references VirtualNetwork %q, but the tenant default VirtualNetwork is %q",
			defaultSubnet.GetId(), subnetVirtualNetworkID, defaultVirtualNetworkID)
	}
	return defaultSubnet, defaultVirtualNetwork, nil
}

func (s *PrivateClustersServer) applyDefaultClusterSecurityGroup(ctx context.Context, owner *privatev1.Metadata,
	tenant, project string, attachment *privatev1.ClusterNetworkAttachment, subnet *privatev1.Subnet,
	defaultVirtualNetwork *privatev1.VirtualNetwork) error {
	if subnet == nil {
		var err error
		subnet, err = resolveNetworkingReference(ctx, s.subnetsDao, owner,
			attachment.GetSubnet(), "subnet", grpccodes.NotFound, false)
		if err != nil {
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"spec.network_attachment: subnet '%s' does not exist", refKey(attachment.GetSubnet()))
			}
			return err
		}
		if err := validateResolvedSubnetReady(subnet, refKey(attachment.GetSubnet()), " in spec.network_attachment"); err != nil {
			return err
		}
	}
	if defaultVirtualNetwork == nil {
		var err error
		defaultVirtualNetwork, err = s.lookupDefaultVirtualNetwork(ctx, tenant, project)
		if err != nil {
			return err
		}
	}

	subnetVirtualNetworkID := refKey(subnet.GetSpec().GetVirtualNetwork())
	if defaultVirtualNetwork == nil || subnetVirtualNetworkID != defaultVirtualNetwork.GetId() {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"spec.network_attachment: security_groups are required when the subnet is not on the tenant default VirtualNetwork")
	}
	if err := validateDefaultVirtualNetworkReady(defaultVirtualNetwork); err != nil {
		return err
	}

	securityGroup, err := findDefaultSecurityGroup(ctx, s.logger, s.securityGroupsDao,
		subnetVirtualNetworkID, tenant, project)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to look up default security group", slog.Any("error", err))
		return defaultResourceLookupFailure(err, "security group")
	}
	if securityGroup == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"spec.network_attachment: security_groups are required and no tenant default security group is available")
	}
	if err := validateResolvedSecurityGroup(securityGroup, securityGroup.GetId(),
		" in spec.network_attachment.security_groups[0]", subnetVirtualNetworkID); err != nil {
		return err
	}
	attachment.SetSecurityGroups([]*privatev1.SecurityGroupLocalReference{
		privatev1.SecurityGroupLocalReference_builder{
			Id: securityGroup.GetId(), Name: securityGroup.GetMetadata().GetName(),
		}.Build(),
	})
	return nil
}

func (s *PrivateClustersServer) lookupDefaultVirtualNetwork(ctx context.Context, tenant, project string) (
	*privatev1.VirtualNetwork, error) {
	defaultVirtualNetwork, err := findDefaultVirtualNetwork(ctx, s.logger, s.virtualNetworksDao, tenant, project)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to look up default virtual network", slog.Any("error", err))
		return nil, defaultResourceLookupFailure(err, "virtual network")
	}
	return defaultVirtualNetwork, nil
}

func validateDefaultVirtualNetworkReady(virtualNetwork *privatev1.VirtualNetwork) error {
	if virtualNetwork.GetMetadata().HasDeletionTimestamp() ||
		virtualNetwork.GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"default VirtualNetwork '%s' is not READY", virtualNetwork.GetId())
	}
	return nil
}

// validateNetworkAttachmentState validates that the subnet referenced by the
// cluster's network attachment is READY, and that all security groups are READY
// and belong to the same virtual network as the subnet.
func (s *PrivateClustersServer) validateNetworkAttachmentState(ctx context.Context, cluster *privatev1.Cluster) error {
	if cluster == nil || cluster.GetSpec() == nil {
		return nil
	}
	att := cluster.GetSpec().GetNetworkAttachment()
	if att == nil {
		return nil
	}
	subnetRef := att.GetSubnet()
	subnetKey := refKey(subnetRef)
	if subnetKey == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"spec.network_attachment.subnet is required")
	}

	subnet, err := resolveNetworkingReference(ctx, s.subnetsDao, cluster.GetMetadata(), subnetRef,
		"subnet", grpccodes.NotFound, false)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachment: subnet '%s' does not exist", subnetKey)
		}
		return err
	}
	virtualNetworkID := refKey(subnet.GetSpec().GetVirtualNetwork())
	if virtualNetworkID == "" {
		return grpcstatus.Errorf(grpccodes.Internal,
			"spec.network_attachment: subnet '%s' has no virtual network reference", subnetKey)
	}
	// Cluster creation follows the networking parent-before-child lock order:
	// VirtualNetwork first, then Subnet, then SecurityGroups. The Subnet lock
	// serializes CaaS ingress allocations before the Cluster itself is stored.
	virtualNetwork, err := lockRecord(ctx, s.virtualNetworksDao, virtualNetworkID)
	if err != nil {
		return err
	}
	if virtualNetwork.GetMetadata().HasDeletionTimestamp() {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"VirtualNetwork '%s' is being deleted", virtualNetworkID)
	}
	virtualNetworkCIDR, parseErr := netip.ParsePrefix(virtualNetwork.GetSpec().GetIpv4Cidr())
	if parseErr == nil {
		for _, cidr := range clusterCIDRs(cluster) {
			clusterCIDR, cidrErr := netip.ParsePrefix(cidr)
			if cidrErr == nil && virtualNetworkCIDR.Overlaps(clusterCIDR) {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"cluster network CIDR %q overlaps VirtualNetwork '%s' CIDR %q",
					cidr, virtualNetworkID, virtualNetworkCIDR.String())
			}
		}
	}
	if cluster.GetSpec().GetSupportsAutomaticCaasEndpoints() && s.settings.ProvisioningEnabled &&
		virtualNetwork.GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"VirtualNetwork '%s' is not READY", virtualNetworkID)
	}
	subnet, err = lockRecord(ctx, s.subnetsDao, subnet.GetId())
	if err != nil {
		return err
	}
	if err := validateResolvedSubnetReady(subnet, subnetKey, " in spec.network_attachment"); err != nil {
		return err
	}
	if err := s.resolveClusterNetworkAttachmentSecurityGroups(ctx, cluster, att, virtualNetworkID, true); err != nil {
		return err
	}
	hubReferences := []networkingHubReference{{
		resourceType: "Subnet",
		id:           subnet.GetId(),
		hubID:        subnet.GetStatus().GetHub(),
	}}

	// Use the subnet's VirtualNetwork as the expected owner for every SecurityGroup.
	for i, sgRef := range att.GetSecurityGroups() {
		sgKey := refKey(sgRef)
		if sgKey == "" {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachment.security_groups[%d]: reference is empty", i)
		}

		sg, err := resolveNetworkingReference(ctx, s.securityGroupsDao, cluster.GetMetadata(), sgRef,
			"security group", grpccodes.NotFound, true)
		if err != nil {
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"spec.network_attachment.security_groups[%d]: security group '%s' does not exist", i, sgKey)
			}
			return err
		}
		if err := validateResolvedSecurityGroup(sg, sgKey,
			fmt.Sprintf(" in spec.network_attachment.security_groups[%d]", i), virtualNetworkID); err != nil {
			return err
		}
		labels := sg.GetMetadata().GetLabels()
		if isAutomatic(sg.GetMetadata()) && labels[autoCreatedKindLabel] == "cluster" &&
			labels[autoCreatedForLabel] != cluster.GetId() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachment.security_groups[%d]: automatic SecurityGroup belongs to Cluster '%s'", i,
				labels[autoCreatedForLabel])
		}
		hubReferences = append(hubReferences, networkingHubReference{
			resourceType: "SecurityGroup",
			id:           sg.GetId(),
			hubID:        sg.GetStatus().GetHub(),
		})
	}

	canonicalHubID, err := canonicalNetworkingHubID(ctx, s.logger, s.networkClassesDao)
	if err != nil {
		return err
	}
	return validateNetworkingHubReferences(canonicalHubID, hubReferences...)
}

// validateClusterNATGatewayReady enforces the CaaS create gate when provider
// networking is enabled. This runs after attachment defaulting and validation,
// so explicit and defaulted attachments use the same readiness check.
func (s *PrivateClustersServer) validateClusterNATGatewayReady(ctx context.Context, cluster *privatev1.Cluster) error {
	if !s.settings.ProvisioningEnabled || cluster == nil || cluster.GetSpec() == nil ||
		cluster.GetSpec().GetNetworkAttachment() == nil {
		return nil
	}

	attachment := cluster.GetSpec().GetNetworkAttachment()
	subnetKey := refKey(attachment.GetSubnet())
	subnet, err := resolveNetworkingReference(ctx, s.subnetsDao, cluster.GetMetadata(), attachment.GetSubnet(),
		"subnet", grpccodes.NotFound, true)
	if err != nil {
		return err
	}
	virtualNetworkID := refKey(subnet.GetSpec().GetVirtualNetwork())
	if virtualNetworkID == "" {
		return grpcstatus.Errorf(grpccodes.Internal,
			"spec.network_attachment: subnet '%s' has no virtual network reference", subnetKey)
	}
	// NATGateway deletion locks the VirtualNetwork before checking Cluster references.
	// Take the same lock so a concurrent delete cannot pass its reference check while this
	// Cluster is still being prepared.
	if _, err := lockRecord(ctx, s.virtualNetworksDao, virtualNetworkID); err != nil {
		return err
	}

	gateways, err := s.natGatewaysDao.List().SetFilter(fmt.Sprintf(
		"this.spec.virtual_network.id == %q", virtualNetworkID)).Do(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to check Cluster NATGateway readiness", slog.Any("error", err))
		return grpcstatus.Error(grpccodes.Internal, "failed to check Cluster NATGateway readiness")
	}
	for _, gateway := range gateways.GetItems() {
		if gateway.GetMetadata().HasDeletionTimestamp() {
			continue
		}
		if gateway.GetStatus().GetState() == privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY {
			return nil
		}
	}

	return grpcstatus.Errorf(grpccodes.FailedPrecondition,
		"spec.network_attachment: VirtualNetwork '%s' does not have a READY NATGateway", virtualNetworkID)
}

// validateAutoExternalIPImmutability prevents changing auto_external_ip_attachment after creation.
func (s *PrivateClustersServer) validateAutoExternalIPImmutability(ctx context.Context,
	request *privatev1.ClustersUpdateRequest) error {
	if !updateIncludesField(request.GetUpdateMask(), "spec.auto_external_ip_attachment") {
		return nil
	}

	existing, found, err := s.getExistingCluster(ctx, request)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}

	oldVal := existing.GetSpec().GetAutoExternalIpAttachment()
	newVal := request.GetObject().GetSpec().GetAutoExternalIpAttachment()
	if oldVal != newVal {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.auto_external_ip_attachment: auto_external_ip_attachment is immutable after creation")
	}
	return nil
}

// resolveFabricInterfaces populates fabric_interface on each node set by
// loading its BareMetalInstanceType by the already-resolved ID and selecting the first interface with role "fabric".
func (s *PrivateClustersServer) resolveFabricInterfaces(ctx context.Context, cluster *privatev1.Cluster) error {
	for name, nodeSet := range cluster.GetSpec().GetNodeSets() {
		if !nodeSet.HasBareMetal() {
			continue
		}
		ref := nodeSet.GetBareMetal().GetInstanceType()
		kind := "node_sets." + name + ".bare_metal.instance_type"
		bmit, err := getReferenceResource(ctx, s.bareMetalInstanceTypesDao, ref.GetId())
		if err != nil {
			return resourceLookupError(err, kind, ref.GetId(), "", grpccodes.InvalidArgument)
		}
		if err := validateResourceNotDeleted(kind, refKey(ref), "", bmit.GetMetadata()); err != nil {
			return err
		}
		fabricInterface, err := selectClusterFabricInterface(bmit)
		if err != nil {
			return grpcstatus.Errorf(grpccodes.FailedPrecondition, "node_sets[%s]: %s", name, err)
		}
		nodeSet.GetBareMetal().SetFabricInterface(fabricInterface)
	}
	return nil
}

func selectClusterFabricInterface(instanceType *privatev1.BareMetalInstanceType) (string, error) {
	for _, port := range instanceType.GetSpec().GetHardware().GetNetworkPorts() {
		if strings.EqualFold(port.GetRole(), "fabric") {
			return port.GetName(), nil
		}
	}
	return "", fmt.Errorf("bare metal instance type '%s' has no network port with role 'fabric'", instanceType.GetId())
}

// autoProvisionExternalIPs creates the API and ingress ExternalIPs for clusters
// when provider networking is enabled. The ClusterOrder reconciler requests
// their ExternalIPAttachments once the cluster endpoints are ready.
func (s *PrivateClustersServer) autoProvisionExternalIPs(ctx context.Context, cluster *privatev1.Cluster) error {
	if !s.settings.ProvisioningEnabled {
		return nil
	}

	pool, err := SelectExternalIPPool(ctx, s.logger, s.externalIPPoolDao, 2)
	if err != nil {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "auto_external_ip_attachment: %s", err)
	}
	if pool.GetStatus().GetAvailable() < 2 {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"auto_external_ip_attachment: ExternalIP pool '%s' needs at least 2 available IPs, has %d",
			pool.GetId(), pool.GetStatus().GetAvailable())
	}

	tenant := cluster.GetMetadata().GetTenant()
	clusterID := cluster.GetId()

	endpoints := []struct {
		endpoint privatev1.ExternalIPAttachmentEndpoint
		name     string
	}{
		{endpoint: privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API, name: "api"},
		{endpoint: privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_INGRESS, name: "ingress"},
	}

	for _, endpoint := range endpoints {
		eipLabels := map[string]string{
			autoCreatedLabel:         "true",
			autoCreatedForLabel:      clusterID,
			autoCreatedEndpointLabel: endpoint.name,
			autoCreatedKindLabel:     "cluster",
		}
		eip := privatev1.ExternalIP_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   fmt.Sprintf("auto-eip-%s-%s", clusterID, endpoint.name),
				Tenant: tenant,
				// The address counts in the cluster's project, so a project's external-IP
				// limit binds it:
				Project: cluster.GetMetadata().GetProject(),
				Labels:  eipLabels,
				Annotations: map[string]string{
					tenantAnnotation:         tenant,
					ownerReferenceAnnotation: clusterID,
				},
				Creator: systemCreator,
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{
					Id: pool.GetId(), Tenant: pool.GetMetadata().GetTenant(),
				}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
			}.Build(),
		}.Build()

		_, err = s.externalIPDao.Create().SetObject(eip).Do(ctx)
		if err != nil {
			return fmt.Errorf("auto_external_ip_attachment: failed to create ExternalIP: %w", err)
		}
	}

	err = UpdatePoolCapacity(ctx, s.externalIPPoolDao, pool.GetId(), 2)
	if err != nil {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "auto_external_ip_attachment: %s", err)
	}

	s.logger.InfoContext(ctx, "auto-provisioned external IPs for cluster",
		slog.String("cluster_id", clusterID),
		slog.String("pool_id", pool.GetId()),
	)
	return nil
}

func (s *PrivateClustersServer) applyClusterTemplate(
	ctx context.Context,
	cluster *privatev1.Cluster,
	template *privatev1.ClusterTemplate,
) (*privatev1.ClusterVersion, error) {
	actualClusterParameters, err := utils.ApplyTemplateParameterDefaultsAndValidate(
		utils.ClusterTemplateAdapter{ClusterTemplate: template}, cluster.GetSpec().GetTemplateParameters(),
	)
	if err != nil {
		return nil, err
	}
	cluster.GetSpec().SetTemplateParameters(actualClusterParameters)

	// Only a pull secret inherited from a shared template may cross the tenant boundary. Direct
	// shared SecretLocalReference values on tenant clusters stay local.
	inheritsPullSecretSecret := cluster.GetSpec().GetPullSecretSecret() == nil &&
		template.GetMetadata().GetTenant() == auth.SharedTenant &&
		template.GetSpecDefaults().GetPullSecretSecret() != nil

	// Apply spec defaults from the template (user values take precedence):
	inheritVersion := cluster.GetSpec().GetVersion() == nil
	utils.ApplyClusterSpecDefaults(cluster.GetSpec(), template.GetSpecDefaults())
	if inheritVersion && cluster.GetSpec().GetVersion() != nil {
		inheritReferenceScope(cluster.GetSpec().GetVersion(), template.GetMetadata())
	}

	// Validate pull_secret_secret reference exists:
	if err := s.validatePullSecretSecret(ctx, cluster, inheritsPullSecretSecret); err != nil {
		return nil, err
	}

	clusterVersion, err := s.ensureClusterVersion(ctx, cluster)
	if err != nil {
		return nil, err
	}

	// Validate cluster spec fields (CIDR format, etc.) after defaults have been applied:
	if err := utils.ValidateClusterSpecFields(cluster.GetSpec()); err != nil {
		return nil, err
	}

	if err := s.resolveClusterNodeSets(ctx, cluster); err != nil {
		return nil, err
	}

	// Store the template reference with both ID and name. NodeSet hardware references
	// already have their IDs and names from the interceptor or Catalog Item authoring.
	cluster.GetSpec().SetTemplate(canonicalClusterTemplateReference(template))

	return clusterVersion, nil
}

// resolveClusterNodeSets validates the effective Cluster NodeSets after Catalog Item
// policies have been applied. References are already resolved by the interceptor or
// Catalog Item authoring; only the hardware types' current deletion state is checked here.
func (s *PrivateClustersServer) resolveClusterNodeSets(ctx context.Context, cluster *privatev1.Cluster) error {
	if err := validateClusterNodeSetMap(cluster.GetSpec().GetNodeSets()); err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "node_sets: %s", err)
	}
	for name, nodeSet := range cluster.GetSpec().GetNodeSets() {
		if err := s.validateNodeSetInstanceTypeAvailable(ctx, name, nodeSet); err != nil {
			return err
		}
	}
	return nil
}

// resolveCatalogItem finds the Cluster's published Catalog Item in the selected tenant/project
// or shared scope, then finds the item's Template under the item's ownership. It applies locked
// and editable field and parameter rules and returns the Template plus an SSH key supplied by the
// Catalog Item when the caller omitted spec.ssh_key.
func (s *PrivateClustersServer) resolveCatalogItem(ctx context.Context,
	cluster *privatev1.Cluster) (*privatev1.ClusterTemplate, *privatev1.SecretReference, error) {
	if cluster == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
	}
	catalogItemRef := cluster.GetSpec().GetCatalogItem()
	if catalogItemRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "catalog_item is mandatory")
	}
	catalogItemRefStr := refKey(catalogItemRef)

	catalogItem, err := resolveAndCanonicalizeLockedReference(ctx, s.catalogItemsDao, cluster.GetMetadata(), catalogItemRef, "catalog item", grpccodes.NotFound)
	if err != nil {
		return nil, nil, err
	}

	if err := validateCatalogItemForCreation(catalogItem, catalogItemRefStr); err != nil {
		return nil, nil, err
	}
	catalogItemSSHKey := catalogItemSSHKeyReference(
		catalogItem.GetFields().GetSshKey(), cluster.GetSpec().GetSshKey() != nil,
	)

	templateRef := catalogItem.GetTemplate()
	if templateRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "catalog item '%s' has no template", catalogItemRefStr)
	}
	templateRef = cloneMessage(templateRef)
	resolvedTemplate, resolveErr := resolveAndCanonicalizeLockedReference(ctx, s.templatesDao, catalogItem.GetMetadata(), templateRef, "template", grpccodes.InvalidArgument)
	if resolveErr != nil {
		return nil, nil, resolveErr
	}

	if err := applyClusterCatalogItemPolicies(cluster.GetSpec(), catalogItem.GetFields()); err != nil {
		if _, ok := grpcstatus.FromError(err); ok {
			return nil, nil, err
		}
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s", err)
	}

	parameters, err := applyCatalogItemTemplateParameterPolicies(utils.ClusterTemplateAdapter{ClusterTemplate: resolvedTemplate}, catalogItem.GetTemplateParameters(), cluster.GetSpec().GetTemplateParameters())
	if err != nil {
		return nil, nil, err
	}
	cluster.GetSpec().SetTemplateParameters(parameters)
	return resolvedTemplate, catalogItemSSHKey, nil
}
