/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package contract

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var (
	logicalVolumeVerbs  = []string{"create", "delete", "get", "list", "watch"}
	storageClassROVerbs = []string{"get", "list", "watch"}
	serviceWatchVerbs   = []string{"get", "list", "watch"}
)

// TestManagerRoleGrantsLogicalVolumeLifecycle verifies that the kustomize
// ClusterRole grants LogicalVolume lifecycle verbs.
func TestManagerRoleGrantsLogicalVolumeLifecycle(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/config/rbac/role.yaml")
	role := loadClusterRoleFile(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "topolvm.io", []string{"logicalvolumes"}, logicalVolumeVerbs)
}

// TestManagerHelmClusterRoleGrantsLogicalVolumeLifecycle verifies that the Helm
// ClusterRole grants LogicalVolume lifecycle verbs.
func TestManagerHelmClusterRoleGrantsLogicalVolumeLifecycle(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	role := loadHelmClusterRoleTemplate(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "topolvm.io", []string{"logicalvolumes"}, logicalVolumeVerbs)
}

// TestManagerHelmClusterRoleGrantsAgentCleanup verifies that the Helm
// ClusterRole grants Agent cleanup verbs.
func TestManagerHelmClusterRoleGrantsAgentCleanup(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	role := loadHelmClusterRoleTemplate(t, rolePath)
	assertClusterRoleRuleVerbs(
		t, role, rolePath,
		"agent-install.openshift.io", []string{"agents"},
		[]string{"get", "list", "patch", "update", "watch"},
	)
}

// TestManagerHelmClusterRoleWatchesServices verifies that the ClusterOrder
// Service informer has the list/watch verbs required by controller-runtime.
func TestManagerHelmClusterRoleWatchesServices(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	role := loadHelmClusterRoleTemplate(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "", []string{"services"}, serviceWatchVerbs)
}

// TestManagerRoleGrantsStorageClassReadOnly verifies that the kustomize
// ClusterRole grants read-only StorageClass verbs.
func TestManagerRoleGrantsStorageClassReadOnly(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/config/rbac/role.yaml")
	role := loadClusterRoleFile(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "storage.k8s.io", []string{"storageclasses"}, storageClassROVerbs)
}

// TestManagerHelmClusterRoleGrantsStorageClassReadOnly verifies that the Helm
// ClusterRole grants read-only StorageClass verbs.
func TestManagerHelmClusterRoleGrantsStorageClassReadOnly(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	role := loadHelmClusterRoleTemplate(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "storage.k8s.io", []string{"storageclasses"}, storageClassROVerbs)
}

func TestMaaSWorkloadClusterPermissionsAreNamespaceScoped(t *testing.T) {
	generatedRolePath := filepath.Join(repoRoot(), "osac-operator/config/rbac/role.yaml")
	generatedRole := loadClusterRoleFile(t, generatedRolePath)
	if _, found := clusterRoleRuleVerbs(generatedRole, "osac.openshift.io", []string{"workloadclusters"}); found {
		t.Fatal("generated manager ClusterRole must not grant WorkloadCluster permissions cluster-wide")
	}

	clusterRolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	clusterRole := loadHelmClusterRoleTemplate(t, clusterRolePath)
	if _, found := clusterRoleRuleVerbs(clusterRole, "osac.openshift.io", []string{"workloadclusters"}); found {
		t.Fatal("WorkloadCluster permissions must not be granted cluster-wide")
	}

	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/maas-workloadcluster-role.yaml")
	role, binding := loadMaaSWorkloadClusterRoleTemplate(t, rolePath)
	for resource, verbs := range map[string][]string{
		"workloadclusters":            {"get", "list", "update", "watch"},
		"workloadclusters/status":     {"patch"},
		"workloadclusters/finalizers": {"update"},
	} {
		got, found := clusterRoleRuleVerbs(role, "osac.openshift.io", []string{resource})
		if !found {
			t.Fatalf("namespace Role has no rule for %s", resource)
		}
		sort.Strings(got)
		sort.Strings(verbs)
		if !reflect.DeepEqual(got, verbs) {
			t.Errorf("namespace Role verbs for %s = %v, want %v", resource, got, verbs)
		}
	}
	cleanedBinding := helmTemplateDirectiveRE.ReplaceAllString(binding, "template")
	var parsedBinding struct {
		Kind    string `yaml:"kind"`
		RoleRef struct {
			APIGroup string `yaml:"apiGroup"`
			Kind     string `yaml:"kind"`
			Name     string `yaml:"name"`
		} `yaml:"roleRef"`
		Subjects []struct {
			Kind      string `yaml:"kind"`
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"subjects"`
	}
	if err := yaml.Unmarshal([]byte(cleanedBinding), &parsedBinding); err != nil {
		t.Fatalf("failed to parse MaaS WorkloadCluster RoleBinding: %v", err)
	}
	if parsedBinding.Kind != "RoleBinding" || parsedBinding.RoleRef.APIGroup != "rbac.authorization.k8s.io" ||
		parsedBinding.RoleRef.Kind != "Role" || parsedBinding.RoleRef.Name != "template-maas-workloadcluster" {
		t.Fatalf("unexpected MaaS WorkloadCluster RoleBinding roleRef: %+v", parsedBinding)
	}
	if len(parsedBinding.Subjects) != 1 || parsedBinding.Subjects[0].Kind != "ServiceAccount" ||
		parsedBinding.Subjects[0].Name != "template" || parsedBinding.Subjects[0].Namespace != "template" {
		t.Fatalf("unexpected MaaS WorkloadCluster RoleBinding subjects: %+v", parsedBinding.Subjects)
	}
}

func loadMaaSWorkloadClusterRoleTemplate(t *testing.T, path string) (clusterRole, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read MaaS WorkloadCluster RBAC template at %s: %v", path, err)
	}
	documents := strings.Split(string(raw), "---")
	if len(documents) != 2 {
		t.Fatalf("MaaS WorkloadCluster RBAC template at %s has %d documents, want 2", path, len(documents))
	}
	cleaned := helmTemplateDirectiveRE.ReplaceAllString(documents[0], "")
	var role clusterRole
	if err := yaml.Unmarshal([]byte(cleaned), &role); err != nil {
		t.Fatalf("failed to parse MaaS WorkloadCluster Role at %s: %v", path, err)
	}
	if role.Kind != "Role" {
		t.Fatalf("MaaS WorkloadCluster RBAC resource at %s has kind %q, want Role", path, role.Kind)
	}
	if !strings.Contains(documents[0], "namespace: {{ .Release.Namespace }}") ||
		!strings.Contains(documents[1], "namespace: {{ .Release.Namespace }}") {
		t.Fatalf("MaaS WorkloadCluster Role and RoleBinding at %s must be limited to the release namespace", path)
	}
	return role, documents[1]
}

// assertClusterRoleRuleVerbs checks that role contains a rule for apiGroup and
// resources with the exact wantVerbs set.
func assertClusterRoleRuleVerbs(
	t *testing.T, role clusterRole, rolePath, apiGroup string, resources, wantVerbs []string,
) {
	t.Helper()
	got, found := clusterRoleRuleVerbs(role, apiGroup, resources)
	if !found {
		t.Fatalf(
			"ClusterRole at %s has no rule for apiGroup=%q resources=%v",
			rolePath, apiGroup, resources,
		)
	}
	want := append([]string(nil), wantVerbs...)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ClusterRole at %s rule for apiGroup=%q resources=%v has verbs %v, want exactly %v",
			rolePath, apiGroup, resources, got, want)
	}
}
