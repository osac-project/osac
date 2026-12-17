"""The run's object journal and the cleanup pass."""

from __future__ import annotations

import contextlib
import fcntl
import hashlib
import os
import tempfile
import uuid
from collections.abc import Callable, Iterator, Mapping
from dataclasses import replace
from pathlib import Path
from typing import TYPE_CHECKING

import yaml

from tests.conformance import yamlio
from tests.conformance.errors import ConfigError
from tests.conformance.model import CreationPath, ObjectRecord, ObjectState, record_document
from tests.conformance.output import conformance_name

if TYPE_CHECKING:
    from tests.conformance.output import OutputSink

JOURNAL = "object-journal.yaml"

# A delete callable must treat an already-absent object as success.
Delete = Callable[[], None]

_LEFTOVER_STATES = frozenset({ObjectState.PENDING, ObjectState.CREATED, ObjectState.KEPT, ObjectState.FAILED})


def _string(value: object, field: str, source: str) -> str:
    if not isinstance(value, str) or not value:
        raise ConfigError([f"{source} has an invalid {field}"])
    return value


def _state(value: object, source: str) -> ObjectState:
    if not isinstance(value, str):
        raise ConfigError([f"{source} has an invalid state"])
    try:
        return ObjectState(value)
    except ValueError:
        raise ConfigError([f"{source} has an invalid state {value!r}"]) from None


def _creation_path(value: object, source: str) -> CreationPath:
    if not isinstance(value, str):
        raise ConfigError([f"{source} has an invalid creationPath"])
    try:
        return CreationPath(value)
    except ValueError:
        raise ConfigError([f"{source} has an invalid creationPath {value!r}"]) from None


def _name(value: object, creation_path: CreationPath, run_id: str, source: str) -> str:
    if not isinstance(value, str):
        raise ConfigError([f"{source} has an invalid name"])
    if creation_path is CreationPath.E2E:
        return _string(value, "name", source)
    if creation_path is CreationPath.JOB:
        if value:
            raise ConfigError([f"{source} must have an empty name for a job"])
        return value
    prefix = conformance_name(run_id)
    if value != prefix and not value.startswith(f"{prefix}-"):
        raise ConfigError([f"{source} must be named {prefix} or start with {prefix}-"])
    return value


def _validate_address(record: ObjectRecord, run_id: str, source: str) -> None:
    if record.state in {ObjectState.CREATED, ObjectState.DELETED, ObjectState.KEPT, ObjectState.FAILED}:
        if not record.api_id:
            raise ConfigError([f"{source} marks {record.record_id} {record.state.value} without an apiId"])
    elif record.state is ObjectState.REJECTED and record.api_id:
        raise ConfigError([f"{source} gives {record.record_id} an apiId while it is rejected"])
    _name(record.name, record.creation_path, run_id, source)


def _read_document(path: Path, source: str) -> Mapping[str, object]:
    try:
        text = path.read_text()
    except OSError as exc:
        raise ConfigError([f"{source} cannot be read: {exc}"]) from None
    except UnicodeDecodeError as exc:
        raise ConfigError([f"{source} is not valid UTF-8: {exc}"]) from None
    document = yamlio.loads(text, source)
    if not isinstance(document, Mapping):
        raise ConfigError([f"{source} must hold a mapping"])
    return document


def load_records(path: Path) -> tuple[ObjectRecord, ...]:
    """Read the object journal and reject states that recovery could not trust."""
    source = JOURNAL
    document = _read_document(path, source)
    run_id = _string(document.get("runId"), "runId", source)
    objects = document.get("objects")
    if not isinstance(objects, list):
        raise ConfigError([f"{source} must hold an objects list"])
    records: list[ObjectRecord] = []
    seen: set[str] = set()
    for item in objects:
        if not isinstance(item, Mapping):
            raise ConfigError([f"{source} has an object that is not a mapping"])
        record_id = _string(item.get("recordId"), "recordId", source)
        if record_id in seen:
            raise ConfigError([f"{source} repeats record {record_id}"])
        seen.add(record_id)
        api_id = item.get("apiId", "")
        if not isinstance(api_id, str):
            raise ConfigError([f"{source} has an invalid apiId for {record_id}"])
        record = ObjectRecord(
            record_id=record_id,
            creation_path=_creation_path(item.get("creationPath"), source),
            object=_string(item.get("object"), "object", source),
            name=item.get("name", ""),
            owner=_string(item.get("owner"), "owner", source),
            state=_state(item.get("state"), source),
            api_id=api_id,
        )
        _validate_address(record, run_id, source)
        records.append(record)
    return tuple(records)


def _document(run_id: str, records: list[ObjectRecord]) -> dict[str, object]:
    return {"runId": run_id, "objects": [record_document(record) for record in records]}


def _journal_run_id(path: Path) -> str:
    source = path.name
    document = _read_document(path, source)
    return _string(document.get("runId"), "runId", source)


