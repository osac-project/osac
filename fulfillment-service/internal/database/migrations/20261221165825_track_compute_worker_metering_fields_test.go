// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package migrations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Track compute worker metering fields", func() {
	It("accepts the first values but rejects clearing either metering field", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `
			insert into clusters (id, name, tenant, data) values ('c', 'c', 'system', '{}');
			insert into compute_instances (id, name, tenant, data) values ('vm', 'vm', 'system', '{}');
			update compute_instances set data = '{"status":{"cluster":{"id":"c"},"node_set":"workers"}}'
			where id = 'vm'`)
		Expect(err).NotTo(HaveOccurred())

		for _, field := range []string{"cluster", "node_set"} {
			_, err = conn.Exec(ctx, `update compute_instances set data = data #- array['status', $1::text]
				where id = 'vm'`, field)
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue(), "clearing %s: %v", field, err)
			Expect(pgErr.Code).To(Equal("Z0006"))
		}
	})
})
