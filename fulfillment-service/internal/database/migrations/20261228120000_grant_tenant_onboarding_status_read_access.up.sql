--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
-- an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
-- specific language governing permissions and limitations under the License.
--

-- Tenant onboarding status is read through the existing public Tenants rules.
-- Add the direct Get method to the two caller roles without duplicating their
-- existing Tenants rule.
-- +goose Up
with updated_roles as (
    select
        r.id,
        jsonb_set(
            r.data,
            '{spec,permissions}',
            (
                select coalesce(
                    jsonb_agg(
                        case
                            when rule->>'service' = 'osac.public.tenants'
                                and not (rule->'methods' ? 'get')
                                then jsonb_set(
                                    rule,
                                    '{methods}',
                                    rule->'methods' || '["get"]'::jsonb
                                )
                            else rule
                        end
                        order by rule_order
                    ),
                    '[]'::jsonb
                )
                from jsonb_array_elements(coalesce(r.data #> '{spec,permissions}', '[]'::jsonb))
                    with ordinality as rules(rule, rule_order)
            )
        ) as data
    from roles r
    where r.id in (
        '019dd9f6-36cd-78bf-9fa2-1be4464108b0', -- tenant-admin
        '019dd9f6-36cf-77bc-8041-c6a6a415c185'  -- tenant-user
    )
      and r.tenant = 'shared'
      and r.deletion_timestamp = 'epoch'
      and exists (
          select 1
          from jsonb_array_elements(coalesce(r.data #> '{spec,permissions}', '[]'::jsonb)) as rule
          where rule->>'service' = 'osac.public.tenants'
      )
)
update roles r
set data = updated_roles.data
from updated_roles
where r.id = updated_roles.id;
