/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func newLifecycleTemplate(id string) *privatev1.BareMetalInstanceTemplate {
	return privatev1.BareMetalInstanceTemplate_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Name: id}.Build(),
	}.Build()
}

func newLifecycleServer() *GenericServer[*privatev1.BareMetalInstanceTemplate] {
	server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
		SetLogger(logger).
		SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
		SetAttributionLogic(attribution).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return server
}

func lifecycleCreate(server *GenericServer[*privatev1.BareMetalInstanceTemplate], id string) {
	response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
	err := server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
		Object: newLifecycleTemplate(id),
	}.Build(), &response)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}

func lifecycleListTotal(server *GenericServer[*privatev1.BareMetalInstanceTemplate]) int32 {
	response := &privatev1.BareMetalInstanceTemplatesListResponse{}
	err := server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &response)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return response.GetTotal()
}

var _ = Describe("Generic server lifecycle hooks", func() {
	var server *GenericServer[*privatev1.BareMetalInstanceTemplate]

	BeforeEach(func() {
		server = newLifecycleServer()
	})

	It("runs an after-create hook after persisting the object", func() {
		var seenID string
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err := server.CreateWithAfterCreate(
			ctx,
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: newLifecycleTemplate("after-create-success"),
			}.Build(),
			&response,
			nil,
			func(_ context.Context, created *privatev1.BareMetalInstanceTemplate) error {
				seenID = created.GetId()
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(seenID).To(Equal("after-create-success"))
		Expect(lifecycleListTotal(server)).To(Equal(int32(1)))
	})

	It("rolls back a create when the after-create hook fails", func() {
		err := suiteTx.Savepoint(ctx, func(savepointCtx context.Context) error {
			response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
			return server.CreateWithAfterCreate(
				savepointCtx,
				privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
					Object: newLifecycleTemplate("after-create-failure"),
				}.Build(),
				&response,
				nil,
				func(context.Context, *privatev1.BareMetalInstanceTemplate) error {
					return status.Error(codes.Internal, "after-create failed")
				},
			)
		})
		Expect(status.Code(err)).To(Equal(codes.Internal))
		Expect(lifecycleListTotal(server)).To(Equal(int32(0)))
	})

	It("runs before-delete and after-delete hooks around deletion", func() {
		lifecycleCreate(server, "delete-hooks-success")

		var order []string
		response := &privatev1.BareMetalInstanceTemplatesDeleteResponse{}
		err := server.DeleteWithHooks(
			ctx,
			privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{Id: "delete-hooks-success"}.Build(),
			&response,
			func(_ context.Context, current *privatev1.BareMetalInstanceTemplate) error {
				order = append(order, "before:"+current.GetId())
				return nil
			},
			func(_ context.Context, deleted *privatev1.BareMetalInstanceTemplate) error {
				order = append(order, "after:"+deleted.GetId())
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(order).To(Equal([]string{"before:delete-hooks-success", "after:delete-hooks-success"}))
		Expect(lifecycleListTotal(server)).To(Equal(int32(0)))
	})

	It("rolls back deletion when the after-delete hook fails", func() {
		lifecycleCreate(server, "delete-hooks-failure")

		err := suiteTx.Savepoint(ctx, func(savepointCtx context.Context) error {
			response := &privatev1.BareMetalInstanceTemplatesDeleteResponse{}
			return server.DeleteWithHooks(
				savepointCtx,
				privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{Id: "delete-hooks-failure"}.Build(),
				&response,
				func(context.Context, *privatev1.BareMetalInstanceTemplate) error { return nil },
				func(context.Context, *privatev1.BareMetalInstanceTemplate) error {
					return status.Error(codes.Internal, "after-delete failed")
				},
			)
		})
		Expect(status.Code(err)).To(Equal(codes.Internal))
		Expect(lifecycleListTotal(server)).To(Equal(int32(1)))
	})

	It("passes lightweight keys to the post-list filter", func() {
		for _, id := range []string{"key-filter-a", "key-filter-b", "key-filter-c"} {
			lifecycleCreate(server, id)
		}

		request := privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build()
		response := &privatev1.BareMetalInstanceTemplatesListResponse{}
		var seen []string
		err := server.ListWithPostFilter(ctx, request, &response, func(
			_ context.Context, keys []dao.ListKey,
		) ([]string, error) {
			seen = make([]string, 0, len(keys))
			for _, key := range keys {
				seen = append(seen, key.GetID())
				if len(key.GetData()) == 0 {
					return nil, status.Error(codes.Internal, "key data is mandatory")
				}
			}
			return seen, nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(seen).To(Equal([]string{"key-filter-a", "key-filter-b", "key-filter-c"}))
		Expect(response.GetTotal()).To(Equal(int32(3)))
		Expect(response.GetItems()).To(HaveLen(3))
	})

	It("filters every candidate page before paginating the visible result", func() {
		for i := 0; i < 101; i++ {
			lifecycleCreate(server, fmt.Sprintf("multi-page-%03d", i))
		}

		request := privatev1.BareMetalInstanceTemplatesListRequest_builder{
			Filter: proto.String("this.id.startsWith('multi-page-')"),
			Offset: proto.Int32(99),
			Limit:  proto.Int32(2),
		}.Build()
		response := &privatev1.BareMetalInstanceTemplatesListResponse{}
		var candidateCount int
		err := server.ListWithPostFilter(ctx, request, &response, func(
			_ context.Context, keys []dao.ListKey,
		) ([]string, error) {
			candidateCount = len(keys)
			visible := make([]string, 0, len(keys))
			for _, key := range keys {
				visible = append(visible, key.GetID())
			}
			return visible, nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(candidateCount).To(Equal(101))
		Expect(response.GetTotal()).To(Equal(int32(101)))
		Expect(response.GetSize()).To(Equal(int32(2)))
		Expect(response.GetItems()).To(HaveLen(2))
		Expect(response.GetItems()[0].GetId()).To(Equal("multi-page-099"))
		Expect(response.GetItems()[1].GetId()).To(Equal("multi-page-100"))
	})

	It("filters a list before applying offset and limit", func() {
		for _, id := range []string{"filtered-list-a", "filtered-list-b", "filtered-list-c"} {
			lifecycleCreate(server, id)
		}

		request := privatev1.BareMetalInstanceTemplatesListRequest_builder{
			Offset: proto.Int32(1),
			Limit:  proto.Int32(1),
		}.Build()
		response := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err := server.ListWithPostFilter(ctx, request, &response, func(
			_ context.Context, keys []dao.ListKey,
		) ([]string, error) {
			visible := make([]string, 0, len(keys))
			for _, key := range keys {
				if key.GetID() != "filtered-list-a" {
					visible = append(visible, key.GetID())
				}
			}
			return visible, nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetTotal()).To(Equal(int32(2)))
		Expect(response.GetSize()).To(Equal(int32(1)))
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(response.GetItems()[0].GetId()).To(Equal("filtered-list-c"))

		countRequest := privatev1.BareMetalInstanceTemplatesListRequest_builder{
			Limit: proto.Int32(0),
		}.Build()
		countResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.ListWithPostFilter(ctx, countRequest, &countResponse, func(
			_ context.Context, keys []dao.ListKey,
		) ([]string, error) {
			visible := make([]string, 0, len(keys))
			for _, key := range keys {
				visible = append(visible, key.GetID())
			}
			return visible, nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(countResponse.GetTotal()).To(Equal(int32(3)))
		Expect(countResponse.GetSize()).To(Equal(int32(0)))
		Expect(countResponse.GetItems()).To(BeEmpty())

	})
})
