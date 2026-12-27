/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public secrets", Ordered, Label("secrets", "vault", "area:core"), func() {
	// OSAC-8472: skipped until the OpenBao JWT login race is fixed upstream
	// (openbao/openbao#4703). The Dec 15 CI campaign hit 4/100 failures
	// across this and the VAST storage spec, two each.
	XIt("preserves shared metadata and platform-global Secret visibility", func(ctx context.Context) {
		admin := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
		provider := publicv1.NewSecretsClient(tool.InternalView().AdminConn())
		tokenSource, err := tool.makeKeycloakTokenSource(ctx, "adam", usersPassword)
		Expect(err).NotTo(HaveOccurred())
		connection, err := tool.makeGrpcConn(externalServiceAddr, tokenSource)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(connection.Close)
		tenant := publicv1.NewSecretsClient(connection)
		name := "scope-fixture-" + uuid.New()
		value := []byte("synthetic scope fixture")
		create := func(owner string) string {
			GinkgoHelper()
			response, err := admin.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Tenant: owner, Name: name}.Build(),
					Data:     map[string][]byte{"value": value},
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := response.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, err := admin.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
				Expect(err).NotTo(HaveOccurred())
			})
			return id
		}
		sharedID := create(auth.SharedTenant)
		globalID := create(auth.SystemTenant)
		visible, err := tenant.List(ctx, publicv1.SecretsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(visible.GetTotal()).To(Equal(int32(1)))
		Expect(visible.GetItems()).To(HaveLen(1))
		Expect(visible.GetItems()[0].GetId()).To(Equal(sharedID))
		Expect(visible.GetItems()[0].GetData()).To(BeEmpty())
		_, err = tenant.Get(ctx, publicv1.SecretsGetRequest_builder{Id: sharedID}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
		global := publicv1.SecretsGetRequest_builder{Id: globalID}.Build()
		_, err = tenant.Get(ctx, global)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		result, err := provider.Get(ctx, global)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.GetObject().GetData()).To(HaveKeyWithValue("value", value))
	})

	Describe("CRUD lifecycle", Ordered, func() {
		var (
			conn          *grpc.ClientConn
			secretsClient publicv1.SecretsClient
			secretId      string
			secretName    string
			initialData   map[string][]byte
			updatedData   map[string][]byte
		)

		BeforeAll(func(ctx context.Context) {
			secretName = fmt.Sprintf("test-secret-%s", uuid.New()[24:32])
			initialData = map[string][]byte{
				"username": []byte("admin"),
				"password": []byte("s3cr3t"),
			}
			updatedData = map[string][]byte{
				"username": []byte("admin"),
				"password": []byte("n3w-s3cr3t"),
			}

			tokenSource, err := tool.makeKeycloakTokenSource(ctx, "adam", usersPassword)
			Expect(err).ToNot(HaveOccurred())
			conn, err = tool.makeGrpcConn(externalServiceAddr, tokenSource)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() {
				_ = conn.Close()
			})
			secretsClient = publicv1.NewSecretsClient(conn)
		})

		It("creates a secret", func(ctx context.Context) {
			response, err := secretsClient.Create(ctx, publicv1.SecretsCreateRequest_builder{
				Object: publicv1.Secret_builder{
					Metadata: publicv1.Metadata_builder{
						Name: secretName,
					}.Build(),
					Data: initialData,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject()).ToNot(BeNil())
			Expect(response.GetObject().GetId()).ToNot(BeEmpty())
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal(secretName))
			Expect(response.GetObject().GetData()).To(BeEmpty())
			secretId = response.GetObject().GetId()
		})

		It("gets the secret with data from vault", func(ctx context.Context) {
			response, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: secretId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).To(Equal(secretId))
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal(secretName))
			Expect(response.GetObject().GetData()).To(Equal(initialData))
		})

		It("lists secrets and the created secret appears", func(ctx context.Context) {
			response, err := secretsClient.List(ctx, publicv1.SecretsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeNumerically(">=", 1))

			var found bool
			for _, item := range response.GetItems() {
				if item.GetId() == secretId {
					found = true
					Expect(item.GetMetadata().GetName()).To(Equal(secretName))
					Expect(item.GetData()).To(BeEmpty())
					break
				}
			}
			Expect(found).To(BeTrue(), "created secret not found in list")
		})

		It("updates the secret data", func(ctx context.Context) {
			response, err := secretsClient.Update(ctx, publicv1.SecretsUpdateRequest_builder{
				Object: publicv1.Secret_builder{
					Id: secretId,
					Metadata: publicv1.Metadata_builder{
						Name: secretName,
					}.Build(),
					Data: updatedData,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetData()).To(BeEmpty())
		})

		It("gets the secret after update and verifies new data", func(ctx context.Context) {
			response, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: secretId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetData()).To(Equal(updatedData))
		})

		It("merges selected Vault data and rejects a stale retry", func(ctx context.Context) {
			current, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{Id: secretId}.Build())
			Expect(err).ToNot(HaveOccurred())
			request := publicv1.SecretsUpdateRequest_builder{
				Object: publicv1.Secret_builder{
					Id: secretId,
					Metadata: publicv1.Metadata_builder{
						Version: current.GetObject().GetMetadata().GetVersion(),
					}.Build(),
					Data: map[string][]byte{
						"password":          []byte("per-key-password"),
						".dockerconfigjson": []byte("ignored"),
						"username":          []byte("ignored"),
						"":                  []byte("ignored"),
					},
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data..dockerconfigjson"}},
				Lock:       true,
			}.Build()
			_, err = secretsClient.Update(ctx, request)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			request.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"data.password"}})
			response, err := secretsClient.Update(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetData()).To(BeEmpty())
			Expect(response.GetObject().GetMetadata().GetVersion()).To(
				BeNumerically(">", current.GetObject().GetMetadata().GetVersion()))

			request.GetObject().SetData(map[string][]byte{"password": []byte("stale-password")})
			_, err = secretsClient.Update(ctx, request)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted))

			stored, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{Id: secretId}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetData()).To(Equal(map[string][]byte{
				"username": []byte("admin"),
				"password": []byte("per-key-password"),
			}))
			Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(response.GetObject().GetMetadata().GetVersion()))
		})

		It("keeps the secret readable after deleting its last Vault data key", func(ctx context.Context) {
			_, err := secretsClient.Update(ctx, publicv1.SecretsUpdateRequest_builder{
				Object:     publicv1.Secret_builder{Id: secretId}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.username"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			remaining, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{Id: secretId}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(remaining.GetObject().GetData()).To(Equal(map[string][]byte{
				"password": []byte("per-key-password"),
			}))

			_, err = secretsClient.Update(ctx, publicv1.SecretsUpdateRequest_builder{
				Object:     publicv1.Secret_builder{Id: secretId}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.password"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			empty, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{Id: secretId}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(empty.GetObject().GetData()).To(BeEmpty())
			Expect(empty.GetObject().GetMetadata().GetVersion()).To(
				BeNumerically(">", remaining.GetObject().GetMetadata().GetVersion()))
		})

		It("deletes the secret", func(ctx context.Context) {
			_, err := secretsClient.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
				Id: secretId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("returns NotFound after deletion", func(ctx context.Context) {
			_, err := secretsClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: secretId,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})
	})

	Describe("Tenant isolation", Ordered, func() {
		var (
			adamConn     *grpc.ClientConn
			benConn      *grpc.ClientConn
			adamClient   publicv1.SecretsClient
			benClient    publicv1.SecretsClient
			adamSecretId string
			benSecretId  string
			adamData     map[string][]byte
			benData      map[string][]byte
		)

		BeforeAll(func(ctx context.Context) {
			adamData = map[string][]byte{"key": []byte("adam-value")}
			benData = map[string][]byte{"key": []byte("ben-value")}

			adamTokenSource, err := tool.makeKeycloakTokenSource(ctx, "adam", usersPassword)
			Expect(err).ToNot(HaveOccurred())
			adamConn, err = tool.makeGrpcConn(externalServiceAddr, adamTokenSource)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() { _ = adamConn.Close() })
			adamClient = publicv1.NewSecretsClient(adamConn)

			benTokenSource, err := tool.makeKeycloakTokenSource(ctx, "ben", usersPassword)
			Expect(err).ToNot(HaveOccurred())
			benConn, err = tool.makeGrpcConn(externalServiceAddr, benTokenSource)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() { _ = benConn.Close() })
			benClient = publicv1.NewSecretsClient(benConn)

			adamResp, err := adamClient.Create(ctx, publicv1.SecretsCreateRequest_builder{
				Object: publicv1.Secret_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("isolation-adam-%s", uuid.New()[24:32]),
					}.Build(),
					Data: adamData,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			adamSecretId = adamResp.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, _ = adamClient.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
					Id: adamSecretId,
				}.Build())
			})

			benResp, err := benClient.Create(ctx, publicv1.SecretsCreateRequest_builder{
				Object: publicv1.Secret_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("isolation-ben-%s", uuid.New()[24:32]),
					}.Build(),
					Data: benData,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			benSecretId = benResp.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, _ = benClient.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
					Id: benSecretId,
				}.Build())
			})
		})

		It("each user lists only their own secrets", func(ctx context.Context) {
			adamList, err := adamClient.List(ctx, publicv1.SecretsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			adamIds := make([]string, len(adamList.GetItems()))
			for i, item := range adamList.GetItems() {
				adamIds[i] = item.GetId()
			}
			Expect(adamIds).To(ContainElement(adamSecretId))
			Expect(adamIds).ToNot(ContainElement(benSecretId))

			benList, err := benClient.List(ctx, publicv1.SecretsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			benIds := make([]string, len(benList.GetItems()))
			for i, item := range benList.GetItems() {
				benIds[i] = item.GetId()
			}
			Expect(benIds).To(ContainElement(benSecretId))
			Expect(benIds).ToNot(ContainElement(adamSecretId))
		})

		It("each user can get their own secret", func(ctx context.Context) {
			adamResp, err := adamClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: adamSecretId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(adamResp.GetObject().GetData()).To(Equal(adamData))

			benResp, err := benClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: benSecretId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(benResp.GetObject().GetData()).To(Equal(benData))
		})

		It("cross-tenant get returns NotFound", func(ctx context.Context) {
			_, err := adamClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: benSecretId,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))

			_, err = benClient.Get(ctx, publicv1.SecretsGetRequest_builder{
				Id: adamSecretId,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok = grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		It("cross-tenant delete returns NotFound", func(ctx context.Context) {
			_, err := adamClient.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
				Id: benSecretId,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))

			_, err = benClient.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
				Id: adamSecretId,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok = grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})
	})

	Describe("Shared tenant restrictions", func() {
		It("rejects a platform administrator's shared SSH public-key Secret", func(ctx context.Context) {
			name := fmt.Sprintf("shared-ssh-key-%s", uuid.New()[24:32])
			client := publicv1.NewSecretsClient(tool.ExternalView().AdminConn())
			response, err := client.Create(ctx, publicv1.SecretsCreateRequest_builder{
				Object: publicv1.Secret_builder{
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Type:     publicv1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data: map[string][]byte{
						"public_key": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"),
					},
				}.Build(),
			}.Build())
			if err == nil {
				_, deleteErr := client.Delete(ctx, publicv1.SecretsDeleteRequest_builder{
					Id: response.GetObject().GetId(),
				}.Build())
				Expect(deleteErr).ToNot(HaveOccurred())
			}
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			filter := fmt.Sprintf("this.metadata.name == '%s'", name)
			list, err := client.List(ctx, publicv1.SecretsListRequest_builder{Filter: &filter}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(list.GetItems()).To(BeEmpty())
		})
	})
})
