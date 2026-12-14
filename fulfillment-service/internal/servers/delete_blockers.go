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

// blockingKinds maps the database tables that can hold rows referencing a project, and therefore block its archival,
// to the kind name shown to API callers. Tables that are not listed keep the generic message, so unknown schema detail
// is never exposed.
var blockingKinds = map[string]string{
	"role_bindings":                     "RoleBinding",
	"compute_instance_catalog_items":    "ComputeInstanceCatalogItem",
	"bare_metal_instance_catalog_items": "BareMetalInstanceCatalogItem",
	"cluster_catalog_items":             "ClusterCatalogItem",
}

// inUseErrorMessage renders an ErrInUse for API callers. When the rejected foreign key comes from a known table it
// names the blocking kind and the next step; otherwise it keeps the generic message. It contains the substring
// "still referenced by" in both cases, which the project reconciler uses to keep the finalizer and retry.
func inUseErrorMessage(err *dao.ErrInUse) string {
	if kind, ok := blockingKinds[err.Table]; ok {
		return fmt.Sprintf(
			"object cannot be deleted because it is still referenced by %s resources; delete them first",
			kind,
		)
	}
	return err.Error()
}
