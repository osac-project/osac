package baremetalworker

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// workerBindingStatus reports backend readiness for Agent binding. When ready,
// a nil lease permits binding without a network-address comparison.
type workerBindingStatus struct {
	prerequisitesReady bool
	lease              *workerNetworkLease
}

func (s workerBindingStatus) readyForAgent(agent *unstructured.Unstructured) bool {
	return s.prerequisitesReady &&
		(s.lease == nil || agentMatchesWorkerLease(agent, s.lease.macAddress, s.lease.ipAddress))
}

// workerNetworkLease is the tenant-interface MAC/IP pair an Agent must report.
type workerNetworkLease struct {
	macAddress string
	ipAddress  string
}

// observeWorkerRegistration returns the provisioning timestamp used to calculate
// the worker registration deadline. Zero means no usable timestamp is available.
func (r *Reconciler) observeWorkerRegistration(
	ctx context.Context, w v1alpha1.WorkerStatus, o *workerObservation,
) (time.Time, error) {
	if o == nil || o.instances[w.Kind] == nil {
		return time.Time{}, nil
	}
	instance, err := o.instances[w.Kind].getInstance(ctx, w.Instance.ID)
	if err != nil || instance == nil {
		return time.Time{}, err
	}
	switch instance := instance.(type) {
	case bareMetalInstance:
		return bareMetalRegistrationReadyAt(instance.BareMetalInstance, r.NetworkingProvisioningEnabled), nil
	default:
		return time.Time{}, fmt.Errorf("networking for worker kind %q is not implemented", w.Kind)
	}
}

// observeWorkerBinding checks backend-specific prerequisites for binding a
// matched Agent. Missing instance observations leave binding pending.
func (r *Reconciler) observeWorkerBinding(
	ctx context.Context, co *v1alpha1.ClusterOrder, w v1alpha1.WorkerStatus,
	agent *unstructured.Unstructured, o *workerObservation,
) (workerBindingStatus, error) {
	if o == nil || o.instances[w.Kind] == nil {
		return workerBindingStatus{}, nil
	}
	observed := o.instances[w.Kind]
	instance, err := observed.getInstance(ctx, w.Instance.ID)
	if err != nil || instance == nil {
		return workerBindingStatus{}, err
	}
	switch instance := instance.(type) {
	case bareMetalInstance:
		return r.observeBareMetalWorkerBinding(ctx, co, agent, instance.BareMetalInstance,
			observed.networkAttachmentsByID[w.Instance.ID])
	default:
		return workerBindingStatus{}, fmt.Errorf("networking for worker kind %q is not implemented", w.Kind)
	}
}

// readFreshWorkerBinding refreshes backend prerequisites for the final approval
// check. It requires an uncached r.apiReader and a freshly read Agent.
func (r *Reconciler) readFreshWorkerBinding(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker v1alpha1.WorkerStatus, agent *unstructured.Unstructured,
) (workerBindingStatus, error) {
	if r.fulfillment == nil || worker.Instance.ID == "" {
		return workerBindingStatus{}, nil
	}
	instanceClient, err := r.instanceClientFor(worker.Kind)
	if err != nil {
		return workerBindingStatus{}, err
	}
	instance, err := instanceClient.Get(ctx, worker.Instance.ID)
	if err != nil {
		return workerBindingStatus{}, workerReadError{err}
	}
	if instance == nil {
		return workerBindingStatus{}, nil
	}
	o := &workerObservation{instances: map[v1alpha1.WorkerKind]*instanceObservation{
		worker.Kind: indexWorkerInstances(instanceClient, []workerInstance{instance}),
	}}
	if r.NetworkingProvisioningEnabled {
		if err := r.observeWorkerNetworkAttachments(ctx, o); err != nil {
			return workerBindingStatus{}, err
		}
	}
	return r.observeWorkerBinding(ctx, co, worker, agent, o)
}

func workerManagementPublicationReady(co *v1alpha1.ClusterOrder) (time.Time, bool) {
	condition := meta.FindStatusCondition(co.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
	if condition == nil || condition.Status != conditionStatusTrue || condition.LastTransitionTime.IsZero() {
		return time.Time{}, false
	}
	return condition.LastTransitionTime.Time, true
}

func workerAPIRecordsPublished(co *v1alpha1.ClusterOrder) bool {
	if co.Status.APIDNSRecordsPublishedTime == nil || co.Status.APIDNSRecordsPublishedTime.IsZero() {
		return false
	}
	for _, job := range co.Status.Jobs {
		if job.Task == "publish_public_dns_api" && job.Manager == v1alpha1.NetworkJobManagerNone &&
			job.State == v1alpha1.NetworkJobStateSucceeded {
			return true
		}
	}
	return false
}

func agentMatchesWorkerLease(agent *unstructured.Unstructured, mac, lease string) bool {
	if mac == "" || lease == "" {
		return false
	}
	leaseAddress, err := netip.ParseAddr(lease)
	if err != nil || !leaseAddress.Is4() {
		return false
	}
	interfaces, found, err := unstructured.NestedSlice(agent.Object, "status", "inventory", "interfaces")
	if err != nil || !found {
		return false
	}
	for _, raw := range interfaces {
		iface, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		interfaceMAC, _ := iface["macAddress"].(string)
		if !strings.EqualFold(interfaceMAC, mac) {
			continue
		}
		addresses, ok := iface["ipV4Addresses"].([]any)
		if !ok {
			continue
		}
		for _, rawAddress := range addresses {
			value, ok := rawAddress.(string)
			if !ok {
				continue
			}
			address, err := netip.ParsePrefix(value)
			if err == nil && address.Addr().Is4() && address.Addr() == leaseAddress {
				return true
			}
			addressValue, err := netip.ParseAddr(value)
			if err == nil && addressValue.Is4() && addressValue == leaseAddress {
				return true
			}
		}
	}
	return false
}

func registrationDeadline(
	worker v1alpha1.WorkerStatus,
	registrationReadyAt time.Time,
	managementReady time.Time,
	apiRecordsPublished *time.Time,
	providerNetworking bool,
	timeout time.Duration,
) *metav1.Time {
	latest := managementReady
	if registrationReadyAt.IsZero() || managementReady.IsZero() {
		return worker.RegistrationDeadline
	}
	if registrationReadyAt.After(latest) {
		latest = registrationReadyAt
	}
	if providerNetworking {
		if apiRecordsPublished == nil || apiRecordsPublished.IsZero() {
			return worker.RegistrationDeadline
		}
		if apiRecordsPublished.After(latest) {
			latest = *apiRecordsPublished
		}
	}
	if worker.AttemptStartedAt != nil && worker.AttemptStartedAt.After(latest) {
		latest = worker.AttemptStartedAt.Time
	}
	deadline := metav1.NewTime(latest.Add(timeout))
	if worker.RegistrationDeadline != nil && !deadline.After(worker.RegistrationDeadline.Time) {
		return worker.RegistrationDeadline
	}
	return &deadline
}
