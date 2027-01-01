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
	"maps"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	k8svalidation "k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const bareMetalInstanceUserDataMaxBytes = 64 * 1024

const (
	clusterAPIIDAnnotation = "osac.openshift.io/cluster-api-id"
	clusterOrderUUIDLabel  = "osac.openshift.io/clusterorder-uuid"
)

func validateBareMetalUserData(userData []byte) error {
	if len(userData) > bareMetalInstanceUserDataMaxBytes {
		return fmt.Errorf("size %d exceeds the maximum of %d bytes", len(userData), bareMetalInstanceUserDataMaxBytes)
	}
	return nil
}

type PrivateBareMetalInstancesServerBuilder struct {
	logger             *slog.Logger
	attributionLogic   auth.AttributionLogic
	tenancyLogic       auth.TenancyLogic
	metricsRegisterer  prometheus.Registerer
	filterDesc         protoreflect.MessageDescriptor
	secretStore        vault.SecretStore
	networkingSettings *NetworkingSettings
}

var _ privatev1.BareMetalInstancesServer = (*PrivateBareMetalInstancesServer)(nil)

type PrivateBareMetalInstancesServer struct {
	privatev1.UnimplementedBareMetalInstancesServer
	logger                  *slog.Logger
	tenancyLogic            auth.TenancyLogic
	generic                 *GenericServer[*privatev1.BareMetalInstance]
	catalogItemsDao         *dao.GenericDAO[*privatev1.BareMetalInstanceCatalogItem]
	templatesDao            *dao.GenericDAO[*privatev1.BareMetalInstanceTemplate]
	instanceTypesDao        *dao.GenericDAO[*privatev1.BareMetalInstanceType]
	subnetsDao              *dao.GenericDAO[*privatev1.Subnet]
	virtualNetworksDao      *dao.GenericDAO[*privatev1.VirtualNetwork]
	networkClassesDao       *dao.GenericDAO[*privatev1.NetworkClass]
	securityGroupsDao       *dao.GenericDAO[*privatev1.SecurityGroup]
	clustersDao             *dao.GenericDAO[*privatev1.Cluster]
	diskImagesDao           *dao.GenericDAO[*privatev1.DiskImage]
	externalIPPoolDao       *dao.GenericDAO[*privatev1.ExternalIPPool]
	externalIPDao           *dao.GenericDAO[*privatev1.ExternalIP]
	externalIPAttachmentDao *dao.GenericDAO[*privatev1.ExternalIPAttachment]
	secretsDao              *dao.GenericDAO[*privatev1.Secret]
	fabricDomainsDao        *dao.GenericDAO[*privatev1.FabricDomain]
	secretStore             vault.SecretStore
	settings                NetworkingSettings
	lifecycle               *externalIPLifecycle
}

func NewPrivateBareMetalInstancesServer() *PrivateBareMetalInstancesServerBuilder {
	return &PrivateBareMetalInstancesServerBuilder{}
}

func (b *PrivateBareMetalInstancesServerBuilder) SetLogger(value *slog.Logger) *PrivateBareMetalInstancesServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateBareMetalInstancesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateBareMetalInstancesServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateBareMetalInstancesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateBareMetalInstancesServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateBareMetalInstancesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateBareMetalInstancesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateBareMetalInstancesServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateBareMetalInstancesServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateBareMetalInstancesServerBuilder) SetSecretStore(value vault.SecretStore) *PrivateBareMetalInstancesServerBuilder {
	b.secretStore = value
	return b
}

// SetNetworkingSettings sets the networking installation settings. This is optional; the default is
// DefaultNetworkingSettings.
func (b *PrivateBareMetalInstancesServerBuilder) SetNetworkingSettings(value NetworkingSettings) *PrivateBareMetalInstancesServerBuilder {
	b.networkingSettings = &value
	return b
}

func (b *PrivateBareMetalInstancesServerBuilder) Build() (result *PrivateBareMetalInstancesServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.attributionLogic == nil {
		err = errors.New("attribution logic is mandatory")
		return
	}

	catalogItemsDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceCatalogItem]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	templatesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	instanceTypesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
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

	virtualNetworksDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	networkClassesDao, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	clustersDao, err := newGuardDAO[*privatev1.Cluster](b.logger)
	if err != nil {
		return
	}

	diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	externalIPPoolDaoBuilder := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext)
	externalIPPoolDao, err := externalIPPoolDaoBuilder.Build()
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

	secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	generic, err := NewGenericServer[*privatev1.BareMetalInstance]().
		SetLogger(b.logger).
		SetService(privatev1.BareMetalInstances_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}
	fabricDomainsDao, err := newGuardDAO[*privatev1.FabricDomain](b.logger)
	if err != nil {
		return
	}

	result = &PrivateBareMetalInstancesServer{
		logger:                  b.logger,
		tenancyLogic:            b.tenancyLogic,
		generic:                 generic,
		catalogItemsDao:         catalogItemsDao,
		templatesDao:            templatesDao,
		instanceTypesDao:        instanceTypesDao,
		subnetsDao:              subnetsDao,
		virtualNetworksDao:      virtualNetworksDao,
		networkClassesDao:       networkClassesDao,
		securityGroupsDao:       securityGroupsDao,
		clustersDao:             clustersDao,
		diskImagesDao:           diskImagesDao,
		externalIPPoolDao:       externalIPPoolDao,
		externalIPDao:           externalIPDao,
		externalIPAttachmentDao: externalIPAttachmentDao,
		secretsDao:              secretsDao,
		fabricDomainsDao:        fabricDomainsDao,
		secretStore:             b.secretStore,
		settings:                resolveNetworkingSettings(b.networkingSettings),
	}
	result.lifecycle = newExternalIPLifecycle(
		b.logger,
		externalIPDao,
		externalIPAttachmentDao,
		nil,
		externalIPPoolDao,
		nil,
		nil,
		generic.dao,
		nil,
	)
	return
}

