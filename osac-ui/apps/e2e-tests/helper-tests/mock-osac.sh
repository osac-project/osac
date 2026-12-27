#!/usr/bin/env bash
set -eu

if [[ "${OSAC_CLI_TEST_FAIL:-0}" == 1 ]]; then
  echo 'simulated CLI failure' >&2
  exit 1
fi
if [[ $# == 10 && "$1 $2 $3 $4 $5 $6 $7 $8 $9" == '--tenant test-tenant create secret --name test-tenant-ssh-key --type ssh-public-key --from-file' && ${10} == public_key=*.pub ]]; then
  cp "${10#public_key=}" "${OSAC_CLI_TEST_PUBLIC_KEY:?}"
  exit 0
fi
if [[ $# == 5 && "$*" == '--tenant test-tenant describe computeinstance test-vm' ]]; then
  printf 'ID:  vm-id\nCatalog Item:  test-catalog\nState:  %s\n' "${OSAC_CLI_TEST_STATE:-RUNNING}"
  exit 0
fi
if [[ "$#" == 7 && "$1" == '--tenant' && "$2" == 'test-tenant' && "$3" == 'get' && "$4" == 'computeinstance' && "$5" == 'test-vm' && "$6" == '--output' && "$7" == 'json' ]]; then
  if [[ -n "${OSAC_CLI_TEST_FIRST_READ:-}" && ! -e "$OSAC_CLI_TEST_FIRST_READ" ]]; then
    touch "$OSAC_CLI_TEST_FIRST_READ"
    printf '%s\n' '{"id":"vm-id","status":{}}'
    exit 0
  fi
  if [[ -n "${OSAC_CLI_TEST_COUNT_FILE:-}" ]]; then
    count=0
    [[ ! -f "$OSAC_CLI_TEST_COUNT_FILE" ]] || count=$(cat "$OSAC_CLI_TEST_COUNT_FILE")
    count=$((count + 1))
    printf '%s' "$count" > "$OSAC_CLI_TEST_COUNT_FILE"
    if (( count == 1 )); then
      echo 'simulated transient CLI failure' >&2
      exit 1
    fi
    if (( count == 2 )); then
      printf '%s\n' '{"status":{"state":"COMPUTE_INSTANCE_STATE_STOPPED"}}'
      exit 0
    fi
  fi
  if [[ -n "${OSAC_CLI_TEST_OUTPUT:-}" ]]; then
    printf '%s\n' "$OSAC_CLI_TEST_OUTPUT"
  else
    printf '%s\n' '{"status":{"state":"COMPUTE_INSTANCE_STATE_RUNNING"}}'
  fi
  exit 0
fi
if [[ "$#" != 8 || "$1" != '--tenant' || "$2" != 'test-tenant' || "$3" != 'get' || "$4" != 'computeinstance' || "$5" != '--filter' || "$6" != 'this.metadata.name == "test-vm"' || "$7" != '--output' || "$8" != 'json' ]]; then
  echo 'unexpected CLI arguments' >&2
  exit 1
fi
printf '%s\n' "${OSAC_CLI_TEST_OUTPUT:-[]}"
