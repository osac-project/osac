#
# Copyright (c) 2025 Red Hat Inc.
#
# Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
# the License. You may obtain a copy of the License at
#
#   http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
# "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
# specific language governing permissions and limitations under the License.
#

package authz

import rego.v1

default allow := false

# Tokens issued to the dedicated AAP client use only the Secret read grant.
is_aap_secret_reader_client if {
  input.auth.identity.authnMethod == "jwt"
  input.auth.identity.azp == data.aap_secret_reader_client_id
}

aap_secret_read_allowed if {
  is_aap_secret_reader_client
  not is_managed_service_account_candidate
  data.aap_secret_reader_issuer != ""
  input.auth.identity.iss == data.aap_secret_reader_issuer
  data.aap_secret_reader_audience in input.auth.identity.aud
  input.auth.identity.client_id == data.aap_secret_reader_client_id
  subject_name == concat("", ["service-account-", data.aap_secret_reader_client_id])
  grpc_method == "/osac.private.v1.Secrets/Get"
}

# A managed-client marker suppresses all legacy JWT role and group grants. The
# marker is based on signed claims; policy grants require a current database
# resolution by the authorization evaluator.
default is_managed_service_account_candidate := false
is_managed_service_account_candidate if {
  input.auth.identity.managed_service_account_candidate == true
}

default is_managed_service_account_valid := false
is_managed_service_account_valid if {
  is_managed_service_account_candidate
  not is_aap_secret_reader_client
  input.auth.identity.authnMethod == "jwt"
  input.auth.identity.managed_service_account_claims_valid == true
  input.auth.identity.managed_service_account_valid == true
}

is_legacy_principal if {
  not is_managed_service_account_candidate
  not is_aap_secret_reader_client
}

allow if {
  is_legacy_principal
  legacy_allow
}

allow if {
  is_managed_service_account_valid
  managed_service_account_grant
}

allow if aap_secret_read_allowed

# Emergency service accounts are Kubernetes service accounts that are allowed to act as administrators in case of
# emergency situations where it isn't possible to get a valid JWT token from the identity provider. The full service
# account names are provided via the external data passed to the policy.
emergency_service_accounts := {name | some name in data.emergency_service_accounts}

# Admin service accounts are service accounts that are allowed to act as administrators.
admin_service_accounts := {
  "service-account-osac-admin",
  "service-account-osac-controller",
}

# Admin groups are groups that are allowed to act as administrators.
admin_groups := {
  "admins",
}

# Cloud provider admin roles - users that are allowed to act as administrators.
cloud_provider_admin_roles := {
  "cloud-provider-admin",
}

cloud_provider_idp_manager_roles := {
  "cloud-provider-idp-manager",
}

# Tenant admin roles - users with these roles can manage users in their tenant
tenant_admin_roles := {
  "tenant-admin",
}

# Tenant IdP manager roles - users with these roles can manage IdP config and assign roles
tenant_idp_manager_roles := {
  "tenant-admin",
  "tenant-idp-manager",
}

# Get the gRPC method:
grpc_method := input.context.request.http.path

# Get the subject name:
subject_name = input.auth.identity.user.username if {
  input.auth.identity.authnMethod == "serviceaccount"
}
subject_name = input.auth.identity.username if {
  input.auth.identity.authnMethod == "jwt"
}

# Get the subject groups:
subject_groups = input.auth.identity.user.groups if {
  input.auth.identity.authnMethod == "serviceaccount"
}
subject_groups = input.auth.identity.groups if {
  input.auth.identity.authnMethod == "jwt"
}

# Get the subject's tenant(s) from JWT claims or service account namespace
# For JWT users, this comes from the "organization" scope which is in defaultClientScopes.
# JWT users without an organization claim will have an empty tenant list.
# For service accounts, groups are used as tenants.
default subject_tenants = []

# Extract tenant names from organization array (simple format: ["org-name"])
subject_tenants = input.auth.identity.organization if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
  is_array(input.auth.identity.organization)
}

# Extract tenant names from organization object (Keycloak format: {"org-name": {"groups": [...]}})
subject_tenants = [org_name | input.auth.identity.organization[org_name]] if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
  is_object(input.auth.identity.organization)
}

