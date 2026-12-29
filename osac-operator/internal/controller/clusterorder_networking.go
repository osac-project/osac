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
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	clusterEndpointsJobTemplate  = "cluster-endpoints"
	serviceNetworkKubeconfig     = "service-network-admin-kubeconfig"
	fieldClusterOrder            = "cluster_order"
	fieldHostedClusterName       = "hosted_cluster_name"
	fieldHostedClusterBaseDomain = "hosted_cluster_base_domain"
	fieldExternalIP              = "external_ip"
	fieldHostedControlPlaneAPI   = "hosted_control_plane_api_server_url"
	guestClusterAPITimeout       = 15 * time.Second

	endpointReasonProvisioningDisabled           = "ProvisioningDisabled"
	endpointReasonAsExpected                     = "AsExpected"
	endpointReasonProgressing                    = "EndpointsProgressing"
	endpointReasonExternalAccessFailed           = "ExternalAccessFailed"
	endpointReasonIngressAllocation              = "IngressAllocationFailed"
	endpointReasonGuestIngressFailed             = "GuestIngressFailed"
	endpointReasonGuestIngressProgress           = "GuestIngressProgressing"
	endpointReasonDNSPublishFailed               = "DNSPublishFailed"
	endpointReasonEndpointsPublished             = "EndpointsPublished"
	clusterEndpointDNSFinalizer                  = "osac.openshift.io/cluster-endpoint-dns-finalizer"
	endpointDNSPrewriteRejection                 = "Cluster endpoint DNS publication rejected before DNS writes"
	endpointDNSInvalidInputPrewriteRejection     = "ClusterOrder BIND DNS rejected the persisted launch data."
	endpointProbeGracePollIntervals              = 3
	publishPublicDNSAPITask                      = "publish_public_dns_api"
	publishPublicDNSIngressTask                  = "publish_public_dns_ingress"
	removePublicDNSIngressTask                   = "remove_public_dns_ingress"
	endpointMessageWaitingForAPIIP               = "Waiting for the API ExternalIP attachment"
	endpointMessageWaitingForIngressIP           = "Waiting for the ingress ExternalIP attachment"
	endpointMessageWaitingForIngressIPAllocation = "Waiting for the ingress ExternalIP allocation"
	endpointMessageWaitingForGuestAPI            = "Waiting for the guest API to become usable"
	endpointMessageWaitingForCurrentDNSAddress   = "Waiting to republish ingress DNS for the current address"
)

var errClusterEndpointTenantMismatch = errors.New("cluster endpoint tenant mismatch")

// clusterOrderUsesEndpointLifecycle follows the resolved template capability
// copied to the ClusterOrder by Fulfillment. Templates without it keep their
// existing endpoint flows.
func clusterOrderUsesEndpointLifecycle(instance *v1alpha1.ClusterOrder) bool {
	return instance != nil && instance.Spec.SupportsAutomaticCaaSEndpoints
}

func clusterOrderUsesAutomaticEndpointLifecycle(instance *v1alpha1.ClusterOrder, requested bool) bool {
	return clusterOrderUsesEndpointLifecycle(instance) && requested
}

// clusterIngressAddress returns the immutable Fulfillment allocation for new
// orders. The status fallback keeps orders created before that field was added
// convergent while they finish their endpoint lifecycle.
func clusterIngressAddress(instance *v1alpha1.ClusterOrder) string {
	if instance == nil {
		return ""
	}
	if instance.Spec.IngressAllocatedAddress != "" {
		return instance.Spec.IngressAllocatedAddress
	}
	return instance.Status.IngressEndpoint
}

func clusterEndpointDNSPublicationEstablished(instance *v1alpha1.ClusterOrder) bool {
	if instance == nil {
		return false
	}
	for _, spec := range clusterEndpointDNSJobSpecs() {
		if state := *markerDNSSlot(instance, spec.endpoint); state != nil {
			// URLs can be withdrawn during a transient probe failure. A
			// bootstrap-only ingress marker is not a completed endpoint.
			if state.Phase != dnsPublished || state.AttachmentUID == "" {
				return false
			}
		} else if (spec.endpoint == autoCreatedEndpointAPI && instance.Status.APIURL == "") ||
			(spec.endpoint == autoCreatedEndpointIngress && instance.Status.ConsoleURL == "") {
			return false
		}
		job := networktask.FindJob(instance.Status.Jobs, spec.publishTask, v1alpha1.NetworkJobManagerNone)
		if job == nil || job.State != v1alpha1.NetworkJobStateSucceeded {
			return false
		}
	}
	return true
}

// endpointDNSPublishRejectedBeforeWrite reports a first attempt rejected before
// DNS writes. The supported-domain guard and BIND input validation both run
// before the provider operation. Deletion fencing can turn a still-Running
// attempt into Cancelled while the marker survives, so both terminal states qualify.
func endpointDNSPublishRejectedBeforeWrite(job *v1alpha1.NetworkJobStatus) bool {
	if job == nil || job.Attempt != 1 {
		return false
	}
	if !strings.HasPrefix(job.Message, endpointDNSPrewriteRejection) &&
		!strings.HasPrefix(job.Message, endpointDNSInvalidInputPrewriteRejection) {
		return false
	}
	return job.State == v1alpha1.NetworkJobStateFailed ||
		job.State == v1alpha1.NetworkJobStateCancelled
}

func clusterEndpointDNSPublicationMayHaveWritten(
	instance *v1alpha1.ClusterOrder,
	spec clusterEndpointDNSJobSpec,
) bool {
	if instance == nil {
		return false
	}
	job := networktask.FindJob(instance.Status.Jobs, spec.publishTask, v1alpha1.NetworkJobManagerNone)
	if job == nil {
		switch spec.endpoint {
		case autoCreatedEndpointAPI:
			return instance.Status.APIURL != "" || instance.Status.APIDNSRecordsPublishedTime != nil
		case autoCreatedEndpointIngress:
			return instance.Status.ConsoleURL != ""
		default:
			return false
		}
	}
	if !endpointDNSPublishRejectedBeforeWrite(job) {
		return true
	}
	// The marker is returned only by the supported-domain guard, before any
	// provider call. An attempt after the first may follow a partial write from
	// an earlier attempt, so it must still be cleaned up.
	switch spec.endpoint {
	case autoCreatedEndpointAPI:
		return instance.Status.APIURL != "" || instance.Status.APIDNSRecordsPublishedTime != nil
	case autoCreatedEndpointIngress:
		return instance.Status.ConsoleURL != ""
	default:
		return true
	}
}

func clusterOrderHasTransientEndpointProbeFailure(
	instance *v1alpha1.ClusterOrder,
	priorPhase v1alpha1.ClusterOrderPhaseType,
	now time.Time,
	grace time.Duration,
) bool {
	if instance == nil || priorPhase != v1alpha1.ClusterOrderPhaseReady ||
		!clusterEndpointDNSPublicationEstablished(instance) || grace <= 0 {
		return false
	}
	endpoints := apimeta.FindStatusCondition(instance.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionEndpointsReady))
	if endpoints == nil || endpoints.Status != metav1.ConditionFalse {
		return false
	}
	management := apimeta.FindStatusCondition(instance.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
	if management != nil && management.Status == metav1.ConditionFalse {
		switch management.Reason {
		case managementPublicationProbeFailed:
			return conditionWithinEndpointProbeGrace(management, now, grace)
		case managementPublicationVIPChanged:
			return false
		}
	}
	return endpoints.Reason == endpointReasonGuestIngressProgress &&
		conditionWithinEndpointProbeGrace(endpoints, now, grace)
}

func conditionWithinEndpointProbeGrace(condition *metav1.Condition, now time.Time, grace time.Duration) bool {
	if condition == nil || condition.LastTransitionTime.IsZero() || grace <= 0 {
		return false
	}
	elapsed := now.Sub(condition.LastTransitionTime.Time)
	return elapsed >= 0 && elapsed <= grace
}

type fulfillmentClusterLookup struct {
	loaded  bool
	cluster *privatev1.Cluster
}

// lookupFulfillmentCluster returns the Cluster for the order and records the
// result so endpoint reconciliation and attachment reconciliation share one
// Fulfillment read during a reconcile.
func (r *ClusterOrderReconciler) lookupFulfillmentCluster(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	lookup *fulfillmentClusterLookup,
) (*privatev1.Cluster, error) {
	if lookup != nil && lookup.loaded {
		return lookup.cluster, nil
	}
	cluster, err := r.getFulfillmentCluster(ctx, instance)
	if err != nil {
		return nil, err
	}
	if lookup != nil {
		lookup.cluster = cluster
		lookup.loaded = true
	}
	return cluster, nil
}

func (r *ClusterOrderReconciler) getFulfillmentCluster(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (*privatev1.Cluster, error) {
	if r.ClustersClient == nil || instance.Labels[osacClusterOrderIDLabel] == "" {
		return nil, nil
	}
	response, err := r.ClustersClient.Get(ctx, privatev1.ClustersGetRequest_builder{
		Id: instance.Labels[osacClusterOrderIDLabel],
	}.Build())
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return response.GetObject(), nil
}

// usesMarkerAwareEndpointDNS keeps persisted marker checkpoints authoritative
// and does not adopt legacy publications when the flag is enabled.
func (r *ClusterOrderReconciler) usesMarkerAwareEndpointDNS(instance *v1alpha1.ClusterOrder, endpoint string) bool {
	return *markerDNSSlot(instance, endpoint) != nil || (r.MarkerAwareEndpointDNS &&
		!clusterEndpointDNSPublicationMayHaveWritten(instance, clusterEndpointDNSJobSpecs(endpoint)[0]))
}

func (r *ClusterOrderReconciler) reportMissingHostedCluster(instance *v1alpha1.ClusterOrder) {
	instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionManagementPublicationReady),
		metav1.ConditionFalse, "Waiting for the HostedCluster", managementPublicationPending)
	if r.Engine == nil || !r.Engine.ProvisioningEnabled() {
		setClusterEndpointCondition(instance, metav1.ConditionTrue,
			endpointReasonProvisioningDisabled, "Provider networking is disabled")
	} else {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonProgressing, "Waiting for the HostedCluster")
	}
}

