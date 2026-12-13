"""Read the suite image digest and release identity from the local container runtime.

The suite is not tied to one container runtime. Podman and Docker both expose
an HTTP API over a unix socket, so the lookups inspect the container the suite
runs in through whichever socket it can reach. Podman's libpod endpoint is
tried first, then the Docker-compatible endpoint that both runtimes serve.

An explicit ``OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST`` always wins for the digest.
The release identity is ``OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE`` first, then the
``org.osac.conformance.release`` image label, then the image tag. Both let an
operator answer without mounting a runtime socket at all.
"""

from __future__ import annotations

import http.client
import json
import os
import shutil
import socket
from collections.abc import Iterator, Mapping
from pathlib import Path
from typing import Any
from urllib.parse import quote

SUITE_IMAGE_RELEASE_ENV = "OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE"
SUITE_IMAGE_RELEASE_LABEL = "org.osac.conformance.release"

_RUNTIME_COMMANDS = ("podman", "docker")
_DEFAULT_SOCKETS = (Path("/run/podman/podman.sock"), Path("/var/run/docker.sock"))
_PODMAN_API = "/v4.0.0/libpod/containers/{container}/json"
_COMPAT_API = "/v1.40/containers/{container}/json"
_IMAGE_API = "/v1.40/images/{image}/json"


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: Path, timeout: float = 10.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self.socket_path = socket_path

    def connect(self) -> None:
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(self.socket_path))


def _get(socket_path: Path, path: str) -> Mapping[str, Any] | None:
    connection = _UnixConnection(socket_path)
    try:
        connection.request("GET", path)
        response = connection.getresponse()
        if response.status != 200:
            return None
        body = response.read()
    finally:
        connection.close()
    try:
        data = json.loads(body)
    except json.JSONDecodeError:
        return None
    return data if isinstance(data, Mapping) else None


def runtime_command() -> str | None:
    """The container CLI available locally, preferring podman."""
    for name in _RUNTIME_COMMANDS:
        if shutil.which(name) is not None:
            return name
    return None


def _environment_sockets(env: Mapping[str, str]) -> tuple[Path, ...]:
    """Unix sockets named by the runtime environment, in precedence order."""
    paths: list[Path] = []
    for name in ("CONTAINER_HOST", "DOCKER_HOST"):
        value = env.get(name, "")
        if value.startswith("unix://"):
            paths.append(Path(value.removeprefix("unix://")))
    xdg_runtime_dir = env.get("XDG_RUNTIME_DIR")
    if xdg_runtime_dir:
        paths.append(Path(xdg_runtime_dir) / "podman" / "podman.sock")
    return tuple(paths)


def runtime_sockets(explicit: Path | None = None, *, env: Mapping[str, str] | None = None) -> tuple[Path, ...]:
    """Candidate runtime sockets: the explicit one, else the runtime defaults."""
    if explicit is not None:
        return (explicit,)
    ordered: list[Path] = []
    for path in (*_environment_sockets(os.environ if env is None else env), *_DEFAULT_SOCKETS):
        if path not in ordered:
            ordered.append(path)
    return tuple(ordered)


def _repository_digest(socket_path: Path, reference: str) -> str:
    """The repo digest for an image reference, through the compatible API."""
    data = _get(socket_path, _IMAGE_API.format(image=quote(reference, safe="")))
    if data is None:
        return ""
    digests = data.get("RepoDigests")
    if not isinstance(digests, list):
        return ""
    for entry in digests:
        if isinstance(entry, str) and "@" in entry:
            return entry.rsplit("@", 1)[1]
    return ""


def _digest(data: Mapping[str, Any], socket_path: Path) -> str:
    name = data.get("ImageName")
    if isinstance(name, str) and "@" in name:
        return name.rsplit("@", 1)[1]
    # Podman's libpod inspect reports the resolved digest directly.
    digest = data.get("ImageDigest")
    if isinstance(digest, str) and digest:
        return digest
    # Docker-compatible inspect reports the image ID and the image reference.
    config = data.get("Config")
    reference = config.get("Image") if isinstance(config, Mapping) else None
    if isinstance(reference, str) and reference:
        if "@" in reference:
            return reference.rsplit("@", 1)[1]
        digest = _repository_digest(socket_path, reference)
        if digest:
            return digest
    # ``Image`` is the image ID, not a digest, so it is only a last resort.
    image_id = data.get("Image")
    if isinstance(image_id, str) and image_id:
        return image_id
    return ""


