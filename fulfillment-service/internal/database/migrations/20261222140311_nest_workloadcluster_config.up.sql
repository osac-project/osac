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

-- Move the old flat spoke properties into managed_cluster. Keep the MaaS Hub
-- config object while removing its unused namespace field.
-- Drop the legacy unique expression before updating JSON: during a name swap,
-- its fallback to the registration name can collide with another old key.
-- +goose Up
drop index if exists workload_clusters_unique_maas_spoke_per_hub_and_managed_cluster;

with legacy_spokes as (
  select id,
    data->'spec'->'maas_spoke_config' as spoke,
    case data->'spec'->'maas_spoke_config'->>'role'
      when 'AI_GRID_ROLE_INGRESS' then 'ingress'
      when 'AI_GRID_ROLE_INFERENCE' then 'inference'
      when 'AI_GRID_ROLE_COMBINED' then 'combined'
      when '1' then 'inference'
      when '2' then 'ingress'
      when '3' then 'combined'
      else null
    end as role_label
  from workload_clusters
  where data->'spec'->'maas_spoke_config' ?| array[
    'role', 'managed_cluster_name', 'managed_cluster_labels',
    'managed_cluster_annotations', 'hub_accepts_client'
  ]
), transformed_spokes as (
  select id,
    spoke - 'role' - 'managed_cluster_name' - 'managed_cluster_labels'
      - 'managed_cluster_annotations' - 'hub_accepts_client' as spoke_without_legacy,
    jsonb_strip_nulls(jsonb_build_object(
      'name', nullif(spoke->>'managed_cluster_name', ''),
      'labels', case
        when spoke ? 'managed_cluster_labels' or role_label is not null then
          coalesce(spoke->'managed_cluster_labels', '{}'::jsonb) ||
            case when role_label is null then '{}'::jsonb
              else jsonb_build_object('ai-grid/role', role_label) end
        else null
      end,
      'annotations', case when spoke ? 'managed_cluster_annotations'
        then spoke->'managed_cluster_annotations' else null end,
      'hub_accepts_client', spoke->'hub_accepts_client'
    )) as managed_cluster
  from legacy_spokes
)
update workload_clusters wc
set data = jsonb_set(
  wc.data,
  '{spec,maas_spoke_config}',
  transformed_spokes.spoke_without_legacy || jsonb_build_object('managed_cluster', transformed_spokes.managed_cluster),
  true
)
from transformed_spokes
where wc.id = transformed_spokes.id;

-- Preserve the pinned ManagedCluster identity under the new MaaS-only status
-- shape and remove the retired field before the new proto decoder reads rows.
update workload_clusters
set data = jsonb_set(
  data,
  '{status}',
  (coalesce(data->'status', '{}'::jsonb) - 'managed_cluster_identity') ||
    jsonb_build_object(
      'maas_spoke_status',
      coalesce(data#>'{status,maas_spoke_status}', '{}'::jsonb) ||
        jsonb_build_object(
          'managed_cluster',
          coalesce(data#>'{status,maas_spoke_status,managed_cluster}', '{}'::jsonb) ||
            jsonb_build_object(
              'identity', coalesce(
                data#>'{status,maas_spoke_status,managed_cluster,identity}',
                data#>'{status,managed_cluster_identity}'
              )
            )
        )
    ),
  true
)
where data#>'{status,managed_cluster_identity}' is not null;

update workload_clusters
set data = jsonb_set(
  data,
  '{spec,maas_hub_config}',
  (data->'spec'->'maas_hub_config') - 'namespace',
  true
)
where data->'spec'->'maas_hub_config' ? 'namespace';

drop index if exists workload_clusters_by_maas_hub_and_managed_cluster;
create index workload_clusters_by_maas_hub_and_managed_cluster
  on workload_clusters (
    (data->'spec'->'maas_spoke_config'->'maas_hub'->>'id'),
    (data->'spec'->'maas_spoke_config'->'managed_cluster'->>'name')
  );

create unique index workload_clusters_unique_maas_spoke_per_hub_and_managed_cluster
  on workload_clusters (
    (data->'spec'->'maas_spoke_config'->'maas_hub'->>'id'),
    (coalesce(nullif(data->'spec'->'maas_spoke_config'->'managed_cluster'->>'name', ''), name))
  )
  where deletion_timestamp = 'epoch'
    and data->'spec'->'cluster_types' ? 'CLUSTER_TYPE_MAAS_SPOKE';
