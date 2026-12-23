/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public versions server", func() {
	var server *VersionsServer

	BeforeEach(func() {
		var err error
		server, err = NewVersionsServer().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	It("returns the built-in API contract", func() {
		got, err := server.Get(context.Background(), &publicv1.VersionsGetRequest{Id: "api"})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetId()).To(Equal("api"))
		Expect(got.GetObject().GetStatus().GetApiVersion()).To(Equal("v1"))
	})

	It("restricts List to the built-in API object", func() {
		filter := "this.id == 'component'"
		list, err := server.List(context.Background(), publicv1.VersionsListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(list.GetTotal()).To(Equal(int32(0)))
		Expect(list.GetItems()).To(BeEmpty())
	})

	It("honors pagination", func() {
		limit := int32(0)
		list, err := server.List(context.Background(), publicv1.VersionsListRequest_builder{
			Limit: &limit,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(list.GetTotal()).To(Equal(int32(1)))
		Expect(list.GetSize()).To(Equal(int32(0)))
		Expect(list.GetItems()).To(BeEmpty())

		offset := int32(1)
		list, err = server.List(context.Background(), publicv1.VersionsListRequest_builder{
			Offset: &offset,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(list.GetTotal()).To(Equal(int32(1)))
		Expect(list.GetSize()).To(Equal(int32(0)))
		Expect(list.GetItems()).To(BeEmpty())
	})

	It("does not expose component registrations", func() {
		_, err := server.Get(context.Background(), &publicv1.VersionsGetRequest{Id: "component"})
		Expect(status.Code(err)).To(Equal(codes.NotFound))
	})
})

var _ = Describe("Public versions service descriptor", func() {
	It("omits mutations", func() {
		methods := publicv1.Versions_ServiceDesc.Methods
		Expect(methods).To(HaveLen(2))
		for _, method := range methods {
			Expect(method.MethodName).To(BeElementOf("Get", "List"))
		}
	})
})

var _ = Describe("Private versions server", func() {
	It("honors pagination", func() {
		server, err := NewPrivateVersionsServer().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		limit := int32(0)
		list, err := server.List(context.Background(), privatev1.VersionsListRequest_builder{
			Limit: &limit,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(list.GetTotal()).To(Equal(int32(1)))
		Expect(list.GetSize()).To(Equal(int32(0)))
		Expect(list.GetItems()).To(BeEmpty())
	})
})
