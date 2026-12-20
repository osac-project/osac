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

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionsStatusObserver reads catalog application observations from the
// registered MAAS_HUB WorkloadCluster and converts them into Subscription status.
type SubscriptionsStatusObserver struct {
	workloadClusters        workloadClustersLister
	logger                  *slog.Logger
	namespace               string
	objectMapper            *GenericMapper[*privatev1.Subscription, *publicv1.Subscription]
	statusMapper            *GenericMapper[*publicv1.SubscriptionStatus, *privatev1.SubscriptionStatus]
	policyMapper            *GenericMapper[*publicv1.AuthPolicy, *privatev1.AuthPolicy]
	registrationMapper      *GenericMapper[*publicv1.ModelRegistration, *privatev1.ModelRegistration]
	organizationIDForTenant func(context.Context, string) (string, error)
}

// NewSubscriptionsStatusObserver builds an observer. A nil WorkloadClusters
// client is allowed so reconciliation can still report that status is unavailable.
func NewSubscriptionsStatusObserver(
	workloadClusters workloadClustersLister,
	logger *slog.Logger,
	namespace string,
	organizationIDForTenant func(context.Context, string) (string, error),
) (*SubscriptionsStatusObserver, error) {
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if organizationIDForTenant == nil {
		return nil, errors.New("tenant organization ID resolver is mandatory")
	}
	if namespace == "" {
		namespace = envOrDefault("AI_GRID_SUBSCRIPTION_NAMESPACE", defaultSubscriptionNamespace)
	}
	objectMapper, err := NewGenericMapper[*privatev1.Subscription, *publicv1.Subscription]().SetLogger(logger).SetStrict(false).Build()
	if err != nil {
		return nil, err
	}
	statusMapper, err := NewGenericMapper[*publicv1.SubscriptionStatus, *privatev1.SubscriptionStatus]().SetLogger(logger).SetStrict(false).Build()
	if err != nil {
		return nil, err
	}
	policyMapper, err := NewGenericMapper[*publicv1.AuthPolicy, *privatev1.AuthPolicy]().SetLogger(logger).SetStrict(false).Build()
	if err != nil {
		return nil, err
	}
	registrationMapper, err := NewGenericMapper[*publicv1.ModelRegistration, *privatev1.ModelRegistration]().SetLogger(logger).SetStrict(false).Build()
	if err != nil {
		return nil, err
	}
	return &SubscriptionsStatusObserver{
		workloadClusters: workloadClusters, logger: logger, namespace: namespace,
		objectMapper: objectMapper, statusMapper: statusMapper,
		policyMapper: policyMapper, registrationMapper: registrationMapper,
		organizationIDForTenant: organizationIDForTenant,
	}, nil
}

// NewSubscriptionsStatusObserverWithClient builds an observer backed by the
// Fulfillment WorkloadClusters client.
func NewSubscriptionsStatusObserverWithClient(
	client privatev1.WorkloadClustersClient,
	logger *slog.Logger,
	namespace string,
	organizationIDForTenant func(context.Context, string) (string, error),
) (*SubscriptionsStatusObserver, error) {
	return NewSubscriptionsStatusObserver(workloadClustersClientLister{client: client}, logger, namespace, organizationIDForTenant)
}

