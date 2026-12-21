package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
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
					publicv1.ModelLabelSelectorRequirement_builder{Key: "name", Operator: publicv1.ModelLabelSelectorOperator_MODEL_LABEL_SELECTOR_OPERATOR_IN, Values: []string{"site-a", "site-b"}}.Build(),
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

func TestEditAcceptsServerSupportedMaskPaths(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(filename, []byte(`{"id":"granite-3b"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := EditCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetContext(config.SettingsIntoContext(context.Background(), &config.Settings{}))
	cmd.SetArgs([]string{"-f", filename, "--update-mask", " object.spec.replicas, metadata.labels.team "})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "there is no configuration") {
		t.Fatalf("Edit error = %v, want connection setup after accepting both API mask paths", err)
	}
}

func TestFinishConnectionPreservesCommandError(t *testing.T) {
	commandErr := errors.New("update failed")
	closeErr := errors.New("close failed")
	for _, test := range []struct {
		name    string
		initial error
	}{
		{name: "successful command"},
		{name: "failed command", initial: commandErr},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := test.initial
			finishConnection(func() error { return closeErr }, &result)
			if !errors.Is(result, closeErr) {
				t.Errorf("result = %v, want close error", result)
			}
			if test.initial != nil && !errors.Is(result, test.initial) {
				t.Errorf("result = %v, want original command error", result)
			}
		})
	}
}

type pagedPlacementClustersClient struct {
	publicv1.PlacementClustersClient
	names   []string
	pages   int32
	offsets []int32
}

func (c *pagedPlacementClustersClient) List(
	_ context.Context, request *publicv1.PlacementClustersListRequest, _ ...grpc.CallOption,
) (*publicv1.PlacementClustersListResponse, error) {
	c.offsets = append(c.offsets, request.GetOffset())
	start := min(int(request.GetOffset()), len(c.names))
	end := min(start+int(c.pages), len(c.names))
	items := make([]*publicv1.PlacementCluster, 0, end-start)
	for _, name := range c.names[start:end] {
		items = append(items, publicv1.PlacementCluster_builder{
			Id: name + "-id", Metadata: publicv1.Metadata_builder{Name: name}.Build(),
		}.Build())
	}
	return publicv1.PlacementClustersListResponse_builder{
		Size: int32(len(items)), Total: int32(len(c.names)), Items: items,
	}.Build(), nil
}

func TestListPlacementClusterNamesReadsEveryPageAndReturnsUniqueSortedNames(t *testing.T) {
	client := &pagedPlacementClustersClient{names: []string{"shared", "alpha", "shared", "beta", "alpha"}, pages: 2}
	names, err := listPlacementClusterNames(context.Background(), client)
	if err != nil {
		t.Fatalf("listPlacementClusterNames: %v", err)
	}
	if want := []string{"alpha", "beta", "shared"}; !slices.Equal(names, want) {
		t.Errorf("names=%v, want %v", names, want)
	}
	if want := []int32{0, 2, 4}; !slices.Equal(client.offsets, want) {
		t.Errorf("offsets=%v, want %v", client.offsets, want)
	}
}