// reconcileClusterEndpointLifecycle owns endpoint discovery, ingress
// reservation and the manager-free endpoint/DNS jobs for standard CaaS.
func (r *ClusterOrderReconciler) reconcileClusterEndpointLifecycle(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
	autoExternalAccess bool,
	fulfillmentDeleting ...bool,
) error {
	if r.usesMarkerAwareEndpointDNS(instance, autoCreatedEndpointIngress) {
		// Only final ingress publication sets the console URL, after the
		// current DNS state and attachment hold are confirmed. Never keep a
		// URL from an earlier pass when that publication does not run.
		instance.Status.ConsoleURL = ""
	}
	if hc == nil {
		r.reportMissingHostedCluster(instance)
		return nil
	}

	managementAPIReady, err := r.reconcileManagementPublication(ctx, instance, hc)
	if err != nil {
		return err
	}
	if r.Engine == nil || !r.Engine.ProvisioningEnabled() {
		setClusterEndpointCondition(instance, metav1.ConditionTrue,
			endpointReasonProvisioningDisabled, "Provider networking is disabled")
		return nil
	}
	if !managementAPIReady {
		condition := apimeta.FindStatusCondition(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
		message := "Waiting for the management API publication checks"
		if condition != nil && condition.Message != "" {
			message = condition.Message
		}
		setClusterEndpointCondition(instance, metav1.ConditionFalse, endpointReasonProgressing, message)
		return nil
	}
	if !autoExternalAccess {
		setClusterEndpointCondition(instance, metav1.ConditionFalse, endpointReasonExternalAccessFailed,
			"Automatic API and ingress external access is required for CaaS with provider networking enabled")
		return nil
	}
	if len(fulfillmentDeleting) > 0 && fulfillmentDeleting[0] {
		setClusterEndpointCondition(instance, metav1.ConditionFalse, endpointReasonProgressing,
			"Waiting for Fulfillment endpoint cleanup")
		return nil
	}

	apiDNSReady, apiReason, apiMessage, err := r.publishClusterAPIEndpointDNS(ctx, instance, hc)
	if err != nil {
		return err
	}
	if apiDNSReady {
		// Assisted-service requires the apps wildcard to resolve before the
		// agent provider will select a Day 2 worker. Publish it to the reserved
		// ingress ExternalIP now; the later ingress attachment activates DNAT
		// once guest MetalLB has the reserved address.
		ingressBootstrapDNSReady, ingressBootstrapReason, ingressBootstrapMessage, err :=
			r.publishClusterIngressBootstrapDNS(ctx, instance, hc)
		if err != nil {
			return err
		}
		if !ingressBootstrapDNSReady {
			setClusterEndpointCondition(instance, metav1.ConditionFalse,
				ingressBootstrapReason, ingressBootstrapMessage)
			return nil
		}
	}

	guestClient, guestReadyNode, guestAPIUsable, err := r.guestClusterClient(ctx, hc)
	if err != nil {
		return err
	}
	ingressConfigured := false
	ingressReason := endpointReasonGuestIngressProgress
	ingressMessage := endpointMessageWaitingForGuestAPI
	if guestAPIUsable {
		ingressConfigured, err = r.reconcileClusterGuestIngress(ctx, instance, hc, guestClient, guestReadyNode)
		if err != nil {
			return err
		}
		if !ingressConfigured {
			if condition := apimeta.FindStatusCondition(instance.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionEndpointsReady)); condition != nil {
				ingressReason = condition.Reason
				ingressMessage = condition.Message
			}
		}
	} else {
		setClusterEndpointCondition(instance, metav1.ConditionFalse, ingressReason, ingressMessage)
	}

	ingressDNSReady := false
	if ingressConfigured && apiDNSReady {
		ingressDNSReady, ingressReason, ingressMessage, err = r.publishClusterIngressEndpointDNS(ctx, instance, hc)
		if err != nil {
			return err
		}
	} else if ingressConfigured && !apiDNSReady {
		// Final ingress publication must not reuse a successful job while the
		// API DNS publication is stale or a base-domain transition is pending.
		ingressReason = endpointReasonProgressing
		ingressMessage = "Waiting for API DNS publication before publishing ingress DNS"
	}
	if apiDNSReady && ingressDNSReady {
		setClusterEndpointCondition(instance, metav1.ConditionTrue,
			endpointReasonEndpointsPublished, "API and ingress endpoints are attached and published")
		return nil
	}
	if !apiDNSReady {
		setClusterEndpointCondition(instance, metav1.ConditionFalse, apiReason, apiMessage)
	} else {
		setClusterEndpointCondition(instance, metav1.ConditionFalse, ingressReason, ingressMessage)
	}
	return nil
}

func (r *ClusterOrderReconciler) reconcileClusterGuestIngress(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
	guestClient kubernetes.Interface,
	guestReadyNode bool,
) (bool, error) {
	subnet, _, err := r.clusterEndpointSubnet(ctx, instance)
	if err != nil {
		if isClusterEndpointTenantMismatch(err) {
			setClusterEndpointCondition(instance, metav1.ConditionFalse,
				endpointReasonExternalAccessFailed, err.Error())
			return false, nil
		}
		return false, err
	}
	if subnet == nil || !isReady(subnet) || subnet.Status.IPAM == nil {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress, "Waiting for the cluster Subnet IPAM layout")
		return false, nil
	}
	allocatedAddress := clusterIngressAddress(instance)
	if allocatedAddress == "" {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress,
			"Waiting for the Fulfillment ingress address allocation")
		return false, nil
	}
	if err := validateCommittedClusterIngressAddress(allocatedAddress, subnet); err != nil {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonIngressAllocation, err.Error())
		return false, nil
	}

	if !guestReadyNode {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress, "Waiting for a Ready guest node before configuring ingress")
		return false, nil
	}

	apiService, err := r.hostedControlPlaneAPIServerService(ctx, hc)
	if err != nil {
		return false, err
	}
	apiServerURL, apiServiceReady := serviceNetworkAPIServerURL(hc, apiService)
	if !apiServiceReady {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress, "Waiting for the in-hub kube-apiserver Service")
		return false, nil
	}

	configureOutcome, err := r.runClusterEndpointJob(ctx, instance, "configure_guest_ingress", map[string]any{
		fieldClusterOrder:                clusterEndpointOrderVars(instance),
		"hosted_control_plane_namespace": hostedControlPlaneNamespace(hc),
		fieldHostedControlPlaneAPI:       apiServerURL,
		"ingress_allocated_address":      allocatedAddress,
	}, false)
	if err != nil {
		return false, err
	}
	if configureOutcome.Failed() {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressFailed, configureOutcome.Entry.Message)
		return false, nil
	}
	if !configureOutcome.Succeeded() {
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress, endpointJobMessage(configureOutcome, "Configuring guest ingress"))
		return false, nil
	}

	ingressAddress, err := guestIngressServiceAddress(ctx, guestClient)
	if err != nil {
		return false, err
	}
	if ingressAddress == "" || ingressAddress != allocatedAddress {
		// For new orders the Fulfillment allocation is durable in spec and the
		// observed endpoint can be refreshed. Legacy orders have only the status
		// value; retain it while the guest Service is temporarily unavailable so
		// the endpoint does not lose its allocation fallback.
		if instance.Spec.IngressAllocatedAddress != "" {
			instance.Status.IngressEndpoint = ""
		}
		setClusterEndpointCondition(instance, metav1.ConditionFalse,
			endpointReasonGuestIngressProgress, "Waiting for the ingress Service to use its reserved address")
		return false, nil
	}
	instance.Status.IngressEndpoint = ingressAddress
	return true, nil
}

func validateCommittedClusterIngressAddress(address string, subnet *v1alpha1.Subnet) error {
	parsed, err := netip.ParseAddr(address)
	if err != nil || !parsed.Is4() || parsed.String() != address {
		return fmt.Errorf("fulfillment-assigned guest ingress address is missing or not canonical IPv4")
	}
	if subnet == nil || subnet.Status.IPAM == nil || len(subnet.Status.IPAM.LBVIPIPv4CIDRs) == 0 {
		return fmt.Errorf("subnet has no recorded load-balancer VIP range")
	}
	for _, value := range subnet.Status.IPAM.LBVIPIPv4CIDRs {
		prefix, parseErr := netip.ParsePrefix(value)
		if parseErr != nil || !prefix.Addr().Is4() || prefix != prefix.Masked() {
			return fmt.Errorf("subnet has an invalid recorded load-balancer VIP range")
		}
		if prefix.Contains(parsed) {
			return nil
		}
	}
	return fmt.Errorf("fulfillment-assigned guest ingress address is outside the subnet load-balancer VIP ranges")
}

func (r *ClusterOrderReconciler) publishClusterAPIEndpointDNS(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
) (bool, string, string, error) {
	if r.usesMarkerAwareEndpointDNS(instance, autoCreatedEndpointAPI) {
		ready, reason, message, err := r.reconcileMarkerDNSPublication(ctx, instance, hc, autoCreatedEndpointAPI)
		if ready {
			if instance.Status.APIDNSRecordsPublishedTime == nil {
				now := metav1.Now()
				instance.Status.APIDNSRecordsPublishedTime = &now
			}
			instance.Status.APIURL = fmt.Sprintf("https://api.%s.%s:%d", hc.Name, hc.Spec.DNS.BaseDomain, hc.Status.ControlPlaneEndpoint.Port)
		}
		return ready, reason, message, err
	}
	apiReady, apiIP, apiFailure, err := r.externalEndpointReady(ctx, instance, autoCreatedEndpointAPI)
	if err != nil {
		return false, endpointReasonProgressing, endpointMessageWaitingForAPIIP, err
	}
	if apiFailure != "" {
		return false, endpointReasonExternalAccessFailed, apiFailure, nil
	}
	if !apiReady {
		return false, endpointReasonProgressing, endpointMessageWaitingForAPIIP, nil
	}
	held, err := r.ensureAutomaticEndpointDNSHold(ctx, instance, autoCreatedEndpointAPI)
	if err != nil {
		return false, endpointReasonProgressing, "Holding the API ExternalIP for DNS cleanup", err
	}
	if !held {
		return false, endpointReasonProgressing, endpointMessageWaitingForAPIIP, nil
	}
	hostedClusterName, nameError := endpointDNSHostedClusterNameForPublication(
		instance, hc, autoCreatedEndpointAPI)
	if nameError != "" {
		return false, endpointReasonDNSPublishFailed, nameError, nil
	}
	r.markEndpointDNSRemovalForNextPublication(instance, autoCreatedEndpointAPI, apiIP)
	if !r.endpointDNSJobAddressCurrent(instance, publishPublicDNSAPITask, apiIP) {
		return false, endpointReasonProgressing, "Waiting to republish API DNS for the current address", nil
	}
	previousAttempt := int32(0)
	previousAttemptSet := false
	previousAttemptSucceeded := false
	if previous := networktask.FindJob(instance.Status.Jobs, publishPublicDNSAPITask, v1alpha1.NetworkJobManagerNone); previous != nil {
		previousAttempt = previous.Attempt
		previousAttemptSet = true
		previousAttemptSucceeded = previous.State == v1alpha1.NetworkJobStateSucceeded
	}
	instance.SetClusterReferenceHostedClusterName(hc.Name)
	apiDNS, err := r.runClusterEndpointJob(ctx, instance, "publish_public_dns_api", map[string]any{
		fieldClusterOrder:            clusterEndpointOrderVars(instance),
		fieldHostedClusterName:       hostedClusterName,
		fieldExternalIP:              map[string]any{fieldAddress: apiIP},
		fieldHostedClusterBaseDomain: hc.Spec.DNS.BaseDomain,
	}, false, func() error {
		return setEndpointDNSJobInputAddress(instance, publishPublicDNSAPITask, apiIP)
	})
	if err != nil {
		return false, endpointReasonProgressing, "Publishing API DNS records", err
	}
	if apiDNS.Failed() {
		return false, endpointReasonDNSPublishFailed, apiDNS.Entry.Message, nil
	}
	if !apiDNS.Succeeded() {
		return false, endpointReasonProgressing, endpointJobMessage(apiDNS, "Publishing API DNS records"), nil
	}
	current, err := r.endpointDNSPublicationAddressCurrent(ctx, instance, autoCreatedEndpointAPI,
		publishPublicDNSAPITask, apiIP, true)
	if err != nil {
		return false, endpointReasonProgressing, "Checking the current API DNS address", err
	}
	if !current {
		return false, endpointReasonProgressing, "Waiting to republish API DNS for the current address", nil
	}
	markEndpointDNSPublishedAddress(instance, autoCreatedEndpointAPI, apiIP)
	if instance.Status.APIDNSRecordsPublishedTime == nil || !previousAttemptSet ||
		!previousAttemptSucceeded || apiDNS.Entry.Attempt != previousAttempt {
		now := metav1.NewTime(time.Now())
		instance.Status.APIDNSRecordsPublishedTime = &now
	}
	if hc.Spec.DNS.BaseDomain != "" {
		instance.Status.APIURL = fmt.Sprintf("https://api.%s.%s:%d",
			hostedClusterName, hc.Spec.DNS.BaseDomain, hc.Status.ControlPlaneEndpoint.Port)
	}

	return true, endpointReasonAsExpected, "API DNS records are published", nil
}

