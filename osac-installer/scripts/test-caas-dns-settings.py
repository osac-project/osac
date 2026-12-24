#!/usr/bin/env python3

from __future__ import annotations

import importlib.util
from pathlib import Path
import sys

import pytest


SCRIPT = Path(__file__).resolve().parents[1] / "charts/osac/files/validate-caas-dns-settings.py"
SPEC = importlib.util.spec_from_file_location("caas_dns_guard", SCRIPT)


@pytest.fixture(autouse=True)
def _fresh_fulfillment_cache(monkeypatch) -> None:
    """The endpoint resolver caches its result in a module global; clear it
    so each test probes with its own environment instead of inheriting the
    outcome of whichever test happened to run first."""
    monkeypatch.setattr(guard, "_FULFILLMENT_URL", None, raising=False)
assert SPEC and SPEC.loader
guard = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(guard)


@pytest.fixture(autouse=True)
def _fresh_fulfillment_cache(monkeypatch) -> None:
    """The endpoint resolver caches its result in a module global; clear it
    so each test probes with its own environment instead of inheriting the
    outcome of whichever test happened to run first."""
    monkeypatch.setattr(guard, "_FULFILLMENT_URL", None, raising=False)


def settings(**overrides: str) -> dict[str, str]:
    result = {
        "EXTERNAL_ACCESS_BASE_DOMAIN": "clusters.example.test",
        "HOSTED_CLUSTER_BASE_DOMAIN": "clusters.example.test",
        "DNS_ZONE": "example.test",
        "DNS_CLASS": "dns.route53.dns",
    }
    result.update(overrides)
    return result


def test_dns_zone_defaults_to_external_base_domain() -> None:
    effective = guard.effective_settings(settings(DNS_ZONE=""))
    assert effective["DNS_ZONE"] == "clusters.example.test"


@pytest.mark.parametrize(
    "field,changed",
    [
        ("EXTERNAL_ACCESS_BASE_DOMAIN", "new.example.test"),
        ("DNS_ZONE", "new.example.test"),
        ("DNS_CLASS", "dns.noop.dns"),
    ],
)
def test_dns_setting_changes_are_blocked_while_clusters_exist(field: str, changed: str) -> None:
    previous = settings()
    proposed = settings(**{field: changed})
    with pytest.raises(RuntimeError, match=field):
        guard.validate_settings(previous, proposed, live_clusters=True)


def test_dns_setting_changes_are_allowed_without_live_clusters() -> None:
    guard.validate_settings(settings(), settings(DNS_ZONE="new.example.test"), live_clusters=False)


def test_unchanged_settings_are_allowed_with_live_clusters() -> None:
    guard.validate_settings(settings(), settings(), live_clusters=True)


def test_unchanged_check_mode_does_not_need_live_credentials(monkeypatch) -> None:
    monkeypatch.setenv("RELEASE_NAMESPACE", "osac")
    for field, value in settings().items():
        monkeypatch.setenv(field, value)
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "has_live_clusters", lambda: pytest.fail("live check was called"))
    monkeypatch.setattr(sys, "argv", [str(SCRIPT), "--check-unchanged"])
    assert guard.main() == 0


def test_hook_checks_unchanged_settings_before_token_acquisition() -> None:
    hook = (SCRIPT.parents[1] / "templates/hooks/validate-caas-dns-settings.yaml").read_text()
    assert hook.index("--check-unchanged") < hook.index("get_fulfillment_access_token")


def test_missing_previous_settings_with_live_clusters_fails_closed() -> None:
    with pytest.raises(RuntimeError, match="previous CaaS DNS settings"):
        guard.validate_settings(None, settings(), live_clusters=True)


def test_read_previous_settings_accepts_not_found_and_uses_effective_defaults(monkeypatch) -> None:
    class Result:
        returncode = 1
        stderr = "Error from server (NotFound): configmaps \"cluster-fulfillment-ig\" not found"
        stdout = ""

    monkeypatch.setattr(guard.subprocess, "run", lambda *args, **kwargs: Result())
    assert guard.read_previous_settings("osac") is None


def test_live_cluster_probe_uses_private_api_and_bearer_token(monkeypatch) -> None:
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def read(self):
            return b'{"items":[{"id":"cluster-1"}]}'

    seen = {}

    def fake_open(request, **kwargs):
        seen["url"] = request.full_url
        seen["auth"] = request.get_header("Authorization")
        return Response()

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setenv("AUTH_TOKEN", "test-token")
    monkeypatch.setattr(guard.urllib.request, "urlopen", fake_open)

    assert guard.has_live_clusters() is True
    assert seen["url"].startswith("https://fulfillment-internal-api:8001/api/private/v1/clusters?")
    assert seen["auth"] == "Bearer test-token"


