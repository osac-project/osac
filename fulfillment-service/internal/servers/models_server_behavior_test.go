package servers

import (
	"strings"
	"testing"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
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
		}, want: "is not supported in git mode"},
		{name: "empty cluster expression", mutate: func(m *publicv1.Model) {
			m.GetSpec().GetPlacement().GetLabelSelector().GetMatchExpressions()[0].SetValues(nil)
		}, want: "must name at least one cluster"},
		{name: "reserved system label", mutate: func(m *publicv1.Model) {
			m.GetMetadata().SetLabels(map[string]string{modelsGitLabel: "user-value"})
		}, want: "is reserved for the AI Grid catalog"},
		{name: "unsupported rollout", mutate: func(m *publicv1.Model) {
			m.GetSpec().SetRollout(publicv1.ModelRollout_builder{Strategy: publicv1.ModelRolloutStrategy_MODEL_ROLLOUT_STRATEGY_PROGRESSIVE}.Build())
		}, want: "supports only strategy All"},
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
					Key: "name", Operator: "In", Values: []string{"site-a"},
				}.Build()},
			}.Build()}.Build(),
		}.Build(),
	}.Build()
}

func TestValidateOSACModelUpdateAllowsUnchangedLegacySourceName(t *testing.T) {
	current := validOSACModelForTest()
	setLegacyModelSourceName(current.GetSpec().GetModel(), "legacy-model-name")
	updated := proto.Clone(current).(*publicv1.Model)
	if err := validateOSACModelUpdate(updated, current); err != nil {
		t.Fatalf("unchanged legacy source name rejected: %v", err)
	}
	setLegacyModelSourceName(updated.GetSpec().GetModel(), "different-name")
	if err := validateOSACModelUpdate(updated, current); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("changed legacy source name error = %v, want InvalidArgument", err)
	}
}

func setLegacyModelSourceName(source *publicv1.ModelSource, name string) {
	// Use reflection because the generated setter is deprecated along with the field.
	nameField := source.ProtoReflect().Descriptor().Fields().ByName("name")
	source.ProtoReflect().Set(nameField, protoreflect.ValueOfString(name))
}

func TestValidateOSACModelUpdateAllowsUnchangedReservedLegacyLabels(t *testing.T) {
	current := validOSACModelForTest()
	current.GetMetadata().SetLabels(map[string]string{modelsGitLabel: current.GetId()})
	updated := proto.Clone(current).(*publicv1.Model)
	if err := validateOSACModelUpdate(updated, current); err != nil {
		t.Fatalf("unchanged legacy system label rejected: %v", err)
	}
	updated.GetMetadata().SetLabels(map[string]string{modelsGitLabel: "changed"})
	if err := validateOSACModelUpdate(updated, current); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("changed system label error = %v, want InvalidArgument", err)
	}
}

func TestNormalizeAndApplyModelUpdateMask(t *testing.T) {
	paths, err := normalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{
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
	if _, err := normalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"status.phase"}}); status.Code(err) != codes.InvalidArgument {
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
	if err := applyModelUpdate(dst, src, []string{"spec.main.image", "metadata.labels"}); err != nil {
		t.Fatalf("applyModelUpdate: %v", err)
	}
	if dst.GetSpec().GetReplicas() != 1 || dst.GetSpec().GetMain().GetImage() != "new/image" || dst.GetSpec().GetMain().GetEnv()[0].GetName() != "KEEP" {
		t.Fatalf("masked update changed wrong fields: %v", dst)
	}
	if len(dst.GetMetadata().GetLabels()) != 1 || dst.GetMetadata().GetLabels()["new"] != "label" {
		t.Fatalf("masked labels = %#v, want replacement map", dst.GetMetadata().GetLabels())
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
			if err := applyModelUpdate(dst, src, paths); err != nil {
				t.Fatalf("applyModelUpdate: %v", err)
			}
			if !dst.GetSpec().HasReplicas() || dst.GetSpec().GetReplicas() != 3 || dst.GetSpec().GetScaling() != nil {
				t.Errorf("updated spec = %v, want replicas=3 and scaling cleared", dst.GetSpec())
			}
		})
	}
}
