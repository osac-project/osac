//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create notification_intent table", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
	})

	It("enforces unique CloudEvent identity per tenant source id", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into notification_intent
            (tenant, source, id, kind, type, severity, topic, payload)
            values ('acme', 'osac-fulfillment', 'evt-1', 'event',
                    'osac.notification.event.resource_created', 'info',
                    'osac.notifications.acme', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var status string
		var attempts int
		Expect(conn.QueryRow(ctx, `select status, attempts from notification_intent
            where tenant = 'acme' and source = 'osac-fulfillment' and id = 'evt-1'`).
			Scan(&status, &attempts)).To(Succeed())
		Expect(status).To(Equal("pending"))
		Expect(attempts).To(Equal(0))

		_, err = conn.Exec(ctx, `insert into notification_intent
            (tenant, source, id, kind, type, severity, topic, payload)
            values ('acme', 'osac-fulfillment', 'evt-1', 'event',
                    'osac.notification.event.resource_created', 'info',
                    'osac.notifications.acme', '{}')`)
		Expect(err).To(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into notification_intent
            (tenant, source, id, kind, type, severity, topic, payload)
            values ('acme', 'osac-fulfillment-other', 'evt-1', 'event',
                    'osac.notification.event.resource_created', 'info',
                    'osac.notifications.acme', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into notification_intent
            (tenant, source, id, kind, type, severity, topic, payload)
            values ('other', 'osac-fulfillment', 'evt-1', 'event',
                    'osac.notification.event.resource_created', 'info',
                    'osac.notifications.other', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("allows failed status", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into notification_intent
            (tenant, source, id, kind, type, severity, topic, payload, status)
            values ('acme', 'osac-fulfillment', 'evt-failed', 'event',
                    'osac.notification.event.resource_created', 'info',
                    'osac.notifications.acme', '{}', 'failed')`)
		Expect(err).ToNot(HaveOccurred())
	})
})
