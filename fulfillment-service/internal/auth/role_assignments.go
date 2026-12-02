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

	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// CloudProviderAdminRole is the Keycloak assignment that confers platform administrator scope.
const CloudProviderAdminRole = "cloud-provider-admin"

// CloudProviderAdminRoleID is the canonical ID of the seeded shared Role.
const CloudProviderAdminRoleID = "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"

const bootstrapAdminGroup = "admins"

// CloudProviderIDPManagerRole grants provider-wide identity management.
const CloudProviderIDPManagerRole = "cloud-provider-idp-manager"

// Canonical IDs from the database seed. An identically named replacement Role
// must never acquire the permissions associated with a Keycloak assignment.
var humanRoleIDs = map[string]string{
	CloudProviderAdminRole:      CloudProviderAdminRoleID,
	CloudProviderIDPManagerRole: "019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03",
	"cloud-provider-reader":     "019dd9f6-36cc-7a35-bfc5-242833f11c2f",
	"tenant-admin":              "019dd9f6-36cd-78bf-9fa2-1be4464108b0",
	"tenant-reader":             "019dd9f6-36ce-78fc-96d8-b87cf58bf14c",
	"tenant-user":               "019dd9f6-36cf-77bc-8041-c6a6a415c185",
	"tenant-idp-manager":        "019dd9f6-d573-beaa-41c5-96965e594cc6",
}

// IsBuiltInHumanRoleName reports whether a name is reserved for a built-in human Role.
func IsBuiltInHumanRoleName(name string) bool {
	_, found := humanRoleIDs[name]
	return found
}

const (
	tenantAutomationRoleID    = "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511"
	csiRoleID                 = "6eafb57d-4344-43fc-86eb-8ce17749f5ec"
	platformClientRoleID      = "96536f41-0b4b-4b19-a252-80d22fe84e89"
	emergencyRoleID           = "01a52273-245d-429d-816e-c1bfb6f56a75"
	aapSecretReaderRoleID     = "4f498ad7-77ae-4b97-b634-f6b6bf046a6a"
	meteringReaderRoleID      = "01a26171-89d0-7da0-a442-91925195513e"
	projectViewerRoleID       = "d39c1a91-3e13-4c8c-a123-75d513f50fab"
	projectManagerRoleID      = "d6d219c5-6d62-4374-8f38-858692bee191"
	reflectionRoleID          = "2122939f-a586-499b-bf3d-90f9f10eeb57"
	managedTenantAdminLimitID = "c1313d76-2d2c-4b99-992d-57615414b927"
	managedIDPManagerLimitID  = "d426fd26-cf96-43bb-a451-27c066129a0c"
)

var projectMembershipMethods = collections.NewSet(
	publicv1.Projects_Get_FullMethodName,
	publicv1.Projects_Update_FullMethodName,
	publicv1.Projects_Delete_FullMethodName,
	publicv1.ProjectMemberships_Create_FullMethodName,
	publicv1.ProjectMemberships_Get_FullMethodName,
	publicv1.ProjectMemberships_Update_FullMethodName,
	publicv1.ProjectMemberships_Delete_FullMethodName,
)

func (s *authorizationSubject) addRole(id, tenant string) {
	s.roles = append(s.roles, roleAssignment{key: authz.RoleKey{ID: id, Tenant: tenant}})
}

// addReflectionRole limits the assignment to the reflection endpoint. Reflection
// access does not add permissions to the caller's tenant delegation snapshot.
func (s *authorizationSubject) addReflectionRole(method string) {
	if method == reflectionv1.ServerReflection_ServerReflectionInfo_FullMethodName {
		s.addRole(reflectionRoleID, SystemTenant)
	}
}

func (s *authorizationSubject) usePlatformScope() {
	s.decision.SubjectTenant = SystemTenant
	s.decision.SubjectTenants = []string{"*"}
}

// assignRoles maps verified identity claims to canonical Role IDs and resource scopes.
func (e *RoleEvaluator) assignRoles(ctx context.Context, identity *AuthContext, method string) (authorizationSubject, error) {
	switch {
	case identity.AuthMethod == "jwt" &&
		(identity.AuthorizedParty == aapSecretReaderClientID || identity.ClientID == aapSecretReaderClientID):
		return e.assignAAPReaderRole(identity, method), nil
	case identity.ManagedServiceAccountCandidate:
		return e.assignManagedRoles(ctx, identity, method)
	case matchesClient(identity, meteringClientID):
		return assignMeteringRoles(identity), nil
	case identity.AuthMethod == "serviceaccount":
		return e.assignKubernetesServiceAccountRoles(identity.Username, method), nil
	case identity.AuthMethod == "jwt" && identity.Username != "":
		return assignKeycloakRoles(identity, method), nil
	default:
		return authorizationSubject{}, nil
	}
}

