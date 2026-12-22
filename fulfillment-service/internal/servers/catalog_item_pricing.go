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
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// pricedComponent is one priced part of a catalog item: the id and description the caller sees and the request that
// prices it.
type pricedComponent struct {
	id                 string
	description        string
	request            pricing.ComponentRequest
	collisionQualifier string
}

// catalogPricingInput is the set of priced parts of one catalog item, ready for resolve.
type catalogPricingInput struct {
	itemID     string
	components []pricedComponent
	// priceMayVary is set when the price depends on a value the caller picks, so the amounts shown are indicative.
	priceMayVary bool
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

// TenantCatalogPricingResolverBuilder collects the dependencies of the tenant catalog pricing resolver. Build checks
// that each one is set.
type TenantCatalogPricingResolverBuilder struct {
	logger   *slog.Logger
	provider *billing.Provider
	pricer   *pricing.CatalogPricer
	bindings *dao.GenericDAO[*privatev1.TenantBillingAssignment]
	accounts *dao.GenericDAO[*privatev1.BillingAccount]
	tenants  *dao.GenericDAO[*privatev1.Tenant]
}

// NewTenantCatalogPricingResolver returns a builder for the resolver that prices catalog items for the caller's tenant.
func NewTenantCatalogPricingResolver() *TenantCatalogPricingResolverBuilder {
	return &TenantCatalogPricingResolverBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetLogger(value *slog.Logger) *TenantCatalogPricingResolverBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider whose adapter prices the items. This is mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetProvider(
	value *billing.Provider) *TenantCatalogPricingResolverBuilder {
	b.provider = value
	return b
}

// SetPricer sets the pricer that owns the pricing cache and the budgets. This is mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetPricer(
	value *pricing.CatalogPricer) *TenantCatalogPricingResolverBuilder {
	b.pricer = value
	return b
}

// SetBindings sets the inventory-visibility assignment DAO, so a foreign current assignment is still detected. This is
// mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetBindings(
	value *dao.GenericDAO[*privatev1.TenantBillingAssignment]) *TenantCatalogPricingResolverBuilder {
	b.bindings = value
	return b
}

// SetAccounts sets the billing account DAO. This is mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetAccounts(
	value *dao.GenericDAO[*privatev1.BillingAccount]) *TenantCatalogPricingResolverBuilder {
	b.accounts = value
	return b
}

// SetTenants sets the tenant DAO. This is mandatory.
func (b *TenantCatalogPricingResolverBuilder) SetTenants(
	value *dao.GenericDAO[*privatev1.Tenant]) *TenantCatalogPricingResolverBuilder {
	b.tenants = value
	return b
}

// Build validates the mandatory dependencies and returns the configured resolver.
func (b *TenantCatalogPricingResolverBuilder) Build() (result *tenantCatalogPricingResolver, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.provider == nil {
		err = errors.New("provider is mandatory")
		return
	}
	if b.pricer == nil {
		err = errors.New("pricer is mandatory")
		return
	}
	if b.bindings == nil {
		err = errors.New("bindings is mandatory")
		return
	}
	if b.accounts == nil {
		err = errors.New("accounts is mandatory")
		return
	}
	if b.tenants == nil {
		err = errors.New("tenants is mandatory")
		return
	}
	attribution, err := NewTenantBillingAttribution().
		SetBindings(b.bindings).
		SetAccounts(b.accounts).
		SetTenants(b.tenants).
		Build()
	if err != nil {
		return
	}
	result = &tenantCatalogPricingResolver{
		logger: b.logger, provider: b.provider, attribution: attribution,
		pricer: b.pricer,
	}
	return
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

// resolve prices one catalog item through the pricer's cache, asking the provider on a miss. Without a provider
// adapter the item is UNAVAILABLE.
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
	return priced
}

// unavailableCatalogPricing returns an UNAVAILABLE price carrying the priceMayVary flag and, when known, the
// upper-cased currency. It omits the components and the as-of time.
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

