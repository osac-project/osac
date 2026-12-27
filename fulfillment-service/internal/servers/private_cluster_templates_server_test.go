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
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private cluster templates server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateClusterTemplatesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateClusterTemplatesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateClusterTemplatesServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateClusterTemplatesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateClusterTemplatesServer

		BeforeEach(func() {
			var err error

			// Create the server:
			server, err = NewPrivateClusterTemplatesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Creates object", func() {
			response, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Title:       "My title",
					Description: "My description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
		})

		It("derives metadata for a template created with only an ID", func() {
			response, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:    "osac.templates.integration_test",
					Title: "Integration test template",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal("integration-test"))
		})

		It("resolves an SSH key default from the selected tenant project", func() {
			const (
				keyName    = "cluster-template-project-key"
				keyProject = "cluster-template-key-project"
			)
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projects.Create().SetObject(privatev1.Project_builder{
				Id:       keyProject,
				Metadata: privatev1.Metadata_builder{Name: keyProject, Tenant: testTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			secrets, err := dao.NewGenericDAO[*privatev1.Secret]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			root, err := secrets.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: keyName, Tenant: testTenant}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			project, err := secrets.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: keyName, Tenant: testTenant, Project: keyProject}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(project.GetObject().GetId()).NotTo(Equal(root.GetObject().GetId()))

			response, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{Name: "template-with-project-key"}.Build(),
					Title:    "Template with project key",
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						SshKey: privatev1.SecretReference_builder{Name: keyName, Project: keyProject}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			stored := response.GetObject().GetSpecDefaults().GetSshKey()
			Expect(stored.GetId()).To(Equal(project.GetObject().GetId()))
			Expect(stored.GetName()).To(Equal(keyName))
			Expect(stored.GetProject()).To(Equal(keyProject))
		})

		It("keeps protected SSH-key defaults on the private API and requires authorization to remove them", func() {
			By("creating the protected key in the tenant system project")
			seedTenantProject(testTenant, "system")
			_, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Id: "template-protected-key",
				Metadata: privatev1.Metadata_builder{
					Name: "template-protected-key", Tenant: testTenant, Project: "system",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			request := privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{Name: "template-protected-key-default"}.Build(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						SshKey: privatev1.SecretReference_builder{
							Name: "template-protected-key", Project: "system",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			By("making protected-target errors match unknown-target errors")
			_, publicErr := server.Create(withPublicAPIView(ctx), request)
			Expect(grpcstatus.Code(publicErr)).To(Equal(grpccodes.NotFound))
			unknownRequest := privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{Name: "template-unknown-key-default"}.Build(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						SshKey: privatev1.SecretReference_builder{
							Name: "missing-template-key", Project: "system",
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			_, unknownErr := server.Create(withPublicAPIView(ctx), unknownRequest)
			Expect(grpcstatus.Code(unknownErr)).To(Equal(grpccodes.NotFound))
			Expect(grpcstatus.Convert(publicErr).Message()).To(Equal(grpcstatus.Convert(unknownErr).Message()))

			By("creating the protected default through the private API")
			created, err := server.Create(ctx, request)
			Expect(err).NotTo(HaveOccurred())

			By("preparing a tenant-scoped writer without a platform grant")
			restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
			restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(collections.NewSet(testTenant), nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(testTenant, nil).AnyTimes()
			restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).AnyTimes()
			restrictedServer, err := NewPrivateClusterTemplatesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(restrictedTenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())

			By("rejecting removal and verifying the stored default is preserved")
			_, err = restrictedServer.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:           created.GetObject().GetId(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec_defaults"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))

			stored, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpecDefaults().GetSshKey()).ToNot(BeNil())
			Expect(stored.GetObject().GetSpecDefaults().GetSshKey().GetId()).To(Equal("template-protected-key"))
			Expect(stored.GetObject().GetSpecDefaults().GetSshKey().GetProject()).To(Equal("system"))
		})

		It("List objects", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("my-template-%d", i),
						}.Build(),
						Title:       fmt.Sprintf("My title %d", i),
						Description: fmt.Sprintf("My description %d.", i),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ClusterTemplatesListRequest_builder{
				Filter: new("this.metadata.name.startsWith('my-template-')"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("my-template-%d", i),
						}.Build(),
						Title:       fmt.Sprintf("My title %d", i),
						Description: fmt.Sprintf("My description %d.", i),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ClusterTemplatesListRequest_builder{
				Filter: new("this.metadata.name.startsWith('my-template-')"),
				Limit:  new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with offset", func() {
			// Create a few objects:
			const count = 10
			var objects []*privatev1.ClusterTemplate
			for i := range count {
				createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("my-template-%d", i),
						}.Build(),
						Title:       fmt.Sprintf("My title %d", i),
						Description: fmt.Sprintf("My description %d.", i),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, createResponse.GetObject())
			}
			DeferCleanup(func() {
				for _, object := range objects {
					_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
						Id: object.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
				}
			})

			// List the objects:
			response, err := server.List(ctx, privatev1.ClusterTemplatesListRequest_builder{
				Filter: new("this.metadata.name.startsWith('my-template-')"),
				Offset: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-1))
		})

		It("List objects with filter", func() {
			// Create a few objects:
			const count = 10
			var objects []*privatev1.ClusterTemplate
			for i := range count {
				createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("my-filter-template-%d", i),
						}.Build(),
						Title:       fmt.Sprintf("My title %d", i),
						Description: fmt.Sprintf("My description %d.", i),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, createResponse.GetObject())
			}
			DeferCleanup(func() {
				for _, object := range objects {
					_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
						Id: object.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
				}
			})

			// List the objects:
			for _, object := range objects {
				getResponse, err := server.List(ctx, privatev1.ClusterTemplatesListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetSize()).To(BeNumerically("==", 1))
				Expect(getResponse.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-get",
					}.Build(),
					Title:       "My title",
					Description: "My description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Get it:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Update object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-update",
					}.Build(),
					Title:       "My title",
					Description: "My description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Update the object:
			updateResponse, err := server.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-update",
					}.Build(),
					Title:       "Your title",
					Description: "Your description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetTitle()).To(Equal("Your title"))
			Expect(updateResponse.GetObject().GetDescription()).To(Equal("Your description."))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetTitle()).To(Equal("Your title"))
			Expect(getResponse.GetObject().GetDescription()).To(Equal("Your description."))
		})

		It("Update title ony, using field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-title",
					}.Build(),
					Title:       "Original title",
					Description: "Original description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Update the object:
			updateResponse, err := server.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:          object.GetId(),
					Title:       "Updated title",
					Description: "Updated description.",
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"title",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Updated title"))
			Expect(object.GetDescription()).To(Equal("Original description."))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Updated title"))
			Expect(object.GetDescription()).To(Equal("Original description."))
		})

		It("Update description ony, using field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-desc",
					}.Build(),
					Title:       "Original title",
					Description: "Original description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Update the object:
			updateResponse, err := server.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:          object.GetId(),
					Title:       "Updated title",
					Description: "Updated description.",
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"description",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Original title"))
			Expect(object.GetDescription()).To(Equal("Updated description."))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Original title"))
			Expect(object.GetDescription()).To(Equal("Updated description."))
		})

		It("Update title and description using field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster-template-both",
					}.Build(),
					Title:       "Original title",
					Description: "Original description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			DeferCleanup(func() {
				_, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			// Update the object:
			updateResponse, err := server.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id:          object.GetId(),
					Title:       "Updated title",
					Description: "Updated description.",
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"description",
						"title",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Updated title"))
			Expect(object.GetDescription()).To(Equal("Updated description."))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetTitle()).To(Equal("Updated title"))
			Expect(object.GetDescription()).To(Equal("Updated description."))
		})

		Describe("ClusterVersion validation on spec_defaults", func() {
			var validatedServer *PrivateClusterTemplatesServer

			BeforeEach(func() {
				var err error
				validatedServer, err = NewPrivateClusterTemplatesServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
			})

			It("Rejects create with spec_defaults.version without a disk image", func() {
				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{Name: "version-without-disk-image", Tenant: testTenant}.Build(),
					Spec:     privatev1.ClusterVersionSpec_builder{Version: "4.20.0", Image: "quay.io/ocp:4.20.0", Enabled: proto.Bool(true)}.Build(),
				}.Build())
				_, err := validatedServer.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{Name: "template-without-disk-image"}.Build(),
						Title:    "Template without a disk image",
						SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
							Version: &privatev1.ClusterVersionReference{Name: "version-without-disk-image"},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Rejects create with non-existent spec_defaults.version", func() {
				_, err := validatedServer.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:       "Bad version template",
						Description: "Template referencing a non-existent version.",
						SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
							Version: &privatev1.ClusterVersionReference{Name: "does-not-exist"},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cluster version 'does-not-exist' not found"))
			})

			It("Rejects update with disabled spec_defaults.version", func() {
				// Seed a disabled ClusterVersion:
				cvDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = cvDao.Create().
					SetObject(privatev1.ClusterVersion_builder{
						Id: uuid.New(),
						Metadata: privatev1.Metadata_builder{
							Name:   "4-18-0-disabled",
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
							Enabled: proto.Bool(false),
							Version: "4.18.0",
						}.Build(),
					}.Build()).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a template first:
				createResponse, err := validatedServer.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Title:       "My template",
						Description: "Template to update.",
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				// Update with a disabled version in spec_defaults:
				_, err = validatedServer.Update(ctx, privatev1.ClusterTemplatesUpdateRequest_builder{
					Object: privatev1.ClusterTemplate_builder{
						Id:          object.GetId(),
						Title:       object.GetTitle(),
						Description: object.GetDescription(),
						SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
							Version: &privatev1.ClusterVersionReference{Name: "4-18-0-disabled"},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec_defaults"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is disabled"))
			})
		})

		It("Delete object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "test-cluster-template-delete",
						Finalizers: []string{"a"},
					}.Build(),
					Title:       "My title",
					Description: "My description.",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the object:
			deleteResponse, err := server.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})
	})
})
