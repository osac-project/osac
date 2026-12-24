/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package pricing_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/shopspring/decimal"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
)

type catalogClock struct {
	mu  sync.Mutex
	now time.Time
}

func newCatalogClock() *catalogClock {
	return &catalogClock{now: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *catalogClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *catalogClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func covered(amount string) pricing.Result {
	return pricing.Result{
		Aggregate: pricing.AggregateCurrent,
		Currency:  "USD",
		Components: []pricing.ComponentResult{{
			Service: "compute_instance", Dimension: "instance_type", State: pricing.StateCovered,
			Currency: "USD", Unit: "second", PerSecond: decimal.RequireFromString(amount),
		}},
	}
}

func outage(reason billing.Reason) pricing.Result {
	return pricing.Result{
		Aggregate: pricing.AggregateUnavailable,
		Components: []pricing.ComponentResult{{
			Service: "compute_instance", Dimension: "instance_type", State: pricing.StateUnavailable,
			Reason: string(reason),
		}},
	}
}

func catalogKey(item string) pricing.CatalogKey {
	return pricing.CatalogKey{
		Provider: "fake", Tenant: "tenant-a", Account: "account-a", Item: item,
		Fingerprint: "fingerprint-a", Currency: "USD",
	}
}

// scriptedFetch returns a fetch that counts its calls and answers with the next result in script, repeating the last
// one once the script runs out.
func scriptedFetch(calls *atomic.Int32, script ...pricing.Result) func(context.Context) (pricing.Result, error) {
	var mu sync.Mutex
	next := 0
	return func(context.Context) (pricing.Result, error) {
		calls.Add(1)
		mu.Lock()
		defer mu.Unlock()
		result := script[min(next, len(script)-1)]
		next++
		return result, nil
	}
}

func newCatalogPricer(clock *catalogClock, options pricing.CatalogOptions) *pricing.CatalogPricer {
	options.Now = clock.Now
	pricer, err := pricing.NewCatalogPricer(options)
	Expect(err).ToNot(HaveOccurred())
	return pricer
}

var _ = Describe("Catalog pricer", func() {
	var (
		clock   *catalogClock
		reads   atomic.Int32
		callCtx context.Context
	)

	BeforeEach(func() {
		clock = newCatalogClock()
		reads.Store(0)
		callCtx = context.Background()
	})

	It("serves a CURRENT price within the fresh window without reading the provider again", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		first := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Minute)
		second := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("9.99")))

		Expect(reads.Load()).To(BeEquivalentTo(1))
		Expect(first.Status).To(Equal(pricing.CatalogCurrent))
		Expect(second.Status).To(Equal(pricing.CatalogCurrent))
		Expect(second.Result.Components[0].PerSecond.String()).To(Equal("0.25"))
		Expect(second.AsOf).To(Equal(first.AsOf), "as-of stays the provider read time")
	})

	It("reads the provider again once the fresh window has passed and reports the new read time", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		fetch := scriptedFetch(&reads, covered("0.25"), covered("0.30"))
		first := pricer.Price(callCtx, catalogKey("item"), fetch)
		clock.Advance(time.Minute + time.Second)
		second := pricer.Price(callCtx, catalogKey("item"), fetch)

		Expect(reads.Load()).To(BeEquivalentTo(2))
		Expect(second.Result.Components[0].PerSecond.String()).To(Equal("0.3"))
		Expect(second.AsOf).To(BeTemporally(">", first.AsOf))
	})

	It("serves the retained price as STALE without an as-of time after a provider outage inside the stale window", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Minute + time.Second)
		stale := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonTimeout)))

		Expect(stale.Status).To(Equal(pricing.CatalogStale))
		Expect(stale.Currency).To(Equal("USD"))
		Expect(stale.Result.Components[0].PerSecond.String()).To(Equal("0.25"))
		Expect(stale.AsOf.IsZero()).To(BeTrue())
	})

	It("does not serve a retained price after a confirmed coverage gap", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		gap := pricing.Result{Aggregate: pricing.AggregateGapped, Components: []pricing.ComponentResult{{
			State: pricing.StateGap, Reason: pricing.ReasonCoverageGap,
		}}}
		fetch := scriptedFetch(&reads, covered("0.25"), gap, outage(billing.ReasonUnavailable))
		pricer.Price(callCtx, catalogKey("item"), fetch)
		clock.Advance(time.Minute + time.Second)
		missing := pricer.Price(callCtx, catalogKey("item"), fetch)
		last := pricer.Price(callCtx, catalogKey("item"), fetch)

		Expect(missing.Status).To(Equal(pricing.CatalogUnavailable))
		Expect(last.Status).To(Equal(pricing.CatalogUnavailable))
		Expect(last.Result.Components).To(BeEmpty())
		Expect(reads.Load()).To(BeEquivalentTo(3))
	})

	It("reports UNAVAILABLE with no amount once the stale window has passed", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Hour + time.Second)
		expired := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonUnavailable)))

		Expect(expired.Status).To(Equal(pricing.CatalogUnavailable))
		Expect(expired.Result.Components).To(BeEmpty())
		Expect(expired.AsOf.IsZero()).To(BeTrue())
	})

	It("counts a retained price as stale exactly at the stale boundary and unavailable one tick later", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Hour)
		atBoundary := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonUnavailable)))
		clock.Advance(time.Nanosecond)
		pastBoundary := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonUnavailable)))

		Expect(atBoundary.Status).To(Equal(pricing.CatalogStale))
		Expect(pastBoundary.Status).To(Equal(pricing.CatalogUnavailable))
	})

	DescribeTable("never serves a retained price as STALE for a failure that is not a classified provider outage",
		func(failure pricing.Result) {
			pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
			pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
			clock.Advance(time.Minute + time.Second)
			quote := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, failure))

			Expect(quote.Status).To(Equal(pricing.CatalogUnavailable))
			Expect(quote.Result.Components).To(BeEmpty())
		},
		Entry("a coverage gap", pricing.Result{Aggregate: pricing.AggregateGapped, Components: []pricing.ComponentResult{
			{State: pricing.StateGap, Reason: pricing.ReasonCoverageGap}}}),
		Entry("an ambiguous rate", pricing.Result{Aggregate: pricing.AggregateUnavailable, Components: []pricing.ComponentResult{
			{State: pricing.StateAmbiguous, Reason: pricing.ReasonRateAmbiguous}}}),
		Entry("an unsupported rate shape", pricing.Result{Aggregate: pricing.AggregateUnavailable, Components: []pricing.ComponentResult{
			{State: pricing.StateUnavailable, Reason: pricing.ReasonRateShapeUnsupported}}}),
		Entry("a currency mismatch", pricing.Result{Aggregate: pricing.AggregateUnavailable, Components: []pricing.ComponentResult{
			{State: pricing.StateUnavailable, Reason: pricing.ReasonCurrencyMismatch}}}),
		Entry("an unresolved currency", pricing.Result{Aggregate: pricing.AggregateUnavailable, Components: []pricing.ComponentResult{
			{State: pricing.StateUnavailable, Reason: pricing.ReasonCurrencyUnresolved}}}),
		Entry("an outage mixed with a coverage gap", pricing.Result{Aggregate: pricing.AggregateUnavailable,
			Components: []pricing.ComponentResult{
				{State: pricing.StateUnavailable, Reason: string(billing.ReasonTimeout)},
				{State: pricing.StateGap, Reason: pricing.ReasonCoverageGap},
			}}),
	)

	It("returns UNAVAILABLE without a currency when the request is malformed", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{})
		quote := pricer.Price(callCtx, catalogKey("item"), func(context.Context) (pricing.Result, error) {
			return pricing.Result{Currency: "EUR"}, errors.New("pricing: request has no components")
		})

		Expect(quote.Status).To(Equal(pricing.CatalogUnavailable))
		Expect(quote.Currency).To(BeEmpty())
	})

	It("does not serve a retained price when the caller's context ended before the provider answered", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Minute + time.Second)
		ended, cancel := context.WithCancel(callCtx)
		cancel()
		quote := pricer.Price(ended, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonTimeout)))

		Expect(quote.Status).To(Equal(pricing.CatalogUnavailable))
		retained := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonTimeout)))
		Expect(retained.Status).To(Equal(pricing.CatalogStale))
	})

	It("keeps a retained price after a fetch error", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Minute + time.Second)
		failed := pricer.Price(callCtx, catalogKey("item"), func(context.Context) (pricing.Result, error) {
			return pricing.Result{}, errors.New("provider read failed")
		})
		retained := pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, outage(billing.ReasonTimeout)))

		Expect(failed.Status).To(Equal(pricing.CatalogUnavailable))
		Expect(retained.Status).To(Equal(pricing.CatalogStale))
		Expect(retained.Result.Components[0].PerSecond.String()).To(Equal("0.25"))
	})

	It("shares one provider read among concurrent misses for the same key", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{})
		release := make(chan struct{})
		slow := func(context.Context) (pricing.Result, error) {
			reads.Add(1)
			<-release
			return covered("0.25"), nil
		}

		var wg sync.WaitGroup
		quotes := make([]pricing.CatalogQuote, 10)
		for index := range quotes {
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				quotes[index] = pricer.Price(callCtx, catalogKey("item"), slow)
			}()
		}
		Eventually(reads.Load).Should(BeEquivalentTo(1))
		close(release)
		wg.Wait()

		Expect(reads.Load()).To(BeEquivalentTo(1))
		for _, quote := range quotes {
			Expect(quote.Status).To(Equal(pricing.CatalogCurrent))
		}
	})

	DescribeTable("keeps every key field in the identity of a retained price",
		func(change func(pricing.CatalogKey) pricing.CatalogKey) {
			pricer := newCatalogPricer(clock, pricing.CatalogOptions{})
			pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
			quote := pricer.Price(callCtx, change(catalogKey("item")), scriptedFetch(&reads, covered("0.50")))

			Expect(reads.Load()).To(BeEquivalentTo(2))
			Expect(quote.Result.Components[0].PerSecond.String()).To(Equal("0.5"))
		},
		Entry("another tenant", func(k pricing.CatalogKey) pricing.CatalogKey { k.Tenant = "tenant-b"; return k }),
		Entry("another billing account", func(k pricing.CatalogKey) pricing.CatalogKey { k.Account = "account-b"; return k }),
		Entry("another provider", func(k pricing.CatalogKey) pricing.CatalogKey { k.Provider = "other"; return k }),
		Entry("another catalog item", func(k pricing.CatalogKey) pricing.CatalogKey { k.Item = "other-item"; return k }),
		Entry("a changed default configuration", func(k pricing.CatalogKey) pricing.CatalogKey {
			k.Fingerprint = "fingerprint-b"
			return k
		}),
		Entry("another currency", func(k pricing.CatalogKey) pricing.CatalogKey { k.Currency = "EUR"; return k }),
	)

	It("does not serve another tenant's retained price during an outage", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{FreshTTL: time.Minute, StaleTTL: time.Hour})
		tenantA := catalogKey("item")
		tenantB := catalogKey("item")
		tenantB.Tenant = "tenant-b"
		pricer.Price(callCtx, tenantA, scriptedFetch(&reads, covered("0.25")))
		clock.Advance(time.Minute + time.Second)
		quote := pricer.Price(callCtx, tenantB, scriptedFetch(&reads, outage(billing.ReasonUnavailable)))

		Expect(quote.Status).To(Equal(pricing.CatalogUnavailable))
	})

	It("evicts the least recently used retained price beyond the bound", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{MaxEntries: 2})
		pricer.Price(callCtx, catalogKey("first"), scriptedFetch(&reads, covered("0.1")))
		pricer.Price(callCtx, catalogKey("second"), scriptedFetch(&reads, covered("0.2")))
		pricer.Price(callCtx, catalogKey("third"), scriptedFetch(&reads, covered("0.3")))
		Expect(reads.Load()).To(BeEquivalentTo(3))

		pricer.Price(callCtx, catalogKey("third"), scriptedFetch(&reads, covered("0.3")))
		Expect(reads.Load()).To(BeEquivalentTo(3), "the most recent entry is still retained")
		pricer.Price(callCtx, catalogKey("first"), scriptedFetch(&reads, covered("0.1")))
		Expect(reads.Load()).To(BeEquivalentTo(4), "the least recently used entry was evicted")
	})

	It("starts empty in a new pricer, so nothing is persisted across a restart", func() {
		pricer := newCatalogPricer(clock, pricing.CatalogOptions{})
		pricer.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.25")))
		restarted := newCatalogPricer(clock, pricing.CatalogOptions{})
		quote := restarted.Price(callCtx, catalogKey("item"), scriptedFetch(&reads, covered("0.40")))

		Expect(reads.Load()).To(BeEquivalentTo(2))
		Expect(quote.Result.Components[0].PerSecond.String()).To(Equal("0.4"))
	})

	It("fingerprints a price input by its components, values and order", func() {
		small := []pricing.ComponentRequest{{Service: "compute_instance", Dimension: "instance_type",
			Values: map[string]string{"instance_type": "small", "image": "fedora"}}}
		same := []pricing.ComponentRequest{{Service: "compute_instance", Dimension: "instance_type",
			Values: map[string]string{"image": "fedora", "instance_type": "small"}}}
		large := []pricing.ComponentRequest{{Service: "compute_instance", Dimension: "instance_type",
			Values: map[string]string{"instance_type": "large", "image": "fedora"}}}

		Expect(pricing.Fingerprint(small)).To(Equal(pricing.Fingerprint(same)))
		Expect(pricing.Fingerprint(small)).ToNot(Equal(pricing.Fingerprint(large)))
		Expect(pricing.Fingerprint(small)).ToNot(Equal(pricing.Fingerprint(append(small, large...))))
		Expect(pricing.Fingerprint(small)).ToNot(Equal(pricing.Fingerprint([]pricing.ComponentRequest{small[0], small[0]})))
	})

	It("rejects a stale window shorter than the fresh window and negative bounds", func() {
		_, err := pricing.NewCatalogPricer(pricing.CatalogOptions{FreshTTL: time.Hour, StaleTTL: time.Minute})
		Expect(err).To(HaveOccurred())
		_, err = pricing.NewCatalogPricer(pricing.CatalogOptions{Parallelism: -1})
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Catalog pricer fan-out", func() {
	It("returns results in index order and reports a slow item as not done without failing the others", func() {
		pricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{
			ItemTimeout: 100 * time.Millisecond, ListTimeout: 2 * time.Second, Parallelism: 4,
		})
		Expect(err).ToNot(HaveOccurred())
		values, done := pricing.ForEach(context.Background(), pricer, 3, func(ctx context.Context, index int) int {
			if index == 1 {
				<-ctx.Done()
				return -1
			}
			return index * 10
		})

		Expect(done).To(Equal([]bool{true, false, true}))
		Expect(values[0]).To(Equal(0))
		Expect(values[2]).To(Equal(20))
	})

	It("returns by the list deadline even when an item ignores its context", func() {
		pricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{
			ItemTimeout: 50 * time.Millisecond, ListTimeout: 200 * time.Millisecond, Parallelism: 1,
		})
		Expect(err).ToNot(HaveOccurred())
		release := make(chan struct{})
		defer close(release)
		started := time.Now()
		_, done := pricing.ForEach(context.Background(), pricer, 3, func(context.Context, int) int {
			<-release
			return 1
		})

		Expect(time.Since(started)).To(BeNumerically("<", 2*time.Second))
		Expect(done).To(Equal([]bool{false, false, false}))
	})

	It("reports items that never started before the list deadline as not done", func() {
		pricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{
			ItemTimeout: time.Second, ListTimeout: 150 * time.Millisecond, Parallelism: 1,
		})
		Expect(err).ToNot(HaveOccurred())
		_, done := pricing.ForEach(context.Background(), pricer, 4, func(ctx context.Context, index int) int {
			select {
			case <-time.After(60 * time.Millisecond):
				return index
			case <-ctx.Done():
				return -1
			}
		})

		Expect(done[0]).To(BeTrue())
		Expect(done[len(done)-1]).To(BeFalse())
	})

	It("never runs more calls at once than the parallelism", func() {
		pricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{Parallelism: 2, ItemTimeout: time.Second})
		Expect(err).ToNot(HaveOccurred())
		var inFlight, peak atomic.Int32
		_, done := pricing.ForEach(context.Background(), pricer, 8, func(context.Context, int) int {
			current := inFlight.Add(1)
			for {
				seen := peak.Load()
				if current <= seen || peak.CompareAndSwap(seen, current) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			inFlight.Add(-1)
			return 0
		})

		Expect(peak.Load()).To(BeEquivalentTo(2))
		Expect(done).To(HaveEach(BeTrue()))
	})
})
