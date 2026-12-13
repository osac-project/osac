"""Agreement between the configured, installed, and suite image releases."""

from __future__ import annotations

import json
from collections.abc import Callable, Mapping
from pathlib import Path

from tests.conformance.config import Config
from tests.conformance.errors import ConfigError
from tests.conformance.image import SUITE_IMAGE_RELEASE_ENV, SUITE_IMAGE_RELEASE_LABEL
from tests.e2e.core.runner import run

UMBRELLA_CHART_NAME = "osac"

# The osac umbrella chart publishes its version in this non-secret ConfigMap.
# Reading the Helm release Secret instead would need list on every Secret in the
# namespace; this named object needs get only.
RELEASE_INFO_CONFIG_MAP = "osac-release-info"
_CHART_KEY = "chart"
_VERSION_KEY = "version"

SKIP_RELEASE_CHECK_FLAG = "--skip-release-check"
_SKIP_HINT = (
    f"re-run with {SKIP_RELEASE_CHECK_FLAG} to skip the release check and run anyway "
    "(development images only; tests may fail or misreport against a different OSAC release)"
)


def installed_release(kubeconfig: Path, namespace: str, *, run_command: Callable[..., str] | None = None) -> str:
    """The deployed OSAC umbrella chart version from the release-info ConfigMap."""
    command = run_command or run
    try:
        output = command(
            "kubectl",
            "--kubeconfig",
            str(kubeconfig),
            "get",
            "configmap",
            RELEASE_INFO_CONFIG_MAP,
            "-n",
            namespace,
            "-o",
            "json",
            timeout=60,
        )
    except Exception as exc:
        detail = str(exc)
        message = f"cannot read the OSAC release installed in namespace {namespace!r}: {detail}"
        if "forbidden" in detail.lower():
            message += f"; the release check needs get on configmap {RELEASE_INFO_CONFIG_MAP!r} in that namespace"
        elif "not found" in detail.lower() or "notfound" in detail.lower():
            message += f"; the installed chart may predate the {RELEASE_INFO_CONFIG_MAP!r} ConfigMap"
        raise ConfigError([message]) from None
    return _release_from_configmap(output, namespace)


def _release_from_configmap(output: str, namespace: str) -> str:
    try:
        document = json.loads(output)
    except json.JSONDecodeError as exc:
        raise ConfigError([f"cannot read the OSAC release metadata in namespace {namespace!r}: {exc}"]) from None
    if not isinstance(document, Mapping):
        raise ConfigError([f"the {RELEASE_INFO_CONFIG_MAP!r} object in namespace {namespace!r} is not a ConfigMap"])
    data = document.get("data")
    if not isinstance(data, Mapping):
        raise ConfigError([f"the ConfigMap {RELEASE_INFO_CONFIG_MAP!r} in namespace {namespace!r} has no data"])
    chart = data.get(_CHART_KEY)
    if chart != UMBRELLA_CHART_NAME:
        raise ConfigError(
            [
                f"the ConfigMap {RELEASE_INFO_CONFIG_MAP!r} in namespace {namespace!r} records chart {chart!r}, "
                f"expected {UMBRELLA_CHART_NAME!r}"
            ]
        )
    version = data.get(_VERSION_KEY)
    if not isinstance(version, str) or not version:
        raise ConfigError(
            [f"the ConfigMap {RELEASE_INFO_CONFIG_MAP!r} in namespace {namespace!r} has no {_VERSION_KEY!r} entry"]
        )
    return version


def verify_releases(config: Config, suite_image_release: str, *, run_command: Callable[..., str] | None = None) -> str:
    """Return the installed release, or raise ConfigError unless it matches the image.

    The installed release is the ground truth, read from the target namespace.
    The suite image release must name the same release.
    """
    try:
        installed = installed_release(config.target_kubeconfig, config.target_namespace, run_command=run_command)
    except ConfigError as exc:
        raise ConfigError([*exc.checks, _SKIP_HINT]) from None
    checks: list[str] = []
    if not suite_image_release:
        checks.append(
            f"the suite image release is unknown: set {SUITE_IMAGE_RELEASE_ENV} or label the image "
            f"{SUITE_IMAGE_RELEASE_LABEL}; the OSAC release installed in namespace "
            f"{config.target_namespace!r} is {installed!r}"
        )
    elif installed != suite_image_release:
        checks.append(
            f"the suite image release {suite_image_release!r} does not match the OSAC release "
            f"installed in namespace {config.target_namespace!r}: {installed!r}"
        )
    if checks:
        checks.append(_SKIP_HINT)
        raise ConfigError(checks)
    return installed
