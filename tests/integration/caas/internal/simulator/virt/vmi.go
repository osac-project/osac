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
	"k8s.io/apimachinery/pkg/labels"
	kubevirtv1 "kubevirt.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

// VirtualMachineReconciler synthesizes Running VMI status for AWX-created VMs.
type VirtualMachineReconciler struct {
	Client    client.Client
	APIReader client.Reader
}

// SetupWithManager watches VirtualMachines and their owned VMIs cluster-wide.
func (r *VirtualMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("virt-virtualmachine").
		For(&kubevirtv1.VirtualMachine{}).
		Owns(&kubevirtv1.VirtualMachineInstance{}).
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

	if runStrategy != kubevirtv1.RunStrategyAlways {
		return ctrl.Result{}, fmt.Errorf(
			"VirtualMachine %s uses unsupported run strategy %q", req.NamespacedName, runStrategy,
		)
	}

	networkName, address, err := r.overlayNetwork(ctx, vm)
	if err != nil {
		return ctrl.Result{}, err
	}

	if networkName == "" || address == "" {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	if err := r.ensureVMI(ctx, vm, networkName, address); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, r.updateVMReadiness(ctx, vm, corev1.ConditionTrue, "SimulatorReady")
}

func (r *VirtualMachineReconciler) overlayNetwork(
	ctx context.Context,
	vm *kubevirtv1.VirtualMachine,
) (string, string, error) {
	if vm.Spec.Template == nil {
		return "", "", fmt.Errorf("VirtualMachine %s has no instance template", client.ObjectKeyFromObject(vm))
	}

	networkName := tenantPodNetwork(&vm.Spec.Template.Spec)
	if networkName == "" {
		return "", "", nil
	}

	namespace := &corev1.Namespace{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: vm.Namespace}, namespace); err != nil {
		return "", "", fmt.Errorf("get namespace for VirtualMachine %s: %w", client.ObjectKeyFromObject(vm), err)
	}

	var cudns kube.CUDNList

	if err := r.APIReader.List(ctx, &cudns); err != nil {
		return "", "", fmt.Errorf("list ClusterUserDefinedNetworks for VirtualMachine %s: %w",
			client.ObjectKeyFromObject(vm), err)
	}

	var selected *kube.CUDN

	for index := range cudns.Items {
		cudn := &cudns.Items[index]
		if cudn.Spec.NamespaceSelector == nil {
			continue
		}

		selector, err := metav1.LabelSelectorAsSelector(cudn.Spec.NamespaceSelector)
		if err != nil {
			return "", "", fmt.Errorf("parse namespace selector for CUDN %s: %w", cudn.Name, err)
		}

		if selector.Matches(labels.Set(namespace.Labels)) {
			if selected != nil {
				return "", "", fmt.Errorf("multiple CUDNs select namespace %s", vm.Namespace)
			}

			selected = cudn
		}
	}

	if selected == nil {
		return networkName, "", nil
	}

	cudn := selected

	if cudn.Spec.Network.Transport != "EVPN" || cudn.Spec.Network.Layer2 == nil {
		return networkName, "", nil
	}

	address, found, err := cudnIPv4Address(cudn)
	if err != nil {
		return "", "", err
	}

	if !found {
		return networkName, "", nil
	}

	return networkName, address, nil
}

// cudnIPv4Address chooses an IPv4 address outside CUDN infrastructure and reserved ranges.
func cudnIPv4Address(cudn *kube.CUDN) (string, bool, error) {
	layer2 := cudn.Spec.Network.Layer2
	if layer2 == nil {
		return "", false, nil
	}

	excluded := make([]string, 0,
		len(layer2.DefaultGatewayIPs)+len(layer2.InfrastructureSubnets)+len(layer2.ReservedSubnets),
	)
	for _, address := range layer2.DefaultGatewayIPs {
		excluded = append(excluded, address+"/32")
	}

	excluded = append(excluded, layer2.InfrastructureSubnets...)
	excluded = append(excluded, layer2.ReservedSubnets...)

	for _, cidr := range layer2.Subnets {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil {
			return "", false, fmt.Errorf("parse subnet %q from CUDN %s: %w", cidr, cudn.Name, err)
		}

		if !prefix.Addr().Is4() {
			continue
		}

		address, err := overlayHostAddress(prefix.String(), excluded)
		if err != nil {
			return "", false, fmt.Errorf("select address from CUDN %s: %w", cudn.Name, err)
		}

		return address, true, nil
	}

	return "", false, nil
}

// tenantPodNetwork finds a VM native pod network with an attached binding interface.
func tenantPodNetwork(spec *kubevirtv1.VirtualMachineInstanceSpec) string {
	for _, iface := range spec.Domain.Devices.Interfaces {
		if iface.Bridge == nil && iface.Binding == nil {
			continue
		}

		for _, network := range spec.Networks {
			if network.Name == iface.Name && network.Pod != nil {
				return network.Name
			}
		}
	}

	return ""
}

