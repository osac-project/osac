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

	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Built-in human role names
const (
	CloudProviderAdminRole      = "cloud-provider-admin"
	CloudProviderIDPManagerRole = "cloud-provider-idp-manager"
	CloudProviderReaderRole     = "cloud-provider-reader"
	TenantAdminRole             = "tenant-admin"
	TenantReaderRole            = "tenant-reader"
	TenantIDPManagerRole        = "tenant-idp-manager"
	TenantUser                  = "tenant-user"
)

// CloudProviderAdminRoleID is the canonical ID of the seeded shared Role.
const CloudProviderAdminRoleID = "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"

// TenantAdminRoleID is the canonical ID of the seeded shared tenant-admin Role.
const TenantAdminRoleID = "019dd9f6-36cd-78bf-9fa2-1be4464108b0"

const bootstrapAdminGroup = "admins"

const csiClientID = "osac-csi-driver"

const notificationsClientID = "osac-notifications"

// Canonical IDs from the database seed. An identically named replacement Role
// must never acquire the additional scope of a built-in Role.
var humanRoleIDs = map[string]string{
	CloudProviderAdminRole:      CloudProviderAdminRoleID,
	CloudProviderIDPManagerRole: "019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03",
	CloudProviderReaderRole:     "019dd9f6-36cc-7a35-bfc5-242833f11c2f",
	TenantAdminRole:             TenantAdminRoleID,
	TenantReaderRole:            "019dd9f6-36ce-78fc-96d8-b87cf58bf14c",
	TenantUser:                  "019dd9f6-36cf-77bc-8041-c6a6a415c185",
	TenantIDPManagerRole:        "019dd9f6-d573-beaa-41c5-96965e594cc6",
}

// IsBuiltInHumanRoleName reports whether a name is reserved for a built-in human Role.
func IsBuiltInHumanRoleName(name string) bool {
	_, found := humanRoleIDs[name]
	return found
}

// IsBuiltInHumanRole reports whether the key identifies the canonical shared Role.
func IsBuiltInHumanRole(key authz.RoleKey, name string) bool {
	id, found := humanRoleIDs[name]
	return found && key.ID == id && key.Tenant == SharedTenant
}

