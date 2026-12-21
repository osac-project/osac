//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package grpcserver

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/services"
)

var _ = Describe("gRPC server command", func() {
	It("requires TLS, provider trust and VMaaS only when the delegated listener is configured", func() {
		c := runnerContext{flags: Cmd().Flags()}
		c.args.services = &services.Flags{VMaaS: true}
		Expect(c.validateDelegation("")).To(Succeed())
		Expect(c.flags.Set("delegated-listener-address", ":8003")).To(Succeed())
		const issuer = "https://provider.example"
		for _, flag := range []string{"delegated-listener-tls-crt", "delegated-listener-tls-key", "delegated-provider-group", "delegated-client-id"} {
			Expect(c.validateDelegation(issuer)).To(MatchError(ContainSubstring(flag)))
			Expect(c.flags.Set(flag, "configured")).To(Succeed())
		}
		Expect(c.validateDelegation("")).To(HaveOccurred())
		Expect(c.validateDelegation("http://provider.example")).To(HaveOccurred())
		Expect(c.validateDelegation(issuer)).To(Succeed())
		c.args.services.VMaaS = false
		Expect(c.validateDelegation(issuer)).To(HaveOccurred())
	})

	It("does not expose IDP management credentials", func() {
		command := Cmd()
		for _, name := range []string{
			"idp-url",
			"auth-issuer-url",
			"idp-client-id",
			"idp-client-id-file",
			"idp-client-secret",
			"idp-client-secret-file",
		} {
			Expect(command.Flags().Lookup(name)).To(BeNil())
		}
	})

	It("exposes the trusted issuer for the controller OAuth client", func() {
		Expect(Cmd().Flags().Lookup("controller-oauth-issuer")).NotTo(BeNil())
	})
})
