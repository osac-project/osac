"""Cleaner contracts: the object journal and the cleanup pass."""

from __future__ import annotations

import concurrent.futures
from pathlib import Path

import pytest
import yaml

import tests.conformance.cleaner as cleaner_module
from tests.conformance.cleaner import Cleaner, Delete, load_records
from tests.conformance.errors import ConfigError
from tests.conformance.model import CreationPath, ObjectState
from tests.conformance.output import conformance_name

_RUN_ID = "abcd1234"
_NAME = f"osac-conformance-{_RUN_ID}"


def _api(
    cleaner: Cleaner,
    *,
    object: str = "Tenant",
    name: str = _NAME,
    api_id: str = "tenant-1",
    delete: Delete | None = None,
) -> str:
    record_id = cleaner.record(creation_path=CreationPath.API, object=object, name=name)
    cleaner.created(record_id, api_id, delete=delete)
    return record_id


def _job(cleaner: Cleaner, *, api_id: str = "api-1", delete: Delete | None = None) -> str:
    record_id = cleaner.record(
        creation_path=CreationPath.JOB, object="create_subnet", owner="TC-1", api_id=api_id, delete=delete
    )
    cleaner.created(record_id)
    return record_id


def _document(**overrides: object) -> dict[str, object]:
    entry: dict[str, object] = {
        "recordId": "op-1",
        "creationPath": "api",
        "object": "Tenant",
        "name": _NAME,
        "owner": "run-setup",
        "state": "pending",
        "apiId": "",
    }
    entry.update(overrides)
    return {"runId": _RUN_ID, "objects": [entry]}


def test_record_writes_pending_object_to_journal(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    document = yaml.safe_load((tmp_path / "object-journal.yaml").read_text())
    assert document == {
        "runId": _RUN_ID,
        "objects": [
            {
                "recordId": record_id,
                "creationPath": "api",
                "object": "Tenant",
                "name": _NAME,
                "owner": "run-setup",
                "state": "pending",
                "apiId": "",
            }
        ],
    }
    [record] = cleaner.records()
    assert record.state is ObjectState.PENDING
    assert record.api_id == ""


def test_created_records_api_id_and_state(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    cleaner.created(record_id, "tenant-1")

    [record] = load_records(tmp_path / "object-journal.yaml")
    assert record.state is ObjectState.CREATED
    assert record.api_id == "tenant-1"


def test_rejected_clears_the_generated_api_id(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.JOB, object="create_subnet", owner="TC-1", api_id="api-1")

    cleaner.rejected(record_id)

    [record] = cleaner.records()
    assert record.state is ObjectState.REJECTED
    assert record.api_id == ""
    assert cleaner.run() == ()


def test_journal_preserves_creation_order_and_multi_writer_entries(tmp_path: Path) -> None:
    first = Cleaner(tmp_path, _RUN_ID)
    second = Cleaner(tmp_path, _RUN_ID)
    first_id = first.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    second_id = second.record(creation_path=CreationPath.API, object="VirtualNetwork", name=f"{_NAME}-vn")

    assert [record.record_id for record in load_records(tmp_path / "object-journal.yaml")] == [first_id, second_id]
    assert [record.record_id for record in first.records()] == [first_id, second_id]


def test_fsync_failure_is_a_write_failure_and_removes_the_temp_file(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    def fail(_fd: int) -> None:
        raise OSError("fsync failed")

    monkeypatch.setattr("tests.conformance.cleaner.os.fsync", fail)
    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    assert cleaner.records() == ()
    assert not (tmp_path / "object-journal.yaml.tmp").exists()


def test_lock_acquisition_error_is_a_config_error(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise OSError("lock failed")

    monkeypatch.setattr("tests.conformance.cleaner.fcntl.flock", fail)
    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)


def test_lock_does_not_change_body_exception_type(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise RuntimeError("body failed")

    monkeypatch.setattr("tests.conformance.cleaner._write", fail)
    with pytest.raises(RuntimeError):
        cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)


def test_concurrent_cleaners_merge_all_records(tmp_path: Path) -> None:
    def write(index: int) -> None:
        cleaner = Cleaner(tmp_path, _RUN_ID)
        for number in range(10):
            cleaner.record(
                creation_path=CreationPath.JOB,
                object=f"task-{index}-{number}",
                owner="TC",
                api_id=f"api-{index}-{number}",
            )

    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(write, range(4)))

    records = load_records(tmp_path / "object-journal.yaml")
    assert len(records) == 40
    assert len({record.record_id for record in records}) == 40


def test_created_write_failure_keeps_the_cleanup_capability(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    original = cleaner_module._write
    calls = {"count": 0}

    def fail_once(*args: object, **kwargs: object) -> None:
        calls["count"] += 1
        if calls["count"] == 1:
            raise ConfigError(["disk full"])
        return original(*args, **kwargs)

    monkeypatch.setattr("tests.conformance.cleaner._write", fail_once)
    deleted: list[str] = []
    with pytest.raises(ConfigError):
        cleaner.created(record_id, "tenant-1", delete=lambda: deleted.append("tenant-1"))

    assert cleaner.run() == ()
    assert deleted == ["tenant-1"]
    [record] = cleaner.records()
    assert record.state is ObjectState.DELETED
    assert record.api_id == "tenant-1"


def test_cleanup_uses_local_records_when_journal_is_unreadable(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))
    (tmp_path / "object-journal.yaml").write_text("not: [valid")

    leftovers = cleaner.run()

    assert deleted == ["api-1", "tenant-1"]
    assert leftovers == ()


def test_logging_failure_does_not_stop_cleanup(tmp_path: Path) -> None:
    class FailingOutput:
        def line(self, _text: str) -> None:
            raise OSError("results filesystem is full")

    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID, FailingOutput())  # type: ignore[arg-type]
    _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))

    assert cleaner.run() == ()
    assert deleted == ["api-1", "tenant-1"]