# For service accounts, use groups as tenants
subject_tenants = subject_groups if {
  input.auth.identity.authnMethod == "serviceaccount"
}

subject_tenants = [input.auth.identity.managed_service_account_tenant] if {
  is_managed_service_account_valid
}

# Get the subject's realm roles from JWT
default subject_realm_roles = []
subject_realm_roles = input.auth.identity.realm_access.roles if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
  input.auth.identity.realm_access
  input.auth.identity.realm_access.roles
}

# Reader roles receive a restricted subset of the public API.
reader_roles := {
  "tenant-reader",
  "cloud-provider-reader",
}
default is_reader = false
is_reader if {
  some role in subject_realm_roles
  role in reader_roles
}

# Organization dictionary extraction
default subject_org_groups = {}

# If organization is an object with groups, use it directly
subject_org_groups := input.auth.identity.organization if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
  is_object(input.auth.identity.organization)
}

# If organization is an array, build org groups from top-level groups claim
# This creates a structure: {"org-name": {"groups": ["group1", "group2"]}}
subject_org_groups := {tenant: {"groups": input.auth.identity.groups} |
  some tenant in input.auth.identity.organization
} if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
  is_array(input.auth.identity.organization)
  input.auth.identity.groups
}

# Check if an account is an admin account:
default is_admin = false
is_admin if {
  is_legacy_principal
  subject_name in emergency_service_accounts
}
is_admin if {
  is_legacy_principal
  subject_name in admin_service_accounts
}
is_admin if {
  is_legacy_principal
  some group in subject_groups
  group in admin_groups
}
is_admin if {
  not is_managed_service_account_candidate
  some role in subject_realm_roles
  role in cloud_provider_admin_roles
}

default global_tenant_scope = false
global_tenant_scope if is_admin
global_tenant_scope if is_cloud_provider_idp_manager

default is_cloud_provider_idp_manager = false
is_cloud_provider_idp_manager if {
  some role in subject_realm_roles
  role in cloud_provider_idp_manager_roles
}

# Check if an account is a tenant admin (can manage users AND IdP in their tenant):
default is_tenant_admin = false
is_tenant_admin if {
  some role in subject_realm_roles
  role in tenant_admin_roles
}

# Check if an account is a tenant IdP manager (can ONLY manage IdP, NOT users):
default is_tenant_idp_manager = false
is_tenant_idp_manager if {
  some role in subject_realm_roles
  role in tenant_idp_manager_roles
}

# CSI driver realm roles. The OSAC CSI driver's Keycloak service account is granted the
# "osac-csi-driver" realm role. The role name is distinct from VAST's array-side VMS role
# "osac-csi-<tenant>" to avoid collision. Short term the driver uses a single shared client;
# the end state is a per-tenant client ("osac-csi-driver-<tenant>") carrying that tenant's
# organization claim.
csi_client_roles := {
  "osac-csi-driver",
}

# CSI driver identity. Authorization keys on the "osac-csi-driver" realm role - assigned only by a
# realm administrator - rather than on the username. Keying on the username would be unsafe:
# users and service accounts share the same username field, so an ordinary user could obtain
# CSI permissions by choosing a matching username. The CSI driver is a restricted identity -
# not an admin and not a general client: it may only manage volumes through the private
# Volume API. Tenant scoping is enforced by the application layer (generic server) via the
# identity's organization claim; this policy only gates the method set.
default is_csi = false
is_csi if {
  input.auth.identity.authnMethod == "jwt"
  some role in subject_realm_roles
  role in csi_client_roles
}

# Reader restrictions apply only when no other role grants access.
default is_reader_only = false
is_reader_only if {
  is_reader
  not is_admin
  not is_tenant_admin
  not is_tenant_idp_manager
  not is_csi
}

# Check if an account is a regular client (no admin, tenant management, or CSI roles):
default is_client = false
is_client if {
  not is_admin
  not is_tenant_admin
  not is_tenant_idp_manager
  not is_cloud_provider_idp_manager
  not is_csi
  not is_reader
}

# Check if account has client-level permissions (clients, tenant admins, or IdP managers):
default has_client_permissions = false
has_client_permissions if {
  is_client
}
has_client_permissions if {
  is_tenant_admin
}
has_client_permissions if {
  is_tenant_idp_manager
}

