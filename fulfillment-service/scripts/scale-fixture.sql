-- Copyright (c) 2026 Red Hat Inc.
-- SPDX-License-Identifier: Apache-2.0

begin;
set local search_path = pg_catalog, pg_temp, public;

create temporary table fixture_config on commit drop as
select
    :'fixture_database'::text as database_name,
    'scale-' || :'fixture_seed' as prefix,
    jsonb_build_object('osac-scale-fixture', :'fixture_seed') as labels,
    :'fixture_tenants'::integer as tenant_count,
    :'fixture_users'::integer as standard_users,
    :'fixture_projects'::integer as projects_per_tenant,
    :'fixture_catalog'::integer as catalog_count,
    :'fixture_metal_types'::integer as metal_type_count,
    :'fixture_pools'::integer as pool_count,
    string_to_array(:'fixture_pool_exclusions', ',')::cidr[] as pool_exclusions,
    string_to_array(:'fixture_migrations', ',')::bigint[] as migrations;

do $$
declare
    config fixture_config%rowtype;
    applied bigint[];
begin
    select * into strict config from fixture_config;
    if current_database() <> config.database_name then
        raise exception 'Fixture target is %, but this connection is to %', config.database_name, current_database();
    end if;
    if not pg_try_advisory_xact_lock(hashtextextended('osac scale fixtures', 0)) then
        raise exception 'Another fixture import is active in this database';
    end if;
    if to_regclass('osac_migrations.goose_db_version') is null then
        raise exception 'The target is missing the Fulfillment migration catalog';
    end if;
    select array_agg(version_id order by version_id)
      into applied
      from (
          select distinct on (version_id) version_id, is_applied
          from osac_migrations.goose_db_version
          where version_id > 0
          order by version_id, id desc
      ) as latest
      where is_applied;
    if applied is distinct from config.migrations then
        raise exception 'The target migration set differs from this checkout';
    end if;
end
$$;

create function pg_temp.fixture_id(key text) returns text language sql immutable strict as $$
    select overlay(overlay(md5(key) placing '4' from 13) placing '8' from 17)::uuid::text
$$;

create function pg_temp.fixture_ref(id text, name text, tenant text) returns jsonb language sql immutable strict as $$
    select jsonb_build_object('id', id, 'name', name, 'tenant', tenant)
$$;

create temporary table fixture_tenants on commit drop as
select
    number,
    prefix || '-t' || lpad(number::text, 4, '0') as name,
    case
        when number = 1 then standard_users * 5
        when number between 2 and 9 then standard_users / 2
        else standard_users
    end as user_count
from fixture_config cross join lateral generate_series(1, tenant_count) as tenant(number);

create temporary table fixture_users on commit drop as
select
    tenant.name as tenant,
    username.name,
    pg_temp.fixture_id(tenant.name || '/user/' || username.name) as id,
    member.number as ordinal
from fixture_tenants as tenant
cross join fixture_config
cross join lateral generate_series(1, tenant.user_count) as member(number)
cross join lateral (select prefix || '-u' || lpad(member.number::text, 4, '0') as name) as username;

create temporary table fixture_projects on commit drop as
select
    tenant.name as tenant,
    parent.path,
    case when parent.path = '' then child.name else parent.path || '.' || child.name end as name,
    project.number as ordinal
from fixture_tenants as tenant
cross join fixture_config
cross join lateral generate_series(1, projects_per_tenant) as project(number)
cross join lateral (select prefix || '-p' || project.number as name) as child
cross join lateral (
    select case when project.number % 2 = 0 then prefix || '-p' || (project.number - 1) else '' end as path
) as parent;

create temporary table fixture_objects (
    phase integer not null,
    resource text not null,
    id text not null,
    name text not null,
    tenant text not null,
    project text not null default '',
    data jsonb not null,
    primary key (resource, id)
) on commit drop;

