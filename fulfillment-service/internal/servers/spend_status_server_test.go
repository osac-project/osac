/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.uber.org/mock/gomock"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// spendStatusProviderKey is the provider key of the scripted adapter. The server never interprets it; it only
// labels the read-outcome metric with it.
const spendStatusProviderKey = "test-provider"

// spendStatusAdapter serves one scripted spend status and one declared capability set. The server under test reads
// only these two methods, so the embedded nil interface would panic on any other call, which a test must not make.
type spendStatusAdapter struct {
	billing.Adapter
	capabilities []billing.Capability
	status       billing.SpendStatus
	err          error
	calls        int
}

// GetSpendStatus returns the scripted answer and counts the calls, so a spec can assert that a declared gap stops
// the read before the provider is asked.
func (a *spendStatusAdapter) GetSpendStatus(context.Context, billing.AccountRef) (billing.SpendStatus, error) {
	a.calls++
	return a.status, a.err
}

// Capabilities returns the scripted capability declaration.
func (a *spendStatusAdapter) Capabilities() []billing.Capability {
	return a.capabilities
}

var _ = Describe("Spend status", func() {
	// rpcContext carries the manager the transaction interceptor uses and the subject the authentication
	// interceptor normally adds. The suite's own read-only transaction stays out of these RPCs.
	rpcContext := func() context.Context {
		return auth.ContextWithSubject(database.TxManagerIntoContext(context.Background(), tm),
			&auth.Subject{User: "admin", Tenants: auth.AllTenants})
	}

	newTenant := func() string {
		id := "spend-" + uuid.New()
		_, err := testPool.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ($1, $1, $1, 'system', '{}')`, id)
		Expect(err).ToNot(HaveOccurred())
		return id
	}

	// seedAccount inserts a live billing account whose provider reference is its id, and returns that id.
	seedAccount := func() string {
		id := uuid.New()
		Expect(tm.Run(ctx, func(tx database.Tx) error {
			accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			if err != nil {
				return err
			}
			name, err := billingAccountName(id)
			if err != nil {
				return err
			}
			observed := privatev1.BillingAccountStatus_builder{
				ProviderKey:               spendStatusProviderKey,
				ProviderAccountReference:  id,
				State:                     mapBillingAccountState(string(billing.AccountActive)),
				StateObservationTimestamp: timestamppb.Now(),
			}.Build()
			_, err = accounts.Create().SetObject(privatev1.BillingAccount_builder{
				Id:       id,
				Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SystemTenant, Creator: "system"}.Build(),
				Spec:     &privatev1.BillingAccountSpec{},
				Status:   observed,
			}.Build()).Do(database.TxIntoContext(ctx, tx))
			return err
		})).To(Succeed())
		return id
	}

	// seedAssignment opens one active interval for the tenant on the account.
	seedAssignment := func(tenantID, accountID string) {
		Expect(tm.Run(ctx, func(tx database.Tx) error {
			assignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			if err != nil {
				return err
			}
			name, err := billingAccountName(accountID)
			if err != nil {
				return err
			}
			connected := privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED
			// The interval endpoint must be representable at microsecond precision, the database's resolution.
			observed := privatev1.TenantBillingAssignmentStatus_builder{
				ConnectionState:        connected,
				EffectiveFromTimestamp: timestamppb.New(time.Now().Add(-time.Hour).Truncate(time.Microsecond)),
			}.Build()
			_, err = assignments.Create().SetObject(privatev1.TenantBillingAssignment_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Name: "asg-" + tenantID, Tenant: tenantID, Creator: "system",
					Annotations: map[string]string{"osac.openshift.io/tenant": tenantID},
				}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: accountID, Name: name}.Build(),
				}.Build(),
				Status: observed,
			}.Build()).Do(database.TxIntoContext(ctx, tx))
			return err
		})).To(Succeed())
	}

	// tenantWithAccount creates the tenant, one billing account and its active assignment, and returns the tenant.
	tenantWithAccount := func() string {
		tenantID := newTenant()
		seedAssignment(tenantID, seedAccount())
		return tenantID
	}

	build := func(provider *billing.Provider, registerer prometheus.Registerer) *PrivateSpendStatusServer {
		server, err := NewPrivateSpendStatusServer().
			SetLogger(logger).
			SetProvider(provider).
			SetMetricsRegisterer(registerer).
			Build()
		Expect(err).ToNot(HaveOccurred())
		return server
	}

	// capableAdapter declares the spend-status capability, as a provider with wallet reads does.
	capableAdapter := func(read billing.SpendStatus) *spendStatusAdapter {
		return &spendStatusAdapter{
			capabilities: []billing.Capability{billing.CapabilityPricing, billing.CapabilitySpendStatus},
			status:       read,
		}
	}

	configured := func(adapter billing.Adapter) *billing.Provider {
		return billing.NewProvider(spendStatusProviderKey, adapter, nil)
	}

	// readStatus runs one private Get through the ordinary request transaction boundary.
	readStatus := func(ctx context.Context, server privatev1.SpendStatusesServer,
		request *privatev1.SpendStatusesGetRequest) (*privatev1.SpendStatus, error) {
		response, err := billingRPC(ctx, server.Get, request)
		if err != nil {
			return nil, err
		}
		return response.GetStatus(), nil
	}

	// expectUnknown asserts the parts every UNKNOWN answer shares: the state, its reason, the derived UNKNOWN
	// eligibility, and the absence of an amount. Unknown is never a zero balance.
	expectUnknown := func(ctx context.Context, server privatev1.SpendStatusesServer, tenant string,
		wantReason privatev1.SpendUnknownReason) *privatev1.SpendStatus {
		report, err := readStatus(ctx, server, privatev1.SpendStatusesGetRequest_builder{Tenant: tenant}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetStatus()).To(Equal(privatev1.SpendState_SPEND_STATE_UNKNOWN))
		Expect(report.GetUnknownReason()).To(Equal(wantReason))
		Expect(report.GetProvisioningEligibility()).To(
			Equal(privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN))
		Expect(report.GetBalance()).To(BeNil())
		Expect(report.GetTenant()).To(Equal(tenant))
		Expect(report.GetScope()).To(Equal(privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT))
		return report
	}

	reason := func(err error) string {
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(st.Details()).ToNot(BeEmpty())
		return st.Details()[0].(*errdetails.ErrorInfo).GetReason()
	}

	It("requires a logger and a provider", func() {
		_, err := NewPrivateSpendStatusServer().SetProvider(billing.NewProvider("", nil, nil)).Build()
		Expect(err).To(MatchError("logger is mandatory"))
		_, err = NewPrivateSpendStatusServer().SetLogger(logger).Build()
		Expect(err).To(MatchError("provider is mandatory"))
	})

	It("rejects an empty tenant and the built-in tenants", func() {
		server := build(configured(capableAdapter(billing.SpendStatus{})), nil)

		_, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		for _, tenant := range []string{auth.SharedTenant, auth.SystemTenant} {
			_, err = readStatus(rpcContext(), server,
				privatev1.SpendStatusesGetRequest_builder{Tenant: tenant}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound), tenant)
		}
	})

	It("reports a nonexistent tenant as missing", func() {
		server := build(configured(capableAdapter(billing.SpendStatus{})), nil)
		_, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: "no-such-" + uuid.New()}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
	})

	It("rejects project scope with a stable reason before resolving the tenant", func() {
		server := build(configured(capableAdapter(billing.SpendStatus{})), nil)
		_, err := readStatus(rpcContext(), server, privatev1.SpendStatusesGetRequest_builder{
			Tenant: "no-such-" + uuid.New(),
			Scope:  privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_PROJECT,
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(reason(err)).To(Equal(spendStatusProjectScopeUnsupportedReason))
	})

	It("rejects an unrecognized scope", func() {
		server := build(configured(capableAdapter(billing.SpendStatus{})), nil)
		_, err := readStatus(rpcContext(), server, privatev1.SpendStatusesGetRequest_builder{
			Tenant: newTenant(),
			Scope:  privatev1.SpendStatusScope(42),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})

	It("reports billing not configured without calling a provider", func() {
		server := build(billing.NewProvider("", nil, nil), nil)
		expectUnknown(rpcContext(), server, newTenant(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED)
	})

	It("reports a provider that could not be built as unavailable", func() {
		provider := billing.NewProvider(spendStatusProviderKey, nil, errors.New("unreadable credential"))
		server := build(provider, nil)
		expectUnknown(rpcContext(), server, newTenant(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE)
	})

	It("reports the absence of an active assignment without calling the provider", func() {
		adapter := capableAdapter(billing.SpendStatus{})
		server := build(configured(adapter), nil)
		expectUnknown(rpcContext(), server, newTenant(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT)
		Expect(adapter.calls).To(Equal(0))
	})

	It("reports an absent capability as unsupported without calling the provider", func() {
		adapter := &spendStatusAdapter{capabilities: []billing.Capability{billing.CapabilityPricing}}
		server := build(configured(adapter), nil)
		expectUnknown(rpcContext(), server, tenantWithAccount(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED)
		Expect(adapter.calls).To(Equal(0))
	})

	It("reports a classified unsupported failure as unsupported", func() {
		adapter := capableAdapter(billing.SpendStatus{})
		adapter.err = billing.NewError(billing.ReasonUnsupported, "GetSpendStatus", false, 0)
		server := build(configured(adapter), nil)
		expectUnknown(rpcContext(), server, tenantWithAccount(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED)
		Expect(adapter.calls).To(Equal(1))
	})

	It("reports a provider failure as unavailable without exposing the cause", func() {
		adapter := capableAdapter(billing.SpendStatus{})
		adapter.err = billing.NewError(billing.ReasonTimeout, "GetSpendStatus", true, 0)
		server := build(configured(adapter), nil)
		report := expectUnknown(rpcContext(), server, tenantWithAccount(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE)
		Expect(report.GetRetrievedAt()).To(BeNil())
		Expect(report.GetStaleness()).To(BeNil())
	})

	It("reports a provider answer without a retrieval time as unavailable", func() {
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "10.00", Currency: "USD"},
			State:       billing.SpendStateFunded,
		})
		server := build(configured(adapter), nil)
		expectUnknown(rpcContext(), server, tenantWithAccount(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE)
	})

	It("reports a provider-reported unknown as unknown, not as a zero balance", func() {
		retrievedAt := time.Now().Add(-time.Second)
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			State:       billing.SpendStateUnknown,
			RetrievedAt: retrievedAt,
		})
		server := build(configured(adapter), nil)
		report := expectUnknown(rpcContext(), server, tenantWithAccount(),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_REPORTED)
		Expect(report.GetFundingMode()).To(
			Equal(privatev1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET))
		Expect(report.GetRetrievedAt().AsTime()).To(BeTemporally("==", retrievedAt))
	})

	It("maps a funded wallet and marks the provider percentage", func() {
		retrievedAt := time.Now().Add(-2 * time.Second)
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode:         billing.FundingModePrepaidWallet,
			Balance:             billing.SpendAmount{Amount: "42.50", Currency: "USD"},
			Ceiling:             billing.SpendAmount{Amount: "100.00", Currency: "USD"},
			RemainingPercentage: "42.5",
			State:               billing.SpendStateFunded,
			RetrievedAt:         retrievedAt,
		})
		server := build(configured(adapter), nil)
		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetStatus()).To(Equal(privatev1.SpendState_SPEND_STATE_FUNDED))
		Expect(report.GetUnknownReason()).To(
			Equal(privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED))
		Expect(report.GetProvisioningEligibility()).To(
			Equal(privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE))
		Expect(report.GetFundingMode()).To(
			Equal(privatev1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET))
		Expect(report.GetBalance().GetAmount()).To(Equal("42.50"))
		Expect(report.GetBalance().GetCurrency()).To(Equal("USD"))
		Expect(report.GetCeiling().GetAmount()).To(Equal("100.00"))
		Expect(report.GetRemainingPercentage()).To(Equal("42.5"))
		Expect(report.GetRemainingPercentageSource()).To(
			Equal(privatev1.SpendValueSource_SPEND_VALUE_SOURCE_PROVIDER))
		Expect(report.GetRetrievedAt().AsTime()).To(BeTemporally("==", retrievedAt))
		Expect(report.GetStaleness().AsDuration()).To(BeNumerically(">=", 2*time.Second))
	})

	It("derives the percentage from balance and ceiling and marks it derived", func() {
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "25", Currency: "USD"},
			Ceiling:     billing.SpendAmount{Amount: "200", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: time.Now(),
		})
		server := build(configured(adapter), nil)
		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetRemainingPercentage()).To(Equal("12.5"))
		Expect(report.GetRemainingPercentageSource()).To(
			Equal(privatev1.SpendValueSource_SPEND_VALUE_SOURCE_DERIVED))
	})

	It("omits the percentage when there is no ceiling", func() {
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePostpaidBudget,
			Balance:     billing.SpendAmount{Amount: "25", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: time.Now(),
		})
		server := build(configured(adapter), nil)
		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetRemainingPercentage()).To(BeEmpty())
		Expect(report.GetRemainingPercentageSource()).To(
			Equal(privatev1.SpendValueSource_SPEND_VALUE_SOURCE_UNSPECIFIED))
		Expect(report.GetCeiling()).To(BeNil())
	})

	DescribeTable("maps the provider-reported state and its eligibility",
		func(state billing.SpendState, wantState privatev1.SpendState,
			wantEligibility privatev1.SpendProvisioningEligibility) {
			adapter := capableAdapter(billing.SpendStatus{
				FundingMode: billing.FundingModePrepaidWallet,
				Balance:     billing.SpendAmount{Amount: "0", Currency: "USD"},
				State:       state,
				RetrievedAt: time.Now(),
			})
			server := build(configured(adapter), nil)
			report, err := readStatus(rpcContext(), server,
				privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(report.GetStatus()).To(Equal(wantState))
			Expect(report.GetProvisioningEligibility()).To(Equal(wantEligibility))
		},
		Entry("funded", billing.SpendStateFunded,
			privatev1.SpendState_SPEND_STATE_FUNDED,
			privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE),
		Entry("low", billing.SpendStateLow,
			privatev1.SpendState_SPEND_STATE_LOW,
			privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE),
		Entry("depleted", billing.SpendStateDepleted,
			privatev1.SpendState_SPEND_STATE_DEPLETED,
			privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE),
	)

	It("counts each read outcome", func() {
		registry := prometheus.NewRegistry()
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "10.00", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: time.Now(),
		})
		server := build(configured(adapter), registry)

		_, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(testutil.ToFloat64(
			server.metrics.reads.WithLabelValues(spendStatusProviderKey, spendStatusOutcomeFunded),
		)).To(Equal(1.0))
	})

	Describe("public server", func() {
		buildPublic := func(tenancyLogic auth.TenancyLogic,
			adapter billing.Adapter) *SpendStatusServer {
			server, err := NewSpendStatusServer().
				SetLogger(logger).
				SetTenancyLogic(tenancyLogic).
				SetProvider(configured(adapter)).
				Build()
			Expect(err).ToNot(HaveOccurred())
			return server
		}

		It("requires a logger, a tenancy logic and a provider", func() {
			_, err := NewSpendStatusServer().
				SetTenancyLogic(tenancy).
				SetProvider(billing.NewProvider("", nil, nil)).Build()
			Expect(err).To(MatchError("logger is mandatory"))
			_, err = NewSpendStatusServer().
				SetLogger(logger).
				SetProvider(billing.NewProvider("", nil, nil)).Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			_, err = NewSpendStatusServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).Build()
			Expect(err).To(MatchError("provider is mandatory"))
		})

		It("rejects an empty tenant", func() {
			server := buildPublic(tenancy, capableAdapter(billing.SpendStatus{}))
			_, err := billingRPC(rpcContext(), server.Get,
				publicv1.SpendStatusesGetRequest_builder{}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("reports a tenant the caller cannot see as missing", func() {
			visibility, err := auth.NewVisibility().
				AddVisibleTenants(testTenant).
				SetTotalProjectVisibility(testTenant).
				Build()
			Expect(err).ToNot(HaveOccurred())
			restricted := auth.NewMockTenancyLogic(ctrl)
			restricted.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
			server := buildPublic(restricted, capableAdapter(billing.SpendStatus{}))

			_, err = billingRPC(rpcContext(), server.Get, publicv1.SpendStatusesGetRequest_builder{
				Tenant: "another-" + uuid.New(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("maps a visible tenant's private report to the public shape", func() {
			retrievedAt := time.Now()
			adapter := capableAdapter(billing.SpendStatus{
				FundingMode: billing.FundingModePrepaidWallet,
				Balance:     billing.SpendAmount{Amount: "30.00", Currency: "USD"},
				Ceiling:     billing.SpendAmount{Amount: "60.00", Currency: "USD"},
				State:       billing.SpendStateLow,
				RetrievedAt: retrievedAt,
			})
			server := buildPublic(tenancy, adapter)
			tenantID := tenantWithAccount()

			response, err := billingRPC(rpcContext(), server.Get,
				publicv1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
			Expect(err).ToNot(HaveOccurred())
			report := response.GetStatus()
			Expect(report.GetTenant()).To(Equal(tenantID))
			Expect(report.GetStatus()).To(Equal(publicv1.SpendState_SPEND_STATE_LOW))
			Expect(report.GetBalance().GetAmount()).To(Equal("30.00"))
			Expect(report.GetRemainingPercentage()).To(Equal("50"))
			Expect(report.GetRemainingPercentageSource()).To(
				Equal(publicv1.SpendValueSource_SPEND_VALUE_SOURCE_DERIVED))
			Expect(report.GetRetrievedAt().AsTime()).To(BeTemporally("==", retrievedAt))
		})

		It("propagates the project scope rejection", func() {
			server := buildPublic(tenancy, capableAdapter(billing.SpendStatus{}))
			_, err := billingRPC(rpcContext(), server.Get, publicv1.SpendStatusesGetRequest_builder{
				Tenant: "no-such-" + uuid.New(),
				Scope:  publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_PROJECT,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(reason(err)).To(Equal(spendStatusProjectScopeUnsupportedReason))
		})
	})
})
