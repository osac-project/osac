"""E2E workflow contracts for service tiers and Netris path selection."""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

import pytest
import yaml
from _workflow_selector import evaluate_selector

ROOT = Path(__file__).resolve().parents[2]
SHA = "a" * 40  # the commit a pull request or a merge queue entry is tested on
FULL_MARKER = "sanity or regression or requires_caas or reference_common"
SERVICES = {
    "vmaas": "sanity or regression or requires_vmaas or reference_common or reference_networking",
    "caas": FULL_MARKER,
    "bmaas": "sanity or regression or requires_bmaas or reference_common or reference_networking",
}
NETRIS_SUITES = {"bmaas-netris", "vmaas-netris", "caas-netris"}
BARE_METAL_SUITES = {"bmaas-netris", "caas-netris"}  # the CaaS cluster worker is a bare metal host
EVPN_SUITES = {"vmaas-netris", "caas-netris"}  # their labs run the cudn_evpn manager; BMaaS has no Kubernetes manager
AGENTLESS_PR_FILES = (
    "osac-aap/collections/ansible_collections/osac/templates/plugins/module_utils/agentless_net_network.py",
    "osac-aap/collections/ansible_collections/osac/templates/plugins/module_utils/agentless_net_subnet.py",
    "osac-aap/tests/unit/test_agentless_net_network.py",
    "osac-aap/tests/unit/test_agentless_net_subnet.py",
    "osac-aap/tests/unit/test_agentless_network_state.py",
)


def _load(path: str) -> dict:
    """Load a repository-relative YAML file."""
    return yaml.safe_load((ROOT / path).read_text())


def _selection(
    expression: str, *, sha: str = "", tier: str = "", event: str = "", suite: str = "", marker: str = ""
) -> str:
    """Evaluate one of the wrapper's selectors with the contexts given. They use only string comparisons and the
    short-circuiting && and ||, so the real YAML is evaluated rather than a copy of its rules."""
    values = {
        "github.event_name": event,
        "inputs.test-suite": suite,
        "inputs.test-marker": marker,
        "inputs.sha": sha,
        "inputs.tier": tier,
    }
    return evaluate_selector(expression, values)


@pytest.mark.parametrize(
    "expression",
    [
        "${{ __import__('os').getcwd() }}",
        "${{ inputs.tier.upper() }}",
        "${{ unknown }}",
        "${{ 1 + 1 }}",
        "${{ x if y else z }}",
    ],
)
def test_the_selector_evaluator_refuses_anything_but_comparisons_and_the_short_circuiting_operators(
    expression: str,
) -> None:
    """Reject selector expressions outside the supported safe subset."""
    with pytest.raises((ValueError, SyntaxError)):
        _selection(expression)


def test_the_selector_evaluator_gives_back_the_operand_that_decided_like_actions_do() -> None:
    """Match Actions short-circuit behavior that returns an operand."""
    assert _selection("${{ inputs.sha != '' && 'a' || 'b' }}", sha=SHA) == "a"
    assert _selection("${{ inputs.sha != '' && 'a' || 'b' }}") == "b"
    assert (
        _selection(
            "${{ inputs.tier == 'full' && 'x' || inputs.test-suite != '' && inputs.test-suite || 'z' }}", suite="s"
        )
        == "s"
    )


@pytest.fixture
def given() -> dict:
    """Return the CaaS wrapper inputs shared by selector tests."""
    return _load(".github/workflows/e2e-caas-full-install.yml")["jobs"]["e2e-caas-full-install"]["with"]


@pytest.mark.parametrize(("tier", "suite", "marker"), [("", "caas/sanity", "sanity"), ("full", "caas", FULL_MARKER)])
def test_a_commit_gets_the_sanity_tests_unless_sanity_and_regression_are_asked_for(
    given: dict, tier: str, suite: str, marker: str
) -> None:
    """Select sanity by default and full coverage when requested."""
    assert _selection(given["test-suite"], sha=SHA, tier=tier) == suite
    assert _selection(given["test-marker"], sha=SHA, tier=tier) == marker


