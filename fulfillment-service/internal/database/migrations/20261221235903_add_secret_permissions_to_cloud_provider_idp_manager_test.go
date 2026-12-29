/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Add Secret permissions to cloud provider IdP manager", func() {
	It("adds public Secret CRUD permissions without changing existing permissions", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var permissions []byte
		Expect(conn.QueryRow(ctx, `select data #> '{spec,permissions}'
			from roles where id = '019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03'`).
			Scan(&permissions)).To(Succeed())
		Expect(string(permissions)).To(MatchJSON(`[
			{"service":"osac.public.identityproviders","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.roles","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.rolebindings","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.users","methods":["get","list"]},
			{"service":"osac.public.secrets","methods":["create","delete","get","list","update"]}
		]`))
	})
})
