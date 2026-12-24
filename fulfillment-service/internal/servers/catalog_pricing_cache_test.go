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
	"sync"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	osactesting "github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type cacheTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newCacheTestClock() *cacheTestClock {
	return &cacheTestClock{now: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *cacheTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *cacheTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func cacheTestPricer(clock *cacheTestClock, options pricing.CatalogOptions) *pricing.CatalogPricer {
	if options.FreshTTL == 0 {
		options.FreshTTL = time.Minute
	}
	if options.StaleTTL == 0 {
		options.StaleTTL = time.Hour
	}
	options.Now = clock.Now
	pricer, err := pricing.NewCatalogPricer(options)
	Expect(err).ToNot(HaveOccurred())
	return pricer
}

// cacheTestScenario prices the seeded catalog item's instance_type "small" at amount in USD.
func cacheTestScenario(amount string) billingfake.Scenario {
	return billingfake.Scenario{Services: []billingfake.ServiceSpec{{
		ID: "provider-service-id", Name: "compute_instance",
		Attributes: []billing.PriceableAttribute{{ID: "provider-dimension-id", Name: "instance_type"}},
		Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{{
			DimensionID: "provider-dimension-id", PriceMethod: "QUANTITY", UnitRate: amount,
			AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}},
		}}}},
	}}}
}

func cacheTestServer(provider *billing.Provider, pricer *pricing.CatalogPricer,
	registerer prometheus.Registerer) *ComputeInstanceCatalogItemsServer {
	catalogPricing, err := NewCatalogPricing().SetLogger(logger).SetProvider(provider).SetCatalogPricer(pricer).
		SetMetricsRegisterer(registerer).Build()
	Expect(err).ToNot(HaveOccurred())
	server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
		SetTenancyLogic(tenancy).SetCatalogPricing(catalogPricing).Build()
	Expect(err).ToNot(HaveOccurred())
	return server
}

func cacheTestTenant() string {
	tenantID := uuid.NewString()
	accountID := seedCatalogPricingAccount(ctx, "provider-acct-"+uuid.NewString(), "USD",
		privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
	seedCatalogPricingAssignment(ctx, tenantID, accountID)
	return tenantID
}

func cachePriceOf(server *ComputeInstanceCatalogItemsServer, tenantID, itemID string) *publicv1.CatalogItemPricing {
	got, err := withCatalogPricingRequest(tenantID, func(requestCtx context.Context) (
		*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
		return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: itemID}.Build())
	})
	Expect(err).ToNot(HaveOccurred())
	return got.GetObject().GetPricing()
}

