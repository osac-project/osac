package controller

import (
	"context"
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func identityClient(t *testing.T) *fake.ClientBuilder {
	t.Helper()
	s := runtime.NewScheme()
	if err := kubevirtv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := hypershiftv1beta1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s)
}

const hostingID = "113884ee-06d4-4e2e-8088-1ad01cebb324"

func clusterVersion(id string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.openshift.io/v1", "kind": "ClusterVersion",
		"metadata": map[string]any{"name": "version"},
		"spec":     map[string]any{"clusterID": id},
	}}
}

func TestComputeInstanceLiveObservation(t *testing.T) {
	t.Setenv("OSAC_OBSERVABILITY_BACKEND", "acm")
	instance := &v1alpha1.ComputeInstance{}
	instance.Name = "instance"
	instance.EnsureVirtualMachineReference()
	vm := &kubevirtv1.VirtualMachine{}
	vm.Namespace, vm.Name, vm.UID = "tenant", "vm", "original"
	vm.Labels = map[string]string{osacComputeInstanceNameLabel: instance.Name}
	cache := identityClient(t).WithObjects(vm).Build()
	r := &ComputeInstanceReconciler{}
	cached, err := r.findKubeVirtVMs(t.Context(), cache, instance, vm.Namespace)
	if err != nil || cached == nil {
		t.Fatalf("cached VM missing: %v", err)
	}
	replaced := vm.DeepCopy()
	replaced.UID = "replacement"
	reassigned := vm.DeepCopy()
	reassigned.Labels[osacComputeInstanceNameLabel] = "other"
	for _, tc := range []struct {
		name string
		live *kubevirtv1.VirtualMachine
	}{
		{"gone", nil},
		{"replaced", replaced},
		{"reassigned", reassigned},
		{"unchanged", vm},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := identityClient(t).WithObjects(clusterVersion(hostingID))
			if tc.live != nil {
				b.WithObjects(tc.live)
			}
			reader := b.Build()
			ref := instance.Status.VirtualMachineReference
			ref.HostingClusterID, ref.ResourceUID, ref.TargetObservedAt = hostingID, "original", 100
			updateVMIdentity(t.Context(), reader, instance, cached, 130)
			if tc.live != vm {
				if ref.TargetObservedAt != 0 || ref.HostingClusterID != "" || ref.ResourceUID != "" {
					t.Fatalf("stale VM retained attribution: %+v", ref)
				}
				return
			}
			if ref.TargetObservedAt != 130 || ref.HostingClusterID != hostingID || ref.ResourceUID != "original" {
				t.Fatalf("live VM failed to renew: %+v", ref)
			}
			updateVMIdentity(t.Context(), reader, instance, cached, 131)
			if ref.TargetObservedAt != 130 {
				t.Fatalf("self-write advanced observation to %d", ref.TargetObservedAt)
			}
		})
	}
}

func TestHostedObservation(t *testing.T) {
	order := &v1alpha1.ClusterOrder{}
	order.Name = "order"
	order.EnsureClusterReference()
	hc := &hypershiftv1beta1.HostedCluster{}
	hc.Namespace, hc.Name, hc.UID = "tenant", "cluster", "actual-hc"
	hc.Labels = map[string]string{osacClusterOrderNameLabel: order.Name}
	r := ClusterOrderReconciler{Client: identityClient(t).WithObjects(hc, clusterVersion(hostingID)).Build()}
	cached, err := r.findHostedCluster(t.Context(), order, hc.Namespace)
	if err != nil || cached == nil {
		t.Fatalf("cached HostedCluster missing: %v", err)
	}
	ref := order.Status.ClusterReference
	t.Setenv("OSAC_OBSERVABILITY_BACKEND", "")
	if result := r.recordHostingIdentity(t.Context(), order, hc, 100); result.RequeueAfter != 0 || ref.ResourceUID != "" {
		t.Fatal("standalone recorded hosted cluster placement")
	}
	t.Setenv("OSAC_OBSERVABILITY_BACKEND", "acm")
	r.apiReader = identityClient(t).WithObjects(hc, clusterVersion(hostingID)).Build()
	r.recordHostingIdentity(t.Context(), order, hc, 100)
	if ref.TargetObservedAt != 100 || ref.ResourceUID != "actual-hc" {
		t.Fatalf("missing observation: %+v", ref)
	}
	r.apiReader = identityClient(t).WithObjects(clusterVersion(hostingID)).Build()
	r.recordHostingIdentity(t.Context(), order, cached, 120)
	if ref.TargetObservedAt != 0 || ref.HostingClusterID != "" || ref.ResourceUID != "" {
		t.Fatalf("stale HostedCluster retained attribution: %+v", ref)
	}
	r.apiReader = identityClient(t).WithObjects(hc).Build()
	r.recordHostingIdentity(t.Context(), order, hc, 120)
	if ref.TargetObservedAt != 0 || ref.HostingClusterID != "" {
		t.Fatalf("failed target renewed identity: %+v", ref)
	}
}

func TestHostingClusterID(t *testing.T) {
	instance := &v1alpha1.ComputeInstance{}
	instance.EnsureVirtualMachineReference()
	vm := &kubevirtv1.VirtualMachine{}
	instance.Name = "instance"
	vm.Namespace, vm.Name, vm.UID = "tenant", "vm", "actual-vm"
	vm.Labels = map[string]string{osacComputeInstanceNameLabel: instance.Name}
	ref := instance.Status.VirtualMachineReference
	t.Setenv("OSAC_OBSERVABILITY_BACKEND", "")
	if result := updateVMIdentity(t.Context(), nil, instance, vm, 100); result.RequeueAfter != 0 || ref.ResourceUID != "" {
		t.Fatal("standalone enabled placement")
	}
	t.Setenv("OSAC_OBSERVABILITY_BACKEND", "acm")
	for _, id := range []string{"113884ee-06d4-4e2e-8088-1ad01cebb324", "213884ee-06d4-4e2e-8088-1ad01cebb324", "", "invalid"} {
		b := identityClient(t).WithObjects(vm)
		if id != "" {
			b.WithObjects(clusterVersion(id))
		}
		want := id
		if id == "invalid" {
			want = ""
		}
		updateVMIdentity(context.Background(), b.Build(), instance, vm, 100)
		if (ref.TargetObservedAt > 0) != (want != "") {
			t.Errorf("unexpected observation time %d for %q", ref.TargetObservedAt, id)
		}
		if got := ref.HostingClusterID; got != want {
			t.Errorf("got %q want %q", got, want)
		}
		if ref.ResourceUID != string(vm.UID) {
			t.Fatal("missing VM incarnation")
		}
	}
	updateVMIdentity(context.Background(), nil, instance, nil, 101)
	if ref.ResourceUID != "" || ref.HostingClusterID != "" {
		t.Fatal("deleted VM retained its identity")
	}
}