def test_the_full_tier_runs_what_the_schedule_runs(given: dict) -> None:
    """Keep the optional full tier aligned with scheduled coverage."""
    assert _selection(given["test-suite"], sha=SHA, tier="full") == _selection(given["test-suite"], event="schedule")
    assert _selection(given["test-marker"], sha=SHA, tier="full") == _selection(given["test-marker"], event="schedule")


def test_a_commit_ignores_the_manual_overrides_whatever_the_tier(given: dict) -> None:
    """Ignore manual suite and marker overrides for commit validation."""
    assert _selection(given["test-suite"], sha=SHA, tier="full", suite="caas/regression") == "caas"
    assert _selection(given["test-marker"], sha=SHA, tier="full", marker="serial") == FULL_MARKER
    assert _selection(given["test-suite"], sha=SHA, suite="caas/regression") == "caas/sanity"
    assert _selection(given["test-suite"], sha=SHA, tier="other") == "caas/sanity"


def test_the_schedule_and_manual_tier_selection(given: dict) -> None:
    """Check scheduled and manually selected suite tiers."""
    assert _selection(given["test-suite"], event="schedule") == "caas"
    assert _selection(given["test-suite"], event="workflow_dispatch", suite="caas/regression") == "caas/regression"
    assert _selection(given["test-suite"], event="workflow_dispatch") == "caas/sanity"
    assert _selection(given["test-marker"], event="workflow_dispatch", suite="caas/sanity") == "sanity"
    assert _selection(given["test-marker"], event="workflow_dispatch", suite="caas/regression") == "regression"
    assert _selection(given["test-marker"], event="workflow_dispatch", suite="caas", marker="metering") == "metering"


def test_the_wrapper_takes_the_tier_as_an_optional_input_that_defaults_to_the_sanity_tests() -> None:
    """Keep the full-tier input optional and defaulted to sanity."""
    tier = _load(".github/workflows/e2e-caas-full-install.yml")[True]["workflow_call"]["inputs"]["tier"]
    assert tier["required"] is False and tier["default"] == "" and tier["type"] == "string"


@pytest.mark.parametrize("service", SERVICES)
def test_the_full_box_is_a_variant_of_its_service_on_the_same_line(service: str) -> None:
    """Associate each manual full variant with its service check."""
    jobs = _load(".github/e2e-policy.yml")["jobs"]
    default, full = jobs[f"e2e-{service}"], jobs[f"e2e-{service}-full"]
    assert full["variant_of"] == default["suite"] == service
    assert full["tier"] == "full" and full["manual_only"] is True
    assert full["check"] == default["check"], "the same line, so the E2E check counts it like the suite"
    assert "manual_only" not in default


def test_the_policy_loads_with_the_shared_rules_and_the_decision_never_chooses_the_variant() -> None:
    """Keep manual variants out of the automatic E2E decision."""
    osac_ci = pytest.importorskip("osac_ci.policy")
    e2e_start = pytest.importorskip("osac_ci.e2e_start")
    policy = osac_ci.load_policy(ROOT / ".github/e2e-policy.yml")
    suites = {s.name: s for s in e2e_start.suites_of(policy)}
    for service in SERVICES:
        assert suites[f"{service}-full"].variant_of == service and suites[f"{service}-full"].tier == "full"
    # The Netris suites are automatic too, for networking changes (their own
    # filter), and the Gateway API suite for ingress changes.
    automatic = [s.name for s in e2e_start.automatic(suites.values())]
    assert automatic == ["vmaas", "caas", "bmaas", "bmaas-netris", "vmaas-netris", "caas-netris", "gatewayapi"]


