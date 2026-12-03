package servers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type workloadClustersListTestServer struct {
	privatev1.UnimplementedWorkloadClustersServer
	hub     *privatev1.WorkloadCluster
	spokes  []*privatev1.WorkloadCluster
	filters []string
}

type pagedWorkloadClustersLister struct {
	clusters []*privatev1.WorkloadCluster
	offsets  []int32
}

func (l *pagedWorkloadClustersLister) List(_ context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	offset, limit := request.GetOffset(), request.GetLimit()
	l.offsets = append(l.offsets, offset)
	end := offset + limit
	if end > int32(len(l.clusters)) {
		end = int32(len(l.clusters))
	}
	return privatev1.WorkloadClustersListResponse_builder{
		Total: int32(len(l.clusters)), Items: l.clusters[offset:end],
	}.Build(), nil
}

func (s *workloadClustersListTestServer) List(_ context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	filter := request.GetFilter()
	s.filters = append(s.filters, filter)
	items := s.spokes
	if strings.Contains(filter, "this.spec.cluster_types") {
		items = []*privatev1.WorkloadCluster{s.hub}
	}
	return privatev1.WorkloadClustersListResponse_builder{Total: int32(len(items)), Items: items}.Build(), nil
}

func TestListEligibleModelClustersUsesFulfillmentWorkloadClusters(t *testing.T) {
	hub := privatev1.WorkloadCluster_builder{
		Id:       "maas-hub-registration",
		Metadata: privatev1.Metadata_builder{Name: "maas-hub-registration"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
	}.Build()
	server := &workloadClustersListTestServer{
		hub: hub,
		spokes: []*privatev1.WorkloadCluster{
			placementWorkloadCluster("inference", "inference", true, "True", "False", "True", "west", ""),
			placementWorkloadCluster("combined", "combined", true, "True", "False", "True", "", "east"),
			placementWorkloadCluster("ingress", "ingress", true, "True", "False", "True", "", ""),
			placementWorkloadCluster("not-ready", "inference", true, "True", "False", "Unknown", "", ""),
		},
	}

	clusters, err := listEligibleModelClusters(context.Background(), server, "osac-hub")
	if err != nil {
		t.Fatalf("list eligible Model placements: %v", err)
	}
	if len(clusters) != 2 || clusters[0] != (modelPlacementCluster{name: "combined", location: "east"}) ||
		clusters[1] != (modelPlacementCluster{name: "inference", location: "west"}) {
		t.Fatalf("eligible clusters = %#v, filters = %#v, want inference and combined spokes with locations", clusters, server.filters)
	}
	if len(server.filters) != 2 || !strings.Contains(server.filters[0], "this.spec.source_hub.id") ||
		!strings.Contains(server.filters[1], "maas_hub.id") {
		t.Fatalf("WorkloadClusters filters = %#v, want MaaS Hub then registered spokes", server.filters)
	}
}

func TestListWorkloadClustersReadsEveryPage(t *testing.T) {
	server := &pagedWorkloadClustersLister{}
	for i := 0; i < 250; i++ {
		id := fmt.Sprintf("cluster-%03d", i)
		server.clusters = append(server.clusters, privatev1.WorkloadCluster_builder{
			Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
		}.Build())
	}

	clusters, err := listWorkloadClusters(context.Background(), server, "")
	if err != nil {
		t.Fatalf("list WorkloadClusters: %v", err)
	}
	if len(clusters) != 250 {
		t.Fatalf("listed %d WorkloadClusters, want 250", len(clusters))
	}
	wantOffsets := []int32{0, 100, 200}
	if !slices.Equal(server.offsets, wantOffsets) {
		t.Fatalf("page offsets = %v, want %v", server.offsets, wantOffsets)
	}
}

func TestIsEligibleModelPlacement(t *testing.T) {
	tests := []struct {
		name      string
		enabled   bool
		role      privatev1.AIGridRole
		available string
		reachable string
		ready     string
		want      bool
	}{
		{name: "inference ready", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", ready: "True", want: true},
		{name: "combined ready", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_COMBINED, available: "True", reachable: "False", ready: "True", want: true},
		{name: "disabled", enabled: false, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", ready: "True"},
		{name: "ingress only", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, available: "True", reachable: "False", ready: "True"},
		{name: "policy noncompliant", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", ready: "False"},
		{name: "policy pending", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", ready: "Unknown"},
		{name: "unavailable", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "False", reachable: "False", ready: "True"},
		{name: "hub unreachable", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "True", ready: "True"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := placementWorkloadCluster("site-a", "", tt.enabled, tt.available, tt.reachable, tt.ready, "", "")
			cluster.GetStatus().GetMaasSpoke().SetAiGridRole(tt.role)
			if got := isEligibleModelPlacement(cluster); got != tt.want {
				t.Fatalf("isEligibleModelPlacement() = %t, want %t", got, tt.want)
			}
		})
	}
}

func placementWorkloadCluster(
	name, role string, enabled bool, available, reachable, ready, location, site string,
) *privatev1.WorkloadCluster {
	gridRole := privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED
	switch role {
	case "inference":
		gridRole = privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE
	case "ingress":
		gridRole = privatev1.AIGridRole_AI_GRID_ROLE_INGRESS
	case "combined":
		gridRole = privatev1.AIGridRole_AI_GRID_ROLE_COMBINED
	}
	condition := func(kind, value string) *privatev1.WorkloadClusterCondition {
		return privatev1.WorkloadClusterCondition_builder{Type: kind, Status: value}.Build()
	}
	return privatev1.WorkloadCluster_builder{
		Id:       name,
		Metadata: privatev1.Metadata_builder{Name: name}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{ManagedClusterName: &name}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			Conditions: []*privatev1.WorkloadClusterCondition{
				condition("Available", available), condition("Unreachable", reachable), condition("AIGridReady", ready),
			},
			MaasSpoke: privatev1.MaasSpokeObservation_builder{
				AiGridEnabled: enabled, AiGridRole: gridRole, Location: location, Site: site,
			}.Build(),
		}.Build(),
	}.Build()
}
