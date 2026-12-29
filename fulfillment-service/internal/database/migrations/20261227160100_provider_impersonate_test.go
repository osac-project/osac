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

var _ = DescribeMigration("Provider impersonate", func() {
	It("grants impersonate only to the canonical cloud provider admin", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
		var roles []string
		Expect(conn.QueryRow(ctx, `select array_agg(role_id) from role_capabilities where capability='impersonate'`).Scan(&roles)).To(Succeed())
		Expect(roles).To(ConsistOf("019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"))
	})
})
