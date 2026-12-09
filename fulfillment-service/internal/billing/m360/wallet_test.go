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
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingstub"
)

// walletScenario scripts accounts whose wallets cover every normalized state.
func walletScenario() billingfake.Scenario {
	return billingfake.Scenario{Accounts: []billingfake.AccountSpec{
		{ID: "funded", Name: "Funded", State: billing.AccountActive, Wallet: &billingfake.WalletSpec{
			ID: "w-funded", FundingMode: billing.FundingModePrepaidWallet, Balance: "1250.00",
			Currency: "USD", State: billing.SpendStateFunded}},
		{ID: "low", Name: "Low", State: billing.AccountActive, Wallet: &billingfake.WalletSpec{
			ID: "w-low", FundingMode: billing.FundingModePrepaidWallet, Balance: "42.50",
			Currency: "USD", State: billing.SpendStateLow}},
		{ID: "depleted", Name: "Depleted", State: billing.AccountActive, Wallet: &billingfake.WalletSpec{
			ID: "w-depleted", FundingMode: billing.FundingModePrepaidWallet, Balance: "0",
			Currency: "USD", State: billing.SpendStateDepleted}},
		{ID: "unknown", Name: "Unknown", State: billing.AccountActive, Wallet: &billingfake.WalletSpec{
			ID: "w-unknown", FundingMode: billing.FundingModePrepaidWallet, Balance: "700.00",
			Currency: "USD", State: billing.SpendStateUnknown}},
		{ID: "walletless", Name: "No wallet", State: billing.AccountActive},
	}}
}

// startWalletStub serves s through the HTTP stub and returns an adapter that reads it with the chart's retry
// and breaker defaults but millisecond backoff, so a scripted retryable failure does not slow the spec.
func startWalletStub(s billingfake.Scenario) (billing.Adapter, *billingstub.Stub) {
	stub := billingstub.New(s)
	ExpectWithOffset(1, stub.Start("127.0.0.1:0")).To(Succeed())
	DeferCleanup(stub.Close)
	return &adapter{client: testClient(stub.URL())}, stub
}

