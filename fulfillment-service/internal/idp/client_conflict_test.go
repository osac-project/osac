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
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
)

const testTempPassword = "***REDACTED_SECRET_ASSIGNMENT***"

// staticTokenSource is a trivial TokenSource for tests.
type staticTokenSource struct{}

func (s *staticTokenSource) Token(_ context.Context) (*auth.Token, error) {
	return &auth.Token{Access: "test-token"}, nil
}

func (s *staticTokenSource) Invalidate(_ context.Context) error {
	return nil
}

type organizationRoutingFixture struct {
	organization   keycloakOrganization
	providers      []keycloakIdentityProvider
	routingUpdated atomic.Bool
}

func registerOrganizationRoutingFixture(
	mux *http.ServeMux, organization keycloakOrganization, providers []keycloakIdentityProvider,
) *organizationRoutingFixture {
	fixture := &organizationRoutingFixture{
		organization: organization,
		providers:    providers,
	}
	mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, _ *http.Request) {
		defer GinkgoRecover()
		w.Header().Set("Content-Type", "application/json")
		Expect(json.NewEncoder(w).Encode([]keycloakOrganization{fixture.organization})).To(Succeed())
	})
	mux.HandleFunc("GET /admin/realms/osac/organizations/org-123/identity-providers", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		defer GinkgoRecover()
		w.Header().Set("Content-Type", "application/json")
		Expect(json.NewEncoder(w).Encode(fixture.providers)).To(Succeed())
	})
	mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123", func(
		w http.ResponseWriter, r *http.Request,
	) {
		defer GinkgoRecover()
		Expect(json.NewDecoder(r.Body).Decode(&fixture.organization)).To(Succeed())
		fixture.routingUpdated.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	return fixture
}

