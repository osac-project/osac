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
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	aiGridHubLabel         = "ai-grid"
	subscriptionRetryDelay = 30 * time.Second
)

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	projector  *servers.SubscriptionsGitProjector
	observer   *servers.SubscriptionsStatusObserver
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

func (b *FunctionBuilder) SetProjector(value *servers.SubscriptionsGitProjector) *FunctionBuilder {
	b.projector = value
	return b
}

func (b *FunctionBuilder) SetStatusObserver(value *servers.SubscriptionsStatusObserver) *FunctionBuilder {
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
		logger:              b.logger,
		subscriptionsClient: privatev1.NewSubscriptionsClient(b.connection),
		hubsClient:          privatev1.NewHubsClient(b.connection),
		projector:           b.projector, observer: b.observer,
	}, nil
}

type function struct {
	logger              *slog.Logger
	subscriptionsClient privatev1.SubscriptionsClient
	hubsClient          privatev1.HubsClient
	projector           *servers.SubscriptionsGitProjector
	observer            *servers.SubscriptionsStatusObserver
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

	// Project desired state before observing the Hub so a status outage does not
	// block Git reconciliation.
	if err := f.projector.Reconcile(ctx, subscription); err != nil {
		return controllers.RequeueAtInterval(err, subscriptionRetryDelay)
	}
	hubID, err := f.aiGridHubID(ctx)
	if err != nil {
		f.logger.WarnContext(ctx, "cannot resolve AI Grid Hub for Subscription status", "error", err)
		hubID = ""
	}
	statusValue, err := f.observer.Observe(ctx, hubID, subscription)
	if err != nil {
		return controllers.RequeueAtInterval(err, subscriptionRetryDelay)
	}
	if proto.Equal(subscription.GetStatus(), statusValue) {
		return nil
	}
	_, err = f.subscriptionsClient.Signal(ctx, privatev1.SubscriptionsSignalRequest_builder{
		Id:              subscription.GetId(),
		ObservedStatus:  statusValue,
		ResourceVersion: subscription.GetMetadata().GetVersion(),
	}.Build())
	if err != nil {
		return controllers.RequeueAtInterval(fmt.Errorf("report observed Subscription status: %w", err), subscriptionRetryDelay)
	}
	return nil
}

func (f *function) removeGitFinalizer(ctx context.Context, subscription *privatev1.Subscription) error {
	metadata := subscription.GetMetadata()
	if !slices.Contains(metadata.GetFinalizers(), servers.SubscriptionGitFinalizer) {
		return nil
	}
	updated := proto.Clone(subscription).(*privatev1.Subscription)
	finalizers := slices.DeleteFunc(slices.Clone(metadata.GetFinalizers()), func(value string) bool {
		return value == servers.SubscriptionGitFinalizer
	})
	updated.GetMetadata().SetFinalizers(finalizers)
	_, err := f.subscriptionsClient.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
		Lock:       true,
	}.Build())
	return err
}

func (f *function) aiGridHubID(ctx context.Context) (string, error) {
	const pageSize int32 = 100
	var matches []*privatev1.Hub
	for offset := int32(0); ; offset += pageSize {
		response, err := f.hubsClient.List(ctx, privatev1.HubsListRequest_builder{
			Offset: proto.Int32(offset), Limit: proto.Int32(pageSize),
		}.Build())
		if err != nil {
			return "", err
		}
		for _, hub := range response.GetItems() {
			if hub.GetMetadata().GetLabels()[aiGridHubLabel] == "true" {
				matches = append(matches, hub)
			}
		}
		if len(response.GetItems()) < int(pageSize) || offset+pageSize >= response.GetTotal() {
			break
		}
	}
	if len(matches) != 1 {
		return "", status.Errorf(codes.FailedPrecondition, "Subscription reconciliation requires exactly one AI Grid Hub; found %d", len(matches))
	}
	return matches[0].GetId(), nil
}
