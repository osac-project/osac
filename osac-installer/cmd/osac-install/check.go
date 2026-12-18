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
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/osac-project/osac/osac-installer/pkg/check"
)

type checkOptions struct {
	chart      string
	valueFiles []string
	set        []string
	namespace  string
	release    string
	phase      string
	skip       []string
	kubeconfig string
	context    string
	timeout    time.Duration
}

func newCheckCommand() *cobra.Command {
	o := &checkOptions{}
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Run the catalog checks against a cluster",
		Long: `Runs every catalog check that applies to the phase and prints a report.

Exit codes: 0 no blocking result, 1 at least one blocking result, 2 the run could not complete.`,
		Example: `  osac-install check --chart ./osac-installer/charts/osac -n osac -f my-values.yaml
  osac-install check --chart osac-0.0.70.tgz -n osac -o json > report.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd) },
	}
	f := cmd.Flags()
	f.StringVar(&o.chart, "chart", "", "The osac chart to check against: a directory or a packaged .tgz")
	f.StringSliceVarP(&o.valueFiles, "values", "f", nil, "Values file, as for helm install; repeatable")
	f.StringArrayVar(&o.set, "set", nil, "Set a value, as for helm install; repeatable")
	f.StringVarP(&o.namespace, "namespace", "n", "", "The namespace OSAC is or will be installed in")
	f.StringVar(&o.release, "release", "osac", "The Helm release name")
	f.StringVar(&o.phase, "phase", check.PhasePreInstall, "Which checks to run: pre-install or post-install")
	f.StringArrayVar(&o.skip, "skip", nil, "Skip a check by id, optionally with a reason: id or id=reason; repeatable")
	f.StringVar(&o.kubeconfig, "kubeconfig", "", "Path to the kubeconfig file")
	f.StringVar(&o.context, "context", "", "The kubeconfig context to use")
	f.DurationVar(&o.timeout, "timeout", 5*time.Minute, "Time limit for the whole run")
	_ = cmd.MarkFlagRequired("chart")
	_ = cmd.MarkFlagRequired("namespace")
	_ = cmd.MarkFlagDirname("chart")

	_ = cmd.RegisterFlagCompletionFunc("phase", staticCompletion(check.PhasePreInstall, check.PhasePostInstall))
	_ = cmd.RegisterFlagCompletionFunc("skip", o.completeSkip)
	_ = cmd.RegisterFlagCompletionFunc("namespace", o.completeNamespace)
	return cmd
}

func (o *checkOptions) validate() error {
	if o.phase != check.PhasePreInstall && o.phase != check.PhasePostInstall {
		return fmt.Errorf("--phase must be %s or %s", check.PhasePreInstall, check.PhasePostInstall)
	}
	return nil
}

func (o *checkOptions) restConfig() (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if o.kubeconfig != "" {
		rules.ExplicitPath = o.kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: o.context}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
}

func (o *checkOptions) run(cmd *cobra.Command) error {
	if err := o.validate(); err != nil {
		return &exitError{exitCannotRun, err}
	}
	ch, err := check.LoadChart(o.chart, o.valueFiles, o.set)
	if err != nil {
		return &exitError{exitCannotRun, err}
	}
	cfg, err := o.restConfig()
	if err != nil {
		return &exitError{exitCannotRun, fmt.Errorf("cannot load the kubeconfig: %w", err)}
	}
	cfg.Timeout = 30 * time.Second
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return &exitError{exitCannotRun, err}
	}
	ext, err := clientset.NewForConfig(cfg)
	if err != nil {
		return &exitError{exitCannotRun, err}
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return &exitError{exitCannotRun, err}
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), o.timeout)
	defer cancel()
	env := &check.Env{
		Clients:   check.Clients{Kube: kube, Ext: ext, Dyn: dyn},
		Namespace: o.namespace,
		Release:   o.release,
		Phase:     o.phase,
		Values:    ch.Values,
		Chart:     ch,
		Skip:      parseSkips(o.skip),
	}
	env.Owned, env.OwnedErr = ch.OwnedSecrets(o.release, o.namespace)
	if err := check.Detect(ctx, env); err != nil {
		return &exitError{exitCannotRun, err}
	}
	report := check.Run(ctx, env, check.Handlers())
	if len(report.Results) == 0 {
		return &exitError{exitCannotRun, fmt.Errorf("no check in chart %s %s applies to phase %s",
			ch.Name, ch.Version, o.phase)}
	}
	if err := render(cmd.OutOrStdout(), report, outputFormat(cmd.Root()), newStyle(colorMode(cmd.Root()), cmd.OutOrStdout())); err != nil {
		return &exitError{exitCannotRun, err}
	}
	if report.Summary.Blocking > 0 {
		return &exitError{code: exitBlocking}
	}
	return nil
}

func parseSkips(skips []string) map[string]string {
	out := map[string]string{}
	for _, s := range skips {
		id, reason, _ := strings.Cut(s, "=")
		out[id] = reason
	}
	return out
}

func render(w io.Writer, r check.Report, format string, st style) error {
	if format == outputJSON {
		return writeJSON(w, r)
	}
	fmt.Fprintf(w, "%s %s\n\n", st.paint(bold, fmt.Sprintf("OSAC %s check", r.Phase)),
		st.paint(dim, fmt.Sprintf("chart %s %s, namespace %s", r.Chart.Name, r.Chart.Version, r.Release.Namespace)))
	indent := strings.Repeat(" ", 8) // under the result title
	if st.enabled {
		indent += "  " // the status symbol and its space
	}
	for _, res := range r.Results {
		if res.Status == check.StatusSkipped {
			continue
		}
		fmt.Fprintf(w, "%s %s\n", st.badge(res.Status), st.paint(bold, res.Title))
		if res.Status != check.StatusPass {
			fmt.Fprintf(w, "%s%s\n", indent, st.paint(dim, res.Message))
			if res.Remediation != "" {
				fmt.Fprintf(w, "%s%s %s\n", indent, st.paint(cyan, "Fix:"), res.Remediation)
			}
		}
	}
	s := r.Summary
	fmt.Fprintf(w, "\n%s, %s, %s, %s, %s, %s\n%s %s\n",
		st.count(s.Pass, green, "passed"), st.count(s.Fail, red, "failed"), st.count(s.Warn, yellow, "warnings"),
		st.count(s.Unknown, magenta, "unknown"), st.count(s.Skipped, dim, "skipped"),
		st.count(s.Blocking, boldRed, "blocking"), st.paint(bold, "Verdict:"), st.verdict(r.Verdict))
	return nil
}

func staticCompletion(values ...string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return values, cobra.ShellCompDirectiveNoFileComp
	}
}

// completeSkip offers the ids in the catalog of the chart already typed. It never fails loudly: a Tab press must
// not print errors.
func (o *checkOptions) completeSkip(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	path, _ := cmd.Flags().GetString("chart")
	if path == "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ch, err := check.LoadChart(path, nil, nil)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ids := make([]string, 0, len(ch.Catalog))
	for _, e := range ch.Catalog {
		ids = append(ids, e.ID+"\t"+e.Title)
	}
	return ids, cobra.ShellCompDirectiveNoFileComp
}

// completeNamespace lists namespaces from the kubeconfig with a short timeout and says nothing on failure.
func (o *checkOptions) completeNamespace(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	o.kubeconfig, _ = cmd.Flags().GetString("kubeconfig")
	o.context, _ = cmd.Flags().GetString("context")
	cfg, err := o.restConfig()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	cfg.Timeout = 2 * time.Second
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
	defer cancel()
	list, err := kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, 0, len(list.Items))
	for _, ns := range list.Items {
		names = append(names, ns.Name)
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
