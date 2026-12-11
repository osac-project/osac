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
	"os"
	"path/filepath"
	"testing"
)

const realChart = "../../charts/osac"

func TestLoadRealChart(t *testing.T) {
	ch, err := LoadChart(realChart, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Name != "osac" || ch.Version == "" || len(ch.Catalog) < 19 {
		t.Fatalf("unexpected chart: %s %s with %d checks", ch.Name, ch.Version, len(ch.Catalog))
	}
	if _, ok := ch.Values["global"]; !ok {
		t.Error("chart default values were not merged")
	}
}

// Values are merged as Helm does: defaults, then files in order, then --set.
func TestValueMergeOrder(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "a.yaml")
	second := filepath.Join(dir, "b.yaml")
	if err := os.WriteFile(first, []byte("preflight:\n  mode: report\nglobal:\n  services:\n    vmaas:\n      enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("preflight:\n  mode: strict\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadChart(realChart, []string{first, second}, []string{"global.services.vmaas.enabled=false"})
	if err != nil {
		t.Fatal(err)
	}
	if got := at(ch.Values, "preflight.mode"); got != "strict" {
		t.Errorf("the later values file must win, got %v", got)
	}
	if truthy(ch.Values, "global.services.vmaas.enabled") {
		t.Error("--set must override the values files")
	}
}

func TestChartWithoutCatalogIsRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("apiVersion: v2\nname: osac\nversion: 0.0.50\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadChart(dir, nil, nil); err == nil {
		t.Fatal("a chart without the catalog must be rejected with a message")
	}
}

func TestTruthyMatchesTheHelmEngine(t *testing.T) {
	vals := map[string]any{
		"on": true, "off": false, "empty": "", "name": "x", "zero": 0, "nested": map[string]any{"deep": true},
		"none": map[string]any{}, "list": []any{},
	}
	want := map[string]bool{
		"on": true, "off": false, "empty": false, "name": true, "zero": false, "nested.deep": true,
		"none": false, "list": false, "missing.path": false,
	}
	for path, w := range want {
		if got := truthy(vals, path); got != w {
			t.Errorf("%s: want %v, got %v", path, w, got)
		}
	}
}
