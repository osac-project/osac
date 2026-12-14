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
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

const (
	dnsReserved  = "Reserved"
	dnsActive    = "Active"
	dnsPublished = "Published"
	dnsDeleting  = "Deleting"
	dnsVerified  = "CleanupVerified"
	dnsRejected  = "FirstInitRejected"
	dnsReleased  = "Released"

	dnsInitialize = "initialize"
	dnsReplace    = "activate_replacement"
	dnsPublish    = "publish"
	dnsRevoke     = "revoke_and_remove"
)

type markerDNSResult struct {
	Kind       string `json:"kind"`
	Operation  string `json:"operation"`
	Generation int64  `json:"generation"`
	AttemptID  string `json:"attempt_id"`
	Status     string `json:"status"`
}

type markerDNSInput struct {
	Kind        string `json:"kind"`
	Operation   string `json:"operation"`
	Generation  int64  `json:"generation"`
	AttemptID   string `json:"attempt_id"`
	Predecessor int64  `json:"predecessor_generation,omitempty"`
}

func matchesMarkerDNSResult(raw json.RawMessage, state *v1alpha1.ClusterEndpointDNSStatus, status string) bool {
	var result markerDNSResult
	return len(raw) > 0 && json.Unmarshal(raw, &result) == nil &&
		state.Generation > 0 && state.AttemptID != "" &&
		result.Kind == state.Kind && result.Operation == state.Operation &&
		result.Generation == state.Generation && result.AttemptID == state.AttemptID && result.Status == status
}

func markerDNSSlot(order *v1alpha1.ClusterOrder, endpoint string) **v1alpha1.ClusterEndpointDNSStatus {
	if endpoint == autoCreatedEndpointAPI {
		return &order.Status.APIDNS
	}
	return &order.Status.IngressDNS
}

func markerDNSTask(endpoint, operation string) string {
	if operation == dnsRevoke {
		operation = "remove"
	}
	return operation + "_public_dns_" + endpoint
}

func markerDNSAttachmentMatches(order *v1alpha1.ClusterOrder, attachment *v1alpha1.ExternalIPAttachment, endpoint string) bool {
	id := order.Labels[osacClusterOrderIDLabel]
	tenant := order.Annotations[networktask.TenantAnnotation]
	return id != "" && tenant != "" && attachment.Annotations[networktask.TenantAnnotation] == tenant &&
		attachment.Annotations[ownerReferenceAnnotation] == id &&
		attachment.Labels[autoCreatedLabel] == labelValueTrue && attachment.Labels[autoCreatedForLabel] == id &&
		attachment.Labels[autoCreatedEndpointLabel] == endpoint &&
		attachment.Spec.Cluster != nil && *attachment.Spec.Cluster == id &&
		attachment.Spec.TargetEndpoint != nil && strings.EqualFold(string(*attachment.Spec.TargetEndpoint), endpoint)
}

// markerDNSAttachment resolves the exact attachment and its referenced address
// together rather than matching the attachment and IP independently by endpoint.
func (r *ClusterOrderReconciler) markerDNSAttachment(ctx context.Context, order *v1alpha1.ClusterOrder, endpoint string) (*v1alpha1.ExternalIPAttachment, *v1alpha1.ExternalIP, error) {
	id := order.Labels[osacClusterOrderIDLabel]
	if id == "" {
		return nil, nil, nil
	}
	var attachments v1alpha1.ExternalIPAttachmentList
	if err := r.apiReader.List(ctx, &attachments, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel: labelValueTrue, autoCreatedForLabel: id, autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return nil, nil, err
	}
	if len(attachments.Items) == 0 {
		return nil, nil, nil
	}
	if len(attachments.Items) != 1 || !markerDNSAttachmentMatches(order, &attachments.Items[0], endpoint) {
		return nil, nil, fmt.Errorf("cannot prove ownership of the automatic %s attachment", endpoint)
	}
	attachment := &attachments.Items[0]
	if !attachment.DeletionTimestamp.IsZero() || !isReady(attachment) {
		return nil, nil, nil
	}
	var ips v1alpha1.ExternalIPList
	if err := r.apiReader.List(ctx, &ips, client.InNamespace(attachment.Namespace), client.MatchingLabels{
		osacExternalIPIDLabel: attachment.Spec.ExternalIP,
	}); err != nil {
		return nil, nil, err
	}
	if len(ips.Items) != 1 {
		return nil, nil, nil
	}
	ip := &ips.Items[0]
	if !ip.DeletionTimestamp.IsZero() || !isReady(ip) || ip.Status.Address == "" {
		return nil, nil, nil
	}
	if ip.Annotations[networktask.TenantAnnotation] != order.Annotations[networktask.TenantAnnotation] ||
		ip.Annotations[ownerReferenceAnnotation] != id || ip.Labels[autoCreatedKindLabel] != autoCreatedKindCluster ||
		ip.Labels[autoCreatedLabel] != labelValueTrue || ip.Labels[autoCreatedForLabel] != id ||
		ip.Labels[autoCreatedEndpointLabel] != endpoint {
		return nil, nil, fmt.Errorf("cannot prove ownership of the automatic %s address", endpoint)
	}
	return attachment, ip, nil
}

