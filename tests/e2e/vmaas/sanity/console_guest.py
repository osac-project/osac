"""Provision a disposable, login-enabled guest for CLI console tests."""

from __future__ import annotations

import os
import secrets
import subprocess
from collections.abc import Iterator
from contextlib import ExitStack
from dataclasses import dataclass, field
from pathlib import Path

import pytest

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_compute_instance_deletion,
    wait_for_cr,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.networking.vmaas import stack

VNC_VIEWER = Path(__file__).with_name("cli_vnc_viewer.mjs")


@dataclass(frozen=True)
class ConsoleGuest:
    id: str
    username: str
    password: str = field(repr=False)


def run_tesseract(*args: str, image: bytes | None = None) -> subprocess.CompletedProcess[bytes]:
    """Run OCR without exposing framebuffer data in exception output."""
    __tracebackhide__ = True
    try:
        return subprocess.run(
            ["tesseract", *args],
            input=image,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=10,
            check=False,
        )
    except FileNotFoundError:
        raise E2EFailure(Kind.API_REFUSED, "Tesseract is not installed or is missing from PATH.") from None
    except PermissionError:
        raise E2EFailure(Kind.API_REFUSED, "Permission denied while starting Tesseract.") from None
    except OSError as error:
        raise E2EFailure(Kind.API_REFUSED, f"Could not start Tesseract (OS error {error.errno}).") from None
    except subprocess.TimeoutExpired:
        raise E2EFailure(Kind.STUCK_STATE, "Tesseract did not finish within 10 seconds.") from None


@pytest.fixture
def cli_console_guest(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    tmp_path: Path,
    request: pytest.FixtureRequest,
) -> Iterator[ConsoleGuest]:
    """Provision a guest and remove the VM before removing its user-data Secret."""
    __tracebackhide__ = True
    if "vnc" in request.node.name:
        try:
            viewer = subprocess.run(
                ["node", str(VNC_VIEWER), "--check"],
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                timeout=15,
                check=False,
            )
        except FileNotFoundError:
            pytest.fail("CLI VNC requires Node.js and the osac-ui workspace dependencies.", pytrace=False)
        if viewer.returncode or viewer.stdout.strip() != b'{"ok":true}':
            pytest.fail("CLI VNC requires the osac-ui dependencies and Playwright Chromium.", pytrace=False)
        languages = run_tesseract("--list-langs")
        if languages.returncode:
            pytest.fail(f"Tesseract could not list languages (exit {languages.returncode}).", pytrace=False)
        if b"eng" not in languages.stdout.splitlines():
            pytest.fail("CLI VNC requires Tesseract English language data.", pytrace=False)

    name = unique_name("cli-console")
    username = "consolecheck"
    password = secrets.token_hex(16)
    password_hash = subprocess.run(
        ["openssl", "passwd", "-6", "-stdin"],
        input=password + "\n",
        capture_output=True,
        text=True,
        timeout=10,
        check=True,
    ).stdout.strip()
    data = tmp_path / "userdata"
    with open(data, "x", encoding="utf-8", opener=lambda filename, flags: os.open(filename, flags, 0o600)) as stream:
        stream.write(
            f"#cloud-config\nusers:\n  - name: {username}\n    shell: /bin/bash\n"
            f"    lock_passwd: false\n    passwd: '{password_hash}'\n"
        )

    snapshots: list[dict[str, str]] = []
    with ExitStack() as cleanup:
        cleanup.callback(data.unlink, missing_ok=True)
        stack.register_guest_snapshot(name, snapshots, identity_file=None)
        cleanup.callback(stack.unregister_guest_snapshot, name)
        cli.create_secret(name=name, from_files={"userdata": str(data)}, secret_type="user-data")
        cleanup.callback(cli.delete_secret, name=name, grpc=grpc)
        data.unlink()

        instance_id = cli.create_compute_instance(
            template=vm_template, name=name, boot_disk_size=8, user_data_secret_ref=name
        )
        cr: str | None = None

        def delete_instance() -> None:
            cli.delete_compute_instance(uuid=instance_id)
            observed_cr = cr or k8s_hub_client.get_compute_instance_name(uuid=instance_id, checked=False)
            wait_for_compute_instance_deletion(
                grpc=grpc, k8s=k8s_hub_client, uuid=instance_id, name=observed_cr or None
            )

        cleanup.callback(delete_instance)
        try:
            cr = wait_for_cr(k8s=k8s_hub_client, uuid=instance_id)
            wait_for_provision(k8s=k8s_hub_client, name=cr)
            wait_for_running(k8s=k8s_hub_client, name=cr)
            vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=cr)
            snapshots.append({"name": name, "cr": cr, "vm_namespace": vm_namespace})
        except Exception as setup_error:
            try:
                cleanup.close()
            except Exception as cleanup_error:
                raise ExceptionGroup("Console guest setup and cleanup failed", [setup_error, cleanup_error]) from None
            raise
        yield ConsoleGuest(instance_id, username, password)
