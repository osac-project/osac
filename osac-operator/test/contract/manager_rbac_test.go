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
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	logicalVolumeVerbs       = []string{"create", "delete", "get", "list", "watch"}
	storageClassROVerbs      = []string{"get", "list", "watch"}
	serviceWatchVerbs        = []string{"get", "list", "watch"}
	registryProbePodVerbs    = []string{"create", "delete", "get", "list", "watch"}
	registryProbeSecretVerbs = []string{"create", "delete", "get", "list", "update", "watch"}
)

// TestManagerRoleGrantsRegistryProbeLifecycle verifies that the kustomize
// ClusterRole lets the management registry probe create and remove its Pod and
// pull-secret copy.
func TestManagerRoleGrantsRegistryProbeLifecycle(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/config/rbac/role.yaml")
	role := loadClusterRoleFile(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "", []string{"pods"}, registryProbePodVerbs)
	assertClusterRoleRuleVerbs(t, role, rolePath, "", []string{"secrets"}, registryProbeSecretVerbs)
}

// TestManagerHelmClusterRoleGrantsRegistryProbeLifecycle verifies that the Helm
// ClusterRole grants the same registry probe permissions; without them a fresh
// Helm install cannot start CaaS provisioning.
func TestManagerHelmClusterRoleGrantsRegistryProbeLifecycle(t *testing.T) {
	rolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	role := loadHelmClusterRoleTemplate(t, rolePath)
	assertClusterRoleRuleVerbs(t, role, rolePath, "", []string{"pods"}, registryProbePodVerbs)
	assertClusterRoleRuleVerbs(t, role, rolePath, "", []string{"secrets"}, registryProbeSecretVerbs)
}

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
	clusterRolePath := filepath.Join(repoRoot(), "osac-operator/charts/operator/templates/clusterrole.yaml")
	for _, role := range []clusterRole{generatedRole, loadHelmClusterRoleTemplate(t, clusterRolePath)} {
		for _, rule := range role.Rules {
			if slices.Contains(rule.APIGroups, "osac.openshift.io") || slices.Contains(rule.APIGroups, "*") {
				for _, resource := range rule.Resources {
					if coversWorkloadCluster(resource) {
						t.Errorf("manager ClusterRole %q grants cluster-wide access via %q", role.Metadata.Name, resource)
					}
				}
			}
		}
	}

	role, binding, serviceAccount := renderWorkloadClusterRBAC(t)
	got := map[string]map[string]bool{}
	for _, rule := range role.Rules {
		if !slices.Equal(rule.APIGroups, []string{"osac.openshift.io"}) || len(rule.ResourceNames) != 0 {
			t.Fatalf("unexpected namespace Role scope: %+v", rule)
		}
		for _, resource := range rule.Resources {
			if got[resource] == nil {
				got[resource] = map[string]bool{}
			}
			maps.Copy(got[resource], toSet(rule.Verbs))
		}
	}
	want := map[string]map[string]bool{
		"workloadclusters":        toSet([]string{"get", "list", "update", "watch"}),
		"workloadclusters/status": toSet([]string{"patch"}),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected WorkloadCluster Role permissions: got %v, want %v", got, want)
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
		parsedBinding.Subjects[0].Name != serviceAccount ||
		parsedBinding.Subjects[0].Namespace != workloadClusterTestNamespace {
		t.Fatalf("unexpected WorkloadCluster RoleBinding subjects: %+v", parsedBinding.Subjects)
	}
}

const workloadClusterTestNamespace = "test-release-namespace"

func coversWorkloadCluster(resource string) bool {
	return resource == "*" || resource == "workloadclusters" ||
		strings.HasPrefix(resource, "workloadclusters/") || strings.HasPrefix(resource, "*/")
}

func renderWorkloadClusterRBAC(t *testing.T) (clusterRole, string, string) {
	t.Helper()
	const account = "custom-workloadcluster-operator"
	chart := filepath.Join(repoRoot(), "osac-operator/charts/operator")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		ctx, "helm", "template", "osac-operator", chart, "--namespace", workloadClusterTestNamespace,
		"--set", "serviceAccount.name="+account,
		"-s", "templates/workloadcluster-role.yaml", "-s", "templates/deployment.yaml")
	rendered, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render operator chart: %v\n%s", err, rendered)
	}
	var role clusterRole
	var binding, deploymentAccount string
	for _, document := range strings.Split(string(rendered), "---") {
		var resource clusterRole
		if err := yaml.Unmarshal([]byte(document), &resource); err != nil {
			t.Fatal(err)
		}
		switch resource.Kind {
		case "Role":
			role = resource
		case "RoleBinding":
			binding = document
		case "Deployment":
			deployment := parseRenderedDeployment(t, []byte(document))
			deploymentAccount = deployment.Spec.Template.Spec.ServiceAccountName
		}
	}
	if role.Metadata.Namespace != workloadClusterTestNamespace || deploymentAccount != account {
		t.Fatalf("unexpected Role namespace %q or Deployment service account %q", role.Metadata.Namespace, deploymentAccount)
	}
	return role, binding, deploymentAccount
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
