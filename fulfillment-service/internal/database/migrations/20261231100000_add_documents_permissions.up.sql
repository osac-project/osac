--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
-- License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
-- "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
-- language governing permissions and limitations under the License.
--

-- Add Documents to the existing built-in role grant sets. The server still
-- requires the caller to have read or update permission on the linked owner.
-- Invalid legacy Documents must be repaired, removed, or quarantined before
-- the rollout continues; the migration does not guess an owner from incomplete
-- data.
-- +goose Up
-- +goose StatementBegin
do $$
declare
  document_row record;
  owner jsonb;
  branch_count integer;
  branch text;
  owner_id text;
  owner_table text;
  owner_linked boolean;
begin
  for document_row in
    select id, data
      from documents
     where deletion_timestamp = 'epoch'
  loop
    owner := document_row.data -> 'spec' -> 'owner';

    if owner is null or jsonb_typeof(owner) is distinct from 'object' then
      raise exception
        'Documents rollout preflight failed: Document % has no typed owner',
        document_row.id;
    end if;

    select count(*) into branch_count from jsonb_object_keys(owner);
    if branch_count <> 1 then
      raise exception
        'Documents rollout preflight failed: Document % has no typed owner',
        document_row.id;
    end if;

    select key, value ->> 'id'
      into branch, owner_id
      from jsonb_each(owner)
     limit 1;

    owner_table := case branch
      when 'add_on_operator' then 'add_on_operators'
      when 'bare_metal_instance' then 'bare_metal_instances'
      when 'bare_metal_instance_catalog_item' then 'bare_metal_instance_catalog_items'
      when 'bare_metal_instance_template' then 'bare_metal_instance_templates'
      when 'bare_metal_instance_type' then 'bare_metal_instance_types'
      when 'cluster' then 'clusters'
      when 'cluster_catalog_item' then 'cluster_catalog_items'
      when 'cluster_template' then 'cluster_templates'
      when 'cluster_version' then 'cluster_versions'
      when 'compute_instance' then 'compute_instances'
      when 'compute_instance_catalog_item' then 'compute_instance_catalog_items'
      when 'compute_instance_template' then 'compute_instance_templates'
      when 'disk_image' then 'disk_images'
      when 'external_ip' then 'external_ips'
      when 'external_ip_attachment' then 'external_ip_attachments'
      when 'external_ip_pool' then 'external_ip_pools'
      when 'fabric_domain' then 'fabric_domains'
      when 'hub' then 'hubs'
      when 'identity_provider' then 'identity_providers'
      when 'instance_type' then 'instance_types'
      when 'nat_gateway' then 'nat_gateways'
      when 'network_class' then 'network_classes'
      when 'project' then 'projects'
      when 'project_membership' then 'project_memberships'
      when 'quota_default_limit' then 'quota_default_limits'
      when 'quota_limit' then 'quota_limits'
      when 'quota_limit_request' then 'quota_limit_requests'
      when 'quota_threshold' then 'quota_thresholds'
      when 'role' then 'roles'
      when 'role_binding' then 'role_bindings'
      when 'secret' then 'secrets'
      when 'security_group' then 'security_groups'
      when 'service_account' then 'service_accounts'
      when 'storage_backend' then 'storage_backends'
      when 'storage_tier' then 'storage_tiers'
      when 'subnet' then 'subnets'
      when 'tenant' then 'tenants'
      when 'user' then 'users'
      when 'virtual_network' then 'virtual_networks'
      when 'volume' then 'volumes'
      else null
    end;

    if owner_table is null or owner_id is null or owner_id = '' then
      raise exception
        'Documents rollout preflight failed: Document % has an invalid typed owner',
        document_row.id;
    end if;

    execute format(
      'select exists (
         select 1
           from %I
          where id = $1
            and deletion_timestamp = ''epoch''
            and description = $2
       )',
      owner_table
    ) into owner_linked using owner_id, document_row.id;

    if not owner_linked then
      raise exception
        'Documents rollout preflight failed: Document % has no matching typed-owner back-link',
        document_row.id;
    end if;
  end loop;
end
$$;

do $$
declare
  target_role record;
  current_data jsonb;
  permissions jsonb;
  service text;
  required_methods text[];
  method text;
  current_rule jsonb;
  rule_index integer;
  methods jsonb;
begin
  for target_role in
    select r.id, r.tenant, r.data, target.service, target.required_methods
      from roles r
      join (
        values
          ('019dd9f6-36cd-78bf-9fa2-1be4464108b0',
           'osac.public.documents', array['get', 'list']),
          ('019dd9f6-36ce-78fc-96d8-b87cf58bf14c',
           'osac.public.documents', array['get', 'list']),
          ('019dd9f6-36cf-77bc-8041-c6a6a415c185',
           'osac.public.documents', array['get', 'list']),
          ('019dd9f6-d573-beaa-41c5-96965e594cc6',
           'osac.public.documents', array['get', 'list']),
          ('cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511',
           'osac.public.documents', array['get', 'list']),
          ('d39c1a91-3e13-4c8c-a123-75d513f50fab',
           'osac.public.documents', array['get', 'list']),
          ('d6d219c5-6d62-4374-8f38-858692bee191',
           'osac.public.documents', array['get', 'list']),
          ('c1313d76-2d2c-4b99-992d-57615414b927',
           'osac.public.documents', array['get', 'list']),
          ('d426fd26-cf96-43bb-a451-27c066129a0c',
           'osac.public.documents', array['get', 'list']),
          ('019dd9f6-36cd-78bf-9fa2-1be4464108b0',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('019dd9f6-36cf-77bc-8041-c6a6a415c185',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('019dd9f6-d573-beaa-41c5-96965e594cc6',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('d6d219c5-6d62-4374-8f38-858692bee191',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('c1313d76-2d2c-4b99-992d-57615414b927',
           'osac.private.documents', array['create', 'delete', 'update']),
          ('d426fd26-cf96-43bb-a451-27c066129a0c',
           'osac.private.documents', array['create', 'delete', 'update'])
      ) as target(id, service, required_methods)
        on target.id = r.id
     where r.tenant in ('shared', 'system')
       and r.deletion_timestamp = 'epoch'
  loop
    select data into current_data
      from roles
     where id = target_role.id
       and tenant = target_role.tenant
       and deletion_timestamp = 'epoch';
    if not found then
      continue;
    end if;

    permissions := coalesce(
      current_data #> '{spec,permissions}',
      '[]'::jsonb
    );
    service := target_role.service;
    required_methods := target_role.required_methods;

    rule_index := null;
    select ordinality::integer - 1
      into rule_index
      from jsonb_array_elements(permissions) with ordinality
           as rules(rule, ordinality)
     where rule ->> 'service' = service
     limit 1;

    if rule_index is null then
      permissions := permissions || jsonb_build_object(
        'service', service,
        'methods', to_jsonb(required_methods)
      );
    else
      current_rule := permissions -> rule_index;
      methods := coalesce(current_rule -> 'methods', '[]'::jsonb);
      foreach method in array required_methods loop
        if not (methods ? method) then
          methods := methods || to_jsonb(method);
        end if;
      end loop;
      permissions := jsonb_set(
        permissions,
        array[rule_index::text],
        jsonb_set(current_rule, '{methods}', methods)
      );
    end if;

    update roles r
       set data = jsonb_set(
             r.data,
             '{spec,permissions}',
             permissions
           )
     where r.id = target_role.id
       and r.tenant = target_role.tenant
       and r.deletion_timestamp = 'epoch';
  end loop;
end
$$;
-- +goose StatementEnd
