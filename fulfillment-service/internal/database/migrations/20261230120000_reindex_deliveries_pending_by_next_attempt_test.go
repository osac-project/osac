/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Reindex deliveries pending by next attempt", func() {
	indexDef := func(ctx context.Context) string {
		var def string
		Expect(conn.QueryRow(ctx, `
			select indexdef from pg_indexes
			where schemaname = 'public'
				and tablename = 'notification_subscription_deliveries'
				and indexname = 'notification_subscription_deliveries_pending_by_next_attempt'
		`).Scan(&def)).To(Succeed())
		return def
	}

	It("rebuilds the pending-retry index on the renamed next_attempt_timestamp key", func(ctx context.Context) {
		// Before the migration the index still targets the pre-rename key:
		def := indexDef(ctx)
		Expect(def).To(ContainSubstring(`'{status,next_attempt_time}'`))
		Expect(def).ToNot(ContainSubstring(`'{status,next_attempt_timestamp}'`))

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		// After the migration the same index covers the renamed key with the
		// original pending-state predicate intact:
		def = indexDef(ctx)
		Expect(def).To(ContainSubstring(`'{status,next_attempt_timestamp}'`))
		Expect(def).ToNot(ContainSubstring(`'{status,next_attempt_time}'`))
		// pg_get_indexdef prints 'epoch' as its UTC instant, so the assertion
		// uses the normalized literal, like the other index-def specs.
		Expect(def).To(ContainSubstring(
			"WHERE ((deletion_timestamp = '1970-01-01 00:00:00+00'::timestamp with time zone"))
		Expect(def).To(ContainSubstring("NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_PENDING"))
	})
})
