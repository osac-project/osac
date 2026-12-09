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
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// spendStatusProjectScopeUnsupportedReason is the stable reason the read reports for project scope. The request is
// rejected rather than answered with tenant funds, so project funding can be added later without changing the shape.
const spendStatusProjectScopeUnsupportedReason = "SPEND_STATUS_PROJECT_SCOPE_UNSUPPORTED"

// spendStatusReadTimeout bounds one provider wallet read. The read runs inside the caller's request transaction, so
// without a bound a provider that accepts connections but never answers holds a pooled connection for the adapter's
// full retry budget; past the bound the read reports UNKNOWN with PROVIDER_UNAVAILABLE. The caller's own deadline
// still applies on top. It is a variable only so specs can shrink it.
var spendStatusReadTimeout = 10 * time.Second

// spendStatusReadsMetricName counts spend-status reads per outcome. The labels carry the provider key and the
// outcome only, never a tenant, an account id or any provider-native value, so the counter stays low-cardinality and
// leaks nothing.
const spendStatusReadsMetricName = "osac_fulfillment_billing_spend_status_reads_total"

// Outcome labels of spendStatusReadsMetricName. A reported state is its own outcome; an UNKNOWN keeps its reason so
// a deployment gap, a missing assignment, an absent capability and a provider failure are countable apart.
const (
	spendStatusOutcomeFunded                     = "FUNDED"
	spendStatusOutcomeLow                        = "LOW"
	spendStatusOutcomeDepleted                   = "DEPLETED"
	spendStatusOutcomeUnknown                    = "UNKNOWN"
	spendStatusOutcomeUnknownNotConfigured       = "UNKNOWN_NOT_CONFIGURED"
	spendStatusOutcomeUnknownNoAssignment        = "UNKNOWN_NO_ACTIVE_BILLING_ASSIGNMENT"
	spendStatusOutcomeUnknownUnsupported         = "UNKNOWN_UNSUPPORTED"
	spendStatusOutcomeUnknownProviderUnavailable = "UNKNOWN_PROVIDER_UNAVAILABLE"
	spendStatusOutcomeUnknownProviderReported    = "UNKNOWN_PROVIDER_REPORTED"
)

// spendStatusMetrics records one counter per read outcome. A nil value records nothing, for servers built without
// a registerer.
type spendStatusMetrics struct {
	reads *prometheus.CounterVec
}

// newSpendStatusMetrics registers the outcome counter, reusing a collector another instance of the server already
// registered with the same registerer.
func newSpendStatusMetrics(registerer prometheus.Registerer) (*spendStatusMetrics, error) {
	if registerer == nil {
		return nil, nil
	}
	reads, err := registerOrReuse(registerer, prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: spendStatusReadsMetricName,
		Help: "Spend-status reads per provider and outcome.",
	}, []string{"provider", "outcome"}))
	if err != nil {
		return nil, fmt.Errorf("failed to register the spend status reads metric: %w", err)
	}
	return &spendStatusMetrics{reads: reads}, nil
}

// record counts one read of the given outcome for the provider.
func (m *spendStatusMetrics) record(provider, outcome string) {
	if m == nil {
		return
	}
	m.reads.WithLabelValues(provider, outcome).Inc()
}

// PrivateSpendStatusServerBuilder contains the data and logic needed to create a new private spend status server.
type PrivateSpendStatusServerBuilder struct {
	logger            *slog.Logger
	provider          *billing.Provider
	metricsRegisterer prometheus.Registerer
}

var _ privatev1.SpendStatusesServer = (*PrivateSpendStatusServer)(nil)

// PrivateSpendStatusServer answers the spend status of one tenant by resolving the tenant's active billing
// assignment to its billing account and reading that account's wallet or budget from the provider. Every response
// comes from one provider read made during the request: nothing is stored or cached, and a question the provider
// cannot answer is reported as UNKNOWN with a reason rather than as a balance.
type PrivateSpendStatusServer struct {
	privatev1.UnimplementedSpendStatusesServer
	logger   *slog.Logger
	provider *billing.Provider
	// bindings, accounts and tenants see every tenant and project: the read resolves the requested tenant itself.
	// They are guard reads, used to reach the provider; no stored object is ever returned to the caller.
	bindings *dao.GenericDAO[*privatev1.TenantBillingAssignment]
	accounts *dao.GenericDAO[*privatev1.BillingAccount]
	tenants  *dao.GenericDAO[*privatev1.Tenant]
	metrics  *spendStatusMetrics
}

