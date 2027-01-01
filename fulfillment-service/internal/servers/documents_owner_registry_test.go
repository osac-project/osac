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

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func documentOwnerTestContext(parent context.Context) context.Context {
	token := &jwt.Token{Claims: jwt.MapClaims{
		"iss":                "https://issuer.example.test",
		"sub":                "document-owner-user",
		"preferred_username": "document-owner-user",
		"organization":       []any{testTenant},
	}}
	return auth.ContextWithToken(parent, token)
}

func newDocumentOwner(ownerID string) *privatev1.DocumentOwner {
	return privatev1.DocumentOwner_builder{
		Project: privatev1.DocumentProjectOwner_builder{
			Id:   ownerID,
			Name: "ignored-name",
		}.Build(),
	}.Build()
}

func newLinkedDocument(ownerID, documentID string) *privatev1.Document {
	return privatev1.Document_builder{
		Id: documentID,
		Metadata: privatev1.Metadata_builder{
			Name:   documentID,
			Tenant: testTenant,
		}.Build(),
		Spec: privatev1.DocumentSpec_builder{
			Owner: newDocumentOwner(ownerID),
			Fallback: func() *string {
				value := "en-US"
				return &value
			}(),
			Variants: map[string]*privatev1.DocumentVariant{
				"en-US": privatev1.DocumentVariant_builder{
					Title: "Guide",
				}.Build(),
			},
		}.Build(),
	}.Build()
}