const (
	tenantAutomationRoleID                      = "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511"
	csiRoleID                                   = "6eafb57d-4344-43fc-86eb-8ce17749f5ec"
	notificationsRoleID                         = "9e0a1b2c-3d4e-4f5a-6b7c-8d9e0f1a2b3e"
	notificationsSecretReaderRoleID             = "5a5b5c5d-6e6f-4a5b-8c5d-9e5f0a5b5c5d"
	notificationsSubscriptionStatusWriterRoleID = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
	platformClientRoleID                        = "96536f41-0b4b-4b19-a252-80d22fe84e89"
	emergencyRoleID                             = "01a52273-245d-429d-816e-c1bfb6f56a75"
	aapSecretReaderRoleID                       = "4f498ad7-77ae-4b97-b634-f6b6bf046a6a"
	projectViewerRoleID                         = "d39c1a91-3e13-4c8c-a123-75d513f50fab"
	projectManagerRoleID                        = "d6d219c5-6d62-4374-8f38-858692bee191"
	reflectionRoleID                            = "2122939f-a586-499b-bf3d-90f9f10eeb57"
	managedTenantAdminLimitID                   = "c1313d76-2d2c-4b99-992d-57615414b927"
	managedIDPManagerLimitID                    = "d426fd26-cf96-43bb-a451-27c066129a0c"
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

func (s *authorizationSubject) usePlatformScope(defaultHomeTenant string) {
	// Preserve the original home. Only verified deployment clients have a default home.
	if !s.decision.PlatformScoped {
		s.decision.SubjectHomeTenant = s.decision.SubjectTenant
		if s.decision.SubjectHomeTenant == "" {
			s.decision.SubjectHomeTenant = defaultHomeTenant
		}
	}
	s.decision.PlatformScoped = true
	s.decision.SubjectTenant = SystemTenant
	s.decision.SubjectTenants = []string{"*"}
}

// assignRoles selects Roles for the complete authenticated subject.
func (e *RoleEvaluator) assignRoles(ctx context.Context, subject *authorizationSubject, identity *AuthContext, method string) error {
	switch {
	case identity.AuthMethod == "jwt" &&
		(identity.AuthorizedParty == aapSecretReaderClientID || identity.ClientID == aapSecretReaderClientID):
		e.assignAAPReaderRole(subject, identity, method)
	case identity.ManagedServiceAccountCandidate:
		return e.assignManagedRoles(ctx, subject, identity, method)
	case identity.AuthMethod == "serviceaccount":
		e.assignKubernetesServiceAccountRoles(subject, identity.Username, method)
	case identity.AuthMethod == "jwt" && identity.Username != "":
		return e.assignJWT(ctx, subject, identity, method)
	}
	return nil
}

func (e *RoleEvaluator) assignAAPReaderRole(subject *authorizationSubject, identity *AuthContext, method string) {
	if method == privatev1.Secrets_Get_FullMethodName && e.isAAPReader(identity) {
		subject.addRole(aapSecretReaderRoleID, SystemTenant)
	}
}

func (e *RoleEvaluator) assignKubernetesServiceAccountRoles(subject *authorizationSubject, username, method string) {
	if slices.Contains(e.emergencyServiceAccounts, username) {
		subject.addRole(emergencyRoleID, SystemTenant)
	} else if !projectMembershipMethods.Contains(method) {
		subject.addRole(humanRoleIDs["tenant-user"], SharedTenant)
	}
}

func (e *RoleEvaluator) assignJWT(ctx context.Context, subject *authorizationSubject, identity *AuthContext, method string) error {
	switch {
	case matchesClient(identity, "osac-admin"), matchesClient(identity, controllerClientID):
		subject.addRole(platformClientRoleID, SystemTenant)
	case matchesClient(identity, "osac-ui-backend"):
		subject.addRole(humanRoleIDs["tenant-user"], SharedTenant)
		subject.addReflectionRole(method)
	case matchesClient(identity, csiClientID):
		realmRoles, _ := identity.RealmAccess["roles"].([]any)
		if slices.Contains(realmRoles, any(csiClientID)) {
			subject.addRole(csiRoleID, SystemTenant)
			subject.addReflectionRole(method)
		}
	case e.isNotificationsClient(identity):
		subject.addRole(notificationsRoleID, SystemTenant)
		subject.addReflectionRole(method)
		// The webhook signing-secret read is the client's only Secrets
		// access. Grant it through a dedicated Role on Secrets/Get alone,
		// like the AAP reader, so the ingest Role never carries it.
		if method == privatev1.Secrets_Get_FullMethodName {
			subject.addRole(notificationsSecretReaderRoleID, SystemTenant)
		}
		// The worker's subscription writes are status-only. Grant the
		// Update method through a dedicated Role assigned on that method
		// alone, so the ingest Role stays read-only on subscriptions; the
		// subscription server holds the write to the two status paths.
		if method == privatev1.NotificationSubscriptions_Update_FullMethodName {
			subject.addRole(notificationsSubscriptionStatusWriterRoleID, SystemTenant)
		}
	default:
		issuer, err := normalizeIssuerURL(identity.Issuer)
		if err != nil || e.userRoleResolver == nil || issuer == "" || issuer != e.userRoleIssuer || identity.TokenSubject == "" {
			return nil
		}
		tenants := subject.Tenants.Inclusions()
		bindings, err := e.userRoleResolver(ctx, append(tenants, SystemTenant), subject.User, identity.TokenSubject)
		if err != nil {
			return fmt.Errorf("resolve User RoleBindings: %w", err)
		}
		subject.assignUserRoles(identity, bindings, method)
	}
	return nil
}

// isAAPReader validates all claims required by the dedicated issuer-bound grant.
func (e *RoleEvaluator) isAAPReader(identity *AuthContext) bool {
	return !identity.ManagedServiceAccountCandidate && e.aapSecretReaderIssuer != "" &&
		identity.Issuer == e.aapSecretReaderIssuer && identity.ClientID == aapSecretReaderClientID &&
		matchesClient(identity, aapSecretReaderClientID) && slices.Contains(identity.Audiences, Audience)
}

// isNotificationsClient validates all claims required by the issuer-bound
// notifications grants, so a token from another trusted issuer cannot claim
// the platform-scoped notifications identity. IsNotificationsClient applies
// the same definition to a request context.
func (e *RoleEvaluator) isNotificationsClient(identity *AuthContext) bool {
	return isNotificationsClientIdentity(identity, e.notificationsIssuer)
}

// isNotificationsClientIdentity is the single definition of the
// osac-notifications client: the deployment issuer, the service-account
// client claims, and the API audience, and never a managed service-account
// candidate.
func isNotificationsClientIdentity(identity *AuthContext, issuer string) bool {
	return issuer != "" && !identity.ManagedServiceAccountCandidate &&
		identity.Issuer == issuer &&
		matchesClient(identity, notificationsClientID) && slices.Contains(identity.Audiences, Audience)
}

// matchesClient ties a service-account username to the authorized Keycloak client.
// Keycloak also includes client_id when the client has the corresponding protocol mapper.
func matchesClient(identity *AuthContext, client string) bool {
	return client != "" && identity.AuthMethod == "jwt" && identity.AuthorizedParty == client &&
		identity.Username == "service-account-"+client &&
		(identity.ClientID == "" || identity.ClientID == client)
}

func (s *authorizationSubject) assignUserRoles(identity *AuthContext, bindings map[string][]authz.RoleKey, method string) {
	s.usesUserAssignments = true
	projectMethod := projectMembershipMethods.Contains(method)
	tenants := s.decision.SubjectTenants
	if len(tenants) == 0 {
		// The empty scope admits the fallback RPC while leaving only shared visibility.
		tenants = []string{""}
	}
	// A bootstrap admin's system User can be outside the token's organizations.
	if !slices.Contains(tenants, SystemTenant) {
		for _, key := range bindings[SystemTenant] {
			if IsBuiltInHumanRole(key, CloudProviderAdminRole) {
				s.roles = append(s.roles, roleAssignment{key: key, tenant: SystemTenant})
			}
		}
	}
	for _, tenant := range tenants {
		keys, bound := bindings[tenant]
		if !bound {
			keys = []authz.RoleKey{{ID: humanRoleIDs["tenant-user"], Tenant: SharedTenant}}
		}
		for _, key := range keys {
			isPlatformAdmin := IsBuiltInHumanRole(key, CloudProviderAdminRole)
			if (isPlatformAdmin && tenant != SystemTenant) || (key.Tenant == SystemTenant && key.ID == csiRoleID) {
				continue
			}
			isAdmin := IsBuiltInHumanRole(key, TenantAdminRole)
			if projectMethod && !isAdmin && !isPlatformAdmin {
				continue
			}
			s.roles = append(s.roles, roleAssignment{key: key, tenant: tenant})
			if method == reflectionv1.ServerReflection_ServerReflectionInfo_FullMethodName &&
				(IsBuiltInHumanRole(key, TenantUser) || isAdmin || IsBuiltInHumanRole(key, TenantIDPManagerRole)) {
				s.roles = append(s.roles, roleAssignment{key: authz.RoleKey{ID: reflectionRoleID, Tenant: SystemTenant}, tenant: tenant, limit: key})
			}
		}
	}
	if projectMethod {
		s.assignProjectRoles(identity, method)
	}
}

func (s *authorizationSubject) addScopedRole(id, roleTenant, scope string) {
	s.roles = append(s.roles, roleAssignment{key: authz.RoleKey{ID: id, Tenant: roleTenant}, tenant: scope})
}

func (s *authorizationSubject) assignProjectRoles(identity *AuthContext, method string) {
	tenant := identity.Tenant
	project := identity.Project
	switch method {
	case publicv1.Projects_Get_FullMethodName, publicv1.Projects_Update_FullMethodName, publicv1.Projects_Delete_FullMethodName:
		project = identity.Name
	case publicv1.ProjectMemberships_Create_FullMethodName:
		if tenant == "" && s.Tenants.Finite() {
			if tenants := s.Tenants.Inclusions(); len(tenants) == 1 {
				tenant = tenants[0]
			}
		}
	}
	if project == "" || !s.Tenants.Contains(tenant) {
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
		s.addScopedRole(projectManagerRoleID, SystemTenant, tenant)
	}
	if slices.Contains(groups, any("/"+project+"/system:viewers")) {
		s.addScopedRole(projectViewerRoleID, SystemTenant, tenant)
	}
}

func (e *RoleEvaluator) assignManagedRoles(ctx context.Context, subject *authorizationSubject, identity *AuthContext, method string) error {
	if identity.AuthMethod != "jwt" || !identity.ManagedServiceAccountClaimsValid || e.serviceAccountResolver == nil ||
		method == publicv1.Events_Watch_FullMethodName || method == publicv1.ConsoleSessions_Create_FullMethodName {
		return nil
	}
	account, err := e.serviceAccountResolver(ctx, identity.ManagedServiceAccountClientID, identity.ManagedServiceAccountTenantClaim)
	if err != nil {
		return fmt.Errorf("resolve managed service-account authorization: %w", err)
	}
	if account == nil || account.ClientID != identity.ManagedServiceAccountClientID ||
		account.Tenant != identity.ManagedServiceAccountTenantClaim ||
		account.ClientID != subject.User || account.Tenant != subject.Tenant || !subject.ManagedServiceAccount {
		return nil
	}
	// A tenant grant cannot inherit scope from a CSI binding revoked after authn.
	if subject.Tenants.Universal() && (account.Tenant != SystemTenant ||
		!slices.ContainsFunc(account.Roles, func(binding serviceaccounts.BoundRole) bool {
			return binding.Name == "osac-csi-driver" &&
				binding.Key == (authz.RoleKey{ID: csiRoleID, Tenant: SystemTenant})
		})) {
		return nil
	}
	for _, binding := range account.Roles {
		key := authz.RoleKey{Tenant: SharedTenant, ID: humanRoleIDs[binding.Name]}
		var limit authz.RoleKey
		switch binding.Name {
		case TenantAdminRole:
			limit = authz.RoleKey{ID: managedTenantAdminLimitID, Tenant: SystemTenant}
		case TenantIDPManagerRole:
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
	}
	return nil
}
