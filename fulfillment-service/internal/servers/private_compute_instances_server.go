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

	"github.com/prometheus/client_golang/prometheus"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/computeinstancespec"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateComputeInstancesServerBuilder struct {
	logger             *slog.Logger
	attributionLogic   auth.AttributionLogic
	tenancyLogic       auth.TenancyLogic
	metricsRegisterer  prometheus.Registerer
	filterDesc         protoreflect.MessageDescriptor
	secretStore        vault.SecretStore
	networkingSettings *NetworkingSettings
}

var _ privatev1.ComputeInstancesServer = (*PrivateComputeInstancesServer)(nil)

type PrivateComputeInstancesServer struct {
	privatev1.UnimplementedComputeInstancesServer

	logger             *slog.Logger
	tenancyLogic       auth.TenancyLogic
	generic            *GenericServer[*privatev1.ComputeInstance]
	templatesDao       *dao.GenericDAO[*privatev1.ComputeInstanceTemplate]
	catalogItemsDao    *dao.GenericDAO[*privatev1.ComputeInstanceCatalogItem]
	networkClassesDao  *dao.GenericDAO[*privatev1.NetworkClass]
	subnetsDao         *dao.GenericDAO[*privatev1.Subnet]
	virtualNetworksDao *dao.GenericDAO[*privatev1.VirtualNetwork]
	securityGroupsDao  *dao.GenericDAO[*privatev1.SecurityGroup]
	instanceTypesDao   *dao.GenericDAO[*privatev1.InstanceType]
	diskImagesDao      *dao.GenericDAO[*privatev1.DiskImage]
	externalIPPoolDao  *dao.GenericDAO[*privatev1.ExternalIPPool]
	externalIPDao      *dao.GenericDAO[*privatev1.ExternalIP]
	lifecycle          *externalIPLifecycle
	secretsDao         *dao.GenericDAO[*privatev1.Secret]
	secretStore        vault.SecretStore
	storageTiersDao    *dao.GenericDAO[*privatev1.StorageTier]
	clustersDao        *dao.GenericDAO[*privatev1.Cluster]
	settings           NetworkingSettings
	guards             *networkingGuards
}

func NewPrivateComputeInstancesServer() *PrivateComputeInstancesServerBuilder {
	return &PrivateComputeInstancesServerBuilder{}
}

func (b *PrivateComputeInstancesServerBuilder) SetLogger(value *slog.Logger) *PrivateComputeInstancesServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateComputeInstancesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateComputeInstancesServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateComputeInstancesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateComputeInstancesServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer used to register the metrics for the underlying database
// access objects. This is optional. If not set, no metrics will be recorded.
func (b *PrivateComputeInstancesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateComputeInstancesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateComputeInstancesServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateComputeInstancesServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateComputeInstancesServerBuilder) SetSecretStore(value vault.SecretStore) *PrivateComputeInstancesServerBuilder {
	b.secretStore = value
	return b
}

// SetNetworkingSettings sets the networking installation settings. This is optional; the default is
// DefaultNetworkingSettings.
func (b *PrivateComputeInstancesServerBuilder) SetNetworkingSettings(value NetworkingSettings) *PrivateComputeInstancesServerBuilder {
	b.networkingSettings = &value
	return b
}

func (b *PrivateComputeInstancesServerBuilder) Build() (result *PrivateComputeInstancesServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	// Create the templates DAO:
	templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the catalog items DAO:
	catalogItemsDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the Subnets DAO for network validation:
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

	// Create the SecurityGroups DAO for network validation:
	securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the InstanceTypes DAO for instance type validation:
	instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the DiskImages DAO for disk image validation:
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
		SetMetricsRegisterer(b.metricsRegisterer)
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

	clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Create the generic server:
	generic, err := NewGenericServer[*privatev1.ComputeInstance]().
		SetLogger(b.logger).
		SetService(privatev1.ComputeInstances_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}

	// Create and populate the object:
	guards, err := newNetworkingGuards(b.logger)
	if err != nil {
		return
	}
	networkClassesDao, err := newNetworkClassesDAO(b.logger, b.tenancyLogic, b.metricsRegisterer)
	if err != nil {
		return
	}
	storageTiersDao, err := dao.NewGenericDAO[*privatev1.StorageTier]().SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return
	}
	result = &PrivateComputeInstancesServer{
		storageTiersDao:    storageTiersDao,
		clustersDao:        clustersDao,
		settings:           resolveNetworkingSettings(b.networkingSettings),
		guards:             guards,
		logger:             b.logger,
		tenancyLogic:       b.tenancyLogic,
		generic:            generic,
		templatesDao:       templatesDao,
		catalogItemsDao:    catalogItemsDao,
		networkClassesDao:  networkClassesDao,
		subnetsDao:         subnetsDao,
		virtualNetworksDao: virtualNetworksDao,
		securityGroupsDao:  securityGroupsDao,
		instanceTypesDao:   instanceTypesDao,
		diskImagesDao:      diskImagesDao,
		externalIPPoolDao:  externalIPPoolDao,
		externalIPDao:      externalIPDao,
		secretsDao:         secretsDao,
		secretStore:        b.secretStore,
	}
	result.lifecycle = newExternalIPLifecycle(
		externalIPDao,
		externalIPAttachmentDao,
		nil,
		externalIPPoolDao,
		generic.dao,
		nil,
		nil,
		nil,
	)
	return
}