// computeInstanceCatalogPricingInput converts a compute instance catalog item into the input that prices it.
func (s *ComputeInstanceCatalogItemsServer) computeInstanceCatalogPricingInput(
	item *privatev1.ComputeInstanceCatalogItem) catalogPricingInput {
	if item == nil {
		return catalogPricingInput{}
	}
	inventory := aggregateCatalogPricingInventory([]*privatev1.ComputeInstanceCatalogItem{item}, nil)
	return catalogPricingInputFromInventory(inventory, serviceComputeInstance, item.GetId())
}

// clusterCatalogPricingInput converts a cluster catalog item into the input that prices it.
func (s *ClusterCatalogItemsServer) clusterCatalogPricingInput(item *privatev1.ClusterCatalogItem) catalogPricingInput {
	if item == nil {
		return catalogPricingInput{}
	}
	inventory := aggregateCatalogPricingInventory(nil, []*privatev1.ClusterCatalogItem{item})
	return catalogPricingInputFromInventory(inventory, serviceCluster, item.GetId())
}

// catalogPricingInputFromInventory turns the aggregated inventory rows of one item into its priced parts. It sets
// priceMayVary when a metered dimension accepts any value or a disk or node-set group is editable, since the price
// then depends on what the caller picks.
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
		appendCatalogPricingComponent(&input, service, row.GetDimension(), row.GetValue(), values, "")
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
		for componentIndex, componentValues := range group.values {
			allValues := maps.Clone(values)
			if allValues == nil {
				allValues = make(map[string]string)
			}
			maps.Copy(allValues, componentValues)
			collisionQualifier := ""
			if componentIndex < len(group.qualifiers) {
				collisionQualifier = group.qualifiers[componentIndex]
			}
			for _, dimension := range slices.Sorted(maps.Keys(componentValues)) {
				value := componentValues[dimension]
				if isCatalogMeteredDimension(service, dimension) && value != "" {
					appendCatalogPricingComponent(&input, service, dimension, value, allValues, collisionQualifier)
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

// appendCatalogPricingComponent adds one priced part, deduplicating base dimensions but preserving repeated parts.
func appendCatalogPricingComponent(input *catalogPricingInput, service, dimension, value string, values map[string]string,
	collisionQualifier string) {
	requestValues := maps.Clone(values)
	if requestValues == nil {
		requestValues = make(map[string]string)
	}
	requestValues[dimension] = value
	request := pricing.ComponentRequest{Service: service, Dimension: dimension, Values: requestValues}
	key := catalogPricingRequestKey(request)
	if !isRepeatedCatalogDimension(service, dimension) {
		for _, component := range input.components {
			if catalogPricingRequestKey(component.request) == key {
				return
			}
		}
	}
	input.components = append(input.components, pricedComponent{
		id: service + "." + dimension + "." + value, description: value, request: request,
		collisionQualifier: collisionQualifier,
	})
}

// catalogPricingRequestKey identifies a request by its service, dimension and values in dimension order. The fields
// are joined with a NUL byte so that different splits of the same text cannot produce the same key.
func catalogPricingRequestKey(request pricing.ComponentRequest) string {
	parts := []string{request.Service, request.Dimension}
	for _, dimension := range slices.Sorted(maps.Keys(request.Values)) {
		parts = append(parts, dimension, request.Values[dimension])
	}
	return strings.Join(parts, "\x00")
}

// assignCatalogPricingComponentIDs qualifies each id that occurs more than once with the request's other values, so
// every priced part has a unique id.
func assignCatalogPricingComponentIDs(components []pricedComponent) {
	counts := make(map[string]int, len(components))
	for _, component := range components {
		counts[component.id]++
	}
	for index := range components {
		if counts[components[index].id] < 2 {
			continue
		}
		request := components[index].request
		qualifiers := make([]string, 0, len(request.Values)*2+1)
		for _, dimension := range slices.Sorted(maps.Keys(request.Values)) {
			if dimension == request.Dimension {
				continue
			}
			qualifiers = append(qualifiers, dimension, request.Values[dimension])
		}
		if components[index].collisionQualifier != "" {
			qualifiers = append(qualifiers, components[index].collisionQualifier)
		}
		components[index].id += "." + strings.Join(qualifiers, ".")
	}
}
