/*
Copyright (c) 2026 Red Hat, Inc.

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
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	_ "github.com/osac-project/osac/proto/gen/osac/private/v1"
	_ "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

var _ = Describe("OPA Authorization Evaluator", func() {
	Describe("BuildOPAAuthorizationEvaluator", func() {
		It("Can be built with empty emergency service accounts", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(evaluator).ToNot(BeNil())
		})

		It("Can be built with emergency service accounts", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{"admin", "backup"}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(evaluator).ToNot(BeNil())
		})

		It("Rejects whitespace-only emergency service account name", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{"  "}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name with colon", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{"system:admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name with uppercase", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{"Admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name starting with hyphen", func() {
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{"-admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})
	})

	Describe("AAP Secret reader", func() {
		const clientID = "osac-aap-secret-reader"
		const getSecret = "/osac.private.v1.Secrets/Get"
		const issuer = "https://keycloak.example/realms/osac"
		const otherIssuer = "https://another-keycloak.example/realms/osac"

		var evaluator *OPAAuthorizationEvaluator
		var claims jwt.MapClaims
		var identity *AuthContext

		BeforeEach(func() {
			readerIssuer, err := ResolveAAPSecretReaderIssuer([]string{issuer}, "")
			Expect(err).NotTo(HaveOccurred())
			evaluator, err = NewEvaluator().SetAAPSecretReaderIssuer(readerIssuer).Build()
			Expect(err).NotTo(HaveOccurred())
			claims = jwt.MapClaims{
				"iss":                issuer,
				"azp":                clientID,
				"client_id":          clientID,
				"preferred_username": "service-account-" + clientID,
				"aud":                Audience,
			}
			identity, err = ExtractAuthContext(&jwt.Token{Claims: claims})
			Expect(err).NotTo(HaveOccurred())
		})

		DescribeTable("selects the grant issuer from configured OIDC issuers",
			func(trusted []string, configured, expected string) {
				selected, err := ResolveAAPSecretReaderIssuer(trusted, configured)
				Expect(err).NotTo(HaveOccurred())
				Expect(selected).To(Equal(expected))
			},
			Entry("no OIDC issuers", nil, "", ""),
			Entry("one trusted issuer", []string{issuer}, "", issuer),
			Entry("duplicate entries", []string{issuer, " " + issuer + " "}, "", issuer),
			Entry("several issuers without a selection", []string{issuer, otherIssuer}, "", ""),
			Entry("explicit selection among several issuers", []string{issuer, otherIssuer}, otherIssuer, otherIssuer),
		)

		It("rejects an explicit selection outside the trusted issuers", func() {
			_, err := ResolveAAPSecretReaderIssuer([]string{issuer}, otherIssuer)
			Expect(err).To(MatchError("AAP Secret reader issuer must be one of the trusted token issuers"))
		})

		It("denies the reader when no issuer is configured", func(ctx context.Context) {
			evaluator, err := NewEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())
			identity.Issuer = ""
			decision, err := evaluator.Evaluate(ctx, identity, getSecret)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
		})

		It("allows private Get with visibility across the deployment", func(ctx context.Context) {
			identity.Groups = []any{"admins"}
			identity.Organization = []any{"tenant-a"}
			identity.RealmAccess = map[string]any{"roles": []any{"osac-csi-driver"}}
			decision, err := evaluator.Evaluate(ctx, identity, getSecret)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision).To(Equal(&AuthzDecision{
				Allowed:        true,
				SubjectUser:    identity.Username,
				SubjectTenant:  SystemTenant,
				SubjectTenants: []string{"*"},
			}))
		})

		DescribeTable("requires the Fulfillment audience for private Get and wildcard tenant access",
			func(ctx context.Context, audience any, allowed bool, tenants []string) {
				delete(claims, "aud")
				if audience != nil {
					claims["aud"] = audience
				}
				claims["groups"] = []any{"admins"}
				identity, err := ExtractAuthContext(&jwt.Token{Claims: claims})
				Expect(err).NotTo(HaveOccurred())
				decision, err := evaluator.Evaluate(ctx, identity, getSecret)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
				Expect(decision.SubjectTenants).To(Equal(tenants))
			},
			Entry("single audience", Audience, true, []string{"*"}),
			Entry("matching audience in an array", []any{"other-service", Audience}, true, []string{"*"}),
			Entry("missing audience", nil, false, []string(nil)),
			Entry("different audience", "other-service", false, []string(nil)),
			Entry("malformed audience array", []any{Audience, 42}, false, []string(nil)),
		)

		DescribeTable("denies other methods even when the token contains an admin group",
			func(ctx context.Context, method string) {
				identity.Groups = []any{"admins"}
				decision, err := evaluator.Evaluate(ctx, identity, method)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
			},
			Entry("public Get", "/osac.public.v1.Secrets/Get"),
			Entry("private List", "/osac.private.v1.Secrets/List"),
			Entry("private Create", "/osac.private.v1.Secrets/Create"),
			Entry("private Update", "/osac.private.v1.Secrets/Update"),
			Entry("private Delete", "/osac.private.v1.Secrets/Delete"),
			Entry("unrelated read", "/osac.private.v1.ComputeInstances/Get"),
		)

		DescribeTable("requires the dedicated client credentials claims on a JWT identity",
			func(ctx context.Context, mutate func(*AuthContext)) {
				mutate(identity)
				decision, err := evaluator.Evaluate(ctx, identity, getSecret)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
			},
			Entry("Kubernetes service account", func(i *AuthContext) { i.AuthMethod = "serviceaccount" }),
			Entry("wrong authorized party", func(i *AuthContext) { i.AuthorizedParty = "another-client" }),
			Entry("different service-account client", func(i *AuthContext) {
				i.AuthorizedParty = "another-client"
				i.ClientID = "another-client"
				i.Username = "service-account-another-client"
			}),
			Entry("missing client credentials claim", func(i *AuthContext) { i.ClientID = "" }),
			Entry("missing issuer claim", func(i *AuthContext) { i.Issuer = "" }),
			Entry("different issuer even with an admin group", func(i *AuthContext) {
				i.Issuer = otherIssuer
				i.Groups = []any{"admins"}
			}),
			Entry("wrong username", func(i *AuthContext) { i.Username = "ordinary-user" }),
			Entry("managed service account", func(i *AuthContext) { i.ManagedServiceAccountCandidate = true }),
			Entry("admin group without client credentials claim", func(i *AuthContext) {
				i.ClientID = ""
				i.Groups = []any{"admins"}
			}),
		)
	})

	Describe("Evaluate", func() {
		var evaluator *OPAAuthorizationEvaluator

		// Determine the namespace the evaluator will use, following the same logic as
		// buildEmergencyServiceAccounts: read from the Kubernetes namespace file,
		// falling back to the default. This mirrors the approach in
		// grpc_authz_interceptor_test.go so tests construct usernames that match the
		// emergency service accounts registered in the evaluator.
		testNamespace := grpcAuthzDefaultNamespace
		nsBytes, err := os.ReadFile(k8sfiles.ServiceAccountNamespace)
		if errors.Is(err, os.ErrNotExist) {
			// Keep default namespace
		} else if err != nil {
			Fail(fmt.Sprintf("unexpected error reading namespace file: %v", err))
		} else {
			if ns := strings.TrimSpace(string(nsBytes)); ns != "" {
				testNamespace = ns
			}
		}

		BeforeEach(func() {
			var err error
			evaluator, err = NewEvaluator().
				AddEmergencyServiceAccounts([]string{"admin", "emergency-backup"}).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("limits installation settings to administrators", func(ctx context.Context) {
			method := "/osac.private.v1.InstallationSettings/Get"
			admin := &AuthContext{Username: fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace), AuthMethod: "serviceaccount"}
			decision, err := evaluator.Evaluate(ctx, admin, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())

			controller := &AuthContext{Username: "service-account-osac-controller", AuthMethod: "jwt"}
			decision, err = evaluator.Evaluate(ctx, controller, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())

			client := &AuthContext{Username: "ordinary-user", AuthMethod: "jwt", Groups: []any{}, RealmAccess: map[string]any{"roles": []any{"user"}}}
			decision, err = evaluator.Evaluate(ctx, client, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
		})

		Context("With Kubernetes service account", func() {
			It("Allows admin service account with all tenants", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace),
					Groups:     []any{"system:serviceaccounts", fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
					AuthMethod: "serviceaccount",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.private.v1.Hubs/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectUser).To(Equal("admin"))
				Expect(decision.SubjectTenants).To(ContainElement("*"))
			})

			It("Allows emergency backup service account", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   fmt.Sprintf("system:serviceaccount:%s:emergency-backup", testNamespace),
					Groups:     []any{fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
					AuthMethod: "serviceaccount",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.private.v1.Hubs/List",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectTenants).To(ContainElement("*"))
			})

			It("Denies non-emergency service account on private API", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   fmt.Sprintf("system:serviceaccount:%s:random-service", testNamespace),
					Groups:     []any{fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
					AuthMethod: "serviceaccount",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.private.v1.Hubs/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				Expect(decision.Allowed).To(BeFalse())
			})
		})

		Context("With JWT user token", func() {
			It("Allows user with organization membership", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "john.doe",
					Groups:       []any{},
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess: map[string]any{
						"roles": []any{"user"},
					},
					Tenant: "acme-corp",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.Clusters/List",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectUser).To(Equal("john.doe"))
				Expect(decision.SubjectTenants).To(ContainElement("acme-corp"))
			})

			It("Allows client tenant listing without granting tenant management", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "john.doe",
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": []any{"user"}},
				}

				listDecision, err := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Tenants/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(listDecision.Allowed).To(BeTrue())
				Expect(listDecision.SubjectTenants).To(ConsistOf("acme-corp"))

				getDecision, err := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Tenants/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(getDecision.Allowed).To(BeFalse())
			})

			It("Makes authorization decision for user accessing different organization", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "john.doe",
					Groups:       []any{},
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					Tenant:       "different-org",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.Clusters/List",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				// Authorization policy determines access - we just verify evaluation succeeds
			})

			It("Preserves all identity claims in OPA input", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "jane.smith",
					Groups:       []any{"developers", "team-leads"},
					AuthMethod:   "jwt",
					Organization: []any{"tech-startup"},
					Organizations: []any{
						map[string]any{"name": "tech-startup", "role": "admin"},
					},
					RealmAccess: map[string]any{
						"roles": []any{"admin", "user"},
					},
					Tenant: "tech-startup",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.Clusters/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				// The decision should be based on all the provided claims
				Expect(decision.SubjectUser).To(Equal("jane.smith"))
			})
		})

		Context("With managed service-account token", func() {
			It("uses current RoleBinding roles and isolates managed clients from legacy grants", func(ctx context.Context) {
				roles := []string{"tenant-automation"}
				resolverCalls := 0
				var err error
				evaluator, err = NewEvaluator().
					SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
						resolverCalls++
						return &serviceaccounts.AuthorizationIdentity{
							ClientID: clientID,
							Tenant:   tenant,
							Roles:    roles,
						}, nil
					}).Build()
				Expect(err).ToNot(HaveOccurred())

				authContext := &AuthContext{
					AuthMethod:                       "jwt",
					Username:                         "machine-user",
					Groups:                           []any{"admins"},
					Organization:                     []any{"forged-tenant"},
					RealmAccess:                      map[string]any{"roles": []any{"tenant-admin"}},
					ManagedServiceAccountCandidate:   true,
					ManagedServiceAccountClaimsValid: true,
					ManagedServiceAccountClientID:    "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
					ManagedServiceAccountTenantClaim: "tenant-a",
				}

				decision, err := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Projects/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectUser).To(Equal(authContext.ManagedServiceAccountClientID))
				Expect(decision.SubjectTenant).To(Equal("tenant-a"))
				Expect(decision.SubjectTenants).To(Equal([]string{"tenant-a"}))
				Expect(decision.ManagedServiceAccount).To(BeTrue())

				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Secrets/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.ServiceAccounts/Delete")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "legacy admin claims must not grant methods")
				Expect(decision.SubjectTenants).To(ConsistOf("tenant-a"))

				roles = []string{"tenant-idp-manager"}
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.IdentityProviders/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Users/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				roles = []string{"tenant-admin"}
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Secrets/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Events/Watch")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				roles = []string{"osac-csi-driver"}
				authContext.ManagedServiceAccountClientID = serviceaccounts.ClientID(
					"system", "d3c4e3db-95b8-481d-8b5c-963da477da12")
				authContext.ManagedServiceAccountTenantClaim = "system"
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.private.v1.Volumes/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectTenants).To(ConsistOf("*"))
				Expect(decision.SubjectTenant).To(Equal(SystemTenant))
				decision, err = evaluator.Evaluate(ctx, authContext, "/osac.public.v1.Clusters/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
				Expect(resolverCalls).To(Equal(8))
			})

			It("keeps managed IdP managers from writing RoleBindings", func(ctx context.Context) {
				evaluator, err = NewEvaluator().
					SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
						return &serviceaccounts.AuthorizationIdentity{
							ClientID: clientID,
							Tenant:   tenant,
							Roles:    []string{"tenant-idp-manager"},
						}, nil
					}).Build()
				Expect(err).ToNot(HaveOccurred())

				authContext := &AuthContext{
					AuthMethod:                       "jwt",
					Username:                         "machine-user",
					ManagedServiceAccountCandidate:   true,
					ManagedServiceAccountClaimsValid: true,
					ManagedServiceAccountClientID:    "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
					ManagedServiceAccountTenantClaim: "tenant-a",
				}
				for _, method := range []string{"Get", "List"} {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.RoleBindings/"+method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeTrue(), method)
				}
				for _, method := range []string{"Create", "Update", "Delete"} {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.RoleBindings/"+method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), method)
				}
			})

			It("denies managed candidates when claims are malformed or unresolved", func(ctx context.Context) {
				candidate := &AuthContext{
					AuthMethod:                       "jwt",
					Username:                         "machine-user",
					RealmAccess:                      map[string]any{"roles": []any{"tenant-admin"}},
					ManagedServiceAccountCandidate:   true,
					ManagedServiceAccountClaimsValid: false,
					ManagedServiceAccountClientID:    "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
					ManagedServiceAccountTenantClaim: "tenant-a",
				}
				decision, err := evaluator.Evaluate(ctx, candidate, "/osac.public.v1.Clusters/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
			})
		})

		Context("With context extensions", func() {
			It("Uses tenant from context extensions", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "user",
					AuthMethod:   "jwt",
					Organization: []any{"tenant-a"},
					ID:           "cluster-123",
					Tenant:       "tenant-a",
					Name:         "my-cluster",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.Clusters/Get",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
			})

			It("Uses project from context extensions", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "user",
					AuthMethod:   "jwt",
					Organization: []any{"tenant-a"},
					Tenant:       "tenant-a",
					Project:      "project-1",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.ProjectMemberships/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
			})
		})

		Context("Subject tenant extraction", func() {
			It("Extracts universal tenant marker", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace),
					Groups:     []any{fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
					AuthMethod: "serviceaccount",
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.private.v1.Hubs/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision.SubjectTenants).To(ContainElement("*"))
			})

			It("Extracts specific tenant list", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:     "multi-tenant-user",
					AuthMethod:   "jwt",
					Organization: []any{"tenant-1", "tenant-2"},
				}

				decision, err := evaluator.Evaluate(
					ctx,
					authContext,
					"/osac.public.v1.Clusters/List",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				if decision.Allowed {
					Expect(decision.SubjectTenants).To(Or(
						ContainElement("tenant-1"),
						ContainElement("tenant-2"),
					))
				}
			})
		})
	})

	Describe("constructOPAInput", func() {
		DescribeTable(
			"Builds correct OPA input structure",
			func(authContext *AuthContext, method string, expectedFields map[string]bool) {
				input := constructOPAInput(authContext, method)

				Expect(input).To(HaveKey("auth"))
				Expect(input).To(HaveKey("context"))

				auth := input["auth"].(map[string]any)
				Expect(auth).To(HaveKey("identity"))

				identity := auth["identity"].(map[string]any)
				Expect(identity["authnMethod"]).To(Equal(authContext.AuthMethod))

				if authContext.AuthMethod == "serviceaccount" {
					Expect(identity).To(HaveKey("user"))
					user := identity["user"].(map[string]any)
					Expect(user["username"]).To(Equal(authContext.Username))
				} else {
					Expect(identity["username"]).To(Equal(authContext.Username))

					if expectedFields["groups"] && authContext.Groups != nil {
						Expect(identity).To(HaveKey("groups"))
					}
					if expectedFields["organization"] && authContext.Organization != nil {
						Expect(identity).To(HaveKey("organization"))
					}
					if expectedFields["organizations"] && authContext.Organizations != nil {
						Expect(identity).To(HaveKey("organizations"))
					}
					if expectedFields["realm_access"] && authContext.RealmAccess != nil {
						Expect(identity).To(HaveKey("realm_access"))
					}
				}

				contextMap := input["context"].(map[string]any)
				Expect(contextMap).To(HaveKey("request"))
				request := contextMap["request"].(map[string]any)
				Expect(request).To(HaveKey("http"))
				http := request["http"].(map[string]any)
				Expect(http["path"]).To(Equal(method))

				Expect(contextMap).To(HaveKey("context_extensions"))
			},
			Entry(
				"Kubernetes service account",
				&AuthContext{
					Username:   "system:serviceaccount:osac:admin",
					Groups:     []any{"system:serviceaccounts:osac"},
					AuthMethod: "serviceaccount",
				},
				"/osac.private.v1.Hubs/Create",
				map[string]bool{},
			),
			Entry(
				"JWT with all claims",
				&AuthContext{
					Username:      "john.doe",
					Groups:        []any{"developers"},
					AuthMethod:    "jwt",
					Organization:  []any{"acme-corp"},
					Organizations: []any{map[string]any{"name": "acme-corp"}},
					RealmAccess:   map[string]any{"roles": []any{"user"}},
					Tenant:        "acme-corp",
				},
				"/osac.public.v1.Clusters/List",
				map[string]bool{
					"groups":        true,
					"organization":  true,
					"organizations": true,
					"realm_access":  true,
				},
			),
			Entry(
				"JWT with minimal claims",
				&AuthContext{
					Username:   "jane.smith",
					AuthMethod: "jwt",
					Tenant:     "cluster-123",
				},
				"/osac.public.v1.Clusters/Get",
				map[string]bool{},
			),
		)

		It("Omits nil fields from identity", func() {
			authContext := &AuthContext{
				Username:   "user",
				AuthMethod: "jwt",
				// All optional fields are nil
			}

			input := constructOPAInput(authContext, "/osac.public.v1.Clusters/List")

			auth := input["auth"].(map[string]any)
			identity := auth["identity"].(map[string]any)

			Expect(identity).ToNot(HaveKey("groups"))
			Expect(identity).ToNot(HaveKey("organization"))
			Expect(identity).ToNot(HaveKey("organizations"))
			Expect(identity).ToNot(HaveKey("realm_access"))
		})

		It("Includes context extensions fields", func() {
			authContext := &AuthContext{
				Username:   "user",
				AuthMethod: "jwt",
				ID:         "resource-123",
				Tenant:     "tenant-a",
				Name:       "my-resource",
				Project:    "project-1",
			}

			input := constructOPAInput(authContext, "/osac.public.v1.Clusters/Get")

			contextMap := input["context"].(map[string]any)
			extensions := contextMap["context_extensions"].(map[string]any)

			Expect(extensions["id"]).To(Equal("resource-123"))
			Expect(extensions["tenant"]).To(Equal("tenant-a"))
			Expect(extensions["name"]).To(Equal("my-resource"))
			Expect(extensions["project"]).To(Equal("project-1"))
		})
	})

	Describe("buildSubjectFromDecision", func() {
		var interceptor *GrpcAuthzInterceptor

		BeforeEach(func() {
			var err error
			evaluator, err := NewEvaluator().
				AddEmergencyServiceAccounts([]string{}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			interceptor, err = NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Builds subject with universal tenants", func() {
			decision := &AuthzDecision{
				Allowed:        true,
				SubjectUser:    "admin",
				SubjectTenants: []string{"*"},
			}

			subject, err := interceptor.buildSubjectFromDecision(decision)
			Expect(err).ToNot(HaveOccurred())
			Expect(subject.User).To(Equal("admin"))
			Expect(subject.Tenants).To(Equal(AllTenants))
		})

		It("Builds subject with specific tenants", func() {
			decision := &AuthzDecision{
				Allowed:        true,
				SubjectUser:    "john.doe",
				SubjectTenants: []string{"tenant-a", "tenant-b"},
			}

			subject, err := interceptor.buildSubjectFromDecision(decision)
			Expect(err).ToNot(HaveOccurred())
			Expect(subject.User).To(Equal("john.doe"))
			Expect(subject.Tenants).To(Equal(collections.NewSet("tenant-a", "tenant-b")))
		})

		It("Fails when SubjectUser is empty", func() {
			decision := &AuthzDecision{
				Allowed:        true,
				SubjectUser:    "",
				SubjectTenants: []string{"tenant-a"},
			}

			subject, err := interceptor.buildSubjectFromDecision(decision)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("did not produce a subject_user"))
			Expect(subject).To(BeNil())
		})
	})

	Describe("reader role authorization", func() {
		var evaluator *OPAAuthorizationEvaluator

		BeforeEach(func() {
			var err error
			evaluator, err = NewEvaluator().
				AddEmergencyServiceAccounts([]string{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("limits reader roles to reviewed reads and preserves explicit grants", func(ctx context.Context) {
			makeUser := func(roles []any, groups []any) *AuthContext {
				return &AuthContext{
					Username:     "reader-test",
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
			}

			clientContext := makeUser([]any{"user"}, []any{})
			readerContexts := map[string]*AuthContext{
				"tenant-reader":         makeUser([]any{"tenant-reader"}, []any{}),
				"cloud-provider-reader": makeUser([]any{"cloud-provider-reader"}, []any{}),
			}
			tenantAdminReader := makeUser([]any{"tenant-reader", "tenant-admin"}, []any{})

			var methods []string
			protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
				services := file.Services()
				for serviceIndex := 0; serviceIndex < services.Len(); serviceIndex++ {
					service := services.Get(serviceIndex)
					serviceName := string(service.FullName())
					if !strings.HasPrefix(serviceName, "osac.public.v1.") &&
						!strings.HasPrefix(serviceName, "osac.private.v1.") {
						continue
					}
					for methodIndex := 0; methodIndex < service.Methods().Len(); methodIndex++ {
						method := service.Methods().Get(methodIndex)
						methods = append(methods, fmt.Sprintf("/%s/%s", serviceName, method.Name()))
					}
				}
				return true
			})
			sort.Strings(methods)
			Expect(methods).ToNot(BeEmpty())

			// Keep this set explicit so adding a client read grant cannot silently
			// grant reader access without updating the reviewed reader contract.
			expectedReaderMethods := map[string]struct{}{
				"/osac.public.v1.AddOnOperators/Get":                 {},
				"/osac.public.v1.AddOnOperators/List":                {},
				"/osac.public.v1.BareMetalInstanceCatalogItems/Get":  {},
				"/osac.public.v1.BareMetalInstanceCatalogItems/List": {},
				"/osac.public.v1.BareMetalInstanceTemplates/Get":     {},
				"/osac.public.v1.BareMetalInstanceTemplates/List":    {},
				"/osac.public.v1.BareMetalInstanceTypes/Get":         {},
				"/osac.public.v1.BareMetalInstanceTypes/List":        {},
				"/osac.public.v1.BareMetalInstances/Get":             {},
				"/osac.public.v1.BareMetalInstances/List":            {},
				"/osac.public.v1.ClusterCatalogItems/Get":            {},
				"/osac.public.v1.ClusterCatalogItems/List":           {},
				"/osac.public.v1.ClusterTemplates/Get":               {},
				"/osac.public.v1.ClusterTemplates/List":              {},
				"/osac.public.v1.ClusterVersions/Get":                {},
				"/osac.public.v1.ClusterVersions/List":               {},
				"/osac.public.v1.Clusters/Get":                       {},
				"/osac.public.v1.Clusters/List":                      {},
				"/osac.public.v1.ComputeInstanceCatalogItems/Get":    {},
				"/osac.public.v1.ComputeInstanceCatalogItems/List":   {},
				"/osac.public.v1.ComputeInstanceTemplates/Get":       {},
				"/osac.public.v1.ComputeInstanceTemplates/List":      {},
				"/osac.public.v1.ComputeInstances/Get":               {},
				"/osac.public.v1.ComputeInstances/List":              {},
				"/osac.public.v1.DiskImages/Get":                     {},
				"/osac.public.v1.DiskImages/List":                    {},
				"/osac.public.v1.Events/Watch":                       {},
				"/osac.public.v1.ExternalIPAttachments/Get":          {},
				"/osac.public.v1.ExternalIPAttachments/List":         {},
				"/osac.public.v1.ExternalIPPools/Get":                {},
				"/osac.public.v1.ExternalIPPools/List":               {},
				"/osac.public.v1.ExternalIPs/Get":                    {},
				"/osac.public.v1.ExternalIPs/List":                   {},
				"/osac.public.v1.FabricDomains/Get":                  {},
				"/osac.public.v1.FabricDomains/List":                 {},
				"/osac.public.v1.InstanceTypes/Get":                  {},
				"/osac.public.v1.InstanceTypes/List":                 {},
				"/osac.public.v1.NATGateways/Get":                    {},
				"/osac.public.v1.NATGateways/List":                   {},
				"/osac.public.v1.ProjectMemberships/List":            {},
				"/osac.public.v1.Projects/List":                      {},
				"/osac.public.v1.QuotaUsage/Get":                     {},
				"/osac.public.v1.RoleBindings/Get":                   {},
				"/osac.public.v1.RoleBindings/List":                  {},
				"/osac.public.v1.Roles/Get":                          {},
				"/osac.public.v1.Roles/List":                         {},
				"/osac.public.v1.Secrets/Get":                        {},
				"/osac.public.v1.Secrets/List":                       {},
				"/osac.public.v1.SecurityGroups/Get":                 {},
				"/osac.public.v1.SecurityGroups/List":                {},
				"/osac.public.v1.StorageTiers/Get":                   {},
				"/osac.public.v1.StorageTiers/List":                  {},
				"/osac.public.v1.Tenants/List":                       {},
				"/osac.public.v1.Subnets/Get":                        {},
				"/osac.public.v1.Subnets/List":                       {},
				"/osac.public.v1.VirtualNetworks/Get":                {},
				"/osac.public.v1.VirtualNetworks/List":               {},
				"/osac.public.v1.Volumes/Get":                        {},
				"/osac.public.v1.Volumes/List":                       {},
			}
			for expectedMethod := range expectedReaderMethods {
				Expect(methods).To(ContainElement(expectedMethod),
					"expected reader method %q must be registered", expectedMethod)
			}

			for _, method := range methods {
				_, isExpectedReaderMethod := expectedReaderMethods[method]
				expected := isExpectedReaderMethod || method == "/osac.public.v1.SelfSubjectAccessReviews/Create"
				for role, authContext := range readerContexts {
					decision, err := evaluator.Evaluate(ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision).ToNot(BeNil())
					Expect(decision.Allowed).To(Equal(expected),
						fmt.Sprintf("role %q on %q", role, method))
				}
			}

			for role, authContext := range readerContexts {
				for _, method := range []string{
					"/osac.public.v1.Clusters/GetByName",
					"/osac.public.v1.Clusters/ListServices",
					"/osac.public.v1.Events/WatchSomething",
					"/metadata.v1.Metadata/Get",
					"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
					"/grpc.health.v1.Health/Check",
				} {
					decision, err := evaluator.Evaluate(ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "role %q on %q", role, method)
				}
			}

			for _, method := range []string{
				"/metadata.v1.Metadata/Get",
				"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
				"/grpc.health.v1.Health/Check",
			} {
				decision, err := evaluator.Evaluate(ctx, tenantAdminReader, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				Expect(decision.Allowed).To(BeTrue(), "mixed role on %q", method)
			}

			for role, authContext := range readerContexts {
				for _, method := range []string{
					"/osac.public.v1.Projects/List",
					"/osac.public.v1.ProjectMemberships/List",
				} {
					decision, err := evaluator.Evaluate(ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision).ToNot(BeNil())
					Expect(decision.Allowed).To(BeTrue(), "role %q on %q", role, method)
					Expect(decision.SubjectTenants).To(ContainElement("acme-corp"),
						"role %q on %q", role, method)
				}
			}

			for _, authContext := range []*AuthContext{
				readerContexts["tenant-reader"],
				readerContexts["cloud-provider-reader"],
				clientContext,
				makeUser([]any{"tenant-admin"}, []any{}),
				makeUser([]any{"tenant-reader"}, []any{"admins"}),
			} {
				decision, err := evaluator.Evaluate(ctx, authContext, "/osac.public.v1.SelfSubjectAccessReviews/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
			}

			for _, method := range []string{
				"/osac.public.v1.Clusters/Create",
				"/osac.public.v1.Clusters/Update",
				"/osac.public.v1.Clusters/Delete",
			} {
				for role, authContext := range readerContexts {
					decision, err := evaluator.Evaluate(ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "role %q on %q", role, method)
				}

				decision, err := evaluator.Evaluate(ctx, tenantAdminReader, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), "mixed role on %q", method)
			}

			clientCreate, err := evaluator.Evaluate(ctx, clientContext, "/osac.public.v1.Clusters/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(clientCreate.Allowed).To(BeTrue())

			adminReader := makeUser([]any{"tenant-reader"}, []any{"admins"})
			adminCreate, err := evaluator.Evaluate(ctx, adminReader, "/osac.private.v1.Hubs/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(adminCreate.Allowed).To(BeTrue())
		})
	})

	Describe("billing provider status authorization", func() {
		const (
			publicStatusGet  = "/osac.public.v1.BillingProviderStatuses/Get"
			privateStatusGet = "/osac.private.v1.BillingProviderStatuses/Get"
		)
		DescribeTable("only admins may read the status; the unprovisioned cloud-provider-admin claim grants nothing",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     username,
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				decision, err := evaluator.Evaluate(ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("public: admin group", publicStatusGet, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("public: osac-admin service account", publicStatusGet, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("public: osac-controller service account", publicStatusGet, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("public: cloud-provider-admin realm claim", publicStatusGet, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("public: tenant user", publicStatusGet, "billing-test", []any{"user"}, []any{}, false),
			Entry("public: tenant admin", publicStatusGet, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("public: tenant IdP manager", publicStatusGet, "billing-test", []any{"tenant-idp-manager"},
				[]any{}, false),
			Entry("public: tenant reader", publicStatusGet, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("public: cloud provider reader", publicStatusGet, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
			Entry("private: admin group", privateStatusGet, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("private: osac-admin service account", privateStatusGet, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("private: osac-controller service account", privateStatusGet, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("private: cloud-provider-admin realm claim", privateStatusGet, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("private: tenant user", privateStatusGet, "billing-test", []any{"user"}, []any{}, false),
			Entry("private: tenant admin", privateStatusGet, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("private: tenant IdP manager", privateStatusGet, "billing-test", []any{"tenant-idp-manager"},
				[]any{}, false),
			Entry("private: tenant reader", privateStatusGet, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("private: cloud provider reader", privateStatusGet, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
		)
	})

	Describe("billing accounts authorization", func() {
		const (
			publicAccountsList  = "/osac.public.v1.BillingAccounts/List"
			privateAccountsList = "/osac.private.v1.BillingAccounts/List"
		)
		DescribeTable("only admins may list billing accounts; the unprovisioned cloud-provider-admin claim grants nothing",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     username,
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				decision, err := evaluator.Evaluate(ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("public: admin group", publicAccountsList, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("public: osac-admin service account", publicAccountsList, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("public: osac-controller service account", publicAccountsList, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("public: cloud-provider-admin realm claim", publicAccountsList, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("public: tenant user", publicAccountsList, "billing-test", []any{"user"}, []any{}, false),
			Entry("public: tenant admin", publicAccountsList, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("public: tenant IdP manager", publicAccountsList, "billing-test", []any{"tenant-idp-manager"},
				[]any{}, false),
			Entry("public: tenant reader", publicAccountsList, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("public: cloud provider reader", publicAccountsList, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
			Entry("private: admin group", privateAccountsList, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("private: osac-admin service account", privateAccountsList, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("private: osac-controller service account", privateAccountsList, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("private: cloud-provider-admin realm claim", privateAccountsList, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("private: tenant user", privateAccountsList, "billing-test", []any{"user"}, []any{}, false),
			Entry("private: tenant admin", privateAccountsList, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("private: tenant IdP manager", privateAccountsList, "billing-test", []any{"tenant-idp-manager"},
				[]any{}, false),
			Entry("private: tenant reader", privateAccountsList, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("private: cloud provider reader", privateAccountsList, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
		)
	})

	Describe("tenant billing assignments authorization", func() {
		const (
			publicAssignmentsList   = "/osac.public.v1.TenantBillingAssignments/List"
			publicAssignmentsGet    = "/osac.public.v1.TenantBillingAssignments/Get"
			publicAssignmentsCreate = "/osac.public.v1.TenantBillingAssignments/Create"
			publicAssignmentsUpdate = "/osac.public.v1.TenantBillingAssignments/Update"
		)
		DescribeTable("only admins may read or write assignments; there is no tenant self-service path",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     username,
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				decision, err := evaluator.Evaluate(ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("List: admin group", publicAssignmentsList, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("List: osac-admin service account", publicAssignmentsList, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("List: osac-controller service account", publicAssignmentsList, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("List: cloud-provider-admin realm claim", publicAssignmentsList, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("List: tenant user", publicAssignmentsList, "billing-test", []any{"user"}, []any{}, false),
			Entry("List: tenant admin", publicAssignmentsList, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("List: tenant IdP manager", publicAssignmentsList, "billing-test", []any{"tenant-idp-manager"}, []any{}, false),
			Entry("List: tenant reader", publicAssignmentsList, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("List: cloud provider reader", publicAssignmentsList, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
			Entry("Get: admin group", publicAssignmentsGet, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("Get: cloud-provider-admin realm claim", publicAssignmentsGet, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("Get: tenant user", publicAssignmentsGet, "billing-test", []any{"user"}, []any{}, false),
			Entry("Get: tenant reader", publicAssignmentsGet, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("Create: admin group", publicAssignmentsCreate, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("Create: cloud-provider-admin realm claim", publicAssignmentsCreate, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("Create: tenant user", publicAssignmentsCreate, "billing-test", []any{"user"}, []any{}, false),
			Entry("Create: tenant admin", publicAssignmentsCreate, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("Update: admin group", publicAssignmentsUpdate, "billing-test", []any{"user"}, []any{"admins"}, true),
			Entry("Update: cloud-provider-admin realm claim", publicAssignmentsUpdate, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, false),
			Entry("Update: tenant user", publicAssignmentsUpdate, "billing-test", []any{"user"}, []any{}, false),
		)
	})

	Describe("billing authorization is admin-only", func() {
		const cloudProviderAdminRole = "cloud-provider-admin"

		// The closed billing method allow-list. Keep this set explicit so a new billing method cannot silently
		// widen the admin grant without updating the reviewed contract.
		billingAllowedMethods := []string{
			"/osac.public.v1.BillingAccounts/List",
			"/osac.private.v1.BillingAccounts/List",
			"/osac.public.v1.BillingProviderStatuses/Get",
			"/osac.private.v1.BillingProviderStatuses/Get",
			"/osac.public.v1.TenantBillingAssignments/List",
			"/osac.public.v1.TenantBillingAssignments/Get",
			"/osac.public.v1.TenantBillingAssignments/Create",
			"/osac.public.v1.TenantBillingAssignments/Update",
			"/osac.private.v1.TenantBillingAssignments/List",
			"/osac.private.v1.TenantBillingAssignments/Get",
			"/osac.private.v1.TenantBillingAssignments/Create",
			"/osac.private.v1.TenantBillingAssignments/Update",
		}
		const privateSignalMethod = "/osac.private.v1.TenantBillingAssignments/Signal"
		const publicSignalMethod = "/osac.public.v1.TenantBillingAssignments/Signal"

		// Determine the namespace the evaluator will use, mirroring the Evaluate suite above so emergency service
		// account usernames match the registered accounts.
		testNamespace := grpcAuthzDefaultNamespace
		if nsBytes, err := os.ReadFile(k8sfiles.ServiceAccountNamespace); err == nil {
			if ns := strings.TrimSpace(string(nsBytes)); ns != "" {
				testNamespace = ns
			}
		}

		makeJWTSubject := func(username string, roles []any, groups []any) *AuthContext {
			return &AuthContext{
				Username:     username,
				Groups:       groups,
				AuthMethod:   "jwt",
				Organization: []any{"acme-corp"},
				RealmAccess:  map[string]any{"roles": roles},
				Tenant:       "acme-corp",
			}
		}

		makeEmergencyAdmin := func() *AuthContext {
			return &AuthContext{
				Username:   fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace),
				Groups:     []any{"system:serviceaccounts", fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
				AuthMethod: "serviceaccount",
			}
		}

		It("grants platform admins exactly the closed billing allow-list", func(ctx context.Context) {
			evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
			Expect(err).ToNot(HaveOccurred())

			admins := map[string]*AuthContext{
				"admin group":                     makeJWTSubject("billing-test", []any{"user"}, []any{"admins"}),
				"osac-admin service account":      makeJWTSubject("service-account-osac-admin", []any{}, []any{}),
				"osac-controller service account": makeJWTSubject("service-account-osac-controller", []any{}, []any{}),
				"emergency service account":       makeEmergencyAdmin(),
			}
			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod)
			for admin, authContext := range admins {
				for _, method := range methods {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeTrue(), "admin %q on %q", admin, method)
				}
			}
		})

		It("denies the unprovisioned cloud-provider-admin realm claim every billing method", func(ctx context.Context) {
			evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
			Expect(err).ToNot(HaveOccurred())

			authContext := makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{})
			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod, publicSignalMethod)
			for _, method := range methods {
				decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
				Expect(evaluateErr).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), method)
			}
		})

		DescribeTable("does not let the unprovisioned cloud-provider-admin claim add nonbilling privileges",
			func(ctx context.Context, method string, allowed bool) {
				evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				baseline := makeJWTSubject("provider-admin-test", []any{"user"}, []any{})
				before, err := evaluator.Evaluate(ctx, baseline, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(before.Allowed).To(Equal(allowed), "ordinary client baseline on %s", method)
				authContext := makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{})
				decision, err := evaluator.Evaluate(ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(before.Allowed), method)
				Expect(decision.SubjectTenants).To(Equal(before.SubjectTenants), method)
			},
			Entry("public cluster list", "/osac.public.v1.Clusters/List", true),
			Entry("public cluster create", "/osac.public.v1.Clusters/Create", true),
			Entry("public user create", "/osac.public.v1.Users/Create", false),
			Entry("public tenant get", "/osac.public.v1.Tenants/Get", false),
			Entry("public self access review", "/osac.public.v1.SelfSubjectAccessReviews/Create", true),
			Entry("public project list", "/osac.public.v1.Projects/List", true),
			Entry("private hub create", "/osac.private.v1.Hubs/Create", false),
			Entry("private installation settings get", "/osac.private.v1.InstallationSettings/Get", false),
		)

		It("denies tenant personas, readers, and automation on every billing method", func(ctx context.Context) {
			evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
			Expect(err).ToNot(HaveOccurred())

			personas := map[string][]any{
				"tenant user":           {"user"},
				"tenant admin":          {"tenant-admin"},
				"tenant IdP manager":    {"tenant-idp-manager"},
				"tenant reader":         {"tenant-reader"},
				"cloud provider reader": {"cloud-provider-reader"},
				"tenant automation":     {"tenant-automation"},
			}
			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod, publicSignalMethod)
			for persona, roles := range personas {
				authContext := makeJWTSubject("billing-test", roles, []any{})
				for _, method := range methods {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "persona %q on %q", persona, method)
				}
			}
		})

		It("denies unknown billing methods to everyone including admins", func(ctx context.Context) {
			evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
			Expect(err).ToNot(HaveOccurred())

			unknownMethods := []string{
				"/osac.public.v1.BillingAccounts/Create",
				"/osac.public.v1.BillingAccounts/Get",
				"/osac.private.v1.BillingAccounts/Get",
				"/osac.public.v1.BillingProviderStatuses/List",
				"/osac.public.v1.TenantBillingAssignments/Delete",
				"/osac.private.v1.TenantBillingAssignments/Delete",
			}
			admins := map[string]*AuthContext{
				"admin group":                makeJWTSubject("billing-test", []any{"user"}, []any{"admins"}),
				"osac-admin service account": makeJWTSubject("service-account-osac-admin", []any{}, []any{}),
				"osac-controller service account": makeJWTSubject("service-account-osac-controller",
					[]any{}, []any{}),
				"emergency service account": makeEmergencyAdmin(),
			}
			for admin, authContext := range admins {
				for _, method := range unknownMethods {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "admin %q on %q", admin, method)
				}
			}

			// The unprovisioned cloud-provider-admin realm claim is not an admin and reaches nothing either.
			claim := makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{})
			for _, method := range unknownMethods {
				decision, evaluateErr := evaluator.Evaluate(ctx, claim, method)
				Expect(evaluateErr).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "cloud-provider-admin claim on %q", method)
			}
		})

		DescribeTable("keeps the private billing Signal endpoint admin and controller only",
			func(ctx context.Context, authContext *AuthContext, allowed bool) {
				evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
				Expect(err).ToNot(HaveOccurred())
				decision, err := evaluator.Evaluate(ctx, authContext, privateSignalMethod)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("admin group", makeJWTSubject("billing-test", []any{"user"}, []any{"admins"}), true),
			Entry("osac-admin service account", makeJWTSubject("service-account-osac-admin", []any{}, []any{}), true),
			Entry("osac-controller service account",
				makeJWTSubject("service-account-osac-controller", []any{}, []any{}), true),
			Entry("emergency service account", makeEmergencyAdmin(), true),
			Entry("cloud-provider-admin realm claim",
				makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{}), false),
			Entry("tenant admin", makeJWTSubject("billing-test", []any{"tenant-admin"}, []any{}), false),
			Entry("tenant reader", makeJWTSubject("billing-test", []any{"tenant-reader"}, []any{}), false),
			Entry("tenant user", makeJWTSubject("billing-test", []any{"user"}, []any{}), false),
		)

		It("never exposes a public billing Signal method", func(ctx context.Context) {
			evaluator, err := NewEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
			Expect(err).ToNot(HaveOccurred())

			subjects := map[string]*AuthContext{
				"admin group": makeJWTSubject("billing-test", []any{"user"}, []any{"admins"}),
				"osac-controller service account": makeJWTSubject("service-account-osac-controller",
					[]any{}, []any{}),
				"emergency service account": makeEmergencyAdmin(),
				"cloud-provider-admin realm claim": makeJWTSubject("provider-admin-test",
					[]any{cloudProviderAdminRole}, []any{}),
			}
			for subject, authContext := range subjects {
				decision, evaluateErr := evaluator.Evaluate(ctx, authContext, publicSignalMethod)
				Expect(evaluateErr).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "subject %q", subject)
			}
		})

		It("denies managed service accounts every billing method, including forged admin claims", func(ctx context.Context) {
			resolvedRoles := []string{"tenant-automation"}
			evaluator, err := NewEvaluator().
				SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
					return &serviceaccounts.AuthorizationIdentity{
						ClientID: clientID,
						Tenant:   tenant,
						Roles:    resolvedRoles,
					}, nil
				}).Build()
			Expect(err).ToNot(HaveOccurred())

			// Forged token claims: the managed candidate carries the unprovisioned provider-admin realm role and
			// the admins group, neither of which may reach a billing grant.
			authContext := &AuthContext{
				AuthMethod:                       "jwt",
				Username:                         "machine-user",
				Groups:                           []any{"admins"},
				RealmAccess:                      map[string]any{"roles": []any{cloudProviderAdminRole}},
				ManagedServiceAccountCandidate:   true,
				ManagedServiceAccountClaimsValid: true,
				ManagedServiceAccountClientID:    "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
				ManagedServiceAccountTenantClaim: "tenant-a",
			}

			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod, publicSignalMethod)
			for _, method := range methods {
				decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
				Expect(evaluateErr).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "forged claim on %q", method)
			}

			// No database-resolved role reaches billing through a managed grant path: tenant and automation
			// roles grant only their reviewed non-billing method sets.
			for _, roles := range [][]string{
				{"tenant-automation"},
				{"tenant-admin"},
				{"tenant-idp-manager"},
				{cloudProviderAdminRole},
			} {
				resolvedRoles = roles
				for _, method := range methods {
					decision, evaluateErr := evaluator.Evaluate(ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "resolved roles %v on %q", roles, method)
				}
			}
		})
	})
})