// NewPrivateSpendStatusServer starts building the private spend status server.
func NewPrivateSpendStatusServer() *PrivateSpendStatusServerBuilder {
	return &PrivateSpendStatusServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *PrivateSpendStatusServerBuilder) SetLogger(value *slog.Logger) *PrivateSpendStatusServerBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider. This is mandatory.
func (b *PrivateSpendStatusServerBuilder) SetProvider(value *billing.Provider) *PrivateSpendStatusServerBuilder {
	b.provider = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer. It is optional: without one the read records no metrics.
func (b *PrivateSpendStatusServerBuilder) SetMetricsRegisterer(
	value prometheus.Registerer) *PrivateSpendStatusServerBuilder {
	b.metricsRegisterer = value
	return b
}

// Build validates that SetLogger and SetProvider were both called and returns the configured server.
func (b *PrivateSpendStatusServerBuilder) Build() (result *PrivateSpendStatusServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.provider == nil {
		err = errors.New("provider is mandatory")
		return
	}
	bindings, err := newGuardDAO[*privatev1.TenantBillingAssignment](b.logger)
	if err != nil {
		return
	}
	accounts, err := newGuardDAO[*privatev1.BillingAccount](b.logger)
	if err != nil {
		return
	}
	tenants, err := newGuardDAO[*privatev1.Tenant](b.logger)
	if err != nil {
		return
	}
	metrics, err := newSpendStatusMetrics(b.metricsRegisterer)
	if err != nil {
		return
	}
	result = &PrivateSpendStatusServer{
		logger:   b.logger,
		provider: b.provider,
		bindings: bindings,
		accounts: accounts,
		tenants:  tenants,
		metrics:  metrics,
	}
	return
}

// Get reports the spend status of one tenant. It fails for an unknown or built-in tenant and for project scope, and
// otherwise succeeds even when there is no answer, carrying the reason in the report's UNKNOWN state.
func (s *PrivateSpendStatusServer) Get(ctx context.Context,
	request *privatev1.SpendStatusesGetRequest) (response *privatev1.SpendStatusesGetResponse, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)

	tenant := request.GetTenant()
	if tenant == "" {
		return nil, status.Error(codes.InvalidArgument, "tenant is mandatory")
	}
	if tenant == auth.SharedTenant || tenant == auth.SystemTenant {
		return nil, status.Errorf(codes.NotFound,
			"tenant '%s' holds no billing assignment, so it has no spend status", tenant)
	}
	if err = validateSpendStatusScope(request.GetScope()); err != nil {
		return nil, err
	}
	if err = s.requireExistingTenant(ctx, tenant); err != nil {
		return nil, err
	}

	// A deployment without billing cannot answer, but that is a deployment gap, not a failed request: the report
	// says so instead of failing the read, and no provider is called.
	if !s.provider.IsConfigured() {
		return s.unknown(tenant, privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED), nil
	}
	adapter, adapterErr := s.provider.Adapter()
	if adapterErr != nil || adapter == nil {
		// The provider is configured but unusable (for example its credential is unreadable). Keep the cause out
		// of the response and the logs; the deployment-level status API reports it to administrators.
		s.logger.WarnContext(ctx, "Billing provider is unavailable for a spend status read",
			slog.String("tenant", tenant))
		return s.unknown(tenant,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE), nil
	}

	assignmentID, accountRef, err := s.activeAssignmentAccountRef(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if accountRef == nil {
		return s.unknown(tenant,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT), nil
	}

	// A provider that does not implement wallet reads reports the capability absent; asking it would turn a
	// declared gap into a provider failure.
	if !hasBillingCapability(adapter.Capabilities(), billing.CapabilitySpendStatus) {
		s.logger.WarnContext(ctx, "Billing provider lacks the spend status capability",
			slog.String("tenant", tenant),
			slog.String("provider", s.provider.Key()))
		return s.unknown(tenant, privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED), nil
	}

	// The provider read runs inside the caller's request transaction, so its cost is bounded here:
	// a provider that accepts connections but never answers cannot hold a pooled connection for the
	// adapter's full retry budget. The deadline only caps the wallet read; the caller's own deadline
	// still applies.
	readCtx, cancelRead := context.WithTimeout(ctx, spendStatusReadTimeout)
	read, err := adapter.GetSpendStatus(readCtx, *accountRef)
	cancelRead()
	if err != nil {
		// A canceled or expired caller is not a provider answer; surface it as the RPC failure it is.
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		reason := billing.ReasonUnavailable
		var classified *billing.Error
		if errors.As(err, &classified) {
			reason = classified.Reason
		}
		// Log the classified reason only: provider bodies and native account ids never reach the logs.
		s.logger.WarnContext(ctx, "Billing spend status read failed",
			slog.String("tenant", tenant),
			slog.String("reason", string(reason)))
		if reason == billing.ReasonUnsupported {
			return s.unknown(tenant, privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED), nil
		}
		return s.unknown(tenant,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE), nil
	}
	// Without a retrieval time the freshness contract cannot be met, so the answer is not usable.
	if read.RetrievedAt.IsZero() {
		s.logger.WarnContext(ctx, "Billing provider reported a spend status without a retrieval time",
			slog.String("tenant", tenant))
		return s.unknown(tenant,
			privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE), nil
	}

	// The provider read took time inside the request transaction; re-read the material input before answering,
	// the same discipline assignment finalization follows. If the tenant's active interval was replaced or
	// closed while the provider answered — a reassignment, or a deletion closing the assignment — the answer
	// would describe an account the tenant no longer holds, so the caller retries instead.
	if err := s.recheckActiveAssignment(ctx, tenant, assignmentID); err != nil {
		return nil, err
	}

	report := spendStatusReport(tenant, read, time.Now())
	s.metrics.record(s.provider.Key(), spendStatusOutcome(report))
	// The outcome label and the answer's own staleness, sanitized: no provider-native ids or bodies.
	s.logger.DebugContext(ctx, "Billing spend status read",
		slog.String("tenant", tenant),
		slog.String("outcome", spendStatusOutcome(report)),
		slog.Duration("staleness", report.GetStaleness().AsDuration()))
	return privatev1.SpendStatusesGetResponse_builder{Status: report}.Build(), nil
}

// recheckActiveAssignment re-reads the tenant's active assignment after the provider answered and fails with the
// retryable billing reason when it is no longer the interval the answer was resolved from.
func (s *PrivateSpendStatusServer) recheckActiveAssignment(ctx context.Context, tenant, assignmentID string) error {
	items, consistent, err := listActiveBillingAssignments(ctx, s.bindings, tenant)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to recheck the tenant's active billing assignment",
			slog.String("tenant", tenant),
			slog.Any("error", err))
		return status.Error(codes.Internal, "failed to read the tenant's billing assignment")
	}
	if !consistent || len(items) == 0 || items[0].GetId() != assignmentID {
		return billingFailure(codes.Aborted,
			"billing state changed while reading the spend status; retry", billingOperationRetryReason)
	}
	return nil
}

