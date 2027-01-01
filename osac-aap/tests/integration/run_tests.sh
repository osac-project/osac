#!/bin/bash
set -e

# Set KUBECONFIG to dedicated file for kind cluster
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export KUBECONFIG="${SCRIPT_DIR}/kubeconfig-osac-test"
export K8S_AUTH_KUBECONFIG="${KUBECONFIG}"
echo "Using kubeconfig: ${KUBECONFIG}"

# Set Pod environment variables for lease creation (normally set by Kubernetes).
# The placeholder UID ensures leases are garbage-collected between tests
# (no real pod owns them). The lease role integration test creates its own
# real pod when it needs a persistent ownerReference.
export POD_NAMESPACE="osac-system"
export POD_NAME="test-runner"
export POD_UID="00000000-0000-0000-0000-000000000000"

# The cluster upgrade target requires an externally supplied test value.
# Generate a random, non-functional JSON pull-secret fixture unless the caller
# provides one. This is test-only data and is never used outside the suite.
export OSAC_CLUSTER_UPGRADE_PULL_SECRET="${OSAC_CLUSTER_UPGRADE_PULL_SECRET:-$(printf '{"auths":{"quay.io":{"auth":"%s"}}}' "$(printf '%s:%s' "$(openssl rand -hex 8)" "$(openssl rand -hex 8)" | base64)")}"

# Test-only installer overrides are enabled in this local integration process.
# Production AAP launches cannot select an arbitrary role/task through extra vars.
export OSAC_AAP_ENABLE_TEST_INSTALL_OVERRIDES=true

# Suppress inventory parsing warnings
export ANSIBLE_INVENTORY_UNPARSED_WARNING=False
export ANSIBLE_LOCALHOST_WARNING=False

# Run Ansible and its Kubernetes modules from the uv-managed project environment
# rather than the system interpreter discovered by local-connection hosts.
ANSIBLE_PYTHON_INTERPRETER="$(uv run python -c 'import sys; print(sys.executable)')"
run_ansible_playbook() {
  case "$1" in
    targets/compute_instance_create/tasks/baseline.yml|targets/compute_instance_create/tasks/overrides.yml|targets/compute_instance_create/tasks/tenant_annotations.yml|targets/compute_instance_create/tasks/sysprep_secret_copy.yml|targets/compute_instance_with_gpu_create/tasks/baseline.yml)
      "${ANSIBLE_PYTHON_INTERPRETER}" "${SCRIPT_DIR}/common/run_compute_instance_fixture.py" \
        -e "ansible_python_interpreter=${ANSIBLE_PYTHON_INTERPRETER}" "$@"
      ;;
    *)
      uv run ansible-playbook \
        -e "ansible_python_interpreter=${ANSIBLE_PYTHON_INTERPRETER}" "$@"
      ;;
  esac
}

run_storage_provider_test() {
  local storage_test="$1"
  local diagnostics_file="$2"
  if [[ "$storage_test" == netapp_storage_provider ]]; then
    local -x ANSIBLE_STRATEGY_PLUGINS="${SCRIPT_DIR}/strategy_plugins"
    local -x ANSIBLE_STRATEGY=netapp_tbc_diagnostics
    local -x OSAC_NETAPP_TBC_DIAGNOSTICS="$diagnostics_file"
  fi
  run_ansible_playbook "targets/${storage_test}/tasks/main.yml" -e "@common_vars.yml" -v
}

run_config_as_code_playbook() {
  ANSIBLE_CONFIG="${SCRIPT_DIR}/ansible.cfg" \
  ANSIBLE_JINJA2_NATIVE=true \
    uv run ansible-playbook \
      -e "ansible_python_interpreter=${ANSIBLE_PYTHON_INTERPRETER}" \
      "$@"
}

FAILED=()
PASSED=()

# Test workflows
WORKFLOWS=(
  "cluster_create"
  "cluster_delete"
  "cluster_create_caas"
  "cluster_delete_caas"
  "cluster_post_install"
  "compute_instance_create"
  "compute_instance_with_gpu_create"
  "compute_instance_delete"
  "cluster_status_reporting"
  "addon_operator_install"
)