func (s *PrivateBareMetalInstancesServer) List(ctx context.Context,
	request *privatev1.BareMetalInstancesListRequest) (response *privatev1.BareMetalInstancesListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateBareMetalInstancesServer) Get(ctx context.Context,
	request *privatev1.BareMetalInstancesGetRequest) (response *privatev1.BareMetalInstancesGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateBareMetalInstancesServer) Create(ctx context.Context, request *privatev1.BareMetalInstancesCreateRequest) (response *privatev1.BareMetalInstancesCreateResponse, err error) {
	var warnings []string
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _ *privatev1.BareMetalInstance, candidate *privatev1.BareMetalInstance) error {
		warnings, err = s.prepareCreate(ctx, candidate)
		return err
	})
	if err != nil {
		return
	}
	if !isDryRun(ctx) && response.GetObject().GetSpec().GetAutoExternalIpAttachment() {
		created := response.GetObject()
		err = createAutomaticExternalIPs(ctx, s.logger, s.settings, s.externalIPPoolDao, s.externalIPDao,
			created.GetMetadata(), created.GetId(), "bare_metal_instance")
		if err != nil {
			if tx, txErr := database.TxFromContext(ctx); txErr == nil {
				tx.ReportError(&err)
			}
			return
		}
	}
	response.SetWarnings(warnings)
	return
}

// prepareCreate fills the new bare metal instance before it is stored. It selects either a
// published Catalog Item or a direct Template, applies Catalog rules and Template defaults,
// then checks the resulting image, network, and other required inputs.
func (s *PrivateBareMetalInstancesServer) prepareCreate(ctx context.Context, candidate *privatev1.BareMetalInstance) (warnings []string, err error) {
	inheritedCluster, err := s.lockCaaSWorkerClusterForCreate(ctx, candidate)
	if err != nil {
		return nil, err
	}

	template, catalogItemSSHKey, err := s.resolveCreationSource(ctx, candidate)
	if err != nil {
		return nil, err
	}
	if err = s.applyBareMetalTemplate(candidate, template); err != nil {
		return
	}
	if err = s.validateAndResolveUserDataSecret(ctx, candidate.GetSpec(), true); err != nil {
		return
	}
	if err = s.validateAndResolveSshKeyFromClusterWithCatalogItem(
		ctx, candidate, inheritedCluster, catalogItemSSHKey,
	); err != nil {
		return
	}

	if err = s.validateSpec(candidate); err != nil {
		return
	}
	ref := candidate.GetSpec().GetInstanceType()
	if ref == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "spec.instance_type is mandatory")
		return
	}
	if err = validatePlatformReference(ref, "bare metal instance type", " in spec.instance_type"); err != nil {
		return
	}
	instanceType, err := resolveAndCanonicalizeLockedReference(ctx, s.instanceTypesDao, candidate.GetMetadata(), ref,
		"bare metal instance type", grpccodes.InvalidArgument)
	if err != nil {
		return
	}
	if err = s.applyDefaultNetworkAttachmentsForCreate(ctx, candidate, instanceType); err != nil {
		return
	}
	if err = s.validateNetworkAttachments(candidate, instanceType); err != nil {
		return
	}
	normalizeSoleBareMetalAttachmentPrimary(candidate.GetSpec().GetNetworkAttachments())
	hubReferences := make([]networkingHubReference, 0, len(candidate.GetSpec().GetNetworkAttachments())*2)
	for i, attachment := range candidate.GetSpec().GetNetworkAttachments() {
		source := fmt.Sprintf(" in spec.network_attachments[%d]", i)
		subnet, resolveErr := resolveNetworkingReference(ctx, s.subnetsDao, candidate.GetMetadata(), attachment.GetSubnet(), "subnet", grpccodes.InvalidArgument, true)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err = requirePrimaryRoleSubnet(ctx, s.logger, s.virtualNetworksDao, subnet); err != nil {
			return
		}
		if err = validateResolvedSubnetReady(subnet, refKey(attachment.GetSubnet()), source); err != nil {
			return
		}
		hubReferences = append(hubReferences, networkingHubReference{
			resourceType: "Subnet",
			id:           subnet.GetId(),
			hubID:        subnet.GetStatus().GetHub(),
		})
		groupReferences, groupErr := s.validateAttachmentSecurityGroups(ctx, candidate, attachment, subnet, source)
		if groupErr != nil {
			return nil, groupErr
		}
		hubReferences = append(hubReferences, groupReferences...)
	}
	if len(hubReferences) > 0 {
		canonicalHubID, resolveErr := canonicalNetworkingHubID(ctx, s.logger, s.networkClassesDao)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err = validateNetworkingHubReferences(canonicalHubID, hubReferences...); err != nil {
			return
		}
	}
	if err = s.validateCaaSWorkerCreate(ctx, candidate); err != nil {
		return nil, err
	}

	if ref := candidate.GetSpec().GetDiskImage(); ref != nil {
		if refKey(ref) == "" {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "disk_image is mandatory")
		}
		resolved, err := resolveShareLockedDiskImageReference(ctx, s.diskImagesDao, referenceScope{tenant: candidate.GetMetadata().GetTenant(), project: candidate.GetMetadata().GetProject()}, ref, "")
		if err != nil {
			return nil, err
		}
		candidate.GetSpec().SetDiskImage(canonicalDiskImageReference(resolved))
		warnings, err := validateResolvedDiskImage(resolved, refKey(ref), "")
		if err != nil {
			return nil, err
		}
		if err := validation.ValidateBareMetalDiskImageArchitecture(instanceType, resolved); err != nil {
			return nil, grpcstatus.Error(grpccodes.InvalidArgument, err.Error())
		}
		intention := canonicalBareMetalSecureBootIntention(candidate.GetSpec().GetSecureBoot())
		policy, err := resolveBareMetalSecureBootPolicy(intention, instanceType, resolved)
		if err != nil {
			return nil, err
		}
		candidate.GetSpec().SetSecureBoot(intention)
		candidate.GetSpec().SetSecureBootPolicy(policy)
		if status := candidate.GetStatus(); status != nil {
			status.ClearSecureBootRequested()
		}
		return warnings, nil
	}

	return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "disk_image is mandatory")
}

