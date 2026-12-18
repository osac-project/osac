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

import "github.com/osac-project/osac/fulfillment-service/internal/collections"

// Subject represents an entity, such as person or a service account.
type Subject struct {
	// User is the name of the user.
	User string

	// Tenant is the subject's tenant for authorization.
	Tenant string

	// PlatformScoped reports whether authorization replaced Tenant with the system tenant.
	PlatformScoped bool

	// HomeTenant is the subject's home tenant when PlatformScoped is true.
	// An empty value then means the home tenant is unknown.
	HomeTenant string

	// Tenants is the set of tenants visible to the subject, before tenancy logic adds shared.
	// It may be the universal set if all tenants are visible.
	Tenants collections.Set[string]

	// TenantAdminTenants contains tenants with a live built-in Tenant Admin assignment.
	TenantAdminTenants []string

	// RestrictSharedVisibility limits shared objects to an explicit method grant.
	RestrictSharedVisibility bool

	// ManagedServiceAccount marks an authenticated, Fulfillment-managed client for this request.
	ManagedServiceAccount bool

	// ServiceAccountName is the account name when authorization identifies a JWT service account.
	ServiceAccountName string

	// ServiceAccountID is the resource ID when the subject is a Fulfillment-managed service
	// account. It is empty for service accounts that aren't Fulfillment resources.
	ServiceAccountID string
}
