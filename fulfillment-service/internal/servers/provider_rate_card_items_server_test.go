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
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// widgetScenario scripts a service outside the built-in mappings, exercising exact-name selection and row mapping.
// Catalog cross-reference against the mapped VMaaS/CaaS services is covered separately, further down.
func widgetScenario() billingfake.Scenario {
	return billingfake.Scenario{
		Services: []billingfake.ServiceSpec{{
			ID:         "svc-1",
			Name:       "widget_service",
			Attributes: []billing.PriceableAttribute{{ID: "dim-1", Name: "widget_size"}},
			Rates: map[string]billingfake.RateCardSpec{
				"USD": {Rows: []billing.RateRow{
					{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5",
						AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "large"}}},
					{DimensionID: "dim-1", PriceMethod: "FLAT_RATE", UnitRate: "5"},
				}},
			},
		}},
	}
}

var _ = Describe("Private provider rate card items server", func() {
	build := func(p *billing.Provider, reg prometheus.Registerer) *PrivateProviderRateCardItemsServer {
		private, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(p).SetTenancyLogic(tenancy).SetMetricsRegisterer(reg).Build()
		Expect(err).ToNot(HaveOccurred())
		return private
	}

	It("requires a provider", func() {
		_, err := NewPrivateProviderRateCardItemsServer().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).To(MatchError("provider is mandatory"))
	})

	It("keeps the compiled-in cache TTLs when none are configured", func() {
		private, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(billingfake.New(widgetScenario()).Provider()).SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(private.rateCardCache.ttl).To(Equal(300 * time.Second))
		Expect(private.rateCardCache.fillBudget).To(Equal(120 * time.Second))
		Expect(private.inventoryCache.ttl).To(Equal(30 * time.Second))
		Expect(private.inventoryCache.fillBudget).To(Equal(15 * time.Second))
	})

	It("uses the configured cache TTLs", func() {
		private, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(billingfake.New(widgetScenario()).Provider()).SetTenancyLogic(tenancy).
			SetRateCardCacheTTL(40 * time.Second).SetInventoryCacheTTL(8 * time.Second).Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(private.rateCardCache.ttl).To(Equal(40 * time.Second))
		Expect(private.rateCardCache.fillBudget).To(Equal(20 * time.Second))
		Expect(private.inventoryCache.ttl).To(Equal(8 * time.Second))
		Expect(private.inventoryCache.fillBudget).To(Equal(4 * time.Second))
	})

	DescribeTable("Fails if a cache TTL is not positive",
		func(ttl time.Duration, inventoryTTL time.Duration, want string) {
			server, err := NewPrivateProviderRateCardItemsServer().
				SetLogger(logger).SetProvider(billingfake.New(widgetScenario()).Provider()).SetTenancyLogic(tenancy).
				SetRateCardCacheTTL(ttl).SetInventoryCacheTTL(inventoryTTL).Build()
			Expect(err).To(MatchError(want))
			Expect(server).To(BeNil())
		},
		Entry("zero rate-card TTL", time.Duration(0), 30*time.Second, "cache TTL must be positive"),
		Entry("negative rate-card TTL", -time.Second, 30*time.Second, "cache TTL must be positive"),
		Entry("zero inventory TTL", 300*time.Second, time.Duration(0), "inventory cache TTL must be positive"),
		Entry("negative inventory TTL", 300*time.Second, -time.Second, "inventory cache TTL must be positive"),
	)

	It("fails with FAILED_PRECONDITION/BILLING_NOT_CONFIGURED and makes no provider call when billing is off", func() {
		fake := billingfake.New(widgetScenario())
		server := build(billing.NewProvider("", fake, nil), prometheus.NewRegistry())
		_, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			CurrencyCode: proto.String("USD"),
		}.Build())
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(codes.FailedPrecondition))
		Expect(fake.Calls()).To(BeEmpty())
	})

	DescribeTable("accepts optional currency_code and passes supplied values through", func(currency *string, want codes.Code) {
		scenario := widgetScenario()
		if currency != nil && *currency != "" {
			scenario.Services[0].Rates = map[string]billingfake.RateCardSpec{
				*currency: scenario.Services[0].Rates["USD"],
			}
		}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		interceptor, err := validation.NewProtovalidateInterceptor().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		request := privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: currency,
		}.Build()
		response, err := interceptor.UnaryServer(ctx, request, &grpc.UnaryServerInfo{},
			func(ctx context.Context, request any) (any, error) {
				return server.List(ctx, request.(*privatev1.ProviderRateCardItemsListRequest))
			})
		Expect(status.Code(err)).To(Equal(want))
		Expect(err).ToNot(HaveOccurred())
		if currency == nil || *currency == "" {
			Expect(fake.Succeeded("ListServiceRateCards")).To(Equal(1))
		} else {
			Expect(fake.Succeeded("GetServiceRateCard")).To(Equal(1))
		}
		items := response.(*privatev1.ProviderRateCardItemsListResponse).GetItems()
		Expect(items).To(HaveLen(1))
		wantCurrency := "USD"
		if currency != nil && *currency != "" {
			wantCurrency = *currency
		}
		Expect(items[0].GetCurrencyCode()).To(Equal(wantCurrency))
	},
		Entry("omitted", nil, codes.OK),
		Entry("empty", proto.String(""), codes.OK),
		Entry("one character", proto.String("X"), codes.OK),
		Entry("two characters", proto.String("US"), codes.OK),
		Entry("four characters", proto.String("USDX"), codes.OK),
		Entry("provider currency name", proto.String("US Dollar"), codes.OK),
		Entry("three characters", proto.String("USD"), codes.OK),
		Entry("no invented uppercase constraint", proto.String("usd"), codes.OK),
		Entry("no case normalization", proto.String("uSd"), codes.OK),
		Entry("no OSAC allowlist", proto.String("XYZ"), codes.OK),
		Entry("no OSAC character policy", proto.String("12!"), codes.OK),
		Entry("no trimming", proto.String(" USD "), codes.OK),
	)

	It("lists all provider services and currencies when both selectors are omitted", func() {
		scenario := billingfake.Scenario{Services: []billingfake.ServiceSpec{
			{
				ID: "svc-vm", Name: "VMaaS",
				Attributes: []billing.PriceableAttribute{{ID: "vm-dim", Name: "cpu_hours"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "vm-dim", PriceMethod: "QUANTITY", UnitRate: "0.25"}}},
					"EUR": {Rows: []billing.RateRow{{DimensionID: "vm-dim", PriceMethod: "QUANTITY", UnitRate: "0.5"}}},
				},
			},
			{
				ID: "svc-gpu", Name: "GPU Compute - H100",
				Attributes: []billing.PriceableAttribute{{ID: "gpu-dim", Name: "tensor_hours"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "gpu-dim", PriceMethod: "QUANTITY", UnitRate: "1.25"}}},
					"EUR": {Rows: []billing.RateRow{{DimensionID: "gpu-dim", PriceMethod: "QUANTITY", UnitRate: "1.5"}}},
				},
			},
		}}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(4))
		Expect(response.GetTotal()).To(Equal(int32(4)))
		var pairs []string
		for _, item := range response.GetItems() {
			pairs = append(pairs, item.GetService()+"/"+item.GetCurrencyCode())
			Expect(item.GetCatalogItemMatches()).To(BeEmpty())
		}
		Expect(pairs).To(ConsistOf("VMaaS/EUR", "VMaaS/USD", "GPU Compute - H100/EUR", "GPU Compute - H100/USD"))
		Expect(fake.Succeeded("ListServices")).To(Equal(1))
		Expect(fake.Succeeded("ListServiceRateCards")).To(Equal(2))
	})

	It("keeps the rows of provider services that share a display name separate in an unfiltered List", func() {
		scenario := billingfake.Scenario{Services: []billingfake.ServiceSpec{
			{ID: "svc-a", Name: "GPU Compute", Attributes: []billing.PriceableAttribute{{ID: "d1", Name: "tensor_hours"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1"}}},
				}},
			{ID: "svc-b", Name: "GPU Compute", Attributes: []billing.PriceableAttribute{{ID: "d2", Name: "tensor_hours"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "d2", PriceMethod: "QUANTITY", UnitRate: "2"}}},
				}},
		}}
		server := build(billingfake.New(scenario).Provider(), prometheus.NewRegistry())
		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		var amounts []string
		for _, item := range response.GetItems() {
			Expect(item.GetService()).To(Equal("GPU Compute"))
			amounts = append(amounts, item.GetRate().GetAmount())
		}
		Expect(amounts).To(ConsistOf("1", "2"))
	})

	DescribeTable("keys provider rate-card reads so that distinct reads never share a singleflight key",
		func(a, b rateCardKey, same bool) {
			if same {
				Expect(flightKey(a)).To(Equal(flightKey(b)))
			} else {
				Expect(flightKey(a)).ToNot(Equal(flightKey(b)))
			}
		},
		Entry("identical reads share a key", rateCardKey{service: "x", serviceID: "y", currency: "z"},
			rateCardKey{service: "x", serviceID: "y", currency: "z"}, true),
		Entry("same service name with different provider IDs", rateCardKey{service: "GPU", serviceID: "svc-a", currency: "USD"},
			rateCardKey{service: "GPU", serviceID: "svc-b", currency: "USD"}, false),
		Entry("a NUL byte in one field cannot imitate a field boundary",
			rateCardKey{service: "x", serviceID: "y\x00z", currency: "w"},
			rateCardKey{service: "x", serviceID: "y", currency: "z\x00w"}, false),
		Entry("the same text in different fields stays distinct",
			rateCardKey{service: "a", serviceID: "b", currency: ""},
			rateCardKey{service: "a", serviceID: "", currency: "b"}, false),
	)

	It("allows provider service and currency to be filtered independently", func() {
		scenario := billingfake.Scenario{Services: []billingfake.ServiceSpec{
			{ID: "svc-a", Name: "VMaaS", Attributes: []billing.PriceableAttribute{{ID: "d1", Name: "instance_type"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1"}}},
					"EUR": {Rows: []billing.RateRow{{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "2"}}},
				}},
			{ID: "svc-b", Name: "GPU Compute - H100", Attributes: []billing.PriceableAttribute{{ID: "d2", Name: "tensor_hours"}},
				Rates: map[string]billingfake.RateCardSpec{
					"USD": {Rows: []billing.RateRow{{DimensionID: "d2", PriceMethod: "QUANTITY", UnitRate: "3"}}},
					"EUR": {Rows: []billing.RateRow{{DimensionID: "d2", PriceMethod: "QUANTITY", UnitRate: "4"}}},
				}},
		}}
		server := build(billingfake.New(scenario).Provider(), prometheus.NewRegistry())
		byService, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("GPU Compute - H100"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(byService.GetItems()).To(HaveLen(2))
		for _, item := range byService.GetItems() {
			Expect(item.GetService()).To(Equal("GPU Compute - H100"))
		}

		byCurrency, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			CurrencyCode: proto.String("EUR"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(byCurrency.GetItems()).To(HaveLen(2))
		for _, item := range byCurrency.GetItems() {
			Expect(item.GetCurrencyCode()).To(Equal("EUR"))
		}
	})

	It("returns only the documented fields and omits an unsupported row, counting it by reason", func() {
		fake := billingfake.New(widgetScenario())
		registry := prometheus.NewRegistry()
		server := build(fake.Provider(), registry)
		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetSize()).To(Equal(int32(1)))
		Expect(response.GetTotal()).To(Equal(int32(1)))
		item := response.GetItems()[0]
		Expect(item.GetService()).To(Equal("widget_service"))
		Expect(item.GetCurrencyCode()).To(Equal("USD"))
		Expect(item.GetDimension()).To(Equal("widget_size"))
		Expect(item.GetRate().GetAmount()).To(Equal("0.5"))
		Expect(item.GetRate().GetUnit()).To(Equal("second"))
		Expect(item.GetResourceConditions()).To(HaveLen(1))
		Expect(item.GetResourceConditions()[0].GetDimension()).To(Equal("widget_size"))
		Expect(item.GetResourceConditions()[0].GetOperator()).To(
			Equal(privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_EQUALS))
		Expect(item.GetResourceConditions()[0].GetValue()).To(Equal("large"))
		Expect(item.GetCatalogItemMatches()).To(BeEmpty())

		// Never a provider rule id, rate-card id, service id or native account id: the whole message has no such
		// field to carry one, so a reflective round trip through the wire type is itself the proof.
		Expect(proto.Equal(item, &privatev1.ProviderRateCardItem{
			Service: "widget_service", CurrencyCode: "USD", Dimension: "widget_size",
			ResourceConditions: item.GetResourceConditions(), Rate: item.GetRate(),
		})).To(BeTrue())

		families, err := registry.Gather()
		Expect(err).ToNot(HaveOccurred())
		found := false
		for _, family := range families {
			if family.GetName() != unsupportedRateCardItemsMetricName {
				continue
			}
			for _, metric := range family.GetMetric() {
				found = true
				Expect(metric.GetCounter().GetValue()).To(Equal(1.0))
			}
		}
		Expect(found).To(BeTrue())
	})

	It("serves repeated Lists of one service and currency from the rate-card cache", func() {
		fake := billingfake.New(widgetScenario())
		registry := prometheus.NewRegistry()
		server := build(fake.Provider(), registry)
		request := privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
		}.Build()
		first, err := server.List(ctx, request)
		Expect(err).ToNot(HaveOccurred())
		second, err := server.List(ctx, request)
		Expect(err).ToNot(HaveOccurred())
		Expect(second.GetTotal()).To(Equal(first.GetTotal()))
		Expect(second.GetSize()).To(Equal(first.GetSize()))

		// One provider read serves both Lists: the service, attribute and rate-card sweeps run once.
		Expect(fake.Succeeded("FindServiceByName")).To(Equal(1))
		Expect(fake.Succeeded("ListPriceableAttributes")).To(Equal(1))
		Expect(fake.Succeeded("GetServiceRateCard")).To(Equal(1))

		// The unsupported-row counter keeps its per-response meaning: the omitted FLAT_RATE row is counted again
		// when the second response is served from the cache.
		families, err := registry.Gather()
		Expect(err).ToNot(HaveOccurred())
		for _, family := range families {
			if family.GetName() != unsupportedRateCardItemsMetricName {
				continue
			}
			for _, metric := range family.GetMetric() {
				Expect(metric.GetCounter().GetValue()).To(Equal(2.0))
			}
		}
	})

	DescribeTable("counts skipped provider rate card rows only for successful responses",
		func(filter string, limit *int32) {
			scenario := billingfake.Scenario{}
			for _, service := range []string{serviceComputeInstance, serviceCluster} {
				spec := widgetScenario().Services[0]
				spec.ID = "svc-" + service
				spec.Name = service
				scenario.Services = append(scenario.Services, spec)
			}
			fake := billingfake.New(scenario)
			registry := prometheus.NewRegistry()
			server := build(fake.Provider(), registry)
			count := func() float64 {
				families, err := registry.Gather()
				Expect(err).ToNot(HaveOccurred())
				var total float64
				for _, family := range families {
					if family.GetName() == unsupportedRateCardItemsMetricName {
						for _, metric := range family.GetMetric() {
							total += metric.GetCounter().GetValue()
						}
					}
				}
				return total
			}
			_, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
				CurrencyCode: proto.String("USD"), Filter: proto.String(filter), Limit: limit,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(count()).To(BeZero())

			request := privatev1.ProviderRateCardItemsListRequest_builder{CurrencyCode: proto.String("USD")}.Build()
			for _, want := range []float64{2, 4} {
				response, err := server.List(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetTotal()).To(Equal(int32(2)))
				Expect(count()).To(Equal(want))
			}
			Expect(fake.Count("ListServiceRateCards")).To(Equal(2))
		},
		Entry("invalid syntax", `this.rate.amount ==`, nil),
		Entry("non-boolean filter", `this.service`, nil),
		Entry("evaluation error", `int(this.service) > 0`, nil),
		Entry("negative limit", "", proto.Int32(-1)),
	)

	DescribeTable("lists every provider service when service is omitted, independently of catalog inventory",
		func(inventoryServices []string) {
			scenario := billingfake.Scenario{}
			for _, service := range []string{serviceComputeInstance, serviceCluster} {
				spec := widgetScenario().Services[0]
				spec.ID = "svc-" + service
				spec.Name = service
				scenario.Services = append(scenario.Services, spec)
			}
			fake := billingfake.New(scenario)
			server := build(fake.Provider(), prometheus.NewRegistry())
			if inventoryServices != nil {
				_, err := server.inventoryCache.get(ctx, catalogInventoryKey{},
					func(context.Context) (catalogPricingInventory, error) {
						var inventory []*privatev1.CatalogPricingInput
						for _, service := range inventoryServices {
							inventory = append(inventory, privatev1.CatalogPricingInput_builder{
								Service: service, Dimension: "widget_size", Value: "large",
							}.Build())
						}
						return catalogPricingInventory{inputs: inventory}, nil
					})
				Expect(err).ToNot(HaveOccurred())
			}
			response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
				CurrencyCode: proto.String("USD"), TenantId: proto.String(""),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			var services []string
			for _, item := range response.GetItems() {
				services = append(services, item.GetService())
			}
			Expect(services).To(ConsistOf(serviceComputeInstance, serviceCluster))
			Expect(fake.Count("ListServiceRateCards")).To(Equal(2))
			Expect(fake.Count("ListAccounts")).To(BeZero())
		},
		Entry("empty inventory from both catalog DAOs", nil),
		Entry("inventory with only compute instances", []string{serviceComputeInstance}),
		Entry("inventory with both services", []string{serviceComputeInstance, serviceCluster}),
	)

	DescribeTable("does not read catalog inventory for empty provider rate cards",
		func(service, filter string, limit *int32, want codes.Code) {
			scenario := widgetScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{}
			fake := billingfake.New(scenario)
			server := build(fake.Provider(), prometheus.NewRegistry())
			response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
				Service: proto.String(service), CurrencyCode: proto.String("USD"), Filter: proto.String(filter), Limit: limit,
			}.Build())
			Expect(status.Code(err)).To(Equal(want))
			if want == codes.OK {
				Expect(response.GetItems()).To(BeEmpty())
				Expect(response.GetTotal()).To(BeZero())
				Expect(response.GetSize()).To(BeZero())
			} else {
				Expect(response).To(BeNil())
			}
			_, filled := server.inventoryCache.snapshot(catalogInventoryKey{})
			Expect(filled).To(BeFalse())
		},
		Entry("unknown service", "no_such_service", "", nil, codes.OK),
		Entry("all mapped services absent", "", "", nil, codes.OK),
		Entry("known service without rows", "widget_service", "", nil, codes.OK),
		Entry("valid filter", "no_such_service", `this.service == "cluster"`, nil, codes.OK),
		Entry("invalid syntax", "no_such_service", `this.service ==`, nil, codes.InvalidArgument),
		Entry("non-boolean filter", "no_such_service", `this.service`, nil, codes.InvalidArgument),
		Entry("negative limit", "no_such_service", "", proto.Int32(-1), codes.InvalidArgument),
	)

	It("returns UNAVAILABLE, not a guessed row, on a provider failure", func() {
		scenario := widgetScenario()
		scenario.Failures = map[string]billingfake.Failure{"GetServiceRateCard": {Reason: billing.ReasonTimeout}}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		_, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
		}.Build())
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(codes.Unavailable))
		Expect(st.Message()).To(Equal("billing provider is unavailable"))
		Expect(st.Details()).To(HaveLen(1))
		Expect(st.Details()[0].(*errdetails.ErrorInfo).GetReason()).To(Equal(string(billing.ReasonTimeout)))
	})

	It("paginates the in-memory row list using offset and limit", func() {
		scenario := widgetScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "1",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "a"}}},
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "2",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "b"}}},
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "3",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "c"}}},
		}}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
			Offset: proto.Int32(1), Limit: proto.Int32(1),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetTotal()).To(Equal(int32(3)))
		Expect(response.GetSize()).To(Equal(int32(1)))
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(response.GetItems()[0].GetRate().GetAmount()).To(Equal("2"))
	})

	DescribeTable("preserves the platform pagination contract through the private server",
		func(offset int32, limit *int32, wantSize int, wantCode codes.Code) {
			const total = 1205
			rows := make([]billing.RateRow, total)
			for i := range rows {
				rows[i] = billing.RateRow{
					DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "1",
					AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: fmt.Sprint(i)}},
				}
			}
			scenario := widgetScenario()
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: rows}
			fake := billingfake.New(scenario)
			server := build(fake.Provider(), prometheus.NewRegistry())
			response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
				Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
				Offset: proto.Int32(offset), Limit: limit,
			}.Build())
			Expect(status.Code(err)).To(Equal(wantCode))
			if wantCode != codes.OK {
				Expect(response).To(BeNil())
				return
			}
			Expect(response.GetTotal()).To(Equal(int32(total)))
			Expect(response.GetSize()).To(Equal(int32(wantSize)))
			Expect(response.GetItems()).To(HaveLen(wantSize))
			if wantSize > 0 {
				Expect(response.GetItems()[0].GetResourceConditions()[0].GetValue()).To(Equal(fmt.Sprint(max(offset, 0))))
			}
		},
		Entry("omitted limit defaults to 100", int32(0), nil, 100, codes.OK),
		Entry("explicit zero is count-only", int32(0), proto.Int32(0), 0, codes.OK),
		Entry("negative limit is invalid", int32(0), proto.Int32(-1), 0, codes.InvalidArgument),
		Entry("negative offset clamps to zero", int32(-1), proto.Int32(2), 2, codes.OK),
		Entry("limit capped at 1000", int32(0), proto.Int32(2147483647), 1000, codes.OK),
		Entry("offset and large limit do not overflow", int32(1200), proto.Int32(2147483647), 5, codes.OK),
		Entry("offset past end is empty", int32(2147483647), nil, 0, codes.OK),
	)

	It("applies the CEL filter to the rows, before pagination", func() {
		scenario := widgetScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "1",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "a"}}},
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "2",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "b"}}},
		}}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
			Filter: proto.String(`this.rate.amount == "2"`),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetTotal()).To(Equal(int32(1)))
		Expect(response.GetSize()).To(Equal(int32(1)))
		Expect(response.GetItems()[0].GetRate().GetAmount()).To(Equal("2"))
	})

	It("rejects an invalid filter", func() {
		fake := billingfake.New(widgetScenario())
		server := build(fake.Provider(), prometheus.NewRegistry())
		_, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
			Filter: proto.String(`this.rate.amount ==`),
		}.Build())
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Code()).To(Equal(codes.InvalidArgument))
	})

	DescribeTable("preserves the request context status when filtering provider rate cards",
		func(warm, expired bool, want codes.Code) {
			server := build(billingfake.New(widgetScenario()).Provider(), prometheus.NewRegistry())
			request := privatev1.ProviderRateCardItemsListRequest_builder{
				Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
				Filter: proto.String(`this.service == "widget_service"`),
			}.Build()
			if warm {
				_, err := server.List(ctx, request)
				Expect(err).ToNot(HaveOccurred())
			}
			doneCtx, cancel := context.WithCancel(ctx)
			if expired {
				cancel()
				doneCtx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
			}
			defer cancel()
			cancel()
			response, err := server.List(doneCtx, request)
			Expect(status.Code(err)).To(Equal(want))
			Expect(response).To(BeNil())
		},
		Entry("cancelled with warm caches", true, false, codes.Canceled),
		Entry("expired with warm caches", true, true, codes.DeadlineExceeded),
		Entry("cancelled with cold caches", false, false, codes.Canceled),
		Entry("expired with cold caches", false, true, codes.DeadlineExceeded),
	)

	// 'order' stays an accepted-but-unapplied no-op (OSAC-6891), matching docs/API.md's system-wide statement that
	// order is "defined in the proto files but not yet implemented"; implementing it would be scope this story
	// does not cover.
	It("accepts but does not apply 'order'", func() {
		scenario := widgetScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "1",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "a"}}},
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "2",
				AttributeValues: []billing.AttributeValue{{Name: "widget_size", Value: "b"}}},
		}}
		fake := billingfake.New(scenario)
		server := build(fake.Provider(), prometheus.NewRegistry())
		unordered, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		ordered, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("widget_service"), CurrencyCode: proto.String("USD"),
			Order: proto.String("rate.amount desc"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(proto.Equal(ordered, unordered)).To(BeTrue())
	})
})

