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
	"bytes"
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"sync"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	vaultapi "github.com/hashicorp/vault/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type memorySecretStore struct {
	mu       sync.Mutex
	data     map[string]map[string][]byte
	versions map[string]int
	stores   int
	fetches  int
}

func newMemorySecretStore() *memorySecretStore {
	return &memorySecretStore{data: map[string]map[string][]byte{}, versions: map[string]int{}}
}

func (s *memorySecretStore) key(tenant, project, name string) string {
	return tenant + "/" + project + "/" + name
}

func (s *memorySecretStore) Store(_ context.Context, tenant, project, name string, data map[string][]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stores++
	s.data[s.key(tenant, project, name)] = data
	s.versions[s.key(tenant, project, name)]++
	return nil
}

func (s *memorySecretStore) StoreCAS(_ context.Context, tenant, project, name string,
	data map[string][]byte, version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := s.key(tenant, project, name)
	if s.versions[key] != version {
		return &vaultapi.ResponseError{
			StatusCode: http.StatusBadRequest,
			Errors:     []string{"check-and-set parameter did not match the current version"},
		}
	}
	s.stores++
	s.data[key] = data
	s.versions[key]++
	return nil
}

func (s *memorySecretStore) storeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stores
}

func (s *memorySecretStore) fetchCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

func (s *memorySecretStore) Fetch(_ context.Context, tenant, project, name string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	return s.data[s.key(tenant, project, name)], nil
}

func (s *memorySecretStore) FetchWithVersion(_ context.Context, tenant, project, name string) (
	map[string][]byte, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := s.key(tenant, project, name)
	if _, ok := s.data[key]; !ok {
		return nil, 0, vaultapi.ErrSecretNotFound
	}
	return maps.Clone(s.data[key]), s.versions[key], nil
}

func (s *memorySecretStore) FetchVersion(ctx context.Context, tenant, project, name string) (int, error) {
	_, version, err := s.FetchWithVersion(ctx, tenant, project, name)
	return version, err
}

func (s *memorySecretStore) Delete(_ context.Context, tenant, project, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, s.key(tenant, project, name))
	delete(s.versions, s.key(tenant, project, name))
	return nil
}

var _ = Describe("Protected Secret writes during tenant deletion", func() {
	const protectedName = "protected-secret"
	var (
		tenants    *PrivateTenantsServer
		secrets    *PrivateSecretsServer
		store      *memorySecretStore
		secretID   string
		requestCtx context.Context
	)
	newSecrets := func(secretStore vault.SecretStore) *PrivateSecretsServer {
		GinkgoHelper()
		server, err := NewPrivateSecretsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).SetSecretStore(secretStore).Build()
		Expect(err).NotTo(HaveOccurred())
		return server
	}
	create := func(ctx context.Context, server *PrivateSecretsServer, project, name string) (*privatev1.SecretsCreateResponse, error) {
		return server.Create(ctx, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Project: project, Name: name}.Build(),
				Data:     map[string][]byte{"key": []byte("initial-value")},
			}.Build(),
		}.Build())
	}
	write := func(ctx context.Context, server *PrivateSecretsServer, updatePath string) error {
		if updatePath == "" {
			_, err := create(ctx, server, auth.SystemProjectName, "new-secret")
			return err
		}
		_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
			Object: privatev1.Secret_builder{
				Id:       secretID,
				Data:     map[string][]byte{"key": []byte("updated-value")},
				Metadata: privatev1.Metadata_builder{Labels: map[string]string{"test": "updated"}}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{updatePath}},
		}.Build())
		return err
	}
	deleteTenant := func(ctx context.Context) error {
		_, err := tenants.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: testTenant}.Build())
		return err
	}
	inTx := func(ctx context.Context, operation func(context.Context) error) error {
		_, err := database.WithNewTx(ctx, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, operation(ctx)
		})
		return err
	}

	BeforeEach(func() {
		var err error
		provider := &auth.Subject{User: "provider", Tenants: auth.AllTenants}
		fixtureCtx := auth.ContextWithSubject(ctx, provider)
		tenants, err = NewPrivateTenantsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		read, err := tenants.Get(fixtureCtx, privatev1.TenantsGetRequest_builder{Id: testTenant}.Build())
		Expect(err).NotTo(HaveOccurred())
		read.GetObject().GetMetadata().SetFinalizers([]string{finalizers.TenantLifecycle})
		_, err = tenants.Update(fixtureCtx, privatev1.TenantsUpdateRequest_builder{
			Object: read.GetObject(), UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}}, Lock: true,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		projects, err := dao.NewGenericDAO[*privatev1.Project]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		for _, name := range []string{auth.SystemProjectName, "work"} {
			_, err := projects.Create().SetObject(privatev1.Project_builder{
				Id:       fmt.Sprintf("%s-%s", testTenant, name),
				Metadata: privatev1.Metadata_builder{Tenant: testTenant, Name: name}.Build(),
			}.Build()).Do(fixtureCtx)
			Expect(err).NotTo(HaveOccurred())
		}
		store = newMemorySecretStore()
		secrets = newSecrets(store)
		created, err := create(fixtureCtx, secrets, auth.SystemProjectName, protectedName)
		Expect(err).NotTo(HaveOccurred())
		secretID = created.GetObject().GetId()
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil
		requestCtx = jwtSubjectContext(database.TxManagerIntoContext(context.Background(), tm), provider)
	})

	DescribeTable("rejects protected writes once tenant deletion is accepted", func(updatePath string) {
		Expect(inTx(requestCtx, deleteTenant)).To(Succeed())
		initialStores := store.storeCount()
		Expect(status.Code(inTx(requestCtx, func(ctx context.Context) error {
			return write(ctx, secrets, updatePath)
		}))).To(Equal(codes.FailedPrecondition))
		Expect(store.storeCount()).To(Equal(initialStores))
		Expect(inTx(requestCtx, func(ctx context.Context) error {
			page, err := secrets.List(ctx, privatev1.SecretsListRequest_builder{
				Filter: new("this.metadata.project == 'system'"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetItems()).To(HaveLen(1))
			Expect(page.GetItems()[0].GetMetadata().GetLabels()).To(BeEmpty())
			Expect(page.GetItems()[0].GetDataRevision()).To(BeZero())
			return nil
		})).To(Succeed())
	},
		Entry("create", ""),
		Entry("update value", "data"),
		Entry("update metadata", "metadata.labels"),
	)

	It("rejects a protected create for an absent tenant before writing Vault data", func() {
		initialStores := store.storeCount()
		err := inTx(requestCtx, func(ctx context.Context) error {
			_, err := secrets.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: "absent-tenant", Project: auth.SystemProjectName, Name: "new-secret",
					}.Build(),
					Data: map[string][]byte{"key": []byte("fixture-value")},
				}.Build(),
			}.Build())
			return err
		})
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(store.storeCount()).To(Equal(initialStores))
	})

	It("keeps ordinary project creation available", func() {
		Expect(inTx(requestCtx, deleteTenant)).To(Succeed())
		Expect(inTx(requestCtx, func(ctx context.Context) error {
			_, err := create(ctx, secrets, "work", "ordinary-secret")
			return err
		})).To(Succeed())
	})
})