# Check if the request has a validated JWT identity (e.g. osac-ui-backend via client credentials):
default is_authenticated = false
is_authenticated if {
  input.auth.identity.authnMethod == "jwt"
}

legacy_allow if {
  not is_reader_only
  startswith(grpc_method, "/metadata.")
}
legacy_allow if {
  not is_reader_only
  is_authenticated
  startswith(grpc_method, "/grpc.reflection.")
}
legacy_allow if {
  not is_reader_only
  startswith(grpc_method, "/grpc.health.")
}

# Human assignments still come from Keycloak. The evaluator reads the permissions
# of these roles from PostgreSQL for API methods.
uses_human_role_permissions if {
  is_legacy_principal
  is_authenticated
  not subject_name in admin_service_accounts
  not subject_name in emergency_service_accounts
  not is_csi
  not is_ui_backend
}

is_ui_backend if {
  input.auth.identity.azp == "osac-ui-backend"
  subject_name == "service-account-osac-ui-backend"
}

human_role_names contains "cloud-provider-admin" if {
  uses_human_role_permissions
  is_admin
}

human_role_names contains role if {
  uses_human_role_permissions
  not is_admin
  some role in subject_realm_roles
  role in {"cloud-provider-idp-manager", "tenant-admin", "tenant-idp-manager", "tenant-reader", "cloud-provider-reader"}
}

human_role_names contains "tenant-user" if {
  uses_human_role_permissions
  is_client
}

