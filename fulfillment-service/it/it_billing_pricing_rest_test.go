/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// These specs drive the deployed gateway's private pricing REST routes end to end - route resolution, method mapping,
// the interceptor chain and handler - and pin that the REST result matches the private gRPC path.
var _ = Describe("Billing pricing REST routes", Label("billing", "area:metering"), Serial, func() {
	It("exposes PriceEstimates.Create to tenant callers and maps disabled billing over public REST", func(ctx context.Context) {
		request := publicv1.PriceEstimatesCreateRequest_builder{
			Configuration: publicv1.PriceEstimateConfiguration_builder{
				ComputeInstance: publicv1.ComputeInstancePriceEstimate_builder{
					CatalogItem:     publicv1.ComputeInstanceCatalogItemReference_builder{Id: "catalog-item"}.Build(),
					InstanceType:    publicv1.InstanceTypeReference_builder{Name: "small"}.Build(),
					AdditionalDisks: publicv1.ComputeInstanceDiskList_builder{Items: []*publicv1.ComputeInstanceDisk{}}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		_, grpcErr := publicv1.NewPriceEstimatesClient(tool.ExternalView().UserConn()).Create(ctx, request)
		Expect(status.Code(grpcErr)).To(Equal(codes.FailedPrecondition))
		Expect(grpcErrorReason(grpcErr)).To(Equal("BILLING_NOT_CONFIGURED"))

		body, statusCode, err := postBillingPricingREST(ctx, tool.ExternalView().UserClient(),
			"/api/fulfillment/v1/billing/price_estimates",
			[]byte(`{"configuration":{"compute_instance":{"catalog_item":{"id":"catalog-item"},"instance_type":{"name":"small"},"additional_disks":{"items":[]}}}}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(statusCode).To(Equal(http.StatusBadRequest))
		var rejection struct {
			Code    int32 `json:"code"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		}
		Expect(json.Unmarshal(body, &rejection)).To(Succeed())
		Expect(rejection.Code).To(Equal(int32(codes.FailedPrecondition)))
		Expect(rejection.Details).To(ContainElement(HaveField("Reason", "BILLING_NOT_CONFIGURED")))
	})

	It("sends an estimate request through the deployed CLI", func(ctx context.Context) {
		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, exitCode := tool.RunCLI(ctx, homeDir, "login", "https://"+internalServiceAddr,
			"--private", "--insecure", "--flow=password", "--user="+adminUsername, "--password="+adminsPassword)
		Expect(exitCode).To(Equal(0), "login: %s", stderr)

		requestFile := filepath.Join(GinkgoT().TempDir(), "estimate.yaml")
		request := []byte("configuration:\n  compute_instance:\n    catalog_item:\n      id: catalog-item\n    instance_type:\n      name: small\n    additional_disks:\n      items: []\n")
		Expect(os.WriteFile(requestFile, request, 0o600)).To(Succeed())
		_, stderr, exitCode = tool.RunCLI(ctx, homeDir, "create", "priceestimate", "--filename", requestFile)
		Expect(exitCode).NotTo(Equal(0))
		Expect(stderr).To(ContainSubstring("billing is not configured"))
	})

	It("lists the catalog pricing inputs over private REST identically to private gRPC", func(ctx context.Context) {
		// Seed one published item offering any instance type, so the spec asserts a real aggregated row through the
		// deployed routes instead of passing on an empty catalog.
		template := createComputeInstanceTemplateFixture(ctx, nil, nil)
		item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(),
			publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
						Editable: publicv1.EditableInstanceTypeReferenceField_builder{}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		itemID := item.GetId()

		// The deployed server reuses one catalog inventory sweep until its 30s cache TTL elapses, so a read right after
		// seeding can observe a snapshot from before the item existed. The 60s poll spans at least one refresh with
		// margin for a slow one. The gRPC read, REST read and parity comparison all sit inside the poll: a stale
		// snapshot retries instead of failing, and both paths must show the seeded item before the spec passes.
		By("polling the private gRPC path and private REST route for the seeded item")
		Eventually(ctx, func(g Gomega) {
			// Bound both reads together to 3s so a hung request cannot stall polling; with the 2s interval,
			// several attempts still fit in the 60s budget even when each attempt exhausts its deadline.
			attemptCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()

			grpcList, err := privatev1.NewCatalogPricingInputsClient(tool.InternalView().AdminConn()).List(attemptCtx,
				privatev1.CatalogPricingInputsListRequest_builder{}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(grpcList.GetTotal()).To(BeNumerically(">", 0), "the seeded item must be aggregated")
			g.Expect(catalogPricingGRPCInputRowListsItem(grpcList, itemID)).To(BeTrue(),
				"the gRPC instance_type row does not list the seeded catalog item")

			body, statusCode, err := getBillingPricingREST(attemptCtx, tool.InternalView().AdminClient(),
				"/api/private/v1/billing/catalog_pricing_inputs")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(statusCode).To(Equal(http.StatusOK))
			expectCatalogPricingInputsRESTParity(g, body, grpcList.GetTotal(), itemID)
		}, 60*time.Second, 2*time.Second).Should(Succeed())
	})

	It("surfaces the billing-not-configured rejection over the private provider rate card items REST route", func(ctx context.Context) {
		// The dev deployment configures no billing provider, so the disabled mode exercises the private route end to end.
		_, err := privatev1.NewProviderRateCardItemsClient(tool.InternalView().AdminConn()).List(ctx,
			privatev1.ProviderRateCardItemsListRequest_builder{CurrencyCode: new("USD")}.Build())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("billing is not configured"), "the private gRPC path sets the expectation")

		By("reading the private REST route through the internal ingress")
		body, statusCode, err := getBillingPricingREST(ctx, tool.InternalView().AdminClient(),
			"/api/private/v1/billing/provider_rate_card_items?currency_code=USD")
		Expect(err).NotTo(HaveOccurred())
		Expect(statusCode).To(Equal(http.StatusBadRequest), "grpc-gateway maps FAILED_PRECONDITION to 400")
		Expect(string(body)).To(ContainSubstring("billing is not configured"))
	})

	It("rejects a provider rate card items REST request without a currency code", func(ctx context.Context) {
		_, err := privatev1.NewProviderRateCardItemsClient(tool.InternalView().AdminConn()).List(ctx,
			privatev1.ProviderRateCardItemsListRequest_builder{}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "the gRPC path sets the expectation")
		Expect(err.Error()).To(ContainSubstring("currency_code"))

		By("reading the private REST route through the internal ingress")
		body, statusCode, err := getBillingPricingREST(ctx, tool.InternalView().AdminClient(),
			"/api/private/v1/billing/provider_rate_card_items")
		Expect(err).NotTo(HaveOccurred())
		Expect(statusCode).To(Equal(http.StatusBadRequest), "grpc-gateway maps INVALID_ARGUMENT to 400")
		Expect(string(body)).To(ContainSubstring("currency_code"))
	})

	DescribeTable("keeps currency validation provider-owned on the private REST route",
		func(ctx context.Context, currency *string, expectedCode codes.Code) {
			query := ""
			if currency != nil {
				query = "?" + url.Values{"currency_code": {*currency}}.Encode()
			}
			path := "/api/private/v1/billing/provider_rate_card_items" + query
			By("checking " + path)
			attemptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			body, statusCode, err := getBillingPricingREST(attemptCtx, tool.InternalView().AdminClient(), path)
			cancel()
			Expect(err).NotTo(HaveOccurred())
			Expect(statusCode).To(Equal(http.StatusBadRequest))
			// Both codes map to HTTP 400: assert the gRPC status in the body to distinguish input
			// rejection from reaching the disabled billing handler.
			var rejection struct {
				Code    int32  `json:"code"`
				Message string `json:"message"`
			}
			Expect(json.Unmarshal(body, &rejection)).To(Succeed(), "body: %s", body)
			Expect(rejection.Code).To(Equal(int32(expectedCode)), "body: %s", body)
			if expectedCode == codes.FailedPrecondition {
				Expect(rejection.Message).To(ContainSubstring("billing is not configured"))
			} else {
				Expect(rejection.Message).To(ContainSubstring("currency_code"))
			}
		},
		Entry("accepts a one-character provider currency", new("x"), codes.FailedPrecondition),
		Entry("accepts a long provider currency", new("provider-credit"), codes.FailedPrecondition),
		Entry("does not require an ISO currency", new("ZZZ"), codes.FailedPrecondition),
		Entry("rejects an explicitly empty currency", new(""), codes.InvalidArgument),
		Entry("still requires a currency", (*string)(nil), codes.InvalidArgument),
	)
})

func catalogPricingRowListsItem(row map[string]any, id string) bool {
	entries, ok := row["catalog_items"].([]any)
	if !ok {
		return false
	}
	for _, entry := range entries {
		if entryMap, ok := entry.(map[string]any); ok && entryMap["id"] == id {
			return true
		}
	}
	return false
}

// getBillingPricingREST performs an authenticated GET against one of the deployed gateway's billing routes.
func getBillingPricingREST(ctx context.Context, client *http.Client, target string) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("build billing pricing REST request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, 0, fmt.Errorf("send billing pricing REST request: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, response.StatusCode, fmt.Errorf("read billing pricing REST response: %w", err)
	}
	return body, response.StatusCode, nil
}

func postBillingPricingREST(ctx context.Context, client *http.Client, target string, body []byte) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("build billing pricing REST request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, 0, fmt.Errorf("send billing pricing REST request: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, response.StatusCode, fmt.Errorf("read billing pricing REST response: %w", err)
	}
	return responseBody, response.StatusCode, nil
}

func grpcErrorReason(err error) string {
	st, ok := status.FromError(err)
	if !ok {
		return ""
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

// expectCatalogPricingInputsRESTParity asserts a catalog pricing inputs REST body carries the same inventory the
// gRPC path returned, including a compute_instance/instance_type row that lists the seeded catalog item.
func expectCatalogPricingInputsRESTParity(g Gomega, body []byte, grpcTotal int32, itemID string) {
	var restList struct {
		Items []map[string]any `json:"items"`
		Total int32            `json:"total"`
	}
	g.Expect(json.Unmarshal(body, &restList)).To(Succeed())
	g.Expect(restList.Total).To(Equal(grpcTotal), "REST and gRPC must agree on the inventory")
	rowFound := false
	itemFound := false
	for _, item := range restList.Items {
		g.Expect(item).To(HaveKey("service"))
		g.Expect(item).To(HaveKey("dimension"))
		if item["service"] == "compute_instance" && item["dimension"] == "instance_type" {
			rowFound = true
			if catalogPricingRowListsItem(item, itemID) {
				itemFound = true
			}
		}
	}
	g.Expect(rowFound).To(BeTrue(), "the seeded catalog item's instance_type row is missing")
	g.Expect(itemFound).To(BeTrue(), "the REST instance_type row does not list the seeded catalog item")
}

// catalogPricingGRPCInputRowListsItem reports whether a gRPC catalog pricing inputs listing's
// compute_instance/instance_type row references the given catalog item id.
func catalogPricingGRPCInputRowListsItem(list *privatev1.CatalogPricingInputsListResponse, id string) bool {
	for _, row := range list.GetItems() {
		if row.GetService() != "compute_instance" || row.GetDimension() != "instance_type" {
			continue
		}
		for _, entry := range row.GetCatalogItems() {
			if entry.GetId() == id {
				return true
			}
		}
	}
	return false
}