func (s *PrivateBareMetalInstancesServer) lockCaaSWorkerClusterForCreate(
	ctx context.Context,
	candidate *privatev1.BareMetalInstance,
) (*privatev1.Cluster, error) {
	clusterID := candidate.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation]
	if clusterID == "" {
		return nil, nil
	}
	if !auth.IsControllerServiceAccount(ctx) {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument,
			"osac.openshift.io/cluster-api-id is accepted only for private CaaS worker creates")
	}
	// Cluster rows must be locked before Secrets or Subnets, matching deletion's
	// resource order while validating trusted worker inheritance.
	cluster, err := lockRecord(ctx, s.clustersDao, clusterID)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "Cluster '%s' does not exist", clusterID)
		}
		return nil, err
	}
	if candidate.GetMetadata().GetTenant() == "" ||
		cluster.GetMetadata().GetTenant() != candidate.GetMetadata().GetTenant() {
		return nil, grpcstatus.Error(grpccodes.NotFound, "Cluster does not exist in the BareMetalInstance tenant")
	}
	return cluster, nil
}

// validateAttachmentSecurityGroups resolves and validates the SecurityGroups of
// one BareMetalInstance network attachment, including their networking Hub.
func (s *PrivateBareMetalInstancesServer) validateAttachmentSecurityGroups(
	ctx context.Context, candidate *privatev1.BareMetalInstance,
	attachment *privatev1.BareMetalNetworkAttachment, subnet *privatev1.Subnet, source string,
) ([]networkingHubReference, error) {
	references := make([]networkingHubReference, 0, len(attachment.GetSecurityGroups()))
	for _, ref := range attachment.GetSecurityGroups() {
		group, err := resolveNetworkingReference(ctx, s.securityGroupsDao, candidate.GetMetadata(), ref,
			"security group", grpccodes.InvalidArgument, true)
		if err != nil {
			return nil, err
		}
		if err = validateResolvedSecurityGroup(group, refKey(ref), source,
			refKey(subnet.GetSpec().GetVirtualNetwork())); err != nil {
			return nil, err
		}
		if err = validateAutomaticClusterSecurityGroupAttachment(ctx, candidate, group); err != nil {
			return nil, err
		}
		references = append(references, networkingHubReference{
			resourceType: "SecurityGroup",
			id:           group.GetId(),
			hubID:        group.GetStatus().GetHub(),
		})
	}
	return references, nil
}

// validateAutomaticClusterSecurityGroupAttachment refuses to attach a Cluster's
// automatic SecurityGroup to anything but that Cluster's own workers. The group
// carries the Cluster's networking lifecycle, and the deletion guard counts the
// instances that reference it, so a standalone tenant instance would stall the
// Cluster teardown indefinitely.
func validateAutomaticClusterSecurityGroupAttachment(
	ctx context.Context, instance *privatev1.BareMetalInstance, group *privatev1.SecurityGroup,
) error {
	metadata := group.GetMetadata()
	if !isAutomatic(metadata) || metadata.GetLabels()[autoCreatedKindLabel] != "cluster" {
		return nil
	}
	clusterID := instance.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation]
	if auth.IsControllerServiceAccount(ctx) && clusterID != "" &&
		clusterID == metadata.GetLabels()[autoCreatedForLabel] {
		return nil
	}
	return grpcstatus.Error(grpccodes.FailedPrecondition,
		"an automatic Cluster SecurityGroup can be attached only by the workers of its Cluster")
}

// resolveCreationSource accepts exactly one provisioning source: spec.catalog_item or
// spec.template. For a Catalog Item it finds the item's Template and applies its field rules;
// for a direct Template it resolves that reference under the instance's assigned tenant/project.
// It also returns an SSH key supplied by a Catalog Item policy when the caller omitted that field.
func (s *PrivateBareMetalInstancesServer) resolveCreationSource(ctx context.Context,
	candidate *privatev1.BareMetalInstance) (*privatev1.BareMetalInstanceTemplate, *privatev1.SecretReference, error) {
	spec := candidate.GetSpec()
	if spec.GetCatalogItem() != nil && spec.GetTemplate() != nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"catalog_item and template are mutually exclusive")
	}
	if spec.GetCatalogItem() != nil {
		return s.resolveCatalogItem(ctx, candidate)
	}
	if spec.GetTemplate() == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"either catalog_item or template is required")
	}
	template, err := resolveAndCanonicalizeReference(ctx, s.templatesDao, candidate.GetMetadata(), spec.GetTemplate(),
		"template", grpccodes.NotFound)
	return template, nil, err
}

func (s *PrivateBareMetalInstancesServer) Update(ctx context.Context,
	request *privatev1.BareMetalInstancesUpdateRequest) (response *privatev1.BareMetalInstancesUpdateResponse, err error) {
	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, current, candidate *privatev1.BareMetalInstance) error {
		currentClusterID := current.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation]
		candidateClusterID := candidate.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation]
		currentOrderID := current.GetMetadata().GetLabels()[clusterOrderUUIDLabel]
		candidateOrderID := candidate.GetMetadata().GetLabels()[clusterOrderUUIDLabel]
		if !auth.IsControllerServiceAccount(ctx) &&
			(currentClusterID != candidateClusterID || currentOrderID != candidateOrderID) {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"CaaS worker ownership metadata can only be changed by the controller")
		}
		if err := s.validateAndResolveUserDataSecret(
			ctx,
			candidate.GetSpec(),
			updateIncludesField(request.GetUpdateMask(), "spec.user_data_source"),
		); err != nil {
			return err
		}
		if err := validateBareMetalImmutability(current, candidate, request.GetUpdateMask()); err != nil {
			return err
		}
		return warnOrRollback(ctx, s.logger,
			"Failed to enqueue bare metal instance lifecycle notification",
			"failed to enqueue lifecycle notification",
			func() error {
				return enqueueBareMetalInstanceLifecycleNotification(ctx, current, candidate)
			})
	})
	return
}

func (s *PrivateBareMetalInstancesServer) validateAndResolveUserDataSecret(
	ctx context.Context,
	spec *privatev1.BareMetalInstanceSpec,
	resolve bool,
) error {
	if !resolve || spec.GetUserDataSource().GetSecret() == nil {
		return nil
	}
	resolved, err := validateUserDataSecret(
		ctx, s.logger, s.secretsDao, s.secretStore, spec.GetUserDataSource().GetSecret(),
	)
	if err != nil {
		return err
	}
	spec.GetUserDataSource().SetSecret(resolved)
	return nil
}

