/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// createIdPClientSecret creates a short-lived OSAC Secret containing the given plain-text
// client secret value (keyed as "value") and returns a SecretLocalReference pointing to it.
// The secret is registered for cleanup via DeferCleanup. Used in BeforeEach to satisfy the
// ClientSecretSecret field introduced in OSAC-4754.
func createIdPClientSecret(
	ctx context.Context,
	sc privatev1.SecretsClient,
	tenantName, plainSecret string,
) *privatev1.SecretLocalReference {
	resp, err := sc.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			// client_secret_secret accepts value secrets only. Without an explicit
			// type, the Secrets API normalizes this fixture to opaque.
			Type: privatev1.SecretType_SECRET_TYPE_VALUE,
			Metadata: privatev1.Metadata_builder{
				Name:   fmt.Sprintf("idp-cs-%s", uuid.New()),
				Tenant: tenantName,
			}.Build(),
			Data: map[string][]byte{"value": []byte(plainSecret)},
		}.Build(),
	}.Build())
	Expect(err).ToNot(HaveOccurred(), "create client-secret Secret for IdP login test")
	secretID := resp.GetObject().GetId()
	DeferCleanup(func() {
		_, _ = sc.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: secretID}.Build())
	})
	return privatev1.SecretLocalReference_builder{Id: secretID}.Build()
}