@pytest.mark.parametrize(
    ("files", "expected"),
    [
        pytest.param(AGENTLESS_PR_FILES, set(), id="pr-2592"),
        pytest.param(
            ("osac-aap/collections/ansible_collections/agentless_net/ipam/roles/ip/tasks/allocate.yaml",),
            set(),
            id="standalone-agentless-collection",
        ),
        pytest.param(
            ("osac-installer/charts/osac/templates/networking/agentless-net-registration.yaml",),
            set(),
            id="agentless-registration",
        ),
        pytest.param(("osac-aap/tests/unit/plugins/filter/test_find_template_roles.py",), set(), id="unrelated-aap"),
        pytest.param(
            (*AGENTLESS_PR_FILES, "osac-operator/internal/controller/natgateway_contract.go"),
            NETRIS_SUITES,
            id="mixed-shared-operator",
        ),
        pytest.param(
            (*AGENTLESS_PR_FILES, "osac-aap/playbook_osac_network_task.yml"), NETRIS_SUITES, id="mixed-shared-aap"
        ),
        pytest.param(
            ("osac-aap/tests/unit/test_network_task_wire_contract.py",), set(), id="shared-aap-unit-test"
        ),
        pytest.param(
            ("osac-aap/collections/ansible_collections/netris/controller/plugins/action/protected_uri.py",),
            NETRIS_SUITES,
            id="netris-collection",
        ),
        pytest.param(
            ("osac-installer/charts/osac/templates/networking/netris-registration.yaml",),
            NETRIS_SUITES,
            id="netris-registration",
        ),
        pytest.param(("fulfillment-service/internal/auth/default_tenancy_logic.go",), NETRIS_SUITES, id="shared-tenancy"),
        pytest.param(("fulfillment-service/internal/database/dao/generic_dao_update.go",), NETRIS_SUITES, id="shared-dao"),
        pytest.param(("osac-operator/pkg/provisioning/aap_provider.go",), NETRIS_SUITES, id="aap-launch"),
        pytest.param(("fulfillment-service/internal/controllers/reconciler.go",), NETRIS_SUITES, id="shared-controllers"),
        pytest.param(("osac-operator/internal/controller/feedback_controller.go",), NETRIS_SUITES, id="shared-operator"),
        pytest.param(("osac-aap/collections/ansible_collections/osac/service/roles/lease/tasks/main.yaml",), NETRIS_SUITES, id="shared-aap"),
        pytest.param(("fulfillment-service/internal/servers/compute_instances_server.go",), {"vmaas-netris"}, id="vm-api"),
        pytest.param(("osac-operator/internal/controller/computeinstance_controller.go",), {"vmaas-netris"}, id="vm-controller"),
        pytest.param(("osac-installer/charts/osac-infra/files/hooks/configure-evpn.sh",), EVPN_SUITES, id="evpn"),
        pytest.param(
            ("osac-installer/charts/osac/templates/networking/cudn-evpn-registration.yaml",),
            EVPN_SUITES,
            id="cudn-evpn-registration",
        ),
        pytest.param(("tests/e2e/networking/vmaas/stack.py",), {"vmaas-netris"}, id="vmaas-tests"),
        pytest.param(("fulfillment-service/internal/servers/baremetal_instances_server.go",), BARE_METAL_SUITES, id="bm-api"),
        pytest.param(("bare-metal-fulfillment-operator/internal/controller/baremetalinstance_controller.go",), BARE_METAL_SUITES, id="bm-controller"),
        pytest.param(("bare-metal-fulfillment-operator/internal/shared/shared.go",), BARE_METAL_SUITES, id="bm-shared"),
        pytest.param(("tests/e2e/networking/bmaas/bmi_ssh.py",), BARE_METAL_SUITES, id="bmaas-tests"),
        pytest.param(("bare-metal-fulfillment-operator/internal/inventory/nico.go",), set(), id="bm-other-backend"),
        pytest.param(("fulfillment-service/internal/servers/private_clusters_server.go",), {"caas-netris"}, id="cluster-api"),
        pytest.param(("osac-operator/internal/controller/clusterorder_networking.go",), {"caas-netris"}, id="cluster-controller"),
        pytest.param(("osac-operator/internal/controller/baremetalworker/reconciler.go",), {"caas-netris"}, id="cluster-workers"),
        pytest.param(("osac-aap/collections/ansible_collections/osac/service/roles/hosted_cluster/tasks/main.yaml",), {"caas-netris"}, id="cluster-role"),
        pytest.param(("osac-operator/internal/controller/baremetalinstance_cleanup_controller.go",), BARE_METAL_SUITES, id="bm-operator-controller"),
        pytest.param(("osac-installer/values/caas-ci/instance.yaml",), {"caas-netris"}, id="caas-profile"),
        pytest.param(("tests/e2e/networking/caas/test_caas_netris_networking.py",), {"caas-netris"}, id="caas-tests"),
        pytest.param(("fulfillment-service/internal/servers/cluster_catalog_items_server.go",), set(), id="cluster-catalog"),
        pytest.param(("osac-operator/internal/controller/clusterorder_networking_test.go",), set(), id="cluster-unit-test"),
        pytest.param(("fulfillment-service/internal/controllers/computeinstance/computeinstance_reconciler_function_test.go",), set(), id="vm-unit-test"),
        pytest.param(("fulfillment-service/it/it_external_ip_test.go",), set(), id="networking-integration-test"),
        pytest.param(("tests/e2e/conftest.py",), NETRIS_SUITES, id="lab-objects-setup"),
        pytest.param(("osac-metering/schema/resource.go",), {"vmaas-netris"}, id="networking-billing"),
        pytest.param(("tests/e2e/networking/stretched/test_shared_subnet_bmi_compute_instance.py",), set(), id="stretched-tests"),
    ],
)
def test_netris_suite_path_selection(files: tuple[str, ...], expected: set[str]) -> None:
    """Use the shared PR and merge-queue policy matcher on changed file lists."""
    osac_ci = pytest.importorskip("osac_ci.policy")
    e2e_start = pytest.importorskip("osac_ci.e2e_start")
    policy = osac_ci.load_policy(ROOT / ".github/e2e-policy.yml")
    assert NETRIS_SUITES.intersection(e2e_start.suites_for_files(policy, files)) == expected


