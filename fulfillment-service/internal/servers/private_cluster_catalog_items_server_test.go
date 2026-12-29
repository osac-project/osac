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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private cluster catalog items server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateClusterCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateClusterCatalogItemsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateClusterCatalogItemsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateClusterCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

	})

	Describe("Behaviour", func() {
		var server *PrivateClusterCatalogItemsServer

		BeforeEach(func() {
			var err error

			// Create the server:
			server, err = NewPrivateClusterCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(seedClusterCatalogItemTemplate(ctx, testTenant, "", "my-template-id")).To(Succeed())
			Expect(seedClusterCatalogItemTemplate(ctx, auth.SharedTenant, "", "my-shared-template-id")).To(Succeed())
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("checks catalog node sets against concrete network policies", func(hasFabric bool) {
			hardware := &privatev1.BareMetalHardwareSpec{}
			if hasFabric {
				hardware.SetNetworkPorts([]*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{Name: "data-0", Role: "fabric"}.Build(),
				})
			}
			instanceType := privatev1.BareMetalInstanceType_builder{
				Id:       "inherited-host",
				Metadata: privatev1.Metadata_builder{Name: "inherited-host", Tenant: auth.SharedTenant}.Build(),
				Spec:     privatev1.BareMetalInstanceTypeSpec_builder{Hardware: hardware}.Build(),
			}.Build()
			_, err := server.bareMetalInstanceTypesDao.Create().SetObject(instanceType).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: instanceType.GetId(), Shared: true}.Build()}.Build(), Size: 1,
								}.Build(),
							},
						}.Build(),
					}.Build(),
					NetworkAttachment: privatev1.ClusterNetworkAttachmentFieldPolicy_builder{
						Locked: privatev1.ClusterNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			err = validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)
			if hasFabric {
				Expect(err).ToNot(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring("has no network port with role 'fabric'")))
			}
		}, Entry("accepts a fabric interface", true), Entry("rejects a missing fabric interface", false))

		It("reports the policy field when a catalog hardware reference cannot be resolved", func() {
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									Size: 2, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "missing-type"}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			err := validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("fields.node_sets.workers.bare_metal.instance_type")))
		})

		It("reports the policy field when a catalog hardware reference has been deleted", func() {
			instanceType := privatev1.BareMetalInstanceType_builder{
				Id: "deleted-policy-type",
				Metadata: privatev1.Metadata_builder{
					Name: "deleted-policy-type", Tenant: auth.SharedTenant,
					Finalizers: []string{"test-finalizer"},
				}.Build(),
			}.Build()
			_, err := server.bareMetalInstanceTypesDao.Create().SetObject(instanceType).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = server.bareMetalInstanceTypesDao.Delete().SetId(instanceType.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									Size: 2, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
										Id: instanceType.GetId(), Shared: true,
									}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()

			err = validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(Equal(
				"bare metal instance type 'deleted-policy-type' in fields.node_sets.workers.bare_metal.instance_type has been deleted"))
		})

		It("resolves name-only shared BMIT references for a tenant-owned catalog item", func() {
			instanceType := privatev1.BareMetalInstanceType_builder{
				Id:       "shared-policy-type",
				Metadata: privatev1.Metadata_builder{Name: "shared-policy-type", Tenant: auth.SharedTenant}.Build(),
			}.Build()
			_, err := server.bareMetalInstanceTypesDao.Create().SetObject(instanceType).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			ref := privatev1.BareMetalInstanceTypeReference_builder{Name: "shared-policy-type", Shared: true}.Build()
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{Size: 2, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: ref}.Build()}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			Expect(validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)).To(Succeed())
			Expect(ref.GetId()).To(Equal("shared-policy-type"))
			Expect(ref.GetName()).To(Equal("shared-policy-type"))
			Expect(ref.GetShared()).To(BeTrue())
		})

		It("resolves editable default NodeSet references to shared for a tenant-owned catalog item", func() {
			instanceType := privatev1.BareMetalInstanceType_builder{
				Id:       "shared-default-policy-type",
				Metadata: privatev1.Metadata_builder{Name: "shared-default-policy-type", Tenant: auth.SharedTenant}.Build(),
			}.Build()
			_, err := server.bareMetalInstanceTypesDao.Create().SetObject(instanceType).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			ref := privatev1.BareMetalInstanceTypeReference_builder{Name: "shared-default-policy-type", Shared: true}.Build()
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
						Editable: privatev1.EditableClusterNodeSetMap_builder{
							DefaultValue: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{Size: 2, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: ref}.Build()}.Build(),
							}}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			Expect(validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)).To(Succeed())
			Expect(ref.GetId()).To(Equal("shared-default-policy-type"))
			Expect(ref.GetShared()).To(BeTrue())
		})

		It("rejects publishing a shared catalog item with a VM type from another tenant", func() {
			const otherTenant = testTenant
			instanceTypeID := "tenant-vm-type-" + uuid.New()[24:32]
			_, err := server.instanceTypesDao.Create().SetObject(privatev1.InstanceType_builder{
				Id:       instanceTypeID,
				Metadata: privatev1.Metadata_builder{Name: instanceTypeID, Tenant: otherTenant}.Build(),
				Spec: privatev1.InstanceTypeSpec_builder{
					Vcpus: 4, MemoryGib: 16,
					State: privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			_, err = server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata:  privatev1.Metadata_builder{Name: "shared-vm-type-" + uuid.New()[24:32], Tenant: auth.SharedTenant}.Build(),
					Title:     "Shared offering with tenant VM type",
					Template:  privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id", Tenant: auth.SharedTenant}.Build(),
					Published: true,
					Fields: privatev1.ClusterCatalogItemFields_builder{
						NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
							Locked: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									Size: 2,
									VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
										InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceTypeID, Tenant: otherTenant}.Build(),
									}.Build(),
								}.Build(),
							}}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must belong to the Catalog Item's tenant or the shared tenant"))
		})

		It("does not take node sets from the referenced template", func() {
			item := privatev1.ClusterCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
				Fields: privatev1.ClusterCatalogItemFields_builder{
					NetworkAttachment: privatev1.ClusterNetworkAttachmentFieldPolicy_builder{
						Locked: privatev1.ClusterNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			Expect(validateClusterCatalogItemNodeSetPolicy(ctx, item, server.bareMetalInstanceTypesDao, server.instanceTypesDao)).To(Succeed())
		})

		It("Does not store caller-supplied pricing", func() {
			supplied := privatev1.CatalogItemPricing_builder{
				Status:       privatev1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT,
				CurrencyCode: proto.String("USD"),
			}.Build()
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster-pricing", Tenant: testTenant}.Build(),
					Title:    "Original title",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
					Pricing:  supplied,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(object.HasPricing()).To(BeFalse())

			updateResponse, err := server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: object.GetMetadata().GetName()}.Build(),
					Title:    "Updated title",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
					Pricing:  supplied,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().HasPricing()).To(BeFalse())

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetTitle()).To(Equal("Updated title"))
			Expect(getResponse.GetObject().HasPricing()).To(BeFalse())
		})

		It("Creates object", func() {
			response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("test-%s", uuid.New()[24:32]),
						Tenant: testTenant,
					}.Build(),
					Title:       "My cluster catalog item",
					Description: "My description.",
					Template:    privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
					Published:   true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetTitle()).To(Equal("My cluster catalog item"))
			Expect(object.GetTemplate().GetId()).To(Equal("my-shared-template-id"))
			Expect(object.GetTemplate().GetShared()).To(BeTrue())
			Expect(object.GetPublished()).To(BeTrue())
			Expect(object.GetMetadata().GetTenant()).To(Equal(testTenant))
		})

		It("List objects", func() {
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:       fmt.Sprintf("Catalog item %d", i),
						Description: fmt.Sprintf("Description %d.", i),
						Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			response, err := server.List(ctx, privatev1.ClusterCatalogItemsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    fmt.Sprintf("Catalog item %d", i),
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			response, err := server.List(ctx, privatev1.ClusterCatalogItemsListRequest_builder{
				Limit: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with filter", func() {
			const count = 10
			var objects []*privatev1.ClusterCatalogItem
			for i := range count {
				createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    fmt.Sprintf("Catalog item %d", i),
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, createResponse.GetObject())
			}
			DeferCleanup(func() {
				for _, object := range objects {
					_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
						Id: object.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
				}
			})

			for _, object := range objects {
				getResponse, err := server.List(ctx, privatev1.ClusterCatalogItemsListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetSize()).To(BeNumerically("==", 1))
				Expect(getResponse.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Title:       "My catalog item",
					Description: "My description.",
					Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Published:   true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Update object", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-catalog-update",
					}.Build(),
					Title:       "Original title",
					Description: "Original description.",
					Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			name := object.GetMetadata().GetName()

			updateResponse, err := server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:          object.GetId(),
					Metadata:    privatev1.Metadata_builder{Name: name}.Build(),
					Title:       "Updated title",
					Description: "Updated description.",
					Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetTitle()).To(Equal("Updated title"))
			Expect(updateResponse.GetObject().GetDescription()).To(Equal("Updated description."))

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetTitle()).To(Equal("Updated title"))
			Expect(getResponse.GetObject().GetDescription()).To(Equal("Updated description."))
		})

		It("rejects changing the template on update", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster-catalog-template-immutable"}.Build(),
					Title:    "Catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:       createResponse.GetObject().GetId(),
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{Id: createResponse.GetObject().GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetTemplate().GetId()).To(Equal("my-template-id"))
		})

		It("Update published using field mask", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-catalog-published",
					}.Build(),
					Title:     "My catalog item",
					Template:  privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Published: false,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			name := object.GetMetadata().GetName()
			updateResponse, err := server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:        object.GetId(),
					Metadata:  privatev1.Metadata_builder{Name: name}.Build(),
					Published: true,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"published"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetPublished()).To(BeTrue())

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetPublished()).To(BeTrue())
		})

		It("Creates object with typed fields and round-trips them", func() {
			response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Title:    "Catalog item with fields",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						Network: privatev1.ClusterNetworkFieldPolicies_builder{
							PodCidr: privatev1.StringFieldPolicy_builder{Editable: privatev1.EditableStringField_builder{}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			fetched := getResponse.GetObject()
			Expect(fetched.GetFields().GetNetwork().GetPodCidr().GetEditable()).ToNot(BeNil())
		})

		Describe("Cluster SSH-key field policy", func() {
			seedSSHKeyPolicySecret := func(name string) *privatev1.Secret {
				GinkgoHelper()
				secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				created, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:       name,
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			It("resolves a locked policy reference by name and stores the canonical ID", func() {
				secret := seedSSHKeyPolicySecret(fmt.Sprintf("cluster-locked-key-%s", uuid.New()[24:32]))

				response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    "SSH locked policy item",
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
								Locked: privatev1.SecretReference_builder{Name: secret.GetMetadata().GetName()}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				DeferCleanup(func() {
					_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
						Id: object.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
				})
				Expect(object.GetFields().GetSshKey().GetLocked().GetId()).To(Equal(secret.GetId()))
				Expect(object.GetFields().GetSshKey().GetLocked().GetName()).To(Equal(secret.GetMetadata().GetName()))
			})

			It("preserves a protected SSH-key policy after unauthorized reference or mode changes", func() {
				By("creating the protected key in the tenant system project")
				seedTenantProject(testTenant, "system")
				const secretID = "cluster-catalog-protected-key"
				_, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id: secretID,
					Metadata: privatev1.Metadata_builder{
						Name: secretID, Tenant: testTenant, Project: "system",
					}.Build(),
					Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				By("creating a catalog item with the protected SSH key")
				created, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
						Title:    "Protected SSH key policy item",
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
								Locked: privatev1.SecretReference_builder{Name: secretID, Project: "system"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				originalPolicy := proto.Clone(created.GetObject().GetFields().GetSshKey()).(*privatev1.FullSecretReferenceFieldPolicy)

				By("preparing a tenant-scoped writer without a platform grant")
				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet(testTenant), nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(testTenant, nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(auth.TotalVisibility(), nil).AnyTimes()
				restrictedServer, err := NewPrivateClusterCatalogItemsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).NotTo(HaveOccurred())

				By("rejecting the replacement and checking that the original policy remains stored")
				_, err = restrictedServer.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Id: created.GetObject().GetId(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
								Locked: privatev1.SecretReference_builder{Name: "ordinary-key", Project: "apps"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fields.ssh_key"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))

				stored, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetObject().GetFields().GetSshKey().GetLocked().GetId()).To(Equal(secretID))
				Expect(stored.GetObject().GetFields().GetSshKey().GetLocked().GetProject()).To(Equal("system"))

				By("rejecting a locked-to-editable change that keeps the protected reference")
				sameReference := proto.Clone(originalPolicy.GetLocked()).(*privatev1.SecretReference)
				_, err = restrictedServer.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Id: created.GetObject().GetId(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
								Editable: privatev1.EditableFullSecretReferenceField_builder{DefaultValue: sameReference}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fields.ssh_key"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))

				stored, err = server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
					Id: created.GetObject().GetId(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetFields().GetSshKey(), originalPolicy)).To(BeTrue())
			})

			It("rejects a locked policy reference to a shared Secret", func() {
				_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    "Shared key policy item",
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
								Locked: privatev1.SecretReference_builder{Name: "shared-key-name", Tenant: "shared"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
			})

			DescribeTable("rejects a shared catalog item that fixes a tenant-owned SSH key",
				func(policy *privatev1.FullSecretReferenceFieldPolicy) {
					secret := seedSSHKeyPolicySecret(fmt.Sprintf("cluster-shared-item-key-%s", uuid.New()[24:32]))
					if locked := policy.GetLocked(); locked != nil {
						locked.SetId(secret.GetId())
					}
					if editable := policy.GetEditable(); editable != nil && editable.GetDefaultValue() != nil {
						editable.GetDefaultValue().SetId(secret.GetId())
					}

					_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
						Object: privatev1.ClusterCatalogItem_builder{
							Metadata: privatev1.Metadata_builder{
								Name:   fmt.Sprintf("test-%s", uuid.New()[24:32]),
								Tenant: auth.SharedTenant,
							}.Build(),
							Title:    "Shared SSH key policy item",
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
							Fields: privatev1.ClusterCatalogItemFields_builder{
								SshKey: policy,
							}.Build(),
						}.Build(),
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("fields.ssh_key"))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("shared catalog items cannot define a locked or default tenant-local reference"))
				},
				Entry("locked reference", privatev1.FullSecretReferenceFieldPolicy_builder{
					Locked: privatev1.SecretReference_builder{}.Build(),
				}.Build()),
				Entry("editable default", privatev1.FullSecretReferenceFieldPolicy_builder{
					Editable: privatev1.EditableFullSecretReferenceField_builder{
						DefaultValue: privatev1.SecretReference_builder{}.Build(),
					}.Build(),
				}.Build()),
			)
		})

		DescribeTable("Rejects a non-pull Secret in a pull-secret policy", func(locked bool) {
			secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id:   "non-pull-secret",
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
				Metadata: privatev1.Metadata_builder{
					Name:   "non-pull-secret",
					Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			ref := privatev1.SecretLocalReference_builder{Id: "non-pull-secret"}.Build()
			var policy *privatev1.SecretReferenceFieldPolicy
			if locked {
				policy = privatev1.SecretReferenceFieldPolicy_builder{Locked: ref}.Build()
			} else {
				policy = privatev1.SecretReferenceFieldPolicy_builder{
					Editable: privatev1.EditableSecretReferenceField_builder{DefaultValue: ref}.Build(),
				}.Build()
			}

			_, err = server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						PullSecretSecret: policy,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("fields.pull_secret_secret"))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("SECRET_TYPE_OPAQUE"))
		},
			Entry("locked value", true),
			Entry("editable default", false),
		)

		It("Delete object", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "test-cluster-catalog-delete",
						Finalizers: []string{"a"},
					}.Build(),
					Title:    "My catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			deleteResponse, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			getResponse, err := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Allows delete when referenced by a cluster", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Title:     "Referenced catalog item",
					Template:  privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catalogItem := createResponse.GetObject()

			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = clustersDao.Create().SetObject(
				privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "ref-cluster",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: catalogItem.GetId()}.Build(),
						Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
				Id: catalogItem.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(catalogItem.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Rejects duplicate name within same tenant", func() {
			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "dev-sandbox",
					}.Build(),
					Title:    "First catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "dev-sandbox",
					}.Build(),
					Title:    "Second catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.AlreadyExists))
			Expect(status.Message()).To(ContainSubstring("dev-sandbox"))
		})

		It("Allows same name across different tenants", func() {
			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "dev-sandbox",
						Tenant: testTenant,
					}.Build(),
					Title:    "Catalog item for test tenant",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "dev-sandbox",
						Tenant: "shared",
					}.Build(),
					Title:    "Catalog item for shared tenant",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-shared-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects update to duplicate name within same tenant", func() {
			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "first-item",
					}.Build(),
					Title:    "First catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			secondResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "second-item",
					}.Build(),
					Title:    "Second catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id: secondResponse.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{
						Name: "first-item",
					}.Build(),
					Title:    "Second catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})

		DescribeTable("validates the network pod CIDR policy on Create", func(policy *privatev1.StringFieldPolicy, invalid bool) {
			response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Title:    "Pod CIDR policy",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						Network: privatev1.ClusterNetworkFieldPolicies_builder{
							PodCidr: policy,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			if invalid {
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("pod_cidr"))
				Expect(status.Message()).To(ContainSubstring("no behavior"))
				return
			}
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
		},
			Entry("rejects a policy without behavior", privatev1.StringFieldPolicy_builder{}.Build(), true),
			Entry("accepts a locked value", privatev1.StringFieldPolicy_builder{Locked: proto.String("10.128.0.0/14")}.Build(), false),
			Entry("accepts editable input without a default", privatev1.StringFieldPolicy_builder{Editable: privatev1.EditableStringField_builder{}.Build()}.Build(), false),
		)

		It("Rejects update that introduces non-editable field without default", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-catalog-nodefault",
					}.Build(),
					Title:    "Valid catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()
			name := createResponse.GetObject().GetMetadata().GetName()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: id,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			_, err = server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						Network: privatev1.ClusterNetworkFieldPolicies_builder{
							PodCidr: privatev1.StringFieldPolicy_builder{}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"fields"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("pod_cidr"))
			Expect(status.Message()).To(ContainSubstring("oneof"))
		})

		It("Accepts update with valid typed policies", func() {
			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-catalog-validfd",
					}.Build(),
					Title:    "Valid catalog item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
					Id: id,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			name := createResponse.GetObject().GetMetadata().GetName()

			updateResponse, err := server.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						Network: privatev1.ClusterNetworkFieldPolicies_builder{
							PodCidr: privatev1.StringFieldPolicy_builder{Editable: privatev1.EditableStringField_builder{}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"fields"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetFields()).ToNot(BeNil())
		})

		Describe("ClusterVersion validation on fields", func() {
			var validatedServer *PrivateClusterCatalogItemsServer

			BeforeEach(func() {
				var err error
				validatedServer, err = NewPrivateClusterCatalogItemsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
			})

			It("Rejects create with a version default without a disk image", func() {
				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{Name: "version-without-disk-image", Tenant: testTenant}.Build(),
					Spec:     privatev1.ClusterVersionSpec_builder{Version: "4.20.0", Image: "quay.io/ocp:4.20.0", Enabled: proto.Bool(true)}.Build(),
				}.Build())
				_, err := validatedServer.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "catalog-without-disk-image"}.Build(),
						Title:    "Catalog item without a disk image",
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Fields: privatev1.ClusterCatalogItemFields_builder{
							Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{
								Editable: privatev1.EditableClusterVersionReferenceField_builder{
									DefaultValue: &privatev1.ClusterVersionReference{Name: "version-without-disk-image"},
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(" in fields.version"))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Rejects create with non-existent version default in fields", func() {
				_, err := validatedServer.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    "Bad version catalog item",
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Fields: privatev1.ClusterCatalogItemFields_builder{
							Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{Editable: privatev1.EditableClusterVersionReferenceField_builder{DefaultValue: privatev1.ClusterVersionReference_builder{Name: "does-not-exist"}.Build()}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cluster version 'does-not-exist' in fields.version not found"))
			})

			It("Rejects create with obsolete version default in fields", func() {
				// Seed an obsolete ClusterVersion:
				cvDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = cvDao.Create().
					SetObject(privatev1.ClusterVersion_builder{
						Id: uuid.New(),
						Metadata: privatev1.Metadata_builder{
							Name:   "4-16-0-obsolete",
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Image:   "quay.io/openshift-release-dev/ocp-release:4.16.0-multi",
							Enabled: proto.Bool(true),
							Version: "4.16.0",
							State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
						}.Build(),
					}.Build()).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = validatedServer.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    "Obsolete version catalog item",
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Fields: privatev1.ClusterCatalogItemFields_builder{
							Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{Editable: privatev1.EditableClusterVersionReferenceField_builder{DefaultValue: privatev1.ClusterVersionReference_builder{Name: "4-16-0-obsolete"}.Build()}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is obsolete"))
			})

			It("Rejects update with non-existent version default in fields", func() {
				createResponse, err := validatedServer.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:    "Catalog item for update test",
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				name := createResponse.GetObject().GetMetadata().GetName()
				_, err = validatedServer.Update(ctx, privatev1.ClusterCatalogItemsUpdateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Id:       createResponse.GetObject().GetId(),
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Title:    "Catalog item for update test",
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Fields: privatev1.ClusterCatalogItemFields_builder{
							Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{Editable: privatev1.EditableClusterVersionReferenceField_builder{DefaultValue: privatev1.ClusterVersionReference_builder{Name: "does-not-exist"}.Build()}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cluster version 'does-not-exist' in fields.version not found"))
			})
		})

		It("Rejects empty name on create", func() {
			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{}.Build(),
					Title:    "Unnamed item",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("metadata.name"))
		})

		It("Canonicalizes published shared add-on operator references", func() {
			operatorID := "catalog-operator-" + uuid.New()[24:32]
			operatorName := "catalog-operator-" + uuid.New()[24:32]
			seedAddOnOperator(ctx, operatorID, operatorName, true)

			response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "catalog-item-" + uuid.New()[24:32],
						Tenant: testTenant,
					}.Build(),
					Title:    "Catalog item with an operator",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
							Locked: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{
									privatev1.AddOnOperatorReference_builder{Name: operatorName, Shared: true}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() {
				_, cleanupErr := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{Id: response.GetObject().GetId()}.Build())
				Expect(cleanupErr).ToNot(HaveOccurred())
			})

			operatorReference := response.GetObject().GetFields().GetAddOnOperators().GetLocked().GetItems()[0]
			Expect(operatorReference.GetId()).To(Equal(operatorID))
			Expect(operatorReference.GetName()).To(Equal(operatorName))
		})

		It("Canonicalizes editable-default shared add-on operator references", func() {
			operatorID := "catalog-default-operator-" + uuid.New()[24:32]
			operatorName := "catalog-default-operator-" + uuid.New()[24:32]
			seedAddOnOperator(ctx, operatorID, operatorName, true)

			response, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "catalog-item-default-" + uuid.New()[24:32],
						Tenant: testTenant,
					}.Build(),
					Title:    "Catalog item with an editable operator default",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
							Editable: privatev1.EditableAddOnOperatorReferenceList_builder{
								DefaultValue: privatev1.AddOnOperatorReferenceList_builder{
									Items: []*privatev1.AddOnOperatorReference{
										privatev1.AddOnOperatorReference_builder{Name: operatorName, Shared: true}.Build(),
									},
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func() {
				_, cleanupErr := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{Id: response.GetObject().GetId()}.Build())
				Expect(cleanupErr).ToNot(HaveOccurred())
			})

			operatorReference := response.GetObject().GetFields().GetAddOnOperators().GetEditable().GetDefaultValue().GetItems()[0]
			Expect(operatorReference.GetId()).To(Equal(operatorID))
			Expect(operatorReference.GetName()).To(Equal(operatorName))
		})

		It("Validates add-on operator references on update", func() {
			validID := "update-operator-" + uuid.New()[24:32]
			validName := "update-operator-" + uuid.New()[24:32]
			invalidID := "update-unpublished-" + uuid.New()[24:32]
			seedAddOnOperator(ctx, validID, validName, true)
			seedAddOnOperator(ctx, invalidID, "update-unpublished", false)

			createResponse, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-item-update-" + uuid.New()[24:32], Tenant: testTenant}.Build(),
					Title:    "Catalog item updated with an operator",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, cleanupErr := server.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{Id: object.GetId()}.Build())
				Expect(cleanupErr).ToNot(HaveOccurred())
			})

			updateRequest := func(operatorID string) *privatev1.ClusterCatalogItemsUpdateRequest {
				return privatev1.ClusterCatalogItemsUpdateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Id:       object.GetId(),
						Metadata: privatev1.Metadata_builder{Name: object.GetMetadata().GetName(), Tenant: testTenant}.Build(),
						Title:    "Catalog item updated with an operator",
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields: privatev1.ClusterCatalogItemFields_builder{
							AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
								Locked: privatev1.AddOnOperatorReferenceList_builder{
									Items: []*privatev1.AddOnOperatorReference{privatev1.AddOnOperatorReference_builder{Id: operatorID, Shared: true}.Build()},
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build()
			}

			updateResponse, err := server.Update(ctx, updateRequest(validID))
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetFields().GetAddOnOperators().GetLocked().GetItems()[0].GetId()).To(Equal(validID))

			_, err = server.Update(ctx, updateRequest(invalidID))
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			getResponse, getErr := server.Get(ctx, privatev1.ClusterCatalogItemsGetRequest_builder{Id: object.GetId()}.Build())
			Expect(getErr).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetFields().GetAddOnOperators().GetLocked().GetItems()[0].GetId()).To(Equal(validID))
		})

		It("Rejects unpublished shared add-on operator references", func() {
			operatorID := "unpublished-operator-" + uuid.New()[24:32]
			operatorName := "unpublished-operator-" + uuid.New()[24:32]
			seedAddOnOperator(ctx, operatorID, operatorName, false)

			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "catalog-item-" + uuid.New()[24:32],
						Tenant: testTenant,
					}.Build(),
					Title:    "Catalog item with an unpublished operator",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
							Locked: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{
									privatev1.AddOnOperatorReference_builder{Id: operatorID, Shared: true}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("add-on operator"))
			Expect(status.Message()).To(ContainSubstring("not published"))
		})

		It("Rejects non-shared add-on operator references", func() {
			operatorID := "tenant-operator-" + uuid.New()[24:32]
			operatorName := "tenant-operator-" + uuid.New()[24:32]
			operator := newTestAddOnOperator(operatorID, operatorName, true)
			operator.GetMetadata().SetTenant(testTenant)
			seedAddOnOperatorObject(ctx, operator)

			_, err := server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-item-" + uuid.New()[24:32], Tenant: testTenant}.Build(),
					Title:    "Catalog item with a tenant operator",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
							Locked: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{privatev1.AddOnOperatorReference_builder{Id: operatorID}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		It("Rejects shared add-on operators outside the default project", func() {
			projectName := "operator-project-" + uuid.New()[24:32]
			projectsDAO, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDAO.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: projectName, Tenant: auth.SharedTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			operatorID := "project-operator-" + uuid.New()[24:32]
			operatorName := "project-operator-" + uuid.New()[24:32]
			operator := newTestAddOnOperator(operatorID, operatorName, true)
			operator.GetMetadata().SetProject(projectName)
			seedAddOnOperatorObject(ctx, operator)

			_, err = server.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-item-" + uuid.New()[24:32], Tenant: testTenant}.Build(),
					Title:    "Catalog item with a project-scoped shared operator",
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
							Locked: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{
									privatev1.AddOnOperatorReference_builder{Id: operatorID, Project: projectName, Shared: true}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

	})
})

var _ = Describe("Cluster Catalog Item policy application", func() {
	It("applies every Cluster policy and keeps node sets atomic", func() {
		version := privatev1.ClusterVersionReference_builder{Id: "version-id", Name: "version"}.Build()
		pullSecret := privatev1.SecretLocalReference_builder{Id: "secret-id", Name: "pull-secret"}.Build()
		clusterAttachment := privatev1.ClusterNetworkAttachment_builder{
			Subnet:         policyTestSubnet("cluster-subnet"),
			SecurityGroups: []*privatev1.SecurityGroupLocalReference{policyTestSecurityGroup("cluster-security-group")},
		}.Build()
		workerSize := int32(3)
		nodeMap := privatev1.ClusterNodeSetMap_builder{
			Items: map[string]*privatev1.ClusterCatalogNodeSet{
				"workers": privatev1.ClusterCatalogNodeSet_builder{Size: workerSize}.Build(),
				"empty":   nil,
			},
		}.Build()
		podCIDR := "10.0.0.0/16"
		serviceCIDR := "172.30.0.0/16"
		autoExternalIP := false

		fields := privatev1.ClusterCatalogItemFields_builder{
			Version:                  privatev1.ClusterVersionReferenceFieldPolicy_builder{Locked: version}.Build(),
			PullSecretSecret:         privatev1.SecretReferenceFieldPolicy_builder{Locked: pullSecret}.Build(),
			Network:                  privatev1.ClusterNetworkFieldPolicies_builder{PodCidr: privatev1.StringFieldPolicy_builder{Locked: &podCIDR}.Build(), ServiceCidr: privatev1.StringFieldPolicy_builder{Locked: &serviceCIDR}.Build()}.Build(),
			NodeSets:                 privatev1.ClusterNodeSetMapPolicy_builder{Locked: nodeMap}.Build(),
			AutoExternalIpAttachment: privatev1.BoolFieldPolicy_builder{Locked: &autoExternalIP}.Build(),
			NetworkAttachment:        privatev1.ClusterNetworkAttachmentFieldPolicy_builder{Locked: clusterAttachment}.Build(),
		}.Build()
		item := privatev1.ClusterCatalogItem_builder{Fields: fields}.Build()
		spec := &privatev1.ClusterSpec{}

		Expect(applyClusterCatalogItemPolicies(spec, item.GetFields())).To(Succeed())
		Expect(spec.GetVersion()).NotTo(BeIdenticalTo(version))
		Expect(spec.GetVersion().GetName()).To(Equal("version"))
		Expect(spec.GetPullSecretSecret().GetName()).To(Equal("pull-secret"))
		Expect(spec.GetNetwork().GetPodCidr()).To(Equal(podCIDR))
		Expect(spec.GetNetwork().GetServiceCidr()).To(Equal(serviceCIDR))
		Expect(spec.GetAutoExternalIpAttachment()).To(BeFalse())
		Expect(spec.GetNetworkAttachment()).NotTo(BeIdenticalTo(clusterAttachment))
		Expect(spec.GetNodeSets()).To(HaveLen(2))
		Expect(spec.GetNodeSets()["workers"].GetSize()).To(Equal(workerSize))
		Expect(spec.GetNodeSets()["empty"]).To(BeNil())
		Expect(spec.GetNodeSets()["workers"].GetBareMetal().GetInstanceType()).To(BeNil())

		spec.GetVersion().SetName("changed")
		spec.GetNetworkAttachment().GetSubnet().SetName("changed")
		spec.GetNodeSets()["workers"].SetSize(5)
		Expect(version.GetName()).To(Equal("version"))
		Expect(clusterAttachment.GetSubnet().GetName()).To(Equal("cluster-subnet"))
		Expect(nodeMap.GetItems()["workers"].GetSize()).To(Equal(workerSize))
	})

	It("applies an ssh_key Secret reference policy without aliasing", func() {
		sshKeyRef := privatev1.SecretReference_builder{Id: "policy-key-id", Name: "policy-key"}.Build()
		fields := privatev1.ClusterCatalogItemFields_builder{
			SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
				Locked: sshKeyRef,
			}.Build(),
		}.Build()
		item := privatev1.ClusterCatalogItem_builder{Fields: fields}.Build()
		spec := &privatev1.ClusterSpec{}

		Expect(applyClusterCatalogItemPolicies(spec, item.GetFields())).To(Succeed())
		Expect(spec.GetSshKey()).NotTo(BeIdenticalTo(sshKeyRef))
		Expect(spec.GetSshKey().GetId()).To(Equal("policy-key-id"))
		Expect(spec.GetSshKey().GetName()).To(Equal("policy-key"))

		spec.GetSshKey().SetId("changed")
		Expect(sshKeyRef.GetId()).To(Equal("policy-key-id"))
	})

	It("keeps a caller-supplied ssh_key reference under an editable policy", func() {
		fields := privatev1.ClusterCatalogItemFields_builder{
			SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
				Editable: privatev1.EditableFullSecretReferenceField_builder{}.Build(),
			}.Build(),
		}.Build()
		item := privatev1.ClusterCatalogItem_builder{Fields: fields}.Build()
		spec := privatev1.ClusterSpec_builder{
			SshKey: privatev1.SecretReference_builder{Id: "caller-key-id"}.Build(),
		}.Build()

		Expect(applyClusterCatalogItemPolicies(spec, item.GetFields())).To(Succeed())
		Expect(spec.GetSshKey().GetId()).To(Equal("caller-key-id"))
	})

	It("leaves ssh_key unset under an editable policy without default", func() {
		fields := privatev1.ClusterCatalogItemFields_builder{
			SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
				Editable: privatev1.EditableFullSecretReferenceField_builder{}.Build(),
			}.Build(),
		}.Build()
		item := privatev1.ClusterCatalogItem_builder{Fields: fields}.Build()
		spec := &privatev1.ClusterSpec{}

		Expect(applyClusterCatalogItemPolicies(spec, item.GetFields())).To(Succeed())
		Expect(spec.GetSshKey()).To(BeNil(),
			"an editable policy without default leaves the optional field to the caller")
	})
})
