#!/usr/bin/env bash
# Copyright (c) 2026 Red Hat Inc.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

if [[ $# != 2 || "$2" != --isolated || ! "$1" =~ ^[a-z][a-z0-9_]{0,62}$ ]]; then
    printf 'Usage: %s DATABASE --isolated\n' "${0##*/}" >&2
    exit 2
fi

database=$1
seed=fixture-check
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
seeder="$script_dir/seed-scale-db.sh"
client=(psql -X --no-password --dbname "$database" -v ON_ERROR_STOP=1 -At)
fixture_args=(--database "$database" --isolated --seed "$seed" --exclude-ipv4-cidr 198.51.100.0/24)
load=("$seeder" load "${fixture_args[@]}")

# Hold a database-wide smoke test lock across the loader's separate transactions.
coproc smoke_lock { exec "${client[@]}" -q; }
lock_input=${smoke_lock[1]}
lock_output=${smoke_lock[0]}
lock_pid=$smoke_lock_PID
trap 'exec {lock_input}>&-; wait "$lock_pid" || true' EXIT

printf '%s\n' \
    "set lock_timeout = '60s';" \
    "select 'locked' from pg_advisory_lock(hashtextextended('osac scale fixture regression', 0));" >&"$lock_input"
if ! IFS= read -r -u "$lock_output" lock_status || [[ "$lock_status" != locked ]]; then
    printf 'Could not acquire the scale fixture smoke test lock\n' >&2
    exit 1
fi

workload_counts() {
    "${client[@]}" -c 'select (select count(*) from compute_instances),
        (select count(*) from clusters), (select count(*) from bare_metal_instances),
        (select count(*) from external_ips);'
}

before_workloads=$(workload_counts)
"${load[@]}" --profile smoke

# Check persisted scope, parent projects, and the membership lookup used by authorization.
counts=$("${client[@]}" -v "test_seed=$seed" <<'SQL'
with fixture as (select jsonb_build_object('osac-scale-fixture', :'test_seed') as label)
select
    (select count(*) from tenants, fixture where labels @> label),
    (select count(*) from users, fixture where labels @> label),
    (select count(*) from projects, fixture where labels @> label and project <> ''),
    (select count(*) from role_bindings, fixture where labels @> label),
    (select count(*) from compute_instance_catalog_items, fixture where labels @> label and tenant = 'shared'),
    (select count(*) from compute_instance_catalog_items, fixture where labels @> label and tenant <> 'shared'),
    (select count(*) from project_membership_subjects as subject
        join users as member on member.id = subject."user" and member.tenant = subject.tenant
        join project_memberships as membership on membership.id = subject.membership, fixture
        where member.labels @> label and membership.labels @> label);
SQL
)
if [[ "$counts" != '10|200|10|10|50|50|200' ]]; then
    printf 'Unexpected persisted smoke fixture counts: %s\n' "$counts" >&2
    exit 1
fi

catalog=$("${client[@]}" -v "test_seed=$seed" <<'SQL'
with fixture as (select jsonb_build_object('osac-scale-fixture', :'test_seed') as label),
catalog as (
    select 'vm' as kind, tenant, data from compute_instance_catalog_items, fixture where labels @> label
    union all
    select 'metal', tenant, data from bare_metal_instance_catalog_items, fixture where labels @> label
    union all
    select 'cluster', tenant, data from cluster_catalog_items, fixture where labels @> label
)
select kind,
    count(*) filter (where tenant = 'shared'),
    count(*) filter (where tenant = 'shared' and (data->>'published')::boolean),
    count(*) filter (where tenant <> 'shared'),
    count(*) filter (where tenant <> 'shared' and (data->>'published')::boolean),
    count(distinct tenant) filter (where tenant <> 'shared')
from catalog group by kind order by kind;
SQL
)
if [[ "$catalog" != $'cluster|50|40|50|40|10\nmetal|50|40|50|40|10\nvm|50|40|50|40|10' ]]; then
    printf 'Unexpected catalog scope or publication counts:\n%s\n' "$catalog" >&2
    exit 1
fi

references=$("${client[@]}" -v "test_seed=$seed" <<'SQL'
with fixture as (select jsonb_build_object('osac-scale-fixture', :'test_seed') as label),
vm as (select tenant, data from compute_instance_catalog_items, fixture where labels @> label),
metal as (select tenant, data from bare_metal_instance_catalog_items, fixture where labels @> label),
cluster as (select tenant, data from cluster_catalog_items, fixture where labels @> label),
refs as (
    select tenant, 'vm-template' as kind, data->'template' as ref from vm
    union all select tenant, 'metal-template', data->'template' from metal
    union all select tenant, 'metal-type', data #> '{fields,instance_type,locked}' from metal
    union all select tenant, 'image', data #> '{fields,disk_image,locked}' from metal
    union all select tenant, 'cluster-template', data->'template' from cluster
    union all select tenant, 'vm-type',
        data #> '{fields,node_sets,editable,default_value,items,workers,virtual_machine,instance_type}' from cluster
    union all select tenant, 'version', data #> '{spec_defaults,version}' from cluster_templates, fixture where labels @> label
),
targets as (
    select 'vm-template' as kind, id, name, tenant from compute_instance_templates where deletion_timestamp = 'epoch'
    union all select 'metal-template', id, name, tenant from bare_metal_instance_templates where deletion_timestamp = 'epoch'
    union all select 'metal-type', id, name, tenant from bare_metal_instance_types where deletion_timestamp = 'epoch'
    union all select 'image', id, name, tenant from disk_images where deletion_timestamp = 'epoch'
    union all select 'cluster-template', id, name, tenant from cluster_templates where deletion_timestamp = 'epoch'
    union all select 'vm-type', id, name, tenant from instance_types where deletion_timestamp = 'epoch'
    union all select 'version', id, name, tenant from cluster_versions where deletion_timestamp = 'epoch'
)
select count(*), count(target.id)
from refs left join targets target on target.kind = refs.kind
    and (target.id, target.name, target.tenant) = (ref->>'id', ref->>'name', ref->>'tenant')
    and target.tenant = case when refs.kind in ('image', 'vm-type') then refs.tenant else 'shared' end;
SQL
)
if [[ "$references" != '601|601' ]]; then
    printf 'Unexpected catalog reference totals: %s\n' "$references" >&2
    exit 1
fi

definitions=$("${client[@]}" -v "test_seed=$seed" <<'SQL'
with fixture as (select jsonb_build_object('osac-scale-fixture', :'test_seed') as label),
pools as (select id, tenant, project, data, (data #>> '{spec,cidrs,0}')::cidr as range
    from external_ip_pools, fixture where labels @> label)
select
    (select count(*) from instance_types, fixture where labels @> label and tenant = 'shared'),
    (select count(distinct tenant) from instance_types, fixture where labels @> label and tenant <> 'shared'),
    (select count(*) from disk_images, fixture where labels @> label and tenant = 'shared'),
    (select count(distinct tenant) from disk_images, fixture where labels @> label and tenant <> 'shared'),
    (select count(*) from bare_metal_instance_types, fixture where labels @> label and tenant = 'shared' and project = ''),
    (select count(*) from pools),
    (select count(*) from pools where tenant = 'shared' and project = '' and masklen(range) = 30
        and range <<= '203.0.113.0/24'::cidr and data #>> '{status,state}' = 'EXTERNAL_IP_POOL_STATE_PENDING'),
    (select count(*) from pools left_pool join pools right_pool on left_pool.id < right_pool.id
        and left_pool.range && right_pool.range);
SQL
)
if [[ "$definitions" != '1|10|1|10|3|4|4|0' ]]; then
    printf 'Unexpected definition scopes or overlapping pools: %s\n' "$definitions" >&2
    exit 1
fi

before_changes=$("${client[@]}" -c 'select count(*) from changes')
"${load[@]}" --profile smoke
if [[ "$("${client[@]}" -c 'select count(*) from changes')" != "$before_changes" ]]; then
    printf 'Repeating the same fixture enqueued additional changes\n' >&2
    exit 1
fi

if output=$("${load[@]}" --profile local 2>&1); then
    printf 'Reusing the smoke seed with a different profile unexpectedly succeeded\n' >&2
    exit 1
fi
if [[ "$output" != *'Fixture object conflicts'* ||
      "$("${client[@]}" -c 'select count(*) from changes')" != "$before_changes" ]]; then
    printf 'The profile conflict did not roll back cleanly\n%s\n' "$output" >&2
    exit 1
fi
owns_version=$("${client[@]}" -v "test_seed=$seed" <<'SQL'
select exists (
    select 1 from cluster_versions where labels @> jsonb_build_object('osac-scale-fixture', :'test_seed')
);
SQL
)
if [[ "$owns_version" == t ]]; then
    # Run the generated fixture inside the test transaction so even a broken
    # loader cannot commit the modified cluster version.
    if output=$(
        {
            cat <<'SQL'
begin;
update cluster_versions
set data = jsonb_set(data, '{spec,state}', to_jsonb('CLUSTER_VERSION_STATE_DEPRECATED'::text))
where labels @> jsonb_build_object('osac-scale-fixture', :'test_seed');
SQL
            "$seeder" sql "${fixture_args[@]}" --profile smoke | sed '/^begin;$/d; /^commit;$/,$d'
            printf 'rollback;\n'
        } | "${client[@]}" -v "test_seed=$seed" 2>&1
    ); then
        printf 'Reloading a modified fixture cluster version unexpectedly succeeded\n' >&2
        exit 1
    fi
    if [[ "$output" != *'Fixture object conflicts or is inactive in cluster_versions'* ]]; then
        printf 'Unexpected error checking the modified fixture cluster version:\n%s\n' "$output" >&2
        exit 1
    fi
fi

if [[ "$(workload_counts)" != "$before_workloads" ]]; then
    printf 'Loading the fixture changed the workload counts\n' >&2
    exit 1
fi

printf 'Catalog fixture scopes, references, publication, pools, rerun, and rollback passed\n'
