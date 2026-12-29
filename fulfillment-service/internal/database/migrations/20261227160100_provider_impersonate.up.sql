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
-- Non-RPC capabilities are deliberately independent of method wildcards.
create table role_capabilities (
  role_id text not null references roles (id) on delete cascade,
  capability text not null,
  primary key (role_id, capability)
);

insert into role_capabilities (role_id, capability)
select id, 'impersonate' from roles
where id = '019dd9f6-36cb-7824-ac1c-6455d8a7a9b5' and tenant = 'shared'
  and name = 'cloud-provider-admin';
