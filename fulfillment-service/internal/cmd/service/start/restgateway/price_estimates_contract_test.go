/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package restgateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type publicPriceEstimatesContractClient struct {
	publicv1.PriceEstimatesClient
	request  *publicv1.PriceEstimatesCreateRequest
	response *publicv1.PriceEstimatesCreateResponse
	err      error
}

func (c *publicPriceEstimatesContractClient) Create(_ context.Context,
	request *publicv1.PriceEstimatesCreateRequest, _ ...grpc.CallOption,
) (*publicv1.PriceEstimatesCreateResponse, error) {
	c.request = request
	return c.response, c.err
}

var _ = Describe("PriceEstimates REST contract", func() {
	It("maps the public POST route to Create and returns the estimate object directly", func() {
		client := &publicPriceEstimatesContractClient{response: publicv1.PriceEstimatesCreateResponse_builder{
			Object: publicv1.PriceEstimate_builder{
				CurrencyCode: "USD", HourlyAmount: "0.4428", MonthlyAmount: "323.244",
				Components: []*publicv1.PriceEstimateComponent{publicv1.PriceEstimateComponent_builder{
					Service: "compute_instance", Description: "small", RateAmount: "0.000123", RateUnit: "second",
					HourlyAmount: "0.4428", MonthlyAmount: "323.244",
				}.Build()},
				Status: publicv1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT,
			}.Build(),
		}.Build()}
		mux := newGatewayMux()
		Expect(publicv1.RegisterPriceEstimatesHandlerClient(context.Background(), mux, client)).To(Succeed())
		request := httptest.NewRequest(http.MethodPost, "/api/fulfillment/v1/billing/price_estimates",
			strings.NewReader(`{"configuration":{"project":"selected-project","compute_instance":{"catalog_item":{"id":"item-1"},"instance_type":{"name":"small"},"additional_disks":{"items":[]}}}}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		Expect(response.Code).To(Equal(http.StatusOK))
		Expect(client.request.GetConfiguration().GetProject()).To(Equal("selected-project"))
		Expect(client.request.GetConfiguration().GetComputeInstance().GetCatalogItem().GetId()).To(Equal("item-1"))
		Expect(client.request.GetConfiguration().GetComputeInstance().HasAdditionalDisks()).To(BeTrue())
		Expect(client.request.GetConfiguration().GetComputeInstance().GetAdditionalDisks().GetItems()).To(BeEmpty())
		Expect(response.Body.String()).To(MatchJSON(`{"currency_code":"USD","components":[{"service":"compute_instance","description":"small","rate_amount":"0.000123","rate_unit":"second","hourly_amount":"0.4428","monthly_amount":"323.244"}],"hourly_amount":"0.4428","monthly_amount":"323.244","status":"PRICE_ESTIMATE_STATUS_CURRENT"}`))
	})

	It("maps failed preconditions to HTTP 400 and preserves the stable reason detail", func() {
		st, err := status.New(codes.FailedPrecondition, "billing is not configured").WithDetails(
			&errdetails.ErrorInfo{Reason: "BILLING_NOT_CONFIGURED"})
		Expect(err).NotTo(HaveOccurred())
		client := &publicPriceEstimatesContractClient{err: st.Err()}
		mux := newGatewayMux()
		Expect(publicv1.RegisterPriceEstimatesHandlerClient(context.Background(), mux, client)).To(Succeed())
		request := httptest.NewRequest(http.MethodPost, "/api/fulfillment/v1/billing/price_estimates",
			strings.NewReader(`{"configuration":{"compute_instance":{"catalog_item":{"id":"item-1"},"instance_type":{"name":"small"}}}}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		Expect(response.Code).To(Equal(http.StatusBadRequest))
		Expect(response.Body.String()).To(ContainSubstring("BILLING_NOT_CONFIGURED"))
		Expect(client.request.GetConfiguration().GetComputeInstance().HasAdditionalDisks()).To(BeFalse())
	})

	It("does not register a PricingQueries service in the public or private proto registries", func() {
		for _, name := range []protoreflect.FullName{"osac.public.v1.PricingQueries", "osac.private.v1.PricingQueries"} {
			_, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
			Expect(err).To(MatchError(protoregistry.NotFound), string(name))
		}
	})
})
