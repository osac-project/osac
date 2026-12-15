"""Verify the quota journey reuses, and never deletes, its storage tier."""

from __future__ import annotations

import subprocess
import warnings
from contextlib import ExitStack
from typing import Any
from unittest.mock import Mock

import pytest

# The unit suite does not load the E2E conftest that registers its markers.
with warnings.catch_warnings():
    warnings.simplefilter("ignore", pytest.PytestUnknownMarkWarning)
    from tests.e2e.vmaas.sanity import test_tenant_quota as quota


@pytest.fixture
def blueprint() -> tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int]:
    return (
        {"template": {"id": "template-id"}, "fields": {"bootDisk": {"sizeGib": {"locked": 10}}}},
        {"vcpus": 2, "memoryGib": 4},
        {"sourceType": "SOURCE_TYPE_REGISTRY", "sourceRef": "registry/image"},
        {"id": "tier-id", "metadata": {"name": "local"}},
        10,
    )


def test_quota_uses_existing_storage_tier_name(
    blueprint: tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int],
) -> None:
    assert quota._vm_quota_amounts(blueprint) == {
        "compute.vcpus": 2,
        "compute.memory_gib": 4,
        "storage.volumes": 1,
        "storage.local.gib": 10,
    }


@pytest.mark.parametrize(
    "policies",
    [
        None,
        {},
        {
            "region": {"locked": {"@type": "type.googleapis.com/google.protobuf.StringValue", "value": "region-1"}},
            "size": {
                "editable": {"defaultValue": {"@type": "type.googleapis.com/google.protobuf.Int32Value", "value": 2}}
            },
        },
    ],
    ids=["no-template-policies", "empty-template-policies", "locked-and-editable-policies"],
)
def test_catalog_reuses_tier_and_cleanup_never_deletes_it(
    monkeypatch: pytest.MonkeyPatch,
    blueprint: tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int],
    policies: dict[str, Any] | None,
) -> None:
    if policies is not None:
        blueprint[0]["templateParameters"] = policies
    grpc = Mock()
    grpc.create_instance_type.return_value = "type-id"
    requests: list[tuple[str, dict[str, Any]]] = []
    deleted: list[tuple[str, str]] = []

    def call(*, service: str, data: dict[str, Any]) -> dict[str, Any]:
        requests.append((service, data))
        if service.endswith("DiskImages/Create"):
            return {"object": {"id": "image-id"}}
        if service.endswith("ComputeInstanceCatalogItems/Create"):
            return {"object": {"id": "catalog-id"}}
        raise AssertionError(f"Unexpected RPC: {service}")

    def get(_grpc: object, service: str, _id: str) -> dict[str, Any]:
        if service == "Tenants":
            raise subprocess.CalledProcessError(69, "grpcurl")
        return {
            "InstanceTypes": {"spec": {"state": "INSTANCE_TYPE_STATE_ACTIVE"}},
            "DiskImages": {"spec": {"lifecycle": "DISK_IMAGE_LIFECYCLE_AVAILABLE"}},
            "ComputeInstanceCatalogItems": {"published": True},
        }[service]

    def poll(*, fn: Any, until: Any, **_kwargs: Any) -> Any:  # noqa: ANN401
        result = fn()
        assert until(result)
        return result

    grpc.call.side_effect = call
    monkeypatch.setattr(quota, "_get", get)
    monkeypatch.setattr(quota, "poll_until", poll)
    monkeypatch.setattr(quota, "_delete", lambda _grpc, service, ident, _kind: deleted.append((service, ident)))
    with ExitStack() as cleanup:
        assert quota._create_catalog(grpc, cleanup, "test", "tenant-id", blueprint) == "catalog-id"

    catalog_request = next(data for service, data in requests if service.endswith("ComputeInstanceCatalogItems/Create"))
    if policies is None:
        assert "templateParameters" not in catalog_request["object"]
    else:
        assert catalog_request["object"]["templateParameters"] == policies
    storage_tier = catalog_request["object"]["fields"]["bootDisk"]["storageTier"]["editable"]["defaultValue"]
    assert storage_tier == {"id": "tier-id"}
    assert deleted == [
        ("ComputeInstanceCatalogItems", "catalog-id"),
        ("DiskImages", "image-id"),
        ("InstanceTypes", "type-id"),
    ]