def container_inspect(socket_path: Path, container_id: str) -> Mapping[str, Any] | None:
    for path in (_PODMAN_API.format(container=container_id), _COMPAT_API.format(container=container_id)):
        data = _get(socket_path, path)
        if data is not None:
            return data
    return None


def _inspections(socket_path: Path | None, container_id: str | None) -> Iterator[tuple[Path, Mapping[str, Any]]]:
    container = container_id or socket.gethostname()
    for candidate in runtime_sockets(socket_path):
        try:
            data = container_inspect(candidate, container)
        except (OSError, http.client.HTTPException):
            continue
        if isinstance(data, Mapping):
            yield candidate, data


def suite_image_digest(socket_path: Path | None = None, *, container_id: str | None = None) -> str:
    explicit = os.environ.get("OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST", "")
    if explicit:
        return explicit
    for candidate, data in _inspections(socket_path, container_id):
        digest = _digest(data, candidate)
        if digest:
            return digest
    return ""


class ImageReleaseConflict(ValueError):
    """The explicit suite image release disagrees with the image's own metadata."""


def suite_image_release(socket_path: Path | None = None, *, container_id: str | None = None) -> str:
    """The suite image release: its label, else its tag, else the explicit setting.

    An explicit setting is accepted only when it agrees with readable image
    metadata, so a stale override cannot hide a mismatched image.
    """
    explicit = os.environ.get(SUITE_IMAGE_RELEASE_ENV, "").strip()
    metadata = _readable_release(socket_path, container_id)
    if explicit:
        if metadata and metadata != explicit:
            raise ImageReleaseConflict(
                f"{SUITE_IMAGE_RELEASE_ENV} is {explicit!r} but the suite image itself reports {metadata!r}"
            )
        return explicit
    return metadata


def _readable_release(socket_path: Path | None, container_id: str | None) -> str:
    for candidate, data in _inspections(socket_path, container_id):
        labelled = _image_release_label(candidate, data)
        if labelled:
            return labelled
        tag = _tag(_reference(data))
        if tag:
            return tag
    return ""


def _reference(data: Mapping[str, Any]) -> str:
    name = data.get("ImageName")
    if isinstance(name, str) and name:
        return name
    config = data.get("Config")
    reference = config.get("Image") if isinstance(config, Mapping) else None
    return reference if isinstance(reference, str) else ""


def _tag(reference: str) -> str:
    last = reference.rsplit("/", 1)[-1]
    if "@" in last or last.startswith("sha256:"):
        return ""
    _, separator, tag = last.rpartition(":")
    return tag if separator else ""


def _labels(data: Mapping[str, Any]) -> Mapping[str, Any]:
    config = data.get("Config")
    labels = config.get("Labels") if isinstance(config, Mapping) else None
    if not isinstance(labels, Mapping):
        labels = data.get("Labels")
    return labels if isinstance(labels, Mapping) else {}


def _image_release_label(socket_path: Path, data: Mapping[str, Any]) -> str:
    labelled = _labels(data).get(SUITE_IMAGE_RELEASE_LABEL)
    if isinstance(labelled, str) and labelled:
        return labelled
    image_id = data.get("Image")
    if not isinstance(image_id, str) or not image_id:
        return ""
    try:
        image = _get(socket_path, _IMAGE_API.format(image=quote(image_id, safe="")))
    except (OSError, http.client.HTTPException):
        return ""
    if not isinstance(image, Mapping):
        return ""
    labelled = _labels(image).get(SUITE_IMAGE_RELEASE_LABEL)
    return labelled if isinstance(labelled, str) else ""
