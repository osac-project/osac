/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/osac-installer/pkg/check"
)

func TestParseSkips(t *testing.T) {
	got := parseSkips([]string{"a", "b=managed elsewhere", "c=x=y"})
	if got["a"] != "" || got["b"] != "managed elsewhere" || got["c"] != "x=y" || len(got) != 3 {
		t.Errorf("unexpected skips: %v", got)
	}
}

func TestFlagValidation(t *testing.T) {
	for _, o := range []checkOptions{{phase: "later", output: "text"}, {phase: check.PhasePreInstall, output: "yaml"}} {
		if err := o.validate(); err == nil {
			t.Errorf("%+v should be rejected", o)
		}
	}
	ok := checkOptions{phase: check.PhasePostInstall, output: "json"}
	if err := ok.validate(); err != nil {
		t.Error(err)
	}
}

func TestChartAndNamespaceAreRequired(t *testing.T) {
	cmd := newRootCommand()
	cmd.SetArgs([]string{"check"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "required flag") {
		t.Fatalf("want a missing required flag error, got %v", err)
	}
}

func TestTextReportShowsFixesAndVerdict(t *testing.T) {
	r := check.Report{
		Phase: "pre-install", Chart: check.ChartRef{Name: "osac", Version: "0.0.70"},
		Release: check.ReleaseRef{Namespace: "osac"}, Verdict: check.VerdictNotReady,
		Summary: check.Summary{Pass: 1, Fail: 1, Blocking: 1},
		Results: []check.Result{
			{Title: "ok one", Status: check.StatusPass},
			{Title: "cert-manager is installed", Status: check.StatusFail, Message: "CRD not found", Remediation: "Install it"},
			{Title: "not applicable", Status: check.StatusSkipped},
		},
	}
	var out bytes.Buffer
	if err := render(&out, r, "text"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FAIL", "CRD not found", "Fix: Install it", "Verdict: not-ready"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "not applicable") {
		t.Error("skipped checks must not clutter the text report")
	}
}

func completionsFor(t *testing.T, args ...string) []string {
	t.Helper()
	var out bytes.Buffer
	cmd := newRootCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{cobra.ShellCompRequestCmd, "check"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, line := range strings.Split(out.String(), "\n") {
		if line != "" && !strings.HasPrefix(line, ":") && !strings.HasPrefix(line, "Completion") {
			names = append(names, strings.SplitN(line, "\t", 2)[0])
		}
	}
	return names
}

func TestFlagCompletion(t *testing.T) {
	if got := completionsFor(t, "--phase", ""); strings.Join(got, ",") != "pre-install,post-install" {
		t.Errorf("--phase: %v", got)
	}
	if got := completionsFor(t, "--output", ""); strings.Join(got, ",") != "text,json" {
		t.Errorf("--output: %v", got)
	}
	got := completionsFor(t, "--chart", "../../charts/osac", "--skip", "")
	if !contains(got, "cert-manager-crds") || !contains(got, "ocp-version") {
		t.Errorf("--skip must list the chart's check ids, got %v", got)
	}
	if got := completionsFor(t, "--skip", ""); len(got) != 0 {
		t.Errorf("--skip without a chart must offer nothing, got %v", got)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