@pytest.mark.parametrize("service", SERVICES)
def test_each_service_passes_the_tier_the_decision_gives(service: str) -> None:
    """Forward the optional tier through each service PR wrapper."""
    jobs = _load(".github/workflows/e2e-pr.yml")["jobs"]
    assert set(jobs) == {"decide", "track", "finish"}, "every suite runs as a run of its own (e2e-pr-<suite>.yml)"
    wrapper = _load(f".github/workflows/e2e-pr-{service}.yml")
    tier = wrapper[True]["workflow_dispatch"]["inputs"]["tier"]
    assert tier["required"] is False and tier["default"] == "" and tier["type"] == "string"
    assert wrapper["jobs"][service]["with"]["tier"] == "${{ inputs.tier }}"


@pytest.mark.parametrize(("service", "sanity_suite"), [("vmaas", "vmaas"), ("caas", "caas/sanity"), ("bmaas", "bmaas")])
def test_service_commit_and_schedule_tiers(service: str, sanity_suite: str) -> None:
    """Check sanity defaults and full coverage for commits and schedules."""
    given = _load(f".github/workflows/e2e-{service}-full-install.yml")["jobs"][f"e2e-{service}-full-install"]["with"]
    assert _selection(given["test-suite"], sha=SHA) == sanity_suite
    assert _selection(given["test-marker"], sha=SHA) == "sanity"
    assert _selection(given["test-suite"], sha=SHA, tier="full") == service
    assert _selection(given["test-marker"], sha=SHA, tier="full") == SERVICES[service]
    assert _selection(given["test-suite"], event="schedule") == service
    assert _selection(given["test-marker"], event="schedule") == SERVICES[service]


