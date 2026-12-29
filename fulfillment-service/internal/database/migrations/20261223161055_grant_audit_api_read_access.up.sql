--
-- Copyright (c) 2026 Red Hat, Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- +goose Up
grant usage on schema public to osac_audit_api_reader;
grant select on audit_records to osac_audit_api_reader;

-- Audit List visibility is a permission granted by the seeded Roles, not an
-- unconditional authorization rule. Add the new RPC permission without
-- replacing any existing audit-record rule.
update roles r
set data = jsonb_set(r.data, '{spec,permissions}',
  coalesce(r.data #> '{spec,permissions}', '[]'::jsonb) ||
  '[{"service":"osac.public.auditrecords","methods":["list"]}]'::jsonb)
where r.id in (
  '019dd9f6-36cb-7824-ac1c-6455d8a7a9b5', -- cloud-provider-admin
  '019dd9f6-36cc-7a35-bfc5-242833f11c2f', -- cloud-provider-reader
  '019dd9f6-36cd-78bf-9fa2-1be4464108b0'  -- tenant-admin
)
and r.tenant = 'shared' and r.deletion_timestamp = 'epoch'
and not exists (
  select 1
  from jsonb_array_elements(coalesce(r.data #> '{spec,permissions}', '[]'::jsonb)) as rule
  where rule->>'service' = 'osac.public.auditrecords'
);