func (e *RoleEvaluator) assignAAPReaderRole(identity *AuthContext, method string) authorizationSubject {
	var subject authorizationSubject
	if method == privatev1.Secrets_Get_FullMethodName && e.isAAPReader(identity) {
		subject.decision.SubjectUser = identity.Username
		subject.usePlatformScope()
		subject.addRole(aapSecretReaderRoleID, SystemTenant)
	}
	return subject
}

// assignMeteringRoles gives the metering client its single private read across tenants. The Role
// holds the active billing assignment read only, and the client never receives reflection.
func assignMeteringRoles(identity *AuthContext) authorizationSubject {
	var subject authorizationSubject
	subject.decision.SubjectUser = identity.Username
	subject.usePlatformScope()
	subject.addRole(meteringReaderRoleID, SystemTenant)
	return subject
}

func (e *RoleEvaluator) assignKubernetesServiceAccountRoles(username, method string) authorizationSubject {
	var subject authorizationSubject
	namespace, name, ok := parseKubernetesServiceAccountUsername(username)
	if !ok {
		return subject
	}
	subject.decision.SubjectUser = name
	subject.decision.SubjectTenant = namespace
	subject.decision.SubjectTenants = []string{namespace}

	if slices.Contains(e.emergencyServiceAccounts, username) {
		subject.usePlatformScope()
		subject.addRole(emergencyRoleID, SystemTenant)
	} else if !projectMembershipMethods.Contains(method) {
		subject.addRole(humanRoleIDs["tenant-user"], SharedTenant)
	}
	return subject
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

func assignKeycloakRoles(identity *AuthContext, method string) authorizationSubject {
	var subject authorizationSubject
	subject.decision.SubjectUser = identity.Username
	tenants, _ := OrganizationNames(identity.Organization)
	tenants = slices.DeleteFunc(tenants, func(tenant string) bool { return tenant == "" || tenant == "*" })
	slices.Sort(tenants)
	subject.decision.SubjectTenants = slices.Compact(tenants)
	if len(subject.decision.SubjectTenants) == 1 && subject.decision.SubjectTenants[0] != SharedTenant {
		subject.decision.SubjectTenant = subject.decision.SubjectTenants[0]
	}

	if matchesClient(identity, "osac-admin") || matchesClient(identity, controllerClientID) {
		subject.usePlatformScope()
		subject.addRole(platformClientRoleID, SystemTenant)
		return subject
	}
	if matchesClient(identity, "osac-ui-backend") {
		subject.addRole(humanRoleIDs["tenant-user"], SharedTenant)
		subject.addReflectionRole(method)
		return subject
	}

	realmRoles, _ := identity.RealmAccess["roles"].([]any)
	switch {
	case slices.Contains(identity.Groups, any(bootstrapAdminGroup)) || slices.Contains(realmRoles, any(CloudProviderAdminRole)):
		subject.usePlatformScope()
		subject.addRole(humanRoleIDs[CloudProviderAdminRole], SharedTenant)
	case slices.Contains(realmRoles, any("osac-csi-driver")):
		// The shared platform CSI client manages volumes across tenants.
		subject.usePlatformScope()
		subject.addRole(csiRoleID, SystemTenant)
		subject.addReflectionRole(method)
	default:
		subject.assignHumanRoles(identity, realmRoles, method)
	}
	return subject
}

// isAAPReader validates all claims required by the dedicated issuer-bound grant.
func (e *RoleEvaluator) isAAPReader(identity *AuthContext) bool {
	return !identity.ManagedServiceAccountCandidate && e.aapSecretReaderIssuer != "" &&
		identity.Issuer == e.aapSecretReaderIssuer && identity.ClientID == aapSecretReaderClientID &&
		matchesClient(identity, aapSecretReaderClientID) && slices.Contains(identity.Audiences, Audience)
}

// matchesClient ties a reserved service-account username to the authorized Keycloak client.
// Keycloak also includes client_id when the client has the corresponding protocol mapper.
func matchesClient(identity *AuthContext, client string) bool {
	return identity.AuthMethod == "jwt" && identity.AuthorizedParty == client && identity.Username == "service-account-"+client &&
		(identity.ClientID == "" || identity.ClientID == client)
}

func (s *authorizationSubject) assignHumanRoles(identity *AuthContext, realmRoles []any, method string) {
	s.delegate = true
	scoped := projectMembershipMethods.Contains(method)
	reader := slices.Contains(realmRoles, any("tenant-reader")) || slices.Contains(realmRoles, any("cloud-provider-reader"))
	tenantAdmin := slices.Contains(realmRoles, any("tenant-admin"))
	idpManager := slices.Contains(realmRoles, any("tenant-idp-manager"))
	providerIDPManager := slices.Contains(realmRoles, any(CloudProviderIDPManagerRole))
	if !reader || tenantAdmin || idpManager {
		s.addReflectionRole(method)
	}
	if tenantAdmin {
		s.addRole(humanRoleIDs["tenant-admin"], SharedTenant)
	}
	if !scoped {
		if providerIDPManager {
			s.globalTenantRole = authz.RoleKey{ID: humanRoleIDs[CloudProviderIDPManagerRole], Tenant: SharedTenant}
			s.roles = append(s.roles, roleAssignment{key: s.globalTenantRole})
		}
		for _, name := range []string{"tenant-idp-manager", "tenant-reader", "cloud-provider-reader"} {
			if slices.Contains(realmRoles, any(name)) {
				s.addRole(humanRoleIDs[name], SharedTenant)
			}
		}
		if !reader && !tenantAdmin && !idpManager && !providerIDPManager {
			s.addRole(humanRoleIDs["tenant-user"], SharedTenant)
		}
		return
	}

	tenant := identity.Tenant
	project := identity.Project
	switch method {
	case publicv1.Projects_Get_FullMethodName, publicv1.Projects_Update_FullMethodName, publicv1.Projects_Delete_FullMethodName:
		project = identity.Name
	case publicv1.ProjectMemberships_Create_FullMethodName:
		if tenant == "" && len(s.decision.SubjectTenants) == 1 {
			tenant = s.decision.SubjectTenants[0]
		}
	}
	if project == "" || !slices.Contains(s.decision.SubjectTenants, tenant) {
		return
	}

	var groups []any
	switch organization := identity.Organization.(type) {
	case map[string]any:
		membership, _ := organization[tenant].(map[string]any)
		groups, _ = membership["groups"].([]any)
	case []any:
		groups = identity.Groups
	}
	if slices.Contains(groups, any("/"+project+"/system:managers")) {
		s.addRole(projectManagerRoleID, SystemTenant)
	}
	if slices.Contains(groups, any("/"+project+"/system:viewers")) {
		s.addRole(projectViewerRoleID, SystemTenant)
	}
}

func (e *RoleEvaluator) assignManagedRoles(ctx context.Context, identity *AuthContext, method string) (authorizationSubject, error) {
	var subject authorizationSubject
	if identity.AuthMethod != "jwt" || !identity.ManagedServiceAccountClaimsValid || e.serviceAccountResolver == nil ||
		method == publicv1.Events_Watch_FullMethodName || method == publicv1.ConsoleSessions_Create_FullMethodName {
		return subject, nil
	}
	account, err := e.serviceAccountResolver(ctx, identity.ManagedServiceAccountClientID, identity.ManagedServiceAccountTenantClaim)
	if err != nil {
		return subject, fmt.Errorf("resolve managed service-account authorization: %w", err)
	}
	if account == nil || account.ClientID != identity.ManagedServiceAccountClientID ||
		account.Tenant != identity.ManagedServiceAccountTenantClaim {
		return subject, nil
	}

	subject.decision = AuthzDecision{
		SubjectUser:           account.ClientID,
		SubjectTenant:         account.Tenant,
		SubjectTenants:        []string{account.Tenant},
		ManagedServiceAccount: true,
	}
	for _, binding := range account.Roles {
		key := authz.RoleKey{Tenant: SharedTenant, ID: humanRoleIDs[binding.Name]}
		var limit authz.RoleKey
		switch binding.Name {
		case "tenant-admin":
			limit = authz.RoleKey{ID: managedTenantAdminLimitID, Tenant: SystemTenant}
		case "tenant-idp-manager":
			limit = authz.RoleKey{ID: managedIDPManagerLimitID, Tenant: SystemTenant}
		case "tenant-automation":
			key.ID = tenantAutomationRoleID
		case "osac-csi-driver":
			if account.Tenant != SystemTenant {
				continue
			}
			key = authz.RoleKey{ID: csiRoleID, Tenant: SystemTenant}
		default:
			continue
		}
		if binding.Key != key {
			continue
		}
		subject.roles = append(subject.roles, roleAssignment{key: key, limit: limit})
		if key.ID == csiRoleID {
			subject.decision.SubjectTenants = []string{"*"}
		}
	}
	return subject, nil
}
