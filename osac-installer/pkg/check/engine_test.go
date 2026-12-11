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
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const realCatalog = "../../charts/osac/files/preflight/catalog.yaml"

func loadRealCatalog(t *testing.T) []Entry {
	t.Helper()
	data, err := os.ReadFile(realCatalog)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := ParseCatalog(data)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// fixture is a cluster the tests build up from the objects they need.
type fixture struct {
	kube    *kubefake.Clientset
	ext     *apiextensionsfake.Clientset
	version string
	env     *Env
}

func newFixture(t *testing.T, values map[string]any) *fixture {
	t.Helper()
	kube := kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "osac"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "worker-0"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			}},
		},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{
			Name:        "fast",
			Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
		}},
	)
	ext := apiextensionsfake.NewClientset(&apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "certificates.cert-manager.io"},
	})
	f := &fixture{kube: kube, ext: ext, version: "4.22.3"}
	if values == nil {
		values = map[string]any{}
	}
	f.env = &Env{
		Clients:   Clients{Kube: kube, Ext: ext},
		Namespace: "osac",
		Release:   "osac",
		Phase:     PhasePreInstall,
		Values:    values,
		Chart:     &Chart{Name: "osac", Version: "0.0.70", Catalog: loadRealCatalog(t), Values: values},
	}
	return f
}

// run builds the dynamic client for the ClusterVersion, detects the cluster and runs the catalog.
func (f *fixture) run(t *testing.T) Report {
	t.Helper()
	scheme := runtime.NewScheme()
	var objs []runtime.Object
	if f.version != "" {
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.openshift.io/v1", "kind": "ClusterVersion",
			"metadata": map[string]any{"name": "version"},
			"status":   map[string]any{"desired": map[string]any{"version": f.version}},
		}})
	}
	f.env.Clients.Dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme,
		map[schema.GroupVersionResource]string{
			{Group: "config.openshift.io", Version: "v1", Resource: "clusterversions"}: "ClusterVersionList",
		}, objs...)
	if err := Detect(context.Background(), f.env); err != nil {
		t.Fatal(err)
	}
	return Run(context.Background(), f.env, Handlers())
}

func (f *fixture) markOpenShift() {
	f.kube.Fake.Resources = append(f.kube.Fake.Resources, &metav1.APIResourceList{GroupVersion: "security.openshift.io/v1"})
}

func result(t *testing.T, r Report, id string) Result {
	t.Helper()
	for _, res := range r.Results {
		if res.ID == id {
			return res
		}
	}
	t.Fatalf("no result for %q", id)
	return Result{}
}

func TestParseRealCatalog(t *testing.T) {
	entries := loadRealCatalog(t)
	if len(entries) < 19 {
		t.Fatalf("expected the shipped catalog's 19 entries, got %d", len(entries))
	}
	for _, e := range entries {
		if !e.RunsIn(EngineHelm) || !e.RunsIn(EngineCLI) || !e.AppliesTo(PhasePreInstall) || e.AppliesTo(PhasePostInstall) {
			t.Errorf("%s: shipped entries must default to pre-install in both engines", e.ID)
		}
	}
}

func TestParseCatalogRejects(t *testing.T) {
	cases := map[string]string{
		"duplicate id": "- {id: a, kind: k, severity: required, requiredFor: [core]}\n" +
			"- {id: a, kind: k, severity: required, requiredFor: [core]}",
		"bad severity": "- {id: a, kind: k, severity: fatal, requiredFor: [core]}",
		"bad id":       "- {id: Not_An_Id, kind: k, severity: required, requiredFor: [core]}",
		"no services":  "- {id: a, kind: k, severity: required}",
		"unknown key":  "- {id: a, kind: k, severity: required, requiredFor: [core], surprise: 1}",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseCatalog([]byte(doc)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestEntryPhaseAndEngine(t *testing.T) {
	e := Entry{Phase: []string{PhasePostInstall}, Runs: []string{EngineCLI}}
	if e.AppliesTo(PhasePreInstall) || !e.AppliesTo(PhasePostInstall) {
		t.Error("phase filter wrong")
	}
	if e.RunsIn(EngineHelm) || !e.RunsIn(EngineCLI) {
		t.Error("engine filter wrong")
	}
}

func TestPreparedClusterHasNoBlockingResult(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	r := f.run(t)
	for _, id := range []string{"install-namespace-active", "ocp-version", "nodes-schedulable", "default-storageclass", "cert-manager-crds"} {
		if got := result(t, r, id); got.Status != StatusPass {
			t.Errorf("%s: want pass, got %s (%s)", id, got.Status, got.Message)
		}
	}
	if r.Summary.Blocking != 0 {
		t.Errorf("a prepared cluster must not block, got %d: %+v", r.Summary.Blocking, r.Results)
	}
	if r.Tier != "external" || r.Phase != PhasePreInstall || r.Release.Action != "install" {
		t.Errorf("unexpected report header: %+v", r)
	}
}

func TestMissingOperatorFailsAndBlocks(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	if err := f.ext.ApiextensionsV1().CustomResourceDefinitions().Delete(
		context.Background(), "certificates.cert-manager.io", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	r := f.run(t)
	got := result(t, r, "cert-manager-crds")
	if got.Status != StatusFail || !got.Blocking || got.Remediation == "" {
		t.Fatalf("want a blocking failure with a fix, got %+v", got)
	}
	if r.Verdict != VerdictNotReady {
		t.Errorf("verdict: want not-ready, got %s", r.Verdict)
	}
}

func TestForbiddenReadIsUnknownNotPass(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	f.ext.PrependReactor("get", "customresourcedefinitions", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "customresourcedefinitions"}, "x", errors.New("no"))
	})
	got := result(t, f.run(t), "cert-manager-crds")
	if got.Status != StatusUnknown {
		t.Fatalf("a refused read must be unknown, got %s", got.Status)
	}
}

func TestServicesGateTheirChecks(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	got := result(t, f.run(t), "kubevirt-crds")
	if got.Status != StatusSkipped || got.SkipReason != "vmaas not enabled" {
		t.Fatalf("VMaaS off must skip its check, got %+v", got)
	}

	on := map[string]any{"global": map[string]any{"services": map[string]any{"vmaas": map[string]any{"enabled": true}}}}
	f = newFixture(t, on)
	f.markOpenShift()
	got = result(t, f.run(t), "kubevirt-crds")
	if got.Status != StatusFail {
		t.Fatalf("VMaaS on and no KubeVirt CRD must fail, got %+v", got)
	}
}

func TestSeverityDropsOnUpgrade(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	if err := f.kube.CoreV1().Nodes().Delete(context.Background(), "worker-0", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := result(t, f.run(t), "nodes-schedulable"); got.Status != StatusFail || !got.Blocking {
		t.Fatalf("install: want blocking failure, got %+v", got)
	}

	f = newFixture(t, nil)
	f.markOpenShift()
	_ = f.kube.CoreV1().Nodes().Delete(context.Background(), "worker-0", metav1.DeleteOptions{})
	_, _ = f.kube.CoreV1().Secrets("osac").Create(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "sh.helm.release.v1.osac.v3", Namespace: "osac",
		Labels: map[string]string{"owner": "helm", "name": "osac", "status": "deployed", "version": "3"},
	}}, metav1.CreateOptions{})
	r := f.run(t)
	if got := result(t, r, "nodes-schedulable"); got.Status != StatusWarn || got.Blocking {
		t.Fatalf("upgrade: want a non-blocking warning, got %+v", got)
	}
	if r.Release.Action != "upgrade" || r.Release.Revision != 3 {
		t.Errorf("want upgrade at revision 3, got %+v", r.Release)
	}
}

