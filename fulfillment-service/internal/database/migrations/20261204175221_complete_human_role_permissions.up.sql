--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Complete the seeded human roles with the quota and notification methods
-- introduced after the original Role seed. Keep any existing rule for a
-- service so an explicit rule already configured by a platform admin wins.
-- +goose Up
with additions (id, service, methods) as (
  values
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'quotalimitrequests', '["create","delete","get","list","update"]'::jsonb),
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'quotalimits', '["create","delete","get","list","update"]'::jsonb),
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'quotathresholds', '["create","delete","get","list","update"]'::jsonb),
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'quotausage', '["get"]'::jsonb),
    ('019dd9f6-36ce-78fc-96d8-b87cf58bf14c', 'quotausage', '["get"]'::jsonb),
    ('019dd9f6-36cf-77bc-8041-c6a6a415c185', 'quotausage', '["get"]'::jsonb),
    ('019dd9f6-d573-beaa-41c5-96965e594cc6', 'quotausage', '["get"]'::jsonb),
    ('019dd9f6-36cd-78bf-9fa2-1be4464108b0', 'notifications', '["create","delete","get","list","update"]'::jsonb),
    ('019dd9f6-36ce-78fc-96d8-b87cf58bf14c', 'notifications', '["get","list"]'::jsonb),
    ('019dd9f6-36cf-77bc-8041-c6a6a415c185', 'notifications', '["delete","get","list","update"]'::jsonb),
    ('019dd9f6-d573-beaa-41c5-96965e594cc6', 'notifications', '["delete","get","list","update"]'::jsonb)
),
missing (id, rules) as (
  select r.id, jsonb_agg(jsonb_build_object('service', 'osac.public.' || a.service, 'methods', a.methods)
                        order by a.service)
  from roles r
  join additions a on a.id = r.id
  where r.tenant = 'shared' and r.deletion_timestamp = 'epoch'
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