// publishClusterIngressBootstrapDNS publishes the reserved ingress ExternalIP
// before a worker joins. Assisted-service validates the apps DNS name before
// the Agent provider selects the worker, while guest MetalLB cannot claim the
// ingress address until that worker is Ready. Holding the ExternalIP until DNS
// cleanup keeps the early record from outliving its allocated address.
func (r *ClusterOrderReconciler) publishClusterIngressBootstrapDNS(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
) (bool, string, string, error) {
	if r.usesMarkerAwareEndpointDNS(instance, autoCreatedEndpointIngress) {
		return r.reconcileMarkerDNSPublication(ctx, instance, hc, autoCreatedEndpointIngress)
	}
	ingressReady, ingressIP, ingressFailure, err := r.externalEndpointAddressReady(ctx, instance, autoCreatedEndpointIngress)
	if err != nil {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIPAllocation, err
	}
	if ingressFailure != "" {
		return false, endpointReasonExternalAccessFailed, ingressFailure, nil
	}
	if !ingressReady || ingressIP == "" {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIPAllocation, nil
	}
	// Snapshot before name validation, which pins the HostedCluster name on the
	// in-memory object. The identity patch must carry both the name and the base
	// domain so the name is durable before the publish job can run.
	identityBase := instance.DeepCopy()
	hostedClusterName, nameError := endpointDNSHostedClusterNameForPublication(
		instance, hc, autoCreatedEndpointIngress)
	if nameError != "" {
		return false, endpointReasonDNSPublishFailed, nameError, nil
	}
	storedBaseDomain := clusterEndpointDNSBaseDomainFromStatus(instance)
	if clusterEndpointDNSPublicationMayHaveWritten(instance,
		clusterEndpointDNSJobSpec{endpoint: autoCreatedEndpointIngress, publishTask: publishPublicDNSIngressTask}) &&
		(storedBaseDomain == "" || storedBaseDomain != hc.Spec.DNS.BaseDomain) {
		if storedBaseDomain == "" {
			return false, endpointReasonDNSPublishFailed,
				"HostedCluster DNS base domain is unknown while ingress DNS records may exist; remove published DNS before publishing a new domain", nil
		}
		return false, endpointReasonDNSPublishFailed,
			fmt.Sprintf("HostedCluster DNS base domain changed from %q to %q while ingress DNS records may exist; remove published DNS before changing the base domain", storedBaseDomain, hc.Spec.DNS.BaseDomain), nil
	}
	if err := r.persistIngressDNSPublicationIdentity(ctx, identityBase, instance, hc.Name, hc.Spec.DNS.BaseDomain); err != nil {
		return false, endpointReasonProgressing, "Persisting ingress DNS publication identity", err
	}

	held, err := r.ensureAutomaticIngressExternalIPDNSHold(ctx, instance, ingressIP)
	if err != nil {
		return false, endpointReasonProgressing, "Holding the ingress ExternalIP for DNS cleanup", err
	}
	if !held {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIPAllocation, nil
	}
	r.markEndpointDNSRemovalForNextPublication(instance, autoCreatedEndpointIngress, ingressIP)
	if !r.endpointDNSJobAddressCurrent(instance, publishPublicDNSIngressTask, ingressIP) {
		return false, endpointReasonProgressing, endpointMessageWaitingForCurrentDNSAddress, nil
	}
	instance.SetClusterReferenceHostedClusterName(hc.Name)
	ingressDNS, err := r.runClusterEndpointJob(ctx, instance, "publish_public_dns_ingress", map[string]any{
		fieldClusterOrder:            clusterEndpointOrderVars(instance),
		fieldHostedClusterName:       hostedClusterName,
		fieldExternalIP:              map[string]any{fieldAddress: ingressIP},
		fieldHostedClusterBaseDomain: hc.Spec.DNS.BaseDomain,
	}, false, func() error {
		return setEndpointDNSJobInputAddress(instance, publishPublicDNSIngressTask, ingressIP)
	})
	if err != nil {
		return false, endpointReasonProgressing, "Publishing ingress bootstrap DNS record", err
	}
	if ingressDNS.Failed() {
		return false, endpointReasonDNSPublishFailed, ingressDNS.Entry.Message, nil
	}
	if !ingressDNS.Succeeded() {
		return false, endpointReasonProgressing,
			endpointJobMessage(ingressDNS, "Publishing ingress bootstrap DNS record"), nil
	}
	current, err := r.endpointDNSPublicationAddressCurrent(ctx, instance, autoCreatedEndpointIngress,
		publishPublicDNSIngressTask, ingressIP, false)
	if err != nil {
		return false, endpointReasonProgressing, "Checking the current ingress bootstrap DNS address", err
	}
	if !current {
		return false, endpointReasonProgressing, endpointMessageWaitingForCurrentDNSAddress, nil
	}
	markEndpointDNSPublishedAddress(instance, autoCreatedEndpointIngress, ingressIP)
	return true, endpointReasonAsExpected, "Ingress bootstrap DNS record is published", nil
}

const clusterConsoleDNSPrefix = "console-openshift-console.apps."

func (r *ClusterOrderReconciler) publishClusterIngressEndpointDNS(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
) (bool, string, string, error) {
	if r.usesMarkerAwareEndpointDNS(instance, autoCreatedEndpointIngress) {
		// Bootstrap publishes DNS before DNAT is configured. Do not expose a
		// console URL until the attachment for that same address is ready.
		instance.Status.ConsoleURL = ""
		attachment, ip, failure, err := r.markerDNSAttachment(ctx, instance, autoCreatedEndpointIngress)
		if failure != "" {
			return false, endpointReasonExternalAccessFailed, failure, nil
		}
		if err != nil || attachment == nil || ip == nil {
			return false, endpointReasonProgressing, endpointMessageWaitingForIngressIP, err
		}
		ready, reason, message, err := r.reconcileMarkerDNSPublication(ctx, instance, hc, autoCreatedEndpointIngress)
		if ready && instance.Status.IngressDNS.ExternalIPUID == string(ip.UID) {
			held, err := r.holdPublishedIngressAttachment(ctx, instance, attachment)
			if err != nil || !held {
				return false, endpointReasonProgressing, "Holding the ingress attachment for DNS cleanup", err
			}
			instance.Status.ConsoleURL = fmt.Sprintf("https://%s%s.%s", clusterConsoleDNSPrefix, hc.Name, hc.Spec.DNS.BaseDomain)
		} else if ready {
			return false, endpointReasonProgressing, endpointMessageWaitingForCurrentDNSAddress, nil
		}
		return ready, reason, message, err
	}
	ingressReady, ingressIP, ingressFailure, err := r.externalEndpointReady(ctx, instance, autoCreatedEndpointIngress)
	if err != nil {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIP, err
	}
	if ingressFailure != "" {
		return false, endpointReasonExternalAccessFailed, ingressFailure, nil
	}
	if !ingressReady {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIP, nil
	}
	held, err := r.ensureAutomaticEndpointDNSHold(ctx, instance, autoCreatedEndpointIngress)
	if err != nil {
		return false, endpointReasonProgressing, "Holding the ingress ExternalIP for DNS cleanup", err
	}
	if !held {
		return false, endpointReasonProgressing, endpointMessageWaitingForIngressIP, nil
	}
	hostedClusterName, nameError := endpointDNSHostedClusterNameForPublication(
		instance, hc, autoCreatedEndpointIngress)
	if nameError != "" {
		return false, endpointReasonDNSPublishFailed, nameError, nil
	}
	r.markEndpointDNSRemovalForNextPublication(instance, autoCreatedEndpointIngress, ingressIP)
	if !r.endpointDNSJobAddressCurrent(instance, publishPublicDNSIngressTask, ingressIP) {
		return false, endpointReasonProgressing, endpointMessageWaitingForCurrentDNSAddress, nil
	}
	instance.SetClusterReferenceHostedClusterName(hc.Name)
	ingressDNS, err := r.runClusterEndpointJob(ctx, instance, "publish_public_dns_ingress", map[string]any{
		fieldClusterOrder:            clusterEndpointOrderVars(instance),
		fieldHostedClusterName:       hostedClusterName,
		fieldExternalIP:              map[string]any{fieldAddress: ingressIP},
		fieldHostedClusterBaseDomain: hc.Spec.DNS.BaseDomain,
	}, false, func() error {
		return setEndpointDNSJobInputAddress(instance, publishPublicDNSIngressTask, ingressIP)
	})
	if err != nil {
		return false, endpointReasonProgressing, "Publishing ingress DNS record", err
	}
	if ingressDNS.Failed() {
		return false, endpointReasonDNSPublishFailed, ingressDNS.Entry.Message, nil
	}
	if !ingressDNS.Succeeded() {
		return false, endpointReasonProgressing, endpointJobMessage(ingressDNS, "Publishing ingress DNS record"), nil
	}
	current, err := r.endpointDNSPublicationAddressCurrent(ctx, instance, autoCreatedEndpointIngress,
		publishPublicDNSIngressTask, ingressIP, true)
	if err != nil {
		return false, endpointReasonProgressing, "Checking the current ingress DNS address", err
	}
	if !current {
		return false, endpointReasonProgressing, endpointMessageWaitingForCurrentDNSAddress, nil
	}
	markEndpointDNSPublishedAddress(instance, autoCreatedEndpointIngress, ingressIP)
	if hc.Spec.DNS.BaseDomain != "" {
		instance.Status.ConsoleURL = fmt.Sprintf("https://%s%s.%s",
			clusterConsoleDNSPrefix, hostedClusterName, hc.Spec.DNS.BaseDomain)
	}
	return true, endpointReasonAsExpected, "Ingress DNS record is published", nil
}

func (r *ClusterOrderReconciler) hostedControlPlaneAPIServerService(
	ctx context.Context, hc *hypershiftv1beta1.HostedCluster,
) (*corev1.Service, error) {
	service := &corev1.Service{}
	err := r.Get(ctx, client.ObjectKey{Namespace: hostedControlPlaneNamespace(hc), Name: "kube-apiserver"}, service)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get HostedControlPlane kube-apiserver Service: %w", err)
	}
	return service, nil
}

func hostedControlPlaneNamespace(hc *hypershiftv1beta1.HostedCluster) string {
	return hc.Namespace + "-" + hc.Name
}

func serviceNetworkAPIServerURL(
	hc *hypershiftv1beta1.HostedCluster,
	service *corev1.Service,
) (string, bool) {
	if hc == nil || service == nil || hc.Status.ControlPlaneEndpoint.Port == 0 {
		return "", false
	}
	_, port, check := managementAPIVIP(service, hc.Status.ControlPlaneEndpoint.Port)
	if !check.ready {
		return "", false
	}
	return fmt.Sprintf("https://kube-apiserver.%s.svc:%d", service.Namespace, port), true
}