// validateAndResolveSshKey resolves and validates the tenant-scoped SSH-key
// Secret and stores only its canonical reference.
func (s *PrivateBareMetalInstancesServer) validateAndResolveSshKey(
	ctx context.Context,
	bmi *privatev1.BareMetalInstance,
) error {
	return s.validateAndResolveSshKeyFromClusterWithCatalogItem(ctx, bmi, nil, nil)
}

func (s *PrivateBareMetalInstancesServer) validateAndResolveSshKeyFromClusterWithCatalogItem(
	ctx context.Context,
	bmi *privatev1.BareMetalInstance,
	inheritedCluster *privatev1.Cluster,
	catalogItemSSHKey *privatev1.SecretReference,
) error {
	if bmi == nil {
		return nil
	}
	if inheritedCluster != nil {
		resolved, err := resolveTenantScopedSSHKeyInheritedFromCluster(
			ctx,
			s.logger,
			s.secretsDao,
			s.secretStore,
			bmi.GetMetadata().GetTenant(),
			bmi.GetSpec().GetSshKey(),
			"spec.ssh_key",
			inheritedCluster,
		)
		if err != nil {
			return err
		}
		if resolved != nil {
			bmi.GetSpec().SetSshKey(resolved.reference)
		}
		return nil
	}
	canonical, err := resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(
		ctx,
		s.logger,
		s.secretsDao,
		s.secretStore,
		s.tenancyLogic,
		bmi.GetMetadata(),
		bmi.GetSpec().GetSshKey(),
		catalogItemSSHKey,
	)
	if err != nil {
		return err
	}
	if canonical != nil {
		bmi.GetSpec().SetSshKey(canonical)
	}
	return nil
}

func (s *PrivateBareMetalInstancesServer) Delete(ctx context.Context,
	request *privatev1.BareMetalInstancesDeleteRequest) (response *privatev1.BareMetalInstancesDeleteResponse, err error) {
	id := request.GetId()
	if id == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "identifier is mandatory")
	}
	instance, err := lockLifecycleResource(ctx, s.generic.dao, id, "BareMetalInstance")
	if err != nil {
		return
	}
	if deleteAlreadyAccepted(instance.GetMetadata()) {
		return &privatev1.BareMetalInstancesDeleteResponse{Object: instance}, nil
	}
	if err = s.lifecycle.rejectManualAttachmentDelete(ctx, "BareMetalInstance", id, instance.GetMetadata()); err != nil {
		return
	}
	// Reject before generic.Delete so a referenced host does not enter DELETING
	// while the tenant removes the FabricDomain and retries.
	if err = s.rejectDeleteIfFabricDomainReferencesHost(ctx, instance); err != nil {
		return
	}
	if instance.GetSpec().GetAutoExternalIpAttachment() {
		s.logger.InfoContext(ctx, "BMI has auto_external_ip_attachment, running cascade cleanup",
			slog.String("bmi_id", id))
		err = s.autoCleanupExternalIP(ctx, id)
		if err != nil {
			s.logger.ErrorContext(ctx, "Auto-EIP cascade cleanup failed",
				slog.String("bmi_id", id), slog.Any("error", err))
			return
		}
	}
	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}
	return
}

// rejectDeleteIfFabricDomainReferencesHost prevents deletion while the projected
// assigned host is referenced by a same-project FabricDomain. When no host has
// been projected yet, delete is accepted and the reconciler checks the live CR.
func (s *PrivateBareMetalInstancesServer) rejectDeleteIfFabricDomainReferencesHost(
	ctx context.Context, instance *privatev1.BareMetalInstance,
) error {
	status := instance.GetStatus()
	host := status.GetExternalHostName()
	if host == "" {
		return nil
	}
	metadata := instance.GetMetadata()
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.project == %q && %q in this.spec.servers",
		metadata.GetTenant(), metadata.GetProject(), host)
	count, firstID, err := countRecords(ctx, s.fabricDomainsDao, filter)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to check FabricDomain host references",
			slog.String("bmi_id", instance.GetId()), slog.Any("error", err))
		return grpcstatus.Error(grpccodes.Internal, "failed to check FabricDomain references")
	}
	if count == 0 {
		return nil
	}
	parentName := fmt.Sprintf("'%s'", instance.GetId())
	if metadata != nil && metadata.GetName() != "" && metadata.GetName() != instance.GetId() {
		parentName = fmt.Sprintf("'%s' (id '%s')", metadata.GetName(), instance.GetId())
	}
	return grpcstatus.Errorf(grpccodes.FailedPrecondition,
		"cannot delete BareMetalInstance %s: %d FabricDomain record(s) still reference it (including '%s')",
		parentName, count, firstID)
}

func (s *PrivateBareMetalInstancesServer) autoCleanupExternalIP(ctx context.Context, bmiID string) error {
	filter := autoCreatedExternalIPAttachmentFilter(bmiID)
	s.logger.InfoContext(ctx, "Auto-EIP cleanup: listing attachments",
		slog.String("bmi_id", bmiID), slog.String("filter", filter))

	listResp, err := s.externalIPAttachmentDao.List().SetFilter(filter).Do(ctx)
	if err != nil {
		return fmt.Errorf("auto_external_ip_attachment cleanup: failed to list attachments: %w", err)
	}

	items := listResp.GetItems()
	s.logger.InfoContext(ctx, "Auto-EIP cleanup: found attachments",
		slog.String("bmi_id", bmiID), slog.Int("count", len(items)))

	for _, attachment := range items {
		attachmentID := attachment.GetId()
		eipRef := attachment.GetSpec().GetExternalIp()
		eipID := refKey(eipRef)
		s.logger.InfoContext(ctx, "Auto-EIP cleanup: deleting attachment",
			slog.String("attachment_id", attachmentID), slog.String("eip_id", eipID))

		if eipID != "" {
			err = s.lifecycle.deleteAttachmentAndExternalIP(ctx, attachmentID, eipID)
			if err != nil {
				return fmt.Errorf("auto_external_ip_attachment cleanup: %w", err)
			}
			s.logger.InfoContext(ctx, "Auto-EIP cleanup: deleted attachment and EIP",
				slog.String("attachment_id", attachmentID), slog.String("eip_id", eipID))
		} else {
			if _, err = s.lifecycle.deleteAttachment(ctx, attachmentID); err != nil {
				return fmt.Errorf("auto_external_ip_attachment cleanup: %w", err)
			}
		}
	}

	if err := s.lifecycle.deleteAutoCreatedExternalIPs(ctx, bmiID); err != nil {
		return fmt.Errorf("auto_external_ip_attachment cleanup: %w", err)
	}

	return nil
}

