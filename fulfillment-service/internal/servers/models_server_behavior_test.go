package servers

import (
	"strings"
	"testing"

	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestValidateOSACModel(t *testing.T) {
	valid := validOSACModelForTest()
	if err := validateOSACModel(valid); err != nil {
		t.Fatalf("valid model rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*publicv1.Model)
		want   string
	}{
		{name: "missing metadata", mutate: func(m *publicv1.Model) { m.Metadata = nil }, want: "object, metadata, and spec are required"},
		{name: "identity mismatch", mutate: func(m *publicv1.Model) { m.GetMetadata().SetName("other") }, want: "id must match metadata.name"},
		{name: "unsupported URI scheme", mutate: func(m *publicv1.Model) { m.GetSpec().GetModel().SetUri("file:///tmp/model") }, want: "must use hf://"},
		{name: "no replica strategy", mutate: func(m *publicv1.Model) { m.GetSpec().ClearReplicas() }, want: "spec.replicas or spec.scaling is required"},
		{name: "replicas out of bounds", mutate: func(m *publicv1.Model) { m.GetSpec().SetReplicas(100) }, want: "spec.replicas must be between 0 and 99"},
		{name: "unsupported placement label", mutate: func(m *publicv1.Model) {
			m.GetSpec().GetPlacement().GetLabelSelector().SetMatchExpressions(nil)
			m.GetSpec().GetPlacement().GetLabelSelector().SetMatchLabels(map[string]string{"region": "west"})
		}, want: "is not supported"},
		{name: "unsupported rollout", mutate: func(m *publicv1.Model) {
			m.GetSpec().SetRollout(publicv1.ModelRollout_builder{Strategy: publicv1.ModelRolloutStrategy(2)}.Build())
		}, want: "supports only strategy MODEL_ROLLOUT_STRATEGY_ALL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate := proto.Clone(valid).(*publicv1.Model)
			tt.mutate(candidate)
			err := validateOSACModel(candidate)
			if err == nil || status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("validateOSACModel() error = %v, want InvalidArgument containing %q", err, tt.want)
			}
		})
	}
}

func validOSACModelForTest() *publicv1.Model {
	return publicv1.Model_builder{
		Id: "granite-3b", Metadata: publicv1.Metadata_builder{Name: "granite-3b"}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Model:    publicv1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b"}.Build(),
			Replicas: proto.Int32(2),
			Placement: publicv1.ModelPlacement_builder{LabelSelector: publicv1.ModelLabelSelector_builder{
				MatchExpressions: []*publicv1.ModelLabelSelectorRequirement{publicv1.ModelLabelSelectorRequirement_builder{
					Key: "name", Operator: publicv1.ModelLabelSelectorOperator_MODEL_LABEL_SELECTOR_OPERATOR_IN, Values: []string{"site-a"},
				}.Build()},
			}.Build()}.Build(),
		}.Build(),
	}.Build()
}

func TestNormalizeAndApplyModelUpdateMask(t *testing.T) {
	paths, err := modelcatalog.NormalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{
		"object.spec.replicas", "spec.main.image", "metadata.labels.team", "spec.main.image",
	}})
	if err != nil {
		t.Fatalf("normalizeModelUpdateMask: %v", err)
	}
	want := []string{"spec.replicas", "spec.main.image", "metadata.labels"}
	if len(paths) != len(want) {
		t.Fatalf("normalized paths = %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("normalized paths = %v, want %v", paths, want)
		}
	}
	if _, err := modelcatalog.NormalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"status.phase"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unsupported update mask error = %v, want InvalidArgument", err)
	}

	dst := publicv1.Model_builder{
		Id: "granite-3b", Metadata: publicv1.Metadata_builder{Name: "granite-3b", Labels: map[string]string{"old": "label"}}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Replicas: proto.Int32(1), Main: publicv1.ModelContainer_builder{Image: "old/image", Env: []*publicv1.ModelEnvVar{{Name: "KEEP", Value: "yes"}}}.Build(),
		}.Build(),
	}.Build()
	src := publicv1.Model_builder{
		Id: "granite-3b", Metadata: publicv1.Metadata_builder{Name: "granite-3b", Labels: map[string]string{"new": "label"}}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Replicas: proto.Int32(3), Main: publicv1.ModelContainer_builder{Image: "new/image", Env: []*publicv1.ModelEnvVar{{Name: "DROP", Value: "no"}}}.Build(),
		}.Build(),
	}.Build()
	if err := modelcatalog.ApplyModelUpdate(dst, src, []string{"spec.main.image", "metadata.labels"}); err != nil {
		t.Fatalf("applyModelUpdate: %v", err)
	}
	if dst.GetSpec().GetReplicas() != 1 || dst.GetSpec().GetMain().GetImage() != "new/image" || dst.GetSpec().GetMain().GetEnv()[0].GetName() != "KEEP" {
		t.Fatalf("masked update changed wrong fields: %v", dst)
	}
	if len(dst.GetMetadata().GetLabels()) != 1 || dst.GetMetadata().GetLabels()["new"] != "label" {
		t.Fatalf("masked labels = %#v, want replacement map", dst.GetMetadata().GetLabels())
	}
}