# Allow specific methods to clients (and tenant admins/IdP managers who inherit client permissions):
client_permission_methods := {
    "/osac.public.v1.AddOnOperators/Get",
    "/osac.public.v1.AddOnOperators/List",
    "/osac.public.v1.BareMetalInstanceCatalogItems/Get",
    "/osac.public.v1.BareMetalInstanceCatalogItems/List",
    "/osac.public.v1.BareMetalInstanceTemplates/Get",
    "/osac.public.v1.BareMetalInstanceTemplates/List",
    "/osac.public.v1.BareMetalInstanceTypes/Get",
    "/osac.public.v1.BareMetalInstanceTypes/List",
    "/osac.public.v1.BareMetalInstances/Create",
    "/osac.public.v1.BareMetalInstances/Delete",
    "/osac.public.v1.BareMetalInstances/Get",
    "/osac.public.v1.BareMetalInstances/List",
    "/osac.public.v1.BareMetalInstances/Update",
    "/osac.public.v1.ClusterCatalogItems/Get",
    "/osac.public.v1.ClusterCatalogItems/List",
    "/osac.public.v1.ClusterTemplates/Get",
    "/osac.public.v1.ClusterTemplates/List",
    "/osac.public.v1.ClusterVersions/Get",
    "/osac.public.v1.ClusterVersions/List",
    "/osac.public.v1.Clusters/Create",
    "/osac.public.v1.Clusters/Delete",
    "/osac.public.v1.Clusters/Get",
    "/osac.public.v1.Clusters/List",
    "/osac.public.v1.Clusters/Update",
    "/osac.public.v1.ComputeInstanceCatalogItems/Get",
    "/osac.public.v1.ComputeInstanceCatalogItems/List",
    "/osac.public.v1.ComputeInstanceTemplates/Get",
    "/osac.public.v1.ComputeInstanceTemplates/List",
    "/osac.public.v1.ComputeInstances/Create",
    "/osac.public.v1.ComputeInstances/Delete",
    "/osac.public.v1.ComputeInstances/Get",
    "/osac.public.v1.ComputeInstances/List",
    "/osac.public.v1.ComputeInstances/Update",
    "/osac.public.v1.DiskImages/Create",
    "/osac.public.v1.DiskImages/Delete",
    "/osac.public.v1.DiskImages/Get",
    "/osac.public.v1.DiskImages/List",
    "/osac.public.v1.DiskImages/Update",
    "/osac.public.v1.ConsoleSessions/Create",
    "/osac.public.v1.Events/Watch",
    "/osac.public.v1.InstanceTypes/Get",
    "/osac.public.v1.InstanceTypes/List",
    "/osac.public.v1.SelfSubjectAccessReviews/Create",
    "/osac.public.v1.StorageTiers/Get",
    "/osac.public.v1.StorageTiers/List",
    "/osac.public.v1.Tenants/List",
    "/osac.public.v1.Subnets/Create",
    "/osac.public.v1.Subnets/Delete",
    "/osac.public.v1.Subnets/Get",
    "/osac.public.v1.Subnets/List",
    "/osac.public.v1.VirtualNetworks/Create",
    "/osac.public.v1.VirtualNetworks/Delete",
    "/osac.public.v1.VirtualNetworks/Get",
    "/osac.public.v1.VirtualNetworks/List",
    "/osac.public.v1.SecurityGroups/Create",
    "/osac.public.v1.SecurityGroups/Delete",
    "/osac.public.v1.SecurityGroups/Get",
    "/osac.public.v1.SecurityGroups/List",
    "/osac.public.v1.SecurityGroups/Update",
    "/osac.public.v1.ExternalIPAttachments/Create",
    "/osac.public.v1.ExternalIPAttachments/Delete",
    "/osac.public.v1.ExternalIPAttachments/Get",
    "/osac.public.v1.ExternalIPAttachments/List",
    "/osac.public.v1.ExternalIPPools/Get",
    "/osac.public.v1.ExternalIPPools/List",
    "/osac.public.v1.ExternalIPs/Create",
    "/osac.public.v1.ExternalIPs/Delete",
    "/osac.public.v1.ExternalIPs/Get",
    "/osac.public.v1.ExternalIPs/List",
    # Phase 1 trusts platform admins to supply eligible Netris hostnames.
    # Tenant visibility is allowed, but writes require the existing is_admin rule.
    "/osac.public.v1.FabricDomains/Get",
    "/osac.public.v1.FabricDomains/List",
    "/osac.public.v1.NATGateways/Create",
    "/osac.public.v1.NATGateways/Delete",
    "/osac.public.v1.NATGateways/Get",
    "/osac.public.v1.NATGateways/List",
    "/osac.public.v1.Notifications/Delete",
    "/osac.public.v1.Notifications/Get",
    "/osac.public.v1.Notifications/List",
    "/osac.public.v1.Notifications/Update",
    "/osac.public.v1.Roles/Get",
    "/osac.public.v1.Roles/List",
    "/osac.public.v1.RoleBindings/Get",
    "/osac.public.v1.RoleBindings/List",
    "/osac.public.v1.Secrets/Create",
    "/osac.public.v1.Secrets/Delete",
    "/osac.public.v1.Secrets/Get",
    "/osac.public.v1.Secrets/List",
    "/osac.public.v1.Secrets/Update",
    "/osac.public.v1.Volumes/Create",
    "/osac.public.v1.Volumes/Delete",
    "/osac.public.v1.Volumes/Get",
    "/osac.public.v1.Volumes/List",
    "/osac.public.v1.Volumes/Update",
    # Tenant users read their quota usage.
    "/osac.public.v1.QuotaUsage/Get",
}

# Service-account grants use a deliberately bounded copy of the current public
# client methods. Private methods and methods with broader information exposure
# are excluded; the methods are enumerated here, and every addition is a
# deliberate grant.
managed_automation_methods := {method |
  some method in client_permission_methods
  startswith(method, "/osac.public.v1.")
  not method in {
    "/osac.public.v1.Secrets/Get",
    "/osac.public.v1.Events/Watch",
    "/osac.public.v1.ConsoleSessions/Create",
  }
} | {
  "/osac.public.v1.Projects/Get",
  "/osac.public.v1.Projects/List",
  "/osac.public.v1.ProjectMemberships/List",
  "/osac.public.v1.SelfSubjectAccessReviews/Create",
}

managed_idp_manager_methods := {
  "/osac.public.v1.IdentityProviders/Create",
  "/osac.public.v1.IdentityProviders/Get",
  "/osac.public.v1.IdentityProviders/List",
  "/osac.public.v1.IdentityProviders/Update",
  "/osac.public.v1.IdentityProviders/Delete",
  "/osac.public.v1.Users/Get",
  "/osac.public.v1.Users/List",
  "/osac.public.v1.Roles/Get",
  "/osac.public.v1.Roles/List",
  "/osac.public.v1.RoleBindings/Get",
  "/osac.public.v1.RoleBindings/List",
}