func (s *PrivateBareMetalInstancesServer) Signal(ctx context.Context,
	request *privatev1.BareMetalInstancesSignalRequest) (response *privatev1.BareMetalInstancesSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

// validateSpec validates fields on the bare metal instance spec that are checked at create time.
func (s *PrivateBareMetalInstancesServer) validateSpec(bmi *privatev1.BareMetalInstance) error {
	if bmi == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "bare metal instance is mandatory")
	}
	spec := bmi.GetSpec()
	if spec == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "bare metal instance spec is mandatory")
	}

	if spec.GetUserDataSource().HasInline() {
		if err := validateBareMetalUserData([]byte(spec.GetUserDataSource().GetInline())); err != nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "spec.user_data_source.inline: %s", err)
		}
	}

	// If none of the authentication inputs are set, the server cannot be accessed after deployment.
	if spec.GetSshKey() == nil &&
		spec.GetUserDataSource().GetInline() == "" && spec.GetUserDataSource().GetSecret() == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"at least one authentication method must be provided: spec.ssh_key, spec.user_data_source.inline or spec.user_data_source.secret")
	}

	return nil
}

// applyDefaultNetworkAttachments completes network_attachments at Create time.
// len==0 injects a sole tenant-default attachment; len==1 fills missing subnet /
// empty security_groups / interface without overwriting supplied values; len>1 is a no-op.
func (s *PrivateBareMetalInstancesServer) applyDefaultNetworkAttachments(
	ctx context.Context, bmi *privatev1.BareMetalInstance, instanceType *privatev1.BareMetalInstanceType) error {
	attachments := bmi.GetSpec().GetNetworkAttachments()
	if len(attachments) > 1 {
		return nil
	}
	if len(attachments) == 1 && attachments[0] != nil &&
		refKey(attachments[0].GetSubnet()) != "" &&
		!securityGroupsMissing(attachments[0]) &&
		attachments[0].GetInterface() != "" {
		return nil
	}

	tenantName := bmi.GetMetadata().GetTenant()
	if tenantName == "" {
		var err error
		tenantName, err = s.tenancyLogic.DetermineDefaultTenant(ctx)
		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to determine default tenant for network attachment defaults",
				slog.Any("error", err))
			return grpcstatus.Errorf(grpccodes.Internal, "failed to determine tenant")
		}
	}
	project := bmi.GetMetadata().GetProject()

	var defaultSubnet *privatev1.Subnet
	if len(attachments) == 0 || needsDefaultSubnetLookup(attachments[0]) {
		var err error
		defaultSubnet, err = findDefaultSubnet(ctx, s.logger, s.subnetsDao, tenantName, project)
		if err != nil {
			return defaultResourceLookupFailure(err, "subnet")
		}
	}
	defaultVN := ""
	if defaultSubnet != nil {
		defaultVN = refKey(defaultSubnet.GetSpec().GetVirtualNetwork())
	}

	if len(attachments) == 0 {
		return s.injectFullDefaultNetworkAttachment(ctx, bmi, tenantName, project, defaultSubnet, instanceType)
	}

	attachment := attachments[0]
	if attachment == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "network_attachments[0]: attachment cannot be null")
	}

	var resolvedSubnet *privatev1.Subnet
	var err error
	if attachment.GetSubnet() == nil || refKey(attachment.GetSubnet()) == "" {
		if defaultSubnet == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachments: subnet is required and no tenant default subnet is available")
		}
		if err := validateResolvedSubnetReady(defaultSubnet, defaultSubnet.GetId(), " in spec.network_attachments[0]"); err != nil {
			return err
		}
		attachment.SetSubnet(privatev1.SubnetLocalReference_builder{Id: defaultSubnet.GetId()}.Build())
		resolvedSubnet = defaultSubnet
	} else if securityGroupsMissing(attachment) {
		resolvedSubnet, err = resolveNetworkingReference(ctx, s.subnetsDao, bmi.GetMetadata(),
			attachment.GetSubnet(), "subnet", grpccodes.InvalidArgument, false)
		if err != nil {
			return err
		}
		// Checked before the missing SecurityGroups, which no value could fix on such a Subnet.
		if err := requirePrimaryRoleSubnet(ctx, s.logger, s.virtualNetworksDao, resolvedSubnet); err != nil {
			return err
		}
	}

	if securityGroupsMissing(attachment) {
		subnetVN := refKey(resolvedSubnet.GetSpec().GetVirtualNetwork())
		if !subnetOnDefaultVirtualNetwork(subnetVN, defaultVN) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachments[0]: security_groups are required when the subnet is not on the tenant default virtual network")
		}
		sg, sgErr := findDefaultSecurityGroup(ctx, s.logger, s.securityGroupsDao, subnetVN, tenantName, project)
		if sgErr != nil {
			s.logger.ErrorContext(ctx, "Failed to look up default security group",
				slog.Any("error", sgErr))
			return defaultResourceLookupFailure(sgErr, "security group")
		}
		if sg == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"spec.network_attachments[0]: security_groups are required and no tenant default security group is available")
		}
		if err := validateResolvedSecurityGroup(sg, sg.GetId(), " in spec.network_attachments[0]", subnetVN); err != nil {
			return err
		}
		attachment.SetSecurityGroups([]*privatev1.SecurityGroupLocalReference{
			privatev1.SecurityGroupLocalReference_builder{Id: sg.GetId()}.Build(),
		})
	}

	if attachment.GetInterface() == "" {
		ifaceName, ifaceErr := s.resolveDefaultInterface(instanceType)
		if ifaceErr != nil {
			return ifaceErr
		}
		if ifaceName != "" {
			attachment.SetInterface(ifaceName)
		}
	}

	bmi.GetSpec().SetNetworkAttachments([]*privatev1.BareMetalNetworkAttachment{attachment})
	return nil
}

