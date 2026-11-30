"""Cleanup contracts: reverse-order deletion, best effort, and leftovers."""

from __future__ import annotations

from pathlib import Path

import pytest

from tests.conformance.cleanup import Cleanup
from tests.conformance.errors import ConfigError
from tests.conformance.ledger import Ledger, load_profile_creates

_RUN_ID = "abcd1234"


def _cleanup(tmp_path: Path) -> Cleanup:
    return Cleanup(Ledger(tmp_path, _RUN_ID))


def test_deletes_in_reverse_registration_order(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleanup = _cleanup(tmp_path)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    cleanup.add_component(task="create_subnet", api_id="api-1", delete=lambda: deleted.append("api-1"))
    cleanup.add_osac(kind="VirtualNetwork", api_id="vn-1", delete=lambda: deleted.append("vn-1"))

    leftovers = cleanup.run()

    assert leftovers == ()
    assert deleted == ["vn-1", "api-1", "tenant-1"]


def test_failed_delete_becomes_a_leftover_and_the_pass_continues(tmp_path: Path) -> None:
    deleted: list[str] = []

    def fail() -> None:
        deleted.append("vn-1")
        raise RuntimeError("backend refused the delete")

    cleanup = _cleanup(tmp_path)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    cleanup.add_osac(kind="VirtualNetwork", api_id="vn-1", delete=fail)
    cleanup.add_osac(kind="Subnet", api_id="subnet-1", delete=lambda: deleted.append("subnet-1"))

    leftovers = cleanup.run()

    assert deleted == ["subnet-1", "vn-1", "tenant-1"]
    assert leftovers == ("VirtualNetwork/vn-1",)


def test_keep_retains_osac_objects_but_still_deletes_components(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleanup = _cleanup(tmp_path)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    cleanup.add_component(task="create_subnet", api_id="api-1", delete=lambda: deleted.append("api-1"))
    cleanup.add_osac(kind="VirtualNetwork", api_id="vn-1", delete=lambda: deleted.append("vn-1"))

    leftovers = cleanup.run(keep_osac=True)

    assert deleted == ["api-1"]
    assert leftovers == ("VirtualNetwork/vn-1", "Tenant/tenant-1")


def test_pending_profile_creates_are_leftovers_in_every_mode(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    unresolved = ledger.record_profile_pending(kind="Tenant", name="osac-conformance-abcd1234")
    expected = (f"pending-profile-create/{unresolved}",)

    assert Cleanup(ledger).run() == expected
    assert Cleanup(ledger).run(keep_osac=True) == expected


def test_successful_pass_has_no_leftovers(tmp_path: Path) -> None:
    cleanup = _cleanup(tmp_path)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: None)

    assert cleanup.run() == ()


def test_component_journal_leftovers_cover_pending_and_unregistered_creates(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    ledger.record_component_pending(task="create_subnet", api_id="pending-1")
    ledger.record_component_pending(task="create_subnet", api_id="orphan-1")
    ledger.mark_component_created(task="create_subnet", api_id="orphan-1")
    ledger.record_component_pending(task="create_subnet", api_id="registered-1")
    ledger.mark_component_created(task="create_subnet", api_id="registered-1")
    deleted: list[str] = []
    cleanup = Cleanup(ledger)
    cleanup.add_component(task="create_subnet", api_id="registered-1", delete=lambda: deleted.append("registered-1"))

    leftovers = cleanup.run()

    assert leftovers == ("create_subnet/pending-1", "create_subnet/orphan-1")
    assert deleted == ["registered-1"]


def test_cleanup_reads_journals_written_by_multiple_writers(tmp_path: Path) -> None:
    parent = Ledger(tmp_path, _RUN_ID)
    child = Ledger(tmp_path, _RUN_ID)
    parent_create = parent.record_profile_pending(kind="Tenant", name="osac-conformance-abcd1234")
    child_create = child.record_profile_pending(kind="VirtualNetwork", name="osac-conformance-abcd1234-vn")
    child.record_component_pending(task="create_subnet", api_id="api-1")
    cleanup = Cleanup(parent)

    assert cleanup.run() == (
        f"pending-profile-create/{parent_create}",
        f"pending-profile-create/{child_create}",
        "create_subnet/api-1",
    )
    assert [entry.operation_id for entry in load_profile_creates(tmp_path / "profile-creates.yaml")] == [
        parent_create,
        child_create,
    ]


def test_pending_component_deleted_by_a_registered_deleter_is_not_a_leftover(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    ledger.record_component_pending(task="create_subnet", api_id="api-1")
    deleted: list[str] = []
    cleanup = Cleanup(ledger)
    cleanup.add_component(task="create_subnet", api_id="api-1", delete=lambda: deleted.append("api-1"))

    assert cleanup.run() == ()
    assert deleted == ["api-1"]


def test_component_delete_failure_becomes_a_leftover(tmp_path: Path) -> None:
    def fail() -> None:
        raise RuntimeError("delete task failed")

    cleanup = _cleanup(tmp_path)
    cleanup.add_component(task="create_subnet", api_id="api-1", delete=fail)

    assert cleanup.run() == ("create_subnet/api-1",)


def test_created_profile_without_registration_becomes_a_leftover(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="Tenant", name="osac-conformance-abcd1234")
    ledger.mark_profile_created(operation_id, "tenant-1")
    cleanup = Cleanup(ledger)

    assert cleanup.run() == ("Tenant/tenant-1",)


def test_registered_created_profile_is_not_a_journal_leftover(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="Tenant", name="osac-conformance-abcd1234")
    ledger.mark_profile_created(operation_id, "tenant-1")
    cleanup = Cleanup(ledger)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: None)

    assert cleanup.run() == ()


def test_journal_leftovers_precede_delete_failures(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    unresolved = ledger.record_profile_pending(kind="Tenant", name="osac-conformance-abcd1234")

    def fail() -> None:
        raise RuntimeError("delete failed")

    cleanup = Cleanup(ledger)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=fail)

    assert cleanup.run() == (f"pending-profile-create/{unresolved}", "Tenant/tenant-1")


def test_run_is_single_shot(tmp_path: Path) -> None:
    calls: list[str] = []

    def fail() -> None:
        calls.append("tenant-1")
        raise RuntimeError("delete failed")

    cleanup = _cleanup(tmp_path)
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=fail)

    first = cleanup.run()
    second = cleanup.run(keep_osac=True)

    assert first == second == ("Tenant/tenant-1",)
    assert calls == ["tenant-1"]


def test_output_records_deleted_failed_and_kept_objects(tmp_path: Path) -> None:
    class RecordingOutput:
        def __init__(self) -> None:
            self.lines: list[str] = []

        def line(self, text: str) -> None:
            self.lines.append(text)

    def fail() -> None:
        raise RuntimeError("delete failed")

    output = RecordingOutput()
    cleanup = Cleanup(Ledger(tmp_path, _RUN_ID), output)  # type: ignore[arg-type]
    cleanup.add_osac(kind="Tenant", api_id="tenant-1", delete=lambda: None)
    cleanup.add_component(task="create_subnet", api_id="api-1", delete=fail)
    cleanup.add_component(task="create_subnet", api_id="api-2", delete=lambda: None)
    cleanup.add_osac(kind="VirtualNetwork", api_id="vn-1", delete=lambda: None)

    cleanup.run(keep_osac=True)

    assert "cleanup: kept VirtualNetwork/vn-1" in output.lines
    assert "cleanup: could not delete create_subnet/api-1: delete failed" in output.lines
    assert "cleanup: deleted create_subnet/api-2" in output.lines
    assert "cleanup: kept Tenant/tenant-1" in output.lines


@pytest.mark.parametrize("kwargs", [{"kind": "", "api_id": "tenant-1"}, {"kind": "Tenant", "api_id": ""}])
def test_add_osac_rejects_empty_identity(tmp_path: Path, kwargs: dict[str, str]) -> None:
    cleanup = _cleanup(tmp_path)

    with pytest.raises(ConfigError):
        cleanup.add_osac(delete=lambda: None, **kwargs)


@pytest.mark.parametrize("kwargs", [{"task": "", "api_id": "api-1"}, {"task": "create_subnet", "api_id": ""}])
def test_add_component_rejects_empty_identity(tmp_path: Path, kwargs: dict[str, str]) -> None:
    cleanup = _cleanup(tmp_path)

    with pytest.raises(ConfigError):
        cleanup.add_component(delete=lambda: None, **kwargs)
