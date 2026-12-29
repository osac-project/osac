/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Metric names of the catalog pricing outcome and latency. Their labels are the provider and the pricing state only,
// never a tenant, billing account, catalog item or correlation id.
const (
	catalogPricingTotalMetricName    = "osac_fulfillment_billing_catalog_pricing_total"
	catalogPricingDurationMetricName = "osac_fulfillment_billing_catalog_pricing_duration_seconds"
)

// catalogPricingMetrics counts each catalog pricing the public catalog returns by state and times its resolution.
type catalogPricingMetrics struct {
	provider string
	total    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// newCatalogPricingMetrics builds the outcome counter and latency histogram for provider. With a registerer it
// registers them or reuses the ones already registered, so catalog servers sharing a registerer share one series set.
func newCatalogPricingMetrics(registerer prometheus.Registerer, provider string) (*catalogPricingMetrics, error) {
	total := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: catalogPricingTotalMetricName,
		Help: "Catalog item prices returned by the public catalog, by provider and state (current, stale or unavailable).",
	}, []string{"provider", "state"})
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    catalogPricingDurationMetricName,
		Help:    "Time taken to resolve one catalog item price, by provider and state.",
		Buckets: prometheus.DefBuckets,
	}, []string{"provider", "state"})
	if registerer != nil {
		var err error
		if total, err = registerOrReuse(registerer, total); err != nil {
			return nil, err
		}
		if duration, err = registerOrReuse(registerer, duration); err != nil {
			return nil, err
		}
	}
	return &catalogPricingMetrics{provider: provider, total: total, duration: duration}, nil
}

// record counts one returned pricing by its status and observes how long its resolution took.
func (m *catalogPricingMetrics) record(status publicv1.CatalogPricingStatus, elapsed time.Duration) {
	state := catalogPricingStateLabel(status)
	m.total.WithLabelValues(m.provider, state).Inc()
	m.duration.WithLabelValues(m.provider, state).Observe(elapsed.Seconds())
}

func catalogPricingStateLabel(status publicv1.CatalogPricingStatus) string {
	switch status {
	case publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT:
		return "current"
	case publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_STALE:
		return "stale"
	default:
		return "unavailable"
	}
}
