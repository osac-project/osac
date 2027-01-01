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
	"fmt"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Fixture credentials for storage backend tests. Named with a test* prefix so
// they are not flagged as hardcoded production secrets.
const (
	testPassword      = "secret"
	testNewPassword   = "new-secret"
	testOtherPassword = "other-secret"
)

var _ = Describe("Storage backend ownership", func() {
	var server *PrivateStorageBackendsServer
	BeforeEach(func() {
		var err error
		server, err = NewPrivateStorageBackendsServer().
			SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
	})

	backend := func(cspManaged bool) *privatev1.StorageBackend {
		spec := privatev1.StorageBackendSpec_builder{
			Provider: "vast", CspManaged: cspManaged,
		}.Build()
		if !cspManaged {
			spec.SetEndpoint("https://storage.example.com")
			spec.SetCredentials(privatev1.StorageBackendCredentials_builder{
				Username: "admin", Password: testPassword,
			}.Build())
		}
		return privatev1.StorageBackend_builder{
			Metadata: privatev1.Metadata_builder{Name: "backend-" + uuid.NewString()}.Build(),
			Spec:     spec,
		}.Build()
	}
	create := func(cspManaged bool) *privatev1.StorageBackend {
		response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
			Object: backend(cspManaged),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		return response.GetObject()
	}

	DescribeTable("validates NetApp ownership before database persistence",
		func(provider string, cspManaged, accepted bool) {
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil
			ctx = database.TxManagerIntoContext(context.Background(), tm)
			object := backend(cspManaged)
			object.GetSpec().SetProvider(provider)
			request := privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build()
			interceptor, err := validation.NewProtovalidateInterceptor().SetLogger(logger).Build()
			Expect(err).NotTo(HaveOccurred())
			response, err := database.WithNewTx(ctx, func(txCtx context.Context) (*privatev1.StorageBackendsCreateResponse, error) {
				result, err := interceptor.UnaryServer(txCtx, request, &grpc.UnaryServerInfo{},
					func(handlerCtx context.Context, _ any) (any, error) {
						return server.Create(handlerCtx, request)
					})
				if err != nil {
					return nil, err
				}
				return result.(*privatev1.StorageBackendsCreateResponse), nil
			})
			if accepted {
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetCspManaged()).To(Equal(cspManaged))
			} else {
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("OSAC-managed NetApp storage is not supported; set cspManaged to true"))
				Expect(response).To(BeNil())
			}
			listed, err := database.WithNewTx(ctx, func(txCtx context.Context) (*privatev1.StorageBackendsListResponse, error) {
				return server.List(txCtx, privatev1.StorageBackendsListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == %q", object.GetMetadata().GetName())),
				}.Build())
			})
			Expect(err).NotTo(HaveOccurred())
			if accepted {
				Expect(listed.GetItems()).To(HaveLen(1))
				Expect(listed.GetItems()[0].GetId()).To(Equal(response.GetObject().GetId()))
			} else {
				Expect(listed.GetItems()).To(BeEmpty())
			}
		},
		Entry("OSAC-managed NetApp", "netapp", false, false),
		Entry("CSP-managed NetApp", "netapp", true, true),
		Entry("OSAC-managed VAST", "vast", false, true),
		Entry("OSAC-managed Pure", "pure", false, true),
	)

	DescribeTable("persists ownership without adding connection details",
		func(provider string) {
			object := backend(true)
			object.GetSpec().SetProvider(provider)
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build())
			Expect(err).NotTo(HaveOccurred())
			got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: response.GetObject().GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetCspManaged()).To(BeTrue())
			Expect(got.GetObject().GetSpec().GetEndpoint()).To(BeEmpty())
			Expect(got.GetObject().GetSpec().GetCredentials()).To(BeNil())
			Expect(got.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
		},
		Entry("NetApp", "netapp"), Entry("VAST", "vast"), Entry("Pure", "pure"),
	)

	It("preserves CSP-managed NetApp ownership on a partial description update", func() {
		object := backend(true)
		object.GetSpec().SetProvider("netapp")
		created, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id:   created.GetObject().GetId(),
				Spec: privatev1.StorageBackendSpec_builder{Description: "Updated NetApp description"}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(got.GetObject().GetSpec().GetProvider()).To(Equal("netapp"))
		Expect(got.GetObject().GetSpec().GetCspManaged()).To(BeTrue())
		Expect(got.GetObject().GetSpec().GetDescription()).To(Equal("Updated NetApp description"))
	})

	DescribeTable("rejects ownership changes after applying the update mask",
		func(cspManaged bool, paths []string) {
			created := create(cspManaged)
			candidate := proto.Clone(created).(*privatev1.StorageBackend)
			candidate.GetSpec().SetCspManaged(!cspManaged)
			// Keep both ownership modes structurally valid so this tests immutability.
			candidate.GetSpec().SetEndpoint("https://storage.example.com")
			candidate.GetSpec().SetCredentials(privatev1.StorageBackendCredentials_builder{
				Username: "admin", Password: testPassword,
			}.Build())
			request := privatev1.StorageBackendsUpdateRequest_builder{Object: candidate}.Build()
			if paths != nil {
				request.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: paths})
			}
			_, err := server.Update(ctx, request)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec.csp_managed"))
			got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetCspManaged()).To(Equal(cspManaged))
		},
		Entry("OSAC to CSP, leaf mask", false, []string{"spec.csp_managed"}),
		Entry("CSP to OSAC, leaf mask", true, []string{"spec.csp_managed", "spec.endpoint", "spec.credentials"}),
		Entry("OSAC to CSP, whole spec", false, []string{"spec"}),
		Entry("CSP to OSAC, whole spec", true, []string{"spec"}),
		Entry("OSAC to CSP, full replacement", false, nil),
		Entry("CSP to OSAC, full replacement", true, nil),
	)

	DescribeTable("preserves ownership on unrelated and empty masks",
		func(cspManaged bool, paths []string) {
			created := create(cspManaged)
			response, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageBackendSpec_builder{
						Description: "Updated description", CspManaged: !cspManaged,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetCspManaged()).To(Equal(cspManaged))
			if len(paths) > 0 {
				Expect(response.GetObject().GetSpec().GetDescription()).To(Equal("Updated description"))
			}
		},
		Entry("CSP-managed description", true, []string{"spec.description"}),
		Entry("OSAC-managed description", false, []string{"spec.description"}),
		Entry("CSP-managed no-op", true, []string{}),
		Entry("OSAC-managed no-op", false, []string{}),
	)

	DescribeTable("validates cleared VAST connection details according to ownership",
		func(cspManaged bool, paths []string, allowed bool) {
			object := backend(cspManaged)
			object.GetSpec().SetEndpoint("https://storage.example.com")
			object.GetSpec().SetCredentials(privatev1.StorageBackendCredentials_builder{
				Username: "admin", Password: testPassword,
			}.Build())
			created, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build())
			Expect(err).NotTo(HaveOccurred())
			response, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object:     privatev1.StorageBackend_builder{Id: created.GetObject().GetId()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
			}.Build())
			if !allowed {
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetCspManaged()).To(Equal(cspManaged))
			Expect(response.GetObject().GetSpec().GetCredentials()).To(BeNil())
			if cspManaged {
				Expect(response.GetObject().GetSpec().GetEndpoint()).To(BeEmpty())
			} else {
				Expect(response.GetObject().GetSpec().GetEndpoint()).To(Equal(object.GetSpec().GetEndpoint()))
			}
		},
		Entry("CSP-managed whole credentials and endpoint", true, []string{"spec.credentials", "spec.endpoint"}, true),
		Entry("unused OSAC-managed VAST backend can drop credentials", false, []string{"spec.credentials"}, true),
		Entry("OSAC-managed endpoint remains required", false, []string{"spec.endpoint"}, false),
		Entry("CSP-managed remaining credentials must be valid", true, []string{"spec.credentials.password"}, false),
	)

	Describe("VAST backend credential mode", func() {
		var tiers *PrivateStorageTiersServer
		BeforeEach(func() {
			var err error
			tiers, err = NewPrivateStorageTiersServer().SetLogger(logger).SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).SetStorageBackendsDAO(server.generic.dao).Build()
			Expect(err).NotTo(HaveOccurred())
		})

		setCredentials := func(ctx context.Context, id string, credentials *privatev1.StorageBackendCredentials) error {
			_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: id, Spec: privatev1.StorageBackendSpec_builder{Credentials: credentials}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.credentials"}},
			}.Build())
			return err
		}
		createTier := func(ctx context.Context, name, id string, protocol privatev1.StorageProtocol) error {
			_, err := tiers.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: protocol,
						Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: id}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
			return err
		}

		It("allows a CSP-managed VAST backend without credentials on a block tier", func() {
			id := create(true).GetId()
			Expect(createTier(ctx, "csp-block", id, privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK)).To(Succeed())
		})

		DescribeTable("preserves the credential mode of a backend referenced by an NFS tier", func(withLogin bool) {
			object := backend(false)
			credentials := object.GetSpec().GetCredentials()
			if !withLogin {
				object.GetSpec().SetCredentials(nil)
			}
			created, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			Expect(createTier(ctx, "nfs-tier", id, privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)).To(Succeed())
			updated, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: id, Spec: privatev1.StorageBackendSpec_builder{Description: "Updated"}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetDescription()).To(Equal("Updated"))
			Expect(updated.GetObject().GetSpec().GetEndpoint()).To(Equal(object.GetSpec().GetEndpoint()))
			Expect(updated.GetObject().GetSpec().HasCredentials()).To(Equal(withLogin))
			unrelated := create(false)
			Expect(setCredentials(ctx, unrelated.GetId(), nil)).To(Succeed())

			next := credentials
			if withLogin {
				rotated := privatev1.StorageBackendCredentials_builder{Username: "rotated", Password: testNewPassword}.Build()
				Expect(setCredentials(ctx, id, rotated)).To(Succeed())
				next = nil
			}
			err = setCredentials(ctx, id, next)
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().HasCredentials()).To(Equal(withLogin))
			if withLogin {
				Expect(got.GetObject().GetSpec().GetCredentials().GetUsername()).To(Equal("rotated"))
			}
			_, err = tiers.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: "nfs-tier"}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(setCredentials(ctx, id, next)).To(Succeed())
		}, Entry("adding the first login", false), Entry("removing the last login", true))

		DescribeTable("serializes block tier creation and credential removal", func(specCtx SpecContext, tierFirst bool) {
			id := create(false).GetId()
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil
			addTier := func(ctx context.Context) error {
				return createTier(ctx, "block-tier", id, privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK)
			}
			removeLogin := func(ctx context.Context) error { return setCredentials(ctx, id, nil) }
			if tierFirst {
				Expect(status.Code(runRequestsWithLockContention(specCtx, addTier, removeLogin))).To(Equal(codes.FailedPrecondition))
			} else {
				Expect(status.Code(runRequestsWithLockContention(specCtx, removeLogin, addTier))).To(Equal(codes.InvalidArgument))
			}

			Expect(tm.Run(specCtx, func(ctx context.Context) error {
				got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: id}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(got.GetObject().GetSpec().HasCredentials()).To(Equal(tierFirst))
				_, err = tiers.Get(ctx, privatev1.StorageTiersGetRequest_builder{Id: "block-tier"}.Build())
				if tierFirst {
					Expect(err).NotTo(HaveOccurred())
				} else {
					Expect(status.Code(err)).To(Equal(codes.NotFound))
				}
				return nil
			})).To(Succeed())
		}, Entry("tier commits first", true), Entry("credential removal commits first", false))
	})

	It("does not allow CSP-managed registration with a dangling Secret reference", func() {
		object := backend(true)
		object.GetSpec().SetCredentials(privatev1.StorageBackendCredentials_builder{
			Username: "admin", PasswordSecret: privatev1.SecretLocalReference_builder{Id: "missing"}.Build(),
		}.Build())
		_, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{Object: object}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("there is no secret"))
	})
})

