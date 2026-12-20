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
	// User is the name of the user.
	User string

	// Tenant is the subject's home tenant. It is empty when the home tenant is unknown.
	Tenant string

	// Tenants is the set of tenants visible to the subject, before tenancy logic adds shared.
	// It may be the universal set if all tenants are visible.
	Tenants collections.Set[string]

	// ManagedServiceAccount marks an authenticated, Fulfillment-managed client for this request.
	ManagedServiceAccount bool
}

// SubjectResolver constructs a complete subject for an authenticated identity and RPC.
type SubjectResolver interface {
	ResolveSubject(context.Context, *AuthContext, string) (*Subject, error)
}

// ResolveSubject determines identity and tenant scope without assigning Roles or
// expanding the caller's full permission set. Authz performs those operations.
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
		// Only the managed system CSI account can have wider scope than its tenant.
		// Account existence and all other RoleBindings are checked by authz.
		if subject.ManagedServiceAccount && subject.Tenant == SystemTenant && e.serviceAccountResolver != nil {
			account, err := e.serviceAccountResolver(ctx, subject.User, subject.Tenant)
			if err != nil {
				return nil, fmt.Errorf("resolve managed service-account scope: %w", err)
			}
			if account != nil && account.ClientID == subject.User && account.Tenant == subject.Tenant {
				for _, binding := range account.Roles {
					if binding.Name == "osac-csi-driver" &&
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
		if matchesClient(identity, "osac-ui-backend") {
			return subject, nil
		}
		roles, _ := identity.RealmAccess["roles"].([]any)
		platform = matchesClient(identity, "osac-admin") || matchesClient(identity, controllerClientID) ||
			slices.Contains(identity.Groups, any(bootstrapAdminGroup)) ||
			slices.Contains(roles, any(CloudProviderAdminRole)) || slices.Contains(roles, any("osac-csi-driver"))
		if !platform && slices.Contains(roles, any(CloudProviderIDPManagerRole)) &&
			!projectMembershipMethods.Contains(method) && !roleMutationMethods.Contains(method) {
			// This scope is method-specific and follows the live provider grant,
			// unlike the fixed platform identities above.
			platform, err = e.hasProviderTenantScope(ctx, method)
			if err != nil {
				return nil, err
			}
		}
	}
	if platform {
		subject.Tenant = SystemTenant
		subject.Tenants = AllTenants
	}
	return subject, nil
}

func (e *RoleEvaluator) hasProviderTenantScope(ctx context.Context, method string) (bool, error) {
	key := authz.RoleKey{ID: humanRoleIDs[CloudProviderIDPManagerRole], Tenant: SharedTenant}
	grants, err := e.roleLoader(ctx, []authz.RoleKey{key})
	if err != nil {
		return false, fmt.Errorf("load provider tenant scope: %w", err)
	}
	methods, err := authz.ExpandPermissionRules(e.permissionCatalog, grants[key])
	if err != nil {
		return false, fmt.Errorf("resolve provider tenant scope: %w", err)
	}
	return slices.Contains(methods, strings.TrimPrefix(method, "/")), nil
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