func (s *PrivateComputeInstancesServer) List(ctx context.Context,
	request *privatev1.ComputeInstancesListRequest) (response *privatev1.ComputeInstancesListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateComputeInstancesServer) Get(ctx context.Context,
	request *privatev1.ComputeInstancesGetRequest) (response *privatev1.ComputeInstancesGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateComputeInstancesServer) Create(ctx context.Context, request *privatev1.ComputeInstancesCreateRequest) (response *privatev1.ComputeInstancesCreateResponse, err error) {
	var warnings []string
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _ *privatev1.ComputeInstance, candidate *privatev1.ComputeInstance) error {
		if err := lockTenantForCreate(ctx, candidate.GetMetadata().GetTenant()); err != nil {
			return err
		}
		warnings, err = s.prepareCreate(ctx, candidate)
		if err == nil && candidate.GetSpec().GetAutoExternalIpAttachment() {
			ensureComputeInstanceFinalizer(candidate, finalizers.Controller)
		}
		return err
	})
	if err != nil {
		return
	}
	if !isDryRun(ctx) && response.GetObject().GetSpec().GetAutoExternalIpAttachment() {
		created := response.GetObject()
		err = createAutomaticExternalIPs(ctx, s.logger, s.settings, s.externalIPPoolDao, s.externalIPDao,
			created.GetMetadata(), created.GetId(), "compute_instance")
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

// prepareCreate fills the new VM before it is stored. It selects either a published Catalog
// Item or a direct Template, applies Catalog rules and Template defaults, then checks the
// resulting image, instance type, network, and other required inputs.
func (s *PrivateComputeInstancesServer) prepareCreate(ctx context.Context, candidate *privatev1.ComputeInstance) (warnings []string, err error) {
	spec := candidate.GetSpec()
	workerCluster, err := s.lockWorkerClusterForCreate(ctx, candidate)
	if err != nil {
		return
	}
	template, catalogItemSSHKey, err := s.resolveCreationSource(ctx, candidate)
	if err != nil {
		return
	}

	err = s.applyComputeTemplate(candidate, template)
	if err != nil {
		return
	}
	// Catalog rules were applied before the network attachment is resolved. Otherwise a locked network field
	// could mistake a server-provided default for a caller override.
	if err = s.resolveNetworkAttachments(ctx, candidate, workerCluster); err != nil {
		return
	}

	// Validate instance type and disk image existence and lifecycle after defaults are applied.
	warnings, err = s.validateInstanceType(ctx, candidate)
	if err != nil {
		return
	}
	diskImage, diskImageWarnings, err := s.validateDiskImage(ctx, candidate)
	if err != nil {
		return
	}
	warnings = append(warnings, diskImageWarnings...)
	if err = validateBootVolumeSize(diskImage, spec.GetBootDisk().GetSizeGib()); err != nil {
		return
	}
	if err = s.validateAndResolveUserDataSecret(ctx, referenceScope{
		tenant: candidate.GetMetadata().GetTenant(), project: candidate.GetMetadata().GetProject(),
	}, spec, userDataSecretTypeForImage(diskImage)); err != nil {
		return
	}
	if err = validateWindowsUserData(candidate, diskImage); err != nil {
		return
	}
	if err = s.validateSSHKeyReference(ctx, candidate, diskImage, catalogItemSSHKey, workerCluster); err != nil {
		return
	}
	err = s.validateStorageTiers(ctx, candidate)
	return
}

// validateStorageTiers checks all disk tiers after Catalog policies and Template defaults
// have been applied. It stores each tier's actual ID and name and rejects inactive
// tiers; volume provisioning chooses the backend later.
func (s *PrivateComputeInstancesServer) validateStorageTiers(ctx context.Context, instance *privatev1.ComputeInstance) error {
	spec := instance.GetSpec()
	disks := append([]*privatev1.ComputeInstanceDisk{spec.GetBootDisk()}, spec.GetAdditionalDisks().GetItems()...)
	for _, disk := range disks {
		ref := disk.GetStorageTier()
		if ref == nil {
			continue
		}
		tier, err := resolveResourceInScope(ctx, s.storageTiersDao, referenceScope{tenant: auth.SharedTenant}, ref.GetId(), ref.GetName(), "storage tier", " in disks", grpccodes.NotFound)
		if err != nil {
			return err
		}
		if err := validateResolvedStorageTier(tier, " in disks"); err != nil {
			return err
		}
		disk.SetStorageTier(canonicalStorageTierReference(tier))
	}
	return nil
}

// validateWindowsUserData enforces XML well-formedness on inline user data when the
// DiskImage's guest OS family is Windows. It is a no-op for non-Windows images and when
// the user data comes from a Secret reference: Linux inline data is treated as opaque,
// and Secret content is validated by the user-data Secret checks instead.
//
// Implements IC-1 from design section 5.
func validateWindowsUserData(
	ci *privatev1.ComputeInstance,
	diskImage *privatev1.DiskImage,
) error {
	if diskImage == nil || diskImage.GetSpec().GetGuestOsFamily() != privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS {
		return nil
	}
	spec := ci.GetSpec()
	if !spec.GetUserDataSource().HasInline() {
		return nil
	}
	if err := isPureXMLNoDTD([]byte(spec.GetUserDataSource().GetInline())); err != nil {
		return mapWindowsXMLValidationError(err, "user_data_source.inline")
	}
	return nil
}

// resolveCreationSource accepts exactly one provisioning source: spec.catalog_item or
// spec.template. For a Catalog Item it finds the item's Template and applies its field rules;
// for a direct Template it resolves that reference under the VM's assigned tenant/project. It
// also returns an SSH key supplied by a Catalog Item policy when the caller omitted that field.
func (s *PrivateComputeInstancesServer) resolveCreationSource(ctx context.Context,
	candidate *privatev1.ComputeInstance) (*privatev1.ComputeInstanceTemplate, *privatev1.SecretReference, error) {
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

// prepareRestartRequest rejects a new pending restart under HALTED and lets a
// separate Stop withdraw an unchanged pending restart. Observed power can lag.
func prepareRestartRequest(current, candidate *privatev1.ComputeInstance) error {
	halted := privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED
	wasHalted := current.GetSpec().GetRunStrategy() == halted
	willHalt := candidate.GetSpec().GetRunStrategy() == halted
	if !wasHalted && !willHalt {
		return nil
	}

	restart := candidate.GetSpec().GetRestartRequestedAt()
	// Private updates may change the acknowledgment and restart signal together.
	lastRestart := candidate.GetStatus().GetLastRestartedAt()
	if restart == nil || (lastRestart != nil && !restart.AsTime().After(lastRestart.AsTime())) {
		return nil
	}

	currentRestart := current.GetSpec().GetRestartRequestedAt()
	if currentRestart != nil && restart.GetSeconds() == currentRestart.GetSeconds() && restart.GetNanos() == currentRestart.GetNanos() {
		if !wasHalted && willHalt {
			candidate.GetSpec().ClearRestartRequestedAt()
		}
		return nil
	}
	return grpcstatus.Error(grpccodes.FailedPrecondition,
		"cannot request a restart when the stored or requested run strategy is HALTED; use a non-HALTED run strategy before requesting a restart")
}

func (s *PrivateComputeInstancesServer) Update(ctx context.Context,
	request *privatev1.ComputeInstancesUpdateRequest) (response *privatev1.ComputeInstancesUpdateResponse, err error) {
	computeInstance := request.GetObject()
	if computeInstance == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "compute instance is mandatory")
		return
	}
	if computeInstance.GetId() == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "compute instance id is mandatory")
		return
	}

	var warnings []string
	var resizeNoOp bool
	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, current, candidate *privatev1.ComputeInstance) error {
		// An explicit empty mask changes nothing, so skip field-specific checks
		// and reference canonicalization. A nil mask still replaces the object.
		if mask := request.GetUpdateMask(); mask != nil && len(mask.GetPaths()) == 0 {
			return nil
		}
		if err := prepareRestartRequest(current, candidate); err != nil {
			return err
		}
		if updateIncludesField(request.GetUpdateMask(), "spec.instance_type") {
			warnings, resizeNoOp, err = s.validateInstanceTypeResize(ctx, current, candidate)
			if err != nil {
				return err
			}
		}
		if resizeNoOp && onlyInstanceTypeMask(request.GetUpdateMask()) {
			candidate.GetSpec().SetInstanceType(current.GetSpec().GetInstanceType())
			return nil
		}
		// Pin an existing user_data_source Secret reference to its stored identity
		// before resolution, so the lookup cannot match a different Secret by name.
		if err := validateComputeUserDataImmutability(current, candidate, request.GetUpdateMask()); err != nil {
			return err
		}
		if updateIncludesField(request.GetUpdateMask(), "spec.user_data_source") {
			// Resolve the disk image without lifecycle checks: disk_image is
			// immutable, so the image may have become OBSOLETE after instance
			// creation. Blocking user_data_source.inline updates in that case would
			// permanently lock out the user.
			diskImage, err := s.lookupDiskImageForUpdate(ctx, candidate)
			if err != nil {
				return err
			}
			if err := s.validateAndResolveUserDataSecret(ctx, referenceScope{
				tenant: current.GetMetadata().GetTenant(), project: current.GetMetadata().GetProject(),
			}, candidate.GetSpec(), userDataSecretTypeForImage(diskImage)); err != nil {
				return err
			}
			if err := validateWindowsUserData(candidate, diskImage); err != nil {
				return err
			}
		}
		if err := validateComputeInstanceImmutability(current, candidate, request.GetUpdateMask()); err != nil {
			return err
		}
		if updateIncludesField(request.GetUpdateMask(), "spec.network_attachments") {
			if err := s.validateNetworkAttachmentsForUpdate(ctx, current, candidate); err != nil {
				return err
			}
		}
		if err := rejectStateChangeWhileDeleting(current, candidate, current.GetMetadata()); err != nil {
			return err
		}
		return warnOrRollback(ctx, s.logger,
			"Failed to enqueue compute instance lifecycle notification",
			"failed to enqueue lifecycle notification",
			func() error {
				return enqueueComputeInstanceLifecycleNotification(ctx, current, candidate)
			})
	})
	if err != nil {
		return
	}
	if len(warnings) > 0 {
		response.SetWarnings(warnings)
	}
	return
}

