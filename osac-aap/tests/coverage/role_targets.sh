# shellcheck shell=bash
# The integration targets that measure the coverage of the network manager roles.
# `make role-coverage` runs them; `make test-integration` leaves them out.
# shellcheck disable=SC2034  # used by the scripts that source this file
ROLE_COVERAGE_TARGETS=(network_task_playbook cudn_evpn k8s_only openperouter_evpn netris_fabric)
