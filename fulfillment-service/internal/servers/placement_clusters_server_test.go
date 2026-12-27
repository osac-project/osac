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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type placementWorkloadClustersServer struct {
	privatev1.UnimplementedWorkloadClustersServer
	items []*privatev1.WorkloadCluster
}

func (s *placementWorkloadClustersServer) List(
	_ context.Context, _ *privatev1.WorkloadClustersListRequest,
) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{
		Total: int32(len(s.items)), Items: s.items,
	}.Build(), nil
}

func placementWorkloadClusterForServer(id, managedName string) *privatev1.WorkloadCluster {
	return privatev1.WorkloadCluster_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Name: id}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
					Name:   &managedName,
					Labels: map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
				}.Build(),
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			Conditions: []*privatev1.WorkloadClusterCondition{
				privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
				privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
				privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
			},
			MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{
				ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
					AiGridMember: true, Role: "inference",
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

func newTestPlacementClustersServers(items ...*privatev1.WorkloadCluster) (
	*PrivatePlacementClustersServer, *PlacementClustersServer) {
	GinkgoHelper()
	private, err := NewPrivatePlacementClustersServer().
		SetLogger(logger).
		SetWorkloadClustersServer(&placementWorkloadClustersServer{items: items}).
		Build()
	Expect(err).ToNot(HaveOccurred(), "build private server")
	public, err := NewPlacementClustersServer().SetLogger(logger).SetDelegate(private).Build()
	Expect(err).ToNot(HaveOccurred(), "build public server")
	return private, public
}

func placementClusterKeys(items []*publicv1.PlacementCluster) []string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.GetMetadata().GetName() + "/" + item.GetId()
	}
	return keys
}

var _ = Describe("Placement clusters server", func() {
	It("lists eligible spokes sorted by name", func() {
		notReady := placementWorkloadClusterForServer("spoke-d", "beta")
		notReady.GetStatus().GetConditions()[0].SetStatus("False")
		combined := placementWorkloadClusterForServer("spoke-c", "alpha")
		combined.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetRole("combined")
		combined.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetLocationLabel("west")
		combined.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetSite("site-1")
		_, public := newTestPlacementClustersServers(
			placementWorkloadClusterForServer("spoke-b", "shared"),
			placementWorkloadClusterForServer("spoke-a", "shared"),
			combined,
			notReady,
		)

		response, err := public.List(ctx, &publicv1.PlacementClustersListRequest{})
		Expect(err).ToNot(HaveOccurred())
		Expect(placementClusterKeys(response.GetItems())).To(Equal(
			[]string{"alpha/spoke-c", "shared/spoke-a", "shared/spoke-b"}))
		Expect(response.GetSize()).To(BeNumerically("==", 3))
		Expect(response.GetTotal()).To(BeNumerically("==", 3))
		status := response.GetItems()[0].GetStatus()
		Expect(status.GetRole()).To(Equal(publicv1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_COMBINED))
		Expect(status.GetLocation()).To(Equal("west"))
		Expect(status.GetSite()).To(Equal("site-1"))
		Expect(response.GetItems()[1].GetStatus().GetRole()).To(
			Equal(publicv1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_INFERENCE))
	})

	Describe("List filtering, ordering and pagination", func() {
		var (
			private *PrivatePlacementClustersServer
			public  *PlacementClustersServer
		)

		BeforeEach(func() {
			combined := placementWorkloadClusterForServer("spoke-c", "alpha")
			combined.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetRole("combined")
			private, public = newTestPlacementClustersServers(
				placementWorkloadClusterForServer("spoke-a", "shared"),
				placementWorkloadClusterForServer("spoke-b", "shared"),
				combined,
			)
		})

		It("filters the public list by role", func() {
			filtered, err := public.List(ctx, publicv1.PlacementClustersListRequest_builder{
				Filter: proto.String("this.status.role == osac.public.v1.PlacementClusterRole.PLACEMENT_CLUSTER_ROLE_INFERENCE"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(placementClusterKeys(filtered.GetItems())).To(Equal([]string{"shared/spoke-a", "shared/spoke-b"}))
		})

		It("filters the private list by role", func() {
			privateFiltered, err := private.List(ctx, privatev1.PlacementClustersListRequest_builder{
				Filter: proto.String("this.status.role == osac.private.v1.PlacementClusterRole.PLACEMENT_CLUSTER_ROLE_COMBINED"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(privateFiltered.GetItems()).To(HaveLen(1))
			Expect(privateFiltered.GetItems()[0].GetId()).To(Equal("spoke-c"))
		})

		It("orders by id descending and paginates", func() {
			page, err := public.List(ctx, publicv1.PlacementClustersListRequest_builder{
				Order: proto.String("id desc"), Offset: proto.Int32(1), Limit: proto.Int32(1),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(placementClusterKeys(page.GetItems())).To(Equal([]string{"shared/spoke-b"}))
			Expect(page.GetSize()).To(BeNumerically("==", 1))
			Expect(page.GetTotal()).To(BeNumerically("==", 3))
		})

		It("orders by name descending", func() {
			descending, err := public.List(ctx, publicv1.PlacementClustersListRequest_builder{
				Order: proto.String("metadata.name desc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(placementClusterKeys(descending.GetItems())).To(Equal(
				[]string{"shared/spoke-b", "shared/spoke-a", "alpha/spoke-c"}))
		})

		DescribeTable("rejects invalid requests with InvalidArgument",
			func(request *publicv1.PlacementClustersListRequest) {
				_, err := public.List(ctx, request)
				Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
			},
			Entry("unsupported order field",
				publicv1.PlacementClustersListRequest_builder{Order: proto.String("location")}.Build()),
			Entry("malformed filter",
				publicv1.PlacementClustersListRequest_builder{Filter: proto.String("this.status.")}.Build()),
			Entry("negative limit",
				publicv1.PlacementClustersListRequest_builder{Limit: proto.Int32(-1)}.Build()),
		)
	})

	Describe("Get", func() {
		var public *PlacementClustersServer

		BeforeEach(func() {
			notReady := placementWorkloadClusterForServer("spoke-b", "beta")
			notReady.GetStatus().GetConditions()[0].SetStatus("False")
			_, public = newTestPlacementClustersServers(
				placementWorkloadClusterForServer("spoke-a", "alpha"), notReady)
		})

		It("returns an eligible cluster", func() {
			response, err := public.Get(ctx, publicv1.PlacementClustersGetRequest_builder{Id: "spoke-a"}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal("alpha"))
		})

		DescribeTable("returns errors for ineligible, missing or empty ids",
			func(id string, code codes.Code) {
				_, err := public.Get(ctx, publicv1.PlacementClustersGetRequest_builder{Id: id}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(code))
			},
			Entry("ineligible cluster", "spoke-b", codes.NotFound),
			Entry("missing cluster", "missing", codes.NotFound),
			Entry("empty id", "", codes.InvalidArgument),
		)
	})
})
