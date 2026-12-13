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
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("EnsureUserDataSecret", func() {
	const (
		hubNamespace = "hub-ns"
		secretName   = "workload-user-data"
		labelKey     = "osac.openshift.io/workload-uuid"
		labelValue   = "workload-id"
	)

	var (
		ctx    context.Context
		scheme *runtime.Scheme
		owner  *corev1.ConfigMap
		source *privatev1.UserDataSource
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		owner = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: hubNamespace,
				Name:      "workload",
				UID:       "workload-uid",
			},
		}
		source = privatev1.UserDataSource_builder{
			Secret: privatev1.SecretLocalReference_builder{Id: "source-secret-id"}.Build(),
		}.Build()
	})

	newRequest := func(client clnt.Client, secretsClient privatev1.SecretsClient) controllers.UserDataSecretRequest {
		return controllers.UserDataSecretRequest{
			Client:        client,
			Namespace:     hubNamespace,
			Name:          secretName,
			LabelKey:      labelKey,
			LabelValue:    labelValue,
			Owner:         owner,
			Source:        source,
			SecretsClient: secretsClient,
		}
	}

	It("does not read the source Secret when the hub Secret already exists", func() {
		existing := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: hubNamespace,
				Name:      secretName,
			},
			StringData: map[string]string{controllers.UserDataSecretKey: "old-data"},
		}
		client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()

		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().Get(gomock.Any(), gomock.Any()).Times(0)

		Expect(controllers.EnsureUserDataSecret(ctx, newRequest(client, secretsClient))).To(Succeed())
	})

	It("creates the hub Secret with the owner, label and content", func() {
		client := fake.NewClientBuilder().WithScheme(scheme).Build()

		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "source-secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{
				Object: privatev1.Secret_builder{
					Data: map[string][]byte{
						controllers.UserDataSecretKey: []byte("#cloud-config\n"),
					},
				}.Build(),
			}.Build(), nil)

		Expect(controllers.EnsureUserDataSecret(ctx, newRequest(client, secretsClient))).To(Succeed())

		secret := &corev1.Secret{}
		Expect(client.Get(ctx, clnt.ObjectKey{
			Namespace: hubNamespace,
			Name:      secretName,
		}, secret)).To(Succeed())
		Expect(secret.StringData[controllers.UserDataSecretKey]).To(Equal("#cloud-config\n"))
		Expect(secret.Labels[labelKey]).To(Equal(labelValue))
		Expect(secret.OwnerReferences).To(HaveLen(1))
		ownerRef := secret.OwnerReferences[0]
		Expect(ownerRef.APIVersion).To(Equal("v1"))
		Expect(ownerRef.Kind).To(Equal("ConfigMap"))
		Expect(ownerRef.Name).To(Equal("workload"))
		Expect(ownerRef.UID).To(Equal(types.UID("workload-uid")))
		Expect(ownerRef.Controller).ToNot(BeNil())
		Expect(*ownerRef.Controller).To(BeTrue())
		Expect(ownerRef.BlockOwnerDeletion).ToNot(BeNil())
		Expect(*ownerRef.BlockOwnerDeletion).To(BeFalse())
	})

	It("treats a concurrent creation as success", func() {
		client := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ clnt.WithWatch, obj clnt.Object, _ ...clnt.CreateOption) error {
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Resource: "secrets"}, obj.GetName())
				},
			}).
			Build()

		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.SecretsGetResponse_builder{
				Object: privatev1.Secret_builder{
					Data: map[string][]byte{
						controllers.UserDataSecretKey: []byte("#cloud-config\n"),
					},
				}.Build(),
			}.Build(), nil)

		Expect(controllers.EnsureUserDataSecret(ctx, newRequest(client, secretsClient))).To(Succeed())
	})

	It("propagates the classified resolution error", func() {
		client := fake.NewClientBuilder().WithScheme(scheme).Build()

		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secretsClient := controllers.NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.NotFound, "secret not found"))

		err := controllers.EnsureUserDataSecret(ctx, newRequest(client, secretsClient))
		var resolutionErr *controllers.UserDataResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(controllers.UserDataResolutionReasonSecretNotFound))
	})

	It("does nothing when the Secret name is empty", func() {
		request := newRequest(nil, nil)
		request.Name = ""
		Expect(controllers.EnsureUserDataSecret(ctx, request)).To(Succeed())
	})
})
