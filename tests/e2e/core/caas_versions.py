"""RHCOS worker image and cluster version for CaaS tests."""

from __future__ import annotations

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.runner import env

RHCOS_SHA256 = "40897bbf43c79cabaf2b44c6b4f8aa5042aa7ded13c1972abe107ffc57dcff73"


def ensure_caas_cluster_version(private_grpc: GRPCClient) -> dict[str, str]:
    """Use OSAC_CLUSTER_VERSION or create a version with the pinned RHCOS worker image."""
    configured = env("OSAC_CLUSTER_VERSION", "")
    if configured:
        version = private_grpc.get_cluster_version(version_id=configured)["object"]
        disk_image = version.get("spec", {}).get("diskImage") or {}
        if not (disk_image.get("id") or disk_image.get("name")):
            raise ValueError(
                f"OSAC_CLUSTER_VERSION={configured!r} must select a cluster version with a worker disk image"
            )
        return {"id": version["id"], "name": version["metadata"]["name"]}

    disk_image_id = private_grpc.ensure_disk_image(
        name="rhcos-4-22",
        source_type="SOURCE_TYPE_HTTP_URL",
        source_ref=f"https://quay.io/v2/osac-project/rhcos/blobs/sha256:{RHCOS_SHA256}",
        sha256_digest=RHCOS_SHA256,
    )
    return private_grpc.ensure_cluster_version(
        version="4.22.0-rhcos",
        image=env("OSAC_TEST_RELEASE_IMAGE", "quay.io/openshift-release-dev/ocp-release:4.22.0-multi"),
        disk_image=disk_image_id,
    )
