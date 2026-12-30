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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func publicPriceEstimateRequestContext(tenant string, universal bool) context.Context {
	ctx := database.TxManagerIntoContext(context.Background(), tm)
	tenants := collections.NewSet(tenant)
	if universal {
		tenants = auth.AllTenants
	}
	return auth.ContextWithSubject(ctx, &auth.Subject{User: "estimate-user", Tenant: tenant, Tenants: tenants})
}

func publicPriceEstimateRequest(tenant string, item *privatev1.ComputeInstanceCatalogItem) *publicv1.PriceEstimatesCreateRequest {
	return publicv1.PriceEstimatesCreateRequest_builder{
		TenantId: tenant,
		Configuration: publicv1.PriceEstimateConfiguration_builder{
			ComputeInstance: publicv1.ComputeInstancePriceEstimate_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId()}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

func seedEstimateBillingAssignment(tenant string) {
	GinkgoHelper()
	Expect(tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		account := seedTenantBillingAccount(seedCtx)
		seedTenantBillingInterval(seedCtx, tenant, account, "public-estimate", false)
		return nil
	})).To(Succeed())
}

// estimatePricedCatalogFields locks an instance type and boot size so an estimate reaches
// pricing and the billing-assignment checks.
func estimatePricedCatalogFields() *privatev1.ComputeInstanceCatalogItemFields {
	return privatev1.ComputeInstanceCatalogItemFields_builder{
		InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
			Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
		}.Build(),
		BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
			SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
		}.Build(),
	}.Build()
}

var _ = Describe("Public PriceEstimates server", func() {
	var (
		fake   *billingfake.Fake
		item   *privatev1.ComputeInstanceCatalogItem
		server *PriceEstimatesServer
	)

	BeforeEach(func() {
		Expect(ensurePriceEstimateTenant(estimateTenant)).To(Succeed())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateComputeProvider(
			[]billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123"}},
			[]billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}},
		)))
		var err error
		server, err = NewPriceEstimatesServer().
			SetLogger(logger).
			SetProvider(fake.Provider()).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())
		item = createEstimateCatalogItem(estimateTenant, true, estimatePricedCatalogFields())
	})

	It("scopes a tenant request to its authenticated tenant and returns an estimate", func() {
		seedEstimateBillingAssignment(estimateTenant)
		response, err := billingRPC(publicPriceEstimateRequestContext(estimateTenant, false), server.Create,
			publicPriceEstimateRequest("", item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetCurrencyCode()).To(Equal("USD"))
		Expect(response.GetObject().GetStatus()).To(Equal(publicv1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT))
	})

	It("requires Cloud Provider Admin preview to name an authorized target tenant", func() {
		response, err := billingRPC(publicPriceEstimateRequestContext("", true), server.Create,
			publicv1.PriceEstimatesCreateRequest_builder{}.Build())
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("does not let tenant callers select a different target tenant", func() {
		response, err := billingRPC(publicPriceEstimateRequestContext(estimateTenant, false), server.Create,
			publicPriceEstimateRequest("other-price-estimate-tenant", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("does not estimate a catalog item hidden from the tenant caller", func() {
		otherTenant := "other-price-estimate-tenant"
		Expect(ensurePriceEstimateTenant(otherTenant)).To(Succeed())
		foreignItem := createEstimateCatalogItem(otherTenant, true)
		response, err := billingRPC(publicPriceEstimateRequestContext(estimateTenant, false), server.Create,
			publicPriceEstimateRequest("", foreignItem))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("prices an explicitly zero provider rate as a current component", func() {
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "compute-service", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{
				{ID: "dim-1", Name: dimensionInstanceType},
				{ID: "boot-size", Name: dimensionBootDiskSize},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0"},
				{DimensionID: "boot-size", PriceMethod: "QUANTITY", UnitRate: "0",
					AttributeValues: []billing.AttributeValue{{Name: dimensionBootDiskSize, Value: "40"}}},
			}}},
		}}})
		var err error
		server, err = NewPriceEstimatesServer().
			SetLogger(logger).
			SetProvider(fake.Provider()).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())
		seedEstimateBillingAssignment(estimateTenant)
		response, err := billingRPC(publicPriceEstimateRequestContext(estimateTenant, false), server.Create,
			publicPriceEstimateRequest("", item))
		Expect(err).NotTo(HaveOccurred())
		estimate := response.GetObject()
		Expect(estimate.GetStatus()).To(Equal(publicv1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT))
		Expect(estimate.GetComponents()).To(HaveLen(2))
		Expect(estimate.GetComponents()[0].GetRateAmount()).To(Equal("0"))
		Expect(estimate.GetComponents()[0].GetHourlyAmount()).To(Equal("0"))
		Expect(estimate.GetComponents()[0].GetMonthlyAmount()).To(Equal("0"))
		Expect(estimate.GetComponents()[1].GetRateAmount()).To(Equal("0"))
		Expect(estimate.GetComponents()[1].GetHourlyAmount()).To(Equal("0"))
		Expect(estimate.GetComponents()[1].GetMonthlyAmount()).To(Equal("0"))
		Expect(estimate.GetHourlyAmount()).To(Equal("0"))
		Expect(estimate.GetMonthlyAmount()).To(Equal("0"))
	})

	It("rejects a tenant without a connected billing assignment before contacting the provider", func() {
		unassigned := "unassigned-price-estimate-tenant"
		Expect(ensurePriceEstimateTenant(unassigned)).To(Succeed())
		unassignedItem := createEstimateCatalogItem(unassigned, true, estimatePricedCatalogFields())
		response, err := billingRPC(publicPriceEstimateRequestContext(unassigned, false), server.Create,
			publicPriceEstimateRequest("", unassignedItem))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(priceEstimateReason(err)).To(Equal(billingAccountUnavailableReason))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("rejects a tenant whose assigned billing account is inactive before contacting the provider", func() {
		inactive := "inactive-price-estimate-tenant"
		Expect(ensurePriceEstimateTenant(inactive)).To(Succeed())
		inactiveItem := createEstimateCatalogItem(inactive, true, estimatePricedCatalogFields())
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account := seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, inactive, account, "inactive-estimate", false)
			_, err := tx.Exec(context.Background(),
				`update billing_accounts set data = jsonb_set(data, '{status,state}', '"BILLING_ACCOUNT_STATE_INACTIVE"') where id = $1`,
				account)
			return err
		})).To(Succeed())
		response, err := billingRPC(publicPriceEstimateRequestContext(inactive, false), server.Create,
			publicPriceEstimateRequest("", inactiveItem))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(priceEstimateReason(err)).To(Equal(billingAccountUnavailableReason))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("allows an authorized Cloud Provider Admin preview for an explicit tenant", func() {
		seedEstimateBillingAssignment(estimateTenant)
		response, err := billingRPC(publicPriceEstimateRequestContext("", true), server.Create,
			publicPriceEstimateRequest(estimateTenant, item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetCurrencyCode()).To(Equal("USD"))
	})
})