-- PostgreSQL creates the empty project for each tenant. Stage only named projects.
insert into fixture_objects (phase, resource, id, name, tenant, data)
select 1, 'tenants', name, name, name, jsonb_build_object('status', jsonb_build_object('state', 'TENANT_STATE_PENDING'))
from fixture_tenants
union all
select 2, 'users', id, name, tenant, jsonb_build_object(
    'spec', jsonb_build_object(
        'username', name, 'email', name || '@' || tenant || '.invalid', 'enabled', ordinal % 10 <> 0
    )
)
from fixture_users;

insert into fixture_objects (phase, resource, id, name, tenant, project, data)
select
    case when path = '' then 3 else 4 end,
    'projects', pg_temp.fixture_id(tenant || '/project/' || name), name, tenant, path,
    jsonb_build_object('spec', jsonb_build_object('title', 'Scale project ' || ordinal))
from fixture_projects;

insert into fixture_objects (phase, resource, id, name, tenant, project, data)
select
    5, 'project_memberships', pg_temp.fixture_id(project.tenant || '/membership/' || project.name),
    'members', project.tenant, project.name,
    jsonb_build_object(
        'spec', jsonb_build_object(
            'role', 'PROJECT_MEMBERSHIP_ROLE_VIEWER',
            'users', jsonb_agg(pg_temp.fixture_ref(member.id, member.name, member.tenant) order by member.ordinal)
        ),
        'status', jsonb_build_object('state', 'PROJECT_MEMBERSHIP_STATE_PENDING')
    )
from fixture_projects as project
join fixture_users as member on member.tenant = project.tenant
cross join fixture_config
where (member.ordinal - 1) % projects_per_tenant = project.ordinal - 1
group by project.tenant, project.name;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select
    6, 'role_bindings', pg_temp.fixture_id(member.tenant || '/role-binding'), member.tenant || '-tenant-user', member.tenant,
    jsonb_build_object(
        'spec', jsonb_build_object(
            'role', pg_temp.fixture_ref(role.id, role.name, role.tenant),
            'users', jsonb_build_array(pg_temp.fixture_ref(member.id, member.name, member.tenant))
        ),
        'status', jsonb_build_object('state', 'ROLE_BINDING_STATE_PENDING')
    )
from fixture_users as member
cross join fixture_config
join public.roles as role on role.tenant = 'shared' and role.project = '' and role.name = 'tenant-user'
    and role.deletion_timestamp = 'epoch'
where member.ordinal = 1;

do $$
begin
    if (select count(*) from fixture_objects where resource = 'role_bindings') <>
       (select tenant_count from fixture_config) then
        raise exception 'Expected exactly one active shared tenant-user role';
    end if;
end
$$;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 7, 'instance_types', pg_temp.fixture_id(prefix || '/instance-type'), prefix || '-small', 'shared',
    jsonb_build_object('spec', jsonb_build_object(
        'vcpus', 2, 'memory_gib', 4, 'state', 'INSTANCE_TYPE_STATE_ACTIVE'
    ))
from fixture_config
union all
select 8, 'disk_images', pg_temp.fixture_id(prefix || '/disk-image'), prefix || '-linux', 'shared',
    jsonb_build_object('spec', jsonb_build_object(
        'source_type', 'SOURCE_TYPE_HTTP_URL',
        'source_ref', 'https://scale-fixture.invalid/' || prefix || '.qcow2',
        'guest_os_family', 'GUEST_OS_FAMILY_LINUX',
        'architecture', jsonb_build_array('ARCHITECTURE_AMD64'),
        'lifecycle', 'DISK_IMAGE_LIFECYCLE_AVAILABLE'
    ))
from fixture_config;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 9, 'compute_instance_templates', 'osac.templates.' || replace(prefix, '-', '_'), prefix || '-template', 'shared',
    jsonb_build_object(
        'title', 'Scale fixture Linux template',
        'spec_defaults', jsonb_build_object(
            'instance_type', pg_temp.fixture_ref(instance_type.id, instance_type.name, instance_type.tenant),
            'disk_image', pg_temp.fixture_ref(image.id, image.name, image.tenant),
            'boot_disk', jsonb_build_object('size_gib', 10),
            'run_strategy', 'COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS'
        )
    )
