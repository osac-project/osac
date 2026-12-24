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

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type fakeQuotaLimitsClient struct {
	publicv1.QuotaLimitsClient

	allLimits        []*publicv1.QuotaLimit
	pageSize         int32
	requestedOffsets []int32
}

func (f *fakeQuotaLimitsClient) List(
	_ context.Context,
	req *publicv1.QuotaLimitsListRequest,
	_ ...grpc.CallOption,
) (*publicv1.QuotaLimitsListResponse, error) {
	offset := req.GetOffset()
	f.requestedOffsets = append(f.requestedOffsets, offset)

	total := int32(len(f.allLimits))
	end := min(offset+f.pageSize, total)
	page := f.allLimits[offset:end]
	return publicv1.QuotaLimitsListResponse_builder{
		Size:  int32(len(page)),
		Total: total,
		Items: page,
	}.Build(), nil
}

func formatQuotaLimitTable(limits []*publicv1.QuotaLimit) string {
	buffer := &bytes.Buffer{}
	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(buffer).
		Build()
	Expect(err).ToNot(HaveOccurred())
	Expect(renderQuotaLimitTable(console, limits)).To(Succeed())
	return buffer.String()
}

func makeQuotaLimits(n int) []*publicv1.QuotaLimit {
	limits := make([]*publicv1.QuotaLimit, n)
	for i := range limits {
		limits[i] = publicv1.QuotaLimit_builder{
			Id: fmt.Sprintf("limit-%03d", i),
			Metadata: publicv1.Metadata_builder{
				Name:    "compute-vcpus",
				Tenant:  "my-tenant",
				Project: "",
			}.Build(),
			Spec: publicv1.QuotaLimitSpec_builder{
				Dimension: "compute.vcpus",
				Value:     proto.Int64(int64(10 + i)),
				Scope:     publicv1.QuotaScope_QUOTA_SCOPE_TENANT.Enum(),
			}.Build(),
		}.Build()
	}
	return limits
}

var _ = Describe("quota limits list", func() {
	Context("command structure", func() {
		It("should create the limits list command", func() {
			cmd := limitsListCmd()
			Expect(cmd).NotTo(BeNil())
			Expect(cmd.Use).To(Equal("list"))
		})

		It("should nest list under limits", func() {
			parent := limitsCmd()
			var names []string
			for _, sub := range parent.Commands() {
				names = append(names, sub.Name())
			}
			Expect(names).To(ContainElement("list"))
		})
	})

	Context("listAllQuotaLimits pagination", func() {
		It("should collect all items across multiple pages", func() {
			allLimits := makeQuotaLimits(120)
			fake := &fakeQuotaLimitsClient{allLimits: allLimits, pageSize: 50}

			result, err := listAllQuotaLimits(context.Background(), fake, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(HaveLen(120))
			Expect(fake.requestedOffsets).To(Equal([]int32{0, 50, 100}))
		})
	})

	Context("renderQuotaLimitTable", func() {
		It("should render dimension, limit, scope, and project columns", func() {
			limit := publicv1.QuotaLimit_builder{
				Id: "abc",
				Metadata: publicv1.Metadata_builder{
					Project: "team-a",
				}.Build(),
				Spec: publicv1.QuotaLimitSpec_builder{
					Dimension: "storage.gib",
					Value:     proto.Int64(100),
					Scope:     publicv1.QuotaScope_QUOTA_SCOPE_PROJECT.Enum(),
				}.Build(),
			}.Build()

			output := formatQuotaLimitTable([]*publicv1.QuotaLimit{limit})
			Expect(output).To(ContainSubstring("DIMENSION"))
			Expect(output).To(ContainSubstring("storage.gib"))
			Expect(output).To(ContainSubstring("100"))
			Expect(output).To(ContainSubstring("PROJECT"))
			Expect(output).To(ContainSubstring("team-a"))
		})
	})
})
