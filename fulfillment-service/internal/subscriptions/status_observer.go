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

package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionsStatusObserver reads catalog application observations from the
// registered MAAS_HUB WorkloadCluster and converts them into Subscription status.
type SubscriptionsStatusObserver struct {
	workloadClusters        models.WorkloadClustersLister
	logger                  *slog.Logger
	namespace               string
	organizationIDForTenant func(context.Context, string) (string, error)
}

// ErrStatusUnavailable reports that MaaS Hub status could not be read. Observe
// still returns the status to store, which reports HubUnavailable, and callers
// should retry the observation later.
var ErrStatusUnavailable = errors.New("MaaS Hub Subscription status is unavailable")

type workloadClustersClientLister struct {
	client privatev1.WorkloadClustersClient
}

func (l workloadClustersClientLister) List(
	ctx context.Context, request *privatev1.WorkloadClustersListRequest,
) (*privatev1.WorkloadClustersListResponse, error) {
	return l.client.List(ctx, request)
}

// NewSubscriptionsStatusObserver builds an observer. A nil WorkloadClusters
// client is allowed so reconciliation can still report that status is unavailable.
func NewSubscriptionsStatusObserver(workloadClusters models.WorkloadClustersLister, logger *slog.Logger, namespace string) (*SubscriptionsStatusObserver, error) {
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if namespace == "" {
		namespace = envOrDefault("AI_GRID_SUBSCRIPTION_NAMESPACE", defaultSubscriptionNamespace)
	}
	return &SubscriptionsStatusObserver{
		workloadClusters: workloadClusters, logger: logger, namespace: namespace,
	}, nil
}

// NewSubscriptionsStatusObserverWithClient builds an observer backed by the
// Fulfillment WorkloadClusters client.
func NewSubscriptionsStatusObserverWithClient(
	client privatev1.WorkloadClustersClient, logger *slog.Logger, namespace string,
) (*SubscriptionsStatusObserver, error) {
	if client == nil {
		return NewSubscriptionsStatusObserver(nil, logger, namespace)
	}
	return NewSubscriptionsStatusObserver(workloadClustersClientLister{client: client}, logger, namespace)
}

// SetOrganizationIDForTenant sets the resolver that maps an OSAC Tenant ID to
// the organization ID the Git projector uses to qualify owner groups, so the
// observed AuthPolicy matches the managed one. Without it the Tenant ID is
// used.
func (o *SubscriptionsStatusObserver) SetOrganizationIDForTenant(value func(context.Context, string) (string, error)) *SubscriptionsStatusObserver {
	o.organizationIDForTenant = value
	return o
}

// Observe gathers the current Subscription, AuthPolicy and ModelRegistration
// status from catalog Application observations stored by Fulfillment.
func (o *SubscriptionsStatusObserver) Observe(ctx context.Context, maasHubID string, subscription *privatev1.Subscription) (*privatev1.SubscriptionStatus, error) {
	return o.ObserveAtRevision(ctx, maasHubID, "", subscription)
}

