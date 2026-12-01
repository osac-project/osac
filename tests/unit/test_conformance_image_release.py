"""Contract tests for resolving the suite image release identity."""

from __future__ import annotations

from pathlib import Path

import pytest

from tests.conformance import image

_PODMAN_SOCKET = Path("/run/podman/podman.sock")
_DOCKER_SOCKET = Path("/var/run/docker.sock")

_RELEASE_LABEL = "org.osac.conformance.release"


def _without_release_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", raising=False)


def test_explicit_image_release_wins_over_the_socket(monkeypatch: pytest.MonkeyPatch) -> None:
    def unexpected(*_args: object, **_kwargs: object) -> None:
        raise AssertionError("the socket must not be read when the release is explicit")

    monkeypatch.setattr(image, "container_inspect", unexpected)
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "0.0.1")

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_image_label_wins_over_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {
            "ImageName": "ghcr.io/osac-project/osac-conformance:dev",
            "Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}},
        },
    )

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_tag_is_read_from_the_podman_image_name(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"ImageName": "ghcr.io/osac-project/osac-conformance:0.0.1"},
    )

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.1"


def test_registry_port_is_not_taken_as_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"ImageName": "registry.example.test:5000/osac-conformance:0.0.2"},
    )

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.2"


def test_docker_reference_is_used_for_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"Config": {"Image": "ghcr.io/osac-project/osac-conformance:0.0.3"}},
    )

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.3"


def test_digest_reference_uses_the_image_label(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"Config": {"Image": "ghcr.io/osac-project/osac-conformance@sha256:abc"}},
    )

    def fake_get(_socket_path: Path, path: str) -> dict[str, object] | None:
        if "/images/" in path:
            return {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}}
        return None

    monkeypatch.setattr(image, "_get", fake_get)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.1"


def test_unknown_release_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: {"ImageName": "osac-conformance"})
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == ""


def test_image_endpoint_label_wins_over_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"Config": {"Image": "ghcr.io/osac-project/osac-conformance:dev"}},
    )

    def fake_get(_socket_path: Path, path: str) -> dict[str, object] | None:
        if "/images/" in path:
            return {"Config": {"Labels": {_RELEASE_LABEL: "0.0.1"}}}
        return None

    monkeypatch.setattr(image, "_get", fake_get)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.1"


def test_image_id_reference_is_not_a_release(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: {"Config": {"Image": "sha256:9f2c1b"}})
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == ""


def test_unreachable_container_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: None)

    assert image.suite_image_release(Path("/nonexistent.sock"), container_id="id") == ""


def test_image_endpoint_failure_falls_back_to_the_tag(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(
        image, "container_inspect", lambda *_args, **_kwargs: {"Config": {"Image": "osac-conformance:0.0.4"}}
    )

    def fail(*_args: object, **_kwargs: object) -> None:
        raise OSError("image endpoint unavailable")

    monkeypatch.setattr(image, "_get", fail)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.4"


def test_image_endpoint_top_level_labels_are_read(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(
        image,
        "container_inspect",
        lambda *_args, **_kwargs: {"Config": {"Image": "ghcr.io/osac-project/osac-conformance@sha256:abc"}},
    )

    def fake_get(_socket_path: Path, path: str) -> dict[str, object] | None:
        if "/images/" in path:
            return {"Labels": {_RELEASE_LABEL: "0.0.5"}}
        return None

    monkeypatch.setattr(image, "_get", fake_get)

    assert image.suite_image_release(_DOCKER_SOCKET, container_id="id") == "0.0.5"


def test_container_without_a_reference_is_empty(monkeypatch: pytest.MonkeyPatch) -> None:
    _without_release_env(monkeypatch)
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: {"Config": {}})
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == ""


def test_whitespace_release_setting_is_ignored(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE", "   ")
    monkeypatch.setattr(image, "container_inspect", lambda *_args, **_kwargs: {"ImageName": "osac-conformance:0.0.6"})
    monkeypatch.setattr(image, "_get", lambda *_args, **_kwargs: None)

    assert image.suite_image_release(_PODMAN_SOCKET, container_id="id") == "0.0.6"
