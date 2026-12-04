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

	"buf.build/go/protovalidate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// testBackendPassword is a dummy credential for a StorageBackend that only ever exists for the
// duration of a test and is never used to reach a real system.
const testBackendPassword = "secret"

var _ = Describe("Private storage tiers server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			backendsDAO, err := dao.NewGenericDAO[*privatev1.StorageBackend]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			server, err := NewPrivateStorageTiersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetStorageBackendsDAO(backendsDAO).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateStorageTiersServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateStorageTiersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if storage backends DAO is not set", func() {
			server, err := NewPrivateStorageTiersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("storage backends DAO is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var (
			server    *PrivateStorageTiersServer
			backendID string
		)

		BeforeEach(func() {
			var err error

			// Create a real StorageBackend so that backend reference validation passes:
			backendsServer, err := NewPrivateStorageBackendsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			backendResp, err := backendsServer.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-backend",
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "pure",
						Endpoint: "https://storage.example.com:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testBackendPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			backendID = backendResp.GetObject().GetId()

			// Create the StorageBackends DAO for cross-resource validation:
			backendsDAO, err := dao.NewGenericDAO[*privatev1.StorageBackend]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Build the server with the backends DAO injected:
			server, err = NewPrivateStorageTiersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetStorageBackendsDAO(backendsDAO).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createStorageTier := func() *privatev1.StorageTier {
			response, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-tier",
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "A test storage tier",
						Protocol:    privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId:            backendID,
								MaxReadBandwidthMbs:  1000,
								MaxWriteBandwidthMbs: 500,
								EncryptionEnabled:    true,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		createStorageTierWithName := func(name string) *privatev1.StorageTier {
			response, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "A test storage tier",
						Protocol:    privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId:            backendID,
								MaxReadBandwidthMbs:  1000,
								MaxWriteBandwidthMbs: 500,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		It("Creates and gets a storage tier", func() {
			created := createStorageTier()

			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetDescription()).To(Equal("A test storage tier"))
			Expect(created.GetSpec().GetBackends()).To(HaveLen(1))
			Expect(created.GetSpec().GetBackends()[0].GetBackendId()).To(Equal(backendID))
			Expect(created.GetSpec().GetProtocol()).To(Equal(
				privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS))
			Expect(created.GetSpec().GetBackends()[0].GetMaxReadBandwidthMbs()).To(Equal(int32(1000)))
			Expect(created.GetSpec().GetBackends()[0].GetMaxWriteBandwidthMbs()).To(Equal(int32(500)))
			Expect(created.GetSpec().GetBackends()[0].GetEncryptionEnabled()).To(BeTrue())
			Expect(created.GetStatus().GetState()).To(Equal(
				privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE))
			Expect(created.GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))

			getResponse, err := server.Get(ctx, privatev1.StorageTiersGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			obj := getResponse.GetObject()
			Expect(obj.GetId()).To(Equal(created.GetId()))
			Expect(obj.GetSpec().GetDescription()).To(Equal("A test storage tier"))
			Expect(obj.GetSpec().GetBackends()).To(HaveLen(1))
			Expect(obj.GetSpec().GetBackends()[0].GetBackendId()).To(Equal(backendID))
		})

		It("Get returns NOT_FOUND for non-existent ID", func() {
			_, err := server.Get(ctx, privatev1.StorageTiersGetRequest_builder{
				Id: "non-existent-id",
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("List objects", func() {
			const count = 5
			for i := range count {
				createStorageTierWithName(fmt.Sprintf("tier-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageTiersListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			const count = 5
			for i := range count {
				createStorageTierWithName(fmt.Sprintf("tier-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageTiersListRequest_builder{
				Limit: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
		})

		It("List objects with offset", func() {
			const count = 5
			for i := range count {
				createStorageTierWithName(fmt.Sprintf("tier-%d", i))
			}

			response, err := server.List(ctx, privatev1.StorageTiersListRequest_builder{
				Offset: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-2))
		})

		It("List objects with filter", func() {
			const count = 3
			var ids []string
			for i := range count {
				obj := createStorageTierWithName(fmt.Sprintf("tier-%d", i))
				ids = append(ids, obj.GetId())
			}

			for _, id := range ids {
				response, err := server.List(ctx, privatev1.StorageTiersListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", id)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(id))
			}
		})

		It("List objects with order", func() {
			createStorageTierWithName("aaa-tier")
			createStorageTierWithName("zzz-tier")

			response, err := server.List(ctx, privatev1.StorageTiersListRequest_builder{
				Order: new("metadata.name asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 2))
			Expect(response.GetItems()[0].GetMetadata().GetName()).To(Equal("aaa-tier"))
			Expect(response.GetItems()[1].GetMetadata().GetName()).To(Equal("zzz-tier"))
		})

		It("Update applies partial changes via field mask", func() {
			created := createStorageTier()

			updateResponse, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "Updated description",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetDescription()).To(Equal("Updated description"))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()[0].GetBackendId()).To(Equal(backendID))
		})

		It("Update backends replaces the backend association", func() {
			created := createStorageTier()

			updateResponse, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId:            backendID,
								MaxReadBandwidthMbs:  2000,
								MaxWriteBandwidthMbs: 1000,
								EncryptionEnabled:    false,
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends", "spec.protocol"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetBackends()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetProtocol()).To(Equal(
				privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()[0].GetMaxReadBandwidthMbs()).To(Equal(int32(2000)))
		})

		It("Update protocol independently of backends via field mask", func() {
			created := createStorageTier()

			updateResponse, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.protocol"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetProtocol()).To(Equal(
				privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()[0].GetBackendId()).To(Equal(backendID))
		})

		It("Update backends alone preserves the existing protocol", func() {
			created := createStorageTier()
			Expect(created.GetSpec().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS))

			updateResponse, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageTierSpec_builder{
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId:            backendID,
								MaxReadBandwidthMbs:  3000,
								MaxWriteBandwidthMbs: 1500,
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetBackends()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetBackends()[0].GetMaxReadBandwidthMbs()).To(Equal(int32(3000)))
			Expect(updateResponse.GetObject().GetSpec().GetProtocol()).To(Equal(
				privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS))
		})

		It("rejects a supplied nonexistent backend even outside the update mask", func() {
			created := createStorageTier()
			_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(), Spec: privatev1.StorageTierSpec_builder{
						Description: "updated",
						Backends:    []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: "missing"}.Build()},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("rejects extra backend associations in an indexed update", func() {
			created := createStorageTier()
			_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: created.GetId(),
					Spec: privatev1.StorageTierSpec_builder{Backends: []*privatev1.BackendAssociation{
						privatev1.BackendAssociation_builder{BackendId: backendID, MaxReadBandwidthMbs: 2000}.Build(),
						privatev1.BackendAssociation_builder{BackendId: backendID}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends.0"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(status.Convert(err).Message()).To(ContainSubstring("only one backend association"))
			got, err := server.Get(ctx, privatev1.StorageTiersGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetBackends()[0].GetMaxReadBandwidthMbs()).
				To(Equal(created.GetSpec().GetBackends()[0].GetMaxReadBandwidthMbs()))
		})

		It("allows a description edit on a historical tier with no backend associations", func() {
			_, err := server.generic.dao.Create().SetObject(privatev1.StorageTier_builder{
				Id:       "legacy-tier",
				Metadata: privatev1.Metadata_builder{Name: "legacy-tier", Tenant: auth.SharedTenant}.Build(),
				Spec:     privatev1.StorageTierSpec_builder{Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			response, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: "legacy-tier", Spec: privatev1.StorageTierSpec_builder{Description: "Updated"}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetDescription()).To(Equal("Updated"))
			Expect(response.GetObject().GetSpec().GetBackends()).To(BeEmpty())
		})

		It("checks the effective protocol and backend for delegated VAST tiers", func() {
			const delegatedID = "delegated-vast"
			_, err := server.storageBackendsDAO.Create().SetObject(privatev1.StorageBackend_builder{
				Id:       delegatedID,
				Metadata: privatev1.Metadata_builder{Name: delegatedID, Tenant: auth.SharedTenant}.Build(),
				Spec:     privatev1.StorageBackendSpec_builder{Provider: "vast", Endpoint: "https://vast.example.com"}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			const credentialedID = "credentialed-vast"
			_, err = server.storageBackendsDAO.Create().SetObject(privatev1.StorageBackend_builder{
				Id:       credentialedID,
				Metadata: privatev1.Metadata_builder{Name: credentialedID, Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.StorageBackendSpec_builder{
					Provider: "vast",
					Endpoint: "https://vast.example.com",
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
						Password: testBackendPassword,
					}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			object := privatev1.StorageTier_builder{
				Metadata: privatev1.Metadata_builder{Name: "delegated-tier"}.Build(),
				Spec: privatev1.StorageTierSpec_builder{
					Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
					Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: delegatedID}.Build()},
				}.Build(),
			}.Build()
			create := privatev1.StorageTiersCreateRequest_builder{Object: object}.Build()
			_, err = server.Create(ctx, create)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(status.Convert(err).Message()).To(ContainSubstring("credentials"))

			object.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
			created, err := server.Create(ctx, create)
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			update := func(spec *privatev1.StorageTierSpec, paths ...string) error {
				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object:     privatev1.StorageTier_builder{Id: id, Spec: spec}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
				}.Build())
				return err
			}

			block := privatev1.StorageTierSpec_builder{Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK}.Build()
			Expect(status.Code(update(block, "spec.protocol"))).To(Equal(codes.InvalidArgument))
			Expect(status.Code(update(block, "spec. protocol"))).To(Equal(codes.InvalidArgument))
			credentialedAssociation := privatev1.StorageTierSpec_builder{
				Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: credentialedID}.Build()},
			}.Build()
			Expect(status.Code(update(credentialedAssociation, "spec.backends"))).To(Equal(codes.InvalidArgument))
			block.SetBackends([]*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: credentialedID}.Build()})
			Expect(update(block, "spec.protocol", "spec.backends")).To(Succeed())
			Expect(status.Code(update(object.GetSpec(), "spec.backends"))).To(Equal(codes.InvalidArgument))
			Expect(status.Code(update(object.GetSpec(), "spec.backends.0"))).To(Equal(codes.InvalidArgument))

			credentialedBlock, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{Name: "credentialed-block"}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
						Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: credentialedID}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: credentialedBlock.GetObject().GetId(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.protocol"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

			const cspManagedID = "csp-managed-vast"
			_, err = server.storageBackendsDAO.Create().SetObject(privatev1.StorageBackend_builder{
				Id:       cspManagedID,
				Metadata: privatev1.Metadata_builder{Name: cspManagedID, Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.StorageBackendSpec_builder{
					Provider:   "vast",
					CspManaged: true,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{Name: "csp-managed-nfs"}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{privatev1.BackendAssociation_builder{BackendId: cspManagedID}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

			got, err := server.Get(ctx, privatev1.StorageTiersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetProtocol()).To(Equal(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK))
			Expect(got.GetObject().GetSpec().GetBackends()[0].GetBackendId()).To(Equal(credentialedID))
		})

		It("Delete removes the object", func() {
			created := createStorageTier()

			deleteResponse, err := server.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(created.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			_, err = server.Get(ctx, privatev1.StorageTiersGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := status.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(codes.NotFound))
		})

		It("Delete rejects a tier referenced by an active Volume", func() {
			tier := createStorageTier()
			volumes, err := NewPrivateVolumesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetTierResolver(func(context.Context, string) (*TierResolution, error) {
					return &TierResolution{Provider: "vast", Protocol: tier.GetSpec().GetProtocol()}, nil
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			volume, err := volumes.Create(ctx, privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{Name: "tier-dependent-volume"}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: tier.GetId(),
						SizeGib:     10,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			err = suiteTx.Savepoint(ctx, func(deleteCtx context.Context) error {
				_, deleteErr := server.Delete(deleteCtx, privatev1.StorageTiersDeleteRequest_builder{Id: tier.GetId()}.Build())
				return deleteErr
			})
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			Expect(status.Convert(err).Message()).To(ContainSubstring("in use"))

			stored, err := server.Get(ctx, privatev1.StorageTiersGetRequest_builder{Id: tier.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetMetadata().GetDeletionTimestamp()).To(BeNil())

			_, err = volumes.Delete(ctx, privatev1.VolumesDeleteRequest_builder{Id: volume.GetObject().GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			_, err = server.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: tier.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			_, err = server.Get(ctx, privatev1.StorageTiersGetRequest_builder{Id: tier.GetId()}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("Sets id from metadata.name ignoring caller-provided value", func() {
			callerProvidedId := "my-custom-id"
			response, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Id: callerProvidedId,
					Metadata: privatev1.Metadata_builder{
						Name: "test-tier",
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendID,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).To(Equal("test-tier"))
			Expect(response.GetObject().GetId()).ToNot(Equal(callerProvidedId))
		})

		It("Create always sets state to ACTIVE regardless of caller-provided state", func() {
			response, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-tier",
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendID,
							}.Build(),
						},
					}.Build(),
					Status: privatev1.StorageTierStatus_builder{
						State: privatev1.StorageTierState_STORAGE_TIER_STATE_UNSPECIFIED,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE))
		})

		It("Create forces tenant to shared", func() {
			response, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-tier",
						Tenant: "some-other-tenant",
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendID,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
		})

		Describe("Validation", func() {
			// Create-time enforcement runs in the protovalidate interceptor (bypassed by direct
			// server.Create calls), so assert the annotation itself rejects an unspecified protocol.
			It("Rejects a spec with an unspecified protocol", func() {
				validator, err := protovalidate.New()
				Expect(err).ToNot(HaveOccurred())

				tier := privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-tier",
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendID,
							}.Build(),
						},
					}.Build(),
				}.Build()

				err = validator.Validate(tier)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("protocol"))
			})

			It("Update setting protocol to unspecified fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.protocol"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("protocol"))
			})

			It("Create without name fails", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "",
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("metadata.name"))
			})

			It("Create without backends fails", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-tier",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("backends"))
			})

			It("Create with empty backend_id fails", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-tier",
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("backend_id"))
			})

			It("Create with nil object fails", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("storage tier is mandatory"))
			})

			It("Create with non-existent backend_id fails", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-tier",
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: "no-such-backend",
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.NotFound))
				Expect(st.Message()).To(ContainSubstring("no-such-backend"))
			})

			It("Create with more than one backend fails in v0.1", func() {
				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-tier",
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("one backend"))
			})

			It("Update with non-existent backend_id fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: "no-such-backend",
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.NotFound))
				Expect(st.Message()).To(ContainSubstring("no-such-backend"))
			})

			It("Update with more than one backend fails in v0.1", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("one backend"))
			})

			It("Update clearing backends fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.backends"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("backends"))
			})

			It("Update without mask and without backends fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Description: "no backends",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("backends"))
			})
		})

		Describe("Immutability", func() {
			It("Update changing metadata.name fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Metadata: privatev1.Metadata_builder{
							Name: "new-name",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.name"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("immutable"))
			})

			It("Update with metadata.tenant in update_mask fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Metadata: privatev1.Metadata_builder{
							Tenant: "other-tenant",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.tenant"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.InvalidArgument))
				Expect(st.Message()).To(ContainSubstring("immutable"))
			})
		})

		Describe("Name uniqueness", func() {
			It("Create with duplicate active name fails", func() {
				createStorageTierWithName("unique-name")

				_, err := server.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "unique-name",
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
							Backends: []*privatev1.BackendAssociation{
								privatev1.BackendAssociation_builder{
									BackendId: backendID,
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.AlreadyExists))
			})

			It("Create after delete of same name succeeds", func() {
				created := createStorageTierWithName("reusable-name")

				deleteResponse, err := server.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				deleted := deleteResponse.GetObject()
				Expect(deleted).ToNot(BeNil())
				Expect(deleted.GetId()).To(Equal(created.GetId()))
				Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

				second := createStorageTierWithName("reusable-name")
				Expect(second.GetId()).To(Equal("reusable-name"))
				Expect(second.GetMetadata().GetName()).To(Equal("reusable-name"))
			})
		})

		Describe("Optimistic locking", func() {
			It("Update with stale version and lock=true fails", func() {
				created := createStorageTier()

				_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Description: "first update",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
					Object: privatev1.StorageTier_builder{
						Id: created.GetId(),
						Spec: privatev1.StorageTierSpec_builder{
							Description: "second update",
						}.Build(),
						Metadata: privatev1.Metadata_builder{
							Version: created.GetMetadata().GetVersion(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
					Lock:       true,
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := status.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(codes.Aborted))
			})
		})

		It("Update without id fails", func() {
			_, err := server.Update(ctx, privatev1.StorageTiersUpdateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Spec: privatev1.StorageTierSpec_builder{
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
