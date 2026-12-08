/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package billing

import (
	"time"

	"github.com/shopspring/decimal"
)

// Capability is one operation a billing adapter implements. Listing a capability means the operation exists, not
// that calls to it are currently healthy; the provider status API surfaces the adapter's list unchanged.
type Capability string

const (
	// CapabilityPricing covers rate cards, catalog prices, coverage checks and price estimates.
	CapabilityPricing Capability = "PRICING"

	// CapabilitySpendStatus covers prepaid wallet and postpaid budget balances read as a tenant's spend status.
	CapabilitySpendStatus Capability = "SPEND_STATUS"
)

// SpendFundingMode is how a tenant's spending is funded. One read model serves both modes; only this value differs.
type SpendFundingMode string

const (
	// FundingModePrepaidWallet is money already settled, held by the provider, consumed until it runs out.
	FundingModePrepaidWallet SpendFundingMode = "PREPAID_WALLET"

	// FundingModePostpaidBudget is a ceiling on future spend, settled later by invoice.
	FundingModePostpaidBudget SpendFundingMode = "POSTPAID_BUDGET"
)

// SpendState is the provider-reported state of a tenant's funds. OSAC never derives LOW from an amount; threshold
// evaluation is a separate feature.
type SpendState string

const (
	// SpendStateFunded means funds remain and the provider reports no constraint.
	SpendStateFunded SpendState = "FUNDED"

	// SpendStateLow means the provider itself reports the funds are low.
	SpendStateLow SpendState = "LOW"

	// SpendStateDepleted means the provider reports a balance of zero.
	SpendStateDepleted SpendState = "DEPLETED"

	// SpendStateUnknown means the provider did not answer the question. It is distinct from zero everywhere it is
	// surfaced.
	SpendStateUnknown SpendState = "UNKNOWN"
)

// SpendEligibility is whether OSAC would allow the tenant's next order, derived from SpendState. It is a signal
// for later spend-control features, not an enforcement decision.
type SpendEligibility string

const (
	// SpendEligibilityEligible follows from SpendStateFunded and SpendStateLow.
	SpendEligibilityEligible SpendEligibility = "ELIGIBLE"

	// SpendEligibilityNotEligible follows from SpendStateDepleted.
	SpendEligibilityNotEligible SpendEligibility = "NOT_ELIGIBLE"

	// SpendEligibilityUnknown follows from SpendStateUnknown.
	SpendEligibilityUnknown SpendEligibility = "UNKNOWN"
)

// SpendAmount is money as the provider reported it. Amount is decimal text exactly as received, empty when the
// provider sends none; Currency is an uppercase three-letter code. Neither is invented or defaulted.
type SpendAmount struct {
	Amount   string
	Currency string
}

// SpendStatus is the provider-neutral answer to whether a tenant can still spend and how much is left, read from
// one provider call. Every field is provider-reported; derivations are computed on demand so a computed figure is
// never mistaken for an authoritative balance.
type SpendStatus struct {
	// FundingMode distinguishes a prepaid wallet from a postpaid budget.
	FundingMode SpendFundingMode

	// Balance is the remaining funds: the wallet balance for prepaid, the remaining budget for postpaid.
	Balance SpendAmount

	// Ceiling is what the funds are measured against: the wallet's funded amount or the budget ceiling. Empty
	// when the provider reports none.
	Ceiling SpendAmount

	// RemainingPercentage is the provider-reported percentage, decimal text. Empty when the provider sends none;
	// DerivePercentage computes it from Balance and Ceiling in that case.
	RemainingPercentage string

	// State is the provider-reported state of the funds.
	State SpendState

	// RetrievedAt is when the provider answered.
	RetrievedAt time.Time
}

// DerivePercentage computes the remaining funds as a percentage of the ceiling, decimal text rounded half away
// from zero to two decimals. It reports false when there is no computable percentage: a missing or unparsable
// balance or ceiling, a zero ceiling, or a ceiling denominated in a different currency than the balance.
func (s SpendStatus) DerivePercentage() (string, bool) {
	if s.Balance.Amount == "" || s.Ceiling.Amount == "" {
		return "", false
	}
	if s.Balance.Currency != s.Ceiling.Currency {
		return "", false
	}
	balance, err := decimal.NewFromString(s.Balance.Amount)
	if err != nil {
		return "", false
	}
	ceiling, err := decimal.NewFromString(s.Ceiling.Amount)
	if err != nil {
		return "", false
	}
	if ceiling.IsZero() {
		return "", false
	}
	return balance.Div(ceiling).Mul(decimal.NewFromInt(100)).Round(2).String(), true
}

// Eligibility derives the provisioning-eligibility signal from the state: FUNDED and LOW are eligible, DEPLETED is
// not, UNKNOWN stays unknown so an unanswered question is never mistaken for available credit.
func (s SpendStatus) Eligibility() SpendEligibility {
	switch s.State {
	case SpendStateFunded, SpendStateLow:
		return SpendEligibilityEligible
	case SpendStateDepleted:
		return SpendEligibilityNotEligible
	default:
		return SpendEligibilityUnknown
	}
}
