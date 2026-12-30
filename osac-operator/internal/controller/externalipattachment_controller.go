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

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

// ExternalIPAttachmentReconciler runs the Fabric attach_external_ip and
// detach_external_ip tasks (contract §4.10). It builds the destination from
// the target workload (VMaaS, BMaaS and CaaS designs, ExternalIPAttachment
// target), stores it in the task input and records it in status.destination.
// It adds no finalizer to the target and never deletes itself.
type ExternalIPAttachmentReconciler struct {
	Client              client.Client
	Engine              *networktask.Engine
	NetworkingNamespace string
}

// Reconcile advances the attach or detach of an ExternalIPAttachment.
func (r *ExternalIPAttachmentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return reconcileNetworkResource(ctx, r.Client, r.Engine, req.NamespacedName, networkingHandlers[*v1alpha1.ExternalIPAttachment]{
		kind:      kindExternalIPAttachment,
		finalizer: osacExternalIPAttachmentFinalizer,
		newObject: func() *v1alpha1.ExternalIPAttachment { return &v1alpha1.ExternalIPAttachment{} },
		status:    func(o *v1alpha1.ExternalIPAttachment) any { return &o.Status },
		create:    r.create,
		remove:    r.remove,
		stateTransition: func(o *v1alpha1.ExternalIPAttachment, before, after networkFeedbackState) {
			stampTransition(o, &o.Status.StateTransitionTime, before, after)
		},
	})
}

// attachmentTarget is what the destination comes from.
type attachmentTarget struct {
	// found is false while the target CR does not exist.
	found    bool
	deleting bool
	// destination has an empty address while the endpoint is not ready.
	destination v1alpha1.ExternalIPAttachmentDestination
	// blockedMessage explains a known endpoint validation failure while the
	// target remains non-actionable. Keep the generic wait for ordinary
	// not-yet-ready targets.
	blockedMessage string
}

