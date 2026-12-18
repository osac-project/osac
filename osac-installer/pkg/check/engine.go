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
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
)

// ErrNoCluster means the cluster could not be reached at all, as opposed to a read being refused.
var ErrNoCluster = errors.New("cannot reach the cluster")

// Clients are the Kubernetes clients the check kinds read through.
type Clients struct {
	Kube kubernetes.Interface
	Ext  apiextensionsclient.Interface
	Dyn  dynamic.Interface
}

// Env is everything one run shares.
type Env struct {
	Clients   Clients
	Namespace string
	Release   string
	Phase     string
	Values    map[string]any
	Chart     *Chart

	// Skip maps check ids to the reason they are skipped on purpose.
	Skip map[string]string

	// Owned lists the Secrets the release creates itself, from Chart.OwnedSecrets. OwnedErr is set instead when the
	// chart cannot list them; kinds that need the list report unknown then, and never guess.
	Owned    []string
	OwnedErr error

	// Facts about the cluster, filled by Detect.
	Online     bool
	Deployed   bool
	Revision   int
	OpenShift  bool
	KubeServer string
}

// Outcome is what a kind handler reports. State is ok, bad, soft or unknown, as in the chart's engine: bad becomes
// fail for a required check and warn for a warning check, soft is always warn.
type Outcome struct {
	State    string
	Message  string
	Observed map[string]any
}

// Handler evaluates one catalog entry.
type Handler func(ctx context.Context, env *Env, e Entry) Outcome

// Detect reads the facts every check shares: whether the cluster answers, whether it is OpenShift, and whether a
// deployed revision of the release exists. It returns ErrNoCluster when the API server cannot be reached.
func Detect(ctx context.Context, env *Env) error {
	_, err := env.Clients.Kube.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
		return fmt.Errorf("%w: %v", ErrNoCluster, err)
	}
	env.Online = true
	if v, err := env.Clients.Kube.Discovery().ServerVersion(); err == nil {
		env.KubeServer = v.GitVersion
	}
	if _, err := env.Clients.Kube.Discovery().ServerResourcesForGroupVersion("security.openshift.io/v1"); err == nil {
		env.OpenShift = true
	}
	env.Revision = 1
	secrets, err := env.Clients.Kube.CoreV1().Secrets(env.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("owner=helm,name=%s", env.Release),
	})
	if err == nil {
		for _, s := range secrets.Items {
			var rev int
			_, _ = fmt.Sscanf(s.Labels["version"], "%d", &rev)
			if s.Labels["status"] == "deployed" {
				env.Deployed = true
			}
			if rev > env.Revision {
				env.Revision = rev
			}
		}
	}
	return nil
}

// features says which services' checks apply. core and metering are always on.
func (env *Env) features() map[string]bool {
	f := map[string]bool{"core": true, "metering": true}
	for _, svc := range []string{"vmaas", "caas", "bmaas", "maas"} {
		f[svc] = truthy(env.Values, "global.services."+svc+".enabled")
	}
	return f
}

func (env *Env) mode() string {
	if m, ok := at(env.Values, "preflight.mode").(string); ok && m != "" {
		return m
	}
	return "enforce"
}

func (env *Env) validationEnabled() bool {
	v := at(env.Values, "validation.enabled")
	if b, ok := v.(bool); ok {
		return b
	}
	return true
}

// Run evaluates every catalog entry that applies to the phase and runs in this engine, in catalog order.
func Run(ctx context.Context, env *Env, handlers map[string]Handler) Report {
	byID := map[string]*Result{}
	var results []Result
	skip := map[string]string{}
	for id, reason := range env.Skip {
		skip[id] = reason
	}
	if m, ok := at(env.Values, "preflight.skip").(map[string]any); ok {
		for id, v := range m {
			if _, set := skip[id]; !set {
				skip[id] = fmt.Sprint(v)
			}
		}
	}
	known := map[string]bool{}
	for _, e := range env.Chart.Catalog {
		known[e.ID] = true
	}
	for _, e := range env.Chart.Catalog {
		if !e.AppliesTo(env.Phase) || !e.RunsIn(EngineCLI) {
			continue
		}
		r := evaluate(ctx, env, e, byID, skip, handlers)
		byID[e.ID] = &r
		results = append(results, r)
	}
	var unknownSkips []string
	for id := range skip {
		if !known[id] {
			unknownSkips = append(unknownSkips, id)
		}
	}
	if len(unknownSkips) > 0 {
		sort.Strings(unknownSkips)
		results = append(results, Result{
			ID: "preflight-skip-unknown-id", Title: "preflight.skip names only known check ids", Category: "cluster",
			Severity: "warning", RequiredFor: []string{"core"}, Status: StatusWarn,
			Message: fmt.Sprintf(
				"preflight.skip names unknown check id(s): %s", strings.Join(unknownSkips, ", "),
			),
			Remediation: "Fix the spelling; the ids are listed in files/preflight/catalog.yaml.",
			Observed:    map[string]any{"unknownIds": unknownSkips},
		})
	}

	mode := env.mode()
	var sum Summary
	for i := range results {
		r := &results[i]
		r.Blocking = blocking(env, mode, r)
		switch r.Status {
		case StatusPass:
			sum.Pass++
		case StatusFail:
			sum.Fail++
		case StatusWarn:
			sum.Warn++
		case StatusUnknown:
			sum.Unknown++
		case StatusSkipped:
			sum.Skipped++
		}
		if r.Blocking {
			sum.Blocking++
		}
	}
	action := "install"
	if env.Deployed {
		action = "upgrade"
	}
	var kube *string
	if env.KubeServer != "" {
		kube = &env.KubeServer
	}
	return Report{
		APIVersion:  "preflight.osac.openshift.io/v1alpha1",
		Kind:        "PreflightReport",
		Phase:       env.Phase,
		Tier:        "external",
		Mode:        mode,
		Verdict:     sum.Verdict(),
		GeneratedAt: now(),
		HelmVersion: helmVersion(),
		KubeVersion: kube,
		Chart:       ChartRef{Name: env.Chart.Name, Version: env.Chart.Version},
		Release:     ReleaseRef{Name: env.Release, Namespace: env.Namespace, Revision: env.Revision, Action: action},
		Summary:     sum,
		Results:     results,
	}
}

