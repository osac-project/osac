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

// Keys of the catalog reports that a Subscription status observation reads.
const (
	subscriptionReportsKey = "subscriptions"
	policyReportsKey       = "policies"
	modelReportsKey        = "models"
)

// Messages stored in the public status when live status cannot be read. The
// details go to the log, because users cannot act on them.
const (
	subscriptionStatusNotObservedMessage = "Saved; live status is not available yet."
	subscriptionStatusUnavailableMessage = "Saved; live status could not be read and will be retried."
)

// SubscriptionsStatusObserver reads the catalog observations of the MaaS Hub
// and converts them into Subscription status.
type SubscriptionsStatusObserver struct {
	logger                  *slog.Logger
	namespace               string
	workloadClusters        WorkloadClustersLister
	organizationIDForTenant func(context.Context, string) (string, error)
}

// SubscriptionsStatusObserverBuilder contains the data and logic needed to
// create a SubscriptionsStatusObserver.
type SubscriptionsStatusObserverBuilder struct {
	logger                  *slog.Logger
	namespace               string
	workloadClusters        WorkloadClustersLister
	organizationIDForTenant func(context.Context, string) (string, error)
}

// ErrSubscriptionStatusUnavailable reports that MaaS Hub status could not be
// read. Observe still returns the status to store, and callers should retry
// the observation later.
var ErrSubscriptionStatusUnavailable = errors.New("MaaS Hub Subscription status is unavailable")

// NewSubscriptionsStatusObserver creates a builder for a Subscriptions status
// observer.
func NewSubscriptionsStatusObserver() *SubscriptionsStatusObserverBuilder {
	return &SubscriptionsStatusObserverBuilder{}
}

// SetLogger sets the logger. It is mandatory.
func (b *SubscriptionsStatusObserverBuilder) SetLogger(value *slog.Logger) *SubscriptionsStatusObserverBuilder {
	b.logger = value
	return b
}

// SetNamespace sets the namespace of the projected MaaS objects. The default
// is DefaultSubscriptionNamespace.
func (b *SubscriptionsStatusObserverBuilder) SetNamespace(value string) *SubscriptionsStatusObserverBuilder {
	b.namespace = value
	return b
}

// SetWorkloadClustersClient sets the client used to find the MaaS Hub and
// read its catalog observations. Without it the observer reports that live
// status is not available.
func (b *SubscriptionsStatusObserverBuilder) SetWorkloadClustersClient(
	value privatev1.WorkloadClustersClient,
) *SubscriptionsStatusObserverBuilder {
	if value == nil {
		b.workloadClusters = nil
	} else {
		b.workloadClusters = workloadClustersClientLister{client: value}
	}
	return b
}

// SetOrganizationIDForTenant sets the resolver that maps an OSAC Tenant ID to
// the organization ID the Git projector uses to qualify owner groups, so the
// observed AuthPolicy matches the managed one. Without it the Tenant ID is
// used.
func (b *SubscriptionsStatusObserverBuilder) SetOrganizationIDForTenant(
	value func(context.Context, string) (string, error),
) *SubscriptionsStatusObserverBuilder {
	b.organizationIDForTenant = value
	return b
}

// Build uses the data stored in the builder to create the observer.
func (b *SubscriptionsStatusObserverBuilder) Build() (*SubscriptionsStatusObserver, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	namespace := b.namespace
	if namespace == "" {
		namespace = DefaultSubscriptionNamespace
	}
	return &SubscriptionsStatusObserver{
		logger:                  b.logger,
		namespace:               namespace,
		workloadClusters:        b.workloadClusters,
		organizationIDForTenant: b.organizationIDForTenant,
	}, nil
}

// Observe gathers the current Subscription, AuthPolicy and ModelRegistration
// status from the catalog observations stored by Fulfillment.
func (o *SubscriptionsStatusObserver) Observe(ctx context.Context, maasHubID string, subscription *privatev1.Subscription) (*privatev1.SubscriptionStatus, error) {
	return o.ObserveAtRevision(ctx, maasHubID, "", subscription)
}

// ObserveAtRevision is Observe for desired state projected at the given catalog
// revision: reports for an older revision cannot attest that it is applied. An
// empty revision skips that check.
//
// The returned status holds only what was observed. When MaaS Hub status
// cannot be read it has no phase, policies or registrations, only conditions
// that say so, and for a read failure the error wraps
// ErrSubscriptionStatusUnavailable.
func (o *SubscriptionsStatusObserver) ObserveAtRevision(
	ctx context.Context, maasHubID, revision string, subscription *privatev1.Subscription,
) (*privatev1.SubscriptionStatus, error) {
	if subscription == nil || subscription.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	object := &publicv1.Subscription{}
	if err := copyProtoMessage(subscription, object); err != nil {
		return nil, status.Errorf(codes.Internal, "map stored Subscription for status observation: %v", err)
	}
	object = CleanSubscriptionOutputFields(object)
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
		return o.unobservedStatus(ctx, object, maasHubID, reportErr)
	}
	observed := withSubscriptionStatus(
		proto.Clone(object).(*publicv1.Subscription), reports[subscriptionReportsKey], reports[modelReportsKey], o.namespace,
	)
	policy = withAuthPolicyStatus(policy, reports[policyReportsKey])
	registrations := SubscriptionModelRegistrations(object, o.namespace, reports[modelReportsKey])
	privateStatus := &privatev1.SubscriptionStatus{}
	if err := copyProtoMessage(observed.GetStatus(), privateStatus); err != nil {
		return nil, status.Errorf(codes.Internal, "map observed Subscription status: %v", err)
	}
	// Store policies and registrations only when the catalog reported them;
	// otherwise they would be desired state presented as observed. Get and
	// Create still return the desired ones when status has none.
	if len(reports[policyReportsKey]) > 0 {
		privatePolicy := &privatev1.AuthPolicy{}
		if err := copyProtoMessage(policy, privatePolicy); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed AuthPolicy status: %v", err)
		}
		privateStatus.SetAuthPolicies([]*privatev1.AuthPolicy{privatePolicy})
	}
	if len(reports[modelReportsKey]) > 0 {
		privateRegistrations := make([]*privatev1.ModelRegistration, 0, len(registrations))
		for _, registration := range registrations {
			mapped := &privatev1.ModelRegistration{}
			if err := copyProtoMessage(registration, mapped); err != nil {
				return nil, status.Errorf(codes.Internal, "map observed ModelRegistration: %v", err)
			}
			privateRegistrations = append(privateRegistrations, mapped)
		}
		privateStatus.SetModelRegistrations(privateRegistrations)
	}
	return privateStatus, nil
}