func (r *ExternalIPAttachmentReconciler) create(ctx context.Context, eipa *v1alpha1.ExternalIPAttachment) (ctrl.Result, error) {
	if !r.Engine.ProvisioningEnabled() {
		networktask.SetFailed(eipa, networktask.MessageNetworkingDisabled)
		return ctrl.Result{}, nil
	}
	var target attachmentTarget
	var err error
	if eipa.Status.TaskInput != nil {
		target, err = r.resolveTargetPresence(ctx, eipa)
	} else {
		target, err = r.resolveTarget(ctx, eipa)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	var eip *v1alpha1.ExternalIP
	var protocolPorts []any
	if eipa.Status.TaskInput == nil {
		eip, err = findExternalIP(ctx, r.Client, eipa.Namespace, eipa.Spec.ExternalIP)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !allocated(eip) {
			networktask.SetProgressing(eipa, msgWaitingForAllocation(eipa.Spec.ExternalIP))
			return waitResult(), nil
		}
		if !target.found || target.deleting || target.destination.Address == "" {
			message := msgWaitingForEndpoint
			if target.blockedMessage != "" {
				message = target.blockedMessage
			}
			networktask.SetProgressing(eipa, message)
			return waitResult(), nil
		}
		copyExternalIPManagers(eipa, eip.Status.NetworkManagers)
		if externalIPManager(eipa) == v1alpha1.NetworkJobManagerKubernetes {
			nc, err := readyNetworkClass(ctx, r.Client, eipa.Namespace, r.Engine.ProvisioningEnabled())
			if err != nil {
				return ctrl.Result{}, err
			}
			if nc == nil {
				networktask.SetProgressing(eipa, msgWaitingForNetworkClass)
				return waitResult(), nil
			}
			protocolPorts, err = externalIPProtocolPortsVars(nc.Spec.ExternalIPProtocolPorts)
			if err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	destination := target.destination
	input, store, err := inputOf(eipa, func() (map[string]any, error) {
		var resourceFields []string
		if externalIPManager(eipa) == v1alpha1.NetworkJobManagerKubernetes {
			resourceFields = []string{"externalIP", "computeInstance", "cluster", "baremetalInstance", "targetEndpoint"}
		}
		resource, err := networktask.Snapshot(eipa, kindExternalIPAttachment, eipa.Spec, resourceFields...)
		if err != nil {
			return nil, err
		}
		input := networktask.NewInput(eipa, kindExternalIPAttachment, resource)
		input["external_ip"] = map[string]any{"id": eipa.Spec.ExternalIP, fieldAddress: eip.Status.Address}
		input["destination"] = destinationVars(destination)
		if protocolPorts != nil {
			input["external_ip_protocol_ports"] = protocolPorts
		}
		return input, nil
	}, func() { eipa.Status.Destination = destination.DeepCopy() })
	if err != nil {
		return ctrl.Result{}, err
	}
	req := externalIPTaskRequest(eipa, kindExternalIPAttachment, networktask.AttachExternalIP, input)
	req.BeforeLaunch = store
	req.TargetDeleting = !target.found || target.deleting
	out, err := r.Engine.Run(ctx, eipa, req)
	if err != nil {
		return ctrl.Result{}, err
	}
	if out.Succeeded() {
		if eipa.Spec.ComputeInstance != nil {
			address, err := externalIPAddressFromTaskInput(input)
			if err != nil {
				return ctrl.Result{}, fmt.Errorf("ExternalIPAttachment %s: %w", eipa.Name, err)
			}
			if err := r.syncComputeInstanceExternalIPAddress(ctx, eipa, "", address); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to set ComputeInstance external IP address: %w", err)
			}
		}
		networktask.SetSucceeded(eipa)
		return ctrl.Result{}, nil
	}
	if out.Blocked {
		networktask.SetProgressing(eipa, msgWaitingForEndpoint)
		return waitResult(), nil
	}
	reportOutcome(eipa, out)
	return outcomeResult(out), nil
}

func (r *ExternalIPAttachmentReconciler) resolveTargetPresence(
	ctx context.Context, eipa *v1alpha1.ExternalIPAttachment,
) (attachmentTarget, error) {
	spec := eipa.Spec
	switch {
	case spec.ComputeInstance != nil:
		obj, err := r.findTargetObject(ctx, eipa, &v1alpha1.ComputeInstanceList{}, kindComputeInstance, *spec.ComputeInstance)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		return attachmentTarget{found: true, deleting: obj.(*v1alpha1.ComputeInstance).DeletionTimestamp != nil}, nil
	case spec.BaremetalInstance != nil:
		obj, err := r.findTargetObject(ctx, eipa, &bmfov1alpha1.BareMetalInstanceList{}, kindBareMetalInstance, *spec.BaremetalInstance)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		return attachmentTarget{found: true, deleting: obj.(*bmfov1alpha1.BareMetalInstance).DeletionTimestamp != nil}, nil
	case spec.Cluster != nil:
		obj, err := r.findTargetObject(ctx, eipa, &v1alpha1.ClusterOrderList{}, kindClusterOrder, *spec.Cluster)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		return attachmentTarget{found: true, deleting: obj.(*v1alpha1.ClusterOrder).DeletionTimestamp != nil}, nil
	default:
		return attachmentTarget{}, fmt.Errorf("ExternalIPAttachment %s has no target", eipa.Name)
	}
}

// findTargetObject returns the target workload of an attachment when it is in
// the attachment's namespace and carries the attachment's tenant annotation.
// Every other target is reported as absent, exactly like an unknown API ID, so
// the attachment never resolves or updates another tenant's workload.
func (r *ExternalIPAttachmentReconciler) findTargetObject(
	ctx context.Context,
	eipa *v1alpha1.ExternalIPAttachment,
	list client.ObjectList,
	kind string,
	id string,
) (client.Object, error) {
	namespace := eipa.GetNamespace()
	tenant := eipa.GetAnnotations()[networktask.TenantAnnotation]
	if namespace == "" || tenant == "" {
		return nil, nil
	}
	obj, err := findByID(ctx, r.Client, list, namespace, kind, id)
	if obj == nil || err != nil {
		return nil, err
	}
	if obj.GetAnnotations()[networktask.TenantAnnotation] != tenant {
		return nil, nil
	}
	return obj, nil
}

// destinationVars is the snake_case destination of the task input.
func destinationVars(d v1alpha1.ExternalIPAttachmentDestination) map[string]any {
	domain := map[string]any{"type": string(d.RoutingDomain.Type)}
	if d.RoutingDomain.Type == v1alpha1.RoutingDomainTenantVirtualNetwork {
		domain["virtual_network_id"] = d.RoutingDomain.VirtualNetworkID
		domain["subnet_id"] = d.RoutingDomain.SubnetID
	}
	return map[string]any{fieldAddress: d.Address, "routing_domain": domain}
}

// resolveTarget reads the target workload and builds the destination.
func (r *ExternalIPAttachmentReconciler) resolveTarget(ctx context.Context, eipa *v1alpha1.ExternalIPAttachment) (attachmentTarget, error) {
	spec := eipa.Spec
	switch {
	case spec.ComputeInstance != nil:
		obj, err := r.findTargetObject(ctx, eipa, &v1alpha1.ComputeInstanceList{}, kindComputeInstance, *spec.ComputeInstance)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		ci := obj.(*v1alpha1.ComputeInstance)
		target := attachmentTarget{found: true, deleting: ci.DeletionTimestamp != nil}
		if len(ci.Status.ComputeNetworkAttachmentStatuses) == 0 || len(ci.Spec.NetworkAttachments) == 0 {
			return target, nil
		}
		return r.tenantDestination(ctx, eipa.Namespace, target,
			ci.Status.ComputeNetworkAttachmentStatuses[0].IPAddress, ci.Spec.NetworkAttachments[0].SubnetRef)
	case spec.BaremetalInstance != nil:
		obj, err := r.findTargetObject(ctx, eipa, &bmfov1alpha1.BareMetalInstanceList{}, kindBareMetalInstance, *spec.BaremetalInstance)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		bmi := obj.(*bmfov1alpha1.BareMetalInstance)
		target := attachmentTarget{found: true, deleting: bmi.DeletionTimestamp != nil}
		if len(bmi.Status.NetworkAttachmentStatuses) == 0 || len(bmi.Spec.NetworkAttachments) == 0 {
			return target, nil
		}
		return r.tenantDestination(ctx, eipa.Namespace, target,
			bmi.Status.NetworkAttachmentStatuses[0].IPAddress, bmi.Spec.NetworkAttachments[0].SubnetRef)
	case spec.Cluster != nil:
		obj, err := r.findTargetObject(ctx, eipa, &v1alpha1.ClusterOrderList{}, kindClusterOrder, *spec.Cluster)
		if obj == nil || err != nil {
			return attachmentTarget{}, err
		}
		co := obj.(*v1alpha1.ClusterOrder)
		target := attachmentTarget{found: true, deleting: co.DeletionTimestamp != nil}
		if spec.TargetEndpoint == nil {
			return target, nil
		}
		switch *spec.TargetEndpoint {
		case v1alpha1.ExternalIPAttachmentTargetEndpointAPI:
			target.destination = v1alpha1.ExternalIPAttachmentDestination{
				Address:       co.Status.ApiEndpoint,
				RoutingDomain: v1alpha1.ExternalIPAttachmentRoutingDomain{Type: v1alpha1.RoutingDomainProviderManagement},
			}
			return target, nil
		case v1alpha1.ExternalIPAttachmentTargetEndpointIngress:
			if co.Spec.NetworkAttachment == nil {
				return target, nil
			}
			// Fulfillment reserves the guest MetalLB address in the immutable
			// ClusterOrder spec. Treat it as the expected destination, but wait for
			// status.ingressEndpoint to match before starting a new attachment; the
			// separate bootstrap DNS path may proceed before a guest node exists.
			return r.clusterIngressDestination(ctx, eipa, co, target)
		}
		return target, nil
	}
	return attachmentTarget{}, fmt.Errorf("ExternalIPAttachment %s has no target", eipa.Name)
}

// clusterIngressDestination resolves the ClusterOrder's tenant subnet for an
// ingress attachment. New orders carry the Fulfillment API ID; the generated
// Kubernetes name and legacy default-ipv4 reference remain accepted while
// older orders drain from the system.
func (r *ExternalIPAttachmentReconciler) clusterIngressDestination(
	ctx context.Context,
	eipa *v1alpha1.ExternalIPAttachment,
	co *v1alpha1.ClusterOrder,
	target attachmentTarget,
) (attachmentTarget, error) {
	address := clusterIngressAddress(co)
	if address == "" || co.Spec.NetworkAttachment == nil {
		return target, nil
	}
	// A newly created DNAT attachment must not program an address that the
	// guest has stopped advertising. Once task input exists, keep polling that
	// stored destination instead of changing an in-flight operation.
	if eipa.Status.TaskInput == nil && co.Status.IngressEndpoint != address {
		return target, nil
	}
	ref := co.Spec.NetworkAttachment.SubnetRef
	clusterTenant := co.GetAnnotations()[networktask.TenantAnnotation]
	if tenant := eipa.GetAnnotations()[networktask.TenantAnnotation]; tenant != "" && clusterTenant != "" && tenant != clusterTenant {
		target.blockedMessage = "waiting for ClusterOrder and ExternalIPAttachment tenants to match"
		return target, nil
	}
	subnets := &v1alpha1.SubnetList{}
	if err := r.Client.List(ctx, subnets, client.InNamespace(eipa.Namespace)); err != nil {
		return target, fmt.Errorf("list ClusterOrder ingress Subnets: %w", err)
	}
	tenant := eipa.GetAnnotations()[networktask.TenantAnnotation]
	selectMatches := func(predicate func(*v1alpha1.Subnet) bool) []*v1alpha1.Subnet {
		matches := make([]*v1alpha1.Subnet, 0, 1)
		for i := range subnets.Items {
			subnet := &subnets.Items[i]
			if predicate(subnet) {
				matches = append(matches, subnet)
			}
		}
		return matches
	}
	matches := selectMatches(func(subnet *v1alpha1.Subnet) bool {
		return subnet.GetLabels()[osacSubnetIDLabel] == ref &&
			subnet.GetAnnotations()[networktask.TenantAnnotation] == tenant
	})
	if len(matches) == 0 {
		matches = selectMatches(func(subnet *v1alpha1.Subnet) bool {
			return subnet.Name == ref && subnet.GetAnnotations()[networktask.TenantAnnotation] == tenant
		})
	}
	if len(matches) == 0 && ref == "default-ipv4" {
		defaultMatches := selectMatches(func(subnet *v1alpha1.Subnet) bool {
			return subnet.GetAnnotations()[networktask.TenantAnnotation] == tenant &&
				subnet.GetLabels()["osac.openshift.io/default"] == labelValueTrue &&
				isReady(subnet) && subnet.Status.IPAM != nil
		})
		if len(defaultMatches) == 1 {
			if err := validateCommittedClusterIngressAddress(address, defaultMatches[0]); err != nil {
				target.blockedMessage = fmt.Sprintf("waiting for a valid guest ingress endpoint: %s", err)
			} else {
				matches = defaultMatches
			}
		}
	}
	if len(matches) != 1 {
		return target, nil
	}
	subnet := matches[0]
	if err := validateCommittedClusterIngressAddress(address, subnet); err != nil {
		target.blockedMessage = fmt.Sprintf("waiting for a valid guest ingress endpoint: %s", err)
		return target, nil
	}
	subnetID := subnet.GetLabels()[osacSubnetIDLabel]
	if subnetID == "" {
		subnetID = ref
	}
	target.destination = v1alpha1.ExternalIPAttachmentDestination{
		Address: address,
		RoutingDomain: v1alpha1.ExternalIPAttachmentRoutingDomain{
			Type:             v1alpha1.RoutingDomainTenantVirtualNetwork,
			VirtualNetworkID: subnet.Spec.VirtualNetwork,
			SubnetID:         subnetID,
		},
	}
	return target, nil
}

// tenantDestination is a destination on the tenant VirtualNetwork of a Subnet.
// The address stays empty while the Subnet is unknown.
func (r *ExternalIPAttachmentReconciler) tenantDestination(ctx context.Context, namespace string, target attachmentTarget, address, subnetID string) (attachmentTarget, error) {
	if address == "" {
		return target, nil
	}
	subnet, err := findSubnet(ctx, r.Client, namespace, subnetID)
	if subnet == nil || err != nil {
		return target, err
	}
	target.destination = v1alpha1.ExternalIPAttachmentDestination{
		Address: address,
		RoutingDomain: v1alpha1.ExternalIPAttachmentRoutingDomain{
			Type:             v1alpha1.RoutingDomainTenantVirtualNetwork,
			VirtualNetworkID: subnet.Spec.VirtualNetwork,
			SubnetID:         subnetID,
		},
	}
	return target, nil
}

func (r *ExternalIPAttachmentReconciler) remove(ctx context.Context, eipa *v1alpha1.ExternalIPAttachment) (bool, ctrl.Result, error) {
	input := cleanupInput(eipa)
	manager := externalIPManager(eipa)
	attachStarted := networktask.Started(eipa, networktask.AttachExternalIP, manager)
	removed, result, err := runCleanup(ctx, r.Engine, eipa, kindExternalIPAttachment,
		cleanupTask{create: networktask.AttachExternalIP, manager: manager,
			request: func() networktask.Request {
				return externalIPTaskRequest(eipa, kindExternalIPAttachment, networktask.DetachExternalIP, input)
			}},
	)
	if err != nil || !removed || !attachStarted || eipa.Spec.ComputeInstance == nil {
		return removed, result, err
	}
	address, err := externalIPAddressFromTaskInput(input)
	if err != nil {
		return false, ctrl.Result{}, fmt.Errorf("ExternalIPAttachment %s: %w", eipa.Name, err)
	}
	if err := r.syncComputeInstanceExternalIPAddress(ctx, eipa, address, ""); err != nil {
		return false, ctrl.Result{}, fmt.Errorf("failed to clear ComputeInstance external IP address: %w", err)
	}
	return true, result, nil
}

// externalIPProtocolPortsVars is the NetworkClass port list in the stored
// task-input shape. The JSON round trip keeps the in-memory and stored forms
// identical.
func externalIPProtocolPortsVars(ports []v1alpha1.NetworkClassExternalIPProtocolPort) ([]any, error) {
	data, err := json.Marshal(ports)
	if err != nil {
		return nil, fmt.Errorf("external IP protocol ports: %w", err)
	}
	var out []any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("external IP protocol ports: %w", err)
	}
	return out, nil
}

func externalIPAddressFromTaskInput(input map[string]any) (string, error) {
	externalIP, ok := input["external_ip"].(map[string]any)
	if !ok {
		return "", errors.New("task input has no external_ip object")
	}
	address, ok := externalIP[fieldAddress].(string)
	if !ok || address == "" {
		return "", errors.New("task input has no external_ip.address")
	}
	return address, nil
}

// syncComputeInstanceExternalIPAddress updates the target when expectedAddress
// matches, if supplied. This keeps a completed detach from clearing a newer
// address written by another attachment.
func (r *ExternalIPAttachmentReconciler) syncComputeInstanceExternalIPAddress(
	ctx context.Context,
	eipa *v1alpha1.ExternalIPAttachment,
	expectedAddress string,
	address string,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj, err := r.findTargetObject(ctx, eipa, &v1alpha1.ComputeInstanceList{}, kindComputeInstance, *eipa.Spec.ComputeInstance)
		if err != nil || obj == nil {
			return err
		}
		ci := obj.(*v1alpha1.ComputeInstance)
		current := ci.GetExternalIPAddress()
		if expectedAddress != "" && current != expectedAddress {
			return nil
		}
		if current == address {
			return nil
		}
		ci.SetExternalIPAddress(address)
		return r.Client.Status().Update(ctx, ci)
	})
}

