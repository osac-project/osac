"""Durable journals for every object a conformance run creates."""

from __future__ import annotations

import contextlib
import fcntl
import hashlib
import os
import tempfile
import uuid
from collections.abc import Iterator, Mapping
from dataclasses import dataclass, replace
from enum import StrEnum
from pathlib import Path

import yaml

from tests.conformance import yamlio
from tests.conformance.errors import ConfigError
from tests.conformance.output import conformance_name

PROFILE_JOURNAL = "profile-creates.yaml"
COMPONENT_JOURNAL = "created-api-ids.yaml"

_SCOPES = frozenset({"test-tenant", "provider"})


class LedgerState(StrEnum):
    PENDING = "pending"
    CREATED = "created"
    NOT_CREATED = "not-created"


_PROFILE_STATES = frozenset({LedgerState.PENDING, LedgerState.CREATED, LedgerState.NOT_CREATED})
_COMPONENT_STATES = frozenset({LedgerState.PENDING, LedgerState.CREATED})


@dataclass(frozen=True)
class ProfileCreate:
    operation_id: str
    test_id: str
    kind: str
    requested_name: str
    scope: str
    state: LedgerState
    api_id: str = ""


@dataclass(frozen=True)
class ComponentCreate:
    task: str
    api_id: str
    state: LedgerState


def _string(value: object, field: str, source: str) -> str:
    if not isinstance(value, str) or not value:
        raise ConfigError([f"{source} has an invalid {field}"])
    return value


def _state(value: object, source: str, allowed: frozenset[LedgerState]) -> LedgerState:
    if not isinstance(value, str):
        raise ConfigError([f"{source} has an invalid state"])
    try:
        state = LedgerState(value)
    except ValueError:
        raise ConfigError([f"{source} has an invalid state {value!r}"]) from None
    if state not in allowed:
        raise ConfigError([f"{source} does not allow state {state.value}"])
    return state


def _scope(value: object, source: str) -> str:
    scope = _string(value, "scope", source)
    if scope not in _SCOPES:
        raise ConfigError([f"{source} has an invalid scope {scope!r}"])
    return scope


def _document(path: Path, source: str) -> Mapping[str, object]:
    try:
        text = path.read_text()
    except OSError as exc:
        raise ConfigError([f"{source} cannot be read: {exc}"]) from None
    document = yamlio.loads(text, source)
    if not isinstance(document, Mapping):
        raise ConfigError([f"{source} must hold a mapping"])
    _string(document.get("runId"), "runId", source)
    return document


def _entries(document: Mapping[str, object], source: str) -> list[object]:
    creates = document.get("creates")
    if not isinstance(creates, list):
        raise ConfigError([f"{source} must hold a creates list"])
    return creates


def load_profile_creates(path: Path) -> tuple[ProfileCreate, ...]:
    """Read a profile journal and reject states that recovery could not trust."""
    source = PROFILE_JOURNAL
    document = _document(path, source)
    entries: list[ProfileCreate] = []
    seen: set[str] = set()
    for item in _entries(document, source):
        if not isinstance(item, Mapping):
            raise ConfigError([f"{source} has a create that is not a mapping"])
        operation_id = _string(item.get("operationId"), "operationId", source)
        if operation_id in seen:
            raise ConfigError([f"{source} repeats operation {operation_id}"])
        seen.add(operation_id)
        state = _state(item.get("state"), source, _PROFILE_STATES)
        api_id = item.get("apiId", "")
        if not isinstance(api_id, str):
            raise ConfigError([f"{source} has an invalid apiId for {operation_id}"])
        if state is LedgerState.CREATED and not api_id:
            raise ConfigError([f"{source} marks {operation_id} created without an apiId"])
        if state is not LedgerState.CREATED and api_id:
            raise ConfigError([f"{source} gives {operation_id} an apiId while it is {state.value}"])
        entries.append(
            ProfileCreate(
                operation_id=operation_id,
                test_id=_string(item.get("testId"), "testId", source),
                kind=_string(item.get("kind"), "kind", source),
                requested_name=_string(item.get("requestedName"), "requestedName", source),
                scope=_scope(item.get("scope"), source),
                state=state,
                api_id=api_id,
            )
        )
    return tuple(entries)


def load_component_creates(path: Path) -> tuple[ComponentCreate, ...]:
    """Read a component journal and reject states that recovery could not trust."""
    source = COMPONENT_JOURNAL
    document = _document(path, source)
    entries: list[ComponentCreate] = []
    seen: set[tuple[str, str]] = set()
    for item in _entries(document, source):
        if not isinstance(item, Mapping):
            raise ConfigError([f"{source} has a create that is not a mapping"])
        task = _string(item.get("task"), "task", source)
        api_id = _string(item.get("apiId"), "apiId", source)
        if (task, api_id) in seen:
            raise ConfigError([f"{source} repeats {task}/{api_id}"])
        seen.add((task, api_id))
        entries.append(
            ComponentCreate(task=task, api_id=api_id, state=_state(item.get("state"), source, _COMPONENT_STATES))
        )
    return tuple(entries)


def _write(path: Path, document: Mapping[str, object]) -> None:
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        temporary = path.with_name(f"{path.name}.tmp")
        temporary.write_text(yaml.safe_dump(dict(document), sort_keys=False), encoding="utf-8")
        os.replace(temporary, path)
    except OSError as exc:
        raise ConfigError([f"{path.name} cannot be written: {exc}"]) from None


def _lock_path(path: Path) -> Path:
    digest = hashlib.sha256(str(path.resolve()).encode("utf-8")).hexdigest()[:16]
    return Path(tempfile.gettempdir()) / f"osac-conformance-{digest}.lock"


