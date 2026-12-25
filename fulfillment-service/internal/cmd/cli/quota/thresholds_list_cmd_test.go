/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package quota

import (
	"bytes"
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type fakeQuotaThresholdsClient struct {
	publicv1.QuotaThresholdsClient

	allThresholds    []*publicv1.QuotaThreshold
	pageSize         int32
	requestedOffsets []int32
}

func (f *fakeQuotaThresholdsClient) List(
	_ context.Context,
	req *publicv1.QuotaThresholdsListRequest,
	_ ...grpc.CallOption,
) (*publicv1.QuotaThresholdsListResponse, error) {
	offset := req.GetOffset()
	f.requestedOffsets = append(f.requestedOffsets, offset)

	total := int32(len(f.allThresholds))
	end := min(offset+f.pageSize, total)
	page := f.allThresholds[offset:end]
	return publicv1.QuotaThresholdsListResponse_builder{
		Size:  int32(len(page)),
		Total: total,
		Items: page,
	}.Build(), nil
}

func formatQuotaThresholdTable(thresholds []*publicv1.QuotaThreshold) string {
	buffer := &bytes.Buffer{}
	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(buffer).
		Build()
	Expect(err).ToNot(HaveOccurred())
	Expect(renderQuotaThresholdTable(console, thresholds)).To(Succeed())
	return buffer.String()
}

var _ = Describe("quota thresholds list", func() {
	Context("command structure", func() {
		It("should nest list under thresholds", func() {
			parent := thresholdsCmd()
			var names []string
			for _, sub := range parent.Commands() {
				names = append(names, sub.Name())
			}
			Expect(names).To(ContainElement("list"))
		})
	})

	Context("listAllQuotaThresholds pagination", func() {
		It("should collect all items across multiple pages", func() {
			allThresholds := make([]*publicv1.QuotaThreshold, 60)
			for i := range allThresholds {
				allThresholds[i] = publicv1.QuotaThreshold_builder{
					Id: "id",
					Spec: publicv1.QuotaThresholdSpec_builder{
						Dimension: "compute.vcpus",
						Percent:   proto.Int32(80),
						Scope:     publicv1.QuotaScope_QUOTA_SCOPE_TENANT.Enum(),
					}.Build(),
				}.Build()
			}
			fake := &fakeQuotaThresholdsClient{allThresholds: allThresholds, pageSize: 25}

			result, err := listAllQuotaThresholds(context.Background(), fake, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(HaveLen(60))
			Expect(fake.requestedOffsets).To(Equal([]int32{0, 25, 50}))
		})
	})

	Context("renderQuotaThresholdTable", func() {
		It("should render dimension, percent, scope, and project columns", func() {
			threshold := publicv1.QuotaThreshold_builder{
				Id: "abc",
				Metadata: publicv1.Metadata_builder{
					Project: "team-a",
				}.Build(),
				Spec: publicv1.QuotaThresholdSpec_builder{
					Dimension: "compute.vcpus",
					Percent:   proto.Int32(90),
					Scope:     publicv1.QuotaScope_QUOTA_SCOPE_PROJECT.Enum(),
				}.Build(),
			}.Build()

			output := formatQuotaThresholdTable([]*publicv1.QuotaThreshold{threshold})
			Expect(output).To(ContainSubstring("PERCENT"))
			Expect(output).To(ContainSubstring("compute.vcpus"))
			Expect(output).To(ContainSubstring("90"))
			Expect(output).To(ContainSubstring("team-a"))
		})
	})
})
