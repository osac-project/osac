/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package check

import (
	"fmt"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/cli/values"
	"helm.sh/helm/v3/pkg/getter"
)

// Chart is a loaded osac chart: its catalog and the values a Helm install would see.
type Chart struct {
	Name    string
	Version string
	Catalog []Entry
	Values  map[string]any
}

// LoadChart reads the chart at path, a directory or a packaged .tgz, and merges values the way Helm does: chart
// defaults, then each values file in order, then --set style overrides. The catalog always comes from the chart that
// is being checked, never from the binary, so the checks match the chart the administrator will install.
func LoadChart(path string, valueFiles, set []string) (*Chart, error) {
	ch, err := loader.Load(path)
	if err != nil {
		return nil, fmt.Errorf("cannot load chart %q: %w", path, err)
	}
	return fromChart(ch, valueFiles, set)
}

func fromChart(ch *chart.Chart, valueFiles, set []string) (*Chart, error) {
	var data []byte
	for _, f := range ch.Files {
		if f.Name == CatalogPath {
			data = f.Data
			break
		}
	}
	if data == nil {
		return nil, fmt.Errorf(
			"chart %s %s has no %s: the install preflight shipped in chart 0.0.64, use a chart at or after it",
			ch.Name(), ch.Metadata.Version, CatalogPath,
		)
	}
	catalog, err := ParseCatalog(data)
	if err != nil {
		return nil, err
	}
	opts := values.Options{ValueFiles: valueFiles, Values: set}
	user, err := opts.MergeValues(getter.Providers{})
	if err != nil {
		return nil, fmt.Errorf("cannot read values: %w", err)
	}
	merged, err := chartutil.CoalesceValues(ch, user)
	if err != nil {
		return nil, fmt.Errorf("cannot merge values: %w", err)
	}
	return &Chart{
		Name:    ch.Name(),
		Version: ch.Metadata.Version,
		Catalog: catalog,
		Values:  merged,
	}, nil
}

// truthy mirrors the engine's osac.preflight.truthy: the value at a dotted path is set and not false, zero or empty.
func truthy(vals map[string]any, path string) bool {
	return isSet(at(vals, path))
}

func at(vals map[string]any, path string) any {
	var cur any = vals
	for _, seg := range splitPath(path) {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[seg]
	}
	return cur
}

func splitPath(path string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(path); i++ {
		if i == len(path) || path[i] == '.' {
			out = append(out, path[start:i])
			start = i + 1
		}
	}
	return out
}

func isSet(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}