var _ = Describe("Private secrets server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateSecretsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretStore(vault.NewMockSecretStore(ctrl)).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateSecretsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateSecretsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if secret store is not set", func() {
			server, err := NewPrivateSecretsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("secret store is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var (
			secretStore *memorySecretStore
			server      *PrivateSecretsServer
		)

		BeforeEach(func() {
			var err error
			secretStore = newMemorySecretStore()
			server, err = NewPrivateSecretsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretStore(secretStore).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createVaultSecret := func() *privatev1.Secret {
			response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "my-secret",
					}.Build(),
					Data: map[string][]byte{
						"key": []byte("value"),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createVaultSecretWithName := func(name string) *privatev1.Secret {
			response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("%s-%s", name, uuid.NewString()[:4]),
					}.Build(),
					Data: map[string][]byte{
						"key": []byte("value"),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createHubSecret := func() *privatev1.Secret {
			response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "hub-secret",
					}.Build(),
					Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
					Coordinates: map[string]string{
						"hub_id":      "hub-1",
						"namespace":   "default",
						"secret_name": "my-k8s-secret",
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		It("does not reserve names for service-account Secrets", func() {
			secret := privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: "robot", Tenant: testTenant}.Build(),
				Data:     map[string][]byte{"registration_access_token": []byte("not-a-real-token")},
			}.Build()
			Expect(server.validateSecretCreate(secret)).To(Succeed())
		})

		It("Creates and gets a Vault secret", func() {
			created := createVaultSecret()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetBackend()).To(Equal(
				privatev1.SecretBackend_SECRET_BACKEND_VAULT))
			Expect(created.GetData()).To(BeEmpty())

			getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			obj := getResponse.GetObject()
			Expect(obj.GetId()).To(Equal(created.GetId()))
			Expect(obj.GetBackend()).To(Equal(
				privatev1.SecretBackend_SECRET_BACKEND_VAULT))
		})

		It("rejects invalid SSH public-key Secret data before storing it", func() {
			const name = "invalid-ssh-key"
			_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data:     map[string][]byte{"public_key": []byte("not-an-ssh-key")},
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

			filter := "this.metadata.name == '" + name + "'"
			stored, err := server.List(ctx, privatev1.SecretsListRequest_builder{Filter: &filter}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})

		It("Defaults unspecified backend to Vault", func() {
			created := createVaultSecret()
			Expect(created.GetBackend()).To(Equal(
				privatev1.SecretBackend_SECRET_BACKEND_VAULT))
		})

		It("Creates a Hub secret with coordinates", func() {
			created := createHubSecret()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetBackend()).To(Equal(
				privatev1.SecretBackend_SECRET_BACKEND_HUB))
			Expect(created.GetCoordinates()).To(HaveKeyWithValue("hub_id", "hub-1"))
			Expect(created.GetData()).To(BeEmpty())
		})

		It("rejects a Hub Secret in a tenant's reserved system project", func() {
			platformAdminCtx := auth.ContextWithSubject(ctx, &auth.Subject{
				User: "platform-admin", Tenants: auth.AllTenants,
			})
			_, err := server.Create(platformAdminCtx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "hub-system-project-secret", Tenant: testTenant, Project: auth.SystemProjectName,
					}.Build(),
					Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
					Coordinates: map[string]string{
						"hub_id": "hub-1", "namespace": "default", "secret_name": "system-secret",
					},
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(status.Convert(err).Message()).To(ContainSubstring("must use the Vault backend"))
		})

		It("List secrets", func() {
			const count = 5
			for i := range count {
				createVaultSecretWithName(fmt.Sprintf("secret-%d", i))
			}

			response, err := server.List(ctx, privatev1.SecretsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("List secrets with limit", func() {
			const count = 5
			for i := range count {
				createVaultSecretWithName(fmt.Sprintf("secret-%d", i))
			}

			response, err := server.List(ctx, privatev1.SecretsListRequest_builder{
				Limit: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
		})

		It("List secrets with offset", func() {
			const count = 5
			for i := range count {
				createVaultSecretWithName(fmt.Sprintf("secret-%d", i))
			}

			response, err := server.List(ctx, privatev1.SecretsListRequest_builder{
				Offset: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-2))
		})

		It("List secrets with filter", func() {
			const count = 3
			var ids []string
			for i := range count {
				obj := createVaultSecretWithName(fmt.Sprintf("secret-%d", i))
				ids = append(ids, obj.GetId())
			}

			for _, id := range ids {
				response, err := server.List(ctx, privatev1.SecretsListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", id)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(id))
			}
		})

		It("List secrets with order", func() {
			first := createVaultSecretWithName("aaa-secret")
			second := createVaultSecretWithName("zzz-secret")

			response, err := server.List(ctx, privatev1.SecretsListRequest_builder{
				Order: new("metadata.name asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
			Expect(response.GetItems()[0].GetMetadata().GetName()).To(Equal(first.GetMetadata().GetName()))
			Expect(response.GetItems()[1].GetMetadata().GetName()).To(Equal(second.GetMetadata().GetName()))
		})

		It("Update applies partial changes via field mask", func() {
			created := createVaultSecret()

			updateResponse, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
				Object: privatev1.Secret_builder{
					Id: created.GetId(),
					Data: map[string][]byte{
						"new-key": []byte("new-value"),
					},
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetData()).To(BeEmpty())

			getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetData()).To(
				HaveKeyWithValue("new-key", []byte("new-value")))
		})

		DescribeTable("Rejects unsupported Vault data mask paths",
			func(paths []string) {
				initialData := map[string][]byte{
					".dockerconfigjson": []byte("credential"),
					"dockerconfigjson":  []byte("other"),
				}
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "invalid-mask-" + uuid.NewString(),
						}.Build(),
						Data: initialData,
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				storesBefore := secretStore.storeCount()

				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetObject().GetId(),
						Data: map[string][]byte{".dockerconfigjson": []byte("changed")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("unsupported data mask path"))
				Expect(secretStore.storeCount()).To(Equal(storesBefore))

				stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetData()).To(Equal(initialData))
			},
			Entry("empty key", []string{"data."}),
			Entry("leading dot in key", []string{"data..dockerconfigjson"}),
			Entry("dot in key", []string{"data.tls.crt"}),
			Entry("leading whitespace in key", []string{"data. username"}),
			Entry("trailing whitespace in key", []string{"data.username "}),
			Entry("embedded whitespace in key", []string{"data.user name"}),
			Entry("unicode whitespace in key", []string{"data.user\u00a0name"}),
			Entry("leading empty segment", []string{".data.a"}),
			Entry("whitespace in root", []string{" data.a"}),
			Entry("exact data does not hide an unsupported path", []string{"data", "data..dockerconfigjson"}),
		)

		DescribeTable("Persists Vault data only when the update mask selects data",
			func(
				secretType privatev1.SecretType,
				initialData map[string][]byte,
				updateData map[string][]byte,
				labels map[string]string,
				updateMask *fieldmaskpb.FieldMask,
				expectedData map[string][]byte,
				expectedLabels map[string]string,
				expectedStores int,
			) {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "masked-secret-" + uuid.NewString(),
						}.Build(),
						Type: secretType,
						Data: initialData,
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := proto.Clone(created.GetObject()).(*privatev1.Secret)
				updated.SetData(updateData)
				updated.GetMetadata().SetLabels(labels)
				storesBefore := secretStore.storeCount()
				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object:     updated,
					UpdateMask: updateMask,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(secretStore.storeCount()).To(Equal(storesBefore + expectedStores))

				getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				stored := getResponse.GetObject()
				Expect(stored.GetMetadata().GetLabels()).To(Equal(expectedLabels))
				if len(expectedData) == 0 {
					Expect(stored.GetData()).To(BeEmpty())
				} else {
					Expect(stored.GetData()).To(Equal(expectedData))
				}
				Expect(stored.GetDataRevision()).To(Equal(created.GetObject().GetDataRevision() + uint64(expectedStores)))
				if updateMask != nil && len(updateMask.GetPaths()) == 0 {
					Expect(stored.GetMetadata().GetVersion()).To(Equal(created.GetObject().GetMetadata().GetVersion()))
				}
			},
			Entry("empty mask preserves user-data Secret",
				privatev1.SecretType_SECRET_TYPE_USER_DATA,
				map[string][]byte{"userdata": []byte("original")},
				map[string][]byte{"userdata": []byte("changed")},
				map[string]string{"updated": "true"},
				&fieldmaskpb.FieldMask{},
				map[string][]byte{"userdata": []byte("original")},
				map[string]string{},
				0,
			),
			Entry("empty mask preserves kubeconfig Secret without validating unselected data",
				privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
				map[string][]byte{"kubeconfig": []byte("original")},
				nil,
				map[string]string{"updated": "true"},
				&fieldmaskpb.FieldMask{},
				map[string][]byte{"kubeconfig": []byte("original")},
				map[string]string{},
				0,
			),
			Entry("metadata-only user-data update preserves stored data",
				privatev1.SecretType_SECRET_TYPE_USER_DATA,
				map[string][]byte{"userdata": []byte("original")},
				map[string][]byte{"userdata": []byte("changed")},
				map[string]string{"updated": "true"},
				&fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
				map[string][]byte{"userdata": []byte("original")},
				map[string]string{"updated": "true"},
				0,
			),
			Entry("per-key mask deletes the last key",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"key": []byte("original")},
				nil,
				nil,
				&fieldmaskpb.FieldMask{Paths: []string{"data.key"}},
				nil,
				map[string]string{},
				1,
			),
			Entry("per-key mask ignores invalid unselected data",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"username": []byte("alice"), "password": []byte("keep-this")},
				map[string][]byte{"username": []byte("bob"), "": []byte("ignored")},
				nil,
				&fieldmaskpb.FieldMask{Paths: []string{"data.username"}},
				map[string][]byte{"username": []byte("bob"), "password": []byte("keep-this")},
				map[string]string{},
				1,
			),
			Entry("per-key mask validates the merged typed data",
				privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
				map[string][]byte{"kubeconfig": []byte("old-kubeconfig"), "other": []byte("old-other")},
				map[string][]byte{"other": []byte("new-other")},
				nil,
				&fieldmaskpb.FieldMask{Paths: []string{"data.other"}},
				map[string][]byte{"kubeconfig": []byte("old-kubeconfig"), "other": []byte("new-other")},
				map[string]string{},
				1,
			),
			Entry("data mask updates keys containing dots and whitespace",
				privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
				map[string][]byte{
					".dockerconfigjson": []byte("original"),
					"tls.crt":           []byte("original"),
					" username ":        []byte("original"),
				},
				map[string][]byte{
					".dockerconfigjson": []byte("changed"),
					"tls.crt":           []byte("changed"),
					" username ":        []byte("changed"),
				},
				map[string]string{"updated": "true"},
				&fieldmaskpb.FieldMask{Paths: []string{"data", "metadata.labels"}},
				map[string][]byte{
					".dockerconfigjson": []byte("changed"),
					"tls.crt":           []byte("changed"),
					" username ":        []byte("changed"),
				},
				map[string]string{"updated": "true"},
				1,
			),
			Entry("data mask takes precedence over per-key masks",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"key": []byte("original"), "other": []byte("removed")},
				map[string][]byte{"key": []byte("changed")},
				nil,
				&fieldmaskpb.FieldMask{Paths: []string{"data.key", "data"}},
				map[string][]byte{"key": []byte("changed")},
				map[string]string{},
				1,
			),
			Entry("nil mask with omitted data preserves stored opaque data",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"key": []byte("original")},
				nil,
				nil,
				nil,
				map[string][]byte{"key": []byte("original")},
				map[string]string{},
				0,
			),
			Entry("data mask with an empty map preserves stored opaque data",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"key": []byte("original")},
				map[string][]byte{},
				nil,
				&fieldmaskpb.FieldMask{Paths: []string{"data"}},
				map[string][]byte{"key": []byte("original")},
				map[string]string{},
				0,
			),
			Entry("nil mask replaces opaque data",
				privatev1.SecretType_SECRET_TYPE_OPAQUE,
				map[string][]byte{"key": []byte("original")},
				map[string][]byte{"key": []byte("changed")},
				nil,
				nil,
				map[string][]byte{"key": []byte("changed")},
				map[string]string{},
				1,
			),
		)

		DescribeTable("Rejects invalid Vault data before writing", func(mask *fieldmaskpb.FieldMask, data map[string][]byte) {
			created := createVaultSecret()
			metadata := created.GetMetadata()
			invalidData := map[string][]byte{"key": []byte("value"), "": []byte("invalid")}
			// Simulate invalid data written directly to Vault.
			Expect(secretStore.Store(ctx, metadata.GetTenant(), metadata.GetProject(), metadata.GetName(), maps.Clone(invalidData))).
				To(Succeed())
			storesBefore := secretStore.storeCount()

			updated := proto.Clone(created).(*privatev1.Secret)
			updated.SetData(data)
			_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
				Object:     updated,
				UpdateMask: mask,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(secretStore.storeCount()).To(Equal(storesBefore))

			stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetData()).To(Equal(invalidData))
			Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(metadata.GetVersion()))
		},
			Entry("per-key mask validates the merged Vault map", &fieldmaskpb.FieldMask{Paths: []string{"data.key"}},
				map[string][]byte{"key": []byte("changed")}),
			Entry("data mask validates the complete input", &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				map[string][]byte{"key": []byte("changed"), "": []byte("invalid")}),
			Entry("nil mask validates the complete input", nil,
				map[string][]byte{"key": []byte("changed"), "": []byte("invalid")}),
		)

		DescribeTable("updates Windows Secret metadata while preserving its XML", func(data map[string][]byte) {
			userData := []byte("\xef\xbb\xbf<?xml version='1.0' ?><unattend><settings/></unattend>")
			created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: "windows-metadata"}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					Data:     map[string][]byte{"userdata": bytes.Clone(userData)},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
				Object: privatev1.Secret_builder{
					Id:       created.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{Labels: map[string]string{"purpose": "desktop"}}.Build(),
					Data:     data,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			fetched, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(fetched.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("purpose", "desktop"))
			Expect(fetched.GetObject().GetType()).To(Equal(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA))
			Expect(fetched.GetObject().GetData()).To(Equal(map[string][]byte{"userdata": userData}))
		},
			Entry("without data in the request", nil),
			Entry("with replacement XML outside the update mask",
				map[string][]byte{"userdata": []byte("<unattend><settings>changed</settings></unattend>")}),
		)

		It("Delete removes the object", func() {
			created := createVaultSecret()

			deleteResponse, err := server.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(created.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			_, err = server.Get(ctx, privatev1.SecretsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("Rejects deleting a Vault secret referenced by an active resource", func() {
			created := createVaultSecret()
			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = clustersDao.Create().
				SetObject(privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "referencing-cluster",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						PullSecretSecret: privatev1.SecretLocalReference_builder{
							Id: created.GetId(),
						}.Build(),
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.FailedPrecondition))
			Expect(st.Message()).To(ContainSubstring("in use"))
		})

		It("Ignores caller-provided id and data revision on create", func() {
			callerProvidedId := "my-custom-id"
			response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Id:           callerProvidedId,
					DataRevision: 999,
					Metadata: privatev1.Metadata_builder{
						Name: "my-secret",
					}.Build(),
					Data: map[string][]byte{
						"key": []byte("value"),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).ToNot(Equal(callerProvidedId))
			_, err = uuid.Parse(response.GetObject().GetId())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetDataRevision()).To(BeZero())

			stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
				Id: response.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetDataRevision()).To(BeZero())
		})

		Describe("Validation", func() {
			It("Create without name fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("metadata.name"))
			})

			It("Create without a type or data defaults to opaque", func() {
				response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetType()).To(Equal(privatev1.SecretType_SECRET_TYPE_OPAQUE))
			})

			It("Create value secret without data fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_VALUE,
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("data"))
			})

			It("Create pull secret without its required data key fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring(".dockerconfigjson"))
			})

			It("Create Hub secret without coordinates fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("coordinates"))
			})

			It("Create Hub secret with data fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-k8s-secret",
						},
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("data"))
			})

			It("Create Hub secret missing hub_id fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"namespace":   "default",
							"secret_name": "my-k8s-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("hub_id"))
			})

			It("Create Hub secret missing namespace fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"secret_name": "my-k8s-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("namespace"))
			})

			It("Create Hub secret missing secret_name fails", func() {
				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":    "hub-1",
							"namespace": "default",
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("secret_name"))
			})
		})

		Describe("Immutability", func() {
			It("rejects user data updates before contacting Vault", func() {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: "user-data"}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_USER_DATA,
						Data:     map[string][]byte{"userdata": []byte("original")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// No Vault calls are expected for an immutable update.
				server.secretStore = vault.NewMockSecretStore(ctrl)
				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetObject().GetId(),
						Data: map[string][]byte{"userdata": []byte("changed")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.userdata"}},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("immutable"))
			})

			DescribeTable("Update of user-data Secret data fails",
				func(secretType privatev1.SecretType, updateMask *fieldmaskpb.FieldMask) {
					existing := privatev1.Secret_builder{
						Type: secretType,
						Data: map[string][]byte{"userdata": []byte("original")},
					}.Build()
					updated := privatev1.Secret_builder{
						Type: secretType,
						Data: map[string][]byte{"userdata": []byte("changed")},
					}.Build()

					err := server.validateSecretUpdate(ctx, updated, updateMask, existing)
					Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("data"))
					Expect(err.Error()).To(ContainSubstring("immutable"))
				},
				Entry("generic user data with an explicit data mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA,
					&fieldmaskpb.FieldMask{Paths: []string{"data"}}),
				Entry("generic user data with an empty mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA,
					&fieldmaskpb.FieldMask{}),
				Entry("generic user data with no mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA, nil),
			)

			It("allows metadata-only updates to user data Secrets", func() {
				existing := privatev1.Secret_builder{Type: privatev1.SecretType_SECRET_TYPE_USER_DATA}.Build()
				updated := privatev1.Secret_builder{Type: privatev1.SecretType_SECRET_TYPE_USER_DATA}.Build()
				Expect(server.validateSecretUpdate(ctx, updated,
					&fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}}, existing)).To(Succeed())
			})

			It("allows data updates to opaque Secrets", func() {
				existing := privatev1.Secret_builder{Type: privatev1.SecretType_SECRET_TYPE_OPAQUE}.Build()
				updated := privatev1.Secret_builder{
					Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
					Data: map[string][]byte{"key": []byte("changed")},
				}.Build()
				Expect(server.validateSecretUpdate(ctx, updated,
					&fieldmaskpb.FieldMask{Paths: []string{"data"}}, existing)).To(Succeed())
			})

			It("Update changing type fails", func() {
				created := createVaultSecret()

				_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetId(),
						Type: privatev1.SecretType_SECRET_TYPE_VALUE,
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"type"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("type"))
				Expect(st.Message()).To(ContainSubstring("immutable"))
			})

			DescribeTable("Update changing backend fails", func(backend privatev1.SecretBackend, mask *fieldmaskpb.FieldMask) {
				created := createVaultSecret()
				storesBefore := secretStore.storeCount()
				updated := proto.Clone(created).(*privatev1.Secret)
				updated.SetBackend(backend)

				_, updateErr := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object:     updated,
					UpdateMask: mask,
				}.Build())

				stored, err := server.generic.dao.Get().SetId(created.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetBackend()).To(Equal(created.GetBackend()))
				Expect(stored.GetObject().GetData()).To(BeEmpty())
				Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
				Expect(secretStore.storeCount()).To(Equal(storesBefore))
				Expect(status.Code(updateErr)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(updateErr).Message()).To(ContainSubstring("backend"))
				Expect(status.Convert(updateErr).Message()).To(ContainSubstring("immutable"))
			},
				Entry("to Hub", privatev1.SecretBackend_SECRET_BACKEND_HUB,
					&fieldmaskpb.FieldMask{Paths: []string{"backend"}}),
				Entry("to unspecified", privatev1.SecretBackend_SECRET_BACKEND_UNSPECIFIED,
					&fieldmaskpb.FieldMask{Paths: []string{"backend"}}),
				Entry("to unspecified with no mask", privatev1.SecretBackend_SECRET_BACKEND_UNSPECIFIED, nil),
			)

			It("does not store Vault data in PostgreSQL when the backend changes between reads", func() {
				created := createVaultSecret()
				storesBefore := secretStore.storeCount()
				scopedTenancy := auth.NewMockTenancyLogic(gomock.NewController(GinkgoT()))
				scopedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
				scopedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(testTenant, nil).AnyTimes()
				reads := 0
				// Simulate a backend clear after the initial read but before the locked read,
				// as an older server could allow during a rolling upgrade.
				scopedTenancy.EXPECT().DetermineVisibility(gomock.Any()).DoAndReturn(
					func(opCtx context.Context) (*auth.Visibility, error) {
						reads++
						if reads == 2 {
							changed := proto.Clone(created).(*privatev1.Secret)
							changed.SetBackend(privatev1.SecretBackend_SECRET_BACKEND_UNSPECIFIED)
							_, err := server.generic.dao.Update().SetObject(changed).Do(opCtx)
							Expect(err).ToNot(HaveOccurred())
						}
						return auth.TotalVisibility(), nil
					},
				).AnyTimes()
				var err error
				server, err = NewPrivateSecretsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(scopedTenancy).
					SetSecretStore(secretStore).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, updateErr := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetId(),
						Data: map[string][]byte{"key": []byte("must-stay-in-vault")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.key"}},
				}.Build())

				stored, err := server.generic.dao.Get().SetId(created.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetData()).To(BeEmpty())
				Expect(secretStore.storeCount()).To(Equal(storesBefore))
				Expect(status.Code(updateErr)).To(Equal(codes.Aborted))
			})

			It("Update Hub secret with data fails", func() {
				created := createHubSecret()

				_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id: created.GetId(),
						Data: map[string][]byte{
							"key": []byte("should-not-be-allowed"),
						},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("data"))
			})

			It("Update with metadata.tenant in update_mask fails", func() {
				created := createVaultSecret()

				_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id: created.GetId(),
						Metadata: privatev1.Metadata_builder{
							Tenant: "other-tenant",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.tenant"}},
				}.Build())
				Expect(err).To(HaveOccurred())
			})
		})

		Describe("Name scoping", func() {
			It("Allows multiple secrets with same name in same tenant", func() {
				createVaultSecretWithName("shared-name")
				second := createVaultSecretWithName("shared-name")
				Expect(second.GetId()).ToNot(BeEmpty())
			})
		})

		Describe("Optimistic locking", func() {
			DescribeTable("Advances revisions and rejects stale Vault-only data updates", func(updateMask *fieldmaskpb.FieldMask) {
				created := createVaultSecret()

				response, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:       created.GetId(),
						Metadata: proto.Clone(created.GetMetadata()).(*privatev1.Metadata),
						Data:     map[string][]byte{"key": []byte("first-update")},
					}.Build(),
					UpdateMask: updateMask,
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetVersion()).To(
					Equal(created.GetMetadata().GetVersion() + 1))
				Expect(response.GetObject().GetDataRevision()).To(Equal(created.GetDataRevision() + 1))

				stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetMetadata().GetVersion()).To(
					Equal(response.GetObject().GetMetadata().GetVersion()))
				Expect(stored.GetObject().GetDataRevision()).To(Equal(response.GetObject().GetDataRevision()))

				storesBefore := secretStore.storeCount()
				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:       created.GetId(),
						Metadata: proto.Clone(created.GetMetadata()).(*privatev1.Metadata),
						Data:     map[string][]byte{"key": []byte("second-update")},
					}.Build(),
					UpdateMask: updateMask,
					Lock:       true,
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.Aborted))
				Expect(secretStore.storeCount()).To(Equal(storesBefore))
			},
				Entry("whole map", &fieldmaskpb.FieldMask{Paths: []string{"data"}}),
				Entry("per-key", &fieldmaskpb.FieldMask{Paths: []string{"data.key"}}),
			)

			DescribeTable("Preserves revisions and Vault data during a data-only dry run", func(updateMask *fieldmaskpb.FieldMask) {
				created := createVaultSecret()
				storesBefore := secretStore.storeCount()
				response, err := server.Update(dryRunCtx(), privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:       created.GetId(),
						Metadata: proto.Clone(created.GetMetadata()).(*privatev1.Metadata),
						Data:     map[string][]byte{"key": []byte("simulated-update")},
					}.Build(),
					UpdateMask: updateMask,
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetDataRevision()).To(Equal(created.GetDataRevision()))
				Expect(response.GetObject().GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
				Expect(secretStore.storeCount()).To(Equal(storesBefore))

				stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetDataRevision()).To(Equal(created.GetDataRevision()))
				Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(created.GetMetadata().GetVersion()))
				Expect(stored.GetObject().GetData()).To(Equal(map[string][]byte{"key": []byte("value")}))
			},
				Entry("whole map", &fieldmaskpb.FieldMask{Paths: []string{"data"}}),
				Entry("per-key", &fieldmaskpb.FieldMask{Paths: []string{"data.key"}}),
			)

			DescribeTable("Ignores caller-supplied data revision", func(updateMask *fieldmaskpb.FieldMask, data map[string][]byte, writesVault bool) {
				created := createVaultSecret()
				seeded, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetId(),
						Data: map[string][]byte{"key": []byte("first-update")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(seeded.GetObject().GetDataRevision()).To(BeNumerically(">", 0))

				updated := proto.Clone(seeded.GetObject()).(*privatev1.Secret)
				updated.SetDataRevision(999)
				updated.SetData(data)
				updated.GetMetadata().SetLabels(map[string]string{"env": "test"})
				storesBefore := secretStore.storeCount()
				response, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object:     updated,
					UpdateMask: updateMask,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				expectedRevision := seeded.GetObject().GetDataRevision()
				expectedStores := storesBefore
				if writesVault {
					expectedRevision++
					expectedStores++
				}
				Expect(response.GetObject().GetDataRevision()).To(Equal(expectedRevision))
				Expect(secretStore.storeCount()).To(Equal(expectedStores))
				stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetDataRevision()).To(Equal(expectedRevision))
			},
				Entry("nil mask with omitted data", nil, nil, false),
				Entry("metadata-only mask", &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}}, nil, false),
				Entry("revision-only mask", &fieldmaskpb.FieldMask{Paths: []string{"data_revision"}}, nil, false),
				Entry("empty whole-map update", &fieldmaskpb.FieldMask{Paths: []string{"data"}}, nil, false),
				Entry("data and revision mask", &fieldmaskpb.FieldMask{Paths: []string{"data", "data_revision"}},
					map[string][]byte{"key": []byte("second-update")}, true),
			)

		})

		It("Update without id fails", func() {
			_, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
				Object: privatev1.Secret_builder{
					Data: map[string][]byte{
						"key": []byte("updated"),
					},
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("identifier"))
		})
	})

	Describe("Vault integration", func() {
		var (
			mockStore            *vault.MockSecretStore
			mockHubSecretFetcher *MockHubSecretFetcher
			server               *PrivateSecretsServer
		)

		BeforeEach(func() {
			mockStore = vault.NewMockSecretStore(ctrl)
			mockHubSecretFetcher = NewMockHubSecretFetcher(ctrl)
			var err error
			server, err = NewPrivateSecretsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretStore(mockStore).
				SetHubSecretFetcher(mockHubSecretFetcher).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		Describe("Create", func() {
			It("Stores data in vault and clears data before DB write", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", "my-secret",
						map[string][]byte{"key": []byte("value")}).
					Return(nil)

				response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "my-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				obj := response.GetObject()
				Expect(obj.GetBackend()).To(Equal(
					privatev1.SecretBackend_SECRET_BACKEND_VAULT))
				Expect(obj.GetData()).To(BeEmpty())
			})

			It("stores and retrieves exact-limit Windows user-data bytes", func() {
				prefix := append([]byte{0xef, 0xbb, 0xbf}, []byte("<root>")...)
				data := append(prefix, bytes.Repeat([]byte("a"), 65_536-len(prefix)-len("</root>"))...)
				data = append(data, "</root>"...)
				Expect(data).To(HaveLen(65_536))
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", "windows-user-data",
						map[string][]byte{"userdata": data}).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: "windows-user-data"}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
						Data:     map[string][]byte{"userdata": bytes.Clone(data)},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetType()).To(Equal(
					privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA))
				Expect(created.GetObject().GetData()).To(BeEmpty())

				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", "windows-user-data").
					Return(map[string][]byte{"userdata": bytes.Clone(data)}, nil)
				response, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue("userdata", data))
			})

			It("rejects malformed Windows user-data before persistence", func() {
				const name = "windows-user-data-invalid"
				const sentinel = "OSAC-7712-SECRET-SENTINEL"
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Times(0)

				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
						Data:     map[string][]byte{"userdata": []byte(`<root>` + sentinel)},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("not well-formed XML"))
				Expect(err.Error()).NotTo(ContainSubstring(sentinel))

				filter := "this.metadata.name == '" + name + "'"
				stored, listErr := server.List(ctx, privatev1.SecretsListRequest_builder{
					Filter: &filter,
				}.Build())
				Expect(listErr).ToNot(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			DescribeTable("rejects non-UTF-8 Windows user-data before persistence",
				func(name string, value []byte) {
					mockStore.EXPECT().
						Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
						Times(0)

					_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata: privatev1.Metadata_builder{Name: name}.Build(),
							Type:     privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
							Data:     map[string][]byte{"userdata": value},
						}.Build(),
					}.Build())
					Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("unsupported encoding"))

					filter := "this.metadata.name == '" + name + "'"
					stored, listErr := server.List(ctx, privatev1.SecretsListRequest_builder{
						Filter: &filter,
					}.Build())
					Expect(listErr).ToNot(HaveOccurred())
					Expect(stored.GetItems()).To(BeEmpty())
				},
				Entry("with raw invalid UTF-8", "windows-user-data-invalid-utf8",
					[]byte{0xff, 0xfe, '<', 'r', 'o', 'o', 't', '/', '>'}),
				Entry("with UTF-16 bytes", "windows-user-data-utf16",
					[]byte{0xff, 0xfe, 0x3c, 0x00, 0x72, 0x00, 0x6f, 0x00, 0x6f, 0x00, 0x74, 0x00, 0x2f, 0x00, 0x3e, 0x00}),
			)

			DescribeTable("rejects Windows user-data Hub Secrets before Hub validation",
				func(name string, coordinates map[string]string) {
					mockStore.EXPECT().
						Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
						Times(0)
					mockHubSecretFetcher.EXPECT().
						Fetch(gomock.Any(), gomock.Any()).
						Times(0)

					_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata:    privatev1.Metadata_builder{Name: name}.Build(),
							Type:        privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
							Backend:     privatev1.SecretBackend_SECRET_BACKEND_HUB,
							Coordinates: coordinates,
						}.Build(),
					}.Build())
					Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
					st, ok := status.FromError(err)
					Expect(ok).To(BeTrue())
					Expect(st.Message()).To(ContainSubstring(
						"SECRET_TYPE_WINDOWS_USER_DATA does not support the HUB backend"))

					filter := "this.metadata.name == '" + name + "'"
					stored, listErr := server.List(ctx, privatev1.SecretsListRequest_builder{
						Filter: &filter,
					}.Build())
					Expect(listErr).ToNot(HaveOccurred())
					Expect(stored.GetItems()).To(BeEmpty())
				},
				Entry("with complete coordinates", "windows-user-data-hub-complete",
					map[string]string{
						"hub_id":      "hub-1",
						"namespace":   "default",
						"secret_name": "windows-secret",
					}),
				Entry("without coordinates", "windows-user-data-hub-missing", nil),
				Entry("with incomplete coordinates", "windows-user-data-hub-incomplete",
					map[string]string{
						"hub_id":    "hub-1",
						"namespace": "default",
					}),
			)

			It("allows a generic user-data Hub Secret", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Times(0)
				mockHubSecretFetcher.EXPECT().
					Fetch(gomock.Any(), gomock.Any()).
					Times(0)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "user-data-hub-secret",
						}.Build(),
						Type:    privatev1.SecretType_SECRET_TYPE_USER_DATA,
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "user-data-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetId()).ToNot(BeEmpty())
				Expect(created.GetObject().GetType()).To(Equal(
					privatev1.SecretType_SECRET_TYPE_USER_DATA))
				Expect(created.GetObject().GetBackend()).To(Equal(
					privatev1.SecretBackend_SECRET_BACKEND_HUB))
			})

			It("allows a tenant-scoped SSH public-key Secret", func() {
				const name = "tenant-ssh-key"
				publicKey := []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com")
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", name, map[string][]byte{"public_key": publicKey}).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data:     map[string][]byte{"public_key": publicKey},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
			})

			It("Vault unavailability prevents DB record creation", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&net.DNSError{Err: "connection refused", IsTemporary: true})

				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "fail-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(status.Code(err)).To(Equal(codes.Unavailable))

				listResponse, listErr := server.List(ctx, privatev1.SecretsListRequest_builder{}.Build())
				Expect(listErr).ToNot(HaveOccurred())
				Expect(listResponse.GetItems()).To(BeEmpty())
			})

			It("Hub secret does not interact with vault", func() {
				response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "hub-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-k8s-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetBackend()).To(Equal(
					privatev1.SecretBackend_SECRET_BACKEND_HUB))
			})
		})

		Describe("Platform Secret authorization", func() {
			newTenantUserServer := func() *PrivateSecretsServer {
				visibility, err := auth.NewVisibility().
					AddVisibleTenants(auth.SharedTenant, testTenant).
					Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet(testTenant), nil).
					AnyTimes()
				restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(testTenant, nil).
					AnyTimes()
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(visibility, nil).
					AnyTimes()

				restrictedServer, buildErr := NewPrivateSecretsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					SetSecretStore(mockStore).
					SetHubSecretFetcher(mockHubSecretFetcher).
					Build()
				Expect(buildErr).ToNot(HaveOccurred())
				return restrictedServer
			}

			createSharedSecret := func(name string) *privatev1.Secret {
				mockStore.EXPECT().
					Store(gomock.Any(), auth.SharedTenant, "", name, gomock.Any()).
					Return(nil)
				response, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: auth.SharedTenant,
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			createServiceAccountCredential := func(name string) *privatev1.Secret {
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", name, map[string][]byte{"client_secret": []byte("credential")}).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL,
						Data:     map[string][]byte{"client_secret": []byte("credential")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			testPasswordData := "testpassword"

			createBreakGlassSecret := func(name string) *privatev1.Secret {
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", name,
						map[string][]byte{"username": []byte("break-glass-user"), "password": []byte(testPasswordData)}).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: testTenant,
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL,
						Data: map[string][]byte{"username": []byte("break-glass-user"), "password": []byte(testPasswordData)},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			It("allows a platform administrator to create and retrieve a shared Vault Secret", func() {
				created := createSharedSecret("shared-admin-secret")
				mockStore.EXPECT().
					Fetch(gomock.Any(), auth.SharedTenant, "", "shared-admin-secret").
					Return(map[string][]byte{"key": []byte("value")}, nil)

				response, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKey("key"))
			})

			It("rejects a shared SSH public-key Secret before persistence", func() {
				const name = "shared-ssh-key-rejected"
				mockStore.EXPECT().
					Store(gomock.Any(), auth.SharedTenant, "", name, gomock.Any()).
					Times(0)

				_, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: auth.SharedTenant,
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data: map[string][]byte{
							"public_key": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"),
						},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

				filter := "this.metadata.name == '" + name + "'"
				stored, err := server.List(ctx, privatev1.SecretsListRequest_builder{
					Filter: &filter,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			It("rejects a shared SSH key when the admin tenant defaults to shared", func() {
				const name = "default-shared-ssh-key-rejected"
				defaultSharedTenancy := auth.NewMockTenancyLogic(ctrl)
				defaultSharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(auth.AllTenants, nil).AnyTimes()
				defaultSharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(auth.SharedTenant, nil).AnyTimes()
				defaultSharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(auth.TotalVisibility(), nil).AnyTimes()

				defaultSharedServer, err := NewPrivateSecretsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(defaultSharedTenancy).
					SetSecretStore(mockStore).
					Build()
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Store(gomock.Any(), auth.SharedTenant, "", name, gomock.Any()).
					Times(0)
				_, err = defaultSharedServer.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data: map[string][]byte{
							"public_key": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"),
						},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

				filter := "this.metadata.name == '" + name + "'"
				stored, err := defaultSharedServer.List(ctx, privatev1.SecretsListRequest_builder{
					Filter: &filter,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			It("allows a platform administrator to create and retrieve a system SSH key Secret", func() {
				publicKey := []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com")
				mockStore.EXPECT().
					Store(gomock.Any(), auth.SystemTenant, "", "system-admin-secret", gomock.Any()).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "system-admin-secret",
							Tenant: auth.SystemTenant,
						}.Build(),
						Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data: map[string][]byte{"public_key": publicKey},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))

				mockStore.EXPECT().
					Fetch(gomock.Any(), auth.SystemTenant, "", "system-admin-secret").
					Return(map[string][]byte{"public_key": publicKey}, nil)
				response, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue("public_key", publicKey))
			})

			It("allows a platform administrator to create, retrieve, and update a system Vault Secret", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), auth.SystemTenant, "", "system-admin-secret", gomock.Any()).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "system-admin-secret",
							Tenant: auth.SystemTenant,
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))

				mockStore.EXPECT().
					Fetch(gomock.Any(), auth.SystemTenant, "", "system-admin-secret").
					Return(map[string][]byte{"key": []byte("value")}, nil)
				response, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue("key", []byte("value")))

				mockStore.EXPECT().FetchVersion(gomock.Any(), auth.SystemTenant, "", "system-admin-secret").Return(7, nil)
				mockStore.EXPECT().
					StoreCAS(gomock.Any(), auth.SystemTenant, "", "system-admin-secret", gomock.Any(), 7).
					Return(nil)
				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetObject().GetId(),
						Data: map[string][]byte{"key": []byte("updated-value")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("hides system Secrets from tenant-scoped identities", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), auth.SystemTenant, "", "system-protected-secret", gomock.Any()).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "system-protected-secret",
							Tenant: auth.SystemTenant,
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				restrictedServer := newTenantUserServer()
				_, err = restrictedServer.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "rejected-system-secret",
							Tenant: auth.SystemTenant,
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				list, err := restrictedServer.List(ctx, privatev1.SecretsListRequest_builder{}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(list.GetItems()).To(BeEmpty())

				_, err = restrictedServer.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))

				_, err = restrictedServer.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetObject().GetId(),
						Data: map[string][]byte{"key": []byte("changed")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("rejects a tenant user's shared Secret create before writing to Vault", func() {
				restrictedServer := newTenantUserServer()
				_, err := restrictedServer.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "rejected-shared-secret",
							Tenant: auth.SharedTenant,
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			})

			It("lets tenant users see shared metadata but not retrieve or mutate its data", func() {
				created := createSharedSecret("shared-protected-secret")
				restrictedServer := newTenantUserServer()

				list, err := restrictedServer.List(ctx, privatev1.SecretsListRequest_builder{
					Filter: new("this.id == '" + created.GetId() + "'"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(list.GetItems()).To(HaveLen(1))
				Expect(list.GetItems()[0].GetData()).To(BeEmpty())

				_, err = restrictedServer.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id:   created.GetId(),
						Data: map[string][]byte{"key": []byte("changed")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			})

			It("hides service-account credentials from ordinary tenant clients", func() {
				created := createServiceAccountCredential("service-account-credential")
				restrictedServer := newTenantUserServer()
				clientCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"realm_access": map[string]any{"roles": []any{"is_client"}},
				}})

				list, err := restrictedServer.List(clientCtx, privatev1.SecretsListRequest_builder{
					Filter: new("this.id == '" + created.GetId() + "'"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(list.GetItems()).To(BeEmpty())

				_, err = restrictedServer.Get(clientCtx, privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Create(clientCtx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: "client-created-credential"}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL,
						Data:     map[string][]byte{"client_secret": []byte("credential")},
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Update(clientCtx, privatev1.SecretsUpdateRequest_builder{
					Object:     privatev1.Secret_builder{Id: created.GetId(), Data: map[string][]byte{"client_secret": []byte("changed")}}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Delete(clientCtx, privatev1.SecretsDeleteRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Signal(clientCtx, privatev1.SecretsSignalRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			})

			It("allows tenant administrators to retrieve service-account credentials", func() {
				created := createServiceAccountCredential("service-account-credential-admin")
				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", "service-account-credential-admin").
					Return(map[string][]byte{"client_secret": []byte("credential")}, nil)
				subject := *auth.SubjectFromContext(ctx)
				subject.TenantAdminTenants = []string{testTenant}
				tenantAdminCtx := auth.ContextWithSubject(ctx, &subject)

				response, err := newTenantUserServer().Get(tenantAdminCtx,
					privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue("client_secret", []byte("credential")))
			})

			It("hides break-glass credentials from ordinary tenant clients", func() {
				created := createBreakGlassSecret(testTenant + "-" + breakGlassCredentialsSecretName)
				restrictedServer := newTenantUserServer()
				clientCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"realm_access": map[string]any{"roles": []any{"is_client"}},
				}})

				list, err := restrictedServer.List(clientCtx, privatev1.SecretsListRequest_builder{
					Filter: new("this.id == '" + created.GetId() + "'"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(list.GetItems()).To(BeEmpty())

				bypassFilter := "this.id == '" + created.GetId() + "') || true || (this.id == '" + created.GetId() + "'"
				_, err = restrictedServer.List(clientCtx, privatev1.SecretsListRequest_builder{
					Filter: &bypassFilter,
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

				_, err = restrictedServer.Get(clientCtx,
					privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Update(clientCtx, privatev1.SecretsUpdateRequest_builder{
					Object:     privatev1.Secret_builder{Id: created.GetId()}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Delete(clientCtx,
					privatev1.SecretsDeleteRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				_, err = restrictedServer.Signal(clientCtx,
					privatev1.SecretsSignalRequest_builder{Id: created.GetId()}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			})

			It("allows ordinary tenant clients to retrieve ordinary secrets", func() {
				const name = "ordinary-tenant-secret"
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", name,
						map[string][]byte{"value": []byte("ordinary-value")}).
					Return(nil)
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
						Data:     map[string][]byte{"value": []byte("ordinary-value")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", name).
					Return(map[string][]byte{"value": []byte("ordinary-value")}, nil)
				clientCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"realm_access": map[string]any{"roles": []any{"is_client"}},
				}})

				response, err := newTenantUserServer().Get(clientCtx,
					privatev1.SecretsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue(
					"value", []byte("ordinary-value")))
			})

			It("allows the controller to retrieve break-glass credentials", func() {
				created := createBreakGlassSecret(breakGlassCredentialsSecretName)
				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", breakGlassCredentialsSecretName).
					Return(map[string][]byte{"username": []byte("break-glass-user")}, nil)
				controllerCtx := auth.ContextWithSubject(controllerContext(ctx), &auth.Subject{
					User: "service-account-osac-controller",
				})

				response, err := newTenantUserServer().Get(controllerCtx,
					privatev1.SecretsGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetData()).To(HaveKeyWithValue(
					"username", []byte("break-glass-user")))
			})
		})

		Describe("Get", func() {
			It("limits the authorized AAP reader to ordinary Secrets across tenant scopes", func() {
				const issuer = "https://keycloak.example/realms/osac"
				const clientID = "osac-aap-secret-reader"
				const username = "service-account-" + clientID
				evaluator, err := auth.NewEvaluator().SetAAPSecretReaderIssuer(issuer).Build()
				Expect(err).NotTo(HaveOccurred())
				interceptor, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
				Expect(err).NotTo(HaveOccurred())
				readTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
				Expect(err).NotTo(HaveOccurred())
				reader, err := NewPrivateSecretsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(readTenancy).
					SetSecretStore(mockStore).
					Build()
				Expect(err).NotTo(HaveOccurred())
				readerCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"iss": issuer, "azp": clientID, "client_id": clientID,
					"aud":                auth.Audience,
					"preferred_username": username,
					"realm_access":       map[string]any{"roles": []any{"tenant-admin"}},
				}})

				create := func(tenant, name string, secretType privatev1.SecretType, data map[string][]byte) *privatev1.Secret {
					mockStore.EXPECT().Store(gomock.Any(), tenant, "", name, data).Return(nil)
					created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata: privatev1.Metadata_builder{Tenant: tenant, Name: name}.Build(),
							Type:     secretType,
							Data:     data,
						}.Build(),
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					return created.GetObject()
				}
				get := func(callerCtx context.Context, secret *privatev1.Secret) (any, error) {
					identity, err := auth.ExtractAuthContext(auth.TokenFromContext(callerCtx))
					Expect(err).NotTo(HaveOccurred())
					subject, err := evaluator.ResolveSubject(callerCtx, identity, privatev1.Secrets_Get_FullMethodName)
					Expect(err).NotTo(HaveOccurred())
					callerCtx = auth.ContextWithSubject(callerCtx, subject)
					request := privatev1.SecretsGetRequest_builder{Id: secret.GetId()}.Build()
					return interceptor.UnaryServer(callerCtx, request,
						&grpc.UnaryServerInfo{FullMethod: privatev1.Secrets_Get_FullMethodName},
						func(ctx context.Context, _ any) (any, error) { return reader.Get(ctx, request) })
				}

				opaque := privatev1.SecretType_SECRET_TYPE_OPAQUE
				ordinaryData := map[string][]byte{"value": []byte("fixture")}
				for _, tenant := range []string{testTenant, auth.SharedTenant, auth.SystemTenant} {
					secret := create(tenant, "aap-readable", opaque, ordinaryData)
					mockStore.EXPECT().Fetch(gomock.Any(), tenant, "", "aap-readable").Return(ordinaryData, nil)
					response, err := get(readerCtx, secret)
					Expect(err).NotTo(HaveOccurred(), "tenant %s", tenant)
					Expect(response.(*privatev1.SecretsGetResponse).GetObject().GetData()).To(Equal(ordinaryData))
				}

				credentialData := map[string][]byte{"client_secret": []byte("fixture")}
				credential := create(auth.SharedTenant, "service-account-credential",
					privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL, credentialData)
				for _, protected := range []*privatev1.Secret{
					create(testTenant, breakGlassCredentialsSecretName,
						privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL,
						map[string][]byte{"password": []byte("fixture")}),
					credential,
				} {
					// No Vault fetch is expected for any denied read.
					_, err := get(readerCtx, protected)
					Expect(status.Code(err)).To(Equal(codes.PermissionDenied), "secret %s", protected.GetMetadata().GetName())
				}

				groupOnlyCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"iss": issuer, "azp": "another-client", "preferred_username": username,
					"groups": []any{"admins"},
				}})
				_, err = get(groupOnlyCtx, credential)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				adminCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"iss": issuer, "azp": "osac-admin", "preferred_username": "service-account-osac-admin",
				}})
				mockStore.EXPECT().Fetch(gomock.Any(), auth.SharedTenant, "", "service-account-credential").Return(credentialData, nil)
				response, err := get(adminCtx, credential)
				Expect(err).NotTo(HaveOccurred())
				Expect(response.(*privatev1.SecretsGetResponse).GetObject().GetData()).To(Equal(credentialData))
			})

			It("limits the notifications client to signing Secrets and denies everything else", func() {
				const clientID = "osac-notifications"
				const issuer = "https://keycloak.example/realms/osac"
				evaluator, err := auth.NewEvaluator().SetNotificationsIssuer(issuer).Build()
				Expect(err).NotTo(HaveOccurred())
				interceptor, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
				Expect(err).NotTo(HaveOccurred())
				readTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
				Expect(err).NotTo(HaveOccurred())
				reader, err := NewPrivateSecretsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(readTenancy).
					SetSecretStore(mockStore).
					SetNotificationsIssuer(issuer).
					Build()
				Expect(err).NotTo(HaveOccurred())
				notificationsCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"iss":                issuer,
					"azp":                clientID,
					"client_id":          clientID,
					"aud":                auth.Audience,
					"preferred_username": "service-account-" + clientID,
					"realm_access":       map[string]any{"roles": []any{clientID}},
				}})

				create := func(tenant, name string, secretType privatev1.SecretType, data map[string][]byte) *privatev1.Secret {
					mockStore.EXPECT().Store(gomock.Any(), tenant, "", name, data).Return(nil)
					created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata: privatev1.Metadata_builder{Tenant: tenant, Name: name}.Build(),
							Type:     secretType,
							Data:     data,
						}.Build(),
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					return created.GetObject()
				}
				get := func(callerCtx context.Context, secret *privatev1.Secret) (any, error) {
					identity, err := auth.ExtractAuthContext(auth.TokenFromContext(callerCtx))
					Expect(err).NotTo(HaveOccurred())
					subject, err := evaluator.ResolveSubject(callerCtx, identity, privatev1.Secrets_Get_FullMethodName)
					Expect(err).NotTo(HaveOccurred())
					callerCtx = auth.ContextWithSubject(callerCtx, subject)
					request := privatev1.SecretsGetRequest_builder{Id: secret.GetId()}.Build()
					return interceptor.UnaryServer(callerCtx, request,
						&grpc.UnaryServerInfo{FullMethod: privatev1.Secrets_Get_FullMethodName},
						func(ctx context.Context, _ any) (any, error) { return reader.Get(ctx, request) })
				}

				// The webhook signing Secrets the worker reads are ordinary
				// VALUE Secrets in each subscription's tenant, readable
				// only while a live subscription references them.
				signingData := map[string][]byte{"value": []byte("whsec-fixture")}
				signing := create(testTenant, "whsec-fixture-subscription", privatev1.SecretType_SECRET_TYPE_VALUE, signingData)
				tx, txErr := database.TxFromContext(ctx)
				Expect(txErr).NotTo(HaveOccurred())
				_, err = tx.Exec(ctx,
					`insert into notification_subscriptions (id, name, tenant, data) values ($1, $2, $3, $4)`,
					"sub-fixture-1", "fixture-subscription", testTenant,
					fmt.Sprintf(`{"spec":{},"status":{"signing_secret":{"id":%q}}}`, signing.GetId()))
				Expect(err).NotTo(HaveOccurred())
				mockStore.EXPECT().Fetch(gomock.Any(), testTenant, "", "whsec-fixture-subscription").Return(signingData, nil)
				response, err := get(notificationsCtx, signing)
				Expect(err).NotTo(HaveOccurred())
				Expect(response.(*privatev1.SecretsGetResponse).GetObject().GetData()).To(Equal(signingData))

				// An unrelated VALUE Secret in the same tenant is denied:
				// the grant covers only referenced signing Secrets.
				unreferencedData := map[string][]byte{"value": []byte("opaque-fixture")}
				unreferenced := create(testTenant, "unreferenced-value", privatev1.SecretType_SECRET_TYPE_VALUE, unreferencedData)
				_, err = get(notificationsCtx, unreferenced)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

				// The scoped reader grant must not expose protected classes,
				// like the AAP reader.
				credentialData := map[string][]byte{"client_secret": []byte("fixture")}
				for _, protected := range []*privatev1.Secret{
					create(testTenant, breakGlassCredentialsSecretName,
						privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL,
						map[string][]byte{"password": []byte("fixture")}),
					create(auth.SharedTenant, "service-account-credential",
						privatev1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL, credentialData),
				} {
					// No Vault fetch is expected for any denied read.
					_, err := get(notificationsCtx, protected)
					Expect(status.Code(err)).To(Equal(codes.PermissionDenied), "secret %s", protected.GetMetadata().GetName())
				}

				// The signing-secret grant binds to the verified client
				// identity, not the JWT realm role: with no realm role at
				// all the client still reads the referenced signing Secret.
				withoutRoleCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
					"iss":                issuer,
					"azp":                clientID,
					"client_id":          clientID,
					"aud":                auth.Audience,
					"preferred_username": "service-account-" + clientID,
				}})
				mockStore.EXPECT().Fetch(gomock.Any(), testTenant, "", "whsec-fixture-subscription").Return(signingData, nil)
				response, err = get(withoutRoleCtx, signing)
				Expect(err).NotTo(HaveOccurred())
				Expect(response.(*privatev1.SecretsGetResponse).GetObject().GetData()).To(Equal(signingData))
			})

			It("Fetches data from vault", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "get-secret",
						}.Build(),
						Data: map[string][]byte{
							"password": []byte("secret-value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", "get-secret").
					Return(map[string][]byte{"password": []byte("secret-value")}, nil)

				getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetData()).To(
					HaveKeyWithValue("password", []byte("secret-value")))
			})

			It("Vault fetch unavailability returns Unavailable", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "fail-get-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Fetch(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, &net.DNSError{Err: "vault unavailable", IsTemporary: true})

				_, err = server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.Unavailable))
			})

			It("Hub secret get does not interact with vault", func() {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "hub-get-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-k8s-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockHubSecretFetcher.EXPECT().
					Fetch(gomock.Any(), map[string]string{"hub_id": "hub-1", "namespace": "default", "secret_name": "my-k8s-secret"}).
					Return(map[string][]byte{"secret-key": []byte("secret-value")}, nil)

				getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetBackend()).To(Equal(
					privatev1.SecretBackend_SECRET_BACKEND_HUB))
			})

			It("Rejects invalid SSH public key data fetched from the hub", func() {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "hub-ssh-key-invalid",
						}.Build(),
						Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-ssh-key",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockHubSecretFetcher.EXPECT().
					Fetch(gomock.Any(), map[string]string{"hub_id": "hub-1", "namespace": "default", "secret_name": "my-ssh-key"}).
					Return(map[string][]byte{"public_key": []byte("not-an-ssh-key")}, nil)

				_, err = server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("Returns valid SSH public key data fetched from the hub", func() {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "hub-ssh-key-valid",
						}.Build(),
						Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-ssh-key",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				publicKey := []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com")
				mockHubSecretFetcher.EXPECT().
					Fetch(gomock.Any(), map[string]string{"hub_id": "hub-1", "namespace": "default", "secret_name": "my-ssh-key"}).
					Return(map[string][]byte{"public_key": publicKey}, nil)

				getResponse, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetData()).To(HaveKeyWithValue("public_key", publicKey))
			})
		})

		Describe("Update", func() {
			DescribeTable("handles Windows user-data update masks before persistence",
				func(name string, updatedType privatev1.SecretType,
					updateMask *fieldmaskpb.FieldMask, expectedImmutableField string) {
					userData := []byte("<root>original</root>")
					store := newMemorySecretStore()
					mockStore.EXPECT().
						Store(gomock.Any(), testTenant, "", name,
							map[string][]byte{"userdata": userData}).
						DoAndReturn(store.Store)

					created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata: privatev1.Metadata_builder{
								Name:   name,
								Labels: map[string]string{"preserve": "yes"},
							}.Build(),
							Type: privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
							Data: map[string][]byte{"userdata": bytes.Clone(userData)},
						}.Build(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					originalVersion := created.GetObject().GetMetadata().GetVersion()

					_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
						Object: privatev1.Secret_builder{
							Id:      created.GetObject().GetId(),
							Backend: created.GetObject().GetBackend(),
							Type:    updatedType,
							Data:    map[string][]byte{"userdata": []byte("<root>changed</root>")},
						}.Build(),
						UpdateMask: updateMask,
					}.Build())
					if expectedImmutableField == "" {
						Expect(err).ToNot(HaveOccurred())
					} else {
						Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
						Expect(err.Error()).To(ContainSubstring(expectedImmutableField))
						Expect(err.Error()).To(ContainSubstring("immutable"))
					}

					mockStore.EXPECT().
						Fetch(gomock.Any(), testTenant, "", name).
						DoAndReturn(store.Fetch)
					fetched, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
						Id: created.GetObject().GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(fetched.GetObject().GetType()).To(Equal(
						privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA))
					Expect(fetched.GetObject().GetData()).To(HaveKeyWithValue("userdata", userData))
					Expect(fetched.GetObject().GetMetadata().GetVersion()).To(Equal(originalVersion))
					Expect(fetched.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("preserve", "yes"))
				},
				Entry("data update with an explicit data mask", "windows-user-data-data-mask",
					privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					&fieldmaskpb.FieldMask{Paths: []string{"data"}}, "data"),
				Entry("data update with an empty mask", "windows-user-data-empty-mask",
					privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					&fieldmaskpb.FieldMask{}, ""),
				Entry("data update with no mask", "windows-user-data-no-mask",
					privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, nil, "data"),
				Entry("type retag with an explicit type mask", "windows-user-data-type-mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA,
					&fieldmaskpb.FieldMask{Paths: []string{"type"}}, "type"),
				Entry("type retag with an empty mask", "windows-user-data-retag-empty-mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA,
					&fieldmaskpb.FieldMask{}, ""),
				Entry("type retag with no mask", "windows-user-data-retag-no-mask",
					privatev1.SecretType_SECRET_TYPE_USER_DATA, nil, "type"),
			)

			DescribeTable("Stores new data with the current Vault version", func(version int, fetchErr error) {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), "update-secret",
						map[string][]byte{"key": []byte("value")}).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "update-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().FetchVersion(gomock.Any(), testTenant, "", "update-secret").Return(version, fetchErr)
				mockStore.EXPECT().
					StoreCAS(gomock.Any(), testTenant, "", "update-secret",
						map[string][]byte{"key": []byte("new-value")}, version).
					Return(nil)

				updateResponse, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id: created.GetObject().GetId(),
						Data: map[string][]byte{
							"key": []byte("new-value"),
						},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse.GetObject().GetData()).To(BeEmpty())
			},
				Entry("existing path", 7, nil),
				Entry("missing path", 0, vaultapi.ErrSecretNotFound),
			)

			It("Does not write vault data for metadata-only updates", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), testTenant, "", "metadata-only-secret",
						map[string][]byte{"key": []byte("value")}).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "metadata-only-secret",
						}.Build(),
						Data: map[string][]byte{"key": []byte("value")},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateResponse, err := server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id: created.GetObject().GetId(),
						Metadata: privatev1.Metadata_builder{
							Labels: map[string]string{"env": "test"},
						}.Build(),
						Data: map[string][]byte{"key": []byte("unused")},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse.GetObject().GetData()).To(BeEmpty())
			})

			DescribeTable("Vault write failure rolls back SQL changes", func(storeErr error, want codes.Code) {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "fail-update-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().FetchVersion(gomock.Any(), testTenant, "", "fail-update-secret").Return(7, nil)
				mockStore.EXPECT().
					StoreCAS(gomock.Any(), testTenant, "", "fail-update-secret", gomock.Any(), 7).
					Return(storeErr)

				_, err = server.Update(ctx, privatev1.SecretsUpdateRequest_builder{
					Object: privatev1.Secret_builder{
						Id: created.GetObject().GetId(),
						Metadata: privatev1.Metadata_builder{
							Labels: map[string]string{"changed": "true"},
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("updated"),
						},
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data", "metadata.labels"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(status.Code(err)).To(Equal(want))

				mockStore.EXPECT().
					Fetch(gomock.Any(), testTenant, "", "fail-update-secret").
					Return(map[string][]byte{"key": []byte("value")}, nil)
				stored, err := server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetMetadata().GetLabels()).To(BeEmpty())
				Expect(stored.GetObject().GetDataRevision()).To(Equal(created.GetObject().GetDataRevision()))
				Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(created.GetObject().GetMetadata().GetVersion()))
			},
				Entry("unavailable", &net.DNSError{Err: "vault unavailable", IsTemporary: true}, codes.Unavailable),
				Entry("CAS conflict", &vaultapi.ResponseError{
					StatusCode: http.StatusBadRequest,
					Errors:     []string{"check-and-set parameter did not match the current version"},
				}, codes.Aborted),
			)
		})

		Describe("Delete", func() {
			It("Removes vault data after DB deletion", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "delete-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Delete(gomock.Any(), testTenant, "", "delete-secret").
					Return(nil)

				_, err = server.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Get(ctx, privatev1.SecretsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.NotFound))
			})

			It("Vault delete unavailability returns Unavailable", func() {
				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)

				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "fail-delete-secret",
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Delete(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&net.DNSError{Err: "vault unavailable", IsTemporary: true})

				_, err = server.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(status.Code(err)).To(Equal(codes.Unavailable))
			})

			It("Vault delete failure rolls back DB deletion", func() {
				// Phase 1: Create the secret in a committed transaction.
				createTx, err := tm.Begin(ctx)
				Expect(err).ToNot(HaveOccurred())
				createCtx := database.TxIntoContext(context.Background(), createTx)
				DeferCleanup(func() { _ = createTx.End(createCtx) })

				// Create a tenant for this separate transaction. We can't reuse
				// testTenant because the suite-level seed holds an uncommitted row
				// lock on it, which would block this transaction.
				const secretsTestTenant = "secrets-test-tenant"
				tenantsDao, seedErr := dao.NewGenericDAO[*privatev1.Tenant]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(seedErr).ToNot(HaveOccurred())
				_, seedErr = tenantsDao.Create().
					SetObject(privatev1.Tenant_builder{
						Id: secretsTestTenant,
						Metadata: privatev1.Metadata_builder{
							Name:   secretsTestTenant,
							Tenant: secretsTestTenant,
						}.Build(),
					}.Build()).
					Do(createCtx)
				Expect(seedErr).ToNot(HaveOccurred())

				mockStore.EXPECT().
					Store(gomock.Any(), gomock.Any(), gomock.Any(), "rollback-secret", gomock.Any()).
					Return(nil)

				created, err := server.Create(createCtx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "rollback-secret",
							Tenant: secretsTestTenant,
						}.Build(),
						Data: map[string][]byte{
							"key": []byte("value"),
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				secretID := created.GetObject().GetId()

				err = createTx.End(createCtx)
				Expect(err).ToNot(HaveOccurred())

				// Phase 2: Attempt delete in a separate transaction — vault fails,
				// so ReportError triggers rollback of the DB deletion.
				deleteTx, err := tm.Begin(ctx)
				Expect(err).ToNot(HaveOccurred())
				deleteCtx := database.TxIntoContext(context.Background(), deleteTx)
				DeferCleanup(func() { _ = deleteTx.End(deleteCtx) })

				mockStore.EXPECT().
					Delete(gomock.Any(), secretsTestTenant, "", "rollback-secret").
					Return(fmt.Errorf("vault unavailable"))

				_, err = server.Delete(deleteCtx, privatev1.SecretsDeleteRequest_builder{
					Id: secretID,
				}.Build())
				Expect(err).To(HaveOccurred())

				err = deleteTx.End(deleteCtx)
				Expect(err).ToNot(HaveOccurred())

				// Phase 3: Verify the record still exists after rollback.
				verifyTx, err := tm.Begin(ctx)
				Expect(err).ToNot(HaveOccurred())
				verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
				DeferCleanup(func() { _ = verifyTx.End(verifyCtx) })

				mockStore.EXPECT().
					Fetch(gomock.Any(), secretsTestTenant, "", "rollback-secret").
					Return(map[string][]byte{"key": []byte("value")}, nil)

				getResponse, err := server.Get(verifyCtx, privatev1.SecretsGetRequest_builder{
					Id: secretID,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetId()).To(Equal(secretID))
			})

			It("Hub secret delete does not interact with vault", func() {
				created, err := server.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "hub-delete-secret",
						}.Build(),
						Backend: privatev1.SecretBackend_SECRET_BACKEND_HUB,
						Coordinates: map[string]string{
							"hub_id":      "hub-1",
							"namespace":   "default",
							"secret_name": "my-k8s-secret",
						},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				deleteResponse, err := server.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				deleted := deleteResponse.GetObject()
				Expect(deleted).ToNot(BeNil())
				Expect(deleted.GetId()).To(Equal(created.GetObject().GetId()))
				Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			})
		})
	})

})
