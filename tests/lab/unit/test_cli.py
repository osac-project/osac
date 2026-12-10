from __future__ import annotations

import subprocess
import sys

import pytest

from tests.lab import CONTRACT_VERSION, REPO_ROOT
from tests.lab.__main__ import main


def test_contract_version_file_matches_constant():
    assert (REPO_ROOT / "tests/lab/CONTRACT_VERSION").read_text() == "1\n"
    assert CONTRACT_VERSION == 1


def test_contract_version_command(capsys: pytest.CaptureFixture[str]):
    assert main(["contract-version"]) == 0
    assert capsys.readouterr().out == "1\n"


def test_unknown_command_exits_2():
    with pytest.raises(SystemExit) as exc:
        main(["no-such-command"])
    assert exc.value.code == 2


def test_runs_as_module_without_uv():
    out = subprocess.run(
        [sys.executable, "-m", "tests.lab", "contract-version"],
        cwd=REPO_ROOT,
        capture_output=True,
        text=True,
        check=True,
    )
    assert out.stdout == "1\n"
