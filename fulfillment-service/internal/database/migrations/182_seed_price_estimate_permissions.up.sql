--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Grant tenants the price estimate action. authz.rego was removed in favor of DB-backed Role permissions
-- (OSAC-6936), so the grant that used to live in client_permission_methods moves here.
with additions (id, tenant, service, methods) as (
  values
    (
      '019dd9f6-36cf-77bc-8041-c6a6a415c185',
      'shared',
      'priceestimates',
      '["create"]'::jsonb
    ),
    (
      '019dd9f6-36cd-78bf-9fa2-1be4464108b0',
      'shared',
      'priceestimates',
      '["create"]'::jsonb
    ),
    (
      '019dd9f6-d573-beaa-41c5-96965e594cc6',
      'shared',
      'priceestimates',
      '["create"]'::jsonb
    ),
    (
      'c1313d76-2d2c-4b99-992d-57615414b927',
      'system',
      'priceestimates',
      '["create"]'::jsonb
    ),
    (
      'd426fd26-cf96-43bb-a451-27c066129a0c',
      'system',
      'priceestimates',
      '["create"]'::jsonb
    )
),
missing (id, rules) as (
  select r.id,
    jsonb_agg(
      jsonb_build_object(
        'service', 'osac.public.' || a.service,
        'methods', a.methods
      )
      order by a.service
    )
  from roles r
  join additions a on a.id = r.id and a.tenant = r.tenant
  where r.deletion_timestamp = 'epoch'
    and not exists (
      select 1
      from jsonb_array_elements(
        coalesce(r.data #> '{spec,permissions}', '[]'::jsonb)
      ) as rule
      where rule->>'service' = 'osac.public.' || a.service
    )
  group by r.id
)
update roles r
set data = jsonb_set(r.data, '{spec,permissions}',
  coalesce(r.data #> '{spec,permissions}', '[]'::jsonb) || missing.rules)
from missing
where r.id = missing.id;
