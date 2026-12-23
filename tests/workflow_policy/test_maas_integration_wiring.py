"""MaaS WorkloadCluster integration test routing contract."""

from __future__ import annotations

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def _load(path: str) -> dict:
    return yaml.safe_load((ROOT / path).read_text())


def test_maas_workloadcluster_runs_as_ci_integration() -> None:
    suites = _load(".github/ci-tests.yml")
    maas = next(suite for suite in suites if suite["kind"] == "it-maas")
    assert maas["group"] == "integration"
    assert maas["filters"] == ["integration-tests-maas"]

    filters = _load(".github/filters/ci-filters.yml")
    assert any("tests/integration/maas/**" in pattern for pattern in filters["integration-tests-maas"])

    steps = _load(".github/workflows/tests.yml")["jobs"]["run"]["steps"]
    expected_steps = {
        "setup": "tests/integration/maas/run-kind.sh --setup-only",
        "test": "tests/integration/maas/run-kind.sh",
        "cleanup": "tests/integration/maas/run-kind.sh --cleanup-only",
    }
    indices = {
        name: next((i for i, step in enumerate(steps) if step.get("run") == command), None)
        for name, command in expected_steps.items()
    }
    for name, index in indices.items():
        assert index is not None, f"missing MaaS integration {name} step"

    setup = indices["setup"]
    test = indices["test"]
    cleanup = indices["cleanup"]
    assert steps[setup]["if"] == "inputs.kind == 'it-maas'"
    assert steps[test]["if"] == "inputs.kind == 'it-maas'"
    assert setup < test < cleanup
    assert steps[cleanup]["if"] == "inputs.kind == 'it-maas' && always()"

    e2e_policy = _load(".github/e2e-policy.yml")
    assert not any(job.get("suite", "").startswith("maas") for job in e2e_policy["jobs"].values())
