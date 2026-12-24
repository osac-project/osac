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
	"fmt"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type fakeQuotaDefaultLimitsClient struct {
	publicv1.QuotaDefaultLimitsClient

	allLimits        []*publicv1.QuotaDefaultLimit
	pageSize         int32
	requestedOffsets []int32
}

func (f *fakeQuotaDefaultLimitsClient) List(
	_ context.Context,
	req *publicv1.QuotaDefaultLimitsListRequest,
	_ ...grpc.CallOption,
) (*publicv1.QuotaDefaultLimitsListResponse, error) {
	offset := req.GetOffset()
	f.requestedOffsets = append(f.requestedOffsets, offset)

	total := int32(len(f.allLimits))
	end := min(offset+f.pageSize, total)
	page := f.allLimits[offset:end]
	return publicv1.QuotaDefaultLimitsListResponse_builder{
		Size:  int32(len(page)),
		Total: total,
		Items: page,
	}.Build(), nil
}

func formatQuotaDefaultLimitTable(limits []*publicv1.QuotaDefaultLimit) string {
	buffer := &bytes.Buffer{}
	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(buffer).
		Build()
	Expect(err).ToNot(HaveOccurred())
	Expect(renderQuotaDefaultLimitTable(console, limits)).To(Succeed())
	return buffer.String()
}

var _ = Describe("quota defaults list", func() {
	Context("command structure", func() {
		It("should nest list under defaults", func() {
			parent := defaultsCmd()
			var names []string
			for _, sub := range parent.Commands() {
				names = append(names, sub.Name())
			}
			Expect(names).To(ContainElement("list"))
		})
	})

	Context("listAllQuotaDefaultLimits pagination", func() {
		It("should collect all items across multiple pages", func() {
			allLimits := make([]*publicv1.QuotaDefaultLimit, 75)
			for i := range allLimits {
				allLimits[i] = publicv1.QuotaDefaultLimit_builder{
					Id: fmt.Sprintf("default-%03d", i),
					Metadata: publicv1.Metadata_builder{
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: publicv1.QuotaDefaultLimitSpec_builder{
						Dimension: "compute.vcpus",
						Value:     proto.Int64(6),
					}.Build(),
				}.Build()
			}
			fake := &fakeQuotaDefaultLimitsClient{allLimits: allLimits, pageSize: 30}

			result, err := listAllQuotaDefaultLimits(context.Background(), fake, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(HaveLen(75))
			Expect(fake.requestedOffsets).To(Equal([]int32{0, 30, 60}))
		})
	})

	Context("renderQuotaDefaultLimitTable", func() {
		It("should render dimension and default limit columns", func() {
			limit := publicv1.QuotaDefaultLimit_builder{
				Id: "abc",
				Spec: publicv1.QuotaDefaultLimitSpec_builder{
					Dimension: "compute.vcpus",
					Value:     proto.Int64(6),
				}.Build(),
			}.Build()

			output := formatQuotaDefaultLimitTable([]*publicv1.QuotaDefaultLimit{limit})
			Expect(output).To(ContainSubstring("DIMENSION"))
			Expect(output).To(ContainSubstring("compute.vcpus"))
			Expect(output).To(ContainSubstring("6"))
		})
	})
})