func (r *ClusterOrderReconciler) guestClusterClient(
	ctx context.Context, hc *hypershiftv1beta1.HostedCluster,
) (kubernetes.Interface, bool, bool, error) {
	if hc == nil || !hostedClusterControlPlaneIsAvailable(hc) {
		return nil, false, false, nil
	}
	secret := &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Namespace: hostedControlPlaneNamespace(hc), Name: serviceNetworkKubeconfig}, secret)
	if apierrors.IsNotFound(err) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("get HostedControlPlane service-network kubeconfig: %w", err)
	}
	data := secret.Data["kubeconfig"]
	if len(data) == 0 {
		// Treat an unpublished payload like an unpublished Secret. The endpoint
		// lifecycle keeps its existing poll until the guest API is usable.
		return nil, false, false, nil
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return nil, false, false, fmt.Errorf("parse HostedControlPlane service-network kubeconfig: %w", err)
	}
	service, err := r.hostedControlPlaneAPIServerService(ctx, hc)
	if err != nil {
		return nil, false, false, err
	}
	apiServerURL, serviceReady := serviceNetworkAPIServerURL(hc, service)
	if !serviceReady {
		return nil, false, false, nil
	}
	// The in-hub kubeconfig uses the short Service name, which is only
	// resolvable from the HostedControlPlane namespace. The ClusterOrder
	// controller reaches the same in-hub API through the Service FQDN.
	config.Host = apiServerURL
	config.TLSClientConfig.ServerName = ""
	config.Timeout = guestClusterAPITimeout
	guestClient, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, false, false, fmt.Errorf("create guest API client: %w", err)
	}
	nodes, err := guestClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 100})
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, false, ctx.Err()
		}
		if apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) ||
			apierrors.IsTooManyRequests(err) || isGuestAPITransportError(err) {
			return guestClient, false, false, nil
		}
		return nil, false, false, fmt.Errorf("query guest API through service network: %w", err)
	}
	ready := false
	for _, node := range nodes.Items {
		for _, condition := range node.Status.Conditions {
			if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
				ready = true
				break
			}
		}
		if ready {
			break
		}
	}
	return guestClient, ready, true, nil
}

func isGuestAPITransportError(err error) bool {
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded)
}

func guestIngressServiceAddress(ctx context.Context, guestClient kubernetes.Interface) (string, error) {
	if guestClient == nil {
		return "", nil
	}
	service, err := guestClient.CoreV1().Services("openshift-ingress").Get(ctx, "external-ingress", metav1.GetOptions{})
	if err != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		if apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) ||
			apierrors.IsTooManyRequests(err) || isGuestAPITransportError(err) {
			return "", nil
		}
		return "", fmt.Errorf("get guest external-ingress Service: %w", err)
	}
	for _, ingress := range service.Status.LoadBalancer.Ingress {
		address, parseErr := netip.ParseAddr(ingress.IP)
		if parseErr == nil && address.Is4() {
			return address.String(), nil
		}
	}
	return "", nil
}

func (r *ClusterOrderReconciler) clusterEndpointSubnet(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (*v1alpha1.Subnet, *v1alpha1.VirtualNetwork, error) {
	if instance.Spec.NetworkAttachment == nil || instance.Spec.NetworkAttachment.SubnetRef == "" || r.NetworkingNamespace == "" {
		return nil, nil, nil
	}
	subnetRef := instance.Spec.NetworkAttachment.SubnetRef
	subnets := &v1alpha1.SubnetList{}
	if err := r.List(ctx, subnets, client.InNamespace(r.NetworkingNamespace),
		client.MatchingLabels{osacSubnetIDLabel: subnetRef}); err != nil {
		return nil, nil, fmt.Errorf("list cluster endpoint Subnet %q: %w", subnetRef, err)
	}
	if len(subnets.Items) > 1 {
		return nil, nil, fmt.Errorf("multiple Subnets have API ID %q", subnetRef)
	}
	var subnet *v1alpha1.Subnet
	if len(subnets.Items) == 1 {
		subnet = &subnets.Items[0]
	} else {
		// Accept the earlier name-form ClusterOrder shape during rollout; new
		// Fulfillment orders carry the immutable Subnet API ID.
		subnet = &v1alpha1.Subnet{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: r.NetworkingNamespace, Name: subnetRef}, subnet); err != nil {
			if apierrors.IsNotFound(err) {
				// Older fulfillment records may carry the tenant default reference
				// (default-ipv4), while the Kubernetes Subnet object was created
				// with a generated name. Resolve that legacy reference only when
				// there is exactly one ready Subnet for the order's tenant; this
				// avoids guessing when a tenant has multiple networks.
				if subnetRef != "default-ipv4" {
					return nil, nil, nil
				}
				allSubnets := &v1alpha1.SubnetList{}
				if listErr := r.List(ctx, allSubnets, client.InNamespace(r.NetworkingNamespace)); listErr != nil {
					return nil, nil, fmt.Errorf("list tenant default Subnets: %w", listErr)
				}
				tenant := instance.GetAnnotations()[networktask.TenantAnnotation]
				matches := make([]v1alpha1.Subnet, 0, 1)
				for i := range allSubnets.Items {
					candidate := allSubnets.Items[i]
					if candidate.GetAnnotations()[networktask.TenantAnnotation] != tenant ||
						candidate.GetLabels()["osac.openshift.io/default"] != labelValueTrue ||
						!isReady(&candidate) || candidate.Status.IPAM == nil {
						continue
					}
					matches = append(matches, candidate)
				}
				if len(matches) != 1 {
					return nil, nil, nil
				}
				subnet = &matches[0]
			} else {
				return nil, nil, fmt.Errorf("get cluster endpoint Subnet %q: %w", subnetRef, err)
			}
		}
	}
	virtualNetwork, err := findVirtualNetwork(ctx, r.Client, r.NetworkingNamespace, subnet.Spec.VirtualNetwork)
	if err != nil {
		return nil, nil, err
	}
	tenant := instance.GetAnnotations()[networktask.TenantAnnotation]
	if tenant == "" || subnet.GetAnnotations()[networktask.TenantAnnotation] != tenant {
		return nil, nil, fmt.Errorf("%w: ClusterOrder %q and Subnet %q must belong to the same tenant",
			errClusterEndpointTenantMismatch, instance.Name, subnet.Name)
	}
	if virtualNetwork != nil && virtualNetwork.GetAnnotations()[networktask.TenantAnnotation] != tenant {
		return nil, nil, fmt.Errorf("%w: ClusterOrder %q, Subnet %q and VirtualNetwork %q must belong to the same tenant",
			errClusterEndpointTenantMismatch, instance.Name, subnet.Name, virtualNetwork.Name)
	}
	return subnet, virtualNetwork, nil
}

func isClusterEndpointTenantMismatch(err error) bool {
	return errors.Is(err, errClusterEndpointTenantMismatch)
}

func (r *ClusterOrderReconciler) runClusterEndpointJob(
	ctx context.Context,
	instance *v1alpha1.ClusterOrder,
	task string,
	vars map[string]any,
	targetDeleting bool,
	beforeLaunch ...func() error,
) (networktask.Outcome, error) {
	resource, err := networktask.Snapshot(instance, kindClusterOrder, instance.Spec, "networkAttachment")
	if err != nil {
		return networktask.Outcome{}, err
	}
	vars["resource"] = resource
	if tenant := instance.GetAnnotations()[networktask.TenantAnnotation]; tenant != "" {
		vars["tenant"] = tenant
	}
	return r.Engine.Run(ctx, instance, networktask.Request{
		Task:           task,
		Manager:        v1alpha1.NetworkJobManagerNone,
		Kind:           kindClusterOrder,
		Template:       r.Engine.TemplateName(clusterEndpointsJobTemplate),
		Vars:           vars,
		TargetDeleting: targetDeleting,
		BeforeLaunch: func() error {
			if len(beforeLaunch) == 0 {
				return nil
			}
			return beforeLaunch[0]()
		},
		SetInputAddress: func(address string) {
			setEndpointDNSInputAddress(instance, task, address)
		},
	})
}

func (r *ClusterOrderReconciler) externalEndpointReady(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoint string,
) (bool, string, string, error) {
	ready, address, failure, err := r.externalEndpointAddressReady(ctx, instance, endpoint)
	if err != nil || failure != "" || !ready {
		return ready, address, failure, err
	}
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var attachments v1alpha1.ExternalIPAttachmentList
	if err := r.List(ctx, &attachments, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return false, "", "", fmt.Errorf("list automatic ExternalIPAttachment for %s endpoint: %w", endpoint, err)
	}
	if len(attachments.Items) > 1 {
		return false, "", "", fmt.Errorf("multiple automatic ExternalIPAttachments for ClusterOrder %q endpoint %q", instance.Name, endpoint)
	}
	if len(attachments.Items) == 0 {
		return false, address, "", nil
	}
	var ips v1alpha1.ExternalIPList
	if err := r.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedKindLabel:     autoCreatedKindCluster,
		autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return false, "", "", fmt.Errorf("list automatic ExternalIP for %s: %w", endpoint, err)
	}
	activeIPs := ips.Items[:0]
	for i := range ips.Items {
		if ips.Items[i].DeletionTimestamp.IsZero() {
			activeIPs = append(activeIPs, ips.Items[i])
		}
	}
	ips.Items = activeIPs
	if len(ips.Items) != 1 {
		return false, address, "", nil
	}
	ipState, _ := networkFeedback(&ips.Items[0], ips.Items[0].Status.Conditions)
	if ipState != networkFeedbackReady || ips.Items[0].Status.Address != address ||
		attachments.Items[0].Spec.ExternalIP != ips.Items[0].Labels[osacExternalIPIDLabel] {
		return false, address, "", nil
	}
	attachment := &attachments.Items[0]
	if !attachment.DeletionTimestamp.IsZero() {
		return false, "", "", nil
	}
	if attachmentState, attachmentMessage := networkFeedback(attachment, attachment.Status.Conditions); attachmentState == networkFeedbackFailed {
		return false, "", attachmentMessage, nil
	} else if attachmentState != networkFeedbackReady {
		return false, address, "", nil
	}
	return true, address, "", nil
}

// externalEndpointAddressReady reports the reserved ExternalIP independently
// of its attachment. Bootstrap ingress DNS only needs the allocated address;
// the attachment is required later when publishing the final endpoint.
func (r *ClusterOrderReconciler) externalEndpointAddressReady(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoint string,
) (bool, string, string, error) {
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var ips v1alpha1.ExternalIPList
	if err := r.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedKindLabel:     autoCreatedKindCluster,
		autoCreatedEndpointLabel: endpoint,
	}); err != nil {
		return false, "", "", fmt.Errorf("list automatic ExternalIP for %s endpoint: %w", endpoint, err)
	}
	activeIPs := ips.Items[:0]
	for i := range ips.Items {
		if ips.Items[i].DeletionTimestamp.IsZero() {
			activeIPs = append(activeIPs, ips.Items[i])
		}
	}
	ips.Items = activeIPs
	if len(ips.Items) > 1 {
		return false, "", "", fmt.Errorf("multiple automatic ExternalIPs for ClusterOrder %q endpoint %q", instance.Name, endpoint)
	}
	if len(ips.Items) == 0 {
		return false, "", "", nil
	}
	ip := &ips.Items[0]
	if !ip.DeletionTimestamp.IsZero() {
		return false, "", "", nil
	}
	state, message := networkFeedback(ip, ip.Status.Conditions)
	if state == networkFeedbackFailed {
		return false, "", message, nil
	}
	if state != networkFeedbackReady || ip.Status.Address == "" {
		return false, "", "", nil
	}
	return true, ip.Status.Address, "", nil
}

