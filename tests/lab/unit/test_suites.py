from __future__ import annotations

from pathlib import Path

import pytest

from tests.lab import REPO_ROOT
from tests.lab.__main__ import main
from tests.lab.suites import SUITES, PytestRun, Suite, pytest_argvs, run_suite


@pytest.mark.parametrize("name", sorted(SUITES))
def test_every_suite_path_exists(name: str):
    for run in SUITES[name].runs:
        for path in run.paths:
            assert (REPO_ROOT / path).exists(), path


def test_vmaas_argv(tmp_path: Path):
    assert pytest_argvs(SUITES["vmaas"], tmp_path, None) == [
        [
            "tests/e2e/networking/vmaas/test_vmaas_networking.py",
            "-x",
            "-n",
            "0",
            "-v",
            "--tb=short",
            f"--junitxml={tmp_path}/vmaas-networking.xml",
        ]
    ]


def test_vmaas_rejects_filter(tmp_path: Path):
    with pytest.raises(ValueError):
        pytest_argvs(SUITES["vmaas"], tmp_path, "test_00")


def test_full_wraps_user_filter(tmp_path: Path):
    argv = pytest_argvs(SUITES["full"], tmp_path, "a or b")[0]
    expr = argv[argv.index("-k") + 1]
    assert expr.startswith("(a or b) and not test_cluster_provisioning_chain_by_name")


def test_full_without_filter_uses_base(tmp_path: Path):
    argv = pytest_argvs(SUITES["full"], tmp_path, None)[0]
    assert argv[argv.index("-k") + 1] == SUITES["full"].base_filter


def test_caas_filter_passthrough(tmp_path: Path):
    argv = pytest_argvs(SUITES["caas"], tmp_path, "lifecycle")[0]
    assert argv[argv.index("-k") + 1] == "lifecycle"


def test_run_suite_runs_all_and_keeps_first_failure(tmp_path: Path):
    suite = Suite(runs=(PytestRun("a", ("p",), ()), PytestRun("b", ("q",), ())))
    calls: list[list[str]] = []
    assert run_suite(suite, tmp_path / "r", None, lambda argv: calls.append(argv) or (3 if len(calls) == 1 else 5)) == 3
    assert len(calls) == 2 and (tmp_path / "r").is_dir()


def test_required_env_command(capsys: pytest.CaptureFixture[str]):
    assert main(["required-env", "vmaas"]) == 0
    assert capsys.readouterr().out == "KUBECONFIG OSAC_NAMESPACE OSAC_VM_KUBECONFIG\n"


def test_required_env_empty(capsys: pytest.CaptureFixture[str]):
    assert main(["required-env", "caas"]) == 0
    assert capsys.readouterr().out == "\n"


def test_unknown_suite_exits_2():
    assert main(["required-env", "nope"]) == 2
    assert main(["run-tests", "nope", "--reports", "/tmp/x"]) == 2


def test_run_tests_vmaas_filter_exits_2(capsys: pytest.CaptureFixture[str], tmp_path: Path):
    assert main(["run-tests", "vmaas", "--reports", str(tmp_path), "--filter", "x"]) == 2
    assert "must not slice it" in capsys.readouterr().err


def test_required_env_empty_suite_name(capsys: pytest.CaptureFixture[str]):
    assert main(["required-env", "maas"]) == 0
    assert capsys.readouterr().out == "\n"


def test_run_tests_suite_without_runs_exits_2(capsys: pytest.CaptureFixture[str], tmp_path: Path):
    reports = tmp_path / "r"
    assert main(["run-tests", "maas_networking", "--reports", str(reports)]) == 2
    assert "has no tests in this osac checkout" in capsys.readouterr().err
    assert not reports.exists()
