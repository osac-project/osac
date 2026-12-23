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
	"github.com/osac-project/osac/fulfillment-service/internal/database"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("SelfSubjectAccessReviews Server", func() {
	var (
		mockCtrl         *gomock.Controller
		mockEvaluator    *auth.MockAuthorizationEvaluator
		mockTenancyLogic *auth.MockTenancyLogic
	)

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		mockEvaluator = auth.NewMockAuthorizationEvaluator(mockCtrl)
		mockTenancyLogic = auth.NewMockTenancyLogic(mockCtrl)
	})

	AfterEach(func() {
		mockCtrl.Finish()
	})

	Describe("Public Server", func() {
		Describe("Builder", func() {
			It("Can be built with all required parameters", func() {
				server, err := NewSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).ToNot(HaveOccurred())
				Expect(server).ToNot(BeNil())
			})

			It("Fails if logger is not set", func() {
				server, err := NewSelfSubjectAccessReviewsServer().
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).To(MatchError("logger is mandatory"))
				Expect(server).To(BeNil())
			})

			It("Fails if evaluator is not set", func() {
				server, err := NewSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).To(MatchError("evaluator is mandatory"))
				Expect(server).To(BeNil())
			})

			It("Fails if tenancy logic is not set", func() {
				server, err := NewSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					Build()
				Expect(err).To(MatchError("tenancy logic is mandatory"))
				Expect(server).To(BeNil())
			})
		})

		Describe("Create", func() {
			var (
				publicServer *SelfSubjectAccessReviewsServer
				testCtx      context.Context
				token        *jwt.Token
			)

			BeforeEach(func() {
				var err error
				publicServer, err = NewSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).ToNot(HaveOccurred())

				token = &jwt.Token{
					Valid: true,
					Claims: jwt.MapClaims{
						"preferred_username": "test-user",
						"groups":             []any{"developers", "users"},
					},
				}
				testCtx = auth.ContextWithToken(context.Background(), token)

				// Set up default tenancy mock expectations
				testVisibility, err := auth.NewVisibility().AddVisibleTenants("default-tenant", "my-tenant").Build()
				Expect(err).ToNot(HaveOccurred())

				mockTenancyLogic.EXPECT().
					DetermineDefaultTenant(gomock.Any()).
					Return("default-tenant", nil).
					AnyTimes()
				mockTenancyLogic.EXPECT().
					DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet("default-tenant", "my-tenant"), nil).
					AnyTimes()
				mockTenancyLogic.EXPECT().
					DetermineVisibility(gomock.Any()).
					Return(testVisibility, nil).
					AnyTimes()
			})

			It("Returns allowed decision for authorized action", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), "/osac.public.v1.Clusters/Create").
					Return(&auth.AuthzDecision{
						Allowed:        true,
						Reason:         "user has permission",
						SubjectTenants: []string{"default-tenant"},
					}, nil)

				request := publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: publicv1.SelfSubjectAccessReview_builder{
						Spec: publicv1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := publicServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject().GetStatus().GetAllowed()).To(BeTrue())
				Expect(response.GetObject().GetStatus().GetReason()).To(Equal("user has permission"))
			})

			It("Returns denied decision for unauthorized action", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), "/osac.public.v1.Clusters/Delete").
					Return(&auth.AuthzDecision{
						Allowed: false,
						Reason:  "user lacks delete permission",
					}, nil)

				request := publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: publicv1.SelfSubjectAccessReview_builder{
						Spec: publicv1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Delete",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := publicServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject().GetStatus().GetAllowed()).To(BeFalse())
				Expect(response.GetObject().GetStatus().GetReason()).To(Equal("user lacks delete permission"))
			})

			It("Preserves metadata in the response", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&auth.AuthzDecision{Allowed: true}, nil)

				request := publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: publicv1.SelfSubjectAccessReview_builder{
						Metadata: publicv1.Metadata_builder{
							Name: "test-review",
							Annotations: map[string]string{
								"osac.openshift.io/tenant": "my-tenant",
							},
						}.Build(),
						Spec: publicv1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "List",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := publicServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetName()).To(Equal("test-review"))
				Expect(response.GetObject().GetMetadata().GetAnnotations()).To(HaveKeyWithValue("osac.openshift.io/tenant", "my-tenant"))
			})

			It("Rejects reserved metadata before evaluating the request", func() {
				request := publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: publicv1.SelfSubjectAccessReview_builder{
						Metadata: publicv1.Metadata_builder{
							Annotations: map[string]string{"admin.osac.openshift.io/review": "private"},
						}.Build(),
						Spec: publicv1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "List",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := publicServer.Create(testCtx, request)
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(Equal(reservedMetadataError))
			})
		})
	})

	Describe("Private Server", func() {
		Describe("Builder", func() {
			It("Can be built with all required parameters", func() {
				server, err := NewPrivateSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).ToNot(HaveOccurred())
				Expect(server).ToNot(BeNil())
			})

			It("Fails if logger is not set", func() {
				server, err := NewPrivateSelfSubjectAccessReviewsServer().
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).To(MatchError("logger is mandatory"))
				Expect(server).To(BeNil())
			})

			It("Fails if evaluator is not set", func() {
				server, err := NewPrivateSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).To(MatchError("evaluator is mandatory"))
				Expect(server).To(BeNil())
			})

			It("Fails if tenancy logic is not set", func() {
				server, err := NewPrivateSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					Build()
				Expect(err).To(MatchError("tenancy logic is mandatory"))
				Expect(server).To(BeNil())
			})
		})

		Describe("Create", func() {
			var (
				privateServer *PrivateSelfSubjectAccessReviewsServer
				testCtx       context.Context
				token         *jwt.Token
			)

			BeforeEach(func() {
				var err error
				privateServer, err = NewPrivateSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(mockEvaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).ToNot(HaveOccurred())

				token = &jwt.Token{
					Valid: true,
					Claims: jwt.MapClaims{
						"preferred_username": "test-user",
						"groups":             []any{"developers", "users"},
					},
				}
				testCtx = auth.ContextWithToken(context.Background(), token)

				// Set up default tenancy mock expectations
				testVisibility, err := auth.NewVisibility().AddVisibleTenants("default-tenant", "my-tenant").Build()
				Expect(err).ToNot(HaveOccurred())

				mockTenancyLogic.EXPECT().
					DetermineDefaultTenant(gomock.Any()).
					Return("default-tenant", nil).
					AnyTimes()
				mockTenancyLogic.EXPECT().
					DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet("default-tenant", "my-tenant"), nil).
					AnyTimes()
				mockTenancyLogic.EXPECT().
					DetermineVisibility(gomock.Any()).
					Return(testVisibility, nil).
					AnyTimes()
			})

			It("Returns allowed decision for authorized action", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), "/osac.public.v1.Clusters/Create").
					Return(&auth.AuthzDecision{
						Allowed:        true,
						Reason:         "user has permission",
						SubjectTenants: []string{"default-tenant"},
					}, nil)

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject().GetStatus().GetAllowed()).To(BeTrue())
				Expect(response.GetObject().GetStatus().GetReason()).To(Equal("user has permission"))
			})

			It("Returns denied decision for unauthorized action", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), "/osac.public.v1.Clusters/Delete").
					Return(&auth.AuthzDecision{
						Allowed: false,
						Reason:  "user lacks delete permission",
					}, nil)

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Delete",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject().GetStatus().GetAllowed()).To(BeFalse())
				Expect(response.GetObject().GetStatus().GetReason()).To(Equal("user lacks delete permission"))
			})

			It("Returns unauthenticated error when token is missing", func() {
				emptyCtx := context.Background()

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(emptyCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.Unauthenticated))
				Expect(status.Message()).To(Equal("authentication required"))
			})

			It("Returns invalid argument error when object is missing", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("object is required"))
			})

			It("Returns invalid argument error when spec is missing", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("spec is required"))
			})

			It("Returns invalid argument error when service is missing", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Method: "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("service is required"))
			})

			It("Returns invalid argument error when method is missing", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("method is required"))
			})

			It("Returns invalid argument error for unknown service", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.NonExistentService",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("unknown service"))
			})

			It("Returns invalid argument error for unknown method", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "NonExistentMethod",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("method NonExistentMethod not supported"))
			})

			It("Prevents recursive check on SelfSubjectAccessReviews service", func() {
				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.SelfSubjectAccessReviews",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("cannot check permissions on SelfSubjectAccessReviews service"))
			})

			It("Extracts tenant from metadata", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, authCtx *auth.AuthContext, method string) (*auth.AuthzDecision, error) {
						Expect(authCtx.Tenant).To(Equal("my-tenant"))
						return &auth.AuthzDecision{Allowed: true}, nil
					})

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Metadata: privatev1.Metadata_builder{
							Tenant: "my-tenant",
						}.Build(),
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "List",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
			})

			It("Allows project viewers to check Get for a dotted project name", func() {
				evaluator, err := auth.NewEvaluator().
					SetUserRoleBindings("https://broker.example", database.LoadUserRoleBindings).
					AddEmergencyServiceAccounts([]string{}).
					Build()
				Expect(err).ToNot(HaveOccurred())

				server, err := NewPrivateSelfSubjectAccessReviewsServer().
					SetLogger(logger).
					SetEvaluator(evaluator).
					SetTenancyLogic(mockTenancyLogic).
					Build()
				Expect(err).ToNot(HaveOccurred())

				token := &jwt.Token{
					Valid: true,
					Claims: jwt.MapClaims{
						"iss": "https://broker.example", "sub": "viewer-id", "preferred_username": "project-viewer",
						"organization": map[string]any{
							"my-tenant": map[string]any{
								"groups": []any{"/parent/child/system:viewers"},
							},
						},
					},
				}
				testCtx := auth.ContextWithToken(ctx, token)
				testCtx = auth.ContextWithSubject(testCtx, &auth.Subject{
					User: "project-viewer", Tenant: "my-tenant", Tenants: collections.NewSet("my-tenant"),
				})

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Metadata: privatev1.Metadata_builder{
							Tenant: "my-tenant",
							Name:   "parent.child",
						}.Build(),
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Projects",
							Method:  "Get",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := server.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetAllowed()).To(BeTrue())
				Expect(response.GetObject().GetMetadata().GetName()).To(Equal("parent.child"))
			})

			It("Extracts auth context from JWT token", func() {
				token := &jwt.Token{
					Valid: true,
					Claims: jwt.MapClaims{
						"preferred_username": "jane-doe",
						"groups":             []any{"admins", "developers"},
						"organization":       []any{"red-hat"},
					},
				}
				testCtx := auth.ContextWithToken(context.Background(), token)

				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, authCtx *auth.AuthContext, method string) (*auth.AuthzDecision, error) {
						Expect(authCtx.Username).To(Equal("jane-doe"))
						Expect(authCtx.Groups).To(ConsistOf("admins", "developers"))
						Expect(authCtx.Organization).To(ConsistOf("red-hat"))
						return &auth.AuthzDecision{Allowed: true}, nil
					})

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
			})

			It("Handles service account authentication", func() {
				token := &jwt.Token{
					Valid: true,
					Claims: jwt.MapClaims{
						"sub":           "system:serviceaccount:osac:test-sa",
						"groups":        []any{"system:serviceaccounts", "system:serviceaccounts:osac"},
						"kubernetes.io": map[string]any{"namespace": "osac"},
					},
				}
				testCtx := auth.ContextWithToken(context.Background(), token)

				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, authCtx *auth.AuthContext, method string) (*auth.AuthzDecision, error) {
						Expect(authCtx.AuthMethod).To(Equal("serviceaccount"))
						Expect(authCtx.Username).To(Equal("system:serviceaccount:osac:test-sa"))
						return &auth.AuthzDecision{Allowed: true}, nil
					})

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "List",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
			})

			It("Preserves spec and metadata in response", func() {
				mockEvaluator.EXPECT().
					Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&auth.AuthzDecision{
						Allowed: true,
						Reason:  "test reason",
					}, nil)

				request := privatev1.SelfSubjectAccessReviewsCreateRequest_builder{
					Object: privatev1.SelfSubjectAccessReview_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-review",
							Annotations: map[string]string{
								"custom": "annotation",
							},
						}.Build(),
						Spec: privatev1.SelfSubjectAccessReviewSpec_builder{
							Service: "osac.public.v1.Clusters",
							Method:  "Create",
						}.Build(),
					}.Build(),
				}.Build()

				response, err := privateServer.Create(testCtx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetName()).To(Equal("test-review"))
				Expect(response.GetObject().GetMetadata().GetAnnotations()).To(HaveKeyWithValue("custom", "annotation"))
				Expect(response.GetObject().GetSpec().GetService()).To(Equal("osac.public.v1.Clusters"))
				Expect(response.GetObject().GetSpec().GetMethod()).To(Equal("Create"))
			})
		})
	})
})