def test_live_cluster_probe_fails_closed_without_credentials(monkeypatch) -> None:
    monkeypatch.delenv("FULFILLMENT_URL", raising=False)
    monkeypatch.delenv("AUTH_TOKEN", raising=False)
    with pytest.raises(RuntimeError, match="credentials"):
        guard.has_live_clusters()


def test_capabilities_probe_uses_public_api_and_detects_caas(monkeypatch) -> None:
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def read(self):
            return b'{"enabledServices":["SERVICE_TIER_VMAAS","SERVICE_TIER_CAAS"]}'

    seen = {}

    def fake_open(request, **_kwargs):
        seen["url"] = request.full_url
        return Response()

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setattr(guard.urllib.request, "urlopen", fake_open)

    assert guard.caas_enabled() is True
    assert seen["url"].endswith("/api/fulfillment/v1/capabilities")
    assert seen["url"].startswith("https://fulfillment-internal-api:8001")


def test_capabilities_probe_reports_caas_disabled(monkeypatch) -> None:
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def read(self):
            return b'{"enabledServices":["SERVICE_TIER_VMAAS"]}'

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setattr(guard.urllib.request, "urlopen", lambda *_args, **_kwargs: Response())

    assert guard.caas_enabled() is False


def test_capabilities_probe_fails_closed_when_unreadable(monkeypatch) -> None:
    def fake_open(*_args, **_kwargs):
        raise guard.urllib.error.URLError("connection refused")

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setattr(guard.urllib.request, "urlopen", fake_open)

    with pytest.raises(RuntimeError, match="no reachable Fulfillment API endpoint"):
        guard.caas_enabled()


def first_enablement_env(monkeypatch) -> None:
    monkeypatch.setenv("RELEASE_NAMESPACE", "osac")
    for field, value in settings().items():
        monkeypatch.setenv(field, value)
    monkeypatch.delenv("PROPOSED_CAAS_ENABLED", raising=False)
    monkeypatch.setattr(sys, "argv", [str(SCRIPT)])


def test_first_enablement_skips_cluster_probe_when_caas_is_disabled(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: None)
    monkeypatch.setattr(guard, "caas_enabled", lambda: False)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: pytest.fail("live check was called"))

    assert guard.main() == 0


def test_first_enablement_fails_closed_when_caas_is_enabled_and_list_fails(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: None)
    monkeypatch.setattr(guard, "caas_enabled", lambda: True)

    def fail():
        raise RuntimeError("could not list Clusters through the Fulfillment API")

    monkeypatch.setattr(guard, "has_live_clusters", fail)

    assert guard.main() == 1


def test_enabled_caas_probes_clusters_with_previous_settings(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("DNS_CLASS", "dns.noop.dns")
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "caas_enabled", lambda: True)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: True)

    assert guard.main() == 1


def test_previous_settings_skip_cluster_probe_when_caas_is_disabled(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("DNS_CLASS", "dns.noop.dns")
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "caas_enabled", lambda: False)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: pytest.fail("live check was called"))

    assert guard.main() == 0


def test_disabling_caas_with_live_clusters_fails_closed(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("PROPOSED_CAAS_ENABLED", "false")
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "caas_enabled", lambda: True)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: True)

    assert guard.main() == 1


def test_disabling_caas_with_unchanged_settings_still_checks_clusters(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("PROPOSED_CAAS_ENABLED", "false")
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "caas_enabled", lambda: True)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: True)

    assert guard.main() == 1


def test_disabling_caas_without_clusters_passes(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("PROPOSED_CAAS_ENABLED", "false")
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())
    monkeypatch.setattr(guard, "caas_enabled", lambda: True)
    monkeypatch.setattr(guard, "has_live_clusters", lambda: False)

    assert guard.main() == 0


def test_check_unchanged_defers_when_disabling_caas(monkeypatch) -> None:
    first_enablement_env(monkeypatch)
    monkeypatch.setenv("PROPOSED_CAAS_ENABLED", "false")
    monkeypatch.setattr(sys, "argv", [str(SCRIPT), "--check-unchanged"])
    monkeypatch.setattr(guard, "read_previous_settings", lambda _namespace: settings())

    assert guard.main() == 2


def test_empty_capabilities_response_fails_closed(monkeypatch) -> None:
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def read(self):
            return b""

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setattr(guard.urllib.request, "urlopen", lambda *_args, **_kwargs: Response())

    with pytest.raises(RuntimeError, match="capabilities"):
        guard.caas_enabled()


def test_empty_cluster_list_response_fails_closed(monkeypatch) -> None:
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def read(self):
            return b""

    monkeypatch.setenv("FULFILLMENT_URL", "https://fulfillment-internal-api:8001")
    monkeypatch.setenv("AUTH_TOKEN", "token")
    monkeypatch.setattr(guard.urllib.request, "urlopen", lambda *_args, **_kwargs: Response())

    with pytest.raises(RuntimeError, match="list Clusters"):
        guard.has_live_clusters()
