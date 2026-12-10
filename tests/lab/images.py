"""The OSAC component image list and the mapping from built images to Helm values."""

from __future__ import annotations

import json
from collections.abc import Callable, Mapping
from pathlib import Path

COMPONENTS_FILE = Path(__file__).resolve().parent / "components.json"


def load_components() -> list[dict[str, object]]:
    return json.loads(COMPONENTS_FILE.read_text())


def split_image(image: str) -> tuple[str, str]:
    """Return (repository, tag); the tag is "latest" unless a ``:tag`` follows the last ``/``."""
    repo, sep, tag = image.rpartition(":")
    if sep and "/" not in tag:
        return repo, tag
    return image, "latest"


def _pull_policy(image: str) -> str:
    return "IfNotPresent" if image.startswith("localhost/") else "Always"


def _repo_tag_policy(image: str) -> dict[str, str]:
    repo, tag = split_image(image)
    return {"repository": repo, "tag": tag, "pullPolicy": _pull_policy(image)}


def _merge(into: dict[str, object], other: Mapping[str, object]) -> None:
    for key, value in other.items():
        existing = into.get(key)
        if isinstance(existing, dict) and isinstance(value, Mapping):
            _merge(existing, value)
        else:
            into[key] = value


def _operator(image: str) -> dict[str, object]:
    return {"operator": {"image": _repo_tag_policy(image)}}


def _fulfillment(image: str) -> dict[str, object]:
    return {"service": {"images": {"service": _repo_tag_policy(image)}}, "dbMigrate": {"image": image}}


def _aap(image: str) -> dict[str, object]:
    config: dict[str, object] = {"eeImage": image}
    if image.startswith("localhost/"):
        config["eeImagePull"] = "missing"
    return {"aap": {"bootstrap": {"image": image}, "configAsCode": config}}


def _ui(image: str) -> dict[str, object]:
    return {"ui": {"images": {"ui": image}}}


def _bmf(image: str) -> dict[str, object]:
    return {"bmf": {"image": _repo_tag_policy(image)}}


def _metering(image: str) -> dict[str, object]:
    return {"metering": {"image": _repo_tag_policy(image)}}


def _metering_echo(image: str) -> dict[str, object]:
    return {"metering": {"echoAdapter": {"image": _repo_tag_policy(image)}}}


_MAPPERS: dict[str, Callable[[str], dict[str, object]]] = {
    "osac_operator_image": _operator,
    "fulfillment_service_image": _fulfillment,
    "osac_aap_image": _aap,
    "osac_ui_image": _ui,
    "bmf_operator_image": _bmf,
    "metering_service_image": _metering,
    "metering_echo_adapter_image": _metering_echo,
}


def image_values(images: Mapping[str, str]) -> dict[str, object]:
    """Map ``{var: image}`` to Helm values; empty images are ignored, an unknown var raises ValueError."""
    unknown = sorted(set(images) - set(_MAPPERS))
    if unknown:
        raise ValueError(f"unknown image variable(s): {', '.join(unknown)}")
    values: dict[str, object] = {}
    for var, image in images.items():
        if image:
            _merge(values, _MAPPERS[var](image))
    return values
