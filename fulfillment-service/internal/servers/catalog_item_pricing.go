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

	"github.com/prometheus/client_golang/prometheus"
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
	itemID       string
	components   []catalogPricingComponent
	priceMayVary bool
}

// newCatalogPricingSupport builds what a catalog server needs to price its reads: the pricer, the resolver and the
// metrics. A nil pricer or resolver is built by default, and the resolver is only built when billing is configured.
func newCatalogPricingSupport(logger *slog.Logger, provider *billing.Provider, pricer *pricing.CatalogPricer,
	resolver catalogPricingResolver, registerer prometheus.Registerer,
) (*pricing.CatalogPricer, catalogPricingResolver, *catalogPricingMetrics, error) {
	var err error
	if pricer == nil {
		pricer, err = pricing.NewCatalogPricer(pricing.CatalogOptions{})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if resolver == nil && provider != nil && provider.IsConfigured() {
		tenantResolver, err := newTenantCatalogPricingResolver(logger, provider, pricer)
		if err != nil {
			return nil, nil, nil, err
		}
		resolver = tenantResolver
	}
	providerKey := ""
	if provider != nil {
		providerKey = provider.Key()
	}
	metrics, err := newCatalogPricingMetrics(registerer, providerKey)
	if err != nil {
		return nil, nil, nil, err
	}
	return pricer, resolver, metrics, nil
}

// catalogPricingTarget is the caller's priced billing account. It is read once per catalog read, before any item is
// priced, so the database is never touched concurrently while items are priced in parallel.
type catalogPricingTarget struct {
	tenant  string
	account *privatev1.BillingAccount
	// adapter is nil when the provider adapter could not be built, so every priced item is UNAVAILABLE.
	adapter billing.Adapter
}

type catalogPricingResolver interface {
	prepare(context.Context) *catalogPricingTarget
	resolve(context.Context, *catalogPricingTarget, catalogPricingInput) *publicv1.CatalogItemPricing
}

type tenantCatalogPricingResolver struct {
	logger      *slog.Logger
	provider    *billing.Provider
	attribution *TenantBillingAttribution
	pricer      *pricing.CatalogPricer
}

func newTenantCatalogPricingResolver(logger *slog.Logger, provider *billing.Provider,
	pricer *pricing.CatalogPricer) (*tenantCatalogPricingResolver, error) {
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
	tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().
		SetLogger(logger).
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).
		Build()
	if err != nil {
		return nil, err
	}
	attribution, err := NewTenantBillingAttribution().
		SetBindings(tenantAssignments).
		SetAccounts(billingAccounts).
		SetTenants(tenants).
		Build()
	if err != nil {
		return nil, err
	}
	return &tenantCatalogPricingResolver{
		logger: logger, provider: provider, attribution: attribution,
		pricer: pricer,
	}, nil
}

// prepare reads the caller's billing account. It returns nil, with no pricing shown, when billing is off, the caller has
// no tenant, or the tenant has no connected active account; a storage failure is logged and also yields nil.
func (r *tenantCatalogPricingResolver) prepare(ctx context.Context) *catalogPricingTarget {
	if r.provider == nil || !r.provider.IsConfigured() {
		return nil
	}
	subject := auth.SubjectFromContext(ctx)
	if subject.Tenant == "" || !subject.Tenants.Contains(subject.Tenant) {
		return nil
	}
	_, account, err := r.attribution.ConnectedActiveAccount(ctx, subject.Tenant)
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
	if err != nil {
		return &catalogPricingTarget{tenant: subject.Tenant, account: account}
	}
	return &catalogPricingTarget{tenant: subject.Tenant, account: account, adapter: adapter}
}

func (r *tenantCatalogPricingResolver) resolve(ctx context.Context, target *catalogPricingTarget,
	input catalogPricingInput) *publicv1.CatalogItemPricing {
	baseCurrency := target.account.GetStatus().GetBaseCurrency()
	if target.adapter == nil {
		return unavailableCatalogPricing(input, baseCurrency)
	}
	components := make([]pricing.ComponentRequest, 0, len(input.components))
	for _, component := range input.components {
		components = append(components, component.request)
	}
	key := pricing.CatalogKey{
		Provider: r.provider.Key(), Tenant: target.tenant, Account: target.account.GetId(), Item: input.itemID,
		Fingerprint: pricing.Fingerprint(components), Currency: baseCurrency,
	}
	quote := r.pricer.Price(ctx, key, func(ctx context.Context) (pricing.Result, error) {
		return pricing.NewResolver(target.adapter).Resolve(ctx, pricing.Request{
			Account:  billing.NewAccountRef(target.account.GetStatus().GetProviderAccountReference()),
			Currency: baseCurrency, Components: components,
		})
	})
	return catalogPricingFromQuote(input, quote, baseCurrency)
}

