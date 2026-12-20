/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"strings"
)

const (
	SystemProjectName = "system"
)

func isRegularTenant(tenant string) bool {
	return tenant != "" && tenant != SharedTenant && tenant != SystemTenant
}

// IsReservedSystemProject identifies a regular tenant's top-level platform-only Project.
func IsReservedSystemProject(tenant, name, parent string) bool {
	return isRegularTenant(tenant) && name == SystemProjectName && parent == ""
}

// IsInReservedSystemProjectScope includes the reserved project and its descendants.
func IsInReservedSystemProjectScope(tenant, project string) bool {
	return isRegularTenant(tenant) && (project == SystemProjectName || strings.HasPrefix(project, SystemProjectName+"."))
}

// HideSystemProjects reports whether the subject lacks platform project visibility.
func HideSystemProjects(ctx context.Context) bool {
	if ctx.Value(authorizedSystemProjectReferenceContextKey) == true {
		return false
	}
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	return ok && subject != nil &&
		(subject.ManagedServiceAccount || subject.Tenants.Finite() || IsAAPSecretReader(ctx))
}