# Role-level integration tests.
# Roles with a single baseline.yml are listed in ROLE_TESTS.
# Roles with multiple scenarios (due to set_fact persistence across plays)
# list each scenario file separately in ROLE_SCENARIO_TESTS.
ROLE_TESTS=(
  "config_as_code_pod_specs"
  "config_as_code_job_templates"
  "finalizer"
  "fulfillment_trust_sync"
  "lease"
  "guest_ingress_vip_claim"
  "bmaas_metal3"
  "agentless_net_stub"
  "agentless_net_nat_gateway"
  "agentless_net_attachment"
  "agentless_net_contract"
  "agentless_net_switch"
  "compute_instance_delete_vmi_recovery"
  "metallb_l2_detach_annotation"
  "cluster_upgrade_workflow"
  "netris_protected_launch"
  "netris_fabric"
  "cudn_evpn"
   "k8s_only"
   "openperouter_evpn"
  "network_task_playbook"
  "osac_csi_storage_class"
  "cluster_csi_install"
)

ROLE_SCENARIO_TESTS=(
  "cluster_working_namespace:test_not_found"
  "compute_instance_create:missing_target_namespace"
  "cluster_working_namespace:test_predefined"
  "cluster_working_namespace:test_found"
  "caas_core_lifecycle:install"
  "caas_core_lifecycle:delete"
  "compute_instance_create:sysprep_secret_copy"
  "compute_instance_create:user_data_sources"
  "compute_instance_create:tenant_annotation_validation"
  "compute_instance_create:tenant_annotations"
  "compute_instance_create:storage_tier_mapping"
  "compute_instance_create:csp_storage_tiers"
  "bmaas_metal3:lifecycle"
)

echo "=== Running Workflow Integration Tests ==="
echo ""

for workflow in "${WORKFLOWS[@]}"; do
  echo "----------------------------------------"
  echo "Testing: $workflow"
  echo "----------------------------------------"

  # Baseline test
  echo "  [1/2] Running baseline test..."
  if run_ansible_playbook "targets/${workflow}/tasks/baseline.yml" -e "@common_vars.yml" -v; then
    echo "  ✓ Baseline passed"
    PASSED+=("$workflow:baseline")
  else
    echo "  ✗ Baseline failed"
    FAILED+=("$workflow:baseline")
  fi

  # Override test (skip if no overrides playbook exists)
  if [ -f "targets/${workflow}/tasks/overrides.yml" ]; then
    echo "  [2/2] Running override test..."
    # Clear override log
    > /tmp/osac_test_overrides.log

    if run_ansible_playbook "targets/${workflow}/tasks/overrides.yml" -e "@common_vars.yml" -v; then
      # Verify override log has entries
      if [ -s /tmp/osac_test_overrides.log ]; then
        echo "  ✓ Override test passed"
        PASSED+=("$workflow:overrides")
      else
        echo "  ✗ Override test failed (no override log entries)"
        FAILED+=("$workflow:overrides-no-log")
      fi
    else
      echo "  ✗ Override test failed"
      FAILED+=("$workflow:overrides")
    fi
  else
    echo "  [2/2] No override test (skipped)"
  fi

  echo ""
done

echo "=== Running Role Integration Tests ==="
echo ""

# Create a real pod for lease ownerReference tests (prevents K8s GC).
# Scoped to role and storage tests -- workflow tests use the placeholder UID
# so leases get GC'd between baseline and override runs. Kept alive through
# the STORAGE_TESTS loop below because csi_driver_install has a lock-contention
# scenario that needs a live owner pod matching POD_NAME/POD_UID.
# Deleting it right after the role-tests loop would orphan a Lease those later tests
# create, and Kubernetes would garbage-collect it almost immediately, which silently
# defeats the whole point of the lock-contention scenario.
echo "Creating test-runner pod for lease role tests..."
kubectl run lease-test-pod --image=registry.k8s.io/pause:3.9 --restart=Never -n osac-system 2>/dev/null || true
kubectl wait --for=condition=Ready pod/lease-test-pod -n osac-system --timeout=60s 2>/dev/null || true
LEASE_POD_UID=$(kubectl get pod lease-test-pod -n osac-system -o jsonpath='{.metadata.uid}' 2>/dev/null || echo "")
if [ -n "${LEASE_POD_UID}" ]; then
  export POD_NAME="lease-test-pod"
  export POD_UID="${LEASE_POD_UID}"
  echo "Lease test pod ready (UID: ${POD_UID})"
else
  echo "WARNING: could not create lease test pod; lease tests may fail"
fi

ROLE_COVERAGE_TARGETS=()
if [ "${SKIP_ROLE_COVERAGE_TARGETS:-}" = "true" ]; then
  # shellcheck source=osac-aap/tests/coverage/role_targets.sh
  . "${SCRIPT_DIR}/../coverage/role_targets.sh"
fi