func (s *PrivateBareMetalInstancesServer) applyDefaultNetworkAttachmentsForCreate(
	ctx context.Context, bmi *privatev1.BareMetalInstance, instanceType *privatev1.BareMetalInstanceType,
) error {
	clusterWorker := bmi.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation] != ""
	if clusterWorker && !s.settings.ProvisioningEnabled {
		return nil
	}
	return s.applyDefaultNetworkAttachments(ctx, bmi, instanceType)
}

// needsDefaultSubnetLookup reports whether completing an attachment requires
// looking up the tenant's default subnet.
func needsDefaultSubnetLookup(a *privatev1.BareMetalNetworkAttachment) bool {
	if a == nil {
		return true
	}
	if a.GetSubnet() == nil || refKey(a.GetSubnet()) == "" {
		return true
	}
	return securityGroupsMissing(a)
}

// injectFullDefaultNetworkAttachment adds a complete tenant-default attachment
// when the caller omits network_attachments.
func (s *PrivateBareMetalInstancesServer) injectFullDefaultNetworkAttachment(
	ctx context.Context, bmi *privatev1.BareMetalInstance, tenantName, project string,
	defaultSubnet *privatev1.Subnet, instanceType *privatev1.BareMetalInstanceType) error {
	if defaultSubnet == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"spec.network_attachments: at least one network attachment is required and no tenant default subnet is available")
	}
	if err := validateResolvedSubnetReady(defaultSubnet, defaultSubnet.GetId(), " in spec.network_attachments[0]"); err != nil {
		return err
	}
	subnetVN := refKey(defaultSubnet.GetSpec().GetVirtualNetwork())
	sg, err := findDefaultSecurityGroup(ctx, s.logger, s.securityGroupsDao, subnetVN, tenantName, project)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to look up default security group",
			slog.Any("error", err))
		return defaultResourceLookupFailure(err, "security group")
	}
	if sg == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"spec.network_attachments: no tenant default security group is available")
	}
	if err := validateResolvedSecurityGroup(sg, sg.GetId(), " in spec.network_attachments[0]", subnetVN); err != nil {
		return err
	}

	ifaceName, err := s.resolveDefaultInterface(instanceType)
	if err != nil {
		return err
	}

	attachment := privatev1.BareMetalNetworkAttachment_builder{
		Subnet: privatev1.SubnetLocalReference_builder{Id: defaultSubnet.GetId()}.Build(),
		SecurityGroups: []*privatev1.SecurityGroupLocalReference{
			privatev1.SecurityGroupLocalReference_builder{Id: sg.GetId()}.Build(),
		},
	}.Build()
	if ifaceName != "" {
		attachment.SetInterface(ifaceName)
	}

	bmi.GetSpec().SetNetworkAttachments([]*privatev1.BareMetalNetworkAttachment{attachment})
	return nil
}

// securityGroupsMissing reports whether an attachment has no security groups.
func securityGroupsMissing(a *privatev1.BareMetalNetworkAttachment) bool {
	return a == nil || len(a.GetSecurityGroups()) == 0
}

// subnetOnDefaultVirtualNetwork reports whether an attachment subnet belongs to
// the tenant's selected default virtual network.
func subnetOnDefaultVirtualNetwork(subnetVN, defaultSubnetVN string) bool {
	return subnetVN != "" && defaultSubnetVN != "" && subnetVN == defaultSubnetVN
}

// resolveDefaultInterface returns the first fabric-role port on the selected instance type.
func (s *PrivateBareMetalInstancesServer) resolveDefaultInterface(instanceType *privatev1.BareMetalInstanceType) (string, error) {
	for _, port := range instanceType.GetSpec().GetHardware().GetNetworkPorts() {
		if port != nil && strings.EqualFold(port.GetRole(), "fabric") {
			return port.GetName(), nil
		}
	}
	return "", grpcstatus.Errorf(grpccodes.InvalidArgument,
		"bare metal instance type '%s' has no fabric-role network port for default network attachment", instanceType.GetId())
}

// resolveCatalogItem finds the instance's published Catalog Item in the selected tenant/project
// or shared scope, then finds the item's Template under the item's ownership. It applies locked
// and editable field and parameter rules and returns the Template plus an SSH key supplied by the
// Catalog Item when the caller omitted spec.ssh_key.
func (s *PrivateBareMetalInstancesServer) resolveCatalogItem(ctx context.Context,
	bmi *privatev1.BareMetalInstance) (*privatev1.BareMetalInstanceTemplate, *privatev1.SecretReference, error) {
	if bmi == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "bare metal instance is mandatory")
	}
	catalogItemRef := bmi.GetSpec().GetCatalogItem()
	if catalogItemRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "catalog_item is mandatory")
	}
	catalogItemRefStr := refKey(catalogItemRef)

	item, err := resolveAndCanonicalizeLockedReference(ctx, s.catalogItemsDao, bmi.GetMetadata(), catalogItemRef, "catalog item", grpccodes.NotFound)
	if err != nil {
		return nil, nil, err
	}

	if err := validateCatalogItemForCreation(item, catalogItemRefStr); err != nil {
		return nil, nil, err
	}
	catalogItemSSHKey := catalogItemSSHKeyReference(
		item.GetFields().GetSshKey(), bmi.GetSpec().GetSshKey() != nil,
	)

	templateRef := item.GetTemplate()
	if templateRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"catalog item '%s' does not reference a template", catalogItemRefStr)
	}
	templateRef = cloneMessage(templateRef)
	resolvedTemplate, resolveErr := resolveAndCanonicalizeLockedReference(ctx, s.templatesDao, item.GetMetadata(), templateRef, "template", grpccodes.NotFound)
	if resolveErr != nil {
		return nil, nil, resolveErr
	}

	if err := applyBareMetalInstanceCatalogItemPolicies(bmi.GetSpec(), item.GetFields()); err != nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s", err)
	}
	parameters, parameterErr := applyCatalogItemTemplateParameterPolicies(
		utils.BareMetalInstanceTemplateAdapter{BareMetalInstanceTemplate: resolvedTemplate},
		item.GetTemplateParameters(), bmi.GetSpec().GetTemplateParameters())
	if parameterErr != nil {
		return nil, nil, parameterErr
	}
	bmi.GetSpec().SetTemplateParameters(parameters)
	return resolvedTemplate, catalogItemSSHKey, nil
}

