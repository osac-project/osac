"""Contract tests for the release agreement between configuration, image, and target."""

from __future__ import annotations

import base64
import gzip
import json
from collections.abc import Callable
from dataclasses import replace
from pathlib import Path

import pytest

from tests.conformance.config import Config
from tests.conformance.errors import ConfigError
from tests.conformance.release import SKIP_RELEASE_CHECK_FLAG, installed_release, verify_releases
from tests.conformance.testing import make_config

_KUBECONFIG = make_config(Path("/config")).target_kubeconfig
_NAMESPACE = "osac"


def _config(release: str = "0.0.1", namespace: str = _NAMESPACE) -> Config:
    return replace(make_config(Path("/config")), osac_release=release, target_namespace=namespace)


def _secret(encoded: str, release: str = "osac") -> dict[str, object]:
    return {"metadata": {"name": f"sh.helm.release.v1.{release}.v1"}, "data": {"release": encoded}}


def _release_secret(
    chart: str = "osac", version: str = "0.0.1", *, layers: int = 2, release: str = "osac", include_name: bool = True
) -> dict[str, object]:
    document: dict[str, object] = {"version": 1, "chart": {"metadata": {"name": chart, "version": version}}}
    if include_name:
        document["name"] = release
    encoded = base64.b64encode(gzip.compress(json.dumps(document).encode()))
    if layers == 2:
        encoded = base64.b64encode(encoded)
    return _secret(encoded.decode(), release)


def _kubectl(
    *secrets: dict[str, object], calls: list[tuple[tuple[str, ...], dict[str, object]]] | None = None
) -> Callable[..., str]:
    def fake(*args: str, **kwargs: object) -> str:
        if calls is not None:
            calls.append((args, kwargs))
        return json.dumps({"items": list(secrets)})

    return fake


def test_reads_the_umbrella_chart_version() -> None:
    calls: list[tuple[tuple[str, ...], dict[str, object]]] = []

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_release_secret(), calls=calls)) == "0.0.1"

    command, options = calls[0]
    assert command == (
        "kubectl",
        "--kubeconfig",
        str(_KUBECONFIG),
        "get",
        "secrets",
        "-n",
        _NAMESPACE,
        "-l",
        "owner=helm,status=deployed",
        "-o",
        "json",
    )
    assert options == {"timeout": 60}


def test_decodes_a_single_base64_layer() -> None:
    secret = _release_secret(layers=1)

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(secret)) == "0.0.1"


def test_ignores_other_charts() -> None:
    other = _release_secret(chart="osac-ui", version="9.9.9")

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(other, _release_secret())) == "0.0.1"


def test_no_deployed_umbrella_release_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl())

    message = str(raised.value)
    assert "osac" in message
    assert _NAMESPACE in message


def test_two_deployed_umbrella_releases_are_a_configuration_error() -> None:
    secrets = [_release_secret(version="0.0.7", release="osac"), _release_secret(version="0.0.7", release="osac-next")]

    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(*secrets))

    message = str(raised.value)
    assert "more than one" in message
    assert "'osac'" in message and "'osac-next'" in message
    assert "0.0.7" in message


def test_two_releases_without_a_document_name_use_the_secret_name() -> None:
    secrets = [
        _release_secret(version="0.0.7", release="osac"),
        _release_secret(version="0.0.7", release="osac-next", include_name=False),
    ]

    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(*secrets))

    assert "'osac-next'" in str(raised.value)


def test_a_secret_without_a_release_payload_is_skipped() -> None:
    empty = _secret("", release="osac-old")

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(empty, _release_secret())) == "0.0.1"


def test_kubectl_failure_is_a_configuration_error() -> None:
    def fake(*_args: str, **_kwargs: object) -> str:
        raise RuntimeError("forbidden: cannot list secrets")

    with pytest.raises(ConfigError, match="forbidden"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=fake)


def test_kubectl_output_that_is_not_json_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="cannot read the Helm releases"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=lambda *_args, **_kwargs: "Warning: not json")


