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
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("External IP attachments server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewExternalIPAttachmentsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewExternalIPAttachmentsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewExternalIPAttachmentsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewExternalIPAttachmentsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var (
			externalIPAttachmentsServer *ExternalIPAttachmentsServer
			externalIPDao               *dao.GenericDAO[*privatev1.ExternalIP]
			computeInstanceDao          *dao.GenericDAO[*privatev1.ComputeInstance]
			clusterDao                  *dao.GenericDAO[*privatev1.Cluster]
			bareMetalInstanceDao        *dao.GenericDAO[*privatev1.BareMetalInstance]
			sharedPoolID                string
		)

		BeforeEach(func() {
			var err error

			networkClassesDao, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_ = networkClassesDao
			_, err = reuseNetworkClassDAO.Create().SetObject(privatev1.NetworkClass_builder{
				Metadata: privatev1.Metadata_builder{Name: "test-network-class", Tenant: testTenant}.Build(),
				Status: privatev1.NetworkClassStatus_builder{
					State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			computeInstanceDao, err = dao.NewGenericDAO[*privatev1.ComputeInstance]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			clusterDao, err = dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			bareMetalInstanceDao, err = dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPPoolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			poolResp, err := externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "test-eip-pool",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						Cidrs: []string{"203.0.113.0/24"},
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
			sharedPoolID = poolResp.GetObject().GetId()

			externalIPAttachmentsServer, err = NewExternalIPAttachmentsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createAttachment := func() *publicv1.ExternalIPAttachment {
			eip := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
			ci := createComputeInstanceInState(ctx, computeInstanceDao,
				privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)

			response, err := externalIPAttachmentsServer.Create(ctx,
				publicv1.ExternalIPAttachmentsCreateRequest_builder{
					Object: publicv1.ExternalIPAttachment_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ExternalIPAttachmentSpec_builder{
							ExternalIp:      publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
							ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{Id: ci.GetId()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			return response.GetObject()
		}

		It("rejects caller-supplied output status on Create", func() {
			eip := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
			ci := createComputeInstanceInState(ctx, computeInstanceDao,
				privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
			_, err := externalIPAttachmentsServer.Create(ctx, publicv1.ExternalIPAttachmentsCreateRequest_builder{
				Object: publicv1.ExternalIPAttachment_builder{
					Metadata: publicv1.Metadata_builder{Name: "output-on-create"}.Build(),
					Spec: publicv1.ExternalIPAttachmentSpec_builder{
						ExternalIp:      publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
						ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{Id: ci.GetId()}.Build(),
					}.Build(),
					Status: publicv1.ExternalIPAttachmentStatus_builder{
						State:             publicv1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY,
						ExternalIpAddress: "198.51.100.13",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Creates object with ComputeInstance target", func() {
			object := createAttachment()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetSpec().GetExternalIp().GetId()).ToNot(BeEmpty())
			Expect(object.GetSpec().GetComputeInstance().GetId()).ToNot(BeEmpty())
		})

		It("Creates and gets object with Cluster target", func() {
			eip := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
			cluster := createClusterInState(ctx, clusterDao)

			createResponse, err := externalIPAttachmentsServer.Create(ctx,
				publicv1.ExternalIPAttachmentsCreateRequest_builder{
					Object: publicv1.ExternalIPAttachment_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ExternalIPAttachmentSpec_builder{
							ExternalIp:     publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
							Cluster:        publicv1.ClusterLocalReference_builder{Id: cluster.GetId()}.Build(),
							TargetEndpoint: publicv1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API,
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse.GetObject().GetSpec().GetCluster().GetId()).To(Equal(cluster.GetId()))
			Expect(createResponse.GetObject().GetSpec().GetTargetEndpoint()).To(
				Equal(publicv1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API))

			getResponse, err := externalIPAttachmentsServer.Get(ctx,
				publicv1.ExternalIPAttachmentsGetRequest_builder{
					Id: createResponse.GetObject().GetId(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetCluster().GetId()).To(Equal(cluster.GetId()))
			Expect(getResponse.GetObject().GetSpec().GetTargetEndpoint()).To(
				Equal(publicv1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API))
		})

		It("Creates and gets object with BareMetalInstance target", func() {
			eip := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
				privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
			bmi := createBareMetalInstanceInState(ctx, bareMetalInstanceDao)

			createResponse, err := externalIPAttachmentsServer.Create(ctx,
				publicv1.ExternalIPAttachmentsCreateRequest_builder{
					Object: publicv1.ExternalIPAttachment_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ExternalIPAttachmentSpec_builder{
							ExternalIp:        publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
							BaremetalInstance: publicv1.BareMetalInstanceLocalReference_builder{Id: bmi.GetId()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse.GetObject().GetSpec().GetBaremetalInstance().GetId()).To(Equal(bmi.GetId()))

			getResponse, err := externalIPAttachmentsServer.Get(ctx,
				publicv1.ExternalIPAttachmentsGetRequest_builder{
					Id: createResponse.GetObject().GetId(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetBaremetalInstance().GetId()).To(Equal(bmi.GetId()))
		})

		It("List objects", func() {
			const count = 10
			for range count {
				createAttachment()
			}

			response, err := externalIPAttachmentsServer.List(ctx,
				publicv1.ExternalIPAttachmentsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			const count = 10
			for range count {
				createAttachment()
			}

			response, err := externalIPAttachmentsServer.List(ctx,
				publicv1.ExternalIPAttachmentsListRequest_builder{
					Limit: new(int32(1)),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with offset", func() {
			const count = 10
			for range count {
				createAttachment()
			}

			response, err := externalIPAttachmentsServer.List(ctx,
				publicv1.ExternalIPAttachmentsListRequest_builder{
					Offset: new(int32(1)),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-1))
		})

		It("List objects with filter", func() {
			const count = 10
			var objects []*publicv1.ExternalIPAttachment
			for range count {
				objects = append(objects, createAttachment())
			}

			for _, object := range objects {
				response, err := externalIPAttachmentsServer.List(ctx,
					publicv1.ExternalIPAttachmentsListRequest_builder{
						Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
					}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			created := createAttachment()

			getResponse, err := externalIPAttachmentsServer.Get(ctx,
				publicv1.ExternalIPAttachmentsGetRequest_builder{
					Id: created.GetId(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(created, getResponse.GetObject())).To(BeTrue())
		})

		It("Delete object", func() {
			created := createAttachment()

			deleteResponse, err := externalIPAttachmentsServer.Delete(ctx,
				publicv1.ExternalIPAttachmentsDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(created.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		Describe("Exposure lifecycle", func() {
			createRequest := func(name, externalIPID, computeInstanceID string) *publicv1.ExternalIPAttachmentsCreateRequest {
				return publicv1.ExternalIPAttachmentsCreateRequest_builder{
					Object: publicv1.ExternalIPAttachment_builder{
						Metadata: publicv1.Metadata_builder{Name: name}.Build(),
						Spec: publicv1.ExternalIPAttachmentSpec_builder{
							ExternalIp:      publicv1.ExternalIPLocalReference_builder{Id: externalIPID}.Build(),
							ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{Id: computeInstanceID}.Build(),
						}.Build(),
					}.Build(),
				}.Build()
			}

			expectNoAttachmentNamed := func(name string) {
				response, err := externalIPAttachmentsServer.List(ctx, publicv1.ExternalIPAttachmentsListRequest_builder{
					Filter: proto.String(fmt.Sprintf("this.metadata.name == %q", name)),
				}.Build())
				ExpectWithOffset(1, err).ToNot(HaveOccurred())
				ExpectWithOffset(1, response.GetItems()).To(BeEmpty())
			}

			It("creates, gets, and deletes an exposure attachment", func() {
				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				name := fmt.Sprintf("exposure-lifecycle-%s", uuid.NewString()[:8])

				createResponse, err := externalIPAttachmentsServer.Create(ctx, createRequest(
					name, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(err).ToNot(HaveOccurred())
				attachmentID := createResponse.GetObject().GetId()

				getResponse, err := externalIPAttachmentsServer.Get(ctx,
					publicv1.ExternalIPAttachmentsGetRequest_builder{Id: attachmentID}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetExternalIp().GetId()).To(Equal(externalIP.GetId()))
				Expect(getResponse.GetObject().GetStatus().GetState()).To(Equal(
					publicv1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				))

				_, err = externalIPAttachmentsServer.Delete(ctx,
					publicv1.ExternalIPAttachmentsDeleteRequest_builder{Id: attachmentID}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = externalIPAttachmentsServer.Get(ctx,
					publicv1.ExternalIPAttachmentsGetRequest_builder{Id: attachmentID}.Build())
				Expect(err).To(HaveOccurred())
				expectNoAttachmentNamed(name)

				externalIPResponse, err := externalIPDao.Get().SetId(externalIP.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(externalIPResponse.GetObject().GetStatus().GetAttached()).To(BeFalse())
			})

			It("rejects missing and unready prerequisites without persistence", func() {
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				missingName := fmt.Sprintf("exposure-missing-%s", uuid.NewString()[:8])
				_, err := externalIPAttachmentsServer.Create(ctx, createRequest(
					missingName, "external-ip-does-not-exist", computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("ExternalIP 'external-ip-does-not-exist' does not exist"))
				expectNoAttachmentNamed(missingName)

				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING, false)
				unreadyName := fmt.Sprintf("exposure-unready-%s", uuid.NewString()[:8])
				_, err = externalIPAttachmentsServer.Create(ctx, createRequest(
					unreadyName, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("is not in ALLOCATED state"))
				expectNoAttachmentNamed(unreadyName)
			})

			It("rejects attachment creation when provider networking is disabled", func() {
				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				disabledServer, err := NewExternalIPAttachmentsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					SetNetworkingSettings(NetworkingSettings{ProvisioningEnabled: false}).
					Build()
				Expect(err).ToNot(HaveOccurred())
				name := fmt.Sprintf("exposure-disabled-%s", uuid.NewString()[:8])

				_, err = disabledServer.Create(ctx, createRequest(
					name, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("provider networking is disabled"))
				expectNoAttachmentNamed(name)
			})
		})

		Describe("Exposure lifecycle", func() {
			createRequest := func(name, externalIPID, computeInstanceID string) *publicv1.ExternalIPAttachmentsCreateRequest {
				return publicv1.ExternalIPAttachmentsCreateRequest_builder{
					Object: publicv1.ExternalIPAttachment_builder{
						Metadata: publicv1.Metadata_builder{Name: name}.Build(),
						Spec: publicv1.ExternalIPAttachmentSpec_builder{
							ExternalIp:      publicv1.ExternalIPLocalReference_builder{Id: externalIPID}.Build(),
							ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{Id: computeInstanceID}.Build(),
						}.Build(),
					}.Build(),
				}.Build()
			}

			expectNoAttachmentNamed := func(name string) {
				response, err := externalIPAttachmentsServer.List(ctx, publicv1.ExternalIPAttachmentsListRequest_builder{
					Filter: proto.String(fmt.Sprintf("this.metadata.name == %q", name)),
				}.Build())
				ExpectWithOffset(1, err).ToNot(HaveOccurred())
				ExpectWithOffset(1, response.GetItems()).To(BeEmpty())
			}

			It("creates, gets, and deletes an exposure attachment", func() {
				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				name := fmt.Sprintf("exposure-lifecycle-%s", uuid.NewString()[:8])

				createResponse, err := externalIPAttachmentsServer.Create(ctx, createRequest(
					name, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(err).ToNot(HaveOccurred())
				attachmentID := createResponse.GetObject().GetId()

				getResponse, err := externalIPAttachmentsServer.Get(ctx,
					publicv1.ExternalIPAttachmentsGetRequest_builder{Id: attachmentID}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetExternalIp().GetId()).To(Equal(externalIP.GetId()))
				Expect(getResponse.GetObject().GetStatus().GetState()).To(Equal(
					publicv1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				))

				_, err = externalIPAttachmentsServer.Delete(ctx,
					publicv1.ExternalIPAttachmentsDeleteRequest_builder{Id: attachmentID}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = externalIPAttachmentsServer.Get(ctx,
					publicv1.ExternalIPAttachmentsGetRequest_builder{Id: attachmentID}.Build())
				Expect(err).To(HaveOccurred())
				expectNoAttachmentNamed(name)

				externalIPResponse, err := externalIPDao.Get().SetId(externalIP.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(externalIPResponse.GetObject().GetStatus().GetAttached()).To(BeFalse())
			})

			It("rejects missing and unready prerequisites without persistence", func() {
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				missingName := fmt.Sprintf("exposure-missing-%s", uuid.NewString()[:8])
				_, err := externalIPAttachmentsServer.Create(ctx, createRequest(
					missingName, "external-ip-does-not-exist", computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("ExternalIP 'external-ip-does-not-exist' does not exist"))
				expectNoAttachmentNamed(missingName)

				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING, false)
				unreadyName := fmt.Sprintf("exposure-unready-%s", uuid.NewString()[:8])
				_, err = externalIPAttachmentsServer.Create(ctx, createRequest(
					unreadyName, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("is not in ALLOCATED state"))
				expectNoAttachmentNamed(unreadyName)
			})

			It("rejects attachment creation when provider networking is disabled", func() {
				externalIP := createExternalIPInState(ctx, externalIPDao, sharedPoolID,
					privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false)
				computeInstance := createComputeInstanceInState(ctx, computeInstanceDao,
					privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				disabledServer, err := NewExternalIPAttachmentsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					SetNetworkingSettings(NetworkingSettings{ProvisioningEnabled: false}).
					Build()
				Expect(err).ToNot(HaveOccurred())
				name := fmt.Sprintf("exposure-disabled-%s", uuid.NewString()[:8])

				_, err = disabledServer.Create(ctx, createRequest(
					name, externalIP.GetId(), computeInstance.GetId(),
				))
				Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("provider networking is disabled"))
				expectNoAttachmentNamed(name)
			})
		})

		Describe("Create through the reference interceptor", func() {
			var create func(externalIP *publicv1.ExternalIPLocalReference,
				computeInstance *publicv1.ComputeInstanceLocalReference) error

			BeforeEach(func() {
				validator, err := references.NewReferenceValidator().SetLogger(logger).Build()
				Expect(err).ToNot(HaveOccurred())
				references.RegisterDAOLookup(validator, "osac.public.v1.ExternalIPLocalReference", externalIPDao)
				references.RegisterDAOLookup(validator, "osac.public.v1.ComputeInstanceLocalReference", computeInstanceDao)
				create = func(externalIP *publicv1.ExternalIPLocalReference,
					computeInstance *publicv1.ComputeInstanceLocalReference) error {
					request := publicv1.ExternalIPAttachmentsCreateRequest_builder{
						Object: publicv1.ExternalIPAttachment_builder{
							Metadata: publicv1.Metadata_builder{
								Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
							}.Build(),
							Spec: publicv1.ExternalIPAttachmentSpec_builder{
								ExternalIp:      externalIP,
								ComputeInstance: computeInstance,
							}.Build(),
						}.Build(),
					}.Build()
					_, callErr := validator.UnaryServer(ctx, request,
						&grpc.UnaryServerInfo{FullMethod: publicv1.ExternalIPAttachments_Create_FullMethodName},
						func(callCtx context.Context, message any) (any, error) {
							return externalIPAttachmentsServer.Create(callCtx,
								message.(*publicv1.ExternalIPAttachmentsCreateRequest))
						})
					return callErr
				}
			})

			createReferences := func() (*privatev1.ExternalIP, *privatev1.ComputeInstance) {
				return createExternalIPInState(ctx, externalIPDao, sharedPoolID,
						privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, false),
					createComputeInstanceInState(ctx, computeInstanceDao,
						privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
			}

			It("names the field of an unknown ComputeInstance given by name", func() {
				eip, _ := createReferences()

				err := create(publicv1.ExternalIPLocalReference_builder{Name: eip.GetMetadata().GetName()}.Build(),
					publicv1.ComputeInstanceLocalReference_builder{Name: "nonexistent-ci"}.Build())

				status := grpcstatus.Convert(err)
				Expect(status.Code()).To(Equal(codes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("reference validation failed"))
				Expect(status.Details()).To(HaveLen(1))
				badRequest, ok := status.Details()[0].(*errdetails.BadRequest)
				Expect(ok).To(BeTrue())
				Expect(badRequest.GetFieldViolations()).To(HaveLen(1))
				violation := badRequest.GetFieldViolations()[0]
				Expect(violation.GetField()).To(Equal("object.spec.compute_instance"))
				Expect(violation.GetDescription()).To(ContainSubstring("nonexistent-ci"))
			})

			It("rejects an unknown ComputeInstance ID", func() {
				eip, _ := createReferences()

				err := create(publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
					publicv1.ComputeInstanceLocalReference_builder{Id: uuid.NewString()}.Build())

				Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("rejects an unknown ExternalIP ID", func() {
				_, ci := createReferences()

				err := create(publicv1.ExternalIPLocalReference_builder{Id: uuid.NewString()}.Build(),
					publicv1.ComputeInstanceLocalReference_builder{Id: ci.GetId()}.Build())

				Expect(grpcstatus.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("rejects a second attachment of the same ExternalIP to the same ComputeInstance", func() {
				eip, ci := createReferences()
				externalIP := publicv1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build()
				computeInstance := publicv1.ComputeInstanceLocalReference_builder{Id: ci.GetId()}.Build()

				Expect(create(externalIP, computeInstance)).To(Succeed())

				err := create(externalIP, computeInstance)
				Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
			})
		})
	})
})
