"""Versioned contract between the OSAC E2E lab backends and this repository.

Runtime code in this package imports only the Python standard library.
"""

from __future__ import annotations

from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
CONTRACT_VERSION = int((Path(__file__).resolve().parent / "CONTRACT_VERSION").read_text().strip())