from fixture_config
join fixture_objects as instance_type on instance_type.resource = 'instance_types'
join fixture_objects as image on image.resource = 'disk_images';

create temporary table fixture_offerings on commit drop as
select item.number, case when item.number % 2 = 0 then 'shared' else tenant.name end as tenant,
    item.number % 5 <> 0 as published
from fixture_config
cross join lateral generate_series(1, catalog_count) as item(number)
join fixture_tenants as tenant on tenant.number = ((item.number - 1) / 2) % tenant_count + 1;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select
    10, 'compute_instance_catalog_items',
    pg_temp.fixture_id(prefix || '/catalog/' || item.number),
    prefix || '-offering-' || item.number, item.tenant,
    jsonb_build_object(
        'title', format('Scale Linux offering %s', item.number),
        'description', case when item.number % 3 = 0 then 'Development catalog' else 'Standard catalog' end,
        'template', pg_temp.fixture_ref(template.id, template.name, template.tenant),
        'published', item.published
    )
from fixture_config cross join fixture_offerings as item
join fixture_objects as template on template.resource = 'compute_instance_templates';

-- Keep the original global definitions and VM offerings byte-for-byte
-- compatible with a same-seed load into an earlier fixture.
insert into fixture_objects (phase, resource, id, name, tenant, data)
select 7, 'instance_types', pg_temp.fixture_id(name || '/instance-type'), name || '-vm-small', name,
    jsonb_build_object('spec', jsonb_build_object(
        'vcpus', 2 + 2 * (number % 4), 'memory_gib', 4 + 4 * (number % 4),
        'state', 'INSTANCE_TYPE_STATE_ACTIVE'
    ))
from fixture_tenants
union all
select 8, 'disk_images', pg_temp.fixture_id(name || '/disk-image'), name || '-linux', name,
    jsonb_build_object('spec', jsonb_build_object(
        'source_type', 'SOURCE_TYPE_REGISTRY',
        'source_ref', 'scale-fixture.invalid/images/linux:' || name,
        'guest_os_family', 'GUEST_OS_FAMILY_LINUX',
        'architecture', jsonb_build_array('ARCHITECTURE_AMD64'),
        'lifecycle', 'DISK_IMAGE_LIFECYCLE_AVAILABLE'
    ))
from fixture_tenants;

create temporary table fixture_metal_types on commit drop as
select number, prefix || '-metal-' || number as name
from fixture_config cross join lateral generate_series(1, metal_type_count) as metal(number);

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 11, 'bare_metal_instance_types', name, name, 'shared',
    jsonb_build_object('spec', jsonb_build_object(
        'description', format('Scale fixture hardware profile %s', number),
        'host_label_selector', jsonb_build_object('match_labels', jsonb_build_object('osac-scale-fixture', name)),
        'hardware', jsonb_build_object(
            'cpu', jsonb_build_object('cores', 16 + 8 * (number % 8), 'architecture', 'amd64', 'threads_per_core', 2),
            'memory', jsonb_build_object('total_gb', 64 + 64 * (number % 8)),
            'network_ports', jsonb_build_array(jsonb_build_object(
                'name', 'data-0', 'role', 'fabric', 'type', 'Ethernet', 'speed', '25Gbps'
            ))
        )
    ))
from fixture_metal_types
union all
select 12, 'bare_metal_instance_templates', 'osac.templates.' || replace(prefix, '-', '_') || '_metal',
    prefix || '-metal-template', 'shared', jsonb_build_object('title', 'Scale fixture bare-metal template')
