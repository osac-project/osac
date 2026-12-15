from __future__ import annotations

import secrets
import subprocess

import pytest

from tests.e2e.mcp.test_secret_resume import _browser_command, _run_browser_secret_wizard


def _completed_process(returncode: int, output: str) -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=_browser_command(), returncode=returncode, stdout=output, stderr="")


def _run_browser(
    monkeypatch: pytest.MonkeyPatch, process: subprocess.CompletedProcess[str]
) -> tuple[str, dict[str, object]]:
    captured: dict[str, object] = {}

    def fake_run(command: list[str], **kwargs: object) -> subprocess.CompletedProcess[str]:
        captured["command"] = command
        captured["kwargs"] = kwargs
        return process

    monkeypatch.setattr("tests.e2e.mcp.test_secret_resume.subprocess.run", fake_run)
    secret_id = _run_browser_secret_wizard(
        secret_name="secret-name",
        secret_value="sentinel-value",
        username="tenant1_admin",
        password="password",
        ui_url="https://osac-ui.example.test",
    )
    return secret_id, captured


def test_browser_secret_wizard_uses_focused_project(monkeypatch: pytest.MonkeyPatch) -> None:
    secret_id, captured = _run_browser(monkeypatch, _completed_process(0, "OSAC_SECRET_RESUME_ID=secret-id"))
    environment = captured["kwargs"]["env"]

    assert captured["command"] == _browser_command()
    assert captured["kwargs"]["cwd"].name == "osac-ui"
    assert environment["OSAC_SECRET_RESUME_NAME"] == "secret-name"
    assert environment["OSAC_SECRET_RESUME_USERNAME"] == "tenant1_admin"
    assert environment["OSAC_UI_BASE_URL"] == "https://osac-ui.example.test"
    assert environment["PLAYWRIGHT_NO_COPY_PROMPT"] == "1"
    assert secret_id == "secret-id"


def test_browser_success_requires_one_resource_id(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(
        "tests.e2e.mcp.test_secret_resume.subprocess.run", lambda *args, **kwargs: _completed_process(0, "1 passed")
    )

    with pytest.raises(AssertionError, match="did not return exactly one resource ID"):
        _run_browser_secret_wizard(
            secret_name="secret-name",
            secret_value="sentinel-value",
            username="tenant1_admin",
            password="password",
            ui_url="https://osac-ui.example.test",
        )


def test_browser_failure_does_not_leak_secret_value(monkeypatch: pytest.MonkeyPatch) -> None:
    sentinel = secrets.token_urlsafe(24)
    monkeypatch.setattr(
        "tests.e2e.mcp.test_secret_resume.subprocess.run",
        lambda *args, **kwargs: _completed_process(1, f"browser failed after {sentinel}"),
    )

    with pytest.raises(AssertionError, match="Browser output contained the Secret value") as failure:
        _run_browser_secret_wizard(
            secret_name="secret-name",
            secret_value=sentinel,
            username="tenant1_admin",
            password="password",
            ui_url="https://osac-ui.example.test",
        )

    assert sentinel not in str(failure.value)


def test_browser_failure_redacts_credentials_and_endpoint(monkeypatch: pytest.MonkeyPatch) -> None:
    password = secrets.token_urlsafe(24)
    monkeypatch.setattr(
        "tests.e2e.mcp.test_secret_resume.subprocess.run",
        lambda *args, **kwargs: _completed_process(1, f"login failed for {password} at https://osac-ui.example.test"),
    )

    with pytest.raises(AssertionError, match="Browser Secret creation failed") as failure:
        _run_browser_secret_wizard(
            secret_name="secret-name",
            secret_value="sentinel-value",
            username="tenant1_admin",
            password=password,
            ui_url="https://osac-ui.example.test",
        )

    failure_message = str(failure.value)
    assert password not in failure_message
    assert "osac-ui.example.test" not in failure_message


def test_browser_success_output_rejects_secret_value(monkeypatch: pytest.MonkeyPatch) -> None:
    sentinel = secrets.token_urlsafe(24)
    monkeypatch.setattr(
        "tests.e2e.mcp.test_secret_resume.subprocess.run",
        lambda *args, **kwargs: _completed_process(0, f"unexpected output {sentinel}"),
    )

    with pytest.raises(AssertionError, match="Browser output contained the Secret value"):
        _run_browser_secret_wizard(
            secret_name="secret-name",
            secret_value=sentinel,
            username="tenant1_admin",
            password="password",
            ui_url="https://osac-ui.example.test",
        )