// validateNetworkAttachmentsForUpdate rechecks the stored attachment dependencies when a
// request masks spec.network_attachments. The persisted ComputeInstance deletion timestamp
// controls whether readiness is required; a timestamp supplied in the update candidate must
// not make a live instance skip those checks.
func (s *PrivateComputeInstancesServer) validateNetworkAttachmentsForUpdate(
	ctx context.Context,
	current, candidate *privatev1.ComputeInstance,
) error {
	if current.GetMetadata().HasDeletionTimestamp() {
		return s.validateNetworkReferencesTenancy(ctx, candidate)
	}

	attachments := candidate.GetSpec().GetNetworkAttachments()
	if err := computeinstancespec.ValidateNetworkAttachments(attachments); err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"invalid network attachments configuration: %s", err.Error())
	}
	if len(attachments) == 0 {
		return nil
	}

	metadata := current.GetMetadata()
	resolutions := make([]*networkAttachmentResolution, len(attachments))
	for i, attachment := range attachments {
		request := networkAttachmentRequest{
			tenant:            metadata.GetTenant(),
			project:           metadata.GetProject(),
			subnetsDao:        s.subnetsDao,
			securityGroupsDao: s.securityGroupsDao,
			subnet:            attachment.GetSubnet(),
			securityGroups:    attachment.GetSecurityGroups(),
			source:            fmt.Sprintf("spec.network_attachments[%d]", i),
		}
		resolution := &networkAttachmentResolution{request: request}
		if err := resolveAttachmentSubnet(ctx, s.guards, request, resolution); err != nil {
			return err
		}
		if len(request.securityGroups) > 0 {
			if err := resolveAttachmentSecurityGroups(ctx, s.guards, request, resolution); err != nil {
				return err
			}
		}
		resolutions[i] = resolution
	}
	if err := lockNetworkAttachments(ctx, s.guards, resolutions); err != nil {
		return err
	}
	var hubReferences []networkingHubReference
	for _, resolution := range resolutions {
		if err := checkAttachmentResolution(resolution.request, resolution); err != nil {
			return err
		}
		hubReferences = append(hubReferences, resolution.hubReferences()...)
	}

	canonicalHubID, err := canonicalNetworkingHubID(ctx, s.logger, s.networkClassesDao)
	if err != nil {
		return err
	}
	return validateNetworkingHubReferences(canonicalHubID, hubReferences...)
}