from fixture_config;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 13, 'bare_metal_instance_catalog_items', pg_temp.fixture_id(prefix || '/metal-catalog/' || item.number),
    prefix || '-metal-offering-' || item.number, item.tenant,
    jsonb_build_object(
        'title', format('Scale bare-metal offering %s', item.number),
        'template', pg_temp.fixture_ref(template.id, template.name, template.tenant),
        'published', item.published,
        'fields', jsonb_build_object(
            'instance_type', jsonb_build_object('locked', pg_temp.fixture_ref(metal.name, metal.name, 'shared')),
            'disk_image', jsonb_build_object('locked', pg_temp.fixture_ref(image.id, image.name, image.tenant))
        )
    )
from fixture_config cross join fixture_offerings as item
join fixture_metal_types as metal on metal.number = (item.number - 1) % metal_type_count + 1
join fixture_objects as template on template.resource = 'bare_metal_instance_templates'
join fixture_objects as image on image.resource = 'disk_images' and image.tenant = item.tenant;

-- Retain the selected version on reruns. Prefer a deployment version on
-- the initial load and stage the expected row whenever this seed owns one.
create temporary table fixture_cluster_version on commit drop as
with synthetic as (
    select pg_temp.fixture_id(prefix || '/cluster-version') as id, prefix || '-cluster-version' as name
    from fixture_config
), prior_template as (
    select template.data #>> '{spec_defaults,version,id}' as version_id
    from public.cluster_templates as template cross join fixture_config
    where template.id = 'osac.templates.' || replace(prefix, '-', '_') || '_cluster'
), borrowed as (
    select version.id, version.name, version.tenant
    from public.cluster_versions as version left join prior_template on true cross join synthetic
    where not exists (select 1 from public.cluster_versions as stored where stored.id = synthetic.id)
      and version.tenant = 'shared' and version.project = '' and version.deletion_timestamp = 'epoch'
      and coalesce((version.data #>> '{spec,enabled}')::boolean, true)
      and version.data #>> '{spec,state}' is distinct from 'CLUSTER_VERSION_STATE_OBSOLETE'
      and (version.id = prior_template.version_id
           or (prior_template.version_id is null and not (version.labels ? 'osac-scale-fixture')))
    order by (version.data #>> '{spec,is_default}')::boolean desc nulls last, version.name
    limit 1
)
select id, name, tenant, false as fixture_owned from borrowed
union all
select id, name, 'shared', true
from synthetic where not exists (select from borrowed);

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 14, 'cluster_versions', version.id, version.name, version.tenant,
    jsonb_build_object('spec', jsonb_build_object(
        'version', '0.0.0-' || prefix, 'image', 'scale-fixture.invalid/releases/cluster:' || prefix,
        'state', 'CLUSTER_VERSION_STATE_ACTIVE', 'enabled', true, 'is_default', false
    ))
from fixture_config cross join fixture_cluster_version as version where version.fixture_owned
union all
select 15, 'cluster_templates', 'osac.templates.' || replace(prefix, '-', '_') || '_cluster',
    prefix || '-cluster-template', 'shared',
    jsonb_build_object('title', 'Scale fixture cluster template', 'spec_defaults', jsonb_build_object(
        'version', pg_temp.fixture_ref(version.id, version.name, version.tenant)
    ))
from fixture_config cross join fixture_cluster_version as version;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 16, 'cluster_catalog_items', pg_temp.fixture_id(prefix || '/cluster-catalog/' || item.number),
    prefix || '-cluster-offering-' || item.number, item.tenant,
    jsonb_build_object(
        'title', format('Scale cluster offering %s', item.number),
        'template', pg_temp.fixture_ref(template.id, template.name, template.tenant),
        'published', item.published,
        'fields', jsonb_build_object('node_sets', jsonb_build_object('editable',
            jsonb_build_object('default_value', jsonb_build_object('items', jsonb_build_object(
                'workers', jsonb_build_object('size', 3, 'virtual_machine', jsonb_build_object(
                    'instance_type', pg_temp.fixture_ref(instance_type.id, instance_type.name, instance_type.tenant)
                ))
            )))
        ))
    )
from fixture_config cross join fixture_offerings as item
join fixture_objects as template on template.resource = 'cluster_templates'
join fixture_objects as instance_type on instance_type.resource = 'instance_types' and instance_type.tenant = item.tenant;

-- Pool creation shares the NetworkClass lock with virtual-network and cluster creation.
do $$
begin
    perform 1 from public.network_classes where deletion_timestamp = 'epoch' for update;
end
$$;

create temporary table fixture_network_exclusions on commit drop as
with stored_ranges as (
    select data #>> '{spec,defaults,virtual_network_ipv4_cidr}' as range
    from public.network_classes where deletion_timestamp = 'epoch'
    union all
    select data #>> '{spec,ipv4_cidr}' from public.virtual_networks where deletion_timestamp = 'epoch'
    union all
    select cidr.range from public.clusters
    cross join lateral (values (data #>> '{spec,network,pod_cidr}'), (data #>> '{spec,network,service_cidr}')) as cidr(range)
    where deletion_timestamp = 'epoch'
)
select unnest(pool_exclusions) as range from fixture_config
union all
select range::cidr from stored_ranges where pg_input_is_valid(range, 'cidr');

create temporary table existing_pool_ranges on commit drop as
select pool.id, address.range::cidr as range
from public.external_ip_pools as pool
cross join lateral jsonb_array_elements_text(pool.data #> '{spec,cidrs}') as address(range)
where pool.deletion_timestamp = 'epoch';

-- Allocate only within the two documentation-only blocks. Unchanged pools
-- keep their CIDRs, and a different seed can use the remaining ranges.
create temporary table fixture_pool_ranges on commit drop as
with requests as (
    select number, pg_temp.fixture_id(prefix || '/pool/' || number) as id, prefix || '-pool-' || number as name
    from fixture_config cross join lateral generate_series(1, pool_count) as seq(number)
), retained as (
    select requests.id, requests.name, existing.range
    from requests join existing_pool_ranges as existing using (id)
), unassigned as (
    select requests.id, requests.name, row_number() over (order by requests.number) as position
    from requests where not exists (select from retained where retained.id = requests.id)
), candidates as (
    select set_masklen(base.address + (4 * slot.number), 30)::cidr as range
    from (values ('198.51.100.0'::inet), ('203.0.113.0'::inet)) as base(address)
    cross join generate_series(0, 63) as slot(number)
), available as (
    select range, row_number() over (order by range) as position from candidates
    where not exists (select from fixture_network_exclusions as excluded where excluded.range && candidates.range)
      and not exists (select from existing_pool_ranges as existing where existing.range && candidates.range)
)
select id, name, range from retained
union all
select id, name, range from unassigned join available using (position);

do $$
begin
    if (select count(*) from fixture_pool_ranges) <> (select pool_count from fixture_config) then
        raise exception 'Insufficient free documentation IPv4 ranges for the fixture pools';
    end if;
    if exists (
        select from fixture_pool_ranges as pool
        where masklen(pool.range) <> 30
           or not (pool.range <<= '198.51.100.0/24'::cidr or pool.range <<= '203.0.113.0/24'::cidr)
           or exists (select from fixture_network_exclusions as excluded where excluded.range && pool.range)
           or exists (select from existing_pool_ranges as existing where existing.id <> pool.id and existing.range && pool.range)
    ) then
        raise exception 'An existing fixture pool conflicts with the eligible IPv4 ranges';
    end if;
end
$$;

insert into fixture_objects (phase, resource, id, name, tenant, data)
select 17, 'external_ip_pools', id, name, 'shared', jsonb_build_object(
    'spec', jsonb_build_object('ip_family', 'IP_FAMILY_IPV4', 'cidrs', jsonb_build_array(range::text)),
    'status', jsonb_build_object('state', 'EXTERNAL_IP_POOL_STATE_PENDING', 'total', 2, 'available', 2)
)
from fixture_pool_ranges;

create temporary table fixture_result (
    phase integer,
    resource text,
    inserted bigint,
    verified bigint
) on commit drop;

do $$
declare
    batch record;
    fixture_labels jsonb;
    name_expression text;
    inserted_count bigint;
    conflict_id text;
begin
    select labels into strict fixture_labels from fixture_config;

    -- The stage contains only the object types named in the statements above.
    for batch in
        select phase, resource, count(*) as expected_count
        from fixture_objects group by phase, resource order by phase, resource
    loop
        name_expression := case when batch.resource = 'projects' then 'name::ltree' else 'name' end;
        execute format(
            'insert into public.%I (id, name, tenant, project, creator, labels, data)
             select id, %s, tenant, project::ltree, ''system'', $2, data
             from fixture_objects where phase = $1 and resource = $3
             on conflict (id) do nothing',
            batch.resource, name_expression
        ) using batch.phase, fixture_labels, batch.resource;
        get diagnostics inserted_count = row_count;

        execute format(
            'select seed.id
             from fixture_objects as seed
             left join public.%I as stored on stored.id = seed.id
             left join public.%I as active on active.id = seed.id
             where seed.phase = $1 and seed.resource = $3 and (
                 active.id is null or stored.deletion_timestamp is distinct from ''epoch''::timestamptz
                 or (stored.name::text, stored.tenant, stored.project::text, stored.creator, stored.labels, stored.data)
                     is distinct from (seed.name, seed.tenant, seed.project, ''system'', $2, seed.data)
             ) limit 1',
            batch.resource, 'active_' || batch.resource
        ) into conflict_id using batch.phase, fixture_labels, batch.resource;
        if conflict_id is not null then
            raise exception 'Fixture object conflicts or is inactive in % (id %)', batch.resource, conflict_id;
        end if;
        insert into fixture_result values (batch.phase, batch.resource, inserted_count, batch.expected_count);
    end loop;
end
$$;

-- The membership trigger reads the JSON array as text. For typed user
-- references that yields the JSON object rather than the ID used by auth.
-- Normalize the projection for fixture memberships only.
update public.project_membership_subjects as subject
set "user" = member.ref->>'id'
from fixture_objects as membership
cross join lateral jsonb_array_elements(membership.data #> '{spec,users}') as member(ref)
where membership.resource = 'project_memberships' and subject.membership = membership.id
  and subject."user" = member.ref::text;

do $$
begin
    if exists (
        select 1 from fixture_tenants as seed
        where not exists (
            select 1 from public.projects as root
            join public.active_projects as active on active.id = root.id
            where root.tenant = seed.name and root.name = '' and root.project = ''
        )
    ) then
        raise exception 'Missing a default root project for a fixture tenant';
    end if;
    if exists (
        select 1 from fixture_objects as membership
        cross join lateral jsonb_array_elements(membership.data #> '{spec,users}') as member(ref)
        where membership.resource = 'project_memberships' and not exists (
            select 1 from public.project_membership_subjects as subject
            where subject.membership = membership.id and subject.tenant = membership.tenant
              and subject.project = membership.project and subject."user" = member.ref->>'id'
        )
    ) then
        raise exception 'Missing a fixture project membership subject';
    end if;
end
$$;

set constraints all immediate;
select resource, sum(inserted) as inserted, sum(verified) as verified
from fixture_result group by resource order by min(phase);
commit;

analyze public.tenants, public.users, public.projects, public.project_memberships,
    public.project_membership_subjects, public.role_bindings, public.instance_types,
    public.disk_images, public.compute_instance_templates, public.compute_instance_catalog_items,
    public.bare_metal_instance_types, public.bare_metal_instance_templates, public.bare_metal_instance_catalog_items,
    public.cluster_versions, public.cluster_templates, public.cluster_catalog_items, public.external_ip_pools;
