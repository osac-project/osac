/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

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

var _ = Describe("Model commands", func() {
	DescribeTable(
		"registers model operations",
		func(command *cobra.Command, expected string) {
			Expect(command.Name()).To(Equal(expected))
		},
		Entry("list", ListCmd(), "models"),
		Entry("get", GetCmd(), "model"),
		Entry("create", CreateCmd(), "model"),
		Entry("edit", EditCmd(), "model"),
		Entry("delete", DeleteCmd(), "model"),
		Entry("placement clusters", PlacementClustersCmd(), "model-placement-clusters"),
	)

	It("renders the model list", func() {
		model := publicv1.Model_builder{
			Id: "granite-3b",
			Metadata: publicv1.Metadata_builder{
				Name: "granite-3b",
			}.Build(),
			Spec: publicv1.ModelSpec_builder{
				Model:    publicv1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b"}.Build(),
				BaseRefs: []string{"vllm-cuda"},
				Placement: publicv1.ModelPlacement_builder{Clusters: []*publicv1.PlacementClusterReference{
					publicv1.PlacementClusterReference_builder{Id: "id-a", Name: "site-a"}.Build(),
					publicv1.PlacementClusterReference_builder{Id: "id-b", Name: "site-b"}.Build(),
				}}.Build(),
			}.Build(),
			Status: publicv1.ModelStatus_builder{
				Conditions: []*publicv1.ModelCondition{
					publicv1.ModelCondition_builder{
						Type:   publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING,
						Status: publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
					}.Build(),
					publicv1.ModelCondition_builder{
						Type:   publicv1.ModelConditionType_MODEL_CONDITION_TYPE_READY,
						Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
					}.Build(),
				},
			}.Build(),
		}.Build()

		var output strings.Builder
		Expect(renderList(&output, []*publicv1.Model{model})).To(Succeed())
		normalized := strings.Join(strings.Fields(output.String()), " ")
		Expect(normalized).To(ContainSubstring("ID NAME STATUS INFERENCE CLUSTERS SOURCE"))
		Expect(normalized).To(ContainSubstring(
			"granite-3b granite-3b READY site-a,site-b hf://ibm-granite/granite-3b",
		))
	})

	It("edit accepts server supported mask paths", func() {
		filename := filepath.Join(GinkgoT().TempDir(), "model.json")
		Expect(os.WriteFile(filename, []byte(`{"id":"granite-3b"}`), 0o600)).To(Succeed())

		cmd := EditCmd()
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		cmd.SetContext(config.SettingsIntoContext(context.Background(), &config.Settings{}))
		cmd.SetArgs([]string{"-f", filename, "--update-mask", " object.spec.replicas, metadata.labels.team "})

		// Reaching connection setup means both API mask paths were accepted:
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("there is no configuration"))
	})

	DescribeTable(
		"finishing the connection preserves the command error",
		func(initial error) {
			closeErr := errors.New("close failed")
			result := initial
			finishConnection(func() error { return closeErr }, &result)
			Expect(errors.Is(result, closeErr)).To(BeTrue(), "result = %v, want close error", result)
			if initial != nil {
				Expect(errors.Is(result, initial)).To(BeTrue(), "result = %v, want original command error", result)
			}
		},
		Entry("successful command", nil),
		Entry("failed command", errors.New("update failed")),
	)

	It("lists placement cluster names reading every page and returns unique sorted names", func() {
		client := &pagedPlacementClustersClient{
			names: []string{"shared", "alpha", "shared", "beta", "alpha"},
			pages: 2,
		}
		names, err := listPlacementClusterNames(context.Background(), client)
		Expect(err).ToNot(HaveOccurred())
		Expect(names).To(Equal([]string{"alpha", "beta", "shared"}))
		Expect(client.offsets).To(Equal([]int32{0, 2, 4}))
	})
})
