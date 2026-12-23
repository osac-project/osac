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

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

var _ = DescribeMigration("Grant audit API read access", func() {
	It("allows audit SELECT without changing consumer insert-only access", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `set role osac_audit_api_reader`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `select id, tenant, data from audit_records`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `reset role`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `set role osac_audit_api_reader`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into audit_records
			(id, name, tenant, deletion_timestamp, project, labels, annotations, data)
			values ('reader-write', 'event-2', 'tenant-a', now(), ''::ltree, '{}'::jsonb, '{}'::jsonb, '{}'::jsonb)`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `reset role`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `set role osac_audit_consumer`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `select id from audit_records`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `select name, creation_timestamp, deletion_timestamp, version from audit_records`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into audit_records
			(id, name, tenant, deletion_timestamp, project, labels, annotations, data)
			values ('consumer-event', 'event-1', 'tenant-a', now(), ''::ltree, '{}'::jsonb, '{}'::jsonb, '{}'::jsonb)`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `select id from audit_records`)
		Expect(err).To(HaveOccurred())
		_, err = conn.Exec(ctx, `reset role`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("seeds audit List only for the intended Roles", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rows, err := conn.Query(ctx, `select name from roles
			where data #> '{spec,permissions}' @>
			  '[{"service":"osac.public.auditrecords","methods":["list"]}]'
			order by name`)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			Expect(rows.Scan(&name)).To(Succeed())
			names = append(names, name)
		}
		Expect(rows.Err()).ToNot(HaveOccurred())
		Expect(names).To(ConsistOf("cloud-provider-admin", "cloud-provider-reader", "tenant-admin"))
	})

	It("includes the new List permission only on the intended Roles", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rows, err := conn.Query(ctx, `select name, data from roles
			where name in ('cloud-provider-admin', 'cloud-provider-reader', 'tenant-admin',
				'tenant-reader', 'tenant-user')`)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		expected := map[string]bool{
			"cloud-provider-admin":  true,
			"cloud-provider-reader": true,
			"tenant-admin":          true,
			"tenant-reader":         false,
			"tenant-user":           false,
		}
		seen := map[string]bool{}
		for rows.Next() {
			var name string
			var data []byte
			Expect(rows.Scan(&name, &data)).To(Succeed())
			role := &privatev1.Role{}
			Expect(protojson.Unmarshal(data, role)).To(Succeed(), "role %q", name)
			hasAuditList := false
			for _, rule := range role.GetSpec().GetPermissions() {
				methods := rule.GetMethods()
				if rule.GetService() == "osac.public.auditrecords" && len(methods) == 1 && methods[0] == "list" {
					hasAuditList = true
				}
			}
			Expect(hasAuditList).To(Equal(expected[name]), "role %q", name)
			seen[name] = true
		}
		Expect(rows.Err()).ToNot(HaveOccurred())
		Expect(seen).To(HaveLen(len(expected)))
	})

	It("preserves an existing audit-record permission rule", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `update roles
			set data = jsonb_set(data, '{spec,permissions}', data #> '{spec,permissions}' ||
				'[{"service":"osac.public.auditrecords","methods":["get"]}]')
			where name = 'tenant-admin' and tenant = 'shared'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var rules int
		Expect(conn.QueryRow(ctx, `select count(*)
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') as rule
			where r.name = 'tenant-admin' and r.tenant = 'shared'
			  and rule->>'service' = 'osac.public.auditrecords'`).Scan(&rules)).To(Succeed())
		Expect(rules).To(Equal(1))

		var methods []string
		Expect(conn.QueryRow(ctx, `select array(
			select method
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') as rule,
				jsonb_array_elements_text(rule->'methods') as method
			where r.name = 'tenant-admin' and r.tenant = 'shared'
			  and rule->>'service' = 'osac.public.auditrecords'
			order by method)`).Scan(&methods)).To(Succeed())
		Expect(methods).To(Equal([]string{"get"}))
	})
})
