/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type catalogPricingComponent struct {
	id          string
	description string
	request     pricing.ComponentRequest
}

type catalogPricingInput struct {
	components   []catalogPricingComponent
	priceMayVary bool
}

type catalogPricingResolver interface {
	resolve(context.Context, catalogPricingInput) *publicv1.CatalogItemPricing
}

type tenantCatalogPricingResolver struct {
	logger            *slog.Logger
	provider          *billing.Provider
	tenantAssignments *dao.GenericDAO[*privatev1.TenantBillingAssignment]
	billingAccounts   *dao.GenericDAO[*privatev1.BillingAccount]
	now               func() time.Time
}

func newTenantCatalogPricingResolver(logger *slog.Logger, provider *billing.Provider) (*tenantCatalogPricingResolver, error) {
	tenantAssignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().
		SetLogger(logger).
		SetTableName("tenant_billing_assignments").
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).
		Build()
	if err != nil {
		return nil, err
	}
	billingAccounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().
		SetLogger(logger).
		SetTableName("billing_accounts").
		SetTenancyLogic(billingAccountsTenancy{}).
		Build()
	if err != nil {
		return nil, err
	}
	return &tenantCatalogPricingResolver{
		logger: logger, provider: provider, tenantAssignments: tenantAssignments, billingAccounts: billingAccounts,
		now: time.Now,
	}, nil
}

func (r *tenantCatalogPricingResolver) resolve(ctx context.Context, input catalogPricingInput) *publicv1.CatalogItemPricing {
	if len(input.components) == 0 || r.provider == nil || !r.provider.IsConfigured() {
		return nil
	}
	subject := auth.SubjectFromContext(ctx)
	if subject.Tenant == "" || !subject.Tenants.Contains(subject.Tenant) {
		return nil
	}
	_, account, err := connectedActiveAssignmentAccount(ctx, r.tenantAssignments, r.billingAccounts, subject.Tenant)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.ErrorContext(ctx, "Failed to resolve tenant billing account for catalog pricing", slog.Any("error", err))
		}
		return nil
	}
	if account == nil || assignmentAccountState(account) != billing.AccountActive {
		return nil
	}

	adapter, err := r.provider.Adapter()
	if err != nil || adapter == nil {
		return unavailableCatalogPricing(input, account.GetStatus().GetBaseCurrency())
	}
	components := make([]pricing.ComponentRequest, 0, len(input.components))
	for _, component := range input.components {
		components = append(components, component.request)
	}
	result, err := pricing.NewResolver(adapter).Resolve(ctx, pricing.Request{
		Account:  billing.NewAccountRef(account.GetStatus().GetProviderAccountReference()),
		Currency: account.GetStatus().GetBaseCurrency(), Components: components,
	})
	if err != nil {
		return unavailableCatalogPricing(input, account.GetStatus().GetBaseCurrency())
	}
	if result.Aggregate != pricing.AggregateCurrent || len(result.Components) != len(input.components) {
		currency := result.Currency
		if currency == "" {
			currency = account.GetStatus().GetBaseCurrency()
		}
		return unavailableCatalogPricing(input, currency)
	}

	pricedComponents := make([]*publicv1.CatalogPriceComponent, 0, len(input.components))
	for index, component := range input.components {
		resolved := result.Components[index]
		if resolved.State != pricing.StateCovered {
			return unavailableCatalogPricing(input, result.Currency)
		}
		pricedComponents = append(pricedComponents, publicv1.CatalogPriceComponent_builder{
			Id: component.id, Attribute: resolved.Dimension, Amount: resolved.PerSecond.String(),
			Unit: resolved.Unit, Description: component.description,
		}.Build())
	}
	priced := publicv1.CatalogItemPricing_builder{
		Status:     publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT,
		Components: pricedComponents, PriceMayVary: input.priceMayVary,
		AsOf: timestamppb.New(r.now().UTC()),
	}.Build()
	if result.Currency != "" {
		priced.SetCurrencyCode(result.Currency)
	}
	if result.EffectiveFrom != nil {
		priced.SetEffectiveFrom(timestamppb.New(*result.EffectiveFrom))
	}
	if result.EffectiveTo != nil {
		priced.SetEffectiveTo(timestamppb.New(*result.EffectiveTo))
	}
	return priced
}

func unavailableCatalogPricing(input catalogPricingInput, currency string) *publicv1.CatalogItemPricing {
	result := publicv1.CatalogItemPricing_builder{
		Status:       publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE,
		PriceMayVary: input.priceMayVary,
	}.Build()
	if currency != "" {
		result.SetCurrencyCode(strings.ToUpper(currency))
	}
	return result
}

func computeInstanceCatalogPricingInput(item *privatev1.ComputeInstanceCatalogItem) catalogPricingInput {
	if item == nil {
		return catalogPricingInput{}
	}
	inventory := aggregateCatalogPricingInventory([]*privatev1.ComputeInstanceCatalogItem{item}, nil)
	return catalogPricingInputFromInventory(inventory, serviceComputeInstance, item.GetId())
}