// catalogPricingFromQuote renders a quote as public pricing. Only a CURRENT quote carries an as-of time: a STALE one
// is shown without it, and an UNAVAILABLE one carries no amount.
func catalogPricingFromQuote(input catalogPricingInput, quote pricing.CatalogQuote,
	fallbackCurrency string) *publicv1.CatalogItemPricing {
	currency := quote.Currency
	if currency == "" {
		currency = fallbackCurrency
	}
	var status publicv1.CatalogPricingStatus
	switch quote.Status {
	case pricing.CatalogCurrent:
		status = publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT
	case pricing.CatalogStale:
		status = publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_STALE
	default:
		return unavailableCatalogPricing(input, currency)
	}
	if len(quote.Result.Components) != len(input.components) {
		return unavailableCatalogPricing(input, currency)
	}

	pricedComponents := make([]*publicv1.CatalogPriceComponent, 0, len(input.components))
	for index, component := range input.components {
		resolved := quote.Result.Components[index]
		if resolved.State != pricing.StateCovered {
			return unavailableCatalogPricing(input, currency)
		}
		pricedComponents = append(pricedComponents, publicv1.CatalogPriceComponent_builder{
			Id: component.id, Attribute: resolved.Dimension, Amount: resolved.PerSecond.String(),
			Unit: resolved.Unit, Description: component.description,
		}.Build())
	}
	priced := publicv1.CatalogItemPricing_builder{
		Status:     status,
		Components: pricedComponents, PriceMayVary: input.priceMayVary,
	}.Build()
	if status == publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT {
		priced.SetAsOf(timestamppb.New(quote.AsOf.UTC()))
	}
	if currency != "" {
		priced.SetCurrencyCode(currency)
	}
	if quote.Result.EffectiveFrom != nil {
		priced.SetEffectiveFrom(timestamppb.New(*quote.Result.EffectiveFrom))
	}
	if quote.Result.EffectiveTo != nil {
		priced.SetEffectiveTo(timestamppb.New(*quote.Result.EffectiveTo))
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

// pricedCatalogItem is one item's pricing with the time its resolution took.
type pricedCatalogItem struct {
	pricing *publicv1.CatalogItemPricing
	elapsed time.Duration
}

// priceCatalogItems prices the inputs that carry metered components within the pricer's budgets, and records the
// state and latency of each pricing it returns. An item that does not finish within its budget is UNAVAILABLE, so one
// slow item never fails the page. The result is aligned with inputs; nil means no pricing is shown for that item.
func priceCatalogItems(ctx context.Context, resolver catalogPricingResolver, pricer *pricing.CatalogPricer,
	metrics *catalogPricingMetrics, inputs []catalogPricingInput) []*publicv1.CatalogItemPricing {
	pricings := make([]*publicv1.CatalogItemPricing, len(inputs))
	if resolver == nil {
		return pricings
	}
	priced := make([]int, 0, len(inputs))
	for index, input := range inputs {
		if len(input.components) > 0 {
			priced = append(priced, index)
		}
	}
	if len(priced) == 0 {
		return pricings
	}
	target := resolver.prepare(ctx)
	if target == nil {
		return pricings
	}
	start := time.Now()
	results, done := pricing.ForEach(ctx, pricer, len(priced), func(itemCtx context.Context, position int) pricedCatalogItem {
		itemStart := time.Now()
		item := resolver.resolve(itemCtx, target, inputs[priced[position]])
		return pricedCatalogItem{pricing: item, elapsed: time.Since(itemStart)}
	})
	for position, index := range priced {
		if !done[position] {
			pricings[index] = unavailableCatalogPricing(inputs[index], "")
			metrics.record(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE, time.Since(start))
			continue
		}
		pricings[index] = results[position].pricing
		if results[position].pricing != nil {
			metrics.record(results[position].pricing.GetStatus(), results[position].elapsed)
		}
	}
	return pricings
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
	input := catalogPricingInput{itemID: itemID}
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