var _ = Describe("Provider rate card items server catalog cross-reference", func() {
	buildIndex := func(computeItems []*privatev1.ComputeInstanceCatalogItem,
		clusterItems []*privatev1.ClusterCatalogItem) catalogDimensionIndex {
		return buildCatalogDimensionIndex(aggregateCatalogPricingInventory(computeItems, clusterItems))
	}

	It("matches a CaaS row against a cluster catalog item's locked baremetal instance type", func() {
		clusterItem := privatev1.ClusterCatalogItem_builder{
			Id:       "k1",
			Metadata: privatev1.Metadata_builder{Name: "caas-large"}.Build(),
			Fields: privatev1.ClusterCatalogItemFields_builder{
				NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
					Locked: privatev1.ClusterNodeSetMap_builder{
						Items: map[string]*privatev1.ClusterCatalogNodeSet{
							"workers": privatev1.ClusterCatalogNodeSet_builder{
								Size: 3,
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
									Id: "bt1", Name: "large",
								}.Build()}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		idx := buildIndex(nil, []*privatev1.ClusterCatalogItem{clusterItem})

		item := pricing.RateCardItem{
			Service: "cluster",
			Conditions: []pricing.RateCondition{
				{Dimension: "baremetal_instance_type", Operator: pricing.OperatorEquals, Value: "large"},
			},
		}
		Expect(matchCatalogItems(item, idx)).To(ConsistOf("caas-large"))
	})

	It("matches a VMaaS disk-dimension row against a catalog item's locked additional disk size", func() {
		computeItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c1",
			Metadata: privatev1.Metadata_builder{Name: "vm-fast-disk"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				AdditionalDisks: privatev1.ComputeInstanceDiskListFieldPolicy_builder{
					Locked: privatev1.ComputeInstanceDiskList_builder{
						Items: []*privatev1.ComputeInstanceDisk{
							privatev1.ComputeInstanceDisk_builder{SizeGib: int32Ptr(100)}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		idx := buildIndex([]*privatev1.ComputeInstanceCatalogItem{computeItem}, nil)

		item := pricing.RateCardItem{
			Service: "compute_instance",
			Conditions: []pricing.RateCondition{
				{Dimension: "additional_disk_size_gib", Operator: pricing.OperatorEquals, Value: "100"},
			},
		}
		Expect(matchCatalogItems(item, idx)).To(ConsistOf("vm-fast-disk"))
	})

	It("matches an ANY condition against every catalog item offering any value for that dimension", func() {
		openItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c1",
			Metadata: privatev1.Metadata_builder{Name: "vm-open"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Editable: privatev1.EditableInstanceTypeReferenceField_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		lockedItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c2",
			Metadata: privatev1.Metadata_builder{Name: "vm-locked"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: privatev1.InstanceTypeReference_builder{Id: "it1", Name: "small"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		idx := buildIndex([]*privatev1.ComputeInstanceCatalogItem{openItem, lockedItem}, nil)

		item := pricing.RateCardItem{
			Service:    "compute_instance",
			Conditions: []pricing.RateCondition{{Dimension: "instance_type", Operator: pricing.OperatorAny}},
		}
		Expect(matchCatalogItems(item, idx)).To(ConsistOf("vm-open", "vm-locked"))
	})

	It("matches EQUALS and ANY conditions for image and boot-disk dimensions", func() {
		defaultItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c1",
			Metadata: privatev1.Metadata_builder{Name: "vm-default"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
					Locked: privatev1.DiskImageReference_builder{Id: "image-id", Name: "fedora"}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: int32Ptr(80)}.Build(),
					StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
						Editable: privatev1.EditableStorageTierReferenceField_builder{
							DefaultValue: privatev1.StorageTierReference_builder{Id: "tier-id", Name: "fast"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		openItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c2",
			Metadata: privatev1.Metadata_builder{Name: "vm-open"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
					Editable: privatev1.EditableDiskImageReferenceField_builder{}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{
						Editable: privatev1.EditableInt32Field_builder{}.Build(),
					}.Build(),
					StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
						Editable: privatev1.EditableStorageTierReferenceField_builder{}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		idx := buildIndex([]*privatev1.ComputeInstanceCatalogItem{defaultItem, openItem}, nil)

		equals := pricing.RateCardItem{
			Service: serviceComputeInstance,
			Conditions: []pricing.RateCondition{
				{Dimension: "image", Operator: pricing.OperatorEquals, Value: "fedora"},
				{Dimension: "boot_disk_size_gib", Operator: pricing.OperatorEquals, Value: "80"},
				{Dimension: "boot_disk_storage_tier", Operator: pricing.OperatorEquals, Value: "fast"},
			},
		}
		Expect(matchCatalogItems(equals, idx)).To(ConsistOf("vm-default"))

		for _, dimension := range []string{"image", "boot_disk_size_gib", "boot_disk_storage_tier"} {
			any := pricing.RateCardItem{
				Service:    serviceComputeInstance,
				Conditions: []pricing.RateCondition{{Dimension: dimension, Operator: pricing.OperatorAny}},
			}
			Expect(matchCatalogItems(any, idx)).To(ConsistOf("vm-default", "vm-open"), dimension)
		}
		missingDefault := pricing.RateCardItem{
			Service:    serviceComputeInstance,
			Conditions: []pricing.RateCondition{{Dimension: "image", Operator: pricing.OperatorEquals, Value: "unconfigured"}},
		}
		Expect(matchCatalogItems(missingDefault, idx)).To(BeEmpty())
	})

	It("matches conditionless rows to every catalog item, including items without pricing dimensions", func() {
		// Unkeyed provider rows reach this branch through List: their priced dimension is not a match restriction.
		dimensionedItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c1",
			Metadata: privatev1.Metadata_builder{Name: "vm-small"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		noDimensionItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c2",
			Metadata: privatev1.Metadata_builder{Name: "vm-no-dimensions"}.Build(),
		}.Build()
		clusterItem := privatev1.ClusterCatalogItem_builder{
			Id:       "k1",
			Metadata: privatev1.Metadata_builder{Name: "cluster-no-dimensions"}.Build(),
		}.Build()
		idx := buildIndex([]*privatev1.ComputeInstanceCatalogItem{dimensionedItem, noDimensionItem},
			[]*privatev1.ClusterCatalogItem{clusterItem})

		Expect(matchCatalogItems(pricing.RateCardItem{Service: serviceComputeInstance, Dimension: "compute_rate"}, idx)).To(
			ConsistOf("vm-small", "vm-no-dimensions"))
		Expect(matchCatalogItems(pricing.RateCardItem{Service: serviceCluster, Dimension: "cluster_rate"}, idx)).To(
			ConsistOf("cluster-no-dimensions"))
		Expect(matchCatalogItems(pricing.RateCardItem{Service: "unmapped"}, idx)).To(BeEmpty())
	})

	It("loads dimensionless catalog items into the conditionless-match inventory", func() {
		scenario := widgetScenario()
		scenario.Services[0].Name = serviceComputeInstance
		scenario.Services[0].Attributes = []billing.PriceableAttribute{{ID: "dim-1", Name: "compute_rate"}}
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: []billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.5"},
		}}
		server, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).
			SetProvider(billingfake.New(scenario).Provider()).
			SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).
			Build()
		Expect(err).ToNot(HaveOccurred())
		// List refreshes inventory in its own transaction, so commit the fixtures before checking the unkeyed row.
		seedCommittedCatalogFixtures(func(seedCtx context.Context) {
			for _, item := range []*privatev1.ComputeInstanceCatalogItem{
				privatev1.ComputeInstanceCatalogItem_builder{
					Id:       uuid.NewString(),
					Metadata: privatev1.Metadata_builder{Name: "vm-without-pricing-fields", Tenant: testTenant}.Build(),
				}.Build(),
				privatev1.ComputeInstanceCatalogItem_builder{
					Id:       uuid.NewString(),
					Metadata: privatev1.Metadata_builder{Name: "vm-with-instance-type", Tenant: testTenant}.Build(),
					Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
						InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
							Locked: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			} {
				_, err := server.computeCatalogItemsDao.Create().SetObject(item).Do(seedCtx)
				Expect(err).ToNot(HaveOccurred())
			}
			_, err := server.clusterCatalogItemsDao.Create().SetObject(privatev1.ClusterCatalogItem_builder{
				Id:       uuid.NewString(),
				Metadata: privatev1.Metadata_builder{Name: "cluster-without-pricing-fields", Tenant: testTenant}.Build(),
			}.Build()).Do(seedCtx)
			Expect(err).ToNot(HaveOccurred())
		})

		inventory, err := database.WithNewTx(ctx, func(txCtx context.Context) (catalogPricingInventory, error) {
			return sweepProviderRateCardCatalogInventory(txCtx, server.computeCatalogItemsDao, server.clusterCatalogItemsDao)
		})
		Expect(err).ToNot(HaveOccurred())
		idx := buildCatalogDimensionIndex(inventory)
		Expect(matchCatalogItems(pricing.RateCardItem{Service: serviceComputeInstance}, idx)).To(
			ConsistOf("vm-without-pricing-fields", "vm-with-instance-type"))

		response, err := server.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceComputeInstance), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(1))
		row := response.GetItems()[0]
		Expect(row.GetDimension()).To(Equal("compute_rate"))
		Expect(row.GetResourceConditions()).To(BeEmpty())
		Expect(row.GetCatalogItemMatches()).To(ConsistOf("vm-without-pricing-fields", "vm-with-instance-type"))
	})

	It("returns an empty, valid result for a row matching no catalog item", func() {
		idx := buildIndex(nil, nil)
		item := pricing.RateCardItem{
			Service: "compute_instance",
			Conditions: []pricing.RateCondition{
				{Dimension: "instance_type", Operator: pricing.OperatorEquals, Value: "ghost"},
			},
		}
		Expect(matchCatalogItems(item, idx)).To(BeEmpty())
	})

	It("requires every one of a row's conditions to match the same catalog item", func() {
		item := privatev1.ComputeInstanceCatalogItem_builder{
			Id:       "c1",
			Metadata: privatev1.Metadata_builder{Name: "vm-small-fast"}.Build(),
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: privatev1.InstanceTypeReference_builder{Id: "it1", Name: "small"}.Build(),
				}.Build(),
				AdditionalDisks: privatev1.ComputeInstanceDiskListFieldPolicy_builder{
					Locked: privatev1.ComputeInstanceDiskList_builder{
						Items: []*privatev1.ComputeInstanceDisk{
							privatev1.ComputeInstanceDisk_builder{SizeGib: int32Ptr(50)}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		idx := buildIndex([]*privatev1.ComputeInstanceCatalogItem{item}, nil)

		matching := pricing.RateCardItem{
			Service: "compute_instance",
			Conditions: []pricing.RateCondition{
				{Dimension: "instance_type", Operator: pricing.OperatorEquals, Value: "small"},
				{Dimension: "additional_disk_size_gib", Operator: pricing.OperatorEquals, Value: "50"},
			},
		}
		Expect(matchCatalogItems(matching, idx)).To(ConsistOf("vm-small-fast"))

		notMatching := pricing.RateCardItem{
			Service: "compute_instance",
			Conditions: []pricing.RateCondition{
				{Dimension: "instance_type", Operator: pricing.OperatorEquals, Value: "small"},
				{Dimension: "additional_disk_size_gib", Operator: pricing.OperatorEquals, Value: "100"},
			},
		}
		Expect(matchCatalogItems(notMatching, idx)).To(BeEmpty())
	})

	It("cross-references disk pairs through List without combining different disks", func() {
		disk := func(size int32, tier string) *privatev1.ComputeInstanceDisk {
			return privatev1.ComputeInstanceDisk_builder{
				SizeGib: int32Ptr(size), StorageTier: privatev1.StorageTierReference_builder{Name: tier}.Build(),
			}.Build()
		}
		policies := map[string]*privatev1.ComputeInstanceDiskListFieldPolicy{
			"split-disks": privatev1.ComputeInstanceDiskListFieldPolicy_builder{
				Locked: privatev1.ComputeInstanceDiskList_builder{
					Items: []*privatev1.ComputeInstanceDisk{disk(50, "slow"), disk(100, "fast")},
				}.Build(),
			}.Build(),
			"paired-disk": privatev1.ComputeInstanceDiskListFieldPolicy_builder{
				Locked: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{disk(50, "fast")}}.Build(),
			}.Build(),
			"disks-editable": privatev1.ComputeInstanceDiskListFieldPolicy_builder{
				Editable: privatev1.EditableComputeInstanceDiskList_builder{}.Build(),
			}.Build(),
			"no-dimensions": nil,
		}
		// List's detached inventory sweep can only see committed catalog fixtures.
		seedCommittedCatalogFixtures(func(seedCtx context.Context) {
			catalogDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			for name, policy := range policies {
				_, err := catalogDao.Create().SetObject(privatev1.ComputeInstanceCatalogItem_builder{
					Id: uuid.NewString(), Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
					Fields: privatev1.ComputeInstanceCatalogItemFields_builder{AdditionalDisks: policy}.Build(),
				}.Build()).Do(seedCtx)
				Expect(err).ToNot(HaveOccurred())
			}
		})
		scenario := billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "svc-compute", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{{ID: "dim-1", Name: dimensionAdditionalDiskSize}},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "1", AttributeValues: []billing.AttributeValue{
					{Name: dimensionAdditionalDiskSize, Value: "50"}, {Name: dimensionAdditionalStorageTier, Value: "fast"},
				}},
				{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "2", AttributeValues: []billing.AttributeValue{
					{Name: dimensionAdditionalDiskSize, Value: "50"},
				}},
			}}},
		}}}
		private, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(billingfake.New(scenario).Provider()).SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())
		response, err := private.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceComputeInstance), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(2))
		var amounts []string
		for _, row := range response.GetItems() {
			amounts = append(amounts, row.GetRate().GetAmount())
			switch row.GetRate().GetAmount() {
			case "1":
				Expect(row.GetResourceConditions()).To(HaveLen(2))
				Expect(row.GetCatalogItemMatches()).ToNot(ContainElement("split-disks"))
				Expect(row.GetCatalogItemMatches()).To(ConsistOf("paired-disk", "disks-editable"))
			case "2":
				Expect(row.GetResourceConditions()).To(HaveLen(1))
				Expect(row.GetCatalogItemMatches()).To(ConsistOf("paired-disk", "disks-editable", "split-disks"))
			default:
				Fail("unexpected rate-card row")
			}
		}
		Expect(amounts).To(ConsistOf("1", "2"))
	})

	It("cross-references a CaaS row end-to-end through the server's List, using both catalog DAOs", func() {
		seedCommittedCatalogFixtures(func(seedCtx context.Context) {
			clusterItemsDao, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = clusterItemsDao.Create().SetObject(privatev1.ClusterCatalogItem_builder{
				Id:       uuid.NewString(),
				Metadata: privatev1.Metadata_builder{Name: "caas-large", Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									Size: 3,
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
										Id: "bt1", Name: "large",
									}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()).Do(seedCtx)
			Expect(err).ToNot(HaveOccurred())
		})

		scenario := billingfake.Scenario{
			Services: []billingfake.ServiceSpec{{
				ID:         "svc-cluster",
				Name:       "cluster",
				Attributes: []billing.PriceableAttribute{{ID: "dim-1", Name: "baremetal_instance_type"}},
				Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
					{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "4",
						AttributeValues: []billing.AttributeValue{{Name: "baremetal_instance_type", Value: "large"}}},
				}}},
			}},
		}
		fake := billingfake.New(scenario)
		private, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(fake.Provider()).SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())
		response, err := private.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("cluster"), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(response.GetItems()[0].GetCatalogItemMatches()).To(ConsistOf("caas-large"))
	})
})

