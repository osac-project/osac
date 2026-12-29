/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"io"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Capabilities server", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				AddAutnTrustedTokenIssuers("https://my-issuer.com").
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewCapabilitiesServer().
				AddAutnTrustedTokenIssuers("https://my-issuer.com").
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		DescribeTable("returns enabled services for public and private APIs",
			func(flags services.Flags, expectedPublic []publicv1.ServiceTier, expectedPrivate []privatev1.ServiceTier) {
				publicServer, err := NewCapabilitiesServer().
					SetLogger(logger).
					SetServiceFlags(&flags).
					Build()
				Expect(err).ToNot(HaveOccurred())

				publicResponse, err := publicServer.Get(ctx, &publicv1.CapabilitiesGetRequest{})
				Expect(err).ToNot(HaveOccurred())
				Expect(publicResponse.GetEnabledServices()).To(Equal(expectedPublic))

				privateServer, err := NewPrivateCapabilitiesServer().
					SetLogger(logger).
					SetServiceFlags(&flags).
					Build()
				Expect(err).ToNot(HaveOccurred())

				privateResponse, err := privateServer.Get(ctx, &privatev1.CapabilitiesGetRequest{})
				Expect(err).ToNot(HaveOccurred())
				Expect(privateResponse.GetEnabledServices()).To(Equal(expectedPrivate))
			},
			Entry("selective services", services.Flags{CaaS: true, VMaaS: true},
				[]publicv1.ServiceTier{
					publicv1.ServiceTier_SERVICE_TIER_CAAS,
					publicv1.ServiceTier_SERVICE_TIER_VMAAS,
				},
				[]privatev1.ServiceTier{
					privatev1.ServiceTier_SERVICE_TIER_CAAS,
					privatev1.ServiceTier_SERVICE_TIER_VMAAS,
				},
			),
			Entry("all services", services.Flags{CaaS: true, VMaaS: true, BMaaS: true, MaaS: true},
				[]publicv1.ServiceTier{
					publicv1.ServiceTier_SERVICE_TIER_CAAS,
					publicv1.ServiceTier_SERVICE_TIER_VMAAS,
					publicv1.ServiceTier_SERVICE_TIER_BMAAS,
					publicv1.ServiceTier_SERVICE_TIER_MAAS,
				},
				[]privatev1.ServiceTier{
					privatev1.ServiceTier_SERVICE_TIER_CAAS,
					privatev1.ServiceTier_SERVICE_TIER_VMAAS,
					privatev1.ServiceTier_SERVICE_TIER_BMAAS,
					privatev1.ServiceTier_SERVICE_TIER_MAAS,
				},
			),
		)

		It("Returns no token issuer", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			issuers := response.GetAuthn().GetTrustedTokenIssuers()
			Expect(issuers).To(BeEmpty())
		})

		It("Returns one token issuer", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				AddAutnTrustedTokenIssuers("https://my-issuer.com").
				Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			issuers := response.GetAuthn().GetTrustedTokenIssuers()
			Expect(issuers).To(Equal([]string{"https://my-issuer.com"}))
		})

		It("Returns two token issuers", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				AddAutnTrustedTokenIssuers(
					"https://my-issuer.com",
					"https://your-issuer.com",
				).
				Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			issuers := response.GetAuthn().GetTrustedTokenIssuers()
			Expect(issuers).To(HaveExactElements(
				"https://my-issuer.com",
				"https://your-issuer.com",
			))
		})

		It("Sorts the token issuers", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				AddAutnTrustedTokenIssuers(
					"https://your-issuer.com",
					"https://my-issuer.com",
				).
				Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			issuers := response.GetAuthn().GetTrustedTokenIssuers()
			Expect(issuers).To(HaveExactElements(
				"https://my-issuer.com",
				"https://your-issuer.com",
			))
		})

		It("Removes duplicates from the token issuers", func() {
			server, err := NewCapabilitiesServer().
				SetLogger(logger).
				AddAutnTrustedTokenIssuers(
					"https://my-issuer.com",
					"https://your-issuer.com",
					"https://my-issuer.com",
				).
				Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			issuers := response.GetAuthn().GetTrustedTokenIssuers()
			Expect(issuers).To(HaveExactElements(
				"https://my-issuer.com",
				"https://your-issuer.com",
			))
		})
	})
})

