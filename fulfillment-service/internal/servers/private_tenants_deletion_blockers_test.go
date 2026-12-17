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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Tenant archive dependency blockers", func() {
	var (
		tenants  *PrivateTenantsServer
		projects *PrivateProjectsServer
		accounts *PrivateServiceAccountsServer
	)

	BeforeEach(func() {
		var err error
		tenants, err = NewPrivateTenantsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		projects, err = NewPrivateProjectsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		accounts, err = NewPrivateServiceAccountsServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
	})

	inTx := func(fn func(context.Context, database.Tx) error) error {
		_, err := database.WithNewTx(ctx, func(ctx context.Context) (struct{}, error) {
			tx, err := database.TxFromContext(ctx)
			if err == nil {
				err = fn(ctx, tx)
			}
			return struct{}{}, err
		})
		return err
	}
	commitSetup := func() {
		GinkgoHelper()
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil
		subject := auth.SubjectFromContext(ctx)
		ctx = auth.ContextWithSubject(database.TxManagerIntoContext(context.Background(), tm), subject)
	}
	createTenant := func(withFinalizer, billed bool) string {
		GinkgoHelper()
		metadata := privatev1.Metadata_builder{Name: "dependency-tenant"}.Build()
		if withFinalizer {
			metadata.SetFinalizers([]string{finalizers.TenantLifecycle})
		}
		created, err := tenants.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{Metadata: metadata}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		id := created.GetObject().GetId()
		listed, err := projects.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q", id)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		for _, project := range listed.GetItems() {
			_, err = projects.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{Id: project.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		if billed {
			for i := range 2 {
				seedTenantBillingInterval(ctx, id, seedTenantBillingAccount(ctx), uuid.New(), i == 0)
			}
		}
		return id
	}
	createAccount := func(ctx context.Context, tenant string) (string, error) {
		created, err := accounts.Create(ctx, privatev1.ServiceAccountsCreateRequest_builder{
			Object: privatev1.ServiceAccount_builder{
				Metadata: privatev1.Metadata_builder{Name: "automation", Tenant: tenant}.Build(),
			}.Build(),
		}.Build())
		if err != nil {
			return "", err
		}
		return created.GetObject().GetId(), nil
	}
	completeDeletion := func(ctx context.Context, tenant string, withFinalizer bool) error {
		if !withFinalizer {
			_, err := tenants.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: tenant}.Build())
			return err
		}
		read, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenant}.Build())
		if err != nil {
			return err
		}
		read.GetObject().GetMetadata().SetFinalizers(nil)
		_, err = tenants.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: read.GetObject(), UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
			Lock: true,
		}.Build())
		return err
	}
	snapshot := func(ctx context.Context, tx database.Tx, tenant string) (string, string) {
		GinkgoHelper()
		var object, history string
		Expect(tx.QueryRow(ctx, `select to_jsonb(t)::text from tenants t where id = $1`, tenant).
			Scan(&object)).To(Succeed())
		Expect(tx.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(a) order by id), '[]'::jsonb)::text
			from tenant_billing_assignments a where tenant = $1`, tenant).Scan(&history)).To(Succeed())
		var archived, projectCount int
		Expect(tx.QueryRow(ctx, `select count(*) from archived_tenants where id = $1`, tenant).
			Scan(&archived)).To(Succeed())
		Expect(archived).To(BeZero())
		Expect(tx.QueryRow(ctx, `select count(*) from projects where tenant = $1`, tenant).
			Scan(&projectCount)).To(Succeed())
		Expect(projectCount).To(BeZero(), "the service account must be an independent blocker")
		return object, history
	}

	DescribeTable("preserves a service-account blocker and recovers after its cleanup",
		func(withFinalizer, billed bool) {
			tenant := createTenant(withFinalizer, billed)
			account, err := createAccount(ctx, tenant)
			Expect(err).NotTo(HaveOccurred())
			if withFinalizer {
				err = suiteTx.Savepoint(ctx, func(requestCtx context.Context) error {
					_, deleteErr := tenants.Delete(requestCtx, privatev1.TenantsDeleteRequest_builder{Id: tenant}.Build())
					return deleteErr
				})
				Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
				Expect(status.Convert(err).Message()).To(ContainSubstring(account))
				By("modeling a tenant whose deletion was accepted before the preflight existed")
				_, err = tenants.dao.Delete().SetId(tenant).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
			}
			tx, err := database.TxFromContext(ctx)
			Expect(err).NotTo(HaveOccurred())
			objectBefore, historyBefore := snapshot(ctx, tx, tenant)
			commitSetup()

			err = inTx(func(ctx context.Context, _ database.Tx) error {
				return completeDeletion(ctx, tenant, withFinalizer)
			})
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			Expect(inTx(func(ctx context.Context, tx database.Tx) error {
				objectAfter, historyAfter := snapshot(ctx, tx, tenant)
				Expect(objectAfter).To(Equal(objectBefore), "timestamp, version and finalizers must roll back")
				Expect(historyAfter).To(Equal(historyBefore), "both closed and current history must survive")
				read, err := accounts.Get(ctx, privatev1.ServiceAccountsGetRequest_builder{Id: account}.Build())
				if err != nil {
					return err
				}
				Expect(read.GetObject().GetMetadata().GetFinalizers()).To(ConsistOf(finalizers.Controller))
				return nil
			})).To(Succeed())

			Expect(inTx(func(ctx context.Context, _ database.Tx) error {
				_, err := accounts.Delete(ctx, privatev1.ServiceAccountsDeleteRequest_builder{Id: account}.Build())
				return err
			})).To(Succeed())
			err = inTx(func(ctx context.Context, _ database.Tx) error {
				return completeDeletion(ctx, tenant, withFinalizer)
			})
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition),
				"a deleting account is still a blocker until its cleanup finalizer completes")
			Expect(inTx(func(ctx context.Context, tx database.Tx) error {
				objectAfter, historyAfter := snapshot(ctx, tx, tenant)
				Expect(objectAfter).To(Equal(objectBefore))
				Expect(historyAfter).To(Equal(historyBefore))
				return nil
			})).To(Succeed())
			Expect(inTx(func(ctx context.Context, _ database.Tx) error {
				// Model successful controller/Keycloak cleanup through the DAO. This test proves the database
				// lifecycle, not real Keycloak deletion; the account must be archived, not merely soft-deleted.
				accountDAO, err := dao.NewGenericDAO[*privatev1.ServiceAccount]().SetLogger(logger).
					SetTenancyLogic(tenancy).Build()
				if err != nil {
					return err
				}
				read, err := accountDAO.Get().SetId(account).SetLock(true).Do(ctx)
				if err != nil {
					return err
				}
				read.GetObject().GetMetadata().SetFinalizers(nil)
				_, err = accountDAO.Update().SetObject(read.GetObject()).Do(ctx)
				return err
			})).To(Succeed())
			Expect(inTx(func(ctx context.Context, _ database.Tx) error {
				return completeDeletion(ctx, tenant, withFinalizer)
			})).To(Succeed())
			Expect(inTx(func(ctx context.Context, tx database.Tx) error {
				var live, archived, history, open int
				Expect(tx.QueryRow(ctx, `select count(*) from tenants where id = $1`, tenant).Scan(&live)).To(Succeed())
				Expect(tx.QueryRow(ctx, `select count(*) from archived_tenants where id = $1`, tenant).
					Scan(&archived)).To(Succeed())
				Expect(tx.QueryRow(ctx, `select count(*), count(*) filter (where data->'status'->>'effective_to_timestamp' is null)
					from tenant_billing_assignments where tenant = $1`, tenant).Scan(&history, &open)).To(Succeed())
				Expect(open).To(BeZero())
				Expect(live).To(BeZero())
				Expect(archived).To(Equal(1))
				marker, found, err := database.GetDeletedTenantIdentity(ctx, tenant)
				if err != nil {
					return err
				}
				Expect(found).To(BeTrue())
				Expect(marker.FinalizedAt).NotTo(BeNil())
				Expect(marker.BillingRetained).To(Equal(billed))
				if billed {
					Expect(history).To(Equal(2))
				} else {
					Expect(history).To(BeZero())
				}
				return nil
			})).To(Succeed())
		},
		Entry("direct Delete without billing", false, false),
		Entry("direct Delete with billing", false, true),
		Entry("last-finalizer Update without billing", true, false),
		Entry("last-finalizer Update with billing", true, true),
	)

	It("sees a concurrent service-account creation before completing deletion", func() {
		tenant := createTenant(false, true)
		tx, err := database.TxFromContext(ctx)
		Expect(err).NotTo(HaveOccurred())
		objectBefore, historyBefore := snapshot(ctx, tx, tenant)
		commitSetup()

		creator, err := tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		createCtx := database.TxIntoContext(ctx, creator)
		creatorEnded := false
		DeferCleanup(func() {
			if !creatorEnded {
				Expect(creator.End(createCtx)).To(Succeed())
			}
		})
		var creatorPID int32
		Expect(creator.QueryRow(createCtx, `select pg_backend_pid()`).Scan(&creatorPID)).To(Succeed())
		_, err = createAccount(createCtx, tenant)
		Expect(err).NotTo(HaveOccurred())
		deleteCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		result := make(chan error, 1)
		workerDone := make(chan struct{})
		DeferCleanup(func() {
			cancel()
			Eventually(workerDone, 10*time.Second).Should(BeClosed(),
				"the deletion worker must stop before the creator fixture is released")
		})
		go func() {
			defer GinkgoRecover()
			defer close(workerDone)
			_, err := database.WithNewTx(deleteCtx, func(ctx context.Context) (struct{}, error) {
				return struct{}{}, completeDeletion(ctx, tenant, false)
			})
			result <- err
		}()
		Eventually(func() (bool, error) {
			var blocked bool
			err := testPool.QueryRow(deleteCtx, `select exists(select 1 from pg_stat_activity
				where $1 = any(pg_blocking_pids(pid)))`, creatorPID).Scan(&blocked)
			return blocked, err
		}, 5*time.Second, 10*time.Millisecond).Should(BeTrue(), "observe real FK/tenant lock contention")
		Expect(creator.End(createCtx)).To(Succeed())
		creatorEnded = true
		var deleteErr error
		Eventually(result, 10*time.Second).Should(Receive(&deleteErr))
		Expect(status.Code(deleteErr)).To(Equal(codes.FailedPrecondition))
		Expect(inTx(func(ctx context.Context, tx database.Tx) error {
			objectAfter, historyAfter := snapshot(ctx, tx, tenant)
			Expect(objectAfter).To(Equal(objectBefore))
			Expect(historyAfter).To(Equal(historyBefore))
			return nil
		})).To(Succeed())
	})

	It("inventories every tenant foreign key in the fully migrated PostgreSQL schema", func() {
		tx, err := database.TxFromContext(ctx)
		Expect(err).NotTo(HaveOccurred())
		var inventory string
		Expect(tx.QueryRow(ctx, `select string_agg(format('%s: %s [%s]',
			conrelid::regclass, pg_get_constraintdef(oid), conname), E'\n' order by conrelid::regclass::text)
			from pg_constraint where contype = 'f' and confrelid = 'tenants'::regclass`).Scan(&inventory)).To(Succeed())
		fmt.Fprintln(GinkgoWriter, inventory)
		Expect(inventory).To(ContainSubstring("service_accounts: FOREIGN KEY (tenant) REFERENCES tenants(name)"))
		Expect(inventory).NotTo(ContainSubstring("tenant_billing_assignments:"))
		Expect(inventory).To(ContainSubstring("tenants: FOREIGN KEY (tenant) REFERENCES tenants(name)"))
		Expect(inventory).To(ContainSubstring("active_tenants: FOREIGN KEY (id) REFERENCES tenants(id) ON DELETE CASCADE"))
		Expect(inventory).To(ContainSubstring("tenant_domains: FOREIGN KEY (tenant) REFERENCES tenants(name) ON DELETE CASCADE"))
	})
})
