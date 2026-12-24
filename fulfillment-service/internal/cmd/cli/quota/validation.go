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
	"strconv"
	"strings"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const quotaInt64Max uint64 = (1 << 63) - 1

// parseQuotaValue parses a non-negative decimal quota value that fits in int64.
func parseQuotaValue(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("value is required")
	}
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("value must be a non-negative whole number")
	}
	if parsed > quotaInt64Max {
		return 0, fmt.Errorf("value must be at most %d", quotaInt64Max)
	}
	return int64(parsed), nil
}

// parseQuotaPercent parses a warning threshold percent between 1 and 100.
func parseQuotaPercent(raw string) (int32, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("percent is required")
	}
	parsed, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("percent must be a whole number from 1 to 100")
	}
	percent := int32(parsed)
	if percent < 1 || percent > 100 {
		return 0, fmt.Errorf("percent must be between 1 and 100")
	}
	return percent, nil
}

// projectQuotaCeilings returns the effective ceiling per dimension for a project.
func projectQuotaCeilings(report *publicv1.QuotaUsageReport, project string) map[string]int64 {
	ceilings := make(map[string]int64)
	for _, dimension := range report.GetDimensions() {
		ceilings[dimension.GetDimension()] = dimension.GetLimit()
	}
	segments := strings.Split(project, ".")
	for index := 1; index < len(segments); index++ {
		ancestor := strings.Join(segments[:index], ".")
		for _, entry := range report.GetProjects() {
			if entry.GetProject() != ancestor {
				continue
			}
			for _, dimension := range entry.GetDimensions() {
				current, ok := ceilings[dimension.GetDimension()]
				if !ok || dimension.GetLimit() < current {
					ceilings[dimension.GetDimension()] = dimension.GetLimit()
				}
			}
		}
	}
	return ceilings
}

func validateProjectLimitCeiling(dimension string, value int64, ceiling int64, hasCeiling bool) error {
	if !hasCeiling {
		return fmt.Errorf(
			"dimension %q has no ceiling yet: set a tenant default or override before setting a project limit",
			dimension,
		)
	}
	if value > ceiling {
		return fmt.Errorf(
			"dimension %q: limit %d cannot exceed the current ceiling %d",
			dimension, value, ceiling,
		)
	}
	return nil
}