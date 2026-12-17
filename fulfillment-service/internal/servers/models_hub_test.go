package servers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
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
	if strings.Contains(filter, "1 in this.spec.cluster_types") {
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

	clusters, err := listEligibleModelClusters(context.Background(), server)
	if err != nil {
		t.Fatalf("list eligible Model placements: %v", err)
	}
	if len(clusters) != 2 || clusters[0] != (modelPlacementCluster{name: "combined", location: "east"}) ||
		clusters[1] != (modelPlacementCluster{name: "inference", location: "west"}) {
		t.Fatalf("eligible clusters = %#v, filters = %#v, want inference and combined spokes with locations", clusters, server.filters)
	}
	if len(server.filters) != 1 || !strings.Contains(server.filters[0], "2 in this.spec.cluster_types") {
		t.Fatalf("WorkloadClusters filters = %#v, want a direct MaaS Spoke type query", server.filters)
	}
}

func TestModelPlacementEndpointsReturnUniqueSortedManagedClusterNames(t *testing.T) {
	first := placementWorkloadCluster("spoke-a", "inference", true, "True", "False", "True", "", "")
	second := placementWorkloadCluster("spoke-b", "inference", true, "True", "False", "True", "", "")
	first.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("shared")
	second.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("shared")
	server := &ModelsServer{workloadClustersServer: &workloadClustersListTestServer{
		spokes: []*privatev1.WorkloadCluster{
			first, second, placementWorkloadCluster("alpha", "inference", true, "True", "False", "True", "", ""),
		},
	}}

	placements, err := server.ListPlacementClusters(context.Background(), &publicv1.ModelsListPlacementClustersRequest{})
	if err != nil {
		t.Fatalf("ListPlacementClusters: %v", err)
	}
	locations, err := server.ListLocations(context.Background(), &publicv1.ModelsListLocationsRequest{})
	if err != nil {
		t.Fatalf("ListLocations: %v", err)
	}
	want := []string{"alpha", "shared"}
	if !slices.Equal(placements.GetClusters(), want) || !slices.Equal(locations.GetLocations(), want) {
		t.Errorf("placements=%v locations=%v, want %v", placements.GetClusters(), locations.GetLocations(), want)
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
		name             string
		enabled          bool
		role             privatev1.AIGridRole
		available        string
		reachable        string
		labelsReconciled string
		want             bool
	}{
		{name: "inference ready", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", labelsReconciled: "True", want: true},
		{name: "combined ready", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_COMBINED, available: "True", reachable: "False", labelsReconciled: "True", want: true},
		{name: "disabled", enabled: false, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", labelsReconciled: "True"},
		{name: "ingress only", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, available: "True", reachable: "False", labelsReconciled: "True"},
		{name: "labels not reconciled", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", labelsReconciled: "False"},
		{name: "labels pending", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "False", labelsReconciled: "Unknown"},
		{name: "unavailable", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "False", reachable: "False", labelsReconciled: "True"},
		{name: "hub unreachable", enabled: true, role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, available: "True", reachable: "True", labelsReconciled: "True"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := placementWorkloadCluster("site-a", roleName(tt.role), tt.enabled, tt.available, tt.reachable, tt.labelsReconciled, "", "")
			if got := isEligibleModelPlacement(cluster); got != tt.want {
				t.Fatalf("isEligibleModelPlacement() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestIsEligibleModelPlacementFallsBackToSpecWhenUnobserved(t *testing.T) {
	saved := spokeSpecFallbackEnabled
	spokeSpecFallbackEnabled = true
	defer func() { spokeSpecFallbackEnabled = saved }()

	conditions := []*privatev1.WorkloadClusterCondition{
		privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
		privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
		privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
	}
	specCluster := func(labels map[string]string, role privatev1.AIGridRole, observed *privatev1.MaasSpokeObservation) *privatev1.WorkloadCluster {
		spec := privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedClusterLabels: labels, Role: role,
			}.Build(),
		}
		status := privatev1.WorkloadClusterStatus_builder{Conditions: conditions}
		if observed != nil {
			status.MaasSpoke = observed
		}
		return privatev1.WorkloadCluster_builder{
			Id: "spoke-a", Metadata: privatev1.Metadata_builder{Name: "spoke-a"}.Build(),
			Spec: spec.Build(), Status: status.Build(),
		}.Build()
	}
	inference := privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE
	tests := []struct {
		name    string
		cluster *privatev1.WorkloadCluster
		want    bool
	}{
		{
			name:    "unobserved spoke falls back to spec labels and role",
			cluster: specCluster(map[string]string{"ai-grid/enabled": "true"}, inference, nil),
			want:    true,
		},
		{
			name:    "unobserved spoke without enabled label is not eligible",
			cluster: specCluster(map[string]string{"ai-grid/site": "dc1"}, inference, nil),
		},
		{
			name: "explicitly observed disabled state wins over spec",
			cluster: specCluster(map[string]string{"ai-grid/enabled": "true"}, inference,
				privatev1.MaasSpokeObservation_builder{AiGridEnabled: false, AiGridRole: inference}.Build()),
		},
		{
			name: "observed disabled state with unspecified role wins over spec",
			cluster: specCluster(map[string]string{"ai-grid/enabled": "true"}, inference,
				privatev1.MaasSpokeObservation_builder{AiGridEnabled: false}.Build()),
		},
		{
			name: "observed enabled spoke ignores spec",
			cluster: specCluster(map[string]string{"ai-grid/enabled": "false"}, inference,
				privatev1.MaasSpokeObservation_builder{AiGridEnabled: true, AiGridRole: inference}.Build()),
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isEligibleModelPlacement(tt.cluster); got != tt.want {
				t.Fatalf("isEligibleModelPlacement() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestIsEligibleModelPlacementSpecFallbackCanBeDisabled(t *testing.T) {
	// With AI_GRID_SPOKE_SPEC_FALLBACK=0 (spokeSpecFallbackEnabled false),
	// eligibility must come from controller observations only: unobserved
	// spokes are ineligible even when their spec declares inference intent.
	saved := spokeSpecFallbackEnabled
	spokeSpecFallbackEnabled = false
	defer func() { spokeSpecFallbackEnabled = saved }()

	unobserved := privatev1.WorkloadCluster_builder{
		Id:       "spoke-a",
		Metadata: privatev1.Metadata_builder{Name: "spoke-a"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedClusterLabels: map[string]string{"ai-grid/enabled": "true"},
				Role:                 privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
			privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
			privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
			privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
		}}.Build(),
	}.Build()
	if isEligibleModelPlacement(unobserved) {
		t.Fatal("unobserved spoke eligible while spec fallback is disabled, want false")
	}
	// Observed spokes keep working regardless of the gate.
	observed := privatev1.WorkloadCluster_builder{
		Id:       "spoke-b",
		Metadata: privatev1.Metadata_builder{Name: "spoke-b"}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			MaasSpoke: privatev1.MaasSpokeObservation_builder{
				AiGridEnabled: true, AiGridRole: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
			Conditions: unobserved.GetStatus().GetConditions(),
		}.Build(),
	}.Build()
	if !isEligibleModelPlacement(observed) {
		t.Fatal("observed inference spoke ineligible while spec fallback is disabled, want true")
	}
}

func placementWorkloadCluster(
	name, role string, enabled bool, available, reachable, labelsReconciled, location, site string,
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
				condition("Available", available), condition("Unreachable", reachable), condition("LabelsReconciled", labelsReconciled),
			},
			MaasSpoke: privatev1.MaasSpokeObservation_builder{
				AiGridEnabled: enabled, AiGridRole: gridRole, Location: location, Site: site,
			}.Build(),
		}.Build(),
	}.Build()
}

func roleName(role privatev1.AIGridRole) string {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE:
		return "inference"
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return "ingress"
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return "combined"
	default:
		return ""
	}
}
