/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package billingfake is a deterministic, in-memory billing.Adapter for tests. It implements the adapter contract,
// not HTTP, so no endpoint, token or network is involved. Every Fake owns its scenario and call log, so suites that
// run in parallel never see each other's state.
package billingfake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

// Key is the provider key of a Fake's Provider.
const Key = "fake"

// Scenario scripts a Fake. It decodes from JSON, see Load. The zero value is an empty provider.
type Scenario struct {
	Accounts []AccountSpec `json:"accounts"`
	Services []ServiceSpec `json:"services"`
	// Failures scripts a failure per adapter method name, such as "ListAccounts".
	Failures map[string]Failure `json:"failures"`
	// SpendStatusUnsupported scripts a provider without wallet reads: the spend-status capability is
	// absent, and GetSpendStatus fails UNSUPPORTED instead of returning a balance.
	SpendStatusUnsupported bool `json:"spendStatusUnsupported"`
}

// AccountSpec scripts one provider account. ExternalID is its correlation value, empty when it has none.
// BaseCurrency is empty when the scripted provider does not supply one, mimicking M360. Wallet scripts
// the account's spend status; an account without one has no wallet.
type AccountSpec struct {
	ID             string               `json:"id"`
	Name           string               `json:"name"`
	ExternalID     string               `json:"externalId"`
	State          billing.AccountState `json:"state"`
	RawStatus      string               `json:"rawStatus"`
	ApprovalStatus string               `json:"approvalStatus"`
	BaseCurrency   string               `json:"baseCurrency"`
	Wallet         *WalletSpec          `json:"wallet"`
}

// WalletSpec scripts one account's wallet. Percentage is the provider-reported remaining percentage,
// empty when the provider reports none; Ceiling is what the balance is measured against, empty when
// there is none, exactly as a provider that sends neither field leaves them.
type WalletSpec struct {
	ID          string                   `json:"id"`
	FundingMode billing.SpendFundingMode `json:"fundingMode"`
	Balance     string                   `json:"balance"`
	Currency    string                   `json:"currency"`
	Ceiling     string                   `json:"ceiling"`
	Percentage  string                   `json:"percentage"`
	State       billing.SpendState       `json:"state"`
}

// status maps the scripted wallet to billing.SpendStatus, read at time at.
func (w *WalletSpec) status(at time.Time) billing.SpendStatus {
	return billing.SpendStatus{
		FundingMode:         w.FundingMode,
		Balance:             billing.SpendAmount{Amount: w.Balance, Currency: w.Currency},
		Ceiling:             billing.SpendAmount{Amount: w.Ceiling, Currency: w.Currency},
		RemainingPercentage: w.Percentage,
		State:               w.State,
		RetrievedAt:         at,
	}
}

// ServiceSpec scripts one provider service. Rates are keyed by the requested currency; two services with the same
// name script an ambiguous match.
type ServiceSpec struct {
	ID         string                       `json:"id"`
	Name       string                       `json:"name"`
	Attributes []billing.PriceableAttribute `json:"attributes"`
	Rates      map[string]RateCardSpec      `json:"rates"`
}

// RateCardSpec scripts the card returned for a currency. Currency overrides the card's own currency, which
// scripts a currency mismatch; it defaults to the requested one.
type RateCardSpec struct {
	Currency string            `json:"currency"`
	Rows     []billing.RateRow `json:"rows"`
}

// Failure scripts a classified adapter failure. Times is the number of attempts that fail before the method starts
// succeeding; 0 means every attempt fails.
//
// What counts as an attempt depends on the fixture serving the failure:
//
//   - The in-process Fake counts adapter calls, so Times: 1 fails the first call and the next call succeeds. The
//     Fake holds no retry, so a caller sees the failure on that call.
//   - The HTTP Stub counts requests, so one scripted failure is one HTTP attempt. The M360 client retries a
//     retryable failure RetryCount times, so Times: 1 is absorbed by that retry and the caller sees a success.
//     To make a caller observe a retryable failure through the Stub, script at least RetryCount+1 attempts (the
//     default is 3 retries, so Times: 4), or script a non-retryable reason.
type Failure struct {
	Reason    billing.Reason `json:"reason"`
	Retryable bool           `json:"retryable"`
	Status    int            `json:"status"`
	Times     int            `json:"times"`
}

// The enum literals a scenario may script. Load rejects any other non-empty literal so a misspelled fixture fails
// instead of scripting a value the billing types do not define.
var (
	knownAccountStates = []billing.AccountState{
		billing.AccountActive, billing.AccountInactive, billing.AccountUnknown,
	}
	knownFundingModes = []billing.SpendFundingMode{
		billing.FundingModePrepaidWallet, billing.FundingModePostpaidBudget,
	}
	knownSpendStates = []billing.SpendState{
		billing.SpendStateFunded, billing.SpendStateLow, billing.SpendStateDepleted, billing.SpendStateUnknown,
	}
)