// applyBareMetalTemplate validates the instance's Template parameters, fills omitted parameter
// values from the Template, and stores the Template's actual ID, name, and scope.
func (s *PrivateBareMetalInstancesServer) applyBareMetalTemplate(bmi *privatev1.BareMetalInstance, template *privatev1.BareMetalInstanceTemplate) error {
	if bmi.GetSpec().GetInstanceType() == nil && template.GetInstanceType() != nil {
		bmi.GetSpec().SetInstanceType(cloneMessage(template.GetInstanceType()))
	}

	providedParams := bmi.GetSpec().GetTemplateParameters()
	if len(template.GetParameters()) != 0 || len(providedParams) != 0 {
		actualParams, err := utils.ApplyTemplateParameterDefaultsAndValidate(
			utils.BareMetalInstanceTemplateAdapter{BareMetalInstanceTemplate: template}, providedParams,
		)
		if err != nil {
			return err
		}
		bmi.GetSpec().SetTemplateParameters(actualParams)
	}

	bmi.GetSpec().SetTemplate(canonicalBareMetalInstanceTemplateReference(template))
	return nil
}

// validateBareMetalImmutability ensures template, catalog_item, instance_type, disk_image, ssh_key,
// user_data_source.inline, template_parameters, Secure Boot intention and policy,
// auto_external_ip_attachment, and network_attachments cannot be changed after creation.
func validateBareMetalImmutability(
	current, candidate *privatev1.BareMetalInstance,
	mask *fieldmaskpb.FieldMask,
) error {
	updatingTemplate := updateIncludesField(mask, "spec.template")
	updatingCatalogItem := updateIncludesField(mask, "spec.catalog_item")
	updatingInstanceType := updateIncludesField(mask, "spec.instance_type")
	updatingDiskImage := updateIncludesField(mask, "spec.disk_image")
	updatingSshKey := updateIncludesField(mask, "spec.ssh_key")
	updatingUserDataSource := updateIncludesField(mask, "spec.user_data_source")
	updatingTemplateParams := updateIncludesField(mask, "spec.template_parameters")
	updatingAutoExternalIP := updateIncludesField(mask, "spec.auto_external_ip_attachment")
	updatingNetworkAttachments := updateIncludesField(mask, "spec.network_attachments")

	newSpec := candidate.GetSpec()
	existingSpec := current.GetSpec()
	if existingSpec == nil {
		return grpcstatus.Errorf(grpccodes.Internal, "stored bare metal instance is missing spec")
	}
	if err := validateBareMetalSecureBootImmutability(existingSpec, newSpec, mask); err != nil {
		return err
	}

	if updatingTemplate && refKey(existingSpec.GetTemplate()) != refKey(newSpec.GetTemplate()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.template from '%s' to '%s': template is immutable",
			refKey(existingSpec.GetTemplate()), refKey(newSpec.GetTemplate()))
	}

	if updatingCatalogItem {
		ref, err := preserveCatalogItemProvenance(existingSpec.GetCatalogItem(), newSpec.GetCatalogItem(), mask)
		if err != nil {
			return err
		}
		newSpec.SetCatalogItem(ref)
	}
	if updatingInstanceType && !proto.Equal(existingSpec.GetInstanceType(), newSpec.GetInstanceType()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.instance_type: instance type is immutable after creation")
	}
	if updatingDiskImage && !proto.Equal(existingSpec.GetDiskImage(), newSpec.GetDiskImage()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.disk_image from '%s' to '%s': disk image is immutable",
			refKey(existingSpec.GetDiskImage()), refKey(newSpec.GetDiskImage()))
	}

	if updatingSshKey {
		existingKey := existingSpec.GetSshKey()
		newKey := newSpec.GetSshKey()
		sameKey := proto.Equal(existingKey, newKey)
		if existingKey != nil && newKey != nil {
			if newKey.GetId() != "" {
				sameKey = existingKey.GetId() == newKey.GetId()
			} else {
				sameKey = existingKey.GetName() == newKey.GetName() &&
					(newKey.GetProject() == "" || newKey.GetProject() == existingKey.GetProject()) &&
					(newKey.GetTenant() == "" || existingKey.GetTenant() == "" || newKey.GetTenant() == existingKey.GetTenant())
			}
		}
		if !sameKey {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change spec.ssh_key: ssh_key is immutable after creation")
		}
		if existingKey != nil {
			newSpec.SetSshKey(cloneMessage(existingKey))
		}
	}

	if err := validateBareMetalUserDataImmutability(
		existingSpec, newSpec, updatingUserDataSource,
	); err != nil {
		return err
	}

	if updatingTemplateParams {
		templateParamsEqual := func(first, second *anypb.Any) bool {
			return proto.Equal(first, second)
		}
		if !maps.EqualFunc(existingSpec.GetTemplateParameters(), newSpec.GetTemplateParameters(), templateParamsEqual) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change spec.template_parameters: template parameters are immutable")
		}
	}

	if updatingAutoExternalIP && existingSpec.GetAutoExternalIpAttachment() != newSpec.GetAutoExternalIpAttachment() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.auto_external_ip_attachment: auto_external_ip_attachment is immutable after creation")
	}

	if updatingNetworkAttachments {
		if err := compareNetworkAttachmentsImmutability(existingSpec.GetNetworkAttachments(), newSpec.GetNetworkAttachments()); err != nil {
			return err
		}
	}

	return nil
}

func validateBareMetalSecureBootImmutability(
	existingSpec, newSpec *privatev1.BareMetalInstanceSpec,
	mask *fieldmaskpb.FieldMask,
) error {
	if updateIncludesField(mask, "spec.secure_boot") {
		if newSpec.GetSecureBoot() == privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED ||
			existingSpec.GetSecureBoot() != newSpec.GetSecureBoot() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change spec.secure_boot: secure_boot is immutable after creation")
		}
	}

	existingPolicyPresent := existingSpec.HasSecureBootPolicy()
	newPolicyPresent := newSpec.HasSecureBootPolicy()
	if updateIncludesField(mask, "spec.secure_boot_policy") {
		explicitClear := updateMaskIncludesExactPath(mask, "spec.secure_boot_policy") && existingPolicyPresent && !newPolicyPresent
		policyAdded := !existingPolicyPresent && newPolicyPresent
		policyChanged := existingPolicyPresent && newPolicyPresent &&
			existingSpec.GetSecureBootPolicy() != newSpec.GetSecureBootPolicy()
		if explicitClear || policyAdded || policyChanged {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change spec.secure_boot_policy: secure_boot_policy is immutable after creation")
		}
	}
	if existingPolicyPresent && !newPolicyPresent {
		newSpec.SetSecureBootPolicy(existingSpec.GetSecureBootPolicy())
	}
	return nil
}

