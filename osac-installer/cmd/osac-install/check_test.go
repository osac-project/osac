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
	"encoding/json"
	"errors"
	"regexp"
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
	if err := (&checkOptions{phase: "later"}).validate(); err == nil {
		t.Error("an unknown phase should be rejected")
	}
	if err := (&checkOptions{phase: check.PhasePostInstall}).validate(); err != nil {
		t.Error(err)
	}
}

func execute(t *testing.T, args ...string) (stdout string, root *cobra.Command, err error) {
	t.Helper()
	var out bytes.Buffer
	root = newRootCommand()
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(args)
	err = root.Execute()
	return out.String(), root, err
}

func TestOutputFlagIsGlobal(t *testing.T) {
	if _, _, err := execute(t, "version", "-o", "yaml"); err == nil || !strings.Contains(err.Error(), "--output must be") {
		t.Errorf("an unknown format must be rejected on every command, got %v", err)
	}
	if _, _, err := execute(t, "check", "-o", "yaml"); err == nil || !strings.Contains(err.Error(), "--output must be") {
		t.Errorf("check must reject an unknown format too, got %v", err)
	}
}

func TestJSONShorthand(t *testing.T) {
	out, _, err := execute(t, "version", "--json")
	if err != nil || !strings.Contains(out, `"version"`) {
		t.Errorf("--json must behave like -o json, got %q (%v)", out, err)
	}
	if _, _, err := execute(t, "version", "--json", "-o", "text"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Errorf("--json with -o text must be rejected, got %v", err)
	}
	if out, _, err := execute(t, "version", "--json", "-o", "json"); err != nil || !strings.Contains(out, `"version"`) {
		t.Errorf("--json with -o json is redundant but fine, got %q (%v)", out, err)
	}
}

func TestVersionJSON(t *testing.T) {
	out, _, err := execute(t, "version", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Version string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Version != version {
		t.Errorf("want {\"version\": %q}, got %q (%v)", version, out, err)
	}
	if text, _, _ := execute(t, "version"); strings.TrimSpace(text) != version {
		t.Errorf("text version = %q", text)
	}
}

func TestErrorsAreJSONWhenAsked(t *testing.T) {
	_, root, err := execute(t, "check", "-o", "json")
	if err == nil {
		t.Fatal("missing required flags must fail")
	}
	var buf bytes.Buffer
	if code := reportError(&buf, outputFormat(root), style{}, err); code != exitCannotRun {
		t.Errorf("exit code = %d", code)
	}
	var got struct {
		Error    string
		ExitCode int
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil || got.Error == "" || got.ExitCode != exitCannotRun {
		t.Errorf("want a JSON error, got %q (%v)", buf.String(), err)
	}

	buf.Reset()
	if code := reportError(&buf, outputJSON, style{}, &exitError{code: exitBlocking}); code != exitBlocking || buf.Len() != 0 {
		t.Errorf("a blocking result prints nothing extra, got code %d and %q", code, buf.String())
	}
	if code := reportError(&buf, outputText, style{}, errors.New("boom")); code != exitCannotRun || buf.String() != "Error: boom\n" {
		t.Errorf("text errors stay plain, got code %d and %q", code, buf.String())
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
	if err := render(&out, r, "text", style{}); err != nil {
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

func TestColorOnlyWhenAsked(t *testing.T) {
	r := check.Report{
		Phase: "pre-install", Chart: check.ChartRef{Name: "osac", Version: "0.0.70"}, Verdict: check.VerdictNotReady,
		Summary: check.Summary{Pass: 1, Fail: 1, Blocking: 1},
		Results: []check.Result{
			{Title: "ok one", Status: check.StatusPass},
			{Title: "bad one", Status: check.StatusFail, Message: "broken", Remediation: "Fix it"},
		},
	}
	var plain, colored bytes.Buffer
	if err := render(&plain, r, "text", style{}); err != nil {
		t.Fatal(err)
	}
	if err := render(&colored, r, "text", style{enabled: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.String(), "\x1b[") {
		t.Errorf("plain output must carry no escape codes:\n%q", plain.String())
	}
	for _, want := range []string{"\x1b[1;31m✗ FAIL", "\x1b[1;32m✓ PASS", "\x1b[36mFix:", "\x1b[1;31mnot-ready"} {
		if !strings.Contains(colored.String(), want) {
			t.Errorf("colored output lacks %q:\n%q", want, colored.String())
		}
	}
	if ansi := regexp.MustCompile("\x1b\\[[0-9;]*m"); ansi.ReplaceAllString(colored.String(), "") == plain.String() {
		t.Error("colored output should differ from plain beyond escapes (status symbols)")
	}
}

func TestColorModes(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	var buf bytes.Buffer
	if newStyle(colorAuto, &buf).enabled || newStyle(colorNever, &buf).enabled {
		t.Error("a buffer is not a terminal and never means never")
	}
	if !newStyle(colorAlways, &buf).enabled {
		t.Error("--color always must color a pipe")
	}
	if _, _, err := execute(t, "version", "--color", "rainbow"); err == nil || !strings.Contains(err.Error(), "--color must be") {
		t.Errorf("an unknown color mode must be rejected, got %v", err)
	}
}
