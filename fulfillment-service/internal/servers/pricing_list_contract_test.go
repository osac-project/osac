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
	"buf.build/go/protovalidate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Pricing list proto contract", func() {
	check := func(message proto.Message, valid bool) {
		err := protovalidate.Validate(message)
		if valid {
			Expect(err).ToNot(HaveOccurred())
		} else {
			Expect(err).To(HaveOccurred())
		}
	}

	DescribeTable("treats an omitted or empty currency filter as every current currency",
		func(currency *string, valid bool) {
			request := privatev1.ProviderRateCardItemsListRequest_builder{CurrencyCode: currency}.Build()
			check(request, valid)
			if currency != nil {
				Expect(request.GetCurrencyCode()).To(Equal(*currency))
			}
		},
		Entry("omitted", nil, true),
		Entry("empty", proto.String(""), true),
		Entry("one character", proto.String("X"), true),
		Entry("short", proto.String("US"), true),
		Entry("long", proto.String("USDX"), true),
		Entry("provider currency name", proto.String("US Dollar"), true),
		Entry("three characters", proto.String("USD"), true),
		Entry("lowercase is not prohibited", proto.String("usd"), true),
		Entry("mixed case is not normalized", proto.String("uSd"), true),
		Entry("no OSAC allowlist", proto.String("XYZ"), true),
		Entry("no OSAC character policy", proto.String("12!"), true),
		Entry("no trimming", proto.String(" USD "), true),
	)

	DescribeTable("validates pagination without prohibiting clamped offsets",
		func(offset int32, limit *int32, valid bool) {
			check(privatev1.CatalogPricingInputsListRequest_builder{
				Offset: proto.Int32(offset), Limit: limit,
			}.Build(), valid)
			check(privatev1.ProviderRateCardItemsListRequest_builder{
				Offset: proto.Int32(offset), Limit: limit, CurrencyCode: proto.String("USD"),
			}.Build(), valid)
		},
		Entry("omitted limit", int32(0), nil, true),
		Entry("count-only", int32(0), proto.Int32(0), true),
		Entry("negative limit", int32(0), proto.Int32(-1), false),
		Entry("negative offset intentionally clamps", int32(-1), proto.Int32(1), true),
		Entry("large limit intentionally caps", int32(0), proto.Int32(2147483647), true),
	)

	DescribeTable("validates provider response fields and enum values",
		func(service, currency, dimension string, operator privatev1.BillingRateMatchOperator, valid bool) {
			value := ""
			if operator == privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_EQUALS {
				value = "small"
			}
			response := privatev1.ProviderRateCardItemsListResponse_builder{
				Items: []*privatev1.ProviderRateCardItem{privatev1.ProviderRateCardItem_builder{
					Service: service, CurrencyCode: currency, Dimension: "compute_rate",
					ResourceConditions: []*privatev1.ProviderRateCardItemResourceCondition{
						privatev1.ProviderRateCardItemResourceCondition_builder{
							Dimension: dimension, Operator: operator, Value: value,
						}.Build(),
					},
					// Neither an ANY value nor the provider's unit has a nonempty/known-unit requirement.
					Rate: privatev1.ProviderRateCardItemRate_builder{Amount: "1", Unit: "provider-unit"}.Build(),
				}.Build()},
			}.Build()
			check(response, valid)
			Expect(response.GetItems()[0].GetCurrencyCode()).To(Equal(currency))
		},
		Entry("ANY permits empty value", "compute_instance", "USD", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("EQUALS is a supported operator", "compute_instance", "USD", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_EQUALS, true),
		Entry("missing service", "", "USD", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, false),
		Entry("missing condition dimension", "compute_instance", "USD", "",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, false),
		Entry("missing currency", "compute_instance", "", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, false),
		Entry("one-character currency", "compute_instance", "X", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("short currency", "compute_instance", "US", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("long currency", "compute_instance", "USDX", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("provider currency name", "compute_instance", "US Dollar", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("mixed case is not normalized", "compute_instance", "uSd", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("no trimming", "compute_instance", " USD ", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("no OSAC allowlist", "compute_instance", "XYZ", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("no OSAC character policy", "compute_instance", "12!", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_ANY, true),
		Entry("unspecified operator", "compute_instance", "USD", "instance_type",
			privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_UNSPECIFIED, false),
		Entry("undefined operator", "compute_instance", "USD", "instance_type",
			privatev1.BillingRateMatchOperator(99), false),
	)

	DescribeTable("requires a priced dimension even when the provider row has no conditions",
		func(dimension string, valid bool) {
			check(privatev1.ProviderRateCardItem_builder{
				Service: "compute_instance", CurrencyCode: "USD", Dimension: dimension,
			}.Build(), valid)
		},
		Entry("empty priced dimension is invalid", "", false),
		Entry("named priced dimension is valid without conditions", "compute_rate", true),
	)

	DescribeTable("validates catalog response names while allowing empty open values",
		func(service, dimension string, valid bool) {
			check(privatev1.CatalogPricingInputsListResponse_builder{
				Items: []*privatev1.CatalogPricingInput{privatev1.CatalogPricingInput_builder{
					Service: service, Dimension: dimension, AcceptsAnyValue: true,
				}.Build()},
			}.Build(), valid)
		},
		Entry("empty value is valid", "compute_instance", "instance_type", true),
		Entry("missing service", "", "instance_type", false),
		Entry("missing dimension", "compute_instance", "", false),
	)
})
