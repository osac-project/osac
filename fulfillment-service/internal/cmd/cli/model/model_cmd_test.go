package model

import (
	"strings"
	"testing"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"github.com/spf13/cobra"
)

func TestCommandRegistersModelOperations(t *testing.T) {
	commands := []struct {
		command *cobra.Command
		want    string
	}{
		{ListCmd(), "models"},
		{GetCmd(), "model"},
		{CreateCmd(), "model"},
		{EditCmd(), "model"},
		{DeleteCmd(), "model"},
		{PlacementClustersCmd(), "model-placement-clusters"},
	}
	for _, tt := range commands {
		if got := tt.command.Name(); got != tt.want {
			t.Errorf("command name = %q, want %q", got, tt.want)
		}
	}
}

func TestRenderList(t *testing.T) {
	model := publicv1.Model_builder{
		Id: "granite-3b",
		Metadata: publicv1.Metadata_builder{
			Name: "granite-3b",
		}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Model:    publicv1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b"}.Build(),
			BaseRefs: []string{"vllm-cuda"},
			Placement: publicv1.ModelPlacement_builder{
				LabelSelector: publicv1.ModelLabelSelector_builder{MatchExpressions: []*publicv1.ModelLabelSelectorRequirement{
					publicv1.ModelLabelSelectorRequirement_builder{Key: "name", Operator: "In", Values: []string{"site-a", "site-b"}}.Build(),
				}}.Build(),
			}.Build(),
		}.Build(),
		Status: publicv1.ModelStatus_builder{
			Phase: publicv1.ModelPhase_MODEL_PHASE_READY,
		}.Build(),
	}.Build()

	var output strings.Builder
	if err := renderList(&output, []*publicv1.Model{model}); err != nil {
		t.Fatalf("renderList: %v", err)
	}
	normalized := strings.Join(strings.Fields(output.String()), " ")
	for _, value := range []string{
		"ID NAME STATUS INFERENCE CLUSTERS SOURCE",
		"granite-3b granite-3b MODEL_PHASE_READY site-a,site-b hf://ibm-granite/granite-3b",
	} {
		if !strings.Contains(normalized, value) {
			t.Errorf("renderList output %q does not contain %q", normalized, value)
		}
	}
}
