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
	"log/slog"
	"os"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	"github.com/osac-project/osac/fulfillment-service/internal/models"
	"github.com/osac-project/osac/fulfillment-service/internal/subscriptions"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

const defaultSubscriptionNamespace = subscriptions.DefaultNamespace

const (
	subscriptionDisplayName        = subscriptions.DisplayNameAnnotation
	subscriptionDescription        = subscriptions.DescriptionAnnotation
	apiKeyRetainOnDeleteAnnotation = subscriptions.RetainAPIKeysOnDeleteAnnotation
)

func envOrDefault(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok && value != "" {
		return value
	}
	return fallback
}

func validModelID(id string) bool { return models.ValidModelID(id) }

func int32FromInt64(value int64) (int32, bool) { return models.Int32FromInt64(value) }

type subscriptionPaths = subscriptions.Paths

func subscriptionID(object *publicv1.Subscription) string { return subscriptions.ID(object) }

func validateSubscriptionID(id string) error { return subscriptions.ValidateSubscriptionID(id) }

func validateSubscriptionSpec(spec *publicv1.SubscriptionSpec) error {
	return subscriptions.ValidateSubscriptionSpec(spec)
}

func validateSubscriptionMetadata(meta *publicv1.Metadata) error {
	return subscriptions.ValidateSubscriptionMetadata(meta)
}

func qualifiedSubscriptionGroups(spec *publicv1.SubscriptionSpec) ([]string, error) {
	return subscriptions.QualifiedSubscriptionGroups(spec)
}

func subscriptionUpdatePaths(mask *fieldmaskpb.FieldMask, object *publicv1.Subscription) (subscriptionPaths, error) {
	return subscriptions.UpdatePaths(mask, object)
}

func mergeSubscription(stored, incoming *publicv1.Subscription, paths subscriptionPaths) *publicv1.Subscription {
	return subscriptions.Merge(stored, incoming, paths)
}

func validateSubscriptionOrganizationImmutable(current, next *publicv1.SubscriptionSpec) error {
	return subscriptions.ValidateSubscriptionOrganizationImmutable(current, next)
}

func cleanSubscriptionOutputFields(object *publicv1.Subscription) *publicv1.Subscription {
	return subscriptions.CleanOutputFields(object)
}

func desiredSubscriptionAuthPolicy(sub *publicv1.Subscription, namespace string) *publicv1.AuthPolicy {
	return subscriptions.DesiredAuthPolicy(sub, namespace)
}

func subscriptionModelRegistrations(sub *publicv1.Subscription, namespace string, reports models.ObjectReports) []*publicv1.ModelRegistration {
	return subscriptions.ModelRegistrations(sub, namespace, reports)
}

func subscriptionDAOUpdateMask(paths subscriptionPaths) []string {
	var result []string
	if paths.Labels() {
		result = append(result, "metadata.labels")
	}
	if paths.Annotations() {
		result = append(result, "metadata.annotations")
	}
	if paths.WholeSpec() {
		return append(result, "spec")
	}
	if paths.Owner() {
		result = append(result, "spec.owner")
	}
	if paths.ModelRefs() {
		result = append(result, "spec.model_refs")
	}
	if paths.Priority() {
		result = append(result, "spec.priority")
	}
	if paths.Organization() {
		result = append(result, "spec.organization")
	}
	if paths.TokenMetadata() {
		result = append(result, "spec.token_metadata")
	}
	if paths.InferencePriority() {
		result = append(result, "spec.inference_priority")
	}
	if paths.Guardrails() {
		result = append(result, "spec.guardrails")
	}
	return result
}

// These aliases keep server-level tests and builders source-compatible while
// the controller-facing implementations live in internal/subscriptions.
type SubscriptionsGitProjector = subscriptions.SubscriptionsGitProjector
type SubscriptionsStatusObserver = subscriptions.SubscriptionsStatusObserver

func NewSubscriptionsGitProjector(writer gitops.Writer, logger *slog.Logger, namespace string, organizationIDForTenant func(context.Context, string) (string, error)) (*SubscriptionsGitProjector, error) {
	return subscriptions.NewSubscriptionsGitProjector(writer, logger, namespace, organizationIDForTenant)
}

func NewSubscriptionsStatusObserver(workloadClusters models.WorkloadClustersLister, logger *slog.Logger, namespace string) (*SubscriptionsStatusObserver, error) {
	return subscriptions.NewSubscriptionsStatusObserver(workloadClusters, logger, namespace)
}

func NewSubscriptionsStatusObserverWithClient(client privatev1.WorkloadClustersClient, logger *slog.Logger, namespace string) (*SubscriptionsStatusObserver, error) {
	return subscriptions.NewSubscriptionsStatusObserverWithClient(client, logger, namespace)
}

func subscriptionGitPath(id string) string { return subscriptions.GitPath(id) }
