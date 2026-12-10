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

func TestWorkloadClusterPermissionsAreNamespaceScoped(t *testing.T) {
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

	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/workloadcluster-role.yaml")
	role, binding := loadWorkloadClusterRoleTemplate(t, rolePath)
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

	var parsedBinding struct {
		Kind     string     `yaml:"kind"`
		Metadata crMetadata `yaml:"metadata"`
		RoleRef  struct {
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
	if err := yaml.Unmarshal([]byte(binding), &parsedBinding); err != nil {
		t.Fatalf("failed to parse WorkloadCluster RoleBinding: %v", err)
	}
	if parsedBinding.Metadata.Namespace != workloadClusterTestNamespace {
		t.Fatalf("unexpected WorkloadCluster RoleBinding namespace: %q", parsedBinding.Metadata.Namespace)
	}
	if parsedBinding.Kind != "RoleBinding" || parsedBinding.RoleRef.APIGroup != "rbac.authorization.k8s.io" ||
		parsedBinding.RoleRef.Kind != "Role" || role.Metadata.Name == "" || parsedBinding.RoleRef.Name != role.Metadata.Name {
		t.Fatalf("unexpected WorkloadCluster RoleBinding roleRef: %+v", parsedBinding)
	}
	if len(parsedBinding.Subjects) != 1 || parsedBinding.Subjects[0].Kind != "ServiceAccount" ||
		parsedBinding.Subjects[0].Name != "template" || parsedBinding.Subjects[0].Namespace != workloadClusterTestNamespace {
		t.Fatalf("unexpected WorkloadCluster RoleBinding subjects: %+v", parsedBinding.Subjects)
	}
}

const workloadClusterTestNamespace = "test-release-namespace"

func loadWorkloadClusterRoleTemplate(t *testing.T, path string) (clusterRole, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read WorkloadCluster RBAC template at %s: %v", path, err)
	}
	rendered := strings.ReplaceAll(string(raw), "{{ .Release.Namespace }}", workloadClusterTestNamespace)
	documents := strings.Split(helmTemplateDirectiveRE.ReplaceAllString(rendered, "template"), "---")
	if len(documents) != 2 {
		t.Fatalf("WorkloadCluster RBAC template at %s has %d documents, want 2", path, len(documents))
	}
	var role clusterRole
	if err := yaml.Unmarshal([]byte(documents[0]), &role); err != nil {
		t.Fatalf("failed to parse WorkloadCluster Role at %s: %v", path, err)
	}
	if role.Kind != "Role" {
		t.Fatalf("WorkloadCluster RBAC resource at %s has kind %q, want Role", path, role.Kind)
	}
	if role.Metadata.Namespace != workloadClusterTestNamespace {
		t.Fatalf("WorkloadCluster Role and RoleBinding at %s must be limited to the release namespace", path)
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