func TestSkipByIDAndUnknownID(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	f.env.Skip = map[string]string{"cert-manager-crds": "managed elsewhere", "typo-id": ""}
	r := f.run(t)
	if got := result(t, r, "cert-manager-crds"); got.Status != StatusSkipped || got.SkipReason != "managed elsewhere" {
		t.Fatalf("want the skip with its reason, got %+v", got)
	}
	if got := result(t, r, "preflight-skip-unknown-id"); got.Status != StatusWarn {
		t.Fatalf("an unknown skip id must warn, got %+v", got)
	}
}

func TestUnimplementedKindNeverBlocks(t *testing.T) {
	f := newFixture(t, nil)
	f.markOpenShift()
	r := f.run(t)
	got := result(t, r, "db-secrets")
	if got.Status != StatusUnknown || got.Blocking {
		t.Fatalf("an unimplemented kind must be unknown and non-blocking, got %+v", got)
	}
}

func TestStrictModeBlocksOnWarnings(t *testing.T) {
	strict := map[string]any{"preflight": map[string]any{"mode": "strict"}}
	f := newFixture(t, strict)
	f.markOpenShift()
	f.version = "4.21.0"
	got := result(t, f.run(t), "ocp-version")
	if got.Status != StatusWarn || !got.Blocking {
		t.Fatalf("strict mode: want a blocking warning, got %+v", got)
	}

	f = newFixture(t, nil)
	f.markOpenShift()
	f.version = "4.21.0"
	if got := result(t, f.run(t), "ocp-version"); got.Status != StatusWarn || got.Blocking {
		t.Fatalf("enforce mode: want a non-blocking warning, got %+v", got)
	}
}

func TestNotOpenShiftSkipsPlatformChecks(t *testing.T) {
	f := newFixture(t, nil)
	f.version = ""
	got := result(t, f.run(t), "ocp-version")
	if got.Status != StatusSkipped || got.SkipReason != "not OpenShift" {
		t.Fatalf("want skipped on plain Kubernetes, got %+v", got)
	}
}

func TestNoCluster(t *testing.T) {
	f := newFixture(t, nil)
	f.kube.PrependReactor("get", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection refused")
	})
	err := Detect(context.Background(), f.env)
	if !errors.Is(err, ErrNoCluster) {
		t.Fatalf("want ErrNoCluster, got %v", err)
	}
}

func TestVerdict(t *testing.T) {
	cases := []struct {
		s    Summary
		want string
	}{
		{Summary{Pass: 3}, VerdictReady},
		{Summary{Pass: 3, Skipped: 2}, VerdictReady},
		{Summary{Pass: 3, Warn: 1}, VerdictDegraded},
		{Summary{Pass: 3, Unknown: 1}, VerdictDegraded},
		{Summary{Pass: 3, Fail: 1, Blocking: 1}, VerdictNotReady},
	}
	for _, c := range cases {
		if got := c.s.Verdict(); got != c.want {
			t.Errorf("%+v: want %s, got %s", c.s, c.want, got)
		}
	}
}

func metav1DeleteOptions() metav1.DeleteOptions { return metav1.DeleteOptions{} }
