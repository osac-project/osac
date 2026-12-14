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
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/spf13/pflag"
)

// Names of the catalog pricing flags. LoadOptions reads each setting by its flag name.
const (
	FlagCatalogFreshTTLSeconds    = "billing-catalog-fresh-ttl-seconds"
	FlagCatalogStaleTTLSeconds    = "billing-catalog-stale-ttl-seconds"
	FlagCatalogItemTimeoutSeconds = "billing-catalog-item-timeout-seconds"
	FlagCatalogListTimeoutSeconds = "billing-catalog-list-timeout-seconds"
	FlagCatalogParallelism        = "billing-catalog-parallelism"
	FlagCatalogMaxEntries         = "billing-catalog-max-entries"
)

// AddFlags adds the catalog pricing flags to flags. Every flag is empty when unset, so the defaults stay in
// LoadOptions.
func AddFlags(flags *pflag.FlagSet) {
	_ = flags.String(FlagCatalogFreshTTLSeconds, "", catalogFreshTTLSecondsFlagHelp)
	_ = flags.String(FlagCatalogStaleTTLSeconds, "", catalogStaleTTLSecondsFlagHelp)
	_ = flags.String(FlagCatalogItemTimeoutSeconds, "", catalogItemTimeoutSecondsFlagHelp)
	_ = flags.String(FlagCatalogListTimeoutSeconds, "", catalogListTimeoutSecondsFlagHelp)
	_ = flags.String(FlagCatalogParallelism, "", catalogParallelismFlagHelp)
	_ = flags.String(FlagCatalogMaxEntries, "", catalogMaxEntriesFlagHelp)
}

// Help text of the catalog pricing flags. Each one states the default that LoadOptions applies when it is empty.
const catalogFreshTTLSecondsFlagHelp = `
_SECONDS_ - How long a current catalog price is served without asking the billing provider again. One or more. Defaults to 300.
`

const catalogStaleTTLSecondsFlagHelp = `
_SECONDS_ - How long a retained price may stand in for a provider outage. One or more, at least the fresh window. Defaults to 3600.
`

const catalogItemTimeoutSecondsFlagHelp = `
_SECONDS_ - Budget for pricing one catalog item. One or more. Defaults to 5.
`

const catalogListTimeoutSecondsFlagHelp = `
_SECONDS_ - Budget for one catalog read; no item is awaited past it. One or more. Defaults to 10.
`

const catalogParallelismFlagHelp = `
_COUNT_ - Most catalog items priced at once. One or more. Defaults to 8.
`

const catalogMaxEntriesFlagHelp = `
_COUNT_ - Most catalog prices retained; the least recently used are evicted first. One or more. Defaults to 1024.
`

// LoadOptions builds the CatalogOptions from the flags that AddFlags registered. An empty flag keeps its default.
// Any other value must be a whole number of one or more, and the durations must fit in a time.Duration. The options
// are checked by NewCatalogPricer, so a stale window shorter than the fresh one is rejected here. Call it before any
// server is built, so that an invalid setting stops the service at startup.
func LoadOptions(flags *pflag.FlagSet) (CatalogOptions, error) {
	freshTTL, err := durationFlag(flags, FlagCatalogFreshTTLSeconds)
	if err != nil {
		return CatalogOptions{}, err
	}
	staleTTL, err := durationFlag(flags, FlagCatalogStaleTTLSeconds)
	if err != nil {
		return CatalogOptions{}, err
	}
	itemTimeout, err := durationFlag(flags, FlagCatalogItemTimeoutSeconds)
	if err != nil {
		return CatalogOptions{}, err
	}
	listTimeout, err := durationFlag(flags, FlagCatalogListTimeoutSeconds)
	if err != nil {
		return CatalogOptions{}, err
	}
	parallelism, err := countFlag(flags, FlagCatalogParallelism)
	if err != nil {
		return CatalogOptions{}, err
	}
	maxEntries, err := countFlag(flags, FlagCatalogMaxEntries)
	if err != nil {
		return CatalogOptions{}, err
	}
	options := CatalogOptions{
		FreshTTL:    freshTTL,
		StaleTTL:    staleTTL,
		ItemTimeout: itemTimeout,
		ListTimeout: listTimeout,
		Parallelism: parallelism,
		MaxEntries:  maxEntries,
	}
	if _, err := NewCatalogPricer(options); err != nil {
		return CatalogOptions{}, fmt.Errorf("invalid catalog pricing flags: %w", err)
	}
	return options, nil
}

// durationFlag returns the named flag as a duration in seconds, or zero when the flag is empty.
func durationFlag(flags *pflag.FlagSet, name string) (time.Duration, error) {
	const maxSeconds = math.MaxInt64 / int64(time.Second)
	seconds, err := countFlag(flags, name)
	if err != nil {
		return 0, err
	}
	if int64(seconds) > maxSeconds {
		return 0, fmt.Errorf("--%s is too large", name)
	}
	return time.Duration(seconds) * time.Second, nil
}

// countFlag returns the named flag as an integer of one or more, or zero when the flag is empty.
func countFlag(flags *pflag.FlagSet, name string) (int, error) {
	value, err := flags.GetString(name)
	if err != nil {
		return 0, err
	}
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("--%s must be a whole number of one or more", name)
	}
	return n, nil
}
