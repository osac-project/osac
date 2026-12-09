/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package m360

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

// wallet is the M360 billing Wallet record as GET /wallets returns it.
//
// UNVERIFIED PENDING LIVE TENANT: the field names follow the vendor's public RevOS reference
// (docs.mtz360.ai/revos/api-reference/wallets, read 2026-12-09), not a live tenant. The reference
// documents the fields below but not their picklists, and two semantics remain open: which wallet
// belongs to a tenant's account, and what Balance, AvailableBalance, ReservedBalance and FrozenAmount
// mean relative to each other. Only the gated contract test in wallet_test.go can confirm them; until
// it has run against a live tenant, treat every mapping in this file as best-effort and change one
// place (here) when the real shape differs.
type wallet struct {
	AccountID   string        `json:"AccountId"`
	Deleted     bool          `json:"Deleted"`
	Balance     *json.Number  `json:"Balance"`
	Available   *json.Number  `json:"AvailableBalance"`
	Classified  *string       `json:"Classification"`
	CurrencyRef *currencyName `json:"CurrencyId__r"`
}

// currencyName is the readable side of CurrencyId. The documented value is a currency name such as
// "United States Dollar", not an ISO code.
type currencyName struct {
	Name string `json:"Name"`
}

// walletSignal is the part of a spend status one recognized Classification literal names. A literal
// may name the funding mode, the state, or neither; whatever it does not name keeps its zero value.
type walletSignal struct {
	mode  billing.SpendFundingMode
	state billing.SpendState
}

// walletClassificationSignal is the recognized M360 wallet Classification vocabulary.
//
// UNVERIFIED PENDING LIVE TENANT: M360 does not publish the Classification picklist. The literals
// below are the ones this adapter is willing to trust; every other value, including empty and null,
// is reported as SpendStateUnknown rather than guessed, exactly like mapState. Funding mode is not
// guessed either: the /wallets endpoint holds money already settled, so a classification that does
// not name another mode leaves the wallet prepaid.
var walletClassificationSignal = map[string]walletSignal{
	"Prepaid":  {mode: billing.FundingModePrepaidWallet},
	"Postpaid": {mode: billing.FundingModePostpaidBudget},
	"Funded":   {state: billing.SpendStateFunded},
	"Low":      {state: billing.SpendStateLow},
	"Depleted": {state: billing.SpendStateDepleted},
}

// classifyWallet resolves the wallet's Classification to its funding mode and state. The funding
// mode defaults to prepaid because the endpoint holds settled money; the state defaults to unknown
// because an unrecognized literal answers nothing.
func classifyWallet(classification string) (billing.SpendFundingMode, billing.SpendState) {
	signal := walletClassificationSignal[classification]
	mode := signal.mode
	if mode == "" {
		mode = billing.FundingModePrepaidWallet
	}
	state := signal.state
	if state == "" {
		state = billing.SpendStateUnknown
	}
	return mode, state
}

// classification is the readable Classification text, empty when the provider sends null.
func (w wallet) classification() string {
	if w.Classified == nil {
		return ""
	}
	return *w.Classified
}

// remaining is the amount of the wallet a tenant can still spend. AvailableBalance is the spendable
// figure when the provider reports one; otherwise the wallet Balance is the remaining funds. Both are
// provider values, and neither is invented: a wallet with neither field has an empty amount.
func (w wallet) remaining() string {
	if w.Available != nil {
		return w.Available.String()
	}
	if w.Balance != nil {
		return w.Balance.String()
	}
	return ""
}

// currency is the wallet currency as an uppercase three-letter code, empty when the provider's
// readable name is not a code. The documented name is a currency name ("United States Dollar"), which
// is not an ISO-4217 code, so it is never abbreviated into one.
func (w wallet) currency() string {
	if w.CurrencyRef == nil {
		return ""
	}
	name := w.CurrencyRef.Name
	if len(name) != 3 {
		return ""
	}
	for _, r := range name {
		if r < 'A' || (r > 'Z' && r < 'a') || r > 'z' {
			return ""
		}
	}
	return strings.ToUpper(name)
}

// normalize maps a wire wallet to billing.SpendStatus. The documented wallet shape carries no ceiling
// and no provider percentage, so both stay empty and OSAC derives no percentage from an M360 wallet;
// a live tenant that turns out to report one extends this method.
func (w wallet) normalize(at time.Time) billing.SpendStatus {
	mode, state := classifyWallet(w.classification())
	balance := billing.SpendAmount{Amount: w.remaining(), Currency: w.currency()}
	// A provider-reported zero balance is DEPLETED by definition, even when the classification literal is
	// unrecognized: the wallet is empty, not unknown. Only a balance the provider did not report leaves the
	// state unknown.
	if state == billing.SpendStateUnknown && balance.Amount != "" {
		if amount, err := decimal.NewFromString(balance.Amount); err == nil && amount.IsZero() {
			state = billing.SpendStateDepleted
		}
	}
	return billing.SpendStatus{
		FundingMode: mode,
		Balance:     balance,
		State:       state,
		RetrievedAt: at,
	}
}

// GetSpendStatus implements billing.Adapter. It reads the wallets once and selects the one whose
// AccountId is the requested provider account, because the documented list query searches title and
// customer id only, never the account. A wallet still marked Deleted is not the account's wallet.
// Several matching wallets are AMBIGUOUS rather than an arbitrary pick, and none is NOT_FOUND.
func (a *adapter) GetSpendStatus(ctx context.Context, ref billing.AccountRef) (billing.SpendStatus, error) {
	const op = "GetSpendStatus"
	if ref.ID() == "" {
		return billing.SpendStatus{}, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
	}
	wallets, err := getAllPages[wallet](ctx, a.client.getDiscovery, op, "/wallets", nil)
	if err != nil {
		var berr *billing.Error
		if errors.As(err, &berr) &&
			(berr.HTTPStatus() == http.StatusNotFound || berr.HTTPStatus() == http.StatusMethodNotAllowed) {
			// The provider answered the wallet collection itself with an absent-endpoint status. The
			// spend-status capability is missing, not the wallet: an M360 version without the wallet
			// read reports it this way, and the exact status is not documented, so both the not-found
			// and the not-allowed forms of a missing route read as UNSUPPORTED. A wallet that exists
			// but does not match the account is NOT_FOUND below, from an answered collection.
			return billing.SpendStatus{}, billing.NewError(billing.ReasonUnsupported, op, false, berr.HTTPStatus())
		}
		return billing.SpendStatus{}, err
	}
	var match *wallet
	for i := range wallets {
		candidate := &wallets[i]
		if candidate.AccountID != ref.ID() || candidate.Deleted {
			continue
		}
		if match != nil {
			return billing.SpendStatus{}, &billing.Error{Reason: billing.ReasonAmbiguous, Op: op}
		}
		match = candidate
	}
	if match == nil {
		return billing.SpendStatus{}, billing.NewError(billing.ReasonNotFound, op, false, 0)
	}
	return match.normalize(time.Now().UTC()), nil
}