for role in "${ROLE_TESTS[@]}"; do
  if [[ " ${ROLE_COVERAGE_TARGETS[*]} " == *" ${role} "* ]]; then
    echo "Skipping role: $role (make role-coverage runs it)"
    continue
  fi
  echo "----------------------------------------"
  echo "Testing role: $role"
  echo "----------------------------------------"

  if run_ansible_playbook "targets/${role}/tasks/baseline.yml" -e "@common_vars.yml" -v; then
    echo "  ✓ Passed"
    PASSED+=("$role:baseline")
  else
    echo "  ✗ Failed"
    FAILED+=("$role:baseline")
  fi

  echo ""
done

for entry in "${ROLE_SCENARIO_TESTS[@]}"; do
  role="${entry%%:*}"
  scenario="${entry##*:}"
  echo "----------------------------------------"
  echo "Testing role: $role ($scenario)"
  echo "----------------------------------------"

  if (
    if [ "$entry" = "compute_instance_create:tenant_annotations" ]; then
      export ANSIBLE_JINJA2_NATIVE=true
    fi
    if [ "$entry" = "compute_instance_create:user_data_sources" ]; then
      "${ANSIBLE_PYTHON_INTERPRETER}" targets/compute_instance_create/files/user_data_api.py
    else
      run_ansible_playbook "targets/${role}/tasks/${scenario}.yml" -e "@common_vars.yml" -v
    fi
  ); then
    echo "  ✓ Passed"
    PASSED+=("$role:$scenario")
  else
    echo "  ✗ Failed"
    FAILED+=("$role:$scenario")
  fi

  echo ""
done

echo "=== Running NICo Bare-Metal Provisioning Tests ==="
if OSAC_NICO_TEST_KUBECONFIG="${KUBECONFIG}" \
  uv run --group development pytest "${SCRIPT_DIR}/targets/nico_bmaas/test_provision.py"; then
  PASSED+=("nico_bmaas:provisioning")
else
  FAILED+=("nico_bmaas:provisioning")
fi
echo ""

echo "=== Running VM Routing Regression Tests ==="
echo ""

OCP_VIRT_VM_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/templates/roles/ocp_virt_vm/tests/test.yml"

for scenario in test_windows_userdata_sysprep test_windows_no_userdata \
    test_linux_userdata_cloudinit test_linux_ssh_key_only_configdrive \
    test_linux_userdata_and_ssh_key test_linux_no_first_boot_inputs \
    test_root_disk_image_url; do
  echo "Testing ocp_virt_vm: ${scenario}"
  if run_ansible_playbook "${OCP_VIRT_VM_TEST}" -e "${scenario}=true"; then
    PASSED+=("ocp_virt_vm:${scenario}")
  else
    FAILED+=("ocp_virt_vm:${scenario}")
  fi
done
echo ""

echo "=== Running Tenant StorageClass Role Tests ==="
echo ""

TENANT_STORAGE_CLASS_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/service/roles/tenant_storage_class/tests/test.yml"

for scenario in test_happy_path test_tier_not_available test_empty_list test_duplicate_tier test_disk_label test_identical_duplicate_tier test_csp_filtered_tiers; do
  echo "Testing tenant_storage_class: ${scenario}"
  if run_ansible_playbook "${TENANT_STORAGE_CLASS_TEST}" -e "${scenario}=true"; then
    PASSED+=("tenant_storage_class:${scenario}")
  else
    FAILED+=("tenant_storage_class:${scenario}")
  fi
done
echo ""

echo "=== Running OSAC CSI Storage Role Tests ==="
echo ""

OSAC_CSI_STORAGE_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/templates/roles/osac_csi_storage/tests/test.yml"

for scenario in test_hub_path_rejected test_input_validation test_install_driver_values; do
  echo "Testing osac_csi_storage: ${scenario}"
  if run_ansible_playbook "${OSAC_CSI_STORAGE_TEST}" -e "${scenario}=true"; then
    PASSED+=("osac_csi_storage:${scenario}")
  else
    FAILED+=("osac_csi_storage:${scenario}")
  fi
done
echo ""

echo "=== Running Config-as-Code Role Tests ==="
echo ""

ENUMERATE_TEMPLATES_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/service/roles/enumerate_templates/tests/test.yml"
PUBLISH_TEMPLATES_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/service/roles/publish_templates/tests/test.yml"

for scenario in test_discover_all test_nonexistent_collection test_invalid_collection_name test_mixed_collections; do
  echo "Testing enumerate_templates: ${scenario}"
  if run_config_as_code_playbook "${ENUMERATE_TEMPLATES_TEST}" -e "${scenario}=true"; then
    PASSED+=("enumerate_templates:${scenario}")
  else
    FAILED+=("enumerate_templates:${scenario}")
  fi
done