// SetupWithManager registers the controller. ExternalIP events and target
// workload events re-queue the ExternalIPAttachments that use them.
func (r *ExternalIPAttachmentReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return errors.New("local manager is nil")
	}
	ns := r.NetworkingNamespace
	inNamespace := builder.WithPredicates(NetworkingNamespacePredicate(ns))
	eipaList := func() client.ObjectList { return &v1alpha1.ExternalIPAttachmentList{} }
	targetIs := func(kind string, ref func(v1alpha1.ExternalIPAttachmentSpec) *string) handler.EventHandler {
		return enqueueWhere(r.Client, ns, eipaList, func(obj, trigger client.Object) bool {
			id := ref(obj.(*v1alpha1.ExternalIPAttachment).Spec)
			return id != nil && *id == triggerID(trigger, kind)
		})
	}
	return ctrl.NewControllerManagedBy(localMgr).
		Named("externalipattachment").
		For(&v1alpha1.ExternalIPAttachment{}, inNamespace).
		Watches(&v1alpha1.ExternalIP{}, enqueueWhere(r.Client, ns, eipaList, func(obj, trigger client.Object) bool {
			return obj.(*v1alpha1.ExternalIPAttachment).Spec.ExternalIP == triggerID(trigger, kindExternalIP)
		}), inNamespace).
		Watches(&v1alpha1.ComputeInstance{}, targetIs(kindComputeInstance, func(s v1alpha1.ExternalIPAttachmentSpec) *string { return s.ComputeInstance })).
		Watches(&v1alpha1.ClusterOrder{}, targetIs(kindClusterOrder, func(s v1alpha1.ExternalIPAttachmentSpec) *string { return s.Cluster })).
		Watches(&bmfov1alpha1.BareMetalInstance{},
			targetIs(kindBareMetalInstance, func(s v1alpha1.ExternalIPAttachmentSpec) *string { return s.BaremetalInstance })).
		Complete(r)
}