// unknown builds and counts the UNKNOWN report of one reason. The report carries no funding mode or amount: an
// unanswered question is never shown as a zero balance.
func (s *PrivateSpendStatusServer) unknown(tenant string,
	reason privatev1.SpendUnknownReason) *privatev1.SpendStatusesGetResponse {
	report := spendStatusUnknown(tenant, reason)
	s.metrics.record(s.provider.Key(), spendStatusOutcome(report))
	return privatev1.SpendStatusesGetResponse_builder{Status: report}.Build()
}

// requireExistingTenant fails with NotFound for a tenant that does not exist or is being deleted. The read does not
// resolve tenant visibility itself; the public server decides which tenants the caller may see.
func (s *PrivateSpendStatusServer) requireExistingTenant(ctx context.Context, tenant string) error {
	response, err := s.tenants.Get().SetId(tenant).Do(ctx)
	if err != nil {
		var missing *dao.ErrNotFound
		if errors.As(err, &missing) {
			return status.Errorf(codes.NotFound, "tenant '%s' doesn't exist", tenant)
		}
		s.logger.ErrorContext(ctx, "Failed to read the tenant",
			slog.String("tenant", tenant),
			slog.Any("error", err))
		return status.Error(codes.Internal, "failed to read the tenant")
	}
	if !billingResourceLive(response.GetObject().GetMetadata()) {
		return status.Errorf(codes.NotFound, "tenant '%s' doesn't exist", tenant)
	}
	return nil
}

