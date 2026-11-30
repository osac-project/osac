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
	SystemProjectName                = "system"
	SystemProjectProvisionerClientID = "osac-tenant-project-provisioner"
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

// IsSystemProjectProvisioner reports the capability granted by the authorization policy for this request.
func IsSystemProjectProvisioner(ctx context.Context) bool {
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	return ok && subject != nil && subject.SystemProjectProvisioner
}

// HideSystemProjects reports whether the subject lacks platform project visibility.
func HideSystemProjects(ctx context.Context) bool {
	subject, ok := ctx.Value(subjectContextKey).(*Subject)
	return ok && subject != nil && !subject.SystemProjectProvisioner &&
		(subject.ManagedServiceAccount || subject.Tenants.Finite() || IsAAPSecretReader(ctx))
}
