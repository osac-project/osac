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
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/Masterminds/semver/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Handlers returns the kind handlers this engine implements. A catalog kind missing here is reported as unknown and
// never blocks.
func Handlers() map[string]Handler {
	return map[string]Handler{
		"crd-exists":          crdExists,
		"version-range":       versionRange,
		"namespace-active":    namespaceActive,
		"nodes-schedulable":   nodesSchedulable,
		"storageclass-usable": storageClassUsable,
	}
}

func helmVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "helm.sh/helm/v3" {
				return d.Version
			}
		}
	}
	return "helm-sdk"
}

// readFailed turns a refused or failed read into an unknown outcome that names the access that was missing, instead
// of a pass or a false failure.
func readFailed(what string, err error) Outcome {
	hint := ""
	if apierrors.IsForbidden(err) {
		hint = " (grant get/list on it and run again)"
	}
	return Outcome{State: "unknown", Message: fmt.Sprintf("could not read %s: %v%s", what, err, hint)}
}

func stringList(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, i := range items {
		out = append(out, fmt.Sprint(i))
	}
	return out
}

func crdExists(ctx context.Context, env *Env, e Entry) Outcome {
	crds := stringList(e.Params["crds"])
	anyCrds := stringList(e.Params["anyCrds"])
	found, missing := []string{}, []string{}
	for _, name := range append(append([]string{}, crds...), anyCrds...) {
		_, err := env.Clients.Ext.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		switch {
		case err == nil:
			found = append(found, name)
		case apierrors.IsNotFound(err):
			missing = append(missing, name)
		default:
			return readFailed("CustomResourceDefinition "+name, err)
		}
	}
	ok := len(missing) == 0
	if len(anyCrds) > 0 {
		ok = len(found) > 0
	}
	obs := map[string]any{"found": found, "missing": missing}
	if ok {
		return Outcome{State: "ok", Message: "found " + strings.Join(found, ", "), Observed: obs}
	}
	return Outcome{
		State:    "bad",
		Message:  fmt.Sprintf("CustomResourceDefinition %s not found", strings.Join(missing, " or ")),
		Observed: obs,
	}
}

var prerelease = regexp.MustCompile(`-.*$`)

func versionRange(ctx context.Context, env *Env, e Entry) Outcome {
	min, _ := e.Params["min"].(string)
	max, _ := e.Params["max"].(string)
	gvr := schema.GroupVersionResource{Group: "config.openshift.io", Version: "v1", Resource: "clusterversions"}
	cv, err := env.Clients.Dyn.Resource(gvr).Get(ctx, "version", metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return Outcome{State: "unknown", Message: "could not read the ClusterVersion"}
		}
		return readFailed("the ClusterVersion", err)
	}
	raw, _, _ := nestedString(cv.Object, "status", "desired", "version")
	v := prerelease.ReplaceAllString(raw, "")
	if v == "" {
		return Outcome{State: "unknown", Message: "could not read the ClusterVersion"}
	}
	constraint, wanted := ">="+min, min+" or later"
	obs := map[string]any{"version": v, "min": min}
	if max != "" {
		constraint = fmt.Sprintf(">=%s <=%s", min, max)
		wanted = fmt.Sprintf("inside the validated range %s to %s", min, max)
		obs["max"] = max
	}
	c, err := semver.NewConstraint(constraint)
	sv, err2 := semver.NewVersion(v)
	if err != nil || err2 != nil {
		return Outcome{State: "unknown", Message: fmt.Sprintf("could not compare OpenShift %s with %s", v, constraint)}
	}
	if c.Check(sv) {
		return Outcome{State: "ok", Message: fmt.Sprintf("OpenShift %s is %s", v, wanted), Observed: obs}
	}
	return Outcome{State: "bad", Message: fmt.Sprintf("OpenShift %s is not %s", v, wanted), Observed: obs}
}

func nestedString(obj map[string]any, fields ...string) (string, bool, error) {
	var cur any = obj
	for _, f := range fields {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false, nil
		}
		cur = m[f]
	}
	s, ok := cur.(string)
	return s, ok, nil
}

func namespaceActive(ctx context.Context, env *Env, _ Entry) Outcome {
	ns, err := env.Clients.Kube.CoreV1().Namespaces().Get(ctx, env.Namespace, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return Outcome{
			State:    "bad",
			Message:  fmt.Sprintf("Namespace %s does not exist", env.Namespace),
			Observed: map[string]any{"namespace": env.Namespace, "found": false},
		}
	case err != nil:
		return readFailed("Namespace "+env.Namespace, err)
	case ns.Status.Phase == "Terminating":
		return Outcome{
			State:    "bad",
			Message:  fmt.Sprintf("Namespace %s is Terminating", env.Namespace),
			Observed: map[string]any{"namespace": env.Namespace, "phase": "Terminating"},
		}
	}
	return Outcome{
		State:    "ok",
		Message:  fmt.Sprintf("Namespace %s is active", env.Namespace),
		Observed: map[string]any{"namespace": env.Namespace, "phase": "Active"},
	}
}

func nodesSchedulable(ctx context.Context, env *Env, _ Entry) Outcome {
	nodes, err := env.Clients.Kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return readFailed("Nodes", err)
	}
	var ok, notReady, cordoned, tainted int
	for _, n := range nodes.Items {
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
			}
		}
		blockingTaint := false
		for _, t := range n.Spec.Taints {
			if t.Effect == "NoSchedule" || t.Effect == "NoExecute" {
				blockingTaint = true
			}
		}
		switch {
		case !ready:
			notReady++
		case n.Spec.Unschedulable:
			cordoned++
		case blockingTaint:
			tainted++
		default:
			ok++
		}
	}
	total := len(nodes.Items)
	obs := map[string]any{
		"nodes": total, "schedulable": ok, "notReady": notReady, "cordoned": cordoned, "tainted": tainted,
	}
	if ok > 0 {
		return Outcome{State: "ok", Message: fmt.Sprintf("%d of %d node(s) can run new pods", ok, total), Observed: obs}
	}
	return Outcome{
		State: "bad",
		Message: fmt.Sprintf(
			"no node can run new pods (%d node(s): %d not Ready, %d cordoned, %d tainted)",
			total, notReady, cordoned, tainted,
		),
		Observed: obs,
	}
}

func storageClassUsable(ctx context.Context, env *Env, _ Entry) Outcome {
	classes, err := env.Clients.Kube.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return readFailed("StorageClasses", err)
	}
	defaults := []string{}
	for _, sc := range classes.Items {
		a := sc.Annotations
		if a["storageclass.kubernetes.io/is-default-class"] == "true" ||
			a["storageclass.beta.kubernetes.io/is-default-class"] == "true" {
			defaults = append(defaults, sc.Name)
		}
	}
	obs := map[string]any{"storageClasses": len(classes.Items), "defaults": defaults}
	if len(defaults) > 0 {
		return Outcome{State: "ok", Message: "default StorageClass: " + strings.Join(defaults, ", "), Observed: obs}
	}
	return Outcome{
		State:    "bad",
		Message:  fmt.Sprintf("no default StorageClass is set (%d StorageClass(es) exist)", len(classes.Items)),
		Observed: obs,
	}
}
