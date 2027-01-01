package baremetalworker

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// workerBindingStatus describes prerequisite readiness and an optional
// network lease.
type workerBindingStatus struct {
	prerequisitesReady bool
	lease              *workerNetworkLease
}

func (s workerBindingStatus) readyForAgent(agent *unstructured.Unstructured) bool {
	return s.prerequisitesReady &&
		(s.lease == nil || agentMatchesWorkerLease(agent, s.lease.macAddress, s.lease.ipAddress))
}

// workerNetworkLease is the expected MAC and IPv4 address of a worker interface.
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
	facts, err := o.instances[w.Kind].facts(ctx, w.Instance.ID)
	return facts.registrationReadyAt, err
}

// observeWorkerBinding checks prerequisites for binding a matched Agent.
// Missing instance observations leave binding pending.
func (r *Reconciler) observeWorkerBinding(
	ctx context.Context, w v1alpha1.WorkerStatus,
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
	return observed.observer.CheckBinding(ctx, instance, agent)
}

// readFreshWorkerBinding refreshes binding prerequisites for the final approval
// check. It requires an uncached r.apiReader and a freshly read Agent.
func (r *Reconciler) readFreshWorkerBinding(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker v1alpha1.WorkerStatus, agent *unstructured.Unstructured,
) (workerBindingStatus, error) {
	if r.fulfillment == nil || worker.Instance.ID == "" {
		return workerBindingStatus{}, nil
	}
	adapter, err := r.instanceAdapterFor(worker.Kind)
	if err != nil {
		return workerBindingStatus{}, err
	}
	instance, err := adapter.Get(ctx, worker.Instance.ID)
	if err != nil {
		return workerBindingStatus{}, workerReadError{err}
	}
	if instance == nil {
		return workerBindingStatus{}, nil
	}
	if err := checkRecordedWorkerInstance(co, tenantOf(co), worker.Instance, instance); err != nil {
		return workerBindingStatus{}, err
	}
	observer, err := adapter.NewObserver(ctx, co)
	if err != nil {
		return workerBindingStatus{}, err
	}
	return observer.CheckBinding(ctx, instance, agent)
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
	// Match the whole-second precision of metav1.Time in ClusterOrder status.
	deadline := metav1.NewTime(latest.Add(timeout).Truncate(time.Second))
	if worker.RegistrationDeadline != nil && !deadline.After(worker.RegistrationDeadline.Time) {
		return worker.RegistrationDeadline
	}
	return &deadline
}
