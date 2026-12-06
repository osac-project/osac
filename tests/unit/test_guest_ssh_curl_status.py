from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.networking.vmaas import guest_ssh


def _patch_curl_result(monkeypatch: pytest.MonkeyPatch, output: str, curl_rc: int) -> None:
    monkeypatch.setattr(guest_ssh, "_run_curl", lambda *_, **__: (output, curl_rc))


def test_timeout_without_http_status_is_inconclusive(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_result(monkeypatch, "curl: (28) Operation timed out\n__OSAC_HTTP_STATUS__000", 28)
    monkeypatch.setattr(guest_ssh, "_egress_target_ip", lambda: "192.0.2.10")
    monkeypatch.setattr(guest_ssh, "tcp_state", lambda *_, **__: "open")

    with pytest.raises(RuntimeError, match="timed out after TCP state open"):
        guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file")


def test_timeout_with_blocked_tcp_counts_as_no_egress(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_result(monkeypatch, "curl: (28) Connection timed out\n__OSAC_HTTP_STATUS__000", 28)
    monkeypatch.setattr(guest_ssh, "_egress_target_ip", lambda: "192.0.2.10")
    tcp_state = Mock(return_value="blocked")
    monkeypatch.setattr(guest_ssh, "tcp_state", tcp_state)

    assert guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file") == 0
    tcp_state.assert_called_once_with("vm-namespace", "vm-name", "identity-file", "192.0.2.10", 443)


def test_received_http_status_survives_transfer_timeout(monkeypatch: pytest.MonkeyPatch) -> None:
    output = "curl: (28) Operation timed out\n__OSAC_HTTP_STATUS__200"
    _patch_curl_result(monkeypatch, output, 28)

    assert guest_ssh.curl_status("vm-namespace", "vm-name", "identity-file") == 200
    assert guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file") == 200


def test_dns_failure_is_inconclusive(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_result(monkeypatch, "curl: (6) Could not resolve host\n__OSAC_HTTP_STATUS__000", 6)

    with pytest.raises(RuntimeError, match=r"could not resolve quay\.io"):
        guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file")
