/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	ctrl "sigs.k8s.io/controller-runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"sigs.k8s.io/controller-runtime/pkg/builder"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/feedback"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// SubnetFeedbackReconciler sends updates to the fulfillment service.
type SubnetFeedbackReconciler struct {
	bridge              *feedback.Bridge[*v1alpha1.Subnet, *privatev1.Subnet]
	networkingNamespace string
}

// NewSubnetFeedbackReconciler creates a reconciler that sends to the fulfillment service updates about subnets.
func NewSubnetFeedbackReconciler(hubClient clnt.Client, grpcConn grpc.ClientConnInterface, networkingNamespace string) *SubnetFeedbackReconciler {
	subnetsClient := privatev1.NewSubnetsClient(grpcConn)
	r := &SubnetFeedbackReconciler{networkingNamespace: networkingNamespace}
	r.bridge = &feedback.Bridge[*v1alpha1.Subnet, *privatev1.Subnet]{
		Client:    hubClient,
		Finalizer: osacSubnetFeedbackFinalizer,
		IDLabel:   osacSubnetIDLabel,
		Kind:      "Subnet",
		IDKey:     "subnetID",
		NewObject: func() *v1alpha1.Subnet { return &v1alpha1.Subnet{} },
		Fetch: func(ctx context.Context, id string) (*privatev1.Subnet, error) {
			response, err := subnetsClient.Get(ctx, privatev1.SubnetsGetRequest_builder{Id: id}.Build())
			if err != nil {
				return nil, err
			}
			subnet := response.GetObject()
			if subnet == nil {
				return nil, errors.New("subnet response contained nil object")
			}
			if !subnet.HasSpec() {
				subnet.SetSpec(&privatev1.SubnetSpec{})
			}
			if !subnet.HasStatus() {
				subnet.SetStatus(&privatev1.SubnetStatus{})
			}
			return subnet, nil
		},
		Save: func(ctx context.Context, remote *privatev1.Subnet) error {
			_, err := subnetsClient.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
				Object:     remote,
				UpdateMask: subnetFeedbackUpdateMask(),
			}.Build())
			if err != nil {
				return err
			}
			// Signal on change, so the fulfillment service acts on the new state.
			_, err = subnetsClient.Signal(ctx, privatev1.SubnetsSignalRequest_builder{Id: remote.GetId()}.Build())
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := subnetsClient.Signal(ctx, privatev1.SubnetsSignalRequest_builder{
				Id: id,
			}.Build())
			return err
		},
		SyncUpdate: syncSubnetUpdate,
		SyncDelete: syncSubnetDelete,
	}
	return r
}

// SetupWithManager adds the reconciler to the controller manager.
func (r *SubnetFeedbackReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return fmt.Errorf("local manager is nil")
	}

	return ctrl.NewControllerManagedBy(localMgr).
		Named("subnet-feedback").
		For(&v1alpha1.Subnet{}, builder.WithPredicates(NetworkingNamespacePredicate(r.networkingNamespace))).
		Complete(r)
}

// Reconcile delegates to the shared feedback Bridge.
func (r *SubnetFeedbackReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	return r.bridge.Reconcile(ctx, request)
}

func syncSubnetUpdate(_ context.Context, obj *v1alpha1.Subnet, remote *privatev1.Subnet) error {
	status := remote.GetStatus()
	status.ComputeInstanceSupported = obj.Status.ComputeInstanceSupported
	status.SetComputeInstanceUnsupportedReason(obj.Status.ComputeInstanceUnsupportedReason)
	if ipam := obj.Status.IPAM; ipam != nil {
		status.SetIpam(privatev1.SubnetIPAM_builder{
			GatewayIpv4:       ipam.GatewayIPv4,
			OverlayIpv4Cidrs:  append([]string(nil), ipam.OverlayIPv4CIDRs...),
			PhysicalIpv4Cidrs: append([]string(nil), ipam.PhysicalIPv4CIDRs...),
			LbVipIpv4Cidrs:    append([]string(nil), ipam.LBVIPIPv4CIDRs...),
		}.Build())
	} else {
		status.ClearIpam()
	}
	state, message := networkFeedback(obj, obj.Status.Conditions)
	ipamError := invalidSubnetIPAM(obj.Status.IPAM)
	if ipamError != nil && obj.DeletionTimestamp.IsZero() {
		state = networkFeedbackFailed
		message = ipamError.Error()
	} else if !obj.DeletionTimestamp.IsZero() {
		state = networkFeedbackDeleting
		if ipamError != nil {
			message = ipamError.Error()
		}
	}
	switch state {
	case networkFeedbackReady:
		status.SetState(privatev1.SubnetState_SUBNET_STATE_READY)
	case networkFeedbackFailed:
		status.SetState(privatev1.SubnetState_SUBNET_STATE_FAILED)
	case networkFeedbackDeleting:
		status.SetState(privatev1.SubnetState_SUBNET_STATE_DELETING)
	default:
		status.SetState(privatev1.SubnetState_SUBNET_STATE_PENDING)
	}
	feedbackMessage(message, status.SetMessage, status.ClearMessage)
	return nil
}

func invalidSubnetIPAM(ipam *v1alpha1.SubnetIPAM) error {
	if ipam == nil {
		return nil
	}
	fields := []struct {
		name   string
		values []string
	}{
		{name: "overlayIpv4Cidrs", values: ipam.OverlayIPv4CIDRs},
		{name: "physicalIpv4Cidrs", values: ipam.PhysicalIPv4CIDRs},
		{name: "lbVipIpv4Cidrs", values: ipam.LBVIPIPv4CIDRs},
	}
	for _, field := range fields {
		name, values := field.name, field.values
		for i, value := range values {
			prefix, err := netip.ParsePrefix(value)
			if err != nil || !prefix.IsValid() || !prefix.Addr().Is4() || prefix != prefix.Masked() {
				return fmt.Errorf("subnet IPAM %s[%d] is not a canonical IPv4 CIDR", name, i)
			}
		}
	}
	return nil
}

func subnetFeedbackUpdateMask() *fieldmaskpb.FieldMask {
	return &fieldmaskpb.FieldMask{Paths: []string{
		feedbackStatusStatePath,
		feedbackStatusMessagePath,
		"status.compute_instance_supported",
		"status.compute_instance_unsupported_reason",
		"status.ipam",
	}}
}

func syncSubnetDelete(ctx context.Context, obj *v1alpha1.Subnet, remote *privatev1.Subnet) error {
	return syncSubnetUpdate(ctx, obj, remote)
}