// ObserveAtRevision is Observe for desired state projected at the given catalog
// revision: reports for an older revision cannot attest that it is applied. An
// empty revision skips that check.
//
// When MaaS Hub status cannot be read, it returns the status to store together
// with an error wrapping ErrStatusUnavailable.
func (o *SubscriptionsStatusObserver) ObserveAtRevision(
	ctx context.Context, maasHubID, revision string, subscription *privatev1.Subscription,
) (*privatev1.SubscriptionStatus, error) {
	if subscription == nil || subscription.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	object := &publicv1.Subscription{}
	if err := mapProto(subscription, object); err != nil {
		return nil, status.Errorf(codes.Internal, "map stored Subscription for status observation: %v", err)
	}
	object = CleanOutputFields(object)
	groupOrganizationID, err := o.groupOrganizationID(ctx, object)
	if err != nil {
		return nil, err
	}
	policy, err := desiredAuthPolicyForOrganization(object, o.namespace, groupOrganizationID)
	if err != nil {
		return nil, err
	}
	reports, reportErr := o.statusReports(ctx, maasHubID, revision)
	if reportErr != nil {
		// Partial reports are not a consistent observation.
		reports = nil
	}
	observed := proto.Clone(object).(*publicv1.Subscription)
	if reportErr == nil {
		observed = withSubscriptionStatus(observed, reports["subscriptions"], reports["models"], o.namespace)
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
				Type: ConditionReady, Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
				Reason:  proto.String("SavedToGit"),
				Message: proto.String("Saved to Git; MaaS Hub catalog observations are unavailable, so live status cannot be mirrored."),
			}
			statusValue.Phase = PhaseActive
			statusValue.Conditions = []*publicv1.SubscriptionCondition{saved, {
				Type:   ConditionMirrored,
				Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason: proto.String("ObservationsUnavailable"),
				Message: proto.String("Live MaaS Hub status is not mirrored because catalog Application observations are unavailable; " +
					"SavedToGit reflects Git persistence only, not reconciliation on the cluster."),
			}}
			o.logger.WarnContext(ctx, "cannot read AI Grid subscription status; reporting SavedToGit", "maas_hub_workload_cluster", maasHubID, "error", reportErr)
		} else {
			statusValue.Phase = PhasePending
			statusValue.Conditions = []*publicv1.SubscriptionCondition{{
				Type: ConditionReady, Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason:  proto.String("HubUnavailable"),
				Message: proto.String("Git state is saved, but MaaS status could not be read from the registered MAAS_HUB WorkloadCluster."),
			}}
			o.logger.WarnContext(ctx, "cannot read AI Grid subscription status", "maas_hub_workload_cluster", maasHubID, "error", reportErr)
		}
	}
	privateStatus := &privatev1.SubscriptionStatus{}
	if err := mapProto(statusValue, privateStatus); err != nil {
		return nil, status.Errorf(codes.Internal, "map observed Subscription status: %v", err)
	}
	if policy != nil {
		privatePolicy := &privatev1.AuthPolicy{}
		if err := mapProto(policy, privatePolicy); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed AuthPolicy status: %v", err)
		}
		privateStatus.SetAuthPolicies([]*privatev1.AuthPolicy{privatePolicy})
	}
	privateRegistrations := make([]*privatev1.ModelRegistration, 0, len(registrations))
	for _, registration := range registrations {
		mapped := &privatev1.ModelRegistration{}
		if err := mapProto(registration, mapped); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed ModelRegistration: %v", err)
		}
		privateRegistrations = append(privateRegistrations, mapped)
	}
	privateStatus.SetModelRegistrations(privateRegistrations)
	if reportErr != nil && !isSoftStatusErr(reportErr) {
		return privateStatus, fmt.Errorf("%w: %w", ErrStatusUnavailable, reportErr)
	}
	return privateStatus, nil
}

func (o *SubscriptionsStatusObserver) groupOrganizationID(ctx context.Context, object *publicv1.Subscription) (string, error) {
	tenantID := object.GetSpec().GetOrganization().GetId()
	if o.organizationIDForTenant == nil {
		return tenantID, nil
	}
	organizationID, err := o.organizationIDForTenant(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: %w", ID(object), tenantID, err)
	}
	if organizationID == "" {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: organization ID is empty", ID(object), tenantID)
	}
	return organizationID, nil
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
	return err != nil && (errors.Is(err, models.ErrCatalogObservationsUnavailable) || errors.Is(err, errMaaSHubUnavailable))
}

func (o *SubscriptionsStatusObserver) statusReports(ctx context.Context, maasHubID, revision string) (map[string]models.ObjectReports, error) {
	if o.workloadClusters == nil {
		return nil, errMaaSHubUnavailable
	}
	// Bound the hub lookups as well as the reads: a WorkloadClusters call
	// that never answers must not block reconciliation.
	ctx, cancel := context.WithTimeout(ctx, models.CatalogStatusTimeout)
	defer cancel()
	// Callers pass an empty ID when they could not resolve the hub. Resolve it
	// again so that only "no hub registered" is soft; a failure to list hubs
	// is a real read failure.
	if maasHubID == "" {
		id, err := models.RegisteredMaaSHubIDFromLister(ctx, o.workloadClusters)
		if err != nil {
			if errors.Is(err, models.ErrNoMaaSHubRegistered) {
				return nil, errMaaSHubUnavailable
			}
			return nil, err
		}
		maasHubID = id
	}
	reader, err := models.CatalogStatusReaderForMaaSHub(ctx, o.workloadClusters, maasHubID)
	if errors.Is(err, models.ErrNoMaaSHubRegistered) {
		return nil, errMaaSHubUnavailable
	}
	if err != nil {
		return nil, err
	}
	if revision != "" {
		reader.AtRevision(revision)
	}
	result := map[string]models.ObjectReports{}
	for _, request := range []struct {
		key  string
		set  models.CatalogSet
		kind string
	}{
		{"subscriptions", models.SubscriptionsSet, "MaaSSubscription"},
		{"policies", models.SubscriptionsSet, "MaaSAuthPolicy"},
		{"models", models.IngressSet, "MaaSModelRef"},
	} {
		reports, err := reader.Read(ctx, request.set, request.kind)
		if err != nil {
			return result, err
		}
		result[request.key] = reports
	}
	return result, nil
}
