/*
Copyright (c) 2025 Red Hat Inc.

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
	neturl "net/url"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
)

var _ = Describe("Database tool", func() {
	var tmpDir string

	// writeFile creates a file with the given name and content inside tmpDir and returns its path.
	writeFile := func(name, content string) string {
		path := filepath.Join(tmpDir, name)
		ExpectWithOffset(1, os.WriteFile(path, []byte(content), 0600)).To(Succeed())
		return path
	}

	BeforeEach(func() {
		var err error
		tmpDir, err = os.MkdirTemp("", "*.test")
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(os.RemoveAll, tmpDir)
	})

	Describe("Tenant identity schema classification", func() {
		var checker Tool

		BeforeEach(func(ctx context.Context) {
			instance, err := server.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(instance.Close)
			url, err := instance.Url(ctx)
			Expect(err).ToNot(HaveOccurred())
			checker, err = NewTool().SetLogger(logger).SetURL(url).Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("classifies deleted tenant identities as minimal non-object storage", func(ctx context.Context) {
			pool, err := checker.Pool(ctx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)
			implementation := checker.(*tool)
			columns, err := implementation.fetchColumns(ctx, pool, "deleted_tenant_identities")
			Expect(err).ToNot(HaveOccurred())
			Expect(columns).To(Equal(map[string]string{
				"tenant_name":        "text",
				"tenant_created_at":  "timestamp with time zone",
				"deletion_timestamp": "timestamp with time zone",
				"deleted_by":         "text",
				"finalized_at":       "timestamp with time zone",
				"billing_retained":   "boolean",
			}))
			Expect(implementation.checkPrimaryKey(ctx, pool, "deleted_tenant_identities", "tenant_name")).To(BeZero())
			var forbidden int
			Expect(pool.QueryRow(ctx, `select
				(select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
				 where n.nspname = 'public' and c.relname in
				 ('active_deleted_tenant_identities', 'archived_deleted_tenant_identities')) +
				(select count(*) from pg_trigger t join pg_proc p on p.oid = t.tgfoid
				 where t.tgrelid = 'deleted_tenant_identities'::regclass and not t.tgisinternal
				 and (t.tgname in ('enqueue_change', 'materialize_active_objects')
				      or p.proname in ('enqueue_change', 'materialize_active_objects'))) +
				(select count(*) from pg_constraint where conrelid = 'deleted_tenant_identities'::regclass
				 and contype = 'f' and confrelid = 'tenants'::regclass)
			`).Scan(&forbidden)).To(Succeed())
			Expect(forbidden).To(BeZero(), "identity evidence must not acquire resource companions, publication or a live FK")
			objects, err := implementation.listObjectTables(ctx, pool)
			Expect(err).ToNot(HaveOccurred())
			Expect(objects).ToNot(ContainElement("deleted_tenant_identities"))
			Expect(objects).To(ContainElement("tenants"))
			Expect(objects).To(ContainElement("billing_accounts"))
			Expect(objects).To(ContainElement("tenant_billing_assignments"))
			Expect(checker.CheckSchema(ctx)).To(Succeed())
		})

		DescribeTable("detects schema drift",
			func(ctx context.Context, mutation string) {
				pool, err := checker.Pool(ctx)
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(pool.Close)
				_, err = pool.Exec(ctx, mutation)
				Expect(err).ToNot(HaveOccurred())
				Expect(checker.CheckSchema(ctx)).ToNot(Succeed())
			},
			Entry("billing account metadata", `alter table billing_accounts drop column labels`),
			Entry("billing account enqueue trigger", `drop trigger enqueue_change on billing_accounts`),
			Entry("billing assignment tenant-reference trigger", `drop trigger check_tenant_reference on tenant_billing_assignments`),
			Entry("nonbilling enqueue requirement", `drop trigger enqueue_change on tenants`),
		)
	})

	Describe("External IP DNS claims schema classification", func() {
		var checker Tool

		BeforeEach(func(ctx context.Context) {
			instance, err := server.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(instance.Close)
			url, err := instance.Url(ctx)
			Expect(err).ToNot(HaveOccurred())
			checker, err = NewTool().SetLogger(logger).SetURL(url).Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("classifies ExternalIP DNS claims as internal non-object storage", func(ctx context.Context) {
			pool, err := checker.Pool(ctx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)
			implementation := checker.(*tool)
			columns, err := implementation.fetchColumns(ctx, pool, "external_ip_dns_claims")
			Expect(err).ToNot(HaveOccurred())
			Expect(columns).To(Equal(map[string]string{
				"id":                 "text",
				"claim_key":          "text",
				"allocation_id":      "text",
				"tenant":             "text",
				"creation_timestamp": "timestamp with time zone",
			}))
			Expect(implementation.checkPrimaryKey(ctx, pool, "external_ip_dns_claims", "id")).To(BeZero())
			var forbidden int
			Expect(pool.QueryRow(ctx, `select
				(select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
				 where n.nspname = 'public' and c.relname in
				 ('active_external_ip_dns_claims', 'archived_external_ip_dns_claims')) +
				(select count(*) from pg_trigger t join pg_proc p on p.oid = t.tgfoid
				 where t.tgrelid = 'external_ip_dns_claims'::regclass and not t.tgisinternal
				 and (t.tgname in ('enqueue_change', 'materialize_active_objects')
				      or p.proname in ('enqueue_change', 'materialize_active_objects'))) +
				(select count(*) from pg_constraint where conrelid = 'external_ip_dns_claims'::regclass
				 and contype = 'f')
			`).Scan(&forbidden)).To(Succeed())
			Expect(forbidden).To(BeZero(),
				"DNS claims must not acquire resource companions, publication or foreign keys")
			objects, err := implementation.listObjectTables(ctx, pool)
			Expect(err).ToNot(HaveOccurred())
			Expect(objects).ToNot(ContainElement("external_ip_dns_claims"))
			Expect(objects).To(ContainElement("external_ips"))
			Expect(objects).To(ContainElement("external_ip_pools"))
			Expect(checker.CheckSchema(ctx)).To(Succeed())
		})
	})

	Describe("URL configuration via builder methods", func() {
		It("Accepts a URL set directly", func() {
			tool, err := NewTool().
				SetLogger(logger).
				SetURL("postgres://user@host:5432/db").
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Reads the URL from a file", func() {
			urlFile := writeFile("url", "postgres://user@host:5432/db")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(urlFile).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Trims whitespace from the URL file content", func() {
			urlFile := writeFile("url", "  postgres://user@host:5432/db\n")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(urlFile).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Rejects specifying both URL and URL file", func() {
			urlFile := writeFile("url", "postgres://from-file@host:5432/db")

			_, err := NewTool().
				SetLogger(logger).
				SetURL("postgres://from-direct@host:5432/db").
				SetURLFile(urlFile).
				Build()
			Expect(err).To(MatchError(
				"database connection URL and URL file are incompatible, use one or the other but " +
					"not both",
			))
		})

		It("Returns an error when the URL file does not exist", func() {
			_, err := NewTool().
				SetLogger(logger).
				SetURLFile("/nonexistent/url-file").
				Build()
			Expect(err).To(MatchError(ContainSubstring("/nonexistent/url-file")))
		})

		It("Returns an error when no URL is provided", func() {
			_, err := NewTool().
				SetLogger(logger).
				Build()
			Expect(err).To(MatchError("connection URL is mandatory"))
		})
	})

	Describe("URL configuration from a directory", func() {
		It("Reads connection settings from a directory", func() {
			writeFile("url", "postgres://user@host:5432/db")
			writeFile("sslmode", "verify-full")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(tmpDir).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db?sslmode=verify-full"))
		})

		It("Uses file paths as values for sslcert, sslkey, and sslrootcert", func() {
			writeFile("url", "postgres://user@host:5432/db")
			writeFile("sslcert", "CERT CONTENTS")
			writeFile("sslkey", "KEY CONTENTS")
			writeFile("sslrootcert", "CA CONTENTS")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(tmpDir).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(ContainSubstring("sslcert=" + neturl.QueryEscape(tmpDir+"/sslcert")))
			Expect(tool.URL()).To(ContainSubstring("sslkey=" + neturl.QueryEscape(tmpDir+"/sslkey")))
			Expect(tool.URL()).To(ContainSubstring(
				"sslrootcert=" + neturl.QueryEscape(tmpDir+"/sslrootcert"),
			))
		})

		It("Reads host, port, user, password, and database from a directory", func() {
			writeFile("host", "db.example.com")
			writeFile("port", "5433")
			writeFile("user", "admin")
			writeFile("password", "secret")
			writeFile("dbname", "mydb")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(tmpDir).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://admin:secret@db.example.com:5433/mydb"))
		})

		It("Combines a base URL from the directory with additional settings", func() {
			writeFile("url", "postgres://user@host:5432/db")
			writeFile("sslmode", "verify-full")
			writeFile("sslcert", "CERT")
			writeFile("connect_timeout", "5")

			tool, err := NewTool().
				SetLogger(logger).
				SetURLFile(tmpDir).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(ContainSubstring("sslmode=verify-full"))
			Expect(tool.URL()).To(ContainSubstring("connect_timeout=5"))
			Expect(tool.URL()).To(ContainSubstring("sslcert=" + neturl.QueryEscape(tmpDir+"/sslcert")))
		})
	})

	Describe("URL configuration via command line flags", func() {
		parseFlags := func(args ...string) *pflag.FlagSet {
			flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
			AddFlags(flags)
			ExpectWithOffset(1, flags.Parse(args)).To(Succeed())
			return flags
		}

		It("Accepts a URL via the --db-url flag", func() {
			flags := parseFlags("--db-url", "postgres://user@host:5432/db")

			tool, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Reads the URL from a file via the --db-url-file flag", func() {
			urlFile := writeFile("url", "postgres://user@host:5432/db")

			flags := parseFlags("--db-url-file", urlFile)

			tool, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Reads connection settings from a directory via the --db-url-file flag", func() {
			writeFile("url", "postgres://user@host:5432/db")
			writeFile("sslmode", "verify-full")
			writeFile("sslcert", "CERT")

			flags := parseFlags("--db-url-file", tmpDir)

			tool, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(ContainSubstring("sslmode=verify-full"))
			Expect(tool.URL()).To(ContainSubstring("sslcert=" + neturl.QueryEscape(tmpDir+"/sslcert")))
		})

		It("Trims whitespace from the URL file content", func() {
			urlFile := writeFile("url", "  postgres://user@host:5432/db\n")

			flags := parseFlags("--db-url-file", urlFile)

			tool, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(tool.URL()).To(Equal("postgres://user@host:5432/db"))
		})

		It("Rejects specifying both --db-url and --db-url-file", func() {
			urlFile := writeFile("url", "postgres://from-file@host:5432/db")

			flags := parseFlags(
				"--db-url", "postgres://from-flag@host:5432/db",
				"--db-url-file", urlFile,
			)

			_, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).To(MatchError(
				"database connection URL and URL file are incompatible, use one or the other but not both",
			))
		})

		It("Returns an error when the URL file does not exist", func() {
			flags := parseFlags("--db-url-file", "/nonexistent/url-file")

			_, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).To(MatchError(ContainSubstring("/nonexistent/url-file")))
		})

		It("Returns an error when no URL is provided", func() {
			flags := parseFlags()

			_, err := NewTool().
				SetLogger(logger).
				SetFlags(flags).
				Build()
			Expect(err).To(MatchError("connection URL is mandatory"))
		})
	})
})
