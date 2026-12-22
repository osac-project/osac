/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package refformat

import (
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
)

// LocalReference is an id/name resource selector.
type LocalReference interface {
	GetId() string
	GetName() string
}

// FullReference is a scoped resource selector (tenant/project/shared).
type FullReference interface {
	LocalReference
	GetTenant() string
	GetProject() string
	GetShared() bool
}

// FormatRef returns the name, else id, else "-".
func FormatRef(ref LocalReference) string {
	if name := ref.GetName(); name != "" {
		return name
	}
	if id := ref.GetId(); id != "" {
		return id
	}
	return "-"
}

// FormatFullRef returns name/id with optional tenant/project/shared scope.
func FormatFullRef(ref FullReference) string {
	name := FormatRef(ref)
	var scope []string
	tenant := ref.GetTenant()
	if tenant == "" && ref.GetShared() {
		tenant = auth.SharedTenant
	}
	if tenant != "" {
		if tenant == auth.SharedTenant {
			scope = append(scope, auth.SharedTenant)
		} else {
			scope = append(scope, "tenant: "+tenant)
		}
	}
	if ref.GetProject() != "" {
		scope = append(scope, "project: "+ref.GetProject())
	}
	if len(scope) > 0 {
		name += " (" + strings.Join(scope, ", ") + ")"
	}
	return name
}
