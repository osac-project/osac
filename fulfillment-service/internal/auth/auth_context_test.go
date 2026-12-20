/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// This file contains tests for the functions that extract authentication information from
// contexts.

package auth

import (
	"context"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/collections"
)

var _ = Describe("Subject inside context", func() {
	It("Returns the same subject that was added", func() {
		subject := &Subject{}
		ctx := ContextWithSubject(context.Background(), subject)
		extracted := SubjectFromContext(ctx)
		Expect(extracted).To(BeIdenticalTo(subject))
	})

	It("Panics if there is no subject", func() {
		ctx := context.Background()
		Expect(func() {
			SubjectFromContext(ctx)
		}).To(PanicWith("failed to get subject from context"))
	})

	It("SubjectFromContextOK reports absence without panicking", func() {
		subject, ok := SubjectFromContextOK(context.Background())
		Expect(ok).To(BeFalse())
		Expect(subject).To(BeNil())

		want := &Subject{User: "u"}
		got, ok := SubjectFromContextOK(ContextWithSubject(context.Background(), want))
		Expect(ok).To(BeTrue())
		Expect(got).To(BeIdenticalTo(want))
	})

	Describe("controller service account detection", func() {
		It("recognizes the fulfillment controller's matching Keycloak client and username", func() {
			token := &jwt.Token{Claims: jwt.MapClaims{
				"preferred_username": "service-account-osac-controller", "azp": "osac-controller",
			}}
			ctx := ContextWithToken(context.Background(), token)
			Expect(IsControllerServiceAccount(ctx)).To(BeTrue())
			token.Claims.(jwt.MapClaims)["azp"] = "osac-cli"
			Expect(IsControllerServiceAccount(ctx)).To(BeFalse())
		})

		It("recognizes a Kubernetes service account only with verified Kubernetes authentication", func() {
			ctx := ContextWithSubject(context.Background(), &Subject{User: "service-account-osac-controller"})
			Expect(IsControllerServiceAccount(ctx)).To(BeFalse())
			ctx = ContextWithAuthenticationMethod(ctx, "serviceaccount")
			Expect(IsControllerServiceAccount(ctx)).To(BeTrue())
		})

		It("recognizes the operator only when authenticated as its Kubernetes service account", func() {
			ctx := ContextWithSubject(context.Background(), &Subject{User: "osac-operator"})
			ctx = ContextWithAuthenticationMethod(ctx, "serviceaccount")
			Expect(IsServiceAccount(ctx, "osac-operator")).To(BeTrue())
		})

		It("does not treat a JWT user with the operator name as a service account", func() {
			ctx := ContextWithSubject(context.Background(), &Subject{User: "osac-operator"})
			ctx = ContextWithAuthenticationMethod(ctx, "jwt")
			Expect(IsServiceAccount(ctx, "osac-operator")).To(BeFalse())
		})

		It("does not grant controller lifecycle access to other callers", func() {
			Expect(IsControllerServiceAccount(context.Background())).To(BeFalse())
			ctx := ContextWithSubject(context.Background(), &Subject{User: "service-account-osac-admin"})
			Expect(IsControllerServiceAccount(ctx)).To(BeFalse())
		})
	})

	Describe("controller OAuth client detection", func() {
		const issuer = "https://keycloak.example.com/realms/osac"

		controllerRequest := func(tokenIssuer, authorizedParty, method string) context.Context {
			ctx := ContextWithAuthenticationMethod(context.Background(), method)
			return ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
				"iss": tokenIssuer,
				"azp": authorizedParty,
			}})
		}

		It("accepts the controller client from its configured issuer", func() {
			ctx := controllerRequest(issuer, "osac-controller", "jwt")
			Expect(IsControllerOAuthClient(ctx, issuer)).To(BeTrue())
		})

		It("rejects other clients, issuers, and Kubernetes service accounts", func() {
			Expect(IsControllerOAuthClient(controllerRequest(issuer, "other-client", "jwt"), issuer)).To(BeFalse())
			Expect(IsControllerOAuthClient(controllerRequest("https://other.example.com", "osac-controller", "jwt"), issuer)).To(BeFalse())
			Expect(IsControllerOAuthClient(controllerRequest(issuer, "osac-controller", "serviceaccount"), issuer)).To(BeFalse())
		})
	})

	Describe("tenant admin detection", func() {
		It("recognizes the tenant stamped by authorization", func() {
			ctx := ContextWithSubject(context.Background(), &Subject{TenantAdminTenants: []string{"a"}})
			Expect(IsTenantAdmin(ctx, "a")).To(BeTrue())
			Expect(IsTenantAdmin(ctx, "b")).To(BeFalse())
		})

		It("ignores tenant-admin realm claims", func() {
			token := &jwt.Token{Claims: jwt.MapClaims{
				"realm_access": map[string]any{"roles": []any{"tenant-admin"}},
			}}
			Expect(IsTenantAdmin(ContextWithToken(context.Background(), token), "a")).To(BeFalse())
		})
	})
})

var _ = Describe("Authorized system-project references", func() {
	It("allows only the authorized system-project lookup to see protected projects", func() {
		ctx := ContextWithSubject(context.Background(), &Subject{Tenants: collections.NewSet("tenant-a")})
		Expect(HideSystemProjects(ctx)).To(BeTrue())

		Expect(HideSystemProjects(ContextForAuthorizedSystemProjectReference(ctx, "tenant-a", "apps"))).
			To(BeTrue())
		Expect(HideSystemProjects(ContextForAuthorizedSystemProjectReference(ctx, "tenant-a", "system"))).
			To(BeFalse())
	})
})

var _ = Describe("Managed service-account JWT claims", func() {
	It("recognizes a generated client ID with one tenant claim", func() {
		authContext, err := ExtractAuthContext(&jwt.Token{Claims: jwt.MapClaims{
			"azp":         "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
			"osac_tenant": "tenant-a",
			"username":    "osac-sa-user",
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(authContext.ManagedServiceAccountCandidate).To(BeTrue())
		Expect(authContext.ManagedServiceAccountClaimsValid).To(BeTrue())
		Expect(authContext.ManagedServiceAccountClientID).To(Equal(
			"osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12"))
		Expect(authContext.ManagedServiceAccountTenantClaim).To(Equal("tenant-a"))
	})

	It("marks malformed managed claims as a candidate that must fail closed", func() {
		authContext, err := ExtractAuthContext(&jwt.Token{Claims: jwt.MapClaims{
			"azp":         "osac-sa-tenant-a-d3c4e3db-95b8-481d-8b5c-963da477da12",
			"osac_tenant": []any{"tenant-a", "tenant-b"},
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(authContext.ManagedServiceAccountCandidate).To(BeTrue())
		Expect(authContext.ManagedServiceAccountClaimsValid).To(BeFalse())
	})

	It("does not classify ordinary client tokens as managed service accounts", func() {
		authContext, err := ExtractAuthContext(&jwt.Token{Claims: jwt.MapClaims{
			"azp": "osac-web-client",
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(authContext.ManagedServiceAccountCandidate).To(BeFalse())
	})
})
