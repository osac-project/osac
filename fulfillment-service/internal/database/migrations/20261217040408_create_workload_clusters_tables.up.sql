--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
-- an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
-- specific language governing permissions and limitations under the License.
--

-- WorkloadClusters are provider-managed registrations stored in the shared tenant.
-- +goose Up
-- +goose StatementBegin
create table workload_clusters (
  id text not null primary key,
  name text not null default '',
  creation_timestamp timestamp with time zone not null default now(),
  deletion_timestamp timestamp with time zone not null default 'epoch',
  finalizers text[] not null default '{}',
  creator text not null default '',
  tenant text not null default '',
  project ltree not null default ''::ltree,
  labels jsonb not null default '{}'::jsonb,
  annotations jsonb not null default '{}'::jsonb,
  description text,
  data jsonb not null,
  version integer not null default 0
);

create table archived_workload_clusters (
  id text not null,
  name text not null default '',
  creation_timestamp timestamp with time zone not null,
  deletion_timestamp timestamp with time zone not null,
  archival_timestamp timestamp with time zone not null default now(),
  creator text not null default '',
  tenant text not null default '',
  project ltree not null default ''::ltree,
  labels jsonb not null default '{}'::jsonb,
  annotations jsonb not null default '{}'::jsonb,
  description text,
  data jsonb not null,
  version integer not null default 0
);

create table active_workload_clusters (
  id text not null primary key references workload_clusters (id) on delete cascade
);

create index workload_clusters_by_creator on workload_clusters (creator);
create index workload_clusters_by_tenant on workload_clusters (tenant);
create index workload_clusters_by_label on workload_clusters using gin (labels);
create index workload_clusters_by_maas_hub_and_managed_cluster
  on workload_clusters (
    (data->'spec'->'maas_spoke_config'->'maas_hub'->>'id'),
    (data->'spec'->'maas_spoke_config'->>'managed_cluster_name')
  );
create unique index workload_clusters_unique_maas_spoke_per_hub_and_managed_cluster
  on workload_clusters (
    (data->'spec'->'maas_spoke_config'->'maas_hub'->>'id'),
    (coalesce(nullif(data->'spec'->'maas_spoke_config'->>'managed_cluster_name', ''), name))
  )
  where deletion_timestamp = 'epoch'
    and data->'spec'->'cluster_types' ? 'CLUSTER_TYPE_MAAS_SPOKE';
create unique index workload_clusters_unique_name_per_tenant
  on workload_clusters (name, tenant)
  where deletion_timestamp = 'epoch' and name != '';

alter table workload_clusters
  add constraint workload_clusters_tenant_fk
  foreign key (tenant) references tenants (name);

create trigger materialize_active_objects
  after insert or update of deletion_timestamp on workload_clusters
  for each row execute function materialize_active_objects();

create trigger enqueue_change
  after insert or update or delete on workload_clusters
  for each row execute function enqueue_change();

create index workload_clusters_by_source_hub
  on workload_clusters ((data->'spec'->'source_hub'->>'id'))
  where data->'spec'->'source_hub'->>'id' is not null;

create index workload_clusters_by_secret
  on workload_clusters ((data->'spec'->'secret'->>'id'))
  where deletion_timestamp = 'epoch'
    and data->'spec'->'secret'->>'id' is not null;

-- Hold the referenced rows through commit so registration and deletion cannot pass each other's checks.
create function check_workload_cluster_refs() returns trigger as $$
declare
  hub_id text := new.data->'spec'->'source_hub'->>'id';
  secret_id text := new.data->'spec'->'secret'->>'id';
  previous_spec jsonb;
begin
  if tg_op = 'UPDATE' and old.deletion_timestamp = 'epoch' then
    previous_spec := old.data->'spec';
  end if;
  if hub_id <> '' and hub_id is distinct from (previous_spec->'source_hub'->>'id') then
    perform 1 from hubs where id = hub_id and deletion_timestamp = 'epoch' for share;
    if not found then
      raise exception using errcode = 'Z0002', message = 'source Hub does not exist or has been deleted';
    end if;
  end if;
  if secret_id <> '' and secret_id is distinct from (previous_spec->'secret'->>'id') then
    perform 1 from secrets where id = secret_id and deletion_timestamp = 'epoch' for share;
    if not found then
      raise exception using errcode = 'Z0002', message = 'credential Secret does not exist or has been deleted';
    end if;
  end if;
  return new;
end;
$$ language plpgsql;

create trigger check_workload_cluster_refs
  before insert or update of data, deletion_timestamp on workload_clusters
  for each row when (new.deletion_timestamp = 'epoch')
  execute function check_workload_cluster_refs();

-- Keep the projection namespace and its Hub available until CR cleanup finishes.
create function check_workload_cluster_ref_in_use() returns trigger as $$
begin
  if tg_op = 'UPDATE'
    and not (old.deletion_timestamp = 'epoch' and new.deletion_timestamp <> 'epoch')
    and (tg_table_name <> 'hubs' or old.data#>>'{spec,namespace}' is not distinct from new.data#>>'{spec,namespace}') then
    return new;
  end if;

  if tg_table_name = 'hubs' then
    perform 1 from workload_clusters
    where data->'spec'->'source_hub'->>'id' = old.id
      and (deletion_timestamp = 'epoch' or 'fulfillment-controller' = any(finalizers)) limit 1;
  else
    perform 1 from workload_clusters
    where deletion_timestamp = 'epoch' and data->'spec'->'secret'->>'id' = old.id limit 1;
  end if;
  if found then
    raise exception using errcode = 'Z0003', message = 'resource is in use by WorkloadCluster';
  end if;

  if tg_op = 'DELETE' then
    return old;
  end if;
  return new;
end;
$$ language plpgsql;

create trigger check_hub_not_referenced_by_workload_clusters
  before delete or update of deletion_timestamp, data on hubs
  for each row execute function check_workload_cluster_ref_in_use();

create trigger check_secret_not_referenced_by_workload_clusters
  before delete or update of deletion_timestamp on secrets
  for each row execute function check_workload_cluster_ref_in_use();
-- +goose StatementEnd
