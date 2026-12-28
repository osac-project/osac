#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

case "${1:-}" in
  generate|check) ;;
  *) echo "Usage: $0 generate|check" >&2; exit 2 ;;
esac

temp_dir=$(mktemp -d)
trap 'rm -rf "$temp_dir"' EXIT

buf() {
  pnpm --package @bufbuild/buf@1.73.0 dlx buf "$@"
}

build_descriptor() {
  local pin_file=$1 output=$2 revision
  shift 2
  revision=$(cat "$pin_file")
  if [[ ! "$revision" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Expected a full OSAC commit SHA in $pin_file" >&2
    exit 1
  fi
  buf build "https://github.com/osac-project/osac/archive/$revision.tar.gz#strip_components=1,subdir=proto" "$@" -o "$output"
}

public_paths=(
  --path public/osac/public/v1/models_service.proto
  --path public/osac/public/v1/subscriptions_service.proto
  --path public/osac/public/v1/tenants_service.proto
)
build_descriptor .fulfillment-api-version "$temp_dir/current.binpb" "${public_paths[@]}"
buf generate "$temp_dir/current.binpb" --template buf.gen.yaml -o "$temp_dir"

# The WorkloadClusters contract merged after the public Models and Subscriptions APIs were removed.
build_descriptor .fulfillment-workload-clusters-version "$temp_dir/workload-clusters.binpb" \
  --path private/osac/private/v1/workload_clusters_service.proto
buf generate "$temp_dir/workload-clusters.binpb" --template buf.gen.yaml -o "$temp_dir/workload-clusters"
private_gen="$temp_dir/workload-clusters/src/gen"
while IFS= read -r -d '' file; do
  destination="$temp_dir/src/gen/${file#"$private_gen/"}"
  if [[ -e "$destination" ]]; then
    if ! cmp -s "$file" "$destination"; then
      echo "Generated Fulfillment contracts disagree on ${file#"$private_gen/"}" >&2
      exit 1
    fi
  else
    mkdir -p "$(dirname "$destination")"
    cp "$file" "$destination"
  fi
done < <(find "$private_gen" -type f -print0)

if [[ "$1" == check ]]; then
  if cmp -s .fulfillment-api-version .fulfillment-api-compatibility-version; then
    cp "$temp_dir/current.binpb" "$temp_dir/baseline.binpb"
  else
    build_descriptor .fulfillment-api-compatibility-version "$temp_dir/baseline.binpb" "${public_paths[@]}"
  fi
  buf breaking "$temp_dir/current.binpb" --against "$temp_dir/baseline.binpb"
  diff -ru src/gen-fulfillment "$temp_dir/src/gen"
else
  rm -rf src/gen-fulfillment
  mv "$temp_dir/src/gen" src/gen-fulfillment
fi