def test_failed_transition_write_leaves_pending(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(["disk full"])

    monkeypatch.setattr("tests.conformance.cleaner._write", fail)
    with pytest.raises(ConfigError):
        cleaner.created(record_id, "tenant-1")

    [record] = load_records(tmp_path / "object-journal.yaml")
    assert record.state is ObjectState.PENDING
    assert record.api_id == ""


def test_failed_write_rolls_back_in_memory(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(["disk full"])

    monkeypatch.setattr("tests.conformance.cleaner._write", fail)
    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    assert cleaner.records() == ()


def test_cleanup_continues_when_journal_writes_fail(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))
    _api(cleaner, object="VirtualNetwork", name=f"{_NAME}-vn", api_id="vn-1", delete=lambda: deleted.append("vn-1"))

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(["disk full"])

    monkeypatch.setattr("tests.conformance.cleaner._write", fail)
    leftovers = cleaner.run()

    assert deleted == ["vn-1", "api-1", "tenant-1"]
    assert leftovers == ()
    assert [record.state for record in cleaner.records()] == [ObjectState.CREATED] * 3


def test_duplicate_object_identity_is_rejected(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    cleaner.record(creation_path=CreationPath.JOB, object="create_subnet", owner="TC", api_id="api-1")

    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.JOB, object="create_subnet", owner="TC", api_id="api-1")

    first = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    cleaner.created(first, "tenant-1")
    second = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    with pytest.raises(ConfigError):
        cleaner.created(second, "tenant-1")


def test_run_deletes_in_reverse_registration_order(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))
    _api(cleaner, object="VirtualNetwork", name=f"{_NAME}-vn", api_id="vn-1", delete=lambda: deleted.append("vn-1"))

    leftovers = cleaner.run()

    assert leftovers == ()
    assert deleted == ["vn-1", "api-1", "tenant-1"]
    assert [record.state for record in cleaner.records()] == [ObjectState.DELETED] * 3


def test_failed_delete_is_returned_as_a_failed_object(tmp_path: Path) -> None:
    def fail() -> None:
        raise RuntimeError("backend refused the delete")

    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = _api(cleaner, delete=fail)

    [leftover] = cleaner.run()

    assert leftover.record_id == record_id
    assert leftover.object == "Tenant"
    assert leftover.state is ObjectState.FAILED
    assert cleaner.records()[0].state is ObjectState.FAILED


def test_keep_retains_api_objects_and_deletes_job_objects(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    api_id = _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))

    [leftover] = cleaner.run(keep=True)

    assert deleted == ["api-1"]
    assert leftover.record_id == api_id
    assert leftover.state is ObjectState.KEPT
    states = {record.record_id: record.state for record in cleaner.records()}
    assert states[api_id] is ObjectState.KEPT


