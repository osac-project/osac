/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Retire VM lister", func() {
	It("keeps the existing VM viewer as the shared read role", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
		var roles []string
		Expect(conn.QueryRow(ctx, `
			select array_agg(name) from roles
			where tenant = 'shared' and name in ('vm-lister', 'compute-instance-viewer')
		`).Scan(&roles)).To(Succeed())
		Expect(roles).To(ConsistOf("compute-instance-viewer"))
	})

	It("does not remove or broaden a List-only grant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into role_bindings (id, name, tenant, data)
			select 'prior-grant', 'prior-grant', 'system',
				jsonb_build_object('spec', jsonb_build_object('role', jsonb_build_object('id', id)))
			from roles where name = 'vm-lister'
		`)
		Expect(err).NotTo(HaveOccurred())
		Expect(tool.Migrate(ctx, migrationVersion)).To(MatchError(ContainSubstring("remove references to vm-lister")))
		_, err = conn.Exec(ctx, "delete from role_bindings where id = 'prior-grant'")
		Expect(err).NotTo(HaveOccurred())
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
	})
})
