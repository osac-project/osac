/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dao

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	testsv1 "github.com/osac-project/osac/proto/gen/osac/tests/v1"
)

var _ = Describe("Generic DAO visibility", func() {
	var (
		ctx  context.Context
		tx   database.Tx
		ctrl *gomock.Controller
		pool *pgxpool.Pool
	)

	BeforeEach(func() {
		var err error

		// Create a context:
		ctx = context.Background()

		// Prepare the database pool:
		db, err := server.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err = db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)

		// Create the transaction manager:
		tm, err := database.NewTxManager().
			SetLogger(logger).
			SetPool(pool).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Start a transaction and add it to the context:
		tx, err = tm.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			err := tx.End(ctx)
			Expect(err).ToNot(HaveOccurred())
		})
		ctx = database.TxIntoContext(ctx, tx)

		// Create the tenants used in the tests:
		createTenant := func(name string) {
			_, err = pool.Exec(ctx,
				`
				insert into tenants (
					id,
					tenant,
					name,
					data
				)
				values (
					$1,
					$2,
					$3,
					'{}'
				)
				`,
				name, name, name,
			)
			Expect(err).ToNot(HaveOccurred())
		}
		createTenant("tenant-a")
		createTenant("tenant-b")
		createTenant("tenant-c")
		createTenant("tenant-x")
		createTenant("tenant-y")

		// Create the mock controller:
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	Describe("Tenant visibility", func() {
		It("Filters based on user visibility", func() {
			// Create a tenancy logic that makes certain tenants visible to the user:
			visibility, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a", "tenant-c").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()

			// Create the DAO:
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create an object with a visible tenant, verify the response shows it:
			createResponse, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetMetadata().GetTenant()).To(Equal("tenant-a"))

			// Retrieve the object by identifier and verify it still shows the tenant:
			getResponse, err := dao.Get().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetMetadata().GetTenant()).To(Equal("tenant-a"))

			// Retrieve the object as part of a list and verify it still shows the tenant:
			listResponse, err := dao.List().
				SetFilter(fmt.Sprintf("this.id == %q", object.GetId())).
				SetLimit(1).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetItems()).To(HaveLen(1))
			Expect(listResponse.GetItems()[0].GetMetadata().GetTenant()).To(Equal("tenant-a"))

			// Update the object and verify the response still shows the tenant:
			object.SetMyString("hello")
			object.GetMetadata().SetTenant("tenant-a")
			updateResponse, err := dao.Update().
				SetObject(object).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			Expect(object.GetMetadata().GetTenant()).To(Equal("tenant-a"))

			// Verify the actual database contains the tenant:
			var tenant string
			row := tx.QueryRow(ctx, "select tenant from objects where id = $1", object.GetId())
			err = row.Scan(&tenant)
			Expect(err).ToNot(HaveOccurred())
			Expect(tenant).To(Equal("tenant-a"))
		})

		It("Shows all tenants when user has no tenant restrictions", func() {
			// Create a tenancy logic that makes all tenants visible to the user:
			visibility, err := auth.NewVisibility().
				SetTotal(true).
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()

			// Create the DAO:
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create an object and verify that it shows the tenant:
			createResponse, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetMetadata().GetTenant()).To(Equal("tenant-a"))
		})

		It("Shows no tenants when user has no visible tenants that intersect with object tenants", func() {
			// Create a tenancy logic that makes only one tenant visible to the user:
			visibility, err := auth.NewVisibility().
				AddVisibleTenants("tenant-x").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()

			// Create the DAO:
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create an object with a tenant that doesn't overlap with visible tenants:
			createResponse, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-y",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Verify the object is not found via Get because the SQL tenant filter excludes it:
			_, err = dao.Get().
				SetId(object.GetId()).
				Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))

			// Verify the object is not returned via List either:
			listResponse, err := dao.List().
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetItems()).To(BeEmpty())
		})

		It("Allows a tenant to delete an object it created", func() {
			// Create a DAO with visibility of all projects for tenant A:
			visibility, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the object:
			createResponse, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Verify that the object can be deleted:
			_, err = dao.Delete().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Verify that the object is no longer retrievable:
			_, err = dao.Get().
				SetId(object.GetId()).
				Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))
		})

		It("Rejects deletion of an object belonging to an invisible tenant as not found", func() {
			// Create the DAO with visibility for all projects for tenant A and insert the object:
			visibilityA, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyA := auth.NewMockTenancyLogic(ctrl)
			tenancyA.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibilityA, nil).
				AnyTimes()
			daoA, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyA).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the object with tenant A:
			createResponse, err := daoA.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Create a DAO with visibility for tenant B and verify that it can't delete the object of
			// tenant A:
			visibilityB, err := auth.NewVisibility().
				AddVisibleTenants("tenant-b").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyB := auth.NewMockTenancyLogic(ctrl)
			tenancyB.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibilityB, nil).
				AnyTimes()
			daoB, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyB).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = daoB.Delete().
				SetId(object.GetId()).
				Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))

			// Verify that the object still exists using the DAO for tenant A:
			getResponse, err := daoA.Get().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetId()).To(Equal(object.GetId()))
		})

		It("Allows a tenant to update an object it created", func() {
			// Create a DAO with visibility for tenant A:
			visibility, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the object:
			createResponse, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Verify that the object can be updated:
			object.SetMyString("updated")
			updateResponse, err := dao.Update().
				SetObject(object).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetMyString()).To(Equal("updated"))

			// Retrieve the object and verify the update persisted:
			getResponse, err := dao.Get().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMyString()).To(Equal("updated"))
		})

		It("Isolates tenant rows when filter has a top-level OR", func() {
			// Create an unrestricted tenancy to seed objects in different tenants:
			tenancyAll := auth.NewMockTenancyLogic(ctrl)
			tenancyAll.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).
				AnyTimes()
			daoAll, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyAll).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create an object in tenant-a (will be visible):
			_, err = daoAll.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
						Name:   "shared-name",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create an object in tenant-b with the same name (should be invisible to tenant-a):
			_, err = daoAll.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-b",
						Name:   "shared-name",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a restricted DAO that can only see tenant-a:
			visibilityRestricted, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyRestricted := auth.NewMockTenancyLogic(ctrl)
			tenancyRestricted.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibilityRestricted, nil).
				AnyTimes()
			daoRestricted, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyRestricted).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// List with a top-level OR filter (id-or-name pattern). The tenancy clause
			// must apply to the entire filter, not just the first branch:
			listResponse, err := daoRestricted.List().
				SetFilter(`this.id == "nonexistent" || this.metadata.name == "shared-name"`).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetTotal()).To(Equal(int32(1)))
			Expect(listResponse.GetItems()).To(HaveLen(1))
			Expect(listResponse.GetItems()[0].GetMetadata().GetTenant()).To(Equal("tenant-a"))
		})

		It("Rejects update of an object belonging to an invisible tenant as not found", func() {
			// Create a tenancy logic that makes all tenants visible, used to create the object:
			visibilityA, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyA := auth.NewMockTenancyLogic(ctrl)
			tenancyA.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibilityA, nil).
				AnyTimes()

			// Create the DAO for tenant A and insert the object:
			daoA, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyA).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createResponse, err := daoA.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Create a tenancy logic that only sees tenant B and verify that it can't update the object of
			// tenant A:
			visibilityB, err := auth.NewVisibility().
				AddVisibleTenants("tenant-b").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyB := auth.NewMockTenancyLogic(ctrl)
			tenancyB.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibilityB, nil).
				AnyTimes()
			daoB, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyB).
				Build()
			Expect(err).ToNot(HaveOccurred())
			object.SetMyString("updated")
			_, err = daoB.Update().
				SetObject(object).
				Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))

			// Verify the object was not modified using the DAO for tenant A:
			getResponse, err := daoA.Get().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMyString()).To(BeEmpty())
		})

		It("Allows tenant admin to see all resources across all projects", func() {
			// Create projects first
			createProject := func(tenant, parent, name string) {
				_, err := pool.Exec(ctx,
					`
					insert into projects (
						id,
						tenant,
						project,
						name,
						data
					)
					values (
						$1,
						$2,
						$3,
						$4,
						'{}'
					)
					`,
					fmt.Sprintf("%s-%s", tenant, name), tenant, parent, name,
				)
				Expect(err).ToNot(HaveOccurred())
			}
			createProject("tenant-a", "", "proj1")
			createProject("tenant-a", "", "proj2")

			// Create objects in different projects using an unrestricted DAO
			tenancyAll := auth.NewMockTenancyLogic(ctrl)
			tenancyAll.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).
				AnyTimes()
			daoAll, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyAll).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create objects in various projects
			defaultObj, err := daoAll.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: "",
						Name:    "default-obj",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			proj1Obj, err := daoAll.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: "proj1",
						Name:    "proj1-obj",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			proj2Obj, err := daoAll.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: "proj2",
						Name:    "proj2-obj",
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a DAO with tenant admin access
			tenantAdminVisibility, err := auth.NewVisibility().
				SetTotalProjectVisibility("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			tenancyAdmin := auth.NewMockTenancyLogic(ctrl)
			tenancyAdmin.EXPECT().DetermineVisibility(gomock.Any()).
				Return(tenantAdminVisibility, nil).
				AnyTimes()
			daoAdmin, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancyAdmin).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Tenant admin should see all objects
			listResponse, err := daoAdmin.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetTotal()).To(Equal(int32(3)))
			Expect(listResponse.GetItems()).To(HaveLen(3))

			// Verify all objects are accessible
			_, err = daoAdmin.Get().SetId(defaultObj.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = daoAdmin.Get().SetId(proj1Obj.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = daoAdmin.Get().SetId(proj2Obj.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Project visibility", func() {
		BeforeEach(func() {
			createProject := func(tenant, parent, name string) {
				_, err := pool.Exec(ctx,
					`
					insert into projects (
						id,
						tenant,
						project,
						name,
						data
					)
					values (
						$1,
						$2,
						$3,
						$4,
						'{}'
					)
					`,
					fmt.Sprintf("%s-%s", tenant, name), tenant, parent, name,
				)
				Expect(err).ToNot(HaveOccurred())
			}
			createProject("tenant-a", "", "p1")
			createProject("tenant-a", "", "p2")
			createProject("tenant-a", "p1", "p1.child")
			createProject("tenant-a", "p1.child", "p1.child.grandchild")
		})

		unrestrictedDAO := func() *GenericDAO[*testsv1.Object] {
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).
				AnyTimes()
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			return dao
		}

		daoWithVisibility := func(visibility *auth.Visibility) *GenericDAO[*testsv1.Object] {
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()
			dao, err := NewGenericDAO[*testsv1.Object]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			return dao
		}

		createObject := func(dao *GenericDAO[*testsv1.Object], project, name string) string {
			response, err := dao.Create().
				SetObject(testsv1.Object_builder{
					Metadata: testsv1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: project,
						Name:    name,
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject().GetId()
		}

		listedNames := func(dao *GenericDAO[*testsv1.Object]) []string {
			response, err := dao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			names := make([]string, 0, len(response.GetItems()))
			for _, item := range response.GetItems() {
				names = append(names, item.GetMetadata().GetName())
			}
			return names
		}

		It("confines delegated reads to the selected resource even with unrestricted ordinary visibility", func() {
			objects := unrestrictedDAO()
			id := createObject(objects, "p1", "permitted")
			createObject(objects, "p1.child", "child")
			projects := []string{"tenant-a-p1"}

			// A different resource in the very same project is not covered by a VM grant.
			vmScope, err := WithWorkloadScope(ctx, "tenant-a", projects, publicv1.ComputeInstances_List_FullMethodName)
			Expect(err).NotTo(HaveOccurred())
			page, err := objects.List().Do(vmScope)
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetTotal()).To(BeZero())
			Expect(page.GetItems()).To(BeEmpty())
			_, err = objects.Get().SetId(id).Do(vmScope)
			Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))

			// Opt the test resource in explicitly, without enabling any additional public RPC.
			objectScope := context.WithValue(ctx, delegatedProjectScopeKey{}, delegatedProjectScope{table: objects.table, tenant: "tenant-a", projectIDs: projects})
			page, err = objects.List().Do(objectScope)
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetTotal()).To(Equal(int32(1)))
			Expect(page.GetItems()).To(HaveLen(1))
			Expect(page.GetItems()[0].GetId()).To(Equal(id))
		})

		Describe("delegated VM writes", func() {
			var vms *GenericDAO[*privatev1.ComputeInstance]
			var all *auth.MockTenancyLogic
			BeforeEach(func() {
				all = auth.NewMockTenancyLogic(ctrl)
				all.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
				var err error
				vms, err = NewGenericDAO[*privatev1.ComputeInstance]().SetLogger(logger).SetTenancyLogic(all).Build()
				Expect(err).NotTo(HaveOccurred())
			})
			scope := func(method string, projects ...string) context.Context {
				GinkgoHelper()
				scoped, err := WithWorkloadScope(ctx, "tenant-a", projects, method)
				Expect(err).NotTo(HaveOccurred())
				return scoped
			}
			vm := func(tenant, project string) *privatev1.ComputeInstance {
				return privatev1.ComputeInstance_builder{Metadata: privatev1.Metadata_builder{
					Tenant: tenant, Project: project, Name: "test-vm",
				}.Build()}.Build()
			}

			It("rejects writes with read permission or another operation's permission", func() {
				read := scope(publicv1.ComputeInstances_List_FullMethodName, "tenant-a-p1")
				obj := vm("tenant-a", "p1")
				_, err := vms.Create().SetObject(obj).Do(read)
				Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
				created, err := vms.Create().SetObject(obj).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				for _, scoped := range []context.Context{read, scope(publicv1.ComputeInstances_Delete_FullMethodName, "tenant-a-p1")} {
					_, err = vms.Update().SetObject(created.GetObject()).Do(scoped)
					Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
				}
				_, err = vms.Delete().SetId(created.GetObject().GetId()).Do(read)
				Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
			})

			It("requires an exact live grant on insert and preserves the stored owner on update and delete", func() {
				const p1 = "tenant-a-p1"
				const p2 = "tenant-a-p2"
				create := scope(publicv1.ComputeInstances_Create_FullMethodName, p1)
				for _, obj := range []*privatev1.ComputeInstance{
					vm("tenant-a", ""), vm("tenant-a", "p1.child"), vm("tenant-a", "p2"),
					vm("tenant-b", "p1"), vm("shared", ""),
				} {
					_, err := vms.Create().SetObject(obj).Do(create)
					Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
				}
				_, err := vms.Create().SetObject(vm("tenant-a", "p1")).Do(scope(publicv1.ComputeInstances_Create_FullMethodName, "old-id"))
				Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
				created, err := vms.Create().SetObject(vm("tenant-a", "p1")).Do(create)
				Expect(err).NotTo(HaveOccurred())
				obj := created.GetObject()
				obj.GetMetadata().SetDescription("updated")
				_, err = vms.Update().SetObject(obj).Do(scope(publicv1.ComputeInstances_Update_FullMethodName, p1))
				Expect(err).NotTo(HaveOccurred())
				obj.GetMetadata().SetProject("p2")
				_, err = vms.Update().SetObject(obj).Do(scope(publicv1.ComputeInstances_Update_FullMethodName, p1, p2))
				Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))
				_, err = vms.Delete().SetId(obj.GetId()).Do(scope(publicv1.ComputeInstances_Delete_FullMethodName, p2))
				Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))
				deleted, err := vms.Delete().SetId(obj.GetId()).Do(scope(publicv1.ComputeInstances_Delete_FullMethodName, p1))
				Expect(err).NotTo(HaveOccurred())
				Expect(deleted.GetObject().GetMetadata().GetDescription()).To(Equal("updated"))
			})

			It("resolves only visible catalog references and never writes them", func() {
				images, err := NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(all).Build()
				Expect(err).NotTo(HaveOccurred())
				_, err = tx.Exec(ctx, `insert into disk_images (id,name,tenant,project,data) values
					('local-image','local-image','tenant-a','p1','{}'),('shared-image','shared-image','shared','','{}'),
					('hidden-image','hidden-image','tenant-a','p2','{}'),('foreign-image','foreign-image','tenant-b','','{}')`)
				Expect(err).NotTo(HaveOccurred())
				create := scope(publicv1.ComputeInstances_Create_FullMethodName, "tenant-a-p1")
				for _, id := range []string{"local-image", "shared-image"} {
					_, err := images.Get().SetId(id).Do(create)
					Expect(err).NotTo(HaveOccurred())
				}
				for _, id := range []string{"hidden-image", "foreign-image"} {
					_, err := images.Get().SetId(id).Do(create)
					Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))
				}
				update := scope(publicv1.ComputeInstances_Update_FullMethodName, "tenant-a-p1")
				_, err = images.Get().SetId("shared-image").Do(update)
				Expect(err).NotTo(HaveOccurred())
				_, err = images.Get().SetId("foreign-image").Do(update)
				Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))
				list, err := images.List().Do(create)
				Expect(err).NotTo(HaveOccurred())
				Expect(list.GetTotal()).To(Equal(int32(2)))
				_, err = images.Create().SetObject(&privatev1.DiskImage{}).Do(create)
				Expect(err).To(BeAssignableToTypeOf(&ErrDenied{}))
			})
		})

		It("checks a scoped VM Get against stored tenant and exact live project ID", func() {
			all := auth.NewMockTenancyLogic(ctrl)
			all.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
			vms, err := NewGenericDAO[*privatev1.ComputeInstance]().SetLogger(logger).SetTenancyLogic(all).Build()
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(ctx, `insert into compute_instances (id,name,tenant,project,data) values
				('permitted','a','tenant-a','p1','{}'),('child','b','tenant-a','p1.child','{}'),
				('default','c','tenant-a','','{}'),('foreign','d','tenant-b','','{}')`)
			Expect(err).NotTo(HaveOccurred())
			scoped, err := WithWorkloadScope(ctx, "tenant-a", []string{"tenant-a-p1"}, publicv1.ComputeInstances_Get_FullMethodName)
			Expect(err).NotTo(HaveOccurred())
			got, err := vms.Get().SetId("permitted").Do(scoped)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetId()).To(Equal("permitted"))
			for _, id := range []string{"child", "default", "foreign", "absent"} {
				_, err = vms.Get().SetId(id).Do(scoped)
				Expect(err).To(BeAssignableToTypeOf(&ErrNotFound{}))
			}
		})

		It("Includes the default project and excludes ungranted named projects", func() {
			seed := unrestrictedDAO()
			defaultID := createObject(seed, "", "default-obj")
			namedID := createObject(seed, "p1", "p1-obj")

			visibility, err := auth.NewVisibility().
				AddVisibleTenants("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			dao := daoWithVisibility(visibility)

			Expect(listedNames(dao)).To(ConsistOf("default-obj"))

			_, err = dao.Get().SetId(defaultID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(namedID).Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))

			existsResponse, err := dao.Exists().SetId(namedID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeFalse())
		})

		It("Binds repeated enum filters after visibility arguments and before pagination", func() {
			allTenancy := auth.NewMockTenancyLogic(ctrl)
			allTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
			seed, err := NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(allTenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			createImage := func(tenant, project, name string, architecture ...privatev1.Architecture) {
				_, err := seed.Create().SetObject(privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{Tenant: tenant, Project: project, Name: name}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/test/image", Architecture: architecture,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}
			amd64 := privatev1.Architecture_ARCHITECTURE_AMD64
			arm64 := privatev1.Architecture_ARCHITECTURE_ARM64
			createImage("tenant-a", "", "default-amd64", amd64)
			createImage("tenant-a", "p1", "multi-arch", amd64, arm64)
			createImage("tenant-a", "p1", "arm64", arm64)
			createImage("tenant-a", "p2", "hidden-project", amd64)
			createImage("tenant-b", "", "hidden-tenant", amd64)
			createImage("tenant-a", "p1", "legacy-zero", privatev1.Architecture_ARCHITECTURE_UNSPECIFIED)
			var storedNull bool
			err = tx.QueryRow(ctx, `select data->'spec'->'architecture'->0 = 'null'::jsonb from disk_images where name = $1`,
				"legacy-zero").Scan(&storedNull)
			Expect(err).ToNot(HaveOccurred())
			Expect(storedNull).To(BeTrue())

			visibility, err := auth.NewVisibility().AddVisibleProject("tenant-a", "p1").Build()
			Expect(err).ToNot(HaveOccurred())
			tenancy := auth.NewMockTenancyLogic(ctrl)
			tenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
			images, err := NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())

			amd, err := images.List().SetFilter(`1 in this.spec.architecture`).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			names := make([]string, 0, len(amd.GetItems()))
			for _, image := range amd.GetItems() {
				names = append(names, image.GetMetadata().GetName())
			}
			Expect(names).To(ConsistOf("default-amd64", "multi-arch"))
			arm, err := images.List().SetFilter(`2 in this.spec.architecture`).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			names = names[:0]
			for _, image := range arm.GetItems() {
				names = append(names, image.GetMetadata().GetName())
			}
			Expect(names).To(ConsistOf("multi-arch", "arm64"))

			comparison, err := images.List().SetFilter(`(1 in this.spec.architecture) == true`).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			names = names[:0]
			for _, image := range comparison.GetItems() {
				names = append(names, image.GetMetadata().GetName())
			}
			Expect(names).To(ConsistOf("default-amd64", "multi-arch"))

			folded, err := images.List().SetFilter(`(1 in this.spec.architecture) in [] || 2 in this.spec.architecture`).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			names = names[:0]
			for _, image := range folded.GetItems() {
				names = append(names, image.GetMetadata().GetName())
			}
			Expect(names).To(ConsistOf("multi-arch", "arm64"))

			filter := `1 in this.spec.architecture || 2 in this.spec.architecture`
			count, err := images.List().SetFilter(filter).SetLimit(0).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(count.GetTotal()).To(Equal(int32(3)))
			Expect(count.GetItems()).To(BeEmpty())
			all, err := images.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(all.GetItems()).To(HaveLen(3))
			page, err := images.List().SetFilter(filter).SetOffset(1).SetLimit(1).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(page.GetTotal()).To(Equal(int32(3)))
			Expect(page.GetItems()).To(HaveLen(1))
			Expect(page.GetItems()[0].GetId()).To(Equal(all.GetItems()[1].GetId()))
			pastEnd, err := images.List().SetFilter(filter).SetOffset(3).SetLimit(1).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pastEnd.GetTotal()).To(Equal(int32(3)))
			Expect(pastEnd.GetItems()).To(BeEmpty())

			_, err = images.List().SetFilter(`0 in this.spec.architecture`).Do(ctx)
			Expect(err).To(MatchError(ContainSubstring("does not support zero values stored as null")))
		})

		It("Includes granted named projects and their descendants", func() {
			seed := unrestrictedDAO()
			createObject(seed, "", "default-obj")
			p1ID := createObject(seed, "p1", "p1-obj")
			childID := createObject(seed, "p1.child", "p1-child-obj")
			grandchildID := createObject(seed, "p1.child.grandchild", "p1-grandchild-obj")
			p2ID := createObject(seed, "p2", "p2-obj")

			visibility, err := auth.NewVisibility().
				AddVisibleProject("tenant-a", "p1").
				Build()
			Expect(err).ToNot(HaveOccurred())
			dao := daoWithVisibility(visibility)

			Expect(listedNames(dao)).To(ConsistOf("default-obj", "p1-obj", "p1-child-obj", "p1-grandchild-obj"))

			_, err = dao.Get().SetId(p1ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(childID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(grandchildID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(p2ID).Do(ctx)
			var notFoundErr *ErrNotFound
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(notFoundErr))

			existsResponse, err := dao.Exists().SetId(p1ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeTrue())

			existsResponse, err = dao.Exists().SetId(grandchildID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeTrue())

			existsResponse, err = dao.Exists().SetId(p2ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeFalse())
		})

		It("Does not include ancestor projects of a granted descendant", func() {
			seed := unrestrictedDAO()
			createObject(seed, "", "default-obj")
			createObject(seed, "p1", "p1-obj")
			createObject(seed, "p1.child", "p1-child-obj")
			createObject(seed, "p2", "p2-obj")

			visibility, err := auth.NewVisibility().
				AddVisibleProject("tenant-a", "p1.child").
				Build()
			Expect(err).ToNot(HaveOccurred())
			dao := daoWithVisibility(visibility)

			Expect(listedNames(dao)).To(ConsistOf("default-obj", "p1-child-obj"))
		})

		It("Includes all projects when user has tenant admin access", func() {
			seed := unrestrictedDAO()
			createObject(seed, "", "default-obj")
			p1ID := createObject(seed, "p1", "p1-obj")
			childID := createObject(seed, "p1.child", "p1-child-obj")
			grandchildID := createObject(seed, "p1.child.grandchild", "p1-grandchild-obj")
			p2ID := createObject(seed, "p2", "p2-obj")

			// Create visibility with tenant admin access to tenant-a
			visibility, err := auth.NewVisibility().
				SetTotalProjectVisibility("tenant-a").
				Build()
			Expect(err).ToNot(HaveOccurred())
			dao := daoWithVisibility(visibility)

			// All objects in tenant-a should be visible, regardless of project
			Expect(listedNames(dao)).To(ConsistOf("default-obj", "p1-obj", "p1-child-obj", "p1-grandchild-obj", "p2-obj"))

			// All gets should succeed
			_, err = dao.Get().SetId(p1ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(childID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(grandchildID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = dao.Get().SetId(p2ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// All exists checks should return true
			existsResponse, err := dao.Exists().SetId(p1ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeTrue())

			existsResponse, err = dao.Exists().SetId(grandchildID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeTrue())

			existsResponse, err = dao.Exists().SetId(p2ID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(existsResponse.GetExists()).To(BeTrue())
		})
	})
})
