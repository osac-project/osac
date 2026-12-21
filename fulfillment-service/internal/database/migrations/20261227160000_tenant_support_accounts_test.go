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

var _ = DescribeMigration("Tenant support accounts", func() {
	It("starts without support accounts and preserves existing roles and grants", func(ctx context.Context) {
		access := func() []byte {
			GinkgoHelper()
			var data []byte
			Expect(conn.QueryRow(ctx, `select jsonb_build_object(
				'roles', (select jsonb_agg(r order by id) from roles r),
				'bindings', (select jsonb_agg(b order by id) from role_bindings b)
			)`).Scan(&data)).To(Succeed())
			return data
		}
		before := access()
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
		Expect(access()).To(MatchJSON(before))
		var count int
		Expect(conn.QueryRow(ctx, "select count(*) from tenant_support_accounts").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})
})
