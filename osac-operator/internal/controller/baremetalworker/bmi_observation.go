// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/assistedservice"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const agentUIDAnnotation = "osac.openshift.io/agent-uid"

// observeBareMetalWorkerBinding checks bare-metal provisioning and the matched
// Agent's required network configuration before binding.
func (r *Reconciler) observeBareMetalWorkerBinding(
	ctx context.Context, co *v1alpha1.ClusterOrder, agent *unstructured.Unstructured,
	bmi *privatev1.BareMetalInstance, attachments []*v1alpha1.NetworkAttachment,
) (workerBindingStatus, error) {
	var subnetRef string
	if co.Spec.NetworkAttachment != nil {
		subnetRef = co.Spec.NetworkAttachment.SubnetRef
	}
	status := bareMetalInstanceBindingStatus(bmi, attachments, subnetRef, r.NetworkingProvisioningEnabled)
	if !status.prerequisitesReady || !r.WorkerNetworkConfigGate {
		return status, nil
	}
	ready, err := r.bareMetalWorkerNetworkConfigReady(ctx, co, agent)
	if err != nil {
		return workerBindingStatus{}, err
	}
	status.prerequisitesReady = ready
	if !ready {
		ctrllog.FromContext(ctx).Info("waiting for MAC-driven worker NMStateConfig before Agent approval",
			"agent", agent.GetName())
	}
	return status, nil
}

var nmStateConfigListGVK = schema.GroupVersionKind{
	Group: assistedservice.AgentInstallAPIGroup, Version: agentInstallAPIVersion, Kind: "NMStateConfigList",
}

// bareMetalWorkerNetworkConfigReady checks NMStateConfig presence for this Agent
// UID. Host application status is outside this check. A missing resource mapping
// skips the requirement.
func (r *Reconciler) bareMetalWorkerNetworkConfigReady(
	ctx context.Context, co *v1alpha1.ClusterOrder, agent *unstructured.Unstructured,
) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(nmStateConfigListGVK)
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	err := reader.List(ctx, list, client.InNamespace(co.Namespace), client.MatchingLabels{
		clusterOrderLabel: co.Name,
	})
	if err != nil {
		// Older installations may not have the NMStateConfig CRD. Preserve the
		// legacy approval path there; CaaS deployments install the CRD and use
		// the gate.
		if meta.IsNoMatchError(err) {
			return true, nil
		}
		return false, workerReadError{err}
	}
	wanted := co.Name + "-" + agent.GetName() + "-network"
	if agent.GetUID() == "" {
		return false, nil
	}
	for i := range list.Items {
		if list.Items[i].GetName() == wanted &&
			list.Items[i].GetDeletionTimestamp().IsZero() &&
			list.Items[i].GetAnnotations()[agentUIDAnnotation] == string(agent.GetUID()) {
			return true, nil
		}
	}
	return false, nil
}