func clusterCatalogPricingInput(item *privatev1.ClusterCatalogItem) catalogPricingInput {
	if item == nil {
		return catalogPricingInput{}
	}
	inventory := aggregateCatalogPricingInventory(nil, []*privatev1.ClusterCatalogItem{item})
	return catalogPricingInputFromInventory(inventory, serviceCluster, item.GetId())
}

func catalogPricingInputFromInventory(inventory catalogPricingInventory, service, itemID string) catalogPricingInput {
	input := catalogPricingInput{}
	values := make(map[string]string)
	for _, row := range inventory.inputs {
		if row.GetService() != service || !catalogInputContainsItem(row, itemID) {
			continue
		}
		if isCatalogMeteredDimension(service, row.GetDimension()) && row.GetAcceptsAnyValue() {
			input.priceMayVary = true
		}
		if row.GetValue() != "" && !isRepeatedCatalogDimension(service, row.GetDimension()) {
			values[row.GetDimension()] = row.GetValue()
		}
	}

	for _, row := range inventory.inputs {
		if row.GetService() != service || !catalogInputContainsItem(row, itemID) ||
			!isCatalogMeteredDimension(service, row.GetDimension()) || isRepeatedCatalogDimension(service, row.GetDimension()) ||
			row.GetValue() == "" {
			continue
		}
		appendCatalogPricingComponent(&input, service, row.GetDimension(), row.GetValue(), values)
	}

	componentKinds := []catalogComponentKind{}
	switch service {
	case serviceComputeInstance:
		componentKinds = append(componentKinds, catalogComponentAdditionalDisk)
	case serviceCluster:
		componentKinds = append(componentKinds, catalogComponentNodeSet)
	}
	for _, kind := range componentKinds {
		group := inventory.componentsByItem[[2]string{service, itemID}][kind]
		if group.editable {
			input.priceMayVary = true
		}
		for _, componentValues := range group.values {
			allValues := maps.Clone(values)
			if allValues == nil {
				allValues = make(map[string]string)
			}
			maps.Copy(allValues, componentValues)
			for _, dimension := range slices.Sorted(maps.Keys(componentValues)) {
				value := componentValues[dimension]
				if isCatalogMeteredDimension(service, dimension) && value != "" {
					appendCatalogPricingComponent(&input, service, dimension, value, allValues)
				}
			}
		}
	}
	assignCatalogPricingComponentIDs(input.components)
	return input
}

func catalogInputContainsItem(row *privatev1.CatalogPricingInput, itemID string) bool {
	for _, item := range row.GetCatalogItems() {
		if item.GetId() == itemID {
			return true
		}
	}
	return false
}

func isCatalogMeteredDimension(service, dimension string) bool {
	switch service {
	case serviceComputeInstance:
		return dimension == dimensionInstanceType || dimension == dimensionBootDiskSize ||
			dimension == dimensionAdditionalDiskSize
	case serviceCluster:
		return dimension == dimensionNodeCount || dimension == dimensionBaremetalInstanceType
	default:
		return false
	}
}

func isRepeatedCatalogDimension(service, dimension string) bool {
	return (service == serviceComputeInstance &&
		(dimension == dimensionAdditionalDiskSize || dimension == dimensionAdditionalStorageTier)) ||
		(service == serviceCluster && (dimension == dimensionNodeCount || dimension == dimensionBaremetalInstanceType))
}

func appendCatalogPricingComponent(input *catalogPricingInput, service, dimension, value string, values map[string]string) {
	requestValues := maps.Clone(values)
	if requestValues == nil {
		requestValues = make(map[string]string)
	}
	requestValues[dimension] = value
	request := pricing.ComponentRequest{Service: service, Dimension: dimension, Values: requestValues}
	key := catalogPricingRequestKey(request)
	for _, component := range input.components {
		if catalogPricingRequestKey(component.request) == key {
			return
		}
	}
	input.components = append(input.components, catalogPricingComponent{
		id: service + "." + dimension + "." + value, description: value, request: request,
	})
}

func catalogPricingRequestKey(request pricing.ComponentRequest) string {
	parts := []string{request.Service, request.Dimension}
	for _, dimension := range slices.Sorted(maps.Keys(request.Values)) {
		parts = append(parts, dimension, request.Values[dimension])
	}
	return strings.Join(parts, "\x00")
}

func assignCatalogPricingComponentIDs(components []catalogPricingComponent) {
	counts := make(map[string]int, len(components))
	for _, component := range components {
		counts[component.id]++
	}
	for index := range components {
		if counts[components[index].id] < 2 {
			continue
		}
		request := components[index].request
		qualifiers := make([]string, 0, len(request.Values)*2)
		for _, dimension := range slices.Sorted(maps.Keys(request.Values)) {
			if dimension == request.Dimension {
				continue
			}
			qualifiers = append(qualifiers, dimension, request.Values[dimension])
		}
		components[index].id += "." + strings.Join(qualifiers, ".")
	}
}
