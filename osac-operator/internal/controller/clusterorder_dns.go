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
func (r *ClusterOrderReconciler) markerDNSAttachment(ctx context.Context, order *v1alpha1.ClusterOrder, endpoint string) (*v1alpha1.ExternalIPAttachment, *v1alpha1.ExternalIP, string, error) {
	id := order.Labels[osacClusterOrderIDLabel]
	if id == "" {
		return nil, nil, "", nil
	}
	ip, failure, err := r.markerDNSExternalIP(ctx, order, endpoint)
	if err != nil || failure != "" {
		return nil, nil, failure, err
	}
	var attachments v1alpha1.ExternalIPAttachmentList
	if err := r.apiReader.List(ctx, &attachments, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel: labelValueTrue, autoCreatedForLabel: id, autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return nil, nil, "", err
	}
	if len(attachments.Items) == 0 {
		return nil, nil, "", nil
	}
	if len(attachments.Items) != 1 || !markerDNSAttachmentMatches(order, &attachments.Items[0], endpoint) {
		return nil, nil, "", fmt.Errorf("cannot prove ownership of the automatic %s attachment", endpoint)
	}
	attachment := &attachments.Items[0]
	ready, failure := markerDNSResourceReadiness(attachment, attachment.Status.Conditions, "ExternalIPAttachment")
	if !ready {
		return nil, nil, failure, nil
	}
	if ip == nil || ip.Labels[osacExternalIPIDLabel] != attachment.Spec.ExternalIP {
		return nil, nil, "", nil
	}
	return attachment, ip, "", nil
}

func markerDNSResourceReadiness(object client.Object, conditions []metav1.Condition, kind string) (bool, string) {
	state, message := networkFeedback(object, conditions)
	if state == networkFeedbackFailed {
		if message == "" {
			message = kind + " provisioning failed"
		}
		return false, message
	}
	return state == networkFeedbackReady, ""
}

func markerDNSExternalIPMatches(order *v1alpha1.ClusterOrder, ip *v1alpha1.ExternalIP, endpoint string) bool {
	id := order.Labels[osacClusterOrderIDLabel]
	tenant := order.Annotations[networktask.TenantAnnotation]
	return id != "" && tenant != "" && ip.Annotations[networktask.TenantAnnotation] == tenant &&
		ip.Annotations[ownerReferenceAnnotation] == id && ip.Labels[autoCreatedKindLabel] == autoCreatedKindCluster &&
		ip.Labels[autoCreatedLabel] == labelValueTrue && ip.Labels[autoCreatedForLabel] == id &&
		ip.Labels[autoCreatedEndpointLabel] == endpoint
}