func validateBareMetalUserDataImmutability(
	existingSpec, newSpec *privatev1.BareMetalInstanceSpec,
	updatingUserDataSource bool,
) error {
	isAtomicMigration := updatingUserDataSource &&
		existingSpec.GetUserDataSource().HasInline() && newSpec.GetUserDataSource().GetSecret() != nil
	if updatingUserDataSource && existingSpec.GetUserDataSource().GetInline() != newSpec.GetUserDataSource().GetInline() && !isAtomicMigration {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.user_data_source.inline: user_data_source.inline is immutable after creation")
	}
	if updatingUserDataSource && existingSpec.GetUserDataSource().GetSecret() != nil &&
		!sameSecretReference(existingSpec.GetUserDataSource().GetSecret(), newSpec.GetUserDataSource().GetSecret()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.user_data_source.secret: user_data_source.secret is immutable after creation")
	}
	return nil
}

func compareNetworkAttachmentsImmutability(existing, updated []*privatev1.BareMetalNetworkAttachment) error {
	if len(existing) != len(updated) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change number of network attachments from %d to %d: network_attachments structure is immutable",
			len(existing), len(updated))
	}
	for i := range existing {
		if refKey(existing[i].GetSubnet()) != refKey(updated[i].GetSubnet()) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change network_attachments[%d].subnet from '%s' to '%s': subnet is immutable",
				i, refKey(existing[i].GetSubnet()), refKey(updated[i].GetSubnet()))
		}
		if existing[i].GetInterface() != updated[i].GetInterface() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change network_attachments[%d].interface from '%s' to '%s': interface is immutable",
				i, existing[i].GetInterface(), updated[i].GetInterface())
		}
		if existing[i].GetPrimary() != updated[i].GetPrimary() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change network_attachments[%d].primary: primary is immutable after creation", i)
		}
		if err := validateImmutableSecurityGroups(
			existing[i].GetSecurityGroups(),
			updated[i].GetSecurityGroups(),
			fmt.Sprintf("network_attachments[%d].security_groups", i),
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *PrivateBareMetalInstancesServer) validateNetworkAttachments(
	bmi *privatev1.BareMetalInstance, instanceType *privatev1.BareMetalInstanceType,
) error {
	attachments := bmi.GetSpec().GetNetworkAttachments()
	if err := validateBareMetalNetworkAttachmentStructure("", attachments); err != nil {
		return err
	}
	if len(attachments) == 0 {
		return nil
	}
	return validateBareMetalAttachmentsForInstanceType("", attachments, instanceType)
}

func validateBareMetalNetworkAttachmentStructure(source string, attachments []*privatev1.BareMetalNetworkAttachment) error {
	prefix := ""
	if source != "" {
		prefix = fmt.Sprintf("field '%s': ", source)
	}

	if len(attachments) > 1 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"%sat most one network attachment is supported", prefix)
	}

	for i, a := range attachments {
		if a == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "%snetwork_attachments[%d]: attachment cannot be null", prefix, i)
		}
		if a.GetSubnet() == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "%snetwork_attachments[%d]: subnet is required", prefix, i)
		}
		if a.HasPrimary() && !a.GetPrimary() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%snetwork_attachments[%d]: primary: false is not supported; omit primary or set primary: true", prefix, i)
		}
	}
	return nil
}

func normalizeSoleBareMetalAttachmentPrimary(attachments []*privatev1.BareMetalNetworkAttachment) {
	if len(attachments) != 1 || attachments[0] == nil {
		return
	}
	attachments[0].SetPrimary(true)
}

func validateBareMetalAttachmentsForInstanceType(
	source string,
	attachments []*privatev1.BareMetalNetworkAttachment,
	instanceType *privatev1.BareMetalInstanceType,
) error {
	prefix := ""
	if source != "" {
		prefix = fmt.Sprintf("field '%s': ", source)
	}
	if instanceType == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%sinstance_type is mandatory", prefix)
	}

	instanceTypeID := instanceType.GetId()
	interfaceRoles := make(map[string]string)
	fabricInterfaces := make(map[string]bool)
	for _, port := range instanceType.GetSpec().GetHardware().GetNetworkPorts() {
		if port == nil {
			continue
		}
		interfaceRoles[port.GetName()] = port.GetRole()
		if strings.EqualFold(port.GetRole(), "fabric") {
			fabricInterfaces[port.GetName()] = true
		}
	}
	if len(fabricInterfaces) == 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"%sinstance type '%s' has no fabric-role network port for tenant network attachment", prefix, instanceTypeID)
	}

	if len(attachments) > len(fabricInterfaces) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"%snumber of network attachments (%d) exceeds available interfaces (%d) on instance type '%s'",
			prefix, len(attachments), len(fabricInterfaces), instanceTypeID)
	}

	for i, attachment := range attachments {
		iface := attachment.GetInterface()
		if iface == "" {
			continue
		}
		role, found := interfaceRoles[iface]
		switch {
		case found && !strings.EqualFold(role, "fabric"):
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%snetwork_attachments[%d]: interface '%s' has role '%s' and cannot be used for tenant networking; interface must have role 'fabric'",
				prefix, i, iface, role)
		case !fabricInterfaces[iface]:
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%snetwork_attachments[%d]: interface '%s' not found in instance type '%s'", prefix, i, iface, instanceTypeID)
		}
		if errs := k8svalidation.IsDNS1123Label(iface); len(errs) > 0 {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%snetwork_attachments[%d]: interface '%s' is not a valid DNS label: %s",
				prefix, i, iface, strings.Join(errs, ", "))
		}
	}

	return nil
}
