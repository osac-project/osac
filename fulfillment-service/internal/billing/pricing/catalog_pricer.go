/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package pricing

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

// Defaults for CatalogOptions. The fresh window stays short so a rate change reaches catalog pages within minutes,
// and the stale window bounds how old an amount may still be shown during a provider outage.
const (
	defaultCatalogFreshTTL    = 5 * time.Minute
	defaultCatalogStaleTTL    = time.Hour
	defaultCatalogItemTimeout = 5 * time.Second
	defaultCatalogListTimeout = 10 * time.Second
	defaultCatalogParallelism = 8
	defaultCatalogMaxEntries  = 1024
)

// CatalogOptions tunes a CatalogPricer. A zero field takes its default; Now defaults to time.Now.
type CatalogOptions struct {
	// FreshTTL is how long a CURRENT price is served without asking the provider again.
	FreshTTL time.Duration
	// StaleTTL is how long a retained price may stand in for a provider outage. It must not be shorter than FreshTTL.
	StaleTTL time.Duration
	// ItemTimeout bounds the pricing of one catalog item.
	ItemTimeout time.Duration
	// ListTimeout bounds one catalog read: no item is awaited past it, however many items the read holds.
	ListTimeout time.Duration
	// Parallelism is the most items priced at once.
	Parallelism int
	// MaxEntries bounds the retained prices; the least recently used are evicted first.
	MaxEntries int
	Now        func() time.Time
}

// CatalogQuote is the price a catalog lookup returns. Status is CURRENT or STALE only when a price is available, and
// UNAVAILABLE otherwise. Result carries the components of a CURRENT or STALE price; Currency is set whenever it is
// known. AsOf is the provider read time and is set only for CURRENT: a STALE price has no as-of time to show.
type CatalogQuote struct {
	Status   CatalogStatus
	Currency string
	Result   Result
	AsOf     time.Time
}

// CatalogStatus is how a CatalogQuote's price may be shown. CatalogCurrent is a price read from the provider within
// the fresh window, CatalogStale a retained price served during a provider outage, and CatalogUnavailable no price.
type CatalogStatus string

const (
	CatalogCurrent     CatalogStatus = "current"
	CatalogStale       CatalogStatus = "stale"
	CatalogUnavailable CatalogStatus = "unavailable"
)

// CatalogPricer prices catalog items against the provider through a per-process cache. It owns the freshness
// policy, the single-flight of concurrent misses and the budgets of a catalog read.
type CatalogPricer struct {
	options CatalogOptions
	cache   *catalogCache
	flights singleflight.Group
}

