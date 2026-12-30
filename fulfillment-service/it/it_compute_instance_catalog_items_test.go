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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var _ = Describe("Compute Instance Catalog Items", Label("catalog-items", "area:vmaas"), func() {
	Context("Boot volume minimum", func() {
		const undersizedBootVolume = "This disk image requires at least 30 GiB. The boot volume is set to 20 GiB."
		var launchConn *grpc.ClientConn
		var tenant string
		var project string
		var network resourceNetworkFixture

		setupDirectLaunch := func(ctx context.Context) {
			GinkgoHelper()
			launchConn = tool.ExternalView().AdminConn()
			tenant = usersGroup
			project = createCatalogItemProjectFixture(ctx, tenant)
			network = createNetworkFixture(ctx, tenant, project)
		}

		setupTenantLaunch := func(ctx context.Context) {
			GinkgoHelper()
			tenant, _ = createCatalogItemTenantAdminFixture(ctx)
			launchConn = createCatalogItemMemberFixture(ctx, tenant)
			project = ""
			network = createNetworkFixture(ctx, tenant, project)
		}

		createAndList := func(ctx context.Context, spec *publicv1.ComputeInstanceSpec) ([]*publicv1.ComputeInstance, error) {
			GinkgoHelper()
			client := publicv1.NewComputeInstancesClient(launchConn)
			name := resourceFixtureName()
			spec.SetNetworkAttachments([]*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()})
			created, createErr := client.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: name, Tenant: tenant, Project: project}.Build(),
					Spec:     spec,
				}.Build(),
			}.Build())
			if createErr == nil {
				id := created.GetObject().GetId()
				Expect(id).NotTo(BeEmpty())
				deferComputeInstanceDeletion(id, launchConn)
			}
			filter := fmt.Sprintf("this.metadata.name == %q && this.metadata.tenant == %q", name, tenant)
			if project != "" {
				filter += fmt.Sprintf(" && this.metadata.project == %q", project)
			}
			admin := publicv1.NewComputeInstancesClient(tool.ExternalView().AdminConn())
			listed, err := admin.List(ctx, publicv1.ComputeInstancesListRequest_builder{
				Filter: &filter,
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			return listed.GetItems(), createErr
		}

		expectAccepted := func(ctx context.Context, spec *publicv1.ComputeInstanceSpec, imageID string, sizeGiB int32) {
			GinkgoHelper()
			items, err := createAndList(ctx, spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(items).To(HaveLen(1))
			Expect(items[0].GetSpec().GetDiskImage().GetId()).To(Equal(imageID))
			Expect(items[0].GetSpec().GetBootDisk().GetSizeGib()).To(Equal(sizeGiB))
			client := publicv1.NewComputeInstancesClient(launchConn)
			stored, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: items[0].GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(imageID))
			Expect(stored.GetObject().GetSpec().GetBootDisk().GetSizeGib()).To(Equal(sizeGiB))
		}

		expectRejected := func(ctx context.Context, spec *publicv1.ComputeInstanceSpec, message string) {
			GinkgoHelper()
			items, err := createAndList(ctx, spec)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			Expect(status.Convert(err).Message()).To(Equal(message))
			Expect(items).To(BeEmpty())
		}

		It("enforces the minimum for normal direct template launches", func(ctx context.Context) {
			setupDirectLaunch(ctx)
			image := registerBootVolumeImageFixture(ctx, new(int32(30)))
			template := createComputeInstanceBootDiskTemplateFixture(ctx, image.GetId(), 40, nil)
			launch := func(sizeGiB int32) *publicv1.ComputeInstanceSpec {
				return publicv1.ComputeInstanceSpec_builder{
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					BootDisk: publicv1.ComputeInstanceDisk_builder{SizeGib: &sizeGiB}.Build(),
				}.Build()
			}
			expectRejected(ctx, launch(20), undersizedBootVolume)
			expectAccepted(ctx, launch(30), image.GetId(), 30)
			expectAccepted(ctx, launch(40), image.GetId(), 40)
		})

		It("launches from legacy and newly registered images that omit the minimum", func(ctx context.Context) {
			setupDirectLaunch(ctx)
			legacy := createDiskImageFixture(ctx, "shared", resourceFixtureName())
			id, err := uuid.Parse(legacy.GetId())
			Expect(err).NotTo(HaveOccurred())
			query := fmt.Sprintf(`select data::text from disk_images where id='%s'`, id)
			legacyJSON, err := tool.runCommand(ctx, kubectlCmd, "exec", "-n", "osac-infra", "deployment/postgres", "-c", "server", "--",
				"psql", "-U", "postgres", "-d", "osac_service", "-Atqc", query)
			Expect(err).NotTo(HaveOccurred())
			Expect(bytes.TrimSpace(legacyJSON)).NotTo(BeEmpty())
			Expect(string(legacyJSON)).NotTo(ContainSubstring(`"minimum_boot_volume_size_gib"`))
			newImage := registerBootVolumeImageFixture(ctx, nil)
			template := createComputeInstanceBootDiskTemplateFixture(ctx, legacy.GetId(), 20, nil)

			images := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
			for _, imageID := range []string{legacy.GetId(), newImage.GetId()} {
				request := publicv1.DiskImagesGetRequest_builder{Id: imageID}.Build()
				before, err := images.Get(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(before.GetObject().GetSpec().HasMinimumBootVolumeSizeGib()).To(BeFalse())
				expectAccepted(ctx, publicv1.ComputeInstanceSpec_builder{
					Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					DiskImage: publicv1.DiskImageReference_builder{Id: imageID, Tenant: "shared"}.Build(),
				}.Build(), imageID, 20)
				after, err := images.Get(ctx, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(after.GetObject().GetSpec().HasMinimumBootVolumeSizeGib()).To(BeFalse())
				Expect(after.GetObject().GetMetadata().GetVersion()).To(Equal(before.GetObject().GetMetadata().GetVersion()))
			}
		})

		It("checks the effective catalog defaults and permitted overrides", func(ctx context.Context) {
			setupTenantLaunch(ctx)
			image := registerBootVolumeImageFixture(ctx, new(int32(30)))
			alternate := registerBootVolumeImageFixture(ctx, new(int32(50)))
			template := createComputeInstanceBootDiskTemplateFixture(ctx, image.GetId(), 20, nil)
			imageRef := publicv1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build()
			alternateRef := publicv1.DiskImageReference_builder{Id: alternate.GetId(), Tenant: "shared"}.Build()
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: tenant}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Editable: publicv1.EditableDiskImageReferenceField_builder{DefaultValue: imageRef}.Build(),
					}.Build(),
					BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
						SizeGib: publicv1.Int32FieldPolicy_builder{
							Editable: publicv1.EditableInt32Field_builder{DefaultValue: new(int32(40))}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			launch := func(imageRef *publicv1.DiskImageReference, sizeGiB *int32) *publicv1.ComputeInstanceSpec {
				spec := publicv1.ComputeInstanceSpec_builder{
					CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId()}.Build(),
					DiskImage:   imageRef,
				}.Build()
				if sizeGiB != nil {
					spec.SetBootDisk(publicv1.ComputeInstanceDisk_builder{SizeGib: sizeGiB}.Build())
				}
				return spec
			}
			expectAccepted(ctx, launch(nil, nil), image.GetId(), 40)
			expectRejected(ctx, launch(nil, new(int32(20))), undersizedBootVolume)
			expectRejected(ctx, launch(alternateRef, nil),
				"This disk image requires at least 50 GiB. The boot volume is set to 40 GiB.")
			expectAccepted(ctx, launch(alternateRef, new(int32(50))), alternate.GetId(), 50)
		})

		It("rejects an undersized template default after the catalog item saves", func(ctx context.Context) {
			setupTenantLaunch(ctx)
			image := registerBootVolumeImageFixture(ctx, new(int32(30)))
			template := createComputeInstanceBootDiskTemplateFixture(ctx, image.GetId(), 20, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: tenant}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Locked: publicv1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build(),
					}.Build(),
					BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
						SizeGib: publicv1.Int32FieldPolicy_builder{Editable: publicv1.EditableInt32Field_builder{}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(item.GetId()).NotTo(BeEmpty())
			expectRejected(ctx, publicv1.ComputeInstanceSpec_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId()}.Build(),
			}.Build(), undersizedBootVolume)
		})
	})

	Context("Provisioning and field governance", func() {
		It("allows a tenant admin to change boot disk size when the protected SSH key is unchanged", func(ctx context.Context) {
			tenant, tenantAdminConn := createCatalogItemTenantAdminFixture(ctx)
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			sshKeySecret := createCatalogItemSystemSSHKeySecretFixture(ctx, tenant)
			item := createPrivateComputeInstanceCatalogItemFixture(ctx, publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: tenant}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{
						Locked: publicv1.SecretReference_builder{Id: sshKeySecret, Project: auth.SystemProjectName}.Build(),
					}.Build(),
				}.Build(),
			}.Build())

			publicCatalogItems := publicv1.NewComputeInstanceCatalogItemsClient(tenantAdminConn)
			_, err := publicCatalogItems.Update(ctx,
				publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
					Object: publicv1.ComputeInstanceCatalogItem_builder{
						Id: item.GetId(),
						Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
							BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
								SizeGib: publicv1.Int32FieldPolicy_builder{
									Editable: publicv1.EditableInt32Field_builder{DefaultValue: new(int32(40))}.Build(),
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask("fields.boot_disk.size_gib"),
				}.Build())
			Expect(err).NotTo(HaveOccurred())

			storedPublic, err := publicCatalogItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(storedPublic.GetObject().GetFields().GetBootDisk().GetSizeGib().GetEditable().GetDefaultValue()).
				To(Equal(int32(40)), "the boot-disk update must be persisted")

			storedPrivate, err := privatev1.NewComputeInstanceCatalogItemsClient(tool.InternalView().AdminConn()).Get(ctx,
				privatev1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(storedPrivate.GetObject().GetFields().GetSshKey().GetLocked(), item.GetFields().GetSshKey().GetLocked())).
				To(BeTrue(), "the protected SSH-key reference must remain unchanged")
		})

		It("materializes typed policies before Template defaults and persists explicit scalar presence", func(ctx context.Context) {
			By("creating a tenant catalog item that fixes some VM settings and lets users choose others")
			network := createNetworkFixture(ctx, usersGroup, "")
			instanceType := createComputeInstanceTypeFixture(ctx)
			image := createDiskImageFixture(ctx, "shared", resourceFixtureName())
			overrideImage := createDiskImageFixture(ctx, "shared", resourceFixtureName())
			tier := createCatalogItemStorageTierFixture(ctx)
			template := createComputeInstanceTemplateFixture(ctx, privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				BootDisk:    privatev1.ComputeInstanceDisk_builder{SizeGib: new(int32(10))}.Build(),
				RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
			}.Build(), computeInstanceCatalogItemParameterDefinitions())
			fields := publicv1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: publicv1.InstanceTypeReference_builder{Id: instanceType, Tenant: "shared"}.Build(),
				}.Build(),
				DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
					Editable: publicv1.EditableDiskImageReferenceField_builder{
						DefaultValue: publicv1.DiskImageReference_builder{Name: image.GetMetadata().GetName(), Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
				UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{Locked: publicv1.UserDataSource_builder{Inline: new("")}.Build()}.Build(),
				RunStrategy: publicv1.ComputeInstanceRunStrategyFieldPolicy_builder{
					Editable: publicv1.EditableComputeInstanceRunStrategyField_builder{}.Build(),
				}.Build(),

				BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: publicv1.Int32FieldPolicy_builder{
						Editable: publicv1.EditableInt32Field_builder{DefaultValue: new(int32(30))}.Build(),
					}.Build(),
					StorageTier: publicv1.StorageTierReferenceFieldPolicy_builder{
						Locked: publicv1.StorageTierReference_builder{Id: tier}.Build(),
					}.Build(),
				}.Build(),

				AdditionalDisks: publicv1.ComputeInstanceDiskListFieldPolicy_builder{
					Editable: publicv1.EditableComputeInstanceDiskList_builder{
						DefaultValue: publicv1.ComputeInstanceDiskList_builder{
							Items: []*publicv1.ComputeInstanceDisk{
								publicv1.ComputeInstanceDisk_builder{
									SizeGib:     new(int32(50)),
									StorageTier: publicv1.StorageTierReference_builder{Id: tier}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),

				NetworkAttachments: publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
					Locked: publicv1.ComputeNetworkAttachmentList_builder{Items: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()}}.Build(),
				}.Build(),
				AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
			}.Build()

			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:           publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published:          true,
				Fields:             fields,
				TemplateParameters: catalogItemParameterPolicies(),
			}.Build())

			By("creating a VM with caller-selected disk inputs")
			request := publicv1.ComputeInstanceSpec_builder{
				DiskImage:   publicv1.DiskImageReference_builder{Id: overrideImage.GetId(), Tenant: "shared"}.Build(),
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				BootDisk:    publicv1.ComputeInstanceDisk_builder{SizeGib: new(int32(100))}.Build(),
				AdditionalDisks: publicv1.ComputeInstanceDiskList_builder{Items: []*publicv1.ComputeInstanceDisk{
					publicv1.ComputeInstanceDisk_builder{
						SizeGib:     new(int32(70)),
						StorageTier: publicv1.StorageTierReference_builder{Id: tier}.Build(),
					}.Build(),
				}}.Build(),
				TemplateParameters: map[string]*anypb.Any{"size": catalogItemParameterValue(wrapperspb.Int32(0))},
			}.Build()
			created, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), request)
			Expect(err).NotTo(HaveOccurred())

			By("checking the stored VM's materialized policies and Template inputs")
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			response, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			spec := response.GetObject().GetSpec()
			Expect(spec.GetInstanceType().GetId()).To(Equal(instanceType))
			Expect(spec.GetInstanceType().GetTenant()).To(Equal("shared"))
			Expect(spec.GetDiskImage().GetId()).To(Equal(overrideImage.GetId()))
			Expect(spec.GetDiskImage().GetTenant()).To(Equal("shared"))
			Expect(spec.GetUserDataSource().HasInline()).To(BeTrue())
			Expect(spec.GetUserDataSource().GetInline()).To(BeEmpty())
			Expect(spec.HasAutoExternalIpAttachment()).To(BeTrue())
			Expect(spec.GetAutoExternalIpAttachment()).To(BeFalse())
			Expect(spec.GetBootDisk().GetSizeGib()).To(Equal(int32(100)))
			Expect(spec.GetBootDisk().GetStorageTier().GetId()).To(Equal(tier))
			Expect(spec.GetAdditionalDisks().GetItems()).To(HaveLen(1))
			Expect(spec.GetAdditionalDisks().GetItems()[0].GetSizeGib()).To(Equal(int32(70)))
			Expect(spec.GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(network.subnetID))
			Expect(spec.GetNetworkAttachments()[0].GetSecurityGroups()[0].GetId()).To(Equal(network.securityGroupID))
			Expect(spec.GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
			Expect(proto.Equal(spec.GetTemplateParameters()["enabled"], catalogItemParameterValue(wrapperspb.Bool(false)))).To(BeTrue())
			Expect(proto.Equal(spec.GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(0)))).To(BeTrue())
			Expect(proto.Equal(spec.GetTemplateParameters()["ordinary"], catalogItemParameterValue(wrapperspb.String("template")))).To(BeTrue())
			Expect(spec.GetTemplate().GetId()).To(Equal(template))
			By("rejecting explicit locked inputs without persisting partially resolved candidates")
			type invalidInput struct {
				name string
				set  func(*publicv1.ComputeInstanceSpec)
			}
			inputs := []invalidInput{
				{
					name: "identical InstanceType",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.SetInstanceType(publicv1.InstanceTypeReference_builder{Id: instanceType, Tenant: "shared"}.Build())
					},
				},
				{
					name: "empty user data",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.SetUserDataSource(publicv1.UserDataSource_builder{Inline: new("")}.Build())
					},
				},
				{
					name: "false external IP",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.SetAutoExternalIpAttachment(false)
					},
				},
				{
					name: "identical storage tier",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.GetBootDisk().SetStorageTier(publicv1.StorageTierReference_builder{Id: tier}.Build())
					},
				},
				{
					name: "identical network",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.SetNetworkAttachments([]*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()})
					},
				},
				{
					name: "locked parameter",
					set: func(s *publicv1.ComputeInstanceSpec) {
						s.GetTemplateParameters()["enabled"] = catalogItemParameterValue(wrapperspb.Bool(false))
					},
				},
			}
			for _, input := range inputs {
				By(input.name)
				candidate := proto.Clone(request).(*publicv1.ComputeInstanceSpec)
				input.set(candidate)
				name := resourceFixtureName()
				_, err = client.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
					Object: publicv1.ComputeInstance_builder{
						Metadata: publicv1.Metadata_builder{Name: name}.Build(),
						Spec:     candidate,
					}.Build(),
				}.Build())
				expectCatalogItemStatusCode(err, codes.InvalidArgument)
				list, e := client.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
				Expect(e).NotTo(HaveOccurred())
				Expect(list.GetItems()).To(BeEmpty())
			}
			By("using catalog item defaults when editable collections and numeric fields are omitted")
			defaulted, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			persistedDefaults, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: defaulted.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			defaulted = persistedDefaults.GetObject()
			Expect(defaulted.GetSpec().GetDiskImage().GetId()).To(Equal(image.GetId()))
			Expect(proto.Equal(defaulted.GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(20)))).To(BeTrue())
			Expect(defaulted.GetSpec().GetBootDisk().GetSizeGib()).To(Equal(int32(30)))
			Expect(defaulted.GetSpec().GetAdditionalDisks().GetItems()[0].GetSizeGib()).To(Equal(int32(50)))
			explicitEmpty, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
				CatalogItem:     publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				AdditionalDisks: publicv1.ComputeInstanceDiskList_builder{}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			persistedExplicitEmpty, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: explicitEmpty.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(persistedExplicitEmpty.GetObject().GetSpec().GetAdditionalDisks().GetItems()).To(BeEmpty())
			By("applying the catalog item's explicitly empty disk list instead of its earlier default")
			_, err = publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn()).Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						AdditionalDisks: publicv1.ComputeInstanceDiskListFieldPolicy_builder{Locked: publicv1.ComputeInstanceDiskList_builder{}.Build()}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.additional_disks"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			emptyDisks, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			persistedEmptyDisks, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: emptyDisks.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(persistedEmptyDisks.GetObject().GetSpec().GetAdditionalDisks().GetItems()).To(BeEmpty())
			_, err = createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)

		})
		It("rejects an unresolved required instance type and accepts an editable caller value", func(ctx context.Context) {
			network := createNetworkFixture(ctx, usersGroup, "")
			instanceType := createComputeInstanceTypeFixture(ctx)
			image := createDiskImageFixture(ctx, "shared", resourceFixtureName())
			tier := createCatalogItemStorageTierFixture(ctx)
			template := createComputeInstanceTemplateFixture(ctx, privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				DiskImage: privatev1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build(),
				BootDisk: privatev1.ComputeInstanceDisk_builder{
					SizeGib:     new(int32(30)),
					StorageTier: privatev1.StorageTierReference_builder{Id: tier}.Build(),
				}.Build(),
				RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
			}.Build(), nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
						Editable: publicv1.EditableInstanceTypeReferenceField_builder{}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			name := resourceFixtureName()
			spec := publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			}.Build()
			_, err := client.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec:     spec,
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			Expect(status.Convert(err).Message()).To(ContainSubstring("instance_type"))
			listed, err := client.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			spec.SetInstanceType(publicv1.InstanceTypeReference_builder{Id: instanceType, Tenant: "shared"}.Build())
			created, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(err).NotTo(HaveOccurred())
			persisted, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(persisted.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal(instanceType))
		})
		It("validates dry-run candidates and direct provisioning without networking or persistence side effects", func(ctx context.Context) {
			By("creating a shared catalog item with user-data and external-IP defaults")
			network := createNetworkFixture(ctx, usersGroup, "")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{
						Editable: publicv1.EditableUserDataSourceField_builder{DefaultValue: publicv1.UserDataSource_builder{Inline: new("catalog item")}.Build()}.Build(),
					}.Build(),
					AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{
						Editable: publicv1.EditableBoolField_builder{DefaultValue: new(true)}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			externalIPs := privatev1.NewExternalIPsClient(tool.InternalView().AdminConn())
			before, e := externalIPs.List(ctx, privatev1.ExternalIPsListRequest_builder{}.Build())
			Expect(e).NotTo(HaveOccurred())
			name := resourceFixtureName()
			spec := publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")

			By("validating a dry-run VM without storing it or allocating an external IP")
			result, e := client.Create(dry, publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec:     spec,
				}.Build(),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(result.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal("catalog item"))
			Expect(result.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
			listed, e := client.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			after, e := externalIPs.List(ctx, privatev1.ExternalIPsListRequest_builder{}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(after.GetTotal()).To(Equal(before.GetTotal()))

			By("rejecting a request that names both the catalog item and its Template")
			spec.SetTemplate(publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build())
			_, e = client.Create(dry, publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec:     spec,
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)

			By("creating directly from the Template with caller-supplied values")
			spec.ClearCatalogItem()
			spec.SetAutoExternalIpAttachment(false)
			spec.SetUserDataSource(publicv1.UserDataSource_builder{Inline: new("direct")}.Build())
			direct, e := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(e).NotTo(HaveOccurred())
			Expect(direct.GetSpec().HasCatalogItem()).To(BeFalse())
			Expect(direct.GetSpec().GetUserDataSource().GetInline()).To(Equal("direct"))

			By("rejecting creation without a Catalog Item or Template")
			spec.ClearTemplate()
			_, e = createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
		})
		It("validates caller compatibility and checks readiness again after policy materialization", func(ctx context.Context) {
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			network := createNetworkFixture(ctx, usersGroup, "")
			other := createNetworkInClassFixture(ctx, usersGroup, "", network.networkClassID)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					NetworkAttachments: publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
						Editable: publicv1.EditableComputeNetworkAttachmentList_builder{
							DefaultValue: publicv1.ComputeNetworkAttachmentList_builder{Items: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()}}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			bad := network.computeInstanceAttachment()
			bad.SetSecurityGroups([]*publicv1.SecurityGroupLocalReference{
				publicv1.SecurityGroupLocalReference_builder{Id: other.securityGroupID}.Build(),
			})
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						NetworkAttachments: []*publicv1.ComputeNetworkAttachment{bad},
					}.Build(),
				}.Build(),
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			_, err := client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			request.GetObject().GetSpec().SetNetworkAttachments(nil)
			setCatalogItemSubnetFixtureState(ctx, network.subnetID, privatev1.SubnetState_SUBNET_STATE_PENDING)
			_, err = client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
		})

		It("allows a Secret source to replace an inline catalog default", func(ctx context.Context) {
			secret := createCatalogItemUserDataSecretFixture(ctx, usersGroup)
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{
						Editable: publicv1.EditableUserDataSourceField_builder{DefaultValue: publicv1.UserDataSource_builder{Inline: new("#cloud-config\n")}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						UserDataSource:     publicv1.UserDataSource_builder{Secret: publicv1.SecretLocalReference_builder{Id: secret}.Build()}.Build(),
						NetworkAttachments: []*publicv1.ComputeNetworkAttachment{createNetworkFixture(ctx, usersGroup, "").computeInstanceAttachment()},
					}.Build(),
				}.Build(),
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			response, err := client.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret))
			Expect(response.GetObject().GetSpec().GetUserDataSource().HasInline()).To(BeFalse())
		})
		DescribeTable("accepts subnets in the VM's project and rejects subnets in other projects", func(ctx context.Context, createFromCatalogItem, subnetFromOtherProject bool, expectedCode codes.Code) {
			vmProject := createCatalogItemProjectFixture(ctx, usersGroup)
			otherProject := createCatalogItemProjectFixture(ctx, usersGroup)
			vmProjectNetwork := createNetworkFixture(ctx, usersGroup, vmProject)
			otherProjectNetwork := createNetworkInClassFixture(ctx, usersGroup, otherProject, vmProjectNetwork.networkClassID)
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup, Project: vmProject}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
			}.Build())
			attachment := vmProjectNetwork.computeInstanceAttachment()
			if subnetFromOtherProject {
				attachment = otherProjectNetwork.computeInstanceAttachment()
			}
			spec := publicv1.ComputeInstanceSpec_builder{
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{attachment},
			}.Build()
			if createFromCatalogItem {
				spec.SetCatalogItem(publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build())
			} else {
				spec.SetTemplate(publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build())
			}
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().AdminConn())
			dryRunContext := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			result, err := client.Create(dryRunContext, publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup, Project: vmProject}.Build(),
					Spec:     spec,
				}.Build(),
			}.Build())
			if expectedCode != codes.OK {
				expectCatalogItemStatusCode(err, expectedCode)
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(result.GetObject().GetSpec().GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(vmProjectNetwork.subnetID))
		},
			Entry("accepts a same-project subnet via a direct Template", false, false, codes.OK),
			Entry("rejects a subnet from another project via a direct Template", false, true, codes.InvalidArgument),
			Entry("accepts a same-project subnet via a catalog item", true, false, codes.OK),
			Entry("rejects a subnet from another project via a catalog item", true, true, codes.InvalidArgument),
		)
		It("creates a VM through REST using a catalog item's SSH key and the requested subnet", func(ctx context.Context) {
			By("publishing a catalog item that sets the VM's SSH key")
			network := createNetworkFixture(ctx, usersGroup, "")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			sshKeySecret := createCatalogItemSystemSSHKeySecretFixture(ctx, usersGroup)
			catalogItem := publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{
						Locked: publicv1.SecretReference_builder{Id: sshKeySecret, Project: auth.SystemProjectName}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			_, err := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn()).Create(ctx,
				publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{Object: catalogItem}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			item := createPrivateComputeInstanceCatalogItemFixture(ctx, catalogItem)

			By("creating a VM through REST with a subnet in the request")
			body, err := json.Marshal(map[string]any{
				"metadata": map[string]any{"name": resourceFixtureName()},
				"spec": map[string]any{
					"catalog_item": map[string]any{"id": item.GetId()},
					"network_attachments": []any{
						map[string]any{
							"subnet":          map[string]any{"id": network.subnetID},
							"security_groups": []any{map[string]any{"id": network.securityGroupID}},
						},
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			request, err := http.NewRequestWithContext(
				ctx, http.MethodPost, "/api/fulfillment/v1/compute_instances", bytes.NewReader(body),
			)
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("Content-Type", "application/json")
			response, err := tool.ExternalView().UserClient().Do(request)
			Expect(err).NotTo(HaveOccurred())
			defer response.Body.Close()
			content, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.StatusCode).To(Equal(http.StatusOK), string(content))
			var created map[string]any
			Expect(json.Unmarshal(content, &created)).To(Succeed())
			id, ok := created["id"].(string)
			Expect(ok).To(BeTrue())
			deferComputeInstanceDeletion(id, tool.ExternalView().UserConn())

			By("reading the VM to check its Template, catalog item, SSH key, and subnet")
			stored, err := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Get(
				ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build(),
			)
			Expect(err).NotTo(HaveOccurred())
			spec := stored.GetObject().GetSpec()
			Expect(spec.GetTemplate().GetId()).To(Equal(template))
			Expect(spec.GetCatalogItem().GetId()).To(Equal(item.GetId()))
			Expect(spec.HasSshKey()).To(BeTrue(), "public reads must retain the configured SSH-key indicator")
			Expect(spec.GetSshKey().GetId()).To(BeEmpty(), "public reads must redact protected Secret references")
			privateStored, err := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn()).Get(
				ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build(),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(privateStored.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(sshKeySecret))
			Expect(spec.GetNetworkAttachments()).To(HaveLen(1))
			Expect(spec.GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(network.subnetID))
		})
	})
	Context("Template parameters", func() {
		It("changes parameter policies only for future provisioning and permits ungoverned structured input", func(ctx context.Context) {
			By("publishing a VM catalog item with a locked size and an ungoverned structured parameter")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, []*privatev1.ComputeInstanceTemplateParameterDefinition{
				privatev1.ComputeInstanceTemplateParameterDefinition_builder{Name: "size", Type: "type.googleapis.com/google.protobuf.Int32Value", Default: catalogItemParameterValue(wrapperspb.Int32(10))}.Build(),
				privatev1.ComputeInstanceTemplateParameterDefinition_builder{Name: "structured", Type: "type.googleapis.com/google.protobuf.Value"}.Build(),
			})
			network := createNetworkFixture(ctx, usersGroup, "")
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(), Published: true,
				TemplateParameters: map[string]*publicv1.TemplateParameterPolicy{"size": publicv1.TemplateParameterPolicy_builder{Locked: catalogItemParameterValue(wrapperspb.Int32(20))}.Build()},
			}.Build())
			structured := catalogItemParameterValue(structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"key": structpb.NewStringValue("value")}}))
			spec := publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
				TemplateParameters: map[string]*anypb.Any{"structured": structured},
			}.Build()
			first, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(err).NotTo(HaveOccurred())

			By("rejecting a caller override while size is locked")
			items := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			objects := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			request := publicv1.ComputeInstancesCreateRequest_builder{Object: publicv1.ComputeInstance_builder{Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(), Spec: spec}.Build()}.Build()
			spec.GetTemplateParameters()["size"] = catalogItemParameterValue(wrapperspb.Int32(30))
			_, err = objects.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)

			By("allowing caller input and a default after making size editable")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId(), TemplateParameters: map[string]*publicv1.TemplateParameterPolicy{
					"size": publicv1.TemplateParameterPolicy_builder{Editable: publicv1.EditableTemplateParameter_builder{DefaultValue: catalogItemParameterValue(wrapperspb.Int32(40))}.Build()}.Build(),
				}}.Build(), UpdateMask: catalogItemUpdateMask("template_parameters"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			overridden, err := objects.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(overridden.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(30)))).To(BeTrue())
			delete(spec.GetTemplateParameters(), "size")
			defaulted, err := objects.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(defaulted.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(40)))).To(BeTrue())

			By("falling back to the Template default after clearing the size policy")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId()}.Build(), UpdateMask: catalogItemUpdateMask("template_parameters"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			fallback, err := objects.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(fallback.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(10)))).To(BeTrue())

			By("keeping the original VM's resolved size and structured input")
			persisted, err := objects.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(persisted.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(20)))).To(BeTrue())
			Expect(proto.Equal(persisted.GetObject().GetSpec().GetTemplateParameters()["structured"], structured)).To(BeTrue())
		})

		It("distinguishes editable required input from Template defaults and invalid values", func(ctx context.Context) {
			By("publishing a VM catalog item that requires the enabled parameter in each request")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, computeInstanceCatalogItemParameterDefinitions())
			network := createNetworkFixture(ctx, usersGroup, "")
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				TemplateParameters: map[string]*publicv1.TemplateParameterPolicy{
					"enabled": publicv1.TemplateParameterPolicy_builder{
						Editable: publicv1.EditableTemplateParameter_builder{}.Build(),
					}.Build(),
					"size": publicv1.TemplateParameterPolicy_builder{
						Editable: publicv1.EditableTemplateParameter_builder{}.Build(),
					}.Build(),
				},
			}.Build())
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
					}.Build(),
				}.Build(),
			}.Build()
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")

			By("rejecting a VM request that omits the required parameter")
			_, err := client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)

			By("accepting caller input and applying the Template size default")
			request.GetObject().GetSpec().SetTemplateParameters(map[string]*anypb.Any{
				"enabled":  catalogItemParameterValue(wrapperspb.Bool(false)),
				"ordinary": catalogItemParameterValue(wrapperspb.String("user")),
			})
			response, err := client.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(response.GetObject().GetSpec().GetTemplateParameters()["size"], catalogItemParameterValue(wrapperspb.Int32(10)))).To(BeTrue())
			Expect(proto.Equal(response.GetObject().GetSpec().GetTemplateParameters()["ordinary"], catalogItemParameterValue(wrapperspb.String("user")))).To(BeTrue())

			By("rejecting malformed and unknown Template parameters")
			for _, tc := range []struct {
				name       string
				parameters map[string]*anypb.Any
			}{
				{
					name: "wrong parameter type",
					parameters: map[string]*anypb.Any{
						"enabled": catalogItemParameterValue(wrapperspb.String("false")),
					},
				},
				{
					name: "unknown parameter",
					parameters: map[string]*anypb.Any{
						"enabled": catalogItemParameterValue(wrapperspb.Bool(false)),
						"unknown": catalogItemParameterValue(wrapperspb.Bool(true)),
					},
				},
			} {
				By(tc.name)
				request.GetObject().GetSpec().SetTemplateParameters(tc.parameters)
				_, err = client.Create(dry, request)
				expectCatalogItemStatusCode(err, codes.InvalidArgument)
			}
		})
	})

	Context("Authoring and publication", func() {
		Context("Boot-disk minimums", func() {
			const (
				tooSmallFor30 = "The catalog boot disk is set to 20 GiB. The image requires at least 30 GiB. Increase the size or choose a compatible image."
				tooSmallFor50 = "The catalog boot disk is set to 40 GiB. The image requires at least 50 GiB. Increase the size or choose a compatible image."
			)
			imageReference := func(ctx context.Context, minimum *int32) *publicv1.DiskImageReference {
				GinkgoHelper()
				client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
				image := publicDiskImageFixtureObject(resourceFixtureName(), "shared")
				if minimum != nil {
					image.GetSpec().SetMinimumBootVolumeSizeGib(*minimum)
				}
				created, err := client.Create(ctx, publicv1.DiskImagesCreateRequest_builder{Object: image}.Build())
				Expect(err).NotTo(HaveOccurred())
				id := created.GetObject().GetId()
				deferPublicDiskImageDeletion(client, id)
				return publicv1.DiskImageReference_builder{Id: id}.Build()
			}
			editableImage := func(ref *publicv1.DiskImageReference) *publicv1.DiskImageReferenceFieldPolicy {
				return publicv1.DiskImageReferenceFieldPolicy_builder{
					Editable: publicv1.EditableDiskImageReferenceField_builder{DefaultValue: ref}.Build(),
				}.Build()
			}
			editableSize := func(size *int32) *publicv1.Int32FieldPolicy {
				return publicv1.Int32FieldPolicy_builder{
					Editable: publicv1.EditableInt32Field_builder{DefaultValue: size}.Build(),
				}.Build()
			}

			It("checks locked values and editable defaults on Create", func(ctx context.Context) {
				tenant, conn := createCatalogItemTenantAdminFixture(ctx)
				client := publicv1.NewComputeInstanceCatalogItemsClient(conn)
				template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
				tier := createCatalogItemStorageTierFixture(ctx)
				network := createNetworkFixture(ctx, tenant, "")
				image := imageReference(ctx, new(int32(30)))
				imageWithoutMinimum := imageReference(ctx, nil)
				lockedImage := publicv1.DiskImageReferenceFieldPolicy_builder{Locked: image}.Build()
				locked20 := publicv1.Int32FieldPolicy_builder{Locked: new(int32(20))}.Build()

				for _, tc := range []struct {
					name       string
					image      *publicv1.DiskImageReferenceFieldPolicy
					size       *publicv1.Int32FieldPolicy
					wantReject bool
				}{
					{"both locked below the minimum", lockedImage, locked20, true},
					{"only image locked below the minimum", lockedImage, editableSize(new(int32(20))), true},
					{"only size locked below the minimum", editableImage(image), locked20, true},
					{"both editable below the minimum", editableImage(image), editableSize(new(int32(20))), true},
					{"locked size equal to the minimum", lockedImage, publicv1.Int32FieldPolicy_builder{Locked: new(int32(30))}.Build(), false},
					{"editable size above the minimum", editableImage(image), editableSize(new(int32(40))), false},
					{"size without a default", lockedImage, editableSize(nil), false},
					{"image without a default", editableImage(nil), locked20, false},
					{"image without a minimum", publicv1.DiskImageReferenceFieldPolicy_builder{Locked: imageWithoutMinimum}.Build(), locked20, false},
				} {
					By(tc.name)
					name := resourceFixtureName()
					response, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
						Object: publicv1.ComputeInstanceCatalogItem_builder{
							Metadata: publicv1.Metadata_builder{Name: name}.Build(),
							Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
							Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
								DiskImage: tc.image,
								BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
									SizeGib: tc.size,
									StorageTier: publicv1.StorageTierReferenceFieldPolicy_builder{
										Locked: publicv1.StorageTierReference_builder{Id: tier}.Build(),
									}.Build(),
								}.Build(),
								NetworkAttachments: publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
									Locked: publicv1.ComputeNetworkAttachmentList_builder{
										Items: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
									}.Build(),
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build())
					if tc.wantReject {
						expectCatalogItemStatusCode(err, codes.InvalidArgument)
						Expect(status.Convert(err).Message()).To(Equal(tooSmallFor30))
					} else {
						Expect(err).NotTo(HaveOccurred())
						id := response.GetObject().GetId()
						deferResourceFixtureDeletion(func(ctx context.Context) error {
							_, err := client.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: id}.Build())
							return err
						}, nil)
					}
					list, err := client.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{
						Filter: new("this.metadata.name == '" + name + "'"),
					}.Build())
					Expect(err).NotTo(HaveOccurred())
					if tc.wantReject {
						Expect(list.GetItems()).To(BeEmpty())
						continue
					}
					Expect(list.GetItems()).To(HaveLen(1))
					Expect(list.GetItems()[0].GetId()).To(Equal(response.GetObject().GetId()))
					stored, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: response.GetObject().GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					fields := stored.GetObject().GetFields()
					Expect(proto.Equal(fields.GetBootDisk().GetSizeGib(), tc.size)).To(BeTrue())
					Expect(fields.GetDiskImage().HasLocked()).To(Equal(tc.image.HasLocked()))
					Expect(fields.GetDiskImage().HasEditable()).To(Equal(tc.image.HasEditable()))
					Expect(fields.GetDiskImage().GetLocked().GetId()).To(Equal(tc.image.GetLocked().GetId()))
					Expect(fields.GetDiskImage().GetEditable().GetDefaultValue().GetId()).To(Equal(tc.image.GetEditable().GetDefaultValue().GetId()))
				}
			})

			It("compares changed and retained policies before saving an Update", func(ctx context.Context) {
				_, conn := createCatalogItemTenantAdminFixture(ctx)
				client := publicv1.NewComputeInstanceCatalogItemsClient(conn)
				template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
				image30 := imageReference(ctx, new(int32(30)))
				image50 := imageReference(ctx, new(int32(50)))
				item := createComputeInstanceCatalogItemFixture(ctx, conn, publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Title:    "Original title",
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						DiskImage: editableImage(image30),
						BootDisk:  publicv1.ComputeInstanceBootDiskFieldPolicies_builder{SizeGib: editableSize(new(int32(40)))}.Build(),
					}.Build(),
				}.Build())
				get := func() *publicv1.ComputeInstanceCatalogItem {
					GinkgoHelper()
					res, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					return res.GetObject()
				}
				before := get()
				for _, tc := range []struct {
					name  string
					image *publicv1.DiskImageReferenceFieldPolicy
					size  *publicv1.Int32FieldPolicy
					error string
				}{
					{"size below the retained image minimum", nil, editableSize(new(int32(20))), tooSmallFor30},
					{"image minimum above the retained size", editableImage(image50), nil, tooSmallFor50},
					{"size equal to the retained image minimum", nil, editableSize(new(int32(30))), ""},
					{"size editable without a default", nil, editableSize(nil), ""},
				} {
					By(tc.name)
					fields := publicv1.ComputeInstanceCatalogItemFields_builder{DiskImage: tc.image}.Build()
					changedPath := "fields.disk_image"
					if tc.size != nil {
						fields.SetBootDisk(publicv1.ComputeInstanceBootDiskFieldPolicies_builder{SizeGib: tc.size}.Build())
						changedPath = "fields.boot_disk.size_gib"
					}
					_, err := client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
						Object:     publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId(), Title: tc.name, Fields: fields}.Build(),
						UpdateMask: catalogItemUpdateMask("title", changedPath),
					}.Build())
					after := get()
					if tc.error != "" {
						expectCatalogItemStatusCode(err, codes.InvalidArgument)
						Expect(status.Convert(err).Message()).To(Equal(tc.error))
						Expect(proto.Equal(before, after)).To(BeTrue())
						continue
					}
					Expect(err).NotTo(HaveOccurred())
					Expect(after.GetTitle()).To(Equal(tc.name))
					Expect(proto.Equal(after.GetFields().GetBootDisk().GetSizeGib(), tc.size)).To(BeTrue())
					Expect(proto.Equal(after.GetFields().GetDiskImage(), before.GetFields().GetDiskImage())).To(BeTrue())
					before = after
				}
			})
		})

		It("persists nested policy edits over REST without changing other fields", func(ctx context.Context) {
			const path = "/api/fulfillment/v1/compute_instance_catalog_items"
			request := func(method, target string, body map[string]any) map[string]any {
				GinkgoHelper()
				var payload io.Reader
				if body != nil {
					data, err := json.Marshal(body)
					Expect(err).NotTo(HaveOccurred())
					payload = bytes.NewReader(data)
				}
				req, err := http.NewRequestWithContext(ctx, method, target, payload)
				Expect(err).NotTo(HaveOccurred())
				if body != nil {
					req.Header.Set("Content-Type", "application/json")
				}
				response, err := tool.ExternalView().AdminClient().Do(req)
				Expect(err).NotTo(HaveOccurred())
				defer response.Body.Close()
				content, err := io.ReadAll(response.Body)
				Expect(err).NotTo(HaveOccurred())
				Expect(response.StatusCode).To(Equal(http.StatusOK), string(content))
				var result map[string]any
				Expect(json.Unmarshal(content, &result)).To(Succeed())
				return result
			}

			By("creating and reading project-aware policy values through REST")
			userConn := computeInstanceSSHKeyProjectUserConn(ctx, userUsername)
			projectAdminConn := computeInstanceSSHKeyProjectAdminConn(ctx)
			project := createComputeInstanceSSHKeyProjectFixture(ctx, usersGroup, projectAdminConn)
			grantComputeInstanceSSHKeyProjectAccess(ctx, usersGroup, project)
			secret := createComputeInstanceSSHKeySecretFixture(ctx, usersGroup, project, resourceFixtureName())
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			network := createNetworkFixture(ctx, usersGroup, "")
			created := request(http.MethodPost, path, map[string]any{
				"metadata":  map[string]any{"name": resourceFixtureName(), "tenant": usersGroup},
				"template":  map[string]any{"id": template, "tenant": "shared"},
				"published": true,
				"fields": map[string]any{
					"auto_external_ip_attachment": map[string]any{"locked": false},
					"ssh_key": map[string]any{
						"editable": map[string]any{"default_value": map[string]any{
							"name": secret.GetMetadata().GetName(), "project": project,
						}},
					},
				},
			})
			id, ok := created["id"].(string)
			Expect(ok).To(BeTrue())
			items := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			deferResourceFixtureDeletion(func(ctx context.Context) error {
				_, err := items.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{
					Id: id,
				}.Build())
				return err
			}, nil)

			// An explicitly set false value must remain present when the policy is read back.
			fields := request(http.MethodGet, path+"/"+id, nil)["fields"].(map[string]any)
			Expect(fields["auto_external_ip_attachment"]).To(Equal(map[string]any{"locked": false}))
			sshKeyPolicy := fields["ssh_key"].(map[string]any)
			editableSshKey := sshKeyPolicy["editable"].(map[string]any)
			defaultSshKey := editableSshKey["default_value"].(map[string]any)
			Expect(defaultSshKey["id"]).To(Equal(secret.GetId()))
			Expect(defaultSshKey["project"]).To(Equal(project))

			By("applying the named-project default through the public ComputeInstance API")
			createdInstance, err := createComputeInstanceFixture(ctx, userConn, publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: id, Tenant: usersGroup}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			stored, err := publicv1.NewComputeInstancesClient(userConn).Get(
				ctx, publicv1.ComputeInstancesGetRequest_builder{Id: createdInstance.GetId()}.Build(),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(secret.GetId()))
			Expect(stored.GetObject().GetSpec().GetSshKey().GetName()).To(Equal(secret.GetMetadata().GetName()))
			Expect(stored.GetObject().GetSpec().GetSshKey().GetProject()).To(Equal(project))
			Expect(stored.GetObject().GetSpec().GetSshKey().GetTenant()).ToNot(Equal("shared"))

			By("updating only the SSH-key policy through REST")
			request(http.MethodPatch, path+"/"+id+"?updateMask=fields.ssh_key", map[string]any{
				"id": id,
				"fields": map[string]any{
					"ssh_key": map[string]any{"locked": map[string]any{"id": secret.GetId(), "project": project}},
				},
			})
			// Read back to confirm the SSH-key policy changed and the external-IP setting did not.
			fields = request(http.MethodGet, path+"/"+id, nil)["fields"].(map[string]any)
			sshKeyPolicy = fields["ssh_key"].(map[string]any)
			lockedSshKey := sshKeyPolicy["locked"].(map[string]any)
			Expect(lockedSshKey["id"]).To(Equal(secret.GetId()))
			Expect(lockedSshKey["project"]).To(Equal(project))
			Expect(fields["auto_external_ip_attachment"]).To(Equal(map[string]any{"locked": false}))
		})

		It("lets a Tenant Admin publish governed items for members of that tenant", func(ctx context.Context) {
			By("creating an unpublished catalog item as a tenant admin")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			tenant, conn := createCatalogItemTenantAdminFixture(ctx)
			items := publicv1.NewComputeInstanceCatalogItemsClient(conn)
			owned := createComputeInstanceCatalogItemFixture(ctx, conn, publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			Expect(owned.GetMetadata().GetTenant()).To(Equal(tenant), "catalog item should belong to the tenant admin's tenant")

			By("publishing governed fields for members of the tenant")
			memberConn := createCatalogItemMemberFixture(ctx, tenant)
			memberItems := publicv1.NewComputeInstanceCatalogItemsClient(memberConn)
			By("confirming members can see an unpublished catalog item but cannot find it in published results")
			_, err := memberItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			drafts, err := memberItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(drafts.GetItems()).To(HaveLen(1))
			published, err := memberItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(published.GetItems()).To(BeEmpty())
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{Id: owned.GetId(), Published: true,
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						UserDataSource:           publicv1.UserDataSourceFieldPolicy_builder{Editable: publicv1.EditableUserDataSourceField_builder{DefaultValue: publicv1.UserDataSource_builder{Inline: new("tenant default")}.Build()}.Build()}.Build(),
						AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
					}.Build(),
				}.Build(), UpdateMask: catalogItemUpdateMask("published", "fields"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			visible, err := memberItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(visible.GetObject().GetFields().GetUserDataSource().GetEditable().GetDefaultValue().GetInline()).To(Equal("tenant default"))
			Expect(visible.GetObject().GetFields().GetAutoExternalIpAttachment().HasLocked()).To(BeTrue())
			Expect(visible.GetObject().GetFields().GetAutoExternalIpAttachment().GetLocked()).To(BeFalse())

			By("provisioning a VM as a member with an editable override")
			network := createNetworkFixture(ctx, tenant, "")
			spec := publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: owned.GetId(), Tenant: owned.GetMetadata().GetTenant()}.Build(),
				UserDataSource:     publicv1.UserDataSource_builder{Inline: new("member input")}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			}.Build()
			created, err := createComputeInstanceFixture(ctx, memberConn, spec)
			Expect(err).NotTo(HaveOccurred())
			objects := publicv1.NewComputeInstancesClient(memberConn)
			stored, err := objects.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(stored.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal("member input"))
			Expect(stored.GetObject().GetSpec().HasAutoExternalIpAttachment()).To(BeTrue())
			Expect(stored.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeFalse())

			By("hiding the tenant catalog item from an unrelated tenant")
			outsider := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().UserConn())
			_, err = outsider.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			hidden, err := outsider.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(hidden.GetItems()).To(BeEmpty())
			_, err = createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: owned.GetId(), Tenant: owned.GetMetadata().GetTenant()}.Build(),
			}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)

			By("denying catalog deletion to a tenant member")
			_, err = memberItems.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: owned.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.PermissionDenied)

			By("stopping new member provisioning after unpublishing")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ComputeInstanceCatalogItem_builder{Id: owned.GetId(), Published: false}.Build(),
				UpdateMask: catalogItemUpdateMask("published"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = createComputeInstanceFixture(ctx, memberConn, spec)
			expectCatalogItemStatusCode(err, codes.NotFound)
			_, err = memberItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: owned.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			unpublished, err := memberItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(unpublished.GetItems()).To(HaveLen(1))
			published, err = memberItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + owned.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(published.GetItems()).To(BeEmpty())
		})

		It("shows published shared catalog items to tenants without letting them edit the items", func(ctx context.Context) {
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			_, conn := createCatalogItemTenantAdminFixture(ctx)
			items := publicv1.NewComputeInstanceCatalogItemsClient(conn)
			user := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().UserConn())
			shared := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			Expect(shared.GetMetadata().GetTenant()).To(Equal("shared"))
			_, err := user.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: shared.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ComputeInstanceCatalogItem_builder{Id: shared.GetId(), Title: "Foreign edit"}.Build(),
				UpdateMask: catalogItemUpdateMask("title"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			listed, err := user.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + shared.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty())
			provider := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			_, err = provider.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ComputeInstanceCatalogItem_builder{Id: shared.GetId(), Published: true}.Build(),
				UpdateMask: catalogItemUpdateMask("published"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			listed, err = user.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + shared.GetId() + "' && this.published")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
		})
		It("updates a catalog item title and removes the item on deletion", func(ctx context.Context) {
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			name := resourceFixtureName()
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Title:    name,
			}.Build())
			client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			listed, err := client.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + item.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			Expect(listed.GetItems()[0].GetTitle()).To(Equal(name))

			By("updating the title and reading it back")
			_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object:     publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId(), Title: "Updated VM catalog item"}.Build(),
				UpdateMask: catalogItemUpdateMask("title"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			titled, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(titled.GetObject().GetTitle()).To(Equal("Updated VM catalog item"))

			By("deleting the catalog item and checking that it cannot be found")
			_, err = client.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			expectCatalogItemStatusCode(err, codes.NotFound)
			deleted, err := client.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.id == '" + item.GetId() + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(deleted.GetItems()).To(BeEmpty())
		})
		It("keeps unchanged policies and rejects invalid updates without saving partial changes", func(ctx context.Context) {
			By("creating a catalog item with two field policies")
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					UserDataSource:           publicv1.UserDataSourceFieldPolicy_builder{Locked: publicv1.UserDataSource_builder{Inline: new("initial")}.Build()}.Build(),
					AutoExternalIpAttachment: publicv1.BoolFieldPolicy_builder{Locked: new(false)}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())

			By("editing one policy while retaining the other")
			_, err := client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{
							Editable: publicv1.EditableUserDataSourceField_builder{DefaultValue: publicv1.UserDataSource_builder{Inline: new("edited")}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.user_data_source"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			before, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(before.GetObject().GetFields().GetAutoExternalIpAttachment().HasLocked()).To(BeTrue())
			Expect(before.GetObject().GetFields().GetAutoExternalIpAttachment().GetLocked()).To(BeFalse())
			Expect(before.GetObject().GetFields().GetUserDataSource().HasLocked()).To(BeFalse())
			Expect(before.GetObject().GetFields().GetUserDataSource().GetEditable().GetDefaultValue().GetInline()).To(Equal("edited"))

			By("rejecting an invalid policy without changing the catalog item title")
			_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id:    item.GetId(),
					Title: "must not persist",
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("title", "fields.user_data_source"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			after, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())

			By("clearing all field policies explicitly")
			_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id:     item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			after, err = client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(after.GetObject().GetFields().GetUserDataSource()).To(BeNil())
			Expect(after.GetObject().GetFields().GetAutoExternalIpAttachment()).To(BeNil())
		})

		DescribeTable("rejects catalog items that specify an empty network list", func(ctx context.Context, policy func() *publicv1.ComputeNetworkAttachmentListFieldPolicy) {
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			name := resourceFixtureName()
			_, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: publicv1.Metadata_builder{Name: name, Tenant: usersGroup}.Build(),
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					Fields:   publicv1.ComputeInstanceCatalogItemFields_builder{NetworkAttachments: policy()}.Build(),
				}.Build(),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
			list, err := client.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: new("this.metadata.name == '" + name + "'")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(list.GetItems()).To(BeEmpty())
		},
			Entry("locked list", func() *publicv1.ComputeNetworkAttachmentListFieldPolicy {
				return publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
					Locked: publicv1.ComputeNetworkAttachmentList_builder{}.Build(),
				}.Build()
			}),
			Entry("editable default list", func() *publicv1.ComputeNetworkAttachmentListFieldPolicy {
				return publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
					Editable: publicv1.EditableComputeNetworkAttachmentList_builder{
						DefaultValue: publicv1.ComputeNetworkAttachmentList_builder{}.Build(),
					}.Build(),
				}.Build()
			}),
		)
	})
	Context("Referenced objects", func() {
		It("prevents deleting a Template until its unpublished catalog item is deleted", func(ctx context.Context) {
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			}.Build())
			templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
			_, err := templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{Id: template}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
			_, err = publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn()).Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{Id: template}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
		It("prevents deleting a disk image until all catalog items stop using it", func(ctx context.Context) {
			By("creating a published VM catalog item that uses a disk image")
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			id := createDiskImageFixture(ctx, "shared", resourceFixtureName()).GetId()
			items := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			dependencies := privatev1.NewDiskImagesClient(tool.InternalView().AdminConn())
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Locked: publicv1.DiskImageReference_builder{Id: id, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			other := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Locked: publicv1.DiskImageReference_builder{Id: id, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())

			By("blocking deletion while the dependency is locked")
			_, err := dependencies.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{Id: id}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("retaining protection after unpublishing and switching to an editable default")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id:        item.GetId(),
					Published: false,
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
							Editable: publicv1.EditableDiskImageReferenceField_builder{
								DefaultValue: publicv1.DiskImageReference_builder{Id: id, Tenant: "shared"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("published", "fields.disk_image"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = dependencies.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{Id: id}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("clearing the dependency policy")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId()}.Build(), UpdateMask: catalogItemUpdateMask("fields.disk_image"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = dependencies.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{Id: id}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("deleting the second catalog item before releasing the shared disk image")
			_, err = items.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: other.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = dependencies.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{Id: id}.Build())

			Expect(err).NotTo(HaveOccurred())
		})

		It("finds named disk images in the requested project and rejects subnets from another project", func(ctx context.Context) {
			By("creating a catalog item that refers to a disk image by name in its project")
			project := createCatalogItemProjectFixture(ctx, usersGroup)
			otherProject := createCatalogItemProjectFixture(ctx, usersGroup)
			name := resourceFixtureName()
			image := createDiskImageInProjectFixture(ctx, usersGroup, project, name)
			otherImage := createDiskImageInProjectFixture(ctx, usersGroup, otherProject, name)
			network := createNetworkFixture(ctx, usersGroup, project)
			foreignNetwork := createNetworkInClassFixture(ctx, usersGroup, otherProject, network.networkClassID)
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup, Project: project}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Locked: publicv1.DiskImageReference_builder{Name: name, Project: project}.Build(),
					}.Build(),
					NetworkAttachments: publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
						Editable: publicv1.EditableComputeNetworkAttachmentList_builder{
							DefaultValue: publicv1.ComputeNetworkAttachmentList_builder{Items: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()}}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(item.GetFields().GetDiskImage().GetLocked().GetId()).To(Equal(image.GetId()))
			Expect(item.GetFields().GetDiskImage().GetLocked().GetProject()).To(Equal(project))

			By("finding the catalog item and default subnet in the VM's project")
			// The admin can access both projects, but name lookup and subnet defaults use the VM's project.
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().AdminConn())
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup, Project: project}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Name: item.GetMetadata().GetName(), Project: project}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			result, err := client.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.GetObject().GetSpec().GetCatalogItem().GetId()).To(Equal(item.GetId()))
			Expect(result.GetObject().GetSpec().GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(network.subnetID))

			By("rejecting a network attachment from another project")
			request.GetObject().GetSpec().SetNetworkAttachments([]*publicv1.ComputeNetworkAttachment{foreignNetwork.computeInstanceAttachment()})
			_, err = client.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)

			By("retargeting the disk image policy to the same-name image in another project")
			items := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
							Locked: publicv1.DiskImageReference_builder{Name: name, Project: otherProject}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.disk_image"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			updated, err := items.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(updated.GetObject().GetFields().GetDiskImage().GetLocked().GetId()).To(Equal(otherImage.GetId()))
			Expect(updated.GetObject().GetFields().GetDiskImage().GetLocked().GetProject()).To(Equal(otherProject))

			By("rejecting an attempt to set the catalog item's subnet to one from another project")
			_, err = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						NetworkAttachments: publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
							Locked: publicv1.ComputeNetworkAttachmentList_builder{Items: []*publicv1.ComputeNetworkAttachment{foreignNetwork.computeInstanceAttachment()}}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.network_attachments"),
			}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
		})
		It("canonicalizes names in owner scope and revalidates retained dependencies on configuration changes", func(ctx context.Context) {
			By("resolving a same-name disk image in the catalog owner's tenant")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			name := resourceFixtureName()
			shared := createDiskImageFixture(ctx, "shared", name)
			local := createDiskImageFixture(ctx, usersGroup, name)
			client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
						Locked: publicv1.DiskImageReference_builder{Name: name}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(item.GetFields().GetDiskImage().GetLocked().GetId()).To(Equal(local.GetId()))
			Expect(item.GetFields().GetDiskImage().GetLocked().GetTenant()).ToNot(Equal("shared"))
			for _, tc := range []struct {
				name      string
				reference *publicv1.DiskImageReference
				code      codes.Code
			}{
				{"mismatched ID and name", publicv1.DiskImageReference_builder{Id: local.GetId(), Name: "disagrees"}.Build(), codes.InvalidArgument},
				{"shared image in an invalid project", publicv1.DiskImageReference_builder{Name: name, Project: "invalid", Tenant: "shared"}.Build(), codes.NotFound},
			} {
				By(tc.name)
				_, err := client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
					Object: publicv1.ComputeInstanceCatalogItem_builder{
						Id: item.GetId(),
						Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
							DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{Locked: tc.reference}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask("fields.disk_image"),
				}.Build())
				expectCatalogItemStatusCode(err, tc.code)
			}
			By("switching the policy explicitly to the shared disk image")
			_, err := client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
							Locked: publicv1.DiskImageReference_builder{Name: name, Tenant: "shared"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.disk_image"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			By("revalidating a retained reference as the image becomes deprecated and obsolete")
			images := privatev1.NewDiskImagesClient(tool.InternalView().AdminConn())
			_, err = images.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id:   shared.GetId(),
					Spec: privatev1.DiskImageSpec_builder{Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.lifecycle"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			network := createNetworkFixture(ctx, usersGroup, "")
			dry := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			resources := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
					}.Build(),
				}.Build(),
			}.Build()
			result, err := resources.Create(dry, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.GetWarnings()).To(ContainElement(ContainSubstring("deprecated")))
			_, err = images.Update(ctx, privatev1.DiskImagesUpdateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Id:   shared.GetId(),
					Spec: privatev1.DiskImageSpec_builder{Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.lifecycle"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = resources.Create(dry, request)
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("retiring the catalog item without changing its obsolete image policy")
			_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId(), Title: "Retired catalog item", Published: false}.Build(),
				UpdateMask: catalogItemUpdateMask("title",
					"published"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			before, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())

			By("rejecting publication and field changes that revalidate the obsolete image")
			for _, tc := range []struct {
				name string
				mask string
			}{
				{name: "republishing the catalog item", mask: "published"},
				{name: "changing an unrelated field policy", mask: "fields.user_data_source"},
			} {
				By(tc.name)
				_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
					Object: publicv1.ComputeInstanceCatalogItem_builder{
						Id:        item.GetId(),
						Published: true,
						Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
							UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{Locked: publicv1.UserDataSource_builder{Inline: new("changed")}.Build()}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask(tc.mask),
				}.Build())
				expectCatalogItemStatusCode(err, codes.FailedPrecondition)
				after, e := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
				Expect(e).NotTo(HaveOccurred())
				Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
			}
		})
		const otherTenant = "development" // The suite seeds this tenant alongside users.

		catalogItemMetadata := func(tenant string) *publicv1.Metadata {
			if tenant == "shared" {
				tenant = "" // When the admin omits the tenant, the catalog item belongs to the shared tenant.
			}
			return publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: tenant}.Build()
		}

		DescribeTable("accepts Templates from the catalog item's tenant or the shared tenant",
			func(ctx context.Context, catalogTenant, templateTenant string, shouldSucceed bool) {
				templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
				created, err := templates.Create(ctx, privatev1.ComputeInstanceTemplatesCreateRequest_builder{
					Object: privatev1.ComputeInstanceTemplate_builder{
						Id:       resourceFixtureName(),
						Metadata: resourceFixtureMetadata(templateTenant, ""),
						Title:    "Template for catalog item tenant test",
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				templateID := created.GetObject().GetId()
				deferResourceFixtureDeletion(func(ctx context.Context) error {
					_, err := templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{
						Id: templateID,
					}.Build())
					return err
				}, nil)

				templateReference := publicv1.ComputeInstanceTemplateReference_builder{Id: templateID}
				if templateTenant != catalogTenant {
					templateReference.Tenant = templateTenant
				}
				candidate := publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogItemMetadata(catalogTenant),
					Template: templateReference.Build(),
				}.Build()
				client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
				if !shouldSucceed {
					_, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
						Object: candidate,
					}.Build())
					expectCatalogItemStatusCode(err, codes.InvalidArgument)
					return
				}
				item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), candidate)
				Expect(item.GetMetadata().GetTenant()).To(Equal(catalogTenant))
				Expect(item.GetTemplate().GetId()).To(Equal(templateID))
				Expect(item.GetTemplate().GetTenant()).To(Equal(templateTenant))
			},
			Entry("a tenant catalog item accepts a Template from its tenant", usersGroup, usersGroup, true),
			Entry("a tenant catalog item accepts a shared Template", usersGroup, "shared", true),
			Entry("a tenant catalog item rejects another tenant's Template", usersGroup, otherTenant, false),
			Entry("a shared catalog item accepts a shared Template", "shared", "shared", true),
			Entry("a shared catalog item rejects a tenant's Template", "shared", usersGroup, false),
		)

		It("rejects a Template in another visible tenant selected by name", func(ctx context.Context) {
			name := resourceFixtureName()
			templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
			created, err := templates.Create(ctx, privatev1.ComputeInstanceTemplatesCreateRequest_builder{
				Object: privatev1.ComputeInstanceTemplate_builder{
					Id:       name,
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: otherTenant}.Build(),
					Title:    "Template in an explicitly selected tenant",
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			templateID := created.GetObject().GetId()
			deferResourceFixtureDeletion(func(ctx context.Context) error {
				_, err := templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{
					Id: templateID,
				}.Build())
				return err
			}, nil)

			_, err = publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn()).Create(ctx,
				publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{Object: publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogItemMetadata(usersGroup),
					Template: publicv1.ComputeInstanceTemplateReference_builder{
						Name: name, Tenant: otherTenant,
					}.Build(),
				}.Build()}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
		})

		It("rejects a Template in another visible tenant selected by ID", func(ctx context.Context) {
			name := resourceFixtureName()
			templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
			created, err := templates.Create(ctx, privatev1.ComputeInstanceTemplatesCreateRequest_builder{
				Object: privatev1.ComputeInstanceTemplate_builder{
					Id:       name,
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: otherTenant}.Build(),
					Title:    "Template in an explicitly selected tenant",
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			templateID := created.GetObject().GetId()
			deferResourceFixtureDeletion(func(ctx context.Context) error {
				_, err := templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{
					Id: templateID,
				}.Build())
				return err
			}, nil)

			_, err = publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn()).Create(ctx,
				publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{Object: publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogItemMetadata(usersGroup),
					Template: publicv1.ComputeInstanceTemplateReference_builder{
						Id: templateID, Tenant: otherTenant,
					}.Build(),
				}.Build()}.Build())
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
		})

		It("denies a caller a full reference to a tenant they cannot see", func(ctx context.Context) {
			name := resourceFixtureName()
			// Fill the VM's required inputs so template visibility is the only reason this
			// dry run fails.
			instanceType := createComputeInstanceTypeFixture(ctx)
			image := createDiskImageFixture(ctx, "shared", resourceFixtureName())
			tier := createCatalogItemStorageTierFixture(ctx)
			network := createNetworkFixture(ctx, usersGroup, "")
			defaults := privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceType, Tenant: "shared"}.Build(),
				DiskImage:    privatev1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build(),
				BootDisk: privatev1.ComputeInstanceDisk_builder{
					SizeGib:     new(int32(30)),
					StorageTier: privatev1.StorageTierReference_builder{Id: tier}.Build(),
				}.Build(),
				RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
			}.Build()
			templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
			created, err := templates.Create(ctx, privatev1.ComputeInstanceTemplatesCreateRequest_builder{
				Object: privatev1.ComputeInstanceTemplate_builder{
					Id:           name,
					Metadata:     resourceFixtureMetadata(otherTenant, ""),
					Title:        "Template outside the caller's visible tenants",
					SpecDefaults: defaults,
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			templateID := created.GetObject().GetId()
			deferResourceFixtureDeletion(func(ctx context.Context) error {
				_, err := templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{
					Id: templateID,
				}.Build())
				return err
			}, nil)

			request := publicv1.ComputeInstancesCreateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						Template: publicv1.ComputeInstanceTemplateReference_builder{
							Id: templateID, Tenant: otherTenant,
						}.Build(),
						NetworkAttachments: []*publicv1.ComputeNetworkAttachment{
							network.computeInstanceAttachment(),
						},
					}.Build(),
				}.Build(),
			}.Build()
			dryRun := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			_, err = client.Create(dryRun, request)
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
		})

		DescribeTable("accepts disk images from the catalog item's tenant or the shared tenant",
			func(ctx context.Context, catalogTenant, imageTenant string, shouldSucceed bool) {
				template := createComputeInstanceTemplateFixture(ctx, nil, nil)
				image := createDiskImageFixture(ctx, imageTenant, resourceFixtureName())
				candidate := publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogItemMetadata(catalogTenant),
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						DiskImage: publicv1.DiskImageReferenceFieldPolicy_builder{
							Locked: publicv1.DiskImageReference_builder{Id: image.GetId(), Tenant: imageTenant}.Build(),
						}.Build(),
					}.Build(),
				}.Build()
				client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
				if !shouldSucceed {
					_, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
						Object: candidate,
					}.Build())
					expectCatalogItemStatusCode(err, codes.InvalidArgument)
					return
				}
				item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), candidate)
				Expect(item.GetMetadata().GetTenant()).To(Equal(catalogTenant))
				resolved := item.GetFields().GetDiskImage().GetLocked()
				Expect(resolved.GetId()).To(Equal(image.GetId()))
				Expect(resolved.GetTenant()).To(Equal(imageTenant))
			},
			Entry("a tenant catalog item accepts an image from its tenant", usersGroup, usersGroup, true),
			Entry("a tenant catalog item accepts a shared image", usersGroup, "shared", true),
			Entry("a tenant catalog item rejects another tenant's image", usersGroup, otherTenant, false),
			Entry("a shared catalog item accepts a shared image", "shared", "shared", true),
			Entry("a shared catalog item rejects a tenant's image", "shared", usersGroup, false),
		)

		type subnetPolicyKind int
		const (
			lockTenantSubnet subnetPolicyKind = iota
			lockOtherTenantSubnet
			defaultToTenantSubnet
			editableWithoutDefault
		)
		DescribeTable("rejects other tenants' subnets and keeps shared catalog items free of fixed subnets",
			func(ctx context.Context, catalogTenant string, policyKind subnetPolicyKind, shouldSucceed bool) {
				template := createComputeInstanceTemplateFixture(ctx, nil, nil)
				tenantNetwork := createNetworkFixture(ctx, usersGroup, "")
				otherTenantNetwork := createNetworkInClassFixture(ctx, otherTenant, "", tenantNetwork.networkClassID)
				lockSubnet := func(network resourceNetworkFixture) *publicv1.ComputeNetworkAttachmentListFieldPolicy {
					return publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
						Locked: publicv1.ComputeNetworkAttachmentList_builder{
							Items: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
						}.Build(),
					}.Build()
				}
				var networkPolicy *publicv1.ComputeNetworkAttachmentListFieldPolicy
				switch policyKind {
				case lockTenantSubnet:
					networkPolicy = lockSubnet(tenantNetwork)
				case lockOtherTenantSubnet:
					networkPolicy = lockSubnet(otherTenantNetwork)
				case defaultToTenantSubnet:
					networkPolicy = publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
						Editable: publicv1.EditableComputeNetworkAttachmentList_builder{
							DefaultValue: publicv1.ComputeNetworkAttachmentList_builder{
								Items: []*publicv1.ComputeNetworkAttachment{tenantNetwork.computeInstanceAttachment()},
							}.Build(),
						}.Build(),
					}.Build()
				case editableWithoutDefault:
					networkPolicy = publicv1.ComputeNetworkAttachmentListFieldPolicy_builder{
						Editable: publicv1.EditableComputeNetworkAttachmentList_builder{}.Build(),
					}.Build()
				}
				candidate := publicv1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogItemMetadata(catalogTenant),
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						NetworkAttachments: networkPolicy,
					}.Build(),
				}.Build()
				client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
				if !shouldSucceed {
					_, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
						Object: candidate,
					}.Build())
					expectCatalogItemStatusCode(err, codes.InvalidArgument)
					return
				}
				item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), candidate)
				if networkPolicy.GetEditable() != nil {
					Expect(item.GetFields().GetNetworkAttachments().GetEditable()).NotTo(BeNil())
					Expect(item.GetFields().GetNetworkAttachments().GetEditable().GetDefaultValue()).To(BeNil())
					return
				}
				attachments := item.GetFields().GetNetworkAttachments().GetLocked().GetItems()
				Expect(attachments).To(HaveLen(1))
				Expect(attachments[0].GetSubnet().GetId()).To(Equal(tenantNetwork.subnetID))
			},
			Entry("a tenant catalog item accepts a locked subnet from its tenant", usersGroup, lockTenantSubnet, true),
			Entry("a tenant catalog item rejects a locked subnet from another tenant", usersGroup, lockOtherTenantSubnet, false),
			Entry("a shared catalog item rejects a locked subnet from a tenant", "shared", lockTenantSubnet, false),
			Entry("a shared catalog item rejects a tenant subnet as an editable default", "shared", defaultToTenantSubnet, false),
			Entry("a shared catalog item accepts an editable subnet field with no default", "shared", editableWithoutDefault, true),
		)

		It("keeps protection until the last reference is cleared and transfers protection on replacement", func(ctx context.Context) {
			By("creating a catalog item that uses the same storage tier in boot and additional disks")
			template := createComputeInstanceTemplateFixture(ctx, nil, nil)
			oldTier := createCatalogItemStorageTierFixture(ctx)
			newTier := createCatalogItemStorageTierFixture(ctx)
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
						StorageTier: publicv1.StorageTierReferenceFieldPolicy_builder{
							Locked: publicv1.StorageTierReference_builder{Id: oldTier}.Build(),
						}.Build(),
					}.Build(),
					AdditionalDisks: publicv1.ComputeInstanceDiskListFieldPolicy_builder{
						Locked: publicv1.ComputeInstanceDiskList_builder{
							Items: []*publicv1.ComputeInstanceDisk{
								publicv1.ComputeInstanceDisk_builder{
									SizeGib:     new(int32(10)),
									StorageTier: publicv1.StorageTierReference_builder{Id: oldTier}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			client := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			tiers := privatev1.NewStorageTiersClient(tool.InternalView().AdminConn())

			By("clearing the boot disk policy while the additional disk still protects the old tier")
			_, err := client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.boot_disk.storage_tier"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = tiers.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: oldTier}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("replacing the additional disk tier and transferring deletion protection")
			_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						AdditionalDisks: publicv1.ComputeInstanceDiskListFieldPolicy_builder{
							Locked: publicv1.ComputeInstanceDiskList_builder{
								Items: []*publicv1.ComputeInstanceDisk{
									publicv1.ComputeInstanceDisk_builder{
										SizeGib:     new(int32(20)),
										StorageTier: publicv1.StorageTierReference_builder{Id: newTier}.Build(),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.additional_disks"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = tiers.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: oldTier}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = tiers.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: newTier}.Build())
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)

			By("rejecting invalid disk policies without changing the stored catalog item")
			before, err := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			for _, tc := range []struct {
				name   string
				fields *publicv1.ComputeInstanceCatalogItemFields
			}{
				{"zero boot disk size", publicv1.ComputeInstanceCatalogItemFields_builder{
					BootDisk: publicv1.ComputeInstanceBootDiskFieldPolicies_builder{
						SizeGib: publicv1.Int32FieldPolicy_builder{Locked: new(int32(0))}.Build(),
					}.Build(),
				}.Build()},
				{"negative additional disk size", publicv1.ComputeInstanceCatalogItemFields_builder{
					AdditionalDisks: publicv1.ComputeInstanceDiskListFieldPolicy_builder{
						Locked: publicv1.ComputeInstanceDiskList_builder{
							Items: []*publicv1.ComputeInstanceDisk{
								publicv1.ComputeInstanceDisk_builder{
									SizeGib:     new(int32(-1)),
									StorageTier: publicv1.StorageTierReference_builder{Id: newTier}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()},
			} {
				By(tc.name)
				_, err = client.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
					Object: publicv1.ComputeInstanceCatalogItem_builder{Id: item.GetId(), Title: "must not persist", Fields: tc.fields}.Build(),
					UpdateMask: catalogItemUpdateMask("title",
						"fields"),
				}.Build())
				expectCatalogItemStatusCode(err, codes.InvalidArgument)
				after, e := client.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
				Expect(e).NotTo(HaveOccurred())
				Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
			}
		})
	})
	Context("Lifecycle independence", func() {
		It("applies policy edits only to future compute instances and preserves provenance after catalog item deletion", func(ctx context.Context) {
			By("creating a VM from the original catalog policy")
			network := createNetworkFixture(ctx, usersGroup, "")
			template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			items := publicv1.NewComputeInstanceCatalogItemsClient(tool.ExternalView().AdminConn())
			item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(), publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					RunStrategy: publicv1.ComputeInstanceRunStrategyFieldPolicy_builder{Locked: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)}.Build(),
					UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{
						Editable: publicv1.EditableUserDataSourceField_builder{DefaultValue: publicv1.UserDataSource_builder{Inline: new("first")}.Build()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			spec := publicv1.ComputeInstanceSpec_builder{
				CatalogItem:        publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
				NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			}.Build()
			first, e := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(e).NotTo(HaveOccurred())
			By("changing the policy and checking that only new VMs receive it")
			_, e = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id: item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
						UserDataSource: publicv1.UserDataSourceFieldPolicy_builder{Locked: publicv1.UserDataSource_builder{Inline: new("second")}.Build()}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.user_data_source"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			second, e := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), spec)
			Expect(e).NotTo(HaveOccurred())
			client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
			persistedSecond, e := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: second.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			second = persistedSecond.GetObject()
			Expect(second.GetSpec().GetUserDataSource().GetInline()).To(Equal("second"))
			Expect(second.GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))
			stored, e := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal("first"))
			By("clearing one policy without changing other fields or the immutable Template")
			_, e = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id:     item.GetId(),
					Fields: publicv1.ComputeInstanceCatalogItemFields_builder{}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("fields.user_data_source"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			cleared, e := items.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: item.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(cleared.GetObject().GetFields().GetUserDataSource()).To(BeNil())
			Expect(cleared.GetObject().GetFields().GetRunStrategy().HasLocked()).To(BeTrue())
			other := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
			_, e = items.Update(ctx, publicv1.ComputeInstanceCatalogItemsUpdateRequest_builder{
				Object: publicv1.ComputeInstanceCatalogItem_builder{
					Id:       item.GetId(),
					Template: publicv1.ComputeInstanceTemplateReference_builder{Id: other, Tenant: "shared"}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("template"),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
			By("updating the original VM without reapplying the catalog policy")
			_, e = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
				Object:     publicv1.ComputeInstance_builder{Id: first.GetId(), Spec: publicv1.ComputeInstanceSpec_builder{RunStrategy: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS)}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.run_strategy"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			liveUpdate, e := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(liveUpdate.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))

			_, e = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
				Object:     publicv1.ComputeInstance_builder{Id: first.GetId(), Spec: publicv1.ComputeInstanceSpec_builder{RunStrategy: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.run_strategy"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())

			By("deleting the catalog item while retaining the VM's provenance")
			// Existing VMs keep materialized inputs, so later updates do not resolve the deleted item.
			_, e = items.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: item.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			By("normal updates through both APIs no longer resolve the removed catalog item")
			_, e = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Id: first.GetId(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						RunStrategy: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item",
					"spec.run_strategy"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			updated, e := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))

			private := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn())
			_, e = private.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: first.GetId(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Tenant: item.GetMetadata().GetTenant()}.Build(),
						RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED),
					}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item",
					"spec.run_strategy"),
			}.Build())
			Expect(e).NotTo(HaveOccurred())
			privateUpdated, e := private.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(privateUpdated.GetObject().GetSpec().GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))

			By("rejecting public provenance mutation through whole-field and nested masks")
			for _, mask := range []string{"spec.catalog_item", "spec.catalog_item.name", "spec.catalog_item.tenant"} {
				By(mask)
				_, e = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
					Object: publicv1.ComputeInstance_builder{
						Id: first.GetId(),
						Spec: publicv1.ComputeInstanceSpec_builder{
							CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId(), Name: "different"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask(mask),
				}.Build())
				expectCatalogItemStatusCode(e, codes.InvalidArgument)
			}
			_, e = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Id:   first.GetId(),
					Spec: publicv1.ComputeInstanceSpec_builder{}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.catalog_item"),
			}.Build())
			expectCatalogItemStatusCode(e, codes.InvalidArgument)
			By("rejecting provenance mutation and clearing through the private API")
			for _, tc := range []struct {
				name      string
				reference *privatev1.ComputeInstanceCatalogItemReference
			}{
				{"different catalog item", privatev1.ComputeInstanceCatalogItemReference_builder{Id: "different"}.Build()},
				{"cleared catalog item", nil},
			} {
				By(tc.name)
				_, e = private.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id:   first.GetId(),
						Spec: privatev1.ComputeInstanceSpec_builder{CatalogItem: tc.reference}.Build(),
					}.Build(),
					UpdateMask: catalogItemUpdateMask("spec.catalog_item"),
				}.Build())
				expectCatalogItemStatusCode(e, codes.InvalidArgument)
			}
			persisted, e := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: first.GetId()}.Build())
			Expect(e).NotTo(HaveOccurred())
			Expect(proto.Equal(persisted.GetObject().GetSpec().GetCatalogItem(), first.GetSpec().GetCatalogItem())).To(BeTrue())
			Expect(persisted.GetObject().GetSpec().GetTemplate().GetId()).To(Equal(template))

		})
	})
})
