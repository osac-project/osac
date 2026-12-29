#!/usr/bin/env bash
set -eu

if [[ "${OSAC_CLI_TEST_FAIL:-0}" == 1 ]]; then
  echo 'simulated CLI failure' >&2
  exit 1
fi

unexpected_arguments() {
  echo 'unexpected CLI arguments' >&2
  exit 1
}

[[ $# -ge 2 && $1 == --tenant && $2 == test-tenant ]] || unexpected_arguments
shift 2

# Check the argument count as well as the command text. Values with spaces must
# still be passed as a single argument.
case "$#:$*" in
  '8:create secret --name test-tenant-ssh-key --type ssh-public-key --from-file public_key='*.pub)
    [[ $8 == public_key=*.pub ]] || unexpected_arguments
    cp "${8#public_key=}" "${OSAC_CLI_TEST_PUBLIC_KEY:?}"
    ;;
  '3:describe computeinstance test-vm')
    printf 'ID:  vm-id\nCatalog Item:  test-catalog\nState:  %s\n' "${OSAC_CLI_TEST_STATE:-RUNNING}"
    ;;
  '5:get computeinstance test-vm --output json')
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
    ;;
  '6:get computeinstance --filter this.metadata.name == "test-vm" --output json')
    [[ $4 == 'this.metadata.name == "test-vm"' ]] || unexpected_arguments
    printf '%s\n' "${OSAC_CLI_TEST_OUTPUT:-[]}"
    ;;
  *) unexpected_arguments ;;
esac
