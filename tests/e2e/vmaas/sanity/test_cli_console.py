"""Exercise authenticated guest sessions through the OSAC console commands."""

from __future__ import annotations

import os
import pty
import re
import secrets
import select
import subprocess
import time
from collections.abc import Iterator
from contextlib import contextmanager
from typing import Protocol

import pytest

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.vmaas.sanity.console_guest import ConsoleGuest
from tests.e2e.vmaas.sanity.console_guest import cli_console_guest as cli_console_guest

pytestmark = [
    pytest.mark.sanity,
    pytest.mark.skipif(
        os.environ.get("OSAC_E2E_CLI_CONSOLE") != "1", reason="Set OSAC_E2E_CLI_CONSOLE=1 on a console-capable runner."
    ),
]


def test_cli_serial_guest_login_and_reconnect(cli: OsacCLI, cli_console_guest: ConsoleGuest) -> None:
    """Log in through the serial CLI, then verify the same shell after reconnect."""
    with open_serial_console(cli, cli_console_guest.id) as console:
        login_to_guest(console, cli_console_guest)
        assert_guest_access(console, cli_console_guest.username)
    with open_serial_console(cli, cli_console_guest.id) as console:
        assert_guest_access(console, cli_console_guest.username)


class GuestConsole(Protocol):
    def enter(self, line: str) -> None: ...

    def observe(self) -> str: ...


def _console_command(cli: OsacCLI, transport: str, instance_id: str) -> list[str]:
    return [
        cli.binary,
        "--config",
        cli.config_dir,
        "console",
        transport,
        "computeinstance",
        instance_id,
        "--timeout",
        "5m",
    ]


def _stop_process(process: subprocess.Popen[bytes]) -> None:
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


class SerialConsole:
    def __init__(self, descriptor: int) -> None:
        self.descriptor = descriptor
        self.output = ""

    def enter(self, line: str) -> None:
        __tracebackhide__ = True
        if line:
            self.output = ""
        os.write(self.descriptor, (line + "\r").encode())

    def observe(self) -> str:
        __tracebackhide__ = True
        if select.select([self.descriptor], [], [], 1)[0]:
            try:
                output = os.read(self.descriptor, 16_384)
            except OSError:
                raise E2EFailure(Kind.API_REFUSED, "The OSAC serial console exited during guest interaction.") from None
            self.output = (self.output + output.decode(errors="replace"))[-16_384:]
        return re.sub(r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))", "", self.output)


@contextmanager
def open_serial_console(cli: OsacCLI, instance_id: str) -> Iterator[SerialConsole]:
    master, slave = pty.openpty()
    try:
        try:
            process = subprocess.Popen(
                _console_command(cli, "serial", instance_id), stdin=slave, stdout=slave, stderr=slave
            )
        finally:
            os.close(slave)
        try:
            yield SerialConsole(master)
        finally:
            try:
                if process.poll() is None:
                    os.write(master, b"\x1d")
                    process.wait(timeout=5)
            except (OSError, subprocess.TimeoutExpired):
                pass
            finally:
                _stop_process(process)
    finally:
        os.close(master)


def _wait_for_text(
    console: GuestConsole,
    pattern: str,
    description: str,
    *,
    timeout: float,
    wake: bool = False,
    current_line: bool = False,
) -> None:
    __tracebackhide__ = True
    deadline = time.monotonic() + timeout
    next_wake = 0.0
    while time.monotonic() < deadline:
        output = console.observe()
        if current_line:
            lines = [line.strip() for line in output.splitlines() if line.strip()]
            output = lines[-1] if lines else ""
        if re.search(pattern, output, re.IGNORECASE | re.MULTILINE):
            return
        if wake and time.monotonic() >= next_wake:
            console.enter("")
            next_wake = time.monotonic() + 3
    raise E2EFailure(Kind.STUCK_STATE, f"Guest console did not show {description} within {timeout:g}s.")


def login_to_guest(console: GuestConsole, guest: ConsoleGuest) -> None:
    __tracebackhide__ = True
    _wait_for_text(
        console,
        r"\blogin\s*[:;]",
        "the login prompt",
        timeout=90,
        wake=isinstance(console, SerialConsole),
        current_line=True,
    )
    console.enter(guest.username)
    _wait_for_text(console, r"\bpassword\s*[:;]", "the password prompt", timeout=25, current_line=True)
    console.enter(guest.password)
    _wait_for_text(console, rf"{guest.username}\s*@", "the authenticated shell", timeout=25, current_line=True)


def assert_guest_access(console: GuestConsole, username: str) -> None:
    nonce = "osac" + "".join(secrets.choice("bdfhkmnprstvwxy") for _ in range(8))
    console.enter(f"echo {nonce}")
    # Accept a standalone output line. Shell input echo includes the command.
    _wait_for_text(console, rf"^\s*{nonce}\s*$", "a fresh guest command result", timeout=25)
    console.enter("whoami")
    _wait_for_text(console, rf"^\s*{username}\s*$", "the authenticated guest identity", timeout=25)