func (r *VirtualMachineReconciler) ensureVMI(
	ctx context.Context,
	vm *kubevirtv1.VirtualMachine,
	networkName string,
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
			Spec:      *vm.Spec.Template.Spec.DeepCopy(),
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
	next.Spec = *vm.Spec.Template.Spec.DeepCopy()
	next.Status.Phase = kubevirtv1.Running
	next.Status.Interfaces = []kubevirtv1.VirtualMachineInstanceNetworkInterface{{
		Name: networkName,
		IP:   address,
		IPs:  []string{address},
	}}

	setVMIReadyCondition(&next.Status)

	if equality.Semantic.DeepEqual(next.Spec, vmi.Spec) && equality.Semantic.DeepEqual(next.Status, vmi.Status) {
		return nil
	}

	return r.Client.Update(ctx, next)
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

// overlayHostAddress selects a stable address outside CUDN infrastructure and reserved ranges.
func overlayHostAddress(cidr string, excludedCIDRs []string) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", fmt.Errorf("parse overlay CIDR %q: %w", cidr, err)
	}

	if !prefix.Addr().Is4() {
		return "", fmt.Errorf("overlay CIDR %q is not IPv4", cidr)
	}

	prefix = prefix.Masked()
	if prefix.Bits() > 29 {
		return "", fmt.Errorf("overlay CIDR %q has no VM address range after network infrastructure", cidr)
	}

	excluded := make([]netip.Prefix, 0, len(excludedCIDRs)+2)
	for _, value := range excludedCIDRs {
		reserved, err := netip.ParsePrefix(value)
		if err != nil {
			return "", fmt.Errorf("parse excluded CUDN range %q: %w", value, err)
		}

		if reserved.Addr().Is4() {
			excluded = append(excluded, reserved.Masked())
		}
	}

	base := prefix.Addr().As4()
	baseValue := uint64(base[0])<<24 | uint64(base[1])<<16 | uint64(base[2])<<8 | uint64(base[3])

	preferredAddress, preferredErr := hostAddress(prefix.String(), 10)
	if preferredErr == nil {
		preferred, _ := netip.ParseAddr(preferredAddress)
		preferredValue := ipv4PrefixValue(netip.PrefixFrom(preferred, 32))
		if !ipv4AddressExcluded(preferredValue, prefix, excluded) {
			return preferredAddress, nil
		}
	}

	last := ipv4PrefixLast(prefix)
	for candidate := baseValue + 3; candidate < last; {
		if end, blocked := excludedIPv4End(candidate, excluded); blocked {
			candidate = end + 1
			continue
		}

		return ipv4Address(candidate).String(), nil
	}

	return "", fmt.Errorf("overlay CIDR %q has no unreserved VM host address", cidr)
}

// ipv4Address converts the integer form of an IPv4 address to netip form.
func ipv4Address(value uint64) netip.Addr {
	return netip.AddrFrom4([4]byte{
		byte((value >> 24) & 0xff),
		byte((value >> 16) & 0xff),
		byte((value >> 8) & 0xff),
		byte(value & 0xff),
	})
}

// ipv4PrefixLast returns the largest IPv4 address contained by prefix.
func ipv4PrefixLast(prefix netip.Prefix) uint64 {
	base := prefix.Addr().As4()
	baseValue := uint64(base[0])<<24 | uint64(base[1])<<16 | uint64(base[2])<<8 | uint64(base[3])
	hostBits := 32 - prefix.Bits()
	return baseValue | (uint64(1)<<hostBits - 1)
}

// ipv4AddressExcluded reports whether value is a network edge or reserved address.
func ipv4AddressExcluded(value uint64, network netip.Prefix, excluded []netip.Prefix) bool {
	if value <= ipv4PrefixValue(network) || value >= ipv4PrefixLast(network) {
		return true
	}

	_, blocked := excludedIPv4End(value, excluded)

	return blocked
}

// ipv4PrefixValue returns the integer form of prefix's base address.
func ipv4PrefixValue(prefix netip.Prefix) uint64 {
	address := prefix.Addr().As4()
	return uint64(address[0])<<24 | uint64(address[1])<<16 | uint64(address[2])<<8 | uint64(address[3])
}

// excludedIPv4End returns the end of the exclusion containing value, if any.
func excludedIPv4End(value uint64, excluded []netip.Prefix) (uint64, bool) {
	address := ipv4Address(value)
	for _, prefix := range excluded {
		if !prefix.Contains(address) {
			continue
		}

		return ipv4PrefixLast(prefix), true
	}

	return 0, false
}
