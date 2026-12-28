/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controllers_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const testSSHPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

var _ = Describe("ResolveSSHKey", func() {
	DescribeTable("classifies lookup failures by reason", func(code codes.Code, reason string, permanent bool) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(code, "lookup failed"))

		_, err := controllers.ResolveSSHKey(
			context.Background(),
			secretsClient,
			privatev1.SecretReference_builder{Id: "secret-id"}.Build(),
			"tenant-a",
		)

		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(reason))
		Expect(resolutionErr.Permanent()).To(Equal(permanent))
		// OSAC-7245: the resolver classifies only; callers decide the retry
		// policy by wrapping the error with RequeueAfter.
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	},
		Entry("not found", codes.NotFound, controllers.SSHKeyResolutionReasonSecretNotFound, true),
		Entry("invalid", codes.InvalidArgument, controllers.SSHKeyResolutionReasonSecretInvalid, true),
		Entry("unavailable", codes.Unavailable, controllers.SSHKeyResolutionReasonSecretUnavailable, false),
		Entry("deadline exceeded", codes.DeadlineExceeded, controllers.SSHKeyResolutionReasonSecretUnavailable, false),
		Entry("resource exhausted", codes.ResourceExhausted, controllers.SSHKeyResolutionReasonSecretUnavailable, false),
		Entry("canceled", codes.Canceled, controllers.SSHKeyResolutionReasonInternalError, false),
		Entry("internal", codes.Internal, controllers.SSHKeyResolutionReasonInternalError, false),
	)

	It("classifies invalid SSH key material through the common resolution error path", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id:   "secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte("not an SSH public key")},
			}.Build()}.Build(), nil)

		_, err := controllers.ResolveSSHKey(context.Background(), secretsClient,
			privatev1.SecretReference_builder{Id: "secret-id"}.Build(), "tenant-a")
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.SSHKeyResolutionReasonSecretInvalid))
	})

	It("lists a protected SSH key in the consuming tenant before getting its value by ID", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		listCall := secretsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
				Expect(request.GetFilter()).To(Equal(`this.metadata.tenant == "tenant-a" && this.metadata.project == "system" && this.metadata.name == "login"`))
				return &privatev1.SecretsListResponse{
					Size:  1,
					Total: 1,
					Items: []*privatev1.Secret{privatev1.Secret_builder{
						Id: "secret-id",
						Metadata: privatev1.Metadata_builder{
							Name: "login", Tenant: "tenant-a", Project: "system",
						}.Build(),
					}.Build()},
				}, nil
			})
		getCall := secretsClient.EXPECT().
			Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id:       "secret-id",
				Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-a", Project: "system"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()}.Build(), nil)
		gomock.InOrder(listCall, getCall)

		key, err := controllers.ResolveSSHKey(
			context.Background(),
			secretsClient,
			privatev1.SecretReference_builder{Id: "secret-id", Name: "login", Project: "system"}.Build(),
			"tenant-a",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(key).To(Equal(testSSHPublicKey))
	})

	It("rejects a Secret whose metadata changes between the owner-scoped List and Get", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.SecretsListResponse{
				Size:  1,
				Total: 1,
				Items: []*privatev1.Secret{privatev1.Secret_builder{
					Id: "secret-id",
					Metadata: privatev1.Metadata_builder{
						Name: "login", Tenant: "tenant-a", Project: "system",
					}.Build(),
				}.Build()},
			}, nil)
		secretsClient.EXPECT().
			Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id:       "secret-id",
				Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-b", Project: "system"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()}.Build(), nil)

		_, err := controllers.ResolveSSHKey(context.Background(), secretsClient,
			privatev1.SecretReference_builder{Id: "secret-id", Name: "login", Project: "system"}.Build(), "tenant-a")
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.SSHKeyResolutionReasonSecretNotFound))
	})

	DescribeTable("rejects a conflicting protected reference before listing", func(reference *privatev1.SecretReference, ownerTenant string) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)

		_, err := controllers.ResolveSSHKey(context.Background(), secretsClient, reference, ownerTenant)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.SSHKeyResolutionReasonSecretInvalid))
	},
		Entry("different tenant selector", privatev1.SecretReference_builder{
			Name: "login", Tenant: "tenant-b", Project: "system",
		}.Build(), "tenant-a"),
		Entry("shared tenant selector", privatev1.SecretReference_builder{
			Name: "login", Tenant: auth.SharedTenant, Project: "system",
		}.Build(), "tenant-a"),
		Entry("missing name", privatev1.SecretReference_builder{
			Id: "secret-id", Project: "system",
		}.Build(), "tenant-a"),
		Entry("missing owner", privatev1.SecretReference_builder{
			Id: "secret-id", Name: "login", Project: "system",
		}.Build(), ""),
	)

	DescribeTable("does not get a protected Secret unless the owner-scoped List has one exact match", func(items []*privatev1.Secret, total int32) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().List(gomock.Any(), gomock.Any()).Return(&privatev1.SecretsListResponse{
			Size: int32(len(items)), Total: total, Items: items,
		}, nil)

		_, err := controllers.ResolveSSHKey(context.Background(), secretsClient,
			privatev1.SecretReference_builder{Name: "login", Project: "system"}.Build(), "tenant-a")
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.SSHKeyResolutionReasonSecretNotFound))
	},
		Entry("missing target", nil, int32(0)),
		Entry("multiple results", []*privatev1.Secret{
			privatev1.Secret_builder{Id: "one"}.Build(),
			privatev1.Secret_builder{Id: "two"}.Build(),
		}, int32(2)),
		Entry("wrong owner metadata", []*privatev1.Secret{privatev1.Secret_builder{
			Id: "secret-id", Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-b", Project: "system"}.Build(),
		}.Build()}, int32(1)),
		Entry("wrong project metadata", []*privatev1.Secret{privatev1.Secret_builder{
			Id: "secret-id", Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-a", Project: "apps"}.Build(),
		}.Build()}, int32(1)),
		Entry("wrong name metadata", []*privatev1.Secret{privatev1.Secret_builder{
			Id: "secret-id", Metadata: privatev1.Metadata_builder{Name: "other", Tenant: "tenant-a", Project: "system"}.Build(),
		}.Build()}, int32(1)),
	)

	It("keeps ordinary project references on the existing Get-by-ID path", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().List(gomock.Any(), gomock.Any()).Times(0)
		secretsClient.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "ordinary-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id: "ordinary-id", Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()}.Build(), nil)

		key, err := controllers.ResolveSSHKey(context.Background(), secretsClient,
			privatev1.SecretReference_builder{Id: "ordinary-id", Project: "apps"}.Build(), "tenant-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(key).To(Equal(testSSHPublicKey))
	})

	It("preserves PermissionDenied from the protected Secret List", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().List(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.PermissionDenied, "protected Secret access denied"))

		_, err := controllers.ResolveSSHKey(context.Background(), secretsClient,
			privatev1.SecretReference_builder{Name: "login", Project: "system"}.Build(), "tenant-a")
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})
})
