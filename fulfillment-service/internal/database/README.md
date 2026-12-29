# Database migrations

The service and the `migrate` command run the same embedded Goose migrations. Start the Goose cutover
with a fresh database; a legacy `public.schema_migrations` table is rejected, not adopted or reset.
The historical SQL files retain their execution order under their new timestamp names.

## Adding a migration

1. In [`migrations/`](migrations/), name the file `YYYYMMDDHHMMSS_description.up.sql` using UTC
   (`date -u +%Y%m%d%H%M%S`). Example: `20261222110000_backfill_widget_region.up.sql`.
2. Start the SQL with `-- +goose Up`. Use `-- +goose StatementBegin` and `-- +goose StatementEnd` around
   function bodies. Migrations are forward-only and transactional by default. For SQL that cannot run
   in a transaction, such as `CREATE INDEX CONCURRENTLY`, use `-- +goose NO TRANSACTION` and document
   how to recover from partial execution.
3. Add a matching `YYYYMMDDHHMMSS_description_test.go`. `DescribeMigration` prepares the preceding schema;
   seed any old data, call `tool.Migrate(ctx, migrationVersion)`, and assert the result. Run
   `go test -count=1 -timeout=15m ./internal/database/...` from `fulfillment-service/`.

Never edit or rename a merged migration. Goose tracks applied versions, not SQL contents. Independent
migrations can land out of order; if B requires A, give A the earlier timestamp and ship it first or with B.
