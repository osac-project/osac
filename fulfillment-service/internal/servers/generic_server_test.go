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
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	grpcmetadata "google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Generic server", func() {
	It("treats absent and empty metadata descriptions as different", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		absent := privatev1.Metadata_builder{}.Build().ProtoReflect()
		empty := privatev1.Metadata_builder{Description: proto.String("")}.Build().ProtoReflect()
		Expect(server.equivalentMetadata(absent, empty)).To(BeFalse())
		Expect(server.equivalentMetadata(empty, absent)).To(BeFalse())
	})

	It("applies key-level metadata label updates without replacing the map", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "metadata_label_key_update",
				Metadata: privatev1.Metadata_builder{
					Name: "metadata-label-key-update",
					Labels: map[string]string{
						"keep":    "original",
						"replace": "original",
					},
				}.Build(),
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: created.GetId(),
				Metadata: privatev1.Metadata_builder{
					Name: created.GetMetadata().GetName(),
					Labels: map[string]string{
						"replace": "updated",
						"added":   "new",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"metadata.labels.replace",
				"metadata.labels.added",
			}},
		}.Build(), &updateResponse)
		Expect(err).ToNot(HaveOccurred())
		labels := updateResponse.GetObject().GetMetadata().GetLabels()
		Expect(labels).To(HaveKeyWithValue("keep", "original"))
		Expect(labels).To(HaveKeyWithValue("replace", "updated"))
		Expect(labels).To(HaveKeyWithValue("added", "new"))
	})

	It("deletes only the selected metadata label key", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "metadata_label_key_deletion",
				Metadata: privatev1.Metadata_builder{
					Name: "metadata-label-key-deletion",
					Labels: map[string]string{
						"keep":   "original",
						"remove": "original",
					},
				}.Build(),
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: created.GetId(),
				Metadata: privatev1.Metadata_builder{
					Name:   created.GetMetadata().GetName(),
					Labels: map[string]string{"keep": "original"},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"metadata.labels.remove",
			}},
		}.Build(), &updateResponse)
		Expect(err).ToNot(HaveOccurred())
		labels := updateResponse.GetObject().GetMetadata().GetLabels()
		Expect(labels).To(HaveKeyWithValue("keep", "original"))
		Expect(labels).ToNot(HaveKey("remove"))
	})

	It("keeps metadata description read-only on API requests", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		apiContexts := []struct {
			name string
			ctx  context.Context
		}{
			{name: "private", ctx: ctx},
			{name: "public", ctx: withPublicAPIView(ctx)},
		}

		for _, apiContext := range apiContexts {
			By(apiContext.name + " create")
			createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
			err = server.Create(apiContext.ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: "metadata_description_" + apiContext.name,
					Metadata: privatev1.Metadata_builder{
						Name:        "metadata-description-" + apiContext.name,
						Description: proto.String("client-document-id"),
					}.Build(),
				}.Build(),
			}.Build(), &createResponse)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(metadataDescriptionReadOnlyError))
		}

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:       "metadata_description_storage",
				Metadata: privatev1.Metadata_builder{Name: "metadata-description-storage"}.Build(),
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		metadataDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		seeded := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
		seeded.GetMetadata().SetDescription("document-id")
		_, err = metadataDAO.Update().SetObject(seeded).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		for _, apiContext := range apiContexts {
			By(apiContext.name + " update with a supplied value")
			updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
			err = server.Update(apiContext.ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:        created.GetMetadata().GetName(),
						Description: proto.String("client-document-id"),
					}.Build(),
				}.Build(),
			}.Build(), &updateResponse)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(metadataDescriptionReadOnlyError))

			By(apiContext.name + " update with an explicit mask")
			maskResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
			err = server.Update(apiContext.ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name: created.GetMetadata().GetName(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.description"}},
			}.Build(), &maskResponse)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("metadata.description is read-only"))

			By(apiContext.name + " labels-only update ignores the supplied description")
			labelsResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
			err = server.Update(apiContext.ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:        created.GetMetadata().GetName(),
						Description: proto.String("client-document-id"),
						Labels:      map[string]string{"ordinary": apiContext.name + "-labels"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build(), &labelsResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(labelsResponse.GetObject().GetMetadata().GetDescription()).To(Equal("document-id"))
		}

		for _, apiContext := range apiContexts {
			By(apiContext.name + " parent metadata mask preserves the stored value")
			parentMaskResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
			err = server.Update(apiContext.ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:    created.GetMetadata().GetName(),
						Creator: created.GetMetadata().GetCreator(),
						Labels:  map[string]string{"ordinary": apiContext.name + "-parent-mask"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata"}},
			}.Build(), &parentMaskResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(parentMaskResponse.GetObject().GetMetadata().GetDescription()).To(Equal("document-id"))

			By(apiContext.name + " maskless update preserves the stored value")
			masklessResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
			err = server.Update(apiContext.ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:   created.GetMetadata().GetName(),
						Labels: map[string]string{"ordinary": apiContext.name + "-maskless"},
					}.Build(),
				}.Build(),
			}.Build(), &masklessResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(masklessResponse.GetObject().GetMetadata().GetDescription()).To(Equal("document-id"))
		}
	})

	It("returns the deleted object", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "generic-delete-returns-object",
				Metadata: privatev1.Metadata_builder{
					Name: "generic-delete-returns-object",
				}.Build(),
				Description: "delete me",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(createResponse.GetObject()).ToNot(BeNil())

		deleteResponse := &privatev1.BareMetalInstanceTemplatesDeleteResponse{}
		err = server.Delete(ctx, privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{
			Id: createResponse.GetObject().GetId(),
		}.Build(), &deleteResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteResponse).ToNot(BeNil())
		Expect(deleteResponse.GetObject()).ToNot(BeNil())
		Expect(deleteResponse.GetObject().GetId()).To(Equal(createResponse.GetObject().GetId()))
		Expect(deleteResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
	})

	It("preserves reserved metadata from the locked object on public updates", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "public_reserved_metadata_update",
				Metadata: privatev1.Metadata_builder{
					Name: "public-reserved-metadata-update",
					Labels: map[string]string{
						"admin.osac.openshift.io/managed": "system",
						"ordinary":                        "before",
					},
					Annotations: map[string]string{
						"provider.admin.osac.openshift.io/id": "provider",
						"ordinary":                            "before",
					},
				}.Build(),
				Description: "before",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())

		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(withPublicAPIView(ctx), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: createResponse.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Name:   createResponse.GetObject().GetMetadata().GetName(),
					Labels: map[string]string{"ordinary": "after"},
				}.Build(),
				Description: "after",
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "description"}},
		}.Build(), &updateResponse, func(_ context.Context, current, candidate *privatev1.BareMetalInstanceTemplate) error {
			Expect(current.GetMetadata().GetLabels()).To(HaveKeyWithValue("admin.osac.openshift.io/managed", "system"))
			Expect(current.GetMetadata().GetAnnotations()).To(HaveKeyWithValue("provider.admin.osac.openshift.io/id", "provider"))
			candidate.GetMetadata().GetLabels()["admin.osac.openshift.io/managed"] = "callback-value"
			delete(candidate.GetMetadata().GetAnnotations(), "provider.admin.osac.openshift.io/id")
			return nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResponse.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{
			"admin.osac.openshift.io/managed": "system",
			"ordinary":                        "after",
		}))
		Expect(updateResponse.GetObject().GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"provider.admin.osac.openshift.io/id": "provider",
			"ordinary":                            "before",
		}))

		clearResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(withPublicAPIView(ctx), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: createResponse.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
		}.Build(), &clearResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(clearResponse.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{
			"admin.osac.openshift.io/managed": "system",
		}))

		privateUpdateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: createResponse.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Name:   createResponse.GetObject().GetMetadata().GetName(),
					Labels: map[string]string{"ordinary": "private"},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
		}.Build(), &privateUpdateResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(privateUpdateResponse.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{"ordinary": "private"}))
	})

	It("rejects private creator updates selected by the update mask", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "private_creator_update",
				Metadata:    privatev1.Metadata_builder{Name: "private-creator-update"}.Build(),
				Description: "original description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		originalCreator := created.GetMetadata().GetCreator()
		originalDescription := created.GetDescription()

		for _, testCase := range []struct {
			name                string
			mask                *fieldmaskpb.FieldMask
			updateCreator       bool
			description         string
			expectedDescription string
			rejected            bool
		}{
			{name: "creator path", mask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.creator"}}, updateCreator: true, rejected: true},
			{name: "creator path with unchanged value", mask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.creator"}}, rejected: true},
			{name: "normalized creator path", mask: &fieldmaskpb.FieldMask{Paths: []string{"metadata..creator"}}, updateCreator: true, rejected: true},
			{name: "parent metadata path", mask: &fieldmaskpb.FieldMask{Paths: []string{"metadata"}}, updateCreator: true, rejected: true},
			{name: "empty mask is a no-op", mask: &fieldmaskpb.FieldMask{}, updateCreator: true,
				description: "updated with empty mask", expectedDescription: originalDescription},
			{name: "missing mask preserves ordinary updates", description: "updated without mask", expectedDescription: "updated without mask"},
		} {
			By(testCase.name)
			updateObject := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
			if testCase.updateCreator {
				updateObject.GetMetadata().SetCreator("attacker-user")
			}
			if testCase.description != "" {
				updateObject.SetDescription(testCase.description)
			}
			var updateResponse *privatev1.BareMetalInstanceTemplatesUpdateResponse
			err = server.Update(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object:     updateObject,
				UpdateMask: testCase.mask,
			}.Build(), &updateResponse)

			if testCase.rejected {
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				grpcStatus, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(grpcStatus.Code()).To(Equal(codes.InvalidArgument))
				Expect(grpcStatus.Message()).To(Equal("field 'metadata.creator' is immutable"))
			} else {
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse).ToNot(BeNil())
				Expect(updateResponse.GetObject().GetMetadata().GetCreator()).To(Equal(originalCreator))
				if testCase.expectedDescription != "" {
					Expect(updateResponse.GetObject().GetDescription()).To(Equal(testCase.expectedDescription))
				}
			}

			getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
			err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetCreator()).To(Equal(originalCreator))
			if testCase.expectedDescription != "" {
				Expect(getResponse.GetObject().GetDescription()).To(Equal(testCase.expectedDescription))
			}
		}
	})

	It("rejects a stale version when public update locking is requested", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "public_stale_lock",
				Metadata:    privatev1.Metadata_builder{Name: "public-stale-lock"}.Build(),
				Description: "before",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		stale := proto.Clone(createResponse.GetObject()).(*privatev1.BareMetalInstanceTemplate)

		updated := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(withPublicAPIView(ctx), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          createResponse.GetObject().GetId(),
				Description: "after",
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"description"}},
		}.Build(), &updated)
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetMetadata().GetVersion()).To(BeNumerically(">", stale.GetMetadata().GetVersion()))

		stale.SetDescription("stale update")
		var staleResponse privatev1.BareMetalInstanceTemplatesUpdateResponse
		err = server.Update(withPublicAPIView(ctx), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object:     stale,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"description"}},
			Lock:       true,
		}.Build(), &staleResponse)
		Expect(status.Code(err)).To(Equal(codes.Aborted))
	})

	It("preserves the latest reserved metadata after waiting for a concurrent update", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: "concurrent_reserved_metadata",
				Metadata: privatev1.Metadata_builder{
					Name: "concurrent-reserved-metadata",
					Labels: map[string]string{
						"admin.osac.openshift.io/managed":         "original",
						"operator.admin.osac.openshift.io/remove": "remove-me",
						"ordinary": "original",
					},
					Annotations: map[string]string{
						"admin.osac.openshift.io/provider": "original",
						"ordinary":                         "original",
					},
				}.Build(),
				Description: "retained through the public update",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())

		// Commit the fixture so two independent database transactions can update it.
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		var publicTx database.Tx
		var updateDone chan error
		writerTx, err := tm.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		writerCtx := database.TxIntoContext(context.Background(), writerTx)
		DeferCleanup(func() {
			if writerTx != nil {
				_ = writerTx.End(context.Background())
				writerTx = nil
			}
			if updateDone != nil {
				select {
				case <-updateDone:
				case <-time.After(10 * time.Second):
				}
			}
			if publicTx != nil {
				_ = publicTx.End(context.Background())
				publicTx = nil
			}
		})
		writerResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(writerCtx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id: createResponse.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{
						"admin.osac.openshift.io/managed":        "updated-by-writer",
						"operator.admin.osac.openshift.io/added": "added-by-writer",
						"ordinary":                               "updated-by-writer",
					},
					Annotations: map[string]string{
						"admin.osac.openshift.io/provider": "updated-by-writer",
					},
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
		}.Build(), &writerResponse)
		Expect(err).ToNot(HaveOccurred())

		publicTx, err = tm.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		publicCtx, cancel := context.WithTimeout(
			database.TxIntoContext(context.Background(), publicTx),
			10*time.Second,
		)
		defer cancel()
		publicResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		updateDone = make(chan error, 1)
		go func() {
			updateDone <- server.Update(withPublicAPIView(publicCtx), privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id: createResponse.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels:      map[string]string{"ordinary": "public-update"},
						Annotations: map[string]string{"ordinary": "public-update"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "metadata.annotations"}},
			}.Build(), &publicResponse)
		}()

		// Wait until PostgreSQL reports that the public update is blocked by writerTx.
		Eventually(func() (bool, error) {
			var waiting bool
			err := testPool.QueryRow(context.Background(), `
				select exists (
					select 1
					from pg_stat_activity
					where datname = current_database()
					  and pid <> pg_backend_pid()
					  and state = 'active'
					  and wait_event_type = 'Lock'
					  and cardinality(pg_blocking_pids(pid)) > 0
					  and query ilike '%bare_metal_instance_templates%'
				)
			`).Scan(&waiting)
			return waiting, err
		}, 5*time.Second, 10*time.Millisecond).Should(BeTrue())
		Expect(writerTx.End(context.Background())).To(Succeed())
		writerTx = nil

		updateErr := <-updateDone
		updateDone = nil
		Expect(updateErr).To(Succeed())
		Expect(publicTx.End(publicCtx)).To(Succeed())
		publicTx = nil
		expected := proto.Clone(writerResponse.GetObject()).(*privatev1.BareMetalInstanceTemplate)
		expected.GetMetadata().SetVersion(2)
		expected.GetMetadata().SetLabels(map[string]string{
			"admin.osac.openshift.io/managed":        "updated-by-writer",
			"operator.admin.osac.openshift.io/added": "added-by-writer",
			"ordinary":                               "public-update",
		})
		expected.GetMetadata().SetAnnotations(map[string]string{
			"admin.osac.openshift.io/provider": "updated-by-writer",
			"ordinary":                         "public-update",
		})
		Expect(proto.Equal(publicResponse.GetObject(), expected)).To(BeTrue())
	})

	It("signals objects through a flagged no-op update", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Metadata:    privatev1.Metadata_builder{Name: "signal-event"}.Build(),
				Description: "sensitive",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())

		signalResponse := &privatev1.BareMetalInstanceTemplatesSignalResponse{}
		err = server.Signal(ctx, privatev1.BareMetalInstanceTemplatesSignalRequest_builder{
			Id: createResponse.GetObject().GetId(),
		}.Build(), &signalResponse)
		Expect(err).ToNot(HaveOccurred())

		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		var table, id string
		var version int32
		err = tx.QueryRow(ctx, `
			select "table", data->>'id', (data->>'version')::integer
			from changes
			where op = 'SIGNAL'
		`).Scan(&table, &id, &version)
		Expect(err).ToNot(HaveOccurred())
		Expect(table).To(Equal("bare_metal_instance_templates"))
		Expect(id).To(Equal(createResponse.GetObject().GetId()))
		Expect(version).To(Equal(int32(0)))

		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{
			Id: createResponse.GetObject().GetId(),
		}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetMetadata().GetVersion()).To(Equal(int32(0)))
		Expect(getResponse.GetObject().GetDescription()).To(Equal("sensitive"))
	})

	It("clones the prepared create candidate and invokes the callback before persistence", func() {
		var order []string
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		requestObject := privatev1.BareMetalInstanceTemplate_builder{
			Id:          "callback_create",
			Metadata:    privatev1.Metadata_builder{Name: "callback-create"}.Build(),
			Description: "request-description",
		}.Build()
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(
			ctx,
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{Object: requestObject}.Build(),
			&response,
			func(_ context.Context, current *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				order = append(order, "callback")
				Expect(current).To(BeNil())
				Expect(candidate).ToNot(BeIdenticalTo(requestObject))
				Expect(candidate.GetMetadata()).ToNot(BeIdenticalTo(requestObject.GetMetadata()))
				Expect(candidate.GetMetadata().GetCreator()).To(Equal("system"))
				Expect(candidate.GetMetadata().GetTenant()).To(Equal(testTenant))
				candidate.SetDescription("callback-description")
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(order).To(Equal([]string{"callback"}))
		Expect(requestObject.GetDescription()).To(Equal("request-description"))
		Expect(requestObject.GetMetadata().GetCreator()).To(BeEmpty())
		Expect(requestObject.GetMetadata().GetTenant()).To(BeEmpty())
		Expect(response.GetObject().GetDescription()).To(Equal("callback-description"))
	})

	It("rejects a create callback that clears metadata before persistence", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{Metadata: privatev1.Metadata_builder{Name: "create-metadata-clear"}.Build()}.Build(),
		}.Build(), &response,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.SetMetadata(nil)
				return nil
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})

	It("rejects a create callback that sets a disallowed tenant before persistence", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{Metadata: privatev1.Metadata_builder{Name: "create-disallowed-tenant"}.Build()}.Build(),
		}.Build(), &response,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.GetMetadata().SetTenant(auth.SharedTenant)
				return nil
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})

	It("rejects a create callback that changes the assigned ID", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{Metadata: privatev1.Metadata_builder{Name: "create-id-change"}.Build()}.Build(),
		}.Build(), &response,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.SetId("replacement-id")
				return nil
			},
		)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})

	It("applies masked clears to a detached update candidate before the callback", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "callback_update",
				Metadata:    privatev1.Metadata_builder{Name: "callback-update"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		updateObject := privatev1.BareMetalInstanceTemplate_builder{
			Id:       created.GetId(),
			Metadata: privatev1.Metadata_builder{Name: created.GetMetadata().GetName()}.Build(),
		}.Build()
		var currentSeen, candidateSeen *privatev1.BareMetalInstanceTemplate
		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object:     updateObject,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"description"}},
		}.Build(), &updateResponse,
			func(_ context.Context, current *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				currentSeen = current
				candidateSeen = candidate
				Expect(current.GetDescription()).To(Equal("original-description"))
				Expect(candidate.GetDescription()).To(BeEmpty())
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(currentSeen).ToNot(BeIdenticalTo(candidateSeen))
		Expect(currentSeen).ToNot(BeIdenticalTo(created))
		Expect(candidateSeen).ToNot(BeIdenticalTo(updateObject))
		Expect(updateResponse.GetObject().GetDescription()).To(BeEmpty())
	})

	It("does not alias a no-mask update request after persistence", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "no_mask_alias",
				Metadata:    privatev1.Metadata_builder{Name: "no-mask-alias"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		updateObject := privatev1.BareMetalInstanceTemplate_builder{
			Id: created.GetId(),
			Metadata: privatev1.Metadata_builder{
				Name:   created.GetMetadata().GetName(),
				Labels: map[string]string{"phase": "updated"},
			}.Build(),
			Description: "updated-description",
		}.Build()
		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.Update(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{Object: updateObject}.Build(), &updateResponse)
		Expect(err).ToNot(HaveOccurred())

		updateObject.SetDescription("mutated-after-update")
		updateObject.GetMetadata().GetLabels()["phase"] = "mutated-after-update"
		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetDescription()).To(Equal("updated-description"))
		Expect(getResponse.GetObject().GetMetadata().GetLabels()).To(Equal(map[string]string{"phase": "updated"}))
	})

	It("does not persist when a create callback fails", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{Metadata: privatev1.Metadata_builder{Name: "create-callback-failure"}.Build()}.Build(),
		}.Build(), &response,
			func(context.Context, *privatev1.BareMetalInstanceTemplate, *privatev1.BareMetalInstanceTemplate) error {
				return status.Error(codes.InvalidArgument, "callback failed")
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})

	It("does not persist a failed update callback and leaves the stored object unchanged", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Metadata:    privatev1.Metadata_builder{Name: "update-callback-failure"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          created.GetId(),
				Metadata:    privatev1.Metadata_builder{Name: created.GetMetadata().GetName()}.Build(),
				Description: "attempted-description",
			}.Build(),
		}.Build(), &updateResponse,
			func(context.Context, *privatev1.BareMetalInstanceTemplate, *privatev1.BareMetalInstanceTemplate) error {
				return status.Error(codes.InvalidArgument, "callback failed")
			},
		)
		Expect(err).To(HaveOccurred())
		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetDescription()).To(Equal("original-description"))
	})

	It("revalidates a callback-mutated update before persistence", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Metadata:    privatev1.Metadata_builder{Name: "invalid-callback-update"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:       created.GetId(),
				Metadata: privatev1.Metadata_builder{Name: created.GetMetadata().GetName()}.Build(),
			}.Build(),
		}.Build(), &updateResponse,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.SetMetadata(nil)
				return nil
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetDescription()).To(Equal("original-description"))
	})

	It("rejects an update callback that clears metadata", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "update_metadata_clear",
				Metadata:    privatev1.Metadata_builder{Name: "update-metadata-clear"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		metadataDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		seeded := proto.Clone(created).(*privatev1.BareMetalInstanceTemplate)
		seeded.GetMetadata().SetDescription("document-id")
		_, err = metadataDAO.Update().SetObject(seeded).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          created.GetId(),
				Metadata:    privatev1.Metadata_builder{Name: created.GetMetadata().GetName()}.Build(),
				Description: "attempted-description",
			}.Build(),
		}.Build(), &updateResponse,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.SetMetadata(nil)
				return nil
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("metadata is required"))

		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetDescription()).To(Equal("original-description"))
		Expect(getResponse.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
	})

	It("rejects an update callback that sets a disallowed tenant", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		createResponse := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          "update_disallowed_tenant",
				Metadata:    privatev1.Metadata_builder{Name: "update-disallowed-tenant"}.Build(),
				Description: "original-description",
			}.Build(),
		}.Build(), &createResponse)
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		updateResponse := &privatev1.BareMetalInstanceTemplatesUpdateResponse{}
		err = server.UpdateWithCandidatePreparation(ctx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          created.GetId(),
				Metadata:    privatev1.Metadata_builder{Name: created.GetMetadata().GetName()}.Build(),
				Description: "attempted-description",
			}.Build(),
		}.Build(), &updateResponse,
			func(_ context.Context, _ *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				candidate.GetMetadata().SetTenant(auth.SharedTenant)
				return nil
			},
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		getResponse := &privatev1.BareMetalInstanceTemplatesGetResponse{}
		err = server.Get(ctx, privatev1.BareMetalInstanceTemplatesGetRequest_builder{Id: created.GetId()}.Build(), &getResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetDescription()).To(Equal("original-description"))
		Expect(getResponse.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
	})

	It("does not add a row when persistence fails", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		request := privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{Metadata: privatev1.Metadata_builder{Name: "duplicate-create"}.Build()}.Build(),
		}.Build()
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.Create(ctx, request, &response)
		Expect(err).ToNot(HaveOccurred())
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		err = tx.Savepoint(ctx, func(savepointCtx context.Context) error {
			return server.Create(savepointCtx, request, &response)
		})
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.AlreadyExists))
		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(1)))
	})

	It("runs dry-run callbacks without persisting", func() {
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		requestObject := privatev1.BareMetalInstanceTemplate_builder{
			Id:          "dry_run_callback",
			Metadata:    privatev1.Metadata_builder{Name: "dry-run-callback"}.Build(),
			Description: "request-description",
		}.Build()
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = server.CreateWithCandidatePreparation(dryRunCtx(), privatev1.BareMetalInstanceTemplatesCreateRequest_builder{Object: requestObject}.Build(), &response,
			func(_ context.Context, current *privatev1.BareMetalInstanceTemplate, candidate *privatev1.BareMetalInstanceTemplate) error {
				Expect(current).To(BeNil())
				candidate.SetDescription("dry-run-description")
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetObject().GetDescription()).To(Equal("dry-run-description"))
		Expect(requestObject.GetDescription()).To(Equal("request-description"))
		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx, privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(), &listResponse)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})
})

