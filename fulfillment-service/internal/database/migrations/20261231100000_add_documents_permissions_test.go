/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Add Documents permissions", func() {
	readRoleIDs := map[string]string{
		"tenant-admin":               "019dd9f6-36cd-78bf-9fa2-1be4464108b0",
		"tenant-reader":              "019dd9f6-36ce-78fc-96d8-b87cf58bf14c",
		"tenant-user":                "019dd9f6-36cf-77bc-8041-c6a6a415c185",
		"tenant-idp-manager":         "019dd9f6-d573-beaa-41c5-96965e594cc6",
		"tenant-automation":          "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511",
		"project-viewer":             "d39c1a91-3e13-4c8c-a123-75d513f50fab",
		"project-manager":            "d6d219c5-6d62-4374-8f38-858692bee191",
		"managed-tenant-admin":       "c1313d76-2d2c-4b99-992d-57615414b927",
		"managed-tenant-idp-manager": "d426fd26-cf96-43bb-a451-27c066129a0c",
	}
	mutationRoleIDs := map[string]string{
		"tenant-admin":               "019dd9f6-36cd-78bf-9fa2-1be4464108b0",
		"tenant-user":                "019dd9f6-36cf-77bc-8041-c6a6a415c185",
		"tenant-idp-manager":         "019dd9f6-d573-beaa-41c5-96965e594cc6",
		"tenant-automation":          "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511",
		"project-manager":            "d6d219c5-6d62-4374-8f38-858692bee191",
		"managed-tenant-admin":       "c1313d76-2d2c-4b99-992d-57615414b927",
		"managed-tenant-idp-manager": "d426fd26-cf96-43bb-a451-27c066129a0c",
	}

	rolePermissions := func(ctx context.Context, id string) []*privatev1.PermissionRule {
		var data []byte
		Expect(conn.QueryRow(ctx, `select data from roles where id = $1`, id).
			Scan(&data)).To(Succeed())
		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())
		return role.GetSpec().GetPermissions()
	}

	hasRule := func(
		rules []*privatev1.PermissionRule, service string, methods ...string,
	) bool {
		for _, rule := range rules {
			if rule.GetService() != service {
				continue
			}
			found := make(map[string]bool, len(rule.GetMethods()))
			for _, method := range rule.GetMethods() {
				found[method] = true
			}
			match := true
			for _, method := range methods {
				match = match && found[method]
			}
			if match {
				return true
			}
		}
		return false
	}

	documentsRules := func(
		rules []*privatev1.PermissionRule, service string,
	) [][]string {
		result := make([][]string, 0)
		for _, rule := range rules {
			if rule.GetService() != service {
				continue
			}
			result = append(result, append([]string(nil), rule.GetMethods()...))
		}
		return result
	}

	It("adds Documents permissions to the intended built-in roles", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		for name, id := range readRoleIDs {
			rules := rolePermissions(ctx, id)
			Expect(hasRule(rules, "osac.public.documents", "get", "list")).
				To(BeTrue(), "role %s", name)
		}
		for name, id := range mutationRoleIDs {
			rules := rolePermissions(ctx, id)
			Expect(hasRule(rules, "osac.private.documents", "create", "delete", "update")).
				To(BeTrue(), "role %s", name)
		}

		readerRules := rolePermissions(ctx, readRoleIDs["tenant-reader"])
		readerPrivateRules := documentsRules(
			readerRules, "osac.private.documents",
		)
		Expect(readerPrivateRules).To(BeEmpty())
		viewerRules := rolePermissions(ctx, readRoleIDs["project-viewer"])
		viewerPrivateRules := documentsRules(
			viewerRules, "osac.private.documents",
		)
		Expect(viewerPrivateRules).To(BeEmpty())
	})

	It("merges missing methods into a partial built-in Documents rule", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `update roles
			set data = jsonb_set(data, '{spec,permissions}',
				coalesce(data #> '{spec,permissions}', '[]'::jsonb) ||
				'[{"service":"osac.public.documents","methods":["get"]}]'::jsonb)
			where id = $1`, readRoleIDs["tenant-reader"])
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rules := rolePermissions(ctx, readRoleIDs["tenant-reader"])
		publicRules := 0
		for _, rule := range rules {
			if rule.GetService() != "osac.public.documents" {
				continue
			}
			publicRules++
			Expect(rule.GetMethods()).To(ConsistOf("get", "list"))
		}
		Expect(publicRules).To(Equal(1))
	})

	It("fails the rollout preflight for a legacy Document without a typed owner", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, data)
			values ('documents-legacy-tenant', 'documents-legacy-tenant',
				'documents-legacy-tenant', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into documents (id, name, tenant, project, data)
			values ('documents-legacy-invalid-owner', 'documents-legacy-invalid-owner',
				'documents-legacy-tenant', ''::ltree, '{}')`)
		Expect(err).ToNot(HaveOccurred())

		err = tool.Migrate(ctx, migrationVersion)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Documents rollout preflight failed"))
		Expect(err.Error()).To(ContainSubstring("documents-legacy-invalid-owner"))
		Expect(err.Error()).To(ContainSubstring("typed owner"))
	})

	It("merges partial Documents rules and preserves unrelated permissions", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `update roles
			set data = jsonb_set(data, '{spec,permissions}',
				coalesce(data #> '{spec,permissions}', '[]'::jsonb) ||
				'[{"service":"osac.public.documents","methods":["get"]},
				  {"service":"osac.private.documents","methods":["create"]}]'::jsonb)
			where id = $1`, readRoleIDs["tenant-admin"])
		Expect(err).ToNot(HaveOccurred())
		before := rolePermissions(ctx, readRoleIDs["tenant-admin"])

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rules := rolePermissions(ctx, readRoleIDs["tenant-admin"])
		Expect(rules).To(HaveLen(len(before)))
		publicRules := 0
		for _, rule := range rules {
			if rule.GetService() != "osac.public.documents" {
				continue
			}
			publicRules++
			Expect(rule.GetMethods()).To(ConsistOf("get", "list"))
		}
		Expect(publicRules).To(Equal(1))
		privateRules := 0
		for _, rule := range rules {
			if rule.GetService() != "osac.private.documents" {
				continue
			}
			privateRules++
			Expect(rule.GetMethods()).To(ConsistOf("create", "delete", "update"))
		}
		Expect(privateRules).To(Equal(1))
		Expect(rules).NotTo(BeEmpty())
	})
})
