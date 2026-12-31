/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Documents server", func() {
	var (
		privateServer *PrivateDocumentsServer
		publicServer  *DocumentsServer
		evaluator     *auth.MockAuthorizationEvaluator
		ownerProject  = "documents-owner-project"
	)

	ptr := func(value string) *string {
		return &value
	}

	newDocumentWithOwner := func(
		name string,
		fallback *string,
		variants map[string]*privatev1.DocumentVariant,
		owner *privatev1.DocumentOwner,
	) *privatev1.Document {
		return privatev1.Document_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   name,
				Tenant: testTenant,
			}.Build(),
			Spec: privatev1.DocumentSpec_builder{
				Owner:    owner,
				Fallback: fallback,
				Variants: variants,
			}.Build(),
		}.Build()
	}

	projectOwner := func() *privatev1.DocumentOwner {
		return privatev1.DocumentOwner_builder{
			Project: privatev1.DocumentProjectOwner_builder{
				Id:   ownerProject,
				Name: "ignored-name",
			}.Build(),
		}.Build()
	}

	newDocumentWith := func(name string, fallback *string, variants map[string]*privatev1.DocumentVariant) *privatev1.Document {
		return newDocumentWithOwner(name, fallback, variants, projectOwner())
	}

	newTitleDocument := func(name, fallback string, titles map[string]string) *privatev1.Document {
		var fallbackPtr *string
		if fallback != "" {
			fallbackPtr = ptr(fallback)
		}
		variants := make(map[string]*privatev1.DocumentVariant, len(titles))
		for key, title := range titles {
			variants[key] = newVariant(title, "# "+title)
		}
		return newDocumentWith(name, fallbackPtr, variants)
	}

	newDocument := func(title string) *privatev1.Document {
		return newTitleDocument("guide", "en-US", map[string]string{"en-US": title})
	}

	documentCount := func(name string) int {
		response, err := privateServer.List(ctx, privatev1.DocumentsListRequest_builder{
			Filter: ptr(fmt.Sprintf("this.metadata.name == '%s'", name)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		return int(response.GetTotal())
	}

	newExactAggregateDocument := func(name string) *privatev1.Document {
		variants, fallback := newExactAggregateVariants()
		return newDocumentWith(name, &fallback, variants)
	}

	BeforeEach(func() {
		var err error
		seedTenantProject(testTenant, ownerProject)
		ctx = documentOwnerTestContext(ctx)
		evaluator = auth.NewMockAuthorizationEvaluator(ctrl)
		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenants: []string{testTenant},
			}, nil).
			AnyTimes()

		privateServer, err = NewPrivateDocumentsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetEvaluator(evaluator).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicServer, err = NewDocumentsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetEvaluator(evaluator).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	It("supports private CRUD and Signal", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocument("Guide"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		Expect(created.GetId()).ToNot(BeEmpty())
		Expect(created.GetSpec().GetFallback()).To(Equal("en-US"))
		Expect(created.GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))

		listResponse, err := privateServer.List(ctx, privatev1.DocumentsListRequest_builder{
			Filter: ptr("this.metadata.name == 'guide'"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetItems()).To(HaveLen(1))
		Expect(listResponse.GetItems()[0].GetId()).To(Equal(created.GetId()))

		updated := newDocument("Updated guide")
		updated.SetId(created.GetId())
		updateResponse, err := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: updated,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResponse.GetObject().GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Updated guide"))
		Expect(updateResponse.GetObject().GetMetadata().GetVersion()).To(BeNumerically(">", created.GetMetadata().GetVersion()))

		deleteResponse, err := privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteResponse).ToNot(BeNil())

		_, err = privateServer.Signal(ctx, privatev1.DocumentsSignalRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.Unimplemented))
	})

	It("creates, links, and unlinks a document through its real owner", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocument("Guide"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		projects := fixtureDAO[*privatev1.Project]()
		linked, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(linked.GetObject().GetMetadata().GetDescription()).To(Equal(created.GetId()))
		Expect(created.GetMetadata().GetTenant()).To(Equal(testTenant))
		Expect(created.GetSpec().GetOwner().GetProject().GetId()).To(Equal(ownerProject))
		Expect(created.GetSpec().GetOwner().GetProject().GetName()).To(Equal(ownerProject))

		deleteResponse, err := privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteResponse).ToNot(BeNil())

		cleared, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(cleared.GetObject().GetMetadata().HasDescription()).To(BeFalse())
	})

	It("keeps the owner link until a finalized Document is archived", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newTitleDocument("finalized-guide", "en-US", map[string]string{"en-US": "Guide"}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		finalizing := newTitleDocument("finalized-guide", "en-US", map[string]string{"en-US": "Guide"})
		finalizing.SetId(created.GetId())
		finalizing.GetMetadata().SetFinalizers([]string{"documents-owner-test"})
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object:     finalizing,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
			Lock:       true,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		afterDelete, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(afterDelete.GetObject().GetMetadata().GetFinalizers()).To(HaveLen(1))

		projects := fixtureDAO[*privatev1.Project]()
		linked, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(linked.GetObject().GetMetadata().GetDescription()).To(Equal(created.GetId()))

		currentResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		releasing := currentResponse.GetObject()
		releasing.GetMetadata().SetFinalizers(nil)
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object:     releasing,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
			Lock:       true,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))

		cleared, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(cleared.GetObject().GetMetadata().HasDescription()).To(BeFalse())

		replacement, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newTitleDocument("replacement-guide", "en-US", map[string]string{"en-US": "Replacement"}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(replacement.GetObject().GetId()).ToNot(Equal(created.GetId()))
	})

	It("rejects a second document for the same owner", func() {
		first, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newTitleDocument("first-guide", "en-US", map[string]string{"en-US": "Guide"}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newTitleDocument("second-guide", "en-US", map[string]string{"en-US": "Second"}),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.AlreadyExists))
		Expect(documentCount("second-guide")).To(Equal(0))

		projects := fixtureDAO[*privatev1.Project]()
		linked, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(linked.GetObject().GetMetadata().GetDescription()).To(Equal(first.GetObject().GetId()))
	})

	It("rejects Create when the caller cannot update the owner", func() {
		denyingEvaluator := auth.NewMockAuthorizationEvaluator(ctrl)
		denyingEvaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&auth.AuthzDecision{Allowed: false}, nil).
			AnyTimes()
		denyingServer, err := NewPrivateDocumentsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetEvaluator(denyingEvaluator).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = denyingServer.Create(documentOwnerTestContext(ctx), privatev1.DocumentsCreateRequest_builder{
			Object: newTitleDocument("denied-guide", "en-US", map[string]string{"en-US": "Guide"}),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(documentCount("denied-guide")).To(Equal(0))

		projects := fixtureDAO[*privatev1.Project]()
		owner, err := projects.Get().SetId(ownerProject).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(owner.GetObject().GetMetadata().HasDescription()).To(BeFalse())
	})

	It("requires a typed owner identifier on Create", func() {
		missingOwner := newDocument("Guide")
		missingOwner.GetSpec().ClearOwner()
		_, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: missingOwner,
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("exactly one document owner branch is required"))

		nameOnlyOwner := privatev1.DocumentOwner_builder{
			Project: privatev1.DocumentProjectOwner_builder{Name: "name-only"}.Build(),
		}.Build()
		nameOnly := newDocumentWithOwner(
			"guide", ptr("en-US"),
			map[string]*privatev1.DocumentVariant{"en-US": newVariant("Guide", "# Guide")},
			nameOnlyOwner,
		)
		_, err = privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: nameOnly,
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("document owner identifier is required"))
		Expect(documentCount("guide")).To(Equal(0))
	})

	It("keeps the stored cluster owner immutable", func() {
		cluster := seedClusterInProject(ownerProject)
		clusterOwner := privatev1.DocumentOwner_builder{
			Cluster: privatev1.DocumentClusterOwner_builder{
				Id:   cluster.GetId(),
				Name: "ignored-name",
			}.Build(),
		}.Build()
		seed := newDocumentWithOwner(
			"cluster-owner", ptr("en-US"),
			map[string]*privatev1.DocumentVariant{"en-US": newVariant("Guide", "# Guide")},
			clusterOwner,
		)
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: seed,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		masked := newDocumentWithOwner(
			"cluster-owner", ptr("en-US"),
			map[string]*privatev1.DocumentVariant{"en-US": newVariant("Changed", "# Changed")},
			privatev1.DocumentOwner_builder{
				Cluster: privatev1.DocumentClusterOwner_builder{Id: "other-cluster"}.Build(),
			}.Build(),
		)
		masked.SetId(created.GetId())
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object:     masked,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.owner.cluster.id"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("owner fields are immutable"))

		maskless := newDocumentWithOwner(
			"cluster-owner", ptr("en-US"),
			map[string]*privatev1.DocumentVariant{"en-US": newVariant("Changed", "# Changed")},
			privatev1.DocumentOwner_builder{
				ComputeInstance: privatev1.DocumentComputeInstanceOwner_builder{
					Id:   "compute-instance-id",
					Name: "compute-instance",
				}.Build(),
			}.Build(),
		)
		maskless.SetId(created.GetId())
		maskless.GetMetadata().SetProject(ownerProject)
		updateResponse, err := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: maskless,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		updated := updateResponse.GetObject()
		Expect(updated.GetSpec().GetOwner().GetCluster().GetId()).To(Equal(cluster.GetId()))
		Expect(updated.GetSpec().GetOwner().GetCluster().GetName()).To(Equal(cluster.GetMetadata().GetName()))

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		stored := getResponse.GetObject()
		Expect(stored.GetSpec().GetOwner().GetCluster().GetId()).To(Equal(cluster.GetId()))
		Expect(stored.GetSpec().GetOwner().GetComputeInstance()).To(BeNil())
	})

	It("returns public List and Get through the owner-aware private delegate", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocument("Guide"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		getResponse, err := publicServer.Get(ctx, publicv1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetId()).To(Equal(created.GetId()))
		Expect(getResponse.GetObject().GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))
		Expect(getResponse.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))

		listResponse, err := publicServer.List(ctx, publicv1.DocumentsListRequest_builder{
			Filter: ptr("this.metadata.name == 'guide'"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetTotal()).To(Equal(int32(1)))
		Expect(listResponse.GetItems()).To(HaveLen(1))
		Expect(listResponse.GetItems()[0].GetId()).To(Equal(created.GetId()))
		Expect(listResponse.GetItems()[0].GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))
	})

	It("rejects Document tenant and project changes on Update", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocument("Guide"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		update := newDocument("Changed")
		update.SetId(created.GetId())
		update.GetMetadata().SetTenant("other-tenant")
		update.GetMetadata().SetProject("other-project")
		err = suiteTx.Savepoint(ctx, func(savepointCtx context.Context) error {
			_, updateErr := privateServer.Update(savepointCtx, privatev1.DocumentsUpdateRequest_builder{
				Object: update,
			}.Build())
			return updateErr
		})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fields 'metadata.project' and 'metadata.tenant' are immutable"))

		storedResponse, storedErr := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(storedErr).ToNot(HaveOccurred())
		stored := storedResponse.GetObject()
		Expect(stored.GetMetadata().GetTenant()).To(Equal(testTenant))
		Expect(stored.GetMetadata().GetProject()).To(BeEmpty())
		Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
	})

	It("canonicalizes variant keys and fallback on Create", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("canonical", ptr("en-us"), map[string]*privatev1.DocumentVariant{
				"en-us": newVariant("Guide", "# Guide"),
				"es-es": newVariant("Guía", "# Guía"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		Expect(created.GetSpec().GetFallback()).To(Equal("en-US"))
		Expect(created.GetSpec().GetVariants()).To(HaveKey("en-US"))
		Expect(created.GetSpec().GetVariants()).To(HaveKey("es-ES"))
		Expect(created.GetSpec().GetVariants()).NotTo(HaveKey("en-us"))
		Expect(created.GetSpec().GetVariants()).NotTo(HaveKey("es-es"))
	})

	It("defaults Create fallback to the first English variant", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("default-fallback", nil, map[string]*privatev1.DocumentVariant{
				"en-GB": newVariant("Guide", "# Guide"),
				"en-US": newVariant("Guide", "# Guide"),
				"es-ES": newVariant("Guía", "# Guía"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(createResponse.GetObject().GetSpec().GetFallback()).To(Equal("en-GB"))
	})

	maskedUpdate := func(
		seed, update *privatev1.Document,
		maskPath string,
	) (*privatev1.Document, *privatev1.Document, error) {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: seed,
		}.Build())
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		update.SetId(created.GetId())
		updateResponse, updateErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object:     update,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{maskPath}},
		}.Build())
		return created, updateResponse.GetObject(), updateErr
	}

	DescribeTable("masked variant updates",
		func(
			seed, update *privatev1.Document,
			maskPath, expectedError string,
			expectedTitles map[string]string,
		) {
			created, updated, updateErr := maskedUpdate(seed, update, maskPath)

			if expectedError != "" {
				Expect(status.Code(updateErr)).To(Equal(codes.InvalidArgument))
				Expect(updateErr.Error()).To(ContainSubstring(expectedError))

				storedResponse, storedErr := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(storedErr).ToNot(HaveOccurred())
				stored := storedResponse.GetObject()

				Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
				Expect(stored.GetSpec().GetFallback()).To(Equal(seed.GetSpec().GetFallback()))
				Expect(stored.GetSpec().GetVariants()).To(HaveLen(len(seed.GetSpec().GetVariants())))
				for key, variant := range seed.GetSpec().GetVariants() {
					Expect(stored.GetSpec().GetVariants()).To(HaveKey(key))
					Expect(stored.GetSpec().GetVariants()[key].GetTitle()).To(Equal(variant.GetTitle()))
					Expect(stored.GetSpec().GetVariants()[key].GetContent()).To(Equal(variant.GetContent()))
				}
				return
			}

			Expect(updateErr).ToNot(HaveOccurred())
			Expect(updated.GetSpec().GetFallback()).To(Equal(seed.GetSpec().GetFallback()))
			Expect(updated.GetSpec().GetVariants()).To(HaveLen(len(expectedTitles)))
			for key, title := range expectedTitles {
				Expect(updated.GetSpec().GetVariants()).To(HaveKey(key))
				Expect(updated.GetSpec().GetVariants()[key].GetTitle()).To(Equal(title))
			}
		},
		Entry("canonicalizes masked variant keys before merging",
			newTitleDocument("masked-canonical-key", "en-US", map[string]string{"en-US": "Guide"}),
			newTitleDocument("masked-canonical-key", "", map[string]string{"en-us": "Updated guide"}),
			"spec.variants.en-us",
			"",
			map[string]string{"en-US": "Updated guide"},
		),
		Entry("updates a masked variant when the mask key is canonical and the payload key is not",
			newTitleDocument("masked-canonical-payload-key", "es-ES", map[string]string{
				"en-US": "Guide",
				"es-ES": "Guía",
			}),
			newTitleDocument("masked-canonical-payload-key", "", map[string]string{
				"en-us": "Updated guide",
			}),
			"spec.variants.en-US",
			"",
			map[string]string{
				"en-US": "Updated guide",
				"es-ES": "Guía",
			},
		),
		Entry("rejects masked variant payload keys that canonicalize to duplicates",
			newTitleDocument("masked-canonical-conflict", "es-ES", map[string]string{
				"en-US": "Guide",
				"es-ES": "Guía",
			}),
			newTitleDocument("masked-canonical-conflict", "", map[string]string{
				"en-US": "Updated guide",
				"en-us": "Updated guide",
			}),
			"spec.variants.en-US",
			`variant keys "en-US" and "en-us" canonicalize to duplicate language tag "en-US"`,
			nil,
		),
		Entry("rejects masked paths below a variant",
			newTitleDocument("masked-nested-path", "es-ES", map[string]string{
				"en-US": "Guide",
				"es-ES": "Guía",
			}),
			newTitleDocument("masked-nested-path", "", map[string]string{"en-us": "Updated guide"}),
			"spec.variants.en-US.title",
			`field mask path "spec.variants.en-US.title" is not supported; `+
				`update the complete variant with "spec.variants.en-US"`,
			nil,
		),
	)

	It("adds one variant without replacing the stored variants", func() {
		seed := newTitleDocument("masked-add-variant", "en-US", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
		})
		update := newTitleDocument("masked-add-variant", "", map[string]string{
			"fr-FR": "Guide français",
		})

		created, updated, err := maskedUpdate(seed, update, "spec.variants.fr-FR")
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion() + 1))
		Expect(updated.GetSpec().GetVariants()).To(HaveLen(3))
		for key, variant := range created.GetSpec().GetVariants() {
			Expect(updated.GetSpec().GetVariants()).To(HaveKey(key))
			Expect(updated.GetSpec().GetVariants()[key].GetTitle()).To(Equal(variant.GetTitle()))
			Expect(bytes.Equal(updated.GetSpec().GetVariants()[key].GetContent(), variant.GetContent())).To(BeTrue())
		}
		Expect(updated.GetSpec().GetVariants()["fr-FR"].GetTitle()).To(Equal("Guide français"))
	})

	It("deletes only the masked variant", func() {
		seed := newTitleDocument("masked-delete-variant", "en-US", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
			"fr-FR": "Guide français",
		})
		update := newTitleDocument("masked-delete-variant", "", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
		})

		created, updated, err := maskedUpdate(seed, update, "spec.variants.fr-FR")
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion() + 1))
		Expect(updated.GetSpec().GetVariants()).To(HaveLen(2))
		Expect(updated.GetSpec().GetVariants()).ToNot(HaveKey("fr-FR"))
		for key, variant := range created.GetSpec().GetVariants() {
			if key == "fr-FR" {
				continue
			}
			Expect(updated.GetSpec().GetVariants()).To(HaveKey(key))
			Expect(updated.GetSpec().GetVariants()[key].GetTitle()).To(Equal(variant.GetTitle()))
			Expect(bytes.Equal(updated.GetSpec().GetVariants()[key].GetContent(), variant.GetContent())).To(BeTrue())
		}

		storedResponse, storedErr := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(storedErr).ToNot(HaveOccurred())
		stored := storedResponse.GetObject()
		Expect(stored.GetSpec().GetVariants()).To(HaveLen(2))
		Expect(stored.GetSpec().GetVariants()).ToNot(HaveKey("fr-FR"))
		Expect(stored.GetMetadata().GetVersion()).To(Equal(updated.GetMetadata().GetVersion()))
	})

	It("does not delete variants omitted from a masked update", func() {
		seed := newTitleDocument("masked-omitted-variants", "en-US", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
		})
		update := newTitleDocument("masked-omitted-variants", "es-ES", map[string]string{
			"en-US": "Guide",
		})

		created, updated, err := maskedUpdate(seed, update, "spec.fallback")
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion() + 1))
		Expect(updated.GetSpec().GetFallback()).To(Equal("es-ES"))
		Expect(updated.GetSpec().GetVariants()).To(HaveLen(2))
		for key, variant := range created.GetSpec().GetVariants() {
			Expect(updated.GetSpec().GetVariants()).To(HaveKey(key))
			Expect(updated.GetSpec().GetVariants()[key].GetTitle()).To(Equal(variant.GetTitle()))
			Expect(bytes.Equal(updated.GetSpec().GetVariants()[key].GetContent(), variant.GetContent())).To(BeTrue())
		}
	})

	It("requires same-update fallback replacement when deleting the fallback variant", func() {
		seed := newTitleDocument("masked-fallback-replacement", "en-US", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
		})
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: seed,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		firstUpdate := newTitleDocument("masked-fallback-replacement", "", map[string]string{
			"es-ES": "Guía",
		})
		firstUpdate.SetId(created.GetId())
		_, firstErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: firstUpdate,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.en-US"},
			},
		}.Build())
		Expect(status.Code(firstErr)).To(Equal(codes.InvalidArgument))
		Expect(firstErr.Error()).To(ContainSubstring(`fallback "en-US" does not match any variant`))

		secondUpdate := newTitleDocument("masked-fallback-replacement", "es-ES", map[string]string{
			"es-ES": "Guía",
		})
		secondUpdate.SetId(created.GetId())
		secondResponse, secondErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: secondUpdate,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.en-US", "spec.fallback"},
			},
		}.Build())
		Expect(secondErr).ToNot(HaveOccurred())
		updated := secondResponse.GetObject()
		Expect(updated.GetSpec().GetFallback()).To(Equal("es-ES"))
		Expect(updated.GetSpec().GetVariants()).To(HaveLen(1))
		Expect(updated.GetSpec().GetVariants()).To(HaveKey("es-ES"))
		Expect(updated.GetSpec().GetVariants()["es-ES"].GetTitle()).To(Equal("Guía"))
	})

	It("rejects deleting the last variant and allows deleting the document", func() {
		seed := newTitleDocument("masked-last-variant", "en-US", map[string]string{
			"en-US": "Guide",
		})
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: seed,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		update := newDocumentWith("masked-last-variant", nil, map[string]*privatev1.DocumentVariant{})
		update.SetId(created.GetId())
		_, updateErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: update,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.en-US"},
			},
		}.Build())
		Expect(status.Code(updateErr)).To(Equal(codes.InvalidArgument))
		Expect(updateErr.Error()).To(ContainSubstring("validation failed"))

		storedResponse, storedErr := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(storedErr).ToNot(HaveOccurred())
		stored := storedResponse.GetObject()
		Expect(stored.GetSpec().GetVariants()).To(HaveLen(1))
		Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))

		deleteResponse, deleteErr := privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(deleteErr).ToNot(HaveOccurred())
		Expect(deleteResponse).ToNot(BeNil())

		_, getErr := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	})

	It("rejects a stale locked variant update and succeeds after refreshing the version", func() {
		seed := newTitleDocument("masked-stale-version", "en-US", map[string]string{
			"en-US": "Guide",
			"es-ES": "Guía",
		})
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: seed,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		firstUpdate := newTitleDocument("masked-stale-version", "", map[string]string{
			"en-US": "Updated guide",
		})
		firstUpdate.SetId(created.GetId())
		firstResponse, firstErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: firstUpdate,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.en-US"},
			},
		}.Build())
		Expect(firstErr).ToNot(HaveOccurred())
		fresh := firstResponse.GetObject()

		staleUpdate := newTitleDocument("masked-stale-version", "", map[string]string{
			"fr-FR": "Guide français",
		})
		staleUpdate.SetId(created.GetId())
		staleUpdate.GetMetadata().SetVersion(created.GetMetadata().GetVersion())
		_, staleErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: staleUpdate,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.fr-FR"},
			},
			Lock: true,
		}.Build())
		Expect(status.Code(staleErr)).To(Equal(codes.Aborted))

		retryUpdate := newTitleDocument("masked-stale-version", "", map[string]string{
			"fr-FR": "Guide français",
		})
		retryUpdate.SetId(created.GetId())
		retryUpdate.GetMetadata().SetVersion(fresh.GetMetadata().GetVersion())
		retryResponse, retryErr := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: retryUpdate,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.fr-FR"},
			},
			Lock: true,
		}.Build())
		Expect(retryErr).ToNot(HaveOccurred())
		updated := retryResponse.GetObject()
		Expect(updated.GetMetadata().GetVersion()).To(BeNumerically(">", fresh.GetMetadata().GetVersion()))
		Expect(updated.GetSpec().GetVariants()).To(HaveLen(3))
		Expect(updated.GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Updated guide"))
		Expect(updated.GetSpec().GetVariants()["es-ES"].GetTitle()).To(Equal("Guía"))
		Expect(updated.GetSpec().GetVariants()["fr-FR"].GetTitle()).To(Equal("Guide français"))
	})

	It("accepts a single-language document", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("single-language", ptr("de-CH"), map[string]*privatev1.DocumentVariant{
				"de-CH": newVariant("Leitfaden", "# Leitfaden"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(createResponse.GetObject().GetSpec().GetFallback()).To(Equal("de-CH"))
	})

	It("round-trips authored CommonMark bytes unchanged", func() {
		content := []byte("# Guide\r\n\n  spaced  \n\n#\xC2\xA0heading\naccent: e\xCC\x81\n")
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("round-trip", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": privatev1.DocumentVariant_builder{
					Title:   "Guide",
					Content: content,
				}.Build(),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(bytes.Equal(getResponse.GetObject().GetSpec().GetVariants()["en-US"].GetContent(), content)).To(BeTrue())
	})

	DescribeTable("rejects invalid Create candidates without persisting them",
		func(name string, document *privatev1.Document, expectedError string) {
			_, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
				Object: document,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(expectedError))
			Expect(documentCount(name)).To(Equal(0))
		},
		Entry("rejects duplicate canonical keys", "duplicate",
			newDocumentWith("duplicate", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"EN-US": newVariant("Guide", "# Guide"),
				"en-us": newVariant("Guide", "# Guide"),
			}), `variant keys "EN-US" and "en-us" canonicalize to duplicate language tag "en-US"`),
		Entry("rejects deprecated and intermediate heploc spellings", "heploc-deprecated-intermediate",
			newDocumentWith("heploc-deprecated-intermediate", ptr("ja-Latn-alalc97"), map[string]*privatev1.DocumentVariant{
				"ja-Latn-hepburn-heploc":  newVariant("Guide", "# Guide"),
				"ja-Latn-hepburn-alalc97": newVariant("Guide", "# Guide"),
			}), `canonicalize to duplicate language tag "ja-Latn-alalc97"`),
		Entry("rejects deprecated and preferred heploc spellings", "heploc-deprecated-preferred",
			newDocumentWith("heploc-deprecated-preferred", ptr("ja-Latn-alalc97"), map[string]*privatev1.DocumentVariant{
				"ja-Latn-hepburn-heploc": newVariant("Guide", "# Guide"),
				"ja-Latn-alalc97":        newVariant("Guide", "# Guide"),
			}), `canonicalize to duplicate language tag "ja-Latn-alalc97"`),
		Entry("rejects intermediate and preferred heploc spellings", "heploc-intermediate-preferred",
			newDocumentWith("heploc-intermediate-preferred", ptr("ja-Latn-alalc97"), map[string]*privatev1.DocumentVariant{
				"ja-Latn-hepburn-alalc97": newVariant("Guide", "# Guide"),
				"ja-Latn-alalc97":         newVariant("Guide", "# Guide"),
			}), `canonicalize to duplicate language tag "ja-Latn-alalc97"`),
		Entry("rejects a dangling fallback", "dangling",
			newDocumentWith("dangling", ptr("pt-BR"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant("Guide", "# Guide"),
				"es-ES": newVariant("Guía", "# Guía"),
			}), `fallback "pt-BR" does not match any variant`),
		Entry("rejects a missing fallback without an English variant", "missing-fallback",
			newDocumentWith("missing-fallback", nil, map[string]*privatev1.DocumentVariant{
				"ja": newVariant("ガイド", "# ガイド"),
				"ko": newVariant("가이드", "# 가이드"),
			}), "fallback is required when no English variant exists"),
		Entry("rejects an empty document", "empty",
			newDocumentWith("empty", nil, map[string]*privatev1.DocumentVariant{}), "validation failed"),
		Entry("rejects a both-blank variant", "blank",
			newDocumentWith("blank", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant(" ", "  "),
			}), `variant "en-US" must have a title or content`),
		Entry("rejects an over-long title", "long-title",
			newDocumentWith("long-title", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant(strings.Repeat("é", 257), "# Guide"),
			}), `title for variant "en-US" exceeds 256 Unicode code points`),
		Entry("rejects over-limit content", "long-content",
			newDocumentWith("long-content", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant("Guide", strings.Repeat("a", 65537)),
			}), `content for variant "en-US" exceeds 65536 bytes`),
		Entry("rejects an over-limit aggregate document", "aggregate",
			newDocumentWith("aggregate", ptr("en"), newDocumentVariants(
				documentLanguageTags[:16],
				"Guide",
				strings.Repeat("a", maxDocumentVariantBytes),
			)), "document exceeds 1048576-byte aggregate limit"),
	)

	It("accepts boundary documents", func() {
		By("accepting a 256-code-point title")
		titleResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("title-boundary", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant(strings.Repeat("é", 256), "# Guide"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(utf8.RuneCountInString(titleResponse.GetObject().GetSpec().GetVariants()["en-US"].GetTitle())).To(Equal(256))
		_, err = privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: titleResponse.GetObject().GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		By("accepting 65,536-byte content")
		contentResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("content-boundary", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant("Guide", strings.Repeat("a", 65536)),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(contentResponse.GetObject().GetSpec().GetVariants()["en-US"].GetContent()).To(HaveLen(65536))
		_, err = privateServer.Delete(ctx, privatev1.DocumentsDeleteRequest_builder{
			Id: contentResponse.GetObject().GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		By("accepting a 1,048,576-byte aggregate document")
		aggregateResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newExactAggregateDocument("aggregate-boundary"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(aggregateResponse.GetObject().GetSpec().GetVariants()).To(HaveLen(16))
	})

	It("rejects an over-limit aggregate Update and leaves the stored document unchanged", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newExactAggregateDocument("aggregate-update-boundary"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		aggregateSize := len(created.GetSpec().GetFallback())
		for key, variant := range created.GetSpec().GetVariants() {
			aggregateSize += len(key) + len(variant.GetTitle()) + len(variant.GetContent())
		}
		Expect(aggregateSize).To(Equal(1048576))

		storedContent := created.GetSpec().GetVariants()["tr"].GetContent()
		updatedContent := append(bytes.Clone(storedContent), 'a')
		Expect(len(updatedContent)).To(BeNumerically("<=", 65536))

		updateObject := newDocumentWith("aggregate-update-boundary", nil, map[string]*privatev1.DocumentVariant{
			"tr": newVariant("", string(updatedContent)),
		})
		updateObject.SetId(created.GetId())
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: updateObject,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.tr"},
			},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("document exceeds 1048576-byte aggregate limit"))

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		stored := getResponse.GetObject()
		Expect(bytes.Equal(stored.GetSpec().GetVariants()["tr"].GetContent(), storedContent)).To(BeTrue())
		Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
	})

	It("accepts 32 variants and rejects the 33rd", func() {
		fallback := "en"
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("variant-count", &fallback, newDocumentVariants(documentLanguageTags, "Guide", "# Guide")),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()
		Expect(created.GetSpec().GetVariants()).To(HaveLen(32))

		updateObject := newDocumentWith("variant-count", nil, map[string]*privatev1.DocumentVariant{
			"lv": newVariant("Ceļvedis", "# Ceļvedis"),
		})
		updateObject.SetId(created.GetId())
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: updateObject,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.lv"},
			},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetSpec().GetVariants()).To(HaveLen(32))
	})

	It("preserves fallback on a masked Update", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("masked-update", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant("Guide", "# Guide"),
				"es-ES": newVariant("Guía", "# Guía"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		updateObject := newDocumentWith("masked-update", nil, map[string]*privatev1.DocumentVariant{
			"es-ES": newVariant("Nueva guía", "# Nueva guía"),
		})
		updateObject.SetId(created.GetId())
		updateResponse, err := privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: updateObject,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.variants.es-ES"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		updated := updateResponse.GetObject()
		Expect(updated.GetSpec().GetFallback()).To(Equal("en-US"))
		Expect(updated.GetSpec().GetVariants()["es-ES"].GetTitle()).To(Equal("Nueva guía"))
		Expect(updated.GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))
	})

	It("rejects a full replacement without fallback and leaves the stored document unchanged", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.DocumentsCreateRequest_builder{
			Object: newDocumentWith("full-replacement", ptr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant("Guide", "# Guide"),
			}),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		created := createResponse.GetObject()

		updateObject := newDocumentWith("full-replacement", nil, map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Changed", "# Changed"),
		})
		updateObject.SetId(created.GetId())
		_, err = privateServer.Update(ctx, privatev1.DocumentsUpdateRequest_builder{
			Object: updateObject,
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback is required"))

		getResponse, err := privateServer.Get(ctx, privatev1.DocumentsGetRequest_builder{
			Id: created.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		stored := getResponse.GetObject()
		Expect(stored.GetSpec().GetFallback()).To(Equal("en-US"))
		Expect(stored.GetSpec().GetVariants()["en-US"].GetTitle()).To(Equal("Guide"))
		Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
	})
})