var _ = Describe("Client conflict handling", func() {
	var (
		ctx    context.Context
		server *httptest.Server
		client *Client
		mux    *http.ServeMux
	)

	BeforeEach(func() {
		ctx = context.Background()
		mux = http.NewServeMux()
		server = httptest.NewServer(mux)

		var err error
		client, err = NewClient().
			SetLogger(logger).
			SetBaseURL(server.URL).
			SetTokenSource(&staticTokenSource{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		server.Close()
	})

	Describe("CreateIdentityProvider", func() {
		It("Keeps the provider linked when creating its groups mapper fails", func() {
			// The tenant can find this provider only while it is linked to its organization.
			var (
				linked           atomic.Bool
				membershipUpdate atomic.Bool
			)
			mux.HandleFunc("POST /admin/realms/osac/identity-provider/instances", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, _ *http.Request) {
				defer GinkgoRecover()
				_, err := w.Write([]byte(`[{"id":"org-123","name":"tenant-1"}]`))
				Expect(err).ToNot(HaveOccurred())
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/identity-providers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				linked.Store(true)
				w.WriteHeader(http.StatusCreated)
			})
			mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123/identity-providers/tenant-1-oidc", func(
				w http.ResponseWriter, r *http.Request,
			) {
				defer GinkgoRecover()
				var settings map[string]any
				Expect(json.NewDecoder(r.Body).Decode(&settings)).To(Succeed())
				Expect(settings).To(Equal(map[string]any{
					"autoMembership": true,
					"membershipType": "MANAGED",
				}))
				membershipUpdate.Store(true)
				w.WriteHeader(http.StatusNoContent)
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations/org-123/identity-providers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				if !linked.Load() {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				defer GinkgoRecover()
				_, err := w.Write([]byte(`[{"alias":"tenant-1-oidc","providerId":"oidc","enabled":true}]`))
				Expect(err).ToNot(HaveOccurred())
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations/org-123/identity-providers/tenant-1-oidc", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				if !linked.Load() {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				defer GinkgoRecover()
				_, err := w.Write([]byte(`{"alias":"tenant-1-oidc","providerId":"oidc"}`))
				Expect(err).ToNot(HaveOccurred())
			})

			// Fail the mapper request; a rollback would remove the provider from the organization.
			mux.HandleFunc("POST /admin/realms/osac/identity-provider/instances/tenant-1-oidc/mappers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			mux.HandleFunc("DELETE /admin/realms/osac/identity-provider/instances/tenant-1-oidc", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				linked.Store(false)
				w.WriteHeader(http.StatusNoContent)
			})

			// The caller receives the mapper error but can still verify ownership on retry.
			_, err := client.CreateIdentityProvider(ctx, "tenant-1", &IdentityProvider{
				Alias:       "tenant-1-oidc",
				Type:        "oidc",
				GroupsClaim: "groups",
			})
			var apiErr *apiclient.APIError
			Expect(errors.As(err, &apiErr)).To(BeTrue())
			Expect(apiErr.StatusCode).To(Equal(http.StatusServiceUnavailable))
			Expect(membershipUpdate.Load()).To(BeTrue())

			provider, err := client.GetIdentityProvider(ctx, "tenant-1", "tenant-1-oidc")
			Expect(err).ToNot(HaveOccurred())
			Expect(provider.Alias).To(Equal("tenant-1-oidc"))
		})
	})

	It("reports rollback cleanup failure when the link and cleanup both fail", func() {
		mux.HandleFunc("POST /admin/realms/osac/identity-provider/instances", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
		})
		mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, _ *http.Request) {
			defer GinkgoRecover()
			w.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(w).Encode([]keycloakOrganization{
				{ID: "org-123", Name: "tenant-1"},
			})).To(Succeed())
		})
		mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/identity-providers", func(
			w http.ResponseWriter, _ *http.Request,
		) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		mux.HandleFunc("DELETE /admin/realms/osac/identity-provider/instances/tenant-1-oidc", func(
			w http.ResponseWriter, _ *http.Request,
		) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		_, err := client.CreateIdentityProvider(ctx, "tenant-1", &IdentityProvider{
			Alias: "tenant-1-oidc",
			Type:  "oidc",
		})
		var rollback *ErrRollbackCleanup
		Expect(errors.As(err, &rollback)).To(BeTrue())
		var linkErr *apiclient.APIError
		Expect(errors.As(rollback.Err, &linkErr)).To(BeTrue())
		Expect(linkErr.StatusCode).To(Equal(http.StatusServiceUnavailable))
		var cleanupErr *apiclient.APIError
		Expect(errors.As(rollback.CleanupErr, &cleanupErr)).To(BeTrue())
		Expect(cleanupErr.StatusCode).To(Equal(http.StatusServiceUnavailable))
	})

	Describe("UpdateIdentityProvider", func() {
		type updateIdentityProviderRequests struct {
			membership atomic.Bool
			routing    atomic.Bool
		}

		registerUpdateIdentityProviderEndpoints := func(
			linkStatus, membershipStatus, routingStatus int,
		) *updateIdentityProviderRequests {
			requests := &updateIdentityProviderRequests{}

			mux.HandleFunc("PUT /admin/realms/osac/identity-provider/instances/tenant-1-oidc", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.WriteHeader(http.StatusNoContent)
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode([]keycloakOrganization{
					{
						ID:      "org-123",
						Name:    "tenant-1",
						Domains: []*keycloakOrganizationDomain{{Name: "example.com"}},
					},
				})).To(Succeed())
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/identity-providers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.WriteHeader(linkStatus)
			})
			mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123/identity-providers/tenant-1-oidc", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				requests.membership.Store(true)
				w.WriteHeader(membershipStatus)
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations/org-123/identity-providers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode([]keycloakIdentityProvider{
					{Alias: "tenant-1-oidc", ProviderID: "oidc", Enabled: true},
				})).To(Succeed())
			})
			mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				requests.routing.Store(true)
				w.WriteHeader(routingStatus)
			})
			mux.HandleFunc("GET /admin/realms/osac/identity-provider/instances/tenant-1-oidc/mappers", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode([]keycloakIdentityProviderMapper{})).To(Succeed())
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations/org-123/identity-providers/tenant-1-oidc", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode(keycloakIdentityProvider{
					Alias:      "tenant-1-oidc",
					ProviderID: "oidc",
					Enabled:    true,
				})).To(Succeed())
			})
			return requests
		}

		update := func() (*IdentityProvider, error) {
			return client.UpdateIdentityProvider(ctx, "tenant-1", &IdentityProvider{
				Alias: "tenant-1-oidc",
				Type:  "oidc",
			})
		}

		It("ignores only the already-linked conflict from the organization link request", func() {
			requests := registerUpdateIdentityProviderEndpoints(
				http.StatusConflict, http.StatusNoContent, http.StatusNoContent,
			)

			_, err := update()
			Expect(err).ToNot(HaveOccurred())
			Expect(requests.membership.Load()).To(BeTrue())
			Expect(requests.routing.Load()).To(BeTrue())
		})

		It("returns a membership conflict instead of treating it as already linked", func() {
			requests := registerUpdateIdentityProviderEndpoints(
				http.StatusCreated, http.StatusConflict, http.StatusNoContent,
			)

			_, err := update()
			var organizationConflict *ErrOrganizationConflict
			Expect(errors.As(err, &organizationConflict)).To(BeTrue())
			Expect(organizationConflict.Operation).To(Equal("membership"))
			var apiErr *apiclient.APIError
			Expect(errors.As(err, &apiErr)).To(BeTrue())
			Expect(apiErr.StatusCode).To(Equal(http.StatusConflict))
			Expect(requests.membership.Load()).To(BeTrue())
			Expect(requests.routing.Load()).To(BeFalse())
		})

		It("returns a routing conflict instead of treating it as already linked", func() {
			requests := registerUpdateIdentityProviderEndpoints(
				http.StatusCreated, http.StatusNoContent, http.StatusConflict,
			)

			_, err := update()
			var organizationConflict *ErrOrganizationConflict
			Expect(errors.As(err, &organizationConflict)).To(BeTrue())
			Expect(organizationConflict.Operation).To(Equal("routing"))
			var apiErr *apiclient.APIError
			Expect(errors.As(err, &apiErr)).To(BeTrue())
			Expect(apiErr.StatusCode).To(Equal(http.StatusConflict))
			Expect(requests.routing.Load()).To(BeTrue())
		})
	})

	It("clears a deleted provider route while preserving an external domain choice", func() {
		deleted := atomic.Bool{}
		fixture := registerOrganizationRoutingFixture(mux,
			keycloakOrganization{
				ID:   "org-123",
				Name: "tenant-1",
				Domains: []*keycloakOrganizationDomain{
					{Name: "example.com", IdentityProviderAlias: "deleted-oidc", AutoRedirect: true},
					{Name: "external.example.net", IdentityProviderAlias: "external-oidc", AutoRedirect: true},
				},
			},
			[]keycloakIdentityProvider{{Alias: "remaining-oidc", ProviderID: "oidc", Enabled: true}},
		)
		mux.HandleFunc("DELETE /admin/realms/osac/identity-provider/instances/deleted-oidc", func(
			w http.ResponseWriter, _ *http.Request,
		) {
			deleted.Store(true)
			w.WriteHeader(http.StatusNoContent)
		})

		Expect(client.DeleteIdentityProvider(ctx, "tenant-1", "deleted-oidc")).To(Succeed())
		Expect(deleted.Load()).To(BeTrue())
		Expect(client.EnsureTenantDomainRouting(ctx, "tenant-1", "deleted-oidc")).To(Succeed())

		Expect(fixture.routingUpdated.Load()).To(BeTrue())
		Expect(fixture.organization.Domains).To(Equal([]*keycloakOrganizationDomain{
			{Name: "example.com", IdentityProviderAlias: "remaining-oidc", AutoRedirect: true},
			{Name: "external.example.net", IdentityProviderAlias: "external-oidc", AutoRedirect: true},
		}))
	})

	It("updates domains from fresh Organization state while preserving an external route", func() {
		fixture := registerOrganizationRoutingFixture(mux,
			keycloakOrganization{
				ID:   "org-123",
				Name: "tenant-1",
				Domains: []*keycloakOrganizationDomain{
					{Name: "example.com", IdentityProviderAlias: "old-oidc", AutoRedirect: true},
					{Name: "external.example.net", IdentityProviderAlias: "external-oidc", AutoRedirect: true},
				},
			},
			[]keycloakIdentityProvider{{Alias: "remaining-oidc", ProviderID: "oidc", Enabled: true}},
		)

		Expect(client.EnsureTenantDomainRouting(ctx, "tenant-1", "old-oidc")).To(Succeed())
		updatedTenant, err := client.UpdateTenantDomains(
			ctx, "tenant-1", []string{"new.example.com", "external.example.net"},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(tenantDomainNames(updatedTenant.Domains)).To(ConsistOf(
			"new.example.com", "external.example.net",
		))
		Expect(fixture.routingUpdated.Load()).To(BeTrue())
		Expect(fixture.organization.Domains).To(Equal([]*keycloakOrganizationDomain{
			{Name: "new.example.com", IdentityProviderAlias: "remaining-oidc", AutoRedirect: true},
			{Name: "external.example.net", IdentityProviderAlias: "external-oidc", AutoRedirect: true},
		}))
	})

	It("does not rewrite a stable populated realm during routing reconciliation", func() {
		fixture := registerOrganizationRoutingFixture(mux,
			keycloakOrganization{
				ID:   "org-123",
				Name: "tenant-1",
				Domains: []*keycloakOrganizationDomain{
					{Name: "managed.example.com", IdentityProviderAlias: "tenant-1-oidc", AutoRedirect: true},
					{Name: "external.example.net", IdentityProviderAlias: "external-oidc", AutoRedirect: true},
				},
			},
			[]keycloakIdentityProvider{{Alias: "tenant-1-oidc", ProviderID: "oidc", Enabled: true}},
		)

		Expect(client.EnsureTenantDomainRouting(ctx, "tenant-1")).To(Succeed())
		Expect(fixture.routingUpdated.Load()).To(BeFalse())
	})

	It("does not write matching domains when only their order changes", func() {
		fixture := registerOrganizationRoutingFixture(mux,
			keycloakOrganization{
				ID:   "org-123",
				Name: "tenant-1",
				Domains: []*keycloakOrganizationDomain{
					{Name: "a.example.com", IdentityProviderAlias: "current-oidc", AutoRedirect: true},
					{Name: "b.example.com", IdentityProviderAlias: "current-oidc", AutoRedirect: true},
				},
			},
			[]keycloakIdentityProvider{{Alias: "current-oidc", ProviderID: "oidc", Enabled: true}},
		)

		updatedTenant, err := client.UpdateTenantDomains(
			ctx, "tenant-1", []string{"b.example.com", "a.example.com"},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(tenantDomainNames(updatedTenant.Domains)).To(ConsistOf(
			"a.example.com", "b.example.com",
		))
		Expect(fixture.routingUpdated.Load()).To(BeFalse())
	})

	Describe("CreateTenant", func() {
		It("returns the existing tenant on 409 conflict", func() {
			mux.HandleFunc("POST /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{
					"errorMessage": "A organization with the same name already exists.",
				})
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Query().Get("search")).To(Equal("shared"))
				Expect(r.URL.Query().Get("exact")).To(Equal("true"))
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})

			tenant, err := client.CreateTenant(ctx, &Tenant{Name: "shared"})
			Expect(err).ToNot(HaveOccurred())
			Expect(tenant).ToNot(BeNil())
			Expect(tenant.ID).To(Equal("org-123"))
			Expect(tenant.Name).To(Equal("shared"))
		})

		It("returns an error for non-conflict failures", func() {
			mux.HandleFunc("POST /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})

			tenant, err := client.CreateTenant(ctx, &Tenant{Name: "shared"})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to create organization"))
			Expect(tenant).To(BeNil())
		})
	})

	Describe("CreateUserInRealm", func() {
		It("returns the existing user on 409 conflict", func() {
			mux.HandleFunc("POST /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{
					"errorMessage": "User exists with same username",
				})
			})
			mux.HandleFunc("GET /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Query().Get("username")).To(Equal("shared-osac-break-glass"))
				Expect(r.URL.Query().Get("exact")).To(Equal("true"))
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakUser{
					{ID: "user-456", Username: "shared-osac-break-glass", Email: "break-glass@shared.osac.local"},
				})
			})

			user, err := client.CreateUserInRealm(ctx, &User{
				Username: "shared-osac-break-glass",
				Email:    "break-glass@shared.osac.local",
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(user).ToNot(BeNil())
			Expect(user.ID).To(Equal("user-456"))
			Expect(user.Username).To(Equal("shared-osac-break-glass"))
		})

		It("returns an error when user exists but lookup fails", func() {
			mux.HandleFunc("POST /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{
					"errorMessage": "User exists with same username",
				})
			})
			mux.HandleFunc("GET /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})

			user, err := client.CreateUserInRealm(ctx, &User{Username: "shared-osac-break-glass"})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("already exists but failed to look up"))
			Expect(user).To(BeNil())
		})
	})

	Describe("DeleteUser", func() {
		const deletePath = "DELETE /admin/realms/osac/users/user-456"
		const missingUserResponse = `{"error":"User not found"}`

		It("succeeds when two tenant records delete the same realm user", func() {
			var deleted atomic.Bool
			mux.HandleFunc(deletePath, func(w http.ResponseWriter, _ *http.Request) {
				if !deleted.Swap(true) {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(missingUserResponse))
			})

			Expect(client.DeleteUser(ctx, "system", "user-456")).To(Succeed())
			Expect(client.DeleteUser(ctx, "test-tenant", "user-456")).To(Succeed())
		})

		DescribeTable("preserves other realm user deletion errors",
			func(responseStatus int, responseBody string) {
				mux.HandleFunc(deletePath, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(responseStatus)
					_, _ = w.Write([]byte(responseBody))
				})

				err := client.DeleteUser(ctx, "system", "user-456")
				var apiErr *apiclient.APIError
				Expect(errors.As(err, &apiErr)).To(BeTrue(), "delete error: %v", err)
				Expect(apiErr.StatusCode).To(Equal(responseStatus))
			},
			Entry("generic route 404", http.StatusNotFound, `{"error":"HTTP 404 Not Found"}`),
			Entry("malformed 404", http.StatusNotFound, `{"error":"User not found"`),
			Entry("forbidden", http.StatusForbidden, `{"error":"HTTP 403 Forbidden"}`),
			Entry("server failure", http.StatusInternalServerError, missingUserResponse),
		)
	})

	Describe("Realm roles of a user", func() {
		const mappings = "/admin/realms/osac/users/user-456/role-mappings/realm"

		// serve prepares the responses for the role and for the mapping of the role.
		serve := func(roleStatus int, roleBody string, mappingStatus int, mappingBody string) {
			respond := func(status int, body string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					defer GinkgoRecover()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, err := w.Write([]byte(body))
					Expect(err).ToNot(HaveOccurred())
				}
			}
			mux.HandleFunc("GET /admin/realms/osac/roles/my-role", respond(roleStatus, roleBody))
			mux.HandleFunc("POST "+mappings, respond(mappingStatus, mappingBody))
			mux.HandleFunc("DELETE "+mappings, respond(mappingStatus, mappingBody))
		}
		const foundRole = `{"id":"role-1","name":"my-role"}`
		roles := []*Role{{Name: "my-role"}}

		DescribeTable("recognizes the answers of Keycloak for something that doesn't exist",
			func(roleStatus int, roleBody string, mappingStatus int, mappingBody string) {
				serve(roleStatus, roleBody, mappingStatus, mappingBody)
				Expect(client.RemoveTenantRolesFromUser(ctx, "test-tenant", "user-456", roles)).To(Succeed())
				err := client.AssignTenantRolesToUser(ctx, "test-tenant", "user-456", roles)
				var notFound *ErrNotFound
				Expect(errors.As(err, &notFound)).To(BeTrue(), "assignment error: %v", err)
			},
			Entry("user", http.StatusOK, foundRole, http.StatusNotFound, `{"error":"User not found"}`),
			Entry("role of the mapping", http.StatusOK, foundRole, http.StatusNotFound, `{"error":"Role not found"}`),
			Entry("role", http.StatusNotFound, `{"error":"Could not find role"}`, http.StatusNoContent, ""),
			Entry("realm", http.StatusNotFound, `{"error":"Realm not found."}`, http.StatusNoContent, ""),
		)

		DescribeTable("returns the other errors",
			func(status int, body string) {
				serve(http.StatusOK, foundRole, status, body)
				for _, err := range []error{
					client.RemoveTenantRolesFromUser(ctx, "test-tenant", "user-456", roles),
					client.AssignTenantRolesToUser(ctx, "test-tenant", "user-456", roles),
				} {
					var apiErr *apiclient.APIError
					Expect(errors.As(err, &apiErr)).To(BeTrue(), "error: %v", err)
					Expect(apiErr.StatusCode).To(Equal(status))
					var notFound *ErrNotFound
					Expect(errors.As(err, &notFound)).To(BeFalse())
				}
			},
			Entry("unknown route", http.StatusNotFound, `{"error":"HTTP 404 Not Found"}`),
			Entry("proxy without a route", http.StatusNotFound, "no healthy upstream"),
			Entry("forbidden", http.StatusForbidden, `{"error":"User not found"}`),
		)
	})

	Describe("AddUserToOrganization", func() {
		It("succeeds on 409 conflict (user already a member)", func() {
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
			})

			err := client.AddUserToOrganization(ctx, "shared", "user-456")
			Expect(err).ToNot(HaveOccurred())
		})

		It("returns an error for non-conflict failures", func() {
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})

			err := client.AddUserToOrganization(ctx, "shared", "user-456")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to add user to organization"))
		})
	})

	Describe("AddUserToGroup", func() {
		It("succeeds on 409 conflict (user already member of group)", func() {
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
			})
			mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123/groups/group-456/members/user-789", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
			})

			err := client.AddUserToGroup(ctx, "shared", "user-789", "group-456")
			Expect(err).ToNot(HaveOccurred())
		})

		It("returns an error for non-conflict failures", func() {
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
			})
			mux.HandleFunc("PUT /admin/realms/osac/organizations/org-123/groups/group-456/members/user-789", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})

			err := client.AddUserToGroup(ctx, "shared", "user-789", "group-456")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to add user to organization group"))
		})

		It("reports a missing user when organization membership returns 404", func() {
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})).To(Succeed())
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})

			err := client.AddUserToGroup(ctx, "shared", "user-789", "group-456")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("User does not exist"))
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})
	})

	Describe("RemoveUserFromGroup", func() {
		DescribeTable("classifies Keycloak's exact member-removal responses",
			func(responseStatus int, responseBody string, expectedCode codes.Code) {
				mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
					defer GinkgoRecover()
					w.Header().Set("Content-Type", "application/json")
					Expect(json.NewEncoder(w).Encode([]keycloakOrganization{
						{ID: "org-123", Name: "shared"},
					})).To(Succeed())
				})
				mux.HandleFunc("DELETE /admin/realms/osac/organizations/org-123/groups/group-456/members/user-789", func(w http.ResponseWriter, r *http.Request) {
					defer GinkgoRecover()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(responseStatus)
					if responseBody != "" {
						_, err := w.Write([]byte(responseBody))
						Expect(err).To(Succeed())
					}
				})

				err := client.RemoveUserFromGroup(ctx, "shared", "user-789", "group-456")
				if expectedCode == codes.OK {
					Expect(err).ToNot(HaveOccurred())
				} else {
					Expect(err).To(HaveOccurred())
				}
				Expect(status.Code(err)).To(Equal(expectedCode))
			},
			Entry("successful removal", http.StatusNoContent, "", codes.OK),
			Entry("already absent from group", http.StatusBadRequest, `{"errorMessage":"User not a member"}`, codes.OK),
			Entry("unrelated bad request", http.StatusBadRequest, `{"errorMessage":"Group does not exist"}`, codes.Unknown),
			Entry("missing user", http.StatusNotFound, `{"errorMessage":"User does not exist"}`, codes.NotFound),
			Entry("generic route 404", http.StatusNotFound, `{"error":"HTTP 404 Not Found"}`, codes.Unknown),
			Entry("empty 404", http.StatusNotFound, "", codes.Unknown),
			Entry("malformed JSON 404", http.StatusNotFound, `{"errorMessage":"User does not exist"`, codes.Unknown),
			Entry("missing group", http.StatusNotFound, `{"errorMessage":"Group does not exist"}`, codes.Unknown),
			Entry("server failure", http.StatusInternalServerError, `{"errorMessage":"User does not exist"}`, codes.Unknown),
		)
	})

	Describe("CreateTenant end-to-end race simulation", func() {
		It("succeeds when all IdP resources already exist from a concurrent create", func() {
			// Simulate the race: another goroutine already created the org, user,
			// added user to org, and assigned roles — all return 409 or succeed.
			orgCreated := false
			mux.HandleFunc("POST /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				if !orgCreated {
					orgCreated = true
					w.WriteHeader(http.StatusConflict)
					json.NewEncoder(w).Encode(map[string]string{
						"errorMessage": "A organization with the same name already exists.",
					})
					return
				}
				w.WriteHeader(http.StatusCreated)
			})
			mux.HandleFunc("GET /admin/realms/osac/organizations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakOrganization{
					{ID: "org-123", Name: "shared"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{
					"errorMessage": "User exists with same username",
				})
			})
			mux.HandleFunc("GET /admin/realms/osac/users", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]keycloakUser{
					{ID: "user-456", Username: "shared-osac-break-glass", Email: "break-glass@shared.osac.local"},
				})
			})
			mux.HandleFunc("POST /admin/realms/osac/organizations/org-123/members", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
			})
			mux.HandleFunc("GET /admin/realms/osac/roles/", func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/tenant-idp-manager") {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(keycloakRole{ID: "role-1", Name: "tenant-idp-manager"})
					return
				}
				w.WriteHeader(http.StatusNotFound)
			})
			mux.HandleFunc("POST /admin/realms/osac/users/user-456/role-mappings/realm", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})

			tenantManager, err := NewTenantManager().
				SetLogger(logger).
				SetClient(client).
				Build()
			Expect(err).ToNot(HaveOccurred())

			config := &TenantConfig{
				Name:                    "shared",
				Enabled:                 new(true),
				CreateBreakGlassAccount: true,
				BreakGlassPassword:      testTempPassword,
			}

			credentials, err := tenantManager.CreateTenant(ctx, config)
			Expect(err).ToNot(HaveOccurred())
			Expect(credentials).ToNot(BeNil())
			Expect(credentials.UserID).To(Equal("user-456"))
			Expect(credentials.Username).To(Equal("shared-osac-break-glass"))
		})
	})
})
