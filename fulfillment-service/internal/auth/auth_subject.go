/*
Copyright (c) 2025 Red Hat Inc.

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
	"slices"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Subject represents an entity, such as person or a service account.
type Subject struct {
	// BindingAdmin scopes account-use grants on ordinary RoleBinding requests.
	BindingAdmin *BindingAdmin

	// User is the name of the user.
	User string

	// Tenant is the subject's tenant for authorization.
	Tenant string

	// PlatformScoped reports whether platform scope replaced Tenant with the system tenant.
	PlatformScoped bool

	// HomeTenant is the subject's home tenant when PlatformScoped is true.
	// An empty value then means the home tenant is unknown.
	HomeTenant string

	// Tenants is the set of tenants visible to the subject, before tenancy logic adds shared.
	// It may be the universal set if all tenants are visible.
	Tenants collections.Set[string]

	// TenantAdminTenants contains tenants with a live built-in Tenant Admin assignment.
	TenantAdminTenants []string

	// CloudProviderAdmin reports a live built-in Cloud Provider Admin assignment.
	CloudProviderAdmin bool

	// RestrictSharedVisibility limits shared objects to an explicit method grant.
	RestrictSharedVisibility bool

	// ManagedServiceAccount marks an authenticated, Fulfillment-managed client for this request.
	ManagedServiceAccount bool

	// ServiceAccountName is the account name when authentication identifies a JWT service account.
	ServiceAccountName string

	// ServiceAccountID is the resource ID when the subject is a Fulfillment-managed service
	// account. It is empty for service accounts that aren't Fulfillment resources.
	ServiceAccountID string
}

// SubjectResolver constructs a complete subject for an authenticated identity and RPC.
type SubjectResolver interface {
	ResolveSubject(context.Context, *AuthContext, string) (*Subject, error)
}

// ResolveSubject determines identity and membership without assigning Roles or
// expanding permissions. Authz applies the live permission-derived tenant scope.
func (e *RoleEvaluator) ResolveSubject(ctx context.Context, identity *AuthContext, method string) (*Subject, error) {
	subject, err := resolveSubject(identity)
	if err != nil {
		return nil, err
	}
	platform := false
	switch {
	case identity.AuthMethod == "jwt" &&
		(identity.AuthorizedParty == aapSecretReaderClientID || identity.ClientID == aapSecretReaderClientID):
		platform = method == privatev1.Secrets_Get_FullMethodName && e.isAAPReader(identity)
	case identity.ManagedServiceAccountCandidate:
		// Resolve the resource identity for attribution. Authz still checks the
		// live account and RoleBindings before permitting the request.
		if e.serviceAccountResolver != nil {
			account, err := e.serviceAccountResolver(ctx, subject.User, subject.Tenant)
			if err != nil {
				return nil, fmt.Errorf("resolve managed service-account scope: %w", err)
			}
			if account != nil && account.ClientID == subject.User && account.Tenant == subject.Tenant {
				subject.ServiceAccountName = account.Name
				subject.ServiceAccountID = account.ID
				for _, binding := range account.Roles {
					if account.Tenant == SystemTenant && binding.Name == csiClientID &&
						binding.Key == (authz.RoleKey{ID: csiRoleID, Tenant: SystemTenant}) {
						subject.Tenants = AllTenants
						break
					}
				}
			}
		}
	case identity.AuthMethod == "serviceaccount":
		platform = slices.Contains(e.emergencyServiceAccounts, identity.Username)
	case identity.AuthMethod == "jwt":
		roles, _ := identity.RealmAccess["roles"].([]any)
		platform = matchesClient(identity, "osac-admin") || matchesClient(identity, controllerClientID) ||
			(matchesClient(identity, csiClientID) && slices.Contains(roles, any(csiClientID))) ||
			e.isNotificationsClient(identity)
	}
	if platform {
		subject.PlatformScoped = true
		subject.HomeTenant = subject.Tenant
		if subject.HomeTenant == "" && identity.AuthMethod == "jwt" {
			// Only verified deployment clients have a default home.
			subject.HomeTenant = SystemTenant
		}
		subject.Tenant = SystemTenant
		subject.Tenants = AllTenants
	}
	return subject, nil
}

// resolveSubject constructs the caller's base identity and tenant membership.
// ResolveSubject adds configured and method-dependent scope during authentication.
func resolveSubject(identity *AuthContext) (*Subject, error) {
	if identity == nil {
		return nil, errors.New("authentication identity is mandatory")
	}
	subject := &Subject{User: identity.Username}
	switch {
	case identity.AuthMethod == "serviceaccount":
		namespace, name, ok := parseKubernetesServiceAccountUsername(identity.Username)
		if !ok {
			return nil, errors.New("invalid Kubernetes service-account identity")
		}
		subject.User = name
		subject.Tenant = namespace
		subject.Tenants = collections.NewSet(namespace)
	case identity.ManagedServiceAccountCandidate:
		if !identity.ManagedServiceAccountClaimsValid ||
			identity.ManagedServiceAccountClientID == "" ||
			identity.ManagedServiceAccountTenantClaim == "" {
			return nil, errors.New("invalid managed service-account identity claims")
		}
		subject.User = identity.ManagedServiceAccountClientID
		subject.Tenant = identity.ManagedServiceAccountTenantClaim
		subject.Tenants = collections.NewSet(subject.Tenant)
		subject.ManagedServiceAccount = true
	case identity.AuthMethod == "jwt":
		tenants, err := OrganizationNames(identity.Organization)
		if err != nil && identity.Organization != nil {
			return nil, err
		}
		tenants = slices.DeleteFunc(tenants, func(tenant string) bool {
			return tenant == "" || tenant == "*"
		})
		slices.Sort(tenants)
		tenants = slices.Compact(tenants)
		if len(tenants) == 1 && tenants[0] != SharedTenant {
			subject.Tenant = tenants[0]
		}
		subject.Tenants = collections.NewSet(tenants...)
		if matchesClient(identity, identity.AuthorizedParty) {
			subject.ServiceAccountName = identity.Username
		}
	default:
		return nil, fmt.Errorf("unsupported authentication method %q", identity.AuthMethod)
	}
	if subject.User == "" {
		return nil, errors.New("authenticated identity has no username")
	}
	return subject, nil
}

func parseKubernetesServiceAccountUsername(username string) (namespace, name string, ok bool) {
	account, ok := strings.CutPrefix(username, "system:serviceaccount:")
	if !ok {
		return "", "", false
	}
	namespace, name, ok = strings.Cut(account, ":")
	if !ok || namespace == "" || name == "" || strings.Contains(name, ":") {
		return "", "", false
	}
	return namespace, name, true
}