// validateNetworkReferencesTenancy keeps tenant filtering in place during deletion while
// allowing dependencies to be missing or no longer READY during cleanup.
func (s *PrivateComputeInstancesServer) validateNetworkReferencesTenancy(
	ctx context.Context,
	vm *privatev1.ComputeInstance,
) error {
	if vm == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "compute instance is mandatory")
	}
	if vm.GetSpec() == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "compute instance spec is mandatory")
	}
	if vm.GetMetadata() == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "compute instance metadata is mandatory")
	}

	attachments := vm.GetSpec().GetNetworkAttachments()
	if err := computeinstancespec.ValidateNetworkAttachments(attachments); err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"invalid network attachments configuration: %s", err.Error())
	}
	for _, attachment := range attachments {
		subnetID := refKey(attachment.GetSubnet())
		var subnet *privatev1.Subnet
		if response, err := s.guards.subnets.Get().SetId(subnetID).Do(ctx); err != nil {
			var notFoundErr *dao.ErrNotFound
			if !errors.As(err, &notFoundErr) {
				s.logger.ErrorContext(ctx, "Failed to query Subnet for tenancy check",
					slog.String("subnet_id", subnetID), slog.Any("error", err))
				return grpcstatus.Errorf(grpccodes.Internal, "failed to validate subnet")
			}
		} else {
			subnet = response.GetObject()
			if !computeInstanceNetworkResourceInScope(vm.GetMetadata(), subnet.GetMetadata()) {
				return grpcstatus.Errorf(grpccodes.NotFound, "Subnet '%s' does not exist", subnetID)
			}
		}
		for _, securityGroup := range attachment.GetSecurityGroups() {
			if securityGroup == nil {
				continue
			}
			securityGroupID := refKey(securityGroup)
			response, err := s.guards.securityGroups.Get().SetId(securityGroupID).Do(ctx)
			if err != nil {
				var notFoundErr *dao.ErrNotFound
				if errors.As(err, &notFoundErr) {
					continue
				}
				s.logger.ErrorContext(ctx, "Failed to query SecurityGroup for tenancy check",
					slog.String("security_group_id", securityGroupID), slog.Any("error", err))
				return grpcstatus.Errorf(grpccodes.Internal, "failed to validate security group")
			}
			group := response.GetObject()
			if !computeInstanceNetworkResourceInScope(vm.GetMetadata(), group.GetMetadata()) {
				return grpcstatus.Errorf(grpccodes.NotFound, "SecurityGroup '%s' does not exist", securityGroupID)
			}
			if subnet != nil && refKey(group.GetSpec().GetVirtualNetwork()) !=
				refKey(subnet.GetSpec().GetVirtualNetwork()) {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"security group '%s' does not belong to the attachment Subnet's VirtualNetwork", securityGroupID)
			}
		}
	}
	return nil
}

func computeInstanceNetworkResourceInScope(owner, resource *privatev1.Metadata) bool {
	if owner == nil || resource == nil || resource.GetTenant() != owner.GetTenant() {
		return false
	}
	return resource.GetProject() == owner.GetProject() ||
		(resource.GetLabels()[defaultLabel] == "true" && resource.GetProject() == "")
}

func onlyInstanceTypeMask(mask *fieldmaskpb.FieldMask) bool {
	paths := mask.GetPaths()
	if len(paths) == 0 {
		return false
	}
	for _, path := range paths {
		if path != "spec.instance_type" {
			return false
		}
	}
	return true
}

func (s *PrivateComputeInstancesServer) validateAndResolveUserDataSecret(
	ctx context.Context,
	scope referenceScope,
	spec *privatev1.ComputeInstanceSpec,
	expected privatev1.SecretType,
) error {
	if spec.GetUserDataSource().GetSecret() == nil {
		return nil
	}
	resolved, err := validateUserDataSecretOfType(
		ctx, s.logger, s.secretsDao, s.secretStore, spec.GetUserDataSource().GetSecret(), expected, scope,
	)
	if err != nil {
		return err
	}
	spec.GetUserDataSource().SetSecret(resolved)
	return nil
}

func (s *PrivateComputeInstancesServer) Delete(ctx context.Context,
	request *privatev1.ComputeInstancesDeleteRequest) (response *privatev1.ComputeInstancesDeleteResponse, err error) {
	id := request.GetId()
	if id == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "identifier is mandatory")
	}
	instance, err := lockLifecycleResource(ctx, s.generic.dao, id, "ComputeInstance")
	if err != nil {
		return
	}
	if deleteAlreadyAccepted(instance.GetMetadata()) {
		return &privatev1.ComputeInstancesDeleteResponse{Object: instance}, nil
	}
	if err = s.lifecycle.rejectManualAttachmentDelete(ctx, "ComputeInstance", id, instance.GetMetadata()); err != nil {
		return
	}
	if err = markDeleting(ctx, s.generic.dao, instance); err != nil {
		return
	}
	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}
	return
}

func ensureComputeInstanceFinalizer(ci *privatev1.ComputeInstance, finalizer string) {
	if ci == nil {
		return
	}
	if !ci.HasMetadata() {
		ci.SetMetadata(&privatev1.Metadata{})
	}
	for _, current := range ci.GetMetadata().GetFinalizers() {
		if current == finalizer {
			return
		}
	}
	ci.GetMetadata().SetFinalizers(append(ci.GetMetadata().GetFinalizers(), finalizer))
}

