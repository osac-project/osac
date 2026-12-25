/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package inventory

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func unstructuredObject(kind Kind, annotations map[string]string) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "osac.openshift.io/v1alpha1",
		"kind":       string(kind),
		"metadata": map[string]any{
			"name":      "example",
			"namespace": "example-ns",
			"uid":       "uid-1",
		},
	}}
	object.SetAnnotations(annotations)
	return object
}

// The verified hosting identity the operator records in status must survive
// normalization, and a resource without it must publish no ACM claim. The
// standalone scope fields stay populated either way.
func TestTargetPlacement(t *testing.T) {
	for _, tc := range []struct {
		kind      Kind
		ref, name string
	}{
		{KindComputeInstances, "virtualMachineReference", "kubeVirtVirtualMachineName"},
		{KindClusterOrders, "clusterReference", "hostedClusterName"},
	} {
		cr := unstructuredObject(tc.kind, map[string]string{TenantAnnotation: "tenant"})
		ref := map[string]any{tc.name: "guest", "namespace": "ns", "resourceUID": "target-uid", "targetObservedAt": int64(100)}
		cr.Object["status"] = map[string]any{tc.ref: ref}
		for _, id := range []string{"host-a", "host-b", ""} {
			ref["hostingClusterID"] = id
			o, ok := toObject(tc.kind, cr)
			if !ok {
				t.Fatal("lost standalone scope")
			}
			got := BuildSnapshot([]Object{o}).Ownerships()
			if id == "" {
				if len(got) != 0 {
					t.Fatal("unplaced resource published")
				}
			} else if len(got) != 1 || got[0].Key.ClusterID != id || got[0].ResourceUID != "target-uid" || !got[0].Fresh(159) || got[0].Fresh(160) {
				t.Fatalf("wrong hosting identity: %+v", got)
			}
		}
	}
}

// A terminating CR still feeds the standalone scope, but its ACM placement is
// withdrawn: the ownership list must stay empty.
func TestTerminatingScope(t *testing.T) {
	cr := unstructuredObject(KindComputeInstances, map[string]string{TenantAnnotation: "tenant"})
	cr.Object["metadata"].(map[string]any)["deletionTimestamp"] = "2026-10-02T00:00:00Z"
	cr.Object["status"] = map[string]any{"virtualMachineReference": map[string]any{
		"namespace": "ns", "kubeVirtVirtualMachineName": "guest", "hostingClusterID": "host", "resourceUID": "vm", "targetObservedAt": int64(100),
	}}
	o, ok := toObject(KindComputeInstances, cr)
	if !ok || o.VMName != "guest" || len(BuildSnapshot([]Object{o}).Ownerships()) != 0 {
		t.Fatal("termination must withdraw ACM claims without removing standalone scope")
	}
}

func TestToObject(t *testing.T) {
	t.Run("cluster order", func(t *testing.T) {
		object := unstructuredObject(KindClusterOrders, map[string]string{
			TenantAnnotation: "acme", ProjectAnnotation: "team-a",
		})
		object.Object["status"] = map[string]any{"clusterReference": map[string]any{
			"hostedClusterName": "acme-1", "namespace": "acme-cp-1",
		}}
		got, ok := toObject(KindClusterOrders, object)
		if !ok {
			t.Fatal("expected the object to be recognized")
		}
		if got.Tenant != "acme" || got.Project != "team-a" || !got.HasProject {
			t.Errorf("unexpected attribution: %+v", got)
		}
		if got.HostedCluster != "acme-1" || got.HostedNamespace != "acme-cp-1" {
			t.Errorf("unexpected cluster reference: %+v", got)
		}
	})
	t.Run("cluster order without a reference is skipped", func(t *testing.T) {
		object := unstructuredObject(KindClusterOrders, map[string]string{TenantAnnotation: "acme"})
		if _, ok := toObject(KindClusterOrders, object); ok {
			t.Fatal("an order without a cluster reference must be skipped")
		}
	})
	t.Run("compute instance uses the virtual machine reference", func(t *testing.T) {
		object := unstructuredObject(KindComputeInstances, map[string]string{
			TenantAnnotation: "acme", ProjectAnnotation: "",
		})
		object.Object["status"] = map[string]any{
			"virtualMachineReference": map[string]any{
				"namespace": "vnet-ns", "kubeVirtVirtualMachineName": "vm-1",
			},
			"tenantReference": map[string]any{"namespace": "tenant-ns"},
		}
		got, ok := toObject(KindComputeInstances, object)
		if !ok {
			t.Fatal("expected the object to be recognized")
		}
		if got.VMNamespace != "vnet-ns" || got.VMName != "vm-1" {
			t.Errorf("unexpected vm reference: %+v", got)
		}
		if got.TenantNamespace != "tenant-ns" {
			t.Errorf("unexpected tenant namespace: %q", got.TenantNamespace)
		}
		if !got.HasProject || got.Project != "" {
			t.Errorf("an empty annotation must be the default project: %+v", got)
		}
	})
	t.Run("compute instance without a vm is skipped", func(t *testing.T) {
		object := unstructuredObject(KindComputeInstances, map[string]string{TenantAnnotation: "acme"})
		if _, ok := toObject(KindComputeInstances, object); ok {
			t.Fatal("an instance without a virtual machine must be skipped")
		}
	})
	t.Run("volume name is the pvc name", func(t *testing.T) {
		object := unstructuredObject(KindVolumes, map[string]string{TenantAnnotation: "acme"})
		got, ok := toObject(KindVolumes, object)
		if !ok {
			t.Fatal("expected the object to be recognized")
		}
		if got.Name != "example" || got.Namespace != "example-ns" {
			t.Errorf("unexpected volume: %+v", got)
		}
	})
	t.Run("missing tenant is skipped", func(t *testing.T) {
		object := unstructuredObject(KindVolumes, map[string]string{ProjectAnnotation: "team-a"})
		if _, ok := toObject(KindVolumes, object); ok {
			t.Fatal("a resource without a tenant annotation must be skipped")
		}
	})
}
