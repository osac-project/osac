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
	"slices"
	"sort"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	_ "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

var _ = Describe("Role authorization evaluator", func() {
	Describe("Build", func() {
		It("Can be built with empty emergency service accounts", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(evaluator).ToNot(BeNil())
		})

		It("Can be built with emergency service accounts", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin", "backup"}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(evaluator).ToNot(BeNil())
		})

		It("Rejects whitespace-only emergency service account name", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"  "}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name with colon", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"system:admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name with uppercase", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"Admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})

		It("Rejects emergency service account name starting with hyphen", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"-admin"}).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid Kubernetes service account name"))
			Expect(evaluator).To(BeNil())
		})
	})

	It("fails closed when the User RoleBinding lookup fails", func(ctx context.Context) {
		lookupErr := errors.New("RoleBinding lookup unavailable")
		evaluator, err := newTestEvaluator().SetUserRoleBindings(testRoleIssuer,
			func(context.Context, []string, string, string) (map[string][]authz.RoleKey, error) {
				return nil, lookupErr
			}).Build()
		Expect(err).NotTo(HaveOccurred())
		identity := &AuthContext{
			AuthMethod: "jwt", Username: "user", Issuer: testRoleIssuer,
			TokenSubject: "subject", Organization: []any{"tenant"},
		}
		decision, err := evaluateAs(evaluator, ctx, identity, "/osac.public.v1.Clusters/Create")
		Expect(err).To(MatchError(lookupErr))
		Expect(decision).To(BeNil())
	})

	Describe("AAP Secret reader", func() {
		const clientID = "osac-aap-secret-reader"
		const getSecret = "/osac.private.v1.Secrets/Get"
		const issuer = "https://keycloak.example/realms/osac"
		const otherIssuer = "https://another-keycloak.example/realms/osac"

		var evaluator *RoleEvaluator
		var claims jwt.MapClaims
		var identity *AuthContext

		BeforeEach(func() {
			readerIssuer, err := ResolveAAPSecretReaderIssuer([]string{issuer}, "")
			Expect(err).NotTo(HaveOccurred())
			evaluator, err = newTestEvaluator().SetAAPSecretReaderIssuer(readerIssuer).Build()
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
			evaluator, err := newTestEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())
			identity.Issuer = ""
			decision, err := evaluateAs(evaluator, ctx, identity, getSecret)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
		})

		It("allows private Get with visibility across the deployment", func(ctx context.Context) {
			identity.Groups = []any{"admins"}
			identity.Organization = []any{"tenant-a"}
			identity.RealmAccess = map[string]any{"roles": []any{"osac-csi-driver"}}
			decision, err := evaluateAs(evaluator, ctx, identity, getSecret)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision).To(Equal(&AuthzDecision{
				Allowed:            true,
				SubjectUser:        identity.Username,
				SubjectTenant:      SystemTenant,
				PlatformScoped:     true,
				SubjectHomeTenant:  "tenant-a",
				SubjectTenants:     []string{"*"},
				ServiceAccountName: identity.Username,
			}))
		})

		DescribeTable("requires the Fulfillment audience for private Get and wildcard tenant access",
			func(ctx context.Context, audience any, allowed bool) {
				delete(claims, "aud")
				if audience != nil {
					claims["aud"] = audience
				}
				claims["groups"] = []any{"admins"}
				identity, err := ExtractAuthContext(&jwt.Token{Claims: claims})
				Expect(err).NotTo(HaveOccurred())
				decision, err := evaluateAs(evaluator, ctx, identity, getSecret)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
				Expect(slices.Contains(decision.SubjectTenants, "*")).To(Equal(allowed))
			},
			Entry("single audience", Audience, true),
			Entry("matching audience in an array", []any{"other-service", Audience}, true),
			Entry("missing audience", nil, false),
			Entry("different audience", "other-service", false),
			Entry("malformed audience array", []any{Audience, 42}, false),
		)

		DescribeTable("denies other methods even when the token contains an admin group",
			func(ctx context.Context, method string) {
				identity.Groups = []any{"admins"}
				decision, err := evaluateAs(evaluator, ctx, identity, method)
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
				decision, err := evaluateAs(evaluator, ctx, identity, getSecret)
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

	Describe("controller OAuth issuer selection", func() {
		const (
			issuer      = "https://keycloak.example/realms/osac"
			otherIssuer = "https://another-keycloak.example/realms/osac"
		)

		It("uses the only trusted issuer by default", func() {
			selected, err := ResolveControllerOAuthIssuer([]string{issuer}, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(selected).To(Equal(issuer))
		})

		It("requires an explicit issuer when multiple issuers are trusted", func() {
			_, err := ResolveControllerOAuthIssuer([]string{issuer, otherIssuer}, "")
			Expect(err).To(MatchError("controller OAuth issuer must be configured when there is not exactly one trusted token issuer"))
		})

		It("accepts an explicit trusted issuer and rejects an untrusted one", func() {
			selected, err := ResolveControllerOAuthIssuer([]string{issuer, otherIssuer}, otherIssuer)
			Expect(err).NotTo(HaveOccurred())
			Expect(selected).To(Equal(otherIssuer))

			_, err = ResolveControllerOAuthIssuer([]string{issuer}, otherIssuer)
			Expect(err).To(MatchError("controller OAuth issuer must be one of the trusted token issuers"))
		})
	})

	Describe("Reserved system Project creation authorization", func() {
		It("uses the existing controller admin grant for private Project creation", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())

			for _, username := range []string{"service-account-osac-controller", "service-account-osac-admin"} {
				identity := &AuthContext{
					Username:        username,
					AuthorizedParty: strings.TrimPrefix(username, "service-account-"),
					AuthMethod:      "jwt",
				}
				decision, err := evaluateAs(evaluator, ctx, identity, "/osac.private.v1.Projects/Create")
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectUser).To(Equal(username))
				Expect(decision.SubjectTenants).To(ContainElement("*"))
			}
		})
	})

	Describe("Evaluate", func() {
		var evaluator *RoleEvaluator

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
			evaluator, err = newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin", "emergency-backup"}).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("uses the authenticated subject instead of rebuilding it from claims", func(ctx context.Context) {
			subject := &Subject{
				User: "authenticated-user", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a"),
			}
			ctx = ContextWithSubject(ctx, subject)
			decision, err := evaluator.Evaluate(ctx, &AuthContext{
				AuthMethod: "jwt", Username: "token-user", Issuer: testRoleIssuer, TokenSubject: "unbound",
				Organization: []any{"different-tenant"}, Tenant: "tenant-a",
			}, "/osac.public.v1.Clusters/List")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())
			Expect(decision.SubjectUser).To(Equal(subject.User))
			Expect(decision.SubjectTenant).To(Equal(subject.Tenant))
			Expect(decision.SubjectTenants).To(ConsistOf("tenant-a"))
		})

		It("requires the subject supplied by authentication", func(ctx context.Context) {
			_, err := evaluator.Evaluate(ctx, &AuthContext{
				AuthMethod: "jwt", Username: "admin", Groups: []any{bootstrapAdminGroup},
			}, "/osac.private.v1.Hubs/List")
			Expect(err).To(MatchError("authenticated subject is mandatory"))
		})

		It("keeps role scope local to the evaluated RPC", func(ctx context.Context) {
			identity := testRoleIdentity(&AuthContext{
				AuthMethod: "jwt", Username: "manager", Organization: []any{"tenant-a"},
				RealmAccess: map[string]any{"roles": []any{CloudProviderIDPManagerRole, "tenant-admin"}},
			}, []any{CloudProviderIDPManagerRole, "tenant-admin"})
			base, err := evaluator.ResolveSubject(ctx, identity, "/osac.public.v1.IdentityProviders/List")
			Expect(err).NotTo(HaveOccurred())
			ctx = ContextWithSubject(ctx, base)
			decision, err := evaluator.Evaluate(ctx, identity, "/osac.public.v1.IdentityProviders/List")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())
			Expect(decision.SubjectTenants).To(ConsistOf("*"))
			Expect(SubjectFromContext(ctx)).To(BeIdenticalTo(base))
			Expect(base.Tenant).To(Equal("tenant-a"))
			Expect(base.Tenants.Inclusions()).To(ConsistOf("tenant-a"))

			// Resolve a fresh authn subject for the hypothetical RPC.
			reviewSubject, err := evaluator.ResolveSubject(ctx, identity, "/osac.public.v1.Roles/Create")
			Expect(err).NotTo(HaveOccurred())
			ctx = ContextWithSubject(ctx, reviewSubject)
			identity.Tenant = "different-tenant"
			decision, err = evaluator.Evaluate(ctx, identity, "/osac.public.v1.Roles/Create")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
			Expect(decision.SubjectTenants).To(ConsistOf("tenant-a"))
			Expect(reviewSubject.Tenants.Inclusions()).To(ConsistOf("tenant-a"))
			Expect(base.Tenants.Inclusions()).To(ConsistOf("tenant-a"), "a review must not modify the caller's subject")
		})

		It("limits installation settings to administrators", func(ctx context.Context) {
			method := "/osac.private.v1.InstallationSettings/Get"
			admin := &AuthContext{Username: fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace), AuthMethod: "serviceaccount"}
			decision, err := evaluateAs(evaluator, ctx, admin, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())

			controller := &AuthContext{Username: "service-account-osac-controller", AuthorizedParty: "osac-controller", AuthMethod: "jwt"}
			decision, err = evaluateAs(evaluator, ctx, controller, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())
			Expect(decision.ServiceAccountName).To(Equal(controller.Username))
			Expect(decision.PlatformScoped).To(BeTrue())
			Expect(decision.SubjectHomeTenant).To(Equal(SystemTenant))

			client := &AuthContext{Username: "ordinary-user", Issuer: testRoleIssuer, TokenSubject: "ordinary", AuthMethod: "jwt", Groups: []any{}, RealmAccess: map[string]any{"roles": []any{"user"}}}
			decision, err = evaluateAs(evaluator, ctx, client, method)
			Expect(err).ToNot(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
		})

		It("classifies the notifications client as a service account even with administrator claims", func(ctx context.Context) {
			const issuer = "https://keycloak.example/realms/osac"
			evaluator, err := newTestEvaluator().SetNotificationsIssuer(issuer).Build()
			Expect(err).NotTo(HaveOccurred())

			// The administrator group does not change the verified notifications client identity.
			identity := &AuthContext{
				Username:        "service-account-osac-notifications",
				AuthorizedParty: "osac-notifications",
				AuthMethod:      "jwt",
				Issuer:          issuer,
				Audiences:       []string{Audience},
				Groups:          []any{"admins"},
				Organization:    []any{"tenant-a"},
				RealmAccess:     map[string]any{"roles": []any{"osac-notifications"}},
			}
			decision, err := evaluateAs(evaluator, ctx, identity, "/osac.private.v1.Notifications/Create")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.ServiceAccountName).To(Equal(identity.Username))
			Expect(decision.SubjectTenants).To(ContainElement("*"))

			// The grants bind to the verified client identity, not the JWT
			// realm role: with no realm role at all the client is granted.
			roleFree := &AuthContext{
				Username:        "service-account-osac-notifications",
				AuthorizedParty: "osac-notifications",
				AuthMethod:      "jwt",
				Issuer:          issuer,
				Audiences:       []string{Audience},
				Groups:          []any{"admins"},
				Organization:    []any{"tenant-a"},
			}
			decision, err = evaluateAs(evaluator, ctx, roleFree, "/osac.private.v1.Notifications/Create")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeTrue())
		})

		It("grants the notifications client the runtime and signing-secret permissions it calls", func(ctx context.Context) {
			const issuer = "https://keycloak.example/realms/osac"
			evaluator, err := newTestEvaluator().SetNotificationsIssuer(issuer).Build()
			Expect(err).NotTo(HaveOccurred())

			identity := &AuthContext{
				Username:        "service-account-osac-notifications",
				AuthorizedParty: "osac-notifications",
				AuthMethod:      "jwt",
				Issuer:          issuer,
				Audiences:       []string{Audience},
				RealmAccess:     map[string]any{"roles": []any{"osac-notifications"}},
			}

			// Every private method the runtime calls: inbox fan-out, the
			// matcher's subscription listing and delivery creation, and the
			// worker's status writes (the subscription update through the
			// dedicated status-writer role).
			for _, method := range []string{
				privatev1.Notifications_Create_FullMethodName,
				privatev1.NotificationSubscriptions_List_FullMethodName,
				privatev1.NotificationSubscriptions_Get_FullMethodName,
				privatev1.NotificationSubscriptions_Update_FullMethodName,
				privatev1.NotificationSubscriptionDeliveries_Create_FullMethodName,
				privatev1.NotificationSubscriptionDeliveries_List_FullMethodName,
				privatev1.NotificationSubscriptionDeliveries_Update_FullMethodName,
				privatev1.Secrets_Get_FullMethodName,
			} {
				decision, err := evaluateAs(evaluator, ctx, identity, method)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), method)
			}

			// The signing-secret read is method-scoped: the dedicated reader
			// role adds no other Secrets access.
			decision, err := evaluateAs(evaluator, ctx, identity, privatev1.Secrets_List_FullMethodName)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())

			// The ingest role carries no delivery read either: the worker
			// never calls Deliveries/Get, so no seeded role grants it.
			decision, err = evaluateAs(evaluator, ctx, identity, privatev1.NotificationSubscriptionDeliveries_Get_FullMethodName)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())

			// Both dedicated grants bind to the verified client identity,
			// not the JWT realm role: with no realm role at all the client
			// still reads signing Secrets and writes subscription status.
			roleFree := &AuthContext{
				Username:        "service-account-osac-notifications",
				AuthorizedParty: "osac-notifications",
				AuthMethod:      "jwt",
				Issuer:          issuer,
				Audiences:       []string{Audience},
			}
			for _, method := range []string{
				privatev1.Secrets_Get_FullMethodName,
				privatev1.NotificationSubscriptions_Update_FullMethodName,
			} {
				decision, err = evaluateAs(evaluator, ctx, roleFree, method)
				Expect(err).NotTo(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), method)
			}

			// A token from another trusted issuer never receives the grants
			// or the platform scope, even with matching client claims.
			foreign := &AuthContext{
				Username:        "service-account-osac-notifications",
				AuthorizedParty: "osac-notifications",
				AuthMethod:      "jwt",
				Issuer:          "https://another-keycloak.example/realms/osac",
				RealmAccess:     map[string]any{"roles": []any{"osac-notifications"}},
			}
			decision, err = evaluateAs(evaluator, ctx, foreign, privatev1.Secrets_Get_FullMethodName)
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.Allowed).To(BeFalse())
			Expect(decision.SubjectTenants).NotTo(ContainElement("*"))
		})

		It("classifies the CSI client as a service account even with administrator claims", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())

			// The administrator group does not change the verified CSI client identity.
			identity := &AuthContext{
				Username:        "service-account-osac-csi-driver",
				AuthorizedParty: "osac-csi-driver",
				AuthMethod:      "jwt",
				Groups:          []any{"admins"},
				Organization:    []any{"tenant-a"},
				RealmAccess:     map[string]any{"roles": []any{"osac-csi-driver"}},
			}
			decision, err := evaluateAs(evaluator, ctx, identity, "/osac.private.v1.Volumes/Get")
			Expect(err).NotTo(HaveOccurred())
			Expect(decision.ServiceAccountName).To(Equal(identity.Username))
			Expect(decision.SubjectTenant).To(Equal(SystemTenant))
			Expect(decision.SubjectHomeTenant).To(Equal("tenant-a"))
			Expect(decision.SubjectTenants).To(ContainElement("*"))
		})

		Context("With Kubernetes service account", func() {
			DescribeTable("denies malformed service account usernames", func(ctx context.Context, username string) {
				identity := &AuthContext{Username: username, AuthMethod: "serviceaccount"}
				decision, err := evaluateAs(evaluator, ctx, identity, "/osac.public.v1.Clusters/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
				Expect(decision.SubjectUser).To(BeEmpty())
				Expect(decision.SubjectTenant).To(BeEmpty())
				Expect(decision.SubjectTenants).To(BeEmpty())
			},
				Entry("incorrect prefix", "system:serviceaccounts:team-a:client"),
				Entry("missing account name", "system:serviceaccount:team-a"),
				Entry("empty account name", "system:serviceaccount:team-a:"),
				Entry("empty namespace", "system:serviceaccount::client"),
				Entry("extra segment", "system:serviceaccount:team-a:client:extra"),
			)

			It("Allows admin service account with all tenants", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace),
					Groups:     []any{"system:serviceaccounts", fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
					AuthMethod: "serviceaccount",
				}

				decision, err := evaluateAs(evaluator,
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

				decision, err := evaluateAs(evaluator,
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

				decision, err := evaluateAs(evaluator,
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
					Username:   "john.doe",
					Groups:     []any{},
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"acme-corp"},
					RealmAccess: map[string]any{
						"roles": []any{"user"},
					},
					Tenant: "acme-corp",
				}

				decision, err := evaluateAs(evaluator,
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

			DescribeTable("Allows tenant roles direct reads without granting tenant management",
				func(ctx context.Context, role string) {
					authContext := testRoleIdentity(&AuthContext{
						Username:     role,
						AuthMethod:   "jwt",
						Organization: []any{"acme-corp"},
						RealmAccess:  map[string]any{"roles": []any{role}},
					}, []any{role})

					listDecision, err := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Tenants/List")
					Expect(err).ToNot(HaveOccurred())
					Expect(listDecision.Allowed).To(BeTrue())
					Expect(listDecision.SubjectTenants).To(ConsistOf("acme-corp"))
					Expect(listDecision.CloudProviderAdmin).To(BeFalse())

					getDecision, err := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Tenants/Get")
					Expect(err).ToNot(HaveOccurred())
					Expect(getDecision.Allowed).To(BeTrue())
					Expect(getDecision.SubjectTenants).To(ConsistOf("acme-corp"))
					Expect(getDecision.CloudProviderAdmin).To(BeFalse())

					updateDecision, err := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Tenants/Update")
					Expect(err).ToNot(HaveOccurred())
					Expect(updateDecision.Allowed).To(BeFalse())
				},
				Entry("tenant-user", "tenant-user"),
				Entry("tenant-admin", "tenant-admin"),
			)

			It("Makes authorization decision for user accessing different organization", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   "john.doe",
					Groups:     []any{},
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"acme-corp"},
					Tenant:       "different-org",
				}

				decision, err := evaluateAs(evaluator,
					ctx,
					authContext,
					"/osac.public.v1.Clusters/List",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
				// Authorization policy determines access - we just verify evaluation succeeds
			})

			It("Uses verified identity claims", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   "jane.smith",
					Groups:     []any{"developers", "team-leads"},
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"tech-startup"},
					RealmAccess: map[string]any{
						"roles": []any{"admin", "user"},
					},
					Tenant: "tech-startup",
				}

				decision, err := evaluateAs(evaluator,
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
				evaluator, err = newTestEvaluator().
					SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
						resolverCalls++
						return &serviceaccounts.AuthorizationIdentity{
							ID:       "d3c4e3db-95b8-481d-8b5c-963da477da12",
							Name:     "automation",
							ClientID: clientID,
							Tenant:   tenant,
							Roles:    testBoundRoles(roles),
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

				decision, err := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Projects/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectUser).To(Equal(authContext.ManagedServiceAccountClientID))
				Expect(decision.SubjectTenant).To(Equal("tenant-a"))
				Expect(decision.SubjectTenants).To(ConsistOf("tenant-a"))
				Expect(decision.ManagedServiceAccount).To(BeTrue())
				Expect(decision.ServiceAccountName).To(Equal("automation"))
				Expect(decision.ServiceAccountID).To(Equal("d3c4e3db-95b8-481d-8b5c-963da477da12"))

				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Secrets/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.ServiceAccounts/Delete")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "legacy admin claims must not grant methods")
				Expect(decision.SubjectTenants).To(ConsistOf("tenant-a"))

				roles = []string{"tenant-idp-manager"}
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.IdentityProviders/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Users/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				roles = []string{"tenant-admin"}
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Secrets/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Events/Watch")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())

				roles = []string{"osac-csi-driver"}
				authContext.ManagedServiceAccountClientID = serviceaccounts.ClientID(
					"system", "d3c4e3db-95b8-481d-8b5c-963da477da12")
				authContext.ManagedServiceAccountTenantClaim = "system"
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.private.v1.Volumes/Get")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
				Expect(decision.SubjectTenants).To(ContainElement("*"))
				Expect(decision.SubjectTenant).To(Equal(SystemTenant))
				decision, err = evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.Clusters/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
				// Nine authentication resolutions and eight live authorization checks.
				Expect(resolverCalls).To(Equal(17))

				roles = []string{"osac-csi-driver", "tenant-automation"}
				method := "/osac.public.v1.Clusters/List"
				subject, err := evaluator.ResolveSubject(ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(subject.Tenants.Universal()).To(BeTrue())
				roles = []string{"tenant-automation"}
				decision, err = evaluator.Evaluate(ContextWithSubject(ctx, subject), authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse(), "a revoked CSI binding must not widen a remaining tenant grant")
			})

			It("keeps managed IdP managers from writing RoleBindings", func(ctx context.Context) {
				evaluator, err = newTestEvaluator().
					SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
						return &serviceaccounts.AuthorizationIdentity{
							ClientID: clientID,
							Tenant:   tenant,
							Roles:    testBoundRoles([]string{"tenant-idp-manager"}),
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
					decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.RoleBindings/"+method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeTrue(), method)
				}
				for _, method := range []string{"Create", "Update", "Delete"} {
					decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.RoleBindings/"+method)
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
				decision, err := evaluateAs(evaluator, ctx, candidate, "/osac.public.v1.Clusters/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
			})
		})

		It("keeps platform-admin scope when system assignments include an IdP manager", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().SetUserRoleBindings(testRoleIssuer,
				func(_ context.Context, _ []string, _, subject string) (map[string][]authz.RoleKey, error) {
					bindings := make(map[string][]authz.RoleKey)
					for _, role := range strings.Split(subject, ",")[1:] {
						key := authz.RoleKey{ID: humanRoleIDs[role], Tenant: SharedTenant}
						if key.ID == "" {
							continue
						}
						tenant := SystemTenant
						if role == TenantAdminRole {
							tenant = "tenant-a"
						}
						bindings[tenant] = append(bindings[tenant], key)
					}
					return bindings, nil
				}).Build()
			Expect(err).NotTo(HaveOccurred())
			for _, subject := range []string{
				"subject,cloud-provider-idp-manager,cloud-provider-admin",
				"subject,cloud-provider-admin,cloud-provider-idp-manager",
			} {
				identity := &AuthContext{
					AuthMethod:   "jwt",
					Issuer:       testRoleIssuer,
					Username:     "system-osac-break-glass",
					TokenSubject: subject,
					Organization: []any{SystemTenant},
				}

				bindingDecision, evaluateErr := evaluateAs(evaluator, ctx, identity,
					"/osac.public.v1.RoleBindings/Create")
				Expect(evaluateErr).NotTo(HaveOccurred())
				Expect(bindingDecision.Allowed).To(BeTrue())
				Expect(bindingDecision.SubjectTenants).To(ContainElement("*"))
				Expect(bindingDecision.AllowSystemRoleBindingMutation).To(BeFalse())
				Expect(bindingDecision.PlatformScoped).To(BeTrue())
				Expect(bindingDecision.SubjectHomeTenant).To(Equal(SystemTenant))
				Expect(bindingDecision.TenantGrants).To(BeNil())
			}

			identity := &AuthContext{
				AuthMethod:   "jwt",
				Issuer:       testRoleIssuer,
				Username:     "system-osac-break-glass",
				TokenSubject: "subject,cloud-provider-idp-manager",
				Organization: []any{SystemTenant},
			}
			bindingDecision, err := evaluateAs(evaluator, ctx, identity,
				"/osac.public.v1.RoleBindings/Create")
			Expect(err).NotTo(HaveOccurred())
			Expect(bindingDecision.Allowed).To(BeTrue())
			Expect(bindingDecision.AllowSystemRoleBindingMutation).To(BeTrue())
			Expect(bindingDecision.SubjectTenants).To(Equal([]string{SystemTenant}))

			identity = &AuthContext{
				AuthMethod:   "jwt",
				Issuer:       testRoleIssuer,
				Username:     "system-osac-break-glass",
				TokenSubject: "subject,cloud-provider-idp-manager,tenant-admin",
				Organization: []any{SystemTenant, "tenant-a"},
				Tenant:       "tenant-a",
			}
			bindingDecision, err = evaluateAs(evaluator, ctx, identity,
				"/osac.public.v1.RoleBindings/Create")
			Expect(err).NotTo(HaveOccurred())
			Expect(bindingDecision.Allowed).To(BeTrue())
			Expect(bindingDecision.AllowSystemRoleBindingMutation).To(BeTrue())
			Expect(bindingDecision.TenantGrants).To(HaveKey(SystemTenant))
			Expect(bindingDecision.TenantGrants).To(HaveKey("tenant-a"))
		})

		It("platform-scopes tenant IdP manager reads without granting system binding mutation", func() {
			key := authz.RoleKey{ID: humanRoleIDs[CloudProviderIDPManagerRole], Tenant: SharedTenant}
			subject := &authorizationSubject{}
			expanded := map[authz.RoleKey][]string{key: {"osac.public.v1.IdentityProviders/List"}}
			assignment := roleAssignment{key: key, tenant: "tenant-a"}

			decision, handled := subject.evaluatePrivilegedAssignment(false, false, assignment, expanded)
			Expect(handled).To(BeTrue())
			Expect(decision.PlatformScoped).To(BeTrue())

			_, handled = subject.evaluatePrivilegedAssignment(true, true, assignment, expanded)
			Expect(handled).To(BeFalse())
			Expect(subject.decision.AllowSystemRoleBindingMutation).To(BeFalse())
		})

		Context("With context extensions", func() {
			It("Uses tenant from context extensions", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   "user",
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"tenant-a"},
					ID:           "cluster-123",
					Tenant:       "tenant-a",
					Name:         "my-cluster",
				}

				decision, err := evaluateAs(evaluator,
					ctx,
					authContext,
					"/osac.public.v1.Clusters/Get",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision).ToNot(BeNil())
			})

			It("Uses project from context extensions", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   "user",
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"tenant-a"},
					Tenant:       "tenant-a",
					Project:      "project-1",
				}

				decision, err := evaluateAs(evaluator,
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

				decision, err := evaluateAs(evaluator,
					ctx,
					authContext,
					"/osac.private.v1.Hubs/Create",
				)

				Expect(err).ToNot(HaveOccurred())
				Expect(decision.SubjectTenants).To(ContainElement("*"))
			})

			It("Extracts specific tenant list", func(ctx context.Context) {
				authContext := &AuthContext{
					Username:   "multi-tenant-user",
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"tenant-1", "tenant-2"},
				}

				decision, err := evaluateAs(evaluator,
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

	Describe("resolveSubject", func() {
		It("Builds subject with a single home tenant", func() {
			subject, err := resolveSubject(&AuthContext{
				AuthMethod: "jwt", Username: "alice", Organization: []any{"tenant-a"},
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(subject.User).To(Equal("alice"))
			Expect(subject.Tenant).To(Equal("tenant-a"))
			Expect(subject.Tenants).To(Equal(collections.NewSet("tenant-a")))
		})

		It("Builds subject with specific tenants", func() {
			subject, err := resolveSubject(&AuthContext{
				AuthMethod: "jwt", Username: "john.doe", Organization: []any{"tenant-a", "tenant-b"},
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(subject.User).To(Equal("john.doe"))
			Expect(subject.Tenants).To(Equal(collections.NewSet("tenant-a", "tenant-b")))
		})

		DescribeTable("Builds a subject that keeps the managed account resource identity",
			func(ctx context.Context, tenant string, universal bool) {
				const accountID = "d3c4e3db-95b8-481d-8b5c-963da477da12"
				clientID := serviceaccounts.ClientID(tenant, accountID)
				evaluator, err := newTestEvaluator().
					SetManagedServiceAccountResolver(func(context.Context, string, string) (*serviceaccounts.AuthorizationIdentity, error) {
						return &serviceaccounts.AuthorizationIdentity{
							ID: accountID, Name: "automation", ClientID: clientID, Tenant: tenant,
							Roles: testBoundRoles([]string{csiClientID}),
						}, nil
					}).Build()
				Expect(err).NotTo(HaveOccurred())
				subject, err := evaluator.ResolveSubject(ctx, &AuthContext{
					AuthMethod: "jwt", Username: "machine-user",
					ManagedServiceAccountCandidate: true, ManagedServiceAccountClaimsValid: true,
					ManagedServiceAccountClientID: clientID, ManagedServiceAccountTenantClaim: tenant,
				}, privatev1.Volumes_Get_FullMethodName)
				Expect(err).NotTo(HaveOccurred())
				Expect(subject.User).To(Equal(clientID))
				Expect(subject.Tenant).To(Equal(tenant))
				Expect(subject.Tenants.Universal()).To(Equal(universal))
				Expect(subject.ManagedServiceAccount).To(BeTrue())
				Expect(subject.ServiceAccountName).To(Equal("automation"))
				Expect(subject.ServiceAccountID).To(Equal(accountID))
			},
			Entry("tenant account cannot acquire CSI platform scope", "tenant-a", false),
			Entry("system CSI account", SystemTenant, true),
		)

		It("Fails when SubjectUser is empty", func() {
			subject, err := resolveSubject(nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("authentication identity is mandatory"))
			Expect(subject).To(BeNil())
		})
	})

	Describe("reader role authorization", func() {
		var evaluator *RoleEvaluator

		BeforeEach(func() {
			var err error
			evaluator, err = newTestEvaluator().
				AddEmergencyServiceAccounts([]string{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("limits reader roles to reviewed reads and preserves explicit grants", func(ctx context.Context) {
			makeUser := func(roles []any, groups []any) *AuthContext {
				return testRoleIdentity(&AuthContext{
					Username:   "reader-test",
					Groups:     groups,
					AuthMethod: "jwt",
					Issuer:     testRoleIssuer, TokenSubject: "unbound",
					Organization: []any{"acme-corp"},

					Tenant: "acme-corp",
				}, roles)
			}

			clientContext := makeUser([]any{"user"}, []any{})
			providerAdmin := testRoleIdentity(&AuthContext{
				Username: "reader-test", AuthMethod: "jwt",
				Issuer: testRoleIssuer, TokenSubject: "unbound",
				Organization: []any{"acme-corp"}, Tenant: "acme-corp",
			}, []any{CloudProviderAdminRole})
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
				"/osac.public.v1.Notifications/Get":                  {},
				"/osac.public.v1.Notifications/List":                 {},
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
				for role, authContext := range readerContexts {
					expected := isExpectedReaderMethod || method == "/osac.public.v1.SelfSubjectAccessReviews/Create"
					if role == "cloud-provider-reader" && strings.HasPrefix(method, "/osac.public.v1.") {
						service, verb, _ := strings.Cut(strings.TrimPrefix(method, "/"), "/")
						if verb == "Get" || verb == "List" {
							switch service {
							case "osac.public.v1.Capabilities", "osac.public.v1.JsonWebKeySet":
							case "osac.public.v1.AuditRecords":
								expected = true
							default:
								expected = !projectMembershipMethods.Contains(method)
							}
						}
					}
					decision, err := evaluateAs(evaluator, ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision).ToNot(BeNil())
					Expect(decision.Allowed).To(Equal(expected),
						fmt.Sprintf("role %q on %q", role, method))
				}
			}

			for role, identity := range map[string]*AuthContext{
				"cloud-provider-admin":  providerAdmin,
				"cloud-provider-reader": readerContexts["cloud-provider-reader"],
				"tenant-admin":          makeUser([]any{"tenant-admin"}, []any{}),
			} {
				decision, err := evaluateAs(evaluator, ctx, identity, "/osac.public.v1.AuditRecords/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), "role %q", role)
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
					decision, err := evaluateAs(evaluator, ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "role %q on %q", role, method)
				}
			}

			mixedReflection, err := evaluateAs(evaluator, ctx, tenantAdminReader, "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo")
			Expect(err).NotTo(HaveOccurred())
			Expect(mixedReflection.Allowed).To(BeTrue())

			for role, authContext := range readerContexts {
				for _, method := range []string{
					"/osac.public.v1.Projects/List",
					"/osac.public.v1.ProjectMemberships/List",
				} {
					decision, err := evaluateAs(evaluator, ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision).ToNot(BeNil())
					Expect(decision.Allowed).To(BeTrue(), "role %q on %q", role, method)
					Expect(decision.SubjectTenants).To(ContainElement("acme-corp"),
						"role %q on %q", role, method)
				}
			}

			for _, identity := range []*AuthContext{
				readerContexts["tenant-reader"],
				makeUser([]any{"tenant-idp-manager"}, []any{}),
				clientContext,
			} {
				decision, err := evaluateAs(evaluator, ctx, identity, "/osac.public.v1.AuditRecords/List")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeFalse())
			}

			for _, authContext := range []*AuthContext{
				readerContexts["tenant-reader"],
				readerContexts["cloud-provider-reader"],
				clientContext,
				makeUser([]any{"tenant-admin"}, []any{}),
				makeUser([]any{"tenant-reader"}, []any{"admins"}),
			} {
				decision, err := evaluateAs(evaluator, ctx, authContext, "/osac.public.v1.SelfSubjectAccessReviews/Create")
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue())
			}

			for _, method := range []string{
				"/osac.public.v1.Clusters/Create",
				"/osac.public.v1.Clusters/Update",
				"/osac.public.v1.Clusters/Delete",
			} {
				for role, authContext := range readerContexts {
					decision, err := evaluateAs(evaluator, ctx, authContext, method)
					Expect(err).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "role %q on %q", role, method)
				}

				decision, err := evaluateAs(evaluator, ctx, tenantAdminReader, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), "mixed role on %q", method)
			}

			clientCreate, err := evaluateAs(evaluator, ctx, clientContext, "/osac.public.v1.Clusters/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(clientCreate.Allowed).To(BeTrue())

			adminReader := makeUser([]any{"tenant-reader", CloudProviderAdminRole}, nil)
			adminCreate, err := evaluateAs(evaluator, ctx, adminReader, "/osac.private.v1.Hubs/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(adminCreate.Allowed).To(BeTrue())

			clientNotificationCreate, err := evaluateAs(evaluator, ctx, clientContext, "/osac.public.v1.Notifications/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(clientNotificationCreate.Allowed).To(BeFalse())

			tenantAdminNotificationCreate, err := evaluateAs(evaluator, ctx, makeUser([]any{"tenant-admin"}, []any{}),
				"/osac.public.v1.Notifications/Create")
			Expect(err).ToNot(HaveOccurred())
			Expect(tenantAdminNotificationCreate.Allowed).To(BeTrue())

			clientNotificationList, err := evaluateAs(evaluator, ctx, clientContext, "/osac.public.v1.Notifications/List")
			Expect(err).ToNot(HaveOccurred())
			Expect(clientNotificationList.Allowed).To(BeTrue())
		})
	})

	Describe("billing provider status authorization", func() {
		const (
			privateStatusGet = "/osac.private.v1.BillingProviderStatuses/Get"
		)
		DescribeTable("only admins, including the cloud-provider-admin binding, may read the status",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:        username,
					AuthorizedParty: strings.TrimPrefix(username, "service-account-"),
					Groups:          groups,
					AuthMethod:      "jwt",
					Organization:    []any{"acme-corp"},
					RealmAccess:     map[string]any{"roles": roles},
					Tenant:          "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("private: admin group", privateStatusGet, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("private: osac-admin service account", privateStatusGet, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("private: osac-controller service account", privateStatusGet, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("private: cloud-provider-admin binding", privateStatusGet, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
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
			privateAccountsList = "/osac.private.v1.BillingAccounts/List"
		)
		DescribeTable("only admins, including the cloud-provider-admin binding, may list billing accounts",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:        username,
					AuthorizedParty: strings.TrimPrefix(username, "service-account-"),
					Groups:          groups,
					AuthMethod:      "jwt",
					Organization:    []any{"acme-corp"},
					RealmAccess:     map[string]any{"roles": roles},
					Tenant:          "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("private: admin group", privateAccountsList, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("private: osac-admin service account", privateAccountsList, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("private: osac-controller service account", privateAccountsList, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("private: cloud-provider-admin binding", privateAccountsList, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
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
			privateAssignmentsList   = "/osac.private.v1.TenantBillingAssignments/List"
			privateAssignmentsGet    = "/osac.private.v1.TenantBillingAssignments/Get"
			privateAssignmentsCreate = "/osac.private.v1.TenantBillingAssignments/Create"
			privateAssignmentsUpdate = "/osac.private.v1.TenantBillingAssignments/Update"
		)
		DescribeTable("only admins may read or write assignments; there is no tenant self-service path",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:        username,
					AuthorizedParty: strings.TrimPrefix(username, "service-account-"),
					Groups:          groups,
					AuthMethod:      "jwt",
					Organization:    []any{"acme-corp"},
					RealmAccess:     map[string]any{"roles": roles},
					Tenant:          "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("List: admin group", privateAssignmentsList, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("List: osac-admin service account", privateAssignmentsList, "service-account-osac-admin",
				[]any{}, []any{}, true),
			Entry("List: osac-controller service account", privateAssignmentsList, "service-account-osac-controller",
				[]any{}, []any{}, true),
			Entry("List: cloud-provider-admin binding", privateAssignmentsList, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
			Entry("List: tenant user", privateAssignmentsList, "billing-test", []any{"user"}, []any{}, false),
			Entry("List: tenant admin", privateAssignmentsList, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("List: tenant IdP manager", privateAssignmentsList, "billing-test", []any{"tenant-idp-manager"}, []any{}, false),
			Entry("List: tenant reader", privateAssignmentsList, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("List: cloud provider reader", privateAssignmentsList, "billing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
			Entry("Get: admin group", privateAssignmentsGet, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("Get: cloud-provider-admin binding", privateAssignmentsGet, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
			Entry("Get: tenant user", privateAssignmentsGet, "billing-test", []any{"user"}, []any{}, false),
			Entry("Get: tenant reader", privateAssignmentsGet, "billing-test", []any{"tenant-reader"}, []any{}, false),
			Entry("Create: admin group", privateAssignmentsCreate, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("Create: cloud-provider-admin binding", privateAssignmentsCreate, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
			Entry("Create: tenant user", privateAssignmentsCreate, "billing-test", []any{"user"}, []any{}, false),
			Entry("Create: tenant admin", privateAssignmentsCreate, "billing-test", []any{"tenant-admin"}, []any{}, false),
			Entry("Update: admin group", privateAssignmentsUpdate, "billing-test", []any{"user"}, []any{"admins"}, false),
			Entry("Update: cloud-provider-admin binding", privateAssignmentsUpdate, "billing-test",
				[]any{"cloud-provider-admin"}, []any{}, true),
			Entry("Update: tenant user", privateAssignmentsUpdate, "billing-test", []any{"user"}, []any{}, false),
		)
	})

	Describe("price estimate authorization", func() {
		const (
			publicEstimateCreate  = "/osac.public.v1.PriceEstimates/Create"
			privateEstimateCreate = "/osac.private.v1.PriceEstimates/Create"
		)
		DescribeTable("allows the public estimate to tenant callers and admins only",
			func(ctx context.Context, method string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     "estimate-test",
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("public: tenant user", publicEstimateCreate, []any{TenantUser}, []any{}, true),
			Entry("public: tenant admin", publicEstimateCreate, []any{TenantAdminRole}, []any{}, true),
			Entry("public: platform admin", publicEstimateCreate, []any{CloudProviderAdminRole}, []any{}, true),
			Entry("public: tenant reader", publicEstimateCreate, []any{"tenant-reader"}, []any{}, false),
			Entry("private: tenant user", privateEstimateCreate, []any{"user"}, []any{}, false),
			Entry("private: platform admin", privateEstimateCreate, []any{CloudProviderAdminRole}, []any{}, true),
		)
	})

	Describe("catalog pricing inputs authorization", func() {
		const privateCatalogPricingInputsList = "/osac.private.v1.CatalogPricingInputs/List"
		DescribeTable("only admins may list the metered catalog inventory",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     username,
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("private: admin group", privateCatalogPricingInputsList, "catalog-pricing-test",
				[]any{"user"}, []any{"admins"}, false),
			Entry("private: tenant admin", privateCatalogPricingInputsList, "catalog-pricing-test",
				[]any{"tenant-admin"}, []any{}, false),
			Entry("private: tenant reader", privateCatalogPricingInputsList, "catalog-pricing-test",
				[]any{"tenant-reader"}, []any{}, false),
			Entry("private: cloud provider reader", privateCatalogPricingInputsList, "catalog-pricing-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
		)
	})

	Describe("provider rate card items authorization", func() {
		const privateProviderRateCardItemsList = "/osac.private.v1.ProviderRateCardItems/List"
		DescribeTable("only admins may list provider rate card items",
			func(ctx context.Context, method string, username string, roles []any, groups []any, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := &AuthContext{
					Username:     username,
					Groups:       groups,
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}
				testRoleIdentity(authContext, roles)
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("private: admin group", privateProviderRateCardItemsList, "rate-card-test",
				[]any{"user"}, []any{"admins"}, false),
			Entry("private: tenant admin", privateProviderRateCardItemsList, "rate-card-test",
				[]any{"tenant-admin"}, []any{}, false),
			Entry("private: tenant reader", privateProviderRateCardItemsList, "rate-card-test",
				[]any{"tenant-reader"}, []any{}, false),
			Entry("private: cloud provider reader", privateProviderRateCardItemsList, "rate-card-test",
				[]any{"cloud-provider-reader"}, []any{}, false),
		)
	})

	Describe("billing authorization is admin-only", func() {
		const cloudProviderAdminRole = "cloud-provider-admin"

		// Billing endpoints are private and only accessible to platform admins and controllers.
		billingAllowedMethods := []string{
			"/osac.private.v1.BillingAccounts/List",
			"/osac.private.v1.BillingProviderStatuses/Get",
			"/osac.private.v1.TenantBillingAssignments/List",
			"/osac.private.v1.TenantBillingAssignments/Get",
			"/osac.private.v1.TenantBillingAssignments/Create",
			"/osac.private.v1.TenantBillingAssignments/Update",
		}
		const privateSignalMethod = "/osac.private.v1.TenantBillingAssignments/Signal"

		// Determine the namespace the evaluator will use, mirroring the Evaluate suite above so emergency service
		// account usernames match the registered accounts.
		testNamespace := grpcAuthzDefaultNamespace
		if nsBytes, err := os.ReadFile(k8sfiles.ServiceAccountNamespace); err == nil {
			if ns := strings.TrimSpace(string(nsBytes)); ns != "" {
				testNamespace = ns
			}
		}

		makeJWTSubject := func(username string, roles []any, groups []any) *AuthContext {
			return testRoleIdentity(&AuthContext{
				Username:        username,
				AuthorizedParty: strings.TrimPrefix(username, "service-account-"),
				Groups:          groups,
				AuthMethod:      "jwt",
				Issuer:          testRoleIssuer, TokenSubject: "unbound",
				Organization: []any{"acme-corp"},
				RealmAccess:  map[string]any{"roles": roles},
				Tenant:       "acme-corp",
			}, roles)
		}

		makeEmergencyAdmin := func() *AuthContext {
			return &AuthContext{
				Username:   fmt.Sprintf("system:serviceaccount:%s:admin", testNamespace),
				Groups:     []any{"system:serviceaccounts", fmt.Sprintf("system:serviceaccounts:%s", testNamespace)},
				AuthMethod: "serviceaccount",
			}
		}

		It("grants platform admins access to private billing methods", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
			Expect(err).ToNot(HaveOccurred())

			admins := map[string]*AuthContext{
				"platform binding":                makeJWTSubject("billing-test", []any{CloudProviderAdminRole}, nil),
				"osac-admin service account":      makeJWTSubject("service-account-osac-admin", []any{}, []any{}),
				"osac-controller service account": makeJWTSubject("service-account-osac-controller", []any{}, []any{}),
				"emergency service account":       makeEmergencyAdmin(),
			}
			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod)
			for admin, authContext := range admins {
				for _, method := range methods {
					decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeTrue(), "admin %q on %q", admin, method)
				}
			}
		})

		It("allows the cloud-provider-admin binding every billing method", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
			Expect(err).ToNot(HaveOccurred())

			authContext := makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{})
			methods := append([]string{}, billingAllowedMethods...)
			methods = append(methods, privateSignalMethod)
			for _, method := range methods {
				decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, method)
				Expect(evaluateErr).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(BeTrue(), method)
				Expect(decision.CloudProviderAdmin).To(BeTrue(), method)
			}
		})

		DescribeTable("the cloud-provider-admin binding is an admin role for nonbilling methods too",
			func(ctx context.Context, method string, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
				Expect(err).ToNot(HaveOccurred())
				authContext := makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{})
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed), method)
			},
			Entry("public cluster list", "/osac.public.v1.Clusters/List", true),
			Entry("public cluster create", "/osac.public.v1.Clusters/Create", true),
			Entry("public user create", "/osac.public.v1.Users/Create", true),
			Entry("public tenant get", "/osac.public.v1.Tenants/Get", true),
			Entry("public self access review", "/osac.public.v1.SelfSubjectAccessReviews/Create", true),
			Entry("public project list", "/osac.public.v1.Projects/List", true),
			Entry("private hub create", "/osac.private.v1.Hubs/Create", true),
			Entry("private installation settings get", "/osac.private.v1.InstallationSettings/Get", true),
		)

		It("denies tenant personas, readers, and automation on every billing method", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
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
			methods = append(methods, privateSignalMethod)
			for persona, roles := range personas {
				authContext := makeJWTSubject("billing-test", roles, []any{})
				for _, method := range methods {
					decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "persona %q on %q", persona, method)
				}
			}
		})

		DescribeTable("keeps the private billing Signal endpoint admin and controller only",
			func(ctx context.Context, authContext *AuthContext, allowed bool) {
				evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{"admin"}).Build()
				Expect(err).ToNot(HaveOccurred())
				decision, err := evaluateAs(evaluator, ctx, authContext, privateSignalMethod)
				Expect(err).ToNot(HaveOccurred())
				Expect(decision.Allowed).To(Equal(allowed))
			},
			Entry("admin group", makeJWTSubject("billing-test", []any{"user"}, []any{"admins"}), false),
			Entry("osac-admin service account", makeJWTSubject("service-account-osac-admin", []any{}, []any{}), true),
			Entry("osac-controller service account",
				makeJWTSubject("service-account-osac-controller", []any{}, []any{}), true),
			Entry("emergency service account", makeEmergencyAdmin(), true),
			Entry("cloud-provider-admin binding",
				makeJWTSubject("provider-admin-test", []any{cloudProviderAdminRole}, []any{}), true),
			Entry("tenant admin", makeJWTSubject("billing-test", []any{"tenant-admin"}, []any{}), false),
			Entry("tenant reader", makeJWTSubject("billing-test", []any{"tenant-reader"}, []any{}), false),
			Entry("tenant user", makeJWTSubject("billing-test", []any{"user"}, []any{}), false),
		)

		It("denies managed service accounts every billing method, including forged admin claims", func(ctx context.Context) {
			resolvedRoles := []string{"tenant-automation"}
			evaluator, err := newTestEvaluator().
				SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
					return &serviceaccounts.AuthorizationIdentity{
						ClientID: clientID,
						Tenant:   tenant,
						Roles:    testBoundRoles(resolvedRoles),
					}, nil
				}).Build()
			Expect(err).ToNot(HaveOccurred())

			// Managed identity resolution is authoritative: token-supplied admin roles and groups cannot grant
			// billing access to a managed service account.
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
			methods = append(methods, privateSignalMethod)
			for _, method := range methods {
				decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, method)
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
					decision, evaluateErr := evaluateAs(evaluator, ctx, authContext, method)
					Expect(evaluateErr).ToNot(HaveOccurred())
					Expect(decision.Allowed).To(BeFalse(), "resolved roles %v on %q", roles, method)
				}
			}
		})
	})

	Describe("Cloud Provider Admin MaaS catalog authorization", func() {
		It("allows model and subscription management only to the Cloud Provider Admin role", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().AddEmergencyServiceAccounts([]string{}).Build()
			Expect(err).ToNot(HaveOccurred())

			makeUser := func(roles []any) *AuthContext {
				return testRoleIdentity(&AuthContext{
					Username:     "model-admin-test",
					AuthMethod:   "jwt",
					Organization: []any{"acme-corp"},
					RealmAccess:  map[string]any{"roles": roles},
					Tenant:       "acme-corp",
				}, roles)
			}
			evaluate := func(authContext *AuthContext, method string) bool {
				GinkgoHelper()
				decision, err := evaluateAs(evaluator, ctx, authContext, method)
				Expect(err).ToNot(HaveOccurred())
				return decision.Allowed
			}
			admin := makeUser([]any{"cloud-provider-admin"})
			cloudProviderReader := makeUser([]any{"cloud-provider-reader"})
			tenantRoles := map[string]*AuthContext{
				"ordinary user": makeUser([]any{"user"}),
				"tenant admin":  makeUser([]any{"tenant-admin"}),
				"tenant reader": makeUser([]any{"tenant-reader"}),
			}
			reads := []string{
				"/osac.public.v1.Models/Get",
				"/osac.public.v1.Models/List",
				"/osac.public.v1.PlacementClusters/Get",
				"/osac.public.v1.PlacementClusters/List",
				"/osac.public.v1.Subscriptions/Get",
				"/osac.public.v1.Subscriptions/List",
			}
			mutations := []string{
				"/osac.public.v1.Models/Create",
				"/osac.public.v1.Models/Delete",
				"/osac.public.v1.Models/Update",
				"/osac.public.v1.Subscriptions/Create",
				"/osac.public.v1.Subscriptions/Delete",
				"/osac.public.v1.Subscriptions/Update",
			}
			methods := append(append([]string{}, reads...), mutations...)

			for _, method := range methods {
				Expect(evaluate(admin, method)).To(BeTrue(), "cloud provider admin on %q", method)
				for role, authContext := range tenantRoles {
					Expect(evaluate(authContext, method)).To(BeFalse(), "%s on %q", role, method)
				}
			}
			// The Cloud Provider Reader can read the catalog, placement clusters, and subscriptions but not change them.
			for _, method := range reads {
				Expect(evaluate(cloudProviderReader, method)).To(BeTrue(), "cloud provider reader on %q", method)
			}
			for _, method := range mutations {
				Expect(evaluate(cloudProviderReader, method)).To(BeFalse(), "cloud provider reader on %q", method)
			}
		})
	})
})
