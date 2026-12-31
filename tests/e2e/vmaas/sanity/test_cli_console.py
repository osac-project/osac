"""Exercise authenticated guest sessions through the OSAC console commands."""

from __future__ import annotations

import base64
import json
import os
import pty
import re
import select
import subprocess
import time
from collections.abc import Callable, Iterator
from contextlib import AbstractContextManager, contextmanager, suppress
from typing import Protocol

import pytest

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.vmaas.sanity.console_guest import VNC_VIEWER, ConsoleGuest, run_tesseract
from tests.e2e.vmaas.sanity.console_guest import cli_console_guest as cli_console_guest

pytestmark = [
    pytest.mark.sanity,
    pytest.mark.skipif(
        os.environ.get("OSAC_E2E_CLI_CONSOLE") != "1", reason="Set OSAC_E2E_CLI_CONSOLE=1 on a console-capable runner."
    ),
]


def test_cli_serial_guest_login_and_reconnect(cli: OsacCLI, cli_console_guest: ConsoleGuest) -> None:
    """Log in through the serial CLI, then verify the same shell after reconnect."""
    _exercise_reconnect(open_serial_console, cli, cli_console_guest)


def test_cli_vnc_guest_login_and_reconnect(cli: OsacCLI, cli_console_guest: ConsoleGuest) -> None:
    """Log in through the CLI's VNC proxy and verify the shell after reconnect."""
    _exercise_reconnect(open_vnc_console, cli, cli_console_guest)


class GuestConsole(Protocol):
    def enter(self, line: str) -> None: ...

    def observe(self) -> str: ...


def _logout_best_effort(console: GuestConsole) -> None:
    with suppress(Exception):
        console.enter("exit")
        _wait_for_text(console, r"\blogin\s*[:;]", "the logout prompt", timeout=10, current_line=True)


def _exercise_reconnect(
    connect: Callable[[OsacCLI, str], AbstractContextManager[GuestConsole]], cli: OsacCLI, guest: ConsoleGuest
) -> None:
    with connect(cli, guest.id) as console:
        login_to_guest(console, guest)
        try:
            assert_guest_access(console, guest.username, "console ready")
        except Exception:
            _logout_best_effort(console)
            raise
    with connect(cli, guest.id) as console:
        try:
            assert_guest_access(console, guest.username, "console reconnected")
        finally:
            _logout_best_effort(console)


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
            if process.poll() is not None:
                raise E2EFailure(Kind.API_REFUSED, "The OSAC serial console exited before Ctrl+].")
            try:
                os.write(master, b"\x1d")
                status = process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                raise E2EFailure(
                    Kind.STUCK_STATE, "The OSAC serial console did not exit within 5s of Ctrl+]."
                ) from None
            except OSError:
                raise E2EFailure(Kind.API_REFUSED, "Could not send Ctrl+] to the OSAC serial console.") from None
            if status:
                raise E2EFailure(Kind.API_REFUSED, f"The OSAC serial console exited with status {status} after Ctrl+].")
        except BaseException:
            with suppress(OSError, subprocess.TimeoutExpired):
                _stop_process(process)
            raise
    finally:
        os.close(master)


class VncConsole:
    def __init__(self, viewer: subprocess.Popen[bytes]) -> None:
        self.viewer = viewer
        self.pending = b""

    def reply(self) -> dict[str, object]:
        __tracebackhide__ = True
        pipe = self.viewer.stdout
        assert pipe is not None
        deadline = time.monotonic() + 20
        while b"\n" not in self.pending:
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not select.select([pipe], [], [], remaining)[0]:
                raise E2EFailure(Kind.STUCK_STATE, "The headless noVNC viewer did not respond.")
            chunk = os.read(pipe.fileno(), 65_536)
            if not chunk:
                raise E2EFailure(Kind.API_REFUSED, "The headless noVNC viewer exited.")
            self.pending += chunk
        line, _, self.pending = self.pending.partition(b"\n")
        response = json.loads(line)
        if "error" in response:
            raise E2EFailure(Kind.API_REFUSED, response["error"])
        return response

    def request(self, action: str, **values: str) -> dict[str, object]:
        __tracebackhide__ = True
        pipe = self.viewer.stdin
        assert pipe is not None
        pipe.write(json.dumps({"action": action, **values}).encode() + b"\n")
        pipe.flush()
        return self.reply()

    def enter(self, line: str) -> None:
        __tracebackhide__ = True
        self.request("enter", text=line)

    def clear(self) -> None:
        self.request("clear")

    def observe(self) -> str:
        __tracebackhide__ = True
        image = self.request("screen")["image"]
        assert isinstance(image, str)
        result = run_tesseract("stdin", "stdout", "-l", "eng", "--psm", "11", image=base64.b64decode(image))
        if result.returncode:
            raise E2EFailure(Kind.ASSERTION, "Tesseract failed to read the CLI VNC framebuffer.")
        return result.stdout.decode(errors="replace")


def _read_proxy_port(process: subprocess.Popen[bytes]) -> int:
    pipe = process.stdout
    assert pipe is not None
    deadline = time.monotonic() + 15
    output = b""
    while (remaining := deadline - time.monotonic()) > 0:
        if not select.select([pipe], [], [], remaining)[0]:
            break
        chunk = os.read(pipe.fileno(), 4096)
        if not chunk:
            break
        output = (output + chunk)[-8192:]
        match = re.search(rb"VNC proxy listening on 127\.0\.0\.1:(\d+)\r?\n", output)
        if match:
            return int(match[1])
    raise E2EFailure(Kind.API_REFUSED, "The OSAC CLI did not announce a loopback VNC listener.")


@contextmanager
def open_vnc_console(cli: OsacCLI, instance_id: str) -> Iterator[VncConsole]:
    with subprocess.Popen(
        [*_console_command(cli, "vnc", instance_id), "--proxy-only"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT
    ) as process:
        try:
            port = _read_proxy_port(process)
            debug_variables = {"DEBUG", "PWDEBUG", "NODE_DEBUG", "NODE_DEBUG_NATIVE"}
            viewer_env = {key: value for key, value in os.environ.items() if key not in debug_variables}
            with subprocess.Popen(
                ["node", str(VNC_VIEWER), str(port)],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                env=viewer_env,
            ) as viewer:
                try:
                    console = VncConsole(viewer)
                    console.reply()
                    yield console
                finally:
                    assert viewer.stdin is not None
                    viewer.stdin.close()
                    try:
                        viewer.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        _stop_process(viewer)
        finally:
            _stop_process(process)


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
        if isinstance(console, VncConsole):
            time.sleep(min(0.5, max(0, deadline - time.monotonic())))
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


def assert_guest_access(console: GuestConsole, username: str, marker: str) -> None:
    if isinstance(console, VncConsole):
        console.clear()
    console.enter(f"echo {marker}")
    # Each connection has its own output marker. Shell input echo includes the command.
    expected = r"[ \t]+".join(re.escape(word) for word in marker.split())
    _wait_for_text(console, rf"^\s*{expected}\s*$", "a fresh guest command result", timeout=25)
    console.enter("whoami")
    _wait_for_text(console, rf"^\s*{username}\s*$", "the authenticated guest identity", timeout=25)
