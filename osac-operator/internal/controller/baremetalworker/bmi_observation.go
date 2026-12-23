// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/assistedservice"
)

const agentUIDAnnotation = "osac.openshift.io/agent-uid"

// bareMetalWorkerObserver interprets BareMetalInstances and physical
// NetworkAttachment snapshots.
type bareMetalWorkerObserver struct {
	reader                  client.Reader
	co                      *v1alpha1.ClusterOrder
	networkingEnabled       bool
	workerNetworkConfigGate bool
	attachmentsByInstanceID map[string][]*v1alpha1.NetworkAttachment
}

// NewObserver collects physical NetworkAttachment snapshots.
func (a bareMetalWorkerAdapter) NewObserver(
	ctx context.Context, co *v1alpha1.ClusterOrder,
) (workerInstanceObserver, error) {
	o := &bareMetalWorkerObserver{
		reader: a.reader, co: co,
		networkingEnabled: a.networkingEnabled, workerNetworkConfigGate: a.workerNetworkConfigGate,
		attachmentsByInstanceID: make(map[string][]*v1alpha1.NetworkAttachment),
	}
	if !co.Spec.SupportsAutomaticCaaSEndpoints || !co.DeletionTimestamp.IsZero() || !a.networkingEnabled {
		return o, nil
	}
	if a.reader == nil {
		return nil, fmt.Errorf("worker observation reader is not configured")
	}
	attachments := &v1alpha1.NetworkAttachmentList{}
	if err := a.reader.List(ctx, attachments, client.InNamespace(a.networkingNamespace)); err != nil {
		return nil, workerReadError{fmt.Errorf("observing worker NetworkAttachments: %w", err)}
	}
	for i := range attachments.Items {
		attachment := &attachments.Items[i]
		if attachment.Spec.Target.Kind != v1alpha1.NetworkAttachmentTargetBareMetalInstance || attachment.Spec.Target.ID == "" {
			continue
		}
		id := attachment.Spec.Target.ID
		o.attachmentsByInstanceID[id] = append(o.attachmentsByInstanceID[id], attachment)
	}
	return o, nil
}

func (o *bareMetalWorkerObserver) Facts(instance workerInstance) workerFacts {
	bmi := instance.(bareMetalInstance).BareMetalInstance
	facts := workerFacts{registrationReadyAt: bareMetalRegistrationReadyAt(bmi, o.networkingEnabled)}
	// Collect every attachment MAC so Agent discovery is independent of List order.
	for _, attachment := range o.attachmentsByInstanceID[bmi.GetId()] {
		if mac := attachment.Spec.Interface.MACAddress; mac != "" {
			facts.discoveryMACs = append(facts.discoveryMACs, mac)
		}
	}
	if !o.networkingEnabled || len(facts.discoveryMACs) == 0 {
		facts.discoveryMACs = nicMACs(bmi)
	}
	return facts
}

// CheckBinding checks bare-metal readiness and the Agent's required network
// configuration.
func (o *bareMetalWorkerObserver) CheckBinding(
	ctx context.Context, instance workerInstance, agent *unstructured.Unstructured,
) (workerBindingStatus, error) {
	bmi := instance.(bareMetalInstance).BareMetalInstance
	var subnetRef string
	if o.co.Spec.NetworkAttachment != nil {
		subnetRef = o.co.Spec.NetworkAttachment.SubnetRef
	}
	status := bareMetalInstanceBindingStatus(bmi, o.attachmentsByInstanceID[bmi.GetId()], subnetRef, o.networkingEnabled)
	if !status.prerequisitesReady || !o.workerNetworkConfigGate {
		return status, nil
	}
	ready, err := o.bareMetalWorkerNetworkConfigReady(ctx, agent)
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
func (o *bareMetalWorkerObserver) bareMetalWorkerNetworkConfigReady(
	ctx context.Context, agent *unstructured.Unstructured,
) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(nmStateConfigListGVK)
	co := o.co
	err := o.reader.List(ctx, list, client.InNamespace(co.Namespace), client.MatchingLabels{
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
