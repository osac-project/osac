// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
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
	tenantInterface        = "tenant"
)

// VirtualMachineReconciler synthesizes Running VMI status for AWX-created VMs.
type VirtualMachineReconciler struct {
	Client    client.Client
	APIReader client.Reader
	Namespace string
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

	runStrategy, err := vm.RunStrategy()
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read run strategy for VirtualMachine %s: %w", req.NamespacedName, err)
	}

	if runStrategy == kubevirtv1.RunStrategyHalted {
		if err := r.deleteOwnedVMI(ctx, vm); err != nil {
			return ctrl.Result{}, err
		}

		return ctrl.Result{}, r.updateVMReadiness(ctx, vm, corev1.ConditionFalse, "Halted")
	}

	address, err := r.overlayAddress(ctx, vm)
	if err != nil {
		return ctrl.Result{}, err
	}

	if address == "" {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	if err := r.ensureVMI(ctx, vm, address); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, r.updateVMReadiness(ctx, vm, corev1.ConditionTrue, "SimulatorReady")
}

func (r *VirtualMachineReconciler) overlayAddress(ctx context.Context, vm *kubevirtv1.VirtualMachine) (string, error) {
	instanceID := vm.GetLabels()[computeInstanceIDLabel]
	if instanceID == "" {
		return "", nil
	}

	var instances ComputeInstanceList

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

	var subnets SubnetList

	if err := r.APIReader.List(ctx, &subnets, client.InNamespace(r.Namespace), client.MatchingLabels{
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

	return overlayHostAddress(cidr)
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
		}
		if createErr := r.Client.Create(ctx, created); createErr != nil {
			return createErr
		}

		vmi = created
	case err != nil:
		return err
	}

	if !ownedByVirtualMachine(vmi, vm) {
		return fmt.Errorf("refusing to synthesize status for VMI %s: it is not controlled by VirtualMachine UID %s",
			key, vm.UID)
	}

	next := vmi.DeepCopy()
	next.Status.Phase = kubevirtv1.Running
	next.Status.Interfaces = []kubevirtv1.VirtualMachineInstanceNetworkInterface{{
		Name: tenantInterface,
		IP:   address,
		IPs:  []string{address},
	}}

	setVMIReadyCondition(&next.Status)

	if equality.Semantic.DeepEqual(next.Status, vmi.Status) {
		return nil
	}

	return r.Client.Status().Update(ctx, next)
}

// deleteOwnedVMI removes only the VMI synthesized for this VM, guarding against name reuse.
func (r *VirtualMachineReconciler) deleteOwnedVMI(ctx context.Context, vm *kubevirtv1.VirtualMachine) error {
	key := client.ObjectKey{Namespace: vm.Namespace, Name: vm.Name}
	vmi := &kubevirtv1.VirtualMachineInstance{}
	if err := r.APIReader.Get(ctx, key, vmi); err != nil {
		return client.IgnoreNotFound(err)
	}

	if !ownedByVirtualMachine(vmi, vm) {
		return nil
	}

	uid := vmi.UID

	return client.IgnoreNotFound(r.Client.Delete(ctx, vmi, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}))
}

// ownedByVirtualMachine verifies the controller owner UID before changing a VMI.
func ownedByVirtualMachine(vmi *kubevirtv1.VirtualMachineInstance, vm *kubevirtv1.VirtualMachine) bool {
	for _, owner := range vmi.OwnerReferences {
		if owner.Controller != nil && *owner.Controller &&
			owner.APIVersion == kubevirtv1.GroupVersion.String() &&
			owner.Kind == kubevirtv1.VirtualMachineGroupVersionKind.Kind &&
			owner.Name == vm.Name && owner.UID == vm.UID {
			return true
		}
	}

	return false
}

// updateVMReadiness mirrors the simulated VMI readiness onto the parent VM status.
func (r *VirtualMachineReconciler) updateVMReadiness(
	ctx context.Context,
	vm *kubevirtv1.VirtualMachine,
	conditionStatus corev1.ConditionStatus,
	reason string,
) error {
	next := vm.DeepCopy()
	next.Status.Ready = conditionStatus == corev1.ConditionTrue

	setVMReadinessCondition(&next.Status, conditionStatus, reason)

	if equality.Semantic.DeepEqual(next.Status, vm.Status) {
		return nil
	}

	return r.Client.Status().Update(ctx, next)
}

// setVMIReadyCondition marks the simulator's synthesized VMI ready without dropping other conditions.
func setVMIReadyCondition(status *kubevirtv1.VirtualMachineInstanceStatus) {
	for index := range status.Conditions {
		if status.Conditions[index].Type == kubevirtv1.VirtualMachineInstanceReady {
			status.Conditions[index].Status = corev1.ConditionTrue
			return
		}
	}

	status.Conditions = append(status.Conditions, kubevirtv1.VirtualMachineInstanceCondition{
		Type:   kubevirtv1.VirtualMachineInstanceReady,
		Status: corev1.ConditionTrue,
	})
}

// setVMReadinessCondition adds or updates KubeVirt's Ready condition when its status changes.
func setVMReadinessCondition(
	status *kubevirtv1.VirtualMachineStatus,
	conditionStatus corev1.ConditionStatus,
	reason string,
) {
	for index := range status.Conditions {
		condition := &status.Conditions[index]
		if condition.Type != kubevirtv1.VirtualMachineReady {
			continue
		}

		if condition.Status == conditionStatus {
			return
		}

		condition.Status = conditionStatus
		condition.Reason = reason
		condition.Message = ""
		condition.LastTransitionTime = metav1.Now()

		return
	}

	status.Conditions = append(status.Conditions, kubevirtv1.VirtualMachineCondition{
		Type:               kubevirtv1.VirtualMachineReady,
		Status:             conditionStatus,
		Reason:             reason,
		LastTransitionTime: metav1.Now(),
	})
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
		byte((value >> 24) & 0xff),
		byte((value >> 16) & 0xff),
		byte((value >> 8) & 0xff),
		byte(value & 0xff),
	})
	if !prefix.Contains(next) {
		return "", fmt.Errorf("offset %d leaves CIDR %s", offset, cidr)
	}

	return next.String(), nil
}

// overlayHostAddress keeps the preferred offset when it fits and falls back for small overlay ranges.
func overlayHostAddress(cidr string) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", fmt.Errorf("parse overlay CIDR %q: %w", cidr, err)
	}

	if !prefix.Addr().Is4() {
		return "", fmt.Errorf("overlay CIDR %q is not IPv4", cidr)
	}

	prefix = prefix.Masked()

	address, preferredErr := hostAddress(prefix.String(), 10)
	if preferredErr == nil {
		return address, nil
	}

	offset := uint64(2)
	if prefix.Bits() == 31 {
		offset = 1
	} else if prefix.Bits() == 32 {
		return "", fmt.Errorf("overlay CIDR %q has no host address separate from its gateway", cidr)
	}

	return hostAddress(prefix.String(), offset)
}
