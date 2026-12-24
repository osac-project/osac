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
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// CatalogPricing prices the catalog reads of the public catalog servers, sharing one pricer, resolver and metrics.
type CatalogPricing struct {
	logger   *slog.Logger
	provider *billing.Provider
	pricer   *pricing.CatalogPricer
	resolver catalogPricingResolver
	metrics  *catalogPricingMetrics
}

type CatalogPricingBuilder struct {
	logger            *slog.Logger
	provider          *billing.Provider
	pricer            *pricing.CatalogPricer
	options           pricing.CatalogOptions
	resolver          catalogPricingResolver
	metricsRegisterer prometheus.Registerer
}

// NewCatalogPricing returns a builder for the catalog pricing component.
func NewCatalogPricing() *CatalogPricingBuilder {
	return &CatalogPricingBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *CatalogPricingBuilder) SetLogger(value *slog.Logger) *CatalogPricingBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider. When it is configured, catalog items are priced for the caller's tenant.
func (b *CatalogPricingBuilder) SetProvider(value *billing.Provider) *CatalogPricingBuilder {
	b.provider = value
	return b
}

// SetCatalogPricer sets the pricer that owns the pricing cache and the budgets of catalog reads. Nil keeps the default.
func (b *CatalogPricingBuilder) SetCatalogPricer(value *pricing.CatalogPricer) *CatalogPricingBuilder {
	b.pricer = value
	return b
}

// SetCatalogOptions sets the options of the default pricer, which Build uses when no pricer is set. A zero field
// takes its default.
func (b *CatalogPricingBuilder) SetCatalogOptions(value pricing.CatalogOptions) *CatalogPricingBuilder {
	b.options = value
	return b
}

// SetResolver replaces the resolver that prices catalog items. Nil keeps the tenant resolver when billing is on.
func (b *CatalogPricingBuilder) SetResolver(value catalogPricingResolver) *CatalogPricingBuilder {
	b.resolver = value
	return b
}

// SetMetricsRegisterer sets the registerer of the catalog pricing metrics.
func (b *CatalogPricingBuilder) SetMetricsRegisterer(value prometheus.Registerer) *CatalogPricingBuilder {
	b.metricsRegisterer = value
	return b
}

// Build validates the logger and returns the configured component. A nil pricer is built by default, and the tenant
// resolver is only built when billing is configured.
func (b *CatalogPricingBuilder) Build() (result *CatalogPricing, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	pricer := b.pricer
	if pricer == nil {
		pricer, err = pricing.NewCatalogPricer(b.options)
		if err != nil {
			return
		}
	}
	resolver := b.resolver
	if resolver == nil && b.provider != nil && b.provider.IsConfigured() {
		var tenantResolver *tenantCatalogPricingResolver
		tenantResolver, err = b.newTenantResolver(pricer)
		if err != nil {
			return
		}
		resolver = tenantResolver
	}
	providerKey := ""
	if b.provider != nil {
		providerKey = b.provider.Key()
	}
	metrics, err := newCatalogPricingMetrics(b.metricsRegisterer, providerKey)
	if err != nil {
		return
	}
	result = &CatalogPricing{
		logger: b.logger, provider: b.provider, pricer: pricer, resolver: resolver, metrics: metrics,
	}
	return
}

// newTenantResolver builds the DAOs that read tenant billing and the tenant resolver that uses them.
func (b *CatalogPricingBuilder) newTenantResolver(
	pricer *pricing.CatalogPricer) (*tenantCatalogPricingResolver, error) {
	tenantAssignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().
		SetLogger(b.logger).
		SetTableName("tenant_billing_assignments").
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).
		Build()
	if err != nil {
		return nil, err
	}
	billingAccounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().
		SetLogger(b.logger).
		SetTableName("billing_accounts").
		SetTenancyLogic(billingAccountsTenancy{}).
		Build()
	if err != nil {
		return nil, err
	}
	tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().
		SetLogger(b.logger).
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).
		Build()
	if err != nil {
		return nil, err
	}
	return NewTenantCatalogPricingResolver().
		SetLogger(b.logger).
		SetProvider(b.provider).
		SetPricer(pricer).
		SetBindings(tenantAssignments).
		SetAccounts(billingAccounts).
		SetTenants(tenants).
		Build()
}

// PriceAfterCommit prices after the request transaction commits but before the response is returned,
// so the response still includes prices without holding the transaction's connection during provider calls.
func (p *CatalogPricing) PriceAfterCommit(ctx context.Context, inputs []catalogPricingInput,
	apply func([]*publicv1.CatalogItemPricing)) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return fmt.Errorf("get transaction for catalog pricing: %w", err)
	}
	target := p.prepare(ctx, inputs)
	tx.OnCommit(func() {
		apply(p.price(ctx, inputs, target))
	})
	return nil
}

func (p *CatalogPricing) prepare(ctx context.Context, inputs []catalogPricingInput) *catalogPricingTarget {
	if p.resolver == nil {
		return nil
	}
	for _, input := range inputs {
		if len(input.components) > 0 {
			return p.resolver.prepare(ctx)
		}
	}
	return nil
}

// price prices the inputs that carry metered components within the pricer's budgets, and records the state and
// latency of each pricing it returns. An item that does not finish within its budget is UNAVAILABLE, so one slow item
// never fails the page. The result is aligned with inputs; nil means no pricing is shown for that item.
func (p *CatalogPricing) price(ctx context.Context, inputs []catalogPricingInput,
	target *catalogPricingTarget) []*publicv1.CatalogItemPricing {
	pricings := make([]*publicv1.CatalogItemPricing, len(inputs))
	if p.resolver == nil || target == nil {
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
	start := time.Now()
	results, done := pricing.ForEach(ctx, p.pricer, len(priced),
		func(itemCtx context.Context, position int) pricedCatalogItem {
			itemStart := time.Now()
			item := p.resolver.resolve(itemCtx, target, inputs[priced[position]])
			return pricedCatalogItem{pricing: item, elapsed: time.Since(itemStart)}
		})
	for position, index := range priced {
		if !done[position] {
			pricings[index] = unavailableCatalogPricing(inputs[index], "")
			p.metrics.record(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE, time.Since(start))
			continue
		}
		pricings[index] = results[position].pricing
		if results[position].pricing != nil {
			p.metrics.record(results[position].pricing.GetStatus(), results[position].elapsed)
		}
	}
	return pricings
}

// pricedCatalogItem is one item's pricing with the time its resolution took.
type pricedCatalogItem struct {
	pricing *publicv1.CatalogItemPricing
	elapsed time.Duration
}