@contextlib.contextmanager
def _locked(path: Path) -> Iterator[None]:
    lock = _lock_path(path)
    lock.parent.mkdir(parents=True, exist_ok=True)
    with lock.open("a") as handle:
        fcntl.flock(handle.fileno(), fcntl.LOCK_EX)
        try:
            yield
        finally:
            fcntl.flock(handle.fileno(), fcntl.LOCK_UN)


class Ledger:
    """The run's create journals, written before each create is dispatched.

    Multiple processes may record through separate instances: every write
    reloads the journal under an exclusive lock and merges before replacing it.
    """

    def __init__(self, results_dir: Path, run_id: str) -> None:
        if not run_id:
            raise ConfigError(["the run ID must not be empty"])
        self.results_dir = results_dir
        self.run_id = run_id
        self._profiles: list[ProfileCreate] = []
        self._components: list[ComponentCreate] = []

    @property
    def profile_path(self) -> Path:
        return self.results_dir / PROFILE_JOURNAL

    @property
    def component_path(self) -> Path:
        return self.results_dir / COMPONENT_JOURNAL

    def record_profile_pending(
        self, *, kind: str, name: str, test_id: str = "run-setup", scope: str = "test-tenant"
    ) -> str:
        source = "a profile create"
        requested_name = _string(name, "requestedName", source)
        prefix = conformance_name(self.run_id)
        if requested_name != prefix and not requested_name.startswith(f"{prefix}-"):
            raise ConfigError([f"{source} must be named {prefix} or start with {prefix}-"])
        entry = ProfileCreate(
            operation_id=f"op-{uuid.uuid4().hex[:8]}",
            test_id=_string(test_id, "testId", source),
            kind=_string(kind, "kind", source),
            requested_name=requested_name,
            scope=_scope(scope, source),
            state=LedgerState.PENDING,
        )
        with _locked(self.profile_path):
            entries = list(self._read_profiles())
            entries.append(entry)
            self._write_profiles(entries)
            self._profiles = entries
        return entry.operation_id

    def mark_profile_created(self, operation_id: str, api_id: str) -> None:
        self._replace_profile(operation_id, LedgerState.CREATED, _string(api_id, "apiId", "a profile create"))

    def mark_profile_not_created(self, operation_id: str) -> None:
        self._replace_profile(operation_id, LedgerState.NOT_CREATED, "")

    def record_component_pending(self, *, task: str, api_id: str) -> None:
        source = "a component create"
        entry = ComponentCreate(
            task=_string(task, "task", source), api_id=_string(api_id, "apiId", source), state=LedgerState.PENDING
        )
        with _locked(self.component_path):
            entries = list(self._read_components())
            if any(existing.task == entry.task and existing.api_id == entry.api_id for existing in entries):
                raise ConfigError([f"component journal already holds {entry.task}/{entry.api_id}"])
            entries.append(entry)
            self._write_components(entries)
            self._components = entries

    def mark_component_created(self, *, task: str, api_id: str) -> None:
        with _locked(self.component_path):
            entries = list(self._read_components())
            for index, entry in enumerate(entries):
                if entry.task == task and entry.api_id == api_id:
                    if entry.state is not LedgerState.PENDING:
                        raise ConfigError([f"component journal entry {task}/{api_id} is already {entry.state.value}"])
                    entries[index] = replace(entry, state=LedgerState.CREATED)
                    self._write_components(entries)
                    self._components = entries
                    return
            raise ConfigError([f"component journal has no entry {task}/{api_id}"])

    def profile_creates(self) -> tuple[ProfileCreate, ...]:
        return self._read_profiles() if self.profile_path.exists() else tuple(self._profiles)

    def component_creates(self) -> tuple[ComponentCreate, ...]:
        return self._read_components() if self.component_path.exists() else tuple(self._components)

    def pending_leftovers(self) -> tuple[str, ...]:
        return tuple(
            f"pending-profile-create/{entry.operation_id}"
            for entry in self.profile_creates()
            if entry.state is LedgerState.PENDING
        )

    def _read_profiles(self) -> tuple[ProfileCreate, ...]:
        return load_profile_creates(self.profile_path) if self.profile_path.exists() else ()

    def _read_components(self) -> tuple[ComponentCreate, ...]:
        return load_component_creates(self.component_path) if self.component_path.exists() else ()

    def _replace_profile(self, operation_id: str, state: LedgerState, api_id: str) -> None:
        with _locked(self.profile_path):
            entries = list(self._read_profiles())
            for index, entry in enumerate(entries):
                if entry.operation_id == operation_id:
                    if entry.state is not LedgerState.PENDING:
                        raise ConfigError([f"profile journal entry {operation_id} is already {entry.state.value}"])
                    entries[index] = replace(entry, state=state, api_id=api_id)
                    self._write_profiles(entries)
                    self._profiles = entries
                    return
            raise ConfigError([f"profile journal has no operation {operation_id}"])

    def _write_profiles(self, entries: list[ProfileCreate]) -> None:
        _write(
            self.profile_path,
            {
                "runId": self.run_id,
                "creates": [
                    {
                        "operationId": entry.operation_id,
                        "testId": entry.test_id,
                        "kind": entry.kind,
                        "requestedName": entry.requested_name,
                        "scope": entry.scope,
                        "state": entry.state.value,
                        "apiId": entry.api_id,
                    }
                    for entry in entries
                ],
            },
        )

    def _write_components(self, entries: list[ComponentCreate]) -> None:
        _write(
            self.component_path,
            {
                "runId": self.run_id,
                "creates": [
                    {"task": entry.task, "apiId": entry.api_id, "state": entry.state.value} for entry in entries
                ],
            },
        )
