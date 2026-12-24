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
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionsGitProjector projects database-backed subscriptions into Git.
type SubscriptionsGitProjector struct {
	store                   *subscriptionGitStore
	organizationIDForTenant func(context.Context, string) (string, error)
}

func NewSubscriptionsGitProjector(writer gitops.Writer, logger *slog.Logger, namespace string, organizationIDForTenant func(context.Context, string) (string, error)) (*SubscriptionsGitProjector, error) {
	if writer == nil {
		return nil, errors.New("git writer is mandatory")
	}
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if organizationIDForTenant == nil {
		return nil, errors.New("tenant organization ID resolver is mandatory")
	}
	if namespace == "" {
		namespace = envOrDefault("AI_GRID_SUBSCRIPTION_NAMESPACE", defaultSubscriptionNamespace)
	}
	return &SubscriptionsGitProjector{
		store:                   &subscriptionGitStore{writer: writer, namespace: namespace},
		organizationIDForTenant: organizationIDForTenant,
	}, nil
}

// Reconcile persists one Subscription's desired state in Git. A deletion
// removes the Git manifest before the caller releases the database finalizer.
func (p *SubscriptionsGitProjector) Reconcile(ctx context.Context, subscription *privatev1.Subscription) error {
	_, err := p.ReconcileRevision(ctx, subscription)
	return err
}

// ReconcileRevision is Reconcile, and also returns the catalog revision that
// contains the Subscription's desired state. A deletion returns no revision.
func (p *SubscriptionsGitProjector) ReconcileRevision(ctx context.Context, subscription *privatev1.Subscription) (string, error) {
	if subscription == nil || subscription.GetId() == "" {
		return "", status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	if subscription.GetMetadata().GetDeletionTimestamp() != nil {
		return "", p.delete(ctx, subscription.GetId())
	}
	publicSubscription := &publicv1.Subscription{}
	if err := mapProto(subscription, publicSubscription); err != nil {
		return "", status.Errorf(codes.Internal, "map stored Subscription for Git projection: %v", err)
	}
	publicSubscription = CleanOutputFields(publicSubscription)
	return p.project(ctx, publicSubscription)
}

func mapProto(from, to proto.Message) error {
	encoded, err := protojson.Marshal(from)
	if err != nil {
		return err
	}
	return (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(encoded, to)
}

func (p *SubscriptionsGitProjector) project(ctx context.Context, subscription *publicv1.Subscription) (string, error) {
	id := subscriptionID(subscription)
	osacTenantID := subscription.GetSpec().GetOrganization().GetId()
	groupOrganizationID, err := p.organizationIDForTenant(ctx, osacTenantID)
	if err != nil {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: %w", id, osacTenantID, err)
	}
	if groupOrganizationID == "" {
		return "", fmt.Errorf("resolve Keycloak organization for Subscription %q tenant %q: organization ID is empty", id, osacTenantID)
	}
	head, err := p.store.writer.Head(ctx)
	if err != nil {
		return "", subscriptionGitError("reconcile", id, err)
	}
	return p.projectAt(ctx, head, subscription, groupOrganizationID)
}

func (p *SubscriptionsGitProjector) projectAt(ctx context.Context, head gitops.Snapshot, subscription *publicv1.Subscription, groupOrganizationID string) (string, error) {
	id := subscriptionID(subscription)
	current, err := head.Read(subscriptionGitPath(id))
	if errors.Is(err, gitops.ErrNotFound) {
		read, err := p.store.ensureSubscriptionModelsExist(head, "create", subscription)
		if err != nil {
			return "", err
		}
		data, err := renderSubscriptionDocForOrganizations(
			subscription, p.store.namespace, subscription.GetMetadata().GetVersion(), groupOrganizationID, groupOrganizationID,
		)
		if err != nil {
			return "", err
		}
		return p.commit(ctx, head, "create", id, data, read)
	}
	if err != nil {
		return "", subscriptionGitError("read", id, err)
	}
	// MaaS makes organization.id immutable after creation. Preserve an existing
	// association while correcting the group scope; new subscriptions use the
	// Keycloak organization ID for both fields.
	associationOrganizationID, err := subscriptionOrganizationIDFromManifest(current)
	if err != nil {
		return "", subscriptionGitError("read", id, err)
	}
	if associationOrganizationID == "" {
		associationOrganizationID = groupOrganizationID
	}
	data, err := renderSubscriptionDocForOrganizations(
		subscription,
		p.store.namespace,
		subscription.GetMetadata().GetVersion(),
		associationOrganizationID,
		groupOrganizationID,
	)
	if err != nil {
		return "", err
	}
	if bytes.Equal(current, data) {
		if head.Fresh() {
			return head.Revision(), nil
		}
		// A cached snapshot can miss a later change or deletion of the remote
		// manifest, so confirm against the remote before skipping the commit.
		fresh, err := p.store.writer.FreshHead(ctx)
		if err != nil {
			return "", subscriptionGitError("reconcile", id, err)
		}
		return p.projectAt(ctx, fresh, subscription, groupOrganizationID)
	}
	read, err := p.store.ensureSubscriptionModelsExist(head, "update", subscription)
	if err != nil {
		return "", err
	}
	return p.commit(ctx, head, "update", id, data, read)
}

func (p *SubscriptionsGitProjector) commit(ctx context.Context, head gitops.Snapshot, operation, id string, data []byte, read []string) (string, error) {
	message := "subscriptions: reconcile " + id
	if operation == "create" {
		message = "subscriptions: create " + id
	}
	revision, err := p.store.writer.Commit(ctx, head.Revision(), gitops.Change{
		Put: map[string][]byte{subscriptionGitPath(id): data}, Read: read, Message: message,
	})
	if err != nil {
		if errors.Is(err, gitops.ErrConflict) {
			return "", err
		}
		return "", subscriptionGitError(operation, id, err)
	}
	return revision, nil
}

func (p *SubscriptionsGitProjector) delete(ctx context.Context, id string) error {
	head, err := p.store.writer.Head(ctx)
	if err != nil {
		return subscriptionGitError("delete", id, err)
	}
	if _, err := head.Read(subscriptionGitPath(id)); errors.Is(err, gitops.ErrNotFound) {
		head, err = p.store.writer.FreshHead(ctx)
		if err != nil {
			return subscriptionGitError("delete", id, err)
		}
		if _, err := head.Read(subscriptionGitPath(id)); errors.Is(err, gitops.ErrNotFound) {
			return nil
		} else if err != nil {
			return subscriptionGitError("delete", id, err)
		}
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