var _ = Describe("Generic server protected Secret references", func() {
	var (
		server         *GenericServer[*privatev1.ClusterTemplate]
		publicServer   *ClusterTemplatesServer
		protectedRef   *privatev1.SecretReference
		ordinaryRef    *privatev1.SecretReference
		protectedID    = "protected-secret-reference-id"
		ordinaryID     = "ordinary-secret-reference-id"
		hiddenID       = "hidden-ordinary-secret-reference-id"
		systemID       = "system-tenant-secret-reference-id"
		descendantID   = "reserved-descendant-secret-reference-id"
		protectedName  = "protected-secret-reference-name"
		systemName     = "system-tenant-secret-reference-name"
		descendantName = "reserved-descendant-secret-reference-name"
	)

	BeforeEach(func() {
		var err error
		server, err = NewGenericServer[*privatev1.ClusterTemplate]().
			SetLogger(logger).
			SetService(privatev1.ClusterTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetFilterDesc((*publicv1.ClusterTemplate)(nil).ProtoReflect().Descriptor()).
			Build()
		Expect(err).ToNot(HaveOccurred())
		publicServer, err = NewClusterTemplatesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		projectsDAO, err := dao.NewGenericDAO[*privatev1.Project]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = projectsDAO.Create().SetObject(privatev1.Project_builder{
			Id: "test-tenant-system-project",
			Metadata: privatev1.Metadata_builder{
				Name: "system", Tenant: testTenant,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = projectsDAO.Create().SetObject(privatev1.Project_builder{
			Id: "test-tenant-apps-project",
			Metadata: privatev1.Metadata_builder{
				Name: "apps", Tenant: testTenant,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = projectsDAO.Create().SetObject(privatev1.Project_builder{
			Id: "test-tenant-system-workloads-project",
			Metadata: privatev1.Metadata_builder{
				Name: "system.workloads", Tenant: testTenant,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		secretsDAO, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		for _, secret := range []*privatev1.Secret{
			privatev1.Secret_builder{
				Id: protectedID,
				Metadata: privatev1.Metadata_builder{
					Name: protectedName, Tenant: testTenant, Project: "system",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
			privatev1.Secret_builder{
				Id: descendantID,
				Metadata: privatev1.Metadata_builder{
					Name: descendantName, Tenant: testTenant, Project: "system.workloads",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
			privatev1.Secret_builder{
				Id: hiddenID,
				Metadata: privatev1.Metadata_builder{
					Name: "hidden-ordinary-secret", Tenant: testTenant, Project: "apps",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
			privatev1.Secret_builder{
				Id: ordinaryID,
				Metadata: privatev1.Metadata_builder{
					Name: "ordinary-secret-reference-name", Tenant: testTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
			privatev1.Secret_builder{
				Id: systemID,
				Metadata: privatev1.Metadata_builder{
					Name: systemName, Tenant: auth.SystemTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
		} {
			_, err = secretsDAO.Create().SetObject(secret).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		protectedRef = privatev1.SecretReference_builder{
			Id: protectedID, Name: protectedName, Project: "system",
		}.Build()
		ordinaryRef = privatev1.SecretReference_builder{
			Id: ordinaryID, Name: "ordinary-secret-reference-name",
		}.Build()
	})

	rootOnlyTenancy := func() *auth.MockTenancyLogic {
		visibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
		Expect(err).ToNot(HaveOccurred())
		limited := auth.NewMockTenancyLogic(gomock.NewController(GinkgoT()))
		limited.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
		limited.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(testTenant, nil).AnyTimes()
		limited.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		return limited
	}

	It("updates labels while preserving an omitted inaccessible or deleted Secret reference", func() {
		limited, err := NewGenericServer[*privatev1.ClusterTemplate]().
			SetLogger(logger).
			SetService(privatev1.ClusterTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(rootOnlyTenancy()).
			Build()
		Expect(err).ToNot(HaveOccurred())
		for _, referenceID := range []string{hiddenID, "deleted-secret-reference-id"} {
			By(referenceID)
			created, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
				Metadata: privatev1.Metadata_builder{Name: referenceID, Tenant: testTenant}.Build(),
				SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
					SshKey: privatev1.SecretReference_builder{Id: referenceID}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			id := created.GetObject().GetId()
			response := &privatev1.ClusterTemplatesUpdateResponse{}
			err = limited.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Labels: map[string]string{"updated": "true"}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build(), &response)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("updated", "true"))
			Expect(response.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(referenceID))

			By("still validating an explicitly supplied reference")
			err = limited.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: id, SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						SshKey: privatev1.SecretReference_builder{Id: referenceID}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec_defaults.ssh_key"}},
			}.Build(), &response)
			Expect(status.Code(err)).To(Equal(codes.Internal))

			By("still validating a tenant change")
			err = limited.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: id, Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.tenant"}},
			}.Build(), &response)
			Expect(err).To(HaveOccurred())
			stored, err := server.dao.Get().SetId(id).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
			Expect(stored.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(referenceID))
		}
	})

	It("lists visible resources by an ordinary Secret ID returned by Get outside Secret visibility", func() {
		limited, err := NewClusterTemplatesServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(rootOnlyTenancy()).Build()
		Expect(err).ToNot(HaveOccurred())
		var visibleID string
		for _, project := range []string{"", "apps"} {
			created, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
				Metadata: privatev1.Metadata_builder{
					Name: "ordinary-secret-visibility", Tenant: testTenant, Project: project,
				}.Build(),
				SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
					SshKey: privatev1.SecretReference_builder{Id: hiddenID}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			if project == "" {
				visibleID = created.GetObject().GetId()
			}
		}
		got, err := limited.Get(ctx, publicv1.ClusterTemplatesGetRequest_builder{Id: visibleID}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(hiddenID))
		filter := "this.spec_defaults.ssh_key.id == '" + got.GetObject().GetSpecDefaults().GetSshKey().GetId() + "'"
		listed, err := limited.List(ctx, publicv1.ClusterTemplatesListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		Expect(listed.GetSize()).To(Equal(int32(1)))
		Expect(listed.GetTotal()).To(Equal(int32(1)))
		Expect(listed.GetItems()[0].GetId()).To(Equal(visibleID))
		Expect(listed.GetItems()[0].GetSpecDefaults().GetSshKey().GetId()).To(Equal(hiddenID))
	})

	It("redacts protected Secret references and filters their IDs even with total caller visibility", func() {
		// The suite tenancy grants TotalVisibility, so protected Secret redaction is
		// independent of whether the caller may otherwise see the target resource.
		_, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "protected-secret-reference-filter",
			Metadata: privatev1.Metadata_builder{
				Name: "protected-secret-reference-filter", Tenant: testTenant,
			}.Build(),
			Parameters: []*privatev1.ClusterTemplateParameterDefinition{
				privatev1.ClusterTemplateParameterDefinition_builder{Name: "macro-filter-control"}.Build(),
			},
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{SshKey: protectedRef}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "ordinary-secret-reference-filter",
			Metadata: privatev1.Metadata_builder{
				Name: "ordinary-secret-reference-filter", Tenant: testTenant,
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{SshKey: ordinaryRef}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		protectedFilter := "this.spec_defaults.ssh_key.id == '" + protectedID + "'"
		protectedResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &protectedFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(protectedResponse.GetItems()).To(BeEmpty())
		Expect(protectedResponse.GetSize()).To(Equal(int32(0)))
		Expect(protectedResponse.GetTotal()).To(Equal(int32(0)))

		descendantFilter := "this.spec_defaults.ssh_key.id == '" + descendantID + "'"
		descendantResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &descendantFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(descendantResponse.GetItems()).To(BeEmpty())
		Expect(descendantResponse.GetSize()).To(BeZero())
		Expect(descendantResponse.GetTotal()).To(BeZero())

		parenthesizedProtectedFilter := "(this.spec_defaults.ssh_key.id) == ('" + protectedID + "')"
		parenthesizedProtectedResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &parenthesizedProtectedFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(parenthesizedProtectedResponse.GetItems()).To(BeEmpty())
		Expect(parenthesizedProtectedResponse.GetSize()).To(BeZero())
		Expect(parenthesizedProtectedResponse.GetTotal()).To(BeZero())

		spacedParenthesizedProtectedFilter := "( ( this.spec_defaults.ssh_key.id ) ) == ( '" + protectedID + "' )"
		spacedParenthesizedProtectedResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &spacedParenthesizedProtectedFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(spacedParenthesizedProtectedResponse.GetItems()).To(BeEmpty())
		Expect(spacedParenthesizedProtectedResponse.GetSize()).To(BeZero())
		Expect(spacedParenthesizedProtectedResponse.GetTotal()).To(BeZero())

		protectedConjunction := "this.spec_defaults.ssh_key.id == '" + protectedID +
			"' && this.metadata.name == 'protected-secret-reference-filter'"
		conjunctionResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &protectedConjunction,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(conjunctionResponse.GetItems()).To(BeEmpty())
		Expect(conjunctionResponse.GetSize()).To(Equal(int32(0)))
		Expect(conjunctionResponse.GetTotal()).To(Equal(int32(0)))

		protectedOrMissingFilter := protectedFilter + " || this.metadata.name == 'missing-public-resource'"
		protectedOrMissingResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &protectedOrMissingFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(protectedOrMissingResponse.GetItems()).To(BeEmpty())
		Expect(protectedOrMissingResponse.GetSize()).To(BeZero())
		Expect(protectedOrMissingResponse.GetTotal()).To(BeZero())

		protectedOrVisibleFilter := protectedFilter + " || this.metadata.name == 'protected-secret-reference-filter'"
		protectedOrVisibleResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &protectedOrVisibleFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(protectedOrVisibleResponse.GetItems()).To(HaveLen(1))
		Expect(protectedOrVisibleResponse.GetItems()[0].GetMetadata().GetName()).To(Equal("protected-secret-reference-filter"))
		Expect(protectedOrVisibleResponse.GetItems()[0].GetSpecDefaults().GetSshKey().GetId()).To(BeEmpty())

		ordinaryClause := "this.metadata.name == 'ordinary-secret-reference-filter'"
		for _, filter := range []string{
			ordinaryClause + " || " + protectedFilter,
			"this.metadata.name == 'café' || " + ordinaryClause + " || " + protectedFilter,
			"this.metadata.name == '☕😀' || " + ordinaryClause + " || " + protectedFilter,
			ordinaryClause + " || '" + protectedID + "' == this.spec_defaults.ssh_key. id",
			ordinaryClause + " || this.spec_defaults. ssh_key . id == '" + protectedID + "'",
			ordinaryClause + " || this.spec_defaults.ssh_key.id == '不存在'",
			ordinaryClause + " || (this.spec_defaults.ssh_key).id == '" + protectedID + "'",
			ordinaryClause + " || '" + protectedID + "' == (this.spec_defaults.ssh_key).id",
			ordinaryClause + " || ((this.spec_defaults).ssh_key).id == '" + protectedID + "'",
			ordinaryClause + " || (this).spec_defaults.ssh_key.id == '" + protectedID + "'",
			"this.metadata.name == 'café' || " + ordinaryClause + " || (this.spec_defaults.ssh_key).id == '" + protectedID + "'",
			ordinaryClause + " || (this.spec_defaults.ssh_key // comment\n).id == '" + protectedID + "'",
			ordinaryClause + " || (// comment\nthis.spec_defaults.ssh_key).id == '" + protectedID + "'",
			ordinaryClause + " || '" + protectedID + "' == (this.spec_defaults.ssh_key.id // comment\n)",
			ordinaryClause + " || (this.spec_defaults.ssh_key).// comment\nid == '" + protectedID + "'",
			ordinaryClause + " || (// café 😀 (\n(this.spec_defaults.ssh_key // )\n)).id == '" + protectedID + "'",
			"this.metadata.name == 'https://example.invalid/(note)//' || " + ordinaryClause + " || " + protectedFilter,
			ordinaryClause + " || this.parameters.exists(p, p.name == 'macro-filter-control' && (this.spec_defaults.ssh_key // comment\n).id == '" + protectedID + "')",
			ordinaryClause + " || (this.spec_defaults.ssh_key // comment\n).id == ''",
		} {
			By(filter)
			response, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(1))
			Expect(response.GetSize()).To(Equal(int32(1)))
			Expect(response.GetTotal()).To(Equal(int32(1)))
			Expect(response.GetItems()[0].GetId()).To(Equal("ordinary-secret-reference-filter"))
		}

		protectedMacroFilter := "this.parameters.exists(p, p.name == 'macro-filter-control' && this.spec_defaults.ssh_key.id == '" + protectedID + "')"
		protectedMacroResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &protectedMacroFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(protectedMacroResponse.GetItems()).To(BeEmpty())
		Expect(protectedMacroResponse.GetSize()).To(BeZero())
		Expect(protectedMacroResponse.GetTotal()).To(BeZero())

		repeatedProtectedFilter := "this.spec_defaults.ssh_key.id == '" + protectedID +
			"' && this.spec_defaults.ssh_key.id == '" + protectedID + "'"
		filterIDs, isExactFilter := exactSecretReferenceIDFilters(repeatedProtectedFilter, server.filterDesc)
		Expect(isExactFilter).To(BeTrue())
		Expect(filterIDs).To(Equal([]string{protectedID}))
		repeatedProtectedResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &repeatedProtectedFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(repeatedProtectedResponse.GetItems()).To(BeEmpty())
		Expect(repeatedProtectedResponse.GetTotal()).To(BeZero())

		repeatedOrdinaryFilter := "this.spec_defaults.ssh_key.id == '" + ordinaryID +
			"' && this.spec_defaults.ssh_key.id == '" + ordinaryID + "'"
		repeatedOrdinaryResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &repeatedOrdinaryFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(repeatedOrdinaryResponse.GetTotal()).To(Equal(int32(1)))

		emptyIDFilter := "this.spec_defaults.ssh_key.id == ''"
		emptyIDResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &emptyIDFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(emptyIDResponse.GetTotal()).To(BeZero())

		// A stale reference must not reveal its presence through an exact-ID filter when metadata lookup fails.
		missingID := "missing-secret-reference-filter"
		_, err = server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "missing-secret-reference-filter",
			Metadata: privatev1.Metadata_builder{
				Name: "missing-secret-reference-filter", Tenant: testTenant,
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
				SshKey: privatev1.SecretReference_builder{Id: missingID}.Build(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		missingFilter := "this.spec_defaults.ssh_key.id == '" + missingID + "'"
		missingResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &missingFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(missingResponse.GetItems()).To(BeEmpty())
		Expect(missingResponse.GetSize()).To(Equal(int32(0)))
		Expect(missingResponse.GetTotal()).To(Equal(int32(0)))

		_, err = server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "system-tenant-secret-reference-filter",
			Metadata: privatev1.Metadata_builder{
				Name: "system-tenant-secret-reference-filter", Tenant: testTenant,
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
				SshKey: privatev1.SecretReference_builder{
					Id: systemID, Name: systemName, Tenant: auth.SystemTenant,
				}.Build(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		systemFilter := "this.spec_defaults.ssh_key.id == '" + systemID + "'"
		systemResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &systemFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(systemResponse.GetItems()).To(BeEmpty())
		Expect(systemResponse.GetSize()).To(Equal(int32(0)))
		Expect(systemResponse.GetTotal()).To(Equal(int32(0)))

		ordinaryFilter := "this.spec_defaults.ssh_key.id == '" + ordinaryID + "'"
		ordinaryResponse, err := publicServer.List(ctx, publicv1.ClusterTemplatesListRequest_builder{
			Filter: &ordinaryFilter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(ordinaryResponse.GetTotal()).To(Equal(int32(1)))
		Expect(ordinaryResponse.GetItems()).To(HaveLen(1))
	})

	Describe("public cluster-template Secret attachment validation", func() {
		createPublicTemplate := func(name string, reference *publicv1.SecretReference) (bool, error) {
			response, err := publicServer.Create(ctx, publicv1.ClusterTemplatesCreateRequest_builder{
				Object: publicv1.ClusterTemplate_builder{
					Id: name,
					Metadata: publicv1.Metadata_builder{
						Name: name,
					}.Build(),
					SpecDefaults: publicv1.ClusterTemplateSpecDefaults_builder{SshKey: reference}.Build(),
				}.Build(),
			}.Build())
			return response == nil, err
		}

		DescribeTable("hides protected targets like unknown targets",
			func(caseName string, protectedReference, missingReference *publicv1.SecretReference) {
				By("rejecting an attachment to the protected target")
				protectedResponseIsNil, protectedErr := createPublicTemplate(
					"protected-secret-attachment-"+caseName+"-protected", protectedReference,
				)
				Expect(protectedErr).To(HaveOccurred())
				Expect(protectedResponseIsNil).To(BeTrue())
				Expect(status.Code(protectedErr)).To(Equal(codes.NotFound))

				By("rejecting the equivalent attachment to a missing target")
				missingResponseIsNil, missingErr := createPublicTemplate(
					"protected-secret-attachment-"+caseName+"-missing", missingReference,
				)
				Expect(missingErr).To(HaveOccurred())
				Expect(missingResponseIsNil).To(BeTrue())
				Expect(status.Code(missingErr)).To(Equal(codes.NotFound))

				By("returning the same error without disclosing either reference")
				protectedMessage := status.Convert(protectedErr).Message()
				missingMessage := status.Convert(missingErr).Message()
				Expect(protectedMessage).To(Equal(missingMessage))
				for _, hiddenValue := range []string{
					protectedID, protectedName,
					protectedReference.GetId(), protectedReference.GetName(),
					missingReference.GetId(), missingReference.GetName(),
				} {
					if hiddenValue == "" {
						continue
					}
					Expect(protectedMessage).NotTo(ContainSubstring(hiddenValue))
					Expect(missingMessage).NotTo(ContainSubstring(hiddenValue))
				}
			},
			Entry("ID", "id",
				publicv1.SecretReference_builder{Id: protectedID}.Build(),
				publicv1.SecretReference_builder{Id: "missing-secret-attachment-id"}.Build(),
			),
			Entry("name", "name",
				publicv1.SecretReference_builder{Name: protectedName, Project: "system"}.Build(),
				publicv1.SecretReference_builder{Name: "missing-secret-attachment-name", Project: "system"}.Build(),
			),
			Entry("descendant ID", "descendant-id",
				publicv1.SecretReference_builder{Id: descendantID, Project: "system.workloads"}.Build(),
				publicv1.SecretReference_builder{Id: "missing-descendant-secret-attachment-id", Project: "system.workloads"}.Build(),
			),
			Entry("descendant name", "descendant-name",
				publicv1.SecretReference_builder{Name: descendantName, Project: "system.workloads"}.Build(),
				publicv1.SecretReference_builder{Name: "missing-descendant-secret-attachment-name", Project: "system.workloads"}.Build(),
			),
		)

		It("allows ordinary reference attachments", func() {
			ordinaryResponse := &privatev1.ClusterTemplatesCreateResponse{}
			err := server.Create(withPublicAPIView(ctx), privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:           "ordinary-secret-attachment",
					Metadata:     privatev1.Metadata_builder{Name: "ordinary-secret-attachment"}.Build(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{SshKey: ordinaryRef}.Build(),
				}.Build(),
			}.Build(), &ordinaryResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(ordinaryResponse.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(ordinaryID))
		})
	})

	It("preserves a redacted protected reference and rejects changes to its target or project", func() {
		created, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "protected-secret-reference-update",
			Metadata: privatev1.Metadata_builder{
				Name: "protected-secret-reference-update", Tenant: testTenant,
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{SshKey: protectedRef}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		preserved := &privatev1.ClusterTemplatesUpdateResponse{}
		err = server.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:       created.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{Labels: map[string]string{"owner": "updated"}}.Build(),
				SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
					SshKey: privatev1.SecretReference_builder{}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "spec_defaults.ssh_key"}},
		}.Build(), &preserved)
		Expect(err).ToNot(HaveOccurred())
		Expect(preserved.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("owner", "updated"))
		preservedRef := preserved.GetObject().GetSpecDefaults().GetSshKey()
		Expect(preservedRef.GetId()).To(Equal(protectedID))
		Expect(preservedRef.GetName()).To(Equal(protectedName))
		Expect(preservedRef.GetProject()).To(Equal("system"))

		labelRequest := publicv1.ClusterTemplate_builder{
			Id: created.GetObject().GetId(),
			Metadata: publicv1.Metadata_builder{
				Name:   created.GetObject().GetMetadata().GetName(),
				Labels: map[string]string{"owner": "public-update"},
			}.Build(),
		}.Build()
		labelContext := trackPublicSecretReferenceInputs(withPublicAPIView(ctx), labelRequest, nil)
		mergedLabelUpdate := proto.Clone(created.GetObject()).(*privatev1.ClusterTemplate)
		mergedLabelUpdate.GetMetadata().SetLabels(map[string]string{"owner": "public-update"})
		labelUpdate := &privatev1.ClusterTemplatesUpdateResponse{}
		err = server.Update(labelContext, privatev1.ClusterTemplatesUpdateRequest_builder{
			Object: mergedLabelUpdate,
		}.Build(), &labelUpdate)
		Expect(err).ToNot(HaveOccurred())
		Expect(labelUpdate.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("owner", "public-update"))

		sameReferenceRequest := publicv1.ClusterTemplate_builder{
			Id: created.GetObject().GetId(),
			SpecDefaults: publicv1.ClusterTemplateSpecDefaults_builder{
				SshKey: publicv1.SecretReference_builder{Id: protectedID}.Build(),
			}.Build(),
		}.Build()
		sameReferenceContext := trackPublicSecretReferenceInputs(withPublicAPIView(ctx), sameReferenceRequest, nil)
		mergedSameReference := proto.Clone(labelUpdate.GetObject()).(*privatev1.ClusterTemplate)
		var sameReferenceResponse *privatev1.ClusterTemplatesUpdateResponse
		err = server.Update(sameReferenceContext, privatev1.ClusterTemplatesUpdateRequest_builder{
			Object: mergedSameReference,
		}.Build(), &sameReferenceResponse)
		Expect(err).To(HaveOccurred())
		Expect(sameReferenceResponse).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(status.Convert(err).Message()).ToNot(ContainSubstring(protectedID))

		for _, testCase := range []struct {
			name string
			ref  *privatev1.SecretReference
		}{
			{name: "reference", ref: ordinaryRef},
			{name: "project", ref: privatev1.SecretReference_builder{
				Id: protectedID, Name: protectedName, Project: "another-project",
			}.Build()},
		} {
			By(testCase.name)
			var response *privatev1.ClusterTemplatesUpdateResponse
			err = server.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:           created.GetObject().GetId(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{SshKey: testCase.ref}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec_defaults.ssh_key"}},
			}.Build(), &response)
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			stored := &privatev1.ClusterTemplatesGetResponse{}
			err = server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{Id: created.GetObject().GetId()}.Build(), &stored)
			Expect(err).ToNot(HaveOccurred())
			storedRef := stored.GetObject().GetSpecDefaults().GetSshKey()
			Expect(storedRef.GetId()).To(Equal(protectedID))
			Expect(storedRef.GetName()).To(Equal(protectedName))
			Expect(storedRef.GetProject()).To(Equal("system"))
		}
	})

	It("repairs a missing stored Secret reference only with an explicit visible replacement", func() {
		created, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "missing-secret-reference-update",
			Metadata: privatev1.Metadata_builder{
				Name: "missing-secret-reference-update", Tenant: testTenant,
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
				SshKey: privatev1.SecretReference_builder{Id: "deleted-secret-id"}.Build(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		for _, testCase := range []struct {
			name string
			ref  *privatev1.SecretReference
			code codes.Code
		}{
			{name: "omitted reference", code: codes.Internal},
			{name: "protected replacement", ref: protectedRef, code: codes.NotFound},
			{name: "ordinary replacement", ref: ordinaryRef, code: codes.OK},
		} {
			By(testCase.name)
			response := &privatev1.ClusterTemplatesUpdateResponse{}
			err = server.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: created.GetObject().GetId(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						SshKey: testCase.ref,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec_defaults.ssh_key"}},
			}.Build(), &response)
			Expect(status.Code(err)).To(Equal(testCase.code))
			stored, err := server.dao.Get().SetId(created.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			expectedID := "deleted-secret-id"
			if testCase.code == codes.OK {
				expectedID = ordinaryID
			}
			Expect(stored.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(expectedID))
		}
	})

	It("preserves an ID-only protected reference when its owner has a project", func() {
		created, err := server.dao.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: "id-only-protected-secret-reference-update",
			Metadata: privatev1.Metadata_builder{
				Name:   "id-only-protected-secret-reference-update",
				Tenant: testTenant, Project: "apps",
			}.Build(),
			SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
				SshKey: privatev1.SecretReference_builder{Id: protectedID}.Build(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		preserved := &privatev1.ClusterTemplatesUpdateResponse{}
		err = server.Update(withPublicAPIView(ctx), privatev1.ClusterTemplatesUpdateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id: created.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{"owner": "updated"},
				}.Build(),
				SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
					SshKey: privatev1.SecretReference_builder{}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "spec_defaults.ssh_key"}},
		}.Build(), &preserved)
		Expect(err).ToNot(HaveOccurred())
		Expect(preserved.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("owner", "updated"))
		Expect(preserved.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal(protectedID))
		Expect(preserved.GetObject().GetSpecDefaults().GetSshKey().GetName()).To(BeEmpty())
		Expect(preserved.GetObject().GetSpecDefaults().GetSshKey().GetProject()).To(BeEmpty())

		publicResponse, err := publicServer.Get(ctx, publicv1.ClusterTemplatesGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		publicRef := publicResponse.GetObject().GetSpecDefaults().GetSshKey()
		Expect(publicRef).ToNot(BeNil())
		Expect(publicRef.GetId()).To(BeEmpty())
		Expect(publicRef.GetName()).To(BeEmpty())
		Expect(publicRef.GetProject()).To(BeEmpty())
	})
})

var _ = Describe("Generic server filtering", func() {
	It("Classifies a filter-translate failure as InvalidArgument, not Internal", func() {
		// Build a server whose filter descriptor is restricted to a message that doesn't have a 'title' field.
		server, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetFilterDesc((*privatev1.Tenant)(nil).ProtoReflect().Descriptor()).
			Build()
		Expect(err).ToNot(HaveOccurred())

		response := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(
			ctx,
			privatev1.BareMetalInstanceTemplatesListRequest_builder{
				Filter: new("this.title == 'x'"),
			}.Build(),
			&response,
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})
})

var _ = Describe("Generic server dry run", func() {
	var server *GenericServer[*privatev1.BareMetalInstanceTemplate]

	BeforeEach(func() {
		var err error
		server, err = NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	It("Assigns creator and tenant to the object", func() {
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err := server.Create(
			dryRunCtx(),
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "my-dry-run-object",
					}.Build(),
				}.Build(),
			}.Build(),
			&response,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetObject()).ToNot(BeNil())
		Expect(response.GetObject().GetMetadata().GetName()).To(Equal("my-dry-run-object"))
		Expect(response.GetObject().GetMetadata().GetCreator()).To(Equal("system"))
		Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
	})

	It("Validates metadata and rejects invalid labels", func() {
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err := server.Create(
			dryRunCtx(),
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "valid-name",
						Labels: map[string]string{"!!!invalid": "value"},
					}.Build(),
				}.Build(),
			}.Build(),
			&response,
		)
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})

	It("Does not persist the object", func() {
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err := server.Create(
			dryRunCtx(),
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "dry-run-no-persist",
					}.Build(),
				}.Build(),
			}.Build(),
			&response,
		)
		Expect(err).ToNot(HaveOccurred())

		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = server.List(ctx,
			privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(),
			&listResponse,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(0)))
	})

	It("Does not persist objects", func() {
		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err := server.Create(
			dryRunCtx(),
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "dry-run-no-events",
					}.Build(),
				}.Build(),
			}.Build(),
			&response,
		)
		Expect(err).ToNot(HaveOccurred())
	})

	It("Persists normally when header value is false", func() {
		srv, err := NewGenericServer[*privatev1.BareMetalInstanceTemplate]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		falseCtx := grpcmetadata.NewIncomingContext(ctx,
			grpcmetadata.Pairs(DryRunMetadataKey, "false"))

		response := &privatev1.BareMetalInstanceTemplatesCreateResponse{}
		err = srv.Create(
			falseCtx,
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "not-a-dry-run",
					}.Build(),
				}.Build(),
			}.Build(),
			&response,
		)
		Expect(err).ToNot(HaveOccurred())

		listResponse := &privatev1.BareMetalInstanceTemplatesListResponse{}
		err = srv.List(ctx,
			privatev1.BareMetalInstanceTemplatesListRequest_builder{}.Build(),
			&listResponse,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(1)))
	})

	Describe("Status field protection", func() {
		It("clears status on public API Create but preserves it on private API Create", func() {
			server, err := NewGenericServer[*privatev1.Subnet]().
				SetLogger(logger).
				SetService(privatev1.Subnets_ServiceDesc.ServiceName).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Public API Create with status - should be cleared
			publicObject := privatev1.Subnet_builder{
				Id: "public_create_status_cleared",
				Metadata: privatev1.Metadata_builder{
					Name: "public-create-status-cleared",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_READY,
					Hub:   "malicious-hub",
				}.Build(),
			}.Build()
			publicObject.GetSpec().SetIpv4Cidr("10.0.0.0/24")

			publicCreateResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(withPublicAPIView(ctx), privatev1.SubnetsCreateRequest_builder{
				Object: publicObject,
			}.Build(), &publicCreateResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(publicCreateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_UNSPECIFIED))
			Expect(publicCreateResponse.GetObject().GetStatus().GetHub()).To(BeEmpty())

			// Private API Create with status - should be preserved (controllers can set status)
			privateObject := privatev1.Subnet_builder{
				Id: "private_create_status_preserved",
				Metadata: privatev1.Metadata_builder{
					Name: "private-create-status-preserved",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-2"}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_PENDING,
					Hub:   "controller-hub",
				}.Build(),
			}.Build()
			privateObject.GetSpec().SetIpv4Cidr("10.0.1.0/24")

			privateCreateResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: privateObject,
			}.Build(), &privateCreateResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(privateCreateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_PENDING))
			Expect(privateCreateResponse.GetObject().GetStatus().GetHub()).To(Equal("controller-hub"))
		})

		It("restores status on public API Update when status not in mask", func() {
			server, err := NewGenericServer[*privatev1.Subnet]().
				SetLogger(logger).
				SetService(privatev1.Subnets_ServiceDesc.ServiceName).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create subnet
			createObject := privatev1.Subnet_builder{
				Id: "status_restore_test",
				Metadata: privatev1.Metadata_builder{
					Name: "status-restore-test",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
			}.Build()
			createObject.GetSpec().SetIpv4Cidr("10.0.0.0/24")

			createResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: createObject,
			}.Build(), &createResponse)
			Expect(err).ToNot(HaveOccurred())

			// Controller sets status via private API
			controllerUpdateResponse := &privatev1.SubnetsUpdateResponse{}
			err = server.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
				Object: privatev1.Subnet_builder{
					Id: createResponse.GetObject().GetId(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "hub-123",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.hub"}},
			}.Build(), &controllerUpdateResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(controllerUpdateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
			Expect(controllerUpdateResponse.GetObject().GetStatus().GetHub()).To(Equal("hub-123"))

			// User tries to modify spec via public API with spoofed status - status should be restored from DB
			userUpdateObject := privatev1.Subnet_builder{
				Id: createResponse.GetObject().GetId(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_FAILED,
					Hub:   "malicious-hub",
				}.Build(),
			}.Build()
			userUpdateObject.GetSpec().SetIpv4Cidr("10.0.2.0/24")

			userUpdateResponse := &privatev1.SubnetsUpdateResponse{}
			err = server.Update(withPublicAPIView(ctx), privatev1.SubnetsUpdateRequest_builder{
				Object:     userUpdateObject,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.ipv4_cidr"}},
			}.Build(), &userUpdateResponse)
			Expect(err).ToNot(HaveOccurred())
			// Status should be restored from DB, not spoofed value
			Expect(userUpdateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
			Expect(userUpdateResponse.GetObject().GetStatus().GetHub()).To(Equal("hub-123"))
		})

		It("rejects public API Update with status in mask", func() {
			server, err := NewGenericServer[*privatev1.Subnet]().
				SetLogger(logger).
				SetService(privatev1.Subnets_ServiceDesc.ServiceName).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create subnet
			createObject := privatev1.Subnet_builder{
				Id: "status_mask_reject_test",
				Metadata: privatev1.Metadata_builder{
					Name: "status-mask-reject-test",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
			}.Build()
			createObject.GetSpec().SetIpv4Cidr("10.0.0.0/24")

			createResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: createObject,
			}.Build(), &createResponse)
			Expect(err).ToNot(HaveOccurred())

			// User tries to update status via public API with explicit mask
			var updateResponse privatev1.SubnetsUpdateResponse
			err = server.Update(withPublicAPIView(ctx), privatev1.SubnetsUpdateRequest_builder{
				Object: privatev1.Subnet_builder{
					Id: createResponse.GetObject().GetId(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "user-hub",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
			}.Build(), &updateResponse)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("OUTPUT_ONLY"))
		})

		It("rejects public API Update with malformed status paths in mask", func() {
			server, err := NewGenericServer[*privatev1.Subnet]().
				SetLogger(logger).
				SetService(privatev1.Subnets_ServiceDesc.ServiceName).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create subnet
			createObject := privatev1.Subnet_builder{
				Id: "malformed_path_test",
				Metadata: privatev1.Metadata_builder{
					Name: "malformed-path-test",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
			}.Build()
			createObject.GetSpec().SetIpv4Cidr("10.0.0.0/24")

			createResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: createObject,
			}.Build(), &createResponse)
			Expect(err).ToNot(HaveOccurred())

			// Test various malformed paths that should all be rejected
			malformedPaths := []string{
				"status. state",  // space after dot
				"status..state",  // double dots
				" status.state ", // leading/trailing spaces
				"status. hub",    // space after dot
				"status",         // just "status"
				" status ",       // status with spaces
			}

			for _, path := range malformedPaths {
				var updateResponse privatev1.SubnetsUpdateResponse
				err = server.Update(withPublicAPIView(ctx), privatev1.SubnetsUpdateRequest_builder{
					Object: privatev1.Subnet_builder{
						Id: createResponse.GetObject().GetId(),
						Status: privatev1.SubnetStatus_builder{
							State: privatev1.SubnetState_SUBNET_STATE_READY,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
				}.Build(), &updateResponse)
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "path: %q", path)
				Expect(err.Error()).To(ContainSubstring("OUTPUT_ONLY"), "path: %q", path)
			}
		})

		It("allows private API Update with status in mask", func() {
			server, err := NewGenericServer[*privatev1.Subnet]().
				SetLogger(logger).
				SetService(privatev1.Subnets_ServiceDesc.ServiceName).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create subnet
			createObject := privatev1.Subnet_builder{
				Id: "private_status_update",
				Metadata: privatev1.Metadata_builder{
					Name: "private-status-update",
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				}.Build(),
			}.Build()
			createObject.GetSpec().SetIpv4Cidr("10.0.0.0/24")

			createResponse := &privatev1.SubnetsCreateResponse{}
			err = server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: createObject,
			}.Build(), &createResponse)
			Expect(err).ToNot(HaveOccurred())

			// Controller updates status via private API - should succeed
			updateResponse := &privatev1.SubnetsUpdateResponse{}
			err = server.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
				Object: privatev1.Subnet_builder{
					Id: createResponse.GetObject().GetId(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "hub-456",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.hub"}},
			}.Build(), &updateResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
			Expect(updateResponse.GetObject().GetStatus().GetHub()).To(Equal("hub-456"))

			// Verify the status persisted
			getResponse := &privatev1.SubnetsGetResponse{}
			err = server.Get(ctx, privatev1.SubnetsGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build(), &getResponse)
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
			Expect(getResponse.GetObject().GetStatus().GetHub()).To(Equal("hub-456"))
		})
	})
})
