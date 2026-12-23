--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Allow the cloud-provider IdP manager to manage Secrets in the system tenant.
-- +goose Up
update roles
set data = jsonb_set(
  data,
  '{spec,permissions}',
  coalesce(data #> '{spec,permissions}', '[]'::jsonb) ||
    '[{"service":"osac.public.secrets","methods":["create","delete","get","list","update"]}]'::jsonb
)
where id = '019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03'
  and tenant = 'shared'
  and deletion_timestamp = 'epoch'
  and not exists (
    select 1
    from jsonb_array_elements(coalesce(data #> '{spec,permissions}', '[]'::jsonb)) as rule
    where rule->>'service' = 'osac.public.secrets'
  );
