/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package get

import (
	"context"
	"net"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/packages"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type publicWatchRequestRecorder struct {
	publicv1.UnimplementedEventsServer
	requests chan *publicv1.EventsWatchRequest
}

func (s *publicWatchRequestRecorder) Watch(request *publicv1.EventsWatchRequest,
	stream publicv1.Events_WatchServer) error {
	s.requests <- request
	<-stream.Context().Done()
	return nil
}

type privateWatchRequestRecorder struct {
	privatev1.UnimplementedEventsServer
	requests chan *privatev1.EventsWatchRequest
}

func (s *privateWatchRequestRecorder) Watch(request *privatev1.EventsWatchRequest,
	stream privatev1.Events_WatchServer) error {
	s.requests <- request
	<-stream.Context().Done()
	return nil
}

var _ = Describe("Watch tenant routing", func() {
	It("passes the effective tenant for public and private objects", func() {
		listener := bufconn.Listen(1024 * 1024)
		grpcServer := grpc.NewServer()
		publicRecorder := &publicWatchRequestRecorder{requests: make(chan *publicv1.EventsWatchRequest, 1)}
		privateRecorder := &privateWatchRequestRecorder{requests: make(chan *privatev1.EventsWatchRequest, 1)}
		publicv1.RegisterEventsServer(grpcServer, publicRecorder)
		privatev1.RegisterEventsServer(grpcServer, privateRecorder)
		go func() {
			defer GinkgoRecover()
			Expect(grpcServer.Serve(listener)).To(Succeed())
		}()
		DeferCleanup(func() {
			grpcServer.Stop()
			Expect(listener.Close()).To(Succeed())
		})

		conn, err := grpc.NewClient(
			"passthrough:///bufconn",
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				return listener.Dial()
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(conn.Close)

		publicHelper, err := reflection.NewHelper().
			SetLogger(logger).
			SetConnection(conn).
			AddPackage(packages.PublicV1, 0).
			Build()
		Expect(err).ToNot(HaveOccurred())
		privateHelper, err := reflection.NewHelper().
			SetLogger(logger).
			SetConnection(conn).
			AddPackage(packages.PrivateV1, 0).
			Build()
		Expect(err).ToNot(HaveOccurred())

		tenant := "tenant-a"
		filter := "has(event.cluster)"
		ctx, cancel := context.WithCancel(config.TenantIntoContext(context.Background(), tenant))
		runner := &runnerContext{conn: conn, objectHelper: publicHelper.Lookup("cluster")}
		_, err = runner.createEventStream(ctx, filter)
		Expect(err).ToNot(HaveOccurred())
		publicRequest := <-publicRecorder.requests
		Expect(publicRequest.GetTenant()).To(Equal(tenant))
		Expect(publicRequest.GetFilter()).To(Equal(filter))
		cancel()

		ctx, cancel = context.WithCancel(config.TenantIntoContext(context.Background(), tenant))
		runner.objectHelper = privateHelper.Lookup("hub")
		_, err = runner.createEventStream(ctx, filter)
		Expect(err).ToNot(HaveOccurred())
		privateRequest := <-privateRecorder.requests
		Expect(privateRequest.GetTenant()).To(Equal(tenant))
		Expect(privateRequest.GetFilter()).To(Equal(filter))
		cancel()
	})

	It("sends an empty tenant when no effective tenant is selected", func() {
		listener := bufconn.Listen(1024 * 1024)
		grpcServer := grpc.NewServer()
		publicRecorder := &publicWatchRequestRecorder{requests: make(chan *publicv1.EventsWatchRequest, 1)}
		publicv1.RegisterEventsServer(grpcServer, publicRecorder)
		go func() {
			defer GinkgoRecover()
			Expect(grpcServer.Serve(listener)).To(Succeed())
		}()
		DeferCleanup(func() {
			grpcServer.Stop()
			Expect(listener.Close()).To(Succeed())
		})

		conn, err := grpc.NewClient(
			"passthrough:///bufconn",
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				return listener.Dial()
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(conn.Close)
		publicHelper, err := reflection.NewHelper().
			SetLogger(logger).
			SetConnection(conn).
			AddPackage(packages.PublicV1, 0).
			Build()
		Expect(err).ToNot(HaveOccurred())

		ctx, cancel := context.WithCancel(context.Background())
		runner := &runnerContext{conn: conn, objectHelper: publicHelper.Lookup("cluster")}
		_, err = runner.createEventStream(ctx, "has(event.cluster)")
		Expect(err).ToNot(HaveOccurred())
		request := <-publicRecorder.requests
		Expect(request.GetTenant()).To(BeEmpty())
		cancel()
	})
})