def test_mcp_uses_a_separate_pr_workflow_identity() -> None:
    """Keep MCP-only results separate from the required VMaaS check."""
    given = _load(".github/workflows/e2e-vmaas-full-install.yml")["jobs"]["e2e-vmaas-full-install"]["with"]
    vmaas = _load(".github/workflows/e2e-pr-vmaas.yml")
    mcp = _load(".github/workflows/e2e-pr-mcp.yml")
    policy = _load(".github/e2e-policy.yml")["jobs"]

    assert _selection(given["test-suite"], sha=SHA) == "vmaas"
    assert _selection(given["test-suite"], sha=SHA, suite="mcp") == "mcp"
    assert _selection(given["test-marker"], sha=SHA, suite="mcp") == "mcp"
    assert "test-suite" not in vmaas[True]["workflow_dispatch"]["inputs"]
    assert "test-suite" not in vmaas["jobs"]["vmaas"]["with"]
    assert mcp["name"] == "E2E MCP PR suite"
    pr_listeners = _load(".github/workflows/e2e-pr.yml")[True]["workflow_run"]["workflows"]
    rerun_listeners = _load(".github/workflows/e2e-pr-rerun.yml")[True]["workflow_run"]["workflows"]
    assert mcp["name"] in pr_listeners
    assert mcp["name"] in rerun_listeners
    assert mcp["run-name"] == "E2E suite · mcp · #${{ inputs.pr-number }} · ${{ inputs.sha }}"
    assert mcp["jobs"]["mcp"]["with"]["test-suite"] == "mcp"
    assert policy["e2e-vmaas"]["check"] != policy["e2e-mcp"]["check"]
    assert policy["e2e-mcp"]["manual_only"] is True


def test_mcp_suite_collects_the_secret_browser_journey() -> None:
    """Keep the standalone MCP marker from silently dropping the Secret journey."""
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "pytest",
            "-o",
            "addopts=",
            "--collect-only",
            "-q",
            "-n",
            "0",
            "-m",
            "mcp",
            "tests/e2e/mcp",
        ],
        cwd=ROOT,
        capture_output=True,
        text=True,
        check=False,
        timeout=180,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert "tests/e2e/mcp/test_secret_resume.py::test_secret_wizard_and_reference_discovery" in result.stdout


@pytest.mark.parametrize("service", SERVICES)
def test_manual_service_tiers_use_matching_markers(service: str) -> None:
    """Map manually selected service paths to their matching markers."""
    given = _load(f".github/workflows/e2e-{service}-full-install.yml")["jobs"][f"e2e-{service}-full-install"]["with"]
    assert _selection(given["test-marker"], event="workflow_dispatch", suite=f"{service}/sanity") == "sanity"
    assert _selection(given["test-marker"], event="workflow_dispatch", suite=f"{service}/regression") == "regression"
    assert _selection(given["test-marker"], event="workflow_dispatch", suite=service) == SERVICES[service]
    assert _selection(given["test-marker"], event="workflow_dispatch", suite=service, marker="metering") == "metering"


def test_vmaas_sanity_modules_are_collected_for_presubmit() -> None:
    """Collect VMaaS sanity tests through the same selection as pre-submit."""
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "pytest",
            "-o",
            "addopts=",
            "--collect-only",
            "-q",
            "-n",
            "0",
            "-m",
            "sanity",
            "tests/e2e/vmaas",
        ],
        cwd=ROOT,
        capture_output=True,
        text=True,
        check=False,
        timeout=180,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert "tests/e2e/vmaas/sanity/test_disabled_services.py::" in result.stdout
    assert "tests/e2e/vmaas/sanity/test_self_subject_access_review.py::" in result.stdout


def test_full_variants_have_no_merge_queue_jobs() -> None:
    """Keep optional full variants out of required merge-queue jobs."""
    queue = _load(".github/workflows/e2e-queue.yml")["jobs"]
    assert not any("tier" in (job.get("with") or {}) for job in queue.values()), "the queue gets the sanity tests alone"
    assert not any(f"{service}-full" in queue for service in SERVICES), "variants have no merge queue jobs"