def _write(path: Path, document: Mapping[str, object]) -> None:
    temporary = path.with_name(f"{path.name}.tmp")
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with temporary.open("w", encoding="utf-8") as stream:
            stream.write(yaml.safe_dump(dict(document), sort_keys=False))
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0))
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    except OSError as exc:
        with contextlib.suppress(OSError):
            temporary.unlink()
        raise ConfigError([f"{path.name} cannot be written: {exc}"]) from None


def _lock_path(path: Path) -> Path:
    digest = hashlib.sha256(str(path.resolve()).encode("utf-8")).hexdigest()[:16]
    return Path(tempfile.gettempdir()) / f"osac-conformance-{digest}.lock"


@contextlib.contextmanager
def _locked(path: Path) -> Iterator[None]:
    lock = _lock_path(path)
    try:
        lock.parent.mkdir(parents=True, exist_ok=True)
        handle = lock.open("a")
    except OSError as exc:
        raise ConfigError([f"{lock.name} cannot be opened: {exc}"]) from None
    with handle:
        try:
            fcntl.flock(handle.fileno(), fcntl.LOCK_EX)
        except OSError as exc:
            raise ConfigError([f"{lock.name} cannot be locked: {exc}"]) from None
        try:
            yield
        finally:
            fcntl.flock(handle.fileno(), fcntl.LOCK_UN)


