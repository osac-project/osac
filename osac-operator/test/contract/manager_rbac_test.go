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
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/util/sets"
)

var (
	logicalVolumeVerbs = []string{"create", "delete", "get", "list", "watch"}
	serviceWatchVerbs  = []string{"get", "list", "watch"}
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

func TestManagerVMDiskPermissions(t *testing.T) {
	root := filepath.Join(repoRoot(), "osac-operator")
	roles := map[string]clusterRole{
		"generated": loadClusterRoleFile(t, filepath.Join(root, "config/rbac/role.yaml")),
	}
	for mode, values := range map[string][]string{
		"helm-local":  nil,
		"helm-remote": {"--set", "remoteClusterKubeconfig=/etc/osac/kubeconfig,remoteClusterKubeconfigSecretName=remote"},
	} {
		args := []string{"template", "operator", filepath.Join(root, "charts/operator"), "-s", "templates/clusterrole.yaml"}
		out, err := exec.Command("helm", append(args, values...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: helm template: %v\n%s", mode, err, out)
		}
		var role clusterRole
		if err := yaml.Unmarshal(out, &role); err != nil {
			t.Fatal(err)
		}
		roles[mode] = role
	}
	manage := sets.New("get", "list", "watch", "create", "update", "patch", "delete")
	for name, role := range roles {
		for _, tc := range []struct {
			group, resource string
			want            sets.Set[string]
		}{
			{"cdi.kubevirt.io", "datavolumes", manage},
			{"", "persistentvolumeclaims", sets.New("get", "list", "watch")},
			{"storage.k8s.io", "storageclasses", sets.New("get", "list", "watch")},
		} {
			t.Run(name+"/"+tc.resource, func(t *testing.T) {
				allVerbs := sets.New[string]()
				unrestrictedVerbs := sets.New[string]()
				for _, rule := range role.Rules {
					if (slices.Contains(rule.APIGroups, tc.group) || slices.Contains(rule.APIGroups, "*")) &&
						(slices.Contains(rule.Resources, tc.resource) || slices.Contains(rule.Resources, "*")) {
						allVerbs.Insert(rule.Verbs...)
						if len(rule.ResourceNames) == 0 {
							unrestrictedVerbs.Insert(rule.Verbs...)
						}
					}
				}
				if missing := tc.want.Difference(unrestrictedVerbs); len(missing) > 0 {
					t.Errorf("missing verbs for unrestricted resource names: %v", sets.List(missing))
				}
				if extra := allVerbs.Difference(tc.want); len(extra) > 0 {
					t.Errorf("unexpected verbs: %v", sets.List(extra))
				}
			})
		}
	}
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
