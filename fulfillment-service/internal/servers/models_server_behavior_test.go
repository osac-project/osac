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
	"buf.build/go/protovalidate"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func validOSACModelForTest() *publicv1.Model {
	return publicv1.Model_builder{
		Id: "granite-3b", Metadata: publicv1.Metadata_builder{Name: "granite-3b"}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Model:     publicv1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b"}.Build(),
			Replicas:  proto.Int32(2),
			Placement: publicv1.ModelPlacement_builder{Clusters: []*publicv1.PlacementClusterReference{publicv1.PlacementClusterReference_builder{Name: "site-a"}.Build()}}.Build(),
		}.Build(),
	}.Build()
}

var _ = Describe("Models server behavior", func() {
	Describe("validateOSACModel", func() {
		It("accepts a valid model", func() {
			Expect(validateOSACModel(validOSACModelForTest())).To(Succeed())
		})

		DescribeTable("rejects invalid models with InvalidArgument",
			func(mutate func(*publicv1.Model), want string) {
				candidate := proto.Clone(validOSACModelForTest()).(*publicv1.Model)
				mutate(candidate)
				err := validateOSACModel(candidate)
				Expect(err).To(HaveOccurred())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring(want))
			},
			Entry("missing metadata",
				func(m *publicv1.Model) { m.Metadata = nil },
				"object, metadata, and spec are required"),
			Entry("identity mismatch",
				func(m *publicv1.Model) { m.GetMetadata().SetName("other") },
				"id must match metadata.name"),
			Entry("unsupported URI scheme",
				func(m *publicv1.Model) { m.GetSpec().GetModel().SetUri("file:///tmp/model") },
				"must use hf://"),
			Entry("no replica strategy",
				func(m *publicv1.Model) { m.GetSpec().ClearReplicas() },
				"spec.replicas or spec.scaling is required"),
			Entry("replicas out of bounds",
				func(m *publicv1.Model) { m.GetSpec().SetReplicas(100) },
				"spec.replicas must be between 0 and 99"),
			Entry("empty placement",
				func(m *publicv1.Model) { m.GetSpec().GetPlacement().SetClusters(nil) },
				"spec.placement must name at least one cluster"),
			Entry("placement cluster without id or name",
				func(m *publicv1.Model) {
					m.GetSpec().GetPlacement().SetClusters([]*publicv1.PlacementClusterReference{{}})
				},
				"spec.placement clusters must have an id or a name"),
			Entry("unsupported rollout",
				func(m *publicv1.Model) {
					m.GetSpec().SetRollout(publicv1.ModelRollout_builder{Strategy: publicv1.ModelRolloutStrategy(2)}.Build())
				},
				"supports only strategy MODEL_ROLLOUT_STRATEGY_ALL"),
		)
	})

	It("normalizes the update mask and applies only masked fields", func() {
		paths, err := modelcatalog.NormalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{
			"object.spec.replicas", "spec.main.image", "metadata.labels.team", "spec.main.image",
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(paths).To(Equal([]string{"spec.replicas", "spec.main.image", "metadata.labels"}))
		_, err = modelcatalog.NormalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"status.phase"}})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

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
		Expect(modelcatalog.ApplyModelUpdate(dst, src, []string{"spec.main.image", "metadata.labels"})).To(Succeed())
		Expect(dst.GetSpec().GetReplicas()).To(BeNumerically("==", 1))
		Expect(dst.GetSpec().GetMain().GetImage()).To(Equal("new/image"))
		Expect(dst.GetSpec().GetMain().GetEnv()).ToNot(BeEmpty())
		Expect(dst.GetSpec().GetMain().GetEnv()[0].GetName()).To(Equal("KEEP"))
		Expect(dst.GetMetadata().GetLabels()).To(Equal(map[string]string{"new": "label"}))
	})

	DescribeTable("validateModelResourceRequirements uses exact whole quantities",
		func(request, limit string, wantErr bool) {
			container := publicv1.ModelContainer_builder{
				Requests: map[string]string{"nvidia.com/gpu": request},
				Limits:   map[string]string{"nvidia.com/gpu": limit},
			}.Build()
			err := validateModelResourceRequirements(container)
			if wantErr {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
		},
		Entry("milli quantity is a whole resource", "1000m", "1.0", false),
		Entry("decimal spelling is a whole resource", "1.0", "1", false),
		Entry("fractional resource is rejected", "1.5", "1.5", true),
		// The parser keeps the scale of an exact zero; checking it must not
		// compute 10^999999999.
		Entry("zero with a huge negative exponent is a whole resource", "0e-999999999", "0", false),
	)

	It("adjusts an equivalent automatic resource limit on update", func() {
		current := validOSACModelForTest()
		current.GetSpec().SetMain(publicv1.ModelContainer_builder{
			Requests: map[string]string{"hugepages-2Mi": "1Gi"},
			Limits:   map[string]string{"hugepages-2Mi": "1024Mi"},
		}.Build())
		updated := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{
			Main: publicv1.ModelContainer_builder{Requests: map[string]string{"hugepages-2Mi": "2Gi"}}.Build(),
		}.Build()}.Build()
		Expect(modelcatalog.ApplyModelUpdate(current, updated, []string{"spec.main.requests"})).To(Succeed())
		Expect(current.GetSpec().GetMain().GetLimits()).To(HaveKeyWithValue("hugepages-2Mi", "2Gi"))
	})

	DescribeTable("preserves explicit limits for either mask order",
		func(paths []string) {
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
			Expect(modelcatalog.ApplyModelUpdate(current, updated, paths)).To(Succeed())
			Expect(current.GetSpec().GetMain().GetLimits()).To(HaveKeyWithValue("nvidia.com/gpu", "1"),
				"explicitly supplied GPU limit was removed")
		},
		Entry("requests then limits", []string{"spec.main.requests", "spec.main.limits"}),
		Entry("limits then requests", []string{"spec.main.limits", "spec.main.requests"}),
	)

	It("does not claim Git projection when marking catalog status unavailable", func() {
		model := validOSACModelForTest()
		model.SetStatus(publicv1.ModelStatus_builder{
			State:      publicv1.ModelState_MODEL_STATE_READY,
			Conditions: modelcatalog.ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY, "Ready", ""),
		}.Build())
		markModelCatalogStatusUnavailable(model)
		Expect(model.GetStatus().GetState()).To(Equal(publicv1.ModelState_MODEL_STATE_UNSPECIFIED))
		progressing := modelcatalog.ModelConditionTrue(model.GetStatus().GetConditions())
		Expect(progressing.GetType()).To(Equal(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING))
		Expect(progressing.GetReason()).To(Equal("StatusUnavailable"))
		Expect(model.GetStatus().GetClusters()).To(BeEmpty())
	})

	DescribeTable("clears scaling and sets replicas in either mask order",
		func(paths []string) {
			src := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{Replicas: proto.Int32(3)}.Build()}.Build()
			dst := publicv1.Model_builder{Spec: publicv1.ModelSpec_builder{Scaling: &publicv1.ModelScaling{}}.Build()}.Build()
			Expect(modelcatalog.ApplyModelUpdate(dst, src, paths)).To(Succeed())
			Expect(dst.GetSpec().HasReplicas()).To(BeTrue())
			Expect(dst.GetSpec().GetReplicas()).To(BeNumerically("==", 3))
			Expect(dst.GetSpec().GetScaling()).To(BeNil())
		},
		func(paths []string) string { return strings.Join(paths, " then ") },
		Entry(nil, []string{"spec.replicas", "spec.scaling"}),
		Entry(nil, []string{"spec.scaling", "spec.replicas"}),
	)

	DescribeTable("parseModelListOrder",
		func(order string, wantDescending, wantErr bool) {
			descending, err := parseModelListOrder(order)
			if wantErr {
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				return
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(descending).To(Equal(wantDescending))
		},
		func(order string, _, _ bool) string { return fmt.Sprintf("order %q", order) },
		Entry(nil, "", false, false),
		Entry(nil, "id", false, false),
		Entry(nil, "id asc", false, false),
		Entry(nil, "metadata.name ASC", false, false),
		Entry(nil, "id desc", true, false),
		Entry(nil, "  metadata.name   desc ", true, false),
		Entry(nil, "-id", true, false),
		Entry(nil, "-metadata.name", true, false),
		Entry(nil, "spec.runtime", false, true),
		Entry(nil, "id sideways", false, true),
		Entry(nil, "-id desc", false, true),
		Entry(nil, "id desc extra", false, true),
	)

	Describe("resolvePlacement", func() {
		var server *PrivateModelsServer

		BeforeEach(func() {
			server = &PrivateModelsServer{workloadClusters: &placementWorkloadClustersServer{
				items: []*privatev1.WorkloadCluster{
					placementWorkloadClusterForServer("id-b", "site-b"),
					placementWorkloadClusterForServer("id-a", "site-a"),
					placementWorkloadClusterForServer("id-x1", "shared"),
					placementWorkloadClusterForServer("id-x2", "shared"),
				},
			}}
		})

		reference := func(id, name string) *privatev1.PlacementClusterReference {
			return privatev1.PlacementClusterReference_builder{Id: id, Name: name}.Build()
		}

		specWith := func(references ...*privatev1.PlacementClusterReference) *privatev1.ModelSpec {
			return privatev1.ModelSpec_builder{
				Placement: privatev1.ModelPlacement_builder{Clusters: references}.Build(),
			}.Build()
		}

		pairs := func(spec *privatev1.ModelSpec) []string {
			var result []string
			for _, cluster := range spec.GetPlacement().GetClusters() {
				result = append(result, cluster.GetId()+"/"+cluster.GetName())
			}
			return result
		}

		It("fills the missing id or name and sorts by name", func(ctx SpecContext) {
			spec := specWith(reference("", "site-b"), reference("id-a", ""))
			Expect(server.resolvePlacement(ctx, spec, nil)).To(Succeed())
			Expect(pairs(spec)).To(Equal([]string{"id-a/site-a", "id-b/site-b"}))
		})

		DescribeTable("rejects invalid references",
			func(ctx SpecContext, message string, references ...*privatev1.PlacementClusterReference) {
				err := server.resolvePlacement(ctx, specWith(references...), nil)
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring(message))
			},
			Entry("id and name of different clusters", "not currently an eligible", reference("id-a", "site-b")),
			Entry("unknown name", "not currently an eligible", reference("", "site-z")),
			Entry("ambiguous name", "specify its id", reference("", "shared")),
			Entry("duplicate", "appears more than once", reference("id-a", ""), reference("", "site-a")),
			Entry("empty reference", "must have an id or a name", reference("", "")),
		)

		It("resolves a shared name when the id is given", func(ctx SpecContext) {
			spec := specWith(reference("id-x2", "shared"))
			Expect(server.resolvePlacement(ctx, spec, nil)).To(Succeed())
			Expect(pairs(spec)).To(Equal([]string{"id-x2/shared"}))
		})

		It("keeps an existing reference that is no longer eligible", func(ctx SpecContext) {
			spec := specWith(reference("", "retired"), reference("", "site-a"))
			existing := []*privatev1.PlacementClusterReference{reference("id-r", "retired")}
			Expect(server.resolvePlacement(ctx, spec, existing)).To(Succeed())
			Expect(pairs(spec)).To(Equal([]string{"id-r/retired", "id-a/site-a"}))
		})
	})

	Describe("schema constraints", func() {
		scaling := func(minReplicas, maxReplicas int32, triggers int) *publicv1.ModelScaling {
			value := publicv1.ModelScaling_builder{
				MinReplicas: minReplicas, MaxReplicas: maxReplicas, Keda: true,
			}.Build()
			for range triggers {
				value.SetTriggers(append(value.GetTriggers(), publicv1.ModelKedaTrigger_builder{Type: "prometheus"}.Build()))
			}
			return value
		}

		DescribeTable("validates the spec",
			func(mutate func(*publicv1.ModelSpec), valid bool) {
				model := validOSACModelForTest()
				mutate(model.GetSpec())
				err := protovalidate.Validate(model)
				if valid {
					Expect(err).ToNot(HaveOccurred())
				} else {
					Expect(err).To(HaveOccurred())
				}
			},
			Entry("valid", func(*publicv1.ModelSpec) {}, true),
			Entry("zero replicas", func(spec *publicv1.ModelSpec) { spec.SetReplicas(0) }, true),
			Entry("99 replicas", func(spec *publicv1.ModelSpec) { spec.SetReplicas(99) }, true),
			Entry("100 replicas", func(spec *publicv1.ModelSpec) { spec.SetReplicas(100) }, false),
			Entry("negative replicas", func(spec *publicv1.ModelSpec) { spec.SetReplicas(-1) }, false),
			Entry("valid scaling", func(spec *publicv1.ModelSpec) { spec.SetScaling(scaling(0, 3, 1)) }, true),
			Entry("zero max_replicas", func(spec *publicv1.ModelSpec) { spec.SetScaling(scaling(0, 0, 1)) }, false),
			Entry("min above max", func(spec *publicv1.ModelSpec) { spec.SetScaling(scaling(4, 3, 1)) }, false),
			Entry("no triggers", func(spec *publicv1.ModelSpec) { spec.SetScaling(scaling(0, 3, 0)) }, false),
			Entry("placement reference without id or name", func(spec *publicv1.ModelSpec) {
				spec.GetPlacement().SetClusters([]*publicv1.PlacementClusterReference{
					publicv1.PlacementClusterReference_builder{}.Build(),
				})
			}, false),
		)
	})
})
