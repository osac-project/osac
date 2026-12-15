/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"fmt"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
)

// projectReferencingKinds lists the resource kinds whose tables hold a (tenant, project) foreign key, and can therefore
// block the archival of a project. The list is exhaustive rather than limited to the kinds this change happens to
// touch: any of them can be the reason PostgreSQL rejects a project delete.
var projectReferencingKinds = []string{
	"AddOnOperator",
	"BareMetalInstance",
	"BareMetalInstanceCatalogItem",
	"BareMetalInstanceTemplate",
	"BareMetalInstanceType",
	"BillingAccount",
	"Cluster",
	"ClusterCatalogItem",
	"ClusterOrder",
	"ClusterTemplate",
	"ClusterVersion",
	"ComputeInstance",
	"ComputeInstanceCatalogItem",
	"ComputeInstanceTemplate",
	"DiskImage",
	"Document",
	"ExternalIP",
	"ExternalIPAttachment",
	"FabricDomain",
	"IdentityProvider",
	"InstanceType",
	"ManagedKey",
	"NATGateway",
	"Project",
	"ProjectMembership",
	"Role",
	"RoleBinding",
	"Secret",
	"SecurityGroup",
	"ServiceAccount",
	"StorageTier",
	"Subnet",
	"User",
	"VirtualNetwork",
	"Volume",
}

// blockingKinds maps the database tables that can hold rows referencing a project to the kind name shown to API
// callers. The table names are derived from the kinds, so they stay consistent with the DAO's own naming. Tables that
// are not listed fall back to a humanized table name, so a new kind is still named instead of exposing the raw table.
var blockingKinds = func() map[string]string {
	result := make(map[string]string, len(projectReferencingKinds))
	for _, kind := range projectReferencingKinds {
		result[dao.TableNameFor(kind)] = kind
	}
	return result
}()

// blockingKind returns the kind name for a table that rejected a delete. The empty table, used when the error doesn't
// identify one, keeps the generic message.
func blockingKind(table string) (string, bool) {
	if table == "" {
		return "", false
	}
	if kind, ok := blockingKinds[table]; ok {
		return kind, true
	}
	return dao.KindNameFor(table), true
}

// inUseErrorMessage renders an ErrInUse for API callers. When the rejected foreign key comes from a known table it
// names the blocking kind and the next step; otherwise it keeps the generic message. It contains the substring
// "still referenced by" in both cases, which the project reconciler uses to keep the finalizer and retry.
func inUseErrorMessage(err *dao.ErrInUse) string {
	// A tenant that still has projects renders its own message in the DAO; naming the table
	// there would turn it into a generic project reference and lose the tenant identity.
	if err.Constraint == "projects_tenant_fk" {
		return err.Error()
	}
	if kind, ok := blockingKind(err.Table); ok {
		return fmt.Sprintf(
			"object cannot be deleted because it is still referenced by %s resources; delete them first",
			kind,
		)
	}
	return err.Error()
}
