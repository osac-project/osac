"""MaaS E2E suite routing contract."""

from __future__ import annotations

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def _load(path: str) -> dict:
    return yaml.safe_load((ROOT / path).read_text())


def test_maas_e2e_runs_for_approved_prs_and_merge_queue_and_cleans_up() -> None:
    """Keep MaaS selection and execution attached to the approved commit."""
    policy = _load(".github/e2e-policy.yml")
    maas_policy = policy["jobs"]["e2e-maas"]
    assert maas_policy["suite"] == "maas"
    assert maas_policy["workflow"] == "e2e-pr-maas.yml"
    assert maas_policy["check"] == "E2E / MaaS Full Install"
    assert maas_policy["filters"] == ["maas-outside-known-safe"]
    assert maas_policy["filters_any"] == ["e2e-code", "e2e-suite"]

    filters = _load(".github/filters/ci-filters.yml")
    for suite in ("vmaas", "caas", "bmaas"):
        assert "!tests/e2e/maas/**" in filters[f"{suite}-outside-known-safe"]
    assert "!tests/e2e/maas/**" not in filters["maas-outside-known-safe"]

    pr_workflow = _load(".github/workflows/e2e-pr-maas.yml")
    assert pr_workflow["name"] == "E2E MaaS PR suite"
    assert pr_workflow["jobs"]["verify"]["uses"].endswith("suite-inputs.yml@26212c8cf3db3613f7f20cf9c96ac0c4071b5048")
    pr_job = pr_workflow["jobs"]["maas"]
    assert pr_job["needs"] == "verify"
    assert pr_job["uses"] == "./.github/workflows/e2e-maas-full-install.yml"
    assert "if" not in pr_workflow["jobs"]["verify"] and "if" not in pr_job
    for key in ("repo", "sha"):
        verified_input = pr_workflow["jobs"]["verify"]["with"][key]
        assert verified_input == "${{ inputs." + key + " }}"
        assert pr_job["with"][key] == verified_input

    assert "E2E MaaS PR suite" in _load(".github/workflows/e2e-pr.yml")[True]["workflow_run"]["workflows"]
    assert "E2E MaaS PR suite" in _load(".github/workflows/e2e-pr-rerun.yml")[True]["workflow_run"]["workflows"]

    queue_job = _load(".github/workflows/e2e-queue.yml")["jobs"]["maas"]
    assert "plan" in queue_job["needs"]
    assert queue_job["uses"] == pr_job["uses"]
    assert queue_job["with"] == {"repo": "${{ github.repository }}", "sha": "${{ github.event.merge_group.head_sha }}"}
    assert queue_job["if"] == (
        "${{ always() && needs.plan.result == 'success' && "
        """contains(needs.plan.outputs.suites, '"maas"') }}"""
    )

    reusable = _load(".github/workflows/e2e-maas-full-install.yml")
    job = reusable["jobs"]["maas-e2e"]
    assert "if" not in job
    steps = job["steps"]
    checkout = next(step for step in steps if step.get("name") == "Check out the selected commit")
    assert checkout["with"]["ref"] == "${{ inputs.sha }}"
    assert checkout["with"]["repository"] == "${{ inputs.repo }}"
    setup_index = next(
        i for i, step in enumerate(steps) if step.get("run") == "tests/e2e/maas/run-kind.sh --setup-only"
    )
    test_index = next(i for i, step in enumerate(steps) if step.get("run") == "tests/e2e/maas/run-kind.sh")
    cleanup = next(step for step in steps if step.get("name") == "Clean up Kind clusters")
    assert cleanup["if"] == "always()"
    assert "tests/e2e/maas/run-kind.sh --cleanup-only" in [line.strip() for line in cleanup["run"].splitlines()]
    cleanup_index = steps.index(cleanup)
    assert setup_index < test_index < cleanup_index
    assert all("if" not in step for step in (checkout, steps[setup_index], steps[test_index]))
