"""Check when the E2E session is allowed to restore cluster-wide quotas."""

from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from tests.e2e import conftest as e2e


@pytest.mark.parametrize(
    ("preserve_flags", "seeded", "workers", "restore_expected"),
    [
        ([True], False, 0, False),
        ([True], True, 0, True),
        ([True], False, 2, True),
        ([False], False, 0, True),
        ([True, False], False, 0, True),
        ([], False, 0, True),
    ],
)
def test_restore_defaults_only_skips_the_single_isolated_test(
    monkeypatch: pytest.MonkeyPatch, preserve_flags: list[bool], seeded: bool, workers: int, restore_expected: bool
) -> None:
    defaults = {"network.virtual_networks": ("default-id", 0)}
    grpc = object()
    restore = Mock()
    monkeypatch.setattr(e2e, "_quota_defaults_before", defaults)
    monkeypatch.setattr(e2e, "_quota_defaults_seeded_here", seeded)
    monkeypatch.setattr(e2e, "_private_grpc_for_hooks", lambda: grpc)
    monkeypatch.setattr(e2e, "_restore_quota_defaults", restore)
    items = [SimpleNamespace(get_closest_marker=lambda name, value=flag: value) for flag in preserve_flags]

    def getoption(name: str, default: object = None) -> object:
        return workers if name == "numprocesses" else False

    session = SimpleNamespace(config=SimpleNamespace(getoption=getoption), items=items)

    e2e.pytest_sessionfinish(session, 0)

    if restore_expected:
        restore.assert_called_once_with(grpc, defaults)
    else:
        restore.assert_not_called()


def test_failed_seeding_still_requires_restoration(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(e2e, "_quota_defaults_seeded_here", False)

    def fail_seed(*args: object, **kwargs: object) -> str:
        raise RuntimeError("seeding failed")

    monkeypatch.setattr(e2e, "_set_quota_default", fail_seed)
    with pytest.raises(RuntimeError, match="seeding failed"):
        e2e.quota_defaults.__wrapped__(object(), "local")
    assert e2e._quota_defaults_seeded_here


def test_snapshot_failure_does_not_reuse_a_previous_session(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(e2e, "_quota_defaults_before", {"network.virtual_networks": ("old", 10)})
    monkeypatch.setattr(e2e, "_quota_defaults_seeded_here", True)

    def unavailable() -> object:
        raise RuntimeError("cluster unavailable")

    monkeypatch.setattr(e2e, "_private_grpc_for_hooks", unavailable)
    session = SimpleNamespace(config=SimpleNamespace(getoption=lambda *args: False))
    with pytest.warns(UserWarning, match="cannot read the lab's quota defaults"):
        e2e.pytest_sessionstart(session)
    assert e2e._quota_defaults_before is None
    assert not e2e._quota_defaults_seeded_here
