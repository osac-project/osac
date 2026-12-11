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

import "time"

// Report is the preflight.osac.openshift.io/v1alpha1 report, the format the chart's install preflight also emits.
type Report struct {
	APIVersion  string     `json:"apiVersion"`
	Kind        string     `json:"kind"`
	Phase       string     `json:"phase"`
	Tier        string     `json:"tier"`
	Mode        string     `json:"mode"`
	Verdict     string     `json:"verdict"`
	GeneratedAt string     `json:"generatedAt"`
	HelmVersion string     `json:"helmVersion"`
	KubeVersion *string    `json:"kubeVersion"`
	Chart       ChartRef   `json:"chart"`
	Release     ReleaseRef `json:"release"`
	Summary     Summary    `json:"summary"`
	Results     []Result   `json:"results"`
}

// ChartRef names the chart that was checked.
type ChartRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ReleaseRef names the release the check ran for.
type ReleaseRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Revision  int    `json:"revision"`
	Action    string `json:"action"`
}

// Summary counts results by status. Blocking counts the ones that stop an install.
type Summary struct {
	Pass     int `json:"pass"`
	Fail     int `json:"fail"`
	Warn     int `json:"warn"`
	Unknown  int `json:"unknown"`
	Skipped  int `json:"skipped"`
	Blocking int `json:"blocking"`
}

// Result is the outcome of one catalog entry.
type Result struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Category    string         `json:"category"`
	Severity    string         `json:"severity"`
	RequiredFor []string       `json:"requiredFor"`
	Status      string         `json:"status"`
	Message     string         `json:"message"`
	Remediation string         `json:"remediation"`
	DocsURL     string         `json:"docsURL"`
	Observed    map[string]any `json:"observed"`
	SkipReason  string         `json:"skipReason"`
	Blocking    bool           `json:"blocking"`
	DependsOn   []string       `json:"dependsOn,omitempty"`

	notImplemented bool
}

// Statuses a result can have.
const (
	StatusPass    = "pass"
	StatusFail    = "fail"
	StatusWarn    = "warn"
	StatusUnknown = "unknown"
	StatusSkipped = "skipped"
)

// Verdicts summarize a report.
const (
	VerdictReady    = "ready"
	VerdictDegraded = "degraded"
	VerdictNotReady = "not-ready"
)

// Verdict derives the verdict: not-ready with any blocking result, degraded with any other fail, warn or unknown
// result, ready otherwise.
func (s Summary) Verdict() string {
	switch {
	case s.Blocking > 0:
		return VerdictNotReady
	case s.Fail > 0 || s.Warn > 0 || s.Unknown > 0:
		return VerdictDegraded
	default:
		return VerdictReady
	}
}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }
