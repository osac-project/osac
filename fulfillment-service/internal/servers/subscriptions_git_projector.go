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
	"bytes"
	"context"
	"errors"
	"log/slog"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/dynamic"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionsGitProjector projects database-backed subscriptions and reads
// MaaS deployment observations for status feedback.
type SubscriptionsGitProjector struct {
	store              *subscriptionGitStore
	hubClientProvider  HubClientProvider
	logger             *slog.Logger
	objectMapper       *GenericMapper[*privatev1.Subscription, *publicv1.Subscription]
	statusMapper       *GenericMapper[*publicv1.SubscriptionStatus, *privatev1.SubscriptionStatus]
	policyMapper       *GenericMapper[*publicv1.AuthPolicy, *privatev1.AuthPolicy]
	registrationMapper *GenericMapper[*publicv1.ModelRegistration, *privatev1.ModelRegistration]
}

func NewSubscriptionsGitProjector(writer gitops.Writer, provider HubClientProvider, logger *slog.Logger, namespace string) (*SubscriptionsGitProjector, error) {
	if writer == nil {
		return nil, errors.New("git writer is mandatory")
	}
	if logger == nil {
		return nil, errors.New("logger is mandatory")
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
	return &SubscriptionsGitProjector{
		store:             &subscriptionGitStore{writer: writer, namespace: namespace},
		hubClientProvider: provider, logger: logger, objectMapper: objectMapper,
		statusMapper: statusMapper, policyMapper: policyMapper, registrationMapper: registrationMapper,
	}, nil
}

// Reconcile persists one Subscription's desired state in Git and returns
// observed MaaS state for storage in PostgreSQL. A deletion removes the Git
// manifest before the caller releases the database finalizer.
func (p *SubscriptionsGitProjector) Reconcile(ctx context.Context, hubID string, subscription *privatev1.Subscription) (*privatev1.SubscriptionStatus, error) {
	if subscription == nil || subscription.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	if subscription.GetMetadata().GetDeletionTimestamp() != nil {
		return nil, p.delete(ctx, subscription.GetId())
	}
	publicSubscription := &publicv1.Subscription{}
	if err := p.objectMapper.Copy(ctx, subscription, publicSubscription); err != nil {
		return nil, status.Errorf(codes.Internal, "map stored Subscription for Git projection: %v", err)
	}
	publicSubscription = cleanSubscriptionOutputFields(publicSubscription)
	if err := p.project(ctx, publicSubscription); err != nil {
		return nil, err
	}
	return p.observedStatus(ctx, hubID, publicSubscription)
}

func (p *SubscriptionsGitProjector) project(ctx context.Context, subscription *publicv1.Subscription) error {
	id := subscriptionID(subscription)
	head, err := p.store.writer.Head(ctx)
	if err != nil {
		return subscriptionGitError("reconcile", id, err)
	}
	data, err := renderSubscriptionDoc(subscription, p.store.namespace, subscription.GetMetadata().GetVersion())
	if err != nil {
		return err
	}
	current, err := head.Read(subscriptionGitPath(id))
	if errors.Is(err, gitops.ErrNotFound) {
		read, err := p.store.ensureSubscriptionModelsExist(head, "create", subscription)
		if err != nil {
			return err
		}
		_, err = p.store.commitSubscription(ctx, head, "create", subscription, subscription.GetMetadata().GetVersion(), read)
		return err
	}
	if err != nil {
		return subscriptionGitError("read", id, err)
	}
	if bytes.Equal(current, data) {
		return nil
	}
	read, err := p.store.ensureSubscriptionModelsExist(head, "update", subscription)
	if err != nil {
		return err
	}
	if _, err := p.store.writer.Commit(ctx, head.Revision(), gitops.Change{
		Put: map[string][]byte{subscriptionGitPath(id): data}, Read: read,
		Message: "subscriptions: reconcile " + id,
	}); err != nil {
		if errors.Is(err, gitops.ErrConflict) {
			return err
		}
		return subscriptionGitError("update", id, err)
	}
	return nil
}

func (p *SubscriptionsGitProjector) delete(ctx context.Context, id string) error {
	head, err := p.store.writer.Head(ctx)
	if err != nil {
		return subscriptionGitError("delete", id, err)
	}
	if _, err := head.Read(subscriptionGitPath(id)); errors.Is(err, gitops.ErrNotFound) {
		return nil
	} else if err != nil {
		return subscriptionGitError("delete", id, err)
	}
	if _, err := p.store.writer.Commit(ctx, head.Revision(), gitops.Change{
		Delete: []string{subscriptionGitPath(id)}, Message: "subscriptions: delete " + id,
	}); err != nil {
		if errors.Is(err, gitops.ErrConflict) {
			return err
		}
		return subscriptionGitError("delete", id, err)
	}
	return nil
}

func (p *SubscriptionsGitProjector) observedStatus(ctx context.Context, hubID string, object *publicv1.Subscription) (*privatev1.SubscriptionStatus, error) {
	reports, reportErr := p.statusReports(ctx, hubID)
	observed := proto.Clone(object).(*publicv1.Subscription)
	observed = withSubscriptionStatus(observed, reports["subscriptions"])
	policy := desiredSubscriptionAuthPolicy(object, p.store.namespace)
	policy = withAuthPolicyStatus(policy, reports["policies"])
	registrations := subscriptionModelRegistrations(object, p.store.namespace, reports["models"])
	statusValue := observed.GetStatus()
	if statusValue == nil {
		statusValue = &publicv1.SubscriptionStatus{}
	}
	if reportErr != nil {
		statusValue.Phase = "Pending"
		statusValue.Conditions = []*publicv1.SubscriptionCondition{{
			Type: "Ready", Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
			Reason:  proto.String("HubUnavailable"),
			Message: proto.String("Git state is saved, but MaaS status could not be read from the AI Grid Hub."),
		}}
		p.logger.WarnContext(ctx, "cannot read AI Grid subscription status", "hub", hubID, "error", reportErr)
	}
	privateStatus := &privatev1.SubscriptionStatus{}
	if err := p.statusMapper.Copy(ctx, statusValue, privateStatus); err != nil {
		return nil, status.Errorf(codes.Internal, "map observed Subscription status: %v", err)
	}
	if policy != nil {
		privatePolicy := &privatev1.AuthPolicy{}
		if err := p.policyMapper.Copy(ctx, policy, privatePolicy); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed AuthPolicy status: %v", err)
		}
		privateStatus.SetAuthPolicies([]*privatev1.AuthPolicy{privatePolicy})
	}
	privateRegistrations := make([]*privatev1.ModelRegistration, 0, len(registrations))
	for _, registration := range registrations {
		mapped := &privatev1.ModelRegistration{}
		if err := p.registrationMapper.Copy(ctx, registration, mapped); err != nil {
			return nil, status.Errorf(codes.Internal, "map observed ModelRegistration: %v", err)
		}
		privateRegistrations = append(privateRegistrations, mapped)
	}
	privateStatus.SetModelRegistrations(privateRegistrations)
	return privateStatus, nil
}

