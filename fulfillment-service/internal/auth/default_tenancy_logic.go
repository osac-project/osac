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
	"fmt"
	"log/slog"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// DefaultTenancyLogicBuilder contains the data and logic needed to create default tenancy logic.
type DefaultTenancyLogicBuilder struct {
	logger *slog.Logger
}

// DefaultTenancyLogic is the default implementation of TenancyLogic. It reads the tenants directly from the subject,
// which are expected to have been populated by the external authentication and authorization service.
type DefaultTenancyLogic struct {
	logger *slog.Logger
}

// NewDefaultTenancyLogic creates a new builder for default tenancy logic.
func NewDefaultTenancyLogic() *DefaultTenancyLogicBuilder {
	return &DefaultTenancyLogicBuilder{}
}

// SetLogger sets the logger that will be used by the tenancy logic.
func (b *DefaultTenancyLogicBuilder) SetLogger(value *slog.Logger) *DefaultTenancyLogicBuilder {
	b.logger = value
	return b
}

// Build creates the default tenancy logic that extracts the subject from the auth context and returns the identifiers
// of the tenants.
func (b *DefaultTenancyLogicBuilder) Build() (result *DefaultTenancyLogic, err error) {
	if b.logger == nil {
		err = fmt.Errorf("logger is mandatory")
		return
	}
	result = &DefaultTenancyLogic{
		logger: b.logger,
	}
	return
}

// DetermineAssignableTenants extracts the subject from the auth context and returns the identifiers of the tenants
// that can be assigned to objects.
func (p *DefaultTenancyLogic) DetermineAssignableTenants(ctx context.Context) (result collections.Set[string],
	err error) {
	subject := SubjectFromContext(ctx)
	result = subject.Tenants
	if result.Empty() {
		p.logger.ErrorContext(
			ctx,
			"Subject has no tenants",
			slog.String("user", subject.User),
		)
		err = fmt.Errorf("subject must belong to at least one tenant to create objects")
		return
	}
	return
}

// DetermineDefaultTenant extracts the subject from the auth context and returns the tenant that will be assigned
// by default to objects. When the subject has access to all tenants (e.g. an admin), the default is the shared
// tenant because a universal set can't be stored as the tenant of an object.
func (p *DefaultTenancyLogic) DetermineDefaultTenant(ctx context.Context) (result string, err error) {
	assignable, err := p.DetermineAssignableTenants(ctx)
	if err != nil {
		return
	}
	if !assignable.Finite() {
		result = SharedTenant
		return
	}
	inclusions := assignable.Inclusions()
	if len(inclusions) > 0 {
		result = inclusions[0]
	}
	return
}

