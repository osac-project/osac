"""Load and validate the conformance configuration."""

from __future__ import annotations

import os
import re
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any
from urllib.parse import urlparse

from tests.conformance import yamlio
from tests.conformance.errors import ConfigError


@dataclass(frozen=True)
class Config:
    path: Path
    profiles: tuple[str, ...]
    target_namespace: str
    target_kubeconfig: Path
    target_api_url: str
    target_token_file: Path
    target_public_token_file: Path | None
    target_tenant2_token_file: Path | None
    environment: Mapping[str, str]
    target_public_api_url: str | None = None


def _mapping(value: object, name: str, checks: list[str]) -> Mapping[str, Any] | None:
    if not isinstance(value, Mapping):
        checks.append(f"{name} must be a mapping")
        return None
    return value


def _string(value: object, name: str, checks: list[str]) -> str | None:
    if not isinstance(value, str) or not value:
        checks.append(f"{name} must be a non-empty string")
        return None
    return value


def _path(value: object, name: str, checks: list[str]) -> Path | None:
    text = _string(value, name, checks)
    if text is None:
        return None
    if ".." in Path(text).parts:
        checks.append(f"{name} must not contain parent-directory traversal")
        return None
    return Path(os.path.normpath(text))


def _url(value: object, name: str, checks: list[str]) -> str | None:
    text = _string(value, name, checks)
    if text is None:
        return None
    try:
        parsed = urlparse(text)
        hostname = parsed.hostname
    except ValueError:
        hostname = None
    if not hostname:
        # A malformed URL would otherwise escape as a ValueError from every
        # later reader, including the redactor on the error path.
        checks.append(f"{name} must be an absolute URL with a host")
        return None
    if parsed.scheme != "https":
        # The E2E clients build https:// addresses, so accepting another scheme
        # would silently send the run to a different transport.
        checks.append(f"{name} must use https")
        return None
    try:
        _ = parsed.port
    except ValueError:
        checks.append(f"{name} must have a valid port")
        return None
    return text


_PUBLIC_API_PROFILES = {"vm", "baremetal", "networking"}


def _profiles(value: object, checks: list[str]) -> tuple[str, ...]:
    if value is None:
        return ("generic",)
    if not isinstance(value, list) or any(not isinstance(item, str) or not item for item in value):
        checks.append("profiles must be a list of non-empty strings")
        return ()
    ordered: list[str] = []
    for item in value:
        if item not in ordered:
            ordered.append(item)
    return tuple(ordered)


_ENVIRONMENT_NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")

# The target section is the only place these are configured. Keeping them out
# of ``environment`` means the hub and namespace the release check verified are
# the ones the E2E fixtures use: nothing later in the child environment can
# point the run at a different target.
_RESERVED_ENVIRONMENT = {
    "KUBECONFIG": "target.kubeconfig",
    "OSAC_NAMESPACE": "target.namespace",
    "OSAC_FULFILLMENT_ADDRESS": "target.publicApiURL",
    "OSAC_FULFILLMENT_PRIVATE_ADDRESS": "target.apiURL",
}


def _environment(value: object, checks: list[str]) -> dict[str, str]:
    """Read extra child-process environment entries, rejecting runner internals."""
    if value is None:
        return {}
    if not isinstance(value, Mapping):
        checks.append("environment must be a mapping")
        return {}
    environment: dict[str, str] = {}
    for key, item in value.items():
        if not isinstance(key, str) or not _ENVIRONMENT_NAME.fullmatch(key):
            checks.append("environment keys must be valid environment variable names")
            continue
        if key.startswith("OSAC_CONFORMANCE_"):
            checks.append(f"environment must not set the internal variable {key}")
            continue
        if key in _RESERVED_ENVIRONMENT:
            checks.append(f"environment must not set {key}; set {_RESERVED_ENVIRONMENT[key]} instead")
            continue
        if not isinstance(item, str):
            checks.append(f"environment.{key} must be a string")
            continue
        environment[key] = item
    return environment