func (p *SubscriptionsGitProjector) statusReports(ctx context.Context, hubID string) (map[string]ObjectReports, error) {
	if hubID == "" {
		return nil, status.Error(codes.Unavailable, "AI Grid Hub is unavailable")
	}
	if p.hubClientProvider == nil {
		return nil, status.Error(codes.Unavailable, "AI Grid Hub status client is not configured")
	}
	hub, err := p.hubClientProvider.GetClient(ctx, hubID)
	if err != nil {
		return nil, err
	}
	if hub.Config == nil {
		return nil, status.Errorf(codes.Internal, "AI Grid Hub %q has no Kubernetes client configuration", hubID)
	}
	client, err := dynamic.NewForConfig(hub.Config)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "cannot configure AI Grid Hub status client: %v", err)
	}
	reader := NewCatalogStatusReader(client, CatalogApps{
		Namespace:     envOrDefault("AI_GRID_CATALOG_APP_NAMESPACE", DefaultCatalogAppNamespace),
		Models:        envOrDefault("AI_GRID_CATALOG_MODELS_APPSET", DefaultCatalogModelsAppSet),
		Ingress:       envOrDefault("AI_GRID_CATALOG_INGRESS_APPSET", DefaultCatalogIngressAppSet),
		Subscriptions: envOrDefault("AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET", DefaultCatalogSubscriptionsAppSet),
	}).SetLogger(p.logger)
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