var _ = Describe("Tenant-scoped provider rate card lookup", func() {
	const serviceName = "widget_service"

	var (
		admin                                            context.Context
		accountSpecs                                     []billingfake.AccountSpec
		fake                                             *billingfake.Fake
		server                                           *PrivateProviderRateCardItemsServer
		connectedTenant, pendingTenant, unassignedTenant string
		inactiveTenant, unknownStateTenant, closedTenant string
	)

	// seedAccount inserts a system-tenant billing account row, as discovery does, and returns its id.
	seedAccount := func(state privatev1.BillingAccountState) string {
		id := uuid.NewString()
		name, err := billingAccountName(id)
		Expect(err).ToNot(HaveOccurred())
		accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = accounts.Create().SetObject(privatev1.BillingAccount_builder{Id: id,
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SystemTenant, Creator: "system"}.Build(),
			Spec:     &privatev1.BillingAccountSpec{},
			Status: privatev1.BillingAccountStatus_builder{ProviderKey: billingfake.Key, ProviderAccountReference: id,
				State: state, StateObservationTimestamp: timestamppb.Now()}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return id
	}

	// setAccountState changes the stored state of an account, as a later discovery refresh would.
	setAccountState := func(id string, state privatev1.BillingAccountState) {
		accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		current, err := accounts.Get().SetId(id).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		object := proto.Clone(current.GetObject()).(*privatev1.BillingAccount)
		object.GetStatus().SetState(state)
		_, err = accounts.Update().SetObject(object).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	}

	createTenant := func() string {
		id := uuid.NewString()
		tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = tenants.Create().SetObject(privatev1.Tenant_builder{Id: id,
			Metadata: privatev1.Metadata_builder{Name: id, Tenant: id}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return id
	}

	// assign drives the real TenantBillingAssignments.Create path and returns the stored assignment.
	assign := func(assignments *PrivateTenantBillingAssignmentsServer, tenantID, accountID string,
	) *privatev1.TenantBillingAssignment {
		response, err := assignments.Create(admin, privatev1.TenantBillingAssignmentsCreateRequest_builder{
			Object: privatev1.TenantBillingAssignment_builder{
				Metadata: privatev1.Metadata_builder{Name: "asg-" + tenantID, Tenant: tenantID}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: accountID}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	// closeInterval ends an assignment's effective interval, as reassignment does, leaving no current assignment.
	closeInterval := func(object *privatev1.TenantBillingAssignment) {
		assignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().SetLogger(logger).
			SetTableName("tenant_billing_assignments").SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		closed := proto.Clone(object).(*privatev1.TenantBillingAssignment)
		closed.GetStatus().SetEffectiveToTimestamp(timestamppb.New(time.Now().UTC().Truncate(time.Microsecond)))
		_, err = assignments.Update().SetObject(closed).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	}

	list := func(tenantID string) (*privatev1.ProviderRateCardItemsListResponse, error) {
		return server.List(admin, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"), TenantId: proto.String(tenantID),
		}.Build())
	}

	reasonOf := func(err error) string {
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue())
		for _, detail := range st.Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok {
				return info.GetReason()
			}
		}
		return ""
	}

	BeforeEach(func() {
		admin = auth.ContextWithSubject(ctx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})

		connectedAccount := seedAccount(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		pendingAccount := seedAccount(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		inactiveAccount := seedAccount(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		unknownStateAccount := seedAccount(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		closedAccount := seedAccount(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		accountSpecs = []billingfake.AccountSpec{
			{ID: connectedAccount, ExternalID: "ext-connected", State: billing.AccountActive},
			{ID: pendingAccount, ExternalID: "", State: billing.AccountActive},
			{ID: inactiveAccount, ExternalID: "ext-inactive", State: billing.AccountActive},
			{ID: unknownStateAccount, ExternalID: "ext-unknown", State: billing.AccountActive},
			{ID: closedAccount, ExternalID: "ext-closed", State: billing.AccountActive},
		}
		scenario := widgetScenario()
		scenario.Accounts = accountSpecs
		fake = billingfake.New(scenario)
		assignments, err := NewPrivateTenantBillingAssignmentsServer().SetLogger(logger).SetProvider(fake.Provider()).Build()
		Expect(err).ToNot(HaveOccurred())

		connectedTenant, pendingTenant = createTenant(), createTenant()
		unassignedTenant, inactiveTenant, unknownStateTenant = createTenant(), createTenant(), createTenant()
		closedTenant = createTenant()
		connected := assign(assignments, connectedTenant, connectedAccount)
		Expect(connected.GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		pending := assign(assignments, pendingTenant, pendingAccount)
		Expect(pending.GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING))
		Expect(assign(assignments, inactiveTenant, inactiveAccount).GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		Expect(assign(assignments, unknownStateTenant, unknownStateAccount).GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		closeInterval(assign(assignments, closedTenant, closedAccount))
		setAccountState(inactiveAccount, privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_INACTIVE)
		setAccountState(unknownStateAccount, privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_UNKNOWN)

		server, err = NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(fake.Provider()).SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())
	})

	It("returns the provider's global rates for a connected tenant, identical to the unfiltered rows", func() {
		global, err := server.List(admin, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		tenant, err := list(connectedTenant)
		Expect(err).ToNot(HaveOccurred())

		Expect(tenant.GetItems()).ToNot(BeEmpty())
		Expect(tenant.GetTotal()).To(Equal(global.GetTotal()))
		Expect(tenant.GetItems()).To(HaveLen(len(global.GetItems())))
		for i := range global.GetItems() {
			Expect(proto.Equal(tenant.GetItems()[i], global.GetItems()[i])).To(BeTrue())
		}
	})

	It("never sends the OSAC tenant identifier to the provider", func() {
		_, err := list(connectedTenant)
		Expect(err).ToNot(HaveOccurred())
		Expect(fake.Count("GetServiceRateCard")).To(BeNumerically(">", 0))
		for _, call := range fake.Calls() {
			Expect(call.Account).ToNot(Equal(connectedTenant))
			Expect(call.Value).ToNot(Equal(connectedTenant))
		}
	})

	It("keeps the tenant-less list global when unassigned tenants exist", func() {
		accountReads := fake.Count("ListAccounts")
		response, err := server.List(admin, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"), TenantId: proto.String(""),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(fake.Count("ListAccounts")).To(Equal(accountReads))
	})

	DescribeTable("fails with a stable reason and makes no provider call for an invalid tenant context",
		func(tenantID func() string, reason string) {
			calls := len(fake.Calls())
			_, err := list(tenantID())
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			Expect(reasonOf(err)).To(Equal(reason))
			Expect(fake.Calls()).To(HaveLen(calls))
		},
		Entry("pending assignment", func() string { return pendingTenant }, billingAccountUnavailableReason),
		Entry("only a closed interval", func() string { return closedTenant }, billingAccountUnavailableReason),
		Entry("tenant with no assignment", func() string { return unassignedTenant }, billingAccountUnavailableReason),
		Entry("unknown tenant id", func() string { return uuid.NewString() }, billingAccountUnavailableReason),
		Entry("whitespace is a nonempty, unknown tenant", func() string { return " " }, billingAccountUnavailableReason),
		Entry("inactive linked account", func() string { return inactiveTenant }, tbaAccountInactiveReason),
		Entry("unknown linked account state", func() string { return unknownStateTenant }, tbaAccountStateUnknownReason),
	)

	It("treats a tenant outside the caller's scope as unavailable without disclosing it", func() {
		scoped := auth.ContextWithSubject(ctx, &auth.Subject{User: "scoped", Tenants: collections.NewSet(uuid.NewString())})
		calls := len(fake.Calls())
		_, err := server.List(scoped, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"), TenantId: proto.String(connectedTenant),
		}.Build())
		Expect(reasonOf(err)).To(Equal(billingAccountUnavailableReason))
		Expect(status.Convert(err).Message()).ToNot(ContainSubstring(connectedTenant))
		Expect(fake.Calls()).To(HaveLen(calls))
	})

	It("keeps a provider rate-card failure classified and sanitized for a connected tenant", func() {
		scenario := widgetScenario()
		scenario.Accounts = accountSpecs
		scenario.Failures = map[string]billingfake.Failure{"GetServiceRateCard": {Reason: billing.ReasonTimeout}}
		failing := billingfake.New(scenario)
		failingServer, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(failing.Provider()).SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = failingServer.List(admin, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"), TenantId: proto.String(connectedTenant),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.Unavailable))
		Expect(reasonOf(err)).To(Equal(string(billing.ReasonTimeout)))
		Expect(status.Convert(err).Message()).ToNot(ContainSubstring(connectedTenant))
	})

	It("fails with FAILED_PRECONDITION/BILLING_NOT_CONFIGURED and makes no provider call when billing is off", func() {
		disabled, err := NewPrivateProviderRateCardItemsServer().
			SetLogger(logger).SetProvider(billing.NewProvider("", fake, nil)).SetTenancyLogic(tenancy).
			SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())
		calls := len(fake.Calls())
		_, err = disabled.List(admin, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String(serviceName), CurrencyCode: proto.String("USD"), TenantId: proto.String(connectedTenant),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(reasonOf(err)).To(Equal(billingNotConfiguredReason))
		Expect(fake.Calls()).To(HaveLen(calls))
	})
})
