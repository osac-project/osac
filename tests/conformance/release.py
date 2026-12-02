"""Agreement between the configured, installed, and suite image releases."""

from __future__ import annotations

import base64
import binascii
import gzip
import json
import zlib
from collections.abc import Callable, Mapping
from pathlib import Path
from typing import Any

from tests.conformance.config import Config
from tests.conformance.errors import ConfigError
from tests.conformance.image import SUITE_IMAGE_RELEASE_ENV, SUITE_IMAGE_RELEASE_LABEL
from tests.e2e.core.runner import run

UMBRELLA_CHART_NAME = "osac"

_HELM_SELECTOR = "owner=helm,status=deployed"
_GZIP_MAGIC = b"\x1f\x8b"

SKIP_RELEASE_CHECK_FLAG = "--skip-release-check"
_SKIP_HINT = (
    f"re-run with {SKIP_RELEASE_CHECK_FLAG} to skip the release check and run anyway "
    "(development images only; tests may fail or misreport against a different OSAC release)"
)


def installed_release(kubeconfig: Path, namespace: str, *, run_command: Callable[..., str] | None = None) -> str:
    """The deployed OSAC umbrella chart version in the target namespace."""
    command = run_command or run
    try:
        output = command(
            "kubectl",
            "--kubeconfig",
            str(kubeconfig),
            "get",
            "secrets",
            "-n",
            namespace,
            "-l",
            _HELM_SELECTOR,
            "-o",
            "json",
            timeout=60,
        )
    except Exception as exc:
        message = f"cannot read the OSAC release installed in namespace {namespace!r}: {exc}"
        if "forbidden" in str(exc).lower():
            message += "; the release check needs get and list on secrets in that namespace"
        raise ConfigError([message]) from None
    releases, undecodable = _umbrella_releases(output, namespace)
    releases = sorted(releases)
    if not releases:
        detail = ""
        if undecodable:
            noun = "payload" if len(undecodable) == 1 else "payloads"
            detail = f"; {len(undecodable)} deployed release {noun} could not be decoded ({undecodable[0]})"
        raise ConfigError(
            [
                f"no deployed Helm release (Secret driver) for chart {UMBRELLA_CHART_NAME!r} "
                f"found in namespace {namespace!r}{detail}"
            ]
        )
    if len(releases) > 1:
        listed = ", ".join(f"helm release {name!r} (version {version!r})" for version, name in releases)
        raise ConfigError(
            [
                f"more than one deployed Helm release for chart {UMBRELLA_CHART_NAME!r} "
                f"found in namespace {namespace!r}: {listed}"
            ]
        )
    return releases[0][0]


def verify_releases(config: Config, suite_image_release: str, *, run_command: Callable[..., str] | None = None) -> None:
    """Raise ConfigError unless the configured, installed, and image releases agree."""
    try:
        installed = installed_release(config.target_kubeconfig, config.target_namespace, run_command=run_command)
    except ConfigError as exc:
        raise ConfigError([*exc.checks, _SKIP_HINT]) from None
    checks: list[str] = []
    if config.osac_release != installed:
        checks.append(
            f"osacRelease {config.osac_release!r} does not match the OSAC release installed "
            f"in namespace {config.target_namespace!r}: {installed!r}"
        )
    if not suite_image_release:
        checks.append(
            f"osacRelease {config.osac_release!r} cannot be compared: the suite image release is unknown; "
            f"set {SUITE_IMAGE_RELEASE_ENV} or label the image {SUITE_IMAGE_RELEASE_LABEL}"
        )
    elif config.osac_release != suite_image_release:
        checks.append(
            f"osacRelease {config.osac_release!r} does not match the suite image release {suite_image_release!r}"
        )
    if checks:
        checks.append(_SKIP_HINT)
        raise ConfigError(checks)


def _umbrella_releases(output: str, namespace: str) -> tuple[list[tuple[str, str]], list[str]]:
    try:
        data = json.loads(output)
    except json.JSONDecodeError as exc:
        raise ConfigError([f"cannot read the Helm releases in namespace {namespace!r}: {exc}"]) from None
    items = data.get("items") if isinstance(data, Mapping) else None
    if not isinstance(items, list):
        raise ConfigError([f"cannot read the Helm releases in namespace {namespace!r}: no items list"])
    releases: list[tuple[str, str]] = []
    undecodable: list[str] = []
    for item in items:
        secret_data = item.get("data") if isinstance(item, Mapping) else None
        entry = secret_data.get("release") if isinstance(secret_data, Mapping) else None
        if not isinstance(entry, str) or not entry:
            continue
        try:
            identity = _release_identity(entry, item)
        except ValueError as exc:
            undecodable.append(f"{_secret_name(item)}: {exc}")
            continue
        if identity is None:
            continue
        chart, version, release = identity
        if chart == UMBRELLA_CHART_NAME:
            releases.append((version, release))
    return releases, undecodable


def _release_identity(encoded: str, item: Mapping[str, Any]) -> tuple[str, str, str] | None:
    document = _release_document(encoded)
    chart = document.get("chart")
    metadata = chart.get("metadata") if isinstance(chart, Mapping) else None
    if not isinstance(metadata, Mapping):
        return None
    name = metadata.get("name")
    version = metadata.get("version")
    if not isinstance(name, str) or not isinstance(version, str) or not version:
        return None
    release = document.get("name")
    if not isinstance(release, str) or not release:
        release = _secret_release_name(item)
    return name, version, release


def _secret_name(item: Mapping[str, Any]) -> str:
    metadata = item.get("metadata")
    name = metadata.get("name") if isinstance(metadata, Mapping) else None
    return name if isinstance(name, str) and name else "<unknown>"


def _secret_release_name(item: Mapping[str, Any]) -> str:
    name = _secret_name(item)
    # A Helm release secret is named ``sh.helm.release.v1.<release>.v<revision>``.
    if isinstance(name, str) and name.startswith("sh.helm.release.v1."):
        return name.removeprefix("sh.helm.release.v1.").rsplit(".v", 1)[0]
    return ""


def _release_document(encoded: str) -> Mapping[str, Any]:
    # Helm stores base64(gzip(json)); kubectl renders Secret data base64-encoded
    # again, so accept one or two layers and stop as soon as the payload is gzip.
    try:
        raw = encoded.encode()
        for _ in range(2):
            try:
                raw = base64.b64decode(raw, validate=True)
            except (binascii.Error, ValueError):
                break
            if raw.startswith(_GZIP_MAGIC):
                break
        if raw.startswith(_GZIP_MAGIC):
            raw = gzip.decompress(raw)
        document = json.loads(raw)
    except (binascii.Error, EOFError, gzip.BadGzipFile, json.JSONDecodeError, OSError, ValueError, zlib.error) as exc:
        raise ValueError(str(exc)) from None
    if not isinstance(document, Mapping):
        raise ValueError("the release is not a mapping")
    return document