func (s *PrivateComputeInstancesServer) Signal(ctx context.Context,
	request *privatev1.ComputeInstancesSignalRequest) (response *privatev1.ComputeInstancesSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

// applyComputeTemplate validates the VM's Template parameters, fills omitted spec fields from
// the Template, and stores the Template's actual ID, name, and scope on the VM. References
// copied from a shared Template retain that scope when the VM belongs to a tenant.
func (s *PrivateComputeInstancesServer) applyComputeTemplate(
	instance *privatev1.ComputeInstance,
	template *privatev1.ComputeInstanceTemplate,
) error {
	spec := instance.GetSpec()
	parameters, err := utils.ApplyTemplateParameterDefaultsAndValidate(
		utils.ComputeInstanceTemplateAdapter{ComputeInstanceTemplate: template}, spec.GetTemplateParameters())
	if err != nil {
		return err
	}
	spec.SetTemplateParameters(parameters)

	inheritInstanceType := spec.GetInstanceType() == nil
	inheritDiskImage := spec.GetDiskImage() == nil
	utils.ApplySpecDefaults(spec, template.GetSpecDefaults())
	if inheritInstanceType && spec.GetInstanceType() != nil {
		inheritReferenceScope(spec.GetInstanceType(), template.GetMetadata())
	}
	if inheritDiskImage && spec.GetDiskImage() != nil {
		inheritReferenceScope(spec.GetDiskImage(), template.GetMetadata())
	}
	spec.SetTemplate(canonicalComputeInstanceTemplateReference(template))
	return utils.ValidateRequiredSpecFields(spec)
}

// validateInstanceType checks the instance type selected by the caller, Catalog policy, or
// Template and fills its stored ID/name/scope. The VM keeps the reference; the controller
// reads vCPUs and memory from the type later.
func (s *PrivateComputeInstancesServer) validateInstanceType(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
) ([]string, error) {
	spec := ci.GetSpec()
	instanceTypeRef := spec.GetInstanceType()
	if instanceTypeRef == nil || refKey(instanceTypeRef) == "" {
		return nil, nil
	}
	identifier := refKey(instanceTypeRef)

	// OSAC-8315: keep the type until this VM reference commits or rolls back.
	resolved, err := resolveAndCanonicalizeReferenceWithGet(
		ctx, s.instanceTypesDao, ci.GetMetadata(), instanceTypeRef, "instance type", grpccodes.NotFound,
		getShareLockedReferenceResource[*privatev1.InstanceType],
	)
	if err != nil {
		return nil, err
	}
	return validateResolvedInstanceType(resolved, identifier, "")
}

func (s *PrivateComputeInstancesServer) validateInstanceTypeResize(
	ctx context.Context,
	current, candidate *privatev1.ComputeInstance,
) (warnings []string, noOp bool, err error) {
	currentRef := current.GetSpec().GetInstanceType()
	targetRef := candidate.GetSpec().GetInstanceType()
	if currentRef == nil || targetRef == nil {
		return nil, false, grpcstatus.Errorf(grpccodes.InvalidArgument, "instance type is mandatory")
	}
	targetName := refKey(targetRef)
	storedTypeID := currentRef.GetId()
	currentType, err := resolveAndCanonicalizeReference(
		ctx, s.instanceTypesDao, current.GetMetadata(), currentRef, "instance type", grpccodes.NotFound,
	)
	if err != nil {
		return nil, false, err
	}
	targetType, err := resolveAndCanonicalizeReferenceWithGet(
		ctx, s.instanceTypesDao, current.GetMetadata(), targetRef, "instance type", grpccodes.NotFound,
		func(ctx context.Context, resourceDao *dao.GenericDAO[*privatev1.InstanceType], id string) (*privatev1.InstanceType, error) {
			// A persisted ID is already protected from deletion by the VM reference.
			if storedTypeID != "" && id == storedTypeID {
				return getReferenceResource(ctx, resourceDao, id)
			}
			return getShareLockedReferenceResource(ctx, resourceDao, id)
		},
	)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return nil, false, grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"instance type '%s' not found",
				targetName,
			)
		}
		return nil, false, err
	}
	if currentType.GetId() == targetType.GetId() {
		return nil, true, nil
	}

	targetName = targetType.GetMetadata().GetName()
	warnings, err = validateResolvedInstanceType(targetType, targetName, "")
	if err != nil {
		return nil, false, err
	}
	if !proto.Equal(
		currentType.GetSpec().GetGpu(),
		targetType.GetSpec().GetGpu(),
	) {
		return nil, false, grpcstatus.Errorf(
			grpccodes.FailedPrecondition,
			"cannot change GPU configuration when resizing from instance type '%s' to '%s'",
			currentType.GetMetadata().GetName(),
			targetName,
		)
	}

	return warnings, false, nil
}

// validateDiskImage checks the image selected by the caller, Catalog policy, or Template and
// stores its actual ID/name/scope. Deprecated images produce a warning; obsolete ones fail.
func (s *PrivateComputeInstancesServer) validateDiskImage(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
) (*privatev1.DiskImage, []string, error) {
	spec := ci.GetSpec()
	diskImageRef := spec.GetDiskImage()
	if diskImageRef == nil {
		return nil, nil, nil
	}

	key := refKey(diskImageRef)
	if key == "" {
		return nil, nil, nil
	}

	diskImage, err := resolveShareLockedDiskImageReference(ctx, s.diskImagesDao, referenceScope{tenant: ci.GetMetadata().GetTenant(), project: ci.GetMetadata().GetProject()}, diskImageRef, "")
	if err != nil {
		return nil, nil, err
	}
	warnings, err := validateResolvedDiskImage(diskImage, key, "")
	if err != nil {
		return nil, nil, err
	}
	spec.SetDiskImage(canonicalDiskImageReference(diskImage))

	return diskImage, warnings, nil
}

func validateBootVolumeSize(image *privatev1.DiskImage, sizeGiB int32) error {
	spec := image.GetSpec()
	if spec.HasMinimumBootVolumeSizeGib() && sizeGiB < spec.GetMinimumBootVolumeSizeGib() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"This disk image requires at least %d GiB. The boot volume is set to %d GiB.",
			spec.GetMinimumBootVolumeSizeGib(), sizeGiB)
	}
	return nil
}

