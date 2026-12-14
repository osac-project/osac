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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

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

var _ = Describe("Capabilities networking", func() {
	var publicServer *CapabilitiesServer
	var privateServer *PrivateCapabilitiesServer

	buildServers := func(provisioningEnabled bool, ttl time.Duration) {
		var err error
		publicServer, err = NewCapabilitiesServer().
			SetLogger(logger).
			SetNetworkingProvisioningEnabled(provisioningEnabled).
			SetNetworkingCacheTTL(ttl).
			Build()
		Expect(err).ToNot(HaveOccurred())
		privateServer, err = NewPrivateCapabilitiesServer().
			SetLogger(logger).
			SetNetworkingProvisioningEnabled(provisioningEnabled).
			SetNetworkingCacheTTL(ttl).
			Build()
		Expect(err).ToNot(HaveOccurred())
	}

	secondaryInterfaces := func(callCtx context.Context) (bool, bool) {
		publicResponse, err := publicServer.Get(callCtx, &publicv1.CapabilitiesGetRequest{})
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		privateResponse, err := privateServer.Get(callCtx, &privatev1.CapabilitiesGetRequest{})
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		return publicResponse.GetNetworking().GetSecondaryInterfaces(),
			privateResponse.GetNetworking().GetSecondaryInterfaces()
	}

	markNetworkClassReady := func(networkClass *privatev1.NetworkClass) {
		updated := proto.Clone(networkClass).(*privatev1.NetworkClass)
		updated.GetStatus().SetState(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY)
		_, err := fixtureDAO[*privatev1.NetworkClass]().Update().SetObject(updated).Do(ctx)
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
	}

	It("reports false on both APIs without a NetworkClass", func() {
		buildServers(true, 0)
		public, private := secondaryInterfaces(ctx)
		Expect(public).To(BeFalse())
		Expect(private).To(BeFalse())
	})

	DescribeTable("reports the state of the NetworkClass",
		func(state privatev1.NetworkClassState, secondary string, provisioningEnabled, want bool) {
			seedNetworkClassWithSecondary(state, secondary)
			buildServers(provisioningEnabled, 0)
			public, private := secondaryInterfaces(ctx)
			Expect(public).To(Equal(want))
			Expect(private).To(Equal(want))
		},
		Entry("PENDING with a secondary manager", privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING,
			"openperouter_evpn", true, false),
		Entry("FAILED with a secondary manager", privatev1.NetworkClassState_NETWORK_CLASS_STATE_FAILED,
			"openperouter_evpn", true, false),
		Entry("READY without a secondary manager", privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
			"", true, false),
		Entry("READY with a secondary manager", privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
			"openperouter_evpn", true, true),
		Entry("READY with a secondary manager but provider networking disabled",
			privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY, "openperouter_evpn", false, false),
	)

	It("follows the NetworkClass at runtime without a restart", func() {
		networkClass := seedNetworkClassWithSecondary(
			privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING, "openperouter_evpn")
		buildServers(true, 0)
		public, private := secondaryInterfaces(ctx)
		Expect(public).To(BeFalse())
		Expect(private).To(BeFalse())

		markNetworkClassReady(networkClass)

		public, private = secondaryInterfaces(ctx)
		Expect(public).To(BeTrue())
		Expect(private).To(BeTrue())
	})

	It("serves the value from memory for its time to live", func() {
		networkClass := seedNetworkClassWithSecondary(
			privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING, "openperouter_evpn")
		publicCache, err := NewCapabilitiesServer().
			SetLogger(logger).
			SetNetworkingProvisioningEnabled(true).
			SetNetworkingCacheTTL(200 * time.Millisecond).
			Build()
		Expect(err).ToNot(HaveOccurred())

		secondary := func() bool {
			response, err := publicCache.Get(ctx, &publicv1.CapabilitiesGetRequest{})
			Expect(err).ToNot(HaveOccurred())
			return response.GetNetworking().GetSecondaryInterfaces()
		}
		Expect(secondary()).To(BeFalse())

		updated := proto.Clone(networkClass).(*privatev1.NetworkClass)
		updated.GetStatus().SetState(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY)
		_, err = fixtureDAO[*privatev1.NetworkClass]().Update().SetObject(updated).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(secondary()).To(BeFalse(), "the cached value is served before it expires")
		Eventually(secondary, time.Second, 20*time.Millisecond).Should(BeTrue(),
			"the value follows the NetworkClass once the cache expires")
	})

	It("reports false and does not fail when the lookup fails", func() {
		seedNetworkClassWithSecondary(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY, "openperouter_evpn")
		buildServers(true, 0)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		public, private := secondaryInterfaces(cancelled)
		Expect(public).To(BeFalse())
		Expect(private).To(BeFalse())
	})
})
