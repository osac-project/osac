/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Add actor to changes", func() {
	const (
		actor         = `{"service_account":{"name":"controller","project":"infra","tenant":"system"}}`
		insertProject = `
			insert into projects (id, tenant, project, name, creator, data)
			values ($1, 'system', '', $1::text::ltree, 'system', '{}')`
	)

	type change struct {
		Op    string
		Actor []byte
	}

	readChanges := func(ctx context.Context, id string) []change {
		rows, err := conn.Query(ctx, `
			select op, actor
			from changes
			where "table" = 'projects' and data->>'id' = $1
			order by id
		`, id)
		Expect(err).ToNot(HaveOccurred())
		changes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[change])
		Expect(err).ToNot(HaveOccurred())
		return changes
	}

	It("keeps pending changes and new changes without an actor readable", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertProject, "before-migration")
		Expect(err).ToNot(HaveOccurred())
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err = conn.Exec(ctx, insertProject, "no-actor")
		Expect(err).ToNot(HaveOccurred())

		Expect(readChanges(ctx, "before-migration")).To(Equal([]change{{Op: "INSERT"}}))
		Expect(readChanges(ctx, "no-actor")).To(Equal([]change{{Op: "INSERT"}}))
	})

	It("attributes insert, update, signal, and delete without leaking the actor", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select set_config('osac.actor', $1, true)`, actor)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, insertProject, "attributed")
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `update projects set data = '{"spec":{"title":"Updated"}}' where id = 'attributed'`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `select set_config('osac.signal', 'on', true)`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `update projects set data = data where id = 'attributed'`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `delete from projects where id = 'attributed'`)
			return err
		})
		Expect(err).ToNot(HaveOccurred())

		changes := readChanges(ctx, "attributed")
		operations := []string{"INSERT", "UPDATE", "SIGNAL", "DELETE"}
		Expect(changes).To(HaveLen(len(operations)))
		for i, op := range operations {
			Expect(changes[i].Op).To(Equal(op))
			Expect(changes[i].Actor).To(MatchJSON(actor), "actor for %s", op)
		}

		// Reuse the same connection after the transaction with an actor commits.
		_, err = conn.Exec(ctx, insertProject, "later-transaction")
		Expect(err).ToNot(HaveOccurred())
		Expect(readChanges(ctx, "later-transaction")).To(Equal([]change{{Op: "INSERT"}}))
	})

	It("stores SQL NULL when the actor is cleared in the same transaction", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select set_config('osac.actor', $1, true)`, actor)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `select set_config('osac.actor', '', true)`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, insertProject, "cleared")
			return err
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(readChanges(ctx, "cleared")).To(Equal([]change{{Op: "INSERT"}}))
	})

	It("rolls back the object and outbox row together", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		tx, err := conn.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func(ctx context.Context) { _ = tx.Rollback(ctx) })

		_, err = tx.Exec(ctx, `select set_config('osac.actor', $1, true)`, actor)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, insertProject, "rolled-back")
		Expect(err).ToNot(HaveOccurred())
		Expect(tx.Rollback(ctx)).To(Succeed())

		Expect(readChanges(ctx, "rolled-back")).To(BeEmpty())
		var exists bool
		err = conn.QueryRow(ctx, `select exists (select 1 from projects where id = 'rolled-back')`).Scan(&exists)
		Expect(err).ToNot(HaveOccurred())
		Expect(exists).To(BeFalse())

		_, err = conn.Exec(ctx, insertProject, "after-rollback")
		Expect(err).ToNot(HaveOccurred())
		Expect(readChanges(ctx, "after-rollback")).To(Equal([]change{{Op: "INSERT"}}))
	})

	It("rejects the mutation when the actor setting is malformed JSON", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select set_config('osac.actor', 'invalid', true)`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, insertProject, "invalid-actor")
			return err
		})
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue(), "expected a PostgreSQL error, got %v", err)
		Expect(pgErr.Code).To(Equal("22P02"))
		Expect(readChanges(ctx, "invalid-actor")).To(BeEmpty())
	})
})
