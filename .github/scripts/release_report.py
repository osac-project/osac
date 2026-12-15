"""Build a release-candidate evidence report from workflow results.

The report is advisory. It never approves a release; later tasks turn
workflow results into release-report.json and a Jira-ready comment.
"""

from __future__ import annotations

import json
import re
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
RC_KEYS = ("id", "version", "sha", "required_suites")
SHA_PATTERN = re.compile(r"[0-9a-f]{40}")


class ReportError(Exception):
    """An input problem the caller must fix."""


def load_rc(path: Path) -> dict[str, Any]:
    """Read and validate a release candidate descriptor.

    Unknown keys are preserved so later tasks can extend the descriptor
    without changing this loader.
    """
    try:
        data = json.loads(path.read_text())
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ReportError(f"cannot read release candidate {path}: {error}") from error
    if not isinstance(data, dict):
        raise ReportError("release candidate must be a JSON object")
    for key in RC_KEYS:
        if key not in data:
            raise ReportError(f"release candidate is missing {key}")
    for key in ("id", "version", "sha"):
        if not isinstance(data[key], str) or not data[key]:
            raise ReportError(f"release candidate {key} must be a non-empty string")
    if not SHA_PATTERN.fullmatch(data["sha"]):
        raise ReportError("release candidate sha must be a 40-character hex commit")
    suites = data["required_suites"]
    if (
        not isinstance(suites, list)
        or not suites
        or not all(isinstance(name, str) and name for name in suites)
    ):
        raise ReportError("required_suites must be a non-empty list of names")
    return data
