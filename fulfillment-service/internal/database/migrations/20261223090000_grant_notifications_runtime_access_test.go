/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Grant notifications runtime access", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `set role osac_notifications`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("grants only the privileges the notifications service needs", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into notification_intent (tenant, source, id, kind, type, severity, topic, payload, status)
			values ('acme', 'osac://test', 'evt-1', 'event', 'osac.notification.event.test', 'info',
				'osac.notifications.acme', '{}'::jsonb, 'pending')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			select tenant, source, id, status, attempts from notification_intent
			where status = 'pending' order by creation_timestamp for update skip locked`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update notification_intent set status = 'completed', attempts = attempts + 1`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into notification_intent (tenant, source, id, kind, type, severity, topic, payload, status, attempts)
			values ('acme', 'osac://test', 'evt-2', 'event', 'osac.notification.event.test', 'info',
				'osac.notifications.acme', '{}'::jsonb, 'pending', 0)`)
		Expect(err).To(MatchError(ContainSubstring("permission denied for table")))
		_, err = conn.Exec(ctx, `update notification_intent set tenant = 'acme-2'`)
		Expect(err).To(MatchError(ContainSubstring("permission denied for table")))
		_, err = conn.Exec(ctx, `delete from notification_intent`)
		Expect(err).To(MatchError(ContainSubstring("permission denied for table")))
		_, err = conn.Exec(ctx, `select * from notifications`)
		Expect(err).To(MatchError(ContainSubstring("permission denied for table")))
		_, err = conn.Exec(ctx, `insert into notifications (id, name, tenant, data) values ('n-1', 'n-1', 'acme', '{}'::jsonb)`)
		Expect(err).To(MatchError(ContainSubstring("permission denied for table")))
		_, err = conn.Exec(ctx, `reset role`)
		Expect(err).ToNot(HaveOccurred())
		var count int
		err = conn.QueryRow(ctx, `select count(*) from notification_intent`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(Equal(1))
	})
})
