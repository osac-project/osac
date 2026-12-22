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
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"maps"
	"slices"
	"sync"
	"time"
)

// CatalogKey identifies one retained catalog price. A change to any field is a cache miss, so an entry is never served
// for another provider, tenant, billing account, catalog item configuration or currency.
type CatalogKey struct {
	Provider    string
	Tenant      string
	Account     string
	Item        string
	Fingerprint string
	// Currency is the account's base currency, empty when the provider derives the currency from its rate cards.
	Currency string
}

func (k CatalogKey) flightKey() string {
	return fmt.Sprintf("%q\x00%q\x00%q\x00%q\x00%q\x00%q", k.Provider, k.Tenant, k.Account, k.Item, k.Fingerprint, k.Currency)
}

// Fingerprint returns a stable hash of a price input: each component's service, dimension and configured values, in
// request order. Two configurations that price differently never share a fingerprint.
func Fingerprint(components []ComponentRequest) string {
	digest := sha256.New()
	for _, component := range components {
		writeFingerprintField(digest, component.Service)
		writeFingerprintField(digest, component.Dimension)
		for _, dimension := range slices.Sorted(maps.Keys(component.Values)) {
			writeFingerprintField(digest, dimension)
			writeFingerprintField(digest, component.Values[dimension])
		}
		writeFingerprintField(digest, "")
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func writeFingerprintField(digest hash.Hash, value string) {
	fmt.Fprintf(digest, "%q\x00", value)
}

// catalogEntry is one successful CURRENT resolution and the time the provider was read for it.
type catalogEntry struct {
	key    CatalogKey
	result Result
	readAt time.Time
}

// catalogCache is a size-limited LRU of successful catalog reads kept in process memory only. Expiry is checked by
// the caller against the entry's read time, so the cache itself never decides freshness.
type catalogCache struct {
	mu         sync.Mutex
	order      *list.List
	entries    map[CatalogKey]*list.Element
	maxEntries int
	stale      time.Duration
}

func newCatalogCache(maxEntries int, stale time.Duration) *catalogCache {
	return &catalogCache{
		order:      list.New(),
		entries:    make(map[CatalogKey]*list.Element),
		maxEntries: maxEntries,
		stale:      stale,
	}
}

// retained returns the entry for key and marks it most recently used. An entry older than the stale window is evicted
// and reported as absent.
func (c *catalogCache) retained(key CatalogKey, now time.Time) (*catalogEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	entry := element.Value.(*catalogEntry)
	if now.Sub(entry.readAt) > c.stale {
		c.order.Remove(element)
		delete(c.entries, key)
		return nil, false
	}
	c.order.MoveToFront(element)
	return entry, true
}

// store retains a successful read, evicting the least recently used entries beyond the bound.
func (c *catalogCache) store(key CatalogKey, result Result, readAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := &catalogEntry{key: key, result: result, readAt: readAt}
	if element, ok := c.entries[key]; ok {
		element.Value = entry
		c.order.MoveToFront(element)
	} else {
		c.entries[key] = c.order.PushFront(entry)
	}
	for c.order.Len() > c.maxEntries {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*catalogEntry).key)
	}
}

func (c *catalogCache) evict(key CatalogKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.entries[key]; ok {
		c.order.Remove(element)
		delete(c.entries, key)
	}
}