def _distinct_token_files(files: Mapping[str, Path | None], checks: list[str]) -> None:
    """Reject token files that cannot hold distinct identities.

    The isolation checks compare two tenant-scoped clients. Reusing a file, or
    copying the same token into two files, silently gives both sides the same
    identity and invalidates those checks. Contents are compared only when the
    files are readable here; a missing file is reported when it is used.
    """
    seen_paths: dict[Path, str] = {}
    seen_tokens: dict[str, str] = {}
    for name, token_path in files.items():
        if token_path is None:
            continue
        if token_path in seen_paths:
            checks.append(
                f"{name} must differ from {seen_paths[token_path]}; "
                "the cross-tenant isolation checks need two distinct identities"
            )
            continue
        seen_paths[token_path] = name
        try:
            token = token_path.read_text().strip()
        except (OSError, UnicodeDecodeError):
            continue
        if not token:
            continue
        if token in seen_tokens:
            checks.append(
                f"{name} must not repeat the token in {seen_tokens[token]}; "
                "the cross-tenant isolation checks need two distinct identities"
            )
            continue
        seen_tokens[token] = name


def load_config(path: Path) -> Config:
    checks: list[str] = []
    try:
        text = path.read_text()
    except FileNotFoundError:
        raise ConfigError([f"{path} does not exist"]) from None
    except OSError as exc:
        raise ConfigError([f"{path} cannot be read: {exc}"]) from None
    raw = yamlio.loads(text, str(path))

    document = _mapping(raw, str(path), checks)
    if document is None:
        raise ConfigError(checks)

    profiles = _profiles(document.get("profiles"), checks)
    target = _mapping(document.get("target"), "target", checks)
    namespace = "osac"
    if target is not None:
        if target.get("namespace") is not None:
            parsed_namespace = _string(target.get("namespace"), "target.namespace", checks)
            if parsed_namespace is not None:
                namespace = parsed_namespace
        kubeconfig = _path(target.get("kubeconfig"), "target.kubeconfig", checks)
        api_url = _url(target.get("apiURL"), "target.apiURL", checks)
        public_api_url = None
        if target.get("publicApiURL") is not None:
            public_api_url = _url(target.get("publicApiURL"), "target.publicApiURL", checks)
        elif api_url is not None and any(profile in _PUBLIC_API_PROFILES for profile in profiles):
            checks.append("target.publicApiURL is required for the vm, baremetal, and networking profiles")
        token_file = _path(target.get("tokenFile"), "target.tokenFile", checks)
        public_token_file = None
        if target.get("publicTokenFile") is not None:
            public_token_file = _path(target.get("publicTokenFile"), "target.publicTokenFile", checks)
        tenant2_token_file = None
        if target.get("tenant2TokenFile") is not None:
            tenant2_token_file = _path(target.get("tenant2TokenFile"), "target.tenant2TokenFile", checks)
    else:
        kubeconfig = api_url = token_file = public_token_file = tenant2_token_file = None  # type: ignore[assignment]
        public_api_url = None

    _distinct_token_files(
        {
            "target.tokenFile": token_file,
            "target.publicTokenFile": public_token_file,
            "target.tenant2TokenFile": tenant2_token_file,
        },
        checks,
    )
    environment = _environment(document.get("environment"), checks)

    if checks:
        raise ConfigError(checks)

    assert namespace
    assert kubeconfig is not None and api_url is not None and token_file is not None
    if public_api_url is None:
        public_api_url = api_url
    return Config(
        path=path,
        profiles=profiles,
        target_namespace=namespace,
        target_kubeconfig=kubeconfig,
        target_api_url=api_url,
        target_token_file=token_file,
        target_public_token_file=public_token_file,
        target_tenant2_token_file=tenant2_token_file,
        environment=environment,
        target_public_api_url=public_api_url,
    )
