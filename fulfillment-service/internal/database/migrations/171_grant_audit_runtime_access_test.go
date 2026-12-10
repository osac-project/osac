/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Grant audit runtime access", func() {
	BeforeEach(func(ctx context.Context) {
		_, err := conn.Exec(ctx, `create role osac_audit_consumer login`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `grant osac_audit_consumer to u`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, 170)).To(Succeed())
	})

	It("grants only the privileges required by the audit consumer", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `set role osac_audit_consumer`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into audit_records (id, name, tenant, deletion_timestamp, project, labels, annotations, data)
			values ('consumer-event', 'event-1', 'tenant-a', now(), ''::ltree, '{}'::jsonb, '{}'::jsonb, '{}'::jsonb)`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into active_audit_records (id) values ('consumer-event')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `delete from active_audit_records`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `select name, creation_timestamp, deletion_timestamp, version from audit_records`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `select id from audit_records`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `update audit_records set tenant = 'tenant-b'`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `delete from audit_records`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `reset role`)
		Expect(err).ToNot(HaveOccurred())
		var count int
		err = conn.QueryRow(ctx, `select count(*) from audit_records`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(Equal(1))
	})
})