func (r *ClusterOrderReconciler) ensureAutomaticIngressExternalIPDNSHold(
	ctx context.Context, instance *v1alpha1.ClusterOrder, address string,
) (bool, error) {
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var ips v1alpha1.ExternalIPList
	if err := r.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedKindLabel:     autoCreatedKindCluster,
		autoCreatedEndpointLabel: autoCreatedEndpointIngress,
	}); err != nil {
		return false, fmt.Errorf("list automatic ingress ExternalIP for ClusterOrder %q: %w", instance.Name, err)
	}
	activeIPs := ips.Items[:0]
	for i := range ips.Items {
		if ips.Items[i].DeletionTimestamp.IsZero() {
			activeIPs = append(activeIPs, ips.Items[i])
		}
	}
	ips.Items = activeIPs
	if len(ips.Items) > 1 {
		return false, fmt.Errorf("multiple automatic ingress ExternalIPs for ClusterOrder %q", instance.Name)
	}
	if len(ips.Items) == 0 {
		return false, nil
	}
	ip := &ips.Items[0]
	if !ip.DeletionTimestamp.IsZero() || ip.Status.Address != address {
		return false, nil
	}
	tenant := instance.Annotations[networktask.TenantAnnotation]
	if tenant == "" || ip.Annotations[networktask.TenantAnnotation] != tenant ||
		ip.Annotations[ownerReferenceAnnotation] != clusterID {
		return false, fmt.Errorf("automatic ingress ExternalIP %q owner does not match ClusterOrder %q", ip.Name, instance.Name)
	}
	if controllerutil.ContainsFinalizer(ip, clusterEndpointDNSFinalizer) {
		return true, nil
	}
	base := ip.DeepCopy()
	controllerutil.AddFinalizer(ip, clusterEndpointDNSFinalizer)
	if err := r.Patch(ctx, ip, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return false, fmt.Errorf("add DNS hold to automatic ingress ExternalIP %q: %w", ip.Name, err)
	}
	return true, nil
}

func (r *ClusterOrderReconciler) ensureAutomaticEndpointDNSHold(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoint string,
) (bool, error) {
	attachments, err := r.listAutomaticEndpointAttachments(ctx, instance)
	if err != nil {
		return false, err
	}
	var match *v1alpha1.ExternalIPAttachment
	for i := range attachments {
		if attachments[i].Labels[autoCreatedEndpointLabel] != endpoint {
			continue
		}
		if match != nil {
			return false, fmt.Errorf("multiple automatic ExternalIPAttachments for ClusterOrder %q endpoint %q", instance.Name, endpoint)
		}
		match = &attachments[i]
	}
	if match == nil || !match.DeletionTimestamp.IsZero() {
		return false, nil
	}
	if controllerutil.ContainsFinalizer(match, clusterEndpointDNSFinalizer) {
		return true, nil
	}
	base := match.DeepCopy()
	controllerutil.AddFinalizer(match, clusterEndpointDNSFinalizer)
	if err := r.Patch(ctx, match, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return false, fmt.Errorf("add DNS hold to automatic %s ExternalIPAttachment %q: %w", endpoint, match.Name, err)
	}
	return true, nil
}

func (r *ClusterOrderReconciler) listAutomaticEndpointAttachments(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) ([]v1alpha1.ExternalIPAttachment, error) {
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var list v1alpha1.ExternalIPAttachmentList
	if err := r.List(ctx, &list, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:    labelValueTrue,
		autoCreatedForLabel: clusterID,
	}); err != nil {
		return nil, fmt.Errorf("list automatic ExternalIPAttachments for ClusterOrder %q: %w", instance.Name, err)
	}
	attachments := make([]v1alpha1.ExternalIPAttachment, 0, len(list.Items))
	for i := range list.Items {
		endpoint := list.Items[i].Labels[autoCreatedEndpointLabel]
		if endpoint == autoCreatedEndpointAPI || endpoint == autoCreatedEndpointIngress {
			attachments = append(attachments, list.Items[i])
		}
	}
	return attachments, nil
}

type clusterEndpointDNSJobSpec struct {
	endpoint    string
	publishTask string
	removeTask  string
}

func clusterEndpointDNSJobSpecs(endpoints ...string) []clusterEndpointDNSJobSpec {
	all := []clusterEndpointDNSJobSpec{
		{endpoint: autoCreatedEndpointAPI, publishTask: publishPublicDNSAPITask, removeTask: "remove_public_dns_api"},
		{endpoint: autoCreatedEndpointIngress, publishTask: publishPublicDNSIngressTask, removeTask: removePublicDNSIngressTask},
	}
	if len(endpoints) == 0 {
		return all
	}

	selected := make(map[string]struct{}, len(endpoints))
	for _, endpoint := range endpoints {
		selected[endpoint] = struct{}{}
	}
	filtered := make([]clusterEndpointDNSJobSpec, 0, len(selected))
	for _, spec := range all {
		if _, ok := selected[spec.endpoint]; ok {
			filtered = append(filtered, spec)
		}
	}
	return filtered
}

// markEndpointDNSRemovalForNextPublication makes a completed cleanup eligible
// again only when a new publish attempt is about to start. A successful remove
// must stay terminal if the subsequent attachment hold release fails.
func (r *ClusterOrderReconciler) markEndpointDNSRemovalForNextPublication(
	instance *v1alpha1.ClusterOrder,
	endpoint, address string,
) {
	if r.Engine == nil {
		return
	}
	publishTask := "publish_public_dns_" + endpoint
	if endpoint == autoCreatedEndpointAPI {
		publishTask = publishPublicDNSAPITask
	}
	if entry := networktask.FindJob(instance.Status.Jobs, publishTask, v1alpha1.NetworkJobManagerNone); entry != nil &&
		entry.State == v1alpha1.NetworkJobStateSucceeded &&
		publishedEndpointAddress(instance, *entry) != address {
		// A successful publication is reusable only for the address it carried;
		// the order keeps that address per publication task through completion.
		r.Engine.MarkForRerun(instance, publishTask, v1alpha1.NetworkJobManagerNone)
		if endpoint == autoCreatedEndpointAPI {
			instance.Status.APIDNSRecordsPublishedTime = nil
		}
	}
	for _, spec := range clusterEndpointDNSJobSpecs(endpoint) {
		if r.Engine.LaunchDue(instance, spec.publishTask, v1alpha1.NetworkJobManagerNone) {
			r.Engine.MarkForRerun(instance, spec.removeTask, v1alpha1.NetworkJobManagerNone)
		}
	}
}

func markEndpointDNSPublishedAddress(instance *v1alpha1.ClusterOrder, endpoint, address string) {
	if instance == nil {
		return
	}
	task := "publish_public_dns_" + endpoint
	if endpoint == autoCreatedEndpointAPI {
		task = publishPublicDNSAPITask
	}
	if entry := networktask.FindJob(instance.Status.Jobs, task, v1alpha1.NetworkJobManagerNone); entry != nil &&
		entry.State == v1alpha1.NetworkJobStateSucceeded &&
		instance.Status.EndpointDNSInputAddresses[task] == "" {
		setEndpointDNSInputAddress(instance, task, address)
	}
}

func (r *ClusterOrderReconciler) endpointDNSJobAddressCurrent(
	instance *v1alpha1.ClusterOrder, task, address string,
) bool {
	entry := networktask.FindJob(instance.Status.Jobs, task, v1alpha1.NetworkJobManagerNone)
	if entry == nil || entry.State != v1alpha1.NetworkJobStateSucceeded || publishedEndpointAddress(instance, *entry) == address {
		return true
	}
	r.Engine.MarkForRerun(instance, task, v1alpha1.NetworkJobManagerNone)
	return false
}

func (r *ClusterOrderReconciler) endpointDNSPublicationAddressCurrent(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoint, task, expected string,
	attached bool,
) (bool, error) {
	ready := false
	current := ""
	var failure string
	var err error
	if attached {
		ready, current, failure, err = r.externalEndpointReady(ctx, instance, endpoint)
	} else {
		ready, current, failure, err = r.externalEndpointAddressReady(ctx, instance, endpoint)
	}
	if err != nil {
		return false, err
	}
	if !ready || failure != "" || current != expected {
		if r.Engine != nil {
			r.Engine.MarkForRerun(instance, task, v1alpha1.NetworkJobManagerNone)
		}
		if endpoint == autoCreatedEndpointAPI {
			// The previously recorded publication no longer describes the
			// current address/readiness. Clear it before the rerun so a
			// partially persisted attempt cannot retain a stale timestamp.
			instance.Status.APIDNSRecordsPublishedTime = nil
		}
		return false, nil
	}
	return r.endpointDNSJobAddressCurrent(instance, task, current), nil
}

func setEndpointDNSJobInputAddress(instance *v1alpha1.ClusterOrder, task, address string) error {
	entry := networktask.FindJob(instance.Status.Jobs, task, v1alpha1.NetworkJobManagerNone)
	if entry == nil {
		return fmt.Errorf("DNS publication job %q was not recorded before launch", task)
	}
	setEndpointDNSInputAddress(instance, task, address)
	return nil
}

func setEndpointDNSInputAddress(instance *v1alpha1.ClusterOrder, task, address string) {
	if instance.Status.EndpointDNSInputAddresses == nil {
		instance.Status.EndpointDNSInputAddresses = map[string]string{}
	}
	instance.Status.EndpointDNSInputAddresses[task] = address
}

func publishedEndpointAddress(instance *v1alpha1.ClusterOrder, entry v1alpha1.NetworkJobStatus) string {
	if address := instance.Status.EndpointDNSInputAddresses[entry.Task]; address != "" {
		return address
	}
	// A status written by an earlier revision of this change recorded the
	// address in Message; keep reading it so that entry does not look like one
	// that carried no address.
	return entry.Message
}

func endpointDNSHostedClusterName(instance *v1alpha1.ClusterOrder, endpoint string) string {
	if instance == nil {
		return ""
	}
	switch endpoint {
	case autoCreatedEndpointAPI:
		return instance.Status.APIDNSHostedClusterName
	case autoCreatedEndpointIngress:
		return instance.Status.IngressDNSHostedClusterName
	default:
		return ""
	}
}

func setEndpointDNSHostedClusterName(instance *v1alpha1.ClusterOrder, endpoint, name string) {
	switch endpoint {
	case autoCreatedEndpointAPI:
		instance.Status.APIDNSHostedClusterName = name
	case autoCreatedEndpointIngress:
		instance.Status.IngressDNSHostedClusterName = name
	}
}

func (r *ClusterOrderReconciler) persistIngressDNSPublicationIdentity(
	ctx context.Context, base, instance *v1alpha1.ClusterOrder, hostedClusterName, baseDomain string,
) error {
	if base.Status.IngressDNSHostedClusterName == hostedClusterName && base.Status.IngressDNSBaseDomain == baseDomain {
		return nil
	}
	instance.Status.IngressDNSHostedClusterName = hostedClusterName
	instance.Status.IngressDNSBaseDomain = baseDomain
	if err := r.Status().Patch(ctx, instance, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("persist ingress DNS publication identity: %w", err)
	}
	return nil
}

// endpointDNSHostedClusterNameForPublication pins each DNS publication to the
// HostedCluster identity used to create its records. If either endpoint may
// still have records under a different HostedCluster name, block publication
// until cleanup removes those records.
func endpointDNSHostedClusterNameForPublication(
	instance *v1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster,
	endpoint string,
) (string, string) {
	if instance == nil || hc == nil || hc.Name == "" {
		return "", "Waiting for the HostedCluster name before publishing DNS"
	}
	targetFound := false
	for _, spec := range clusterEndpointDNSJobSpecs() {
		if spec.endpoint == endpoint {
			targetFound = true
		}
		storedName := endpointDNSHostedClusterName(instance, spec.endpoint)
		if storedName != "" && storedName != hc.Name &&
			clusterEndpointDNSPublicationMayHaveWritten(instance, spec) {
			return "", fmt.Sprintf(
				"HostedCluster name changed from %q to %q while %s DNS records may exist; remove published DNS before changing the HostedCluster name",
				storedName, hc.Name, spec.endpoint)
		}
	}
	if !targetFound {
		return "", fmt.Sprintf("unsupported ClusterOrder DNS endpoint %q", endpoint)
	}
	if endpointDNSHostedClusterName(instance, endpoint) != hc.Name {
		setEndpointDNSHostedClusterName(instance, endpoint, hc.Name)
	}
	return hc.Name, ""
}