func (r *ClusterOrderReconciler) markerDNSExternalIP(ctx context.Context, order *v1alpha1.ClusterOrder, endpoint string) (*v1alpha1.ExternalIP, string, error) {
	id := order.Labels[osacClusterOrderIDLabel]
	if id == "" {
		return nil, "", nil
	}
	var ips v1alpha1.ExternalIPList
	if err := r.apiReader.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel: labelValueTrue, autoCreatedForLabel: id, autoCreatedKindLabel: autoCreatedKindCluster,
		autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return nil, "", err
	}
	var match *v1alpha1.ExternalIP
	for i := range ips.Items {
		ip := &ips.Items[i]
		if !ip.DeletionTimestamp.IsZero() {
			continue
		}
		if match != nil || !markerDNSExternalIPMatches(order, ip, endpoint) {
			return nil, "", fmt.Errorf("cannot prove ownership of the automatic %s address", endpoint)
		}
		match = ip
	}
	if match == nil {
		return nil, "", nil
	}
	ready, failure := markerDNSResourceReadiness(match, match.Status.Conditions, "ExternalIP")
	if !ready || match.Status.Address == "" || match.Labels[osacExternalIPIDLabel] == "" {
		return nil, failure, nil
	}
	return match, "", nil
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
	var attachment *v1alpha1.ExternalIPAttachment
	var ip *v1alpha1.ExternalIP
	var failure string
	var err error
	if endpoint == autoCreatedEndpointIngress {
		ip, failure, err = r.markerDNSExternalIP(ctx, order, endpoint)
	} else {
		attachment, ip, failure, err = r.markerDNSAttachment(ctx, order, endpoint)
	}
	if failure != "" {
		return false, endpointReasonExternalAccessFailed, failure, nil
	}
	if err != nil || ip == nil || hc.Name == "" || hc.Spec.DNS.BaseDomain == "" {
		return false, endpointReasonProgressing, pending, err
	}
	ownsMarker := markerDNSOwnsIdentity(state, order, hc, endpoint)
	if state == nil || state.Phase == dnsReleased {
		reason, message, err := r.reserveMarkerDNS(ctx, order, hc, endpoint, attachment, ip, ownsMarker)
		return false, reason, message, err
	}
	if !ownsMarker || (attachment != nil && state.AttachmentUID != string(attachment.UID)) ||
		state.ExternalIPRef != ip.Labels[osacExternalIPIDLabel] || state.ExternalIPUID != string(ip.UID) ||
		state.Address != ip.Status.Address {
		return false, endpointReasonDNSPublishFailed, "Current endpoint does not match the persisted DNS identity", nil
	}
	holdsReady, holdFailure, err := r.ensureMarkerDNSHolds(ctx, state, ip, attachment)
	if err != nil {
		return false, endpointReasonProgressing, "Holding the endpoint address for DNS cleanup", err
	}
	if holdFailure != "" {
		return false, endpointReasonDNSPublishFailed, holdFailure, nil
	}
	if !holdsReady {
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

func markerDNSOwnsIdentity(state *v1alpha1.ClusterEndpointDNSStatus, order *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster, endpoint string) bool {
	return state != nil && state.OrderUID == string(order.UID) && state.Kind == endpoint &&
		strings.EqualFold(state.HostedClusterName, hc.Name) &&
		strings.EqualFold(strings.TrimSuffix(state.BaseDomain, "."), strings.TrimSuffix(hc.Spec.DNS.BaseDomain, "."))
}

func (r *ClusterOrderReconciler) ensureMarkerDNSHolds(ctx context.Context, state *v1alpha1.ClusterEndpointDNSStatus, ip *v1alpha1.ExternalIP, attachment *v1alpha1.ExternalIPAttachment) (bool, string, error) {
	objects := []client.Object{ip}
	if attachment != nil {
		objects = append(objects, attachment)
	}
	ready := true
	for _, object := range objects {
		if controllerutil.ContainsFinalizer(object, clusterEndpointDNSFinalizer) {
			continue
		}
		// A missing hold is recoverable only before any launch reservation.
		if state.Phase != dnsReserved || state.AttemptID != "" {
			return false, "The persisted DNS endpoint no longer has its cleanup hold", nil
		}
		base := object.DeepCopyObject().(client.Object)
		controllerutil.AddFinalizer(object, clusterEndpointDNSFinalizer)
		if err := r.Patch(ctx, object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return false, "", err
		}
		ready = false
	}
	return ready, "", nil
}

func (r *ClusterOrderReconciler) reserveMarkerDNS(ctx context.Context, order *v1alpha1.ClusterOrder, hc *hypershiftv1beta1.HostedCluster, endpoint string, attachment *v1alpha1.ExternalIPAttachment, ip *v1alpha1.ExternalIP, ownsMarker bool) (string, string, error) {
	// The console hostname is longer than either marker owner. Check it
	// before reserving either endpoint to avoid a partial lifecycle.
	const maxDNSNameLength = 253
	if len(clusterConsoleDNSPrefix)+len(hc.Name)+1+len(strings.TrimSuffix(hc.Spec.DNS.BaseDomain, ".")) > maxDNSNameLength {
		return endpointReasonDNSPublishFailed, "HostedCluster base domain is too long for the generated console hostname", nil
	}
	slot := markerDNSSlot(order, endpoint)
	generation, predecessor := int64(1), int64(0)
	if state := *slot; state != nil {
		sameResource := state.ExternalIPUID == string(ip.UID)
		if attachment != nil {
			sameResource = state.AttachmentUID == string(attachment.UID)
		} else if sameResource && state.AttachmentUID != "" {
			// Ingress can keep the address while replacing its attachment.
			// Do not re-bootstrap it until the retired attachment has gone.
			old := &v1alpha1.ExternalIPAttachment{}
			err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: state.AttachmentNS, Name: state.AttachmentName}, old)
			if err != nil && !apierrors.IsNotFound(err) {
				return endpointReasonProgressing, "Checking the previous ingress attachment", err
			}
			if err == nil && string(old.UID) == state.AttachmentUID {
				return endpointReasonProgressing, "Waiting for the previous ingress attachment to be removed", nil
			}
			sameResource = false
		}
		if !ownsMarker || !state.ActivationConfirmed || !state.VerifiedRevocation || state.Generation < 1 || state.Generation == math.MaxInt64 ||
			sameResource {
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
		ExternalIPRef: ip.Labels[osacExternalIPIDLabel], ExternalIPName: ip.Name, ExternalIPNS: ip.Namespace,
		ExternalIPUID: string(ip.UID), Address: ip.Status.Address,
		Generation: generation, Predecessor: predecessor, Phase: dnsReserved,
	}
	if attachment != nil {
		(*slot).AttachmentName, (*slot).AttachmentNS, (*slot).AttachmentUID = attachment.Name, attachment.Namespace, string(attachment.UID)
	}
	for _, operation := range []string{dnsInitialize, dnsReplace, dnsPublish, dnsRevoke} {
		r.Engine.MarkForRerun(order, markerDNSTask(endpoint, operation), v1alpha1.NetworkJobManagerNone)
	}
	return endpointReasonProgressing, "Waiting for generation-aware endpoint DNS", r.patchMarkerDNSCheckpoint(ctx, base, order)
}

