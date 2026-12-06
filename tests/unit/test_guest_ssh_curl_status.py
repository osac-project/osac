from __future__ import annotations

import pytest

from tests.e2e.networking.vmaas import guest_ssh


def _patch_curl_result(monkeypatch: pytest.MonkeyPatch, output: str, curl_rc: int) -> None:
    monkeypatch.setattr(guest_ssh, "_run_curl", lambda *_, **__: (output, curl_rc))


def test_timeout_without_http_status_is_inconclusive(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_result(monkeypatch, "curl: (28) Operation timed out\n__OSAC_HTTP_STATUS__000", 28)

    with pytest.raises(RuntimeError, match="egress is inconclusive"):
        guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file")


def test_received_http_status_survives_transfer_timeout(monkeypatch: pytest.MonkeyPatch) -> None:
    output = "curl: (28) Operation timed out\n__OSAC_HTTP_STATUS__200"
    _patch_curl_result(monkeypatch, output, 28)

    assert guest_ssh.curl_status("vm-namespace", "vm-name", "identity-file") == 200
    assert guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file") == 200


def test_dns_failure_is_inconclusive(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_result(monkeypatch, "curl: (6) Could not resolve host\n__OSAC_HTTP_STATUS__000", 6)

    with pytest.raises(RuntimeError, match=r"could not resolve quay\.io"):
        guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file")
