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
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type subscriptionAPIStub struct {
	privatev1.UnimplementedSubscriptionsServer
	updates              []*privatev1.SubscriptionsUpdateRequest
	signals              []*privatev1.SubscriptionsSignalRequest
	writer               gitops.Writer
	finalizerAfterDelete bool
}

func (s *subscriptionAPIStub) Update(ctx context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	s.updates = append(s.updates, proto.Clone(request).(*privatev1.SubscriptionsUpdateRequest))
	if request.GetUpdateMask().GetPaths()[0] == "metadata.finalizers" {
		head, err := s.writer.Head(ctx)
		if err != nil {
			return nil, err
		}
		_, err = head.Read("catalog/subscriptions/tenant-a-access.yaml")
		s.finalizerAfterDelete = errors.Is(err, gitops.ErrNotFound)
	}
	return privatev1.SubscriptionsUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
}

func (s *subscriptionAPIStub) Signal(_ context.Context, request *privatev1.SubscriptionsSignalRequest) (*privatev1.SubscriptionsSignalResponse, error) {
	s.signals = append(s.signals, proto.Clone(request).(*privatev1.SubscriptionsSignalRequest))
	return privatev1.SubscriptionsSignalResponse_builder{}.Build(), nil
}

type subscriptionWorkloadClustersAPIStub struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (subscriptionWorkloadClustersAPIStub) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{}.Build(), nil
}

func TestRunProjectsSubscriptionAndRemovesGitBeforeFinalizer(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(map[string][]byte{"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n")})
	projector, err := servers.NewSubscriptionsGitProjector(writer, slog.New(slog.DiscardHandler), "models-as-a-service",
		func(_ context.Context, tenantID string) (string, error) { return tenantID, nil })
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	observer, err := servers.NewSubscriptionsStatusObserver(nil, slog.New(slog.DiscardHandler), "models-as-a-service", func(_ context.Context, tenantID string) (string, error) {
		return tenantID, nil
	})
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	api := &subscriptionAPIStub{writer: writer}
	connection := newSubscriptionReconcilerConnection(t, api, subscriptionWorkloadClustersAPIStub{})
	function, err := NewFunction().SetLogger(slog.New(slog.DiscardHandler)).SetConnection(connection).
		SetProjector(projector).SetStatusObserver(observer).Build()
	if err != nil {
		t.Fatalf("create reconciler function: %v", err)
	}

	subscription := testControllerSubscription()
	if err := function.Run(ctx, subscription); err != nil {
		t.Fatalf("reconcile Subscription without Hub: %v", err)
	}
	if len(api.signals) != 1 || api.signals[0].GetObservedStatus() == nil {
		t.Fatalf("status reports = %v, want one observed status report", api.signals)
	}
	// No MAAS_HUB WorkloadCluster is registered, which is the soft case:
	// desired state is in Git, so status reports SavedToGit.
	if got := api.signals[0].GetObservedStatus().GetConditions()[0].GetReason(); got != "SavedToGit" {
		t.Fatalf("observed status reason = %q, want SavedToGit", got)
	}
	if api.signals[0].GetResourceVersion() != subscription.GetMetadata().GetVersion() {
		t.Fatalf("report version = %d, want %d", api.signals[0].GetResourceVersion(), subscription.GetMetadata().GetVersion())
	}

	subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if err := function.Run(ctx, subscription); err != nil {
		t.Fatalf("reconcile Subscription deletion: %v", err)
	}
	if len(api.updates) != 1 || api.updates[0].GetUpdateMask().GetPaths()[0] != "metadata.finalizers" {
		t.Fatalf("finalizer updates = %v, want one finalizer update", api.updates)
	}
	if !api.finalizerAfterDelete {
		t.Fatal("Subscription Git manifest was present when its finalizer was released")
	}
	if got := api.updates[0].GetObject().GetMetadata().GetFinalizers(); len(got) != 0 {
		t.Fatalf("remaining finalizers = %v, want none", got)
	}
}

func testControllerSubscription() *privatev1.Subscription {
	return privatev1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: privatev1.Metadata_builder{
			Name: "tenant-a-access", Version: 1, Finalizers: []string{servers.SubscriptionGitFinalizer},
		}.Build(),
		Spec: privatev1.SubscriptionSpec_builder{
			Organization: privatev1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        privatev1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs: []*privatev1.SubscriptionModelRef{privatev1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*privatev1.TokenRateLimit{privatev1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
		Status: privatev1.SubscriptionStatus_builder{Phase: "Pending"}.Build(),
	}.Build()
}

func newSubscriptionReconcilerConnection(t *testing.T, subscriptions privatev1.SubscriptionsServer, workloadClusters privatev1.WorkloadClustersServer) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	privatev1.RegisterSubscriptionsServer(server, subscriptions)
	privatev1.RegisterWorkloadClustersServer(server, workloadClusters)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("create gRPC connection: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}