managed_tenant_admin_methods := {
  "/osac.public.v1.BareMetalInstanceCatalogItems/Create",
  "/osac.public.v1.BareMetalInstanceCatalogItems/Update",
  "/osac.public.v1.BareMetalInstanceCatalogItems/Delete",
  "/osac.public.v1.ClusterCatalogItems/Create",
  "/osac.public.v1.ClusterCatalogItems/Update",
  "/osac.public.v1.ClusterCatalogItems/Delete",
  "/osac.public.v1.ComputeInstanceCatalogItems/Create",
  "/osac.public.v1.ComputeInstanceCatalogItems/Update",
  "/osac.public.v1.ComputeInstanceCatalogItems/Delete",
  "/osac.public.v1.IdentityProviders/Create",
  "/osac.public.v1.IdentityProviders/Get",
  "/osac.public.v1.IdentityProviders/List",
  "/osac.public.v1.IdentityProviders/Update",
  "/osac.public.v1.IdentityProviders/Delete",
  "/osac.public.v1.Users/Create",
  "/osac.public.v1.Users/Get",
  "/osac.public.v1.Users/List",
  "/osac.public.v1.Users/Update",
  "/osac.public.v1.Users/Delete",
  "/osac.public.v1.Projects/Create",
  "/osac.public.v1.Projects/Update",
  "/osac.public.v1.Projects/Delete",
  "/osac.public.v1.ProjectMemberships/Create",
  "/osac.public.v1.ProjectMemberships/Get",
  "/osac.public.v1.ProjectMemberships/Update",
  "/osac.public.v1.ProjectMemberships/Delete",
  "/osac.public.v1.Roles/Get",
  "/osac.public.v1.Roles/List",
  "/osac.public.v1.RoleBindings/Create",
  "/osac.public.v1.RoleBindings/Get",
  "/osac.public.v1.RoleBindings/List",
  "/osac.public.v1.RoleBindings/Update",
  "/osac.public.v1.RoleBindings/Delete",
  "/osac.public.v1.ServiceAccounts/Create",
  "/osac.public.v1.ServiceAccounts/Get",
  "/osac.public.v1.ServiceAccounts/List",
  "/osac.public.v1.ServiceAccounts/Update",
  "/osac.public.v1.ServiceAccounts/Delete",
  "/osac.public.v1.ServiceAccounts/RegenerateSecret",
  "/osac.public.v1.Secrets/Get",
  # Tenant admins manage their tenant's quota: project limits, thresholds, and limit requests.
  "/osac.public.v1.QuotaLimits/Create",
  "/osac.public.v1.QuotaLimits/Delete",
  "/osac.public.v1.QuotaLimits/Get",
  "/osac.public.v1.QuotaLimits/List",
  "/osac.public.v1.QuotaLimits/Update",
  "/osac.public.v1.QuotaThresholds/Create",
  "/osac.public.v1.QuotaThresholds/Delete",
  "/osac.public.v1.QuotaThresholds/Get",
  "/osac.public.v1.QuotaThresholds/List",
  "/osac.public.v1.QuotaThresholds/Update",
  "/osac.public.v1.QuotaLimitRequests/Create",
  "/osac.public.v1.QuotaLimitRequests/Delete",
  "/osac.public.v1.QuotaLimitRequests/Get",
  "/osac.public.v1.QuotaLimitRequests/List",
  "/osac.public.v1.QuotaLimitRequests/Update",
}

managed_csi_methods := {
  "/osac.private.v1.Volumes/Create",
  "/osac.private.v1.Volumes/Get",
  "/osac.private.v1.Volumes/List",
  "/osac.private.v1.Volumes/Delete",
}

managed_service_account_has_role(role) if {
  some assigned_role in input.auth.identity.managed_service_account_roles
  assigned_role == role
}

managed_service_account_grant if {
  some role in {"tenant-automation", "tenant-idp-manager", "tenant-admin"}
  managed_service_account_has_role(role)
  grpc_method in managed_automation_methods
}

managed_service_account_grant if {
  managed_service_account_has_role("tenant-idp-manager")
  grpc_method in managed_idp_manager_methods
}

managed_service_account_grant if {
  managed_service_account_has_role("tenant-admin")
  grpc_method in managed_tenant_admin_methods
}