// activeAssignmentAccountRef resolves the tenant's zero or one active billing assignment to the provider-native
// reference of its billing account, the address of the wallet in the provider. It returns the assignment's ID for
// the post-read recheck and a nil reference without an error when the tenant has no active assignment. The
// attribution token is never used: the native reference is the wallet key.
func (s *PrivateSpendStatusServer) activeAssignmentAccountRef(ctx context.Context,
	tenant string) (string, *billing.AccountRef, error) {
	items, consistent, err := listActiveBillingAssignments(ctx, s.bindings, tenant)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to read the tenant's active billing assignment",
			slog.String("tenant", tenant),
			slog.Any("error", err))
		return "", nil, status.Error(codes.Internal, "failed to read the tenant's billing assignment")
	}
	// The count and the page are separate statements; do not resolve against conflicting evidence.
	if !consistent {
		return "", nil, billingFailure(codes.Aborted,
			"billing state changed while reading the spend status; retry", billingOperationRetryReason)
	}
	if len(items) == 0 {
		return "", nil, nil
	}
	assignmentID := items[0].GetId()
	accountID := items[0].GetSpec().GetBillingAccount().GetId()
	if accountID == "" {
		s.logger.ErrorContext(ctx, "Active billing assignment references no billing account",
			slog.String("tenant", tenant))
		return "", nil, status.Error(codes.Internal, "the tenant's billing assignment references no billing account")
	}
	response, err := s.accounts.Get().SetId(accountID).Do(ctx)
	if err != nil {
		// The assignment schema rejects a reference to a missing account and blocks deleting a referenced
		// account, so an unreadable one is a broken invariant, not a provider gap.
		s.logger.ErrorContext(ctx, "Failed to read the billing account of the active assignment",
			slog.String("tenant", tenant),
			slog.Any("error", err))
		return "", nil, status.Error(codes.Internal, "failed to read the tenant's billing account")
	}
	account := response.GetObject()
	if !billingResourceLive(account.GetMetadata()) {
		return "", nil, status.Error(codes.Internal, "the tenant's billing account is being deleted")
	}
	reference := account.GetStatus().GetProviderAccountReference()
	if reference == "" {
		// The billing accounts schema requires a nonempty provider reference; a blank one is a broken invariant.
		s.logger.ErrorContext(ctx, "Billing account has no provider account reference",
			slog.String("tenant", tenant))
		return "", nil, status.Error(codes.Internal,
			"the tenant's billing account has no provider account reference")
	}
	ref := billing.NewAccountRef(reference)
	return assignmentID, &ref, nil
}

// validateSpendStatusScope accepts tenant scope, which an unset scope means, and rejects project scope with a stable
// reason. Any other value is invalid rather than silently read as tenant scope.
func validateSpendStatusScope(scope privatev1.SpendStatusScope) error {
	switch scope {
	case privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_UNSPECIFIED,
		privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT:
		return nil
	case privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_PROJECT:
		return billingFailure(codes.InvalidArgument,
			"project scope is not supported for spend status", spendStatusProjectScopeUnsupportedReason)
	default:
		return status.Errorf(codes.InvalidArgument, "unknown spend status scope %d", scope)
	}
}

// hasBillingCapability reports whether the adapter declares the capability.
func hasBillingCapability(capabilities []billing.Capability, wanted billing.Capability) bool {
	for _, capability := range capabilities {
		if capability == wanted {
			return true
		}
	}
	return false
}

// spendStatusUnknown builds the UNKNOWN report of one reason: tenant scope, the tenant, no amount, and the derived
// eligibility signal UNKNOWN so an unanswered question is never mistaken for available credit.
func spendStatusUnknown(tenant string,
	reason privatev1.SpendUnknownReason) *privatev1.SpendStatus {
	return privatev1.SpendStatus_builder{
		Scope:                   privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
		Tenant:                  tenant,
		State:                   privatev1.SpendState_SPEND_STATE_UNKNOWN,
		UnknownReason:           reason,
		ProvisioningEligibility: privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN,
	}.Build()
}

// spendStatusReport maps one provider read to the report. Derived values are marked, and the staleness is the age of
// the provider's retrieval time at response time.
func spendStatusReport(tenant string, read billing.SpendStatus, now time.Time) *privatev1.SpendStatus {
	report := privatev1.SpendStatus_builder{
		Scope:                   privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
		Tenant:                  tenant,
		FundingMode:             mapSpendFundingMode(read.FundingMode),
		Balance:                 mapSpendAmount(read.Balance),
		Ceiling:                 mapSpendAmount(read.Ceiling),
		State:                   mapSpendState(read.State),
		ProvisioningEligibility: mapSpendEligibility(read.Eligibility()),
		RetrievedAt:             timestamppb.New(read.RetrievedAt),
	}
	report.RemainingPercentage, report.RemainingPercentageSource = mapSpendPercentage(read)
	if report.State == privatev1.SpendState_SPEND_STATE_UNKNOWN {
		// The provider answered that it does not know; that is distinct from failing to answer, which the server
		// reports without ever reaching this mapping.
		report.UnknownReason = privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_REPORTED
	}
	// Every successful response comes from a read made during this request, so the age is normally tiny. A provider
	// clock ahead of ours would produce a negative age; age is reported as zero then, never as negative.
	age := now.Sub(read.RetrievedAt)
	if age < 0 {
		age = 0
	}
	report.Staleness = durationpb.New(age)
	return report.Build()
}

