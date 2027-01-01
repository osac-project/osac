/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package idp

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

var _ = Describe("Organization domain routing", func() {
	DescribeTable("applies explicit route ownership in a populated realm",
		func(
			domain TenantDomain,
			providers []*IdentityProvider,
			removedAliases []string,
			expected TenantDomain,
		) {
			domains := []TenantDomain{domain}
			applyOrganizationDomainRouting(domains, providers, removedAliases...)
			Expect(domains).To(Equal([]TenantDomain{expected}))
		},
		Entry("assigns an empty route to the sole enabled linked provider",
			TenantDomain{Name: "example.com"},
			[]*IdentityProvider{{Alias: "linked-oidc", Enabled: true}},
			[]string(nil),
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "linked-oidc",
				AutoRedirect:          true,
			},
		),
		Entry("keeps a route to the sole enabled linked provider",
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "linked-oidc",
				AutoRedirect:          true,
			},
			[]*IdentityProvider{{Alias: "linked-oidc", Enabled: true}},
			[]string(nil),
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "linked-oidc",
				AutoRedirect:          true,
			},
		),
		Entry("clears a linked route when multiple enabled providers are ambiguous",
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "first-oidc",
				AutoRedirect:          true,
			},
			[]*IdentityProvider{
				{Alias: "first-oidc", Enabled: true},
				{Alias: "second-oidc", Enabled: true},
			},
			[]string(nil),
			TenantDomain{Name: "example.com"},
		),
		Entry("clears a route to a disabled linked provider",
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "linked-oidc",
				AutoRedirect:          true,
			},
			[]*IdentityProvider{{Alias: "linked-oidc"}},
			[]string(nil),
			TenantDomain{Name: "example.com"},
		),
		Entry("clears a route to a deleted linked provider",
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "linked-oidc",
				AutoRedirect:          true,
			},
			[]*IdentityProvider(nil),
			[]string{"linked-oidc"},
			TenantDomain{Name: "example.com"},
		),
		Entry("preserves a route to an unlinked external provider",
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "external-oidc",
				AutoRedirect:          true,
			},
			[]*IdentityProvider{{Alias: "linked-oidc", Enabled: true}},
			[]string(nil),
			TenantDomain{
				Name:                  "example.com",
				IdentityProviderAlias: "external-oidc",
				AutoRedirect:          true,
			},
		),
	)

})

var _ = Describe("Organization domain conversion", func() {
	It("always sends an explicit empty domains array", func() {
		encoded, err := json.Marshal(toKeycloakOrganization(&Tenant{Name: "tenant"}))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(encoded)).To(ContainSubstring(`"domains":[]`))
	})

	It("preserves Keycloak domain details", func() {
		kcOrg := &keycloakOrganization{
			ID:          "org-id",
			Name:        "tenant",
			Alias:       "tenant",
			Description: "Tenant organization",
			RedirectURL: "https://example.com/redirect",
			Domains: []*keycloakOrganizationDomain{{
				Name:                  "example.com",
				Verified:              true,
				IdentityProviderAlias: "tenant-oidc",
				AutoRedirect:          true,
			}},
		}

		tenant := fromKeycloakOrganization(kcOrg)
		Expect(tenant.Alias).To(Equal("tenant"))
		Expect(tenant.Description).To(Equal("Tenant organization"))
		Expect(tenant.RedirectURL).To(Equal("https://example.com/redirect"))
		Expect(tenant.Domains).To(HaveLen(1))
		Expect(tenant.Domains[0]).To(Equal(TenantDomain{
			Name:                  "example.com",
			Verified:              true,
			IdentityProviderAlias: "tenant-oidc",
			AutoRedirect:          true,
		}))

		roundTripped := toKeycloakOrganization(tenant)
		Expect(roundTripped.Alias).To(Equal("tenant"))
		Expect(roundTripped.Description).To(Equal("Tenant organization"))
		Expect(roundTripped.RedirectURL).To(Equal("https://example.com/redirect"))
		Expect(roundTripped.Domains).To(HaveLen(1))
		Expect(*roundTripped.Domains[0]).To(Equal(keycloakOrganizationDomain{
			Name:                  "example.com",
			Verified:              true,
			IdentityProviderAlias: "tenant-oidc",
			AutoRedirect:          true,
		}))
	})

	It("preserves retained domain details when names are updated", func() {
		current := []TenantDomain{{
			Name:                  "old.example.com",
			Verified:              true,
			IdentityProviderAlias: "tenant-oidc",
			AutoRedirect:          true,
		}}

		merged := mergeTenantDomains(current, []string{"new.example.com", "old.example.com"})

		Expect(tenantDomainNames(merged)).To(Equal([]string{"new.example.com", "old.example.com"}))
		Expect(merged[0]).To(Equal(TenantDomain{Name: "new.example.com"}))
		Expect(merged[1]).To(Equal(current[0]))
	})
})
