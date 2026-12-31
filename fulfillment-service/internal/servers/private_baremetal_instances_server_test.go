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
	"context"
	"fmt"
	"strings"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// A real ed25519 public key in OpenSSH authorized_keys format for testing.
const testSSHPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

func bareMetalNetworkPort(name, role string) *privatev1.BareMetalNetworkPortSpec {
	return privatev1.BareMetalNetworkPortSpec_builder{
		Name:  name,
		Role:  role,
		Type:  "Ethernet",
		Speed: "10Gbps",
	}.Build()
}

func bareMetalInstanceTypeReference(id string) *privatev1.BareMetalInstanceTypeReference {
	return privatev1.BareMetalInstanceTypeReference_builder{Id: id, Shared: true}.Build()
}

func bareMetalInstanceTypeFixture(id string, ports ...*privatev1.BareMetalNetworkPortSpec) *privatev1.BareMetalInstanceType {
	return privatev1.BareMetalInstanceType_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:   id,
			Tenant: auth.SharedTenant,
		}.Build(),
		Spec: privatev1.BareMetalInstanceTypeSpec_builder{
			Hardware: privatev1.BareMetalHardwareSpec_builder{
				Cpu:          privatev1.BareMetalCPUSpec_builder{Cores: 4, ThreadsPerCore: 2, Architecture: "amd64"}.Build(),
				NetworkPorts: ports,
			}.Build(),
			HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
				MatchLabels: map[string]string{"resourceClass": id},
			}.Build(),
		}.Build(),
	}.Build()
}

func createTestBareMetalInstanceType(ctx context.Context, id string, ports ...*privatev1.BareMetalNetworkPortSpec) error {
	types, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
	if err != nil {
		return err
	}
	_, err = types.Create().SetObject(bareMetalInstanceTypeFixture(id, ports...)).Do(ctx)
	return err
}