managed_service_account_grant if {
  managed_service_account_has_role("osac-csi-driver")
  grpc_method in managed_csi_methods
}

legacy_allow if {
  has_client_permissions
  grpc_method in client_permission_methods
}

# Reader access is the reviewed read-only subset of existing client grants.
reader_client_methods := {method |
  some method in client_permission_methods
  parts := split(method, "/")
  count(parts) == 3
  startswith(parts[1], "osac.public.v1.")
  parts[2] in {"Get", "List", "Watch"}
}
reader_scoped_list_methods := {
  # These client list grants are declared separately for scoped filtering.
  "/osac.public.v1.Projects/List",
  "/osac.public.v1.ProjectMemberships/List",
}
reader_permission_methods := reader_client_methods | reader_scoped_list_methods
legacy_allow if {
  is_reader
  grpc_method in reader_permission_methods
}
legacy_allow if {
  is_reader
  grpc_method == "/osac.public.v1.SelfSubjectAccessReviews/Create"
}

# Tenant admins can manage catalog items, users, identity providers,
# projects, project memberships, and rolebindings within their tenant. The application layer
# (generic server) enforces resource-level authorization via tenant field validation.
legacy_allow if {
  is_tenant_admin
  grpc_method in {
    "/osac.public.v1.BareMetalInstanceCatalogItems/Create",
    "/osac.public.v1.BareMetalInstanceCatalogItems/Update",
    "/osac.public.v1.BareMetalInstanceCatalogItems/Delete",
    "/osac.public.v1.ClusterCatalogItems/Create",
    "/osac.public.v1.ClusterCatalogItems/Update",
    "/osac.public.v1.ClusterCatalogItems/Delete",
    "/osac.public.v1.ComputeInstanceCatalogItems/Create",
    "/osac.public.v1.ComputeInstanceCatalogItems/Update",
    "/osac.public.v1.ComputeInstanceCatalogItems/Delete",
    "/osac.public.v1.IdentityProviders/Create",
    "/osac.public.v1.IdentityProviders/Get",
    "/osac.public.v1.IdentityProviders/List",
    "/osac.public.v1.IdentityProviders/Update",
    "/osac.public.v1.IdentityProviders/Delete",
    "/osac.public.v1.Users/Create",
    "/osac.public.v1.Users/Get",
    "/osac.public.v1.Users/List",
    "/osac.public.v1.Users/Update",
    "/osac.public.v1.Users/Delete",
    "/osac.public.v1.Projects/Create",
    "/osac.public.v1.Projects/Get",
    "/osac.public.v1.Projects/List",
    "/osac.public.v1.Projects/Update",
    "/osac.public.v1.Projects/Delete",
    "/osac.public.v1.ProjectMemberships/Create",
    "/osac.public.v1.ProjectMemberships/Get",
    "/osac.public.v1.ProjectMemberships/List",
    "/osac.public.v1.ProjectMemberships/Update",
    "/osac.public.v1.ProjectMemberships/Delete",
    "/osac.public.v1.Roles/Get",
    "/osac.public.v1.Roles/List",
    "/osac.public.v1.RoleBindings/Create",
    "/osac.public.v1.RoleBindings/Get",
    "/osac.public.v1.RoleBindings/List",
    "/osac.public.v1.RoleBindings/Update",
    "/osac.public.v1.RoleBindings/Delete",
    "/osac.public.v1.QuotaLimits/Create",
    "/osac.public.v1.QuotaLimits/Delete",
    "/osac.public.v1.QuotaLimits/Get",
    "/osac.public.v1.QuotaLimits/List",
    "/osac.public.v1.QuotaLimits/Update",
    "/osac.public.v1.QuotaThresholds/Create",
    "/osac.public.v1.QuotaThresholds/Delete",
    "/osac.public.v1.QuotaThresholds/Get",
    "/osac.public.v1.QuotaThresholds/List",
    "/osac.public.v1.QuotaThresholds/Update",
    "/osac.public.v1.QuotaLimitRequests/Create",
    "/osac.public.v1.QuotaLimitRequests/Delete",
    "/osac.public.v1.QuotaLimitRequests/Get",
    "/osac.public.v1.QuotaLimitRequests/List",
    "/osac.public.v1.QuotaLimitRequests/Update",
  }
}