// validate rejects an enum literal the billing types do not define, naming the account, the field and the bad
// value. An empty literal means the field is not scripted and is allowed, so a minimal fixture remains valid.
func (s Scenario) validate() error {
	for _, account := range s.Accounts {
		if account.State != "" && !slices.Contains(knownAccountStates, account.State) {
			return fmt.Errorf("account %q: state %q is not a known account state", account.ID, account.State)
		}
		if account.Wallet == nil {
			continue
		}
		if mode := account.Wallet.FundingMode; mode != "" && !slices.Contains(knownFundingModes, mode) {
			return fmt.Errorf("account %q: wallet fundingMode %q is not a known funding mode", account.ID, mode)
		}
		if state := account.Wallet.State; state != "" && !slices.Contains(knownSpendStates, state) {
			return fmt.Errorf("account %q: wallet state %q is not a known spend state", account.ID, state)
		}
	}
	return nil
}

// Load decodes a JSON scenario fixture, rejecting unknown fields so that a typo cannot silently script nothing,
// and unknown enum literals so that a misspelled state cannot silently script one the fake never reports.
func Load(data []byte) (Scenario, error) {
	var s Scenario
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return Scenario{}, err
	}
	if err := s.validate(); err != nil {
		return Scenario{}, err
	}
	return s, nil
}

// Call is one recorded adapter call. Failed is true when the call returned an error and so had no effect.
type Call struct {
	Op      string
	Account string
	Value   string
	Failed  bool
}

// Fake is a scripted billing.Adapter that records its calls.
type Fake struct {
	mu       sync.Mutex
	scenario Scenario
	accounts []AccountSpec
	failed   map[string]int
	calls    []Call
}

var _ billing.Adapter = (*Fake)(nil)

// New builds a Fake from a scenario. The scenario is copied, so later changes to it do not reach the Fake.
func New(s Scenario) *Fake {
	return &Fake{
		scenario: s,
		accounts: CloneAccounts(s.Accounts),
		failed:   map[string]int{},
	}
}

// CloneAccounts copies accounts and their wallets, so a caller changing either after a copy cannot change what a
// Fake or Stub serves. New and SetScenario use it to take their own copy of the scripted accounts.
func CloneAccounts(accounts []AccountSpec) []AccountSpec {
	cloned := slices.Clone(accounts)
	for i := range cloned {
		if cloned[i].Wallet != nil {
			wallet := *cloned[i].Wallet
			cloned[i].Wallet = &wallet
		}
	}
	return cloned
}

// Provider is the injection seam: it describes a configured deployment backed by this Fake.
func (f *Fake) Provider() *billing.Provider { return billing.NewProvider(Key, f, nil) }

// Calls returns a copy of the recorded calls in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Count is the number of recorded calls to op, failed or not.
func (f *Fake) Count(op string) int { return f.count(op, false) }

// Succeeded is the number of calls to op that returned no error.
func (f *Fake) Succeeded(op string) int { return f.count(op, true) }

// count totals the recorded calls to op, optionally only the successful ones.
func (f *Fake) count(op string, onlySucceeded bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Op == op && (!onlySucceeded || !c.Failed) {
			n++
		}
	}
	return n
}

// run records a call, applies the scripted failure and otherwise runs body, all under the lock.
func (f *Fake) run(op, account, value string, body func() error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, Call{Op: op, Account: account, Value: value})
	call := &f.calls[len(f.calls)-1]
	var err error
	if spec, ok := f.scenario.Failures[op]; ok && (spec.Times == 0 || f.failed[op] < spec.Times) {
		f.failed[op]++
		err = billing.NewError(spec.Reason, op, spec.Retryable, spec.Status)
	} else {
		err = body()
	}
	call.Failed = err != nil
	return err
}

// find returns the scenario account with id, or a NOT_FOUND error.
func (f *Fake) find(id string) (*AccountSpec, error) {
	for i := range f.accounts {
		if f.accounts[i].ID == id {
			return &f.accounts[i], nil
		}
	}
	return nil, billing.NewError(billing.ReasonNotFound, "account", false, 404)
}

// toAccount maps a scenario account to billing.Account.
func toAccount(a *AccountSpec) billing.Account {
	return billing.Account{
		Ref: billing.NewAccountRef(a.ID), Name: a.Name, ExternalID: a.ExternalID, State: a.State,
		RawStatus: a.RawStatus, ApprovalStatus: a.ApprovalStatus, BaseCurrency: a.BaseCurrency,
	}
}

