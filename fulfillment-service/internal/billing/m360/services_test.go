/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package m360

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

var _ = Describe("M360 services", func() {
	var (
		fake    *fakeServer
		adapter billing.Adapter
		mu      sync.Mutex
		paths   []string
	)

	build := func(h http.HandlerFunc) {
		paths = nil
		fake = newFakeServer(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.EscapedPath())
			mu.Unlock()
			h(w, r)
		})
		var err error
		adapter, err = New(billing.Config{BaseURL: fake.URL + "/api/v1/external", Credential: testToken, RetryCount: 3,
			BreakerThreshold: 5, BreakerWindow: 30 * time.Second, BreakerOpen: 30 * time.Second}).
			SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
	}

	AfterEach(func() {
		fake.expectOnlyGET()
		mu.Lock()
		defer mu.Unlock()
		for _, p := range paths {
			Expect(p).ToNot(ContainSubstring("contract"))
		}
	})

	servicesBody := func(names ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			items := make([]string, 0, len(names))
			for i, n := range names {
				items = append(items, `{"Id":"svc-`+string(rune('a'+i))+`","Name":"`+n+`"}`)
			}
			_, _ = w.Write([]byte(listBody(0, true, `[`+strings.Join(items, ",")+`]`)))
		}
	}

	Describe("FindServiceByName", func() {
		It("returns the one exact match and searches with q", func() {
			var q string
			build(func(w http.ResponseWriter, r *http.Request) {
				q = r.URL.Query().Get("q")
				servicesBody("GPU Hours Extra", "GPU Hours")(w, r)
			})
			ref, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(err).ToNot(HaveOccurred())
			Expect(ref.ID()).To(Equal("svc-b"), "must pick the exact match, not the first hit")
			Expect(q).To(Equal("GPU Hours"))
		})

		It("reports not-found when the provider returns no hits", func() {
			build(servicesBody())
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(err).To(MatchError(billing.ErrServiceNotFound))
		})

		It("reports not-found when only near-matches exist", func() {
			build(servicesBody("GPU Hours Extra", "gpu hours"))
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(err).To(MatchError(billing.ErrServiceNotFound))
		})

		It("gives up as malformed when the provider never reports a last page", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("page"))
				_, _ = w.Write([]byte(listBody(n, false, `[]`)))
			})
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("tolerates a trailing slash on the configured base URL", func() {
			var path string
			build(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				servicesBody("GPU Hours")(w, r)
			})
			a, err := New(billing.Config{BaseURL: fake.URL + "/api/v1/external/", Credential: testToken,
				RetryCount: 3, BreakerThreshold: 5, BreakerWindow: 30 * time.Second, BreakerOpen: 30 * time.Second}).
				SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = a.FindServiceByName(context.Background(), "GPU Hours")
			Expect(err).ToNot(HaveOccurred())
			Expect(path).To(Equal("/api/v1/external/services"))
		})

		It("reports ambiguity when two services match exactly", func() {
			build(servicesBody("GPU Hours", "GPU Hours"))
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(reasonOf(err)).To(Equal(billing.ReasonAmbiguous))
		})

		It("finds an exact match on a later result page using zero-based page and size", func() {
			var sizes []string
			build(func(w http.ResponseWriter, r *http.Request) {
				sizes = append(sizes, r.URL.Query().Get("size"))
				if r.URL.Query().Get("page") == "" {
					_, _ = w.Write([]byte(listBody(0, false, `[{"Id":"s1","Name":"Other"}]`)))
					return
				}
				Expect(r.URL.Query().Get("page")).To(Equal("1"))
				_, _ = w.Write([]byte(listBody(1, true, `[{"Id":"s2","Name":"GPU Hours"}]`)))
			})
			ref, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(err).ToNot(HaveOccurred())
			Expect(ref.ID()).To(Equal("s2"))
			Expect(sizes).To(Equal([]string{"20", "20"}))
		})

		It("fails instead of reporting not-found when the body is not an M360 page", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"Items":[{"Id":"s1","Name":"GPU Hours"}]}`))
			})
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("surfaces provider failure instead of not-found", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
			_, err := adapter.FindServiceByName(context.Background(), "GPU Hours")
			Expect(reasonOf(err)).To(Equal(billing.ReasonUnauthorized))
		})
	})

	Describe("ListServices", func() {
		It("returns every service across pages without a search filter", func() {
			var queries []string
			build(func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				if r.URL.Query().Get("page") == "" {
					_, _ = w.Write([]byte(listBody(0, false, `[{"Id":"s1","Name":"VMaaS"}]`)))
					return
				}
				_, _ = w.Write([]byte(listBody(1, true, `[{"Id":"s2","Name":"GPU Compute - H100"}]`)))
			})
			services, err := adapter.ListServices(context.Background())
			Expect(err).ToNot(HaveOccurred())
			Expect(services).To(Equal([]billing.Service{
				{Ref: billing.NewServiceRef("s1"), Name: "VMaaS"},
				{Ref: billing.NewServiceRef("s2"), Name: "GPU Compute - H100"},
			}))
			Expect(queries).To(Equal([]string{"size=20", "page=1&size=20"}))
		})

		It("rejects a service without its provider id", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true, `[{"Id":"","Name":"VMaaS"}]`)))
			})
			services, err := adapter.ListServices(context.Background())
			Expect(services).To(BeNil())
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("rejects a service without its display name", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true, `[{"Id":"s1","Name":""}]`)))
			})
			services, err := adapter.ListServices(context.Background())
			Expect(services).To(BeNil())
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})
	})

	Describe("ListPriceableAttributes", func() {
		It("reports NOT_FOUND when the service does not exist", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
			_, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonNotFound))
		})

		It("returns the attribute ids and names, which rate rows reference by id", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true, `[
					{"id":"d1","name":"gpu_hours","dimensionDataType":"NUMBER"},
					{"id":"d2","name":"storage_gb","dimensionDataType":"NUMBER"}]`)))
			})
			attrs, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("svc 1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(attrs).To(Equal([]billing.PriceableAttribute{{ID: "d1", Name: "gpu_hours"}, {ID: "d2", Name: "storage_gb"}}))
			Expect(paths).To(ConsistOf("/api/v1/external/services/svc%201/priceable-attributes"))
		})

		It("reads every page so no dimension is hidden past the first 20", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "" {
					_, _ = w.Write([]byte(listBody(0, false, `[{"id":"d1","name":"a"}]`)))
					return
				}
				_, _ = w.Write([]byte(listBody(1, true, `[{"id":"d2","name":"b"}]`)))
			})
			attrs, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(err).ToNot(HaveOccurred())
			Expect(attrs).To(Equal([]billing.PriceableAttribute{{ID: "d1", Name: "a"}, {ID: "d2", Name: "b"}}))
		})

		It("gives up as malformed when the provider never reports a last page", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("page"))
				_, _ = w.Write([]byte(listBody(n, false, `[]`)))
			})
			_, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("fails instead of returning no attributes when the body is not an M360 page", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"Items":[{"Name":"gpu_hours"}]}`))
			})
			attrs, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
			Expect(attrs).To(BeNil())
		})

		It("rejects an attribute without an id", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true, `[{"id":"d1","name":"gpu_hours"},{"id":"","name":"storage_gb"}]`)))
			})
			attrs, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
			Expect(attrs).To(BeNil())
		})

		It("surfaces provider failure instead of an empty list", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
			attrs, err := adapter.ListPriceableAttributes(context.Background(), billing.NewServiceRef("s"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonUnauthorized))
			Expect(attrs).To(BeNil())
		})
	})

	Describe("GetServiceRateCard", func() {
		// Rate cards are not in the ApiResponse envelope: the card sits at the top level.
		It("returns every row with its price method and the unit rate exactly as sent", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","versionNo":3,"isCurrent":true,"rows":[
					{"id":"r1","label":"GPU","usageType":"Charge","priceDimId":"d1","priceMethod":"QUANTITY","unitRate":9.9E-9,
					 "attributeValues":[{"attributeName":"gpu_model","attributeValue":"H100"}]},
					{"id":"r4","label":"Plain","priceDimId":"d4","priceMethod":"QUANTITY","unitRate":0.1000000000000000055}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(paths).To(ConsistOf("/api/v1/external/services/s1/rate-cards/USD"))
			Expect(card.Currency).To(Equal("USD"))
			Expect(card.Rows).To(Equal([]billing.RateRow{
				{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "9.9E-9",
					AttributeValues: []billing.AttributeValue{{Name: "gpu_model", Value: "H100"}}},
				{DimensionID: "d4", PriceMethod: "QUANTITY", UnitRate: "0.1000000000000000055"},
			}))
		})

		It("passes through a tiered row with no unit rate without inferring tiers", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","rows":[
					{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":1},
					{"priceDimId":"d2","priceMethod":"TIERED","unitRate":null,
					 "rateCardTiers":[{"tierNum":1,"tierMinVal":0,"tierMaxVal":10,"tierUnitRate":0.1}]}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows: []billing.RateRow{
					{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1"},
					{DimensionID: "d2", PriceMethod: "TIERED"},
				},
			}))
		})

		It("returns a no-price row without a unit rate instead of rejecting the whole card", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","rows":[
					{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":1},
					{"priceDimId":"d3","priceMethod":"NO_PRICE"}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows: []billing.RateRow{
					{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1"},
					{DimensionID: "d3", PriceMethod: "NO_PRICE"},
				},
			}))
		})

		It("preserves mixed valid and incomplete rows in provider order", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","rows":[
					{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":1.25,
					 "attributeValues":[{"attributeName":"gpu_model","attributeValue":"H100"},
					                   {"attributeName":"region","attributeValue":"us-east-1"}]},
					{"priceDimId":"d2","priceMethod":"NO_PRICE",
					 "attributeValues":[{"attributeName":"included","attributeValue":"true"}]},
					{"priceMethod":"QUANTITY","unitRate":0.5}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows: []billing.RateRow{
					{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1.25",
						AttributeValues: []billing.AttributeValue{
							{Name: "gpu_model", Value: "H100"},
							{Name: "region", Value: "us-east-1"},
						}},
					{DimensionID: "d2", PriceMethod: "NO_PRICE",
						AttributeValues: []billing.AttributeValue{{Name: "included", Value: "true"}}},
					{PriceMethod: "QUANTITY", UnitRate: "0.5"},
				},
			}))
		})

		It("reports a missing card as not-found, never as a zero amount", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "EUR")
			Expect(err).To(MatchError(billing.ErrRateCardNotFound))
			Expect(card.Rows).To(BeNil())
		})

		It("treats a card without rows as not-found", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"currency":"USD","rows":[]}`)) })
			_, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).To(MatchError(billing.ErrRateCardNotFound))
		})

		It("returns a row without a price method", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","rows":[{"priceDimId":"d1","unitRate":1}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows:     []billing.RateRow{{DimensionID: "d1", UnitRate: "1"}},
			}))
		})

		It("returns a row without a price dimension id", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"USD","rows":[
					{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":1},
					{"priceMethod":"TIERED"}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows: []billing.RateRow{
					{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "1"},
					{PriceMethod: "TIERED"},
				},
			}))
		})

		It("rejects a card in a different currency than requested", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"currency":"EUR","rows":[{"priceDimId":"d","priceMethod":"QUANTITY","unitRate":1}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).To(HaveOccurred())
			Expect(billing.ReasonCurrencyMismatch).To(
				Equal(billing.Reason("BILLING_CURRENCY_MISMATCH")))
			Expect(reasonOf(err)).To(Equal(billing.ReasonCurrencyMismatch))
			var billingErr *billing.Error
			Expect(errors.As(err, &billingErr)).To(BeTrue())
			Expect(billingErr.Retryable).To(BeFalse())
			Expect(card).To(Equal(billing.RateCard{}))
		})

		It("rejects a card without a currency", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"rows":[{"priceDimId":"d","priceMethod":"QUANTITY","unitRate":1}]}`))
			})
			_, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		// encoding/json matches Currency and Rows case-insensitively, but Dimension and
		// Amount are not rate-row fields.
		It("returns USD with one empty row for the old Dimension/Amount shape", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"Currency":"USD","Rows":[{"Dimension":"gpu_hours","Amount":"0.25"}]}`))
			})
			card, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(err).ToNot(HaveOccurred())
			Expect(card).To(Equal(billing.RateCard{
				Currency: "USD",
				Rows:     []billing.RateRow{{}},
			}))
		})

		It("rejects an empty currency without contacting the provider", func() {
			build(func(http.ResponseWriter, *http.Request) {})
			_, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "")
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
			Expect(fake.hits.Load()).To(BeZero())
		})

		It("surfaces provider outage as an error", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
			_, err := adapter.GetServiceRateCard(context.Background(), billing.NewServiceRef("s1"), "USD")
			Expect(reasonOf(err)).To(Equal(billing.ReasonUnavailable))
		})
	})

	Describe("ListServiceRateCardCurrencies", func() {
		It("returns sorted currencies from current cards and skips historical cards", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Path).To(ContainSubstring("/services/s1/rate-cards"))
				Expect(r.URL.Query().Get("size")).To(Equal("20"))
				_, _ = w.Write([]byte(`{"content":[
					{"currency":"USD","isCurrent":true},
					{"currency":"EUR","isCurrent":false},
					{"currency":"GBP","isCurrent":true}],
					"page":0,"size":20,"totalElements":3,"totalPages":1}`))
			})
			currencies, err := adapter.ListServiceRateCardCurrencies(context.Background(), billing.NewServiceRef("s1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(currencies).To(Equal([]string{"GBP", "USD"}))
		})

		It("pages over the unwrapped response and returns only current card currencies", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Query().Get("size")).To(Equal("20"))
				switch r.URL.Query().Get("page") {
				case "0":
					_, _ = w.Write([]byte(`{"content":[{"currency":"USD","isCurrent":true},{"currency":"EUR","isCurrent":false}],"page":0,"size":20,"totalElements":3,"totalPages":2}`))
				case "1":
					_, _ = w.Write([]byte(`{"content":[{"currency":"GBP","isCurrent":true}],"page":1,"size":20,"totalElements":3,"totalPages":2}`))
				default:
					Fail("unexpected page " + r.URL.Query().Get("page"))
				}
			})
			currencies, err := adapter.ListServiceRateCardCurrencies(context.Background(), billing.NewServiceRef("s1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(currencies).To(Equal([]string{"GBP", "USD"}))
			Expect(paths).To(Equal([]string{
				"/api/v1/external/services/s1/rate-cards",
				"/api/v1/external/services/s1/rate-cards",
			}))
		})

		It("rejects a current card without a currency", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"content":[{"isCurrent":true}],"page":0,"size":20,"totalElements":1,"totalPages":1}`))
			})
			currencies, err := adapter.ListServiceRateCardCurrencies(context.Background(), billing.NewServiceRef("s1"))
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
			Expect(currencies).To(BeNil())
		})
	})

	Describe("ListServiceRateCards", func() {
		It("returns current cards with their rate rows from every page", func() {
			var queries []string
			build(func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(`{"content":[
						{"currency":"GBP","versionNo":2,"isCurrent":true,"rows":[
							{"priceDimId":"d2","priceMethod":"QUANTITY","unitRate":1.5,
							 "attributeValues":[{"attributeName":"storage_tier","attributeValue":"gold"}]}]}],
						"page":1,"size":20,"totalElements":4,"totalPages":2}`))
					return
				}
				_, _ = w.Write([]byte(`{"content":[
					{"currency":"USD","versionNo":0,"isCurrent":true,"rows":[
						{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":0.25,
						 "attributeValues":[{"attributeName":"instance_type","attributeValue":"large"}]}]},
					{"currency":"EUR","versionNo":0,"isCurrent":true,"rows":[
						{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":0.5}]},
					{"currency":"USD","versionNo":1,"isCurrent":false,"rows":[
						{"priceDimId":"d1","priceMethod":"QUANTITY","unitRate":99}]}
				],"page":0,"size":20,"totalElements":4,"totalPages":2}`))
			})
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(cards).To(Equal([]billing.RateCard{
				{Currency: "USD", Rows: []billing.RateRow{{
					DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "0.25",
					AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "large"}},
				}}},
				{Currency: "EUR", Rows: []billing.RateRow{{DimensionID: "d1", PriceMethod: "QUANTITY", UnitRate: "0.5"}}},
				{Currency: "GBP", Rows: []billing.RateRow{{
					DimensionID: "d2", PriceMethod: "QUANTITY", UnitRate: "1.5",
					AttributeValues: []billing.AttributeValue{{Name: "storage_tier", Value: "gold"}},
				}}},
			}))
			Expect(queries).To(Equal([]string{"page=0&size=20", "page=1&size=20"}))
			Expect(paths).To(ConsistOf("/api/v1/external/services/s1/rate-cards", "/api/v1/external/services/s1/rate-cards"))
		})

		It("rejects a list that ends before the provider's reported total", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(`{"content":[],"page":1,"size":20,"totalElements":2,"totalPages":2}`))
					return
				}
				_, _ = w.Write([]byte(`{"content":[{"currency":"USD","isCurrent":true,"rows":[]}],"page":0,"size":20,"totalElements":2,"totalPages":2}`))
			})
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(cards).To(BeNil())
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("rejects a later page that shrinks the reported totals", func() {
			build(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(`{"content":[{"currency":"EUR","isCurrent":true,"rows":[]}],"page":1,"size":20,"totalElements":2,"totalPages":2}`))
					return
				}
				_, _ = w.Write([]byte(`{"content":[{"currency":"USD","isCurrent":true,"rows":[]}],"page":0,"size":20,"totalElements":3,"totalPages":3}`))
			})
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(cards).To(BeNil())
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		It("returns an empty list when there are no current cards", func() {
			build(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"content":[],"page":0,"size":20,"totalElements":0,"totalPages":0}`))
			})
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(cards).To(BeEmpty())
		})

		It("rejects a missing content field", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(cards).To(BeNil())
			Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		})

		DescribeTable("rejects a page without its required pagination metadata",
			func(body string) {
				build(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
				cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
				Expect(cards).To(BeNil())
				Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
			},
			Entry("bare empty content", `{"content":[]}`),
			Entry("missing size", `{"content":[],"page":0,"totalElements":0,"totalPages":0}`),
			Entry("null totalElements", `{"content":[],"page":0,"size":20,"totalElements":null,"totalPages":0}`),
			Entry("missing totalPages", `{"content":[{"currency":"USD","isCurrent":true,"rows":[]}],"page":0,"size":20,"totalElements":1}`),
		)

		It("reports a missing service as no rate cards", func() {
			build(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
			cards, err := adapter.ListServiceRateCards(context.Background(), billing.NewServiceRef("s1"))
			Expect(cards).To(BeNil())
			Expect(err).To(MatchError(billing.ErrRateCardNotFound))
		})
	})
})
