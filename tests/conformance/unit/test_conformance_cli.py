"""Contract tests for the conformance CLI parser and early exits."""

from __future__ import annotations

from pathlib import Path

import pytest
import yaml

from tests.conformance import cli
from tests.conformance.catalog import Catalog, ProfileDefinition
from tests.conformance.cli import Runtime, _parser, main
from tests.conformance.errors import ConfigError
from tests.conformance.image import ImageReleaseConflict
from tests.conformance.model import Classification, Selector, TestIdentity
from tests.conformance.output import OutputSink
from tests.conformance.redact import Redactor
from tests.conformance.testing import make_config


def test_unknown_command_exits_2(capsys: pytest.CaptureFixture[str]) -> None:
    assert main(["frobnicate"]) == 2
    assert "frobnicate" in capsys.readouterr().err


def test_unknown_flag_exits_2(capsys: pytest.CaptureFixture[str]) -> None:
    assert main(["run", "--frobnicate"]) == 2
    assert "--frobnicate" in capsys.readouterr().err


def test_missing_config_exits_2_without_a_report(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    results = tmp_path / "results"

    assert main(["list", "--config", str(tmp_path / "missing.yaml"), "--results", str(results)]) == 2

    assert "missing.yaml" in capsys.readouterr().err
    assert not results.exists()


def test_config_errors_are_redacted(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    fake_value = "redaction-marker-d"
    fake_host = "api.internal.test"
    token = tmp_path / "token"
    token.write_text(fake_value)
    config = tmp_path / "conformance.yaml"
    config.write_text(
        yaml.safe_dump(
            {
                "osacRelease": "1.4.0",
                "target": {
                    "kubeconfig": str(tmp_path / "hub"),
                    "apiURL": f"https://{fake_host}",
                    "tokenFile": str(token),
                },
            },
            sort_keys=False,
        )
    )

    def fail(_args: object) -> None:
        raise ConfigError([f"target read failed: {fake_host} rejected {fake_value}"])

    monkeypatch.setattr(cli, "_build_runtime", fail)

    assert main(["list", "--config", str(config)]) == 2

    err = capsys.readouterr().err
    assert fake_value not in err
    assert fake_host not in err
    assert "<redacted>" in err


def test_default_collection_root_covers_the_shipped_tests() -> None:
    args = _parser().parse_args(["list"])

    assert args.tree == "tests"


@pytest.mark.parametrize("command", ["list", "run"])
def test_skip_release_check_is_available_on_both_commands(command: str) -> None:
    args = _parser().parse_args([command, "--skip-release-check"])

    assert args.skip_release_check is True


def test_relative_config_is_resolved_before_the_child_runs(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    for name in ("token", "hub"):
        (tmp_path / name).write_text(name)
    config = tmp_path / "conformance.yaml"
    config.write_text(
        yaml.safe_dump(
            {
                "osacRelease": "1.4.0",
                "target": {
                    "kubeconfig": str(tmp_path / "hub"),
                    "apiURL": "https://target.example.test",
                    "tokenFile": str(tmp_path / "token"),
                },
            },
            sort_keys=False,
        )
    )
    catalog = tmp_path / "catalog.yaml"
    catalog.write_text(
        yaml.safe_dump(
            {
                "selectors": [{"id": "generic", "type": "marker", "markers": ["conformance_generic"]}],
                "profiles": [{"id": "generic", "selectors": ["generic"]}],
            },
            sort_keys=False,
        )
    )
    monkeypatch.chdir(tmp_path)
    args = _parser().parse_args(
        ["list", "--config", "conformance.yaml", "--results", str(tmp_path / "results"), "--catalog", str(catalog)]
    )

    runtime = cli._build_runtime(args)

    assert runtime.config.path == config.resolve()


def test_both_commands_resolve_the_suite_image_release(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    for name in ("token", "hub"):
        (tmp_path / name).write_text(name)
    config = tmp_path / "conformance.yaml"
    config.write_text(
        yaml.safe_dump(
            {
                "osacRelease": "1.4.0",
                "target": {
                    "kubeconfig": str(tmp_path / "hub"),
                    "apiURL": "https://target.example.test",
                    "tokenFile": str(tmp_path / "token"),
                },
            },
            sort_keys=False,
        )
    )
    catalog = tmp_path / "catalog.yaml"
    catalog.write_text(
        yaml.safe_dump(
            {
                "selectors": [{"id": "generic", "type": "marker", "markers": ["conformance_generic"]}],
                "profiles": [{"id": "generic", "selectors": ["generic"]}],
            },
            sort_keys=False,
        )
    )
    calls: list[bool] = []

    def fake_release(*_args: object, **_kwargs: object) -> str:
        calls.append(True)
        return "1.4.0"

    monkeypatch.chdir(tmp_path)
    monkeypatch.setattr(cli, "suite_image_digest", lambda *_args, **_kwargs: "")
    monkeypatch.setattr(cli, "suite_image_release", fake_release)
    shared = ["--config", "conformance.yaml", "--catalog", str(catalog)]

    listed = cli._build_runtime(_parser().parse_args(["list", *shared, "--results", str(tmp_path / "list-results")]))
    assert listed.suite_image_release == "1.4.0"
    assert calls == [True]

    ran = cli._build_runtime(_parser().parse_args(["run", *shared, "--results", str(tmp_path / "run-results")]))
    assert ran.suite_image_release == "1.4.0"
    assert calls == [True, True]


def test_duplicate_keys_in_a_plan_are_a_config_error(tmp_path: Path) -> None:
    plan = tmp_path / "conformance-plan.yaml"
    plan.write_text("tests:\n  - a\ntests:\n  - b\n")

    with pytest.raises(ConfigError, match="duplicate key"):
        cli._plan_names(plan)


def test_a_malformed_url_is_a_config_error_not_a_crash(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    config = tmp_path / "conformance.yaml"
    config.write_text(
        'osacRelease: 1.4.0\ntarget:\n  kubeconfig: /config/hub\n  apiURL: "https://["\n  tokenFile: /config/token\n'
    )

    assert main(["list", "--config", str(config), "--results", str(tmp_path / "results")]) == 2

    assert "absolute URL with a host" in capsys.readouterr().err


_TEST = TestIdentity(
    id="test_sample.py::test_passes",
    name="test_passes",
    nodeid="test_sample.py::test_passes",
    labels=frozenset({"conformance_generic"}),
    profiles=(),
    classification=Classification.BLOCKING,
)


class _Tree:
    def __init__(self) -> None:
        self.collected = False
        self.ran = False

    def collect(self) -> list[TestIdentity]:
        self.collected = True
        return [_TEST]

    def run(self, *_args: object, **_kwargs: object) -> tuple[object, ...]:
        self.ran = True
        return ()


def _runtime(tmp_path: Path) -> tuple[Runtime, _Tree, Path]:
    results = tmp_path / "results"
    redactor = Redactor()
    tree = _Tree()
    runtime = Runtime(
        config=make_config(tmp_path),
        catalog=Catalog(
            selectors={"generic": Selector("generic", "marker", ("conformance_generic",))},
            profiles={"generic": ProfileDefinition("generic", ("generic",))},
        ),
        tree=tree,  # type: ignore[arg-type]
        results=results,
        redactor=redactor,
        output=OutputSink(results, redactor),
        suite_image_release="0.0.1",
    )
    return runtime, tree, results


@pytest.mark.parametrize("command", ["list", "run"])
def test_a_release_mismatch_refuses_before_writing_any_output(
    command: str, tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    runtime, tree, results = _runtime(tmp_path)
    calls: list[tuple[object, str]] = []

    def fail(config: object, release: str, **_kwargs: object) -> None:
        calls.append((config, release))
        raise ConfigError(
            ["the suite image release '0.0.1' does not match the OSAC release installed in namespace 'osac': '0.0.2'"]
        )

    monkeypatch.setattr(cli, "verify_releases", fail)

    assert main([command], runtime=runtime) == 2

    assert calls == [(runtime.config, "0.0.1")]
    assert not tree.collected
    assert not tree.ran
    assert list(results.iterdir()) == []
    assert "does not match the OSAC release installed" in capsys.readouterr().err


def test_skip_release_check_lets_list_run_despite_a_mismatch(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    runtime, tree, results = _runtime(tmp_path)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise AssertionError("verify_releases must not be called when the check is skipped")

    monkeypatch.setattr(cli, "verify_releases", fail)

    assert main(["list", "--skip-release-check"], runtime=runtime) == 0

    assert tree.collected
    assert (results / "conformance-plan.yaml").exists()
    assert "release check skipped" in capsys.readouterr().err


def test_skip_release_check_reaches_the_run_command(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    runtime, _tree, _results = _runtime(tmp_path)
    dispatched: list[str] = []

    def fail(*_args: object, **_kwargs: object) -> None:
        raise AssertionError("verify_releases must not be called when the check is skipped")

    monkeypatch.setattr(cli, "verify_releases", fail)
    monkeypatch.setattr(cli, "_run_plan", lambda *_args, **_kwargs: dispatched.append("run") or 0)

    assert main(["run", "--skip-release-check"], runtime=runtime) == 0

    assert dispatched == ["run"]
    assert "release check skipped" in capsys.readouterr().err


def test_skip_release_check_is_recorded_in_the_report(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    runtime, _tree, results = _runtime(tmp_path)

    def fail(*_args: object, **_kwargs: object) -> None:
        raise AssertionError("verify_releases must not be called when the check is skipped")

    monkeypatch.setattr(cli, "verify_releases", fail)
    monkeypatch.setattr(cli, "installed_release", lambda *_args, **_kwargs: "0.0.1")

    assert main(["run", "--skip-release-check"], runtime=runtime) == 1

    data = yaml.safe_load((results / "conformance-report.yaml").read_text())
    assert data["releaseCheckSkipped"] is True
    assert data["result"] == "unverified"
    assert data["osacRelease"] == "0.0.1"
    assert "release check skipped" in capsys.readouterr().err


def test_a_stale_results_directory_does_not_mask_a_release_mismatch(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    runtime, tree, results = _runtime(tmp_path)
    results.mkdir(parents=True, exist_ok=True)
    (results / "conformance-report.yaml").write_text("stale")

    def fail(*_args: object, **_kwargs: object) -> None:
        raise ConfigError(
            ["the suite image release '0.0.1' does not match the OSAC release installed in namespace 'osac': '0.0.2'"]
        )

    monkeypatch.setattr(cli, "verify_releases", fail)

    assert main(["list"], runtime=runtime) == 2

    err = capsys.readouterr().err
    assert "does not match the OSAC release installed" in err
    assert "is not empty" not in err
    assert not tree.collected


def test_a_conflicting_image_release_override_exits_2(
    tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    for name in ("token", "hub"):
        (tmp_path / name).write_text(name)
    config = tmp_path / "conformance.yaml"
    config.write_text(
        yaml.safe_dump(
            {
                "osacRelease": "1.4.0",
                "target": {
                    "kubeconfig": str(tmp_path / "hub"),
                    "apiURL": "https://target.example.test",
                    "tokenFile": str(tmp_path / "token"),
                },
            },
            sort_keys=False,
        )
    )
    catalog = tmp_path / "catalog.yaml"
    catalog.write_text(
        yaml.safe_dump(
            {
                "selectors": [{"id": "generic", "type": "marker", "markers": ["conformance_generic"]}],
                "profiles": [{"id": "generic", "selectors": ["generic"]}],
            },
            sort_keys=False,
        )
    )
    monkeypatch.chdir(tmp_path)
    monkeypatch.setattr(cli, "suite_image_digest", lambda *_args, **_kwargs: "")

    def conflict(*_args: object, **_kwargs: object) -> str:
        raise ImageReleaseConflict(
            "OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE is '0.0.2' but the suite image itself reports '0.0.1'"
        )

    monkeypatch.setattr(cli, "suite_image_release", conflict)

    rc = main(
        ["list", "--config", "conformance.yaml", "--catalog", str(catalog), "--results", str(tmp_path / "results")]
    )

    assert rc == 2
    assert "itself reports '0.0.1'" in capsys.readouterr().err
