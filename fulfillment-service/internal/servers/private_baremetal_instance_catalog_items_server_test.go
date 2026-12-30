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
	"strings"

	"github.com/google/uuid"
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
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private bare metal instance catalog items server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateBareMetalInstanceCatalogItemsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateBareMetalInstanceCatalogItemsServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(seedBareMetalCatalogItemTemplate(ctx, testTenant, "", "my-template-id")).To(Succeed())
			Expect(seedBareMetalCatalogItemTemplate(ctx, auth.SharedTenant, "", "my-shared-template-id")).To(Succeed())
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects system-tenant catalog items while allowing shared offerings", func() {
			_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "system-bmi-offering", Tenant: auth.SystemTenant}.Build(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-shared-template-id", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			Expect(err).To(MatchError(ContainSubstring("objects cannot be placed in the 'system' tenant")))
		})

		It("Creates object", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						Tenant: testTenant,
					}.Build(),
					Title:       "My catalog item",
					Description: "A test catalog item.",
					Template:    privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-shared-template-id", Tenant: "shared"}.Build(),
					Published:   true,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetTitle()).To(Equal("My catalog item"))
			Expect(object.GetTemplate().GetId()).To(Equal("my-shared-template-id"))
			Expect(object.GetTemplate().GetTenant()).To(Equal("shared"))
			Expect(object.GetPublished()).To(BeTrue())
			Expect(object.GetMetadata().GetTenant()).To(Equal(testTenant))
		})

		It("reports DiskImage deprecation on Create and skips revalidation for title-only PATCH", func() {
			images, err := dao.NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = images.Create().SetObject(privatev1.DiskImage_builder{
				Id: "deprecated-policy-image", Metadata: privatev1.Metadata_builder{Name: "deprecated-policy-image", Tenant: testTenant}.Build(),
				Spec: privatev1.DiskImageSpec_builder{Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Name: "deprecated-policy-catalog"}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
					Editable: privatev1.EditableDiskImageReferenceField_builder{DefaultValue: privatev1.DiskImageReference_builder{Id: "deprecated-policy-image"}.Build()}.Build(),
				}.Build()}.Build(),
			}.Build()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetWarnings()).To(ConsistOf(ContainSubstring("deprecated")))
			defaultValue := response.GetObject().GetFields().GetDiskImage().GetEditable().GetDefaultValue()
			Expect(defaultValue.GetId()).To(Equal("deprecated-policy-image"))
			Expect(defaultValue.GetName()).To(Equal("deprecated-policy-image"))
			updated, err := server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object:     privatev1.BareMetalInstanceCatalogItem_builder{Id: response.GetObject().GetId(), Title: "Updated title"}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"title"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetWarnings()).To(BeEmpty())
		})

		It("rejects an obsolete DiskImage default on Create", func() {
			createDiskImageWithLifecycle("obsolete-policy-image", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, nil)

			_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Name: "obsolete-policy-catalog"}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
					Editable: privatev1.EditableDiskImageReferenceField_builder{DefaultValue: privatev1.DiskImageReference_builder{Id: "obsolete-policy-image"}.Build()}.Build(),
				}.Build()}.Build(),
			}.Build()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err).To(MatchError(ContainSubstring("obsolete")))
		})

		It("rejects a DiskImage default owned by another tenant on Create", func() {
			createTenant("other-tenant")
			createAvailableDiskImageInTenant("other-tenant-policy-image", "other-tenant-policy-image", "other-tenant")

			_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Name: "cross-tenant-policy-catalog"}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
					Editable: privatev1.EditableDiskImageReferenceField_builder{DefaultValue: privatev1.DiskImageReference_builder{Id: "other-tenant-policy-image"}.Build()}.Build(),
				}.Build()}.Build(),
			}.Build()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("owning tenant or shared tenant")))
		})

		DescribeTable("validates DiskImage defaults on fields updates", func(name string, lifecycle privatev1.DiskImageLifecycle, expectedCode grpccodes.Code, warning bool) {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("update-policy-catalog-%s", name)}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
			}.Build()}.Build())
			Expect(err).ToNot(HaveOccurred())
			createDiskImageWithLifecycle(fmt.Sprintf("update-policy-image-%s", name), lifecycle, nil)

			response, err := server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id: createResponse.GetObject().GetId(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
						Editable: privatev1.EditableDiskImageReferenceField_builder{DefaultValue: privatev1.DiskImageReference_builder{Id: fmt.Sprintf("update-policy-image-%s", name)}.Build()}.Build(),
					}.Build()}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fields"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(expectedCode))
			if expectedCode == grpccodes.OK {
				if warning {
					Expect(response.GetWarnings()).To(ConsistOf(ContainSubstring("deprecated")))
				} else {
					Expect(response.GetWarnings()).To(BeEmpty())
				}
				defaultValue := response.GetObject().GetFields().GetDiskImage().GetEditable().GetDefaultValue()
				Expect(defaultValue.GetId()).To(Equal(fmt.Sprintf("update-policy-image-%s", name)))
				Expect(defaultValue.GetName()).To(Equal(fmt.Sprintf("update-policy-image-%s", name)))
			}
		},
			Entry("accepts an available image without warnings", "available", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, grpccodes.OK, false),
			Entry("returns a warning for a deprecated image", "deprecated", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED, grpccodes.OK, true),
			Entry("rejects an obsolete image", "obsolete", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, grpccodes.FailedPrecondition, false),
		)

		It("rejects a DiskImage default owned by another tenant on fields update", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{Name: "cross-tenant-update-policy-catalog"}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
			}.Build()}.Build())
			Expect(err).ToNot(HaveOccurred())
			createTenant("other-update-tenant")
			createAvailableDiskImageInTenant("other-tenant-update-policy-image", "other-tenant-update-policy-image", "other-update-tenant")

			_, err = server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id: createResponse.GetObject().GetId(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
						Editable: privatev1.EditableDiskImageReferenceField_builder{DefaultValue: privatev1.DiskImageReference_builder{Id: "other-tenant-update-policy-image"}.Build()}.Build(),
					}.Build()}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fields"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("owning tenant or shared tenant")))
		})

		It("Lists objects", func() {
			const count = 5
			for i := range count {
				_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.BareMetalInstanceCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Title:    fmt.Sprintf("Catalog item %d", i),
						Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			response, err := server.List(ctx, privatev1.BareMetalInstanceCatalogItemsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("Updates object", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:    "Original title",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			updateResponse, err := server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Title:    "Updated title",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetTitle()).To(Equal("Updated title"))
		})

		It("rejects changing the template on update", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-baremetal-catalog-template-immutable"}.Build(),
					Title:    "Catalog item",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id:       createResponse.GetObject().GetId(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-shared-template-id", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))

			getResponse, err := server.Get(ctx, privatev1.BareMetalInstanceCatalogItemsGetRequest_builder{Id: createResponse.GetObject().GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetTemplate().GetId()).To(Equal("my-template-id"))
		})

		It("Deletes object without references", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Finalizers: []string{"keep"},
						Name:       "test-baremetal-catalog-delete",
					}.Build(),
					Title:    "My catalog item",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			deleteResponse, err := server.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			getResponse, err := server.Get(ctx, privatev1.BareMetalInstanceCatalogItemsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Allows delete when referenced by a bare metal instance", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:     "Referenced catalog item",
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Published: true,
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						UserDataSource: privatev1.UserDataSourceFieldPolicy_builder{Editable: privatev1.EditableUserDataSourceField_builder{}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			catalogItem := createResponse.GetObject()

			bmiDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = bmiDao.Create().SetObject(
				privatev1.BareMetalInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "my-bmi",
						Tenant: "system",
					}.Build(),
					Spec: privatev1.BareMetalInstanceSpec_builder{
						CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItem.GetId()}.Build(),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := server.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
				Id: catalogItem.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(catalogItem.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Creates object with typed fields", func() {
			response, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:    "Catalog item with fields",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						RunStrategy: privatev1.BareMetalInstanceRunStrategyFieldPolicy_builder{Editable: privatev1.EditableBareMetalInstanceRunStrategyField_builder{}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetFields().GetRunStrategy()).ToNot(BeNil())
		})

		DescribeTable("validates inline user data policy size on Create", func(locked bool, size int, invalid bool) {
			content := strings.Repeat("a", size)
			source := privatev1.UserDataSource_builder{Inline: &content}.Build()
			policy := privatev1.UserDataSourceFieldPolicy_builder{Locked: source}.Build()
			if !locked {
				policy = privatev1.UserDataSourceFieldPolicy_builder{
					Editable: privatev1.EditableUserDataSourceField_builder{DefaultValue: source}.Build(),
				}.Build()
			}
			_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "user-data-offering", Tenant: testTenant}.Build(),
					Title:    "User data offering",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields:   privatev1.BareMetalInstanceCatalogItemFields_builder{UserDataSource: policy}.Build(),
				}.Build(),
			}.Build())
			if invalid {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("fields.user_data_source.inline"))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
		},
			Entry("accepts a locked source at the limit", true, 64*1024, false),
			Entry("rejects a locked source over the limit", true, 64*1024+1, true),
			Entry("accepts a default at the limit", false, 64*1024, false),
			Entry("rejects a default over the limit", false, 64*1024+1, true),
		)

		It("canonicalizes BMaaS SSH-key catalog policies as full SecretReferences", func() {
			secrets, err := dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			secret, err := secrets.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "catalog-shared-ssh-key",
					Tenant: auth.SharedTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-full-ssh-key"}.Build(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
							Locked: privatev1.SecretReference_builder{
								Id:   secret.GetObject().GetId(),
								Name: secret.GetObject().GetMetadata().GetName(), Tenant: "shared",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound),
				"a shared locked key could never be consumed by an instance")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))

			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id: "catalog-ssh-key-project",
				Metadata: privatev1.Metadata_builder{
					Name:   "catalog-ssh-key-project",
					Tenant: testTenant,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			projectSecret, err := secrets.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:    "catalog-project-ssh-key",
					Tenant:  testTenant,
					Project: "catalog-ssh-key-project",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			projectResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "catalog-project-full-ssh-key"}.Build(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{Locked: privatev1.SecretReference_builder{
							Id: projectSecret.GetObject().GetId(), Project: "catalog-ssh-key-project",
						}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			projectStored := projectResponse.GetObject().GetFields().GetSshKey().GetLocked()
			Expect(projectStored.GetId()).To(Equal(projectSecret.GetObject().GetId()))
			Expect(projectStored.GetName()).To(Equal("catalog-project-ssh-key"))
			Expect(projectStored.GetProject()).To(Equal("catalog-ssh-key-project"))
			Expect(projectStored.GetTenant()).ToNot(Equal("shared"))
		})

		It("rejects a tenant writer's protected SSH-key policy mode change and preserves it", func() {
			seedTenantProject(testTenant, "system")
			secretID := fmt.Sprintf("bare-metal-catalog-protected-key-%s", uuid.NewString()[:8])
			_, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id: secretID,
				Metadata: privatev1.Metadata_builder{
					Name: secretID, Tenant: testTenant, Project: "system",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			created, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("protected-%s", uuid.NewString()[:8])}.Build(),
					Title:    "Protected SSH key policy item",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
							Locked: privatev1.SecretReference_builder{Name: secretID, Project: "system"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			originalPolicy := proto.Clone(created.GetObject().GetFields().GetSshKey()).(*privatev1.FullSecretReferenceFieldPolicy)

			restrictedTenancy := auth.NewMockTenancyLogic(gomock.NewController(GinkgoT()))
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(collections.NewSet(testTenant), nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).AnyTimes()
			restrictedServer, err := NewPrivateBareMetalInstanceCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())

			sameReference := proto.Clone(originalPolicy.GetLocked()).(*privatev1.SecretReference)
			_, err = restrictedServer.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id: created.GetObject().GetId(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
							Editable: privatev1.EditableFullSecretReferenceField_builder{DefaultValue: sameReference}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fields.ssh_key"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))

			stored, err := server.Get(ctx, privatev1.BareMetalInstanceCatalogItemsGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetFields().GetSshKey(), originalPolicy)).To(BeTrue())
		})

		DescribeTable("rejects invalid BMaaS SSH-key catalog references", func(reference *privatev1.SecretReference, expected grpccodes.Code) {
			_, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("catalog-invalid-ssh-key-%s", uuid.NewString()[:8])}.Build(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{Locked: reference}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(expected))
		},
			Entry("missing", privatev1.SecretReference_builder{Name: "missing-catalog-key"}.Build(), grpccodes.NotFound),
			Entry("missing id and name pair", privatev1.SecretReference_builder{Id: "missing-id", Name: "different-name"}.Build(), grpccodes.NotFound),
		)

		DescribeTable("keeps bare-metal catalog user-data Secrets restricted to USER_DATA", func(secretType privatev1.SecretType, invalid bool) {
			secrets, err := dao.NewGenericDAO[*privatev1.Secret]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).NotTo(HaveOccurred())
			secret, err := secrets.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: "bare-metal-userdata", Tenant: testTenant}.Build(),
				Type:     secretType, Data: map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")},
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{Name: "bare-metal-secret-catalog", Tenant: testTenant}.Build(),
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						UserDataSource: privatev1.UserDataSourceFieldPolicy_builder{Locked: privatev1.UserDataSource_builder{
							Secret: privatev1.SecretLocalReference_builder{Id: secret.GetObject().GetId()}.Build(),
						}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			if invalid {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("expected SECRET_TYPE_USER_DATA"))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
		},
			Entry("accepts regular user data", privatev1.SecretType_SECRET_TYPE_USER_DATA, false),
			Entry("rejects Windows user data", privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, true),
		)

		DescribeTable("validates user-data policy on Create", func(policy *privatev1.UserDataSourceFieldPolicy, invalid bool) {
			response, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:    "User data policy",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						UserDataSource: policy,
					}.Build(),
				}.Build(),
			}.Build())
			if invalid {
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("user_data"))
				Expect(status.Message()).To(ContainSubstring("no behavior"))
				return
			}
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
		},
			Entry("rejects a policy without behavior", privatev1.UserDataSourceFieldPolicy_builder{}.Build(), true),
			Entry("accepts a locked value", privatev1.UserDataSourceFieldPolicy_builder{Locked: privatev1.UserDataSource_builder{Inline: proto.String("#cloud-config")}.Build()}.Build(), false),
			Entry("accepts editable input without a default", privatev1.UserDataSourceFieldPolicy_builder{Editable: privatev1.EditableUserDataSourceField_builder{}.Build()}.Build(), false),
		)

		It("Rejects update that introduces non-editable field without default", func() {
			createResponse, err := server.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Title:    "Valid catalog item",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: "my-template-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
					Id: id,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			_, err = server.Update(ctx, privatev1.BareMetalInstanceCatalogItemsUpdateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Id: id,
					Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
						UserDataSource: privatev1.UserDataSourceFieldPolicy_builder{}.Build(),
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
			Expect(status.Message()).To(ContainSubstring("user_data"))
			Expect(status.Message()).To(ContainSubstring("oneof"))
		})

	})
})