var _ = Describe("M360 spend status", func() {
	It("reads the account's wallet and normalizes it", func() {
		adapter, stub := startWalletStub(walletScenario())

		status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("funded"))
		Expect(err).ToNot(HaveOccurred())
		Expect(status.FundingMode).To(Equal(billing.FundingModePrepaidWallet))
		Expect(status.Balance).To(Equal(billing.SpendAmount{Amount: "1250.00", Currency: "USD"}))
		Expect(status.State).To(Equal(billing.SpendStateFunded))
		Expect(status.Ceiling).To(Equal(billing.SpendAmount{}),
			"the documented wallet shape carries no ceiling, so none is invented")
		Expect(status.RemainingPercentage).To(BeEmpty(),
			"the documented wallet shape carries no provider percentage")
		Expect(status.RetrievedAt).To(BeTemporally("~", time.Now().UTC(), time.Minute))
		Expect(status.Eligibility()).To(Equal(billing.SpendEligibilityEligible))
		Expect(stub.Count("GetSpendStatus")).To(Equal(1))
		Expect(stub.Writes()).To(BeEmpty())
	})

	DescribeTable("maps the provider's classification to the normalized state",
		func(account string, want billing.SpendState, eligible billing.SpendEligibility) {
			adapter, _ := startWalletStub(walletScenario())
			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef(account))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.State).To(Equal(want))
			Expect(status.Eligibility()).To(Equal(eligible))
		},
		Entry("funded", "funded", billing.SpendStateFunded, billing.SpendEligibilityEligible),
		Entry("low", "low", billing.SpendStateLow, billing.SpendEligibilityEligible),
		Entry("depleted", "depleted", billing.SpendStateDepleted, billing.SpendEligibilityNotEligible),
		// UNKNOWN is not zero: the wallet still reports its balance, and the state stays unanswered.
		Entry("unknown", "unknown", billing.SpendStateUnknown, billing.SpendEligibilityUnknown),
	)

	DescribeTable("maps a funding-mode literal without inventing a state",
		func(classification string, want billing.SpendFundingMode) {
			build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true,
					`[{"AccountId":"a1","Balance":10,"Classification":`+classification+`}]`)))
			})
			DeferCleanup(build.expectOnlyGET)
			adapter := &adapter{client: testClient(build.URL)}

			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.FundingMode).To(Equal(want))
			// The literal names only the funding mode, so the state stays unanswered rather than being guessed.
			Expect(status.State).To(Equal(billing.SpendStateUnknown))
			Expect(status.Eligibility()).To(Equal(billing.SpendEligibilityUnknown))
		},
		Entry("prepaid", `"Prepaid"`, billing.FundingModePrepaidWallet),
		// Postpaid is the only literal that yields a postpaid budget, and the billing stub never emits it, so this
		// entry is the only thing that notices the mapping regressing to the prepaid default.
		Entry("postpaid", `"Postpaid"`, billing.FundingModePostpaidBudget),
	)

	It("reports a provider-reported zero balance as DEPLETED, never as unknown", func() {
		adapter, _ := startWalletStub(walletScenario())
		status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("depleted"))
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Balance.Amount).To(Equal("0"))
		Expect(status.State).To(Equal(billing.SpendStateDepleted))
	})

	DescribeTable("maps an unrecognized or absent classification to UNKNOWN instead of guessing",
		func(classification string) {
			build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true,
					`[{"AccountId":"a1","Balance":10,"Classification":`+classification+`}]`)))
			})
			DeferCleanup(build.expectOnlyGET)
			adapter := &adapter{client: testClient(build.URL)}

			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.State).To(Equal(billing.SpendStateUnknown))
			Expect(status.Balance.Amount).To(Equal("10"), "the balance is still the provider's answer")
		},
		Entry("null", `null`),
		Entry("unmapped literal", `"Weird"`),
		Entry("empty", `""`),
		Entry("lower case", `"funded"`),
	)

	DescribeTable("reports a zero balance as DEPLETED even when the classification is unrecognized",
		func(classification string) {
			build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true,
					`[{"AccountId":"a1","Balance":0,"Classification":`+classification+`}]`)))
			})
			DeferCleanup(build.expectOnlyGET)
			adapter := &adapter{client: testClient(build.URL)}

			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.State).To(Equal(billing.SpendStateDepleted))
			Expect(status.Balance.Amount).To(Equal("0"))
		},
		Entry("null", `null`),
		Entry("unmapped literal", `"Weird"`),
	)

	DescribeTable("prefers the available balance and falls back to the wallet balance",
		func(row, want string) {
			build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(listBody(0, true, `[`+row+`]`)))
			})
			DeferCleanup(build.expectOnlyGET)
			adapter := &adapter{client: testClient(build.URL)}

			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.Balance.Amount).To(Equal(want))
		},
		Entry("available balance present", `{"AccountId":"a1","Balance":100,"AvailableBalance":42.5}`, "42.5"),
		Entry("available balance null", `{"AccountId":"a1","Balance":100,"AvailableBalance":null}`, "100"),
		Entry("available balance absent", `{"AccountId":"a1","Balance":100}`, "100"),
		Entry("no balance at all", `{"AccountId":"a1"}`, ""),
	)

	DescribeTable("never abbreviates a currency name into a code",
		func(currency, want string) {
			build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
				row := `{"AccountId":"a1","Balance":10`
				if currency != "" {
					row += `,"CurrencyId__r":{"Name":"` + currency + `"}`
				}
				row += `}`
				_, _ = w.Write([]byte(listBody(0, true, `[`+row+`]`)))
			})
			DeferCleanup(build.expectOnlyGET)
			adapter := &adapter{client: testClient(build.URL)}

			status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
			Expect(err).ToNot(HaveOccurred())
			Expect(status.Balance.Currency).To(Equal(want))
		},
		Entry("a code", "USD", "USD"),
		Entry("a code in lower case", "usd", "USD"),
		Entry("the documented currency name", "United States Dollar", ""),
		Entry("a two-letter value", "US", ""),
		Entry("absent", "", ""),
	)

	It("walks every wallet page to find the account", func() {
		accounts := make([]billingfake.AccountSpec, 0, 21)
		for i := range 20 {
			accounts = append(accounts, billingfake.AccountSpec{ID: fmt.Sprintf("other-%d", i), Name: "other",
				Wallet: &billingfake.WalletSpec{Balance: "1", State: billing.SpendStateFunded}})
		}
		accounts = append(accounts, billingfake.AccountSpec{ID: "target", Name: "target",
			Wallet: &billingfake.WalletSpec{Balance: "7", State: billing.SpendStateLow}})
		adapter, stub := startWalletStub(billingfake.Scenario{Accounts: accounts})

		status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("target"))
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Balance.Amount).To(Equal("7"))
		Expect(stub.Count("GetSpendStatus")).To(Equal(2), "one read per wallet page")
	})

	It("requests the wallet page size, not the smaller account page size", func() {
		adapter, stub := startWalletStub(walletScenario())
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("funded"))
		Expect(err).ToNot(HaveOccurred())
		requests := stub.Requests()
		Expect(requests).To(HaveLen(1))
		Expect(requests[0].Query).To(ContainSubstring("size="+strconv.Itoa(walletPageSize)),
			"a wallet collection holds a wallet per account, so it is read with the larger page")
	})

	It("fails MALFORMED at the page bound when the wallet collection never ends", func() {
		var sizes []string
		build := newFakeServer(func(w http.ResponseWriter, r *http.Request) {
			sizes = append(sizes, r.URL.Query().Get("size"))
			_, _ = w.Write([]byte(listBody(len(sizes), false,
				`[{"AccountId":"other","Balance":1}]`)))
		})
		DeferCleanup(build.expectOnlyGET)
		adapter := &adapter{client: testClient(build.URL)}

		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("target"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		Expect(build.hits.Load()).To(BeNumerically("==", maxPages), "the walk stops at the page bound")
		Expect(sizes).To(HaveLen(maxPages))
		Expect(sizes).To(HaveEach(strconv.Itoa(walletPageSize)), "every request asks for the wallet page size")
	})

	It("fails NOT_FOUND when the account has no wallet", func() {
		adapter, _ := startWalletStub(walletScenario())
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("walletless"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonNotFound))
	})

	It("fails NOT_FOUND for an unknown account", func() {
		adapter, _ := startWalletStub(walletScenario())
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("nobody"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonNotFound))
	})

	It("fails AMBIGUOUS instead of picking one of several wallets of the account", func() {
		scenario := billingfake.Scenario{Accounts: []billingfake.AccountSpec{
			{ID: "a1", Wallet: &billingfake.WalletSpec{Balance: "1", State: billing.SpendStateFunded}},
			{ID: "a1", Wallet: &billingfake.WalletSpec{Balance: "2", State: billing.SpendStateFunded}},
		}}
		adapter, _ := startWalletStub(scenario)
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonAmbiguous))
	})

	It("ignores a deleted wallet and the wallet of another account", func() {
		build := newFakeServer(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(listBody(0, true, `[
				{"AccountId":"a1","Deleted":true,"Balance":99},
				{"AccountId":"a2","Balance":1},
				{"AccountId":"a1","Deleted":false,"Balance":5,"Classification":"Funded"}]`)))
		})
		DeferCleanup(build.expectOnlyGET)
		adapter := &adapter{client: testClient(build.URL)}

		status, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("a1"))
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Balance.Amount).To(Equal("5"))
	})

	It("fails UNSUPPORTED when the provider has no wallet read", func() {
		scenario := walletScenario()
		scenario.SpendStatusUnsupported = true
		adapter, _ := startWalletStub(scenario)
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("funded"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonUnsupported))
	})

	It("propagates the scripted provider failure", func() {
		scenario := walletScenario()
		scenario.Failures = map[string]billingfake.Failure{
			"GetSpendStatus": {Reason: billing.ReasonUnauthorized, Status: http.StatusUnauthorized}}
		adapter, _ := startWalletStub(scenario)
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef("funded"))
		Expect(reasonOf(err)).To(Equal(billing.ReasonUnauthorized))
	})

	It("rejects an empty account reference before calling the provider", func() {
		adapter, stub := startWalletStub(walletScenario())
		_, err := adapter.GetSpendStatus(context.Background(), billing.NewAccountRef(""))
		Expect(reasonOf(err)).To(Equal(billing.ReasonMalformed))
		Expect(stub.Requests()).To(BeEmpty())
	})
})

