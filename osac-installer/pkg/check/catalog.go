/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

// Package check evaluates the osac chart's install preflight catalog against a live cluster.
package check

import (
	"fmt"
	"regexp"
	"slices"

	"sigs.k8s.io/yaml"
)

// CatalogPath is where the catalog lives inside the osac chart.
const CatalogPath = "files/preflight/catalog.yaml"

// Engines a catalog entry can run in.
const (
	EngineHelm = "helm"
	EngineCLI  = "cli"
)

// Phases a catalog entry applies to.
const (
	PhasePreInstall  = "pre-install"
	PhasePostInstall = "post-install"
)

var idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Entry is one catalog check. The fields mirror files/preflight/catalog.yaml, which documents each of them.
type Entry struct {
	ID              string         `json:"id"`
	Kind            string         `json:"kind"`
	Severity        string         `json:"severity"`
	SeverityUpgrade string         `json:"severityUpgrade,omitempty"`
	RequiredWhenAny []string       `json:"requiredWhenAny,omitempty"`
	RequiredWhen    string         `json:"requiredWhen,omitempty"`
	Category        string         `json:"category"`
	RequiredFor     []string       `json:"requiredFor"`
	When            string         `json:"when,omitempty"`
	WhenAny         []string       `json:"whenAny,omitempty"`
	WhenAll         []string       `json:"whenAll,omitempty"`
	Unless          string         `json:"unless,omitempty"`
	UnlessReason    string         `json:"unlessReason,omitempty"`
	Platforms       []string       `json:"platforms,omitempty"`
	DependsOn       []string       `json:"dependsOn,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
	Title           string         `json:"title"`
	Remediation     string         `json:"remediation"`
	DocsURL         string         `json:"docsURL,omitempty"`

	// Phase lists the phases the entry applies to. Empty means pre-install only.
	Phase []string `json:"phase,omitempty"`

	// Runs lists the engines that evaluate the entry. Empty means both.
	Runs []string `json:"runs,omitempty"`
}

// AppliesTo reports whether the entry belongs to the phase.
func (e Entry) AppliesTo(phase string) bool {
	if len(e.Phase) == 0 {
		return phase == PhasePreInstall
	}
	return slices.Contains(e.Phase, phase)
}

// RunsIn reports whether the engine evaluates the entry.
func (e Entry) RunsIn(engine string) bool {
	if len(e.Runs) == 0 {
		return true
	}
	return slices.Contains(e.Runs, engine)
}

// ParseCatalog reads and validates a catalog. It rejects duplicate ids and values outside the schema's enums, so a
// bad catalog fails here and not halfway through a run.
func ParseCatalog(data []byte) ([]Entry, error) {
	var entries []Entry
	if err := yaml.UnmarshalStrict(data, &entries); err != nil {
		return nil, fmt.Errorf("cannot parse catalog: %w", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		switch {
		case !idPattern.MatchString(e.ID):
			return nil, fmt.Errorf("catalog entry %q: id must be lower-case words joined by dashes", e.ID)
		case seen[e.ID]:
			return nil, fmt.Errorf("catalog entry %q: duplicate id", e.ID)
		case e.Kind == "":
			return nil, fmt.Errorf("catalog entry %q: kind is required", e.ID)
		case e.Severity != "required" && e.Severity != "warning":
			return nil, fmt.Errorf("catalog entry %q: severity must be required or warning", e.ID)
		case len(e.RequiredFor) == 0:
			return nil, fmt.Errorf("catalog entry %q: requiredFor is required", e.ID)
		}
		seen[e.ID] = true
	}
	return entries, nil
}
