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
	"slices"
	"strconv"
	"strings"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// quotaUsageRow is one dimension's usage and limit at a tenant or project scope.
type quotaUsageRow struct {
	dimension string
	usage     int64
	limit     int64
}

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

// projectSubtreeUsage totals usage for a project and its descendants.
func projectSubtreeUsage(report *publicv1.QuotaUsageReport, project string) map[string]int64 {
	totals := make(map[string]int64)
	prefix := ""
	if project != "" {
		prefix = project + "."
	}
	for _, entry := range report.GetProjects() {
		name := entry.GetProject()
		if project != "" && name != project && !strings.HasPrefix(name, prefix) {
			continue
		}
		for _, dimension := range entry.GetDimensions() {
			id := dimension.GetDimension()
			totals[id] += dimension.GetUsage()
		}
	}
	return totals
}

// quotaUsageRows returns usage/limit rows for a tenant or a named project scope.
func quotaUsageRows(report *publicv1.QuotaUsageReport, project string) []quotaUsageRow {
	if project == "" {
		rows := make([]quotaUsageRow, 0, len(report.GetDimensions()))
		for _, dimension := range report.GetDimensions() {
			rows = append(rows, quotaUsageRow{
				dimension: dimension.GetDimension(),
				usage:     dimension.GetUsage(),
				limit:     dimension.GetLimit(),
			})
		}
		slices.SortFunc(rows, func(left, right quotaUsageRow) int {
			return strings.Compare(left.dimension, right.dimension)
		})
		return rows
	}

	ceilings := projectQuotaCeilings(report, project)
	totals := projectSubtreeUsage(report, project)
	own := make(map[string]*publicv1.QuotaUsageDimension)
	for _, entry := range report.GetProjects() {
		if entry.GetProject() != project {
			continue
		}
		for _, dimension := range entry.GetDimensions() {
			own[dimension.GetDimension()] = dimension
		}
	}

	seen := make(map[string]struct{})
	var rows []quotaUsageRow
	add := func(dimension string) {
		if dimension == "" {
			return
		}
		if _, ok := seen[dimension]; ok {
			return
		}
		seen[dimension] = struct{}{}
		limit := ceilings[dimension]
		if ownDimension, ok := own[dimension]; ok {
			limit = ownDimension.GetLimit()
		}
		rows = append(rows, quotaUsageRow{
			dimension: dimension,
			usage:     totals[dimension],
			limit:     limit,
		})
	}
	for dimension := range ceilings {
		add(dimension)
	}
	for dimension := range own {
		add(dimension)
	}
	for dimension := range totals {
		add(dimension)
	}
	slices.SortFunc(rows, func(left, right quotaUsageRow) int {
		return strings.Compare(left.dimension, right.dimension)
	})
	return rows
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