// blocking mirrors the chart's rules: a failed required check blocks, an unknown required check blocks while the
// cluster is online and the result has no root cause elsewhere, and strict mode blocks on warnings. A kind this
// engine does not implement never blocks, because the administrator cannot act on it.
func blocking(env *Env, mode string, r *Result) bool {
	switch {
	case r.notImplemented:
		return false
	case r.Status == StatusFail && r.Severity == "required":
		return true
	case r.Status == StatusUnknown && env.Online && r.Severity == "required" && len(r.DependsOn) == 0:
		return true
	case mode == "strict" && r.Status == StatusWarn:
		return true
	}
	return false
}

func evaluate(
	ctx context.Context, env *Env, e Entry, byID map[string]*Result, skip map[string]string,
	handlers map[string]Handler,
) Result {
	sev := e.Severity
	if env.Deployed && e.SeverityUpgrade != "" {
		sev = e.SeverityUpgrade
	}
	if e.RequiredWhen != "" && !truthy(env.Values, e.RequiredWhen) {
		sev = "warning"
	}
	if len(e.RequiredWhenAny) > 0 {
		needed := false
		for _, p := range e.RequiredWhenAny {
			if truthy(env.Values, p) {
				needed = true
			}
		}
		if !needed {
			sev = "warning"
		}
	}
	res := Result{
		ID: e.ID, Title: e.Title, Category: e.Category, Severity: sev, RequiredFor: e.RequiredFor,
		Status: StatusPass, Remediation: e.Remediation, DocsURL: e.DocsURL, Observed: map[string]any{},
	}
	skipped := func(msg string) Result {
		res.Status, res.Message, res.SkipReason = StatusSkipped, msg, msg
		return res
	}

	if !env.validationEnabled() {
		return skipped("validation disabled")
	}
	features := env.features()
	on := false
	for _, f := range e.RequiredFor {
		on = on || features[f]
	}
	anyOn := false
	for _, p := range e.WhenAny {
		anyOn = anyOn || truthy(env.Values, p)
	}
	firstOff := ""
	for _, p := range e.WhenAll {
		if firstOff == "" && !truthy(env.Values, p) {
			firstOff = p
		}
	}
	switch {
	case !on:
		return skipped(fmt.Sprintf("%s not enabled", e.RequiredFor[0]))
	case e.When != "" && !truthy(env.Values, e.When):
		return skipped(fmt.Sprintf("%s is not set", e.When))
	case len(e.WhenAny) > 0 && !anyOn:
		return skipped(fmt.Sprintf("none of %s is set", strings.Join(e.WhenAny, ", ")))
	case firstOff != "":
		return skipped(fmt.Sprintf("%s is not set", firstOff))
	case e.Unless != "" && truthy(env.Values, e.Unless):
		if e.UnlessReason != "" {
			return skipped(e.UnlessReason)
		}
		return skipped(fmt.Sprintf("%s is set, so this release creates the resource itself", e.Unless))
	}
	if reason, ok := skip[e.ID]; ok {
		if reason == "" {
			reason = "skipped by preflight.skip"
		}
		return skipped(reason)
	}
	if !env.Online {
		res.Status, res.Message = StatusUnknown, "not evaluated: no cluster access"
		return res
	}
	if slices.Contains(e.Platforms, "openshift") && !env.OpenShift {
		return skipped("not OpenShift")
	}
	var blockedBy []string
	for _, dep := range e.DependsOn {
		if d, ok := byID[dep]; ok && slices.Contains([]string{StatusFail, StatusWarn, StatusUnknown}, d.Status) {
			blockedBy = append(blockedBy, dep)
		}
	}
	if len(blockedBy) > 0 {
		res.Status = StatusUnknown
		res.Message = fmt.Sprintf("not evaluated: depends on %s", strings.Join(blockedBy, ", "))
		res.DependsOn = blockedBy
		return res
	}
	h, ok := handlers[e.Kind]
	if !ok {
		res.Status = StatusUnknown
		res.Message = fmt.Sprintf("not evaluated: osac-install does not implement the %q kind yet", e.Kind)
		res.notImplemented = true
		return res
	}
	out := h(ctx, env, e)
	if out.Observed != nil {
		res.Observed = out.Observed
	}
	res.Message = out.Message
	switch out.State {
	case "ok":
		res.Status = StatusPass
	case "bad":
		res.Status = StatusWarn
		if sev == "required" {
			res.Status = StatusFail
		}
	case "soft":
		res.Status = StatusWarn
	default:
		res.Status = StatusUnknown
	}
	return res
}
