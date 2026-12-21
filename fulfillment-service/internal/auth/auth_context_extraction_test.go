/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	"github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bootstrap cloud provider admin identity", func() {
	const broker = "https://keycloak.example.test/realms/osac"
	const otherBroker = "https://another-keycloak.example.test/realms/osac"

	table.DescribeTable("selects the bootstrap issuer from trusted OIDC issuers",
		func(trusted []string, configured, expected string) {
			issuer, err := ResolveBootstrapAdminIssuer(trusted, configured)
			Expect(err).NotTo(HaveOccurred())
			Expect(issuer).To(Equal(expected))
		},
		table.Entry("no trusted issuers", nil, "", ""),
		table.Entry("one trusted issuer", []string{broker}, "", broker),
		table.Entry("several issuers without a selection", []string{broker, otherBroker}, "", ""),
		table.Entry("explicit selection among several issuers", []string{broker, otherBroker}, otherBroker, otherBroker),
	)

	It("rejects a bootstrap issuer outside the trusted list", func() {
		issuer, err := ResolveBootstrapAdminIssuer([]string{broker}, otherBroker)
		Expect(err).To(MatchError("issuer must be one of the trusted token issuers"))
		Expect(issuer).To(BeEmpty())
	})

	table.DescribeTable("requires a human admin token from the configured broker",
		func(overrides jwt.MapClaims, username, wantID string) {
			claims := jwt.MapClaims{
				"preferred_username": "alice", "groups": []any{"admins"},
				"iss": broker, "aud": []any{Audience}, "sub": "keycloak-alice",
			}
			for name, value := range overrides {
				claims[name] = value
			}
			ctx := ContextWithToken(context.Background(), &jwt.Token{Claims: claims})
			Expect(BootstrapAdminKeycloakID(ctx, broker, username)).To(Equal(wantID))
		},
		table.Entry("accepts the verified bootstrap group", nil, "alice", "keycloak-alice"),
		table.Entry("accepts the Keycloak root group path", jwt.MapClaims{
			"groups": []any{"/admins"},
		}, "alice", "keycloak-alice"),
		table.Entry("rejects an ordinary tenant group", jwt.MapClaims{"groups": []any{"tenant-admins"}}, "alice", ""),
		table.Entry("rejects a nested admins group", jwt.MapClaims{"groups": []any{"/tenant/admins"}}, "alice", ""),
		table.Entry("rejects a realm role alone", jwt.MapClaims{
			"groups": nil, "realm_access": map[string]any{"roles": []any{CloudProviderAdminRole}},
		}, "alice", ""),
		table.Entry("rejects a different issuer", jwt.MapClaims{"iss": "https://somewhere.example/realms/osac"}, "alice", ""),
		table.Entry("rejects a different audience", jwt.MapClaims{"aud": "keycloak"}, "alice", ""),
		table.Entry("requires a subject", jwt.MapClaims{"sub": ""}, "alice", ""),
		table.Entry("requires a matching username", nil, "bob", ""),
		table.Entry("rejects a platform service account", jwt.MapClaims{
			"preferred_username": "service-account-osac-admin", "azp": "osac-admin",
		}, "service-account-osac-admin", ""),
		table.Entry("rejects a managed client", jwt.MapClaims{"osac_tenant": "system"}, "alice", ""),
		table.Entry("rejects a Kubernetes service account", jwt.MapClaims{"kubernetes.io": map[string]any{}}, "alice", ""),
	)
})

var _ = Describe("Auth context extraction", func() {
	table.DescribeTable("rejects a malformed JWT identity claim",
		func(claims jwt.MapClaims) {
			result, err := ExtractAuthContext(&jwt.Token{Claims: claims})
			Expect(err).To(MatchError(jwt.ErrInvalidType))
			Expect(result).To(BeNil())
		},
		table.Entry("non-string issuer", jwt.MapClaims{"iss": true}),
		table.Entry("non-string subject", jwt.MapClaims{"sub": true}),
	)

	It("maps tenant-scoped OAuth client credentials to a tenant subject", func() {
		token := &jwt.Token{Claims: jwt.MapClaims{
			"iss":         "https://keycloak.example/realms/osac",
			"client_id":   "osac-sa-tenant-account",
			"osac_tenant": "tenant-a",
		}}

		result, err := ExtractAuthContext(token)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.AuthMethod).To(Equal("jwt"))
		Expect(result.Issuer).To(Equal("https://keycloak.example/realms/osac"))
		Expect(result.Username).To(Equal("osac-sa-tenant-account"))
		Expect(result.Organization).To(Equal([]any{"tenant-a"}))
	})

	It("prefers user identity and organization claims when present", func() {
		token := &jwt.Token{Claims: jwt.MapClaims{
			"preferred_username": "alice",
			"azp":                "tenant-app",
			"aud":                []any{Audience, "tenant-app"},
			"client_id":          "osac-sa-tenant-account",
			"organization":       []any{"tenant-from-organization"},
			"osac_tenant":        "tenant-from-client",
		}}

		result, err := ExtractAuthContext(token)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.AuthorizedParty).To(Equal("tenant-app"))
		Expect(result.ClientID).To(Equal("osac-sa-tenant-account"))
		Expect(result.Audiences).To(Equal([]string{Audience, "tenant-app"}))
		Expect(result.Username).To(Equal("alice"))
		Expect(result.Organization).To(Equal([]any{"tenant-from-organization"}))
	})

	It("does not treat an unscoped OAuth client as a tenant subject", func() {
		token := &jwt.Token{Claims: jwt.MapClaims{
			"client_id": "unscoped-client",
		}}

		result, err := ExtractAuthContext(token)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Username).To(BeEmpty())
		Expect(result.Organization).To(BeNil())
	})
})