var _ = Describe("Private bare metal instances server", func() {
	BeforeEach(func() {
		types, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = types.Create().SetObject(bareMetalInstanceTypeFixture(
			"default-type",
			bareMetalNetworkPort("data-0", "fabric"),
			bareMetalNetworkPort("data-1", "fabric"),
			bareMetalNetworkPort("mgmt-0", "management"),
			bareMetalNetworkPort("bmc-0", "lifecycle"),
		)).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	})
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateBareMetalInstancesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var (
			server        *PrivateBareMetalInstancesServer
			catalogServer *PrivateBareMetalInstanceCatalogItemsServer
			catalogItemID string
		)

		BeforeEach(func() {
			var err error

			catalogServer, err = NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			server, err = NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			createDiskImageWithLifecycle("default-bmi-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

			// Create a published catalog item for use in tests.
			Expect(seedBareMetalCatalogItemTemplate(ctx, testTenant, "", "test-template", bareMetalInstanceTypeReference("default-type"))).To(Succeed())
			catalogResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Test catalog item",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catalogItemID = catalogResp.GetObject().GetId()

			// Tenant defaults so Creates that omit network_attachments can inject them.
			seedTenantDefaultNetworking(testTenant, "", new("netris"))

			// Create an ExternalIPPool so auto_external_ip_attachment tests can allocate.
			externalIPPoolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("test-pool-%s", uuid.NewString()[:8]),
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Total:     10,
						Available: 10,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		createTemplate := func(id string, params []*privatev1.BareMetalInstanceTemplateParameterDefinition, instanceTypes ...*privatev1.BareMetalInstanceTypeReference) {
			templatesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			var instanceType *privatev1.BareMetalInstanceTypeReference
			if len(instanceTypes) == 0 {
				instanceType = bareMetalInstanceTypeReference("default-type")
			} else {
				instanceType = instanceTypes[0]
			}

			template := privatev1.BareMetalInstanceTemplate_builder{
				Id:          id,
				Title:       "Test Template",
				Description: "Template with parameters",
				Metadata: privatev1.Metadata_builder{
					Name:   id,
					Tenant: testTenant,
				}.Build(),
				Parameters:   params,
				InstanceType: instanceType,
			}.Build()

			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		createCatalogItemWithTemplate := func(templateID string) string {
			catalogResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog with template params",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return catalogResp.GetObject().GetId()
		}

		It("Rejects bare metal instance creation in the system tenant", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "system-bmi",
						Tenant: auth.SystemTenant,
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			Expect(grpcstatus.Convert(err).Message()).To(Equal("objects cannot be placed in the 'system' tenant"))
		})

		Describe("DiskImage validation", func() {
			It("Rejects creation without an effective disk_image", func() {
				catalogResponse, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.BareMetalInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Title:     "Catalog item without a disk image default",
						Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
						Published: true,
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogResponse.GetObject().GetId()}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			})

			It("Rejects an empty disk_image reference", func() {
				templateID := fmt.Sprintf("empty-disk-image-template-%s", uuid.NewString()[:8])
				createTemplate(templateID, nil)

				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
							DiskImage:      &privatev1.DiskImageReference{},
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			})

			It("Rejects a direct template creation without a disk_image", func() {
				templateID := fmt.Sprintf("missing-disk-image-template-%s", uuid.NewString()[:8])
				createTemplate(templateID, nil)

				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			})

			It("Rejects an obsolete disk_image", func() {
				createDiskImageWithLifecycle("obsolete-bmi-disk-image",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, nil)

				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
							DiskImage:      privatev1.DiskImageReference_builder{Id: "obsolete-bmi-disk-image"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("obsolete"))
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			})

			It("Does not disclose a cross-tenant disk_image", func() {
				const otherTenant = "other-tenant"
				createTenant(otherTenant)
				createAvailableDiskImageInTenant("other-tenant-bmi-disk-image", "other-tenant-bmi-disk-image", otherTenant)

				visibility, err := auth.NewVisibility().AddVisibleTenants(testTenant, auth.SharedTenant).Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(testTenant, nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
				restrictedServer, err := NewPrivateBareMetalInstancesServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				response, err := restrictedServer.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
							DiskImage:      privatev1.DiskImageReference_builder{Id: "other-tenant-bmi-disk-image"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
			})

			It("Applies a CatalogItem disk_image default before validation", func() {
				catalogResponse, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.BareMetalInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Title:     "Catalog item with a disk image default",
						Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
						Published: true,
						Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
							DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
								Editable: privatev1.EditableDiskImageReferenceField_builder{
									DefaultValue: privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogResponse.GetObject().GetId()}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal("default-bmi-disk-image"))
			})
		})

		It("Creates object with minimal spec", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetId()).ToNot(BeEmpty())
			Expect(response.GetObject().GetSpec().GetCatalogItem().GetId()).To(Equal(catalogItemID))
		})

		Describe("Secure Boot create resolution", func() {
			createInputs := func(hardwareDeclaration, imageDeclaration *bool) (
				*dao.GenericDAO[*privatev1.BareMetalInstanceType], *privatev1.BareMetalInstanceType,
				*dao.GenericDAO[*privatev1.DiskImage], *privatev1.DiskImage,
			) {
				suffix := uuid.NewString()[:8]
				typeID := "secure-boot-type-" + suffix
				imageID := "secure-boot-image-" + suffix
				types, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).NotTo(HaveOccurred())
				instanceType := bareMetalInstanceTypeFixture(typeID, bareMetalNetworkPort("data-0", "fabric"))
				if hardwareDeclaration != nil {
					instanceType.GetSpec().GetHardware().SetUefiSecureBootSupported(*hardwareDeclaration)
				}
				typeResponse, err := types.Create().SetObject(instanceType).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				images, err := dao.NewGenericDAO[*privatev1.DiskImage]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).NotTo(HaveOccurred())
				image := privatev1.DiskImage_builder{
					Id:       imageID,
					Metadata: privatev1.Metadata_builder{Name: imageID, Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Architecture:             []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
						Lifecycle:                privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
						UefiSecureBootCompatible: imageDeclaration,
					}.Build(),
				}.Build()
				imageResponse, err := images.Create().SetObject(image).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				return types, typeResponse.GetObject(), images, imageResponse.GetObject()
			}

			createCandidate := func(
				name string,
				instanceType *privatev1.BareMetalInstanceType,
				image *privatev1.DiskImage,
				intention privatev1.BareMetalInstanceSecureBootIntention,
				suppliedPolicy *privatev1.BareMetalInstanceSecureBootIntention,
				suppliedDecision *bool,
			) *privatev1.BareMetalInstance {
				metadata := privatev1.Metadata_builder{Name: name}.Build()
				status := privatev1.BareMetalInstanceStatus_builder{
					SecureBootRequested: suppliedDecision,
				}.Build()
				return privatev1.BareMetalInstance_builder{
					Metadata: metadata,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:      privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:     bareMetalInstanceTypeReference(instanceType.GetId()),
						DiskImage:        privatev1.DiskImageReference_builder{Id: image.GetId(), Tenant: auth.SharedTenant}.Build(),
						UserDataSource:   privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						SecureBoot:       intention,
						SecureBootPolicy: suppliedPolicy,
					}.Build(),
					Status: status,
				}.Build()
			}

			DescribeTable("stores canonical intention and server-resolved policy",
				func(intention privatev1.BareMetalInstanceSecureBootIntention,
					hardwareDeclaration, imageDeclaration *bool,
					suppliedPolicy privatev1.BareMetalInstanceSecureBootIntention,
					suppliedDecision bool,
					expectedIntention, expectedPolicy privatev1.BareMetalInstanceSecureBootIntention,
				) {
					_, instanceType, _, image := createInputs(hardwareDeclaration, imageDeclaration)
					name := "secure-boot-bmi-" + uuid.NewString()[:8]
					candidate := createCandidate(name, instanceType, image, intention, &suppliedPolicy, &suppliedDecision)
					response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{Object: candidate}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetObject().GetSpec().GetSecureBoot()).To(Equal(expectedIntention))
					Expect(response.GetObject().GetSpec().HasSecureBootPolicy()).To(BeTrue())
					Expect(response.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(expectedPolicy))
					Expect(response.GetObject().GetStatus().HasSecureBootRequested()).To(BeFalse())
					stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: response.GetObject().GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(stored.GetObject().GetSpec().GetSecureBoot()).To(Equal(expectedIntention))
					Expect(stored.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(expectedPolicy))
					Expect(stored.GetObject().GetStatus().HasSecureBootRequested()).To(BeFalse())
				},
				Entry("omission overwrites a required caller policy", secureBootUnspecified,
					new(true), new(true), secureBootRequired, true, secureBootPreferred, secureBootPreferred),
				Entry("required stores required when both declarations are true", secureBootRequired,
					new(true), new(true), secureBootDisabled, false, secureBootRequired, secureBootRequired),
				Entry("preferred degrades to disabled for unsupported hardware", secureBootPreferred,
					new(false), new(true), secureBootRequired, false, secureBootPreferred, secureBootDisabled),
				Entry("disabled ignores compatible declarations", secureBootDisabled,
					new(true), new(true), secureBootRequired, false, secureBootDisabled, secureBootDisabled),
			)

			It("rolls back a blocked required create", func() {
				_, instanceType, _, image := createInputs(nil, new(false))
				name := "blocked-secure-boot-" + uuid.NewString()[:8]
				candidate := createCandidate(name, instanceType, image, secureBootRequired, nil, nil)
				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{Object: candidate}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(Equal(incompatibleSecureBootDeclarations))

				stored, err := server.List(ctx, privatev1.BareMetalInstancesListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			It("keeps an existing policy stable when declarations change", func() {
				types, instanceType, images, image := createInputs(nil, nil)
				firstCandidate := createCandidate("legacy-secure-boot-"+uuid.NewString()[:8], instanceType, image,
					secureBootPreferred, nil, nil)
				first, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{Object: firstCandidate}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(first.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootDisabled))

				instanceType.GetSpec().GetHardware().SetUefiSecureBootSupported(true)
				typeResponse, err := types.Update().SetObject(instanceType).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				image.GetSpec().SetUefiSecureBootCompatible(true)
				imageResponse, err := images.Update().SetObject(image).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				laterCandidate := createCandidate("updated-secure-boot-"+uuid.NewString()[:8], typeResponse.GetObject(),
					imageResponse.GetObject(), secureBootPreferred, nil, nil)
				later, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{Object: laterCandidate}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(later.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootPreferred))

				storedFirst, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: first.GetObject().GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(storedFirst.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootDisabled))
			})
		})

		Describe("Secure Boot updates", func() {
			createSecureBootInstance := func() *privatev1.BareMetalInstance {
				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "secure-boot-update-" + uuid.NewString()[:8]}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
							InstanceType:   bareMetalInstanceTypeReference("default-type"),
							DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
							SecureBoot:     secureBootPreferred,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootDisabled))
				return response.GetObject()
			}

			DescribeTable("rejects changes to the immutable intention",
				func(masked bool) {
					created := createSecureBootInstance()
					updated := proto.Clone(created).(*privatev1.BareMetalInstance)
					updated.GetSpec().SetSecureBoot(secureBootRequired)
					var mask *fieldmaskpb.FieldMask
					if masked {
						updated = privatev1.BareMetalInstance_builder{
							Id:   created.GetId(),
							Spec: privatev1.BareMetalInstanceSpec_builder{SecureBoot: secureBootRequired}.Build(),
						}.Build()
						mask = &fieldmaskpb.FieldMask{Paths: []string{"spec.secure_boot"}}
					}
					_, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
						Object: updated, UpdateMask: mask,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("secure_boot is immutable"))
				},
				Entry("masked update", true),
				Entry("full replacement", false),
			)

			DescribeTable("rejects changes to the server-owned policy",
				func(masked bool) {
					created := createSecureBootInstance()
					updated := proto.Clone(created).(*privatev1.BareMetalInstance)
					updated.GetSpec().SetSecureBootPolicy(secureBootRequired)
					var mask *fieldmaskpb.FieldMask
					if masked {
						updated = privatev1.BareMetalInstance_builder{
							Id: created.GetId(),
							Spec: privatev1.BareMetalInstanceSpec_builder{
								SecureBootPolicy: new(secureBootRequired),
							}.Build(),
						}.Build()
						mask = &fieldmaskpb.FieldMask{Paths: []string{"spec.secure_boot_policy"}}
					}
					_, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
						Object: updated, UpdateMask: mask,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("secure_boot_policy is immutable"))
				},
				Entry("masked update", true),
				Entry("full replacement", false),
			)

			DescribeTable("rejects explicitly clearing the server-owned policy",
				func(path string) {
					created := createSecureBootInstance()
					_, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
						Object: privatev1.BareMetalInstance_builder{
							Id:   created.GetId(),
							Spec: privatev1.BareMetalInstanceSpec_builder{}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("secure_boot_policy is immutable"))
				},
				Entry("canonical path", "spec.secure_boot_policy"),
			)

			It("restores an omitted policy during full replacement", func() {
				created := createSecureBootInstance()
				updated := proto.Clone(created).(*privatev1.BareMetalInstance)
				updated.GetSpec().ClearSecureBootPolicy()
				updated.GetSpec().SetRunStrategy(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED)

				response, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{Object: updated}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetSecureBoot()).To(Equal(secureBootPreferred))
				Expect(response.GetObject().GetSpec().HasSecureBootPolicy()).To(BeTrue())
				Expect(response.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootDisabled))
			})

			It("rejects updates for instances without a canonical intention", func() {
				created := createSecureBootInstance()
				created.GetSpec().SetSecureBoot(secureBootUnspecified)
				created.GetSpec().ClearSecureBootPolicy()
				stored, err := server.generic.dao.Update().SetObject(created).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetSecureBoot()).To(Equal(secureBootUnspecified))
				Expect(stored.GetObject().GetSpec().HasSecureBootPolicy()).To(BeFalse())

				updated := proto.Clone(stored.GetObject()).(*privatev1.BareMetalInstance)
				updated.GetSpec().SetRunStrategy(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED)
				response, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
					Object: updated,
				}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("secure_boot is immutable"))
			})

			It("preserves policy while provider decisions transition through true, false, and absent", func() {
				created := createSecureBootInstance()
				updateDecision := func(value *bool) *privatev1.BareMetalInstance {
					response, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
						Object: privatev1.BareMetalInstance_builder{
							Id: created.GetId(),
							Status: privatev1.BareMetalInstanceStatus_builder{
								SecureBootRequested: value,
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.secure_boot_requested"}},
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetObject().GetSpec().GetSecureBoot()).To(Equal(secureBootPreferred))
					Expect(response.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(secureBootDisabled))
					return response.GetObject()
				}

				requested := updateDecision(new(true))
				Expect(requested.GetStatus().HasSecureBootRequested()).To(BeTrue())
				Expect(requested.GetStatus().GetSecureBootRequested()).To(BeTrue())
				notRequested := updateDecision(new(false))
				Expect(notRequested.GetStatus().HasSecureBootRequested()).To(BeTrue())
				Expect(notRequested.GetStatus().GetSecureBootRequested()).To(BeFalse())
				unknown := updateDecision(nil)
				Expect(unknown.GetStatus().HasSecureBootRequested()).To(BeFalse())
			})
		})

		It("Creates object with valid SSH key", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("default-type"))
		})

		It("uses the template instance type when the create request omits it", func() {
			templateID := fmt.Sprintf("template-with-type-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("default-type"))
		})

		It("uses the catalog instance type default when the template and request omit it", func() {
			templateID := fmt.Sprintf("template-no-type-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil, nil)
			catalogResponse, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("catalog-%s", uuid.NewString()[:8])}.Build(),
					Title:    "Catalog with instance type default",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						InstanceType: privatev1.BareMetalInstanceTypeReferenceFieldPolicy_builder{
							Editable: privatev1.EditableBareMetalInstanceTypeReferenceField_builder{
								DefaultValue: bareMetalInstanceTypeReference("default-type"),
							}.Build(),
						}.Build(),
					}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogResponse.GetObject().GetId()}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("default-type"))
		})

		It("rejects creation without an effective instance type", func() {
			templateID := fmt.Sprintf("template-without-type-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil, nil)
			catalogItemID := createCatalogItemWithTemplate(templateID)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("instance_type"))
		})

		It("Rejects nonexistent catalog item", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "does-not-exist"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
			Expect(status.Message()).To(ContainSubstring("does-not-exist"))
		})

		It("Resolves shared platform instance type for a tenant BMI", func() {
			// BareMetalInstanceType is always shared; a tenant BMI must be able to reference it.
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Name: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			// Verify the reference was canonicalized with the stored ID.
			Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("default-type"))
		})

		It("Rejects a reference to a missing instance type", func() {
			name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "does-not-exist", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("bare metal instance type"))
			Expect(status.Message()).To(ContainSubstring("does-not-exist"))

			instancesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})

		It("Rejects an instance type reference without a shared tenant selector", func() {
			// BareMetalInstanceType is platform-scoped, so callers must select the shared tenant.
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("select the shared tenant"))
		})

		It("Rejects an instance type reference that sets project", func() {
			// BareMetalInstanceType always lives in the shared tenant; project must be empty.
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Project: "some-project", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("must not set project"))
		})

		It("Catalog item path materializes spec.template from the catalog item's template", func() {
			namedResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "my-named-catalog-item",
					}.Build(),
					Title:     "Named catalog item",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			namedID := namedResp.GetObject().GetId()
			// Catalog item cleanup registered first; DeferCleanup runs LIFO so BMI cleanup
			// (registered below) runs before this, satisfying the deletion guard.
			DeferCleanup(func() {
				_, err := catalogServer.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
					Id: namedID,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Unit tests bypass the gRPC interceptor chain, so name→id resolution does not
			// run here. The reference validator interceptor handles that in production and
			// always back-fills Id before the handler is called. Use the UUID directly.
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: namedID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			bmiID := response.GetObject().GetId()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
					Id: bmiID,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(response.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("test-template"))
		})

		It("Resolves a name-only disk_image reference and persists its canonical id", func() {
			templateID := fmt.Sprintf("disk-image-template-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)
			createAvailableDiskImageInTenant("bmi-disk-image-id", "bmi-disk-image", testTenant)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:      &privatev1.DiskImageReference{Name: "bmi-disk-image"},
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal("bmi-disk-image-id"))
			Expect(response.GetObject().GetSpec().GetDiskImage().GetName()).To(Equal("bmi-disk-image"))
			Expect(response.GetObject().GetSpec().GetDiskImage().GetShared()).To(BeFalse())
		})

		It("Preserves disk_image ID precedence over a name collision", func() {
			templateID := fmt.Sprintf("disk-image-template-%s", uuid.NewString()[:8])
			const diskImageID = "bmi-disk-image-id"
			createTemplate(templateID, nil)
			createAvailableDiskImageInTenant(diskImageID, "bmi-disk-image", testTenant)
			createAvailableDiskImageInTenant("bmi-disk-image-name-collision", diskImageID, testTenant)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: diskImageID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(diskImageID))
			Expect(response.GetObject().GetSpec().GetDiskImage().GetName()).To(Equal("bmi-disk-image"))
		})

		It("Rejects an unknown disk_image reference before creating the BMI", func() {
			templateID := fmt.Sprintf("missing-disk-image-template-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:      &privatev1.DiskImageReference{Name: "missing-bmi-disk-image"},
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		It("Returns a warning for a deprecated disk_image", func() {
			templateID := fmt.Sprintf("deprecated-disk-image-template-%s", uuid.NewString()[:8])
			diskImageID := fmt.Sprintf("deprecated-bmi-disk-image-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)
			createDiskImageWithLifecycle(diskImageID,
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED, nil)

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: diskImageID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetWarnings()).To(HaveLen(1))
			Expect(response.GetWarnings()[0]).To(ContainSubstring("deprecated"))
		})

		It("Rejects unpublished catalog item", func() {
			unpubResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Unpublished item",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
					Published: false,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			unpubID := unpubResp.GetObject().GetId()

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: unpubID}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
			Expect(status.Message()).To(ContainSubstring("not published"))
		})

		It("Rejects create with both catalog_item and template", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						Template:    privatev1.BareMetalInstanceTemplateReference_builder{Id: "some-template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("catalog_item and template are mutually exclusive"))
		})

		It("Creates object with direct template and canonical user data Secret", func() {
			templateID := fmt.Sprintf("direct-tmpl-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("userdata-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_USER_DATA,
				Data: map[string][]byte{userDataSecretDataKey: []byte("#cloud-config")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Name: secret.GetObject().GetMetadata().GetName()}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTemplate().GetId()).To(Equal(templateID))
			Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetObject().GetId()))
			Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetName()).To(Equal(secret.GetObject().GetMetadata().GetName()))
		})

		It("Rejects direct template that does not exist", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "nonexistent-template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		It("Catalog item path materializes spec.template", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			// The catalog item's template reference should be materialized into spec.template.
			Expect(response.GetObject().GetSpec().GetTemplate()).ToNot(BeNil())
			Expect(response.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("test-template"))
		})

		It("Rejects user data exceeding 64 KB at create time", func() {
			bigData := strings.Repeat("x", bareMetalInstanceUserDataMaxBytes+1)
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new(bigData)}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("spec.user_data_source"))
			Expect(status.Message()).To(ContainSubstring("exceeds the maximum"))
		})

		It("Accepts user data at exactly 64 KB", func() {
			exactData := strings.Repeat("x", bareMetalInstanceUserDataMaxBytes)
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new(exactData)}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Accepts a user data Secret as the only authentication method", func() {
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("userdata-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_USER_DATA,
				Data: map[string][]byte{userDataSecretDataKey: []byte("#cloud-config")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: secret.GetObject().GetId()}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("creates with a registered SSH key and persists only its canonical reference", func(explicitNone bool) {
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("bmaas-ssh-key-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			var source *privatev1.UserDataSource
			if explicitNone {
				source = &privatev1.UserDataSource{}
			}
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						SshKey:         privatev1.SecretReference_builder{Name: secret.GetObject().GetMetadata().GetName()}.Build(),
						UserDataSource: source,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(secret.GetObject().GetId()))
			Expect(response.GetObject().GetSpec().GetSshKey().GetName()).To(Equal(secret.GetObject().GetMetadata().GetName()))
			Expect(response.GetObject().GetSpec().GetSshKey().GetProject()).To(BeEmpty())
			Expect(response.GetObject().GetSpec().GetSshKey().GetTenant()).ToNot(Equal("shared"))
			encoded, err := protojson.Marshal(response.GetObject())
			Expect(err).ToNot(HaveOccurred())
			Expect(string(encoded)).NotTo(ContainSubstring(testSSHPublicKey))
			Expect(proto.Equal(response.GetObject().GetSpec().GetUserDataSource(), source)).To(BeTrue())
		},
			Entry("omitted user data", false),
			Entry("explicitly empty user data", true),
		)

		It("fetches Vault-backed registered SSH keys before persistence", func() {
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("bmaas-vault-ssh-key-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
				Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			ctrl := gomock.NewController(GinkgoT())
			store := vault.NewMockSecretStore(ctrl)
			store.EXPECT().Fetch(gomock.Any(), testTenant, "", secret.GetObject().GetMetadata().GetName()).
				Return(map[string][]byte{"public_key": []byte(testSSHPublicKey)}, nil)
			vaultServer, err := NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretStore(store).
				Build()
			Expect(err).ToNot(HaveOccurred())

			response, err := vaultServer.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:   privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						SshKey:      privatev1.SecretReference_builder{Name: secret.GetObject().GetMetadata().GetName()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(secret.GetObject().GetId()))
		})

		It("resolves BMaaS SSH-key references from any tenant project", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			for _, project := range []string{"bmaas-key-project", "unrelated-project"} {
				_, err = projects.Create().SetObject(privatev1.Project_builder{
					Id:       project,
					Metadata: privatev1.Metadata_builder{Name: project, Tenant: testTenant}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			createKey := func(tenant, project, name string) string {
				secret, createErr := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant, Project: project}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				}.Build()).Do(ctx)
				Expect(createErr).ToNot(HaveOccurred())
				return secret.GetObject().GetId()
			}
			rootID := createKey(testTenant, "", "same-name")
			projectID := createKey(testTenant, "bmaas-key-project", "same-name")
			otherID := createKey(testTenant, "unrelated-project", "same-name")
			sharedID := createKey(auth.SharedTenant, "", "same-name")

			bmi := privatev1.BareMetalInstance_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant, Project: "bmaas-key-project"}.Build(),
				Spec:     privatev1.BareMetalInstanceSpec_builder{SshKey: privatev1.SecretReference_builder{Name: "same-name"}.Build()}.Build(),
			}.Build()
			Expect(server.validateAndResolveSshKey(ctx, bmi)).To(Succeed())
			Expect(bmi.GetSpec().GetSshKey().GetId()).To(Equal(rootID), "empty project must select the tenant default project")
			Expect(bmi.GetSpec().GetSshKey().GetProject()).To(BeEmpty())
			Expect(bmi.GetSpec().GetSshKey().GetTenant()).ToNot(Equal("shared"))

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Name: "same-name", Project: "bmaas-key-project"}.Build())
			Expect(server.validateAndResolveSshKey(ctx, bmi)).To(Succeed())
			Expect(bmi.GetSpec().GetSshKey().GetId()).To(Equal(projectID))
			Expect(bmi.GetSpec().GetSshKey().GetProject()).To(Equal("bmaas-key-project"))
			Expect(bmi.GetSpec().GetSshKey().GetTenant()).ToNot(Equal("shared"))

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Name: "same-name", Project: "unrelated-project"}.Build())
			Expect(server.validateAndResolveSshKey(ctx, bmi)).To(Succeed(),
				"an explicit project may differ from the instance project")
			Expect(bmi.GetSpec().GetSshKey().GetId()).To(Equal(otherID))
			Expect(bmi.GetSpec().GetSshKey().GetProject()).To(Equal("unrelated-project"))

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Name: "same-name", Tenant: "shared"}.Build())
			err = server.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(err.Error()).To(ContainSubstring("not found or is not visible"))

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Id: projectID}.Build())
			err = server.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound), "ID without project must only select default-project secrets")

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Id: rootID, Project: "bmaas-key-project"}.Build())
			err = server.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound), "explicit project must only select secrets in that project")

			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Id: sharedID}.Build())
			err = server.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound),
				"a caller-supplied ID must not select secrets outside the instance tenant")

			Expect(sharedID).ToNot(BeEmpty(), "shared secret fixture is created for the rejection paths above")
		})

		It("resolves a BMaaS SSH-key Secret from another project for a root-project instance", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id:       "bmaas-key-root-project",
				Metadata: privatev1.Metadata_builder{Name: "bmaas-key-root-project", Tenant: testTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:    "same-name",
					Tenant:  testTenant,
					Project: "bmaas-key-root-project",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			bmi := privatev1.BareMetalInstance_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Spec:     privatev1.BareMetalInstanceSpec_builder{SshKey: privatev1.SecretReference_builder{Name: "same-name", Project: "bmaas-key-root-project"}.Build()}.Build(),
			}.Build()
			Expect(server.validateAndResolveSshKey(ctx, bmi)).To(Succeed(),
				"the reference project does not have to match the instance project")
			Expect(bmi.GetSpec().GetSshKey().GetId()).To(Equal(secret.GetObject().GetId()))
			Expect(bmi.GetSpec().GetSshKey().GetProject()).To(Equal("bmaas-key-root-project"))
		})

		It("does not disclose an SSH-key Secret from an inaccessible project", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id:       "bmaas-hidden-project",
				Metadata: privatev1.Metadata_builder{Name: "bmaas-hidden-project", Tenant: testTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			createKey := func(project, name string) string {
				secret, createErr := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant, Project: project}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				}.Build()).Do(ctx)
				Expect(createErr).ToNot(HaveOccurred())
				return secret.GetObject().GetId()
			}
			rootID := createKey("", "visible-key")
			hiddenID := createKey("bmaas-hidden-project", "hidden-key")

			// A caller with visibility of the tenant's default project only:
			visibility, err := auth.NewVisibility().AddVisibleTenant(testTenant).Build()
			Expect(err).ToNot(HaveOccurred())
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
			restrictedServer, err := NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Control: default-project keys stay resolvable for the same caller.
			bmi := privatev1.BareMetalInstance_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Spec:     privatev1.BareMetalInstanceSpec_builder{SshKey: privatev1.SecretReference_builder{Name: "visible-key"}.Build()}.Build(),
			}.Build()
			Expect(restrictedServer.validateAndResolveSshKey(ctx, bmi)).To(Succeed())
			Expect(bmi.GetSpec().GetSshKey().GetId()).To(Equal(rootID))

			// By name and project: the scoped lookup applies caller visibility.
			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Name: "hidden-key", Project: "bmaas-hidden-project"}.Build())
			err = restrictedServer.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound),
				"a Secret name from a project the caller cannot see must not resolve")

			// By ID: the direct load applies caller visibility too.
			bmi.GetSpec().SetSshKey(privatev1.SecretReference_builder{Id: hiddenID, Project: "bmaas-hidden-project"}.Build())
			err = restrictedServer.validateAndResolveSshKey(ctx, bmi)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound),
				"a Secret ID from a project the caller cannot see must not resolve")
		})

		DescribeTable("rejects unusable registered SSH keys", func(secretType privatev1.SecretType, data map[string][]byte) {
			secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("bmaas-invalid-ssh-key-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Type: secretType,
				Data: data,
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:   privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						SshKey:      privatev1.SecretReference_builder{Id: secret.GetObject().GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		},
			Entry("wrong type", privatev1.SecretType_SECRET_TYPE_USER_DATA, map[string][]byte{"userdata": []byte("#cloud-config")}),
			Entry("empty public key", privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, nil),
		)

		DescribeTable("rejects create without an authentication method", func(source *privatev1.UserDataSource) {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: source,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(And(
				ContainSubstring("spec.ssh_key"),
				ContainSubstring("spec.user_data_source.inline"),
				ContainSubstring("spec.user_data_source.secret"),
			))
		},
			Entry("omitted user data", nil),
			Entry("explicitly empty user data", &privatev1.UserDataSource{}),
		)

		It("Rejects PATCH that changes catalog_item", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			secondResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Second catalog item",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			secondID := secondResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: object.GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: secondID}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.catalog_item"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("catalog item is immutable"))
		})

		It("Rejects PATCH that changes template", func() {
			templateID := fmt.Sprintf("immut-tmpl-%s", uuid.NewString()[:8])
			createTemplate(templateID, nil)

			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: object.GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "different-template"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("template is immutable"))
		})

		DescribeTable("Rejects updates to a locked catalog instance type",
			func(path string) {
				Expect(createTestBareMetalInstanceType(ctx, "replacement-type", bareMetalNetworkPort("data-0", "fabric"))).To(Succeed())
				catalogResponse, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.BareMetalInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: fmt.Sprintf("locked-%s", uuid.NewString()[:8])}.Build(),
						Title:     "Catalog item with locked type",
						Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
						Published: true,
						Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
							InstanceType: privatev1.BareMetalInstanceTypeReferenceFieldPolicy_builder{
								Locked: bareMetalInstanceTypeReference("default-type"),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("locked-bmi-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogResponse.GetObject().GetId()}.Build(),
							DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				created := createResponse.GetObject()
				Expect(created.GetSpec().GetInstanceType().GetId()).To(Equal("default-type"))

				updated := proto.Clone(created).(*privatev1.BareMetalInstance)
				replacement := bareMetalInstanceTypeReference("replacement-type")
				if path == "spec.instance_type.name" {
					replacement = privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Name: "forged-name", Shared: true}.Build()
				}
				if path == "spec.instance_type.shared" {
					replacement = privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: false}.Build()
				}
				updated.GetSpec().SetInstanceType(replacement)
				var mask *fieldmaskpb.FieldMask
				if path != "" {
					mask = &fieldmaskpb.FieldMask{Paths: []string{path}}
				}
				_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
					Object: updated, UpdateMask: mask,
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("spec.instance_type"))

				stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec().GetInstanceType(), created.GetSpec().GetInstanceType())).To(BeTrue())
			},
			Entry("whole field", "spec.instance_type"),
			Entry("nested id", "spec.instance_type.id"),
			Entry("nested name", "spec.instance_type.name"),
			Entry("nested shared flag", "spec.instance_type.shared"),
			Entry("parent spec", "spec"),
			Entry("full replacement", ""),
		)

		It("Rejects PATCH that changes disk_image", func() {
			createDiskImageWithLifecycle("replacement-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage: privatev1.DiskImageReference_builder{Id: "replacement-disk-image"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.disk_image"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("disk image is immutable"))
		})

		It("Rejects PATCH that changes disk_image metadata", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-baremetal-instance"}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage: privatev1.DiskImageReference_builder{
							Id:   "default-bmi-disk-image",
							Name: "altered-disk-image-name",
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("disk image is immutable"))
		})

		It("Rejects PATCH that changes the registered SSH-key Secret", func() {
			createSecret := func(name string) *privatev1.Secret {
				secret, createErr := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				}.Build()).Do(ctx)
				Expect(createErr).ToNot(HaveOccurred())
				return secret.GetObject()
			}
			original := createSecret("immutable-registered-key")
			replacement := createSecret("replacement-registered-key")

			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-registered-key-immutable"}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:   privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						SshKey:      privatev1.SecretReference_builder{Name: original.GetMetadata().GetName()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						SshKey:      privatev1.SecretReference_builder{Id: replacement.GetId()}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("ssh_key is immutable"))
		})

		It("Rejects PATCH that changes user_data_source.inline", func() {
			userData := "original user data"
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new(userData)}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			newData := "changed user data"
			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: object.GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new(newData)}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.user_data_source"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("user_data_source.inline is immutable"))
		})

		It("Allows PATCH that does not touch immutable fields", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						RunStrategy:    new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: object.GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						RunStrategy: new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.run_strategy"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Allows PATCH with no update mask (full replace) preserving same immutable fields", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "test-template"}.Build(),
						InstanceType:       object.GetSpec().GetInstanceType(),
						DiskImage:          object.GetSpec().GetDiskImage(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: object.GetSpec().GetNetworkAttachments(),
						SecureBoot:         object.GetSpec().GetSecureBoot(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects full replacement that changes disk_image", func() {
			createDiskImageWithLifecycle("replacement-bmi-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-baremetal-instance"}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: object.GetMetadata().GetName()}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    object.GetSpec().GetCatalogItem(),
						Template:       object.GetSpec().GetTemplate(),
						InstanceType:   object.GetSpec().GetInstanceType(),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "replacement-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						SecureBoot:     object.GetSpec().GetSecureBoot(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("disk image is immutable"))
		})

		It("Signals object", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Signal(ctx, privatev1.BareMetalInstancesSignalRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Creates object with valid template_parameters", func() {
			diskDefault, err := anypb.New(wrapperspb.String("single"))
			Expect(err).ToNot(HaveOccurred())
			createTemplate("tp-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
				{Name: "disk_layout", Required: false, Type: "type.googleapis.com/google.protobuf.StringValue", Default: diskDefault},
			})
			catID := createCatalogItemWithTemplate("tp-template")

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTemplateParameters()).To(HaveKey("os_version"))
			Expect(response.GetObject().GetSpec().GetTemplateParameters()).To(HaveKey("disk_layout"))
		})

		It("Applies default values for optional template parameters", func() {
			diskDefault, err := anypb.New(wrapperspb.String("single"))
			Expect(err).ToNot(HaveOccurred())
			createTemplate("defaults-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
				{Name: "disk_layout", Required: false, Type: "type.googleapis.com/google.protobuf.StringValue", Default: diskDefault},
			})
			catID := createCatalogItemWithTemplate("defaults-template")

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			params := response.GetObject().GetSpec().GetTemplateParameters()
			Expect(params).To(HaveKey("disk_layout"))
			var diskValue wrapperspb.StringValue
			Expect(params["disk_layout"].UnmarshalTo(&diskValue)).To(Succeed())
			Expect(diskValue.GetValue()).To(Equal("single"))
		})

		It("Rejects unknown template parameter", func() {
			createTemplate("unknown-param-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})
			catID := createCatalogItemWithTemplate("unknown-param-template")

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())
			unknownParam, err := anypb.New(wrapperspb.String("bogus"))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"os_version": osParam,
							"bogus":      unknownParam,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("bogus"))
			Expect(status.Message()).To(ContainSubstring("doesn't exist"))
		})

		It("Rejects missing required template parameter", func() {
			createTemplate("required-param-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})
			catID := createCatalogItemWithTemplate("required-param-template")

			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("os_version"))
			Expect(status.Message()).To(ContainSubstring("mandatory"))
		})

		It("Rejects wrong template parameter type", func() {
			createTemplate("wrong-type-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})
			catID := createCatalogItemWithTemplate("wrong-type-template")

			wrongType, err := anypb.New(wrapperspb.Int32(42))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": wrongType},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("type"))
		})

		It("Rejects PATCH that changes template_parameters", func() {
			createTemplate("immutable-tp-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})
			catID := createCatalogItemWithTemplate("immutable-tp-template")

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			newOsParam, err := anypb.New(wrapperspb.String("rhel10"))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": newOsParam},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template_parameters"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("template parameters are immutable"))
		})

		It("Allows PATCH that does not touch template_parameters", func() {
			createTemplate("mutable-fields-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})
			catID := createCatalogItemWithTemplate("mutable-fields-template")

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
						RunStrategy:        new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						RunStrategy: new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.run_strategy"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Creates object with fields and template_parameters", func() {
			createTemplate("combo-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})

			comboCatResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog with both constraints",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "combo-template"}.Build(),
					Published: true,
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
							Locked: privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						}.Build(),
					}.Build(),
					TemplateParameters: map[string]*privatev1.TemplateParameterPolicy{
						"os_version": privatev1.TemplateParameterPolicy_builder{Editable: &privatev1.EditableTemplateParameter{}}.Build(),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			comboCatID := comboCatResp.GetObject().GetId()

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: comboCatID}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTemplateParameters()).To(HaveKey("os_version"))
		})

		It("Rejects user value for non-editable field_definition alongside template_parameters", func() {
			createTemplate("override-combo-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})

			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Override + template params",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "override-combo-template"}.Build(),
					Published: true,
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
							Locked: privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						}.Build(),
					}.Build(), TemplateParameters: map[string]*privatev1.TemplateParameterPolicy{"os_version": privatev1.TemplateParameterPolicy_builder{Editable: &privatev1.EditableTemplateParameter{}}.Build()},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catID := catResp.GetObject().GetId()

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						DiskImage:          privatev1.DiskImageReference_builder{Id: "user-disk-image"}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("not editable"))
		})

		It("Accepts editable field policy alongside template_parameters", func() {
			createTemplate("editable-combo-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{

				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})

			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Editable + template params",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "editable-combo-template"}.Build(),
					Published: true,
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
							Locked: privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						}.Build(),
					}.Build(),
					TemplateParameters: map[string]*privatev1.TemplateParameterPolicy{
						"os_version": privatev1.TemplateParameterPolicy_builder{Editable: &privatev1.EditableTemplateParameter{}}.Build(),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catID := catResp.GetObject().GetId()

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTemplateParameters()).To(HaveKey("os_version"))
		})

		It("Rejects missing required field_definition even with valid template_parameters", func() {
			createTemplate("fd-fail-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})

			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "FD fail + valid TP",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "fd-fail-template"}.Build(),
					Published: true,
					Fields:    privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{Editable: privatev1.EditableDiskImageReferenceField_builder{}.Build()}.Build()}.Build(), TemplateParameters: map[string]*privatev1.TemplateParameterPolicy{"os_version": privatev1.TemplateParameterPolicy_builder{Editable: &privatev1.EditableTemplateParameter{}}.Build()},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catID := catResp.GetObject().GetId()

			osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("at least one authentication method"))
		})

		It("Rejects missing required template_parameter even with valid fields", func() {
			createTemplate("tp-fail-template", []*privatev1.BareMetalInstanceTemplateParameterDefinition{
				{Name: "os_version", Required: true, Type: "type.googleapis.com/google.protobuf.StringValue"},
			})

			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Valid FD + TP fail",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "tp-fail-template"}.Build(),
					Published: true,
					Fields:    privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{Locked: privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build()}.Build()}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catID := catResp.GetObject().GetId()

			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						TemplateParameters: map[string]*anypb.Any{},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("os_version"))
		})

		It("Creates object with auto_external_ip_attachment and persists it", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())

			getResponse, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
				Id: response.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
		})

		It("skips automatic ExternalIPs when provider networking is disabled", func() {
			server.settings.ProvisioningEnabled = false

			pools, err := server.externalIPPoolDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pools.GetItems()).To(HaveLen(1))
			poolID := pools.GetItems()[0].GetId()

			createWithoutExternalIP := func(name string) {
				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
							CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
							UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
							AutoExternalIpAttachment: proto.Bool(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())

				bmiID := response.GetObject().GetId()
				eips, err := server.externalIPDao.List().
					SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, bmiID)).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(eips.GetItems()).To(BeEmpty())
			}

			poolResponse, err := server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			available := poolResponse.GetObject().GetStatus().GetAvailable()
			allocated := poolResponse.GetObject().GetStatus().GetAllocated()

			createWithoutExternalIP(fmt.Sprintf("disabled-auto-eip-%s", uuid.NewString()[:8]))
			poolResponse, err = server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(available))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(allocated))

			// A non-READY pool cannot prevent the workload from being created.
			pool := poolResponse.GetObject()
			pool.GetStatus().SetState(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING)
			_, err = server.externalIPPoolDao.Update().SetObject(pool).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			createWithoutExternalIP(fmt.Sprintf("disabled-auto-eip-%s", uuid.NewString()[:8]))
			poolResponse, err = server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(available))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(allocated))

			// With no pool at all, disabled networking still permits BMI creation.
			_, err = server.externalIPPoolDao.Delete().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			createWithoutExternalIP(fmt.Sprintf("disabled-auto-eip-%s", uuid.NewString()[:8]))
			pools, err = server.externalIPPoolDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pools.GetItems()).To(BeEmpty())
		})

		It("auto_external_ip_attachment leaves attachment creation to the ready BareMetalInstance reconciler", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			bmiID := response.GetObject().GetId()

			eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())

			eipList, err := eipDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['osac.openshift.io/auto-created-for'] == '%s'", bmiID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			Expect(eipList.GetItems()[0].GetMetadata().GetName()).To(Equal(automaticExternalIPPrefix + bmiID))
			Expect(eipList.GetItems()[0].GetMetadata().GetLabels()[autoCreatedLabel]).To(Equal("true"))
			Expect(eipList.GetItems()[0].GetMetadata().GetLabels()[autoCreatedForLabel]).To(Equal(bmiID))
			Expect(eipList.GetItems()[0].GetMetadata().GetLabels()[autoCreatedKindLabel]).To(Equal("bare_metal_instance"))
			Expect(eipList.GetItems()[0].GetMetadata().GetAnnotations()[ownerReferenceAnnotation]).To(Equal(bmiID))
			Expect(eipList.GetItems()[0].GetMetadata().GetAnnotations()[tenantAnnotation]).To(Equal(testTenant))

			attDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())

			attList, err := attDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['osac.openshift.io/auto-created-for'] == '%s'", bmiID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(attList.GetItems()).To(BeEmpty())

		})

		It("leaves automatic attachment creation to the ready BareMetalInstance reconciler and cleans up an unattached ExternalIP", func() {
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "baremetal-auto-ip-actor", Tenant: testTenant}),
				"serviceaccount",
			)
			response, err := server.Create(actorContext, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("deferred-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			bmiID := response.GetObject().GetId()

			eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			filter := fmt.Sprintf("this.metadata.labels['osac.openshift.io/auto-created-for'] == '%s'", bmiID)
			eipList, err := eipDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			Expect(eipList.GetItems()[0].GetMetadata().GetLabels()[autoCreatedKindLabel]).To(Equal("bare_metal_instance"))
			Expect(eipList.GetItems()[0].GetSpec().GetPool().GetTenant()).To(Equal(auth.SharedTenant))
			Expect(eipList.GetItems()[0].GetMetadata().GetAnnotations()[ownerReferenceAnnotation]).To(Equal(bmiID))
			Expect(eipList.GetItems()[0].GetMetadata().GetAnnotations()["osac.openshift.io/tenant"]).To(Equal(testTenant))
			eip := eipList.GetItems()[0]
			eipActors := queryChangeActors(ctx, "external_ips", "INSERT", eip.GetId())
			Expect(eipActors).To(HaveLen(1))
			Expect(eipActors[0]).To(MatchJSON(
				`{"service_account":{"name":"baremetal-auto-ip-actor","tenant":"test-tenant"}}`,
			))
			poolActors := queryChangeActors(ctx, "external_ip_pools", "UPDATE", eip.GetSpec().GetPool().GetId())
			Expect(poolActors).To(HaveLen(1))
			Expect(poolActors[0]).To(MatchJSON(
				`{"service_account":{"name":"baremetal-auto-ip-actor","tenant":"test-tenant"}}`,
			))

			eiaDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			eiaList, err := eiaDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())

			_, err = server.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
			Expect(err).ToNot(HaveOccurred())
			eipList, err = eipDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(BeEmpty())
		})

		It("attributes automatic attachment cleanup to the BareMetalInstance delete actor", func() {
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "baremetal-eip-cleanup-actor", Tenant: testTenant}),
				"serviceaccount",
			)
			response, err := server.Create(actorContext, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("cleanup-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			bmiID := response.GetObject().GetId()

			eips, err := server.externalIPDao.List().SetFilter(fmt.Sprintf(
				"this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, bmiID,
			)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(HaveLen(1))
			eip := eips.GetItems()[0]

			attachment, err := server.externalIPAttachmentDao.Create().SetObject(privatev1.ExternalIPAttachment_builder{
				Metadata: privatev1.Metadata_builder{
					Name:    fmt.Sprintf("cleanup-%s", uuid.NewString()[:8]),
					Tenant:  testTenant,
					Creator: systemCreator,
					Labels: map[string]string{
						autoCreatedLabel:     "true",
						autoCreatedForLabel:  bmiID,
						autoCreatedKindLabel: "bare_metal_instance",
					},
					Annotations: map[string]string{
						ownerReferenceAnnotation: bmiID,
						tenantAnnotation:         testTenant,
					},
				}.Build(),
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:        privatev1.ExternalIPLocalReference_builder{Id: eip.GetId()}.Build(),
					BaremetalInstance: privatev1.BareMetalInstanceLocalReference_builder{Id: bmiID}.Build(),
				}.Build(),
				Status: privatev1.ExternalIPAttachmentStatus_builder{
					State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(actorContext, privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
			Expect(err).ToNot(HaveOccurred())
			expectedActor := `{"service_account":{"name":"baremetal-eip-cleanup-actor","tenant":"test-tenant"}}`
			attachmentActors := queryChangeActors(ctx, "external_ip_attachments", "UPDATE", attachment.GetObject().GetId())
			Expect(attachmentActors).ToNot(BeEmpty())
			for _, actor := range attachmentActors {
				Expect(actor).To(MatchJSON(expectedActor))
			}
			externalIPActors := queryChangeActors(ctx, "external_ips", "UPDATE", eip.GetId())
			Expect(externalIPActors).ToNot(BeEmpty())
			for _, actor := range externalIPActors {
				Expect(actor).To(MatchJSON(expectedActor))
			}
		})

		It("Rejects PATCH that changes auto_external_ip_attachment", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-baremetal-instance",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:                privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:              privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource:           privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			eipList, err := eipDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))

			attDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			attList, err := attDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			// Attachment creation is deferred until the BareMetalInstance is Ready.
			Expect(attList.GetItems()).To(BeEmpty())

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			poolList, err := poolDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolList.GetItems()).To(HaveLen(1))
			poolBefore := proto.Clone(poolList.GetItems()[0]).(*privatev1.ExternalIPPool)

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: object.GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						AutoExternalIpAttachment: proto.Bool(false),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.auto_external_ip_attachment"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("auto_external_ip_attachment is immutable"))

			// The rejected update must not clean up the auto-created resources or change pool capacity.
			eipList, err = eipDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			attList, err = attDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(attList.GetItems()).To(BeEmpty())
			poolList, err = poolDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolList.GetItems()).To(HaveLen(1))
			Expect(proto.Equal(poolList.GetItems()[0], poolBefore)).To(BeTrue())

			getResponse, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
		})

		It("returns the deleting object on a repeated delete", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						Finalizers: []string{"test/hold"},
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			first, err := server.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject()).ToNot(BeNil())
			Expect(first.GetObject().GetId()).To(Equal(id))
			Expect(first.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			before, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())

			second, err := server.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(second.GetObject()).ToNot(BeNil())
			Expect(second.GetObject().GetId()).To(Equal(id))
			Expect(second.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(proto.Equal(first.GetObject(), second.GetObject())).To(BeTrue())

			after, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
		})

		It("Rejects catalog item that does not reference a template", func() {
			_, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "No template item",
					Published: true,
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("template"))
		})
	})

	Describe("Network attachment server validation", func() {
		var (
			server        *PrivateBareMetalInstancesServer
			catalogServer *PrivateBareMetalInstanceCatalogItemsServer
			catIDWithType string
			catIDNoType   string
			subnetID1     string
			subnetID2     string
			subnetName1   string
		)

		boolPtr := func(v bool) *bool { return &v }
		strPtr := func(v string) *string { return &v }

		BeforeEach(func() {
			var err error

			catalogServer, err = NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			server, err = NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createDiskImageWithLifecycle("default-bmi-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

			Expect(createTestBareMetalInstanceType(ctx, "test-instance-type",
				bareMetalNetworkPort("data-0", "fabric"),
				bareMetalNetworkPort("data-1", "fabric"),
				bareMetalNetworkPort("mgmt-0", "management"),
				bareMetalNetworkPort("storage-0", "storage"),
				bareMetalNetworkPort("bmc-0", "lifecycle"),
			)).To(Succeed())

			// Create a template with an instance type.
			templatesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:           "template-with-type",
				Title:        "Template with instance type",
				InstanceType: bareMetalInstanceTypeReference("test-instance-type"),
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a template without an instance type.
			_, err = templatesDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:    "template-no-type",
				Title: "Template without instance type",
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create subnets with a full NC → VN → Subnet chain so that both the
			// check_bmi_subnet_refs DB trigger and the fabric-manager validation are satisfied.
			ncDao, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			fm := "test-fabric"
			_, err = ncDao.Create().SetObject(privatev1.NetworkClass_builder{
				FabricManager: fm,
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
				}.Build(),
				Status: privatev1.NetworkClassStatus_builder{
					State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			vnResp, err := vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Labels: map[string]string{
						"osac.openshift.io/default": "true",
					},
				}.Build(),
				Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			groups, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			for _, id := range []string{"sg-1", "sg-2"} {
				labels := map[string]string{}
				if id == "sg-1" {
					labels["osac.openshift.io/default"] = "true"
				}
				_, err = groups.Create().SetObject(privatev1.SecurityGroup_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Name: id, Tenant: testTenant, Labels: labels}.Build(),
					Spec:     privatev1.SecurityGroupSpec_builder{VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnResp.GetObject().GetId()}.Build()}.Build(),
					Status: privatev1.SecurityGroupStatus_builder{
						State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}
			subnetDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			for i, idPtr := range []*string{&subnetID1, &subnetID2} {
				cidr := fmt.Sprintf("10.0.%d.0/24", i+1)
				labels := map[string]string{}
				if i == 0 {
					labels["osac.openshift.io/default"] = "true"
				}
				resp, createErr := subnetDao.Create().SetObject(privatev1.Subnet_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
						Name:   fmt.Sprintf("test-subnet-%d-%s", i+1, uuid.NewString()[:8]),
						Labels: labels,
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						Ipv4Cidr:       &cidr,
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnResp.GetObject().GetId()}.Build(),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build()).Do(ctx)
				Expect(createErr).ToNot(HaveOccurred())
				*idPtr = resp.GetObject().GetId()
				if i == 0 {
					subnetName1 = resp.GetObject().GetMetadata().GetName()
				}
			}

			// Create catalog items referencing the templates.
			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog with HT",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "template-with-type"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catIDWithType = catResp.GetObject().GetId()

			catResp2, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog no HT",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "template-no-type"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catIDNoType = catResp2.GetObject().GetId()
		})

		It("Accepts single attachment without interface and normalizes primary", func() {
			resp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := resp.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
			Expect(attachments[0].HasPrimary()).To(BeTrue())
			Expect(attachments[0].GetPrimary()).To(BeTrue())
		})

		It("resolves a name-only reference to the tenant default Subnet from another project", func() {
			seedTenantProject(testTenant, "other-project")
			resp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						Project: "other-project",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Name: subnetName1}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := resp.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(subnetID1))
		})

		It("Accepts single attachment with valid interface and primary true", func() {
			resp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := resp.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetPrimary()).To(BeTrue())
		})

		It("Rejects multiple attachments", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
							}.Build(),
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID2}.Build(),
								Interface: strPtr("data-1"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("at most one network attachment"))
		})

		DescribeTable("Rejects a Subnet of a VirtualNetwork with interface role secondary",
			func(securityGroups ...string) {
				vn := seedSecondaryVirtualNetwork(testTenant, "10.200.0.0/16",
					privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY)
				subnet := seedSubnet(vn, "oob", "10.200.5.0/24", privatev1.SubnetState_SUBNET_STATE_READY, nil)
				attachment := privatev1.BareMetalNetworkAttachment_builder{
					Subnet:    privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
					Interface: strPtr("data-0"),
				}.Build()
				for _, id := range securityGroups {
					attachment.SetSecurityGroups(append(attachment.GetSecurityGroups(),
						privatev1.SecurityGroupLocalReference_builder{Id: id}.Build()))
				}
				_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-secondary-role"}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
							CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
							UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
							NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{attachment},
						}.Build(),
					}.Build(),
				}.Build())
				expectStatus(err, grpccodes.InvalidArgument, "Subnet "+subnet.GetId()+
					" belongs to a VirtualNetwork with interface role secondary; "+
					"only ComputeInstance secondary interfaces can use it")
			},
			Entry("with SecurityGroups", "sg-1"),
			Entry("without SecurityGroups"),
		)

		It("Rejects single attachment with primary false", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(false),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("primary"))
		})

		DescribeTable("Rejects tenant interfaces that are not fabric ports", func(iface string) {
			name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr(iface),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(iface))

			instancesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		},
			Entry("management port", "mgmt-0"),
			Entry("storage port", "storage-0"),
			Entry("lifecycle port", "bmc-0"),
			Entry("unknown port", "nonexistent-port"),
		)

		DescribeTable("Rejects selected fabric interfaces that are not DNS labels", func(iface string, useDefault bool) {
			instanceTypeID := fmt.Sprintf("invalid-name-type-%s", uuid.NewString()[:8])
			Expect(createTestBareMetalInstanceType(ctx, instanceTypeID,
				bareMetalNetworkPort(iface, "fabric"),
			)).To(Succeed())

			name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
			interfaceRef := strPtr(iface)
			if useDefault {
				interfaceRef = nil
			}
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDNoType}.Build(),
						InstanceType:   bareMetalInstanceTypeReference(instanceTypeID),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: interfaceRef,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(err).To(HaveOccurred())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(iface))
			Expect(err.Error()).To(ContainSubstring("valid DNS label"))

			instancesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		},
			Entry("uppercase character", "Data-0", false),
			Entry("underscore", "data_0", false),
			Entry("leading hyphen", "-data-0", false),
			Entry("trailing hyphen", "data-0-", false),
			Entry("more than 63 characters", strings.Repeat("a", 64), false),
			Entry("invalid default interface", "Data-0", true),
		)

		It("validates interfaces against a user-selected instance type when the template has no default", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDNoType}.Build(),
						InstanceType:   bareMetalInstanceTypeReference("default-type"),
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("any-interface-name"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("any-interface-name"))
			Expect(status.Message()).To(ContainSubstring("instance type"))
		})

		It("Still rejects multiple attachments when the template has no type default", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDNoType}.Build(),
						InstanceType:   bareMetalInstanceTypeReference("default-type"),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("nic-0"),
								Primary:   boolPtr(true),
							}.Build(),
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID2}.Build(),
								Interface: strPtr("nic-0"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("at most one network attachment"))
		})

		It("Accepts no network attachments", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects update that changes only security_groups", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "baremetal-instance-1",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface:      strPtr("data-0"),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			updateResponse, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface:      strPtr("data-0"),
								Primary:        boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build(), privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(updateResponse).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(subnetID1))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))
		})

		It("Accepts an identical network attachment update", func() {
			created, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "baremetal-instance-1"}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			// Create normalizes omitted primary to true; include it so the update is identical.
			updated, err := server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := updated.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))
		})

		It("Accepts update that does not touch network_attachments", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "baremetal-instance-1",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: "baremetal-instance-1",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						RunStrategy: privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED.Enum(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.run_strategy"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects update that changes array size", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(), Interface: strPtr("data-0"), Primary: boolPtr(true)}.Build(),
							privatev1.BareMetalNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID2}.Build(), Interface: strPtr("data-1")}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Or(
				ContainSubstring("cannot change number of network attachments"),
				ContainSubstring("at most one network attachment"),
			))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetSpec(), createResp.GetObject().GetSpec())).To(BeTrue())
		})

		It("Rejects update that changes subnet", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: "different-subnet"}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("subnet is immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetSpec(), createResp.GetObject().GetSpec())).To(BeTrue())
		})

		It("Rejects update that changes interface", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-1"),
								Primary:   boolPtr(true),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("interface is immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetSpec(), createResp.GetObject().GetSpec())).To(BeTrue())
		})

		It("Rejects update that changes primary", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(false),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("primary is immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetSpec(), createResp.GetObject().GetSpec())).To(BeTrue())
		})

		It("Rejects update that removes security_groups", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface:      strPtr("data-0"),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))
		})

		It("Rejects update that replaces a security_group", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface:      strPtr("data-0"),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface:      strPtr("data-0"),
								Primary:        boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))
		})

		It("Rejects update that reorders equivalent security_groups", func() {
			createResp, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build(),
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResp.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Spec: privatev1.BareMetalInstanceSpec_builder{
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID1}.Build(),
								Interface: strPtr("data-0"),
								Primary:   boolPtr(true),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-1"}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network_attachments"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
			stored, err := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(2))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal("sg-1"))
			Expect(attachments[0].GetSecurityGroups()[1].GetId()).To(Equal("sg-2"))
		})
	})

	Describe("Network attachment primary validation", func() {
		var validator protovalidate.Validator

		BeforeEach(func() {
			var err error
			validator, err = protovalidate.New()
			Expect(err).ToNot(HaveOccurred())
		})

		boolPtr := func(v bool) *bool { return &v }

		It("Accepts no network attachments", func() {
			spec := privatev1.BareMetalInstanceSpec_builder{
				CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "some-catalog-item"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
			}.Build()
			err := validator.Validate(spec)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Accepts single attachment without primary", func() {
			spec := privatev1.BareMetalInstanceSpec_builder{
				CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "some-catalog-item"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
					}.Build(),
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Accepts single attachment with primary true", func() {
			spec := privatev1.BareMetalInstanceSpec_builder{
				CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "some-catalog-item"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet:  privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
						Primary: boolPtr(true),
					}.Build(),
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects multiple attachments via proto CEL", func() {
			spec := privatev1.BareMetalInstanceSpec_builder{
				CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "some-catalog-item"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet:  privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
						Primary: boolPtr(true),
					}.Build(),
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-2"}.Build(),
					}.Build(),
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("at most one network attachment"))
		})

		It("Rejects three attachments via proto CEL", func() {
			spec := privatev1.BareMetalInstanceSpec_builder{
				CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "some-catalog-item"}.Build(),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
					}.Build(),
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-2"}.Build(),
					}.Build(),
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-3"}.Build(),
					}.Build(),
				},
			}.Build()
			err := validator.Validate(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("at most one network attachment"))
		})
	})

	Describe("Fabric manager validation for network_attachments", func() {
		var (
			server          *PrivateBareMetalInstancesServer
			catalogServer   *PrivateBareMetalInstanceCatalogItemsServer
			networkClassDao *dao.GenericDAO[*privatev1.NetworkClass]
			vnDao           *dao.GenericDAO[*privatev1.VirtualNetwork]
			subnetDao       *dao.GenericDAO[*privatev1.Subnet]
			catID           string
		)

		BeforeEach(func() {
			var err error

			server, err = NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createDiskImageWithLifecycle("default-bmi-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

			catalogServer, err = NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			networkClassDao, err = dao.NewGenericDAO[*privatev1.NetworkClass]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			vnDao, err = dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			subnetDao, err = dao.NewGenericDAO[*privatev1.Subnet]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// The template supplies an instance type; this case focuses on the fabric_manager check.
			templatesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:           "template-instance-type-fabric-manager-test",
				Title:        "Template with instance type",
				InstanceType: bareMetalInstanceTypeReference("default-type"),
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog for fabric manager validation",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "template-instance-type-fabric-manager-test"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catID = catResp.GetObject().GetId()
		})

		// createSubnet creates a NetworkClass with the given managers, a VirtualNetwork referencing
		// it, a Subnet referencing that VirtualNetwork, and a READY SecurityGroup on that VN.
		createSubnet := func(fabricManager string, k8sManager *string) (subnetID, sgID string) {
			_, err := networkClassDao.Create().SetObject(
				privatev1.NetworkClass_builder{
					FabricManager: fabricManager,
					K8SManager:    k8sManager,
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
						Name:   uuid.NewString(),
					}.Build(),
					Status: privatev1.NetworkClassStatus_builder{
						State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			vnResp, err := vnDao.Create().SetObject(
				privatev1.VirtualNetwork_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
						Name:   uuid.NewString(),
					}.Build(),
					Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			subnetResp, err := subnetDao.Create().SetObject(
				privatev1.Subnet_builder{
					Status: privatev1.SubnetStatus_builder{State: privatev1.SubnetState_SUBNET_STATE_READY, Hub: "network-hub-a"}.Build(),
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
						Name:   uuid.NewString(),
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnResp.GetObject().GetId()}.Build(),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			sgDao, sgErr := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(sgErr).ToNot(HaveOccurred())
			sgResp, sgErr := sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   uuid.NewString(),
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnResp.GetObject().GetId()}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(sgErr).ToNot(HaveOccurred())

			return subnetResp.GetObject().GetId(), sgResp.GetObject().GetId()
		}

		It("allows Create when the attachment's NetworkClass has a fabric_manager", func() {
			subnetID, sgID := createSubnet("netris", nil)
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: sgID}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects Create when a security group is assigned to a different Hub than its subnet", func() {
			subnetID, _ := createSubnet("netris", nil)
			subnet, err := subnetDao.Get().SetId(subnetID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			groupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			group, err := groupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant, Name: "hub-compat-sg"}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: subnet.GetObject().GetSpec().GetVirtualNetwork(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, Hub: "network-hub-b"}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			name := fmt.Sprintf("hub-compat-%s", uuid.NewString()[:8])
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: group.GetObject().GetId()}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("different Hub than the canonical networking Hub"))
			Expect(err.Error()).ToNot(ContainSubstring("network-hub-a"))
			Expect(err.Error()).ToNot(ContainSubstring("network-hub-b"))

			instancesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})

		DescribeTable("validates resolved attachment dependencies", func(subnetReady, groupReady, sameNetwork bool, code grpccodes.Code, message string) {
			subnetID, _ := createSubnet("netris", nil)
			subnet, err := subnetDao.Get().SetId(subnetID).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			networkID := subnet.GetObject().GetSpec().GetVirtualNetwork().GetId()
			if !subnetReady {
				subnet.GetObject().GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_PENDING)
				_, err = subnetDao.Update().SetObject(subnet.GetObject()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
			}
			if !sameNetwork {
				network, err := vnDao.Get().SetId(networkID).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				other, err := vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
					Metadata: privatev1.Metadata_builder{Name: "other-network", Tenant: testTenant}.Build(),
					Spec:     network.GetObject().GetSpec(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				networkID = other.GetObject().GetId()
			}
			state := privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY
			if !groupReady {
				state = privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING
			}
			groups, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).NotTo(HaveOccurred())
			group, err := groups.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Spec:     privatev1.SecurityGroupSpec_builder{VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: networkID}.Build()}.Build(),
				Status:   privatev1.SecurityGroupStatus_builder{State: state}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "dependency-validation"}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{privatev1.BareMetalNetworkAttachment_builder{
							Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: group.GetObject().GetId()}.Build()},
						}.Build()},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(code))
			Expect(err.Error()).To(ContainSubstring(message))
		},
			Entry("pending subnet", false, true, true, grpccodes.FailedPrecondition, "subnet"),
			Entry("pending security group", true, false, true, grpccodes.FailedPrecondition, "security group"),
			Entry("security group from another network", true, true, false, grpccodes.InvalidArgument, "different virtual network"),
		)

		It("allows Create with no network_attachments regardless of fabric manager availability", func() {
			seedTenantDefaultNetworking(testTenant, "", new("netris"))
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catID}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Default network_attachments population", func() {
		var (
			server          *PrivateBareMetalInstancesServer
			catalogServer   *PrivateBareMetalInstanceCatalogItemsServer
			catIDWithType   string
			catIDNoType     string
			defaultSubnet   *privatev1.Subnet
			defaultSG       *privatev1.SecurityGroup
			customSubnetID  string
			otherSubnetID   string
			customSGID      string
			otherSubnetSGID string
		)

		BeforeEach(func() {
			var err error

			catalogServer, err = NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			server, err = NewPrivateBareMetalInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createDiskImageWithLifecycle("default-bmi-disk-image",
				privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

			Expect(createTestBareMetalInstanceType(ctx, "default-test-instance-type",
				bareMetalNetworkPort("data-0", "fabric"),
				bareMetalNetworkPort("data-1", "fabric"),
				bareMetalNetworkPort("mgmt-0", "management"),
				bareMetalNetworkPort("bmc-0", "lifecycle"),
			)).To(Succeed())

			// Create templates.
			templatesDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:           "default-template-with-type",
				Title:        "Template with instance type",
				InstanceType: bareMetalInstanceTypeReference("default-test-instance-type"),
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = templatesDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:    "default-template-no-type",
				Title: "Template without instance type",
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create catalog items.
			catResp, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog with HT for defaults",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "default-template-with-type"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catIDWithType = catResp.GetObject().GetId()

			catResp2, err := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog no HT for defaults",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "default-template-no-type"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catIDNoType = catResp2.GetObject().GetId()

			subnetID, sgID, vnID := seedTenantDefaultNetworking(testTenant, "", new("netris"))
			subnetDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			subnetResp, err := subnetDao.Get().SetId(subnetID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			defaultSubnet = subnetResp.GetObject()

			sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			sgResp, err := sgDao.Get().SetId(sgID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			defaultSG = sgResp.GetObject()

			vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			// Custom subnet on the default VN (for partial fill / no-overwrite cases).
			customCidr := "10.100.2.0/24"
			customSubnetResp, err := subnetDao.Create().SetObject(privatev1.Subnet_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("custom-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					Ipv4Cidr:       &customCidr,
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			customSubnetID = customSubnetResp.GetObject().GetId()

			customSGResp, err := sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("custom-sg-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			customSGID = customSGResp.GetObject().GetId()

			// Non-default VN + subnet (+ SG) for the non-default partial reject/accept cases.
			otherVNResp, err := vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("other-vn-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			otherVNID := otherVNResp.GetObject().GetId()

			otherCidr := "10.200.1.0/24"
			otherSubnetResp, err := subnetDao.Create().SetObject(privatev1.Subnet_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("other-subnet-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					Ipv4Cidr:       &otherCidr,
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: otherVNID}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			otherSubnetID = otherSubnetResp.GetObject().GetId()

			otherSGResp, err := sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("other-sg-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: otherVNID}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			otherSubnetSGID = otherSGResp.GetObject().GetId()
		})

		It("Populates default network_attachments when omitted", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(defaultSG.GetId()))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
		})

		DescribeTable("rejects a non-ready tenant default without storing an instance",
			func(kind, state string, reason string) {
				if kind == "subnet" {
					resource := defaultSubnet
					switch state {
					case "pending":
						resource.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_PENDING)
					case "failed":
						resource.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_FAILED)
					case "deleting":
						resource.GetMetadata().SetFinalizers([]string{"test-finalizer"})
					}
					subnets := fixtureDAO[*privatev1.Subnet]()
					_, err := subnets.Update().SetObject(resource).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					if state == "deleting" {
						_, err = subnets.Delete().SetId(resource.GetId()).Do(ctx)
						Expect(err).NotTo(HaveOccurred())
					}
				} else {
					resource := defaultSG
					switch state {
					case "pending":
						resource.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING)
					case "failed":
						resource.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED)
					case "deleting":
						resource.GetMetadata().SetFinalizers([]string{"test-finalizer"})
					}
					groups := fixtureDAO[*privatev1.SecurityGroup]()
					_, err := groups.Update().SetObject(resource).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					if state == "deleting" {
						_, err = groups.Delete().SetId(resource.GetId()).Do(ctx)
						Expect(err).NotTo(HaveOccurred())
					}
				}

				id := uuid.NewString()
				response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
					Object: privatev1.BareMetalInstance_builder{
						Id: id,
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.BareMetalInstanceSpec_builder{
							DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
							CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition), "unexpected error: %v", err)
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(reason))
				_, getErr := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			},
			Entry("pending Subnet", "subnet", "pending", "SUBNET_STATE_PENDING"),
			Entry("failed Subnet", "subnet", "failed", "SUBNET_STATE_FAILED"),
			Entry("deleting Subnet", "subnet", "deleting", "is being deleted"),
			Entry("pending SecurityGroup", "security group", "pending", "SECURITY_GROUP_STATE_PENDING"),
			Entry("failed SecurityGroup", "security group", "failed", "SECURITY_GROUP_STATE_FAILED"),
			Entry("deleting SecurityGroup", "security group", "deleting", "is being deleted"),
		)

		It("Populates default network_attachments when the list is empty", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:          privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource:     privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(defaultSG.GetId()))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
		})

		It("Fills missing subnet, empty security groups, and interface on a partial attachment", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(defaultSG.GetId()))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
		})

		It("Fills default security group when subnet is on the default VirtualNetwork", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: customSubnetID}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(customSubnetID))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(defaultSG.GetId()))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
		})

		It("Does not overwrite fully specified network_attachments", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet:    privatev1.SubnetLocalReference_builder{Id: customSubnetID}.Build(),
								Interface: new("data-1"),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: customSGID}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(customSubnetID))
			Expect(attachments[0].GetInterface()).To(Equal("data-1"))
			Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(customSGID))
		})

		It("Rejects empty security groups when subnet is on a non-default VirtualNetwork", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: otherSubnetID}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("security_groups are required"))
		})

		It("Accepts a fully specified attachment on a non-default VirtualNetwork", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
							privatev1.BareMetalNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: otherSubnetID}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: otherSubnetSGID}.Build(),
								},
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(otherSubnetID))
			Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(otherSubnetSGID))
		})

		It("defaults interface from the selected instance type when the template has no default", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDNoType}.Build(),
						InstanceType:   bareMetalInstanceTypeReference("default-type"),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			attachments := response.GetObject().GetSpec().GetNetworkAttachments()
			Expect(attachments).To(HaveLen(1))
			Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
			Expect(attachments[0].GetInterface()).To(Equal("data-0"))
		})

		It("Rejects Create when no default subnet exists", func() {
			id := uuid.NewString()
			// Delete the default SG first (migration 103 blocks subnet deletion while SGs
			// reference the same VN), then delete the default subnet.
			sgDao, sgErr := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(sgErr).ToNot(HaveOccurred())
			_, sgErr = sgDao.Delete().SetId(defaultSG.GetId()).Do(ctx)
			Expect(sgErr).ToNot(HaveOccurred())
			_, sgErr = sgDao.Delete().SetId(customSGID).Do(ctx)
			Expect(sgErr).ToNot(HaveOccurred())
			_, sgErr = sgDao.Delete().SetId(otherSubnetSGID).Do(ctx)
			Expect(sgErr).ToNot(HaveOccurred())

			subnetDao, sdErr := dao.NewGenericDAO[*privatev1.Subnet]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(sdErr).ToNot(HaveOccurred())
			_, sdErr = subnetDao.Delete().SetId(defaultSubnet.GetId()).Do(ctx)
			Expect(sdErr).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("no tenant default subnet"))
			_, getErr := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
		})

		It("Rejects Create when no default security group exists", func() {
			id := uuid.NewString()
			sgDao, sgErr := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(sgErr).ToNot(HaveOccurred())
			_, sgErr = sgDao.Delete().SetId(defaultSG.GetId()).Do(ctx)
			Expect(sgErr).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						DiskImage:      privatev1.DiskImageReference_builder{Id: "default-bmi-disk-image"}.Build(),
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catIDWithType}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("no tenant default security group"))
			_, getErr := server.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
			Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
		})

		It("Fails when the instance type has no fabric network port", func() {
			Expect(createTestBareMetalInstanceType(ctx, "no-fabric-instance-type",
				bareMetalNetworkPort("mgmt-0", "management"),
				bareMetalNetworkPort("bmc-0", "lifecycle"),
			)).To(Succeed())

			// Create a template and catalog item referencing this instance type.
			tmplDao, tmplErr := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(tmplErr).ToNot(HaveOccurred())
			_, tmplErr = tmplDao.Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
				Id:           "no-fabric-template",
				Title:        "No Fabric Template",
				InstanceType: bareMetalInstanceTypeReference("no-fabric-instance-type"),
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(tmplErr).ToNot(HaveOccurred())

			catResp, catErr := catalogServer.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Catalog no fabric",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "no-fabric-template"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(catErr).ToNot(HaveOccurred())

			name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
			_, err := server.Create(ctx, privatev1.BareMetalInstancesCreateRequest_builder{
				Object: privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catResp.GetObject().GetId()}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("fabric"))
			instancesDao, daoErr := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(daoErr).ToNot(HaveOccurred())
			stored, listErr := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(listErr).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})
	})
})