for scenario in test_empty test_populated test_no_items_key test_disabled test_not_found test_cert_validation; do
  echo "Testing publish_templates: ${scenario}"
  if run_config_as_code_playbook "${PUBLISH_TEMPLATES_TEST}" -e "${scenario}=true"; then
    PASSED+=("publish_templates:${scenario}")
  else
    FAILED+=("publish_templates:${scenario}")
  fi
done
echo "=== Running Storage Provider Dispatcher Unit Tests ==="
echo ""

# Verify that CSI namespace configuration is read from the AAP process environment.
CSI_NAMESPACE_DEFAULTS_TEST="targets/storage_provider_csi_namespace_defaults/tasks/baseline.yml"
if NETAPP_CSI_OPERATOR_NAMESPACE=trident-integration-test \
  VAST_CSI_OPERATOR_NAMESPACE=vast-integration-test \
  run_ansible_playbook "${CSI_NAMESPACE_DEFAULTS_TEST}"; then
  echo "  ✓ CSI operator namespace environment overrides passed"
  PASSED+=("storage_provider_namespace_defaults")
else
  echo "  ✗ CSI operator namespace environment overrides failed"
  FAILED+=("storage_provider_namespace_defaults")
fi

# Dispatcher tests for the storage_provider role. They need no mock VMS server and run
# unconditionally (not gated behind STORAGE_TESTS_ENABLED); the tenant-credentials-only
# setup plays read the hub Secret, so they need the Kind cluster. Requires two separate
# invocations: ansible-core raises a runner-level ERROR! when include_role targets a
# genuinely-missing role name (the "invalid provider" scenario), which aborts the whole
# process even though that scenario's own rescue block already passed. The second
# invocation resumes at the next scenario to cover everything after it.
STORAGE_PROVIDER_UNIT_TEST="${SCRIPT_DIR}/../../collections/ansible_collections/osac/service/roles/storage_provider/tests/test.yml"

if run_ansible_playbook "${STORAGE_PROVIDER_UNIT_TEST}" -v -e storage_provider_csi_backends_enabled=false; then
  echo "  ✓ storage_provider unit tests (part 1) passed"
  PASSED+=("storage_provider_unit_tests:part1")
else
  echo "  ✗ storage_provider unit tests (part 1) failed"
  FAILED+=("storage_provider_unit_tests:part1")
fi

part2_log="${SCRIPT_DIR}/.storage_provider_unit_part2.log"
if run_ansible_playbook --start-at-task "Attempt with invalid action 'destroy' (expected to fail)" \
  "${STORAGE_PROVIDER_UNIT_TEST}" -v -e storage_provider_csi_backends_enabled=false > "${part2_log}" 2>&1 \
  && grep -q 'ok=[1-9]' "${part2_log}"; then
  echo "  ✓ storage_provider unit tests (part 2) passed"
  PASSED+=("storage_provider_unit_tests:part2")
else
  echo "  ✗ storage_provider unit tests (part 2) failed or matched no task (see ${part2_log})"
  tail -60 "${part2_log}" 2>/dev/null || true
  FAILED+=("storage_provider_unit_tests:part2")
fi

echo ""

# Storage target routing is independent of the mock VMS provider suite. The target
# creates and removes its own second Kind cluster, then exercises the real Tenant
# create/delete playbooks with and without OSAC_REMOTE_CLUSTER_KUBECONFIG and the
# ClusterOrder teardown path with a job-provided admin_kubeconfig.
STORAGE_TARGET_ROUTING_LOG="${SCRIPT_DIR}/.storage_target_routing.log"
echo "=== Running Tenant Storage Target Routing Integration Test ==="
if bash "${SCRIPT_DIR}/run_storage_target_routing_tests.sh" > "${STORAGE_TARGET_ROUTING_LOG}" 2>&1; then
  echo "  ✓ storage target routing passed"
  PASSED+=("storage_target_routing:baseline")
else
  echo "  ✗ storage target routing failed (see ${STORAGE_TARGET_ROUTING_LOG})"
  tail -80 "${STORAGE_TARGET_ROUTING_LOG}" 2>/dev/null || true
  FAILED+=("storage_target_routing:baseline")
fi
echo ""

