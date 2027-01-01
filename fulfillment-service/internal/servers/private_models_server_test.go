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
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = ginkgo.Describe("Private models server", func() {
	var (
		server           *PrivateModelsServer
		workloadClusters *placementWorkloadClustersServer
	)

	ginkgo.BeforeEach(func() {
		ginkgo.GinkgoT().Setenv("AI_GRID_GIT_URL", "https://example.test/catalog.git")
		sharedTenancy := auth.NewMockTenancyLogic(ctrl)
		sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SharedTenant, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()

		workloadClusters = &placementWorkloadClustersServer{
			items: []*privatev1.WorkloadCluster{placementWorkloadClusterForServer("id-a", "site-a")},
		}
		var err error
		server, err = NewPrivateModelsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(sharedTenancy).
			SetWorkloadClustersServer(workloadClusters).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.Describe("placement cluster references", func() {
		reference := func(id, name string) *privatev1.PlacementClusterReference {
			return privatev1.PlacementClusterReference_builder{Id: id, Name: name}.Build()
		}

		createWithPlacement := func(id string, references ...*privatev1.PlacementClusterReference) (*privatev1.Model, error) {
			response, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
				Object: privatev1.Model_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
					Spec: privatev1.ModelSpec_builder{
						Model:     privatev1.ModelSource_builder{Uri: "hf://" + id}.Build(),
						Replicas:  proto.Int32(1),
						Placement: privatev1.ModelPlacement_builder{Clusters: references}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			return response.GetObject(), err
		}

		ginkgo.It("populates the name of an id-only reference on create", func() {
			created, err := createWithPlacement("placement-by-id", reference("id-a", ""))
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			clusters := created.GetSpec().GetPlacement().GetClusters()
			gomega.Expect(clusters).To(gomega.HaveLen(1))
			gomega.Expect(clusters[0].GetId()).To(gomega.Equal("id-a"))
			gomega.Expect(clusters[0].GetName()).To(gomega.Equal("site-a"),
				"Git projection selects placement clusters by name, so it must be stored")
		})

		ginkgo.It("rejects an ineligible cluster on create", func() {
			_, err := createWithPlacement("placement-ineligible", reference("", "site-z"))
			gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
			gomega.Expect(err.Error()).To(gomega.ContainSubstring("not currently an eligible"))
		})

		ginkgo.It("rejects an ineligible added cluster on a spec update but keeps existing placements", func() {
			created, err := createWithPlacement("placement-update", reference("", "site-a"))
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			// The cluster is retired after the model is placed on it.
			workloadClusters.items = []*privatev1.WorkloadCluster{placementWorkloadClusterForServer("id-b", "site-b")}

			model := proto.Clone(created).(*privatev1.Model)
			model.GetSpec().GetPlacement().SetClusters(
				[]*privatev1.PlacementClusterReference{reference("", "site-a"), reference("", "site-z")})
			_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
				Object: model, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.placement"}},
			}.Build())
			gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

			model.GetSpec().GetPlacement().SetClusters(
				[]*privatev1.PlacementClusterReference{reference("", "site-a"), reference("id-b", "")})
			updated, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
				Object: model, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.placement"}},
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			var pairs []string
			for _, cluster := range updated.GetObject().GetSpec().GetPlacement().GetClusters() {
				pairs = append(pairs, cluster.GetId()+"/"+cluster.GetName())
			}
			gomega.Expect(pairs).To(gomega.Equal([]string{"id-a/site-a", "id-b/site-b"}))
		})
	})

	ginkgo.It("rejects an empty update mask while accepting a status update", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas:  proto.Int32(1),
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

		model.SetStatus(privatev1.ModelStatus_builder{Conditions: modelcatalog.PrivateModelConditions(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, "SavedToGit", "")}.Build())
		updated, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: model, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(updated.GetObject().GetStatus().GetConditions()[0].GetReason()).To(gomega.Equal("SavedToGit"))
	})

	ginkgo.It("clears the opposing replica strategy for private single-path updates", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "mask-transition", Metadata: privatev1.Metadata_builder{Name: "mask-transition"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://mask-transition"}.Build(), Replicas: proto.Int32(1),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		toScaling := proto.Clone(created.GetObject()).(*privatev1.Model)
		toScaling.GetSpec().SetScaling(privatev1.ModelScaling_builder{
			MaxReplicas: 4, Keda: true,
			Triggers: []*privatev1.ModelKedaTrigger{privatev1.ModelKedaTrigger_builder{Type: "cpu"}.Build()},
		}.Build())
		scaled, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: toScaling, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"object.spec.scaling"}}, Lock: true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(scaled.GetObject().GetSpec().HasReplicas()).To(gomega.BeFalse())
		gomega.Expect(scaled.GetObject().GetSpec().GetScaling()).ToNot(gomega.BeNil())

		toReplicas := proto.Clone(scaled.GetObject()).(*privatev1.Model)
		toReplicas.GetSpec().SetReplicas(3)
		replicated, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: toReplicas, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.replicas"}}, Lock: true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(replicated.GetObject().GetSpec().HasReplicas()).To(gomega.BeTrue())
		gomega.Expect(replicated.GetObject().GetSpec().GetScaling()).To(gomega.BeNil())
	})

	ginkgo.It("replaces the full labels map for a nested private update mask", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "labels-mask", Metadata: privatev1.Metadata_builder{Name: "labels-mask", Labels: map[string]string{"old": "value"}}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://labels-mask"}.Build(), Replicas: proto.Int32(1),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		updated := proto.Clone(created.GetObject()).(*privatev1.Model)
		updated.GetMetadata().SetLabels(map[string]string{"team": "inference"})
		response, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: updated, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels.team"}}, Lock: true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(response.GetObject().GetMetadata().GetLabels()).To(gomega.Equal(map[string]string{"team": "inference"}))
	})

	ginkgo.It("preserves unrelated resource limits when applying a stale requests update", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "stale-requests", Metadata: privatev1.Metadata_builder{Name: "stale-requests"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://stale-requests"}.Build(), Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{
						Requests: map[string]string{"cpu": "1", "nvidia.com/gpu": "1"},
						Limits:   map[string]string{"cpu": "4", "nvidia.com/gpu": "1"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		customLimitUpdate := proto.Clone(created.GetObject()).(*privatev1.Model)
		customLimitUpdate.GetSpec().GetMain().SetLimits(map[string]string{"cpu": "8", "nvidia.com/gpu": "1"})
		_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: customLimitUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.main.limits"}}, Lock: true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		staleRequestsUpdate := proto.Clone(created.GetObject()).(*privatev1.Model)
		staleRequestsUpdate.GetSpec().GetMain().SetRequests(map[string]string{"cpu": "1", "nvidia.com/gpu": "2"})
		updated, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: staleRequestsUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.main.requests"}},
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(updated.GetObject().GetSpec().GetMain().GetLimits()).To(gomega.Equal(map[string]string{
			"cpu": "8", "nvidia.com/gpu": "2",
		}))
	})

	ginkgo.It("rejects private writes whose requests exceed their limits", func() {
		_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "over-limit", Metadata: privatev1.Metadata_builder{Name: "over-limit"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://over-limit"}.Build(), Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{
						Requests: map[string]string{"cpu": "2"},
						Limits:   map[string]string{"cpu": "1"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "limited", Metadata: privatev1.Metadata_builder{Name: "limited"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://limited"}.Build(), Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{
						Requests: map[string]string{"cpu": "2"},
						Limits:   map[string]string{"cpu": "4"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		// A limits-only update must not drop below the stored request.
		lowerLimit := proto.Clone(created.GetObject()).(*privatev1.Model)
		lowerLimit.GetSpec().GetMain().SetLimits(map[string]string{"cpu": "1"})
		_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: lowerLimit, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.main.limits"}},
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		got, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: "limited"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(got.GetObject().GetSpec().GetMain().GetLimits()).To(gomega.Equal(map[string]string{"cpu": "4"}))

		// Controller status writes do not revalidate desired state.
		statusUpdate := proto.Clone(got.GetObject()).(*privatev1.Model)
		statusUpdate.SetStatus(privatev1.ModelStatus_builder{Conditions: modelcatalog.PrivateModelConditions(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, "SavedToGit", "")}.Build())
		_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: statusUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("defaults matching limits for extended resources on private create", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "default-limits", Metadata: privatev1.Metadata_builder{Name: "default-limits"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:    privatev1.ModelSource_builder{Uri: "hf://default-limits"}.Build(),
					Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{Requests: map[string]string{
						"nvidia.com/gpu": "1", "hugepages-2Mi": "1Gi",
					}}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetSpec().GetMain().GetLimits()).To(gomega.Equal(map[string]string{
			"nvidia.com/gpu": "1", "hugepages-2Mi": "1Gi",
		}))

		_, err = server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "unequal-limit", Metadata: privatev1.Metadata_builder{Name: "unequal-limit"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:    privatev1.ModelSource_builder{Uri: "hf://unequal-limit"}.Build(),
					Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{
						Requests: map[string]string{"nvidia.com/gpu": "1"},
						Limits:   map[string]string{"nvidia.com/gpu": "2"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
	})

	ginkgo.It("rejects conflicting replica strategies on private create and unmasked update", func() {
		bothStrategies := privatev1.Model_builder{
			Id: "both-strategies", Metadata: privatev1.Metadata_builder{Name: "both-strategies"}.Build(),
			Spec: privatev1.ModelSpec_builder{
				Model:    privatev1.ModelSource_builder{Uri: "hf://both-strategies"}.Build(),
				Replicas: proto.Int32(1),
				Scaling: privatev1.ModelScaling_builder{
					MaxReplicas: 4, Keda: true,
					Triggers: []*privatev1.ModelKedaTrigger{privatev1.ModelKedaTrigger_builder{Type: "cpu"}.Build()},
				}.Build(),
			}.Build(),
		}.Build()
		_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{Object: bothStrategies}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "strategy-update", Metadata: privatev1.Metadata_builder{Name: "strategy-update"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://strategy-update"}.Build(), Replicas: proto.Int32(1),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		invalidUpdate := proto.Clone(created.GetObject()).(*privatev1.Model)
		invalidUpdate.GetSpec().SetScaling(proto.Clone(bothStrategies.GetSpec().GetScaling()).(*privatev1.ModelScaling))
		_, err = server.Update(ctx, privatev1.ModelsUpdateRequest_builder{Object: invalidUpdate, Lock: true}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: "strategy-update"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetSpec().HasReplicas()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetSpec().GetScaling()).To(gomega.BeNil())
	})

	ginkgo.It("preserves explicit limits when requests and limits are updated together", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "explicit-limits", Metadata: privatev1.Metadata_builder{Name: "explicit-limits"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model: privatev1.ModelSource_builder{Uri: "hf://explicit-limits"}.Build(), Replicas: proto.Int32(1),
					Main: privatev1.ModelContainer_builder{
						Requests: map[string]string{"nvidia.com/gpu": "1"},
						Limits:   map[string]string{"nvidia.com/gpu": "1"},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		updated := proto.Clone(created.GetObject()).(*privatev1.Model)
		updated.GetSpec().GetMain().SetRequests(map[string]string{})
		updated.GetSpec().GetMain().SetLimits(map[string]string{"nvidia.com/gpu": "1"})
		response, err := server.Update(ctx, privatev1.ModelsUpdateRequest_builder{
			Object: updated,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"spec.main.limits", "spec.main.requests",
			}},
			Lock: true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(response.GetObject().GetSpec().GetMain().GetLimits()).To(gomega.Equal(map[string]string{
			"nvidia.com/gpu": "1",
		}))
	})

	ginkgo.It("applies offset, limit and order when listing Models", func() {
		for i := range 5 {
			id := fmt.Sprintf("page-model-%d", i)
			_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
				Object: privatev1.Model_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
					Spec: privatev1.ModelSpec_builder{Replicas: proto.Int32(1)}.Build(),
				}.Build(),
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
		}
		ids := func(response *privatev1.ModelsListResponse) []string {
			var result []string
			for _, item := range response.GetItems() {
				result = append(result, item.GetId())
			}
			return result
		}

		ascending, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(1), Limit: proto.Int32(2),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(ascending.GetTotal()).To(gomega.Equal(int32(5)))
		gomega.Expect(ascending.GetSize()).To(gomega.Equal(int32(2)))
		gomega.Expect(ids(ascending)).To(gomega.Equal([]string{"page-model-1", "page-model-2"}))

		descending, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(1), Limit: proto.Int32(2), Order: proto.String("metadata.name desc"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(descending.GetTotal()).To(gomega.Equal(int32(5)))
		gomega.Expect(descending.GetSize()).To(gomega.Equal(int32(2)))
		gomega.Expect(ids(descending)).To(gomega.Equal([]string{"page-model-3", "page-model-2"}))

		tail, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(4), Order: proto.String("-id"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(ids(tail)).To(gomega.Equal([]string{"page-model-0"}))

		beyond, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(10), Order: proto.String("id desc"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(beyond.GetTotal()).To(gomega.Equal(int32(5)))
		gomega.Expect(beyond.GetItems()).To(gomega.BeEmpty())
	})

	ginkgo.It("applies the default page size to descending lists without a limit", func() {
		for i := range 101 {
			id := fmt.Sprintf("cap-model-%03d", i)
			_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
				Object: privatev1.Model_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
					Spec: privatev1.ModelSpec_builder{Replicas: proto.Int32(1)}.Build(),
				}.Build(),
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
		}

		ascending, err := server.List(ctx, privatev1.ModelsListRequest_builder{}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(ascending.GetTotal()).To(gomega.Equal(int32(101)))
		gomega.Expect(ascending.GetSize()).To(gomega.Equal(int32(100)))

		descending, err := server.List(ctx, privatev1.ModelsListRequest_builder{
			Order: proto.String("id desc"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(descending.GetTotal()).To(gomega.Equal(int32(101)))
		gomega.Expect(descending.GetSize()).To(gomega.Equal(int32(100)))
		items := descending.GetItems()
		gomega.Expect(items).To(gomega.HaveLen(100))
		gomega.Expect(items[0].GetId()).To(gomega.Equal("cap-model-100"), "first descending item")
		gomega.Expect(items[99].GetId()).To(gomega.Equal("cap-model-001"), "last descending item")
	})

	ginkgo.It("rejects new models without Git projection while preserving deletion cleanup", func() {
		request := privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas:  proto.Int32(1),
					Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		created, err := server.Create(ctx, request)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		ginkgo.GinkgoT().Setenv("AI_GRID_GIT_URL", "")
		_, err = server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "granite-8b", Metadata: privatev1.Metadata_builder{Name: "granite-8b"}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))

		deleted, err := server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(deleted.GetObject().GetId()).To(gomega.Equal(created.GetObject().GetId()))
		gomega.Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(modelcatalog.ModelGitFinalizer))
	})

	ginkgo.It("persists model intent, signals it, and retains it until Git cleanup", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id:       "granite-3b",
				Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas:  proto.Int32(1),
					Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(modelcatalog.ModelGitFinalizer))
		gomega.Expect(created.GetObject().GetStatus().GetConditions()).To(gomega.HaveLen(4))
		gomega.Expect(created.GetObject().GetStatus().GetConditions()[0].GetType()).To(
			gomega.Equal(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING))
		gomega.Expect(created.GetObject().GetStatus().GetConditions()[0].GetStatus()).To(
			gomega.Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		_, err = server.Signal(ctx, privatev1.ModelsSignalRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		deleted, err := server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(deleted.GetObject().GetId()).To(gomega.Equal(created.GetObject().GetId()))
		gomega.Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(modelcatalog.ModelGitFinalizer))
	})

	ginkgo.It("checks a nonzero resource version before deleting a model", func() {
		created, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id: "versioned-delete", Metadata: privatev1.Metadata_builder{Name: "versioned-delete"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:    privatev1.ModelSource_builder{Uri: "hf://versioned-delete"}.Build(),
					Replicas: proto.Int32(1), Placement: privatev1.ModelPlacement_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		version := created.GetObject().GetMetadata().GetVersion()

		_, err = server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{
			Id: created.GetObject().GetId(), ResourceVersion: version + 1,
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.Aborted))

		stored, err := server.Get(ctx, privatev1.ModelsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeFalse())

		deleted, err := server.Delete(ctx, privatev1.ModelsDeleteRequest_builder{
			Id: created.GetObject().GetId(), ResourceVersion: version,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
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
					Model:     publicv1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas:  proto.Int32(1),
					Placement: publicv1.ModelPlacement_builder{Clusters: []*publicv1.PlacementClusterReference{publicv1.PlacementClusterReference_builder{Name: "site-a"}.Build()}}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetSpec().GetPlacement().GetClusters()).To(gomega.HaveLen(1))
		gomega.Expect(created.GetObject().GetSpec().GetPlacement().GetClusters()[0].GetId()).To(gomega.Equal("site-a"),
			"the server populates the id of a placement cluster referenced by name")
		gomega.Expect(modelcatalog.ModelConditionTrue(created.GetObject().GetStatus().GetConditions()).GetType()).To(
			gomega.Equal(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING))

		listed, err := publicServer.List(ctx, publicv1.ModelsListRequest_builder{}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(listed.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(listed.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(listed.GetItems()[0].GetId()).To(gomega.Equal("granite-3b"))
		gomega.Expect(listed.GetItems()[0].GetStatus().GetState()).To(gomega.Equal(publicv1.ModelState_MODEL_STATE_UNSPECIFIED))

		filteredRequest := publicv1.ModelsListRequest_builder{}.Build()
		filteredRequest.SetFilter("this.metadata.name == 'granite-3b'")
		filtered, err := publicServer.List(ctx, filteredRequest)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(filtered.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(filtered.GetItems()).To(gomega.HaveLen(1))

		deleted, err := publicServer.Delete(ctx, publicv1.ModelsDeleteRequest_builder{
			Id: "granite-3b", ResourceVersion: created.GetObject().GetMetadata().GetVersion(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(deleted.GetObject().GetId()).To(gomega.Equal("granite-3b"))
		gomega.Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		clusters := deleted.GetObject().GetSpec().GetPlacement().GetClusters()
		gomega.Expect(clusters).To(gomega.HaveLen(1))
		gomega.Expect(clusters[0].GetName()).To(gomega.Equal("site-a"))
	})
})

type eligibleModelsWorkloadClustersServer struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (*eligibleModelsWorkloadClustersServer) List(_ context.Context, _ *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{
		Total: 1, Items: []*privatev1.WorkloadCluster{placementWorkloadClusterForServer("site-a", "site-a")},
	}.Build(), nil
}
