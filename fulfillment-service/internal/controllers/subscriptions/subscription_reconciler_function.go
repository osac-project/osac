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

// Package subscriptions projects database-backed Subscriptions into the AI
// Grid GitOps catalog and stores MaaS feedback through the private API.
package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/models"
	subscriptiondomain "github.com/osac-project/osac/fulfillment-service/internal/subscriptions"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	subscriptionRetryDelay = 30 * time.Second
	// maasHubLookupTimeout bounds the lookup of the registered MaaS Hub so an
	// unanswered call cannot block reconciliation.
	maasHubLookupTimeout = 15 * time.Second
)

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	projector  *subscriptiondomain.SubscriptionsGitProjector
	observer   *subscriptiondomain.SubscriptionsStatusObserver
}

func NewFunction() *FunctionBuilder { return &FunctionBuilder{} }

func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

func (b *FunctionBuilder) SetProjector(value *subscriptiondomain.SubscriptionsGitProjector) *FunctionBuilder {
	b.projector = value
	return b
}

func (b *FunctionBuilder) SetStatusObserver(value *subscriptiondomain.SubscriptionsStatusObserver) *FunctionBuilder {
	b.observer = value
	return b
}

func (b *FunctionBuilder) Build() (*function, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.connection == nil {
		return nil, errors.New("connection is mandatory")
	}
	if b.projector == nil {
		return nil, errors.New("subscriptions Git projector is mandatory")
	}
	if b.observer == nil {
		return nil, errors.New("subscriptions status observer is mandatory")
	}
	return &function{
		logger:                 b.logger,
		subscriptionsClient:    privatev1.NewSubscriptionsClient(b.connection),
		workloadClustersClient: privatev1.NewWorkloadClustersClient(b.connection),
		projector:              b.projector, observer: b.observer,
	}, nil
}

type function struct {
	logger                 *slog.Logger
	subscriptionsClient    privatev1.SubscriptionsClient
	workloadClustersClient privatev1.WorkloadClustersClient
	projector              *subscriptiondomain.SubscriptionsGitProjector
	observer               *subscriptiondomain.SubscriptionsStatusObserver
}

func (f *function) Run(ctx context.Context, subscription *privatev1.Subscription) error {
	if subscription == nil || subscription.GetId() == "" {
		return status.Error(codes.InvalidArgument, "subscription and subscription.id are required")
	}
	if subscription.GetMetadata().GetDeletionTimestamp() != nil {
		if err := f.projector.Reconcile(ctx, subscription); err != nil {
			return controllers.RequeueAtInterval(err, subscriptionRetryDelay)
		}
		if err := f.removeGitFinalizer(ctx, subscription); err != nil {
			return controllers.RequeueAtInterval(err, subscriptionRetryDelay)
		}
		return nil
	}

	// Project desired state before observing the MaaS Hub so a status outage does not
	// block Git reconciliation.
	revision, err := f.projector.ReconcileRevision(ctx, subscription)
	if err != nil {
		return controllers.RequeueAtInterval(err, subscriptionRetryDelay)
	}
	maasHubID, err := f.registeredMaaSHubID(ctx)
	if err != nil {
		f.logger.WarnContext(ctx, "cannot resolve registered MaaS Hub for Subscription status", "error", err)
		maasHubID = ""
	}
	statusValue, observeErr := f.observer.ObserveAtRevision(ctx, maasHubID, revision, subscription)
	if statusValue == nil {
		return controllers.RequeueAtInterval(observeErr, subscriptionRetryDelay)
	}
	if !proto.Equal(subscription.GetStatus(), statusValue) {
		// Lock on the version that was observed, so a status computed from an
		// older spec is rejected and the next pass observes the new one.
		_, err = f.subscriptionsClient.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
			Object: privatev1.Subscription_builder{
				Id:       subscription.GetId(),
				Metadata: privatev1.Metadata_builder{Version: subscription.GetMetadata().GetVersion()}.Build(),
				Status:   statusValue,
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
			Lock:       true,
		}.Build())
		if err != nil {
			return controllers.RequeueAtInterval(fmt.Errorf("report observed Subscription status: %w", err), subscriptionRetryDelay)
		}
	}
	// The status read failed: the stored status reports it, and the next
	// attempt observes the MaaS Hub again.
	if observeErr != nil {
		return controllers.RequeueAtInterval(observeErr, subscriptionRetryDelay)
	}
	return nil
}

func (f *function) registeredMaaSHubID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, maasHubLookupTimeout)
	defer cancel()
	return models.RegisteredMaaSHubID(ctx, f.workloadClustersClient)
}

func (f *function) removeGitFinalizer(ctx context.Context, subscription *privatev1.Subscription) error {
	metadata := subscription.GetMetadata()
	if !slices.Contains(metadata.GetFinalizers(), subscriptiondomain.GitFinalizer) {
		return nil
	}
	updated := proto.Clone(subscription).(*privatev1.Subscription)
	finalizers := slices.DeleteFunc(slices.Clone(metadata.GetFinalizers()), func(value string) bool {
		return value == subscriptiondomain.GitFinalizer
	})
	updated.GetMetadata().SetFinalizers(finalizers)
	_, err := f.subscriptionsClient.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
		Lock:       true,
	}.Build())
	return err
}
