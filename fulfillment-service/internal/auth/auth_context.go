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
	"slices"

	"github.com/golang-jwt/jwt/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
)

// contextKey is the type used to store the authentication information in the context.
type contextKey int

const (
	subjectContextKey contextKey = iota
	tokenContextKey
	authenticationMethodContextKey
	roleMutationDecisionContextKey
	mutationTargetContextKey
	validatedReferenceContextKey
	authorizedSystemProjectReferenceContextKey
)

const (
	aapSecretReaderClientID = "osac-aap-secret-reader"
	controllerClientID      = "osac-controller"
)

type authorizedSystemProjectReference struct {
	tenant  string
	project string
}

// ContextWithSubject creates a new context containing the given subject.
func ContextWithSubject(parent context.Context, subject *Subject) context.Context {
	return context.WithValue(parent, subjectContextKey, subject)
}

// ContextForMutationTarget limits shared visibility during a mutation's
// target lookup. Looking up shared catalog and configuration references
// during the same request still uses the ordinary visibility.
func ContextForMutationTarget(ctx context.Context) context.Context {
	return context.WithValue(ctx, mutationTargetContextKey, true)
}

// ContextForValidatedReference marks server-side operations on a reference
// that the request already validated as permissible, such as ExternalIPPool
// capacity bookkeeping during an allocation. The data access layer still tags
// such writes as mutation targets; this marker keeps ordinary shared
// visibility for them. It is set only by server code and never derived from
// request input. It does not allow user-directed mutations of shared objects:
// those still require an explicit grant in the shared tenant.
func ContextForValidatedReference(ctx context.Context) context.Context {
	return context.WithValue(ctx, validatedReferenceContextKey, true)
}

// ContextForAuthorizedSystemProjectReference scopes a server-side lookup to a
// system-project reference already authorized by its caller. Keep this context
// on the scoped lookup only; request input must never set it.
func ContextForAuthorizedSystemProjectReference(ctx context.Context, tenant, project string) context.Context {
	if !IsInReservedSystemProjectScope(tenant, project) {
		return ctx
	}
	return context.WithValue(ctx, authorizedSystemProjectReferenceContextKey, authorizedSystemProjectReference{
		tenant: tenant, project: project,
	})
}

func authorizedSystemProjectReferenceFromContext(ctx context.Context) (authorizedSystemProjectReference, bool) {
	reference, ok := ctx.Value(authorizedSystemProjectReferenceContextKey).(authorizedSystemProjectReference)
	return reference, ok
}

// ContextWithAuthorizationDecision applies an authorization decision's
// permission-derived tenant scope to the authenticated subject already in ctx.
func ContextWithAuthorizationDecision(ctx context.Context, decision *AuthzDecision) context.Context {
	if decision == nil {
		return ctx
	}
	subject, ok := SubjectFromContextOK(ctx)
	if !ok || subject == nil {
		return ctx
	}
	scoped := *subject
	scoped.Tenant = decision.SubjectTenant
	scoped.PlatformScoped = decision.PlatformScoped
	scoped.HomeTenant = decision.SubjectHomeTenant
	scoped.Tenants = collections.NewSet(decision.SubjectTenants...)
	if slices.Contains(decision.SubjectTenants, "*") {
		scoped.Tenants = AllTenants
	}
	scoped.BindingAdmin = decision.BindingAdmin
	scoped.TenantAdminTenants = decision.TenantAdminTenants
	scoped.RestrictSharedVisibility = decision.RestrictSharedVisibility
	return ContextWithSubject(ctx, &scoped)
}

// ContextWithAuthenticationMethod records how the request was authenticated.
func ContextWithAuthenticationMethod(parent context.Context, method string) context.Context {
	return context.WithValue(parent, authenticationMethodContextKey, method)
}

// AuthenticationMethodFromContext returns the recorded method, or an empty string if none was recorded.
func AuthenticationMethodFromContext(ctx context.Context) string {
	method, _ := ctx.Value(authenticationMethodContextKey).(string)
	return method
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

// SubjectFromContextOK extracts the subject from the context when present.
func SubjectFromContextOK(ctx context.Context) (*Subject, bool) {
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	return subject, ok
}

// IsControllerServiceAccount reports whether the authenticated caller is the
// fulfillment controller service account. This is intentionally narrower than
// IsAdmin: it is used only for controller-owned lifecycle operations that must
// remain unavailable to ordinary administrators and users.
func IsControllerServiceAccount(ctx context.Context) bool {
	if IsServiceAccount(ctx, "service-account-"+controllerClientID) {
		return true
	}
	token := TokenFromContext(ctx)
	if token == nil {
		return false
	}
	identity, err := ExtractAuthContext(token)
	return err == nil && !identity.ManagedServiceAccountCandidate && matchesClient(identity, controllerClientID)
}

// IsControllerOAuthClient reports whether the request carries a validated JWT
// for the osac-controller OAuth client from the configured issuer.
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
	if !ok || claims["azp"] != controllerClientID {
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
	// Authorization admits this client only through the issuer-bound reader grant.
	claims, _ := token.Claims.(jwt.MapClaims)
	return claims["azp"] == aapSecretReaderClientID
}

// IsNotificationsClient reports whether the authorized caller is the
// osac-notifications service client from the given deployment issuer. It
// applies isNotificationsClientIdentity, the single issuer-bound definition
// the evaluator's grants use, so the Secret and subscription servers hold
// the client to its dedicated grants, like the AAP Secret reader.
func IsNotificationsClient(ctx context.Context, issuer string) bool {
	if issuer == "" {
		return false
	}
	token := TokenFromContext(ctx)
	if token == nil {
		return false
	}
	identity, err := ExtractAuthContext(token)
	if err != nil {
		return false
	}
	return isNotificationsClientIdentity(identity, issuer)
}

// IsTenantAdmin reports whether the caller holds the built-in Tenant Admin Role in tenant.
func IsTenantAdmin(ctx context.Context, tenant string) bool {
	subject, present := SubjectFromContextOK(ctx)
	return present && slices.Contains(subject.TenantAdminTenants, tenant)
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
	// AllowSystemRoleBindingMutation permits the narrowly scoped system-tenant
	// RoleBinding path for the cloud-provider IdP manager.
	AllowSystemRoleBindingMutation bool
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

// AllowsSystemRoleBindingMutation reports whether this request may mutate a
// RoleBinding in the reserved system tenant.
func AllowsSystemRoleBindingMutation(ctx context.Context) bool {
	decision, ok := RoleMutationDecisionFromContext(ctx)
	return ok && decision.AllowSystemRoleBindingMutation
}
