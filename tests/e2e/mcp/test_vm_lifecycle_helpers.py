from __future__ import annotations

import subprocess
from unittest.mock import Mock

import pytest

import tests.e2e.core.runner as runner
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPToolError
from tests.e2e.mcp.test_vm_lifecycle import (
    _candidate_compute_instance_id,
    _compute_instance_cleanup_cr_name,
    _confirmed_candidate_compute_instance,
    _delete_confirmed_compute_instance,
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


def test_confirmed_candidate_retries_transient_read_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[str] = []

    class _FakeGRPC:
        def get_compute_instance(self, *, ci_id: str) -> dict[str, object]:
            calls.append(ci_id)
            if len(calls) == 1:
                raise runner.CommandFailed(1, ["grpcurl"], stderr="Code: Unavailable")
            return {"object": {"id": ci_id, "metadata": {"name": "test-vm", "project": "test-project"}}}

    sleeps: list[int] = []
    monkeypatch.setattr(runner.time, "sleep", lambda delay: sleeps.append(delay))

    candidate = _confirmed_candidate_compute_instance(_FakeGRPC(), candidate_id="candidate-id", project="test-project")

    assert candidate is not None
    assert candidate["id"] == "candidate-id"
    assert calls == ["candidate-id", "candidate-id"]
    assert sleeps == [2]


def test_confirmed_candidate_retries_confirmation_timeouts(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[str] = []
    timeout = runner.CommandTimedOut(["grpcurl"], 30)

    class _FakeGRPC:
        def get_compute_instance(self, *, ci_id: str) -> dict[str, object]:
            calls.append(ci_id)
            if len(calls) == 1:
                raise timeout
            return {"object": {"id": ci_id, "metadata": {"name": "test-vm", "project": "test-project"}}}

    sleeps: list[int] = []
    monkeypatch.setattr(runner.time, "sleep", lambda delay: sleeps.append(delay))

    candidate = _confirmed_candidate_compute_instance(_FakeGRPC(), candidate_id="candidate-id", project="test-project")

    assert candidate is not None
    assert candidate["id"] == "candidate-id"
    assert calls == ["candidate-id", "candidate-id"]
    assert sleeps == [2]


def test_confirmed_candidate_retries_transient_reads_within_a_bounded_budget(monkeypatch: pytest.MonkeyPatch) -> None:
    error = runner.CommandFailed(1, ["grpcurl"], stderr="Code: Unavailable")

    class _FakeGRPC:
        def get_compute_instance(self, *, ci_id: str) -> dict[str, object]:
            raise error

    sleeps: list[int] = []
    monkeypatch.setattr(runner.time, "sleep", lambda delay: sleeps.append(delay))

    with pytest.raises(runner.CommandFailed) as exc_info:
        _confirmed_candidate_compute_instance(_FakeGRPC(), candidate_id="candidate-id", project="test-project")

    assert exc_info.value is error
    assert sleeps == [2, 2]


def test_cleanup_cr_name_preserves_the_recorded_kubernetes_name() -> None:
    k8s = Mock()

    result = _compute_instance_cleanup_cr_name(k8s, uuid="candidate-id", current_name="recorded-cr")

    assert result == "recorded-cr"
    k8s.get_compute_instance_name.assert_not_called()


def test_cleanup_cr_name_resolves_uncertain_creates_by_uuid() -> None:
    k8s = Mock()
    k8s.get_compute_instance_name.return_value = "resolved-cr"

    result = _compute_instance_cleanup_cr_name(k8s, uuid="candidate-id", current_name=None)

    assert result == "resolved-cr"
    k8s.get_compute_instance_name.assert_called_once_with(uuid="candidate-id", checked=False)


def test_confirmed_cleanup_deletes_and_waits_by_uuid_when_name_resolution_times_out(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    k8s = Mock()
    k8s.namespace = "test-namespace"
    k8s.get_compute_instance_name.side_effect = runner.CommandTimedOut(["kubectl"], 30)
    grpc = Mock()
    removal_calls: list[tuple[str, str, str]] = []

    def labeled_resource_count(k8s_client: Mock, *, resource: str, namespace: str, label: str) -> int:
        removal_calls.append((resource, namespace, label))
        return 0

    monkeypatch.setattr("tests.e2e.mcp.test_vm_lifecycle._labeled_resource_count", labeled_resource_count)

    result = _delete_confirmed_compute_instance(grpc, k8s, ci_id="candidate-id", current_name=None)

    assert result is None
    grpc.delete_compute_instance.assert_called_once_with(ci_id="candidate-id")
    assert removal_calls == [
        ("computeinstance", "test-namespace", "osac.openshift.io/computeinstance-uuid=candidate-id")
    ]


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
