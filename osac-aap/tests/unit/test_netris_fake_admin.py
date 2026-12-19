"""Tests for scoped mutation of the Netris integration fake's admin API."""

from __future__ import annotations

import json
import sys
import threading
from pathlib import Path
from urllib.request import Request, urlopen

FIXTURE_DIR = Path(__file__).resolve().parents[1] / "integration" / "fixtures" / "netris"
sys.path.insert(0, str(FIXTURE_DIR))

from fake_netris import Netris  # noqa: E402


def _admin_request(url: str, path: str, body: dict | None = None) -> dict:
    request = Request(
        url + path,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
        method="GET" if body is None else "POST",
    )
    with urlopen(request, timeout=2) as response:
        return json.loads(response.read())


def test_remove_drops_only_the_requested_mapping_entries() -> None:
    netris = Netris()
    threading.Thread(target=netris.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{netris.server_port}"
    try:
        _admin_request(url, "/__admin/seed", {
            "collection": "server_ports",
            "objects": [
                {"key": "900", "rows": [{"id": 901, "port": "eth0"}]},
                {"key": "902", "rows": [{"id": 903, "port": "eth1"}]},
            ],
        })
        _admin_request(url, "/__admin/seed", {
            "collection": "ipam_hosts",
            "objects": [
                {"key": "301", "rows": [{"name": "host-a", "address": "10.20.1.10"}]},
                {"key": "302", "rows": [{"name": "host-b", "address": "10.20.2.10"}]},
            ],
        })

        _admin_request(url, "/__admin/remove", {"collection": "server_ports", "id": "900"})
        _admin_request(url, "/__admin/remove", {"collection": "ipam_hosts", "id": "301"})

        state = _admin_request(url, "/__admin/state")

        assert "900" not in state["server_ports"]
        assert state["server_ports"]["902"] == [{"id": 903, "port": "eth1"}]
        assert "301" not in state["ipam_hosts"]
        assert state["ipam_hosts"]["302"] == [{"name": "host-b", "address": "10.20.2.10"}]
    finally:
        netris.shutdown()
        netris.server_close()
