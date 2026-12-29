"""The in-process unit session must not take the suite's cluster hooks.

``tests/conformance/unit`` and ``tests/e2e/core`` are pure Python. The suite
conftest skips token minting, quota restore, the metering-route failure, and
the quarantine fetch when the invocation is only those trees. A directory that
contains them still runs the hooks.
"""

from __future__ import annotations

import ast
from pathlib import Path

from tests.e2e.core.in_process import collected_in_process_unit, in_process_unit_args, path_is_in_process_unit

_REPO = Path(__file__).resolve().parents[3]


def _session_autouse_fixtures(path: Path) -> set[str]:
    """Names of ``scope="session", autouse=True`` fixtures defined in ``path``."""
    names: set[str] = set()
    for node in ast.parse(path.read_text()).body:
        if not isinstance(node, ast.FunctionDef):
            continue
        for decorator in node.decorator_list:
            if _is_session_autouse(decorator):
                names.add(node.name)
    return names


def _is_session_autouse(decorator: ast.expr) -> bool:
    if not isinstance(decorator, ast.Call):
        return False
    func = decorator.func
    if not isinstance(func, ast.Attribute) or func.attr != "fixture":
        return False
    scope = None
    autouse = None
    for keyword in decorator.keywords:
        if not isinstance(keyword.value, ast.Constant):
            continue
        if keyword.arg == "scope":
            scope = keyword.value.value
        elif keyword.arg == "autouse":
            autouse = keyword.value.value
    return scope == "session" and autouse is True


def test_core_conftest_overrides_every_suite_session_autouse() -> None:
    """A new cluster fixture in the suite conftest has to be neutralized for this directory.

    Overriding by name is what stops pytest from building the parent fixture's
    cluster dependencies. A fixture the child does not name still runs.
    """
    parent = _session_autouse_fixtures(_REPO / "tests/e2e/conftest.py")
    child = _session_autouse_fixtures(_REPO / "tests/e2e/core/conftest.py")
    missing = parent - child
    assert parent, "the suite conftest lost its session autouse fixtures"
    assert not missing, f"tests/e2e/core/conftest.py does not override {sorted(missing)}"


def test_in_process_unit_args_accept_only_the_unit_roots(tmp_path: Path) -> None:
    root = tmp_path / "repo"
    (root / "tests/conformance/unit").mkdir(parents=True)
    (root / "tests/e2e/core").mkdir(parents=True)
    (root / "tests/e2e/vmaas").mkdir(parents=True)
    (root / "tests/conformance/tests").mkdir(parents=True)

    assert in_process_unit_args(root, root, ["tests/conformance/unit", "tests/e2e/core"])
    assert in_process_unit_args(root, root, ["tests/e2e/core/test_metering.py::test_poll"])
    assert in_process_unit_args(root, root / "tests/e2e", ["core"])
    assert in_process_unit_args(root, root / "tests/e2e/core", ["."])

    assert not in_process_unit_args(root, root, [])
    assert not in_process_unit_args(root, root, ["tests/e2e"])
    assert not in_process_unit_args(root, root, ["tests/conformance"])
    assert not in_process_unit_args(root, root, ["tests/e2e/core", "tests/e2e/vmaas/test_x.py"])
    assert not in_process_unit_args(root, root, ["--collectonly"])


def test_collected_paths_outside_the_unit_roots_keep_the_cluster_hooks(tmp_path: Path) -> None:
    root = tmp_path / "repo"
    core = root / "tests/e2e/core/test_metering.py"
    deployed = root / "tests/e2e/vmaas/sanity/test_restart.py"
    core.parent.mkdir(parents=True)
    deployed.parent.mkdir(parents=True)
    core.write_text("# test\n")
    deployed.write_text("# test\n")

    assert path_is_in_process_unit(root, core)
    assert not path_is_in_process_unit(root, deployed)
    assert not path_is_in_process_unit(tmp_path / "other", core)
    assert collected_in_process_unit(root, [core])
    assert not collected_in_process_unit(root, [core, deployed])
    assert not collected_in_process_unit(root, [])
