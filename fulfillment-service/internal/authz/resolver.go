/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package authz

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"

	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Subject identifies one authenticated RoleBinding subject and its verified tenants.
type Subject struct {
	IdentityID       string
	Username         string
	ServiceAccountID string
	Tenants          collections.Set[string]
}

// BindingGrant records the binding and Role that supplied a tenant's methods.
type BindingGrant struct {
	BindingID      string
	BindingTenant  string
	DefaultBinding bool
	RoleID         string
	RoleName       string
	RoleTenant     string
	Rules          []*privatev1.PermissionRule
}

// Grants contains expanded methods for one tenant and their provenance.
type Grants struct {
	Tenant   string
	Methods  []string
	Bindings []BindingGrant
}

// Store streams grants for a verified subject. User lookups resolve live tenant User rows
// by username. Service-account IDs must already be validated against live account state for
// this request. Both methods return live bindings in tenant with live Roles in tenant or
// shared, ordered by binding ID.
type Store interface {
	ListUserGrants(context.Context, []string, string, string) iter.Seq2[BindingGrant, error]
	ListServiceAccountGrants(context.Context, string, string) iter.Seq2[BindingGrant, error]
}

// IDs of the seeded roles, whose authorization semantics do not transfer on rename or recreation.
const (
	ProviderAdminRoleID    = "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"
	ProviderReaderRoleID   = "019dd9f6-36cc-7a35-bfc5-242833f11c2f"
	TenantAdminRoleID      = "019dd9f6-36cd-78bf-9fa2-1be4464108b0"
	TenantReaderRoleID     = "019dd9f6-36ce-78fc-96d8-b87cf58bf14c"
	TenantIDPManagerRoleID = "019dd9f6-d573-beaa-41c5-96965e594cc6"
	DefaultBindingPrefix   = "onboarding-"
)

func (g *Grants) HasRole(roleID string) bool {
	return g != nil && slices.ContainsFunc(g.Bindings, func(binding BindingGrant) bool {
		return binding.RoleID == roleID
	})
}

// Resolver reads subject grants and expands their permission rules.
type Resolver struct {
	store   Store
	catalog *catalog.Catalog
}

// NewResolver creates a resolver reading from store and expanding methods through permissionCatalog.
func NewResolver(store Store, permissionCatalog *catalog.Catalog) (*Resolver, error) {
	if store == nil || permissionCatalog == nil {
		return nil, errors.New("store and catalog are required")
	}
	return &Resolver{store: store, catalog: permissionCatalog}, nil
}

// Resolve computes grants for one verified subject in one tenant. Any database or catalog error discards the result.
func (r *Resolver) Resolve(ctx context.Context, tenant string, subject Subject) (*Grants, error) {
	if tenant == "" || !subject.Tenants.Contains(tenant) {
		return nil, errors.New("requested tenant must belong to the authenticated subject")
	}
	if (subject.Username == "") == (subject.ServiceAccountID == "") {
		return nil, errors.New("exactly one subject identifier is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if subject.Username != "" {
		byTenant, err := r.ResolveUserTenants(ctx, []string{tenant}, subject)
		if err != nil {
			return nil, err
		}
		return byTenant[tenant], nil
	}
	grants := &Grants{Tenant: tenant}
	for binding, err := range r.store.ListServiceAccountGrants(ctx, tenant, subject.ServiceAccountID) {
		if err != nil {
			return nil, err
		}
		grants.Bindings = append(grants.Bindings, binding)
	}
	return r.expand(ctx, grants)
}

// ResolveUserTenants reads one user's grants in all requested verified tenants.
func (r *Resolver) ResolveUserTenants(ctx context.Context, tenants []string, subject Subject) (map[string]*Grants, error) {
	if subject.Username == "" || subject.ServiceAccountID != "" {
		return nil, errors.New("a user subject is required")
	}
	byTenant := make(map[string]*Grants, len(tenants))
	for _, tenant := range tenants {
		if tenant == "" || !subject.Tenants.Contains(tenant) {
			return nil, errors.New("requested tenant must belong to the authenticated subject")
		}
		byTenant[tenant] = &Grants{Tenant: tenant}
	}
	for binding, err := range r.store.ListUserGrants(ctx, tenants, subject.Username, subject.IdentityID) {
		if err != nil {
			return nil, err
		}
		grants, ok := byTenant[binding.BindingTenant]
		if !ok {
			return nil, errors.New("binding tenant is outside the requested scope")
		}
		if binding.BindingTenant == "system" && binding.RoleID != ProviderAdminRoleID {
			continue
		}
		grants.Bindings = append(grants.Bindings, binding)
	}
	for _, grants := range byTenant {
		if _, err := r.expand(ctx, grants); err != nil {
			return nil, err
		}
	}
	return byTenant, nil
}

func (r *Resolver) expand(ctx context.Context, grants *Grants) (*Grants, error) {
	if grants.HasRole(TenantReaderRoleID) || grants.HasRole(ProviderReaderRoleID) {
		grants.Bindings = slices.DeleteFunc(grants.Bindings, func(binding BindingGrant) bool {
			return binding.DefaultBinding
		})
	}
	methods := make(map[string]struct{})
	roleMethods := make(map[string][]string)
	for _, binding := range grants.Bindings {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		expanded, known := roleMethods[binding.RoleID]
		if !known {
			for _, rule := range binding.Rules {
				values, err := r.catalog.Expand(rule.GetService(), rule.GetMethods())
				if err != nil {
					return nil, fmt.Errorf("expand Role %q: %w", binding.RoleID, err)
				}
				expanded = append(expanded, values...)
			}
			roleMethods[binding.RoleID] = expanded
		}
		for _, method := range expanded {
			methods[method] = struct{}{}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	grants.Methods = slices.Sorted(maps.Keys(methods))
	return grants, nil
}