var _ = Describe("BareMetalInstance ExternalIP referential integrity", func() {
	var (
		externalIPPoolDao       *dao.GenericDAO[*privatev1.ExternalIPPool]
		externalIPDao           *dao.GenericDAO[*privatev1.ExternalIP]
		externalIPAttachmentDao *dao.GenericDAO[*privatev1.ExternalIPAttachment]
	)

	BeforeEach(func() {
		var err error
		externalIPPoolDao, err = dao.NewGenericDAO[*privatev1.ExternalIPPool]().
			SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
			SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		externalIPAttachmentDao, err = dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
			SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
	})

	createPool := func() string {
		resp, err := externalIPPoolDao.Create().SetObject(
			privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("pool-%s", uuid.NewString()[:8]), Tenant: auth.SharedTenant,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY, Available: 10,
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return resp.GetObject().GetId()
	}

	createEIP := func(poolID string) string {
		resp, err := externalIPDao.Create().SetObject(
			privatev1.ExternalIP_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: auth.SharedTenant,
				}.Build(),
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return resp.GetObject().GetId()
	}

	It("rejects deleting ExternalIP while ExternalIPAttachment references it", func() {
		poolID := createPool()
		eipID := createEIP(poolID)

		_, err := externalIPAttachmentDao.Create().SetObject(
			privatev1.ExternalIPAttachment_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: eipID}.Build(),
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		_, err = externalIPDao.Delete().SetId(eipID).Do(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("in use"))
	})

	It("rejects deleting ExternalIPPool while ExternalIPs are allocated", func() {
		poolID := createPool()
		_ = createEIP(poolID)

		_, err := externalIPPoolDao.Delete().SetId(poolID).Do(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("in use"))
	})

	It("rejects creating ExternalIPAttachment with non-existent ExternalIP", func() {
		_, err := externalIPAttachmentDao.Create().SetObject(
			privatev1.ExternalIPAttachment_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "nonexistent-eip-id"}.Build(),
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("does not exist"))
	})

	It("rejects creating ExternalIP with non-existent pool", func() {
		_, err := externalIPDao.Create().SetObject(
			privatev1.ExternalIP_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: "nonexistent-pool-id"}.Build(),
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("does not exist"))
	})
})