// ListAccounts implements billing.Adapter over the scenario accounts.
func (f *Fake) ListAccounts(_ context.Context, filter billing.AccountFilter, page billing.Page) (
	result billing.AccountPage, err error) {
	err = f.run("ListAccounts", "", "", func() error {
		result.Accounts = []billing.Account{}
		for i := range f.accounts {
			a := &f.accounts[i]
			if (filter.ExternalID == "" || a.ExternalID == filter.ExternalID) &&
				(filter.Name == "" || a.Name == filter.Name) {
				result.Accounts = append(result.Accounts, toAccount(a))
			}
		}
		// The page token is the offset of the first account to return.
		start, _ := strconv.Atoi(page.Token)
		start = min(max(start, 0), len(result.Accounts))
		end := len(result.Accounts)
		if page.Size > 0 && start+page.Size < end {
			end = start + page.Size
			result.Next = strconv.Itoa(end)
		}
		result.Accounts = result.Accounts[start:end]
		return nil
	})
	return
}

// GetAccount implements billing.Adapter.
func (f *Fake) GetAccount(_ context.Context, ref billing.AccountRef) (account billing.Account, err error) {
	err = f.run("GetAccount", ref.ID(), "", func() error {
		a, err := f.find(ref.ID())
		if err == nil {
			account = toAccount(a)
		}
		return err
	})
	return
}

// CorrelationValue implements billing.Adapter.
func (f *Fake) CorrelationValue(_ context.Context, ref billing.AccountRef) (value string, present bool, err error) {
	err = f.run("CorrelationValue", ref.ID(), "", func() error {
		a, err := f.find(ref.ID())
		if err == nil {
			value, present = a.ExternalID, a.ExternalID != ""
		}
		return err
	})
	return
}

// service returns the scenario service with id, or nil.
func (f *Fake) service(id string) *ServiceSpec {
	for i := range f.scenario.Services {
		if f.scenario.Services[i].ID == id {
			return &f.scenario.Services[i]
		}
	}
	return nil
}

// FindServiceByName implements billing.Adapter.
func (f *Fake) FindServiceByName(_ context.Context, name string) (ref billing.ServiceRef, err error) {
	err = f.run("FindServiceByName", "", name, func() error {
		var found []string
		for _, s := range f.scenario.Services {
			if s.Name == name {
				found = append(found, s.ID)
			}
		}
		switch len(found) {
		case 0:
			return billing.ErrServiceNotFound
		case 1:
			ref = billing.NewServiceRef(found[0])
			return nil
		}
		return billing.NewError(billing.ReasonAmbiguous, "FindServiceByName", false, 0)
	})
	return
}

// ListPriceableAttributes implements billing.Adapter.
func (f *Fake) ListPriceableAttributes(_ context.Context, svc billing.ServiceRef) (
	attrs []billing.PriceableAttribute, err error) {
	err = f.run("ListPriceableAttributes", "", svc.ID(), func() error {
		if s := f.service(svc.ID()); s != nil {
			attrs = append([]billing.PriceableAttribute(nil), s.Attributes...)
			return nil
		}
		return billing.NewError(billing.ReasonNotFound, "ListPriceableAttributes", false, 404)
	})
	return
}

// GetServiceRateCard implements billing.Adapter.
func (f *Fake) GetServiceRateCard(_ context.Context, svc billing.ServiceRef, currency string) (
	card billing.RateCard, err error) {
	err = f.run("GetServiceRateCard", "", svc.ID(), func() error {
		s := f.service(svc.ID())
		if s == nil {
			return billing.ErrRateCardNotFound
		}
		spec, ok := s.Rates[currency]
		if !ok {
			return billing.ErrRateCardNotFound
		}
		card = billing.RateCard{Currency: currency, Rows: append([]billing.RateRow(nil), spec.Rows...)}
		if spec.Currency != "" {
			card.Currency = spec.Currency
		}
		return nil
	})
	return
}

// HealthCheck implements billing.Adapter and always succeeds.
func (f *Fake) HealthCheck(context.Context) error {
	return f.run("HealthCheck", "", "", func() error { return nil })
}

// GetSpendStatus implements billing.Adapter over the scripted wallet of the account.
func (f *Fake) GetSpendStatus(_ context.Context, ref billing.AccountRef) (
	status billing.SpendStatus, err error) {
	err = f.run("GetSpendStatus", ref.ID(), "", func() error {
		if f.scenario.SpendStatusUnsupported {
			return billing.NewError(billing.ReasonUnsupported, "GetSpendStatus", false, 0)
		}
		account, err := f.find(ref.ID())
		if err != nil {
			return err
		}
		if account.Wallet == nil {
			return billing.NewError(billing.ReasonNotFound, "GetSpendStatus", false, 404)
		}
		status = account.Wallet.status(time.Now().UTC())
		return nil
	})
	return
}

// Capabilities implements billing.Adapter. Spend status is absent when the scenario scripts a provider
// without wallet reads.
func (f *Fake) Capabilities() []billing.Capability {
	capabilities := []billing.Capability{billing.CapabilityPricing}
	if !f.scenario.SpendStatusUnsupported {
		capabilities = append(capabilities, billing.CapabilitySpendStatus)
	}
	return capabilities
}
