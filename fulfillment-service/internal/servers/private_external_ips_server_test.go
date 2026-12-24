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
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private external IPs server", func() {
	var (
		externalIPPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool]
		externalIPDao     *dao.GenericDAO[*privatev1.ExternalIP]
	)

	BeforeEach(func() {
		var err error

		externalIPPoolDao, err = dao.NewGenericDAO[*privatev1.ExternalIPPool]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	createReadyExternalIPPool := func(ctx context.Context, name string, total int64, allocated int64) string {
		resp, err := externalIPPoolDao.Create().SetObject(
			privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   name,
					Tenant: auth.SharedTenant,
				}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs: []string{"10.0.0.0/24"},
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     total,
					Allocated: allocated,
					Available: total - allocated,
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return resp.GetObject().GetId()
	}

	createExternalIPInState := func(
		server *PrivateExternalIPsServer,
		state privatev1.ExternalIPState,
	) *privatev1.ExternalIP {
		poolID := createReadyExternalIPPool(ctx, "test-pool", 100, 0)
		resp, err := server.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
			Object: privatev1.ExternalIP_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "test-eip",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := resp.GetObject()

		object.SetStatus(privatev1.ExternalIPStatus_builder{
			State:               state,
			StateTransitionTime: timestamppb.Now(),
		}.Build())
		daoResp, err := externalIPDao.Update().SetObject(object).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return daoResp.GetObject()
	}

	buildWithdrawnAttempt := func(allocationID string) *privatev1.ExternalIPDNSAttempt {
		return privatev1.ExternalIPDNSAttempt_builder{
			DnsIntentRevision: 1,
			Tenant:            testTenant,
			Address:           "192.0.2.10",
			Domain:            "domain-alpha",
			Backend:           "backend-alpha",
			Authority:         "authority-alpha",
			View:              "view-alpha",
			Zone:              "zone-alpha",
			Writer:            "writer-alpha",
			Hub:               "hub-alpha",
			Fqdn:              "payments.k4m7s.access.example.com",
			LegacyTxtName:     "external-dns-payments.k4m7s.access.example.com",
			TypedTxtName:      "external-dns-a-payments.k4m7s.access.example.com",
			ServiceNamespace:  "osac-dns-alpha",
			ServiceName:       "svc-payments",
			CommitTime:        timestamppb.New(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)),
			OutcomeTime:       timestamppb.New(time.Date(2026, 3, 1, 10, 30, 0, 0, time.UTC)),
			Outcome:           privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_WITHDRAWN,
			SafeReason:        "withdrawn before the first observation",
			AllocationId:      allocationID,
		}.Build()
	}

	buildRequestedAttempt := func(allocationID string) *privatev1.ExternalIPDNSAttempt {
		observedUID := "eip-svc-uid-second"
		return privatev1.ExternalIPDNSAttempt_builder{
			DnsIntentRevision: 2,
			Tenant:            testTenant,
			Address:           "192.0.2.10",
			Domain:            "domain-beta",
			Backend:           "backend-beta",
			Authority:         "authority-beta",
			View:              "view-beta",
			Zone:              "zone-beta",
			Writer:            "writer-beta",
			Hub:               "hub-beta",
			Fqdn:              "invoices.r2w6n.access.example.net",
			LegacyTxtName:     "external-dns-invoices.r2w6n.access.example.net",
			TypedTxtName:      "external-dns-a-invoices.r2w6n.access.example.net",
			ServiceNamespace:  "osac-dns-beta",
			ServiceName:       "svc-invoices",
			ServiceUid:        &observedUID,
			CommitTime:        timestamppb.New(time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)),
			ObserveTime:       timestamppb.New(time.Date(2026, 3, 2, 9, 5, 0, 0, time.UTC)),
			OutcomeTime:       timestamppb.New(time.Date(2026, 3, 2, 9, 5, 0, 0, time.UTC)),
			Outcome:           privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_REQUESTED,
			SafeReason:        "submitted for publication",
			AllocationId:      allocationID,
		}.Build()
	}

	buildCommittedAttempt := func(allocationID string) *privatev1.ExternalIPDNSAttempt {
		return privatev1.ExternalIPDNSAttempt_builder{
			DnsIntentRevision: 3,
			Tenant:            testTenant,
			Address:           "192.0.2.10",
			Domain:            "domain-delta",
			Backend:           "backend-delta",
			Authority:         "authority-delta",
			View:              "view-delta",
			Zone:              "zone-delta",
			Writer:            "writer-delta",
			Hub:               "hub-delta",
			Fqdn:              "portal.n5t3q.access.example.org",
			LegacyTxtName:     "external-dns-portal.n5t3q.access.example.org",
			TypedTxtName:      "external-dns-a-portal.n5t3q.access.example.org",
			ServiceNamespace:  "osac-dns-delta",
			ServiceName:       "svc-portal",
			CommitTime:        timestamppb.New(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)),
			Outcome:           privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_UNSPECIFIED,
			SafeReason:        "committed and awaiting the first observation",
			AllocationId:      allocationID,
		}.Build()
	}

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateExternalIPsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("CRUD operations", func() {
		var (
			externalIPsServer *PrivateExternalIPsServer
			poolID            string
		)

		BeforeEach(func() {
			var err error
			poolID = createReadyExternalIPPool(ctx, "test-pool", 100, 0)
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("creates ExternalIP with PENDING initial state", func() {
			response, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
		})

		DescribeTable("honors provider networking settings on Create",
			func(settings *NetworkingSettings, dryRun bool) {
				builder := NewPrivateExternalIPsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy)
				if settings != nil {
					builder.SetNetworkingSettings(*settings)
				}
				server, err := builder.Build()
				Expect(err).ToNot(HaveOccurred())
				poolBefore, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				recordsBefore, err := externalIPDao.List().Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(recordsBefore.GetItems()).To(BeEmpty())

				callCtx := ctx
				if dryRun {
					callCtx = dryRunCtx()
				}
				response, err := server.Create(callCtx, privatev1.ExternalIPsCreateRequest_builder{
					Object: privatev1.ExternalIP_builder{
						Metadata: privatev1.Metadata_builder{Name: "settings-eip", Tenant: testTenant}.Build(),
						Spec: privatev1.ExternalIPSpec_builder{
							Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				enabled := settings == nil || settings.ProvisioningEnabled
				if enabled {
					Expect(err).ToNot(HaveOccurred())
					Expect(response).ToNot(BeNil())
					Expect(response.GetObject().GetStatus().GetState()).To(
						Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
				} else {
					Expect(response).To(BeNil())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(grpcstatus.Convert(err).Message()).To(Equal("provider networking is disabled"))
				}

				recordsAfter, err := externalIPDao.List().Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				poolAfter, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				if enabled {
					Expect(recordsAfter.GetItems()).To(HaveLen(1))
					Expect(proto.Equal(recordsAfter.GetItems()[0], response.GetObject())).To(BeTrue())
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

		It("resolves a shared pool by name for a tenant-owned ExternalIP", func() {
			validator, err := references.NewReferenceValidator().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			references.RegisterPlatformScopedDAOLookup(validator,
				"osac.private.v1.ExternalIPPoolReference", externalIPPoolDao)
			request := privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "by-name-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Name: "test-pool"}.Build()}.Build(),
				}.Build(),
			}.Build()

			response, err := validator.UnaryServer(ctx, request, &grpc.UnaryServerInfo{FullMethod: privatev1.ExternalIPs_Create_FullMethodName}, func(callCtx context.Context, message any) (any, error) {
				return externalIPsServer.Create(callCtx, message.(*privatev1.ExternalIPsCreateRequest))
			})
			Expect(err).ToNot(HaveOccurred())

			pool := response.(*privatev1.ExternalIPsCreateResponse).GetObject().GetSpec().GetPool()
			Expect(pool.GetName()).To(Equal("test-pool"))
			Expect(pool.GetId()).To(Equal(poolID))
			poolResponse, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(int64(1)))
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(int64(99)))
		})

		DescribeTable("rejects caller-supplied output status on Create", func(settings *NetworkingSettings) {
			builder := NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy)
			if settings != nil {
				builder.SetNetworkingSettings(*settings)
			}
			server, err := builder.Build()
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "output-on-create", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
					Status: privatev1.ExternalIPStatus_builder{
						Attached: true,
						Address:  "198.51.100.10",
						Pool:     poolID,
						Hub:      "hub-1",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		},
			Entry("disabled", &NetworkingSettings{ProvisioningEnabled: false}),
			Entry("enabled", &NetworkingSettings{ProvisioningEnabled: true}),
			Entry("default enabled", (*NetworkingSettings)(nil)),
		)

		It("retrieves ExternalIP by ID", func() {
			createResponse, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("lists ExternalIPs", func() {
			const count = 3
			for i := range count {
				_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
					Object: privatev1.ExternalIP_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-eip-%d", i), Tenant: testTenant}.Build(),
						Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			response, err := externalIPsServer.List(ctx, privatev1.ExternalIPsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("soft deletes ExternalIP in ALLOCATED state", func() {
			createResponse, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "test-eip",
						Finalizers: []string{"test-finalizer"},
						Tenant:     testTenant,
					}.Build(),
					Spec: privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			object.GetStatus().SetState(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetStatus().SetStateTransitionTime(timestamppb.Now())
			updateResponse, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()

			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(deleteResponse.GetObject().GetId()).To(Equal(object.GetId()))
			Expect(deleteResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			getResponse, err := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})
	})

	seedDNSHistory := func(server *PrivateExternalIPsServer) *privatev1.ExternalIP {
		object := createExternalIPInState(server,
			privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
		objectID := object.GetId()
		object.GetStatus().SetAddress("192.0.2.10")
		object.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
			buildWithdrawnAttempt(objectID),
			buildRequestedAttempt(objectID),
		})
		_, err := externalIPDao.Update().SetObject(object).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		response, err := externalIPDao.Get().SetId(objectID).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	expectStoredHistory := func(objectID string) {
		response, err := externalIPDao.Get().SetId(objectID).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		attempts := response.GetObject().GetStatus().GetDnsAttempts()
		Expect(attempts).To(HaveLen(2))
		Expect(proto.Equal(attempts[0], buildWithdrawnAttempt(objectID))).To(BeTrue())
		Expect(proto.Equal(attempts[1], buildRequestedAttempt(objectID))).To(BeTrue())
		Expect(response.GetObject().GetStatus().GetAddress()).To(Equal("192.0.2.10"))
	}

	Describe("DNS attempt round trip", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("round-trips two independent revisions with distinct destinations", func() {
			object := createExternalIPInState(externalIPsServer,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			objectID := object.GetId()

			object.GetStatus().SetAddress("192.0.2.10")
			object.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				buildWithdrawnAttempt(objectID),
			})
			_, err := externalIPDao.Update().SetObject(object).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			firstReload, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			firstStored := firstReload.GetObject()
			firstAttempts := firstStored.GetStatus().GetDnsAttempts()
			Expect(firstAttempts).To(HaveLen(1))
			Expect(proto.Equal(firstAttempts[0], buildWithdrawnAttempt(objectID))).To(BeTrue())
			Expect(firstAttempts[0].HasServiceUid()).To(BeFalse())
			Expect(firstAttempts[0].GetAllocationId()).To(Equal(objectID))

			firstStored.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				buildWithdrawnAttempt(objectID),
				buildRequestedAttempt(objectID),
			})
			secondUpdate, err := externalIPDao.Update().SetObject(firstStored).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(secondUpdate.GetObject().GetMetadata().GetVersion()).
				To(BeNumerically(">", firstStored.GetMetadata().GetVersion()))

			secondReload, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			secondAttempts := secondReload.GetObject().GetStatus().GetDnsAttempts()
			Expect(secondAttempts).To(HaveLen(2))
			Expect(proto.Equal(secondAttempts[0], buildWithdrawnAttempt(objectID))).To(BeTrue())
			Expect(proto.Equal(secondAttempts[1], buildRequestedAttempt(objectID))).To(BeTrue())
			Expect(secondAttempts[1].HasServiceUid()).To(BeTrue())
			Expect(secondAttempts[1].GetServiceUid()).To(Equal("eip-svc-uid-second"))
			for _, attempt := range secondAttempts {
				Expect(attempt.GetAllocationId()).To(Equal(objectID))
			}

			secondStored := secondReload.GetObject()
			secondStored.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				buildWithdrawnAttempt(objectID),
				buildRequestedAttempt(objectID),
				buildCommittedAttempt(objectID),
			})
			thirdUpdate, err := externalIPDao.Update().SetObject(secondStored).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(thirdUpdate.GetObject().GetMetadata().GetVersion()).
				To(BeNumerically(">", secondStored.GetMetadata().GetVersion()))

			thirdReload, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			thirdAttempts := thirdReload.GetObject().GetStatus().GetDnsAttempts()
			Expect(thirdAttempts).To(HaveLen(3))
			Expect(proto.Equal(thirdAttempts[2], buildCommittedAttempt(objectID))).To(BeTrue())
			Expect(thirdAttempts[2].HasServiceUid()).To(BeFalse())
			Expect(thirdAttempts[2].HasObserveTime()).To(BeFalse())
			Expect(thirdAttempts[2].HasOutcomeTime()).To(BeFalse())
			Expect(thirdAttempts[2].GetHub()).To(Equal("hub-delta"))
			Expect(thirdAttempts[2].GetServiceNamespace()).To(Equal("osac-dns-delta"))
			Expect(thirdAttempts[2].GetServiceName()).To(Equal("svc-portal"))
			Expect(thirdAttempts[2].GetLegacyTxtName()).To(Equal("external-dns-portal.n5t3q.access.example.org"))
			Expect(thirdAttempts[2].GetTypedTxtName()).To(Equal("external-dns-a-portal.n5t3q.access.example.org"))

			getResponse, err := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: objectID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			servedAttempts := getResponse.GetObject().GetStatus().GetDnsAttempts()
			Expect(servedAttempts).To(HaveLen(3))
			Expect(proto.Equal(servedAttempts[0], buildWithdrawnAttempt(objectID))).To(BeTrue())
			Expect(proto.Equal(servedAttempts[1], buildRequestedAttempt(objectID))).To(BeTrue())
			Expect(proto.Equal(servedAttempts[2], buildCommittedAttempt(objectID))).To(BeTrue())
			Expect(getResponse.GetObject().GetStatus().GetAddress()).To(Equal("192.0.2.10"))
		})
	})

	Describe("DNS history lifecycle", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("reads an allocation stored without DNS history", func() {
			object := createExternalIPInState(externalIPsServer,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)

			stored, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			served, err := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(served.GetObject().GetStatus().GetDnsAttempts()).To(BeEmpty())
			Expect(served.GetObject().GetStatus().GetAddress()).
				To(Equal(stored.GetObject().GetStatus().GetAddress()))
			Expect(served.GetObject().GetStatus().GetAttached()).
				To(Equal(stored.GetObject().GetStatus().GetAttached()))
			Expect(served.GetObject().GetMetadata().GetVersion()).
				To(Equal(stored.GetObject().GetMetadata().GetVersion()))
		})

		It("decodes a pre-upgrade allocation row through the DAO and private Get", func() {
			poolID := createReadyExternalIPPool(ctx, "test-pool-legacy-row", 100, 0)
			_, err := suiteTx.Exec(ctx,
				`insert into external_ips (id, name, tenant, data, version)
					values ('eip-legacy-row', 'eip-legacy-row', $1, $2::jsonb, 7)`,
				testTenant,
				`{"spec":{"pool":{"id":"`+poolID+`"}},`+
					`"status":{"state":"EXTERNAL_IP_STATE_ALLOCATED","address":"192.0.2.50",`+
					`"attached":true,"pool":"`+poolID+`"}}`,
			)
			Expect(err).ToNot(HaveOccurred())

			stored, err := externalIPDao.Get().SetId("eip-legacy-row").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetStatus().GetAddress()).To(Equal("192.0.2.50"))
			Expect(stored.GetObject().GetStatus().GetAttached()).To(BeTrue())
			Expect(stored.GetObject().GetMetadata().GetVersion()).To(Equal(int32(7)))
			Expect(stored.GetObject().GetStatus().GetDnsAttempts()).To(BeEmpty())

			served, err := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{
				Id: "eip-legacy-row",
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(served.GetObject().GetStatus().GetAddress()).To(Equal("192.0.2.50"))
			Expect(served.GetObject().GetStatus().GetAttached()).To(BeTrue())
			Expect(served.GetObject().GetMetadata().GetVersion()).To(Equal(int32(7)))
			Expect(served.GetObject().GetStatus().GetDnsAttempts()).To(BeEmpty())
		})

		It("preserves DNS history through allowed and stale lifecycle updates", func() {
			seeded := seedDNSHistory(externalIPsServer)
			objectID := seeded.GetId()

			seeded.GetStatus().SetMessage("provisioned")
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     seeded,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.message"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			seeded.GetStatus().SetMessage("stale write")
			_, err = externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     seeded,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.message"}},
				Lock:       true,
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted))

			response, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetMessage()).To(Equal("provisioned"))
			expectStoredHistory(objectID)
		})

		It("rejects lifecycle writes that target DNS history", func() {
			seeded := seedDNSHistory(externalIPsServer)
			objectID := seeded.GetId()

			seeded.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				buildRequestedAttempt(objectID),
			})

			paths := []string{"status.dns_attempts", "status", "status.dns_attempts.allocation_id"}
			for _, path := range paths {
				_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
					Object:     seeded,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument), "mask path %s", path)
			}

			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object: seeded,
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			expectStoredHistory(objectID)
		})

		It("ignores history changes smuggled through an allowed path", func() {
			seeded := seedDNSHistory(externalIPsServer)
			objectID := seeded.GetId()

			seeded.GetStatus().SetDnsAttempts(nil)
			seeded.GetStatus().SetMessage("allowed edit")
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     seeded,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.message"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			response, err := externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetMessage()).To(Equal("allowed edit"))
			expectStoredHistory(objectID)
		})

		It("rejects Create that supplies DNS history", func() {
			poolID := createReadyExternalIPPool(ctx, "test-pool", 100, 0)
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Id:       "eip-create-history",
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec: privatev1.ExternalIPSpec_builder{
						Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
					}.Build(),
					Status: privatev1.ExternalIPStatus_builder{
						DnsAttempts: []*privatev1.ExternalIPDNSAttempt{
							buildWithdrawnAttempt("eip-create-history"),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			_, err = externalIPDao.Get().SetId("eip-create-history").Do(ctx)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("DNS history claim reuse", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("preserves history when a cross-view claim reuses a freed key", func() {
			allocationA := seedDNSHistory(externalIPsServer)

			poolID := createReadyExternalIPPool(ctx, "test-pool-reuse-b", 100, 0)
			createResp, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip-reuse-b", Tenant: testTenant}.Build(),
					Spec: privatev1.ExternalIPSpec_builder{
						Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			allocationB := createResp.GetObject()
			allocationB.SetStatus(privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
				StateTransitionTime: timestamppb.Now(),
			}.Build())
			daoResp, err := externalIPDao.Update().SetObject(allocationB).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			allocationB = daoResp.GetObject()
			bID := allocationB.GetId()

			_, err = suiteTx.Exec(ctx,
				`insert into external_ip_dns_claims (id, claim_key, allocation_id, tenant)
					values ('claim-a', 'payments.k4m7s.access.example.com', $1, $2)`,
				allocationA.GetId(), testTenant)
			Expect(err).ToNot(HaveOccurred())

			_, err = suiteTx.Exec(ctx, `savepoint b_claim`)
			Expect(err).ToNot(HaveOccurred())
			_, err = suiteTx.Exec(ctx,
				`insert into external_ip_dns_claims (id, claim_key, allocation_id, tenant)
					values ('claim-b', 'Payments.K4M7S.Access.Example.Com.', $1, $2)`,
				bID, testTenant)
			Expect(err).To(HaveOccurred())
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue())
			Expect(pgErr.Code).To(Equal("23505"))
			Expect(pgErr.ConstraintName).To(Equal("external_ip_dns_claims_by_normalized_key"))
			_, err = suiteTx.Exec(ctx, `rollback to savepoint b_claim`)
			Expect(err).ToNot(HaveOccurred())

			_, err = suiteTx.Exec(ctx, `delete from external_ip_dns_claims where id = 'claim-a'`)
			Expect(err).ToNot(HaveOccurred())
			_, err = suiteTx.Exec(ctx,
				`insert into external_ip_dns_claims (id, claim_key, allocation_id, tenant)
					values ('claim-b', 'Payments.K4M7S.Access.Example.Com.', $1, $2)`,
				bID, testTenant)
			Expect(err).ToNot(HaveOccurred())

			var liveRows int
			Expect(suiteTx.QueryRow(ctx,
				`select count(*) from external_ip_dns_claims where allocation_id = $1`, bID).
				Scan(&liveRows)).To(Succeed())
			Expect(liveRows).To(Equal(1))

			bCandidate, err := externalIPDao.Get().SetId(bID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			bObject := bCandidate.GetObject()
			bObject.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				privatev1.ExternalIPDNSAttempt_builder{
					DnsIntentRevision: 3,
					Tenant:            testTenant,
					Address:           "192.0.2.20",
					Domain:            "domain-gamma",
					Backend:           "backend-gamma",
					Authority:         "authority-gamma",
					View:              "view-gamma",
					Zone:              "zone-gamma",
					Writer:            "writer-gamma",
					Hub:               "hub-gamma",
					Fqdn:              "Payments.K4M7S.Access.Example.Com.",
					LegacyTxtName:     "external-dns-payments.k4m7s.access.example.com",
					TypedTxtName:      "external-dns-a-payments.k4m7s.access.example.com",
					ServiceNamespace:  "osac-dns-gamma",
					ServiceName:       "svc-payments-gamma",
					CommitTime:        timestamppb.New(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)),
					OutcomeTime:       timestamppb.New(time.Date(2026, 5, 1, 9, 10, 0, 0, time.UTC)),
					Outcome:           privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_REQUESTED,
					SafeReason:        "submitted for publication in another view",
					AllocationId:      bID,
				}.Build(),
			})
			_, err = externalIPDao.Update().SetObject(bObject).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			expectStoredHistory(allocationA.GetId())

			bReload, err := externalIPDao.Get().SetId(bID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			bAttempts := bReload.GetObject().GetStatus().GetDnsAttempts()
			Expect(bAttempts).To(HaveLen(1))
			Expect(bAttempts[0].GetView()).To(Equal("view-gamma"))
			Expect(bAttempts[0].GetView()).ToNot(Equal("view-alpha"))
			Expect(bAttempts[0].GetFqdn()).To(Equal("Payments.K4M7S.Access.Example.Com."))
		})
	})

	Describe("DNS attempt archive", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("retains DNS attempt evidence in the ExternalIP archive", func() {
			seeded := seedDNSHistory(externalIPsServer)
			objectID := seeded.GetId()

			seeded.GetStatus().SetDnsAttempts([]*privatev1.ExternalIPDNSAttempt{
				buildWithdrawnAttempt(objectID),
				buildRequestedAttempt(objectID),
				buildCommittedAttempt(objectID),
			})
			_, err := externalIPDao.Update().SetObject(seeded).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: objectID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(deleteResponse.GetObject().GetId()).To(Equal(objectID))

			_, err = externalIPDao.Get().SetId(objectID).Do(ctx)
			Expect(err).To(HaveOccurred())

			var archivedCount int
			Expect(suiteTx.QueryRow(ctx,
				`select count(*) from archived_external_ips where id = $1`, objectID).
				Scan(&archivedCount)).To(Succeed())
			Expect(archivedCount).To(Equal(1))

			var liveCount int
			Expect(suiteTx.QueryRow(ctx,
				`select count(*) from external_ips where id = $1`, objectID).
				Scan(&liveCount)).To(Succeed())
			Expect(liveCount).To(BeZero())

			var dataText string
			Expect(suiteTx.QueryRow(ctx,
				`select data::text from archived_external_ips where id = $1`, objectID).
				Scan(&dataText)).To(Succeed())
			archived := privatev1.ExternalIP_builder{}.Build()
			Expect(protojson.UnmarshalOptions{DiscardUnknown: true}.
				Unmarshal([]byte(dataText), archived)).To(Succeed())

			attempts := archived.GetStatus().GetDnsAttempts()
			Expect(attempts).To(HaveLen(3))
			Expect(proto.Equal(attempts[0], buildWithdrawnAttempt(objectID))).To(BeTrue())
			Expect(proto.Equal(attempts[1], buildRequestedAttempt(objectID))).To(BeTrue())
			Expect(proto.Equal(attempts[2], buildCommittedAttempt(objectID))).To(BeTrue())
			Expect(attempts[0].HasServiceUid()).To(BeFalse())
			Expect(attempts[0].GetLegacyTxtName()).
				To(Equal("external-dns-payments.k4m7s.access.example.com"))
			Expect(attempts[0].GetTypedTxtName()).
				To(Equal("external-dns-a-payments.k4m7s.access.example.com"))

			committed := attempts[2]
			Expect(committed.GetOutcome()).To(Equal(
				privatev1.ExternalIPDNSAttemptOutcome_EXTERNAL_IPDNS_ATTEMPT_OUTCOME_UNSPECIFIED))
			Expect(committed.HasServiceUid()).To(BeFalse())
			Expect(committed.HasObserveTime()).To(BeFalse())
			Expect(committed.HasOutcomeTime()).To(BeFalse())
			Expect(committed.GetServiceNamespace()).To(Equal("osac-dns-delta"))
			Expect(committed.GetServiceName()).To(Equal("svc-portal"))
			Expect(committed.GetDomain()).To(Equal("domain-delta"))
			Expect(committed.GetBackend()).To(Equal("backend-delta"))
			Expect(committed.GetAuthority()).To(Equal("authority-delta"))
			Expect(committed.GetView()).To(Equal("view-delta"))
			Expect(committed.GetZone()).To(Equal("zone-delta"))
			Expect(committed.GetWriter()).To(Equal("writer-delta"))
			Expect(committed.GetHub()).To(Equal("hub-delta"))
			Expect(committed.GetLegacyTxtName()).To(Equal("external-dns-portal.n5t3q.access.example.org"))
			Expect(committed.GetTypedTxtName()).To(Equal("external-dns-a-portal.n5t3q.access.example.org"))
		})
	})

	Describe("Pool validation on Create", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects Create when pool does not exist", func() {
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: "nonexistent-pool-id"}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("does not exist"))
		})

		It("rejects Create when pool is not READY", func() {
			resp, err := externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-pool", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPPoolSpec_builder{Cidrs: []string{"10.0.0.0/24"}}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
						Total: 10, Allocated: 0, Available: 10,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: resp.GetObject().GetId()}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("not in READY state"))
		})

		It("rejects Create when pool has no available capacity", func() {
			exhaustedPoolID := createReadyExternalIPPool(ctx, "exhausted-pool", 10, 10)

			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: exhaustedPoolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("no available capacity"))
		})

		It("rejects nil object on Create", func() {
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("external IP is mandatory"))
		})

		It("rejects empty pool on Create", func() {
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("spec.pool"))
		})
	})

	Describe("Capacity tracking", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("decrements pool available on Create", func() {
			poolID := createReadyExternalIPPool(ctx, "test-pool", 10, 2)

			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			poolResp, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			pool := poolResp.GetObject()
			Expect(pool.GetStatus().GetAllocated()).To(Equal(int64(3)))
			Expect(pool.GetStatus().GetAvailable()).To(Equal(int64(7)))
		})

		It("restores pool capacity on Delete", func() {
			poolID := createReadyExternalIPPool(ctx, "test-pool", 10, 0)

			createResponse, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			object.GetStatus().SetState(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetStatus().SetStateTransitionTime(timestamppb.Now())
			_, err = externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			poolResp, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			pool := poolResp.GetObject()
			Expect(pool.GetStatus().GetAllocated()).To(Equal(int64(0)))
			Expect(pool.GetStatus().GetAvailable()).To(Equal(int64(10)))
		})
	})

	Describe("State machine enforcement", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects an update without an explicit mask", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object: object,
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		setStateOnObject := func(object *privatev1.ExternalIP, state privatev1.ExternalIPState) {
			if object.GetStatus() == nil {
				object.SetStatus(privatev1.ExternalIPStatus_builder{
					State:               state,
					StateTransitionTime: timestamppb.Now(),
				}.Build())
				return
			}
			if object.GetStatus().GetState() != state || object.GetStatus().GetStateTransitionTime() == nil {
				object.GetStatus().SetStateTransitionTime(timestamppb.Now())
			}
			object.GetStatus().SetState(state)
		}

		transitionTo := func(object *privatev1.ExternalIP, state privatev1.ExternalIPState) *privatev1.ExternalIP {
			setStateOnObject(object, state)
			resp, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return resp.GetObject()
		}

		It("accepts PENDING to ALLOCATED transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			updated := transitionTo(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED))
		})

		It("accepts PENDING to FAILED transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			updated := transitionTo(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
		})

		It("accepts ALLOCATED to FAILED transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			updated := transitionTo(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
		})

		It("accepts ALLOCATED to DELETING transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			updated := transitionTo(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING)
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING))
		})

		It("accepts FAILED to ALLOCATED transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			updated := transitionTo(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED))
		})

		It("rejects FAILED to PENDING transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			setStateOnObject(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("invalid state transition"))
		})

		It("accepts PENDING to DELETING transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			setStateOnObject(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING)
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("accepts FAILED to DELETING transition", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			setStateOnObject(object, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING)
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("skips state validation when UpdateMask excludes status.state", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)

			object.GetMetadata().Name = "updated-name"
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object: object,
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"metadata.name"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})

		It("allows trusted lifecycle updates to status.hub", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetStatus().SetHub("hub-1")
			response, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object: object,
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"status.hub"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetHub()).To(Equal("hub-1"))
		})

		DescribeTable("rejects output-only status fields in an update mask",
			func(path string) {
				object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
				_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
					Object: object,
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{path},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			},
			Entry("attribution", "status.attribution"),
			Entry("attached", "status.attached"),
			Entry("pool", "status.pool"),
			Entry("attachment transition time", "status.attachment_transition_time"),
		)

		It("allows an explicit authoritative state transition time", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetStatus().SetStateTransitionTime(timestamppb.Now())
			_, err := externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state_transition_time"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Delete constraint", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("allows Delete when state is ALLOCATED", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("allows Delete when state is PENDING", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("allows Delete when state is FAILED", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED)
			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("blocks deletion while a deleting NATGateway still references the ExternalIP", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			natGateway, err := externalIPsServer.lifecycle.natGatewayDao.Create().SetObject(privatev1.NATGateway_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant, Name: "nat-with-deleting-eip-ref", Finalizers: []string{"test-cleanup"},
				}.Build(),
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "virtual-network-id"}.Build(),
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: object.GetId()}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = externalIPsServer.lifecycle.natGatewayDao.Delete().SetId(natGateway.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("NATGateway"))
		})

		It("blocks deletion while a deleting ExternalIPAttachment still references the ExternalIP", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			computeInstanceDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
				privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING)
			attachment, err := externalIPsServer.lifecycle.externalIPAttachmentDao.Create().SetObject(
				privatev1.ExternalIPAttachment_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant, Name: "attachment-with-deleting-eip-ref", Finalizers: []string{"test-cleanup"},
					}.Build(),
					Spec: privatev1.ExternalIPAttachmentSpec_builder{
						ExternalIp:      privatev1.ExternalIPLocalReference_builder{Id: object.GetId()}.Build(),
						ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: computeInstance.GetId()}.Build(),
					}.Build(),
				}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = externalIPsServer.lifecycle.externalIPAttachmentDao.Delete().SetId(attachment.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("ExternalIPAttachment"))
		})

		It("preserves the deletion boundary and releases capacity once", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING)
			poolID := object.GetSpec().GetPool().GetId()
			object.GetMetadata().SetFinalizers([]string{"cleanup"})
			_, err := externalIPDao.Update().SetObject(object).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			first, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			firstDeletion := first.GetObject().GetMetadata().GetDeletionTimestamp()
			Expect(firstDeletion).ToNot(BeNil())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			second, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(firstDeletion, second.GetObject().GetMetadata().GetDeletionTimestamp())).To(BeTrue())
			pool, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pool.GetObject().GetStatus().GetAllocated()).To(Equal(int64(1)))
			Expect(pool.GetObject().GetStatus().GetAvailable()).To(Equal(int64(99)))

			second.GetObject().GetMetadata().SetFinalizers(nil)
			_, err = externalIPDao.Update().SetObject(second.GetObject()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			pool, err = externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pool.GetObject().GetStatus().GetAllocated()).To(Equal(int64(0)))
			Expect(pool.GetObject().GetStatus().GetAvailable()).To(Equal(int64(100)))
		})

		It("marks the ExternalIP DELETING at the accept time and keeps that time", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetMetadata().SetFinalizers([]string{"cleanup"})
			object.GetStatus().SetMessage("allocated")
			_, err := externalIPDao.Update().SetObject(object).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			stored, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			allocatedAt := stored.GetObject().GetStatus().GetStateTransitionTime().AsTime()

			before := time.Now()
			deleteResponse, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			after := time.Now()

			first, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(first.GetObject().GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING))
			Expect(first.GetObject().GetStatus().GetMessage()).To(BeEmpty())
			// DELETING is dated at the accept time: not the allocation time and not a later feedback time. The
			// meter bills through DELETING until the physical deletion. The stored time has second precision.
			deletingAt := first.GetObject().GetStatus().GetStateTransitionTime().AsTime()
			Expect(deletingAt).To(BeTemporally(">=", allocatedAt))
			Expect(deletingAt).To(BeTemporally(">=", before.Truncate(time.Second)))
			Expect(deletingAt).To(BeTemporally("<=", after))

			By("a repeated delete changes nothing and returns the current object")
			repeated, err := externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(repeated.GetObject().GetId()).To(Equal(object.GetId()))
			Expect(repeated.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(proto.Equal(first.GetObject().GetMetadata(), repeated.GetObject().GetMetadata())).To(BeTrue())
			second, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(first.GetObject().GetStatus(), second.GetObject().GetStatus())).To(BeTrue())

			By("later DELETING feedback does not move the time")
			feedback := second.GetObject()
			feedback.GetStatus().SetStateTransitionTime(timestamppb.New(deletingAt.Add(time.Hour)))
			feedback.GetStatus().SetMessage("deleting in the provider")
			_, err = externalIPDao.Update().SetObject(feedback).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			third, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(third.GetObject().GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING))
			Expect(third.GetObject().GetStatus().GetStateTransitionTime().AsTime()).To(Equal(deletingAt))
		})

		It("leaves the state alone when a guard rejects the delete", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			natGateway, err := externalIPsServer.lifecycle.natGatewayDao.Create().SetObject(privatev1.NATGateway_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant, Name: "nat-using-eip"}.Build(),
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "virtual-network-id"}.Build(),
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: object.GetId()}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(natGateway.GetObject().GetId()).ToNot(BeEmpty())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			got, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(got.GetObject().GetMetadata().GetDeletionTimestamp()).To(BeNil())
			Expect(got.GetObject().GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED))
			Expect(got.GetObject().GetStatus().GetStateTransitionTime().AsTime()).To(
				BeTemporally("~", object.GetStatus().GetStateTransitionTime().AsTime(), time.Second))
		})

		Describe("the attachment cascade", func() {
			// attachedExternalIP returns an ALLOCATED ExternalIP with a READY attachment to a ComputeInstance.
			attachedExternalIP := func(finalizers []string) (*privatev1.ExternalIP, string) {
				object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
				computeInstanceDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING)
				attachment, err := externalIPsServer.lifecycle.externalIPAttachmentDao.Create().SetObject(
					privatev1.ExternalIPAttachment_builder{
						Metadata: privatev1.Metadata_builder{
							Tenant: testTenant, Name: "cascade-attachment", Finalizers: finalizers,
						}.Build(),
						Spec: privatev1.ExternalIPAttachmentSpec_builder{
							ExternalIp:      privatev1.ExternalIPLocalReference_builder{Id: object.GetId()}.Build(),
							ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: computeInstance.GetId()}.Build(),
						}.Build(),
						Status: privatev1.ExternalIPAttachmentStatus_builder{
							State:               privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY,
							StateTransitionTime: timestamppb.Now(),
						}.Build(),
					}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				// A finalizer keeps the deleted ExternalIP readable.
				object.GetMetadata().SetFinalizers([]string{"cleanup"})
				object.GetStatus().SetAttached(true)
				object.GetStatus().SetAttachmentTransitionTime(timestamppb.Now())
				object.GetStatus().SetAttribution(privatev1.ExternalIPAttribution_builder{
					ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: computeInstance.GetId()}.Build(),
				}.Build())
				_, err = externalIPDao.Update().SetObject(object).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return object, attachment.GetObject().GetId()
			}

			It("marks the ExternalIP DELETING when the detached attachment leaves nothing to wait for", func() {
				object, attachmentID := attachedExternalIP(nil)

				Expect(externalIPsServer.lifecycle.deleteAttachmentAndExternalIP(ctx, attachmentID, object.GetId())).To(Succeed())

				got, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(got.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
				Expect(got.GetObject().GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING))
				Expect(got.GetObject().GetStatus().GetAttached()).To(BeFalse())
			})

			It("leaves the ExternalIP ALLOCATED while the attachment still has a finalizer", func() {
				object, attachmentID := attachedExternalIP([]string{"test-cleanup"})

				Expect(externalIPsServer.lifecycle.deleteAttachmentAndExternalIP(ctx, attachmentID, object.GetId())).To(Succeed())

				got, err := externalIPDao.Get().SetId(object.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(got.GetObject().GetMetadata().GetDeletionTimestamp()).To(BeNil())
				Expect(got.GetObject().GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED))
				Expect(got.GetObject().GetStatus().GetAttached()).To(BeFalse())
			})
		})

		It("blocks deletion of default-labeled ExternalIP", func() {
			object := createExternalIPInState(externalIPsServer, privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED)
			object.GetMetadata().SetLabels(map[string]string{
				"osac.openshift.io/default": "true",
			})
			eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = eipDao.Update().SetObject(object).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = externalIPsServer.Delete(ctx, privatev1.ExternalIPsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("default"))
			Expect(err.Error()).To(ContainSubstring("system-managed"))
		})
	})

	Describe("Pool immutability on Update", func() {
		var externalIPsServer *PrivateExternalIPsServer

		BeforeEach(func() {
			var err error
			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects Update that changes pool", func() {
			poolA := createReadyExternalIPPool(ctx, "pool-a", 100, 0)
			poolB := createReadyExternalIPPool(ctx, "pool-b", 100, 0)

			createResp, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolA}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResp.GetObject()

			object.GetSpec().SetPool(privatev1.ExternalIPPoolReference_builder{Id: poolB}.Build())
			_, err = externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object:     object,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pool"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
		})

		It("rejects moving a stored ExternalIP into a reserved tenant and preserves the stored object", func() {
			pool := createReadyExternalIPPool(ctx, "tenant-immutable-pool", 100, 0)
			createResponse, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "tenant-immutable-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: pool}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			_, err = externalIPsServer.Update(ctx, privatev1.ExternalIPsUpdateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.tenant"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			Expect(err.Error()).To(ContainSubstring("objects cannot be placed in the 'shared' tenant"))

			stored, getErr := externalIPsServer.Get(ctx, privatev1.ExternalIPsGetRequest_builder{Id: id}.Build())
			Expect(getErr).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
			Expect(stored.GetObject().GetSpec().GetPool().GetId()).To(Equal(pool))
		})
	})

	Describe("Tenant isolation", func() {
		var externalIPsServer *PrivateExternalIPsServer

		createPoolWithTenant := func(tenant string) string {
			resp, err := externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("pool-%s", tenant),
						Tenant: tenant,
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
			return resp.GetObject().GetId()
		}

		BeforeEach(func() {
			var err error
			tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
				SetLogger(logger).
				SetTableName("tenants").
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = tenantsDao.Create().
				SetObject(privatev1.Tenant_builder{
					Id: "tenant-b",
					Metadata: privatev1.Metadata_builder{
						Name:   "tenant-b",
						Tenant: "tenant-b",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			externalIPsServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("accepts ExternalIP referencing a shared ExternalIPPool", func() {
			poolID := createReadyExternalIPPool(ctx, "shared-pool", 100, 0)
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "shared-pool-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("accepts ExternalIP referencing a same-tenant ExternalIPPool", func() {
			poolID := createPoolWithTenant(testTenant)
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "same-tenant-pool-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects ExternalIP referencing an unrelated-tenant ExternalIPPool", func() {
			poolID := createPoolWithTenant("tenant-b")
			_, err := externalIPsServer.Create(ctx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "cross-tenant-pool-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("belongs to tenant")))
		})
	})

	Describe("Shared pool allocation with restricted shared visibility", func() {
		var (
			restrictedCtx     context.Context
			restrictedServer  *PrivateExternalIPsServer
			restrictedPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool]
		)

		BeforeEach(func() {
			realTenancy, err := auth.NewDefaultTenancyLogic().
				SetLogger(logger).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// The authorization interceptor builds this subject for a persona user whose RoleBindings grant
			// no shared-tenant write.
			restrictedCtx = auth.ContextWithSubject(ctx, &auth.Subject{
				User:                     "restricted-user",
				Tenants:                  collections.NewSet(testTenant),
				RestrictSharedVisibility: true,
			})

			restrictedServer, err = NewPrivateExternalIPsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(realTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			restrictedPoolDao, err = dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(realTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("allocates from a shared ExternalIPPool as a restricted tenant user", func() {
			poolID := createReadyExternalIPPool(ctx, "restricted-shared-pool", 100, 4)
			_, err := restrictedServer.Create(restrictedCtx, privatev1.ExternalIPsCreateRequest_builder{
				Object: privatev1.ExternalIP_builder{
					Metadata: privatev1.Metadata_builder{Name: "restricted-shared-pool-eip", Tenant: testTenant}.Build(),
					Spec:     privatev1.ExternalIPSpec_builder{Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			poolResponse, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(int64(5)))
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(int64(95)))
		})

		It("updates shared pool capacity for automatic allocations as a restricted tenant user", func() {
			poolID := createReadyExternalIPPool(ctx, "restricted-auto-pool", 100, 4)
			err := UpdatePoolCapacity(restrictedCtx, restrictedPoolDao, poolID, 1)
			Expect(err).ToNot(HaveOccurred())

			poolResponse, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(int64(5)))
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(int64(95)))
		})

		It("attributes a helper pool-capacity update to its request actor", func() {
			poolID := createReadyExternalIPPool(ctx, "actor-auto-pool", 100, 4)
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "pool-capacity-actor", Tenant: testTenant}),
				"serviceaccount",
			)

			Expect(UpdatePoolCapacity(actorContext, restrictedServer.externalIPPoolDao, poolID, 1)).To(Succeed())

			var actor []byte
			Expect(suiteTx.QueryRow(ctx, `
				select actor from changes
				where "table" = 'external_ip_pools' and op = 'UPDATE' and data->>'id' = $1
				order by id desc limit 1
			`, poolID).Scan(&actor)).To(Succeed())
			Expect(actor).To(MatchJSON(`{"service_account":{"name":"pool-capacity-actor","tenant":"test-tenant"}}`))
		})

		It("still refuses a direct write of the shared ExternalIPPool", func() {
			poolID := createReadyExternalIPPool(ctx, "restricted-direct-pool", 100, 4)
			poolResponse, err := restrictedPoolDao.Get().SetId(poolID).Do(restrictedCtx)
			Expect(err).ToNot(HaveOccurred())
			pool := poolResponse.GetObject()
			pool.GetStatus().SetAllocated(5)
			pool.GetStatus().SetAvailable(95)
			_, err = restrictedPoolDao.Update().SetObject(pool).Do(restrictedCtx)
			var notFound *dao.ErrNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})
	})
})
