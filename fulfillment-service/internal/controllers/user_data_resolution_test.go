/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("ResolveUserData", func() {
	DescribeTable("classifies lookup failures by reason", func(code codes.Code, reason string, permanent bool) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(code, "lookup failed"))

		_, err := controllers.ResolveUserData(
			context.Background(),
			secretsClient,
			privatev1.UserDataSource_builder{
				Secret: privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		)

		var resolutionErr *controllers.UserDataResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(reason))
		Expect(resolutionErr.Permanent()).To(Equal(permanent))
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	},
		Entry("not found", codes.NotFound, controllers.UserDataResolutionReasonSecretNotFound, true),
		Entry("invalid", codes.InvalidArgument, controllers.UserDataResolutionReasonSecretInvalid, true),
		Entry("unavailable", codes.Unavailable, controllers.UserDataResolutionReasonSecretUnavailable, false),
		Entry("deadline exceeded", codes.DeadlineExceeded, controllers.UserDataResolutionReasonSecretUnavailable, false),
		Entry("resource exhausted", codes.ResourceExhausted, controllers.UserDataResolutionReasonSecretUnavailable, false),
		Entry("canceled", codes.Canceled, controllers.UserDataResolutionReasonInternalError, false),
		Entry("internal", codes.Internal, controllers.UserDataResolutionReasonInternalError, false),
	)

	It("returns inline data without a Secrets client", func() {
		value, err := controllers.ResolveUserData(
			context.Background(),
			nil,
			privatev1.UserDataSource_builder{Inline: new("#cloud-config\n")}.Build(),
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(value).To(Equal("#cloud-config\n"))
	})

	It("rejects a Secret reference without an id", func() {
		_, err := controllers.ResolveUserData(
			context.Background(),
			nil,
			privatev1.UserDataSource_builder{
				Secret: privatev1.SecretLocalReference_builder{Name: "login"}.Build(),
			}.Build(),
		)

		var resolutionErr *controllers.UserDataResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.UserDataResolutionReasonSecretInvalid))
		Expect(resolutionErr.Permanent()).To(BeTrue())
	})

	It("returns the referenced user data", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{
				Object: privatev1.Secret_builder{
					Data: map[string][]byte{
						controllers.UserDataSecretKey: []byte("#cloud-config\n"),
					},
				}.Build(),
			}.Build(), nil)

		value, err := controllers.ResolveUserData(
			context.Background(),
			secretsClient,
			privatev1.UserDataSource_builder{
				Secret: privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(value).To(Equal("#cloud-config\n"))
	})

	It("rejects a referenced Secret without user data", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.SecretsGetResponse_builder{
				Object: privatev1.Secret_builder{
					Data: map[string][]byte{"other": []byte("value")},
				}.Build(),
			}.Build(), nil)

		_, err := controllers.ResolveUserData(
			context.Background(),
			secretsClient,
			privatev1.UserDataSource_builder{
				Secret: privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		)

		var resolutionErr *controllers.UserDataResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.UserDataResolutionReasonSecretInvalid))
		Expect(resolutionErr.Permanent()).To(BeTrue())
	})
})