var _ = Describe("Identity provider login flow", Label("area:core"), func() {
	var (
		ctx           context.Context
		client        privatev1.IdentityProvidersClient
		tenantsClient privatev1.TenantsClient
		secretsClient privatev1.SecretsClient
		extRealm      *ExtRealmState
		tenantName    string
		tenantDomain  string
		tenantID      string
		idpAlias      string
		osacIdpID     string
		upstreamClaim string
		groupsClaim   *string
	)

	BeforeEach(func() {
		upstreamClaim = "groups"
		groupsClaim = nil
	})

	JustBeforeEach(func() {
		ctx = context.Background()
		client = privatev1.NewIdentityProvidersClient(tool.InternalView().AdminConn())
		tenantsClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		secretsClient = privatev1.NewSecretsClient(tool.InternalView().AdminConn())

		// Create a fresh OSAC tenant for each test.
		tenantName = fmt.Sprintf("idp-login-%s", uuid.New())
		tenantDomain = fmt.Sprintf("%s.example.com", tenantName)
		createResp, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: tenantName,
				}.Build(),
				Spec: privatev1.TenantSpec_builder{
					Domains: []string{tenantDomain},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		tenantID = createResp.GetObject().GetId()
		DeferCleanup(func() {
			_, _ = tenantsClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{
				Id: tenantID,
			}.Build())
		})
		waitForTenantSynced(ctx, tenantsClient, tenantID)

		// Create a temporary Keycloak realm that acts as the external IdP.
		// Both the test runner and Keycloak pods inside Kind reach this realm via the
		// same cluster-internal address, so no host-to-cluster networking is required.
		var realmErr error
		extRealm, realmErr = tool.CreateExtRealm(ctx, upstreamClaim)
		Expect(realmErr).ToNot(HaveOccurred())
		DeferCleanup(func() {
			Expect(tool.DeleteExtRealm(ctx, extRealm)).To(Succeed())
		})

		// Register the external IdP through the OSAC API. The controller reconciles
		// it into Keycloak's osac realm. No direct Keycloak admin calls for registration.
		idpName := fmt.Sprintf("mock-%s", uuid.New())
		idpAlias = fmt.Sprintf("%s-%s", tenantName, idpName)

		idpCreateResp, createErr := client.Create(ctx, privatev1.IdentityProvidersCreateRequest_builder{
			Object: privatev1.IdentityProvider_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   idpName,
					Tenant: tenantName,
				}.Build(),
				Spec: privatev1.IdentityProviderSpec_builder{
					Title:   "Ext Realm Test Provider",
					Enabled: true,
					Oidc: privatev1.OidcConfig_builder{
						// All URLs are cluster-internal — both the test runner and
						// Keycloak reach the ext realm via the same address.
						AuthorizationUrl: extRealm.AuthorizationURL(),
						TokenUrl:         extRealm.TokenURL(),
						ClientId:         extRealm.ClientID(),
						// client_secret is now a SecretLocalReference (OSAC-4754).
						// Create an OSAC Secret with the ext-realm client secret value.
						ClientSecretSecret: createIdPClientSecret(
							ctx, secretsClient, tenantName, extRealm.ClientSecret(),
						),
						Issuer:      extRealm.IssuerURL(),
						GroupsClaim: groupsClaim,
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(createErr).ToNot(HaveOccurred())
		osacIdpID = idpCreateResp.GetObject().GetId()

		DeferCleanup(func() {
			_, _ = client.Delete(ctx, privatev1.IdentityProvidersDeleteRequest_builder{
				Id: osacIdpID,
			}.Build())
		})

		// Wait for the OSAC controller to reconcile the IdP into Keycloak.
		Eventually(func(g Gomega) {
			getResp, getErr := client.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{
				Id: osacIdpID,
			}.Build())
			g.Expect(getErr).ToNot(HaveOccurred())
			g.Expect(getResp.GetObject().GetStatus().GetPhase()).To(
				Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
			)
		}, 2*time.Minute, time.Second).Should(Succeed())

		// Patch the Keycloak IdP to disable TLS certificate verification for back-channel
		// calls. Keycloak's JVM HTTP client cannot verify the cluster's self-signed cert
		// when performing the broker token exchange with the ext realm. Without this patch,
		// the broker callback (hop 4) returns HTTP 502.
		Expect(tool.PatchKCIdPDisableTrustManager(ctx, idpAlias)).To(Succeed())
	})

	createExternalUser := func(emailDomain string, groups ...string) (extUserID, username, password string) {
		GinkgoHelper()
		username = fmt.Sprintf("idp-user-%s", uuid.New())
		password = uuid.New()
		email := fmt.Sprintf("%s@%s", username, emailDomain)
		extUserID, err := extRealm.AddUser(ctx, username, password, email, groups...)
		Expect(err).ToNot(HaveOccurred())
		return extUserID, username, password
	}

	// createUpstreamUser creates credentials only in the external realm. It must
	// not create an OSAC user, link a federated identity, or add organization
	// membership: those shortcuts can hide a missing domain-routing rule.
	createUpstreamUser := func(emailDomain string) (username, password string) {
		_, username, password = createExternalUser(emailDomain)
		return username, password
	}

	// provisionUser creates a user in both the ext realm (credentials) and the
	// osac KC realm (federated identity link + org membership), returning the
	// credentials to use for login.
	provisionUser := func(ctx context.Context, tenantName, idpAlias string, groups ...string,
	) (username, password string) {
		GinkgoHelper()
		extUserID, username, password := createExternalUser(tenantDomain, groups...)
		email := fmt.Sprintf("%s@%s", username, tenantDomain)

		// Link the user in the OSAC realm so first-broker-login finds them without
		// prompting for profile review. extUserID is the `sub` claim Keycloak receives.
		_, err := tool.ProvisionOIDCUser(ctx, username, email, tenantName, idpAlias, extUserID)
		Expect(err).ToNot(HaveOccurred())
		return username, password
	}

	// provisionAndLogin provisions a user and drives the full OIDC authorization
	// code redirect chain to obtain a Keycloak JWT.
	//
	// This mirrors what `osac login` + `osac get <resource>` does.
	provisionAndLogin := func(ctx context.Context, tenantName, idpAlias string) string {
		GinkgoHelper()
		username, password := provisionUser(ctx, tenantName, idpAlias)

		// Step 3: drive the full OIDC redirect chain — test runner follows KC's
		// redirect to the ext realm login page, submits credentials, and KC exchanges
		// the code with the ext realm (server-to-server, cluster-internal).
		token, loginErr := tool.SimulateOIDCLogin(ctx, idpAlias, username, password)
		Expect(loginErr).ToNot(HaveOccurred())
		Expect(token).ToNot(BeEmpty())
		return token
	}

	It("Allows an IdP-linked user to authenticate and obtain a token", func() {
		token := provisionAndLogin(ctx, tenantName, idpAlias)
		Expect(token).ToNot(BeEmpty(), "expected a non-empty KC access token from the full OIDC flow")
	})

	provisionUserWithUpstreamGroups := func() (username, password string) {
		GinkgoHelper()

		// Create groups and memberships only in the upstream realm.
		for _, group := range []string{"engineering", "research"} {
			code, _, err := tool.KeycloakAdminRequestForRealm(
				ctx, extRealm.RealmName(), http.MethodPost, "/groups", map[string]string{"name": group},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusCreated))
		}
		username, password = provisionUser(ctx, tenantName, idpAlias, "/engineering", "/research")
		return
	}

	loginToken := func(username, password string) string {
		GinkgoHelper()

		// Obtain an access token for the same Keycloak client the API uses.
		token, err := tool.SimulateOIDCLogin(ctx, idpAlias, username, password)
		Expect(err).ToNot(HaveOccurred())
		return token
	}

	tokenClaims := func(token string) jwt.MapClaims {
		GinkgoHelper()

		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(token, claims)
		Expect(err).ToNot(HaveOccurred())
		return claims
	}

	setGroupsClaim := func(claim *string) {
		GinkgoHelper()

		// Change the optional field through the public API and wait for reconciliation.
		publicClient := publicv1.NewIdentityProvidersClient(tool.ExternalView().AdminConn())
		_, err := publicClient.Update(ctx, publicv1.IdentityProvidersUpdateRequest_builder{
			Object: publicv1.IdentityProvider_builder{
				Id: osacIdpID,
				Spec: publicv1.IdentityProviderSpec_builder{
					Oidc: publicv1.OidcConfig_builder{
						GroupsClaim: claim,
					}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.oidc.groups_claim"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Eventually(func(g Gomega) {
			response, getErr := client.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{
				Id: osacIdpID,
			}.Build())
			g.Expect(getErr).ToNot(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetPhase()).To(
				Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
			)
		}, 2*time.Minute, time.Second).Should(Succeed())
		Expect(tool.PatchKCIdPDisableTrustManager(ctx, idpAlias)).To(Succeed())
	}

	It("Does not install a groups mapper when the claim name is omitted", func() {
		// A provider that has not opted in should have no inbound mapper.
		path := fmt.Sprintf("/identity-provider/instances/%s/mappers", url.PathEscape(idpAlias))
		code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet, path, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Equal(http.StatusOK))
		Expect(body).To(MatchJSON("[]"))

		// The fact that the provider emits groups does not enable importing them.
		username, password := provisionUserWithUpstreamGroups()
		Expect(tokenClaims(loginToken(username, password))).NotTo(HaveKeyWithValue("upstream", HaveKey("groups")))
	})

	It("Imports upstream groups after setting the claim name on an existing provider", func() {
		setGroupsClaim(&upstreamClaim)
		username, password := provisionUserWithUpstreamGroups()
		claims := tokenClaims(loginToken(username, password))
		Expect(claims["upstream"]).To(HaveKeyWithValue("groups", ConsistOf("engineering", "research")))
	})

	Context("With the groups claim configured", func() {
		BeforeEach(func() {
			groupsClaim = &upstreamClaim
		})

		It("Copies upstream groups into API access tokens", func() {
			username, password := provisionUserWithUpstreamGroups()

			// Give the brokered user a realm-managed group distinct from the upstream groups.
			userID, err := tool.keycloakUserID(ctx, username)
			Expect(err).ToNot(HaveOccurred())
			code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet, "/group-by-path/my_group", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusOK))
			var group struct{ ID string }
			Expect(json.Unmarshal(body, &group)).To(Succeed())
			Expect(group.ID).NotTo(BeEmpty())

			membership := fmt.Sprintf("/users/%s/groups/%s", userID, group.ID)
			code, _, err = tool.KeycloakAdminRequest(ctx, http.MethodPut, membership, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusNoContent))
			DeferCleanup(func(cleanupCtx context.Context) {
				code, _, err := tool.KeycloakAdminRequest(cleanupCtx, http.MethodDelete, membership, nil)
				Expect(err).ToNot(HaveOccurred())
				Expect(code).To(BeElementOf(http.StatusNoContent, http.StatusNotFound))
			})

			// The access token should preserve the realm group and keep upstream groups separate.
			claims := tokenClaims(loginToken(username, password))
			Expect(claims["groups"]).To(ConsistOf("my_group"))
			Expect(claims["upstream"]).To(HaveKeyWithValue("groups", ConsistOf("engineering", "research")))
			Expect(claims).NotTo(HaveKey("upstream.groups"))
		})

		It("Allows API login when the upstream groups claim is missing", func() {
			// The upstream realm omits the groups claim for users with no group memberships.
			username, password := provisionUser(ctx, tenantName, idpAlias)
			Expect(tokenClaims(loginToken(username, password))).NotTo(HaveKeyWithValue("upstream", HaveKey("groups")))
		})

		It("Does not grant platform privileges from upstream groups", func() {
			// The upstream realm has a group named the same as the local administrator group.
			code, _, err := tool.KeycloakAdminRequestForRealm(
				ctx, extRealm.RealmName(), http.MethodPost, "/groups", map[string]string{"name": "admins"},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(code).To(Equal(http.StatusCreated))
			username, password := provisionUser(ctx, tenantName, idpAlias, "/admins")
			token := loginToken(username, password)
			claims := tokenClaims(token)
			Expect(claims["upstream"]).To(HaveKeyWithValue("groups", ConsistOf("admins")))
			Expect(claims).NotTo(HaveKeyWithValue("groups", ContainElement("admins")))

			// Ask the API whether this identity has a platform-only permission.
			conn, err := tool.MakeOIDCGRPCConn(ctx, token)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(conn.Close)
			review, err := publicv1.NewSelfSubjectAccessReviewsClient(conn).Create(ctx,
				publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: publicv1.SelfSubjectAccessReview_builder{
						Metadata: publicv1.Metadata_builder{
							Name:   "broker-groups-" + uuid.New(),
							Tenant: tenantName,
						}.Build(),
						Spec: publicv1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Tenants",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(review.GetObject().GetStatus().GetAllowed()).To(BeFalse())
		})
	})

	Context("With a custom upstream groups claim", func() {
		BeforeEach(func() {
			upstreamClaim = "https://idp.example.com/groups"
			groupsClaim = &upstreamClaim
		})

		It("Copies the configured claim into upstream groups", func() {
			username, password := provisionUserWithUpstreamGroups()
			claims := tokenClaims(loginToken(username, password))
			Expect(claims["upstream"]).To(HaveKeyWithValue("groups", ConsistOf("engineering", "research")))
		})

		It("Stops forwarding groups after groups_claim is cleared", func() {
			// Login once so that the broker has stored the groups from the custom claim.
			username, password := provisionUserWithUpstreamGroups()
			claims := tokenClaims(loginToken(username, password))
			Expect(claims["upstream"]).To(HaveKeyWithValue("groups", ConsistOf("engineering", "research")))

			setGroupsClaim(nil)

			// The upstream still emits only the custom claim, so the old groups must be cleared.
			Expect(tokenClaims(loginToken(username, password))).NotTo(HaveKeyWithValue("upstream", HaveKey("groups")))
		})
	})

	It("Uses only the configured authorization URL parameters", func() {
		_, err := client.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
			Object: privatev1.IdentityProvider_builder{
				Id: osacIdpID,
				Spec: privatev1.IdentityProviderSpec_builder{
					Oidc: privatev1.OidcConfig_builder{
						AuthorizationUrl: extRealm.AuthorizationURL() + "?acr_values=urn%3Aexample%3Aconfigured-mfa",
					}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.oidc.authorization_url"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Eventually(func(g Gomega) {
			response, getErr := client.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{Id: osacIdpID}.Build())
			g.Expect(getErr).ToNot(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetPhase()).To(
				Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
				"wait for the query-configured authorization URL to reconcile",
			)
		}, 2*time.Minute, time.Second).Should(Succeed())
		Expect(tool.PatchKCIdPDisableTrustManager(ctx, idpAlias)).To(Succeed())

		username, password := provisionUser(ctx, tenantName, idpAlias)

		const requestParamName = "osac_it_request_param"
		var upstreamQuery url.Values
		token, err := tool.simulateOIDCLoginWithRequestParams(
			ctx, "osac-cli", "http://localhost", "", idpAlias, username, password, url.Values{
				"acr_values":     {"urn:example:request-acr"},
				requestParamName: {"must-not-forward"},
			}, &upstreamQuery, nil,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(token).ToNot(BeEmpty())
		Expect(upstreamQuery["acr_values"]).To(Equal([]string{"urn:example:configured-mfa"}))
		Expect(upstreamQuery).ToNot(HaveKey(requestParamName))
	})

	It("Routes by the e-mail domain without a Keycloak IdP alias", func() {
		type organizationDomain struct {
			Name                  string `json:"name"`
			IdentityProviderAlias string `json:"identityProviderAlias"`
			AutoRedirect          bool   `json:"autoRedirect"`
		}
		type organizationResponse struct {
			Domains []organizationDomain `json:"domains"`
		}

		// Keycloak 26.8 stores automatic routing on Organization domains, not on
		// the realm identity-provider configuration.
		Eventually(func(g Gomega) {
			searchCode, searchBody, searchErr := tool.KeycloakAdminRequest(ctx, http.MethodGet,
				fmt.Sprintf("/organizations?search=%s&exact=true", url.QueryEscape(tenantName)), nil)
			g.Expect(searchErr).ToNot(HaveOccurred())
			g.Expect(searchCode).To(Equal(http.StatusOK))
			var searchResults []struct {
				ID string `json:"id"`
			}
			g.Expect(json.Unmarshal(searchBody, &searchResults)).To(Succeed())
			g.Expect(searchResults).To(HaveLen(1))
			orgID := searchResults[0].ID

			code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet,
				fmt.Sprintf("/organizations/%s", url.PathEscape(orgID)), nil)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(code).To(Equal(http.StatusOK))

			var organization organizationResponse
			g.Expect(json.Unmarshal(body, &organization)).To(Succeed())
			var domain *organizationDomain
			for i := range organization.Domains {
				if organization.Domains[i].Name == tenantDomain {
					domain = &organization.Domains[i]
					break
				}
			}
			g.Expect(domain).ToNot(BeNil(), "tenant domain should remain registered")
			g.Expect(domain.IdentityProviderAlias).To(Equal(idpAlias))
			g.Expect(domain.AutoRedirect).To(BeTrue())
		}, 2*time.Minute, time.Second).Should(Succeed())

		username, password := createUpstreamUser(tenantDomain)
		email := fmt.Sprintf("%s@%s", username, tenantDomain)
		var upstreamQuery url.Values
		var loginTrace oidcLoginTrace
		token, loginErr := tool.simulateOIDCLoginWithRequestParams(
			ctx, "osac-cli", "http://localhost", "", "", username, password,
			url.Values{"login_hint": {email}}, &upstreamQuery, &loginTrace,
		)
		Expect(loginErr).ToNot(HaveOccurred())
		Expect(token).ToNot(BeEmpty())

		// Keycloak must select the external provider before presenting an OSAC form.
		Expect(loginTrace.OSACLoginFormShown).To(BeFalse())
		Expect(loginTrace.FirstUpstreamQuery).ToNot(BeNil())
		expectedUpstream, upstreamParseErr := url.Parse(extRealm.AuthorizationURL())
		Expect(upstreamParseErr).ToNot(HaveOccurred())
		actualUpstream, actualParseErr := url.Parse(loginTrace.FirstUpstreamURL)
		Expect(actualParseErr).ToNot(HaveOccurred())
		expectedUpstream.RawQuery = ""
		actualUpstream.RawQuery = ""
		Expect(actualUpstream.String()).To(Equal(expectedUpstream.String()))
		Expect(loginTrace.FirstUpstreamQuery.Get("client_id")).To(Equal(extRealm.ClientID()))
		Expect(loginTrace.FirstUpstreamQuery).ToNot(HaveKey("kc_idp_hint"))
		Expect(loginTrace.FirstUpstreamQuery).ToNot(HaveKey("login_hint"))

		conn, connErr := tool.MakeOIDCGRPCConn(ctx, token)
		Expect(connErr).ToNot(HaveOccurred())
		DeferCleanup(conn.Close)
		capsClient := publicv1.NewCapabilitiesClient(conn)
		_, capsErr := capsClient.Get(ctx, publicv1.CapabilitiesGetRequest_builder{}.Build())
		Expect(capsErr).ToNot(HaveOccurred())
	})

	It("Does not route an unmatched e-mail domain to the tenant provider", func() {
		username, password := createUpstreamUser("unmatched.example.invalid")
		email := fmt.Sprintf("%s@unmatched.example.invalid", username)
		var upstreamQuery url.Values
		var loginTrace oidcLoginTrace
		_, loginErr := tool.simulateOIDCLoginWithRequestParams(
			ctx, "osac-cli", "http://localhost", "", "", username, password,
			url.Values{"login_hint": {email}}, &upstreamQuery, &loginTrace,
		)
		Expect(loginErr).To(HaveOccurred())
		Expect(upstreamQuery).To(BeNil(), "unmatched domain must not reach the external provider")
		Expect(loginTrace.FirstUpstreamQuery).To(BeNil())
		Expect(loginTrace.OSACLoginFormShown).To(BeTrue(),
			"an unmatched domain should fall back to the OSAC login form")
		Expect(loginTrace.OSACLoginFormSubmitted).To(BeTrue())
		Expect(string(loginTrace.OSACLoginPageBody)).To(ContainSubstring("username"))
		Expect(string(loginTrace.OSACLoginPageBody)).ToNot(ContainSubstring(idpAlias))
	})

	It("Scopes IdP user access to their tenant", func() {
		token := provisionAndLogin(ctx, tenantName, idpAlias)

		conn, err := tool.MakeOIDCGRPCConn(ctx, token)
		Expect(err).ToNot(HaveOccurred())
		defer conn.Close()

		// Capabilities is accessible to any authenticated user; success confirms the
		// token is accepted by the OSAC public API with correct tenant scoping.
		capsClient := publicv1.NewCapabilitiesClient(conn)
		capsResp, capsErr := capsClient.Get(ctx, publicv1.CapabilitiesGetRequest_builder{}.Build())
		Expect(capsErr).ToNot(HaveOccurred())
		Expect(capsResp).ToNot(BeNil())
	})

	It("Denies an IdP user access to resources in a different tenant", func() {
		otherTenantName := fmt.Sprintf("other-tenant-%s", uuid.New())
		otherTenantResp, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: otherTenantName,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		otherTenantID := otherTenantResp.GetObject().GetId()
		DeferCleanup(func() {
			_, _ = tenantsClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{
				Id: otherTenantID,
			}.Build())
		})
		waitForTenantSynced(ctx, tenantsClient, otherTenantID)

		token := provisionAndLogin(ctx, tenantName, idpAlias)

		conn, err := tool.MakeOIDCGRPCConn(ctx, token)
		Expect(err).ToNot(HaveOccurred())
		defer conn.Close()

		idpClient := publicv1.NewIdentityProvidersClient(conn)
		_, createErr := idpClient.Create(ctx, publicv1.IdentityProvidersCreateRequest_builder{
			Object: publicv1.IdentityProvider_builder{
				Metadata: publicv1.Metadata_builder{
					Name:   fmt.Sprintf("intruder-%s", uuid.New()),
					Tenant: otherTenantName,
				}.Build(),
				Spec: publicv1.IdentityProviderSpec_builder{
					Title:   "Cross-tenant intruder",
					Enabled: true,
					Oidc: publicv1.OidcConfig_builder{
						AuthorizationUrl: "https://oidc.example.com/authorize",
						TokenUrl:         "https://oidc.example.com/token",
						ClientId:         "intruder",
						// This IdP is never registered/reachable; we only need a
						// structurally valid SecretLocalReference to pass schema
						// validation. The request is expected to be denied before
						// the secret is ever resolved.
						ClientSecretSecret: publicv1.SecretLocalReference_builder{
							Name: "dummy-secret",
						}.Build(),
						Issuer: "https://oidc.example.com",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(createErr).To(HaveOccurred(), "IdP user must not create resources in another tenant")
		grpcStatus, ok := grpcstatus.FromError(createErr)
		Expect(ok).To(BeTrue())
		Expect(grpcStatus.Code()).To(SatisfyAny(
			Equal(grpccodes.PermissionDenied),
			Equal(grpccodes.Unauthenticated),
		))
	})

	It("Rejects login via an unregistered IdP alias", func() {
		rogueAlias := fmt.Sprintf("unregistered-%s", uuid.New())
		_, loginErr := tool.SimulateOIDCLogin(ctx, rogueAlias, "", "")
		Expect(loginErr).To(HaveOccurred(),
			"Login via an unregistered IdP alias must fail — KC should not redirect there")
	})

	It("Verifies the OSAC controller status is READY and the alias is reported", func() {
		// BeforeEach already registers via OSAC API and waits for READY.
		// Explicitly assert the status message contains the KC alias to confirm the
		// controller correctly reconciled the IdP into Keycloak.
		getResp, err := client.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{
			Id: osacIdpID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetStatus().GetPhase()).To(
			Equal(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY),
		)
		Expect(getResp.GetObject().GetStatus().GetMessage()).To(ContainSubstring(idpAlias))

		// Confirm a user can authenticate through the OSAC-reconciled IdP end-to-end.
		token := provisionAndLogin(ctx, tenantName, idpAlias)
		Expect(token).ToNot(BeEmpty())
	})
})
