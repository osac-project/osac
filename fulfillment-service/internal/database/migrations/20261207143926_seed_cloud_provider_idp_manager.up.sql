--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- Seed the global role used by the system break-glass account to manage
-- provider-level identity and role assignments without full provider access.
-- +goose Up
insert into roles (id, name, tenant, data) values
(
  '019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03',
  'cloud-provider-idp-manager',
  'shared',
  '{
    "spec": {
      "title": "Cloud provider IdP manager",
      "description": "Global identity-provider and role-binding management without full provider administration."
    },
    "status": {
      "state": "ROLE_STATE_READY"
    }
  }'
);

update roles
set data = jsonb_set(data, '{spec,permissions}', '[
  {"service":"osac.public.identityproviders","methods":["create","delete","get","list","update"]},
  {"service":"osac.public.roles","methods":["create","delete","get","list","update"]},
  {"service":"osac.public.rolebindings","methods":["create","delete","get","list","update"]},
  {"service":"osac.public.users","methods":["get","list"]}
]'::jsonb)
where id = '019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03';