class Cleaner:
    """Own the run's object journal and delete what it recorded.

    Multiple processes may record through separate instances: every write takes
    an exclusive lock, reloads the journal, merges and replaces it. Run the
    cleanup pass once; the second call returns the first result.
    """

    def __init__(self, results_dir: Path, run_id: str, output: OutputSink | None = None) -> None:
        if not run_id:
            raise ConfigError(["the run ID must not be empty"])
        self.results_dir = results_dir
        self.run_id = run_id
        self._output = output
        self._records: list[ObjectRecord] = []
        self._deletes: dict[str, Delete] = {}
        self._leftovers: tuple[ObjectRecord, ...] | None = None

    @property
    def journal_path(self) -> Path:
        return self.results_dir / JOURNAL

    def record(
        self,
        *,
        creation_path: CreationPath,
        object: str,
        name: str = "",
        owner: str = "run-setup",
        api_id: str = "",
        delete: Delete | None = None,
    ) -> str:
        source = "an object record"
        if not isinstance(creation_path, CreationPath):
            raise ConfigError([f"{source} has an invalid creationPath"])
        if not isinstance(object, str) or not object:
            raise ConfigError([f"{source} has an invalid object"])
        if not isinstance(owner, str) or not owner:
            raise ConfigError([f"{source} has an invalid owner"])
        if not isinstance(api_id, str):
            raise ConfigError([f"{source} has an invalid apiId"])
        if delete is not None and not callable(delete):
            raise ConfigError([f"{source} has an invalid delete"])
        if delete is not None and not api_id:
            raise ConfigError([f"{source} needs an apiId before it can register a delete"])
        record = ObjectRecord(
            record_id=f"op-{uuid.uuid4().hex[:8]}",
            creation_path=creation_path,
            object=object,
            name=_name(name, creation_path, self.run_id, source),
            owner=owner,
            state=ObjectState.PENDING,
            api_id=api_id,
        )

        def append(records: list[ObjectRecord]) -> None:
            if api_id and any(
                existing.creation_path is creation_path and existing.object == object and existing.api_id == api_id
                for existing in records
            ):
                raise ConfigError([f"object journal already holds {object}/{api_id}"])
            records.append(record)

        self._mutate(append)
        if delete is not None:
            self._deletes[record.record_id] = delete
        return record.record_id

    def created(self, record_id: str, api_id: str | None = None, *, delete: Delete | None = None) -> None:
        existing = self._find(record_id)
        new_api_id = api_id or existing.api_id
        if not isinstance(new_api_id, str) or not new_api_id:
            raise ConfigError([f"object {record_id} needs an apiId to be created"])
        if delete is not None and not callable(delete):
            raise ConfigError([f"object {record_id} has an invalid delete"])
        if existing.state is not ObjectState.PENDING:
            raise ConfigError([f"object journal entry {record_id} is already {existing.state.value}"])
        # Keep the cleanup capability and known address even if the journal write
        # below fails.
        cached = {record.record_id: record for record in self._records}
        cached[record_id] = replace(existing, state=ObjectState.CREATED, api_id=new_api_id)
        self._records = list(cached.values())
        if delete is not None:
            self._deletes[record_id] = delete

        def mutate(records: list[ObjectRecord]) -> None:
            index = self._index(records, record_id)
            current = records[index]
            if current.state is not ObjectState.PENDING:
                raise ConfigError([f"object journal entry {record_id} is already {current.state.value}"])
            for other in records:
                if (
                    other.record_id != record_id
                    and other.creation_path is current.creation_path
                    and other.object == current.object
                    and other.api_id == new_api_id
                ):
                    raise ConfigError([f"object journal already holds {current.object}/{new_api_id}"])
            records[index] = replace(current, state=ObjectState.CREATED, api_id=new_api_id)

        self._mutate(mutate)

    def rejected(self, record_id: str) -> None:
        def mutate(records: list[ObjectRecord]) -> None:
            index = self._index(records, record_id)
            current = records[index]
            if current.state is not ObjectState.PENDING:
                raise ConfigError([f"object journal entry {record_id} is already {current.state.value}"])
            records[index] = replace(current, state=ObjectState.REJECTED, api_id="")

        self._mutate(mutate)
        self._deletes.pop(record_id, None)

    def records(self) -> tuple[ObjectRecord, ...]:
        return self._read() if self.journal_path.exists() else tuple(self._records)

    def finish_e2e(self, object: str, api_id: str, state: ObjectState) -> None:
        """Update only the child's confirmed object, after teardown or explicit keep."""
        if state not in {ObjectState.DELETED, ObjectState.FAILED, ObjectState.KEPT}:
            raise ValueError(f"invalid E2E teardown state: {state}")

        def finish(records: list[ObjectRecord]) -> None:
            for index, record in enumerate(records):
                if (
                    record.creation_path is CreationPath.E2E
                    and record.object == object
                    and record.api_id == api_id
                    and record.state in {ObjectState.CREATED, ObjectState.FAILED, ObjectState.KEPT}
                ):
                    records[index] = replace(record, state=state)
                    break

        self._mutate(finish)

    def run(self, *, keep: bool = False) -> tuple[ObjectRecord, ...]:
        if self._leftovers is not None:
            return self._leftovers
        deleted: set[str] = set()
        for record in reversed(self._records_for_cleanup()):
            if record.state not in {ObjectState.PENDING, ObjectState.CREATED}:
                continue
            delete = self._deletes.get(record.record_id)
            if keep and record.creation_path is CreationPath.API and delete is not None:
                self._log(f"cleaner: kept {record.object}/{record.api_id}")
                self._record_state(record, ObjectState.KEPT)
                continue
            if delete is None:
                continue
            try:
                delete()
            except Exception as exc:
                self._log(f"cleaner: could not delete {record.object}/{record.api_id}: {exc}")
                self._record_state(record, ObjectState.FAILED)
            else:
                deleted.add(record.record_id)
                self._log(f"cleaner: deleted {record.object}/{record.api_id}")
                self._record_state(record, ObjectState.DELETED)
        self._leftovers = tuple(
            record
            for record in self._records_for_cleanup()
            if record.state in _LEFTOVER_STATES and record.record_id not in deleted
        )
        return self._leftovers

    def _records_for_cleanup(self) -> tuple[ObjectRecord, ...]:
        try:
            records = self.records()
        except ConfigError as exc:
            self._log(f"cleaner: could not read journal, using local records: {exc}")
            return tuple(self._records)
        local = {record.record_id: record for record in self._records}
        return tuple(
            local[record.record_id]
            if record.record_id in local and local[record.record_id].api_id and not record.api_id
            else record
            for record in records
        )

    def _find(self, record_id: str) -> ObjectRecord:
        records = self._read()
        return records[self._index(list(records), record_id)]

    def _index(self, records: list[ObjectRecord], record_id: str) -> int:
        for index, record in enumerate(records):
            if record.record_id == record_id:
                return index
        raise ConfigError([f"object journal has no record {record_id}"])

    def _read(self) -> tuple[ObjectRecord, ...]:
        if not self.journal_path.exists():
            return tuple(self._records)
        existing_run = _journal_run_id(self.journal_path)
        if existing_run != self.run_id:
            raise ConfigError([f"{self.journal_path.name} belongs to run {existing_run}, not {self.run_id}"])
        return load_records(self.journal_path)

    def _mutate(self, mutate: Callable[[list[ObjectRecord]], None]) -> None:
        with _locked(self.journal_path):
            records = list(self._read())
            mutate(records)
            _write(self.journal_path, _document(self.run_id, records))
            self._records = records

    def _record_state(self, record: ObjectRecord, state: ObjectState) -> None:
        try:
            self._set_state(record.record_id, state, record.api_id)
        except ConfigError as exc:
            self._log(f"cleaner: could not record {state.value} for {record.object}/{record.api_id}: {exc}")

    def _set_state(self, record_id: str, state: ObjectState, api_id: str) -> None:
        def mutate(records: list[ObjectRecord]) -> None:
            index = self._index(records, record_id)
            records[index] = replace(records[index], state=state, api_id=api_id or records[index].api_id)

        self._mutate(mutate)

    def _log(self, text: str) -> None:
        if self._output is not None:
            with contextlib.suppress(OSError):
                self._output.line(text)
