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
	"fmt"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = ginkgo.Describe("Private models server", func() {
	var server *PrivateModelsServer

	ginkgo.BeforeEach(func() {
		setModelsGitURLForSpec("https://example.test/catalog.git")
		sharedTenancy := auth.NewMockTenancyLogic(ctrl)
		sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SharedTenant, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()

		var err error
		server, err = NewPrivateModelsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(sharedTenancy).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("rejects an empty update mask while accepting a status update", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		model := created.GetObject()
		_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: model, UpdateMask: &fieldmaskpb.FieldMask{},
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		model.SetStatus(&privatev1.ModelStatus{Phase: privatev1.ModelPhase_MODEL_PHASE_PENDING, Reason: "SavedToGit"})
		updated, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: model, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(updated.GetObject().GetStatus().GetReason()).To(gomega.Equal("SavedToGit"))
	})

	ginkgo.It("rejects new models without Git projection while preserving deletion cleanup", func() {
		request := privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		created, err := server.Create(ctx, request)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		setModelsGitURLForSpec("")
		_, err = server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-8b", Metadata: privatev1.Metadata_builder{Name: "granite-8b"}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))

		_, err = server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(ModelGitFinalizer))
	})

	ginkgo.It("persists model intent, signals it, and retains it until Git cleanup", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id:       "granite-3b",
				Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(ModelGitFinalizer))
		gomega.Expect(created.GetObject().GetStatus().GetPhase()).To(gomega.Equal(privatev1.ModelPhase_MODEL_PHASE_PENDING))

		_, err = server.Signal(ctx, privatev1.ModelsSignalRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(ModelGitFinalizer))
	})

	ginkgo.It("loads every matching DAO page before applying Model pagination", func() {
		for i := 0; i < 101; i++ {
			id := fmt.Sprintf("model-%03d", i)
			_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
				Object: privatev1.Model_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
				}.Build(),
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
		}
		listed, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(100), Limit: proto.Int32(10),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(listed.GetTotal()).To(gomega.Equal(int32(101)))
		gomega.Expect(listed.GetSize()).To(gomega.Equal(int32(1)))
		gomega.Expect(listed.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(listed.GetItems()[0].GetId()).To(gomega.Equal("model-100"))
	})

	ginkgo.It("creates and lists Models through the public API backed by PostgreSQL", func() {
		workloadClusters := &eligibleModelsWorkloadClustersServer{}
		publicServer, err := NewModelsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetWorkloadClustersServer(workloadClusters).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		created, err := publicServer.Create(ctx, publicv1.ModelsCreateRequest_builder{
			Object: publicv1.Model_builder{
				Id:       "granite-3b",
				Metadata: publicv1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: publicv1.ModelSpec_builder{
					Model:    publicv1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas: proto.Int32(1),
					Placement: publicv1.ModelPlacement_builder{LabelSelector: publicv1.ModelLabelSelector_builder{
						MatchExpressions: []*publicv1.ModelLabelSelectorRequirement{publicv1.ModelLabelSelectorRequirement_builder{
							Key: "name", Operator: "In", Values: []string{"site-a"},
						}.Build()},
					}.Build()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetStatus().GetPhase()).To(gomega.Equal(publicv1.ModelPhase_MODEL_PHASE_PENDING))

		listed, err := publicServer.List(ctx, publicv1.ModelsListRequest_builder{}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(listed.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(listed.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(listed.GetItems()[0].GetId()).To(gomega.Equal("granite-3b"))

		filteredRequest := publicv1.ModelsListRequest_builder{}.Build()
		filteredRequest.SetFilter("this.metadata.name == 'granite-3b'")
		filtered, err := publicServer.List(ctx, filteredRequest)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(filtered.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(filtered.GetItems()).To(gomega.HaveLen(1))
	})
})

type eligibleModelsWorkloadClustersServer struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (*eligibleModelsWorkloadClustersServer) List(_ context.Context, _ *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{
		Total: 1, Items: []*privatev1.WorkloadCluster{placementWorkloadCluster("site-a", "inference", true, "True", "False", "True", "", "")},
	}.Build(), nil
}