var _ = Describe("Networking capabilities", func() {
	const (
		pending = privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING
		ready   = privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY
		failed  = privatev1.NetworkClassState_NETWORK_CLASS_STATE_FAILED
	)

	var (
		publicServer  *CapabilitiesServer
		privateServer *PrivateCapabilitiesServer
		logs          *gbytes.Buffer
		now           time.Time
	)

	// buildServers creates both servers with a clock that only the spec moves.
	buildServers := func(provisioningEnabled bool) {
		GinkgoHelper()
		logs = gbytes.NewBuffer()
		serverLogger, err := logging.NewLogger().SetWriter(io.MultiWriter(GinkgoWriter, logs)).Build()
		Expect(err).ToNot(HaveOccurred())
		publicServer, err = NewCapabilitiesServer().
			SetLogger(serverLogger).
			SetNetworkingProvisioningEnabled(provisioningEnabled).
			Build()
		Expect(err).ToNot(HaveOccurred())
		privateServer, err = NewPrivateCapabilitiesServer().
			SetLogger(serverLogger).
			SetNetworkingProvisioningEnabled(provisioningEnabled).
			Build()
		Expect(err).ToNot(HaveOccurred())
		now = time.Now()
		clock := func() time.Time { return now }
		publicServer.networking.cache.now = clock
		privateServer.networking.cache.now = clock
	}

	expectSecondaryInterfaces := func(expected bool) {
		GinkgoHelper()
		publicResponse, err := publicServer.Get(ctx, &publicv1.CapabilitiesGetRequest{})
		Expect(err).ToNot(HaveOccurred())
		Expect(publicResponse.HasNetworking()).To(BeTrue())
		Expect(publicResponse.GetNetworking().GetSecondaryInterfaces()).To(Equal(expected), "public API")
		privateResponse, err := privateServer.Get(ctx, &privatev1.CapabilitiesGetRequest{})
		Expect(err).ToNot(HaveOccurred())
		Expect(privateResponse.HasNetworking()).To(BeTrue())
		Expect(privateResponse.GetNetworking().GetSecondaryInterfaces()).To(Equal(expected), "private API")
	}

	// seedCommitted commits a NetworkClass, because the servers read it in a transaction of their own.
	seedCommitted := func(state privatev1.NetworkClassState, secondaryManager string) *privatev1.NetworkClass {
		GinkgoHelper()
		networkClass := seedNetworkClass(state)
		if secondaryManager != "" {
			networkClass.SetSecondaryK8SManager(secondaryManager)
			response, err := fixtureDAO[*privatev1.NetworkClass]().Update().SetObject(networkClass).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			networkClass = response.GetObject()
		}
		commitSuiteTxFixtures()
		return networkClass
	}

	DescribeTable("reports secondary interfaces on both APIs",
		func(provisioningEnabled bool, state privatev1.NetworkClassState, secondaryManager string, expected bool) {
			seedCommitted(state, secondaryManager)
			buildServers(provisioningEnabled)
			expectSecondaryInterfaces(expected)
		},
		Entry("READY with a secondary manager", true, ready, "openperouter_evpn", true),
		Entry("READY without a secondary manager", true, ready, "", false),
		Entry("PENDING with a secondary manager", true, pending, "openperouter_evpn", false),
		Entry("FAILED with a secondary manager", true, failed, "openperouter_evpn", false),
		Entry("provider networking disabled", false, ready, "openperouter_evpn", false),
	)

	It("reports no secondary interfaces without a NetworkClass", func() {
		commitSuiteTxFixtures()
		buildServers(true)
		expectSecondaryInterfaces(false)
		Expect(logs.Contents()).To(BeEmpty())
	})

	It("follows the NetworkClass without a restart once the cached value expires", func() {
		networkClass := seedCommitted(pending, "openperouter_evpn")
		buildServers(true)
		expectSecondaryInterfaces(false)

		networkClass.GetStatus().SetState(ready)
		_, err := database.WithNewTx(ctx, func(ctx context.Context) (any, error) {
			return fixtureDAO[*privatev1.NetworkClass]().Update().SetObject(networkClass).Do(ctx)
		})
		Expect(err).ToNot(HaveOccurred())

		now = now.Add(networkingCapabilitiesCacheTTL - time.Nanosecond)
		expectSecondaryInterfaces(false)
		now = now.Add(time.Nanosecond)
		expectSecondaryInterfaces(true)
	})

	It("logs a failed lookup, reports no secondary interfaces and recovers", func() {
		seedCommitted(ready, "openperouter_evpn")
		buildServers(true)
		_, err := testPool.Exec(ctx, "alter table network_classes rename to network_classes_hidden")
		Expect(err).ToNot(HaveOccurred())
		expectSecondaryInterfaces(false)
		Expect(logs).To(gbytes.Say("Failed to look up the NetworkClass"))

		_, err = testPool.Exec(ctx, "alter table network_classes_hidden rename to network_classes")
		Expect(err).ToNot(HaveOccurred())
		now = now.Add(networkingCapabilitiesCacheTTL)
		expectSecondaryInterfaces(true)
	})

	It("caches the failure of a lookup that times out", func() {
		seedCommitted(ready, "openperouter_evpn")
		buildServers(true)
		lockTx, err := testPool.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func(ctx context.Context) {
			_ = lockTx.Rollback(ctx)
		})
		_, err = lockTx.Exec(ctx, "lock table network_classes in access exclusive mode")
		Expect(err).ToNot(HaveOccurred())
		expectSecondaryInterfaces(false)
		Expect(lockTx.Rollback(ctx)).To(Succeed())

		// The table is readable again, so only a cached failure still reports false.
		expectSecondaryInterfaces(false)
		Expect(strings.Count(string(logs.Contents()), "Failed to look up the NetworkClass")).To(Equal(2),
			"expected one failed lookup per server")
		now = now.Add(networkingCapabilitiesCacheTTL)
		expectSecondaryInterfaces(true)
	})

	It("does not read through the transaction of the request", func() {
		seedCommitted(ready, "openperouter_evpn")
		buildServers(true)
		requestTx, err := tm.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = requestTx.Exec(ctx, "select 1")
		Expect(err).ToNot(HaveOccurred())
		Expect(requestTx.End(ctx)).To(Succeed())
		ctx = database.TxIntoContext(ctx, requestTx)
		expectSecondaryInterfaces(true)
	})
})