var _ = Describe("Documents owner registry", func() {
	var (
		evaluator *auth.MockAuthorizationEvaluator
		registry  *documentOwnerRegistry
	)

	BeforeEach(func() {
		evaluator = auth.NewMockAuthorizationEvaluator(ctrl)
		var err error
		registry, err = newDocumentOwnerRegistry(logger, tenancy, evaluator, nil, "")
		Expect(err).ToNot(HaveOccurred())
	})

	It("registers every typed owner branch", func() {
		ownerDescriptor := (&privatev1.DocumentOwner{}).ProtoReflect().Descriptor()
		oneof := ownerDescriptor.Oneofs().ByName("object")
		Expect(oneof).ToNot(BeNil())

		for i := 0; i < oneof.Fields().Len(); i++ {
			Expect(registry.branches).To(HaveKey(oneof.Fields().Get(i).Name()))
		}
		Expect(registry.branches).To(HaveLen(oneof.Fields().Len()))
	})

	It("maps owners to public and private read and update methods", func() {
		cluster := registry.branches["cluster"]
		Expect(cluster.ReadMethods).To(ContainElements(
			publicv1.Clusters_Get_FullMethodName,
			privatev1.Clusters_Get_FullMethodName,
		))
		Expect(cluster.UpdateMethods).To(ContainElements(
			publicv1.Clusters_Update_FullMethodName,
			privatev1.Clusters_Update_FullMethodName,
		))

		hub := registry.branches["hub"]
		Expect(hub.ReadMethods).To(ConsistOf(privatev1.Hubs_Get_FullMethodName))
		Expect(hub.UpdateMethods).To(ConsistOf(privatev1.Hubs_Update_FullMethodName))
	})

	It("requires exactly one owner branch with an identifier", func() {
		_, err := registry.authorizeCreateOwner(documentOwnerTestContext(ctx), nil)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		_, err = registry.authorizeCreateOwner(documentOwnerTestContext(ctx), &privatev1.DocumentOwner{})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		_, err = registry.authorizeCreateOwner(documentOwnerTestContext(ctx), privatev1.DocumentOwner_builder{
			Project: privatev1.DocumentProjectOwner_builder{Name: "name-only"}.Build(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})

	It("authorizes and resolves a locked owner through its update methods", func() {
		const projectID = "documents-owner-registry-project"
		seedTenantProject(testTenant, projectID)

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Projects_Update_FullMethodName).
			DoAndReturn(func(_ context.Context, identity *auth.AuthContext, _ string) (*auth.AuthzDecision, error) {
				Expect(identity.ID).To(Equal(projectID))
				Expect(identity.Tenant).To(Equal(testTenant))
				Expect(identity.Name).To(Equal(projectID))
				return &auth.AuthzDecision{Allowed: false}, nil
			})
		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), privatev1.Projects_Update_FullMethodName).
			DoAndReturn(func(_ context.Context, identity *auth.AuthContext, _ string) (*auth.AuthzDecision, error) {
				Expect(identity.ID).To(Equal(projectID))
				Expect(identity.Tenant).To(Equal(testTenant))
				Expect(identity.Name).To(Equal(projectID))
				return &auth.AuthzDecision{
					Allowed:        true,
					SubjectTenants: []string{testTenant},
				}, nil
			})

		meta, err := registry.authorizeCreateOwner(documentOwnerTestContext(ctx), newDocumentOwner(projectID))
		Expect(err).ToNot(HaveOccurred())
		Expect(meta.ID).To(Equal(projectID))
		Expect(meta.Name).To(Equal(projectID))
		Expect(meta.Tenant).To(Equal(testTenant))
		Expect(meta.HasDescription).To(BeFalse())
	})

	It("fails closed when the owner is not visible", func() {
		const projectID = "documents-owner-hidden-project"
		seedTenantProject(testTenant, projectID)

		localTenancy := auth.NewMockTenancyLogic(ctrl)
		localTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.ZeroVisibility(), nil).AnyTimes()
		localRegistry, err := newDocumentOwnerRegistry(logger, localTenancy, evaluator, nil, "")
		Expect(err).ToNot(HaveOccurred())

		_, err = localRegistry.authorizeCreateOwner(documentOwnerTestContext(ctx), newDocumentOwner(projectID))
		Expect(status.Code(err)).To(Equal(codes.NotFound))
	})

	It("omits documents whose owner read authorization is denied", func() {
		const projectID = "documents-owner-read-denied-project"
		const documentID = "documents-owner-read-denied"
		seedTenantProject(testTenant, projectID)
		owner := newDocumentOwner(projectID)
		Expect(registry.linkOwner(ctx, owner, documentID)).To(Succeed())
		visibleOwners, err := registry.branches["project"].ListVisible(
			documentOwnerTestContext(ctx), []string{projectID},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(visibleOwners).To(HaveKey(projectID))
		Expect(visibleOwners[projectID].Description).To(Equal(documentID))

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Projects_Get_FullMethodName).
			Return(&auth.AuthzDecision{Allowed: false}, nil)
		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), privatev1.Projects_Get_FullMethodName).
			Return(&auth.AuthzDecision{Allowed: false}, nil)

		visible, err := registry.readableDocuments(documentOwnerTestContext(ctx), []*privatev1.Document{
			newLinkedDocument(projectID, documentID),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(visible).To(BeEmpty())
	})

	It("does not combine a Documents grant with an owner grant from another tenant", func() {
		const foreignTenant = "documents-owner-foreign-tenant"
		const projectID = "documents-owner-foreign-project"
		ensureFixtureTenant(foreignTenant)
		seedTenantProject(foreignTenant, projectID)

		broadTenancy := auth.NewMockTenancyLogic(ctrl)
		broadTenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).
			AnyTimes()
		scopedRegistry, err := newDocumentOwnerRegistry(logger, broadTenancy, evaluator, nil, "")
		Expect(err).ToNot(HaveOccurred())

		owner := privatev1.DocumentOwner_builder{
			Project: privatev1.DocumentProjectOwner_builder{Id: projectID}.Build(),
		}.Build()
		document := newLinkedDocument(projectID, "documents-owner-foreign-document")
		Expect(scopedRegistry.linkOwner(ctx, owner, document.GetId())).To(Succeed())

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Projects_Get_FullMethodName).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenant:  testTenant,
				SubjectTenants: []string{testTenant},
			}, nil)
		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), privatev1.Projects_Get_FullMethodName).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenant:  testTenant,
				SubjectTenants: []string{testTenant},
			}, nil)

		subject := &auth.Subject{
			User:    "document-owner-user",
			Tenant:  testTenant,
			Tenants: collections.NewSet(testTenant),
		}
		visible, err := scopedRegistry.readableDocuments(
			auth.ContextWithSubject(documentOwnerTestContext(ctx), subject),
			[]*privatev1.Document{document},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(visible).To(BeEmpty())
	})

	It("fails closed when an owner policy adapter is missing", func() {
		const projectID = "documents-owner-missing-policy-project"
		seedTenantProject(testTenant, projectID)

		descriptor := registry.branches["project"]
		descriptor.AuthorizeRead = nil
		descriptor.AuthorizeUpdate = nil
		registry.branches["project"] = descriptor

		Expect(registry.linkOwner(
			documentOwnerTestContext(ctx),
			newDocumentOwner(projectID),
			"missing-policy-document",
		)).To(Succeed())

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Projects_Update_FullMethodName).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenants: []string{testTenant},
			}, nil)
		_, err := registry.authorizeCreateOwner(
			documentOwnerTestContext(ctx), newDocumentOwner(projectID),
		)
		Expect(status.Code(err)).To(Equal(codes.Internal))

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Projects_Get_FullMethodName).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenants: []string{testTenant},
			}, nil)
		_, err = registry.readableDocuments(
			documentOwnerTestContext(ctx),
			[]*privatev1.Document{newLinkedDocument(projectID, "missing-policy-document")},
		)
		Expect(status.Code(err)).To(Equal(codes.Internal))
	})

	It("enforces the Secret service's protected-Secret policy", func() {
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).
			AnyTimes()
		restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
			Return(collections.NewSet(testTenant), nil).
			AnyTimes()
		restrictedRegistry, err := newDocumentOwnerRegistry(
			logger, restrictedTenancy, evaluator, nil, "",
		)
		Expect(err).ToNot(HaveOccurred())

		provider := &auth.Subject{User: "document-secret-provider", Tenants: auth.AllTenants}
		providerCtx := auth.ContextWithSubject(documentOwnerTestContext(ctx), provider)
		secrets, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(restrictedTenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		created, err := secrets.Create().SetObject(privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   "documents-protected-secret",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL,
		}.Build()).Do(providerCtx)
		Expect(err).ToNot(HaveOccurred())
		secret := created.GetObject()

		owner := privatev1.DocumentOwner_builder{
			Secret: privatev1.DocumentSecretOwner_builder{Id: secret.GetId()}.Build(),
		}.Build()
		document := privatev1.Document_builder{
			Id: "documents-protected-secret-document",
			Metadata: privatev1.Metadata_builder{
				Name:   "documents-protected-secret-document",
				Tenant: testTenant,
			}.Build(),
			Spec: privatev1.DocumentSpec_builder{
				Owner: owner,
				Fallback: func() *string {
					value := "en-US"
					return &value
				}(),
				Variants: map[string]*privatev1.DocumentVariant{
					"en-US": privatev1.DocumentVariant_builder{Title: "Guide"}.Build(),
				},
			}.Build(),
		}.Build()
		Expect(restrictedRegistry.linkOwner(providerCtx, owner, document.GetId())).To(Succeed())

		evaluator.EXPECT().
			Evaluate(gomock.Any(), gomock.Any(), publicv1.Secrets_Get_FullMethodName).
			Return(&auth.AuthzDecision{
				Allowed:        true,
				SubjectTenant:  testTenant,
				SubjectTenants: []string{testTenant},
			}, nil)

		subject := &auth.Subject{
			User:    "ordinary-secret-reader",
			Tenant:  testTenant,
			Tenants: collections.NewSet(testTenant),
		}
		visible, err := restrictedRegistry.readableDocuments(
			auth.ContextWithSubject(documentOwnerTestContext(ctx), subject),
			[]*privatev1.Document{document},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(visible).To(BeEmpty())
	})

	It("links and unlinks only the matching owner description", func() {
		const projectID = "documents-owner-link-project"
		const documentID = "documents-owner-link-document"
		seedTenantProject(testTenant, projectID)

		owner := newDocumentOwner(projectID)
		Expect(registry.linkOwner(ctx, owner, documentID)).To(Succeed())

		projects, err := dao.NewGenericDAO[*privatev1.Project]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		linked, err := projects.Get().SetId(projectID).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(linked.GetObject().GetMetadata().GetDescription()).To(Equal(documentID))
		linkedVersion := linked.GetObject().GetMetadata().GetVersion()

		err = registry.unlinkOwner(ctx, owner, "wrong-document-id")
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		unchanged, err := projects.Get().SetId(projectID).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(unchanged.GetObject().GetMetadata().GetDescription()).To(Equal(documentID))

		Expect(registry.unlinkOwner(ctx, owner, documentID)).To(Succeed())
		cleared, err := projects.Get().SetId(projectID).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(cleared.GetObject().GetMetadata().HasDescription()).To(BeFalse())
		Expect(cleared.GetObject().GetMetadata().GetVersion()).To(BeNumerically(">", linkedVersion))
	})
})
