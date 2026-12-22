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
  revision=$(cat "$pin_file")
  if [[ ! "$revision" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Expected a full OSAC commit SHA in $pin_file" >&2
    exit 1
  fi
  buf build "https://github.com/osac-project/osac/archive/$revision.tar.gz#strip_components=1,subdir=proto" \
    --path public/osac/public/v1/models_service.proto \
    --path public/osac/public/v1/subscriptions_service.proto \
    --path public/osac/public/v1/tenants_service.proto \
    -o "$output"
}

build_descriptor .fulfillment-api-version "$temp_dir/current.binpb"
buf generate "$temp_dir/current.binpb" --template buf.gen.yaml -o "$temp_dir"

if [[ "$1" == check ]]; then
  if cmp -s .fulfillment-api-version .fulfillment-api-compatibility-version; then
    cp "$temp_dir/current.binpb" "$temp_dir/baseline.binpb"
  else
    build_descriptor .fulfillment-api-compatibility-version "$temp_dir/baseline.binpb"
  fi
  buf breaking "$temp_dir/current.binpb" --against "$temp_dir/baseline.binpb"
  diff -ru src/gen-fulfillment "$temp_dir/src/gen"
else
  rm -rf src/gen-fulfillment
  mv "$temp_dir/src/gen" src/gen-fulfillment
fi
