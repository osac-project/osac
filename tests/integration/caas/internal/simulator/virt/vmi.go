// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubevirtv1 "kubevirt.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
)

const (
	computeInstanceIDLabel = "osac.openshift.io/compute-instance-id"
	computeInstanceUUID    = "osac.openshift.io/computeinstance-uuid"
	subnetUUIDLabel        = "osac.openshift.io/subnet-uuid"
	networkNamespace       = "osac-networking"
	tenantInterface        = "tenant"
)

// VirtualMachineReconciler synthesizes Running VMI status for AWX-created VMs.
type VirtualMachineReconciler struct {
	Client    client.Client
	APIReader client.Reader
}

// SetupWithManager watches VirtualMachine objects cluster-wide.
func (r *VirtualMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("virt-virtualmachine").
		For(&kubevirtv1.VirtualMachine{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 2}).
		Complete(r)
}

// Reconcile ensures a Running VMI with a tenant IPv4 address exists for the VM.
func (r *VirtualMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	vm := &kubevirtv1.VirtualMachine{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, vm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if vm.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, nil
	}

	address, err := r.overlayAddress(ctx, vm)
	if err != nil {
		return ctrl.Result{}, err
	}
	if address == "" {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	return ctrl.Result{}, r.ensureVMI(ctx, vm, address)
}

func (r *VirtualMachineReconciler) overlayAddress(ctx context.Context, vm *kubevirtv1.VirtualMachine) (string, error) {
	instanceID := vm.GetLabels()[computeInstanceIDLabel]
	if instanceID == "" {
		return "", nil
	}

	var instances osacv1.ComputeInstanceList
	if err := r.APIReader.List(ctx, &instances, client.MatchingLabels{computeInstanceUUID: instanceID}); err != nil {
		return "", err
	}
	if len(instances.Items) != 1 {
		return "", nil
	}

	attachments := instances.Items[0].Spec.NetworkAttachments
	if len(attachments) == 0 || attachments[0].SubnetRef == "" {
		return "", nil
	}

	var subnets osacv1.SubnetList
	if err := r.APIReader.List(ctx, &subnets, client.InNamespace(networkNamespace), client.MatchingLabels{
		subnetUUIDLabel: attachments[0].SubnetRef,
	}); err != nil {
		return "", err
	}
	if len(subnets.Items) != 1 {
		return "", nil
	}

	cidr := subnets.Items[0].Spec.IPv4CIDR
	if subnets.Items[0].Status.IPAM != nil && len(subnets.Items[0].Status.IPAM.OverlayIPv4CIDRs) > 0 {
		cidr = subnets.Items[0].Status.IPAM.OverlayIPv4CIDRs[0]
	}
	if cidr == "" {
		return "", nil
	}

	return hostAddress(cidr, 10)
}

func (r *VirtualMachineReconciler) ensureVMI(
	ctx context.Context,
	vm *kubevirtv1.VirtualMachine,
	address string,
) error {
	key := client.ObjectKey{Namespace: vm.Namespace, Name: vm.Name}
	vmi := &kubevirtv1.VirtualMachineInstance{}

	err := r.APIReader.Get(ctx, key, vmi)
	switch {
	case apierrors.IsNotFound(err):
		created := &kubevirtv1.VirtualMachineInstance{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: vm.Namespace,
				Name:      vm.Name,
				Labels:    vm.Labels,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: kubevirtv1.VirtualMachineGroupVersionKind.GroupVersion().String(),
					Kind:       kubevirtv1.VirtualMachineGroupVersionKind.Kind,
					Name:       vm.Name,
					UID:        vm.UID,
					Controller: new(true),
				}},
			},
		}
		if createErr := r.Client.Create(ctx, created); createErr != nil {
			return createErr
		}
		vmi = created
	case err != nil:
		return err
	}

	next := vmi.DeepCopy()
	next.Status.Phase = kubevirtv1.Running
	next.Status.Interfaces = []kubevirtv1.VirtualMachineInstanceNetworkInterface{{
		Name: tenantInterface,
		IP:   address,
		IPs:  []string{address},
	}}
	if next.Status.Conditions == nil {
		next.Status.Conditions = []kubevirtv1.VirtualMachineInstanceCondition{{
			Type:   kubevirtv1.VirtualMachineInstanceReady,
			Status: corev1.ConditionTrue,
		}}
	}

	if next.Status.Phase == vmi.Status.Phase &&
		len(next.Status.Interfaces) == len(vmi.Status.Interfaces) &&
		len(next.Status.Interfaces) == 1 &&
		next.Status.Interfaces[0].Name == vmi.Status.Interfaces[0].Name &&
		next.Status.Interfaces[0].IP == vmi.Status.Interfaces[0].IP {
		return nil
	}

	return r.Client.Status().Update(ctx, next)
}

func hostAddress(cidr string, offset uint64) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", fmt.Errorf("parse subnet CIDR %q: %w", cidr, err)
	}

	base := prefix.Addr()
	if !base.Is4() {
		return "", fmt.Errorf("subnet CIDR %q is not IPv4", cidr)
	}

	as4 := base.As4()
	value := uint64(as4[0])<<24 | uint64(as4[1])<<16 | uint64(as4[2])<<8 | uint64(as4[3])
	value += offset
	next := netip.AddrFrom4([4]byte{
		byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value),
	})
	if !prefix.Contains(next) {
		return "", fmt.Errorf("offset %d leaves CIDR %s", offset, cidr)
	}

	return next.String(), nil
}
