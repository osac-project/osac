"""Create-ledger contracts: durable pending/created states and recovery data."""

from __future__ import annotations

from pathlib import Path

import pytest
import yaml

from tests.conformance.errors import ConfigError
from tests.conformance.ledger import Ledger, LedgerState, load_component_creates, load_profile_creates
from tests.conformance.output import conformance_name

_RUN_ID = "abcd1234"
_NAME = f"osac-conformance-{_RUN_ID}"


def _profile_document(**overrides: object) -> dict[str, object]:
    entry: dict[str, object] = {
        "operationId": "op-1",
        "testId": "run-setup",
        "kind": "Tenant",
        "requestedName": _NAME,
        "scope": "test-tenant",
        "state": "pending",
        "apiId": "",
    }
    entry.update(overrides)
    return {"runId": _RUN_ID, "creates": [entry]}


def _component_document(**overrides: object) -> dict[str, object]:
    entry: dict[str, object] = {"task": "create_subnet", "apiId": "api-1", "state": "pending"}
    entry.update(overrides)
    return {"runId": _RUN_ID, "creates": [entry]}


def test_profile_create_is_pending_on_disk_before_it_is_created(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    operation_id = ledger.record_profile_pending(kind="Tenant", name=_NAME)

    assert operation_id.startswith("op-")
    document = yaml.safe_load((tmp_path / "profile-creates.yaml").read_text())
    assert document == {
        "runId": _RUN_ID,
        "creates": [
            {
                "operationId": operation_id,
                "testId": "run-setup",
                "kind": "Tenant",
                "requestedName": _NAME,
                "scope": "test-tenant",
                "state": "pending",
                "apiId": "",
            }
        ],
    }
    [entry] = ledger.profile_creates()
    assert entry.state is LedgerState.PENDING
    assert entry.api_id == ""


def test_profile_create_records_api_id_when_confirmed(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="Tenant", name=_NAME)

    ledger.mark_profile_created(operation_id, "tenant-uuid")

    [entry] = load_profile_creates(tmp_path / "profile-creates.yaml")
    assert entry.state is LedgerState.CREATED
    assert entry.api_id == "tenant-uuid"
    assert entry.operation_id == operation_id


def test_profile_create_can_be_confirmed_not_created(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="VirtualNetwork", name=_NAME, test_id="TC-1")

    ledger.mark_profile_not_created(operation_id)

    [entry] = load_profile_creates(tmp_path / "profile-creates.yaml")
    assert entry.state is LedgerState.NOT_CREATED
    assert entry.api_id == ""
    assert entry.test_id == "TC-1"


def test_profile_journal_preserves_creation_order(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    first = ledger.record_profile_pending(kind="Tenant", name=_NAME)
    second = ledger.record_profile_pending(kind="VirtualNetwork", name=f"{_NAME}-vn", scope="provider")
    third = ledger.record_profile_pending(kind="Subnet", name=f"{_NAME}-subnet")

    expected = (first, second, third)
    assert tuple(entry.operation_id for entry in ledger.profile_creates()) == expected
    assert tuple(entry.operation_id for entry in load_profile_creates(tmp_path / "profile-creates.yaml")) == expected


def test_component_create_is_pending_then_created(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    ledger.record_component_pending(task="create_subnet", api_id="api-1")

    [pending] = load_component_creates(tmp_path / "created-api-ids.yaml")
    assert pending.state is LedgerState.PENDING
    assert pending.task == "create_subnet"
    assert pending.api_id == "api-1"

    ledger.mark_component_created(task="create_subnet", api_id="api-1")

    [created] = load_component_creates(tmp_path / "created-api-ids.yaml")
    assert created.state is LedgerState.CREATED


def test_failed_journal_write_rolls_back_in_memory(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(["disk full"])

    monkeypatch.setattr("tests.conformance.ledger._write", fail)
    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="Tenant", name=_NAME)
    with pytest.raises(ConfigError):
        ledger.record_component_pending(task="create_subnet", api_id="api-1")

    assert ledger.profile_creates() == ()
    assert ledger.component_creates() == ()


def test_failed_transition_write_leaves_pending_state(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="Tenant", name=_NAME)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(["disk full"])

    monkeypatch.setattr("tests.conformance.ledger._write", fail)
    with pytest.raises(ConfigError):
        ledger.mark_profile_created(operation_id, "tenant-uuid")

    [entry] = ledger.profile_creates()
    assert entry.state is LedgerState.PENDING
    assert entry.api_id == ""


def test_pending_leftovers_name_only_unresolved_profile_creates(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    created = ledger.record_profile_pending(kind="Tenant", name=_NAME)
    ledger.mark_profile_created(created, "tenant-uuid")
    unresolved = ledger.record_profile_pending(kind="VirtualNetwork", name=f"{_NAME}-vn")
    rejected = ledger.record_profile_pending(kind="Subnet", name=f"{_NAME}-subnet")
    ledger.mark_profile_not_created(rejected)

    assert ledger.pending_leftovers() == (f"pending-profile-create/{unresolved}",)


def test_unknown_operation_id_is_rejected(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    with pytest.raises(ConfigError):
        ledger.mark_profile_created("op-missing", "tenant-uuid")


def test_profile_create_rejects_invalid_arguments(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)

    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="", name=_NAME)
    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="Tenant", name="")
    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="Tenant", name=_NAME, scope="bogus")
    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="Tenant", name=_NAME, test_id="")
    with pytest.raises(ConfigError):
        ledger.record_profile_pending(kind="Tenant", name="free-form")

    operation_id = ledger.record_profile_pending(kind="Tenant", name=_NAME)
    with pytest.raises(ConfigError):
        ledger.mark_profile_created(operation_id, "")


def test_profile_create_transitions_only_once(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    operation_id = ledger.record_profile_pending(kind="Tenant", name=_NAME)
    ledger.mark_profile_created(operation_id, "tenant-uuid")

    with pytest.raises(ConfigError):
        ledger.mark_profile_created(operation_id, "other-uuid")
    with pytest.raises(ConfigError):
        ledger.mark_profile_not_created(operation_id)


def test_profile_create_keeps_its_position_when_created(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    first = ledger.record_profile_pending(kind="Tenant", name=_NAME)
    second = ledger.record_profile_pending(kind="VirtualNetwork", name=f"{_NAME}-vn")

    ledger.mark_profile_created(second, "vn-uuid")

    assert [entry.operation_id for entry in ledger.profile_creates()] == [first, second]
    assert [entry.operation_id for entry in load_profile_creates(tmp_path / "profile-creates.yaml")] == [first, second]


def test_component_create_rejects_duplicates_and_unknown_entries(tmp_path: Path) -> None:
    ledger = Ledger(tmp_path, _RUN_ID)
    ledger.record_component_pending(task="create_subnet", api_id="api-1")

    with pytest.raises(ConfigError):
        ledger.record_component_pending(task="create_subnet", api_id="api-1")
    with pytest.raises(ConfigError):
        ledger.record_component_pending(task="", api_id="api-2")
    with pytest.raises(ConfigError):
        ledger.record_component_pending(task="create_subnet", api_id="")
    with pytest.raises(ConfigError):
        ledger.mark_component_created(task="create_subnet", api_id="api-missing")

    ledger.mark_component_created(task="create_subnet", api_id="api-1")
    with pytest.raises(ConfigError):
        ledger.mark_component_created(task="create_subnet", api_id="api-1")


@pytest.mark.parametrize(
    "document",
    [
        [],
        {"creates": []},
        {"runId": "", "creates": []},
        {"runId": _RUN_ID, "creates": "not-a-list"},
        {"runId": _RUN_ID, "creates": [{}]},
        _profile_document(state="unknown"),
        _profile_document(state="created"),
        _profile_document(operationId=""),
        _profile_document(scope="bogus"),
        {"runId": _RUN_ID, "creates": [_profile_document()["creates"][0], _profile_document()["creates"][0]]},
    ],
)
def test_load_rejects_malformed_profile_journal(tmp_path: Path, document: object) -> None:
    path = tmp_path / "profile-creates.yaml"
    path.write_text(yaml.safe_dump(document))

    with pytest.raises(ConfigError):
        load_profile_creates(path)


@pytest.mark.parametrize(
    "document",
    [
        [],
        {"creates": []},
        {"runId": _RUN_ID, "creates": "not-a-list"},
        _component_document(task=""),
        _component_document(apiId=""),
        _component_document(state="unknown"),
        _component_document(state="not-created"),
        {"runId": _RUN_ID, "creates": [_component_document()["creates"][0], _component_document()["creates"][0]]},
    ],
)
def test_load_rejects_malformed_component_journal(tmp_path: Path, document: object) -> None:
    path = tmp_path / "created-api-ids.yaml"
    path.write_text(yaml.safe_dump(document))

    with pytest.raises(ConfigError):
        load_component_creates(path)


def test_conformance_name_adds_run_id_and_optional_suffix() -> None:
    assert conformance_name(_RUN_ID) == _NAME
    assert conformance_name(_RUN_ID, "tenant") == f"{_NAME}-tenant"
    assert conformance_name(_RUN_ID, "") == _NAME
