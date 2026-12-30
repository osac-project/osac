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

package networktask

import (
	"reflect"
	"testing"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestKubernetesTasksIncludeStandaloneExternalIP(t *testing.T) {
	want := map[string]bool{
		CreateVirtualNetwork: true, DeleteVirtualNetwork: true,
		CreateSubnet: true, DeleteSubnet: true,
		CreateSecurityGroup: true, DeleteSecurityGroup: true,
		ApplyNetworkAttachment: true, DeleteNetworkAttachment: true,
		CreateExternalIPPool: true, DeleteExternalIPPool: true,
		CreateExternalIP: true, DeleteExternalIP: true,
		AttachExternalIP: true, DetachExternalIP: true,
	}
	if !reflect.DeepEqual(KubernetesTasks, want) {
		t.Fatalf("KubernetesTasks = %v, want %v", KubernetesTasks, want)
	}
	for _, task := range []string{
		CreateExternalIPPool, DeleteExternalIPPool,
		CreateExternalIP, DeleteExternalIP,
		AttachExternalIP, DetachExternalIP,
	} {
		if err := ValidateTask(task, v1alpha1.NetworkJobManagerKubernetes); err != nil {
			t.Errorf("ValidateTask(%q, kubernetes): %v", task, err)
		}
	}
}

func TestFabricTasksUnchanged(t *testing.T) {
	want := map[string]bool{
		CreateVirtualNetwork: true, DeleteVirtualNetwork: true,
		CreateSubnet: true, DeleteSubnet: true,
		CreateSecurityGroup: true, DeleteSecurityGroup: true,
		ApplyNetworkAttachment: true, DeleteNetworkAttachment: true,
		QueryDHCPLease:       true,
		CreateExternalIPPool: true, DeleteExternalIPPool: true,
		CreateExternalIP: true, DeleteExternalIP: true,
		AttachExternalIP: true, DetachExternalIP: true,
		CreateNATGateway: true, DeleteNATGateway: true,
		CreateFabricDomain: true, DeleteFabricDomain: true,
	}
	if !reflect.DeepEqual(FabricTasks, want) {
		t.Fatalf("FabricTasks = %v, want %v", FabricTasks, want)
	}
}
