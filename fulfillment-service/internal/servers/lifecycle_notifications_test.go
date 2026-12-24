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
	"encoding/json"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("lifecycle notification mapping", func() {
	DescribeTable("compute instance states",
		func(state privatev1.ComputeInstanceState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := computeInstanceLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("starting → provisioning",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("running → ready",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("stopping is ignored",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STOPPING,
			"", "", false),
	)

	DescribeTable("cluster states",
		func(state privatev1.ClusterState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := clusterLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("progressing → provisioning",
			privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("ready → ready",
			privatev1.ClusterState_CLUSTER_STATE_READY,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.ClusterState_CLUSTER_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("deleting is ignored",
			privatev1.ClusterState_CLUSTER_STATE_DELETING,
			"", "", false),
	)

	DescribeTable("bare metal instance states",
		func(state privatev1.BareMetalInstanceState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := bareMetalInstanceLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("provisioning → provisioning",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("starting is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STARTING,
			"", "", false),
		Entry("running → ready",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("stopping is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPING,
			"", "", false),
		Entry("stopped is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPED,
			"", "", false),
		Entry("deleting is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING,
			"", "", false),
	)
})

var _ = Describe("lifecycle notification recipients", func() {
	var (
		ctx    context.Context
		pool   *pgxpool.Pool
		tm     database.TxManager
		tenant string
	)

	BeforeEach(func() {
		var err error
		ctx = context.Background()

		db, err := server.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)

		pool, err = db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)

		tm, err = database.NewTxManager().
			SetLogger(slog.Default()).
			SetPool(pool).
			Build()
		Expect(err).ToNot(HaveOccurred())

		tenant = "lifecycle-creator-" + uuid.NewString()[:8]
		_, err = pool.Exec(ctx, `
			insert into tenants (id, name, tenant, creator, data)
			values ($1, $1, $1, 'system', '{}')
		`, tenant)
		Expect(err).ToNot(HaveOccurred())
	})

	withTx := func(fn func(context.Context)) {
		tx, err := tm.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		defer func() {
			Expect(tx.End(ctx)).To(Succeed())
		}()
		fn(database.TxIntoContext(ctx, tx))
	}

	readRecipient := func() string {
		var data []byte
		err := pool.QueryRow(ctx, `
			select data from notification_outbox where tenant = $1
		`, tenant).Scan(&data)
		Expect(err).ToNot(HaveOccurred())
		var payload notificationOutboxPayload
		Expect(json.Unmarshal(data, &payload)).To(Succeed())
		Expect(payload.Recipients).To(HaveLen(1))
		return payload.Recipients[0]
	}

	countOutbox := func() int {
		var count int
		Expect(pool.QueryRow(ctx,
			`select count(*) from notification_outbox where tenant = $1`, tenant,
		).Scan(&count)).To(Succeed())
		return count
	}

	It("uses the stored creator when the candidate omits creator", func() {
		current := privatev1.Cluster_builder{
			Id: "cluster-1",
			Metadata: privatev1.Metadata_builder{
				Tenant:  tenant,
				Name:    "prod",
				Creator: "alice",
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
			}.Build(),
		}.Build()
		candidate := privatev1.Cluster_builder{
			Id: "cluster-1",
			Metadata: privatev1.Metadata_builder{
				Tenant: tenant,
				Name:   "prod",
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_READY,
			}.Build(),
		}.Build()

		withTx(func(txCtx context.Context) {
			Expect(enqueueClusterLifecycleNotification(txCtx, current, candidate)).To(Succeed())
		})
		Expect(readRecipient()).To(Equal("alice"))
	})

	It("uses the stored creator when the candidate carries a different creator", func() {
		current := privatev1.ComputeInstance_builder{
			Id: "ci-1",
			Metadata: privatev1.Metadata_builder{
				Tenant:  tenant,
				Name:    "vm-1",
				Creator: "alice",
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
			}.Build(),
		}.Build()
		candidate := privatev1.ComputeInstance_builder{
			Id: "ci-1",
			Metadata: privatev1.Metadata_builder{
				Tenant:  tenant,
				Name:    "vm-1",
				Creator: "bob",
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			}.Build(),
		}.Build()

		withTx(func(txCtx context.Context) {
			Expect(enqueueComputeInstanceLifecycleNotification(txCtx, current, candidate)).To(Succeed())
		})
		Expect(readRecipient()).To(Equal("alice"))
	})

	It("resolves a creator stored as a user id to the login username", func() {
		// Attribution records the creator as the user's id, whose sanitized
		// name differs from the login the inbox matches.
		_, err := pool.Exec(ctx, `
			insert into users (id, name, tenant, data)
			values ('user-uuid-1', 'tenant1-admin', $1,
			jsonb_build_object('spec', jsonb_build_object('username', 'tenant1_admin')))`,
			tenant)
		Expect(err).ToNot(HaveOccurred())

		current := privatev1.Cluster_builder{
			Id: "cluster-2",
			Metadata: privatev1.Metadata_builder{
				Tenant:  tenant,
				Name:    "prod",
				Creator: "user-uuid-1",
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
			}.Build(),
		}.Build()
		candidate := privatev1.Cluster_builder{
			Id: "cluster-2",
			Metadata: privatev1.Metadata_builder{
				Tenant: tenant,
				Name:   "prod",
			}.Build(),
			Status: privatev1.ClusterStatus_builder{
				State: privatev1.ClusterState_CLUSTER_STATE_READY,
			}.Build(),
		}.Build()

		withTx(func(txCtx context.Context) {
			Expect(enqueueClusterLifecycleNotification(txCtx, current, candidate)).To(Succeed())
		})
		Expect(readRecipient()).To(Equal("tenant1_admin"))
	})

	It("skips enqueue when the stored creator is empty", func() {
		current := privatev1.BareMetalInstance_builder{
			Id: "bmi-1",
			Metadata: privatev1.Metadata_builder{
				Tenant: tenant,
				Name:   "node-1",
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
			}.Build(),
		}.Build()
		candidate := privatev1.BareMetalInstance_builder{
			Id: "bmi-1",
			Metadata: privatev1.Metadata_builder{
				Tenant:  tenant,
				Name:    "node-1",
				Creator: "bob",
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING,
			}.Build(),
		}.Build()

		withTx(func(txCtx context.Context) {
			Expect(enqueueBareMetalInstanceLifecycleNotification(txCtx, current, candidate)).To(Succeed())
		})
		Expect(countOutbox()).To(BeZero())
	})
})
