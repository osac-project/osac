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

type fakeQuotaLimitRequestsClient struct {
	publicv1.QuotaLimitRequestsClient

	allRequests      []*publicv1.QuotaLimitRequest
	pageSize         int32
	requestedOffsets []int32
}

func (f *fakeQuotaLimitRequestsClient) List(
	_ context.Context,
	req *publicv1.QuotaLimitRequestsListRequest,
	_ ...grpc.CallOption,
) (*publicv1.QuotaLimitRequestsListResponse, error) {
	offset := req.GetOffset()
	f.requestedOffsets = append(f.requestedOffsets, offset)

	total := int32(len(f.allRequests))
	end := min(offset+f.pageSize, total)
	page := f.allRequests[offset:end]
	return publicv1.QuotaLimitRequestsListResponse_builder{
		Size:  int32(len(page)),
		Total: total,
		Items: page,
	}.Build(), nil
}

func formatQuotaLimitRequestTable(requests []*publicv1.QuotaLimitRequest) string {
	buffer := &bytes.Buffer{}
	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(buffer).
		Build()
	Expect(err).ToNot(HaveOccurred())
	Expect(renderQuotaLimitRequestTable(console, requests)).To(Succeed())
	return buffer.String()
}

var _ = Describe("quota requests list", func() {
	Context("command structure", func() {
		It("should nest list under requests", func() {
			parent := requestsCmd()
			var names []string
			for _, sub := range parent.Commands() {
				names = append(names, sub.Name())
			}
			Expect(names).To(ContainElement("list"))
		})
	})

	Context("listAllQuotaLimitRequests pagination", func() {
		It("should collect all items across multiple pages", func() {
			allRequests := make([]*publicv1.QuotaLimitRequest, 55)
			for i := range allRequests {
				allRequests[i] = publicv1.QuotaLimitRequest_builder{
					Id: "id",
					Spec: publicv1.QuotaLimitRequestSpec_builder{
						Dimension:      "compute.vcpus",
						RequestedValue: proto.Int64(20),
					}.Build(),
				}.Build()
			}
			fake := &fakeQuotaLimitRequestsClient{allRequests: allRequests, pageSize: 20}

			result, err := listAllQuotaLimitRequests(context.Background(), fake, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(HaveLen(55))
			Expect(fake.requestedOffsets).To(Equal([]int32{0, 20, 40}))
		})
	})

	Context("renderQuotaLimitRequestTable", func() {
		It("should render dimension, requested value, and state columns", func() {
			request := publicv1.QuotaLimitRequest_builder{
				Id: "abc",
				Spec: publicv1.QuotaLimitRequestSpec_builder{
					Dimension:      "compute.vcpus",
					RequestedValue: proto.Int64(20),
				}.Build(),
				Status: publicv1.QuotaLimitRequestStatus_builder{
					State: publicv1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_PENDING,
				}.Build(),
			}.Build()

			output := formatQuotaLimitRequestTable([]*publicv1.QuotaLimitRequest{request})
			Expect(output).To(ContainSubstring("REQUESTED"))
			Expect(output).To(ContainSubstring("compute.vcpus"))
			Expect(output).To(ContainSubstring("20"))
			Expect(output).To(ContainSubstring("PENDING"))
		})
	})
})