# Tenant admins manage machine identities within their tenant.
legacy_allow if {
  is_tenant_admin
  grpc_method in {
    "/osac.public.v1.ServiceAccounts/Create",
    "/osac.public.v1.ServiceAccounts/Get",
    "/osac.public.v1.ServiceAccounts/List",
    "/osac.public.v1.ServiceAccounts/Update",
    "/osac.public.v1.ServiceAccounts/Delete",
    "/osac.public.v1.ServiceAccounts/RegenerateSecret",
  }
}

# Tenant admins create and delete tenant-scoped announcements. Scope enforcement
# (tenant vs platform) is applied in the Notifications server.
legacy_allow if {
  is_tenant_admin
  grpc_method in {
    "/osac.public.v1.Notifications/Create",
    "/osac.public.v1.Notifications/Delete",
  }
}

# Tenant IdP managers can manage identity providers and assign users to roles
legacy_allow if {
  is_tenant_idp_manager
  grpc_method in {
    "/osac.public.v1.IdentityProviders/Create",
    "/osac.public.v1.IdentityProviders/Get",
    "/osac.public.v1.IdentityProviders/List",
    "/osac.public.v1.IdentityProviders/Update",
    "/osac.public.v1.IdentityProviders/Delete",
    "/osac.public.v1.Users/Get",
    "/osac.public.v1.Users/List",
    "/osac.public.v1.Roles/Get",
    "/osac.public.v1.Roles/List",
    "/osac.public.v1.RoleBindings/Create",
    "/osac.public.v1.RoleBindings/Get",
    "/osac.public.v1.RoleBindings/List",
    "/osac.public.v1.RoleBindings/Update",
    "/osac.public.v1.RoleBindings/Delete",
  }
}

# Allow everything to admins:
legacy_allow if {
  is_admin
}

# The CSI driver identity may only manage volumes through the private Volume API
# (OSAC-3279). Tenant scoping is enforced by the application layer via the identity's
# organization claim; this rule only gates the permitted method set. Publish/unpublish on
# the internal Storage Control Plane API is handled separately (OSAC-3278).
legacy_allow if {
  is_csi
  grpc_method in {
    "/osac.private.v1.Volumes/Create",
    "/osac.private.v1.Volumes/Get",
    "/osac.private.v1.Volumes/Delete",
    "/osac.private.v1.Volumes/List",
  }
}

# Project authorization
# All authenticated users with client permissions can list projects
# (application layer filters results based on actual project memberships)
legacy_allow if {
  has_client_permissions
  grpc_method == "/osac.public.v1.Projects/List"
}

project_membership_methods := {
  "/osac.public.v1.Projects/Get",
  "/osac.public.v1.Projects/Update",
  "/osac.public.v1.Projects/Delete",
  "/osac.public.v1.ProjectMemberships/Create",
  "/osac.public.v1.ProjectMemberships/Get",
  "/osac.public.v1.ProjectMemberships/Update",
  "/osac.public.v1.ProjectMemberships/Delete",
}

requires_project_membership if grpc_method in project_membership_methods

legacy_allow if project_group_grant

# Project Get authorization - allow viewers or managers
project_group_grant if {
  grpc_method == "/osac.public.v1.Projects/Get"
  tenant := input.context.context_extensions.tenant
  name := input.context.context_extensions.name
  input.auth.identity.authnMethod == "jwt"
  some group in subject_org_groups[tenant].groups
  group in {
    sprintf("/%s/system:viewers", [name]),
    sprintf("/%s/system:managers", [name]),
  }
}

# Project Update/Delete authorization via organization groups
project_group_grant if {
  grpc_method in {
    "/osac.public.v1.Projects/Update",
    "/osac.public.v1.Projects/Delete",
  }
  tenant := input.context.context_extensions.tenant
  name := input.context.context_extensions.name
  input.auth.identity.authnMethod == "jwt"
  some group in subject_org_groups[tenant].groups
  group == sprintf("/%s/system:managers", [name])
}

# All authenticated users with client permissions can list project memberships
# (application layer filters results based on actual project memberships)
legacy_allow if {
  has_client_permissions
  grpc_method == "/osac.public.v1.ProjectMemberships/List"
}

