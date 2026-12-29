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
-- The viewer grants Get as well as List. Never upgrade a binding implicitly.
-- +goose StatementBegin
do $$
declare
  lister_id constant text := '3d64a829-985f-4c2b-967f-1c5df39a38dc';
begin
  perform 1 from roles where id = lister_id and tenant = 'shared' and name = 'vm-lister' for update;
  if not found then
    return;
  end if;

  if exists (select from role_bindings
             where data #>> '{spec,role,id}' = lister_id or data #>> '{spec,role,name}' = 'vm-lister')
     or exists (select from tenants
                where data #>> '{spec,default_role,id}' = lister_id or data #>> '{spec,default_role,name}' = 'vm-lister') then
    raise exception 'Review and remove references to vm-lister before migrating; compute-instance-viewer also grants Get';
  end if;

  delete from roles where id = lister_id;
end;
$$;
-- +goose StatementEnd
