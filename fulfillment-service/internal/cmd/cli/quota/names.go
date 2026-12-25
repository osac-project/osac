/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package quota

import (
	"fmt"
	"hash/fnv"

	"github.com/google/uuid"

	"github.com/osac-project/osac/fulfillment-service/internal/utils"
)

// nameFromDimension builds a DNS-1123 metadata name for a quota object, matching the server.
func nameFromDimension(dimension string) string {
	base := utils.SanitizeDNS1123Name(dimension, 54, nil)
	if base == "" {
		base = "quota"
	}
	return fmt.Sprintf("%s-%x", base, fnv32a(dimension))
}

func fnv32a(value string) uint32 {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(value))
	return hash.Sum32()
}

// requestNameFromDimension builds a unique DNS-1123 name for a quota increase request,
// matching privateQuotaLimitRequestsServer.quotaRequestName.
func requestNameFromDimension(dimension string) string {
	name := nameFromDimension(dimension)
	if len(name) > 54 {
		name = name[:54]
	}
	return name + "-" + uuid.NewString()[:8]
}
