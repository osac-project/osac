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
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public external IPs server", func() {
	Describe("Builder", func() {
		It("Builds successfully with required parameters", func() {
			s, err := NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(s).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			s, err := NewExternalIPsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(s).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			s, err := NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(s).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			s, err := NewExternalIPsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(s).To(BeNil())
		})
	})

	Describe("CRUD operations", func() {
		var (
			publicServer      *ExternalIPsServer
			externalIPPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool]
		)

		BeforeEach(func() {
			var err error

			publicServer, err = NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPPoolDao, err = dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create a READY pool for CRUD tests:
			_, err = externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-pool",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						Cidrs: []string{"10.0.0.0/24"},
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Total:     100,
						Allocated: 0,
						Available: 100,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		// getPoolID returns the ID of the test pool created in BeforeEach.
		getPoolID := func() string {
			externalIPPoolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			resp, err := externalIPPoolDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(resp.GetItems()).ToNot(BeEmpty())
			return resp.GetItems()[0].GetId()
		}

		It("creates and retrieves an ExternalIP", func() {
			poolID := getPoolID()
			createResp, err := publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResp.GetObject().GetId()).ToNot(BeEmpty())

			getResp, err := publicServer.Get(ctx, publicv1.ExternalIPsGetRequest_builder{
				Id: createResp.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResp.GetObject().GetId()).To(Equal(createResp.GetObject().GetId()))
		})

		DescribeTable("honors provider networking settings on Create",
			func(settings *NetworkingSettings, dryRun bool) {
				builder := NewExternalIPsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy)
				if settings != nil {
					builder.SetNetworkingSettings(*settings)
				}
				server, err := builder.Build()
				Expect(err).ToNot(HaveOccurred())
				externalIPDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				poolID := getPoolID()
				poolBefore, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				recordsBefore, err := externalIPDao.List().Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(recordsBefore.GetItems()).To(BeEmpty())

				callCtx := ctx
				if dryRun {
					callCtx = dryRunCtx()
				}
				response, err := server.Create(callCtx, publicv1.ExternalIPsCreateRequest_builder{
					Object: publicv1.ExternalIP_builder{
						Metadata: publicv1.Metadata_builder{Name: "settings-eip", Tenant: testTenant}.Build(),
						Spec: publicv1.ExternalIPSpec_builder{
							Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				enabled := settings == nil || settings.ProvisioningEnabled
				if enabled {
					Expect(err).ToNot(HaveOccurred())
					Expect(response).ToNot(BeNil())
					Expect(response.GetObject().GetStatus().GetState()).To(
						Equal(publicv1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
				} else {
					Expect(response).To(BeNil())
					Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
					Expect(grpcstatus.Convert(err).Message()).To(Equal("provider networking is disabled"))
				}

				recordsAfter, err := externalIPDao.List().Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				poolAfter, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				if enabled {
					Expect(recordsAfter.GetItems()).To(HaveLen(1))
					Expect(recordsAfter.GetItems()[0].GetId()).To(Equal(response.GetObject().GetId()))
					Expect(recordsAfter.GetItems()[0].GetStatus().GetState()).To(
						Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
					Expect(poolAfter.GetObject().GetStatus().GetAllocated()).To(
						Equal(poolBefore.GetObject().GetStatus().GetAllocated() + 1))
					Expect(poolAfter.GetObject().GetStatus().GetAvailable()).To(
						Equal(poolBefore.GetObject().GetStatus().GetAvailable() - 1))
				} else {
					Expect(recordsAfter.GetItems()).To(BeEmpty())
					Expect(proto.Equal(poolAfter.GetObject(), poolBefore.GetObject())).To(BeTrue())
				}
			},
			Entry("disabled", &NetworkingSettings{ProvisioningEnabled: false}, false),
			Entry("disabled dry-run", &NetworkingSettings{ProvisioningEnabled: false}, true),
			Entry("enabled", &NetworkingSettings{ProvisioningEnabled: true}, false),
			Entry("default enabled", (*NetworkingSettings)(nil), false),
		)

		It("lists ExternalIPs", func() {
			poolID := getPoolID()
			for range 3 {
				_, err := publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
					Object: publicv1.ExternalIP_builder{
						Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]), Tenant: testTenant}.Build(),
						Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			listResp, err := publicServer.List(ctx, publicv1.ExternalIPsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listResp.GetItems()).To(HaveLen(3))
		})

		It("deletes an ExternalIP", func() {
			poolID := getPoolID()
			createResp, err := publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Transition to ALLOCATED via private server (public API doesn't expose state changes):
			privateServer, err := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			getResp, err := privateServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: createResp.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := getResp.GetObject()
			object.GetStatus().SetState(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetStatus().SetStateTransitionTime(timestamppb.Now())
			_, err = privateServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := publicServer.Delete(ctx, publicv1.ExternalIPsDeleteRequest_builder{
				Id: createResp.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(createResp.GetObject().GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		DescribeTable("rejects caller-supplied output status on Create", func(settings *NetworkingSettings) {
			builder := NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy)
			if settings != nil {
				builder.SetNetworkingSettings(*settings)
			}
			server, err := builder.Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "output-on-create", Tenant: testTenant}.Build(),
					Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: getPoolID()}.Build()}.Build(),
					Status: publicv1.ExternalIPStatus_builder{
						Attached: true,
						Address:  "198.51.100.12",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))

			response, err = server.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
		},
			Entry("disabled", &NetworkingSettings{ProvisioningEnabled: false}),
			Entry("enabled", &NetworkingSettings{ProvisioningEnabled: true}),
			Entry("default enabled", (*NetworkingSettings)(nil)),
		)

		It("resolves a shared pool by name for a tenant-owned ExternalIP", func() {
			validator, err := references.NewReferenceValidator().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			references.RegisterPlatformScopedDAOLookup(validator,
				"osac.public.v1.ExternalIPPoolReference", externalIPPoolDao)
			request := publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "by-name-eip", Tenant: testTenant}.Build(),
					Spec: publicv1.ExternalIPSpec_builder{
						Pool: publicv1.ExternalIPPoolReference_builder{Name: "test-pool"}.Build(),
					}.Build(),
				}.Build(),
			}.Build()

			response, err := validator.UnaryServer(ctx, request,
				&grpc.UnaryServerInfo{FullMethod: publicv1.ExternalIPs_Create_FullMethodName},
				func(callCtx context.Context, message any) (any, error) {
					return publicServer.Create(callCtx, message.(*publicv1.ExternalIPsCreateRequest))
				})
			Expect(err).ToNot(HaveOccurred())

			pool := response.(*publicv1.ExternalIPsCreateResponse).GetObject().GetSpec().GetPool()
			Expect(pool.GetName()).To(Equal("test-pool"))
			Expect(pool.GetId()).To(Equal(getPoolID()))
		})

		It("walks a small pool through allocation, exhaustion, release and deletion", func() {
			poolsServer, err := NewPrivateExternalIPPoolsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(newAdminTenancy()).
				Build()
			Expect(err).ToNot(HaveOccurred())
			privateServer, err := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = reuseNetworkClassDAO.Create().SetObject(privatev1.NetworkClass_builder{
				Metadata: privatev1.Metadata_builder{Name: "test-network-class", Tenant: testTenant}.Build(),
				Status: privatev1.NetworkClassStatus_builder{
					State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			created, err := poolsServer.Create(ctx, privatev1.ExternalIPPoolsCreateRequest_builder{
				Object: privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{Name: "small-pool"}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						Cidrs:    []string{"10.1.0.0/30"},
						IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			poolID := created.GetObject().GetId()
			_, err = poolsServer.Update(ctx, privatev1.ExternalIPPoolsUpdateRequest_builder{
				Object: privatev1.ExternalIPPool_builder{
					Id: poolID,
					Status: privatev1.ExternalIPPoolStatus_builder{
						State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			expectCapacity := func(total, allocated, available int64) {
				GinkgoHelper()
				response, err := poolsServer.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: poolID}.Build())
				Expect(err).ToNot(HaveOccurred())
				status := response.GetObject().GetStatus()
				Expect(status.GetTotal()).To(Equal(total))
				Expect(status.GetAllocated()).To(Equal(allocated))
				Expect(status.GetAvailable()).To(Equal(available))
			}
			create := func(name string) (*publicv1.ExternalIPsCreateResponse, error) {
				return publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
					Object: publicv1.ExternalIP_builder{
						Metadata: publicv1.Metadata_builder{Name: name}.Build(),
						Spec: publicv1.ExternalIPSpec_builder{
							Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
			}
			allocate := func(name string) string {
				GinkgoHelper()
				response, err := create(name)
				Expect(err).ToNot(HaveOccurred())
				id := response.GetObject().GetId()
				stored, err := privateServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := stored.GetObject()
				object.GetStatus().SetState(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
				object.GetStatus().SetStateTransitionTime(timestamppb.Now())
				_, err = privateServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
					Object:     object,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return id
			}
			release := func(id string) {
				GinkgoHelper()
				_, err := publicServer.Delete(ctx, publicv1.ExternalIPsDeleteRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			By("allocating the first address")
			expectCapacity(2, 0, 2)
			first := allocate("first")
			expectCapacity(2, 1, 1)

			By("rejecting a create once the pool is full")
			second := allocate("second")
			expectCapacity(2, 2, 0)
			_, err = create("over-capacity")
			Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
			expectCapacity(2, 2, 0)

			By("restoring capacity when an address is released, then filling the pool again")
			release(first)
			expectCapacity(2, 1, 1)
			third := allocate("third")
			expectCapacity(2, 2, 0)

			By("blocking the pool delete while addresses remain")
			_, err = poolsServer.Delete(ctx, privatev1.ExternalIPPoolsDeleteRequest_builder{Id: poolID}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))

			By("deleting the pool once every address is released")
			release(second)
			release(third)
			expectCapacity(2, 0, 2)
			_, err = poolsServer.Delete(ctx, privatev1.ExternalIPPoolsDeleteRequest_builder{Id: poolID}.Build())
			Expect(err).ToNot(HaveOccurred())
			_, err = poolsServer.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: poolID}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(codes.NotFound))
		})
	})

	Describe("DNS history visibility", func() {
		var (
			publicServer  *ExternalIPsServer
			externalIPDao *dao.GenericDAO[*privatev1.ExternalIP]
			poolID        string
		)

		sentinelAttempt := func(allocationID string) *privatev1.ExternalIPDNSAttempt {
			return privatev1.ExternalIPDNSAttempt_builder{
				DnsIntentRevision: 7,
				Tenant:            testTenant,
				Address:           "192.0.2.77",
				Domain:            "domain-sentinel",
				Backend:           "backend-sentinel",
				Authority:         "authority-sentinel",
				View:              "view-sentinel",
				Zone:              "zone-sentinel",
				Writer:            "writer-sentinel",
				Hub:               "hub-sentinel",
				Fqdn:              "sentinel.k4m7s.access.example.com",
				LegacyTxtName:     "external-dns-sentinel.k4m7s.access.example.com",
				TypedTxtName:      "external-dns-a-sentinel.k4m7s.access.example.com",
				ServiceNamespace:  "osac-dns-sentinel",
				ServiceName:       "svc-sentinel",
				ServiceUid:        proto.String("sentinel-uid"),
				CommitTime:        timestamppb.New(time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC)),
				ObserveTime:       timestamppb.New(time.Date(2026, 4, 1, 8, 5, 0, 0, time.UTC)),
				OutcomeTime:       timestamppb.New(time.Date(2026, 4, 1, 8, 5, 0, 0, time.UTC)),
				Outcome:           privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_REQUESTED,
				SafeReason:        "sentinel reason never visible to tenants",
				AllocationId:      allocationID,
			}.Build()
		}

		expectNoSentinels := func(message proto.Message) {
			wire, err := proto.Marshal(message)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(wire)).ToNot(ContainSubstring("sentinel"))
			Expect(string(wire)).ToNot(ContainSubstring("192.0.2.77"))
		}

		BeforeEach(func() {
			var err error
			publicServer, err = NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			poolResp, err := poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{Name: "test-pool", Tenant: auth.SharedTenant}.Build(),
				Spec:     privatev1.ExternalIPPoolSpec_builder{Cidrs: []string{"10.0.0.0/24"}}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     100,
					Allocated: 0,
					Available: 100,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			poolID = poolResp.GetObject().GetId()
		})

		It("keeps DNS history out of public reads", func() {
			createResp, err := publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			objectID := createResp.GetObject().GetId()

			privateRow, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			privateObject := privateRow.GetObject()
			privateObject.GetStatus().SetAddress("192.0.2.30")
			privateObject.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				sentinelAttempt(objectID),
			})
			_, err = externalIPDao.Update().SetObject(privateObject).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			stored, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			storedAttempts := stored.GetObject().GetStatus().GetDnsAttempts()
			Expect(storedAttempts).To(HaveLen(1))
			Expect(proto.Equal(storedAttempts[0], sentinelAttempt(objectID))).To(BeTrue())

			getResp, err := publicServer.Get(ctx, publicv1.ExternalIPsGetRequest_builder{
				Id: objectID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResp.GetObject().GetId()).To(Equal(objectID))
			Expect(getResp.GetObject().GetStatus().GetAddress()).To(Equal("192.0.2.30"))
			Expect(getResp.GetObject().GetStatus().GetAttached()).To(BeFalse())
			expectNoSentinels(getResp.GetObject())

			listResp, err := publicServer.List(ctx, publicv1.ExternalIPsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			var listed bool
			for _, item := range listResp.GetItems() {
				if item.GetId() == objectID {
					listed = true
					Expect(item.GetStatus().GetAddress()).To(Equal("192.0.2.30"))
				}
			}
			Expect(listed).To(BeTrue(), "authorized public response must contain the allocation")
			expectNoSentinels(listResp)
		})
	})

	Describe("Consuming resource visibility", func() {
		var (
			publicServer  *ExternalIPsServer
			externalIPDao *dao.GenericDAO[*privatev1.ExternalIP]
			poolID        string
		)

		BeforeEach(func() {
			var err error
			publicServer, err = NewExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			poolResp, err := poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{Name: "test-pool", Tenant: auth.SharedTenant}.Build(),
				Spec:     privatev1.ExternalIPPoolSpec_builder{Cidrs: []string{"10.0.0.0/24"}}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     100,
					Allocated: 0,
					Available: 100,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			poolID = poolResp.GetObject().GetId()
		})

		It("serves the consuming resource from the public status", func() {
			createResp, err := publicServer.Create(ctx, publicv1.ExternalIPsCreateRequest_builder{
				Object: publicv1.ExternalIP_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     publicv1.ExternalIPSpec_builder{Pool: publicv1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			objectID := createResp.GetObject().GetId()

			// Settle the attribution the way the NATGateway lifecycle does.
			privateRow, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			privateObject := privateRow.GetObject()
			privateObject.GetStatus().SetAttribution(privatev1.ExternalIPAttribution_builder{
				NatGateway: privatev1.NATGatewayLocalReference_builder{
					Id:   "nat-gateway-id",
					Name: "nat-gateway",
				}.Build(),
			}.Build())
			privateObject.GetStatus().SetAttachmentTransitionTime(timestamppb.Now())
			_, err = externalIPDao.Update().SetObject(privateObject).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			getResp, err := publicServer.Get(ctx, publicv1.ExternalIPsGetRequest_builder{
				Id: objectID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attribution := getResp.GetObject().GetStatus().GetAttribution()
			Expect(attribution).ToNot(BeNil())
			Expect(attribution.GetNatGateway().GetId()).To(Equal("nat-gateway-id"))
			Expect(attribution.GetNatGateway().GetName()).To(Equal("nat-gateway"))

			listResp, err := publicServer.List(ctx, publicv1.ExternalIPsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			var listed bool
			for _, item := range listResp.GetItems() {
				if item.GetId() == objectID {
					listed = true
					Expect(item.GetStatus().GetAttribution().GetNatGateway().GetId()).To(Equal("nat-gateway-id"))
				}
			}
			Expect(listed).To(BeTrue(), "authorized public response must contain the allocation")
		})
	})
})
