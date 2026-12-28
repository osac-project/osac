"""Shared helpers for the hub csi-driver tests."""

from __future__ import annotations

from typing import Any

# The container name the csi-driver chart gives the driver in both the
# controller Deployment and the node DaemonSet. The image is no guide: CI
# runs a locally built image under another name.
DRIVER_CONTAINER = "osac-csi-driver"


def driver_container(pod_spec: dict[str, Any]) -> dict[str, Any]:
    """Return the osac-csi-driver container of a csi-driver pod spec."""
    container = next((c for c in pod_spec["containers"] if c["name"] == DRIVER_CONTAINER), None)
    assert container is not None, f"csi-driver pod spec has no {DRIVER_CONTAINER} container"
    return container