// NewCatalogPricer builds a CatalogPricer from options, filling every zero field with its default. It fails when a
// bound is negative or the stale window is shorter than the fresh one.
func NewCatalogPricer(options CatalogOptions) (*CatalogPricer, error) {
	if options.FreshTTL == 0 {
		options.FreshTTL = defaultCatalogFreshTTL
	}
	if options.StaleTTL == 0 {
		options.StaleTTL = defaultCatalogStaleTTL
	}
	if options.ItemTimeout == 0 {
		options.ItemTimeout = defaultCatalogItemTimeout
	}
	if options.ListTimeout == 0 {
		options.ListTimeout = defaultCatalogListTimeout
	}
	if options.Parallelism == 0 {
		options.Parallelism = defaultCatalogParallelism
	}
	if options.MaxEntries == 0 {
		options.MaxEntries = defaultCatalogMaxEntries
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.FreshTTL < 0 || options.StaleTTL < 0 || options.ItemTimeout < 0 || options.ListTimeout < 0 ||
		options.Parallelism < 0 || options.MaxEntries < 0 {
		return nil, errors.New("catalog pricing: options must not be negative")
	}
	if options.StaleTTL < options.FreshTTL {
		return nil, errors.New("catalog pricing: stale window must not be shorter than the fresh window")
	}
	return &CatalogPricer{
		options: options,
		cache:   newCatalogCache(options.MaxEntries, options.StaleTTL),
	}, nil
}

// Price returns the catalog price for key. A retained CURRENT price within the fresh window is returned without
// calling fetch. Otherwise concurrent callers for key share one fetch, whose CURRENT result is retained. A classified
// provider outage serves the retained price as STALE while it is inside the stale window. Every other outcome is
// UNAVAILABLE: a coverage gap, an ambiguous or unsupported rate, a currency problem, a malformed request, or a read
// that ended because ctx did. A confirmed non-outage non-CURRENT result evicts the retained price.
func (p *CatalogPricer) Price(ctx context.Context, key CatalogKey,
	fetch func(context.Context) (Result, error)) CatalogQuote {
	if quote, ok := p.fresh(key); ok {
		return quote
	}
	value, _, _ := p.flights.Do(key.flightKey(), func() (any, error) {
		if quote, ok := p.fresh(key); ok {
			return quote, nil
		}
		result, err := fetch(ctx)
		currency := ""
		if err == nil {
			currency = result.Currency
		}
		if err == nil && result.Aggregate == AggregateCurrent {
			asOf := p.options.Now()
			p.cache.store(key, result, asOf)
			return CatalogQuote{Status: CatalogCurrent, Currency: result.Currency, Result: result, AsOf: asOf}, nil
		}
		if err == nil && ctx.Err() == nil && result.Aggregate != AggregateCurrent && !providerOutage(result) {
			p.cache.evict(key)
		}
		if err == nil && ctx.Err() == nil && providerOutage(result) {
			if entry, ok := p.cache.retained(key, p.options.Now()); ok {
				return CatalogQuote{Status: CatalogStale, Currency: entry.result.Currency, Result: entry.result}, nil
			}
		}
		return CatalogQuote{Status: CatalogUnavailable, Currency: currency}, nil
	})
	return value.(CatalogQuote)
}

// fresh returns the retained price as CURRENT when it was read within FreshTTL of now.
func (p *CatalogPricer) fresh(key CatalogKey) (CatalogQuote, bool) {
	now := p.options.Now()
	entry, ok := p.cache.retained(key, now)
	if !ok || now.Sub(entry.readAt) > p.options.FreshTTL {
		return CatalogQuote{}, false
	}
	return CatalogQuote{Status: CatalogCurrent, Currency: entry.result.Currency, Result: entry.result,
		AsOf: entry.readAt}, true
}

// providerOutage reports whether every component that is not COVERED failed because the provider was unavailable or
// timed out. Any gap, ambiguity, unsupported shape or currency problem makes the result a non-outage, so a retained
// price never stands in for it.
func providerOutage(result Result) bool {
	outage := false
	for _, component := range result.Components {
		switch {
		case component.State == StateCovered:
		case component.State == StateUnavailable &&
			(component.Reason == string(billing.ReasonUnavailable) || component.Reason == string(billing.ReasonTimeout)):
			outage = true
		default:
			return false
		}
	}
	return outage
}

// ForEach calls fn for each index in [0, count) with at most the pricer's Parallelism calls in flight. Each call gets
// ItemTimeout, and every call is bounded by a list deadline of ListTimeout derived from ctx. The results are returned
// in index order with done[i] reporting whether index i returned within its budget; an index that did not return, or
// that never started before the list deadline, has done[i] false and a zero value. ForEach returns by the list deadline
// even when fn ignores its context, because a call holding a slot is never waited for past its budget.
func ForEach[T any](ctx context.Context, p *CatalogPricer, count int, fn func(context.Context, int) T) ([]T, []bool) {
	values := make([]T, count)
	done := make([]bool, count)
	listCtx, cancelList := context.WithTimeout(ctx, p.options.ListTimeout)
	defer cancelList()

	type started struct {
		ctx    context.Context
		cancel context.CancelFunc
		out    chan T
	}
	items := make([]started, 0, count)
	defer func() {
		for _, item := range items {
			item.cancel()
		}
	}()
	slots := make(chan struct{}, p.options.Parallelism)
	for index := range count {
		select {
		case slots <- struct{}{}:
		case <-listCtx.Done():
		}
		if listCtx.Err() != nil {
			break
		}
		itemCtx, cancel := context.WithTimeout(listCtx, p.options.ItemTimeout)
		out := make(chan T, 1)
		go func() {
			defer func() { <-slots }()
			out <- fn(itemCtx, index)
		}()
		items = append(items, started{ctx: itemCtx, cancel: cancel, out: out})
	}
	for index, item := range items {
		// A result already produced wins over a budget that expired while earlier items were awaited.
		select {
		case values[index] = <-item.out:
			done[index] = true
			continue
		default:
		}
		select {
		case values[index] = <-item.out:
			done[index] = true
		case <-item.ctx.Done():
		}
	}
	return values, done
}