# Project managers can create memberships for their project.
# Create uses the requested tenant, or the only organization when it is omitted.
project_group_grant if {
  grpc_method == "/osac.public.v1.ProjectMemberships/Create"
  input.auth.identity.authnMethod == "jwt"
  project := input.context.context_extensions.project
  tenant := project_membership_create_tenant
  some group in subject_org_groups[tenant].groups
  group == sprintf("/%s/system:managers", [project])
}

project_membership_create_tenant := tenant if {
  tenant := input.context.context_extensions.tenant
  tenant in subject_tenants
}

project_membership_create_tenant := tenant if {
  not input.context.context_extensions.tenant
  tenants := {org | some org in subject_tenants}
  count(tenants) == 1
  some tenant in tenants
}

# Project managers can get, update, and delete memberships for their project.
# Uses DB-authoritative tenant and project name from context extensions.
project_group_grant if {
  grpc_method in {
    "/osac.public.v1.ProjectMemberships/Get",
    "/osac.public.v1.ProjectMemberships/Update",
    "/osac.public.v1.ProjectMemberships/Delete",
  }
  input.auth.identity.authnMethod == "jwt"
  tenant := input.context.context_extensions.tenant
  project := input.context.context_extensions.project
  some group in subject_org_groups[tenant].groups
  group == sprintf("/%s/system:managers", [project])
}

# Subject construction:
subject_user = input.auth.identity.managed_service_account_client_id if {
  is_managed_service_account_valid
}
subject_user = input.auth.identity.username if {
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
}
subject_user = subject_name if {
  aap_secret_read_allowed
}
subject_user = split(input.auth.identity.user.username, ":")[3] if {
  input.auth.identity.authnMethod == "serviceaccount"
}

service_account_namespace := split(input.auth.identity.user.username, ":")[2] if {
  input.auth.identity.authnMethod == "serviceaccount"
}

# Resolve the principal's home tenant independently of which tenants are visible.
default subject_tenant := ""
subject_tenant := "system" if {
  global_tenant_scope
}
subject_tenant := "system" if {
  is_csi
}
subject_tenant := "system" if {
  aap_secret_read_allowed
}
subject_tenant := input.auth.identity.managed_service_account_tenant if {
  is_managed_service_account_valid
}
subject_tenant := service_account_namespace if {
  not global_tenant_scope
}
subject_tenant := tenant if {
  not global_tenant_scope
  not is_csi
  is_legacy_principal
  input.auth.identity.authnMethod == "jwt"
  organizations := {org | some org in subject_tenants}
  count(organizations) == 1
  some tenant in organizations
  is_string(tenant)
  not tenant in {"", "*", "shared"}
}

subject_tenant_result = ["*"] if {
  global_tenant_scope
}
subject_tenant_result = ["*"] if {
  aap_secret_read_allowed
}

default subject_managed_service_account := false
subject_managed_service_account := true if {
  is_managed_service_account_valid
}

subject_tenant_result = [input.auth.identity.managed_service_account_tenant] if {
  is_managed_service_account_valid
  not managed_service_account_has_role("osac-csi-driver")
}
# The system-scoped CSI role gives the platform CSI account volume access across tenants.
subject_tenant_result = ["*"] if {
  is_managed_service_account_valid
  managed_service_account_has_role("osac-csi-driver")
}

# TEMPORARY (shared CSI model, OSAC-4109): the CSI driver currently authenticates with a
# single shared "osac-csi-driver" client that has no per-tenant organization claim, so it is
# granted universal tenant scope here. The tenant a volume belongs to is carried on the
# request (metadata.tenant, from the StorageClass "tenant" parameter) rather than enforced by
# identity. This is a deliberate short-term shortcut: it means fulfillment does NOT enforce
# tenant isolation by identity for CSI calls. Remove this rule (and the "not is_csi" guards
# below) once per-tenant "osac-csi-driver-<tenant>" clients land - tracked in OSAC-4197.
subject_tenant_result = ["*"] if {
  is_csi
}
subject_tenant_result = subject_tenants if {
  not global_tenant_scope
  not is_csi
  input.auth.identity.authnMethod == "jwt"
  is_legacy_principal
}
subject_tenant_result = [service_account_namespace] if {
  not global_tenant_scope
  not is_csi
}
