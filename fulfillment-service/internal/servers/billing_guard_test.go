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
	"bytes"
	"context"
	"log/slog"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// tenantEligibilityFake scripts one compute_instance rate card in USD so an eligible tenant gets rows and pricing.
func tenantEligibilityFake() *billingfake.Fake {
	return billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
		ID: "provider-service-id", Name: "compute_instance",
		Attributes: []billing.PriceableAttribute{{ID: "provider-dimension-id", Name: "instance_type"}},
		Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{{
			DimensionID: "provider-dimension-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
			AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}},
		}}}},
	}}})
}

func billingErrorReason(err error) string {
	st, ok := status.FromError(err)
	Expect(ok).To(BeTrue())
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

var _ = Describe("Billing account eligibility for tenant-scoped reads", func() {
	DescribeTable("applies one eligibility rule to rate-card lookups and catalog pricing",
		func(setup func() (string, collections.Set[string]), eligible bool, reason string) {
			tenantID, tenants := setup()
			callCtx := auth.ContextWithSubject(ctx, &auth.Subject{User: "eligibility-test", Tenant: tenantID, Tenants: tenants})
			itemID := seedSharedComputeCatalogPricingItem(ctx)
			fake := tenantEligibilityFake()
			rateCards, err := NewPrivateProviderRateCardItemsServer().SetLogger(logger).SetProvider(fake.Provider()).
				SetTenancyLogic(tenancy).SetMetricsRegisterer(prometheus.NewRegistry()).Build()
			Expect(err).ToNot(HaveOccurred())
			catalog, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
			Expect(err).ToNot(HaveOccurred())

			rows, rowsErr := withCatalogPricingCaller(callCtx, func(requestCtx context.Context) (
				*privatev1.ProviderRateCardItemsListResponse, error) {
				return rateCards.List(requestCtx, privatev1.ProviderRateCardItemsListRequest_builder{
					Service: proto.String("compute_instance"), CurrencyCode: proto.String("USD"),
					TenantId: proto.String(tenantID),
				}.Build())
			})
			got, err := withCatalogPricingCaller(callCtx, func(requestCtx context.Context) (
				*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
				return catalog.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: itemID}.Build())
			})
			Expect(err).ToNot(HaveOccurred())
			pricing := got.GetObject().GetPricing()

			if eligible {
				Expect(rowsErr).ToNot(HaveOccurred())
				Expect(rows.GetItems()).ToNot(BeEmpty())
				Expect(pricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
				return
			}
			Expect(status.Code(rowsErr)).To(Equal(codes.FailedPrecondition))
			Expect(billingErrorReason(rowsErr)).To(Equal(reason))
			Expect(pricing).To(BeNil())
			Expect(fake.Calls()).To(BeEmpty())
		},
		Entry("a CONNECTED assignment to an active account", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			seedCatalogPricingAssignment(ctx, tenantID, seedCatalogPricingAccount(ctx, "provider-acct-eligible", "USD",
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE))
			return tenantID, auth.AllTenants
		}, true, ""),
		Entry("no assignment", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			seedCatalogPricingTenant(ctx, tenantID)
			return tenantID, auth.AllTenants
		}, false, billingAccountUnavailableReason),
		Entry("a PENDING assignment", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			seedCatalogPricingTenant(ctx, tenantID)
			seedCatalogPricingAssignmentWithState(ctx, tenantID, seedCatalogPricingAccount(ctx, "provider-acct-pending", "USD",
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE),
				privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING)
			return tenantID, auth.AllTenants
		}, false, billingAccountUnavailableReason),
		Entry("an inactive linked account", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			seedCatalogPricingAssignment(ctx, tenantID, seedCatalogPricingAccount(ctx, "provider-acct-inactive", "USD",
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_INACTIVE))
			return tenantID, auth.AllTenants
		}, false, tbaAccountInactiveReason),
		Entry("a soft-deleted linked account", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			deleted := createCatalogPricingAccount(ctx, "provider-acct-deleted", "USD",
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE, []string{"osac.openshift.io/test-hold"})
			seedCatalogPricingAssignment(ctx, tenantID, deleted)
			accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).
				SetTableName("billing_accounts").SetTenancyLogic(billingAccountsTenancy{}).Build()
			Expect(err).ToNot(HaveOccurred())
			admin := auth.ContextWithSubject(ctx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
			_, err = accounts.Delete().SetId(deleted).Do(admin)
			Expect(err).ToNot(HaveOccurred())
			return tenantID, auth.AllTenants
		}, false, billingAccountUnavailableReason),
		Entry("a tenant outside the caller's scope", func() (string, collections.Set[string]) {
			tenantID := uuid.NewString()
			seedCatalogPricingAssignment(ctx, tenantID, seedCatalogPricingAccount(ctx, "provider-acct-scoped", "USD",
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE))
			return tenantID, collections.NewSet(auth.SharedTenant, uuid.NewString())
		}, false, billingAccountUnavailableReason),
	)

	It("reports a storage failure as Internal for rate cards and omits pricing for catalog, logging the cause", func() {
		tenantID := uuid.NewString()
		// Without a transaction in the context the tenant-account read fails before any provider call.
		noTransaction := auth.ContextWithSubject(context.Background(),
			&auth.Subject{User: "eligibility-test", Tenant: tenantID, Tenants: auth.AllTenants})
		fake := tenantEligibilityFake()
		rateCards, err := NewPrivateProviderRateCardItemsServer().SetLogger(logger).SetProvider(fake.Provider()).
			SetTenancyLogic(tenancy).SetMetricsRegisterer(prometheus.NewRegistry()).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = rateCards.List(noTransaction, privatev1.ProviderRateCardItemsListRequest_builder{
			Service: proto.String("compute_instance"), CurrencyCode: proto.String("USD"),
			TenantId: proto.String(tenantID),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.Internal))
		Expect(status.Convert(err).Message()).ToNot(ContainSubstring("transaction"))

		var logs bytes.Buffer
		catalogPricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{})
		Expect(err).ToNot(HaveOccurred())
		catalogPricing, err := NewCatalogPricing().SetLogger(slog.New(slog.NewTextHandler(&logs, nil))).
			SetProvider(fake.Provider()).SetCatalogPricer(catalogPricer).Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(catalogPricing.resolver.prepare(noTransaction)).To(BeNil())
		Expect(logs.String()).To(ContainSubstring("Failed to resolve tenant billing account for catalog pricing"))
		Expect(fake.Calls()).To(BeEmpty())
	})
})
