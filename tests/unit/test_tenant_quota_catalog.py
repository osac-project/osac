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
    from tests.e2e.vmaas.regression import test_tenant_quota as quota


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


@pytest.fixture
def available_resources(monkeypatch: pytest.MonkeyPatch) -> dict[str, list[dict[str, Any]]]:
    for name in (
        "OSAC_QUOTA_VM_CATALOG_ID",
        "OSAC_QUOTA_VM_TEMPLATE_ID",
        "OSAC_QUOTA_DISK_IMAGE_ID",
        "OSAC_QUOTA_INSTANCE_TYPE_ID",
        "OSAC_QUOTA_STORAGE_TIER_ID",
        "OSAC_QUOTA_BOOT_DISK_GIB",
    ):
        monkeypatch.delenv(name, raising=False)
    return {
        "ComputeInstanceCatalogItems": [],
        "ComputeInstanceTemplates": [{"id": "template-id", "metadata": {"tenant": "shared"}}],
        "DiskImages": [
            {
                "id": "image-id",
                "metadata": {"tenant": "shared"},
                "spec": {"lifecycle": "DISK_IMAGE_LIFECYCLE_AVAILABLE", "sourceRef": "registry/image"},
            }
        ],
        "InstanceTypes": [
            {"id": "type-id", "spec": {"state": "INSTANCE_TYPE_STATE_ACTIVE", "vcpus": 2, "memoryGib": 4}}
        ],
        "StorageTiers": [
            {
                "id": "tier-id",
                "metadata": {"name": "local"},
                "spec": {"backends": [{"backendId": "backend"}]},
                "status": {"state": "STORAGE_TIER_STATE_ACTIVE"},
            }
        ],
    }


def test_blueprint_without_catalog(
    monkeypatch: pytest.MonkeyPatch, available_resources: dict[str, list[dict[str, Any]]]
) -> None:
    monkeypatch.delenv("OSAC_QUOTA_VM_CATALOG_ID", raising=False)
    monkeypatch.setattr(quota, "_list", lambda _grpc, service: available_resources[service])
    blueprint = quota._blueprint(Mock())

    assert blueprint[0] == {"template": {"id": "template-id"}, "fields": {"bootDisk": {"sizeGib": {"locked": 10}}}}
    assert quota._vm_quota_amounts(blueprint)["storage.local.gib"] == 10


def test_ambiguous_resource_requires_explicit_choice(
    monkeypatch: pytest.MonkeyPatch, available_resources: dict[str, list[dict[str, Any]]]
) -> None:
    monkeypatch.delenv("OSAC_QUOTA_VM_CATALOG_ID", raising=False)
    monkeypatch.delenv("OSAC_QUOTA_DISK_IMAGE_ID", raising=False)
    available_resources["DiskImages"].append(
        {
            "id": "other",
            "metadata": {"tenant": "shared"},
            "spec": {"lifecycle": "DISK_IMAGE_LIFECYCLE_AVAILABLE", "sourceRef": "registry/other"},
        }
    )
    monkeypatch.setattr(quota, "_list", lambda _grpc, service: available_resources[service])
    with pytest.raises(AssertionError, match="OSAC_QUOTA_DISK_IMAGE_ID"):
        quota._blueprint(Mock())
    monkeypatch.setenv("OSAC_QUOTA_DISK_IMAGE_ID", "image-id")
    assert quota._blueprint(Mock())[2]["sourceRef"] == "registry/image"


def test_template_with_required_parameters_fails_before_creating_resources(
    monkeypatch: pytest.MonkeyPatch, available_resources: dict[str, list[dict[str, Any]]]
) -> None:
    monkeypatch.delenv("OSAC_QUOTA_VM_CATALOG_ID", raising=False)
    available_resources["ComputeInstanceTemplates"][0]["parameters"] = [{"name": "required", "required": True}]
    monkeypatch.setattr(quota, "_list", lambda _grpc, service: available_resources[service])
    grpc = Mock()
    with pytest.raises(AssertionError, match="requires parameters"):
        quota._blueprint(grpc)
    grpc.call.assert_not_called()


def test_missing_shared_image_reports_prerequisite(
    monkeypatch: pytest.MonkeyPatch, available_resources: dict[str, list[dict[str, Any]]]
) -> None:
    available_resources["DiskImages"][0]["metadata"]["tenant"] = "other"
    monkeypatch.setattr(quota, "_list", lambda _grpc, service: available_resources[service])
    with pytest.raises(AssertionError, match="No eligible DiskImages resources found"):
        quota._blueprint(Mock())


def test_existing_catalog_remains_a_blueprint(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_QUOTA_VM_CATALOG_ID", raising=False)
    catalog = {
        "id": "catalog",
        "published": True,
        "metadata": {"tenant": "shared"},
        "fields": {
            "instanceType": {"locked": {"id": "type"}},
            "diskImage": {"locked": {"id": "image"}},
            "bootDisk": {"sizeGib": {"locked": 10}, "storageTier": {"locked": {"id": "tier"}}},
        },
    }
    objects = {
        "ComputeInstanceCatalogItems": catalog,
        "InstanceTypes": {"spec": {"vcpus": 2, "memoryGib": 4}},
        "DiskImages": {"spec": {"sourceRef": "image"}},
        "StorageTiers": {"id": "tier", "spec": {"backends": [{}]}, "status": {"state": "STORAGE_TIER_STATE_ACTIVE"}},
    }
    monkeypatch.setattr(
        quota, "_list", lambda _grpc, service: [catalog] if service == "ComputeInstanceCatalogItems" else []
    )
    monkeypatch.setattr(quota, "_get", lambda _grpc, service, _id: objects[service])
    assert quota._blueprint(Mock())[0] is catalog


def test_retained_catalog_is_reported_and_not_used(
    monkeypatch: pytest.MonkeyPatch,
    available_resources: dict[str, list[dict[str, Any]]],
    caplog: pytest.LogCaptureFixture,
) -> None:
    retained = {
        "id": "retained-id",
        "published": True,
        "metadata": {"name": "quota-leftover", "tenant": "shared", "labels": {quota._CATALOG_LABEL: "true"}},
    }
    available_resources["ComputeInstanceCatalogItems"].append(retained)
    monkeypatch.setattr(quota, "_list", lambda _grpc, service: available_resources[service])
    assert quota._blueprint(Mock())[0]["template"]["id"] == "template-id"
    assert "quota-leftover" in caplog.text
    assert "retained-id" in caplog.text


def test_explicit_retained_catalog_is_rejected(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_QUOTA_VM_CATALOG_ID", "retained-id")
    monkeypatch.setattr(
        quota,
        "_get",
        lambda *_args: {"published": True, "metadata": {"tenant": "shared", "labels": {quota._CATALOG_LABEL: "true"}}},
    )
    with pytest.raises(AssertionError, match="retained quota test catalog"):
        quota._blueprint(Mock())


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
    assert catalog_request["object"]["metadata"]["labels"][quota._CATALOG_LABEL] == "true"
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
