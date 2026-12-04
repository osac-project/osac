from __future__ import annotations

import pytest

from tests.e2e.networking.vmaas import guest_ssh


def _patch_curl_timeout(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(
        guest_ssh, "_run_curl", lambda *_, **__: ("curl: (28) Operation timed out\n__OSAC_HTTP_STATUS__000", 28)
    )


def test_curl_timeout_is_inconclusive_even_without_remote_ip(monkeypatch: pytest.MonkeyPatch) -> None:
    _patch_curl_timeout(monkeypatch)

    with pytest.raises(RuntimeError, match="egress is inconclusive"):
        guest_ssh.curl_status_checked("vm-namespace", "vm-name", "identity-file")