def test_items_that_are_not_a_list_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="no items list"):
        installed_release(
            _KUBECONFIG, _NAMESPACE, run_command=lambda *_args, **_kwargs: json.dumps({"items": {"a": 1}})
        )


def test_malformed_release_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_secret("bm90IGpzb24=")))

    message = str(raised.value)
    assert "1 deployed release payload could not be decoded" in message
    assert "sh.helm.release.v1.osac.v1" in message


def test_truncated_release_payload_is_a_configuration_error() -> None:
    document = {"name": "osac", "chart": {"metadata": {"name": "osac", "version": "0.0.1"}}}
    compressed = gzip.compress(json.dumps(document).encode())
    encoded = base64.b64encode(compressed[: len(compressed) // 2]).decode()

    with pytest.raises(ConfigError, match="could not be decoded"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_secret(encoded)))


def test_undecodable_unrelated_release_does_not_block_the_umbrella_release() -> None:
    malformed = _secret("bm90IGpzb24=", release="other")

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(malformed, _release_secret())) == "0.0.1"


def test_release_that_is_not_a_mapping_is_a_configuration_error() -> None:
    encoded = base64.b64encode(gzip.compress(b"[1, 2]")).decode()

    with pytest.raises(ConfigError, match="could not be decoded"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_secret(encoded)))


def test_matching_releases_pass() -> None:
    calls: list[tuple[tuple[str, ...], dict[str, object]]] = []

    verify_releases(_config(), "0.0.1", run_command=_kubectl(_release_secret(), calls=calls))

    assert calls[0][0][2] == str(_config().target_kubeconfig)


def test_configuration_and_installed_mismatch_names_both() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.2"), "0.0.2", run_command=_kubectl(_release_secret(version="0.0.1")))

    message = str(raised.value)
    assert "0.0.2" in message and "0.0.1" in message
    assert _NAMESPACE in message


def test_configuration_and_suite_image_mismatch_names_both() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.2"), "sha-commit", run_command=_kubectl(_release_secret(version="0.0.2")))

    message = str(raised.value)
    assert "0.0.2" in message and "sha-commit" in message


def test_every_mismatch_is_reported() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.3"), "0.0.2", run_command=_kubectl(_release_secret(version="0.0.1")))

    checks = raised.value.checks
    assert any("does not match the OSAC release installed" in check and "'0.0.1'" in check for check in checks)
    assert any("does not match the suite image release" in check and "'0.0.2'" in check for check in checks)
    assert any(check.startswith(f"re-run with {SKIP_RELEASE_CHECK_FLAG}") for check in checks)


def test_unknown_suite_image_release_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config(), "", run_command=_kubectl(_release_secret()))

    message = str(raised.value)
    assert "OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE" in message
    assert "org.osac.conformance.release" in message
    assert SKIP_RELEASE_CHECK_FLAG in message


def test_forbidden_secret_access_mentions_the_required_permission() -> None:
    def fail(*_args: object, **_kwargs: object) -> str:
        raise RuntimeError(
            'secrets is forbidden: User "system:serviceaccount:osac:conformance" '
            'cannot list resource "secrets" in API group "" in the namespace "osac"'
        )

    with pytest.raises(ConfigError) as raised:
        verify_releases(_config(), "0.0.1", run_command=fail)

    message = str(raised.value)
    assert "get and list on secrets" in message
    assert SKIP_RELEASE_CHECK_FLAG in message


def test_an_unreadable_installed_release_mentions_the_skip_flag() -> None:
    def fail(*_args: object, **_kwargs: object) -> str:
        raise RuntimeError("kubectl unavailable")

    with pytest.raises(ConfigError) as raised:
        verify_releases(_config(), "0.0.1", run_command=fail)

    message = str(raised.value)
    assert "cannot read the OSAC release installed" in message
    assert SKIP_RELEASE_CHECK_FLAG in message
