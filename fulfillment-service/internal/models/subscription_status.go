/*
Copyright (c) 2026 Red Hat Inc.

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

package models

import (
	"slices"
	"sort"

	"google.golang.org/protobuf/proto"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Status values reported for Subscriptions. They are strings, not enums, because
// existing API clients read these exact values.
const (
	// Phases of a Subscription and of its managed AuthPolicy.
	SubscriptionPhasePending  = "Pending"
	SubscriptionPhaseActive   = "Active"
	SubscriptionPhaseDegraded = "Degraded"

	// Phases of a ModelRegistration.
	ModelRegistrationPending   = "Pending"
	ModelRegistrationReady     = "Ready"
	ModelRegistrationUnhealthy = "Unhealthy"
	ModelRegistrationFailed    = "Failed"
	ModelRegistrationInvalid   = "Invalid"

	// Types of a SubscriptionCondition.
	SubscriptionConditionReady                 = "Ready"
	SubscriptionConditionMirrored              = "Mirrored"
	SubscriptionConditionSpecPriorityDuplicate = "SpecPriorityDuplicate"

	// ReasonSavedToGit is the condition reason, shared by Models and
	// Subscriptions, for objects saved to Git that no cluster has reported.
	ReasonSavedToGit = "SavedToGit"

	// Reasons of a SubscriptionCondition.
	SubscriptionReasonReady                   = "Ready"
	SubscriptionReasonNotReady                = "NotReady"
	SubscriptionReasonFailed                  = "Failed"
	SubscriptionReasonHubUnavailable          = "HubUnavailable"
	SubscriptionReasonObservationsUnavailable = "ObservationsUnavailable"
)

// withSubscriptionStatus applies a successful observation. The Subscription
// phase comes from the MaaSSubscription reports and each model reference's
// readiness from the MaaSModelRef reports. Ready and Mirrored conditions
// describe an earlier observation, so they are dropped.
func withSubscriptionStatus(object *publicv1.Subscription, subscriptionReports, modelReports ObjectReports, namespace string) *publicv1.Subscription {
	if object.Status == nil {
		object.Status = &publicv1.SubscriptionStatus{}
	}
	object.Status.Conditions = slices.DeleteFunc(object.Status.Conditions, func(condition *publicv1.SubscriptionCondition) bool {
		return condition.GetType() == SubscriptionConditionReady || condition.GetType() == SubscriptionConditionMirrored
	})
	object.Status.ModelRefStatuses = nil
	state := subscriptionState(subscriptionReports, SubscriptionID(object))
	if state == "" {
		// No cluster reports this Subscription, so earlier readiness can no
		// longer be confirmed.
		object.Status.Phase = SubscriptionPhasePending
		return object
	}
	object.Status.Phase = state
	for _, ref := range object.GetSpec().GetModelRefs() {
		if ref.GetNamespace() != "" && ref.GetNamespace() != namespace {
			continue
		}
		ready, pending, failed, missing := subscriptionObjectClusters(modelReports, ref.GetName())
		if len(ready)+len(pending)+len(failed)+len(missing) == 0 {
			continue
		}
		condition := subscriptionReadyCondition(failed, pending, ready, missing)
		object.Status.ModelRefStatuses = append(object.Status.ModelRefStatuses, &publicv1.ResourceRefStatus{
			Name: ref.GetName(), Namespace: ref.GetNamespace(), Ready: condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
			Reason: condition.GetReason(), Message: condition.GetMessage(),
		})
	}
	return object
}

func subscriptionState(reports ObjectReports, name string) string {
	if len(reports) == 0 {
		return ""
	}
	ready, pending, failed, missing := subscriptionObjectClusters(reports, name)
	switch {
	case len(failed) > 0:
		return SubscriptionPhaseDegraded
	case len(pending)+len(missing) > 0:
		return SubscriptionPhasePending
	case len(ready) > 0:
		return SubscriptionPhaseActive
	default:
		return ""
	}
}

func withAuthPolicyStatus(policy *publicv1.AuthPolicy, reports ObjectReports) *publicv1.AuthPolicy {
	if policy == nil || len(reports) == 0 {
		return policy
	}
	ready, pending, failed, missing := subscriptionObjectClusters(reports, policy.GetId())
	condition := subscriptionReadyCondition(failed, pending, ready, missing)
	if condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE {
		policy.Phase = SubscriptionPhaseActive
	} else if condition.GetReason() == SubscriptionReasonFailed {
		policy.Phase = SubscriptionPhaseDegraded
	} else {
		policy.Phase = SubscriptionPhasePending
	}
	policy.Conditions = []*publicv1.SubscriptionCondition{condition}
	return policy
}

// DesiredSubscriptionAuthPolicy builds the AuthPolicy represented by a
// Subscription, with owner groups qualified by its Tenant ID.
func DesiredSubscriptionAuthPolicy(sub *publicv1.Subscription, namespace string) (*publicv1.AuthPolicy, error) {
	return desiredAuthPolicyForOrganization(sub, namespace, sub.GetSpec().GetOrganization().GetId())
}

// desiredAuthPolicyForOrganization builds the AuthPolicy with owner groups
// qualified by groupOrganizationID, as the Git projector writes it.
func desiredAuthPolicyForOrganization(sub *publicv1.Subscription, namespace, groupOrganizationID string) (*publicv1.AuthPolicy, error) {
	qualified := proto.Clone(sub).(*publicv1.Subscription)
	for _, ref := range qualified.GetSpec().GetModelRefs() {
		if ref.GetNamespace() == "" {
			ref.Namespace = namespace
		}
	}
	policy, err := authPolicyToUnstructuredForOrganization(qualified, namespace, groupOrganizationID)
	if err != nil {
		return nil, err
	}
	return authPolicyFromUnstructured(policy), nil
}

// CleanSubscriptionOutputFields removes MaaS-derived fields before persisting or projecting a Subscription.
func CleanSubscriptionOutputFields(object *publicv1.Subscription) *publicv1.Subscription {
	for _, ref := range object.GetSpec().GetModelRefs() {
		ref.ModelId, ref.DisplayName, ref.Description = "", "", ""
	}
	return object
}

// SubscriptionModelRegistrations returns a status entry for every referenced model.
func SubscriptionModelRegistrations(sub *publicv1.Subscription, namespace string, reports ObjectReports) []*publicv1.ModelRegistration {
	result := make([]*publicv1.ModelRegistration, 0, len(sub.GetSpec().GetModelRefs()))
	for _, ref := range sub.GetSpec().GetModelRefs() {
		refNamespace := ref.GetNamespace()
		if refNamespace == "" {
			refNamespace = namespace
		}
		ready, pending, failed, missing := []string(nil), []string(nil), []string(nil), []string(nil)
		if refNamespace == namespace && len(reports) > 0 {
			ready, pending, failed, missing = subscriptionObjectClusters(reports, ref.GetName())
		}
		registration := &publicv1.ModelRegistration{Name: ref.GetName(), Namespace: refNamespace}
		if len(ready)+len(pending)+len(failed)+len(missing) == 0 {
			registration.Conditions = []*publicv1.SubscriptionCondition{{Type: SubscriptionConditionReady, Status: publicv1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED, Reason: proto.String(ReasonSavedToGit), Message: proto.String("Saved to Git; no cluster has reported the model's status")}}
		} else {
			condition := subscriptionReadyCondition(failed, pending, ready, missing)
			registration.Conditions = []*publicv1.SubscriptionCondition{condition}
			switch {
			case condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE:
				registration.Phase = ModelRegistrationReady
			case condition.GetReason() == SubscriptionReasonFailed:
				registration.Phase = ModelRegistrationFailed
			default:
				registration.Phase = ModelRegistrationPending
			}
		}
		result = append(result, registration)
	}
	return result
}

func subscriptionReadyCondition(failed, pending, ready, missing []string) *publicv1.SubscriptionCondition {
	condition := &publicv1.SubscriptionCondition{Type: SubscriptionConditionReady, Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE, Reason: proto.String(SubscriptionReasonReady), Message: proto.String(subscriptionClusterSummary(failed, pending, ready, missing))}
	switch {
	case len(failed) > 0:
		condition.Status = publicv1.ConditionStatus_CONDITION_STATUS_FALSE
		condition.Reason = proto.String(SubscriptionReasonFailed)
	case len(pending)+len(missing) > 0:
		condition.Status = publicv1.ConditionStatus_CONDITION_STATUS_FALSE
		condition.Reason = proto.String(SubscriptionReasonNotReady)
	}
	return condition
}

func subscriptionClusterSummary(failed, pending, ready, missing []string) string {
	parts := make([]string, 0, 4)
	for _, item := range []struct {
		label string
		names []string
	}{{"failed", failed}, {"pending", pending}, {"ready", ready}, {"not yet reported", missing}} {
		if len(item.names) == 0 {
			continue
		}
		names := append([]string(nil), item.names...)
		sort.Strings(names)
		parts = append(parts, item.label+": "+joinSubscriptionNames(names))
	}
	return joinSubscriptionNames(parts)
}

func joinSubscriptionNames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	result := names[0]
	for _, name := range names[1:] {
		result += ", " + name
	}
	return result
}

func subscriptionObjectClusters(reports ObjectReports, name string) (ready, pending, failed, missing []string) {
	for cluster, objects := range reports {
		report, ok := objects[name]
		if !ok {
			missing = append(missing, cluster)
			continue
		}
		if report.State == StateFailed || report.Sync == SyncFailed {
			failed = append(failed, cluster)
		} else if report.State == StateReady && report.Sync == SyncSynced {
			ready = append(ready, cluster)
		} else {
			pending = append(pending, cluster)
		}
	}
	return
}
