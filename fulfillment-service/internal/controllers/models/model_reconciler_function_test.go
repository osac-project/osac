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

// workloadClustersAPIStub reports a registered MaaS Hub with fresh catalog observations only while hubAvailable is
// set, so tests can seed a projection and then reconcile while the hub is unavailable.
type workloadClustersAPIStub struct {
	privatev1.UnimplementedWorkloadClustersServer
	hubAvailable bool
}

func (s *workloadClustersAPIStub) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	if !s.hubAvailable {
		return privatev1.WorkloadClustersListResponse_builder{}.Build(), nil
	}
	hub := privatev1.WorkloadCluster_builder{
		Id:       "hub-id",
		Metadata: privatev1.Metadata_builder{Name: "hub-id"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			CatalogApplications: privatev1.CatalogApplicationsObservation_builder{
				ObservedAt: timestamppb.Now(),
			}.Build(),
		}.Build(),
	}.Build()
	return privatev1.WorkloadClustersListResponse_builder{
		Size: 1, Total: 1, Items: []*privatev1.WorkloadCluster{hub},
	}.Build(), nil
}

var _ = Describe("Model reconciler function", func() {
	var (
		ctx              context.Context
		api              *modelAPIStub
		workloadClusters *workloadClustersAPIStub
		connection       *grpc.ClientConn
		writer           *gitops.MemoryWriter
		projector        *modelcatalog.ModelsGitProjector
	)

	BeforeEach(func() {
		ctx = context.Background()
		api = &modelAPIStub{}
		workloadClusters = &workloadClustersAPIStub{}
		connection = newModelReconcilerConnection(api, workloadClusters)
		writer = gitops.NewMemoryWriter(nil)
		var err error
		projector, err = modelcatalog.NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
		Expect(err).ToNot(HaveOccurred(), "create projector")
		projector.SetWorkloadClustersClient(privatev1.NewWorkloadClustersClient(connection))
	})

	// seedProjection creates the Git projection while the MaaS Hub is available, as creates require the catalog
	// ownership check, and then makes the hub unavailable again.
	seedProjection := func(model *privatev1.Model) {
		GinkgoHelper()
		workloadClusters.hubAvailable = true
		_, err := projector.Reconcile(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "seed Git projection")
		workloadClusters.hubAvailable = false
	}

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

	It("does not create the projection while the MaaS hub is unavailable", func() {
		function := buildFunction()

		err := function.Run(ctx, testReconcileModel())
		Expect(err).To(HaveOccurred(), "create without a registered MAAS_HUB WorkloadCluster")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read Git head")
		_, err = head.Read("catalog/models/index.yaml")
		Expect(err).To(HaveOccurred(), "model catalog index was created")
		Expect(api.updates).To(BeEmpty(), "status updates")
	})

	It("reconciles an existing projection while the MaaS hub is unavailable", func() {
		seedProjection(testReconcileModel())
		function := buildFunction()

		Expect(function.Run(ctx, testReconcileModel())).To(Succeed(),
			"reconcile model without a registered MAAS_HUB WorkloadCluster")

		Expect(readCatalogIndex()).To(ContainSubstring("granite-3b"))
		Expect(api.updates).To(HaveLen(1), "status updates")
		Expect(api.updates[0].GetUpdateMask().GetPaths()).To(Equal([]string{"status"}))
		progressing := api.updates[0].GetObject().GetStatus().GetConditions()[0]
		Expect(progressing.GetType()).To(Equal(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING))
		Expect(progressing.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(progressing.GetReason()).To(Equal("HubUnavailable"),
			"observed status = %v", api.updates[0].GetObject().GetStatus())
		Expect(progressing.HasLastTransitionTime()).To(BeTrue(), "condition transition time")
	})

	It("removes the Git projection before releasing the finalizer", func() {
		model := testReconcileModel()
		seedProjection(model)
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
			Conditions: modelcatalog.PrivateModelConditions(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, "", ""),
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