# Storage provider tests (conditional)
if [ "${STORAGE_TESTS_ENABLED:-}" = "true" ]; then
  # Source env vars written by setup_test_env.sh (Make runs each recipe line in a separate shell)
  if [ -f "${SCRIPT_DIR}/.storage_env" ]; then
    # shellcheck source=/dev/null
    . "${SCRIPT_DIR}/.storage_env"
  fi
  echo "=== Running Storage Provider Tests ==="
  echo ""

  # Reset mock servers once before parallel tests (individual tests no longer reset).
  # Port 18445 is the second VAST array used by the multi-backend scenarios.
  curl -sk -X POST https://127.0.0.1:18443/_reset > /dev/null 2>&1 || true
  curl -sk -X POST https://127.0.0.1:18445/_reset > /dev/null 2>&1 || true

  # Storage tests share a mock VMS server with a global call log and object
  # store. Tests that assert on the call log or pre-seed VMS resources cannot
  # run in parallel without cross-contamination. Run all sequentially — each
  # test takes ~7s so the total overhead is negligible.
  STORAGE_TESTS=(
    "storage_provider_setup"
    "storage_provider_teardown"
    "storage_provider_ensure_sc"
    "storage_provider_onboarding"
    "storage_provider_setup_rollback"
    "storage_provider_rollback_no_log"
    "storage_provider_teardown_retry_state"
    "storage_provider_teardown_same_endpoint"
    "netapp_storage_provider"
    # Pure FlashBlade setup target: runs tasks/main.yml (not the ROLE_TESTS
    # baseline.yml entrypoint) and needs the mock FlashBlade server that
    # setup_test_env.sh starts under this same STORAGE_TESTS_ENABLED gate.
    "pure_storage_setup"
    "pure_storage_ensure_sc"
    "pure_storage_multi_tenant"
    "pure_storage_controller_lifecycle"
    # Playbook-level wiring tests for osac.service.csi_driver_install (stub the
    # real Helm install via csi_driver_install_override, run the real
    # storage_provider dispatch after it) -- share this gate/mock server since
    # they need the same infrastructure. One target per hub-targeting dispatch
    # point: tenant storage backend (setup) and tenant/cluster storage's
    # Tenant-vs-ClusterOrder gate (ensure_storage_class).
    "tenant_storage_backend_csi_driver_install_wiring"
    "tenant_cluster_storage_csi_driver_install_gate"
    # csi_driver_install's own role-level test. Runs unconditionally alongside the
    # rest of STORAGE_TESTS -- setup_test_env.sh's "local TLS OCI registry" section
    # (same STORAGE_TESTS_ENABLED gate) packages and pushes the real
    # osac-csi-driver/charts/{csi-driver,csi-backends} charts at versions
    # 0.1.0/0.1.1, so this no longer needs a real oci://ghcr.io/osac-project/charts
    # release tag (none has been cut yet -- OSAC-3290 Risk Assessment item 1).
    # Does not need the mock VMS server itself -- csi_driver_install never calls
    # the VAST VMS API directly -- but shares this array/gate since it now shares
    # the same local-registry setup step.
    "csi_driver_install"
  )

  for storage_test in "${STORAGE_TESTS[@]}"; do
    echo "  Running: $storage_test"
    log_file="${TMPDIR:-/tmp}/osac_storage_test_${storage_test}.log"
    diagnostics_file=""
    if [[ "$storage_test" == netapp_storage_provider ]]; then
      diagnostics_file=$(mktemp) || echo "  Could not create NetApp TBC diagnostics file"
    fi
    if run_storage_provider_test "$storage_test" "$diagnostics_file" > "${log_file}" 2>&1; then
      echo "  ✓ ${storage_test} passed"
      PASSED+=("$storage_test:baseline")
    else
      echo "  ✗ ${storage_test} failed (see ${log_file})"
      echo "  --- ${storage_test} failure log (last 60 lines) ---"
      tail -60 "${log_file}" 2>/dev/null || true
      echo "  --- end ${storage_test} failure log ---"
      FAILED+=("$storage_test:baseline")
    fi
    if [[ -n "$diagnostics_file" ]]; then
      # The strategy writes only allowlisted fields here. Read the complete
      # sidecar independently of the bounded Ansible log excerpt above.
      cat -- "$diagnostics_file" || true
      rm -f -- "$diagnostics_file" || true
    fi
  done
fi

# Clean up lease test pod -- kept alive through both the role-tests and
# storage-tests loops above (see the creation comment for why).
kubectl delete pod lease-test-pod -n osac-system --ignore-not-found 2>/dev/null || true

echo "========================================"
echo "Test Results"
echo "========================================"
echo "Passed: ${#PASSED[@]}"
echo "Failed: ${#FAILED[@]}"

if [ ${#FAILED[@]} -eq 0 ]; then
  echo ""
  echo "✓ All tests passed!"
  exit 0
else
  echo ""
  echo "✗ Failed tests:"
  for test in "${FAILED[@]}"; do
    echo "  - $test"
  done
  exit 1
fi
