/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package database

import (
	"context"
	"database/sql"
	"math"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration history", func() {
	It("records each embedded upgrade once, including after restart", func(ctx context.Context) {
		instance, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(instance.Close)
		url, err := instance.Url(ctx)
		Expect(err).NotTo(HaveOccurred())
		runner, err := NewTool().SetLogger(logger).SetURL(url).Build()
		Expect(err).NotTo(HaveOccurred())
		Expect(runner.Migrate(ctx, math.MaxInt64)).To(Succeed())
		conn, err := instance.Connection(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		files, err := migrationsFS.ReadDir("migrations")
		Expect(err).NotTo(HaveOccurred())
		var applied, distinct int
		Expect(conn.QueryRow(ctx, `select count(*), count(distinct version_id)
			from osac_migrations.goose_db_version where is_applied and version_id > 0`).
			Scan(&applied, &distinct)).To(Succeed())
		Expect(applied).To(Equal(len(files)))
		Expect(distinct).To(Equal(applied))
	})

	It("applies a late timestamp once when two migrators restart", func(ctx context.Context) {
		instance, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(instance.Close)
		url, err := instance.Url(ctx)
		Expect(err).NotTo(HaveOccurred())
		db, err := sql.Open("pgx", url)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.ExecContext(ctx, "create table migration_run(label text not null)")
		Expect(err).NotTo(HaveOccurred())
		fixture := func(label string) *fstest.MapFile {
			return &fstest.MapFile{Data: []byte("-- +goose Up\ninsert into migration_run values ('" + label + "');\n")}
		}
		// These inserts are deliberately not idempotent: a replay would produce an extra row.
		source := fstest.MapFS{"20261222110000_second.up.sql": fixture("B")}
		runner := &tool{logger: logger}
		Expect(runner.migrateFS(ctx, db, source, math.MaxInt64)).To(Succeed())
		source["20261222100000_first.up.sql"] = fixture("A")
		start, done := make(chan struct{}), make(chan error, 2)
		for range 2 {
			go func() {
				<-start
				done <- runner.migrateFS(ctx, db, source, math.MaxInt64)
			}()
		}
		close(start)
		err1, err2 := <-done, <-done
		Expect(err1).NotTo(HaveOccurred())
		Expect(err2).NotTo(HaveOccurred())
		Expect(runner.migrateFS(ctx, db, source, math.MaxInt64)).To(Succeed())
		var effects string
		Expect(db.QueryRowContext(ctx, "select string_agg(label, ',' order by label) from migration_run").Scan(&effects)).To(Succeed())
		Expect(effects).To(Equal("A,B"))
	})
})
