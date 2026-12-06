"""Contract tests for the release agreement between configuration, image, and target."""

from __future__ import annotations

import json
from collections.abc import Callable
from dataclasses import replace
from pathlib import Path

import pytest

from tests.conformance.config import Config
from tests.conformance.errors import ConfigError
from tests.conformance.release import (
    RELEASE_INFO_CONFIG_MAP,
    SKIP_RELEASE_CHECK_FLAG,
    installed_release,
    verify_releases,
)
from tests.conformance.testing import make_config

_KUBECONFIG = make_config(Path("/config")).target_kubeconfig
_NAMESPACE = "osac"


def _config(release: str = "0.0.1", namespace: str = _NAMESPACE) -> Config:
    return replace(make_config(Path("/config")), osac_release=release, target_namespace=namespace)


def _configmap(
    chart: object = "osac", version: object = "0.0.1", *, name: str = RELEASE_INFO_CONFIG_MAP
) -> dict[str, object]:
    return {"metadata": {"name": name}, "data": {"chart": chart, "version": version}}


def _kubectl(
    document: object, calls: list[tuple[tuple[str, ...], dict[str, object]]] | None = None
) -> Callable[..., str]:
    def fake(*args: str, **kwargs: object) -> str:
        if calls is not None:
            calls.append((args, kwargs))
        return json.dumps(document)

    return fake


def test_reads_the_release_from_the_named_configmap() -> None:
    calls: list[tuple[tuple[str, ...], dict[str, object]]] = []

    assert installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_configmap(), calls=calls)) == "0.0.1"

    command, options = calls[0]
    assert command == (
        "kubectl",
        "--kubeconfig",
        str(_KUBECONFIG),
        "get",
        "configmap",
        RELEASE_INFO_CONFIG_MAP,
        "-n",
        _NAMESPACE,
        "-o",
        "json",
    )
    assert options == {"timeout": 60}


def test_a_missing_configmap_names_the_predating_chart() -> None:
    def fake(*_args: str, **_kwargs: object) -> str:
        raise RuntimeError(f'Error from server (NotFound): configmaps "{RELEASE_INFO_CONFIG_MAP}" not found')

    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=fake)

    message = str(raised.value)
    assert RELEASE_INFO_CONFIG_MAP in message
    assert "predate" in message


def test_forbidden_configmap_access_mentions_the_required_permission() -> None:
    def fake(*_args: str, **_kwargs: object) -> str:
        raise RuntimeError(
            'configmaps "osac-release-info" is forbidden: User '
            '"system:serviceaccount:osac:conformance" cannot get resource "configmaps"'
        )

    with pytest.raises(ConfigError) as raised:
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=fake)

    message = str(raised.value)
    assert f"get on configmap {RELEASE_INFO_CONFIG_MAP!r}" in message


def test_kubectl_failure_is_a_configuration_error() -> None:
    def fake(*_args: str, **_kwargs: object) -> str:
        raise RuntimeError("connection refused")

    with pytest.raises(ConfigError, match="cannot read the OSAC release installed"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=fake)


def test_output_that_is_not_json_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="cannot read the OSAC release metadata"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=lambda *_args, **_kwargs: "not json")


def test_output_that_is_not_a_mapping_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="is not a ConfigMap"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=lambda *_args, **_kwargs: json.dumps([]))


def test_configmap_without_data_is_a_configuration_error() -> None:
    document = {"metadata": {"name": RELEASE_INFO_CONFIG_MAP}}

    with pytest.raises(ConfigError, match="has no data"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(document))


def test_configmap_for_a_different_chart_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="expected 'osac'"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_configmap(chart="osac-ui", version="9.9.9")))


def test_configmap_without_a_version_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError, match="has no 'version' entry"):
        installed_release(_KUBECONFIG, _NAMESPACE, run_command=_kubectl(_configmap(version=None)))


def test_matching_releases_pass() -> None:
    calls: list[tuple[tuple[str, ...], dict[str, object]]] = []

    verify_releases(_config(), "0.0.1", run_command=_kubectl(_configmap(), calls=calls))

    assert calls[0][0][2] == str(_config().target_kubeconfig)


def test_configuration_and_installed_mismatch_names_both() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.2"), "0.0.2", run_command=_kubectl(_configmap(version="0.0.1")))

    message = str(raised.value)
    assert "0.0.2" in message and "0.0.1" in message
    assert _NAMESPACE in message


def test_configuration_and_suite_image_mismatch_names_both() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.2"), "sha-commit", run_command=_kubectl(_configmap(version="0.0.2")))

    message = str(raised.value)
    assert "0.0.2" in message and "sha-commit" in message


def test_every_mismatch_is_reported() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config("0.0.3"), "0.0.2", run_command=_kubectl(_configmap(version="0.0.1")))

    checks = raised.value.checks
    assert any("does not match the OSAC release installed" in check and "'0.0.1'" in check for check in checks)
    assert any("does not match the suite image release" in check and "'0.0.2'" in check for check in checks)
    assert any(check.startswith(f"re-run with {SKIP_RELEASE_CHECK_FLAG}") for check in checks)


def test_unknown_suite_image_release_is_a_configuration_error() -> None:
    with pytest.raises(ConfigError) as raised:
        verify_releases(_config(), "", run_command=_kubectl(_configmap()))

    message = str(raised.value)
    assert "OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE" in message
    assert "org.osac.conformance.release" in message
    assert SKIP_RELEASE_CHECK_FLAG in message


def test_an_unreadable_installed_release_mentions_the_skip_flag() -> None:
    def fail(*_args: object, **_kwargs: object) -> str:
        raise RuntimeError("kubectl unavailable")

    with pytest.raises(ConfigError) as raised:
        verify_releases(_config(), "0.0.1", run_command=fail)

    message = str(raised.value)
    assert "cannot read the OSAC release installed" in message
    assert SKIP_RELEASE_CHECK_FLAG in message
