--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Seed shared role definitions for the public workload APIs. Role names are globally
-- unique, so preserve any role that already uses one of these names.
-- +goose Up
with resources (role_prefix, title, resource_name, service, viewer_id, editor_id) as (
  values
    ('cluster', 'Cluster', 'clusters', 'osac.public.clusters',
      '42d468c7-7a10-4a9d-8dd4-2b76c6a70bc3', 'aeed51c1-36a0-471c-aad5-29d71fec4bd5'),
    ('compute-instance', 'Compute instance', 'virtual machines', 'osac.public.computeinstances',
      'edae242d-eaa7-4909-bb46-4ad88feb8f44', '11c91bfe-5548-46f9-8efb-1f013b6df3dc'),
    ('bare-metal-instance', 'Bare metal instance', 'bare metal instances', 'osac.public.baremetalinstances',
      '78cc0a04-39a5-4248-8054-626a3c15ea0e', '84ced2bf-b9a1-48d0-ad51-884036bf9624'),
    ('volume', 'Volume', 'volumes', 'osac.public.volumes',
      'dc3a4816-5d0e-4c69-acaf-f8742850c9d8', '078919bd-6a2a-43f9-80e1-611aa2d146e5')
)
insert into roles (id, name, tenant, data)
select
  level.id,
  resources.role_prefix || '-' || level.suffix,
  'shared',
  jsonb_build_object(
    'spec', jsonb_build_object(
      'title', resources.title || ' ' || level.suffix,
      'description', level.actions || ' ' || resources.resource_name || ' within a tenant.',
      'permissions', jsonb_build_array(jsonb_build_object('service', resources.service, 'methods', level.methods))
    ),
    'status', jsonb_build_object('state', 'ROLE_STATE_READY')
  )
from resources
cross join lateral (values
  (resources.viewer_id, 'viewer', 'View and list', array['get', 'list']),
  (resources.editor_id, 'editor', 'Create, view, list, update, and delete', array['create', 'delete', 'get', 'list', 'update'])
) as level (id, suffix, actions, methods)
on conflict (name) do nothing;
