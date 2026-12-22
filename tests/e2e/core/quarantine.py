"""Quarantined E2E tests: listed in the quarantine list of osac-test-infra, run as expected failures.

A test of suite `e2e` in the list still runs, but its failure shows as xfailed and does not fail the run; when it passes
it shows as xpassed. An error in one of its fixtures (set-up or tear-down) is ignored as well: pytest turns a failure of
any phase of an xfail test into xfailed. The list is quarantine/quarantine.yml of osac-test-infra, fetched from its main
branch when the tests start; its rules are described there. OSAC_QUARANTINE=off turns this off (flake detection uses it so
it still sees the failures). The parsing is shared with the gate that does the same for the Go suites,
.github/scripts/quarantine_gate.py. A run that has only a copy of tests/ (the workflows of osac-test-infra overlay
tests/ onto their own checkout) must bring that script along: without it nothing can be quarantined, and the warnings
summary of pytest says so.
"""

from __future__ import annotations

import importlib.util
import os
import sys
import warnings
from pathlib import Path
from types import ModuleType

import pytest

ROOT = Path(__file__).resolve().parents[3]
GATE = ROOT / ".github" / "scripts" / "quarantine_gate.py"
SUITE = "e2e"


def _gate() -> ModuleType:
    name = "osac_quarantine_gate"
    if name in sys.modules:
        return sys.modules[name]
    spec = importlib.util.spec_from_file_location(name, GATE)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    # dataclasses resolve their module through sys.modules, so register it before executing.
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def enabled() -> bool:
    return os.environ.get("OSAC_QUARANTINE", "on").lower() != "off"


def apply(items: list[pytest.Item], source: str | os.PathLike[str] | None = None) -> list[pytest.Item]:
    """Mark the quarantined items as non-strict expected failures; returns the items marked.

    A list that cannot be fetched or does not validate quarantines nothing and says so in the warnings summary: the
    tests then block as they do without a list, and a broken list never stops the whole E2E run."""
    if not enabled():
        return []
    if not GATE.exists():
        # A copy of the tests without the CI files: nothing can be quarantined. Said, because a failure that the list
        # excuses then fails the run, and without this line nothing in the log says why.
        warnings.warn(
            f"quarantine is on but {GATE.name} is missing: no test is quarantined (the copy of the "
            "tests came without the CI files)",
            stacklevel=2,
        )
        return []
    gate = _gate()
    try:
        entries = [entry for entry in gate.load_entries(source) if entry.suite == SUITE]
    except Exception as error:  # noqa: BLE001 (whatever is wrong with the list must not stop the E2E run)
        warnings.warn(f"quarantine list not applied, no test is quarantined: {error}", stacklevel=2)
        return []
    marked: list[pytest.Item] = []
    for item in items:
        entry = next((e for e in entries if e.matches([item.nodeid])), None)
        if entry is None:
            continue
        item.add_marker(pytest.mark.xfail(reason=f"quarantined {entry.ticket} ({entry.owner})", strict=False))
        marked.append(item)
    return marked