// DetermineVisibility extracts the subject from the auth context and returns the set of project names that the
// current user has permission to see for each visible tenant. The returned visibility is frozen and must not be
// modified.
func (p *DefaultTenancyLogic) DetermineVisibility(ctx context.Context) (result *Visibility, err error) {
	if reference, ok := authorizedSystemProjectReferenceFromContext(ctx); ok {
		// This context is used only for a server-side, owner/project-scoped
		// reference lookup. Give that DAO request the referenced scope alone;
		// the caller still verifies the loaded object's exact tenant and project.
		return NewVisibility().AddVisibleProject(reference.tenant, reference.project).Build()
	}

	subject := SubjectFromContext(ctx)
	hideSystemProjects := HideSystemProjects(ctx)

	// If the subject has access to all tenants (e.g. an admin), return a total visibility that grants access
	// to everything:
	if !subject.Tenants.Finite() {
		if hideSystemProjects {
			return NewVisibility().SetTotal(true).SetSystemProjectsHidden(true).Build()
		}
		result = TotalVisibility()
		return
	}

	// Start by adding the shared tenant and the tenants from the subject. Tenants from the subject are visible even
	// when the user has no project memberships in them; memberships only grant additional projects.
	//
	// A restricted subject loses the shared tenant only while the data access layer looks up the target of a
	// direct mutation, which is what prevents user-directed writes to shared objects. Everything else keeps
	// ordinary shared visibility, including server-side bookkeeping on a reference the request already validated
	// (ContextForValidatedReference), such as ExternalIPPool capacity during an allocation: the server, not the
	// requester, authors that write.
	builder := NewVisibility().SetSystemProjectsHidden(hideSystemProjects)
	if !subject.RestrictSharedVisibility ||
		ctx.Value(mutationTargetContextKey) != true ||
		ctx.Value(validatedReferenceContextKey) == true {
		builder.AddVisibleTenant(SharedTenant)
	}
	builder.AddVisibleTenants(subject.Tenants.Inclusions()...)
	if subject.ManagedServiceAccount {
		for _, tenant := range subject.Tenants.Inclusions() {
			builder.SetTotalProjectVisibility(tenant)
		}
		result, err = builder.Build()
		return
	}

	for _, tenant := range subject.Tenants.Inclusions() {
		if IsTenantAdmin(ctx, tenant) {
			builder.SetTotalProjectVisibility(tenant)
		}
	}

	// Add the projects that the user has access to according to the Keycloak groups in the JWT token.
	// This ensures that users who are added to project manager/viewer groups via the project reconciler
	// can see those projects even if no ProjectMembership object exists yet.
	p.addProjectsFromToken(ctx, builder, subject.Tenants)

	// Add the projects that the user has access to according to the project membership table:
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return
	}
	rows, err := tx.Query(
		ctx,
		`
		select
			tenant,
			project
		from
			project_membership_subjects
		where
			tenant = any($1) and
			"user" = $2
		`,
		subject.Tenants.Inclusions(),
		subject.User,
	)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var tenant, project string
		err = rows.Scan(&tenant, &project)
		if err != nil {
			return
		}
		builder.AddVisibleProject(tenant, project)
	}
	err = rows.Err()
	if err != nil {
		return
	}

	// Build and return the visibility:
	result, err = builder.Build()
	return
}

// addProjectsFromToken extracts project visibility from Keycloak groups in the JWT token.
func (p *DefaultTenancyLogic) addProjectsFromToken(ctx context.Context, builder *VisibilityBuilder, tenants collections.Set[string]) {
	token := TokenFromContext(ctx)
	if token == nil {
		return
	}

	authContext, err := ExtractAuthContext(token)
	if err != nil {
		return
	}

	// The organization claim can be an object mapping tenant names to group arrays
	orgMap, ok := authContext.Organization.(map[string]any)
	if !ok {
		return
	}

	for tenant, value := range orgMap {
		if tenants.Contains(tenant) {
			p.addProjectsFromTenantGroups(tenant, value, builder)
		}
	}
}

// addProjectsFromTenantGroups processes groups for a single tenant and adds visible projects.
func (p *DefaultTenancyLogic) addProjectsFromTenantGroups(tenant string, tenantValue any, builder *VisibilityBuilder) {
	tenantData, ok := tenantValue.(map[string]any)
	if !ok {
		return
	}

	groups, ok := tenantData["groups"].([]any)
	if !ok {
		return
	}

	for _, group := range groups {
		groupStr, ok := group.(string)
		if !ok {
			continue
		}

		projectPath := extractProjectPathFromGroup(groupStr)
		if projectPath != "" {
			builder.AddVisibleProject(tenant, projectPath)
		}
	}
}

// extractProjectPathFromGroup extracts a project path from a Keycloak group name.
// Group names look like "/{project-path}/system:managers" or "/{project-path}/system:viewers".
// Returns empty string if the group doesn't match the expected format.
func extractProjectPathFromGroup(groupStr string) string {
	if !strings.HasPrefix(groupStr, "/") {
		return ""
	}

	parts := strings.Split(groupStr, "/")
	// parts[0] is empty, parts[1..n-1] are the project path segments,
	// parts[n] is "system:managers" or "system:viewers"
	if len(parts) < 3 {
		return ""
	}

	// Convert slash-separated path to dot-separated (e.g., "/bens-project/prj1" -> "bens-project.prj1")
	return strings.Join(parts[1:len(parts)-1], ".")
}