func (r *ClusterOrderReconciler) resumeMarkerDNSCleanup(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (map[string]bool, error) {
	resumed := make(map[string]bool)
	// The old attachment can disappear before we install the hold or after
	// we remove it. Resume cleanup from the checkpoint, not the attachment.
	for _, spec := range clusterEndpointDNSJobSpecs() {
		state := *markerDNSSlot(instance, spec.endpoint)
		if state == nil || state.Phase == dnsReleased {
			continue
		}
		resume := state.Phase == dnsVerified || state.Phase == dnsDeleting
		if !resume {
			ip := &v1alpha1.ExternalIP{}
			err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: state.ExternalIPNS, Name: state.ExternalIPName}, ip)
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, err
			}
			resume = apierrors.IsNotFound(err) || string(ip.UID) != state.ExternalIPUID || !ip.DeletionTimestamp.IsZero()
		}
		if !resume && state.AttachmentUID != "" {
			attachment := &v1alpha1.ExternalIPAttachment{}
			err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: state.AttachmentNS, Name: state.AttachmentName}, attachment)
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, err
			}
			resume = apierrors.IsNotFound(err) || string(attachment.UID) != state.AttachmentUID
		}
		if resume {
			if _, err := r.cleanupMarkerDNSEndpoint(ctx, instance, state); err != nil {
				return nil, err
			}
			resumed[spec.endpoint] = true
		}
	}
	return resumed, nil
}

// reconcileDeletingAutomaticEndpointDNS holds each deleting automatic endpoint
// attachment until that endpoint's published DNS records have been removed.
func (r *ClusterOrderReconciler) reconcileDeletingAutomaticEndpointDNS(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (bool, ctrl.Result, error) {
	if !clusterOrderUsesEndpointLifecycle(instance) {
		return false, ctrl.Result{}, nil
	}
	resumed, err := r.resumeMarkerDNSCleanup(ctx, instance)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if handled, result, err := r.reconcileDeletingAutomaticAPIExternalIPDNS(ctx, instance); handled || err != nil {
		return handled, result, err
	}
	if handled, result, err := r.reconcileDeletingAutomaticIngressExternalIPDNS(ctx, instance); handled || err != nil {
		return handled, result, err
	}
	attachments, err := r.listAutomaticEndpointAttachments(ctx, instance)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	deleting := len(resumed) != 0
	deletingEndpoints := make(map[string]struct{})
	for i := range attachments {
		attachment := &attachments[i]
		if attachment.DeletionTimestamp.IsZero() {
			continue
		}
		deleting = true
		endpoint := attachment.Labels[autoCreatedEndpointLabel]
		if state := *markerDNSSlot(instance, endpoint); state != nil {
			if err := r.reconcileDeletingMarkerDNSAttachment(ctx, instance, state, attachment, resumed[endpoint]); err != nil {
				return true, ctrl.Result{}, err
			}
			continue
		}
		if controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
			deletingEndpoints[attachment.Labels[autoCreatedEndpointLabel]] = struct{}{}
		}
	}
	if !deleting {
		return false, ctrl.Result{}, nil
	}
	endpoints := make([]string, 0, len(deletingEndpoints))
	for _, spec := range clusterEndpointDNSJobSpecs() {
		if _, ok := deletingEndpoints[spec.endpoint]; ok {
			endpoints = append(endpoints, spec.endpoint)
		}
	}
	if len(endpoints) == 0 {
		// DNS cleanup already completed. Wait for the provider finalizer to
		// remove the old attachment before reconciling a replacement.
		return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	cancelled, retryAfter, err := r.cancelClusterEndpointJobsForDelete(ctx, instance, endpoints...)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if !cancelled {
		return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
	}
	apiDNSHostedClusterName := instance.Status.APIDNSHostedClusterName
	ingressDNSHostedClusterName := instance.Status.IngressDNSHostedClusterName
	ingressDNSBaseDomain := instance.Status.IngressDNSBaseDomain
	dnsRemoved, result, err := r.removePublishedClusterDNSForEndpoints(ctx, instance, endpoints...)
	if err != nil || !dnsRemoved {
		return true, result, err
	}
	statusBase := instance.DeepCopy()
	statusBase.Status.APIDNSHostedClusterName = apiDNSHostedClusterName
	statusBase.Status.IngressDNSHostedClusterName = ingressDNSHostedClusterName
	statusBase.Status.IngressDNSBaseDomain = ingressDNSBaseDomain
	for _, endpoint := range endpoints {
		switch endpoint {
		case autoCreatedEndpointAPI:
			instance.Status.APIURL = ""
			instance.Status.APIDNSRecordsPublishedTime = nil
			instance.Status.APIDNSHostedClusterName = ""
		case autoCreatedEndpointIngress:
			instance.Status.ConsoleURL = ""
			instance.Status.IngressDNSHostedClusterName = ""
			instance.Status.IngressDNSBaseDomain = ""
		}
	}
	if instance.Status.Phase == v1alpha1.ClusterOrderPhaseReady {
		setClusterOrderPhase(&instance.Status, v1alpha1.ClusterOrderPhaseProgressing)
		instance.SetStatusCondition(v1alpha1.ConditionProgressing, metav1.ConditionTrue,
			humanizeConditionName(endpointReasonProgressing), endpointReasonProgressing)
	}
	setClusterEndpointCondition(instance, metav1.ConditionFalse, endpointReasonProgressing,
		"Replacing an automatic endpoint attachment")
	if err := r.markAutomaticEndpointDNSJobsForRerun(ctx, instance, statusBase, endpoints...); err != nil {
		return true, ctrl.Result{}, err
	}
	// AAP can expose a launch asynchronously. Fence again after the cleared
	// identity and rerun markers are durable, but before releasing the hold.
	cancelled, retryAfter, err = r.cancelClusterEndpointJobsForDelete(ctx, instance, endpoints...)
	if err != nil {
		return true, ctrl.Result{}, err
	}
	if !cancelled {
		return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
	}
	if err := r.releaseAutomaticEndpointDNSHolds(ctx, instance, endpoints...); err != nil {
		return true, ctrl.Result{}, err
	}
	return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
}

func (r *ClusterOrderReconciler) reconcileDeletingMarkerDNSAttachment(
	ctx context.Context, instance *v1alpha1.ClusterOrder, state *v1alpha1.ClusterEndpointDNSStatus,
	attachment *v1alpha1.ExternalIPAttachment, resumed bool,
) error {
	if state.AttachmentUID != string(attachment.UID) {
		if controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
			return fmt.Errorf("deleting attachment does not match the persisted %s DNS hold", state.Kind)
		}
		return nil
	}
	if resumed {
		return nil
	}
	_, err := r.cleanupMarkerDNSEndpoint(ctx, instance, state)
	return err
}

// reconcileDeletingAutomaticAPIExternalIPDNS releases the API ExternalIP DNS
// hold even when Fulfillment has already removed the corresponding attachment.
// The attachment normally drives this cleanup, but deletion races can remove
// it before the ClusterOrder observes the deletion. The API ExternalIP itself
// is still owned by this ClusterOrder and must not retain the finalizer.
func (r *ClusterOrderReconciler) reconcileDeletingAutomaticAPIExternalIPDNS(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (bool, ctrl.Result, error) {
	if instance.Status.APIDNS != nil {
		return false, ctrl.Result{}, nil
	}
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var ips v1alpha1.ExternalIPList
	if err := r.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedKindLabel:     autoCreatedKindCluster,
		autoCreatedEndpointLabel: autoCreatedEndpointAPI,
	}); err != nil {
		return true, ctrl.Result{}, fmt.Errorf("list automatic API ExternalIPs for ClusterOrder %q: %w", instance.Name, err)
	}
	for i := range ips.Items {
		ip := &ips.Items[i]
		if ip.DeletionTimestamp.IsZero() || !controllerutil.ContainsFinalizer(ip, clusterEndpointDNSFinalizer) {
			continue
		}
		tenant := instance.Annotations[networktask.TenantAnnotation]
		if tenant == "" || ip.Annotations[networktask.TenantAnnotation] != tenant ||
			ip.Annotations[ownerReferenceAnnotation] != clusterID {
			return true, ctrl.Result{}, fmt.Errorf("automatic API ExternalIP %q owner does not match ClusterOrder %q", ip.Name, instance.Name)
		}
		cancelled, retryAfter, err := r.cancelClusterEndpointJobsForDelete(ctx, instance, autoCreatedEndpointAPI)
		if err != nil {
			return true, ctrl.Result{}, err
		}
		if !cancelled {
			return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
		}
		removed, result, err := r.removePublishedClusterDNSForEndpoints(ctx, instance, autoCreatedEndpointAPI)
		if err != nil || !removed {
			return true, result, err
		}
		statusBase := instance.DeepCopy()
		instance.Status.APIDNSHostedClusterName = ""
		instance.Status.APIURL = ""
		instance.Status.APIDNSRecordsPublishedTime = nil
		if r.Engine != nil {
			r.Engine.MarkForRerun(instance, publishPublicDNSAPITask, v1alpha1.NetworkJobManagerNone)
		}
		if err := r.Status().Patch(ctx, instance, client.MergeFromWithOptions(statusBase, client.MergeFromWithOptimisticLock{})); err != nil {
			return true, ctrl.Result{}, fmt.Errorf("persist API DNS publication invalidation: %w", err)
		}
		// Fence late AAP visibility only after the invalidated status is durable.
		cancelled, retryAfter, err = r.cancelClusterEndpointJobsForDelete(ctx, instance, autoCreatedEndpointAPI)
		if err != nil {
			return true, ctrl.Result{}, err
		}
		if !cancelled {
			return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
		}
		// The cancellation scan skips jobs that are already terminal. A publish
		// that only became visible after the first timing check and ended before
		// this scan would otherwise escape the fence, so compare timings once
		// more against the final scan before the hold can be released.
		for _, spec := range clusterEndpointDNSJobSpecs(autoCreatedEndpointAPI) {
			raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, spec)
			if err != nil {
				return true, ctrl.Result{}, err
			}
			if raced {
				if err := r.rerunEndpointDNSRemoval(ctx, instance, spec); err != nil {
					return true, ctrl.Result{}, err
				}
				return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
			}
		}
		base := ip.DeepCopy()
		controllerutil.RemoveFinalizer(ip, clusterEndpointDNSFinalizer)
		if err := r.Patch(ctx, ip, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return true, ctrl.Result{}, fmt.Errorf("release DNS hold from automatic API ExternalIP %q: %w", ip.Name, err)
		}
		return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}
	return false, ctrl.Result{}, nil
}

