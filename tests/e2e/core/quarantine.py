"""Quarantined E2E tests: listed in .github/quarantine.yml, run as expected failures.

A test of suite `e2e` in the list still runs, but its failure shows as xfailed and does not fail the run; when it passes
it shows as xpassed. The list and its rules are described in .github/quarantine.yml. OSAC_QUARANTINE=off turns this off
(flake detection uses it so it still sees the failures). The parsing is shared with the gate that does the same for the
Go suites, .github/scripts/quarantine_gate.py.
"""

from __future__ import annotations

import importlib.util
import os
import sys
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


def apply(items: list[pytest.Item], list_path: Path | None = None) -> list[pytest.Item]:
    """Mark the quarantined items as non-strict expected failures; returns the items marked.

    A list that cannot be read stops the run: a silent no-op would let a broken edit hide that nothing is quarantined."""
    if not enabled():
        return []
    gate = _gate()
    path = list_path or gate.DEFAULT_LIST
    if not path.exists():
        # A checkout without the CI files (the tests run from a copy): nothing is quarantined.
        return []
    entries = [entry for entry in gate.load_entries(path) if entry.suite == SUITE]
    marked: list[pytest.Item] = []
    for item in items:
        entry = next((e for e in entries if e.matches([item.nodeid])), None)
        if entry is None:
            continue
        item.add_marker(pytest.mark.xfail(reason=f"quarantined {entry.ticket} ({entry.owner})", strict=False))
        marked.append(item)
    return marked