func (r *ClusterOrderReconciler) reconcileMarkerDNSPublication(ctx context.Context, order *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster, endpoint string) (bool, string, string, error) {
	pending := "Waiting for generation-aware endpoint DNS"
	if !order.DeletionTimestamp.IsZero() {
		return false, endpointReasonProgressing, pending, nil
	}
	// The supported template derives the HostedCluster name from the
	// namespace-unique ClusterOrder name. A custom name does not have that
	// uniqueness guarantee and cannot claim a generation at that DNS owner.
	if hc.Name != order.Name {
		return false, endpointReasonDNSPublishFailed, "Marker-aware DNS requires the generated ClusterOrder name. Use a fresh cluster name.", nil
	}
	slot := markerDNSSlot(order, endpoint)
	state := *slot
	if state != nil {
		switch state.Phase {
		case dnsDeleting, dnsVerified:
			return false, endpointReasonProgressing, pending, nil
		case dnsRejected:
			return false, endpointReasonDNSPublishFailed, "First DNS initialization was rejected before writes. Correct EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS, delete this cluster, and create a new one with a fresh name.", nil
		}
	}
	attachment, ip, err := r.markerDNSAttachment(ctx, order, endpoint)
	if err != nil || attachment == nil || hc.Name == "" || hc.Spec.DNS.BaseDomain == "" {
		return false, endpointReasonProgressing, pending, err
	}
	ownsMarker := state != nil && state.OrderUID == string(order.UID) && state.Kind == endpoint &&
		strings.EqualFold(state.HostedClusterName, hc.Name) &&
		strings.EqualFold(strings.TrimSuffix(state.BaseDomain, "."), strings.TrimSuffix(hc.Spec.DNS.BaseDomain, "."))
	if state == nil || state.Phase == dnsReleased {
		reason, message, err := r.reserveMarkerDNS(ctx, order, hc, endpoint, attachment, ip, ownsMarker)
		return false, reason, message, err
	}
	if !ownsMarker || state.AttachmentUID != string(attachment.UID) ||
		state.ExternalIPRef != attachment.Spec.ExternalIP || state.ExternalIPUID != string(ip.UID) ||
		state.Address != ip.Status.Address {
		return false, endpointReasonDNSPublishFailed, "Current endpoint does not match the persisted DNS identity", nil
	}
	if !controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
		// A missing hold is recoverable only before any launch reservation.
		if state.Phase != dnsReserved || state.AttemptID != "" {
			return false, endpointReasonDNSPublishFailed, "The persisted DNS attachment no longer has its cleanup hold", nil
		}
		base := attachment.DeepCopy()
		controllerutil.AddFinalizer(attachment, clusterEndpointDNSFinalizer)
		if err := r.Patch(ctx, attachment, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return false, endpointReasonProgressing, pending, err
		}
		return false, endpointReasonProgressing, pending, nil
	}
	if state.Phase == dnsPublished {
		return true, endpointReasonAsExpected, "Endpoint DNS records are published", nil
	}
	operation := dnsInitialize
	if state.Phase == dnsActive {
		operation = dnsPublish
	} else if state.Predecessor != 0 {
		operation = dnsReplace
	}
	out, err := r.runMarkerDNSJob(ctx, order, state, operation, false)
	if out.Failed() {
		return false, endpointReasonDNSPublishFailed, endpointJobMessage(out, pending), err
	}
	return false, endpointReasonProgressing, endpointJobMessage(out, pending), err
}

