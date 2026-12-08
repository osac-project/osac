--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Grant the tenant spend status read to the tenant-admin built-in Role and to the managed-tenant-admin
-- permission limit that bounds what managed tenant-admin service accounts may read. Spend status is financial
-- data, so no other built-in Role gets it: tenant-reader, tenant-user, tenant-idp-manager and
-- tenant-automation get nothing, and platform administrators reach the method through the cloud-provider-admin
-- wildcard rule. The service name is the permission catalog rule name of osac.public.v1.SpendStatuses. Keep an
-- existing rule for the service so an explicit rule already configured by a platform admin wins.
with additions (id, tenant, service, methods) as (
  values
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'shared', 'spendstatuses', '["get"]'::jsonb),
    ('c1313d76-2d2c-4b99-992d-57615414b927', 'system', 'spendstatuses', '["get"]'::jsonb)
),
missing (id, rules) as (
  select r.id, jsonb_agg(jsonb_build_object('service', 'osac.public.' || a.service, 'methods', a.methods)
                        order by a.service)
  from roles r
  join additions a on a.id = r.id and a.tenant = r.tenant
  where r.deletion_timestamp = 'epoch'
    and not exists (
      select 1 from jsonb_array_elements(coalesce(r.data #> '{spec,permissions}', '[]'::jsonb)) as rule
      where rule->>'service' = 'osac.public.' || a.service
    )
  group by r.id
)
update roles r
set data = jsonb_set(r.data, '{spec,permissions}',
  coalesce(r.data #> '{spec,permissions}', '[]'::jsonb) || missing.rules)
from missing
where r.id = missing.id;