// reconcileDeletingAutomaticIngressExternalIPDNS removes bootstrap ingress
// DNS before Fulfillment can release the reserved ExternalIP. The EIP finalizer
// is installed before publishing the record, so this also covers deletion
// before an ExternalIPAttachment exists.
func (r *ClusterOrderReconciler) reconcileDeletingAutomaticIngressExternalIPDNS(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (bool, ctrl.Result, error) {
	if instance.Status.IngressDNS != nil {
		return false, ctrl.Result{}, nil
	}
	clusterID := instance.Labels[osacClusterOrderIDLabel]
	var ips v1alpha1.ExternalIPList
	if err := r.List(ctx, &ips, client.InNamespace(r.NetworkingNamespace), client.MatchingLabels{
		autoCreatedLabel:         labelValueTrue,
		autoCreatedForLabel:      clusterID,
		autoCreatedKindLabel:     autoCreatedKindCluster,
		autoCreatedEndpointLabel: autoCreatedEndpointIngress,
	}); err != nil {
		return true, ctrl.Result{}, fmt.Errorf("list automatic ingress ExternalIPs for ClusterOrder %q: %w", instance.Name, err)
	}
	for i := range ips.Items {
		ip := &ips.Items[i]
		if ip.DeletionTimestamp.IsZero() || !controllerutil.ContainsFinalizer(ip, clusterEndpointDNSFinalizer) {
			continue
		}
		tenant := instance.Annotations[networktask.TenantAnnotation]
		if tenant == "" || ip.Annotations[networktask.TenantAnnotation] != tenant ||
			ip.Annotations[ownerReferenceAnnotation] != clusterID {
			return true, ctrl.Result{}, fmt.Errorf("automatic ingress ExternalIP %q owner does not match ClusterOrder %q", ip.Name, instance.Name)
		}
		cancelled, retryAfter, err := r.cancelClusterEndpointJobsForDelete(ctx, instance, autoCreatedEndpointIngress)
		if err != nil {
			return true, ctrl.Result{}, err
		}
		if !cancelled {
			return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
		}
		removed, result, err := r.removeBootstrapIngressDNS(ctx, instance)
		if err != nil || !removed {
			return true, result, err
		}
		// AAP label visibility can lag the launch. Recheck cancellation after
		// DNS removal and before releasing the ExternalIP hold.
		cancelled, retryAfter, err = r.cancelClusterEndpointJobsForDelete(ctx, instance, autoCreatedEndpointIngress)
		if err != nil {
			return true, ctrl.Result{}, err
		}
		if !cancelled {
			return true, ctrl.Result{RequeueAfter: requeueAfterOutcome(networktask.Outcome{RequeueAfter: retryAfter}, r.StatusPollInterval)}, nil
		}
		// The cancellation scan skips jobs that are already terminal. A publish
		// that only became visible after the first timing check and ended before
		// this scan would otherwise escape the fence, so compare timings once
		// more against the final scan before the hold can be released.
		ingressSpec := clusterEndpointDNSJobSpec{
			endpoint:    autoCreatedEndpointIngress,
			publishTask: publishPublicDNSIngressTask,
			removeTask:  removePublicDNSIngressTask,
		}
		raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, ingressSpec)
		if err != nil {
			return true, ctrl.Result{}, err
		}
		if raced {
			if err := r.rerunEndpointDNSRemoval(ctx, instance, ingressSpec); err != nil {
				return true, ctrl.Result{}, err
			}
			return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
		base := ip.DeepCopy()
		controllerutil.RemoveFinalizer(ip, clusterEndpointDNSFinalizer)
		if err := r.Patch(ctx, ip, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return true, ctrl.Result{}, fmt.Errorf("release DNS hold from automatic ingress ExternalIP %q: %w", ip.Name, err)
		}
		return true, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}
	return false, ctrl.Result{}, nil
}

// removeBootstrapIngressDNS is unconditional because the ExternalIP finalizer
// is installed before the first publish attempt. The AAP remove task is
// idempotent, so it also covers a crash after the DNS write but before job
// status was persisted.
func (r *ClusterOrderReconciler) removeBootstrapIngressDNS(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (bool, ctrl.Result, error) {
	if r.Engine == nil || !r.Engine.ProvisioningEnabled() {
		return true, ctrl.Result{}, nil
	}
	publish := networktask.FindJob(instance.Status.Jobs,
		"publish_public_dns_ingress", v1alpha1.NetworkJobManagerNone)
	if endpointDNSPublishRejectedBeforeWrite(publish) {
		// The only failure marked this way is returned before DNS provider writes.
		base := instance.DeepCopy()
		r.Engine.MarkForRerun(instance, publishPublicDNSIngressTask, v1alpha1.NetworkJobManagerNone)
		instance.Status.ConsoleURL = ""
		setEndpointDNSHostedClusterName(instance, autoCreatedEndpointIngress, "")
		instance.Status.IngressDNSBaseDomain = ""
		if err := r.Status().Patch(ctx, instance, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return false, ctrl.Result{}, fmt.Errorf("persist ingress DNS publication invalidation: %w", err)
		}
		return true, ctrl.Result{}, nil
	}
	// The ExternalIP hold is installed before the first publish job is
	// recorded. If the HostedCluster disappears in that interval, there is no
	// DNS write to remove and no base domain to recover. Release the hold-only
	// attempt without requiring a live HostedCluster.
	if publish == nil {
		instance.Status.ConsoleURL = ""
		setEndpointDNSHostedClusterName(instance, autoCreatedEndpointIngress, "")
		instance.Status.IngressDNSBaseDomain = ""
		return true, ctrl.Result{}, nil
	}
	ingressSpec := clusterEndpointDNSJobSpec{
		endpoint:    autoCreatedEndpointIngress,
		publishTask: publishPublicDNSIngressTask,
		removeTask:  removePublicDNSIngressTask,
	}
	if remove := networktask.FindJob(instance.Status.Jobs,
		removePublicDNSIngressTask, v1alpha1.NetworkJobManagerNone); remove != nil &&
		remove.State == v1alpha1.NetworkJobStateSucceeded {
		raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, ingressSpec)
		if err != nil {
			return false, ctrl.Result{}, err
		}
		if raced {
			if err := r.rerunEndpointDNSRemoval(ctx, instance, ingressSpec); err != nil {
				return false, ctrl.Result{}, err
			}
			return false, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
		base := instance.DeepCopy()
		r.Engine.MarkForRerun(instance, publishPublicDNSIngressTask, v1alpha1.NetworkJobManagerNone)
		instance.Status.ConsoleURL = ""
		setEndpointDNSHostedClusterName(instance, autoCreatedEndpointIngress, "")
		instance.Status.IngressDNSBaseDomain = ""
		if err := r.Status().Patch(ctx, instance, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return false, ctrl.Result{}, fmt.Errorf("persist ingress DNS publication invalidation: %w", err)
		}
		return true, ctrl.Result{}, nil
	}
	baseDomain, err := r.clusterEndpointDNSBaseDomain(ctx, instance)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	hostedClusterName := endpointDNSHostedClusterName(instance, autoCreatedEndpointIngress)
	if hostedClusterName == "" {
		hostedClusterName = instance.GetClusterReferenceHostedClusterName()
	}
	if hostedClusterName == "" {
		hostedClusterName = instance.Name
	}
	out, err := r.runClusterEndpointJob(ctx, instance, removePublicDNSIngressTask, map[string]any{
		fieldClusterOrder:            clusterEndpointOrderVars(instance),
		fieldHostedClusterName:       hostedClusterName,
		fieldHostedClusterBaseDomain: baseDomain,
	}, true)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if !out.Succeeded() {
		return false, ctrl.Result{RequeueAfter: requeueAfterOutcome(out, r.StatusPollInterval)}, nil
	}
	// A publish job of the same attempt that finished after this removal
	// started can rewrite the record. Remove it again before the caller may
	// release the address hold.
	raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, ingressSpec)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if raced {
		if err := r.rerunEndpointDNSRemoval(ctx, instance, ingressSpec); err != nil {
			return false, ctrl.Result{}, err
		}
		return false, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}
	// Removal invalidates the publication even when the replacement allocator
	// returns the same address. Persist this before releasing the ExternalIP
	// hold so the next publication cannot reuse the completed remove state.
	base := instance.DeepCopy()
	r.Engine.MarkForRerun(instance, publishPublicDNSIngressTask, v1alpha1.NetworkJobManagerNone)
	instance.Status.ConsoleURL = ""
	setEndpointDNSHostedClusterName(instance, autoCreatedEndpointIngress, "")
	instance.Status.IngressDNSBaseDomain = ""
	if err := r.Status().Patch(ctx, instance, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return false, ctrl.Result{}, fmt.Errorf("persist ingress DNS publication invalidation: %w", err)
	}
	return true, ctrl.Result{}, nil
}

// markAutomaticEndpointDNSJobsForRerun marks publication jobs for the
// replacement endpoint and persists their retry state with the cleared status.
func (r *ClusterOrderReconciler) markAutomaticEndpointDNSJobsForRerun(
	ctx context.Context,
	instance, base *v1alpha1.ClusterOrder,
	endpoints ...string,
) error {
	if r.Engine == nil {
		return nil
	}
	for _, spec := range clusterEndpointDNSJobSpecs(endpoints...) {
		r.Engine.MarkForRerun(instance, spec.publishTask, v1alpha1.NetworkJobManagerNone)
	}
	if equality.Semantic.DeepEqual(base.Status, instance.Status) {
		return nil
	}
	if err := r.Status().Patch(ctx, instance,
		client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("persist automatic endpoint DNS jobs for rerun: %w", err)
	}
	return nil
}

func (r *ClusterOrderReconciler) releaseAutomaticEndpointDNSHolds(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoints ...string,
) error {
	attachments, err := r.listAutomaticEndpointAttachments(ctx, instance)
	if err != nil {
		return err
	}
	selected := make(map[string]struct{}, len(endpoints))
	for _, spec := range clusterEndpointDNSJobSpecs(endpoints...) {
		selected[spec.endpoint] = struct{}{}
	}
	for i := range attachments {
		attachment := &attachments[i]
		if _, ok := selected[attachment.Labels[autoCreatedEndpointLabel]]; !ok {
			continue
		}
		if *markerDNSSlot(instance, attachment.Labels[autoCreatedEndpointLabel]) != nil {
			continue
		}
		if !controllerutil.ContainsFinalizer(attachment, clusterEndpointDNSFinalizer) {
			continue
		}
		base := attachment.DeepCopy()
		controllerutil.RemoveFinalizer(attachment, clusterEndpointDNSFinalizer)
		if err := r.Patch(ctx, attachment, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("release DNS hold from automatic ExternalIPAttachment %q: %w", attachment.Name, err)
		}
	}
	return nil
}

// endpointDNSPublicationRacedRemoval reports whether a job of the endpoint's
// publication attempt could have written the DNS record after the recorded
// removal job started. A duplicate or late-visible publish launch can finish
// after the removal and leave the record pointing at an address this
// ClusterOrder no longer holds, so the hold stays until a later removal covers
// it.
func (r *ClusterOrderReconciler) endpointDNSPublicationRacedRemoval(
	ctx context.Context, instance *v1alpha1.ClusterOrder, spec clusterEndpointDNSJobSpec,
) (bool, error) {
	if r.Engine == nil {
		return false, nil
	}
	remove := networktask.FindJob(instance.Status.Jobs, spec.removeTask, v1alpha1.NetworkJobManagerNone)
	if remove == nil || remove.JobID == "" {
		return false, nil
	}
	raced, err := r.Engine.TaskJobFinishedAfter(ctx, instance, kindClusterOrder,
		spec.publishTask, v1alpha1.NetworkJobManagerNone, remove.JobID)
	if err != nil {
		return false, fmt.Errorf("check %s publication after its removal: %w", spec.publishTask, err)
	}
	return raced, nil
}

// rerunEndpointDNSRemoval marks the endpoint's removal job for another attempt
// and persists the marker. The caller returns without releasing the DNS hold.
func (r *ClusterOrderReconciler) rerunEndpointDNSRemoval(
	ctx context.Context, instance *v1alpha1.ClusterOrder, spec clusterEndpointDNSJobSpec,
) error {
	base := instance.DeepCopy()
	r.Engine.MarkForRerun(instance, spec.removeTask, v1alpha1.NetworkJobManagerNone)
	if err := r.Status().Patch(ctx, instance,
		client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("persist %s rerun: %w", spec.removeTask, err)
	}
	return nil
}

func clusterEndpointOrderVars(instance *v1alpha1.ClusterOrder) map[string]any {
	namespace := ""
	if instance.Status.ClusterReference != nil {
		namespace = instance.Status.ClusterReference.Namespace
	}
	apiURL := ""
	if apimeta.IsStatusConditionTrue(instance.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionManagementPublicationReady)) {
		apiURL = instance.Status.APIURL
	}
	return map[string]any{
		fieldMetadata: map[string]any{fieldName: instance.Name, fieldNamespace: instance.Namespace},
		"status": map[string]any{"clusterReference": map[string]any{
			fieldNamespace:      namespace,
			"hostedClusterName": instance.GetClusterReferenceHostedClusterName(),
		}, "apiURL": apiURL},
	}
}