// lookupDiskImageForUpdate resolves the instance's disk image without lifecycle
// validation. disk_image is immutable, so on the update path we only need the
// image's metadata (e.g. guest OS family) for user-data validation; the image
// may have transitioned to OBSOLETE after the instance was created and that must
// not block subsequent user_data_source.inline changes.
func (s *PrivateComputeInstancesServer) lookupDiskImageForUpdate(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
) (*privatev1.DiskImage, error) {
	ref := ci.GetSpec().GetDiskImage()
	if ref == nil {
		return nil, nil
	}
	key := refKey(ref)
	if key == "" {
		return nil, nil
	}
	return resolveDiskImageReference(ctx, s.diskImagesDao, referenceScope{
		tenant:  ci.GetMetadata().GetTenant(),
		project: ci.GetMetadata().GetProject(),
	}, ref, "")
}

// validateSshPublicKey resolves the SSH-key reference and checks guest-specific
// restrictions on key injection.
func (s *PrivateComputeInstancesServer) validateSshPublicKey(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
	diskImage *privatev1.DiskImage,
) error {
	return s.validateSSHKeyReference(ctx, ci, diskImage, nil, nil)
}

// validateSSHKeyReference resolves the SSH key and checks guest-specific
// restrictions on key injection.
func (s *PrivateComputeInstancesServer) validateSSHKeyReference(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
	diskImage *privatev1.DiskImage,
	catalogItemSSHKey *privatev1.SecretReference,
	workerCluster *privatev1.Cluster,
) error {
	spec := ci.GetSpec()
	keyReference, err := s.resolveSSHKeyReference(ctx, ci, catalogItemSSHKey, workerCluster)
	if err != nil {
		return err
	}
	if keyReference != nil {
		spec.SetSshKey(keyReference)
	}

	// The Windows restriction applies only when a key is actually injected;
	// instances without spec.ssh_key keep their user-data-only validation.
	if keyReference != nil && diskImage != nil && diskImage.GetSpec().GetGuestOsFamily() == privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS {
		return grpcstatus.Error(grpccodes.InvalidArgument, "SSH key injection is not supported for Windows instances")
	}
	return nil
}

// resolveSSHKeyReference resolves and authorizes the instance's SSH-key reference.
// A supplied workerCluster must be the instance's validated, locked parent.
func (s *PrivateComputeInstancesServer) resolveSSHKeyReference(
	ctx context.Context,
	ci *privatev1.ComputeInstance,
	catalogItemSSHKey *privatev1.SecretReference,
	workerCluster *privatev1.Cluster,
) (*privatev1.SecretReference, error) {
	if workerCluster == nil {
		return resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(
			ctx, s.logger, s.secretsDao, s.secretStore, s.tenancyLogic,
			ci.GetMetadata(), ci.GetSpec().GetSshKey(), catalogItemSSHKey,
		)
	}
	resolved, err := resolveTenantScopedSSHKeyInheritedFromCluster(
		ctx, s.logger, s.secretsDao, s.secretStore, ci.GetMetadata().GetTenant(),
		ci.GetSpec().GetSshKey(), "spec.ssh_key", workerCluster,
	)
	if err != nil {
		return nil, err
	}
	if resolved == nil {
		return nil, nil
	}
	return resolved.reference, nil
}

func validateComputeInstanceImmutability(
	current, candidate *privatev1.ComputeInstance,
	updateMask *fieldmaskpb.FieldMask,
) error {
	if err := validateComputeTemplateImmutability(current, candidate, updateMask); err != nil {
		return err
	}
	if err := validateComputeNetworkAttachmentsImmutability(current, candidate, updateMask); err != nil {
		return err
	}
	return validateComputeDiskImmutability(current, candidate, updateMask)
}

// validateComputeTemplateImmutability ensures that template-derived fields cannot be changed after creation.
func validateComputeTemplateImmutability(
	current, candidate *privatev1.ComputeInstance,
	updateMask *fieldmaskpb.FieldMask,
) error {
	updatingTemplate := updateIncludesField(updateMask, "spec.template")
	updatingTemplateParams := updateIncludesField(updateMask, "spec.template_parameters")
	updatingCatalogItem := updateIncludesField(updateMask, "spec.catalog_item")
	updatingDiskImage := updateIncludesField(updateMask, "spec.disk_image")
	updatingSshKey := updateIncludesField(updateMask, "spec.ssh_key")
	updatingAutoExternalIP := updateIncludesField(updateMask, "spec.auto_external_ip_attachment")
	updatingUserDataSource := updateIncludesField(updateMask, "spec.user_data_source")

	if !updatingTemplate && !updatingTemplateParams && !updatingCatalogItem &&
		!updatingDiskImage && !updatingSshKey && !updatingAutoExternalIP && !updatingUserDataSource {
		return nil
	}

	existingSpec := current.GetSpec()
	newSpec := candidate.GetSpec()

	if updatingTemplate && refKey(existingSpec.GetTemplate()) != refKey(newSpec.GetTemplate()) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot change spec.template from '%s' to '%s': template is immutable",
			refKey(existingSpec.GetTemplate()),
			refKey(newSpec.GetTemplate()),
		)
	}

	if updatingTemplateParams {
		templateParamsEqual := func(first, second *anypb.Any) bool {
			return proto.Equal(first, second)
		}
		if !maps.EqualFunc(existingSpec.GetTemplateParameters(), newSpec.GetTemplateParameters(), templateParamsEqual) {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"cannot change spec.template_parameters: template parameters are immutable",
			)
		}
	}

	if updatingCatalogItem {
		ref, err := preserveCatalogItemProvenance(existingSpec.GetCatalogItem(), newSpec.GetCatalogItem(), updateMask)
		if err != nil {
			return err
		}
		newSpec.SetCatalogItem(ref)
	}

	if updatingDiskImage && refKey(existingSpec.GetDiskImage()) != refKey(newSpec.GetDiskImage()) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot change spec.disk_image from '%s' to '%s': disk image is immutable",
			refKey(existingSpec.GetDiskImage()),
			refKey(newSpec.GetDiskImage()),
		)
	}

	if updatingSshKey {
		existingKey := existingSpec.GetSshKey()
		newKey := newSpec.GetSshKey()
		if !sameImmutableSSHKeyReference(existingKey, newKey, current.GetMetadata().GetTenant()) {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change spec.ssh_key: ssh_key is immutable after creation")
		}
		if existingKey != nil {
			newSpec.SetSshKey(proto.Clone(existingKey).(*privatev1.SecretReference))
		}
	}

	if updatingAutoExternalIP && existingSpec.GetAutoExternalIpAttachment() != newSpec.GetAutoExternalIpAttachment() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.auto_external_ip_attachment: auto_external_ip_attachment is immutable after creation")
	}

	// A Secret source is immutable once set. Inline content may be migrated to a Secret.
	if err := validateComputeUserDataImmutability(current, candidate, updateMask); err != nil {
		return err
	}

	return nil
}

