-- +goose Up
--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- This migration has no downgrade. The old provider and connection fields are
-- discarded. Rolling back requires restoring a database backup taken before
-- applying migration 20261231152354.

-- The DAO stores protobuf field names. Accept the JSON alias for legacy imports too.
-- +goose StatementBegin
create function pg_temp.csp_managed_backend_spec(spec jsonb) returns jsonb
language sql immutable strict as $$
  select case
    when 'true'::jsonb in (spec->'csp_managed', spec->'cspManaged')
    then (spec - 'csp_managed' - 'cspManaged' - 'endpoint' - 'credentials')
      || '{"provider":"csp-managed"}'::jsonb
    -- Remove false keys independently so non-boolean values of the other alias survive.
    when 'false'::jsonb in (spec->'csp_managed', spec->'cspManaged')
    then spec - array_remove(array[
      case when spec->'csp_managed' = 'false'::jsonb then 'csp_managed' end,
      case when spec->'cspManaged' = 'false'::jsonb then 'cspManaged' end
    ], null)
  end
$$;
-- +goose StatementEnd

-- The outbox stores the row snapshot, including its nested object data. Migrate
-- queued snapshots before the normal update trigger enqueues the new version.
update changes
set data = jsonb_set(data, '{data,spec}', pg_temp.csp_managed_backend_spec(data#>'{data,spec}'))
where "table" = 'storage_backends'
  and pg_temp.csp_managed_backend_spec(data#>'{data,spec}') is not null;

update storage_backends
set data = jsonb_set(data, '{spec}', pg_temp.csp_managed_backend_spec(data->'spec')),
    version = version + 1
where pg_temp.csp_managed_backend_spec(data->'spec') is not null;

update archived_storage_backends
set data = jsonb_set(data, '{spec}', pg_temp.csp_managed_backend_spec(data->'spec'))
where pg_temp.csp_managed_backend_spec(data->'spec') is not null;

drop function pg_temp.csp_managed_backend_spec(jsonb);