var _ = Describe("Bare Metal Instance Catalog Item policy application", func() {
	It("applies every Bare Metal policy and deep-clones lists and messages", func() {
		instanceType := privatev1.BareMetalInstanceTypeReference_builder{Id: "host-id", Name: "host", Tenant: "shared"}.Build()
		diskImage := privatev1.DiskImageReference_builder{Id: "image-id", Name: "disk-image"}.Build()
		attachment := privatev1.BareMetalNetworkAttachment_builder{
			Subnet:         policyTestSubnet("bare-metal-subnet"),
			SecurityGroups: []*privatev1.SecurityGroupLocalReference{policyTestSecurityGroup("bare-metal-security-group")},
		}.Build()
		userData := "bare-metal-user-data"
		runStrategy := privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS
		autoExternalIP := false

		fields := privatev1.BareMetalInstanceCatalogItemFields_builder{
			UserDataSource: privatev1.UserDataSourceFieldPolicy_builder{
				Locked: privatev1.UserDataSource_builder{Inline: &userData}.Build(),
			}.Build(),
			RunStrategy: privatev1.BareMetalInstanceRunStrategyFieldPolicy_builder{Locked: &runStrategy}.Build(),
			NetworkAttachments: privatev1.BareMetalNetworkAttachmentListFieldPolicy_builder{
				Locked: privatev1.BareMetalNetworkAttachmentList_builder{Items: []*privatev1.BareMetalNetworkAttachment{nil, attachment}}.Build(),
			}.Build(),
			AutoExternalIpAttachment: privatev1.BoolFieldPolicy_builder{Locked: &autoExternalIP}.Build(),
			InstanceType:             privatev1.BareMetalInstanceTypeReferenceFieldPolicy_builder{Locked: instanceType}.Build(),
			DiskImage:                privatev1.DiskImageReferenceFieldPolicy_builder{Locked: diskImage}.Build(),
		}.Build()
		item := privatev1.BareMetalInstanceCatalogItem_builder{Fields: fields}.Build()
		spec := &privatev1.BareMetalInstanceSpec{}

		Expect(applyBareMetalInstanceCatalogItemPolicies(spec, item.GetFields())).To(Succeed())
		Expect(spec.GetUserDataSource().GetInline()).To(Equal(userData))
		Expect(spec.GetRunStrategy()).To(Equal(runStrategy))
		Expect(spec.GetNetworkAttachments()).To(HaveLen(2))
		Expect(spec.GetNetworkAttachments()[0]).To(BeNil())
		Expect(spec.GetNetworkAttachments()[1]).NotTo(BeIdenticalTo(attachment))
		Expect(spec.GetAutoExternalIpAttachment()).To(BeFalse())
		Expect(spec.GetInstanceType()).NotTo(BeIdenticalTo(instanceType))
		Expect(spec.GetInstanceType().GetName()).To(Equal(instanceType.GetName()))
		Expect(spec.GetInstanceType().GetTenant()).To(Equal("shared"))
		Expect(spec.GetDiskImage()).NotTo(BeIdenticalTo(diskImage))

		spec.GetNetworkAttachments()[1].GetSubnet().SetName("changed")
		spec.GetNetworkAttachments()[1].GetSecurityGroups()[0].SetName("changed")
		spec.GetInstanceType().SetName("changed")
		spec.GetDiskImage().SetName("changed")
		Expect(attachment.GetSubnet().GetName()).To(Equal("bare-metal-subnet"))
		Expect(attachment.GetSecurityGroups()[0].GetName()).To(Equal("bare-metal-security-group"))
		Expect(instanceType.GetName()).To(Equal("host"))
		Expect(diskImage.GetName()).To(Equal("disk-image"))
	})

	It("defers attachment type validation for an editable type without a default", func() {
		template := privatev1.BareMetalInstanceTemplate_builder{
			InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
				Id: "template-type",
			}.Build(),
		}.Build()
		policy := privatev1.BareMetalInstanceTypeReferenceFieldPolicy_builder{
			Editable: privatev1.EditableBareMetalInstanceTypeReferenceField_builder{}.Build(),
		}.Build()

		ref, source, err := effectiveBareMetalInstanceTypeReference(template, policy)
		Expect(err).ToNot(HaveOccurred())
		Expect(ref).To(BeNil())
		Expect(source).To(BeEmpty())
	})
})