def test_keep_false_deletes_both_creation_paths(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    _api(cleaner, api_id="tenant-1", delete=lambda: deleted.append("tenant-1"))
    _job(cleaner, api_id="api-1", delete=lambda: deleted.append("api-1"))

    assert cleaner.run(keep=False) == ()
    assert deleted == ["api-1", "tenant-1"]


def test_created_without_deleter_is_a_leftover(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    cleaner.created(record_id, "tenant-1")

    [leftover] = cleaner.run()

    assert leftover.record_id == record_id
    assert leftover.state is ObjectState.CREATED


def test_pending_without_deleter_is_a_leftover(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)

    [leftover] = cleaner.run()

    assert leftover.record_id == record_id
    assert leftover.state is ObjectState.PENDING


def test_pending_with_deleter_deleted_is_not_a_leftover(tmp_path: Path) -> None:
    deleted: list[str] = []
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(
        creation_path=CreationPath.JOB,
        object="create_subnet",
        owner="TC-1",
        api_id="api-1",
        delete=lambda: deleted.append("api-1"),
    )

    assert cleaner.run() == ()
    assert deleted == ["api-1"]
    assert cleaner.records()[0].record_id == record_id
    assert cleaner.records()[0].state is ObjectState.DELETED


def test_run_is_single_shot(tmp_path: Path) -> None:
    calls: list[str] = []

    def fail() -> None:
        calls.append("tenant-1")
        raise RuntimeError("delete failed")

    cleaner = Cleaner(tmp_path, _RUN_ID)
    _api(cleaner, delete=fail)

    first = cleaner.run()
    second = cleaner.run(keep=True)

    assert [record.record_id for record in first] == [record.record_id for record in second]
    assert calls == ["tenant-1"]


def test_output_logs_deleted_failed_and_kept_objects(tmp_path: Path) -> None:
    class RecordingOutput:
        def __init__(self) -> None:
            self.lines: list[str] = []

        def line(self, text: str) -> None:
            self.lines.append(text)

    def fail() -> None:
        raise RuntimeError("delete failed")

    output = RecordingOutput()
    cleaner = Cleaner(tmp_path, _RUN_ID, output)  # type: ignore[arg-type]
    _api(cleaner, api_id="tenant-1", delete=lambda: None)
    _job(cleaner, api_id="api-1", delete=fail)
    _api(cleaner, object="VirtualNetwork", name=f"{_NAME}-vn", api_id="vn-1", delete=lambda: None)

    cleaner.run(keep=True)

    assert "cleaner: kept VirtualNetwork/vn-1" in output.lines
    assert "cleaner: could not delete create_subnet/api-1: delete failed" in output.lines
    assert "cleaner: kept Tenant/tenant-1" in output.lines


def test_api_name_must_use_the_conformance_prefix(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.API, object="Tenant", name="free-form")


def test_job_name_must_be_empty(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.JOB, object="create_subnet", name=_NAME, api_id="api-1")


def test_delete_requires_a_known_api_id(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)

    with pytest.raises(ConfigError):
        cleaner.record(creation_path=CreationPath.JOB, object="create_subnet", delete=lambda: None)


def test_transitions_only_from_pending(tmp_path: Path) -> None:
    cleaner = Cleaner(tmp_path, _RUN_ID)
    record_id = cleaner.record(creation_path=CreationPath.API, object="Tenant", name=_NAME)
    cleaner.created(record_id, "tenant-1")

    with pytest.raises(ConfigError):
        cleaner.created(record_id, "other-uuid")
    with pytest.raises(ConfigError):
        cleaner.rejected(record_id)


def test_load_rejects_invalid_utf8_journal(tmp_path: Path) -> None:
    path = tmp_path / "object-journal.yaml"
    path.write_bytes(b"\xff\xfe\x00")

    with pytest.raises(ConfigError):
        load_records(path)


def test_refuses_to_rewrite_another_runs_journal(tmp_path: Path) -> None:
    first = Cleaner(tmp_path, "run-a")
    first.record(creation_path=CreationPath.API, object="Tenant", name=conformance_name("run-a"))
    before = (tmp_path / "object-journal.yaml").read_text()
    second = Cleaner(tmp_path, "run-b")

    with pytest.raises(ConfigError):
        second.record(creation_path=CreationPath.API, object="Tenant", name=conformance_name("run-b"))

    assert (tmp_path / "object-journal.yaml").read_text() == before


@pytest.mark.parametrize(
    "document",
    [
        [],
        {"objects": []},
        {"runId": "", "objects": []},
        {"runId": _RUN_ID, "objects": "not-a-list"},
        {"runId": _RUN_ID, "objects": [{}]},
        _document(creationPath="bogus"),
        _document(state="bogus"),
        _document(state="created"),
        _document(state="rejected", apiId="api-1"),
        _document(recordId=""),
        _document(name="free-form"),
        _document(creationPath="job", name="not-empty"),
        {"runId": _RUN_ID, "objects": [_document()["objects"][0], _document()["objects"][0]]},
    ],
)
def test_load_rejects_malformed_journal(tmp_path: Path, document: object) -> None:
    path = tmp_path / "object-journal.yaml"
    path.write_text(yaml.safe_dump(document))

    with pytest.raises(ConfigError):
        load_records(path)
