"""Which pytest invocations are the in-process unit session.

``tests/conformance/unit`` and ``tests/e2e/core`` run without a cluster: scripted
responses, no install. The suite conftest's session and collection hooks mint an
admin token, restore quota defaults, expose the metering route, and fetch the
quarantine list. They skip a session whose paths are only these roots.

A path that merely contains one of the roots (``tests/e2e``, ``tests/conformance``)
is a deployed run and stays on those hooks. An empty argument list is too: pytest
then collects testpaths or the working directory.
"""

from __future__ import annotations

from pathlib import Path

# The python-unit job runs exactly these two trees.
IN_PROCESS_UNIT_ROOTS = (Path("tests/conformance/unit"), Path("tests/e2e/core"))


def path_is_in_process_unit(root: Path, path: Path) -> bool:
    """True when ``path`` is an in-process unit root or a file inside one."""
    try:
        relative = path.resolve().relative_to(root.resolve())
    except (ValueError, OSError):
        return False
    return any(relative == prefix or prefix in relative.parents for prefix in IN_PROCESS_UNIT_ROOTS)


def in_process_unit_args(root: Path, invocation: Path, args: list[str]) -> bool:
    """True when every pytest path argument is an in-process unit root.

    Session hooks run before collection, so they can only see the arguments.
    A node id keeps the file before ``::``. An option or an empty list is not
    this session.
    """
    if not args:
        return False
    for arg in args:
        raw = str(arg).split("::", 1)[0].replace("\\", "/").strip()
        if not raw or raw.startswith("-"):
            return False
        candidate = Path(raw)
        if not candidate.is_absolute():
            candidate = invocation / candidate
        if not path_is_in_process_unit(root, candidate):
            return False
    return True


def collected_in_process_unit(root: Path, paths: list[Path]) -> bool:
    """True when every collected test file is an in-process unit test.

    Collection hooks see the files pytest actually gathered. An empty
    collection is not this session.
    """
    return bool(paths) and all(path_is_in_process_unit(root, path) for path in paths)
