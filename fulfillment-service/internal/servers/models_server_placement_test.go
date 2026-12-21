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
	"slices"
	"testing"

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

func TestModelPlacementEndpointsReturnUniqueSortedManagedClusterNames(t *testing.T) {
	server := &ModelsServer{workloadClustersServer: &placementWorkloadClustersServer{items: []*privatev1.WorkloadCluster{
		placementWorkloadClusterForServer("spoke-a", "shared"),
		placementWorkloadClusterForServer("spoke-b", "shared"),
		placementWorkloadClusterForServer("spoke-c", "alpha"),
	}}}

	placements, err := server.ListPlacementClusters(context.Background(), &publicv1.ModelsListPlacementClustersRequest{})
	if err != nil {
		t.Fatalf("ListPlacementClusters: %v", err)
	}
	want := []string{"alpha", "shared"}
	if !slices.Equal(placements.GetClusters(), want) {
		t.Errorf("placements=%v, want %v", placements.GetClusters(), want)
	}
}
