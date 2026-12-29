"""Pytest fixtures shared by the integration helper tests."""

import socket
import subprocess
import sys
import time
from pathlib import Path

import pytest
import requests


@pytest.fixture
def mock_flashblade_server():
    """Start mock_flashblade_server.py on a free port and yield its base URL."""
    script = Path(__file__).parent / "mock_flashblade_server.py"

    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]

    proc = subprocess.Popen(
        [sys.executable, str(script), "--port", str(port)],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    )
    base_url = f"http://127.0.0.1:{port}"

    try:
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            try:
                # Read-only probe: never reset state owned by another test.
                if requests.get(f"{base_url}/api_version", timeout=0.5).ok:
                    break
            except requests.RequestException:
                pass
            time.sleep(0.1)
        else:
            raise RuntimeError("mock FlashBlade server did not become ready")

        yield base_url
    finally:
        proc.kill()
        proc.wait(timeout=5)


@pytest.fixture
def base_url(mock_flashblade_server):
    """Base URL of the shared mock server for tests that take one as a param."""
    return mock_flashblade_server
