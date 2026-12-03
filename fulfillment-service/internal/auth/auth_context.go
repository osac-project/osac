/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// This file contains functions that extract information from the context.

package auth

import (
	"context"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
)

// contextKey is the type used to store the authentication information in the context.
type contextKey int

const (
	subjectContextKey contextKey = iota
	tokenContextKey
	authenticationMethodContextKey
	roleMutationDecisionContextKey
)

const aapSecretReaderClientID = "osac-aap-secret-reader"
const controllerOAuthClientID = "osac-controller"

// ContextWithSubject creates a new context containing the given subject.
func ContextWithSubject(parent context.Context, subject *Subject) context.Context {
	return context.WithValue(parent, subjectContextKey, subject)
}

// ContextWithAuthenticationMethod records how the request was authenticated.
func ContextWithAuthenticationMethod(parent context.Context, method string) context.Context {
	return context.WithValue(parent, authenticationMethodContextKey, method)
}

// IsServiceAccount reports whether the authenticated caller is the named
// Kubernetes service account. The authentication method check prevents a JWT
// user with the same username from being treated as a service account.
func IsServiceAccount(ctx context.Context, name string) bool {
	subject, subjectOK := ctx.Value(subjectContextKey).(*Subject)
	method, methodOK := ctx.Value(authenticationMethodContextKey).(string)
	return subjectOK && methodOK && method == "serviceaccount" && subject.User == name
}

// SubjectFromContext extracts the subject from the context. Panics if there is no subject in the
// context.
func SubjectFromContext(ctx context.Context) *Subject {
	subject := ctx.Value(subjectContextKey)
	switch subject := subject.(type) {
	case *Subject:
		return subject
	default:
		panic("failed to get subject from context")
	}
}

// IsControllerServiceAccount reports whether the authenticated subject uses the
// controller service-account name. Keep this for existing controller lifecycle
// operations; reserved Project creation must use IsControllerOAuthClient so a
// Kubernetes service account with the same name cannot create the Project.
func IsControllerServiceAccount(ctx context.Context) bool {
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	return ok && (subject.User == "service-account-osac-controller" ||
		strings.HasSuffix(subject.User, ":service-account-osac-controller"))
}

// IsControllerOAuthClient reports whether the request carries a validated JWT
// for the configured osac-controller OAuth client. The issuer must match the
// issuer configured for that client; a Kubernetes service account with a
// matching username is not sufficient.
func IsControllerOAuthClient(ctx context.Context, issuer string) bool {
	if issuer == "" {
		return false
	}
	method, ok := ctx.Value(authenticationMethodContextKey).(string)
	if !ok || method != "jwt" {
		return false
	}
	token := TokenFromContext(ctx)
	if token == nil {
		return false
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || claims["azp"] != controllerOAuthClientID {
		return false
	}
	tokenIssuer, err := claims.GetIssuer()
	return err == nil && tokenIssuer == issuer
}

// IsAAPSecretReader reports whether the authorized caller is the dedicated AAP Secret reader.
func IsAAPSecretReader(ctx context.Context) bool {
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	method, _ := ctx.Value(authenticationMethodContextKey).(string)
	if !ok || subject == nil || subject.User != "service-account-"+aapSecretReaderClientID || method != "jwt" {
		return false
	}
	token := TokenFromContext(ctx)
	if token == nil {
		return false
	}
	// The policy admits this authorized party only through the issuer-bound reader grant.
	claims, _ := token.Claims.(jwt.MapClaims)
	return claims["azp"] == aapSecretReaderClientID
}

// IsTenantAdmin reports whether the authenticated JWT grants the tenant-admin realm role.
func IsTenantAdmin(ctx context.Context) bool {
	token := TokenFromContext(ctx)
	if token == nil {
		return false
	}
	authContext, err := ExtractAuthContext(token)
	if err != nil || authContext.RealmAccess == nil {
		return false
	}
	roles, ok := authContext.RealmAccess["roles"].([]any)
	if !ok {
		return false
	}
	for _, role := range roles {
		if role == "tenant-admin" {
			return true
		}
	}
	return false
}

// ContextWithToken creates a new context containing the given validated JWT token.
func ContextWithToken(parent context.Context, token *jwt.Token) context.Context {
	return context.WithValue(parent, tokenContextKey, token)
}

// TokenFromContext extracts the validated JWT token from the context. Returns nil if there is no token in the context.
func TokenFromContext(ctx context.Context) *jwt.Token {
	value := ctx.Value(tokenContextKey)
	if value == nil {
		return nil
	}
	token, ok := value.(*jwt.Token)
	if !ok {
		return nil
	}
	return token
}

// RoleMutationDecision records grants for a given subject when they make a request to mutate a role or rolebinding
type RoleMutationDecision struct {
	// Grants is a map of tenant name to assigned grants
	Grants map[string]*authz.Grants
}

// ContextWithRoleMutationDecision attaches the request-local mutation decision.
func ContextWithRoleMutationDecision(ctx context.Context, decision RoleMutationDecision) context.Context {
	return context.WithValue(ctx, roleMutationDecisionContextKey, decision)
}

// RoleMutationDecisionFromContext reports the named-role mutation decision, when present.
func RoleMutationDecisionFromContext(ctx context.Context) (RoleMutationDecision, bool) {
	decision, ok := ctx.Value(roleMutationDecisionContextKey).(RoleMutationDecision)
	return decision, ok
}