// unobservedStatus returns the status to store when MaaS Hub status cannot be
// read. It keeps conditions other than Ready and Mirrored, and reports neither
// a phase nor readiness, because nothing was observed. When there is no MaaS
// Hub or no catalog observations to read, desired state is saved and the
// Ready reason says so; a read failure also returns an error so the caller
// retries.
func (o *SubscriptionsStatusObserver) unobservedStatus(
	ctx context.Context, object *publicv1.Subscription, maasHubID string, reportErr error,
) (*privatev1.SubscriptionStatus, error) {
	soft := isSoftStatusErr(reportErr)
	reason, message := SubscriptionReasonHubUnavailable, subscriptionStatusUnavailableMessage
	if soft {
		reason, message = ReasonSavedToGit, subscriptionStatusNotObservedMessage
		o.logger.WarnContext(ctx, "Subscription status is not observed because the MaaS Hub catalog observations are unavailable",
			slog.String("subscription", object.GetId()), slog.String("maas_hub", maasHubID), slog.Any("error", reportErr))
	} else {
		o.logger.WarnContext(ctx, "Failed to read Subscription status from the MaaS Hub",
			slog.String("subscription", object.GetId()), slog.String("maas_hub", maasHubID), slog.Any("error", reportErr))
	}
	privateStatus := privatev1.SubscriptionStatus_builder{
		Conditions: []*privatev1.SubscriptionCondition{
			privatev1.SubscriptionCondition_builder{
				Type:    SubscriptionConditionReady,
				Status:  privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
				Reason:  proto.String(reason),
				Message: proto.String(message),
			}.Build(),
			privatev1.SubscriptionCondition_builder{
				Type:    SubscriptionConditionMirrored,
				Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason:  proto.String(SubscriptionReasonObservationsUnavailable),
				Message: proto.String(message),
			}.Build(),
		},
	}.Build()
	for _, condition := range object.GetStatus().GetConditions() {
		if condition.GetType() == SubscriptionConditionReady || condition.GetType() == SubscriptionConditionMirrored {
			continue
		}
		mapped := &privatev1.SubscriptionCondition{}
		if err := copyProtoMessage(condition, mapped); err != nil {
			return nil, status.Errorf(codes.Internal, "map Subscription condition: %v", err)
		}
		privateStatus.SetConditions(append(privateStatus.GetConditions(), mapped))
	}
	if soft {
		return privateStatus, nil
	}
	return privateStatus, fmt.Errorf("%w: %w", ErrSubscriptionStatusUnavailable, reportErr)
}

func (o *SubscriptionsStatusObserver) groupOrganizationID(ctx context.Context, object *publicv1.Subscription) (string, error) {
	tenantID := object.GetSpec().GetOrganization().GetId()
	if o.organizationIDForTenant == nil {
		return tenantID, nil
	}
	organizationID, err := o.organizationIDForTenant(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: %w", SubscriptionID(object), tenantID, err)
	}
	if organizationID == "" {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: organization ID is empty", SubscriptionID(object), tenantID)
	}
	return organizationID, nil
}

// errMaaSHubUnavailable reports that no MaaS Hub WorkloadCluster is registered
// (or no WorkloadClusters client is configured), so there is nothing to
// observe.
var errMaaSHubUnavailable = status.Error(codes.Unavailable, "registered MAAS_HUB WorkloadCluster is unavailable")

// isSoftStatusErr reports whether err means that there is no MaaS Hub or no
// catalog observations to read, rather than a failure to read them.
func isSoftStatusErr(err error) bool {
	return err != nil && (errors.Is(err, errCatalogObservationsUnavailable) || errors.Is(err, errMaaSHubUnavailable))
}

func (o *SubscriptionsStatusObserver) statusReports(ctx context.Context, maasHubID, revision string) (map[string]ObjectReports, error) {
	if o.workloadClusters == nil {
		return nil, errMaaSHubUnavailable
	}
	// Bound the hub lookups as well as the reads: a WorkloadClusters call
	// that never answers must not block reconciliation.
	ctx, cancel := context.WithTimeout(ctx, modelCatalogStatusTimeout)
	defer cancel()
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
	if revision != "" {
		reader.atRevision(revision)
	}
	result := map[string]ObjectReports{}
	for _, request := range []struct {
		key  string
		set  CatalogSet
		kind string
	}{
		{subscriptionReportsKey, SubscriptionsSet, maasSubscriptionKind},
		{policyReportsKey, SubscriptionsSet, maasAuthPolicyKind},
		{modelReportsKey, IngressSet, maasModelRefKind},
	} {
		reports, err := reader.Read(ctx, request.set, request.kind)
		if err != nil {
			return nil, err
		}
		result[request.key] = reports
	}
	return result, nil
}
