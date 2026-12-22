/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package models

import (
	"context"
	"log/slog"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type modelAPIStub struct {
	privatev1.UnimplementedModelsServer
	updates []*privatev1.ModelsUpdateRequest
}

func (s *modelAPIStub) Update(_ context.Context, request *privatev1.ModelsUpdateRequest) (*privatev1.ModelsUpdateResponse, error) {
	s.updates = append(s.updates, proto.Clone(request).(*privatev1.ModelsUpdateRequest))
	return privatev1.ModelsUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
}

type workloadClustersAPIStub struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (workloadClustersAPIStub) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{}.Build(), nil
}

var _ = Describe("Model reconciler function", func() {
	var (
		ctx        context.Context
		api        *modelAPIStub
		connection *grpc.ClientConn
		writer     *gitops.MemoryWriter
		projector  *modelcatalog.ModelsGitProjector
	)

	BeforeEach(func() {
		ctx = context.Background()
		api = &modelAPIStub{}
		connection = newModelReconcilerConnection(api, workloadClustersAPIStub{})
		writer = gitops.NewMemoryWriter(nil)
		var err error
		projector, err = modelcatalog.NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
		Expect(err).ToNot(HaveOccurred(), "create projector")
	})

	buildFunction := func() *function {
		GinkgoHelper()
		result, err := NewFunction().
			SetLogger(slog.New(slog.DiscardHandler)).
			SetConnection(connection).
			SetProjector(projector).
			Build()
		Expect(err).ToNot(HaveOccurred(), "create reconciler function")
		return result
	}

	readCatalogIndex := func() string {
		GinkgoHelper()
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read Git head")
		index, err := head.Read("catalog/models/index.yaml")
		Expect(err).ToNot(HaveOccurred(), "read model catalog index")
		return string(index)
	}

	It("projects the model while the MaaS hub is unavailable", func() {
		function := buildFunction()

		Expect(function.Run(ctx, testReconcileModel())).To(Succeed(),
			"reconcile model without a registered MAAS_HUB WorkloadCluster")

		Expect(readCatalogIndex()).To(ContainSubstring("granite-3b"))
		Expect(api.updates).To(HaveLen(1), "status updates")
		Expect(api.updates[0].GetUpdateMask().GetPaths()).To(Equal([]string{"status"}))
		Expect(api.updates[0].GetObject().GetStatus().GetReason()).To(Equal("HubUnavailable"),
			"observed status = %v", api.updates[0].GetObject().GetStatus())
	})

	It("removes the Git projection before releasing the finalizer", func() {
		model := testReconcileModel()
		_, err := projector.Reconcile(ctx, "", model)
		Expect(err).ToNot(HaveOccurred(), "seed Git projection")
		model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		function := buildFunction()

		Expect(function.Run(ctx, model)).To(Succeed(), "reconcile model deletion")
		Expect(api.updates).To(HaveLen(1), "finalizer updates")
		Expect(api.updates[0].GetUpdateMask().GetPaths()).To(Equal([]string{"metadata.finalizers"}))
		Expect(api.updates[0].GetObject().GetMetadata().GetFinalizers()).To(BeEmpty(), "remaining finalizers")
		Expect(readCatalogIndex()).ToNot(ContainSubstring("granite-3b"), "deleted model remains in catalog index")
	})
})

func testReconcileModel() *privatev1.Model {
	return privatev1.Model_builder{
		Id: "granite-3b",
		Metadata: privatev1.Metadata_builder{
			Name:       "granite-3b",
			Finalizers: []string{modelcatalog.ModelGitFinalizer},
		}.Build(),
		Spec: privatev1.ModelSpec_builder{
			Model:     privatev1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b-code-instruct"}.Build(),
			Placement: privatev1.ModelPlacement_builder{}.Build(),
		}.Build(),
		Status: privatev1.ModelStatus_builder{
			Phase: privatev1.ModelPhase_MODEL_PHASE_PENDING,
		}.Build(),
	}.Build()
}

func newModelReconcilerConnection(models privatev1.ModelsServer,
	workloadClusters privatev1.WorkloadClustersServer) *grpc.ClientConn {
	GinkgoHelper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	privatev1.RegisterModelsServer(server, models)
	privatev1.RegisterWorkloadClustersServer(server, workloadClusters)
	go func() {
		_ = server.Serve(listener)
	}()
	DeferCleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	Expect(err).ToNot(HaveOccurred(), "create gRPC connection")
	DeferCleanup(func() { _ = connection.Close() })
	return connection
}