var _ = Describe("M360 capabilities", func() {
	It("reports both pricing and spend status", func() {
		adapter, _ := startWalletStub(walletScenario())
		Expect(adapter.Capabilities()).To(ConsistOf(
			billing.CapabilityPricing, billing.CapabilitySpendStatus))
	})
})

// The contract test reads a wallet of a live M360 tenant. It is the only check of the wallet wire shape and
// classification semantics in this repository; until it has run against a real tenant, the mapping in wallet.go
// is best-effort. It skips itself when the gate is unset. The tenant is named in the output so a failure can be
// traced to the deployment, while the adapter itself never logs or returns provider identifiers.
var _ = Describe("M360 wallet contract", func() {
	It("reads a wallet of a live tenant", func() {
		apiURL := os.Getenv("M360_TEST_API_URL")
		apiKey := os.Getenv("M360_TEST_API_KEY")
		tenant := os.Getenv("M360_TEST_TENANT")
		if apiURL == "" || apiKey == "" || tenant == "" {
			Skip("M360 contract test is not configured; set M360_TEST_API_URL, M360_TEST_API_KEY and M360_TEST_TENANT")
		}
		client := newClient(billing.Config{
			BaseURL: strings.TrimSuffix(apiURL, "/") + "/api/v1/external", Credential: apiKey,
			RetryCount: 1, BreakerThreshold: 5, BreakerWindow: 30 * time.Second, BreakerOpen: 30 * time.Second,
		}, logger)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		wallets, err := getAllPages[wallet](ctx, client.getDiscovery, "GetSpendStatus", "/wallets", walletPageSize, nil)
		Expect(err).ToNot(HaveOccurred(), "the M360 wallet list of tenant %s did not answer", tenant)
		Expect(wallets).ToNot(BeEmpty(), "tenant %s has no wallet to read", tenant)

		status, err := (&adapter{client: client}).GetSpendStatus(
			ctx, billing.NewAccountRef(wallets[0].AccountID))
		Expect(err).ToNot(HaveOccurred(), "the wallet of tenant %s could not be read", tenant)
		Expect(status.FundingMode).ToNot(BeEmpty())
		Expect(status.State).To(BeElementOf(
			billing.SpendStateFunded, billing.SpendStateLow,
			billing.SpendStateDepleted, billing.SpendStateUnknown))
		Expect(status.RetrievedAt).ToNot(BeZero())
		GinkgoWriter.Printf("tenant %s: funding %s, state %s, balance %q %q\n",
			tenant, status.FundingMode, status.State, status.Balance.Amount, status.Balance.Currency)
	})
})

// BenchmarkGetSpendStatus measures the OSAC-side read latency of one spend status over the deterministic stub:
// the component of the overdraft window that belongs to OSAC. With read-through, a changed balance is visible on
// the next read, so this latency is that window's OSAC-side bound. The provider-side settlement component is
// measured only against a live M360 tenant. Run with: go test -bench BenchmarkGetSpendStatus ./internal/billing/m360
func BenchmarkGetSpendStatus(b *testing.B) {
	stub := billingstub.New(walletScenario())
	if err := stub.Start("127.0.0.1:0"); err != nil {
		b.Fatal(err)
	}
	defer stub.Close()
	adapter := &adapter{client: testClient(stub.URL())}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := adapter.GetSpendStatus(ctx, billing.NewAccountRef("funded")); err != nil {
			b.Fatal(err)
		}
	}
}
