#!/usr/bin/env bash
# Copyright (c) 2026 Red Hat Inc.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

usage() {
    cat <<'USAGE'
Usage:
  seed-scale-db.sh plan [--profile smoke|local|stress] [--seed NAME]
  seed-scale-db.sh load --database NAME --isolated [--profile PROFILE] [--seed NAME]
  seed-scale-db.sh sql  --database NAME --isolated [--profile PROFILE] [--seed NAME]

plan prints the fixture counts without opening a database connection.
load runs the fixture through psql using the usual PG* connection settings.
sql emits a self-contained psql script for use with a PostgreSQL client elsewhere.
--isolated confirms that the database is reserved for testing and OSAC workers are stopped.
Use --exclude-ipv4-cidr CIDR for each range excluded by the deployment.
USAGE
}

fail() {
    printf '%s\n' "$*" >&2
    exit 2
}

command=${1:---help}
case "$command" in
    --help|-h) usage; exit 0 ;;
    plan|load|sql) shift ;;
    *) usage >&2; fail "Unknown command: $command" ;;
esac

profile=smoke
seed=demo
database=
isolated=false
excluded_ipv4_cidrs=()
while (( $# > 0 )); do
    case "$1" in
        --profile|--seed|--database)
            (( $# >= 2 )) || fail "$1 requires a value"
            case "$1" in
                --profile) profile=$2 ;;
                --seed) seed=$2 ;;
                --database) database=$2 ;;
            esac
            shift 2
            ;;
        --exclude-ipv4-cidr)
            (( $# >= 2 )) || fail "$1 requires a value"
            [[ "$2" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$ ]] || fail "Expected an IPv4 CIDR"
            excluded_ipv4_cidrs+=("$2")
            shift 2
            ;;
        --isolated) isolated=true; shift ;;
        --help|-h) usage; exit 0 ;;
        *) fail "Unknown option: $1" ;;
    esac
done

case "$profile" in
    smoke) tenants=10; users=20; projects=3; catalog=100; metal_types=3; pools=4 ;;
    local) tenants=100; users=100; projects=5; catalog=1000; metal_types=10; pools=16 ;;
    stress) tenants=1000; users=100; projects=10; catalog=10000; metal_types=30; pools=32 ;;
    *) fail "Unknown profile: $profile" ;;
esac

[[ "$seed" =~ ^[a-z][a-z0-9-]{0,15}$ ]] || fail "Seed must be a lowercase slug of at most 16 characters"
if [[ "$command" == plan ]]; then
    printf 'Profile %s (seed %s)\n' "$profile" "$seed"
    printf 'Tenants: %s\nUsers: %s\nProjects: %s (+ %s tenant roots)\n' \
        "$tenants" "$((tenants * users))" "$((tenants * projects))" "$tenants"
    printf 'Project memberships: %s\nRole bindings: %s\n' "$((tenants * projects))" "$tenants"
    printf 'Catalog items per kind (VM, bare metal, cluster): %s (%s shared, %s tenant-scoped, %s published)\n' \
        "$catalog" "$((catalog / 2))" "$((catalog / 2))" "$((catalog * 4 / 5))"
    printf 'VM instance types and disk images, each: %s (1 shared, %s tenant-scoped)\n' "$((tenants + 1))" "$tenants"
    printf 'Bare-metal instance types: %s shared\nExternal IP pools: %s shared\n' "$metal_types" "$pools"
    exit 0
fi

[[ "$isolated" == true ]] || fail "Pass --isolated after stopping the OSAC workers for the test deployment"
[[ "$database" =~ ^[a-z][a-z0-9_]{0,62}$ ]] || fail "Pass the exact database name with --database"
case "$database" in
    postgres|template0|template1) fail "A Fulfillment database is required" ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
shopt -s nullglob
migrations=()
for path in "$script_dir"/../internal/database/migrations/*.up.sql; do
    filename=${path##*/}
    version=${filename%%_*}
    [[ "$version" =~ ^[0-9]{14}$ ]] || fail "Unexpected migration filename: $filename"
    migrations+=("$version")
done
(( ${#migrations[@]} > 0 )) || fail "No Fulfillment migrations found next to the fixture script"
migration_versions=$(IFS=,; printf '%s' "${migrations[*]}")
pool_exclusions=$(IFS=,; printf '%s' "${excluded_ipv4_cidrs[*]}")

emit_sql() {
    printf '\\set ON_ERROR_STOP on\n'
    printf '\\set fixture_database %s\n\\set fixture_seed %s\n' "$database" "$seed"
    printf '\\set fixture_tenants %s\n\\set fixture_users %s\n\\set fixture_projects %s\n\\set fixture_catalog %s\n' \
        "$tenants" "$users" "$projects" "$catalog"
    printf '\\set fixture_metal_types %s\n\\set fixture_pools %s\n' "$metal_types" "$pools"
    printf "\\set fixture_pool_exclusions '%s'\n" "$pool_exclusions"
    printf '\\set fixture_migrations %s\n' "$migration_versions"
    cat -- "$script_dir/scale-fixture.sql"
}

if [[ "$command" == sql ]]; then
    emit_sql
else
    command -v psql >/dev/null || fail "psql is required for load. Use sql to run the script in another client."
    emit_sql | psql -X --no-password --dbname "$database" --file -
fi
