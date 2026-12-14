/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package pricing_test

import (
	"context"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/shopspring/decimal"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
)

// baseScenario scripts one service ("compute_instance") with one priceable attribute ("cpu_hours", id "dim-1")
// and a QUANTITY rate of 0.25 USD for it. Tests copy and mutate it.
func baseScenario() billingfake.Scenario {
	return billingfake.Scenario{
		Services: []billingfake.ServiceSpec{{
			ID:         "svc-1",
			Name:       "compute_instance",
			Attributes: []billing.PriceableAttribute{{ID: "dim-1", Name: "cpu_hours"}},
			Rates: map[string]billingfake.RateCardSpec{
				"USD": {Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"}}},
			},
		}},
	}
}

func baseComponent() pricing.ComponentRequest {
	return pricing.ComponentRequest{
		Service: "compute_instance", Dimension: "cpu_hours", Values: map[string]string{"cpu_hours": "4"},
	}
}

func resolveOne(scenario billingfake.Scenario, currency string, component pricing.ComponentRequest) pricing.ComponentResult {
	resolver := pricing.NewResolver(billingfake.New(scenario))
	req := pricing.Request{Account: billing.NewAccountRef("acct-1"), Currency: currency, Components: []pricing.ComponentRequest{component}}
	result, err := resolver.Resolve(context.Background(), req)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	ExpectWithOffset(1, result.Components).To(HaveLen(1))
	return result.Components[0]
}

var _ = Describe("Resolver", func() {
	ctx := context.Background()

	It("resolves a covered component with exact decimal derivations", func() {
		result := resolveOne(baseScenario(), "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateCovered))
		Expect(result.Reason).To(BeEmpty())
		Expect(result.Currency).To(Equal("USD"))
		Expect(result.Unit).To(Equal("second"))
		Expect(result.PerSecond.Equal(decimal.RequireFromString("0.25"))).To(BeTrue())
		Expect(result.PerHour.Equal(decimal.RequireFromString("900"))).To(BeTrue())
		Expect(result.PerMonth.Equal(decimal.RequireFromString("657000"))).To(BeTrue())
	})

	DescribeTable("parses rate text and derives exact decimal rollups",
		func(rate, wantPerSecond, wantPerHour, wantPerMonth string) {
			scenario := baseScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
				Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: rate}},
			}
			result := resolveOne(scenario, "USD", baseComponent())
			Expect(result.State).To(Equal(pricing.StateCovered))
			Expect(result.PerSecond.String()).To(Equal(wantPerSecond))
			Expect(result.PerHour.String()).To(Equal(wantPerHour))
			Expect(result.PerMonth.String()).To(Equal(wantPerMonth))
		},
		Entry("canonical 0.00125 per second", "0.00125", "0.00125", "4.5", "3285"),
		Entry("fractional rollup", "0.000123", "0.000123", "0.4428", "323.244"),
		Entry("scientific notation", "9.9E-9", "0.0000000099", "0.00003564", "0.0260172"),
	)

	It("rejects rates above decimal's configured exponent decode limit", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
			Rows: []billing.RateRow{{
				DimensionID: "dim-1", PriceMethod: "QUANTITY",
				UnitRate: "1e" + strconv.Itoa(decimal.MaxDecodeExponent+1),
			}},
		}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateUnavailable))
		Expect(result.Reason).To(Equal(pricing.ReasonRateShapeUnsupported))
	})

	It("treats a zero rate as covered, not as a missing rate", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
			Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0"}},
		}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateCovered))
		Expect(result.PerSecond.IsZero()).To(BeTrue())
	})

	It("reports a coverage gap when no provider service matches the OSAC name exactly", func() {
		result := resolveOne(baseScenario(), "USD",
			pricing.ComponentRequest{Service: "no_such_service", Dimension: "cpu_hours", Values: map[string]string{"cpu_hours": "4"}})
		Expect(result.State).To(Equal(pricing.StateGap))
		Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
	})

	It("rejects a service name differing only by case as not an exact match", func() {
		result := resolveOne(baseScenario(), "USD",
			pricing.ComponentRequest{Service: "Compute_Instance", Dimension: "cpu_hours", Values: map[string]string{"cpu_hours": "4"}})
		Expect(result.State).To(Equal(pricing.StateGap))
		Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
	})

	It("reports AMBIGUOUS when more than one service matches the exact name", func() {
		scenario := baseScenario()
		scenario.Services = append(scenario.Services, billingfake.ServiceSpec{ID: "svc-2", Name: "compute_instance"})
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateAmbiguous))
		Expect(result.Reason).To(Equal(pricing.ReasonRateAmbiguous))
	})

	It("reports a coverage gap when no priceable attribute matches the OSAC dimension name", func() {
		result := resolveOne(baseScenario(), "USD",
			pricing.ComponentRequest{Service: "compute_instance", Dimension: "no_such_dimension", Values: map[string]string{"no_such_dimension": "4"}})
		Expect(result.State).To(Equal(pricing.StateGap))
		Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
	})

	DescribeTable("reports AMBIGUOUS when more than one distinct provider attribute carries the dimension name",
		func(rows []billing.RateRow) {
			scenario := baseScenario()
			scenario.Services[0].Attributes = []billing.PriceableAttribute{
				{ID: "dim-1", Name: "cpu_hours"},
				{ID: "dim-2", Name: "cpu_hours"},
			}
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: rows}
			result := resolveOne(scenario, "USD", baseComponent())
			Expect(result.State).To(Equal(pricing.StateAmbiguous))
			Expect(result.Reason).To(Equal(pricing.ReasonRateAmbiguous))
			// Picking the first attribute that carries the name would price or gap the component on the wrong ID,
			// so it must never be reported as a coverage gap.
			Expect(result.State).ToNot(Equal(pricing.StateGap))
			Expect(result.Reason).ToNot(Equal(pricing.ReasonCoverageGap))
		},
		Entry("rate rows keyed to the second attribute ID", []billing.RateRow{
			{DimensionID: "dim-2", PriceMethod: "QUANTITY", UnitRate: "0.5"},
		}),
		Entry("rate rows keyed to both attribute IDs", []billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"},
			{DimensionID: "dim-2", PriceMethod: "QUANTITY", UnitRate: "0.5"},
		}),
	)

	It("resolves a name repeated on one attribute ID as one attribute, not a duplicate", func() {
		scenario := baseScenario()
		scenario.Services[0].Attributes = []billing.PriceableAttribute{
			{ID: "dim-1", Name: "cpu_hours"},
			{ID: "dim-1", Name: "cpu_hours"},
		}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateCovered))
		Expect(result.Reason).To(BeEmpty())
		Expect(result.PerSecond.Equal(decimal.RequireFromString("0.25"))).To(BeTrue())
	})

	It("reports a coverage gap when the rate card has no row for the matched dimension", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateGap))
		Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
	})

	It("reports a coverage gap when the provider has no rate card at all for the currency", func() {
		result := resolveOne(baseScenario(), "EUR", baseComponent())
		Expect(result.State).To(Equal(pricing.StateGap))
		Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
	})

	It("reports AMBIGUOUS when duplicate rules match at the same specificity", func() {
		scenario := baseScenario()
		row := billing.RateRow{
			DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5",
			AttributeValues: []billing.AttributeValue{{Name: "region", Value: "us-east"}},
		}
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{row, row}}
		component := baseComponent()
		component.Values["region"] = "us-east"
		result := resolveOne(scenario, "USD", component)
		Expect(result.State).To(Equal(pricing.StateAmbiguous))
		Expect(result.Reason).To(Equal(pricing.ReasonRateAmbiguous))
	})

	DescribeTable("does not match an invalid empty EQUALS condition",
		func(values map[string]string) {
			scenario := baseScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25",
				AttributeValues: []billing.AttributeValue{{Name: "region", Value: ""}},
			}}}
			component := baseComponent()
			for name, value := range values {
				component.Values[name] = value
			}
			result := resolveOne(scenario, "USD", component)
			Expect(result.State).To(Equal(pricing.StateGap))
			Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
		},
		Entry("missing configuration dimension", nil),
		Entry("explicitly empty configuration dimension", map[string]string{"region": ""}),
	)

	It("prefers the more specific of two non-conflicting rows over the unconstrained one", func() {
		scenario := baseScenario()
		generic := billing.RateRow{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"}
		specific := billing.RateRow{
			DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5",
			AttributeValues: []billing.AttributeValue{{Name: "region", Value: "us-east"}},
		}
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{generic, specific}}
		component := baseComponent()
		component.Values["region"] = "us-east"
		result := resolveOne(scenario, "USD", component)
		Expect(result.State).To(Equal(pricing.StateCovered))
		Expect(result.PerSecond.Equal(decimal.RequireFromString("0.5"))).To(BeTrue())
	})

	DescribeTable("scores row specificity by distinct condition names",
		func(rows []billing.RateRow, wantState pricing.State, wantRate string) {
			scenario := baseScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: rows}
			component := baseComponent()
			component.Values["region"] = "us-east"
			component.Values["zone"] = "z1"
			result := resolveOne(scenario, "USD", component)
			Expect(result.State).To(Equal(wantState))
			if wantState == pricing.StateAmbiguous {
				Expect(result.Reason).To(Equal(pricing.ReasonRateAmbiguous))
				Expect(result.PerSecond.IsZero()).To(BeTrue())
				return
			}
			Expect(result.PerSecond.Equal(decimal.RequireFromString(wantRate))).To(BeTrue())
		},
		Entry("a repeated condition name ties with a different single name", []billing.RateRow{
			{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25",
				AttributeValues: []billing.AttributeValue{
					{Name: "region", Value: "us-east"},
					{Name: "region", Value: "us-east"},
				},
			},
			{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5",
				AttributeValues: []billing.AttributeValue{{Name: "zone", Value: "z1"}},
			},
		}, pricing.StateAmbiguous, ""),
		Entry("two distinct condition names beat one", []billing.RateRow{
			{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25",
				AttributeValues: []billing.AttributeValue{{Name: "region", Value: "us-east"}},
			},
			{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.75",
				AttributeValues: []billing.AttributeValue{
					{Name: "region", Value: "us-east"},
					{Name: "zone", Value: "z1"},
				},
			},
		}, pricing.StateCovered, "0.75"),
	)

	DescribeTable("rejects a row repeating one condition name that does not match the configuration",
		func(attributeValues []billing.AttributeValue) {
			scenario := baseScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5",
				AttributeValues: attributeValues,
			}}}
			component := baseComponent()
			component.Values["region"] = "us-east"
			result := resolveOne(scenario, "USD", component)
			Expect(result.State).To(Equal(pricing.StateGap))
			Expect(result.Reason).To(Equal(pricing.ReasonCoverageGap))
		},
		Entry("second value of a repeated name is not configured", []billing.AttributeValue{
			{Name: "region", Value: "us-east"},
			{Name: "region", Value: "eu-west"},
		}),
		Entry("repeated name is not configured at all", []billing.AttributeValue{
			{Name: "region", Value: "eu-west"},
			{Name: "region", Value: "eu-west"},
		}),
	)

	DescribeTable("unsupported rate shapes yield UNAVAILABLE, never a partial price",
		func(method, unitRate string) {
			scenario := baseScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
				Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: method, UnitRate: unitRate}},
			}
			result := resolveOne(scenario, "USD", baseComponent())
			Expect(result.State).To(Equal(pricing.StateUnavailable))
			Expect(result.Reason).To(Equal(pricing.ReasonRateShapeUnsupported))
			Expect(result.PerSecond.IsZero()).To(BeTrue())
			Expect(result.Currency).To(BeEmpty())
		},
		Entry("FLAT_RATE", "FLAT_RATE", "10"),
		Entry("TIERED", "TIERED", "10"),
		Entry("AMOUNT", "AMOUNT", "10"),
		Entry("NO_PRICE", "NO_PRICE", ""),
		Entry("QUANTITY with no unit rate", "QUANTITY", ""),
	)

	It("reports a currency mismatch between the account currency and the returned rate card", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
			Currency: "EUR",
			Rows:     []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"}},
		}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateUnavailable))
		Expect(result.Reason).To(Equal(pricing.ReasonCurrencyMismatch))
	})

	It("discovers the single current rate-card currency when the account has none", func() {
		fake := billingfake.New(baseScenario())
		resolver := pricing.NewResolver(fake)
		req := pricing.Request{Account: billing.NewAccountRef("acct-1"), Components: []pricing.ComponentRequest{baseComponent()}}
		result, err := resolver.Resolve(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateCurrent))
		Expect(result.Currency).To(Equal("USD"))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(Equal(1))
		Expect(fake.Count("GetServiceRateCard")).To(Equal(1))
	})

	It("does not discover currency when the account already has one", func() {
		fake := billingfake.New(baseScenario())
		result, err := pricing.NewResolver(fake).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Currency: "USD", Components: []pricing.ComponentRequest{baseComponent()},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Currency).To(Equal("USD"))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(BeZero())
	})

	It("does not guess when a service has several rate-card currencies", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates["EUR"] = billingfake.RateCardSpec{
			Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.3"}},
		}
		fake := billingfake.New(scenario)
		result, err := pricing.NewResolver(fake).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Components: []pricing.ComponentRequest{baseComponent()},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateUnavailable))
		Expect(result.Components[0].State).To(Equal(pricing.StateUnavailable))
		Expect(result.Components[0].Reason).To(Equal(pricing.ReasonCurrencyUnresolved))
		Expect(result.Components[0].PerSecond.IsZero()).To(BeTrue())
		Expect(fake.Count("GetServiceRateCard")).To(BeZero())
	})

	It("does not combine different fallback currencies across component services", func() {
		scenario := baseScenario()
		scenario.Services = append(scenario.Services, billingfake.ServiceSpec{
			ID: "svc-2", Name: "cluster", Attributes: []billing.PriceableAttribute{{ID: "dim-2", Name: "node_count"}},
			Rates: map[string]billingfake.RateCardSpec{"EUR": {
				Rows: []billing.RateRow{{DimensionID: "dim-2", PriceMethod: "QUANTITY", UnitRate: "0.5"}},
			}},
		})
		fake := billingfake.New(scenario)
		result, err := pricing.NewResolver(fake).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"),
			Components: []pricing.ComponentRequest{
				baseComponent(),
				{Service: "cluster", Dimension: "node_count", Values: map[string]string{"node_count": "3"}},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateUnavailable))
		Expect(result.Currency).To(BeEmpty())
		Expect(result.Components).To(HaveLen(2))
		for _, component := range result.Components {
			Expect(component.State).To(Equal(pricing.StateUnavailable))
			Expect(component.Reason).To(Equal(pricing.ReasonCurrencyUnresolved))
			Expect(component.PerSecond.IsZero()).To(BeTrue())
		}
		Expect(fake.Count("GetServiceRateCard")).To(BeZero())
	})

	It("uses one discovered currency for every service when all services agree", func() {
		scenario := baseScenario()
		scenario.Services = append(scenario.Services, billingfake.ServiceSpec{
			ID: "svc-2", Name: "cluster", Attributes: []billing.PriceableAttribute{{ID: "dim-2", Name: "node_count"}},
			Rates: map[string]billingfake.RateCardSpec{"USD": {
				Rows: []billing.RateRow{{DimensionID: "dim-2", PriceMethod: "QUANTITY", UnitRate: "0.5"}},
			}},
		})
		fake := billingfake.New(scenario)
		result, err := pricing.NewResolver(fake).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"),
			Components: []pricing.ComponentRequest{
				baseComponent(),
				{Service: "cluster", Dimension: "node_count", Values: map[string]string{"node_count": "3"}},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateCurrent))
		Expect(result.Currency).To(Equal("USD"))
		Expect(result.Components).To(HaveLen(2))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(Equal(2))
		Expect(fake.Count("GetServiceRateCard")).To(Equal(2))
	})

	It("returns the effective period separately from the resolution currency", func() {
		from := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		to := time.Date(2026, time.December, 31, 0, 0, 0, 0, time.UTC)
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
			EffectiveFrom: &from, EffectiveTo: &to,
			Rows: []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"}},
		}
		result, err := pricing.NewResolver(billingfake.New(scenario)).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Currency: "USD", Components: []pricing.ComponentRequest{baseComponent()},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Currency).To(Equal("USD"))
		Expect(result.EffectiveFrom).To(Equal(&from))
		Expect(result.EffectiveTo).To(Equal(&to))
	})

	It("omits the effective period when components are priced from rate cards with different periods", func() {
		from := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		laterFrom := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)
		scenario := baseScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
			EffectiveFrom: &from,
			Rows:          []billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.25"}},
		}
		scenario.Services = append(scenario.Services, billingfake.ServiceSpec{
			ID: "svc-2", Name: "cluster", Attributes: []billing.PriceableAttribute{{ID: "dim-2", Name: "node_count"}},
			Rates: map[string]billingfake.RateCardSpec{"USD": {
				EffectiveFrom: &laterFrom,
				Rows:          []billing.RateRow{{DimensionID: "dim-2", PriceMethod: "QUANTITY", UnitRate: "0.5"}},
			}},
		})
		result, err := pricing.NewResolver(billingfake.New(scenario)).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Currency: "USD",
			Components: []pricing.ComponentRequest{
				baseComponent(),
				{Service: "cluster", Dimension: "node_count", Values: map[string]string{"node_count": "3"}},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateCurrent))
		Expect(result.Components).To(HaveLen(2))
		Expect(result.Components[0].EffectiveFrom).To(Equal(&from))
		Expect(result.Components[1].EffectiveFrom).To(Equal(&laterFrom))
		Expect(result.EffectiveFrom).To(BeNil())
		Expect(result.EffectiveTo).To(BeNil())
	})

	It("reports an unresolved currency when a service has no current rate cards", func() {
		scenario := baseScenario()
		scenario.Services[0].Rates = map[string]billingfake.RateCardSpec{}
		fake := billingfake.New(scenario)
		result, err := pricing.NewResolver(fake).Resolve(ctx, pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Components: []pricing.ComponentRequest{baseComponent()},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Components[0].State).To(Equal(pricing.StateUnavailable))
		Expect(result.Components[0].Reason).To(Equal(pricing.ReasonCurrencyUnresolved))
		Expect(fake.Count("GetServiceRateCard")).To(BeZero())
	})

	It("never substitutes another rate when the provider lookup fails", func() {
		scenario := baseScenario()
		scenario.Failures = map[string]billingfake.Failure{
			"FindServiceByName": {Reason: billing.ReasonTimeout, Retryable: true},
		}
		result := resolveOne(scenario, "USD", baseComponent())
		Expect(result.State).To(Equal(pricing.StateUnavailable))
		Expect(result.Reason).To(Equal(string(billing.ReasonTimeout)))
		Expect(result.PerSecond.IsZero()).To(BeTrue())
	})

	It("fails a component missing a configured value for its required dimension as a validation error, not a GAP", func() {
		resolver := pricing.NewResolver(billingfake.New(baseScenario()))
		req := pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Currency: "USD",
			Components: []pricing.ComponentRequest{{Service: "compute_instance", Dimension: "cpu_hours", Values: map[string]string{}}},
		}
		_, err := resolver.Resolve(ctx, req)
		Expect(err).To(HaveOccurred())
	})

	It("requires a configured provider adapter", func() {
		resolver := pricing.NewResolver(nil)
		_, err := resolver.Resolve(ctx, pricing.Request{Components: []pricing.ComponentRequest{baseComponent()}})
		Expect(err).To(HaveOccurred())
	})

	It("aggregates CURRENT only when every component is covered", func() {
		scenario := baseScenario()
		resolver := pricing.NewResolver(billingfake.New(scenario))
		req := pricing.Request{Account: billing.NewAccountRef("acct-1"), Currency: "USD", Components: []pricing.ComponentRequest{baseComponent()}}
		result, err := resolver.Resolve(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateCurrent))
	})

	It("aggregates GAPPED when a component is a gap and none is unavailable", func() {
		scenario := baseScenario()
		resolver := pricing.NewResolver(billingfake.New(scenario))
		gapComponent := pricing.ComponentRequest{Service: "no_such_service", Dimension: "cpu_hours", Values: map[string]string{"cpu_hours": "4"}}
		req := pricing.Request{Account: billing.NewAccountRef("acct-1"), Currency: "USD", Components: []pricing.ComponentRequest{baseComponent(), gapComponent}}
		result, err := resolver.Resolve(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Aggregate).To(Equal(pricing.AggregateGapped))
	})

	It("aggregates UNAVAILABLE even when another component is only a gap", func() {
		scenario := baseScenario()
		scenario.Failures = map[string]billingfake.Failure{
			"GetServiceRateCard": {Reason: billing.ReasonTimeout, Retryable: true},
		}
		resolver := pricing.NewResolver(billingfake.New(scenario))
		gapComponent := pricing.ComponentRequest{Service: "no_such_service", Dimension: "cpu_hours", Values: map[string]string{"cpu_hours": "4"}}
		req := pricing.Request{
			Account: billing.NewAccountRef("acct-1"), Currency: "USD",
			Components: []pricing.ComponentRequest{gapComponent, baseComponent()},
		}
		result, err := resolver.Resolve(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Components).To(HaveLen(2))
		Expect(result.Components[0].State).To(Equal(pricing.StateGap))
		Expect(result.Components[0].Reason).To(Equal(pricing.ReasonCoverageGap))
		Expect(result.Components[1].State).To(Equal(pricing.StateUnavailable))
		Expect(result.Components[1].Reason).To(Equal(string(billing.ReasonTimeout)))
		Expect(result.Aggregate).To(Equal(pricing.AggregateUnavailable))
	})
})
