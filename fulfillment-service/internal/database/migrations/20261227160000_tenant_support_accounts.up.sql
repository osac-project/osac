--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- +goose Up
create table tenant_support_accounts (
  tenant text primary key references tenants (name) on delete cascade,
  account_id text not null unique references service_accounts (id) on delete cascade
);

create index role_bindings_by_account_use_identity on role_bindings
  (tenant, (data #>> '{spec,account_use,issuer}'), (data #>> '{spec,account_use,subject}'))
  where deletion_timestamp = 'epoch' and data->'spec' ? 'account_use';

insert into roles (id, name, tenant, data) values (
  '3d64a829-985f-4c2b-967f-1c5df39a38dc', 'vm-lister', 'shared',
  '{"spec":{"title":"VM List","permissions":[{"service":"osac.public.computeinstances","methods":["list"]}]},
    "status":{"state":"ROLE_STATE_READY"}}'
) on conflict (name) do nothing;
