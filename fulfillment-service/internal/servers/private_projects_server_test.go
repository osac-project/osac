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

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private projects server", func() {
	var privateServer *PrivateProjectsServer

	BeforeEach(func() {
		var err error

		// Create the tenants used in the tests:
		tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
			SetLogger(logger).
			SetTableName("tenants").
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		createTenant := func(name string) {
			_, err = tenantsDao.Create().
				SetObject(privatev1.Tenant_builder{
					Id: name,
					Metadata: privatev1.Metadata_builder{
						Name:   name,
						Tenant: name,
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}
		createTenant("my-tenant")
		createTenant("your-tenant")

		// Create server:
		privateServer, err = NewPrivateProjectsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	It("Creates a project", func() {
		// Create request:
		request := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title:       "My Project",
					Description: new("Test project"),
				}.Build(),
			}.Build(),
		}.Build()

		// Create project:
		response, err := privateServer.Create(ctx, request)
		Expect(err).ToNot(HaveOccurred())
		Expect(response).ToNot(BeNil())
		Expect(response.Object).ToNot(BeNil())
		Expect(response.Object.Id).ToNot(BeEmpty())
		Expect(response.Object.Metadata.Name).To(Equal("my-project"))
		Expect(response.Object.Spec.Title).To(Equal("My Project"))
		Expect(response.Object.Spec.Description).To(HaveValue(Equal("Test project")))
	})

	Describe("Reserved system Project", func() {
		const controllerIssuer = "https://keycloak.example.com/realms/osac"

		create := func(ctx context.Context, tenant, name string) (*privatev1.ProjectsCreateResponse, error) {
			return privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{Tenant: tenant, Name: name}.Build(),
				}.Build(),
			}.Build())
		}
		var controller context.Context
		BeforeEach(func() {
			realTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
			Expect(err).NotTo(HaveOccurred())
			privateServer, err = NewPrivateProjectsServer().SetLogger(logger).
				SetAttributionLogic(attribution).SetTenancyLogic(realTenancy).
				SetControllerOAuthIssuer(controllerIssuer).Build()
			Expect(err).NotTo(HaveOccurred())
			ctx = auth.ContextWithSubject(ctx, &auth.Subject{User: "service-account-osac-admin", Tenants: auth.AllTenants})
			controller = auth.ContextWithSubject(ctx, &auth.Subject{
				User: "service-account-osac-controller", Tenants: auth.AllTenants,
			})
			controller = auth.ContextWithAuthenticationMethod(controller, "jwt")
			controller = auth.ContextWithToken(controller, &jwt.Token{Claims: jwt.MapClaims{
				"iss": controllerIssuer,
				"azp": "osac-controller",
			}})
		})

		It("rejects the reserved name and its descendants on the ordinary create path", func() {
			for _, name := range []string{"system", "system.child"} {
				_, err := create(ctx, "my-tenant", name)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			}
			_, err := create(ctx, "my-tenant", "ordinary")
			Expect(err).NotTo(HaveOccurred())
			_, err = create(ctx, "my-tenant", "ordinary.system")
			Expect(err).NotTo(HaveOccurred())
		})

		It("creates one top-level Project per tenant and returns its ID on retry", func() {
			first, err := create(controller, "my-tenant", "system")
			Expect(err).NotTo(HaveOccurred())
			Expect(first.GetObject().GetId()).NotTo(BeEmpty())
			Expect(first.GetObject().GetMetadata().GetProject()).To(BeEmpty())
			second, err := create(controller, "my-tenant", "system")
			Expect(err).NotTo(HaveOccurred())
			Expect(second.GetObject().GetId()).To(Equal(first.GetObject().GetId()))
			other, err := create(controller, "your-tenant", "system")
			Expect(err).NotTo(HaveOccurred())
			Expect(other.GetObject().GetId()).NotTo(Equal(first.GetObject().GetId()))
		})

		It("allows the controller to create only the reserved root for a regular tenant", func() {
			_, err := create(ctx, "my-tenant", "system")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			emergencyController := auth.ContextWithSubject(ctx, &auth.Subject{
				User: "system:serviceaccount:osac:service-account-osac-controller", Tenants: auth.AllTenants,
			})
			emergencyController = auth.ContextWithAuthenticationMethod(emergencyController, "serviceaccount")
			emergencyController = auth.ContextWithToken(emergencyController, &jwt.Token{Claims: jwt.MapClaims{
				"iss": "https://kubernetes.default.svc",
				"azp": "osac-controller",
			}})
			_, err = create(emergencyController, "my-tenant", "system")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			_, err = create(controller, "my-tenant", "system.child")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			_, err = create(controller, "my-tenant", "ordinary")
			Expect(err).NotTo(HaveOccurred())
			_, err = create(controller, "absent-tenant", "system")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		})

		It("reuses an existing system Project by name", func() {
			projects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).SetTableName("projects").SetTenancyLogic(tenancy).Build()
			Expect(err).NotTo(HaveOccurred())
			existing, err := projects.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "my-tenant", Name: "system"}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			reused, err := create(controller, "my-tenant", "system")
			Expect(err).NotTo(HaveOccurred())
			Expect(reused.GetObject().GetId()).To(Equal(existing.GetObject().GetId()))
		})

		It("does not recreate a project while its owner is deleting", func() {
			_, err := suiteTx.Exec(ctx, `update tenants set deletion_timestamp = now() where name = 'my-tenant'`)
			Expect(err).NotTo(HaveOccurred())
			_, err = create(controller, "my-tenant", "system")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		})

		It("does not reuse a project pending deletion", func() {
			created, err := create(controller, "my-tenant", "system")
			Expect(err).NotTo(HaveOccurred())
			_, err = suiteTx.Exec(ctx, `update projects set deletion_timestamp = now() where id = $1`, created.GetObject().GetId())
			Expect(err).NotTo(HaveOccurred())
			_, err = create(controller, "my-tenant", "system")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		})
	})

	It("Lists projects", func() {
		// Create a project first:
		createReq := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build()
		_, err := privateServer.Create(ctx, createReq)
		Expect(err).ToNot(HaveOccurred())

		// List projects:
		listResp, err := privateServer.List(ctx, &privatev1.ProjectsListRequest{
			Filter: new("this.metadata.name == 'my-project'"),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(listResp.Size).To(Equal(int32(1)))
		Expect(listResp.Items).To(HaveLen(1))
		Expect(listResp.Items[0].Metadata.Name).To(Equal("my-project"))
	})

	It("Lists projects by tenant", func() {
		// Create projects in different tenants:
		createProject := func(tenant string) {
			_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("my-project-in-%s", tenant),
						Tenant: tenant,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		}
		createProject("my-tenant")
		createProject("your-tenant")

		// List projects for one of the tenants, excluding the default project:
		listResponse, err := privateServer.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new("this.metadata.tenant == 'my-tenant' && this.metadata.name != ''"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetSize()).To(BeNumerically("==", 1))
		items := listResponse.GetItems()
		Expect(items).To(HaveLen(1))
		item := items[0]
		Expect(item.GetMetadata().GetTenant()).To(Equal("my-tenant"))
	})

	It("Lists top-level projects (no parent)", func() {
		// Create parent and child:
		_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "parent",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "Parent",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "parent.child",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "Child",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// List only top-level projects (metadata.project is empty), excluding the default project:
		listResp, err := privateServer.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new("this.metadata.tenant == 'my-tenant' && this.metadata.project == '' && this.metadata.name != ''"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listResp.GetSize()).To(Equal(int32(1)))
		Expect(listResp.GetItems()[0].GetMetadata().GetName()).To(Equal("parent"))
	})

	It("Gets a project by ID", func() {
		// Create a project:
		createReq := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build()
		createResp, err := privateServer.Create(ctx, createReq)
		Expect(err).ToNot(HaveOccurred())

		// Get the project:
		getResp, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createResp.Object.Id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.Object.Id).To(Equal(createResp.Object.Id))
		Expect(getResp.Object.Metadata.Name).To(Equal("my-project"))
	})

	It("Deletes a project", func() {
		// Create a project:
		createReq := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build()
		createResp, err := privateServer.Create(ctx, createReq)
		Expect(err).ToNot(HaveOccurred())

		// Delete the project:
		deleteResponse, err := privateServer.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
			Id: createResp.Object.Id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		deleted := deleteResponse.GetObject()
		Expect(deleted).ToNot(BeNil())
		Expect(deleted.GetId()).To(Equal(createResp.Object.Id))
		Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
	})

	It("Deletes the project's quota outbox rows with the accepted delete", func() {
		// Create a project:
		createResp, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// The project's unsent quota warnings, which have no API of their own:
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `insert into quota_outbox (tenant, project, dimension, data)
			values ('my-tenant', 'my-project'::ltree, 'compute.vcpus', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `insert into quota_outbox (tenant, project, dimension, data)
			values ('my-tenant', ''::ltree, 'compute.vcpus', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		// Delete the project:
		deleteResponse, err := privateServer.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
			Id: createResp.Object.Id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		deleted := deleteResponse.GetObject()
		Expect(deleted).ToNot(BeNil())
		Expect(deleted.GetId()).To(Equal(createResp.Object.Id))
		Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

		// The project's rows are gone, and the tenant's own stayed:
		var count int
		Expect(tx.QueryRow(ctx,
			`select count(*) from quota_outbox where project::text = 'my-project'`).Scan(&count)).
			To(Succeed())
		Expect(count).To(BeZero())
		Expect(tx.QueryRow(ctx,
			`select count(*) from quota_outbox where project::text = ''`).Scan(&count)).
			To(Succeed())
		Expect(count).To(Equal(1))
	})

	It("Deletes the project's quota outbox rows with the accepted delete", func() {
		// Create a project:
		createResp, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// The project's unsent quota warnings, which have no API of their own:
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `insert into quota_outbox (tenant, project, dimension, data)
			values ('my-tenant', 'my-project'::ltree, 'compute.vcpus', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `insert into quota_outbox (tenant, project, dimension, data)
			values ('my-tenant', ''::ltree, 'compute.vcpus', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		// Delete the project:
		_, err = privateServer.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
			Id: createResp.Object.Id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// The project's rows are gone, and the tenant's own stayed:
		var count int
		Expect(tx.QueryRow(ctx,
			`select count(*) from quota_outbox where project::text = 'my-project'`).Scan(&count)).
			To(Succeed())
		Expect(count).To(BeZero())
		Expect(tx.QueryRow(ctx,
			`select count(*) from quota_outbox where project::text = ''`).Scan(&count)).
			To(Succeed())
		Expect(count).To(Equal(1))
	})

	It("Can delete the default project", func() {
		// Find the default project:
		listResponse, err := privateServer.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new("this.metadata.tenant == 'my-tenant' && this.metadata.name == ''"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		projects := listResponse.GetItems()
		Expect(projects).To(HaveLen(1))
		project := projects[0]

		// Delete it:
		deleteResponse, err := privateServer.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
			Id: project.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		deleted := deleteResponse.GetObject()
		Expect(deleted).ToNot(BeNil())
		Expect(deleted.GetId()).To(Equal(project.GetId()))
		Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
	})

	It("Can re-create the default project after it was deleted", func() {
		// Find the default project:
		listResponse, err := privateServer.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new("this.metadata.tenant == 'my-tenant' && this.metadata.name == ''"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		projects := listResponse.GetItems()
		Expect(projects).To(HaveLen(1))
		project := projects[0]

		// Delete it:
		deleteResponse, err := privateServer.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
			Id: project.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		deleted := deleteResponse.GetObject()
		Expect(deleted).ToNot(BeNil())
		Expect(deleted.GetId()).To(Equal(project.GetId()))
		Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

		// Re-create it:
		createResponse, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: "my-tenant",
					Name:   "",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		project = createResponse.GetObject()

		// Verify that the the project is its own parent:
		Expect(project.GetMetadata().GetProject()).To(BeEmpty())
	})

	Describe("Tenant Validation", func() {
		It("Rejects creation when tenant is explicitly set to 'shared'", func() {
			_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "my-project",
						Tenant: "shared",
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{
						Title: "My Project",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(status.Message()).To(ContainSubstring("cannot be placed in the 'shared' tenant"))
		})

		It("Rejects creation when tenant is explicitly set to 'system'", func() {
			_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "my-project",
						Tenant: "system",
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{
						Title: "My Project",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(status.Message()).To(ContainSubstring("cannot be placed in the 'system' tenant"))
		})

		It("Rejects creation when no tenant is specified and default tenant is invalid", func() {
			// Build a server with a tenancy mock that returns SystemTenant as default,
			// simulating an admin whose default tenant is a reserved tenant.
			localTenancy := auth.NewMockTenancyLogic(ctrl)
			localTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).
				AnyTimes()
			localTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(auth.SystemTenant, nil).
				AnyTimes()
			localTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).
				AnyTimes()
			localServer, err := NewPrivateProjectsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(localTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Use a dedicated transaction to verify the write is rolled back
			createTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			createCtx := database.TxIntoContext(context.Background(), createTx)

			_, err = localServer.Create(createCtx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "my-project",
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{
						Title: "My Project",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(status.Message()).To(ContainSubstring("cannot be placed in the 'system' tenant"))

			// End the transaction — the reported error triggers rollback
			err = createTx.End(createCtx)
			Expect(err).ToNot(HaveOccurred())

			// Verify the project was not persisted after rollback
			verifyTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
			DeferCleanup(func() {
				_ = verifyTx.End(verifyCtx)
			})

			listResp, err := localServer.List(verifyCtx, privatev1.ProjectsListRequest_builder{
				Filter: new("this.metadata.name == 'my-project'"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listResp.GetItems()).To(BeEmpty())
		})
	})

	It("Rejects a project that references itself as the parent", func() {
		_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:    "my-project",
					Tenant:  "my-tenant",
					Project: "my-project",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(ContainSubstring("metadata.project"))
	})

	It("Updates a project", func() {
		// Create a project:
		createReq := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build()
		createResp, err := privateServer.Create(ctx, createReq)
		Expect(err).ToNot(HaveOccurred())

		// Update the project status:
		updateReq := privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: createResp.Object.Id,
				Status: privatev1.ProjectStatus_builder{
					State: privatev1.ProjectState_PROJECT_STATE_ACTIVE,
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{
					"status.state",
				},
			},
		}.Build()
		updateResp, err := privateServer.Update(ctx, updateReq)
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResp.Object.Status.State).To(Equal(privatev1.ProjectState_PROJECT_STATE_ACTIVE))
	})

	It("Updates project description", func() {
		// Create a project:
		createReq := privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
				Spec: privatev1.ProjectSpec_builder{
					Title: "My Project",
				}.Build(),
			}.Build(),
		}.Build()
		createResp, err := privateServer.Create(ctx, createReq)
		Expect(err).ToNot(HaveOccurred())

		// Update description:
		updateReq := privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: createResp.Object.Id,
				Spec: privatev1.ProjectSpec_builder{
					Description: new("Updated description"),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{
					"spec.description",
				},
			},
		}.Build()
		updateResp, err := privateServer.Update(ctx, updateReq)
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResp.Object.Spec.Description).To(HaveValue(Equal("Updated description")))
	})

	It("Rejects update of the name of a project", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		id := object.GetId()
		updateResponse, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name: "your-project",
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"metadata.name"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(updateResponse).To(BeNil())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(Equal(
			"field 'metadata.name' is immutable",
		))
	})

	It("Rejects update of the tenant of a project", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		id := object.GetId()
		updateResponse, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Tenant: "your-tenant",
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"metadata.tenant"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(updateResponse).To(BeNil())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(Equal(
			"field 'metadata.tenant' is immutable",
		))
	})

	It("Rejects update of the creator of a project", func() {
		createResponse, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "my-project",
					Tenant: "my-tenant",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResponse.GetObject()
		id := object.GetId()
		originalCreator := object.GetMetadata().GetCreator()

		updateResponse, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Creator: "attacker-user",
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"metadata.creator"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(updateResponse).To(BeNil())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(Equal("field 'metadata.creator' is immutable"))

		getResponse, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetMetadata().GetCreator()).To(Equal(originalCreator))
	})

	It("rejects a maskless update without metadata without changing the project", func() {
		created, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: "maskless-project", Tenant: "my-tenant"}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		original := created.GetObject()

		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		var updated *privatev1.ProjectsUpdateResponse
		err = tx.Savepoint(ctx, func(savepointCtx context.Context) error {
			var updateErr error
			updated, updateErr = privateServer.Update(savepointCtx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{Id: original.GetId()}.Build(),
			}.Build())
			return updateErr
		})
		Expect(err).To(HaveOccurred())
		Expect(updated).To(BeNil())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		Expect(grpcstatus.Convert(err).Message()).To(Equal("field 'metadata.name' is immutable"))

		got, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: original.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetMetadata().GetName()).To(Equal(original.GetMetadata().GetName()))
		Expect(got.GetObject().GetMetadata().GetCreator()).To(Equal(original.GetMetadata().GetCreator()))
	})

	It("preserves the creator for a maskless update when metadata omits it", func() {
		created, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: "maskless-project-no-creator", Tenant: "my-tenant"}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		originalCreator := created.GetObject().GetMetadata().GetCreator()

		updated, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
			Object: privatev1.Project_builder{
				Id: created.GetObject().GetId(),
				Metadata: privatev1.Metadata_builder{
					Name: "maskless-project-no-creator", Tenant: "my-tenant",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetMetadata().GetCreator()).To(Equal(originalCreator))
	})

	Describe("DNS token ownership", func() {
		var projects *dao.GenericDAO[*privatev1.Project]
		var assigned *privatev1.Project

		assign := func(id string) {
			draw, _ := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(ctx, projects, id, "my-tenant", "my-project", draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
		}

		createProject := func() *privatev1.Project {
			created, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{Name: "my-project", Tenant: "my-tenant"}.Build(),
					Spec:     privatev1.ProjectSpec_builder{Title: "My Project"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return created.GetObject()
		}

		storedToken := func(id string) (string, bool) {
			response, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			status := response.GetObject().GetStatus()
			return status.GetDnsToken(), status.HasDnsToken()
		}

		BeforeEach(func() {
			var err error
			projects, err = dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			assigned = createProject()
			assign(assigned.GetId())
		})

		It("Rejects a supplied DNS token on create", func() {
			_, err := privateServer.Create(ctx, privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{Name: "token-project", Tenant: "my-tenant"}.Build(),
					Status:   privatev1.ProjectStatus_builder{DnsToken: new("abcde")}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			// Nothing was persisted:
			listResponse, err := privateServer.List(ctx, privatev1.ProjectsListRequest_builder{
				Filter: new("this.metadata.name == 'token-project'"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetItems()).To(BeEmpty())
		})

		DescribeTable("Rejects an explicit DNS token mask that changes the value",
			func(status *privatev1.ProjectStatus) {
				response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
					Object: privatev1.Project_builder{
						Id:     assigned.GetId(),
						Status: status,
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.dns_token"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

				// The stored value is unchanged:
				token, present := storedToken(assigned.GetId())
				Expect(present).To(BeTrue())
				Expect(token).To(Equal("abcde"))
			},
			Entry("setting a different value",
				privatev1.ProjectStatus_builder{DnsToken: new("zzzzz")}.Build()),
			Entry("replacing with an invalid value",
				privatev1.ProjectStatus_builder{DnsToken: new("nope")}.Build()),
			Entry("clearing", nil),
		)

		It("Allows an identical DNS token on an explicit round-trip", func() {
			// The version as stored, after the assignment in the setup:
			current, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{
				Id: assigned.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			version := current.GetObject().GetMetadata().GetVersion()

			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id:     assigned.GetId(),
					Status: privatev1.ProjectStatus_builder{DnsToken: new("abcde")}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.dns_token"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetDnsToken()).To(Equal("abcde"))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))

			// The identical value causes no write and no version bump:
			unchanged, err := privateServer.Get(ctx, privatev1.ProjectsGetRequest_builder{
				Id: assigned.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(unchanged.GetObject().GetMetadata().GetVersion()).To(Equal(version))
		})

		It("Rejects a different DNS token in a maskless update", func() {
			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id: assigned.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name: "my-project", Tenant: "my-tenant",
					}.Build(),
					Status: privatev1.ProjectStatus_builder{DnsToken: new("zzzzz")}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))
		})

		It("Preserves the DNS token when a maskless update omits the status", func() {
			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id: assigned.GetId(),
					Metadata: privatev1.Metadata_builder{
						Name: "my-project", Tenant: "my-tenant",
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{Title: "Updated title"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTitle()).To(Equal("Updated title"))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))
		})

		It("Preserves the DNS token on a whole-status replacement", func() {
			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id:     assigned.GetId(),
					Status: privatev1.ProjectStatus_builder{State: privatev1.ProjectState_PROJECT_STATE_ACTIVE}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).
				To(Equal(privatev1.ProjectState_PROJECT_STATE_ACTIVE))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))
		})

		It("Preserves the DNS token on a status field update", func() {
			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id:     assigned.GetId(),
					Status: privatev1.ProjectStatus_builder{State: privatev1.ProjectState_PROJECT_STATE_ACTIVE}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetStatus().GetState()).
				To(Equal(privatev1.ProjectState_PROJECT_STATE_ACTIVE))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))
		})

		It("Preserves the DNS token on an unrelated masked update", func() {
			response, err := privateServer.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
				Object: privatev1.Project_builder{
					Id:   assigned.GetId(),
					Spec: privatev1.ProjectSpec_builder{Title: "Updated title"}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetTitle()).To(Equal("Updated title"))

			token, present := storedToken(assigned.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("abcde"))
		})
	})
})
