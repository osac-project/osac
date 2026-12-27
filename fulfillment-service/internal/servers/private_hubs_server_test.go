/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"fmt"
	"path/filepath"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = Describe("Private hubs server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateHubsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateHubsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateHubsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateHubsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateHubsServer

		BeforeEach(func() {
			var err error

			// Create the server:
			server, err = NewPrivateHubsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("requires an empty ClusterOrder namespace when registering or retargeting a CaaS hub", func() {
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			populated := &osacv1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
				Name: "order-bcdfg", Namespace: "populated",
			}}
			clients := map[string]clnt.Client{
				"https://hub-a.example.test": fake.NewClientBuilder().WithScheme(scheme).WithObjects(populated).Build(),
				"https://hub-b.example.test": fake.NewClientBuilder().WithScheme(scheme).WithObjects(
					&osacv1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{Name: "order-cdfgh", Namespace: "empty"}},
				).Build(),
			}
			server.clusterOrderHubClientFactory = func(config *rest.Config) (clnt.Client, error) {
				return clients[config.Host], nil
			}
			const testToken, testRotatedToken = "test-token", "test-rotated-token"
			testKubeconfig := func(host, testToken string) []byte {
				return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: hub
  cluster: {server: %s}
contexts:
- name: hub
  context: {cluster: hub, user: hub}
current-context: hub
users:
- name: hub
  user: {token: %s}
`, host, testToken))
			}
			hub := privatev1.Hub_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
				Spec: privatev1.HubSpec_builder{
					Kubeconfig: testKubeconfig("https://hub-a.example.test", testToken), Namespace: "populated",
				}.Build(),
			}.Build()
			_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{Object: hub}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))

			hub.GetSpec().SetNamespace("empty")
			created, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{Object: hub}.Build())
			Expect(err).NotTo(HaveOccurred())
			update := func(field string, modify func(*privatev1.HubSpec)) error {
				candidate := proto.Clone(created.GetObject()).(*privatev1.Hub)
				modify(candidate.GetSpec())
				_, err := server.Update(ctx, privatev1.HubsUpdateRequest_builder{
					Object: candidate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{field}},
				}.Build())
				return err
			}
			Expect(grpcstatus.Code(update("spec.namespace", func(spec *privatev1.HubSpec) {
				spec.SetNamespace("populated")
			}))).To(Equal(grpccodes.FailedPrecondition))
			Expect(grpcstatus.Code(update("spec.kubeconfig", func(spec *privatev1.HubSpec) {
				spec.SetKubeconfig(testKubeconfig("https://hub-b.example.test", testToken))
			}))).To(Equal(grpccodes.FailedPrecondition))

			// Adding a live order to an admitted hub must not prevent rotation.
			populated.Namespace = "empty"
			populated.ResourceVersion = ""
			Expect(clients["https://hub-a.example.test"].Create(ctx, populated)).To(Succeed())

			// Seed a legacy kubeconfig without going through today's admission.
			legacyHub := proto.Clone(created.GetObject()).(*privatev1.Hub)
			testLegacyKubeconfig, err := clientcmd.Load(legacyHub.GetSpec().GetKubeconfig())
			Expect(err).NotTo(HaveOccurred())
			testLegacyKubeconfig.AuthInfos["hub"].Token = ""
			testLegacyKubeconfig.AuthInfos["hub"].TokenFile = filepath.Join(GinkgoT().TempDir(), "unused")
			testLegacyKubeconfigData, err := clientcmd.Write(*testLegacyKubeconfig)
			Expect(err).NotTo(HaveOccurred())
			legacyHub.GetSpec().SetKubeconfig(testLegacyKubeconfigData)
			var legacyResponse *privatev1.HubsUpdateResponse
			Expect(server.generic.Update(ctx, privatev1.HubsUpdateRequest_builder{
				Object: legacyHub, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.kubeconfig"}},
			}.Build(), &legacyResponse)).To(Succeed())

			Expect(update("spec.kubeconfig", func(spec *privatev1.HubSpec) {
				spec.SetKubeconfig(testKubeconfig("https://hub-a.example.test", testRotatedToken))
			})).To(Succeed())
		})

		It("rejects local credential files on create and update even without namespace validation", func() {
			const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: hub
  cluster: {server: https://hub.example.test}
contexts:
- name: hub
  context: {cluster: hub, user: hub}
current-context: hub
users:
- name: hub
  user: {tokenFile: /not-required-for-this-test}
`
			hub := privatev1.Hub_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
				Spec:     privatev1.HubSpec_builder{Namespace: "orders", Kubeconfig: []byte(testKubeconfig)}.Build(),
			}.Build()
			_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{Object: hub}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("embedded credentials"))

			hub.GetSpec().SetKubeconfig([]byte("test-placeholder-kubeconfig"))
			created, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{Object: hub}.Build())
			Expect(err).NotTo(HaveOccurred())
			candidate := created.GetObject()
			candidate.GetSpec().SetKubeconfig([]byte(testKubeconfig))
			_, err = server.Update(ctx, privatev1.HubsUpdateRequest_builder{
				Object: candidate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.kubeconfig"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("embedded credentials"))

			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:      "unsafe-kubeconfig-id",
				Type:    privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
				Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
				Metadata: privatev1.Metadata_builder{
					Name: "unsafe-kubeconfig", Tenant: auth.SharedTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			store := vault.NewMockSecretStore(gomock.NewController(GinkgoT()))
			store.EXPECT().Fetch(gomock.Any(), auth.SharedTenant, gomock.Any(), "unsafe-kubeconfig").
				Return(map[string][]byte{"kubeconfig": []byte(testKubeconfig)}, nil)
			server.secretStore = store
			hub.GetMetadata().SetName(fmt.Sprintf("test-%s", uuid.NewString()[:8]))
			hub.GetSpec().SetKubeconfig(nil)
			hub.GetSpec().SetKubeconfigSecret(privatev1.SecretLocalReference_builder{Id: secret.GetObject().GetId()}.Build())
			_, err = server.Create(ctx, privatev1.HubsCreateRequest_builder{Object: hub}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		It("accepts hubs whose kubeconfig cannot be checked", func() {
			// A placeholder kubeconfig keeps the pre-existing acceptance
			// behavior; the namespace check only binds readable hubs.
			server.clusterOrderHubClientFactory = func(_ *rest.Config) (clnt.Client, error) {
				Fail("a malformed kubeconfig must not be used to construct a hub client")
				return nil, nil
			}
			_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
				Object: privatev1.Hub_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("not-a-kubeconfig"),
						Namespace:  "unchecked",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		It("Creates object", func() {
			response, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
				Object: privatev1.Hub_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("my_config"),
						Namespace:  "my_ns",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
		})

		It("List objects", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte(fmt.Sprintf("my_config_%d", i)),
							Namespace:  fmt.Sprintf("my_ns_%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.HubsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte(fmt.Sprintf("my_config_%d", i)),
							Namespace:  fmt.Sprintf("my_ns_%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.HubsListRequest_builder{
				Limit: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with offset", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte(fmt.Sprintf("my_config_%d", i)),
							Namespace:  fmt.Sprintf("my_ns_%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.HubsListRequest_builder{
				Offset: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-1))
		})

		It("List objects with filter", func() {
			// Create a few objects:
			const count = 10
			var objects []*privatev1.Hub
			for i := range count {
				response, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte(fmt.Sprintf("my_config_%d", i)),
							Namespace:  fmt.Sprintf("my_ns_%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, response.GetObject())
			}

			// List the objects:
			for _, object := range objects {
				response, err := server.List(ctx, privatev1.HubsListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
				Object: privatev1.Hub_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("my_config"),
						Namespace:  "my_ns",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Get it:
			getResponse, err := server.Get(ctx, privatev1.HubsGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Update object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
				Object: privatev1.Hub_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("my_config"),
						Namespace:  "my_ns",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Update the object:
			updateResponse, err := server.Update(ctx, privatev1.HubsUpdateRequest_builder{
				Object: privatev1.Hub_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("your_config"),
						Namespace:  "your_ns",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetKubeconfig()).To(Equal([]byte("your_config")))
			Expect(updateResponse.GetObject().GetSpec().GetNamespace()).To(Equal("your_ns"))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.HubsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetKubeconfig()).To(Equal([]byte("your_config")))
			Expect(getResponse.GetObject().GetSpec().GetNamespace()).To(Equal("your_ns"))
		})

		Describe("Kubeconfig secret reference", func() {
			var secretsDao *dao.GenericDAO[*privatev1.Secret]

			BeforeEach(func() {
				var err error
				secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "my-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
					Metadata: privatev1.Metadata_builder{
						Name:   "my-secret-name",
						Tenant: auth.SharedTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			})

			It("Creates a hub with kubeconfig_secret reference by id", func() {
				response, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ref := response.GetObject().GetSpec().GetKubeconfigSecret()
				Expect(ref.GetId()).To(Equal("my-secret-id"))
				Expect(ref.GetName()).To(Equal("my-secret-name"))
			})

			It("Creates a hub with kubeconfig_secret reference by name", func() {
				response, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Name: "my-secret-name",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ref := response.GetObject().GetSpec().GetKubeconfigSecret()
				Expect(ref.GetId()).To(Equal("my-secret-id"))
				Expect(ref.GetName()).To(Equal("my-secret-name"))
			})

			It("Rejects create when kubeconfig and kubeconfig_secret are both set", func() {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte("my_config"),
							Namespace:  "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("mutually exclusive"))
			})

			It("Rejects create when kubeconfig_secret references a non-existent secret", func() {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "missing-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("no secret"))
			})

			It("Updates a hub with kubeconfig_secret reference", func() {
				createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.kubeconfig_secret")
				Expect(err).ToNot(HaveOccurred())

				updateResponse, err := server.Update(ctx, privatev1.HubsUpdateRequest_builder{
					Object: privatev1.Hub_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.HubSpec_builder{
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: updateMask,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ref := updateResponse.GetObject().GetSpec().GetKubeconfigSecret()
				Expect(ref.GetId()).To(Equal("my-secret-id"))
				Expect(ref.GetName()).To(Equal("my-secret-name"))
			})

			It("Rejects create when kubeconfig_secret specifies neither id nor name", func() {
				_, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace:        "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must specify id or name"))
			})

			It("Rejects update when kubeconfig and kubeconfig_secret are both set", func() {
				createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec")
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.HubsUpdateRequest_builder{
					Object: privatev1.Hub_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte("inline-kubeconfig"),
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: updateMask,
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("mutually exclusive"))
			})

			It("Rejects update when kubeconfig conflicts with existing kubeconfig_secret in DB", func() {
				createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Namespace: "my_ns",
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.kubeconfig")
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.HubsUpdateRequest_builder{
					Object: privatev1.Hub_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte("inline-kubeconfig"),
						}.Build(),
					}.Build(),
					UpdateMask: updateMask,
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("mutually exclusive"))
			})

			It("Rejects update when kubeconfig_secret conflicts with existing kubeconfig in DB", func() {
				createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
					Object: privatev1.Hub_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.HubSpec_builder{
							Kubeconfig: []byte("existing-kubeconfig"),
							Namespace:  "my_ns",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.kubeconfig_secret")
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.HubsUpdateRequest_builder{
					Object: privatev1.Hub_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.HubSpec_builder{
							KubeconfigSecret: privatev1.SecretLocalReference_builder{
								Id: "my-secret-id",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: updateMask,
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("mutually exclusive"))
			})
		})

		It("Delete object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.HubsCreateRequest_builder{
				Object: privatev1.Hub_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "test-hub",
						Finalizers: []string{"a"},
					}.Build(),
					Spec: privatev1.HubSpec_builder{
						Kubeconfig: []byte("your_config"),
						Namespace:  "your_ns",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the object:
			deleteResponse, err := server.Delete(ctx, privatev1.HubsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.HubsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})
	})

})