func TestValidateModelResourceRequirementsUsesExactWholeQuantities(t *testing.T) {
	tests := []struct {
		name    string
		request string
		limit   string
		wantErr bool
	}{
		{name: "milli quantity is a whole resource", request: "1000m", limit: "1.0"},
		{name: "decimal spelling is a whole resource", request: "1.0", limit: "1"},
		{name: "fractional resource is rejected", request: "1.5", limit: "1.5", wantErr: true},
		// The parser keeps the scale of an exact zero; checking it must not
		// compute 10^999999999.
		{name: "zero with a huge negative exponent is a whole resource", request: "0e-999999999", limit: "0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			container := publicv1.ModelContainer_builder{
				Requests: map[string]string{"nvidia.com/gpu": test.request},
				Limits:   map[string]string{"nvidia.com/gpu": test.limit},
			}.Build()
			err := validateModelResourceRequirements(container)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateModelResourceRequirements() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestApplyModelUpdateAdjustsEquivalentAutomaticResourceLimit(t *testing.T) {
	current := validOSACModelForTest()
	current.GetSpec().SetMain(publicv1.ModelContainer_builder{
		Requests: map[string]string{"hugepages-2Mi": "1Gi"},
		Limits:   map[string]string{"hugepages-2Mi": "1024Mi"},
	}.Build())
	updated := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{
		Main: publicv1.ModelContainer_builder{Requests: map[string]string{"hugepages-2Mi": "2Gi"}}.Build(),
	}.Build()}.Build()
	if err := modelcatalog.ApplyModelUpdate(current, updated, []string{"spec.main.requests"}); err != nil {
		t.Fatalf("applyModelUpdate: %v", err)
	}
	if got := current.GetSpec().GetMain().GetLimits()["hugepages-2Mi"]; got != "2Gi" {
		t.Fatalf("automatic hugepages limit = %q, want 2Gi", got)
	}
}

func TestApplyModelUpdatePreservesExplicitLimitsForEitherMaskOrder(t *testing.T) {
	for _, paths := range [][]string{
		{"spec.main.requests", "spec.main.limits"},
		{"spec.main.limits", "spec.main.requests"},
	} {
		current := validOSACModelForTest()
		current.GetSpec().SetMain(publicv1.ModelContainer_builder{
			Requests: map[string]string{"nvidia.com/gpu": "1"},
			Limits:   map[string]string{"nvidia.com/gpu": "1"},
		}.Build())
		updated := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{
			Main: publicv1.ModelContainer_builder{
				Requests: map[string]string{},
				Limits:   map[string]string{"nvidia.com/gpu": "1"},
			}.Build(),
		}.Build()}.Build()
		if err := modelcatalog.ApplyModelUpdate(current, updated, paths); err != nil {
			t.Fatalf("applyModelUpdate(%v): %v", paths, err)
		}
		if got := current.GetSpec().GetMain().GetLimits()["nvidia.com/gpu"]; got != "1" {
			t.Errorf("applyModelUpdate(%v) removed explicitly supplied GPU limit", paths)
		}
	}
}

func TestMarkModelCatalogStatusUnavailableDoesNotClaimGitProjection(t *testing.T) {
	model := validOSACModelForTest()
	model.SetStatus(publicv1.ModelStatus_builder{
		State: publicv1.ModelState_MODEL_STATE_READY,
		Phase: publicv1.ModelPhase_MODEL_PHASE_READY,
	}.Build())
	markModelCatalogStatusUnavailable(model)
	if got := model.GetStatus().GetState(); got != publicv1.ModelState_MODEL_STATE_UNSPECIFIED {
		t.Fatalf("unavailable status state = %v, want UNSPECIFIED", got)
	}
	if model.GetStatus().GetPhase() != publicv1.ModelPhase_MODEL_PHASE_PENDING || len(model.GetStatus().GetClusters()) != 0 {
		t.Fatalf("unavailable status retained rollout details: %v", model.GetStatus())
	}
}

func TestApplyModelUpdateClearsScalingAndSetsReplicasInEitherMaskOrder(t *testing.T) {
	src := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{Replicas: proto.Int32(3)}.Build()}.Build()
	for _, paths := range [][]string{
		{"spec.replicas", "spec.scaling"},
		{"spec.scaling", "spec.replicas"},
	} {
		t.Run(strings.Join(paths, " then "), func(t *testing.T) {
			dst := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{Scaling: &publicv1.ModelScaling{}}.Build()}.Build()
			if err := modelcatalog.ApplyModelUpdate(dst, src, paths); err != nil {
				t.Fatalf("applyModelUpdate: %v", err)
			}
			if !dst.GetSpec().HasReplicas() || dst.GetSpec().GetReplicas() != 3 || dst.GetSpec().GetScaling() != nil {
				t.Errorf("updated spec = %v, want replicas=3 and scaling cleared", dst.GetSpec())
			}
		})
	}
}

func TestParseModelListOrder(t *testing.T) {
	tests := []struct {
		order          string
		wantDescending bool
		wantErr        bool
	}{
		{order: ""},
		{order: "id"},
		{order: "id asc"},
		{order: "metadata.name ASC"},
		{order: "id desc", wantDescending: true},
		{order: "  metadata.name   desc ", wantDescending: true},
		{order: "-id", wantDescending: true},
		{order: "-metadata.name", wantDescending: true},
		{order: "spec.runtime", wantErr: true},
		{order: "id sideways", wantErr: true},
		{order: "-id desc", wantErr: true},
		{order: "id desc extra", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.order, func(t *testing.T) {
			descending, err := parseModelListOrder(tt.order)
			if tt.wantErr {
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("parseModelListOrder(%q) error = %v, want InvalidArgument", tt.order, err)
				}
				return
			}
			if err != nil || descending != tt.wantDescending {
				t.Fatalf("parseModelListOrder(%q) = %t, %v, want %t", tt.order, descending, err, tt.wantDescending)
			}
		})
	}
}
