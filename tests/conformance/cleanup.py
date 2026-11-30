"""Best-effort deletion of everything a conformance run created."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from typing import TYPE_CHECKING

from tests.conformance.errors import ConfigError
from tests.conformance.ledger import LedgerState

if TYPE_CHECKING:
    from tests.conformance.ledger import Ledger
    from tests.conformance.output import OutputSink

Delete = Callable[[], None]


@dataclass(frozen=True)
class _Item:
    ref: str
    delete: Delete
    keepable: bool


class Cleanup:
    """Delete registered objects in reverse creation order, continuing on failure.

    Run it once per cleanup pass: the second call returns the first result.
    """

    def __init__(self, ledger: Ledger, output: OutputSink | None = None) -> None:
        self._ledger = ledger
        self._output = output
        self._items: list[_Item] = []
        self._leftovers: tuple[str, ...] | None = None

    def add_osac(self, *, kind: str, api_id: str, delete: Delete) -> None:
        self._items.append(_Item(_ref(kind, api_id, "kind"), delete, True))

    def add_component(self, *, task: str, api_id: str, delete: Delete) -> None:
        self._items.append(_Item(_ref(task, api_id, "task"), delete, False))

    def run(self, *, keep_osac: bool = False) -> tuple[str, ...]:
        if self._leftovers is not None:
            return self._leftovers
        registered = {item.ref for item in self._items}
        leftovers = list(self._ledger.pending_leftovers())
        for entry in self._ledger.profile_creates():
            ref = f"{entry.kind}/{entry.api_id}"
            if entry.state is LedgerState.CREATED and ref not in registered and ref not in leftovers:
                leftovers.append(ref)
        for entry in self._ledger.component_creates():
            ref = f"{entry.task}/{entry.api_id}"
            unresolved = entry.state is LedgerState.PENDING or (
                entry.state is LedgerState.CREATED and ref not in registered
            )
            if unresolved and ref not in leftovers:
                leftovers.append(ref)
        for item in reversed(self._items):
            if item.keepable and keep_osac:
                self._log(f"cleanup: kept {item.ref}")
                if item.ref not in leftovers:
                    leftovers.append(item.ref)
                continue
            try:
                item.delete()
            except Exception as exc:
                self._log(f"cleanup: could not delete {item.ref}: {exc}")
                if item.ref not in leftovers:
                    leftovers.append(item.ref)
            else:
                self._log(f"cleanup: deleted {item.ref}")
        self._leftovers = tuple(leftovers)
        return self._leftovers

    def _log(self, text: str) -> None:
        if self._output is not None:
            self._output.line(text)


def _ref(name: str, api_id: str, field: str) -> str:
    if not name or not api_id:
        raise ConfigError([f"cleanup needs a non-empty {field} and apiId"])
    return f"{name}/{api_id}"