// validateComputeUserDataImmutability rejects changes to an existing
// user_data_source Secret reference and pins a matching name-only reference to
// the stored identity before the handler resolves the Secret. Generic reference
// validation may already have resolved the request reference.
func validateComputeUserDataImmutability(
	current, candidate *privatev1.ComputeInstance,
	updateMask *fieldmaskpb.FieldMask,
) error {
	if !updateIncludesField(updateMask, "spec.user_data_source") {
		return nil
	}
	storedSecret := current.GetSpec().GetUserDataSource().GetSecret()
	if storedSecret == nil {
		return nil
	}
	candidateUserData := candidate.GetSpec().GetUserDataSource()
	candidateSecret := candidateUserData.GetSecret()
	if !sameSecretReference(storedSecret, candidateSecret) ||
		(candidateSecret.GetName() != "" && candidateSecret.GetName() != storedSecret.GetName()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change spec.user_data_source.secret: user_data_source.secret is immutable after creation")
	}
	candidateUserData.SetSecret(proto.Clone(storedSecret).(*privatev1.SecretLocalReference))
	return nil
}

func sameImmutableSSHKeyReference(
	existing, candidate *privatev1.SecretReference,
	ownerTenant string,
) bool {
	if proto.Equal(existing, candidate) {
		return true
	}
	if existing == nil || candidate == nil {
		return false
	}
	existingTenant := existing.GetTenant()
	if existingTenant == "" {
		existingTenant = ownerTenant
	}
	candidateTenant := candidate.GetTenant()
	if candidateTenant == "" {
		candidateTenant = ownerTenant
	}
	if existing.GetProject() != candidate.GetProject() || existingTenant != candidateTenant {
		return false
	}
	if candidate.GetId() != "" {
		return existing.GetId() == candidate.GetId() &&
			(candidate.GetName() == "" || existing.GetName() == candidate.GetName())
	}
	return candidate.GetName() != "" && existing.GetName() == candidate.GetName()
}

// validateComputeNetworkAttachmentsImmutability rejects changes to the complete
// network attachment spec after creation.
func validateComputeNetworkAttachmentsImmutability(
	current, candidate *privatev1.ComputeInstance,
	updateMask *fieldmaskpb.FieldMask,
) error {
	updatingNetworkAttachments := updateIncludesField(updateMask, "spec.network_attachments")

	if !updatingNetworkAttachments {
		return nil
	}

	existingAttachments := current.GetSpec().GetNetworkAttachments()
	if err := computeinstancespec.ValidateNetworkAttachments(existingAttachments); err != nil {
		return grpcstatus.Errorf(grpccodes.Internal, "failed to parse existing network attachments configuration: %s", err.Error())
	}
	newAttachments := candidate.GetSpec().GetNetworkAttachments()
	if err := computeinstancespec.ValidateNetworkAttachments(newAttachments); err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid network attachments configuration: %s", err.Error())
	}

	// Check that the number of attachments hasn't changed
	// (array size immutability - defense-in-depth with CRD validation)
	if len(existingAttachments) != len(newAttachments) {
		return grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot change number of network attachments from %d to %d",
			len(existingAttachments),
			len(newAttachments),
		)
	}

	for i := range existingAttachments {
		existingSubnet := existingAttachments[i].GetSubnet()
		newSubnet := newAttachments[i].GetSubnet()
		if refKey(existingSubnet) != refKey(newSubnet) {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"cannot change network_attachments[%d].subnet from '%s' to '%s': subnet is immutable",
				i, refKey(existingSubnet), refKey(newSubnet),
			)
		}
		if err := validateImmutableSecurityGroups(
			existingAttachments[i].GetSecurityGroups(),
			newAttachments[i].GetSecurityGroups(),
			fmt.Sprintf("network_attachments[%d].security_groups", i),
		); err != nil {
			return err
		}
	}

	return nil
}