func endpointJobMessage(out networktask.Outcome, fallback string) string {
	if out.Entry.Message != "" {
		return out.Entry.Message
	}
	return fallback
}

func setClusterEndpointCondition(instance *v1alpha1.ClusterOrder, status metav1.ConditionStatus, reason, message string) {
	instance.SetStatusCondition(string(v1alpha1.ClusterOrderConditionEndpointsReady), status, message, reason)
}

const (
	workerSecurityGroupsUnfilteredReason  = "ProviderPhysicalSecurityGroupNoop"
	workerSecurityGroupsUnfilteredMessage = "The provider does not filter worker-port SecurityGroups."
)

// syncWorkerSecurityGroupsUnfilteredCondition records the informational
// WorkerSecurityGroupsUnfiltered condition. The Fabric Manager declares, through
// the ready NetworkClass status, whether physical worker-port SecurityGroups are
// a no-op. The condition is set True only when provider networking is enabled and
// the capability is declared; it is removed otherwise and never gates readiness
// or DEGRADED state.
func (r *ClusterOrderReconciler) syncWorkerSecurityGroupsUnfilteredCondition(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) error {
	conditionType := string(v1alpha1.ClusterOrderConditionWorkerSecurityGroupsUnfiltered)
	if r.Engine == nil || !r.Engine.ProvisioningEnabled() {
		apimeta.RemoveStatusCondition(&instance.Status.Conditions, conditionType)
		return nil
	}
	networkClass, err := readyNetworkClass(ctx, r.Client, r.NetworkingNamespace, true)
	if err != nil {
		return err
	}
	if networkClass == nil || networkClass.Status.SecurityGroupPhysicalNoop == nil ||
		!*networkClass.Status.SecurityGroupPhysicalNoop {
		apimeta.RemoveStatusCondition(&instance.Status.Conditions, conditionType)
		return nil
	}
	instance.SetStatusCondition(conditionType, metav1.ConditionTrue,
		workerSecurityGroupsUnfilteredMessage, workerSecurityGroupsUnfilteredReason)
	return nil
}

// reconcileVIPEndpoints preserves endpoint values published by legacy CI and
// NICo workflows. Standard CaaS discovers these values from the live services.
func reconcileVIPEndpoints(instance *v1alpha1.ClusterOrder) {
	annotations := instance.GetAnnotations()
	if v := annotations[osacAPIEndpointAnnotation]; v != "" {
		instance.Status.ApiEndpoint = v
	}
	if v := annotations[osacIngressEndpointAnnotation]; v != "" {
		instance.Status.IngressEndpoint = v
	}
}

func clusterAPIEndpointAvailableForAttachment(instance *v1alpha1.ClusterOrder) bool {
	if instance.Status.ApiEndpoint == "" {
		return false
	}
	return !clusterOrderUsesEndpointLifecycle(instance) ||
		apimeta.IsStatusConditionTrue(instance.Status.Conditions,
			string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
}

func (r *ClusterOrderReconciler) cancelClusterEndpointJobsForDelete(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoints ...string,
) (bool, time.Duration, error) {
	if r.Engine == nil {
		return true, 0, nil
	}
	if len(endpoints) == 0 {
		return r.Engine.CancelForDeleteExcept(ctx, instance, kindClusterOrder, func(task string) bool {
			for _, spec := range clusterEndpointDNSJobSpecs() {
				if *markerDNSSlot(instance, spec.endpoint) == nil {
					continue
				}
				for _, operation := range []string{dnsInitialize, dnsReplace, dnsPublish} {
					if task == markerDNSTask(spec.endpoint, operation) {
						return true
					}
				}
			}
			return false
		})
	}
	specs := clusterEndpointDNSJobSpecs(endpoints...)
	for _, spec := range specs {
		if !networktask.Started(instance, spec.publishTask, v1alpha1.NetworkJobManagerNone) {
			continue
		}
		done, retryAfter, err := r.Engine.CancelTaskForDelete(ctx, instance, kindClusterOrder,
			spec.publishTask, v1alpha1.NetworkJobManagerNone)
		if err != nil {
			return false, 0, err
		}
		if !done {
			if retryAfter <= 0 {
				retryAfter = r.StatusPollInterval
			}
			return false, retryAfter, nil
		}
	}
	return true, 0, nil
}

func (r *ClusterOrderReconciler) removePublishedClusterDNS(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (bool, ctrl.Result, error) {
	return r.removePublishedClusterDNSForEndpoints(ctx, instance)
}

func (r *ClusterOrderReconciler) removePublishedClusterDNSForEndpoints(
	ctx context.Context, instance *v1alpha1.ClusterOrder, endpoints ...string,
) (bool, ctrl.Result, error) {
	if r.Engine == nil || !r.Engine.ProvisioningEnabled() {
		return true, ctrl.Result{}, nil
	}
	specs := clusterEndpointDNSJobSpecs(endpoints...)
	cleanupSpecs := make([]clusterEndpointDNSJobSpec, 0, len(specs))
	for _, spec := range specs {
		if *markerDNSSlot(instance, spec.endpoint) != nil {
			continue
		}
		if !networktask.Started(instance, spec.publishTask, v1alpha1.NetworkJobManagerNone) ||
			!clusterEndpointDNSPublicationMayHaveWritten(instance, spec) {
			continue
		}
		removeJob := networktask.FindJob(instance.Status.Jobs, spec.removeTask, v1alpha1.NetworkJobManagerNone)
		if removeJob != nil && removeJob.State == v1alpha1.NetworkJobStateSucceeded {
			// A successful cleanup stays terminal until a new publish attempt marks
			// this remove task for rerun. Do not delete DNS again if hold release
			// retries after the completed cleanup.
			raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, spec)
			if err != nil {
				return false, ctrl.Result{}, err
			}
			if raced {
				// A publish that finished after the cleanup started can have
				// rewritten the record; run the removal again.
				if err := r.rerunEndpointDNSRemoval(ctx, instance, spec); err != nil {
					return false, ctrl.Result{}, err
				}
				return false, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
			}
			continue
		}
		cleanupSpecs = append(cleanupSpecs, spec)
	}
	if len(cleanupSpecs) == 0 {
		for _, spec := range specs {
			setEndpointDNSHostedClusterName(instance, spec.endpoint, "")
		}
		return true, ctrl.Result{}, nil
	}
	baseDomain, err := r.clusterEndpointDNSBaseDomain(ctx, instance)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	for _, spec := range cleanupSpecs {
		// A publish job may have written only some records before failing or
		// being canceled. The manager's delete task is idempotent, so clean up
		// after any recorded attempt, not only a fully successful publish. The
		// explicit pre-write rejection is the sole exception.
		vars := map[string]any{
			fieldClusterOrder:            clusterEndpointOrderVars(instance),
			fieldHostedClusterName:       endpointDNSHostedClusterName(instance, spec.endpoint),
			fieldHostedClusterBaseDomain: baseDomain,
		}
		out, err := r.runClusterEndpointJob(ctx, instance, spec.removeTask, vars, true)
		if err != nil {
			return false, ctrl.Result{}, err
		}
		if !out.Succeeded() {
			return false, ctrl.Result{RequeueAfter: requeueAfterOutcome(out, r.StatusPollInterval)}, nil
		}
		raced, err := r.endpointDNSPublicationRacedRemoval(ctx, instance, spec)
		if err != nil {
			return false, ctrl.Result{}, err
		}
		if raced {
			// A publish of this attempt that finished after the removal started
			// can rewrite the record. Keep the hold and remove it again.
			if err := r.rerunEndpointDNSRemoval(ctx, instance, spec); err != nil {
				return false, ctrl.Result{}, err
			}
			return false, ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
	}
	for _, spec := range specs {
		setEndpointDNSHostedClusterName(instance, spec.endpoint, "")
		if spec.endpoint == autoCreatedEndpointIngress {
			instance.Status.IngressDNSBaseDomain = ""
		}
	}
	return true, ctrl.Result{}, nil
}

func (r *ClusterOrderReconciler) clusterEndpointDNSBaseDomain(
	ctx context.Context, instance *v1alpha1.ClusterOrder,
) (string, error) {
	if baseDomain := clusterEndpointDNSBaseDomainFromStatus(instance); baseDomain != "" {
		return baseDomain, nil
	}
	namespace, err := r.findNamespace(ctx, instance)
	if err != nil {
		return "", fmt.Errorf("find workload namespace for ClusterOrder DNS cleanup: %w", err)
	}
	if namespace == nil {
		return "", fmt.Errorf("workload namespace is unavailable for ClusterOrder %q DNS cleanup", instance.Name)
	}
	hc, err := r.findHostedCluster(ctx, instance, namespace.Name)
	if err != nil {
		return "", fmt.Errorf("find HostedCluster for ClusterOrder DNS cleanup: %w", err)
	}
	if hc == nil || hc.Spec.DNS.BaseDomain == "" {
		return "", fmt.Errorf("HostedCluster base domain is unavailable for ClusterOrder %q DNS cleanup", instance.Name)
	}
	return hc.Spec.DNS.BaseDomain, nil
}

func clusterEndpointDNSBaseDomainFromStatus(instance *v1alpha1.ClusterOrder) string {
	if instance == nil {
		return ""
	}
	if instance.Status.IngressDNSBaseDomain != "" {
		return instance.Status.IngressDNSBaseDomain
	}
	for _, endpoint := range []struct {
		url    string
		prefix string
	}{
		{url: instance.Status.APIURL, prefix: "api."},
		{url: instance.Status.ConsoleURL, prefix: "console-openshift-console.apps."},
	} {
		parsed, err := url.Parse(endpoint.url)
		if err != nil || parsed.Hostname() == "" {
			continue
		}
		rest := strings.TrimPrefix(parsed.Hostname(), endpoint.prefix)
		if rest == parsed.Hostname() {
			continue
		}
		parts := strings.SplitN(rest, ".", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return parts[1]
		}
	}
	return ""
}

func requeueAfterOutcome(out networktask.Outcome, fallback time.Duration) time.Duration {
	if out.RequeueAfter > 0 {
		return out.RequeueAfter
	}
	if fallback > 0 {
		return fallback
	}
	return 30 * time.Second
}
