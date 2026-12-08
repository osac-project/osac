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
	"maps"
	"slices"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// CloudProviderAdminRole is the Keycloak assignment that confers platform administrator scope.
const CloudProviderAdminRole = "cloud-provider-admin"

// Canonical IDs from the database seed. An identically named replacement Role
// must never acquire the permissions associated with a Keycloak assignment.
var humanRoleIDs = map[string]string{
	CloudProviderAdminRole:  "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5",
	"cloud-provider-reader": "019dd9f6-36cc-7a35-bfc5-242833f11c2f",
	"tenant-admin":          "019dd9f6-36cd-78bf-9fa2-1be4464108b0",
	"tenant-reader":         "019dd9f6-36ce-78fc-96d8-b87cf58bf14c",
	"tenant-user":           "019dd9f6-36cf-77bc-8041-c6a6a415c185",
	"tenant-idp-manager":    "019dd9f6-d573-beaa-41c5-96965e594cc6",
}

// IsBuiltInHumanRoleName reports whether a name is reserved for a built-in human Role.
func IsBuiltInHumanRoleName(name string) bool {
	_, found := humanRoleIDs[name]
	return found
}

// HumanRoleLoader returns the permission rules of the live shared Roles with the supplied IDs.
type HumanRoleLoader func(ctx context.Context, ids []string) (map[string][]*privatev1.PermissionRule, error)

func isRoleAuthorizedMethod(method string) bool {
	service, _, _ := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	switch service {
	// The permission catalog excludes both Capabilities services.
	case "osac.public.v1.Capabilities", "osac.private.v1.Capabilities", "osac.public.v1.JsonWebKeySet":
		return false
	}
	return strings.HasPrefix(service, "osac.public.v1.") || strings.HasPrefix(service, "osac.private.v1.")
}

func (e *OPAAuthorizationEvaluator) evaluateHumanRoles(
	ctx context.Context, identity *AuthContext, method string, policy map[string]any, decision *AuthzDecision,
) error {
	platformAdmin, _ := policy["is_admin"].(bool)
	globalTenantScope, _ := policy["global_tenant_scope"].(bool)
	if !platformAdmin && !globalTenantScope {
		decision.SubjectTenants = slices.DeleteFunc(decision.SubjectTenants, func(tenant string) bool {
			return tenant == "" || tenant == "*"
		})
	}

	// Project viewer and manager groups grant their existing methods independently.
	projectGrant, _ := policy["project_group_grant"].(bool)
	projectScoped, _ := policy["requires_project_membership"].(bool)
	decision.Allowed = false
	// An ID-backed live RPC lets the server apply visibility to the stored
	// resource. Reviews and creates can supply a tenant without an ID.
	if !platformAdmin && identity.ID == "" && identity.Tenant != "" && identity.Tenant != SharedTenant &&
		!slices.Contains(decision.SubjectTenants, identity.Tenant) {
		return nil
	}

	names, _ := policy["human_role_names"].([]any)
	ids := make([]string, 0, len(names))
	roleNames := make(map[string]string, len(names))
	for _, name := range names {
		roleName, _ := name.(string)
		id, known := humanRoleIDs[roleName]
		if !known {
			return fmt.Errorf("no canonical Role ID for %q", roleName)
		}
		ids = append(ids, id)
		roleNames[id] = roleName
	}
	roles, err := e.humanRoleLoader(ctx, ids)
	if err != nil {
		return fmt.Errorf("load human Role permissions: %w", err)
	}

	scopedMutation := !platformAdmin && roleMutationMethods.Contains(method)
	catalogMethod := strings.TrimPrefix(method, "/")
	delegatedMethods := make(map[string]struct{})
	var delegationRules []authz.BindingGrant
	for id, rules := range roles {
		methods, err := authz.ExpandPermissionRules(e.permissionCatalog, rules)
		if err != nil {
			return fmt.Errorf("expand Role %q: %w", id, err)
		}
		name := roleNames[id]
		adminRole := name == CloudProviderAdminRole || name == "tenant-admin"
		if (!projectScoped || adminRole) && slices.Contains(methods, catalogMethod) {
			decision.Allowed = true
		}
		if scopedMutation {
			for _, method := range methods {
				delegatedMethods[method] = struct{}{}
			}
			delegationRules = append(delegationRules, authz.BindingGrant{RoleID: id, Rules: rules})
		}
	}
	decision.Allowed = decision.Allowed || projectGrant

	if decision.Allowed && scopedMutation {
		methods := slices.Sorted(maps.Keys(delegatedMethods))
		decision.TenantGrants = make(map[string]*authz.Grants, len(decision.SubjectTenants))
		for _, tenant := range decision.SubjectTenants {
			decision.TenantGrants[tenant] = &authz.Grants{Tenant: tenant, Methods: methods, Bindings: delegationRules}
		}
		// Access reviews can supply a target tenant even when the live RPC
		// resolves it later from the stored object.
		if identity.Tenant == SharedTenant || identity.Tenant == SystemTenant {
			decision.Allowed = false
		}
	}
	return nil
}