// validateComputeDiskImmutability ensures that boot_disk and additional_disks cannot be
// modified after creation. The entire DiskSpec is immutable (size_gib and storage_tier).
func validateComputeDiskImmutability(
	current, candidate *privatev1.ComputeInstance,
	updateMask *fieldmaskpb.FieldMask,
) error {
	updatingBootDisk := updateIncludesField(updateMask, "spec.boot_disk")
	updatingAdditionalDisks := updateIncludesField(updateMask, "spec.additional_disks")

	if !updatingBootDisk && !updatingAdditionalDisks {
		return nil
	}

	existingSpec := current.GetSpec()
	newSpec := candidate.GetSpec()

	// Validate boot_disk immutability
	if updatingBootDisk {
		existingBootDisk := existingSpec.GetBootDisk()
		newBootDisk := newSpec.GetBootDisk()

		if existingBootDisk.GetSizeGib() != newBootDisk.GetSizeGib() {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"cannot change spec.boot_disk.size_gib from %d to %d: boot disk is immutable",
				existingBootDisk.GetSizeGib(), newBootDisk.GetSizeGib(),
			)
		}

		if !storageTierRefsEqual(existingBootDisk.GetStorageTier(), newBootDisk.GetStorageTier()) {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"cannot change spec.boot_disk.storage_tier from %q to %q: boot disk is immutable",
				existingBootDisk.GetStorageTier().GetName(), newBootDisk.GetStorageTier().GetName(),
			)
		}
	}

	// Validate additional_disks immutability
	if updatingAdditionalDisks {
		existingDisks := existingSpec.GetAdditionalDisks().GetItems()
		newDisks := newSpec.GetAdditionalDisks().GetItems()

		if len(existingDisks) != len(newDisks) {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"cannot change spec.additional_disks list length from %d to %d: additional disks are immutable",
				len(existingDisks), len(newDisks),
			)
		}

		for i := range existingDisks {
			existingDisk := existingDisks[i]
			newDisk := newDisks[i]

			if existingDisk.GetSizeGib() != newDisk.GetSizeGib() {
				return grpcstatus.Errorf(
					grpccodes.InvalidArgument,
					"cannot change spec.additional_disks[%d].size_gib from %d to %d: disk is immutable",
					i, existingDisk.GetSizeGib(), newDisk.GetSizeGib(),
				)
			}

			if !storageTierRefsEqual(existingDisk.GetStorageTier(), newDisk.GetStorageTier()) {
				return grpcstatus.Errorf(
					grpccodes.InvalidArgument,
					"cannot change spec.additional_disks[%d].storage_tier from %q to %q: disk is immutable",
					i, existingDisk.GetStorageTier().GetName(), newDisk.GetStorageTier().GetName(),
				)
			}
		}
	}

	return nil
}

// storageTierRefsEqual compares two StorageTierReference values for equality.
// If both have non-empty IDs, comparison is by ID. Otherwise falls back to name comparison.
func storageTierRefsEqual(a, b *privatev1.StorageTierReference) bool {
	if a.GetId() != "" && b.GetId() != "" {
		return a.GetId() == b.GetId()
	}
	return a.GetName() == b.GetName()
}

// resolveCatalogItem finds the VM's published Catalog Item in the VM's selected tenant/project
// or shared scope, then finds the item's Template under the item's ownership. It applies locked
// and editable field and parameter rules to the new VM and returns the Template and any
// SSH key supplied by a Catalog Item policy when the caller omitted spec.ssh_key.
func (s *PrivateComputeInstancesServer) resolveCatalogItem(
	ctx context.Context, ci *privatev1.ComputeInstance,
) (*privatev1.ComputeInstanceTemplate, *privatev1.SecretReference, error) {
	if ci == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
	}
	catalogItemRef := ci.GetSpec().GetCatalogItem()
	if catalogItemRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "catalog_item is mandatory")
	}
	catalogItemRefStr := refKey(catalogItemRef)

	catalogItem, err := resolveAndCanonicalizeLockedReference(ctx, s.catalogItemsDao, ci.GetMetadata(), catalogItemRef, "catalog item", grpccodes.NotFound)
	if err != nil {
		return nil, nil, err
	}

	if err := validateCatalogItemForCreation(catalogItem, catalogItemRefStr); err != nil {
		return nil, nil, err
	}
	catalogItemSSHKey := catalogItemSSHKeyReference(
		catalogItem.GetFields().GetSshKey(), ci.GetSpec().GetSshKey() != nil,
	)

	templateRef := catalogItem.GetTemplate()
	if templateRef == nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"catalog item '%s' does not reference a template", catalogItemRefStr)
	}
	templateRef = cloneMessage(templateRef)
	resolvedTemplate, resolveErr := resolveAndCanonicalizeLockedReference(ctx, s.templatesDao, catalogItem.GetMetadata(), templateRef, "template", grpccodes.InvalidArgument)
	if resolveErr != nil {
		return nil, nil, resolveErr
	}
	if err := applyComputeInstanceCatalogItemPolicies(ci.GetSpec(), catalogItem.GetFields()); err != nil {
		return nil, nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s", err)
	}
	parameters, parameterErr := applyCatalogItemTemplateParameterPolicies(
		utils.ComputeInstanceTemplateAdapter{ComputeInstanceTemplate: resolvedTemplate},
		catalogItem.GetTemplateParameters(), ci.GetSpec().GetTemplateParameters())
	if parameterErr != nil {
		return nil, nil, parameterErr
	}
	ci.GetSpec().SetTemplateParameters(parameters)
	return resolvedTemplate, catalogItemSSHKey, nil
}

// resolveNetworkAttachments resolves the network attachment list of a new VM and stores it with the primary attachment
// first.
func (s *PrivateComputeInstancesServer) resolveNetworkAttachments(ctx context.Context,
	vm *privatev1.ComputeInstance, workerCluster *privatev1.Cluster) error {
	spec := vm.GetSpec()
	if workerCluster != nil && !s.settings.ProvisioningEnabled {
		if len(spec.GetNetworkAttachments()) != 0 {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"provider networking is disabled; a CaaS worker cannot request a tenant network attachment")
		}
		return nil
	}
	resolutions, err := resolveComputeNetworkAttachments(ctx, s.logger, s.guards, s.settings, networkAttachmentRequest{
		tenant:              vm.GetMetadata().GetTenant(),
		project:             vm.GetMetadata().GetProject(),
		subnetsDao:          s.subnetsDao,
		securityGroupsDao:   s.securityGroupsDao,
		automaticGroupOwner: workerCluster.GetId(),
	}, spec.GetNetworkAttachments())
	if err != nil {
		return err
	}
	attachments := make([]*privatev1.ComputeNetworkAttachment, len(resolutions))
	var hubReferences []networkingHubReference
	for i, resolution := range resolutions {
		attachments[i] = privatev1.ComputeNetworkAttachment_builder{
			Subnet:         resolution.subnetReference(),
			SecurityGroups: resolution.securityGroupReferences(),
		}.Build()
		hubReferences = append(hubReferences, resolution.hubReferences()...)
	}
	spec.SetNetworkAttachments(attachments)

	canonicalHubID, err := canonicalNetworkingHubID(ctx, s.logger, s.networkClassesDao)
	if err != nil {
		return err
	}
	return validateNetworkingHubReferences(canonicalHubID, hubReferences...)
}
