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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// declaredCapabilityAdapter reports a caller-chosen capability list and probe result on top of the deterministic
// fake, so a spec pins what the status API reports without scripting a wallet scenario.
type declaredCapabilityAdapter struct {
	*billingfake.Fake
	capabilities []billing.Capability
	healthErr    error
}

// Capabilities returns the declared capabilities, in declaration order.
func (a *declaredCapabilityAdapter) Capabilities() []billing.Capability {
	return a.capabilities
}

// HealthCheck returns the scripted probe result.
func (a *declaredCapabilityAdapter) HealthCheck(context.Context) error {
	return a.healthErr
}

var _ = Describe("Private billing provider statuses", func() {
	rpcContext := func() context.Context {
		return auth.ContextWithSubject(database.TxManagerIntoContext(context.Background(), tm),
			&auth.Subject{User: "admin", Tenants: auth.AllTenants})
	}

	build := func(provider *billing.Provider) *PrivateBillingProviderStatusesServer {
		server, err := NewPrivateBillingProviderStatusesServer().
			SetLogger(logger).
			SetProvider(provider).
			Build()
		Expect(err).ToNot(HaveOccurred())
		return server
	}

	get := func(server *PrivateBillingProviderStatusesServer) *privatev1.BillingProviderStatus {
		response, err := billingRPC(rpcContext(), server.Get, &privatev1.BillingProviderStatusesGetRequest{})
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	It("requires a logger and a provider", func() {
		_, err := NewPrivateBillingProviderStatusesServer().SetProvider(billing.NewProvider("", nil, nil)).Build()
		Expect(err).To(MatchError("logger is mandatory"))
		_, err = NewPrivateBillingProviderStatusesServer().SetLogger(logger).Build()
		Expect(err).To(MatchError("provider is mandatory"))
	})

	It("reports no capabilities when billing is not configured", func() {
		status := get(build(billing.NewProvider("", nil, nil)))
		Expect(status.GetState()).To(
			Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_NOT_CONFIGURED))
		Expect(status.GetSupportedCapabilities()).To(BeEmpty())
		Expect(status.GetProviderKey()).To(BeEmpty())
	})

	It("reports the adapter's declared capabilities in a stable order", func() {
		adapter := &declaredCapabilityAdapter{
			Fake: billingfake.New(billingfake.Scenario{}),
			// Declared in reverse to prove the response order is canonical rather than incidental.
			capabilities: []billing.Capability{billing.CapabilitySpendStatus, billing.CapabilityPricing},
		}
		status := get(build(billing.NewProvider(billing.KeyM360, adapter, nil)))
		Expect(status.GetState()).To(
			Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_AVAILABLE))
		Expect(status.GetProviderKey()).To(Equal(billing.KeyM360))
		Expect(status.GetSupportedCapabilities()).To(Equal([]privatev1.BillingProviderCapability{
			privatev1.BillingProviderCapability_BILLING_PROVIDER_CAPABILITY_PRICING,
			privatev1.BillingProviderCapability_BILLING_PROVIDER_CAPABILITY_SPEND_STATUS,
		}))
	})

	It("reports a provider without wallet reads without the spend-status capability", func() {
		adapter := &declaredCapabilityAdapter{
			Fake:         billingfake.New(billingfake.Scenario{}),
			capabilities: []billing.Capability{billing.CapabilityPricing},
		}
		status := get(build(billing.NewProvider(billing.KeyM360, adapter, nil)))
		Expect(status.GetSupportedCapabilities()).To(Equal([]privatev1.BillingProviderCapability{
			privatev1.BillingProviderCapability_BILLING_PROVIDER_CAPABILITY_PRICING,
		}))
	})

	It("keeps the declared capabilities when the probe fails", func() {
		adapter := &declaredCapabilityAdapter{
			Fake:         billingfake.New(billingfake.Scenario{}),
			capabilities: []billing.Capability{billing.CapabilityPricing, billing.CapabilitySpendStatus},
			healthErr:    billing.NewError(billing.ReasonTimeout, "HealthCheck", true, 0),
		}
		status := get(build(billing.NewProvider(billing.KeyM360, adapter, nil)))
		Expect(status.GetState()).To(
			Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_UNAVAILABLE))
		Expect(status.GetMessage()).ToNot(BeEmpty())
		Expect(status.GetSupportedCapabilities()).To(HaveLen(2))
	})

	It("declares nothing when the configured adapter could not be built", func() {
		provider := billing.NewProvider(billing.KeyM360, nil, errors.New("unreadable credential"))
		status := get(build(provider))
		Expect(status.GetState()).To(
			Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_UNAVAILABLE))
		Expect(status.GetSupportedCapabilities()).To(BeEmpty())
	})
})
