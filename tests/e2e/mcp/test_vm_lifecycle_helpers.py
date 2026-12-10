from __future__ import annotations

import subprocess

import pytest

import tests.e2e.core.runner as runner
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPToolError
from tests.e2e.mcp.test_vm_lifecycle import (
    _candidate_compute_instance_id,
    _confirmed_candidate_compute_instance,
    _wait_for_labeled_resource_removal,
)


def test_labeled_removal_retries_transient_read_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[int] = []

    def labeled_resource_count() -> int:
        calls.append(len(calls))
        if len(calls) == 1:
            raise subprocess.CalledProcessError(1, ["kubectl", "get"])
        return 0

    monkeypatch.setattr(
        "tests.e2e.mcp.test_vm_lifecycle._labeled_resource_count", lambda *_, **__: labeled_resource_count()
    )
    monkeypatch.setattr(runner.time, "sleep", lambda _: None)

    _wait_for_labeled_resource_removal(
        object(),
        resource="virtualmachine",
        namespace="vm-namespace",
        label="test=true",
        description="test resource removal",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
        resource_id="test-resource",
    )

    assert calls == [0, 1]


def test_unknown_create_error_exposes_candidate_compute_instance_id() -> None:
    error = MCPToolError(
        "create_compute_instance",
        {
            "category": "unknown_outcome",
            "details": ["ComputeInstance ID candidate-id may exist; use get_resource to check it."],
        },
    )

    assert _candidate_compute_instance_id(error) == "candidate-id"


def test_confirmed_candidate_matches_the_test_project() -> None:
    class _FakeGRPC:
        def get_compute_instance(self, *, ci_id: str) -> dict[str, object]:
            return {"object": {"id": ci_id, "metadata": {"name": "test-vm", "project": "test-project"}}}

    candidate = _confirmed_candidate_compute_instance(_FakeGRPC(), candidate_id="candidate-id", project="test-project")

    assert candidate is not None
    assert candidate["id"] == "candidate-id"


def test_confirmed_candidate_rejects_a_foreign_project() -> None:
    class _FakeGRPC:
        def get_compute_instance(self, *, ci_id: str) -> dict[str, object]:
            return {"object": {"id": ci_id, "metadata": {"name": "foreign-vm", "project": "other-project"}}}

    with pytest.raises(RuntimeError, match="did not match the test project"):
        _confirmed_candidate_compute_instance(_FakeGRPC(), candidate_id="candidate-id", project="test-project")
