/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Check delivery subscription tenant", func() {
	const insertDelivery = `insert into notification_subscription_deliveries (id, name, tenant, data)
		values ($1, $2, $3, $4)`

	deliveryData := func(subscriptionID string) string {
		return fmt.Sprintf(`{"spec":{"subscription":{"id":"%s"},`+
			`"event":{"id":"evt-1","source":"osac-billing"}},`+
			`"status":{"state":"NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_PENDING"}}`, subscriptionID)
	}

	expectReferenceRejection := func(err error, subscriptionID, tenant string) {
		GinkgoHelper()
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue(), "expected PostgreSQL rejection: %v", err)
		Expect(pgErr.Code).To(Equal("Z0002"))
		Expect(pgErr.Message).To(Equal(
			fmt.Sprintf("subscription '%s' does not exist in tenant '%s'", subscriptionID, tenant)))
	}

	expectInUseRejection := func(err error, subscriptionID string) {
		GinkgoHelper()
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue(), "expected PostgreSQL rejection: %v", err)
		Expect(pgErr.Code).To(Equal("Z0003"))
		Expect(pgErr.Message).To(Equal(
			fmt.Sprintf("cannot delete subscription '%s': it has pending deliveries", subscriptionID)))
	}

	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('del-sub-tenant-a', 'del-sub-tenant-a', 'del-sub-tenant-a', 'system', '{}'),
			       ('del-sub-tenant-b', 'del-sub-tenant-b', 'del-sub-tenant-b', 'system', '{}')
			on conflict do nothing`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into notification_subscriptions (id, name, tenant, data)
			values ('del-sub-1', 'quota-warn', 'del-sub-tenant-a', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("accepts writes for a delivery that references a live subscription in its tenant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-a", deliveryData("del-sub-1"))
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscription_deliveries
			set data = jsonb_set(data, '{status,state}', '"NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_DELIVERED"')
			where id = 'd1'`)
		Expect(err).ToNot(HaveOccurred())
		var state string
		Expect(conn.QueryRow(ctx, `select data #>> '{status,state}'
			from notification_subscription_deliveries where id = 'd1'`).Scan(&state)).To(Succeed())
		Expect(state).To(Equal("NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_DELIVERED"))
	})

	It("rejects a delivery that references a missing subscription", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery,
			"d1", "del-1", "del-sub-tenant-a", deliveryData("no-such-subscription"))
		expectReferenceRejection(err, "no-such-subscription", "del-sub-tenant-a")
	})

	It("rejects a delivery whose tenant differs from the subscription's tenant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-b", deliveryData("del-sub-1"))
		expectReferenceRejection(err, "del-sub-1", "del-sub-tenant-b")
	})

	It("rejects soft-deleting a subscription that a pending delivery still references", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-a", deliveryData("del-sub-1"))
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscriptions
			set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'del-sub-1'`)
		expectInUseRejection(err, "del-sub-1")
	})

	It("rejects soft-deleting a subscription that a retained delivery still references", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-a", deliveryData("del-sub-1"))
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscription_deliveries
			set data = jsonb_set(data, '{status,state}', '"NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_RETAINED"')
			where id = 'd1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscriptions
			set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'del-sub-1'`)
		expectInUseRejection(err, "del-sub-1")
	})

	It("allows soft-deleting a subscription once its delivery reached a terminal state", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-a", deliveryData("del-sub-1"))
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscription_deliveries
			set data = jsonb_set(data, '{status,state}', '"NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_DELIVERED"')
			where id = 'd1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscriptions
			set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'del-sub-1'`)
		Expect(err).ToNot(HaveOccurred())
		var deleted bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp != 'epoch'
			from notification_subscriptions where id = 'del-sub-1'`).Scan(&deleted)).To(Succeed())
		Expect(deleted).To(BeTrue())
	})

	It("allows soft-deleting a subscription once its deliveries are soft-deleted", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertDelivery, "d1", "del-1", "del-sub-tenant-a", deliveryData("del-sub-1"))
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscription_deliveries
			set deletion_timestamp = '2026-11-01T00:00:00Z' where id = 'd1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_subscriptions
			set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'del-sub-1'`)
		Expect(err).ToNot(HaveOccurred())
		var deleted bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp != 'epoch'
			from notification_subscriptions where id = 'del-sub-1'`).Scan(&deleted)).To(Succeed())
		Expect(deleted).To(BeTrue())
	})
})