// Observe gathers the current Subscription, AuthPolicy and ModelRegistration
// status from catalog Application observations stored by Fulfillment.
func (o *SubscriptionsStatusObserver) Observe(ctx context.Context, maasHubID string, subscription *privatev1.Subscription) (*privatev1.SubscriptionStatus, error) {
	if subscription == nil || subscription.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	object := &publicv1.Subscription{}
	if err := o.objectMapper.Copy(ctx, subscription, object); err != nil {
		return nil, status.Errorf(codes.Internal, "map stored Subscription for status observation: %v", err)
	}
	object = cleanSubscriptionOutputFields(object)
	reports, reportErr := o.statusReports(ctx, maasHubID)
	observed := proto.Clone(object).(*publicv1.Subscription)
	observed = withSubscriptionStatus(observed, reports["subscriptions"])
	groupOrganizationID, err := o.organizationIDForTenant(ctx, object.GetSpec().GetOrganization().GetId())
	if err != nil {
		return nil, fmt.Errorf("resolve Keycloak organization for Subscription %q: %w", object.GetId(), err)
	}
	if groupOrganizationID == "" {
		return nil, fmt.Errorf("resolve Keycloak organization for Subscription %q: organization ID is empty", object.GetId())
	}
	policy, err := desiredSubscriptionAuthPolicy(object, o.namespace, groupOrganizationID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "convert managed AuthPolicy for Subscription %q: %v", object.GetId(), err)
	}
	policy = withAuthPolicyStatus(policy, reports["policies"])
	registrations := subscriptionModelRegistrations(object, o.namespace, reports["models"])
	statusValue := observed.GetStatus()
	if statusValue == nil {
		statusValue = &publicv1.SubscriptionStatus{}
	}
	if reportErr != nil {
		// Per-model readiness from an earlier observation can no longer be
		// verified, so do not carry it forward.
		statusValue.ModelRefStatuses = nil
		if isSoftStatusErr(reportErr) {
			// Catalog Application observations are not populated on this lab's
			// (or no) MaaS Hub, so Hub status cannot be mirrored. Desired state
			// is already in Git; surface SavedToGit instead of a permanent
			// Pending HubUnavailable that makes the UI look stuck. The
			// companion Mirrored=False condition makes the unverified state
			// machine-readable, and Auth policies / model registrations are
			// left untouched: their live state is unverifiable and must not be
			// reported as healthy.
			saved := &publicv1.SubscriptionCondition{
				Type: "Ready", Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
				Reason:  proto.String("SavedToGit"),
				Message: proto.String("Saved to Git; MaaS Hub catalog observations are unavailable, so live status cannot be mirrored."),
			}
			statusValue.Phase = "Active"
			statusValue.Conditions = []*publicv1.SubscriptionCondition{saved, {
				Type:   "Mirrored",
				Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason: proto.String("ObservationsUnavailable"),
				Message: proto.String("Live MaaS Hub status is not mirrored because catalog Application observations are unavailable; " +
					"SavedToGit reflects Git persistence only, not reconciliation on the cluster."),
			}}
			o.logger.WarnContext(ctx, "cannot read AI Grid subscription status; reporting SavedToGit", "maas_hub_workload_cluster", maasHubID, "error", reportErr)
		} else {
			statusValue.Phase = "Pending"
			statusValue.Conditions = []*publicv1.SubscriptionCondition{{
				Type: "Ready", Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason:  proto.String("HubUnavailable"),
				Message: proto.String("Git state is saved, but MaaS status could not be read from the registered MAAS_HUB WorkloadCluster."),
			}}
			o.logger.WarnContext(ctx, "cannot read AI Grid subscription status", "maas_hub_workload_cluster", maasHubID, "error", reportErr)
		}
	}
	privateStatus := &privatev1.SubscriptionStatus{}
	if err := o.statusMapper.Copy(ctx, statusValue, privateStatus); err != nil {
		return nil, status.Errorf(codes.Internal, "map observed Subscription status: %v", err)
	}
	if policy != nil {
		privatePolicy := &privatev1.AuthPolicy{}
		if err := o.policyMapper.Copy(ctx, policy, privatePolicy); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed AuthPolicy status: %v", err)
		}
		privateStatus.SetAuthPolicies([]*privatev1.AuthPolicy{privatePolicy})
	}
	privateRegistrations := make([]*privatev1.ModelRegistration, 0, len(registrations))
	for _, registration := range registrations {
		mapped := &privatev1.ModelRegistration{}
		if err := o.registrationMapper.Copy(ctx, registration, mapped); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed ModelRegistration: %v", err)
		}
		privateRegistrations = append(privateRegistrations, mapped)
	}
	privateStatus.SetModelRegistrations(privateRegistrations)
	return privateStatus, nil
}

// errMaaSHubUnavailable reports that no MaaS Hub WorkloadCluster is registered
// (or no WorkloadClusters client is configured), so there is nothing to mirror. Like
// errCatalogObservationsUnavailable it soft-fails to SavedToGit in the
// observer, because desired state is still saved to Git.
var errMaaSHubUnavailable = status.Error(codes.Unavailable, "registered MAAS_HUB WorkloadCluster is unavailable")

// isSoftStatusErr reports whether err means "no MaaS Hub / no catalog
// observations to mirror" rather than a real read failure. Only the former
// may be reported as SavedToGit; real failures surface HubUnavailable.
func isSoftStatusErr(err error) bool {
	return err != nil && (errors.Is(err, errCatalogObservationsUnavailable) || errors.Is(err, errMaaSHubUnavailable))
}

func (o *SubscriptionsStatusObserver) statusReports(ctx context.Context, maasHubID string) (map[string]ObjectReports, error) {
	if o.workloadClusters == nil {
		return nil, errMaaSHubUnavailable
	}
	// Callers pass an empty ID when they could not resolve the hub. Resolve it
	// again so that only "no hub registered" is soft; a failure to list hubs
	// is a real read failure.
	if maasHubID == "" {
		id, err := registeredMaaSHubID(ctx, o.workloadClusters)
		if err != nil {
			if errors.Is(err, errNoMaaSHubRegistered) {
				return nil, errMaaSHubUnavailable
			}
			return nil, err
		}
		maasHubID = id
	}
	reader, err := catalogStatusReaderForMaaSHub(ctx, o.workloadClusters, maasHubID)
	if errors.Is(err, errNoMaaSHubRegistered) {
		return nil, errMaaSHubUnavailable
	}
	if err != nil {
		return nil, err
	}
	statusCtx, cancel := context.WithTimeout(ctx, modelCatalogStatusTimeout)
	defer cancel()
	result := map[string]ObjectReports{}
	for _, request := range []struct {
		key  string
		set  CatalogSet
		kind string
	}{
		{"subscriptions", SubscriptionsSet, kindMaaSSubscription},
		{"policies", SubscriptionsSet, kindMaaSAuthPolicy},
		{"models", IngressSet, kindMaaSModelRef},
	} {
		reports, err := reader.Read(statusCtx, request.set, request.kind)
		if err != nil {
			return result, err
		}
		result[request.key] = reports
	}
	return result, nil
}