// mapSpendAmount maps one normalized amount. It leaves the message empty when the provider reported neither an
// amount nor a currency, so an unknown balance is absent rather than a zero.
func mapSpendAmount(amount billing.SpendAmount) *privatev1.SpendAmount {
	if amount.Amount == "" && amount.Currency == "" {
		return nil
	}
	return privatev1.SpendAmount_builder{
		Amount:   amount.Amount,
		Currency: amount.Currency,
	}.Build()
}

// mapSpendPercentage returns the provider-reported percentage, else the one derived from balance and ceiling and
// marked DERIVED, else an empty percentage with no claimed source.
func mapSpendPercentage(read billing.SpendStatus) (string, privatev1.SpendValueSource) {
	if read.RemainingPercentage != "" {
		return read.RemainingPercentage, privatev1.SpendValueSource_SPEND_VALUE_SOURCE_PROVIDER
	}
	if derived, ok := read.DerivePercentage(); ok {
		return derived, privatev1.SpendValueSource_SPEND_VALUE_SOURCE_DERIVED
	}
	return "", privatev1.SpendValueSource_SPEND_VALUE_SOURCE_UNSPECIFIED
}

// mapSpendFundingMode maps a normalized funding mode. An unrecognized mode stays UNSPECIFIED: no mode is invented.
func mapSpendFundingMode(mode billing.SpendFundingMode) privatev1.SpendFundingMode {
	switch mode {
	case billing.FundingModePrepaidWallet:
		return privatev1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET
	case billing.FundingModePostpaidBudget:
		return privatev1.SpendFundingMode_SPEND_FUNDING_MODE_POSTPAID_BUDGET
	default:
		return privatev1.SpendFundingMode_SPEND_FUNDING_MODE_UNSPECIFIED
	}
}

// mapSpendState maps a normalized state. A provider that named no state is UNKNOWN, never FUNDED.
func mapSpendState(state billing.SpendState) privatev1.SpendState {
	switch state {
	case billing.SpendStateFunded:
		return privatev1.SpendState_SPEND_STATE_FUNDED
	case billing.SpendStateLow:
		return privatev1.SpendState_SPEND_STATE_LOW
	case billing.SpendStateDepleted:
		return privatev1.SpendState_SPEND_STATE_DEPLETED
	default:
		return privatev1.SpendState_SPEND_STATE_UNKNOWN
	}
}

// mapSpendEligibility maps the derived eligibility signal.
func mapSpendEligibility(eligibility billing.SpendEligibility) privatev1.SpendProvisioningEligibility {
	switch eligibility {
	case billing.SpendEligibilityEligible:
		return privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE
	case billing.SpendEligibilityNotEligible:
		return privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE
	default:
		return privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN
	}
}

// spendStatusOutcome returns the metric outcome of one report: its state, or its reason when the state is UNKNOWN.
func spendStatusOutcome(report *privatev1.SpendStatus) string {
	switch report.GetState() {
	case privatev1.SpendState_SPEND_STATE_FUNDED:
		return spendStatusOutcomeFunded
	case privatev1.SpendState_SPEND_STATE_LOW:
		return spendStatusOutcomeLow
	case privatev1.SpendState_SPEND_STATE_DEPLETED:
		return spendStatusOutcomeDepleted
	case privatev1.SpendState_SPEND_STATE_UNKNOWN:
		switch report.GetUnknownReason() {
		case privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED:
			return spendStatusOutcomeUnknownNotConfigured
		case privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT:
			return spendStatusOutcomeUnknownNoAssignment
		case privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSUPPORTED:
			return spendStatusOutcomeUnknownUnsupported
		case privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_REPORTED:
			return spendStatusOutcomeUnknownProviderReported
		case privatev1.SpendUnknownReason_SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE:
			return spendStatusOutcomeUnknownProviderUnavailable
		default:
			// The read always sets a reason on UNKNOWN; keep an unclassified report out of the reason buckets
			// rather than attributing it to a provider failure.
			return spendStatusOutcomeUnknown
		}
	default:
		return spendStatusOutcomeUnknown
	}
}
