"""Contract tests for resolving the suite image release identity."""

from __future__ import annotations

from collections.abc import Mapping
from pathlib import Path

import pytest

from tests.conformance import image
from tests.conformance.image import ImageReleaseConflict

_PODMAN_SOCKET = Path("/run/podman/podman.sock")
_DOCKER_SOCKET = Path("/var/run/docker.sock")

_RELEASE_LABEL = "org.osac.conformance.release"


@pytest.fixture(autouse=True)
def _without_release_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", raising=False)


def _inspect(monkeypatch: pytest.MonkeyPatch, payload: Mapping[str, object]) -> None:
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: payload)


def _no_container(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: None)


def _no_image_endpoint(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)


def _label_endpoint(monkeypatch: pytest.MonkeyPatch, payload: Mapping[str, object]) -> None:
    def fake_get(_socket_path: Path, path: str) -> Mapping[str, object] | None:
        return payload if "/images/" in path else None

    monkeypatch.setattr(image, "_get", fake_get)


def test_explicit_release_is_accepted_when_metadata_is_unreadable(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_container(monkeypatch)
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "0.0.1")

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_explicit_release_matching_the_label_is_accepted(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}})
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "0.0.1")

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_explicit_release_conflicting_with_the_label_is_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}})
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "0.0.2")

    with pytest.raises(ImageReleaseConflict, match=r"reports '0\.0\.1'"):
        image.suite_image_release(_PODMAN_SOCKET, container_id="id")


def test_explicit_release_conflicting_with_the_tag_is_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"ImageName": "ghcr.io/osac-project/osac-conformance:0.0.1"})
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "0.0.2")

    with pytest.raises(ImageReleaseConflict, match=r"reports '0\.0\.1'"):
        image.suite_image_release(_PODMAN_SOCKET, container_id="id")


def test_image_label_wins_over_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(
        monkeypatch,
        {"ImageName": "ghcr.io/osac-project/osac-conformance:dev", "Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}},
    )

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_tag_is_read_from_the_podman_image_name(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"ImageName": "ghcr.io/osac-project/osac-conformance:0.0.1"})

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_registry_port_is_not_taken_as_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"ImageName": "registry.example.test:5000/osac-conformance:0.0.2"})

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.2"


def test_registry_port_without_a_tag_is_not_a_release(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"ImageName": "registry.example.test:5000/osac-conformance"})

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == ""


def test_docker_reference_is_used_for_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"Config": {"Image": "ghcr.io/osac-project/osac-conformance:0.0.3"}})

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.3"


def test_the_label_is_looked_up_by_the_immutable_image_id(monkeypatch: pytest.MonkeyPatch) -> None:
    paths: list[str] = []
    payload = {"Image": "sha256:immutable", "ImageName": "ghcr.io/osac-project/osac-conformance:dev"}

    def fake_get(_socket_path: Path, path: str) -> Mapping[str, object] | None:
        paths.append(path)
        return {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}} if "/images/" in path else None

    _inspect(monkeypatch, payload)
    monkeypatch.setattr(image, "_get", fake_get)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"
    assert any("sha256%3Aimmutable" in path for path in paths)
    assert not any("osac-conformance" in path for path in paths)


def test_unknown_release_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"ImageName": "osac-conformance"})
    _no_image_endpoint(monkeypatch)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == ""


def test_image_endpoint_label_wins_over_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Image": "sha256:id", "Config": {"Image": "ghcr.io/osac-project/osac-conformance:dev"}})
    _label_endpoint(monkeypatch, {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}})

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.1"


def test_image_id_reference_is_not_a_release(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Config": {"Image": "sha256:9f2c1b"}})
    _no_image_endpoint(monkeypatch)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == ""


def test_unreachable_container_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _no_container(monkeypatch)

    assert image.suite_image_release(Path("/nonexistent.sock"), container_id="id") == ""


def test_image_endpoint_failure_falls_back_to_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Image": "sha256:id", "Config": {"Image": "osac-conformance:0.0.4"}})

    def fail(*_args: object, **_kwargs: object) -> None:
        raise OSError("image endpoint unavailable")

    monkeypatch.setattr(image, "_get", fail)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.4"


def test_image_endpoint_top_level_labels_are_read(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(
        monkeypatch, {"Image": "sha256:id", "Config": {"Image": "ghcr.io/osac-project/osac-conformance@sha256:abc"}}
    )
    _label_endpoint(monkeypatch, {"Labels": {_RELEASE_LABEL: "0.0.5"}})

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.5"


def test_container_without_a_reference_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _inspect(monkeypatch, {"Config": {}})
    _no_image_endpoint(monkeypatch)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == ""


def test_whitespace_release_setting_is_ignored(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "   ")
    _no_image_endpoint(monkeypatch)
    _inspect(monkeypatch, {"ImageName": "osac-conformance:0.0.6"})

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.6"


def test_a_later_socket_supplies_the_release(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(image, "runtime_sockets", lambda _explicit=None: (_PODMAN_SOCKET, _DOCKER_SOCKET))
    payload = {"ImageName": "ghcr.io/osac-project/osac-conformance:0.0.7"}

    def inspect(socket_path: Path, _container_id: str) -> Mapping[str, object] | None:
        return None if socket_path == _PODMAN_SOCKET else payload

    monkeypatch.setattr(image, "container_inspect", inspect)
    _no_image_endpoint(monkeypatch)

    assert image.suite_image_release(None, container_id="id") == "0.0.7"