var _ = Describe("Catalog pricing cache and freshness", func() {
	var clock *cacheTestClock

	BeforeEach(func() {
		clock = newCacheTestClock()
	})

	It("serves a retained price within the fresh window without asking the provider again", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)

		first := cachePriceOf(server, tenantID, itemID)
		clock.Advance(30 * time.Second)
		second := cachePriceOf(server, tenantID, itemID)

		Expect(fake.Count("GetServiceRateCard")).To(Equal(1))
		Expect(second.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(second.GetComponents()[0].GetAmount()).To(Equal("0.25"))
		Expect(second.GetAsOf().AsTime()).To(Equal(first.GetAsOf().AsTime()))
	})

	It("asks the provider again after the fresh window and reports the new read time", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)

		first := cachePriceOf(server, tenantID, itemID)
		clock.Advance(2 * time.Minute)
		second := cachePriceOf(server, tenantID, itemID)

		Expect(fake.Count("GetServiceRateCard")).To(Equal(2))
		Expect(second.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(second.GetAsOf().AsTime()).To(Equal(first.GetAsOf().AsTime().Add(2 * time.Minute)))
	})

	It("serves a retained price as STALE without an as-of time during an outage, then UNAVAILABLE beyond the stale window", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)
		Expect(cachePriceOf(server, tenantID, itemID).GetStatus()).To(
			Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))

		clock.Advance(2 * time.Minute)
		fake.SetFailure("GetServiceRateCard", billingfake.Failure{Reason: billing.ReasonUnavailable})
		stale := cachePriceOf(server, tenantID, itemID)
		Expect(stale.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_STALE))
		Expect(stale.GetComponents()[0].GetAmount()).To(Equal("0.25"))
		Expect(stale.GetCurrencyCode()).To(Equal("USD"))
		Expect(stale.GetAsOf()).To(BeNil())

		clock.Advance(time.Hour)
		expired := cachePriceOf(server, tenantID, itemID)
		Expect(expired.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(expired.GetComponents()).To(BeEmpty())
		Expect(expired.GetAsOf()).To(BeNil())
	})

	It("reports UNAVAILABLE without an amount when the provider is down and nothing is retained", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		fake.SetFailure("GetServiceRateCard", billingfake.Failure{Reason: billing.ReasonTimeout})
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)

		got := cachePriceOf(server, tenantID, itemID)
		Expect(got.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(got.GetComponents()).To(BeEmpty())
		Expect(got.GetAsOf()).To(BeNil())
	})

	It("never serves one tenant's retained price to another, even as STALE during an outage", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		primed, other, itemID := cacheTestTenant(), cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)
		cachePriceOf(server, primed, itemID)

		clock.Advance(2 * time.Minute)
		fake.SetFailure("GetServiceRateCard", billingfake.Failure{Reason: billing.ReasonUnavailable})
		otherPricing := cachePriceOf(server, other, itemID)
		primedPricing := cachePriceOf(server, primed, itemID)

		Expect(otherPricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(otherPricing.GetComponents()).To(BeEmpty())
		Expect(primedPricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_STALE))
	})

	It("never serves a retained price as STALE when the provider reports a coverage gap", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		pricer := cacheTestPricer(clock, pricing.CatalogOptions{})
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)
		cachePriceOf(cacheTestServer(fake.Provider(), pricer, nil), tenantID, itemID)
		clock.Advance(2 * time.Minute)

		withoutRows := billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "provider-service-id", Name: "compute_instance",
			Attributes: []billing.PriceableAttribute{{ID: "provider-dimension-id", Name: "instance_type"}},
			Rates:      map[string]billingfake.RateCardSpec{"USD": {}},
		}}})
		got := cachePriceOf(cacheTestServer(withoutRows.Provider(), pricer, nil), tenantID, itemID)

		Expect(withoutRows.Count("GetServiceRateCard")).To(Equal(1))
		Expect(got.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(got.GetComponents()).To(BeEmpty())
		Expect(got.GetAsOf()).To(BeNil())
	})

	It("starts empty after a restart, so a new pricer reads the provider again", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		tenantID, itemID := cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)
		cachePriceOf(cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil),
			tenantID, itemID)

		restarted := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}), nil)
		cachePriceOf(restarted, tenantID, itemID)

		Expect(fake.Count("GetServiceRateCard")).To(Equal(2))
	})

	It("prices a catalog list within the list deadline and marks items that run past it UNAVAILABLE", func() {
		fake := billingfake.New(cacheTestScenario("0.25"))
		fake.SetDelay("GetServiceRateCard", 2*time.Second)
		pricer := cacheTestPricer(clock, pricing.CatalogOptions{
			ItemTimeout: 150 * time.Millisecond, ListTimeout: 400 * time.Millisecond, Parallelism: 2,
		})
		server := cacheTestServer(fake.Provider(), pricer, nil)
		tenantID := cacheTestTenant()
		itemIDs := []string{
			seedSharedComputeCatalogPricingItem(ctx), seedSharedComputeCatalogPricingItem(ctx),
			seedSharedComputeCatalogPricingItem(ctx),
		}

		started := time.Now()
		listed, err := withCatalogPricingRequest(tenantID, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsListResponse, error) {
			return server.List(requestCtx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(time.Since(started)).To(BeNumerically("<", 1500*time.Millisecond))

		priced := make(map[string]*publicv1.CatalogItemPricing, len(listed.GetItems()))
		for _, item := range listed.GetItems() {
			priced[item.GetId()] = item.GetPricing()
		}
		for _, itemID := range itemIDs {
			Expect(priced).To(HaveKey(itemID))
			Expect(priced[itemID].GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
			Expect(priced[itemID].GetComponents()).To(BeEmpty())
			Expect(priced[itemID].GetAsOf()).To(BeNil())
		}
	})

	It("counts current, stale and unavailable prices separately, labelled by provider and state only", func() {
		metricsServer := osactesting.NewMetricsServer()
		DeferCleanup(metricsServer.Close)
		fake := billingfake.New(cacheTestScenario("0.25"))
		server := cacheTestServer(fake.Provider(), cacheTestPricer(clock, pricing.CatalogOptions{}),
			metricsServer.Registry())
		primed, other, itemID := cacheTestTenant(), cacheTestTenant(), seedSharedComputeCatalogPricingItem(ctx)

		cachePriceOf(server, primed, itemID)
		cachePriceOf(server, primed, itemID)
		clock.Advance(2 * time.Minute)
		fake.SetFailure("GetServiceRateCard", billingfake.Failure{Reason: billing.ReasonUnavailable})
		cachePriceOf(server, primed, itemID)
		cachePriceOf(server, other, itemID)

		metrics := metricsServer.Metrics()
		Expect(metrics).To(osactesting.MatchLine(
			`osac_fulfillment_billing_catalog_pricing_total\{provider="fake",state="current"\} 2`))
		Expect(metrics).To(osactesting.MatchLine(
			`osac_fulfillment_billing_catalog_pricing_total\{provider="fake",state="stale"\} 1`))
		Expect(metrics).To(osactesting.MatchLine(
			`osac_fulfillment_billing_catalog_pricing_total\{provider="fake",state="unavailable"\} 1`))
		Expect(metrics).To(osactesting.MatchLine(
			`osac_fulfillment_billing_catalog_pricing_duration_seconds_count\{provider="fake",state="stale"\} 1`))
		Expect(metrics).NotTo(osactesting.MatchLine(
			`osac_fulfillment_billing_catalog_pricing_[a-z_]*\{[^}]*(tenant|account|item)=`))
	})
})
