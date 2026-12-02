package servers

import (
	"context"
	"log/slog"
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type modelsListWithoutHubServer struct {
	privatev1.UnimplementedModelsServer
}

func (modelsListWithoutHubServer) List(context.Context, *privatev1.ModelsListRequest) (*privatev1.ModelsListResponse, error) {
	model := privatev1.Model_builder{
		Id:       "granite-3b",
		Metadata: privatev1.Metadata_builder{Name: "granite-3b", Tenant: "shared"}.Build(),
		Spec: privatev1.ModelSpec_builder{
			SourceUri: "hf://granite-3b", ServingProfile: "default",
			Placement: privatev1.ModelPlacement_builder{}.Build(),
		}.Build(),
		Status: privatev1.ModelStatus_builder{Phase: privatev1.ModelPhase_MODEL_PHASE_PENDING, Reason: "StatusUnavailable"}.Build(),
	}.Build()
	return privatev1.ModelsListResponse_builder{Size: 1, Total: 1, Items: []*privatev1.Model{model}}.Build(), nil
}

func TestModelsListReturnsDatabaseCatalogWithoutRegisteredHub(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	mapper, err := NewGenericMapper[*privatev1.Model, *publicv1.Model]().SetLogger(logger).SetStrict(false).Build()
	if err != nil {
		t.Fatalf("create model mapper: %v", err)
	}
	server := &ModelsServer{
		logger:    logger,
		delegate:  modelsListWithoutHubServer{},
		outMapper: mapper,
	}

	response, err := server.List(context.Background(), publicv1.ModelsListRequest_builder{}.Build())
	if err != nil {
		t.Fatalf("List returned error without a registered hub: %v", err)
	}
	if len(response.GetItems()) != 1 || response.GetItems()[0].GetId() != "granite-3b" {
		t.Fatalf("List returned items %#v, want the stored model", response.GetItems())
	}
	if response.GetItems()[0].GetStatus().GetReason() != "StatusUnavailable" {
		t.Fatalf("status reason = %q, want stored status", response.GetItems()[0].GetStatus().GetReason())
	}
}

func TestIsEligibleModelPlacement(t *testing.T) {
	tests := []struct {
		name       string
		labels     map[string]string
		compliance string
		available  string
		want       bool
	}{
		{
			name:       "eligible without location",
			labels:     map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
			compliance: "Compliant", available: "True", want: true,
		},
		{
			name:       "eligible combined role",
			labels:     map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "combined"},
			compliance: "Compliant", available: "True", want: true,
		},
		{
			name:       "not enabled",
			labels:     map[string]string{"ai-grid/role": "inference"},
			compliance: "Compliant", available: "True",
		},
		{
			name:       "ingress role",
			labels:     map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "ingress"},
			compliance: "Compliant", available: "True",
		},
		{
			name:       "not provisioned",
			labels:     map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
			compliance: "Pending", available: "True",
		},
		{
			name:       "unavailable",
			labels:     map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
			compliance: "Compliant", available: "False",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := placementManagedCluster("site-a", tt.labels, tt.available)
			got := isEligibleModelPlacement(item, map[string]string{"site-a": tt.compliance})
			if got != tt.want {
				t.Fatalf("isEligibleModelPlacement() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestModelPlacementLocationIsOptional(t *testing.T) {
	without := placementManagedCluster("site-a", map[string]string{"ai-grid/enabled": "true"}, "True")
	if got := modelPlacementLocation(without); got != "" {
		t.Fatalf("modelPlacementLocation() = %q, want empty", got)
	}
	with := placementManagedCluster("site-a", map[string]string{"location": "us-east"}, "True")
	if got := modelPlacementLocation(with); got != "us-east" {
		t.Fatalf("modelPlacementLocation() = %q, want %q", got, "us-east")
	}
}

func placementManagedCluster(name string, labels map[string]string, available string) *unstructured.Unstructured {
	labelMap := make(map[string]interface{}, len(labels))
	for key, value := range labels {
		labelMap[key] = value
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cluster.open-cluster-management.io/v1",
		"kind":       "ManagedCluster",
		"metadata": map[string]interface{}{
			"name":   name,
			"labels": labelMap,
		},
		"status": map[string]interface{}{
			"conditions": []interface{}{map[string]interface{}{
				"type":   "ManagedClusterConditionAvailable",
				"status": available,
			}},
		},
	}}
}
