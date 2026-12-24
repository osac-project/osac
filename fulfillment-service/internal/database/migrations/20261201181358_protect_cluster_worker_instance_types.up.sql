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

-- Cluster and catalog node sets retain typed worker configurations.
-- +goose Up
-- +goose StatementBegin
create or replace function check_bare_metal_instance_type_not_in_use() returns trigger as $$
begin
  if exists (
    select 1 from bare_metal_instances
    where deletion_timestamp = 'epoch' and data #>> '{spec,instance_type,id}' = old.id
  ) or exists (
    select 1 from bare_metal_instance_catalog_items
    where deletion_timestamp = 'epoch' and (
      data #>> '{fields,instance_type,locked,id}' = old.id
      or data #>> '{fields,instance_type,editable,default_value,id}' = old.id
    )
  ) or exists (
    select 1 from clusters c
    where c.deletion_timestamp = 'epoch'
      and (
        json_exists(
          c.data, '$.spec.node_sets.*.bare_metal.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
        or json_exists(
          c.data, '$.status.node_sets.*.bare_metal.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
      )
  ) or exists (
    select 1 from cluster_catalog_items c
    where c.deletion_timestamp = 'epoch'
      and (
        json_exists(
          c.data, '$.fields.node_sets.locked.items.*.bare_metal.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
        or json_exists(
          c.data, '$.fields.node_sets.editable.default_value.items.*.bare_metal.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
      )
  ) then
    raise exception using errcode = 'Z0003', message = format('cannot delete bare metal instance type ''%s'': it is in use', old.id);
  end if;
  return new;
end;
$$ language plpgsql;

create or replace function check_instance_type_not_in_use() returns trigger as $$
begin
  if exists (
    select 1 from compute_instances
    where
      data->'spec'->'instance_type'->>'id' = old.id
      or data->'status'->'instance_type'->>'id' = old.id
  ) then
    raise exception using
      errcode = 'Z0003',
      message = format(
        'cannot delete instance type ''%s'': it is in use by at least one compute instance',
        old.id
      );
  end if;

  if exists (
    select 1 from compute_instance_templates
    where deletion_timestamp = 'epoch'
      and data->'spec_defaults'->'instance_type'->>'id' = old.id
  ) then
    raise exception using
      errcode = 'Z0003',
      message = format(
        'cannot delete instance type ''%s'': it is in use by at least one compute instance template',
        old.id
      );
  end if;

  if exists (
    select 1 from compute_instance_catalog_items c
    where c.deletion_timestamp = 'epoch'
      and (
        c.data->'fields'->'instance_type'->'locked'->>'id' = old.id
        or c.data->'fields'->'instance_type'->'editable'->'default_value'->>'id' = old.id
      )
  ) then
    raise exception using
      errcode = 'Z0003',
      message = format(
        'cannot delete instance type ''%s'': it is in use by an active resource or catalog policy',
        old.id
      );
  end if;

  if exists (
    select 1 from clusters c
    where c.deletion_timestamp = 'epoch'
      and (
        json_exists(
          c.data, '$.spec.node_sets.*.virtual_machine.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
        or json_exists(
          c.data, '$.status.node_sets.*.virtual_machine.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
      )
  ) or exists (
    select 1 from cluster_catalog_items c
    where c.deletion_timestamp = 'epoch'
      and (
        json_exists(
          c.data, '$.fields.node_sets.locked.items.*.virtual_machine.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
        or json_exists(
          c.data, '$.fields.node_sets.editable.default_value.items.*.virtual_machine.instance_type.id ? (@ == $type_id)'
          passing old.id as type_id error on error
        )
      )
  ) then
    raise exception using errcode = 'Z0003', message = format('cannot delete instance type ''%s'': it is in use by a cluster or catalog policy', old.id);
  end if;

  return new;
end;
$$ language plpgsql;
-- +goose StatementEnd
