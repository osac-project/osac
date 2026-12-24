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
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	subscriptiondomain "github.com/osac-project/osac/fulfillment-service/internal/subscriptions"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type subscriptionAPIStub struct {
	privatev1.UnimplementedSubscriptionsServer
	updates              []*privatev1.SubscriptionsUpdateRequest
	statusUpdates        []*privatev1.SubscriptionsUpdateRequest
	writer               gitops.Writer
	finalizerAfterDelete bool
}

func (s *subscriptionAPIStub) Update(ctx context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	if request.GetUpdateMask().GetPaths()[0] == "status" {
		s.statusUpdates = append(s.statusUpdates, proto.Clone(request).(*privatev1.SubscriptionsUpdateRequest))
		return privatev1.SubscriptionsUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
	}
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

type subscriptionWorkloadClustersAPIStub struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (subscriptionWorkloadClustersAPIStub) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{}.Build(), nil
}

type failingWorkloadClustersLister struct{}

func (failingWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return nil, status.Error(codes.Unavailable, "hub list failed")
}

var _ = Describe("Subscription reconciler function", func() {
	It("stores HubUnavailable and retries when the hub status cannot be read", func() {
		ctx := context.Background()
		writer := gitops.NewMemoryWriter(map[string][]byte{"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n")})
		projector, err := subscriptiondomain.NewSubscriptionsGitProjector(writer, slog.New(slog.DiscardHandler), "models-as-a-service",
			func(_ context.Context, tenantID string) (string, error) { return tenantID, nil })
		Expect(err).NotTo(HaveOccurred())
		observer, err := subscriptiondomain.NewSubscriptionsStatusObserver(failingWorkloadClustersLister{}, slog.New(slog.DiscardHandler), "models-as-a-service")
		Expect(err).NotTo(HaveOccurred())
		api := &subscriptionAPIStub{writer: writer}
		connection, cleanup, err := newSubscriptionReconcilerConnection(api, subscriptionWorkloadClustersAPIStub{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(cleanup)
		function, err := NewFunction().SetLogger(slog.New(slog.DiscardHandler)).SetConnection(connection).
			SetProjector(projector).SetStatusObserver(observer).Build()
		Expect(err).NotTo(HaveOccurred())

		err = function.Run(ctx, testControllerSubscription())
		Expect(errors.Is(err, subscriptiondomain.ErrStatusUnavailable)).To(BeTrue())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(api.statusUpdates).To(HaveLen(1))
		Expect(api.statusUpdates[0].GetObject().GetStatus().GetConditions()[0].GetReason()).To(Equal("HubUnavailable"))
	})

	It("projects subscription state and removes Git before releasing its finalizer", func() {
		ctx := context.Background()
		writer := gitops.NewMemoryWriter(map[string][]byte{"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n")})
		projector, err := subscriptiondomain.NewSubscriptionsGitProjector(writer, slog.New(slog.DiscardHandler), "models-as-a-service",
			func(_ context.Context, tenantID string) (string, error) { return tenantID, nil })
		Expect(err).NotTo(HaveOccurred())
		observer, err := subscriptiondomain.NewSubscriptionsStatusObserver(nil, slog.New(slog.DiscardHandler), "models-as-a-service")
		Expect(err).NotTo(HaveOccurred())
		api := &subscriptionAPIStub{writer: writer}
		connection, cleanup, err := newSubscriptionReconcilerConnection(api, subscriptionWorkloadClustersAPIStub{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(cleanup)
		function, err := NewFunction().SetLogger(slog.New(slog.DiscardHandler)).SetConnection(connection).
			SetProjector(projector).SetStatusObserver(observer).Build()
		Expect(err).NotTo(HaveOccurred())

		subscription := testControllerSubscription()
		Expect(function.Run(ctx, subscription)).To(Succeed())
		Expect(api.statusUpdates).To(HaveLen(1))
		statusUpdate := api.statusUpdates[0]
		Expect(statusUpdate.GetLock()).To(BeTrue())
		Expect(statusUpdate.GetUpdateMask().GetPaths()).To(ConsistOf("status"))
		// No MAAS_HUB WorkloadCluster is registered, which is the soft case:
		// desired state is in Git, so status reports SavedToGit.
		Expect(statusUpdate.GetObject().GetStatus().GetConditions()[0].GetReason()).To(Equal("SavedToGit"))
		Expect(statusUpdate.GetObject().GetMetadata().GetVersion()).To(Equal(subscription.GetMetadata().GetVersion()))

		subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		Expect(function.Run(ctx, subscription)).To(Succeed())
		Expect(api.updates).To(HaveLen(1))
		Expect(api.updates[0].GetUpdateMask().GetPaths()).To(ConsistOf("metadata.finalizers"))
		Expect(api.finalizerAfterDelete).To(BeTrue())
		Expect(api.updates[0].GetObject().GetMetadata().GetFinalizers()).To(BeEmpty())
	})
})

func testControllerSubscription() *privatev1.Subscription {
	return privatev1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: privatev1.Metadata_builder{
			Name: "tenant-a-access", Version: 1, Finalizers: []string{subscriptiondomain.GitFinalizer},
		}.Build(),
		Spec: privatev1.SubscriptionSpec_builder{
			Organization: privatev1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        privatev1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs: []*privatev1.SubscriptionModelRef{privatev1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*privatev1.TokenRateLimit{privatev1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
		Status: privatev1.SubscriptionStatus_builder{Phase: subscriptiondomain.PhasePending}.Build(),
	}.Build()
}

func newSubscriptionReconcilerConnection(subscriptions privatev1.SubscriptionsServer, workloadClusters privatev1.WorkloadClustersServer) (*grpc.ClientConn, func(), error) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	privatev1.RegisterSubscriptionsServer(server, subscriptions)
	privatev1.RegisterWorkloadClustersServer(server, workloadClusters)
	go func() { _ = server.Serve(listener) }()
	cleanup := func() {
		server.Stop()
		_ = listener.Close()
	}
	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return connection, func() {
		_ = connection.Close()
		cleanup()
	}, nil
}
