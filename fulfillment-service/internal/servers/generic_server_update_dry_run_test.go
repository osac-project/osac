/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcmetadata "google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Generic server update dry run", func() {
	var (
		server  *GenericServer[*privatev1.BareMetalInstanceTemplate]
		created *privatev1.BareMetalInstanceTemplate
	)

	countChanges := func() int {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		var count int
		err = tx.QueryRow(ctx, `select count(*) from changes`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		return count
	}

	readStored := func() *privatev1.BareMetalInstanceTemplate {
		var response *privatev1.BareMetalInstanceTemplatesGetResponse
		err := server.Get(ctx, &privatev1.BareMetalInstanceTemplatesGetRequest{Id: created.GetId()}, &response)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	BeforeEach(func() {
		var err error
		server, err = NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		var response *privatev1.BareMetalInstanceTemplatesCreateResponse
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "update_preview_template",
				Metadata: privatev1.Metadata_builder{
					Name:   "update-preview-template",
					Labels: map[string]string{"environment": "original"},
				}.Build(),
				Description: "original description",
			}.Build(),
		}.Build(), &response)
		Expect(err).ToNot(HaveOccurred())
		created = response.GetObject()
	})

	DescribeTable("returns a preview without persisting the candidate",
		func(mask *fieldmaskpb.FieldMask, description, environment string) {
			before := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
			changes := countChanges()
			object := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
			object.SetDescription("preview description")
			object.GetMetadata().SetLabels(map[string]string{"environment": "preview"})
			request := privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: object, UpdateMask: mask,
			}.Build()
			requestBefore := proto.Clone(request)
			var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
			err := server.Update(dryRunCtx(), request, &response)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetDescription()).To(Equal(description))
			Expect(response.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{"environment": environment}))
			Expect(response.GetObject().GetMetadata().GetVersion()).To(Equal(before.GetMetadata().GetVersion()))
			Expect(proto.Equal(readStored(), before)).To(BeTrue(), "a preview must leave the stored object unchanged")
			Expect(countChanges()).To(Equal(changes), "a preview must not enqueue mutation events")
			Expect(proto.Equal(request, requestBefore)).To(BeTrue(), "preparing a preview must not modify the request")
		},
		Entry("with a field mask", &fieldmaskpb.FieldMask{Paths: []string{"description"}}, "preview description", "original"),
		Entry("without a field mask", (*fieldmaskpb.FieldMask)(nil), "preview description", "preview"),
		Entry("with an explicitly empty mask", &fieldmaskpb.FieldMask{}, "original description", "original"),
	)

	It("returns stored server-owned metadata for a maskless private preview", func() {
		object := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
		object.SetDescription("preview description")
		object.GetMetadata().SetVersion(created.GetMetadata().GetVersion() + 100)
		object.GetMetadata().SetCreator("submitted-creator")
		object.GetMetadata().SetCreationTimestamp(timestamppb.New(time.Unix(1, 0)))
		object.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Unix(2, 0)))
		var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
		err := server.Update(dryRunCtx(), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: object,
		}.Build(), &response)
		Expect(err).ToNot(HaveOccurred())
		metadata := response.GetObject().GetMetadata()
		Expect(metadata.GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
		Expect(metadata.GetCreator()).To(Equal(created.GetMetadata().GetCreator()))
		Expect(proto.Equal(metadata.GetCreationTimestamp(), created.GetMetadata().GetCreationTimestamp())).To(BeTrue())
		Expect(metadata.HasDeletionTimestamp()).To(BeFalse())
		Expect(proto.Equal(readStored(), created)).To(BeTrue())
	})

	It("returns the validated callback result without persisting it", func() {
		changes := countChanges()
		var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
		err := server.UpdateWithCandidatePreparation(dryRunCtx(), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object:     proto.Clone(created).(*privatev1.BareMetalInstanceTemplate),
			UpdateMask: &fieldmaskpb.FieldMask{},
		}.Build(), &response, func(_ context.Context, current, candidate *privatev1.BareMetalInstanceTemplate) error {
			Expect(current.GetDescription()).To(Equal("original description"))
			candidate.SetDescription("prepared preview")
			return nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetObject().GetDescription()).To(Equal("prepared preview"))
		Expect(proto.Equal(readStored(), created)).To(BeTrue())
		Expect(countChanges()).To(Equal(changes))
	})

	It("validates the prepared preview before returning it", func() {
		var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
		err := server.UpdateWithCandidatePreparation(dryRunCtx(), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object:     proto.Clone(created).(*privatev1.BareMetalInstanceTemplate),
			UpdateMask: &fieldmaskpb.FieldMask{},
		}.Build(), &response, func(_ context.Context, _, candidate *privatev1.BareMetalInstanceTemplate) error {
			candidate.GetMetadata().SetLabels(map[string]string{"!!!invalid": "value"})
			return nil
		})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(response).To(BeNil())
	})

	It("rejects stale optimistic locking during a preview", func() {
		object := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
		object.GetMetadata().SetVersion(created.GetMetadata().GetVersion() + 1)
		var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
		err := server.Update(dryRunCtx(), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: object, Lock: true, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"description"}},
		}.Build(), &response)
		Expect(status.Code(err)).To(Equal(codes.Aborted))
		Expect(response).To(BeNil())
		Expect(proto.Equal(readStored(), created)).To(BeTrue())
	})

	DescribeTable("persists a real update",
		func(headerValue string) {
			updateCtx := ctx
			if headerValue != "" {
				updateCtx = grpcmetadata.NewIncomingContext(ctx, grpcmetadata.Pairs(DryRunMetadataKey, headerValue))
			}
			object := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
			object.SetDescription("persisted description")
			changes := countChanges()
			var response *privatev1.BareMetalInstanceTemplatesUpdateResponse
			err := server.Update(updateCtx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: object, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"description"}},
			}.Build(), &response)
			Expect(err).ToNot(HaveOccurred())
			Expect(readStored().GetDescription()).To(Equal("persisted description"))
			Expect(response.GetObject().GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion() + 1))
			Expect(countChanges()).To(BeNumerically(">", changes))
		},
		Entry("without the header", ""),
		Entry("with the header set to false", "false"),
	)
})
