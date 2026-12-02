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

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcmetadata "google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/provisioners"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Update dry-run RPC boundary", func() {
	type snapshot struct {
		row                    string
		labels                 map[string]string
		version                int32
		changes, outbox, users int
	}
	type preview struct {
		labels  map[string]string
		version int32
		data    map[string][]byte
	}
	var (
		base          context.Context
		caller        context.Context
		private       *PrivateSecretsServer
		public        *SecretsServer
		store         *memorySecretStore
		created       *privatev1.Secret
		txInterceptor *database.TxInterceptor
		authz         *auth.GrpcAuthzInterceptor
		jit           *auth.GrpcJitProvisioningInterceptor
	)
	initialData := map[string][]byte{"value": []byte("original-fixture")}
	updatedData := map[string][]byte{"value": []byte("updated-fixture")}
	originalLabels := map[string]string{"environment": "original"}
	updatedLabels := map[string]string{"environment": "preview"}

	// Follow the existing Secrets authorization tests' in-process interceptor
	// pattern, with a real transaction for each RPC and the production ordering.
	invoke := func(callCtx context.Context, method string, request any, handler grpc.UnaryHandler) (any, error) {
		info := &grpc.UnaryServerInfo{FullMethod: method}
		return txInterceptor.UnaryServer(callCtx, request, info, func(txCtx context.Context, req any) (any, error) {
			return authz.UnaryServer(txCtx, req, info, func(authCtx context.Context, req any) (any, error) {
				if jit != nil {
					return jit.UnaryServer(authCtx, req, info, handler)
				}
				return handler(authCtx, req)
			})
		})
	}

	// Re-read after the RPC's transaction ends, never through the suite transaction
	// whose cleanup rollback could hide a write. Include the whole database row.
	readStored := func() snapshot {
		tx, err := testPool.Begin(base)
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(tx.Rollback(base)).To(Succeed()) }()
		var result snapshot
		err = tx.QueryRow(base, `select to_jsonb(s)::text, labels, version,
			(select count(*) from changes), (select count(*) from quota_outbox),
			(select count(*) from users) from secrets s where id = $1`, created.GetId()).
			Scan(&result.row, &result.labels, &result.version, &result.changes, &result.outbox, &result.users)
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	update := func(api, header string, version int32, lock bool, paths ...string) (preview, error) {
		callCtx := caller
		if header != "" {
			callCtx = grpcmetadata.NewIncomingContext(callCtx, grpcmetadata.Pairs(DryRunMetadataKey, header))
		}
		mask := &fieldmaskpb.FieldMask{Paths: paths}
		if api == "public" {
			request := publicv1.SecretsUpdateRequest_builder{
				Object: publicv1.Secret_builder{
					Id: created.GetId(),
					Metadata: publicv1.Metadata_builder{
						Version: version, Labels: updatedLabels,
					}.Build(),
					Data: updatedData,
				}.Build(),
				UpdateMask: mask, Lock: lock,
			}.Build()
			response, err := invoke(callCtx, publicv1.Secrets_Update_FullMethodName, request,
				func(ctx context.Context, req any) (any, error) {
					return public.Update(ctx, req.(*publicv1.SecretsUpdateRequest))
				})
			if err != nil {
				return preview{}, err
			}
			object := response.(*publicv1.SecretsUpdateResponse).GetObject()
			return preview{object.GetMetadata().GetLabels(), object.GetMetadata().GetVersion(), object.GetData()}, nil
		}
		request := privatev1.SecretsUpdateRequest_builder{
			Object: privatev1.Secret_builder{
				Id: created.GetId(),
				Metadata: privatev1.Metadata_builder{
					Version: version, Labels: updatedLabels,
				}.Build(),
				Data: updatedData,
			}.Build(),
			UpdateMask: mask, Lock: lock,
		}.Build()
		response, err := invoke(callCtx, privatev1.Secrets_Update_FullMethodName, request,
			func(ctx context.Context, req any) (any, error) {
				return private.Update(ctx, req.(*privatev1.SecretsUpdateRequest))
			})
		if err != nil {
			return preview{}, err
		}
		object := response.(*privatev1.SecretsUpdateResponse).GetObject()
		return preview{object.GetMetadata().GetLabels(), object.GetMetadata().GetVersion(), object.GetData()}, nil
	}

	assertVault := func(data map[string][]byte, stores int) {
		stored, err := store.Fetch(base, testTenant, "", "rpc-update-secret")
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(Equal(data))
		Expect(store.storeCount()).To(Equal(stores))
	}

	BeforeEach(func() {
		var cancel context.CancelFunc
		base, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		DeferCleanup(cancel)
		caller = auth.ContextWithToken(base, &jwt.Token{Claims: jwt.MapClaims{
			"preferred_username": "rpc-admin", "groups": []any{"admins"},
		}})
		jit = nil
		store = newMemorySecretStore()
		var err error
		private, err = NewPrivateSecretsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).SetSecretStore(store).Build()
		Expect(err).NotTo(HaveOccurred())
		public, err = NewSecretsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).SetSecretStore(store).Build()
		Expect(err).NotTo(HaveOccurred())
		response, err := private.Create(ctx, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name: "rpc-update-secret", Labels: originalLabels,
				}.Build(),
				Data: initialData,
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		created = response.GetObject()
		// Commit both tenant/quota setup and Secret before beginning any RPC.
		Expect(suiteTx.End(base)).To(Succeed())
		suiteTx = nil
		ctx = base
		Expect(readStored().labels).To(Equal(originalLabels))
		assertVault(initialData, 1)

		txInterceptor, err = database.NewTxInterceptor().SetLogger(logger).SetManager(tm).Build()
		Expect(err).NotTo(HaveOccurred())
		evaluator, err := auth.NewEvaluator().Build()
		Expect(err).NotTo(HaveOccurred())
		authz, err = auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).
			SetMetadataFetcher(func(fetchCtx context.Context, id string) *auth.ObjectMetadata {
				tx, err := database.TxFromContext(fetchCtx)
				Expect(err).NotTo(HaveOccurred())
				metadata := &auth.ObjectMetadata{}
				err = tx.QueryRow(fetchCtx, `select tenant, name, project::text from secrets where id = $1`, id).
					Scan(&metadata.Tenant, &metadata.Name, &metadata.Project)
				Expect(err).NotTo(HaveOccurred())
				return metadata
			}).Build()
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("previews selected fields without committing database or Vault changes",
		func(api string, paths []string, labels map[string]string) {
			before := readStored()
			response, err := update(api, "true", before.version, true, paths...)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.labels).To(Equal(labels))
			Expect(response.data).To(BeEmpty(), "Update responses must redact Secret data")
			Expect(readStored()).To(Equal(before), "successful RPC must leave no persisted changes or events")
			Expect(response.version).To(Equal(before.version))
			assertVault(initialData, 1)
		},
		Entry("public labels", "public", []string{"metadata.labels"}, updatedLabels),
		Entry("private labels", "private", []string{"metadata.labels"}, updatedLabels),
		Entry("public data", "public", []string{"data"}, originalLabels),
		Entry("private data", "private", []string{"data"}, originalLabels),
		Entry("public labels and data", "public", []string{"metadata.labels", "data"}, updatedLabels),
		Entry("private labels and data", "private", []string{"metadata.labels", "data"}, updatedLabels),
	)

	DescribeTable("commits a normal update as a positive control",
		func(api, header string) {
			before := readStored()
			response, err := update(api, header, before.version, true, "metadata.labels", "data")
			Expect(err).NotTo(HaveOccurred())
			Expect(response.labels).To(Equal(updatedLabels))
			Expect(response.data).To(BeEmpty())
			after := readStored()
			Expect(after.labels).To(Equal(updatedLabels))
			Expect(after.version).To(BeNumerically(">", before.version))
			Expect(response.version).To(Equal(after.version))
			Expect(after.changes).To(BeNumerically(">", before.changes))
			Expect(after.outbox).To(Equal(before.outbox))
			assertVault(updatedData, 2)
		},
		Entry("public without dry-run metadata", "public", ""),
		Entry("private with dry-run false", "private", "false"),
	)

	DescribeTable("rejects stale optimistic locking even during a preview",
		func(api string) {
			before := readStored()
			_, err := update(api, "true", before.version+1, true, "metadata.labels", "data")
			Expect(status.Code(err)).To(Equal(codes.Aborted))
			Expect(readStored()).To(Equal(before))
			assertVault(initialData, 1)
		},
		Entry("public", "public"),
		Entry("private", "private"),
	)

	It("requires Update permission for a reader's dry-run request", func() {
		caller = auth.ContextWithToken(base, &jwt.Token{Claims: jwt.MapClaims{
			"preferred_username": "rpc-reader", "organization": []any{testTenant},
			"realm_access": map[string]any{"roles": []any{"tenant-reader"}},
		}})
		before := readStored()
		request := publicv1.SecretsGetRequest_builder{Id: created.GetId()}.Build()
		_, err := invoke(caller, publicv1.Secrets_Get_FullMethodName, request,
			func(ctx context.Context, req any) (any, error) {
				return public.Get(ctx, req.(*publicv1.SecretsGetRequest))
			})
		Expect(err).NotTo(HaveOccurred(), "reader must be authorized to read the fixture")
		_, err = update("public", "true", before.version, true, "metadata.labels", "data")
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(readStored()).To(Equal(before))
		assertVault(initialData, 1)
	})

	It("inherits dry-run metadata into first-use JIT Users.Create", func() {
		users, err := NewPrivateUsersServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		provisioner, err := provisioners.NewUserProvisioner().SetLogger(logger).SetUsersServer(users).Build()
		Expect(err).NotTo(HaveOccurred())
		jit, err = auth.NewGrpcJitProvisioningInterceptor().SetLogger(logger).SetProvisioner(provisioner).Build()
		Expect(err).NotTo(HaveOccurred())
		caller = auth.ContextWithToken(base, &jwt.Token{Claims: jwt.MapClaims{
			"preferred_username": "first-use-user", "organization": []any{testTenant},
		}})
		before := readStored()
		Expect(before.users).To(BeZero())
		response, err := update("public", "true", before.version, true, "metadata.labels", "data")
		Expect(err).NotTo(HaveOccurred())
		Expect(response.labels).To(Equal(updatedLabels))
		Expect(response.data).To(BeEmpty())
		Expect(readStored()).To(Equal(before), "JIT must not persist a User or its change event during preview")
		assertVault(initialData, 1)

		// The same first-use identity provisions a real User on a normal request.
		_, err = update("public", "", before.version, true, "metadata.labels", "data")
		Expect(err).NotTo(HaveOccurred())
		after := readStored()
		Expect(after.users).To(Equal(1))
		Expect(after.labels).To(Equal(updatedLabels))
		Expect(after.changes).To(BeNumerically(">", before.changes))
		assertVault(updatedData, 2)
	})
})