func (r *ClusterOrderReconciler) reserveMarkerDNS(ctx context.Context, order *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster, endpoint string, attachment *v1alpha1.ExternalIPAttachment, ip *v1alpha1.ExternalIP, ownsMarker bool) (string, string, error) {
	slot := markerDNSSlot(order, endpoint)
	generation, predecessor := int64(1), int64(0)
	if state := *slot; state != nil {
		if !ownsMarker || !state.ActivationConfirmed || !state.VerifiedRevocation || state.Generation < 1 || state.Generation == math.MaxInt64 ||
			state.AttachmentUID == string(attachment.UID) {
			return endpointReasonDNSPublishFailed, "Cannot prove the exact DNS predecessor. Use a fresh cluster name.", nil
		}
		predecessor, generation = state.Generation, state.Generation+1
	} else if clusterEndpointDNSPublicationMayHaveWritten(order, clusterEndpointDNSJobSpecs(endpoint)[0]) {
		return endpointReasonDNSPublishFailed, "Existing DNS publication does not prove marker ownership. Use a fresh cluster name.", nil
	}
	// Reserve the generation before adding its hold. If deletion wins this
	// race, no launch was authorized and cleanup still revokes it.
	base := order.DeepCopy()
	*slot = &v1alpha1.ClusterEndpointDNSStatus{
		OrderUID: string(order.UID), Kind: endpoint, HostedClusterName: hc.Name, BaseDomain: hc.Spec.DNS.BaseDomain,
		AttachmentName: attachment.Name, AttachmentNS: attachment.Namespace, AttachmentUID: string(attachment.UID),
		ExternalIPRef: attachment.Spec.ExternalIP, ExternalIPUID: string(ip.UID), Address: ip.Status.Address,
		Generation: generation, Predecessor: predecessor, Phase: dnsReserved,
	}
	for _, operation := range []string{dnsInitialize, dnsReplace, dnsPublish, dnsRevoke} {
		r.Engine.MarkForRerun(order, markerDNSTask(endpoint, operation), v1alpha1.NetworkJobManagerNone)
	}
	return endpointReasonProgressing, "Waiting for generation-aware endpoint DNS", r.patchMarkerDNSCheckpoint(ctx, base, order)
}

