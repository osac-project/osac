/*
Copyright (c) 2026 Red Hat Inc.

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
	"slices"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shopspring/decimal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// PrivatePriceEstimatesServerBuilder builds the private estimate service.
type PrivatePriceEstimatesServerBuilder struct {
	logger            *slog.Logger
	provider          *billing.Provider
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
}

// PrivatePriceEstimatesServer evaluates selected catalog configurations using fresh provider data.
type PrivatePriceEstimatesServer struct {
	privatev1.UnimplementedPriceEstimatesServer
	logger                 *slog.Logger
	provider               *billing.Provider
	tenancyLogic           auth.TenancyLogic
	computeCatalogItems    *dao.GenericDAO[*privatev1.ComputeInstanceCatalogItem]
	computeTemplates       *dao.GenericDAO[*privatev1.ComputeInstanceTemplate]
	instanceTypes          *dao.GenericDAO[*privatev1.InstanceType]
	diskImages             *dao.GenericDAO[*privatev1.DiskImage]
	storageTiers           *dao.GenericDAO[*privatev1.StorageTier]
	bareMetalInstanceTypes *dao.GenericDAO[*privatev1.BareMetalInstanceType]
	clusterCatalogItems    *dao.GenericDAO[*privatev1.ClusterCatalogItem]
	attribution            *TenantBillingAttribution
}

var _ privatev1.PriceEstimatesServer = (*PrivatePriceEstimatesServer)(nil)

// NewPrivatePriceEstimatesServer starts building the private estimate service.
func NewPrivatePriceEstimatesServer() *PrivatePriceEstimatesServerBuilder {
	return &PrivatePriceEstimatesServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *PrivatePriceEstimatesServerBuilder) SetLogger(value *slog.Logger) *PrivatePriceEstimatesServerBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider. This is mandatory.
func (b *PrivatePriceEstimatesServerBuilder) SetProvider(value *billing.Provider) *PrivatePriceEstimatesServerBuilder {
	b.provider = value
	return b
}

// SetTenancyLogic sets the tenancy logic used by project and catalog lookups. This is mandatory.
func (b *PrivatePriceEstimatesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivatePriceEstimatesServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the registerer used by the underlying DAOs.
func (b *PrivatePriceEstimatesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivatePriceEstimatesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// Build constructs the private estimate service and its tenant-scoped read dependencies.
func (b *PrivatePriceEstimatesServerBuilder) Build() (*PrivatePriceEstimatesServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.provider == nil {
		return nil, errors.New("provider is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	computeItems, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	computeTemplates, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	instanceTypes, err := dao.NewGenericDAO[*privatev1.InstanceType]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	diskImages, err := dao.NewGenericDAO[*privatev1.DiskImage]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	storageTiers, err := dao.NewGenericDAO[*privatev1.StorageTier]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	bareMetalTypes, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	clusterItems, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	assignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().
		SetLogger(b.logger).SetTableName("tenant_billing_assignments").
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
	if err != nil {
		return nil, err
	}
	accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().
		SetLogger(b.logger).SetTableName("billing_accounts").
		SetTenancyLogic(billingAccountsTenancy{}).Build()
	if err != nil {
		return nil, err
	}
	tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().
		SetLogger(b.logger).
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
	if err != nil {
		return nil, err
	}
	attribution, err := NewTenantBillingAttribution().
		SetBindings(assignments).
		SetAccounts(accounts).
		SetTenants(tenants).
		Build()
	if err != nil {
		return nil, err
	}
	return &PrivatePriceEstimatesServer{
		logger: b.logger, provider: b.provider, tenancyLogic: b.tenancyLogic, computeCatalogItems: computeItems,
		computeTemplates: computeTemplates, instanceTypes: instanceTypes, diskImages: diskImages,
		storageTiers: storageTiers, bareMetalInstanceTypes: bareMetalTypes,
		clusterCatalogItems: clusterItems, attribution: attribution,
	}, nil
}

// priceEstimateComponent is one priced line of an estimate: the pricing request and the response description.
type priceEstimateComponent struct {
	request     pricing.ComponentRequest
	description string
}

func (s *PrivatePriceEstimatesServer) Create(ctx context.Context,
	request *privatev1.PriceEstimatesCreateRequest) (*privatev1.PriceEstimatesCreateResponse, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)

	adapter, err := requireAdapter(s.provider)
	if err != nil {
		if status.Code(err) == codes.Unavailable {
			return nil, billingFailure(codes.FailedPrecondition, "billing pricing is unavailable", pricing.ReasonCoverageUnavailable)
		}
		return nil, err
	}
	if request == nil || request.GetConfiguration() == nil {
		return nil, status.Error(codes.InvalidArgument, "configuration is required")
	}
	tenantID := request.GetTenantId()
	if tenantID == "" {
		return nil, status.Error(codes.InvalidArgument, "tenant_id is required")
	}
	if !auth.SubjectFromContext(ctx).Tenants.Contains(tenantID) {
		return nil, status.Error(codes.PermissionDenied, "tenant is not authorized")
	}

	configuration := request.GetConfiguration()
	var components []priceEstimateComponent
	switch selected := configuration.GetService().(type) {
	case *privatev1.PriceEstimateConfiguration_ComputeInstance:
		components, err = s.computeInstanceComponents(ctx, tenantID, configuration.GetProject(), selected.ComputeInstance)
	case *privatev1.PriceEstimateConfiguration_Cluster:
		components, err = s.clusterComponents(ctx, tenantID, configuration.GetProject(), selected.Cluster)
	default:
		return nil, billingFailure(codes.InvalidArgument, "service is not supported for estimates", "UNSUPPORTED_SERVICE")
	}
	if err != nil {
		return nil, err
	}
	if len(components) == 0 {
		return nil, billingFailure(codes.FailedPrecondition, "configuration has no billable components", pricing.ReasonCoverageGap)
	}

	account, ineligible, err := s.connectedBillingAccount(ctx, tenantID)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to resolve tenant billing account", "tenant_id", tenantID, "error", err)
		return nil, status.Error(codes.Internal, "failed to resolve tenant billing account")
	}
	if ineligible != nil {
		return nil, ineligible
	}
	componentRequests := make([]pricing.ComponentRequest, 0, len(components))
	for _, component := range components {
		componentRequests = append(componentRequests, component.request)
	}
	resolved, err := pricing.NewResolver(adapter).Resolve(ctx, pricing.Request{
		Currency: account.GetStatus().GetBaseCurrency(), Components: componentRequests,
	})
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "configuration has invalid billable values")
	}
	if resolved.Aggregate != pricing.AggregateCurrent {
		return nil, priceEstimateResolutionError(resolved)
	}

	responseComponents := make([]*privatev1.PriceEstimateComponent, 0, len(resolved.Components))
	hourlyTotal, monthlyTotal := decimal.Zero, decimal.Zero
	for index, component := range resolved.Components {
		hourlyTotal = hourlyTotal.Add(component.PerHour)
		monthlyTotal = monthlyTotal.Add(component.PerMonth)
		responseComponents = append(responseComponents, privatev1.PriceEstimateComponent_builder{
			Service: component.Service, Description: components[index].description,
			RateAmount: component.PerSecond.String(), RateUnit: "second",
			HourlyAmount: component.PerHour.String(), MonthlyAmount: component.PerMonth.String(),
		}.Build())
	}
	estimate := privatev1.PriceEstimate_builder{
		CurrencyCode: resolved.Currency, Components: responseComponents,
		HourlyAmount: hourlyTotal.String(), MonthlyAmount: monthlyTotal.String(),
		Status: privatev1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT,
	}.Build()
	return privatev1.PriceEstimatesCreateResponse_builder{Object: estimate}.Build(), nil
}

// connectedBillingAccount returns the tenant's connected billing account when it is active in the billing provider.
// The caller must already be authorized for tenantID. ineligible is non-nil when the tenant has no connected account
// or the account is not active; it is a FAILED_PRECONDITION carrying billingAccountUnavailableReason, and no lookup
// error is reported through it. err is set only when the account lookup itself fails.
func (s *PrivatePriceEstimatesServer) connectedBillingAccount(ctx context.Context, tenantID string) (
	account *privatev1.BillingAccount, ineligible, err error,
) {
	unavailable := failedPreconditionWithReason(billingAccountUnavailableReason,
		"tenant has no connected billing account")
	if !auth.SubjectFromContext(ctx).Tenants.Contains(tenantID) {
		return nil, unavailable, nil
	}
	_, account, err = s.attribution.ConnectedActiveAccount(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if account == nil || assignmentAccountState(account) != billing.AccountActive {
		return nil, unavailable, nil
	}
	return account, nil, nil
}

// ensureProjectVisible allows an empty project; otherwise the project must be visible to tenantID, and a failed
// visibility lookup is reported as INTERNAL.
func (s *PrivatePriceEstimatesServer) ensureProjectVisible(ctx context.Context, tenantID, project string) error {
	if project == "" {
		return nil
	}
	visibility, err := s.tenancyLogic.DetermineVisibility(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to verify project authorization", "tenant_id", tenantID, "error", err)
		return status.Error(codes.Internal, "failed to verify project authorization")
	}
	if !visibility.IsProjectVisible(tenantID, project) {
		return status.Error(codes.PermissionDenied, "project is not authorized")
	}
	return nil
}

// computeCatalogItem resolves the reference by id or name in the tenant and project scope, and reports a hidden
// item as NOT_FOUND.
func (s *PrivatePriceEstimatesServer) computeCatalogItem(ctx context.Context, tenantID, project string,
	reference *privatev1.ComputeInstanceCatalogItemReference) (*privatev1.ComputeInstanceCatalogItem, error) {
	if reference == nil || (reference.GetId() == "" && reference.GetName() == "") {
		return nil, status.Error(codes.InvalidArgument, "compute_instance.catalog_item must specify id or name")
	}
	owner := privatev1.Metadata_builder{Tenant: tenantID, Project: project}.Build()
	ref := proto.Clone(reference).(*privatev1.ComputeInstanceCatalogItemReference)
	item, err := resolveAndCanonicalizeReference(ctx, s.computeCatalogItems, owner, ref,
		"compute instance catalog item", codes.NotFound)
	if err != nil {
		return nil, visibleCatalogItemError(err)
	}
	if !visibleCatalogItem(item, tenantID) {
		return nil, status.Error(codes.NotFound, "selected catalog item is not visible")
	}
	return item, nil
}

// clusterCatalogItem resolves the reference by id or name in the tenant and project scope, and reports a hidden
// item as NOT_FOUND.
func (s *PrivatePriceEstimatesServer) clusterCatalogItem(ctx context.Context, tenantID, project string,
	reference *privatev1.ClusterCatalogItemReference) (*privatev1.ClusterCatalogItem, error) {
	if reference == nil || (reference.GetId() == "" && reference.GetName() == "") {
		return nil, status.Error(codes.InvalidArgument, "cluster.catalog_item must specify id or name")
	}
	owner := privatev1.Metadata_builder{Tenant: tenantID, Project: project}.Build()
	ref := proto.Clone(reference).(*privatev1.ClusterCatalogItemReference)
	item, err := resolveAndCanonicalizeReference(ctx, s.clusterCatalogItems, owner, ref,
		"cluster catalog item", codes.NotFound)
	if err != nil {
		return nil, visibleCatalogItemError(err)
	}
	if !visibleCatalogItem(item, tenantID) {
		return nil, status.Error(codes.NotFound, "selected catalog item is not visible")
	}
	return item, nil
}

// visibleCatalogItem reports whether item is published, not soft-deleted, and owned by tenantID or by the
// shared tenant.
func visibleCatalogItem(item catalogItem, tenantID string) bool {
	metadata := item.GetMetadata()
	return metadata != nil && !metadata.HasDeletionTimestamp() && item.GetPublished() &&
		(metadata.GetTenant() == tenantID || metadata.GetTenant() == auth.SharedTenant)
}

// visibleCatalogItemError maps INVALID_ARGUMENT errors whose message contains "must belong" or "has been deleted"
// to NOT_FOUND, so a hidden item is indistinguishable from a missing one.
func visibleCatalogItemError(err error) error {
	if status.Code(err) == codes.InvalidArgument {
		message := status.Convert(err).Message()
		if strings.Contains(message, "must belong") || strings.Contains(message, "has been deleted") {
			return status.Error(codes.NotFound, "selected catalog item is not visible")
		}
	}
	return err
}

// computeInstanceComponents prices the same metered lines as catalog pricing for the resolved VM:
// instance type and boot-disk size, then one additional-disk size line per disk. Image and storage
// tier are match conditions on those lines, not separate charges.
func (s *PrivatePriceEstimatesServer) computeInstanceComponents(ctx context.Context, tenantID, project string,
	selection *privatev1.ComputeInstancePriceEstimate) ([]priceEstimateComponent, error) {
	if selection == nil {
		return nil, status.Error(codes.InvalidArgument, "compute_instance is required")
	}
	if err := s.ensureProjectVisible(ctx, tenantID, project); err != nil {
		return nil, err
	}
	item, err := s.computeCatalogItem(ctx, tenantID, project, selection.GetCatalogItem())
	if err != nil {
		return nil, err
	}
	spec := &privatev1.ComputeInstanceSpec{}
	if selection.GetInstanceType() != nil {
		spec.SetInstanceType(proto.Clone(selection.GetInstanceType()).(*privatev1.InstanceTypeReference))
	}
	if selection.HasAdditionalDisks() {
		spec.SetAdditionalDisks(proto.Clone(selection.GetAdditionalDisks()).(*privatev1.ComputeInstanceDiskList))
	}
	if err := applyComputeInstanceCatalogItemPolicies(spec, item.GetFields()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "billable values do not match the catalog item")
	}
	if err := s.applyEstimateTemplateDefaults(ctx, spec, item); err != nil {
		return nil, err
	}
	owner := privatev1.Metadata_builder{Tenant: tenantID, Project: project}.Build()
	if err := s.resolveComputeEstimateReferences(ctx, owner, spec); err != nil {
		return nil, err
	}
	instanceType := spec.GetInstanceType()
	if instanceType == nil || instanceType.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "compute_instance.instance_type must be explicit")
	}
	values := map[string]string{dimensionInstanceType: instanceType.GetName()}
	if image := spec.GetDiskImage(); image != nil {
		if value := estimateMatchValue(image.GetName(), image.GetId()); value != "" {
			values[dimensionImage] = value
		}
	}
	if boot := spec.GetBootDisk(); boot != nil {
		if boot.HasSizeGib() && boot.GetSizeGib() > 0 {
			values[dimensionBootDiskSize] = strconv.Itoa(int(boot.GetSizeGib()))
		}
		if tier := boot.GetStorageTier(); tier != nil {
			if value := estimateMatchValue(tier.GetName(), tier.GetId()); value != "" {
				values[dimensionBootDiskStorageTier] = value
			}
		}
	}
	components := []priceEstimateComponent{newEstimateComponent(serviceComputeInstance, dimensionInstanceType,
		instanceType.GetName(), maps.Clone(values))}
	size := values[dimensionBootDiskSize]
	if size == "" {
		return nil, status.Error(codes.InvalidArgument, "compute_instance.boot_disk.size_gib must be set")
	}
	components = append(components, newEstimateComponent(serviceComputeInstance, dimensionBootDiskSize,
		"boot disk "+size+" GiB", maps.Clone(values)))
	for index, disk := range spec.GetAdditionalDisks().GetItems() {
		if disk == nil || !disk.HasSizeGib() || disk.GetSizeGib() <= 0 {
			return nil, status.Errorf(codes.InvalidArgument, "compute_instance.additional_disks[%d].size_gib is required", index)
		}
		diskValues := maps.Clone(values)
		diskValues[dimensionAdditionalDiskSize] = strconv.Itoa(int(disk.GetSizeGib()))
		if tier := disk.GetStorageTier(); tier != nil {
			if value := estimateMatchValue(tier.GetName(), tier.GetId()); value != "" {
				diskValues[dimensionAdditionalStorageTier] = value
			}
		}
		components = append(components, newEstimateComponent(serviceComputeInstance, dimensionAdditionalDiskSize,
			fmt.Sprintf("additional disk %d GiB", disk.GetSizeGib()), diskValues))
	}
	return components, nil
}

// applyEstimateTemplateDefaults fills billable fields the caller and the catalog policy both left
// empty, using the same template defaults VM creation applies after catalog policy.
func (s *PrivatePriceEstimatesServer) applyEstimateTemplateDefaults(
	ctx context.Context, spec *privatev1.ComputeInstanceSpec, item *privatev1.ComputeInstanceCatalogItem,
) error {
	templateReference := item.GetTemplate()
	if templateReference == nil || (templateReference.GetId() == "" && templateReference.GetName() == "") {
		return nil
	}
	templateReference = proto.Clone(templateReference).(*privatev1.ComputeInstanceTemplateReference)
	template, err := resolveAndCanonicalizeReference(ctx, s.computeTemplates, item.GetMetadata(), templateReference,
		"compute instance template", codes.NotFound)
	if err != nil {
		return err
	}
	inheritInstanceType := spec.GetInstanceType() == nil
	inheritDiskImage := spec.GetDiskImage() == nil
	utils.ApplySpecDefaults(spec, template.GetSpecDefaults())
	if inheritInstanceType && spec.GetInstanceType() != nil {
		cloned := proto.Clone(spec.GetInstanceType()).(*privatev1.InstanceTypeReference)
		spec.SetInstanceType(cloned)
		inheritReferenceScope(cloned, template.GetMetadata())
	}
	if inheritDiskImage && spec.GetDiskImage() != nil {
		cloned := proto.Clone(spec.GetDiskImage()).(*privatev1.DiskImageReference)
		spec.SetDiskImage(cloned)
		inheritReferenceScope(cloned, template.GetMetadata())
	}
	return nil
}

// resolveComputeEstimateReferences fills the billing name of ID-only references. Name-only
// selections stay pricing identifiers and are not admission-checked.
func (s *PrivatePriceEstimatesServer) resolveComputeEstimateReferences(
	ctx context.Context, owner *privatev1.Metadata, spec *privatev1.ComputeInstanceSpec,
) error {
	if instanceType := spec.GetInstanceType(); instanceType != nil {
		if err := resolvePricedReference(ctx, s.instanceTypes, owner, instanceType, "instance type"); err != nil {
			return err
		}
	}
	if image := spec.GetDiskImage(); image != nil {
		if err := resolvePricedReference(ctx, s.diskImages, owner, image, "disk image"); err != nil {
			return err
		}
	}
	if boot := spec.GetBootDisk(); boot != nil && boot.GetStorageTier() != nil {
		cloned := proto.Clone(boot.GetStorageTier()).(*privatev1.StorageTierReference)
		boot.SetStorageTier(cloned)
		if err := s.resolveEstimateStorageTier(ctx, cloned, " in boot disk"); err != nil {
			return err
		}
	}
	for _, disk := range spec.GetAdditionalDisks().GetItems() {
		if disk == nil || disk.GetStorageTier() == nil {
			continue
		}
		cloned := proto.Clone(disk.GetStorageTier()).(*privatev1.StorageTierReference)
		disk.SetStorageTier(cloned)
		if err := s.resolveEstimateStorageTier(ctx, cloned, " in additional disks"); err != nil {
			return err
		}
	}
	return nil
}

// resolveEstimateStorageTier fills the billing name of an ID-only storage tier. StorageTierReference
// cannot select a tenant and VMs resolve tiers in the shared tenant, so the lookup uses the shared
// scope like VM creation does. Name-bearing selections stay pricing identifiers and are not looked up.
func (s *PrivatePriceEstimatesServer) resolveEstimateStorageTier(
	ctx context.Context, reference *privatev1.StorageTierReference, source string,
) error {
	if reference.GetName() != "" || reference.GetId() == "" {
		return nil
	}
	tier, err := resolveResourceInScope(ctx, s.storageTiers, referenceScope{tenant: auth.SharedTenant},
		reference.GetId(), "", "storage tier", source, codes.NotFound)
	if err != nil {
		return err
	}
	reference.SetName(tier.GetMetadata().GetName())
	return nil
}

// clusterComponents yields a node-count line for each node set and, for bare-metal workers, a
// bare-metal instance-type line. Both lines carry the same match values. VM worker types are not
// a cluster meter.
func (s *PrivatePriceEstimatesServer) clusterComponents(ctx context.Context, tenantID, project string,
	selection *privatev1.ClusterPriceEstimate) ([]priceEstimateComponent, error) {
	if selection == nil {
		return nil, status.Error(codes.InvalidArgument, "cluster is required")
	}
	if err := s.ensureProjectVisible(ctx, tenantID, project); err != nil {
		return nil, err
	}
	item, err := s.clusterCatalogItem(ctx, tenantID, project, selection.GetCatalogItem())
	if err != nil {
		return nil, err
	}
	fields := item.GetFields()
	if fields != nil && fields.GetNodeSets() != nil && fields.GetNodeSets().HasEditable() && len(selection.GetNodeSets()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "cluster.node_sets must be explicit")
	}
	spec := &privatev1.ClusterSpec{}
	if len(selection.GetNodeSets()) > 0 {
		nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(selection.GetNodeSets()))
		for name, nodeSet := range selection.GetNodeSets() {
			if nodeSet == nil {
				return nil, status.Error(codes.InvalidArgument, "cluster node set is required")
			}
			nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
		}
		spec.SetNodeSets(nodeSets)
	}
	if err := applyClusterCatalogItemPolicies(spec, fields); err != nil {
		return nil, status.Error(codes.InvalidArgument, "billable values do not match the catalog item")
	}
	keys := slices.Sorted(maps.Keys(spec.GetNodeSets()))
	if len(keys) == 0 {
		return nil, status.Error(codes.InvalidArgument, "cluster.node_sets must be explicit")
	}
	owner := privatev1.Metadata_builder{Tenant: tenantID, Project: project}.Build()
	components := make([]priceEstimateComponent, 0, len(keys)*2)
	for _, name := range keys {
		nodeSet := spec.GetNodeSets()[name]
		if nodeSet == nil || !nodeSet.HasSize() || nodeSet.GetSize() <= 0 {
			return nil, status.Errorf(codes.InvalidArgument, "cluster.node_sets[%q].size is required", name)
		}
		count := strconv.Itoa(int(nodeSet.GetSize()))
		values := map[string]string{dimensionNodeCount: count}
		switch {
		case nodeSet.GetBareMetal() != nil:
			workerType := nodeSet.GetBareMetal().GetInstanceType()
			if workerType != nil {
				if err := resolvePricedReference(ctx, s.bareMetalInstanceTypes, owner, workerType,
					"bare metal instance type"); err != nil {
					return nil, err
				}
			}
			typeName := ""
			if workerType != nil {
				typeName = estimateMatchValue(workerType.GetName(), workerType.GetId())
			}
			if typeName == "" {
				return nil, status.Errorf(codes.InvalidArgument, "cluster.node_sets[%q] requires an explicit worker type", name)
			}
			values[dimensionBaremetalInstanceType] = typeName
			components = append(components,
				newEstimateComponent(serviceCluster, dimensionNodeCount,
					fmt.Sprintf("%s (%s nodes)", name, count), maps.Clone(values)),
				newEstimateComponent(serviceCluster, dimensionBaremetalInstanceType,
					fmt.Sprintf("%s (%s)", name, typeName), maps.Clone(values)),
			)
		case nodeSet.GetVirtualMachine() != nil:
			components = append(components, newEstimateComponent(serviceCluster, dimensionNodeCount,
				fmt.Sprintf("%s (%s nodes)", name, count), maps.Clone(values)))
		default:
			return nil, status.Errorf(codes.InvalidArgument, "cluster.node_sets[%q] requires an explicit worker type", name)
		}
	}
	return components, nil
}

// resolvePricedReference fills the canonical name of an ID-only reference. A name is already
// the billing identifier and is not looked up. An explicit tenant must still be the estimate
// tenant or the shared tenant, whether or not a name is set.
func resolvePricedReference[O referenceResource](
	ctx context.Context, resources *dao.GenericDAO[O], owner *privatev1.Metadata, reference resourceReference, kind string,
) error {
	if reference == nil {
		return nil
	}
	// An explicit tenant selects the lookup scope. Another tenant is not part of this quote,
	// even when the name is used as the pricing identifier and no lookup is performed.
	if full, ok := reference.(fullResourceReference); ok && full.GetTenant() != "" &&
		full.GetTenant() != owner.GetTenant() && full.GetTenant() != auth.SharedTenant {
		return status.Error(codes.InvalidArgument, "reference tenant must be the estimate tenant or the shared tenant")
	}
	if reference.GetName() != "" || reference.GetId() == "" {
		return nil
	}
	_, err := resolveAndCanonicalizeReference(ctx, resources, owner, reference, kind, codes.NotFound)
	return err
}

// estimateMatchValue is the billing identifier for a reference: its canonical name, or the ID
// when no name was stored.
func estimateMatchValue(name, id string) string {
	if name != "" {
		return name
	}
	return id
}

// newEstimateComponent builds the component for one dimension; values are the attributes its rate is matched on.
func newEstimateComponent(service, dimension, description string, values map[string]string) priceEstimateComponent {
	return priceEstimateComponent{
		request:     pricing.ComponentRequest{Service: service, Dimension: dimension, Values: values},
		description: description,
	}
}

// priceEstimateResolutionError maps a non-current result to FAILED_PRECONDITION: the first unavailable or ambiguous
// component keeps a currency or rate-shape reason (else coverage unavailable), and gaps alone give coverage gap.
func priceEstimateResolutionError(result pricing.Result) error {
	for _, component := range result.Components {
		if component.State != pricing.StateUnavailable && component.State != pricing.StateAmbiguous {
			continue
		}
		reason := pricing.ReasonCoverageUnavailable
		switch component.Reason {
		case pricing.ReasonCurrencyMismatch, pricing.ReasonCurrencyUnresolved, pricing.ReasonRateShapeUnsupported,
			pricing.ReasonRateAmbiguous:
			reason = component.Reason
		}
		return billingFailure(codes.FailedPrecondition, "one or more required rates are unavailable", reason)
	}
	return billingFailure(codes.FailedPrecondition, "one or more required rates are missing", pricing.ReasonCoverageGap)
}