var _ = Describe("Private storage backends server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateStorageBackendsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateStorageBackendsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateStorageBackendsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateStorageBackendsServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateStorageBackendsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createStorageBackend := func() *privatev1.StorageBackend {
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-backend",
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createStorageBackendWithName := func(name string) *privatev1.StorageBackend {
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		It("Creates and gets a storage backend", func() {
			created := createStorageBackend()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetProvider()).To(Equal("vast"))
			Expect(created.GetSpec().GetEndpoint()).To(Equal("storage.example.com:8443"))
			Expect(created.GetSpec().GetCredentials().GetUsername()).To(Equal("admin"))
			Expect(created.GetSpec().GetCredentials().GetPassword()).To(Equal(testPassword))
			Expect(created.GetStatus().GetState()).To(Equal(
				privatev1.StorageBackendState_STORAGE_BACKEND_STATE_READY))
			Expect(created.GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))

			getResponse, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			obj := getResponse.GetObject()
			Expect(obj.GetId()).To(Equal(created.GetId()))
			Expect(obj.GetSpec().GetProvider()).To(Equal("vast"))
			Expect(obj.GetSpec().GetEndpoint()).To(Equal("storage.example.com:8443"))
			Expect(obj.GetSpec().GetCredentials().GetUsername()).To(Equal("admin"))
		})

		DescribeTable("normalizes OSAC-managed VAST endpoints to host:port on create",
			func(input, expected string) {
				response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Metadata: privatev1.Metadata_builder{Name: "backend-" + uuid.NewString()}.Build(),
						Spec: privatev1.StorageBackendSpec_builder{
							Provider: "vast",
							Endpoint: input,
							Credentials: privatev1.StorageBackendCredentials_builder{
								Username: "admin", Password: testPassword,
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetEndpoint()).To(Equal(expected))
			},
			Entry("HTTPS URL", "https://storage.example.com:8443", "storage.example.com:8443"),
			Entry("HTTP URL", "http://storage.example.com:8443", "storage.example.com:8443"),
			Entry("host and port", "storage.example.com:8443", "storage.example.com:8443"),
			Entry("root path", "https://storage.example.com:8443/", "storage.example.com:8443"),
		)

		DescribeTable("rejects VAST endpoints that cannot be safely normalized",
			func(input string) {
				_, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Metadata: privatev1.Metadata_builder{Name: "backend-" + uuid.NewString()}.Build(),
						Spec: privatev1.StorageBackendSpec_builder{
							Provider: "vast",
							Endpoint: input,
							Credentials: privatev1.StorageBackendCredentials_builder{
								Username: "admin", Password: testPassword,
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("field 'spec.endpoint'"))
			},
			Entry("path", "https://storage.example.com/api"),
			Entry("query", "https://storage.example.com?tenant=one"),
			Entry("empty query", "https://storage.example.com?"),
			Entry("fragment", "https://storage.example.com#"),
			Entry("userinfo", "https://user:password@storage.example.com"),
			Entry("unsupported scheme", "ftp://storage.example.com"),
			Entry("nonnumeric port", "https://storage.example.com:abc"),
			Entry("empty port", "https://storage.example.com:"),
			Entry("port zero", "https://storage.example.com:0"),
			Entry("port above range", "https://storage.example.com:65536"),
		)

		It("List objects", func() {
			const count = 5
			for i := range count {
				createStorageBackendWithName(fmt.Sprintf("backend-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageBackendsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			const count = 5
			for i := range count {
				createStorageBackendWithName(fmt.Sprintf("backend-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageBackendsListRequest_builder{
				Limit: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
		})

		It("List objects with offset", func() {
			const count = 5
			for i := range count {
				createStorageBackendWithName(fmt.Sprintf("backend-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageBackendsListRequest_builder{
				Offset: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-2))
		})

		It("List objects with filter", func() {
			const count = 3
			var ids []string
			for i := range count {
				obj := createStorageBackendWithName(fmt.Sprintf("backend-%d", i))
				ids = append(ids, obj.GetId())
			}

			for _, id := range ids {
				response, err := server.List(ctx, privatev1.StorageBackendsListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", id)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(id))
			}
		})

		It("List objects with order", func() {
			createStorageBackendWithName("aaa-backend")
			createStorageBackendWithName("zzz-backend")

			response, err := server.List(ctx, privatev1.StorageBackendsListRequest_builder{
				Order: new("metadata.name asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
			Expect(response.GetItems()[0].GetMetadata().GetName()).To(Equal("aaa-backend"))
			Expect(response.GetItems()[1].GetMetadata().GetName()).To(Equal("zzz-backend"))
		})

		It("Update applies partial changes via field mask", func() {
			created := createStorageBackend()

			updateResponse, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageBackendSpec_builder{
						Description: "Updated description",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetDescription()).To(Equal("Updated description"))
			Expect(updateResponse.GetObject().GetSpec().GetProvider()).To(Equal("vast"))
		})

		It("Update endpoint", func() {
			created := createStorageBackend()

			updateResponse, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageBackendSpec_builder{
						Endpoint: "https://new-storage.example.com:9443",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.endpoint"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetEndpoint()).To(Equal("new-storage.example.com:9443"))
		})

		It("Update credentials", func() {
			created := createStorageBackend()

			updateResponse, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageBackendSpec_builder{
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "new-admin",
							Password: testNewPassword,
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.credentials"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetCredentials().GetUsername()).To(Equal("new-admin"))
			Expect(updateResponse.GetObject().GetSpec().GetCredentials().GetPassword()).To(Equal(testNewPassword))
		})

		It("Delete removes the object", func() {
			created := createStorageBackend()

			deleteResponse, err := server.Delete(ctx, privatev1.StorageBackendsDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(created.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			_, err = server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("Generates UUID for id ignoring caller-provided value", func() {
			callerProvidedId := "my-custom-id"
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Id: callerProvidedId,
					Metadata: privatev1.Metadata_builder{
						Name: "test-backend",
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).ToNot(Equal(callerProvidedId))
			_, err = uuid.Parse(response.GetObject().GetId())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Create always sets state to READY regardless of caller-provided state", func() {
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-backend",
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testPassword,
						}.Build(),
					}.Build(),
					Status: privatev1.StorageBackendStatus_builder{
						State: privatev1.StorageBackendState_STORAGE_BACKEND_STATE_UNSPECIFIED,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				privatev1.StorageBackendState_STORAGE_BACKEND_STATE_READY))
		})

		It("Create forces tenant to shared", func() {
			response, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-backend",
						Tenant: "some-other-tenant",
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
		})

		// Field-level validation (provider, endpoint, credentials) is enforced by the
		// protovalidate interceptor, not the server handler. Unit tests bypass the
		// interceptor chain, so those constraints cannot be covered here. See
		// internal/validation/protovalidate_interceptor_test.go for coverage.

		Describe("Immutability", func() {
			It("Update changing provider fails", func() {
				created := createStorageBackend()

				_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageBackendSpec_builder{
							Provider: "netapp",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.provider"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("provider"))
				Expect(st.Message()).To(ContainSubstring("immutable"))
			})

			It("Update changing metadata.name fails at DB level", func() {
				created := createStorageBackend()

				_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Id: created.GetId(),
						Metadata: privatev1.Metadata_builder{
							Name: "new-name",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).ToNot(Equal(codes.OK))
			})

			It("Update with metadata.name in update_mask fails", func() {
				created := createStorageBackend()

				_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Id: created.GetId(),
						Metadata: privatev1.Metadata_builder{
							Name: "new-name",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.name"}},
				}.Build())
				Expect(err).To(HaveOccurred())
			})

			It("Update with metadata.tenant in update_mask fails", func() {
				created := createStorageBackend()

				_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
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

		Describe("Name uniqueness", func() {
			It("Create with duplicate active name fails", func() {
				createStorageBackendWithName("unique-name")

				_, err := server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "unique-name",
						}.Build(),
						Spec: privatev1.StorageBackendSpec_builder{
							Provider: "vast",
							Endpoint: "https://other.example.com:8443",
							Credentials: privatev1.StorageBackendCredentials_builder{
								Username: "admin",
								Password: testPassword,
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.AlreadyExists))
			})

			It("Create after delete of same name succeeds", func() {
				created := createStorageBackendWithName("reusable-name")

				deleteResponse, err := server.Delete(ctx, privatev1.StorageBackendsDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				deleted := deleteResponse.GetObject()
				Expect(deleted).ToNot(BeNil())
				Expect(deleted.GetId()).To(Equal(created.GetId()))
				Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

				second := createStorageBackendWithName("reusable-name")
				Expect(second.GetId()).ToNot(Equal(created.GetId()))
				Expect(second.GetMetadata().GetName()).To(Equal("reusable-name"))
			})
		})

		Describe("Optimistic locking", func() {
			It("Update with stale version and lock=true fails", func() {
				created := createStorageBackend()

				// First update succeeds:
				_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageBackendSpec_builder{
							Description: "first update",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Second update with the original version fails (version is now stale):
				_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageBackendSpec_builder{
							Description: "second update",
						}.Build(),
						Metadata: privatev1.Metadata_builder{
							Version: created.GetMetadata().GetVersion(),
						}.Build(),
					}.Build(),
					Lock: true,
				}.Build())
				Expect(err).To(HaveOccurred())
			})
		})

		It("Update without id fails", func() {
			_, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Spec: privatev1.StorageBackendSpec_builder{
						Description: "updated",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("identifier"))
		})
	})

})

var _ = Describe("Password secret reference", func() {
	var server *PrivateStorageBackendsServer

	BeforeEach(func() {
		var err error
		server, err = NewPrivateStorageBackendsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:   "my-secret-id",
			Type: privatev1.SecretType_SECRET_TYPE_VALUE,
			Metadata: privatev1.Metadata_builder{
				Name:   "my-secret-name",
				Tenant: auth.SharedTenant,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	createBackend := func(creds *privatev1.StorageBackendCredentials) (*privatev1.StorageBackendsCreateResponse, error) {
		return server.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("backend-%s", uuid.New().String()[:8]),
				}.Build(),
				Spec: privatev1.StorageBackendSpec_builder{
					Provider:    "vast",
					Endpoint:    "https://storage.example.com:8443",
					Credentials: creds,
				}.Build(),
			}.Build(),
		}.Build())
	}

	It("Creates a storage backend with password_secret by id", func() {
		response, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			PasswordSecret: privatev1.SecretLocalReference_builder{
				Id: "my-secret-id",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		ref := response.GetObject().GetSpec().GetCredentials().GetPasswordSecret()
		Expect(ref).ToNot(BeNil())
		Expect(ref.GetId()).To(Equal("my-secret-id"))
		Expect(ref.GetName()).To(Equal("my-secret-name"))
		Expect(response.GetObject().GetSpec().GetCredentials().GetPassword()).To(BeEmpty())
	})

	It("Creates a storage backend with password_secret by name", func() {
		response, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			PasswordSecret: privatev1.SecretLocalReference_builder{
				Name: "my-secret-name",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		ref := response.GetObject().GetSpec().GetCredentials().GetPasswordSecret()
		Expect(ref.GetId()).To(Equal("my-secret-id"))
		Expect(ref.GetName()).To(Equal("my-secret-name"))
	})

	It("Rejects a create request with both password and password_secret", func() {
		_, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
			PasswordSecret: privatev1.SecretLocalReference_builder{
				Id: "my-secret-id",
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("mutually exclusive"))
	})

	It("Rejects a nonexistent password_secret", func() {
		_, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			PasswordSecret: privatev1.SecretLocalReference_builder{
				Id: "nonexistent-secret",
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("there is no secret"))
	})

	It("rejects a non-VALUE Secret when adding the first VAST backend login", func() {
		created, err := createBackend(nil)
		Expect(err).NotTo(HaveOccurred())
		id := created.GetObject().GetId()
		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:       "opaque-secret",
			Metadata: privatev1.Metadata_builder{Name: "opaque-secret", Tenant: auth.SharedTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		credentials := privatev1.StorageBackendCredentials_builder{
			Username:       "admin",
			PasswordSecret: privatev1.SecretLocalReference_builder{Id: "opaque-secret"}.Build(),
		}.Build()
		_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id: id, Spec: privatev1.StorageBackendSpec_builder{Credentials: credentials}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.credentials"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("VALUE"))
		got, err := server.Get(ctx, privatev1.StorageBackendsGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(got.GetObject().GetSpec().HasCredentials()).To(BeFalse())
	})

	It("Rejects an empty password_secret reference", func() {
		_, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username:       "admin",
			PasswordSecret: privatev1.SecretLocalReference_builder{}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("password_secret must specify id or name"))
	})

	It("Creates a storage backend with inline password only", func() {
		response, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetObject().GetSpec().GetCredentials().GetPassword()).To(Equal(testPassword))
		Expect(response.GetObject().GetSpec().GetCredentials().GetPasswordSecret()).To(BeNil())
	})

	It("Updates a storage backend with a valid password_secret", func() {
		created, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		updateResponse, err := server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id: created.GetObject().GetId(),
				Spec: privatev1.StorageBackendSpec_builder{
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
						PasswordSecret: privatev1.SecretLocalReference_builder{
							Id: "my-secret-id",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.credentials.password", "spec.credentials.password_secret"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		ref := updateResponse.GetObject().GetSpec().GetCredentials().GetPasswordSecret()
		Expect(ref.GetId()).To(Equal("my-secret-id"))
		Expect(ref.GetName()).To(Equal("my-secret-name"))
	})

	It("Rejects an update that adds password_secret while inline password remains", func() {
		created, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id: created.GetObject().GetId(),
				Spec: privatev1.StorageBackendSpec_builder{
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
						PasswordSecret: privatev1.SecretLocalReference_builder{
							Id: "my-secret-id",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.credentials.password_secret"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("mutually exclusive"))
	})

	It("Rejects an update with both password and password_secret set", func() {
		created, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id: created.GetObject().GetId(),
				Spec: privatev1.StorageBackendSpec_builder{
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
						Password: testOtherPassword,
						PasswordSecret: privatev1.SecretLocalReference_builder{
							Id: "my-secret-id",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("mutually exclusive"))
	})

	It("Rejects a masked update that clears both password and password_secret", func() {
		created, err := createBackend(privatev1.StorageBackendCredentials_builder{
			Username: "admin",
			Password: testPassword,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = server.Update(ctx, privatev1.StorageBackendsUpdateRequest_builder{
			Object: privatev1.StorageBackend_builder{
				Id: created.GetObject().GetId(),
				Spec: privatev1.StorageBackendSpec_builder{
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
					}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.credentials.password", "spec.credentials.password_secret"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("exactly one of password or password_secret must be set"))
	})
})