// patchMarkerDNSCheckpoint persists only changes made since base was captured.
// Keep the in-memory observations for the readiness check later in reconcile.
func (r *ClusterOrderReconciler) patchMarkerDNSCheckpoint(ctx context.Context, base, order *v1alpha1.ClusterOrder) error {
	updated := order.DeepCopy()
	if err := r.Status().Patch(ctx, updated, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	order.ResourceVersion = updated.ResourceVersion
	return nil
}

func (r *ClusterOrderReconciler) runMarkerDNSJob(ctx context.Context, order *v1alpha1.ClusterOrder, state *v1alpha1.ClusterEndpointDNSStatus, operation string, cancel bool) (networktask.Outcome, error) {
	task := markerDNSTask(state.Kind, operation)
	job := networktask.FindJob(order.Status.Jobs, task, v1alpha1.NetworkJobManagerNone)
	input := &markerDNSInput{Kind: state.Kind, Operation: operation, Generation: state.Generation}
	if state.Predecessor != 0 && (operation == dnsReplace || operation == dnsRevoke) {
		input.Predecessor = state.Predecessor
	}
	vars := map[string]any{
		"dns_endpoint": input, fieldClusterOrder: clusterEndpointOrderVars(order),
		fieldHostedClusterName: state.HostedClusterName, fieldHostedClusterBaseDomain: state.BaseDomain,
	}
	resource, err := networktask.Snapshot(order, kindClusterOrder, order.Spec, "networkAttachment")
	if err != nil {
		return networktask.Outcome{}, err
	}
	vars["resource"] = resource
	vars["tenant"] = order.Annotations[networktask.TenantAnnotation]
	if operation == dnsPublish {
		vars["external_ip"] = map[string]any{fieldAddress: state.Address}
	}
	req := networktask.Request{
		Task: task, Manager: v1alpha1.NetworkJobManagerNone, Kind: kindClusterOrder,
		APIID:    string(order.UID),
		Template: r.Engine.TemplateName(clusterEndpointsJobTemplate), Vars: vars,
		TargetDeleting: cancel || operation == dnsRevoke,
		HoldLaunch:     job != nil && job.State == v1alpha1.NetworkJobStateRunning,
	}
	req.BeforeLaunch = func() error {
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		if operation == dnsInitialize && state.AttemptID != "" {
			state.PriorInitUncertain = true
		}
		state.Operation, state.AttemptID = operation, id.String()
		input.AttemptID = state.AttemptID
		return nil
	}
	req.Accept = func(_ context.Context, result networktask.Result) error {
		status, phase := "active", dnsActive
		switch operation {
		case dnsPublish:
			status, phase = "published", dnsPublished
		case dnsRevoke:
			status, phase = "cleanup_verified", dnsVerified
		}
		if cancel || state.Operation != operation || !matchesMarkerDNSResult(result["dns_endpoint"], state, status) {
			return &networktask.RetryError{Reason: "missing or mismatched endpoint DNS proof"}
		}
		state.Phase = phase
		if phase == dnsActive {
			state.ActivationConfirmed = true
		}
		state.VerifiedRevocation = operation == dnsRevoke
		return nil
	}
	if operation == dnsInitialize {
		req.AcceptPreWriteRejection = func(raw json.RawMessage) {
			if state.Generation == 1 && state.Operation == dnsInitialize && !state.PriorInitUncertain &&
				(state.Phase == dnsReserved || state.Phase == dnsDeleting) &&
				matchesMarkerDNSResult(raw, state, "pre_write_rejected") {
				state.Phase = dnsRejected
			}
		}
	}
	return r.Engine.Run(ctx, order, req)
}

func (r *ClusterOrderReconciler) cleanupMarkerDNSEndpoint(ctx context.Context, order *v1alpha1.ClusterOrder, state *v1alpha1.ClusterEndpointDNSStatus) (bool, error) {
	if state.OrderUID != string(order.UID) {
		return false, fmt.Errorf("cannot prove ownership of the persisted %s DNS endpoint", state.Kind)
	}
	switch state.Phase {
	case dnsReleased:
		return true, nil
	case dnsVerified, dnsRejected:
		attachment := &v1alpha1.ExternalIPAttachment{}
		err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: state.AttachmentNS, Name: state.AttachmentName}, attachment)
		if err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
		if err == nil && string(attachment.UID) == state.AttachmentUID {
			if !markerDNSAttachmentMatches(order, attachment, state.Kind) || attachment.Spec.ExternalIP != state.ExternalIPRef {
				return false, fmt.Errorf("cannot prove ownership of the held %s DNS attachment", state.Kind)
			}
			if controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
				base := attachment.DeepCopy()
				controllerutil.RemoveFinalizer(attachment, clusterEndpointDNSFinalizer)
				if err := r.Patch(ctx, attachment, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
					return false, err
				}
			}
		}
		base := order.DeepCopy()
		state.Phase = dnsReleased
		return false, r.patchMarkerDNSCheckpoint(ctx, base, order)
	}
	if r.Engine == nil {
		return false, fmt.Errorf("cannot revoke endpoint DNS without the AAP task engine")
	}
	enteringDeletion := state.Phase != dnsDeleting
	if enteringDeletion {
		base := order.DeepCopy()
		state.Phase = dnsDeleting
		if err := r.patchMarkerDNSCheckpoint(ctx, base, order); err != nil {
			return false, err
		}
	}
	if state.Kind == autoCreatedEndpointAPI {
		order.Status.APIURL = ""
		order.Status.APIDNSRecordsPublishedTime = nil
	} else {
		order.Status.ConsoleURL = ""
	}
	setClusterEndpointCondition(order, metav1.ConditionFalse, endpointReasonProgressing, "Removing endpoint DNS")
	if enteringDeletion {
		return false, nil
	}
	for _, operation := range []string{dnsInitialize, dnsReplace, dnsPublish} {
		job := networktask.FindJob(order.Status.Jobs, markerDNSTask(state.Kind, operation), v1alpha1.NetworkJobManagerNone)
		if job == nil || job.State != v1alpha1.NetworkJobStateRunning {
			continue
		}
		if _, err := r.runMarkerDNSJob(ctx, order, state, operation, true); err != nil {
			return false, err
		}
		// Status writes can replace the object and its nested pointers.
		state = *markerDNSSlot(order, state.Kind)
		if state.Phase == dnsRejected {
			return false, nil
		}
	}
	// An unanswered launch or a running job does not delay revocation.
	_, err := r.runMarkerDNSJob(ctx, order, state, dnsRevoke, false)
	return false, err
}
