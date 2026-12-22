--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Seed the system Roles used by service identities and project assignments.
-- +goose Up
insert into roles (id, name, tenant, data)
select id, name, 'system', jsonb_build_object(
  'spec', jsonb_build_object('title', title, 'permissions', permissions),
  'status', jsonb_build_object('state', 'ROLE_STATE_READY')
)
from (values
  ('96536f41-0b4b-4b19-a252-80d22fe84e89', 'platform-service', 'Platform service clients', '[
      {"service": "*", "methods": ["*"]}
    ]'::jsonb),
  ('01a52273-245d-429d-816e-c1bfb6f56a75', 'kubernetes-emergency', 'Kubernetes emergency accounts', '[
      {"service": "*", "methods": ["*"]}
    ]'::jsonb),
  ('4f498ad7-77ae-4b97-b634-f6b6bf046a6a', 'aap-secret-reader', 'AAP Secret reader', '[
      {"service": "osac.private.secrets", "methods": ["get"]}
    ]'::jsonb),
  ('d39c1a91-3e13-4c8c-a123-75d513f50fab', 'project-viewer', 'Project viewer', '[
      {"service": "osac.public.projects", "methods": ["get"]}
    ]'::jsonb),
  ('d6d219c5-6d62-4374-8f38-858692bee191', 'project-manager', 'Project manager', '[
      {"service": "osac.public.projectmemberships", "methods": ["create", "delete", "get", "update"]},
      {"service": "osac.public.projects", "methods": ["delete", "get", "update"]}
    ]'::jsonb),
  ('2122939f-a586-499b-bf3d-90f9f10eeb57', 'grpc-reflection', 'gRPC reflection', '[
      {"service": "osac.private.reflection", "methods": ["serverreflectioninfo"]}
    ]'::jsonb),
  ('c1313d76-2d2c-4b99-992d-57615414b927', 'managed-tenant-admin', 'Managed tenant administrator permission limit', '[
      {"service": "osac.public.addonoperators", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstancecatalogitems", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.baremetalinstancetemplates", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstancetypes", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstances", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.clustercatalogitems", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.clustertemplates", "methods": ["get", "list"]},
      {"service": "osac.public.clusterversions", "methods": ["get", "list"]},
      {"service": "osac.public.clusters", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.computeinstancecatalogitems", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.computeinstancetemplates", "methods": ["get", "list"]},
      {"service": "osac.public.computeinstances", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.diskimages", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.externalipattachments", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.externalippools", "methods": ["get", "list"]},
      {"service": "osac.public.externalips", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.fabricdomains", "methods": ["get", "list"]},
      {"service": "osac.public.identityproviders", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.instancetypes", "methods": ["get", "list"]},
      {"service": "osac.public.natgateways", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.notifications", "methods": ["delete", "get", "list", "update"]},
      {"service": "osac.public.projectmemberships", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.projects", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.quotalimitrequests", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.quotalimits", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.quotathresholds", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.quotausage", "methods": ["get"]},
      {"service": "osac.public.rolebindings", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.roles", "methods": ["get", "list"]},
      {"service": "osac.public.secrets", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.securitygroups", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.selfsubjectaccessreviews", "methods": ["create"]},
      {"service": "osac.public.serviceaccounts", "methods": ["create", "delete", "get", "list", "regeneratesecret", "update"]},
      {"service": "osac.public.storagetiers", "methods": ["get", "list"]},
      {"service": "osac.public.subnets", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.tenants", "methods": ["list"]},
      {"service": "osac.public.users", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.virtualnetworks", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.volumes", "methods": ["create", "delete", "get", "list", "update"]}
    ]'::jsonb),
  ('d426fd26-cf96-43bb-a451-27c066129a0c', 'managed-tenant-idp-manager', 'Managed tenant IdP manager permission limit', '[
      {"service": "osac.public.addonoperators", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstancecatalogitems", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstancetemplates", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstancetypes", "methods": ["get", "list"]},
      {"service": "osac.public.baremetalinstances", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.clustercatalogitems", "methods": ["get", "list"]},
      {"service": "osac.public.clustertemplates", "methods": ["get", "list"]},
      {"service": "osac.public.clusterversions", "methods": ["get", "list"]},
      {"service": "osac.public.clusters", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.computeinstancecatalogitems", "methods": ["get", "list"]},
      {"service": "osac.public.computeinstancetemplates", "methods": ["get", "list"]},
      {"service": "osac.public.computeinstances", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.diskimages", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.externalipattachments", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.externalippools", "methods": ["get", "list"]},
      {"service": "osac.public.externalips", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.fabricdomains", "methods": ["get", "list"]},
      {"service": "osac.public.identityproviders", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.instancetypes", "methods": ["get", "list"]},
      {"service": "osac.public.natgateways", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.notifications", "methods": ["delete", "get", "list", "update"]},
      {"service": "osac.public.projectmemberships", "methods": ["list"]},
      {"service": "osac.public.projects", "methods": ["get", "list"]},
      {"service": "osac.public.quotausage", "methods": ["get"]},
      {"service": "osac.public.rolebindings", "methods": ["get", "list"]},
      {"service": "osac.public.roles", "methods": ["get", "list"]},
      {"service": "osac.public.secrets", "methods": ["create", "delete", "list", "update"]},
      {"service": "osac.public.securitygroups", "methods": ["create", "delete", "get", "list", "update"]},
      {"service": "osac.public.selfsubjectaccessreviews", "methods": ["create"]},
      {"service": "osac.public.storagetiers", "methods": ["get", "list"]},
      {"service": "osac.public.subnets", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.tenants", "methods": ["list"]},
      {"service": "osac.public.users", "methods": ["get", "list"]},
      {"service": "osac.public.virtualnetworks", "methods": ["create", "delete", "get", "list"]},
      {"service": "osac.public.volumes", "methods": ["create", "delete", "get", "list", "update"]}
    ]'::jsonb)
) as seed (id, name, title, permissions);

-- Add the remaining automation grants while preserving existing service rules.
with additions (service, methods) as (
  values
    ('osac.public.notifications', '["delete", "get", "list", "update"]'::jsonb),
    ('osac.public.quotausage', '["get"]'::jsonb)
),
missing as (
  select jsonb_agg(jsonb_build_object('service', service, 'methods', methods) order by service) as rules
  from additions
  where not exists (
    select 1
    from roles r
    cross join lateral jsonb_array_elements(r.data #> '{spec,permissions}') as permission
    where r.id = 'cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511'
      and permission ->> 'service' = additions.service
  )
)
update roles r
set data = jsonb_set(r.data, '{spec,permissions}',
  coalesce(r.data #> '{spec,permissions}', '[]'::jsonb) || missing.rules)
from missing
where r.id = 'cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511'
  and missing.rules is not null;