// holdPublishedIngressAttachment pins the ready attachment after bootstrap.
// Bootstrap does not wait for it, but the console URL must wait for its hold.
func (r *ClusterOrderReconciler) holdPublishedIngressAttachment(ctx context.Context, order *v1alpha1.ClusterOrder, attachment *v1alpha1.ExternalIPAttachment) (bool, error) {
	state := order.Status.IngressDNS
	if state.AttachmentUID == "" {
		base := order.DeepCopy()
		state.AttachmentName, state.AttachmentNS, state.AttachmentUID = attachment.Name, attachment.Namespace, string(attachment.UID)
		return false, r.patchMarkerDNSCheckpoint(ctx, base, order)
	}
	if state.AttachmentUID != string(attachment.UID) {
		return false, nil
	}
	if controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
		return true, nil
	}
	base := attachment.DeepCopy()
	controllerutil.AddFinalizer(attachment, clusterEndpointDNSFinalizer)
	if err := r.Patch(ctx, attachment, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return false, err
	}
	return true, nil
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
		if operation == dnsInitialize {
			if state.AttemptID != "" {
				state.PriorInitUncertain = true
			} else {
				state.FirstInitAttemptID = id.String()
			}
		}
		state.Operation, state.AttemptID = operation, id.String()
		input.AttemptID = state.AttemptID
		if operation == dnsPublish {
			return setEndpointDNSJobInputAddress(order, task, state.Address)
		}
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
			recordFirstMarkerDNSInitRejection(state, raw)
		}
	}
	return r.Engine.Run(ctx, order, req)
}

func recordFirstMarkerDNSInitRejection(state *v1alpha1.ClusterEndpointDNSStatus, raw json.RawMessage) {
	if state.Generation != 1 || (state.Phase != dnsReserved && state.Phase != dnsDeleting) {
		return
	}
	init := *state
	init.Operation, init.AttemptID = dnsInitialize, state.FirstInitAttemptID
	if !matchesMarkerDNSResult(raw, &init, "pre_write_rejected") {
		return
	}
	state.FirstInitPreWriteRejected = true
	// Once revoke can have written a marker, a late rejection is useful
	// evidence about initialize only. Releasing still needs verified cleanup.
	if state.Operation == dnsInitialize && state.AttemptID == init.AttemptID && !state.PriorInitUncertain {
		state.Phase = dnsRejected
	}
}

func (r *ClusterOrderReconciler) cleanupMarkerDNSEndpoint(ctx context.Context, order *v1alpha1.ClusterOrder, state *v1alpha1.ClusterEndpointDNSStatus) (bool, error) {
	if state.OrderUID != string(order.UID) {
		return false, fmt.Errorf("cannot prove ownership of the persisted %s DNS endpoint", state.Kind)
	}
	switch state.Phase {
	case dnsReleased:
		return true, nil
	case dnsVerified, dnsRejected:
		if err := r.releaseMarkerDNSHolds(ctx, order, state); err != nil {
			return false, err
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

func (r *ClusterOrderReconciler) releaseMarkerDNSHolds(ctx context.Context, order *v1alpha1.ClusterOrder, state *v1alpha1.ClusterEndpointDNSStatus) error {
	if state.AttachmentUID != "" {
		attachment := &v1alpha1.ExternalIPAttachment{}
		if err := r.releaseMarkerDNSHold(ctx, client.ObjectKey{Namespace: state.AttachmentNS, Name: state.AttachmentName},
			attachment, state.AttachmentUID, func() bool {
				return markerDNSAttachmentMatches(order, attachment, state.Kind) && attachment.Spec.ExternalIP == state.ExternalIPRef
			}); err != nil {
			return err
		}
	}
	ip := &v1alpha1.ExternalIP{}
	return r.releaseMarkerDNSHold(ctx, client.ObjectKey{Namespace: state.ExternalIPNS, Name: state.ExternalIPName},
		ip, state.ExternalIPUID, func() bool {
			return markerDNSExternalIPMatches(order, ip, state.Kind) && ip.Labels[osacExternalIPIDLabel] == state.ExternalIPRef
		})
}

func (r *ClusterOrderReconciler) releaseMarkerDNSHold(ctx context.Context, key client.ObjectKey, object client.Object, uid string, owns func() bool) error {
	if err := r.apiReader.Get(ctx, key, object); err != nil {
		return client.IgnoreNotFound(err)
	}
	if string(object.GetUID()) != uid {
		return nil
	}
	if !owns() {
		return fmt.Errorf("cannot prove ownership of the held DNS resource %s", key)
	}
	if !controllerutil.ContainsFinalizer(object, clusterEndpointDNSFinalizer) {
		return nil
	}
	base := object.DeepCopyObject().(client.Object)
	controllerutil.RemoveFinalizer(object, clusterEndpointDNSFinalizer)
	return r.Patch(ctx, object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}
