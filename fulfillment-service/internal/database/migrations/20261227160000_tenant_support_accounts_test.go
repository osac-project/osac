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
	"google.golang.org/protobuf/encoding/protojson"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Tenant support accounts", func() {
	It("publishes a VM List-only role without creating accounts or use grants", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
		var raw []byte
		Expect(conn.QueryRow(ctx, "select data from roles where tenant='shared' and name='vm-lister'").Scan(&raw)).To(Succeed())
		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(raw, role)).To(Succeed())
		rules := role.GetSpec().GetPermissions()
		Expect(rules).To(HaveLen(1))
		Expect(rules[0].GetService()).To(Equal("osac.public.computeinstances"))
		Expect(rules[0].GetMethods()).To(Equal([]string{"list"}))
		var count int
		Expect(conn.QueryRow(ctx, "select count(*) from tenant_support_accounts").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})
})
