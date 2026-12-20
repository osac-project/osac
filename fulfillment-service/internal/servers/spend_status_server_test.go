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
	// refs records the account reference of every provider read, so a spec can assert which key the server used
	// to address the wallet.
	refs []billing.AccountRef
	// duringRead runs inside the provider read, before the answer, so a spec can change the world while the
	// provider is answering.
	duringRead func()
}

// GetSpendStatus returns the scripted answer and records the call and its account reference, so a spec can assert
// that a declared gap stops the read before the provider is asked and that the read names the provider's account.
// It respects the caller's deadline, the way a real provider client does.
func (a *spendStatusAdapter) GetSpendStatus(ctx context.Context, ref billing.AccountRef) (billing.SpendStatus, error) {
	a.calls++
	a.refs = append(a.refs, ref)
	if a.duringRead != nil {
		a.duringRead()
	}
	if err := ctx.Err(); err != nil {
		return billing.SpendStatus{}, err
	}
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

	// insertAccount creates one live billing account with the given OSAC id and provider-native reference.
	insertAccount := func(id, reference string) {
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
				ProviderAccountReference:  reference,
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
	}

	// seedAccountWithReference inserts a live billing account whose OSAC id and provider-native reference differ,
	// the way production does: the id names the account here, the reference names the wallet at the provider. It
	// returns the OSAC id.
	seedAccountWithReference := func(reference string) string {
		id := uuid.New()
		insertAccount(id, reference)
		return id
	}

	// seedAccount inserts a live billing account whose provider reference is its id, and returns that id.
	seedAccount := func() string {
		id := uuid.New()
		insertAccount(id, id)
		return id
	}

	// seedInterval opens one assignment interval for the tenant on the account, in the given connection state. A
	// non-nil closedAt is the interval's end; absence means it is the tenant's current interval.
	seedInterval := func(tenantID, accountID string,
		connectionState privatev1.TenantBillingAssignmentConnectionState,
		closedAt *timestamppb.Timestamp) {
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
			// The interval endpoint must be representable at microsecond precision, the database's resolution.
			observed := privatev1.TenantBillingAssignmentStatus_builder{
				ConnectionState:        connectionState,
				EffectiveFromTimestamp: timestamppb.New(time.Now().Add(-time.Hour).Truncate(time.Microsecond)),
				EffectiveToTimestamp:   closedAt,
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

	// seedAssignment opens one current, connected interval for the tenant on the account.
	seedAssignment := func(tenantID, accountID string) {
		seedInterval(tenantID, accountID,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED,
			nil)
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
		Expect(report.GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_UNKNOWN))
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

	It("ignores a closed assignment interval", func() {
		adapter := capableAdapter(billing.SpendStatus{})
		server := build(configured(adapter), nil)
		tenantID := newTenant()
		// A closed interval is history: its account released, so the tenant has no wallet to read.
		seedInterval(tenantID, seedAccount(),
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED,
			timestamppb.New(time.Now().Add(-time.Minute).Truncate(time.Microsecond)))
		expectUnknown(rpcContext(), server, tenantID,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT)
		Expect(adapter.calls).To(Equal(0))
	})

	It("resolves the account of a PENDING current interval", func() {
		const providerReference = "m360-account-pending"
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "5.00", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: time.Now(),
		})
		server := build(configured(adapter), nil)
		tenantID := newTenant()
		// PENDING means assignment-time correlation remediation is incomplete. The interval is still the tenant's
		// current one, so it is the wallet the tenant spends from; the read selects intervals, not connection
		// states, and must not turn a remediation flag into a missing wallet.
		seedInterval(tenantID, seedAccountWithReference(providerReference),
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING, nil)

		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_FUNDED))
		Expect(adapter.refs).To(HaveLen(1))
		Expect(adapter.refs[0].ID()).To(Equal(providerReference))
	})

	It("reads the wallet at the billing account's provider-native reference", func() {
		// The provider-native reference names the wallet; the OSAC account id names the row here. They differ in
		// production, so a read addressed with the id would find no wallet and report every tenant unavailable.
		const providerReference = "m360-account-0001"
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "5.00", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: time.Now(),
		})
		server := build(configured(adapter), nil)
		tenantID := newTenant()
		accountID := seedAccountWithReference(providerReference)
		Expect(accountID).ToNot(Equal(providerReference))
		seedAssignment(tenantID, accountID)

		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_FUNDED))
		Expect(adapter.refs).To(HaveLen(1))
		Expect(adapter.refs[0].ID()).To(Equal(providerReference))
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
		Expect(report.GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_FUNDED))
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

	It("reports a provider retrieval time ahead of the response as zero staleness", func() {
		// A provider clock ahead of OSAC's would otherwise yield a negative age, which no caller can act on and
		// which the proto's "age of the answer" cannot express.
		retrievedAt := time.Now().Add(time.Minute)
		adapter := capableAdapter(billing.SpendStatus{
			FundingMode: billing.FundingModePrepaidWallet,
			Balance:     billing.SpendAmount{Amount: "42.50", Currency: "USD"},
			State:       billing.SpendStateFunded,
			RetrievedAt: retrievedAt,
		})
		server := build(configured(adapter), nil)
		report, err := readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: tenantWithAccount()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(report.GetRetrievedAt().AsTime()).To(BeTemporally("==", retrievedAt))
		Expect(report.GetStaleness().AsDuration()).To(Equal(time.Duration(0)))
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
			Expect(report.GetState()).To(Equal(wantState))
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

	// metricReport builds the smallest report spendStatusOutcome reads: a state and, for UNKNOWN, its reason.
	metricReport := func(state privatev1.SpendState, reason privatev1.SpendUnknownReason) *privatev1.SpendStatus {
		return privatev1.SpendStatus_builder{State: state, UnknownReason: reason}.Build()
	}

	DescribeTable("classifies each read for the outcome metric",
		func(report *privatev1.SpendStatus, want string) {
			Expect(spendStatusOutcome(report)).To(Equal(want))
		},
		Entry("funded", metricReport(privatev1.SpendState_SPEND_STATE_FUNDED,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), spendStatusOutcomeFunded),
		Entry("low", metricReport(privatev1.SpendState_SPEND_STATE_LOW,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), spendStatusOutcomeLow),
		Entry("depleted", metricReport(privatev1.SpendState_SPEND_STATE_DEPLETED,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), spendStatusOutcomeDepleted),
		Entry("unknown, not configured", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED), spendStatusOutcomeUnknownNotConfigured),
		Entry("unknown, no active assignment", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT),
			spendStatusOutcomeUnknownNoAssignment),
		Entry("unknown, unsupported", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED), spendStatusOutcomeUnknownUnsupported),
		Entry("unknown, provider unavailable", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE),
			spendStatusOutcomeUnknownProviderUnavailable),
		Entry("unknown, provider reported", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_REPORTED),
			spendStatusOutcomeUnknownProviderReported),
		// An UNKNOWN report with no classified reason is counted as plain UNKNOWN rather than attributed to any
		// reason bucket, so the reason labels keep their meaning even if a future path forgets to set one.
		Entry("unknown without a reason", metricReport(privatev1.SpendState_SPEND_STATE_UNKNOWN,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), spendStatusOutcomeUnknown),
		// A state outside the enum is not a provider answer either, and must never land in a reason bucket.
		Entry("a state outside the enum", metricReport(privatev1.SpendState(42),
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), spendStatusOutcomeUnknown),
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

		// An UNKNOWN answer keeps its reason in the label, so a tenant with no assignment is counted apart from a
		// provider failure — the capability-gap-versus-outage distinction the label set exists for.
		_, err = readStatus(rpcContext(), server,
			privatev1.SpendStatusesGetRequest_builder{Tenant: newTenant()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(testutil.ToFloat64(server.metrics.reads.WithLabelValues(
			spendStatusProviderKey, spendStatusOutcomeUnknownNoAssignment))).To(Equal(1.0))
		Expect(testutil.ToFloat64(server.metrics.reads.WithLabelValues(
			spendStatusProviderKey, spendStatusOutcomeUnknownProviderUnavailable))).To(Equal(0.0))
	})

	Describe("public server", func() {
		buildPublic := func(tenancyLogic auth.TenancyLogic, adapter billing.Adapter,
			registerer prometheus.Registerer) *SpendStatusServer {
			server, err := NewSpendStatusServer().
				SetLogger(logger).
				SetTenancyLogic(tenancyLogic).
				SetProvider(configured(adapter)).
				SetMetricsRegisterer(registerer).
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
			server := buildPublic(tenancy, capableAdapter(billing.SpendStatus{}), nil)
			_, err := billingRPC(rpcContext(), server.Get,
				publicv1.SpendStatusesGetRequest_builder{}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("reports an existing tenant the caller cannot see as missing without reading the provider", func() {
			registry := prometheus.NewRegistry()
			adapter := capableAdapter(billing.SpendStatus{
				FundingMode: billing.FundingModePrepaidWallet,
				Balance:     billing.SpendAmount{Amount: "999.00", Currency: "USD"},
				State:       billing.SpendStateFunded,
				RetrievedAt: time.Now(),
			})
			visibility, err := auth.NewVisibility().
				AddVisibleTenants(testTenant).
				SetTotalProjectVisibility(testTenant).
				Build()
			Expect(err).ToNot(HaveOccurred())
			restricted := auth.NewMockTenancyLogic(ctrl)
			restricted.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
			server := buildPublic(restricted, adapter, registry)

			// The invisible tenant exists and holds a wallet, so a visibility check made after delegating would
			// leak its balance to the caller, read the provider and count an outcome. The boundary must answer
			// NotFound first.
			invisible := tenantWithAccount()
			_, err = billingRPC(rpcContext(), server.Get, publicv1.SpendStatusesGetRequest_builder{
				Tenant: invisible,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			Expect(adapter.calls).To(Equal(0),
				"the private delegate must not read the provider for a tenant the caller cannot see")
			families, err := registry.Gather()
			Expect(err).ToNot(HaveOccurred())
			for _, family := range families {
				Expect(family.GetName()).ToNot(Equal(spendStatusReadsMetricName),
					"the private delegate must not count a read for a tenant the caller cannot see")
			}
		})

		It("maps a visible tenant's private report to the public shape", func() {
			retrievedAt := time.Now().Add(-1500 * time.Millisecond)
			adapter := capableAdapter(billing.SpendStatus{
				FundingMode: billing.FundingModePrepaidWallet,
				Balance:     billing.SpendAmount{Amount: "30.00", Currency: "USD"},
				Ceiling:     billing.SpendAmount{Amount: "60.00", Currency: "USD"},
				State:       billing.SpendStateLow,
				RetrievedAt: retrievedAt,
			})
			server := buildPublic(tenancy, adapter, nil)
			tenantID := tenantWithAccount()

			response, err := billingRPC(rpcContext(), server.Get,
				publicv1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
			Expect(err).ToNot(HaveOccurred())
			report := response.GetStatus()
			// Every field of the response shape, so the reflection-based private-to-public copy cannot silently
			// drop one.
			Expect(report.GetScope()).To(Equal(publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT))
			Expect(report.GetTenant()).To(Equal(tenantID))
			Expect(report.GetFundingMode()).To(
				Equal(publicv1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET))
			Expect(report.GetBalance().GetAmount()).To(Equal("30.00"))
			Expect(report.GetBalance().GetCurrency()).To(Equal("USD"))
			Expect(report.GetCeiling().GetAmount()).To(Equal("60.00"))
			Expect(report.GetCeiling().GetCurrency()).To(Equal("USD"))
			Expect(report.GetRemainingPercentage()).To(Equal("50"))
			Expect(report.GetRemainingPercentageSource()).To(
				Equal(publicv1.SpendValueSource_SPEND_VALUE_SOURCE_DERIVED))
			Expect(report.GetState()).To(Equal(publicv1.SpendState_SPEND_STATE_LOW))
			Expect(report.GetUnknownReason()).To(
				Equal(publicv1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED))
			Expect(report.GetProvisioningEligibility()).To(
				Equal(publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE))
			Expect(report.GetRetrievedAt().AsTime()).To(BeTemporally("==", retrievedAt))
			Expect(report.GetStaleness().AsDuration()).To(BeNumerically(">=", 1500*time.Millisecond))
		})

		It("propagates the project scope rejection", func() {
			server := buildPublic(tenancy, capableAdapter(billing.SpendStatus{}), nil)
			_, err := billingRPC(rpcContext(), server.Get, publicv1.SpendStatusesGetRequest_builder{
				Tenant: "no-such-" + uuid.New(),
				Scope:  publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_PROJECT,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(reason(err)).To(Equal(spendStatusProjectScopeUnsupportedReason))
		})
	})

	Describe("post-read recheck", func() {
		// duringReadAdapter answers the wallet read after running duringRead, so a spec can change the
		// world while the provider is answering: the interleaving a reassignment or a tenant deletion
		// produces, and the one the recheck guards.
		duringReadAdapter := func(duringRead func()) billing.Adapter {
			return &spendStatusAdapter{
				capabilities: []billing.Capability{billing.CapabilityPricing, billing.CapabilitySpendStatus},
				status: billing.SpendStatus{
					FundingMode: billing.FundingModePrepaidWallet,
					Balance:     billing.SpendAmount{Amount: "10", Currency: "USD"},
					State:       billing.SpendStateFunded,
					RetrievedAt: time.Now().UTC(),
				},
				duringRead: duringRead,
			}
		}

		It("aborts with the retry reason when the active assignment closes while the provider answers",
			func() {
				tenantID := tenantWithAccount()
				var assignmentID string
				Expect(testPool.QueryRow(ctx,
					`select id from tenant_billing_assignments where tenant = $1`,
					tenantID).Scan(&assignmentID)).To(Succeed())

				adapter := duringReadAdapter(func() {
					// A second client closes the interval on its own connection while this read's
					// provider call is in flight.
					closed, err := testPool.Exec(ctx,
						`update tenant_billing_assignments
						set data = jsonb_set(data, '{status,effective_to_timestamp}',
							to_jsonb(to_char(now() + interval '1 hour', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')))
						where id = $1`, assignmentID)
					Expect(err).NotTo(HaveOccurred())
					Expect(closed.RowsAffected()).To(Equal(int64(1)))
				})
				_, err := billingRPC(rpcContext(), build(configured(adapter), nil).Get,
					privatev1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
				Expect(status.Code(err)).To(Equal(codes.Aborted))
				Expect(reason(err)).To(Equal(billingOperationRetryReason))
			})

		It("answers when the assignment is unchanged after the provider read", func() {
			tenantID := tenantWithAccount()
			response, err := billingRPC(rpcContext(), build(configured(duringReadAdapter(func() {})), nil).Get,
				privatev1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetStatus().GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_FUNDED))
		})

		It("bounds the provider read, reporting an unanswering provider as unknown", func() {
			tenantID := tenantWithAccount()
			adapter := duringReadAdapter(func() { time.Sleep(50 * time.Millisecond) })

			original := spendStatusReadTimeout
			spendStatusReadTimeout = 5 * time.Millisecond
			DeferCleanup(func() { spendStatusReadTimeout = original })

			response, err := billingRPC(rpcContext(), build(configured(adapter), nil).Get,
				privatev1.SpendStatusesGetRequest_builder{Tenant: tenantID}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetStatus().GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_UNKNOWN))
			Expect(response.GetStatus().GetUnknownReason()).To(
				Equal(privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE))
		})
	})
})
