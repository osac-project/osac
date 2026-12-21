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
	"fmt"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
)

// ResolveBootstrapAdminIssuer selects the configured issuer or defaults to the
// sole trusted OIDC issuer. An empty result disables platform admin bootstrap.
func ResolveBootstrapAdminIssuer(trustedIssuers []string, configuredIssuer string) (string, error) {
	return resolveTrustedIssuer(trustedIssuers, configuredIssuer)
}

// BootstrapAdminKeycloakID returns the verified Keycloak identity eligible for the
// one-time cloud provider admin binding.
func BootstrapAdminKeycloakID(ctx context.Context, issuer, username string) string {
	token := TokenFromContext(ctx)
	if token == nil || issuer == "" || username == "" || strings.HasPrefix(username, "service-account-") {
		return ""
	}
	identity, err := ExtractAuthContext(token)
	if err != nil || identity.AuthMethod != "jwt" || identity.ManagedServiceAccountCandidate ||
		identity.ClientID != "" || identity.Username != username ||
		!isBootstrapAdminGroup(identity.Groups) || !slices.Contains(identity.Audiences, Audience) {
		return ""
	}
	tokenIssuer, err := normalizeIssuerURL(identity.Issuer)
	if err != nil || tokenIssuer != issuer {
		return ""
	}
	subject, err := token.Claims.GetSubject()
	if err != nil {
		return ""
	}
	return subject
}

func isBootstrapAdminGroup(groups []any) bool {
	return slices.ContainsFunc(groups, func(group any) bool {
		name, ok := group.(string)
		return ok && (name == bootstrapAdminGroup || name == "/"+bootstrapAdminGroup)
	})
}

// ExtractAuthContext extracts an AuthContext from the validated JWT token.
// This preserves the claims needed for Role assignment.
// This function is used by both GrpcAuthzInterceptor (for actual operations) and
// SelfSubjectAccessReviews.Create (for hypothetical permission checks) to ensure
// consistent identity extraction.
func ExtractAuthContext(token *jwt.Token) (*AuthContext, error) {
	// Get the claims from the token:
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, fmt.Errorf("unexpected claims type")
	}

	// Check if this the token corresponds to a Kubernetes service account:
	_, kube := claims["kubernetes.io"]

	authContext := &AuthContext{}
	authContext.extractManagedServiceAccountClaims(claims)

	if kube {
		authContext.AuthMethod = "serviceaccount"
		authContext.Username, _ = claims["sub"].(string)
		authContext.Groups = claimAsAnySlice(claims, "groups")
	} else {
		authContext.AuthMethod = "jwt"
		issuer, err := claims.GetIssuer()
		if err != nil {
			return nil, fmt.Errorf("failed to read JWT issuer: %w", err)
		}
		subject, err := claims.GetSubject()
		if err != nil {
			return nil, fmt.Errorf("failed to read JWT subject: %w", err)
		}
		authContext.Issuer = issuer
		authContext.TokenSubject = subject
		authContext.AuthorizedParty, _ = claims["azp"].(string)
		authContext.ClientID, _ = claims["client_id"].(string)
		if audiences, err := claims.GetAudience(); err == nil {
			authContext.Audiences = audiences
		}

		username, _ := claims["preferred_username"].(string)
		if username == "" {
			username, _ = claims["username"].(string)
		}
		tenant, _ := claims["osac_tenant"].(string)
		if username == "" && tenant != "" {
			username, _ = claims["client_id"].(string)
		}
		authContext.Username = username
		authContext.Groups = claimAsAnySlice(claims, "groups")

		// Handle organization claim - can be array or object
		if orgValue := claims["organization"]; orgValue != nil {
			if orgArray := claimAsAnySlice(claims, "organization"); orgArray != nil {
				authContext.Organization = orgArray
			} else if orgObj, ok := orgValue.(map[string]any); ok {
				authContext.Organization = orgObj
			}
		}
		if authContext.Organization == nil && tenant != "" {
			authContext.Organization = []any{tenant}
		}

		if realmAccess, ok := claims["realm_access"].(map[string]any); ok {
			authContext.RealmAccess = realmAccess
		}
	}

	return authContext, nil
}

func (authContext *AuthContext) extractManagedServiceAccountClaims(claims jwt.MapClaims) {
	azpValue, azpPresent := claims["azp"]
	clientID, azpIsString := azpValue.(string)
	tenantValue, tenantPresent := claims["osac_tenant"]
	tenant, tenantIsString := tenantValue.(string)

	authContext.ManagedServiceAccountCandidate = tenantPresent ||
		(azpIsString && strings.HasPrefix(clientID, serviceaccounts.ManagedClientIDPrefix))
	if !authContext.ManagedServiceAccountCandidate {
		return
	}

	authContext.ManagedServiceAccountClientID = clientID
	authContext.ManagedServiceAccountTenantClaim = tenant
	authContext.ManagedServiceAccountClaimsValid = azpPresent && azpIsString &&
		strings.HasPrefix(clientID, serviceaccounts.ManagedClientIDPrefix) &&
		tenantPresent && tenantIsString && tenant != ""
}

func OrganizationNames(organizationClaim any) ([]string, error) {
	switch organization := organizationClaim.(type) {
	case []any:
		names := make([]string, 0, len(organization))
		for _, name := range organization {
			if value, ok := name.(string); ok {
				names = append(names, value)
			}
		}
		return names, nil
	case map[string]any:
		names := make([]string, 0, len(organization))
		for name := range organization {
			names = append(names, name)
		}
		return names, nil
	default:
		return nil, fmt.Errorf("organization claim should be an array or object, got %T", organizationClaim)
	}
}

// claimAsAnySlice extracts a JWT claim as a slice of any. Returns nil if the claim doesn't exist or isn't a slice.
func claimAsAnySlice(claims jwt.MapClaims, name string) []any {
	value, ok := claims[name]
	if !ok || value == nil {
		return nil
	}
	switch v := value.(type) {
	case []any:
		return v
	case []string:
		result := make([]any, len(v))
		for i, s := range v {
			result[i] = s
		}
		return result
	default:
		return nil
	}
}
