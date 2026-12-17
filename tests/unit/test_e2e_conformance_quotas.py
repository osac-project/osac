from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from tests.e2e import conftest as e2e_conftest
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.networking import conftest as networking_conftest


@pytest.fixture(autouse=True)
def _non_conformance_by_default(monkeypatch: pytest.MonkeyPatch) -> None:
    """Keep these tests independent of OSAC_CONFORMANCE_TARGET in the ambient environment."""
    monkeypatch.delenv("OSAC_CONFORMANCE_TARGET", raising=False)


def _session() -> SimpleNamespace:
    config = SimpleNamespace(getoption=lambda _name, _default=None: False)
    return SimpleNamespace(config=config)


def test_conformance_quota_defaults_fixture_does_not_seed(monkeypatch: pytest.MonkeyPatch) -> None:
    seeded: list[str] = []

    def record_set_quota_default(_grpc: object, dimension: str, *, _value: int = 10_000) -> None:
        seeded.append(dimension)

    monkeypatch.setenv("OSAC_CONFORMANCE_TARGET", "1")
    monkeypatch.setattr(e2e_conftest, "_set_quota_default", record_set_quota_default)
    private_grpc = Mock(spec=GRPCClient)

    e2e_conftest.quota_defaults.__wrapped__(private_grpc, "local")  # type: ignore[attr-defined]

    assert seeded == []


def test_normal_e2e_quota_defaults_fixture_still_seeds(monkeypatch: pytest.MonkeyPatch) -> None:
    seeded: list[str] = []

    def record_set_quota_default(_grpc: object, dimension: str, *, _value: int = 10_000) -> None:
        seeded.append(dimension)

    monkeypatch.delenv("OSAC_CONFORMANCE_TARGET", raising=False)
    monkeypatch.setattr(e2e_conftest, "_set_quota_default", record_set_quota_default)
    private_grpc = Mock(spec=GRPCClient)

    e2e_conftest.quota_defaults.__wrapped__(private_grpc, "local")  # type: ignore[attr-defined]

    assert len(seeded) == len(e2e_conftest._quota_default_dimensions("local"))
    assert "compute.vcpus" in seeded
    assert "network.virtual_networks" in seeded


def test_conformance_bmi_instance_type_does_not_seed_quota(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_CONFORMANCE_TARGET", "1")
    monkeypatch.setenv("OSAC_BMI_INSTANCE_TYPE", "default")
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.call.return_value = {"items": [{"metadata": {"name": "default"}}]}

    result = networking_conftest.bmi_instance_type.__wrapped__(private_grpc)  # type: ignore[attr-defined]

    assert result == "default"
    private_grpc.set_quota_default.assert_not_called()


def test_normal_e2e_bmi_instance_type_still_seeds_quota(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_CONFORMANCE_TARGET", raising=False)
    monkeypatch.setenv("OSAC_BMI_INSTANCE_TYPE", "default")
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.call.return_value = {"items": [{"metadata": {"name": "default"}}]}

    result = networking_conftest.bmi_instance_type.__wrapped__(private_grpc)  # type: ignore[attr-defined]

    assert result == "default"
    private_grpc.set_quota_default.assert_called_once_with(dimension="bare_metal.instances.default")


def test_conformance_session_hooks_do_not_snapshot_or_restore_quota(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc_for_hooks = Mock(spec=e2e_conftest._private_grpc_for_hooks)
    quota_default_values = Mock(spec=e2e_conftest._quota_default_values)
    restore_quota_defaults = Mock(spec=e2e_conftest._restore_quota_defaults)

    monkeypatch.setenv("OSAC_CONFORMANCE_TARGET", "1")
    monkeypatch.setattr(e2e_conftest, "_private_grpc_for_hooks", private_grpc_for_hooks)
    monkeypatch.setattr(e2e_conftest, "_quota_default_values", quota_default_values)
    monkeypatch.setattr(e2e_conftest, "_restore_quota_defaults", restore_quota_defaults)
    monkeypatch.setattr(e2e_conftest, "_quota_defaults_before", {"compute.vcpus": ("quota-id", 1)}, raising=False)

    session = _session()
    e2e_conftest.pytest_sessionstart(session)
    e2e_conftest.pytest_sessionfinish(session, 0)

    assert e2e_conftest._quota_defaults_before == {"compute.vcpus": ("quota-id", 1)}
    private_grpc_for_hooks.assert_not_called()
    quota_default_values.assert_not_called()
    restore_quota_defaults.assert_not_called()
