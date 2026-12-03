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
