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
	"log/slog"
	"slices"
	"testing"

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
				Role:               privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
				ManagedClusterName: &managedName,
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			Conditions: []*privatev1.WorkloadClusterCondition{
				privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
				privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
				privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
			},
			MaasSpoke: privatev1.MaasSpokeObservation_builder{
				AiGridEnabled: true, AiGridRole: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}.Build(),
	}.Build()
}

func newTestPlacementClustersServers(t *testing.T, items ...*privatev1.WorkloadCluster) (
	*PrivatePlacementClustersServer, *PlacementClustersServer) {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	private, err := NewPrivatePlacementClustersServer().
		SetLogger(logger).
		SetWorkloadClustersServer(&placementWorkloadClustersServer{items: items}).
		Build()
	if err != nil {
		t.Fatalf("build private server: %v", err)
	}
	public, err := NewPlacementClustersServer().SetLogger(logger).SetDelegate(private).Build()
	if err != nil {
		t.Fatalf("build public server: %v", err)
	}
	return private, public
}

func placementClusterKeys(items []*publicv1.PlacementCluster) []string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.GetMetadata().GetName() + "/" + item.GetId()
	}
	return keys
}

func TestPlacementClustersListReturnsEligibleSpokesSortedByName(t *testing.T) {
	notReady := placementWorkloadClusterForServer("spoke-d", "beta")
	notReady.GetStatus().GetConditions()[0].SetStatus("False")
	combined := placementWorkloadClusterForServer("spoke-c", "alpha")
	combined.GetStatus().GetMaasSpoke().SetAiGridRole(privatev1.AIGridRole_AI_GRID_ROLE_COMBINED)
	combined.GetStatus().GetMaasSpoke().SetLocation("west")
	combined.GetStatus().GetMaasSpoke().SetSite("site-1")
	_, server := newTestPlacementClustersServers(t,
		placementWorkloadClusterForServer("spoke-b", "shared"),
		placementWorkloadClusterForServer("spoke-a", "shared"),
		combined,
		notReady,
	)

	response, err := server.List(context.Background(), &publicv1.PlacementClustersListRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []string{"alpha/spoke-c", "shared/spoke-a", "shared/spoke-b"}
	if got := placementClusterKeys(response.GetItems()); !slices.Equal(got, want) {
		t.Fatalf("items=%v, want %v", got, want)
	}
	if response.GetSize() != 3 || response.GetTotal() != 3 {
		t.Errorf("size=%d total=%d, want 3 and 3", response.GetSize(), response.GetTotal())
	}
	status := response.GetItems()[0].GetStatus()
	if status.GetRole() != publicv1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_COMBINED ||
		status.GetLocation() != "west" || status.GetSite() != "site-1" {
		t.Errorf("status=%v, want combined role, west location and site-1 site", status)
	}
	if role := response.GetItems()[1].GetStatus().GetRole(); role != publicv1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_INFERENCE {
		t.Errorf("role=%v, want inference", role)
	}
}

func TestPlacementClustersListFiltersOrdersAndPaginates(t *testing.T) {
	combined := placementWorkloadClusterForServer("spoke-c", "alpha")
	combined.GetStatus().GetMaasSpoke().SetAiGridRole(privatev1.AIGridRole_AI_GRID_ROLE_COMBINED)
	private, server := newTestPlacementClustersServers(t,
		placementWorkloadClusterForServer("spoke-a", "shared"),
		placementWorkloadClusterForServer("spoke-b", "shared"),
		combined,
	)
	ctx := context.Background()

	filtered, err := server.List(ctx, publicv1.PlacementClustersListRequest_builder{
		Filter: proto.String("this.status.role == osac.public.v1.PlacementClusterRole.PLACEMENT_CLUSTER_ROLE_INFERENCE"),
	}.Build())
	if err != nil {
		t.Fatalf("List with filter: %v", err)
	}
	if got, want := placementClusterKeys(filtered.GetItems()), []string{"shared/spoke-a", "shared/spoke-b"}; !slices.Equal(got, want) {
		t.Errorf("filtered=%v, want %v", got, want)
	}

	privateFiltered, err := private.List(ctx, privatev1.PlacementClustersListRequest_builder{
		Filter: proto.String("this.status.role == osac.private.v1.PlacementClusterRole.PLACEMENT_CLUSTER_ROLE_COMBINED"),
	}.Build())
	if err != nil {
		t.Fatalf("private List with filter: %v", err)
	}
	if len(privateFiltered.GetItems()) != 1 || privateFiltered.GetItems()[0].GetId() != "spoke-c" {
		t.Errorf("private filtered=%v, want spoke-c", privateFiltered.GetItems())
	}

	page, err := server.List(ctx, publicv1.PlacementClustersListRequest_builder{
		Order: proto.String("id desc"), Offset: proto.Int32(1), Limit: proto.Int32(1),
	}.Build())
	if err != nil {
		t.Fatalf("List with order and page: %v", err)
	}
	if got, want := placementClusterKeys(page.GetItems()), []string{"shared/spoke-b"}; !slices.Equal(got, want) {
		t.Errorf("page=%v, want %v", got, want)
	}
	if page.GetSize() != 1 || page.GetTotal() != 3 {
		t.Errorf("size=%d total=%d, want 1 and 3", page.GetSize(), page.GetTotal())
	}

	descending, err := server.List(ctx, publicv1.PlacementClustersListRequest_builder{
		Order: proto.String("metadata.name desc"),
	}.Build())
	if err != nil {
		t.Fatalf("List by name desc: %v", err)
	}
	if got, want := placementClusterKeys(descending.GetItems()), []string{"shared/spoke-b", "shared/spoke-a", "alpha/spoke-c"}; !slices.Equal(got, want) {
		t.Errorf("descending=%v, want %v", got, want)
	}

	for _, request := range []*publicv1.PlacementClustersListRequest{
		publicv1.PlacementClustersListRequest_builder{Order: proto.String("location")}.Build(),
		publicv1.PlacementClustersListRequest_builder{Filter: proto.String("this.status.")}.Build(),
		publicv1.PlacementClustersListRequest_builder{Limit: proto.Int32(-1)}.Build(),
	} {
		if _, err := server.List(ctx, request); grpcstatus.Code(err) != codes.InvalidArgument {
			t.Errorf("List(%v) error=%v, want InvalidArgument", request, err)
		}
	}
}

func TestPlacementClustersGet(t *testing.T) {
	notReady := placementWorkloadClusterForServer("spoke-b", "beta")
	notReady.GetStatus().GetConditions()[0].SetStatus("False")
	_, server := newTestPlacementClustersServers(t, placementWorkloadClusterForServer("spoke-a", "alpha"), notReady)
	ctx := context.Background()

	response, err := server.Get(ctx, publicv1.PlacementClustersGetRequest_builder{Id: "spoke-a"}.Build())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if response.GetObject().GetMetadata().GetName() != "alpha" {
		t.Errorf("name=%q, want alpha", response.GetObject().GetMetadata().GetName())
	}
	for id, code := range map[string]codes.Code{"spoke-b": codes.NotFound, "missing": codes.NotFound, "": codes.InvalidArgument} {
		if _, err := server.Get(ctx, publicv1.PlacementClustersGetRequest_builder{Id: id}.Build()); grpcstatus.Code(err) != code {
			t.Errorf("Get(%q) error=%v, want %v", id, err, code)
		}
	}
}
