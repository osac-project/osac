from __future__ import annotations

import json
import subprocess
from typing import Any

import pytest

from tests.e2e.bmaas.conftest import BMI_DISK_IMAGE_SOURCE_REF
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    HostRef,
    unique_name,
    wait_for_bmi_deletion,
    wait_for_bmi_grpc_removal,
    wait_for_bmi_running,
)
from tests.e2e.core.inventory import InventoryBackend, assert_bmi_lifecycle_on_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = [pytest.mark.regression, pytest.mark.requires_bmaas, pytest.mark.serial]


def _instances_by_name(grpc: GRPCClient, name: str) -> list[dict[str, Any]]:
    try:
        return grpc.call(
            service=f"{PRIVATE_API}.BareMetalInstances/List",
            data={"filter": f"this.metadata.name == {json.dumps(name)}"},
        ).get("items", [])
    except Exception:
        raise RuntimeError("Unable to inspect BareMetalInstances") from None


@pytest.mark.parametrize(
    ("source_ref", "sha256_digest"),
    [
        pytest.param(BMI_DISK_IMAGE_SOURCE_REF, None, id="fedora-44-oci"),
        pytest.param(
            "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Cloud/x86_64/images/"
            "Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
            "50bdc5e70f6a24f540932d15411c1c6ae9fcfa40fb990d876d83c5cc823b2ad0",
            id="fedora-45-https-qcow2",
        ),
    ],
)
def test_compatible_direct_template_provisions(
    source_ref: str,
    sha256_digest: str | None,
    private_grpc: GRPCClient,
    request: pytest.FixtureRequest,
    jwt_grpc_tenant1: GRPCClient,
    k8s_hub_client: K8sClient,
    bmi_template: str,
    bmi_instance_type: str,
    bmi_disk_image: str,
    inventory_backend: InventoryBackend,
    inventory_hosts: None,
    ssh_key_secret: str,
) -> None:
    if sha256_digest is not None:
        bmi_disk_image = unique_name("e2e-bmi-http-image")
        image_id = private_grpc.create_disk_image(
            name=bmi_disk_image,
            source_ref=source_ref,
            source_type="SOURCE_TYPE_HTTP_URL",
            sha256_digest=sha256_digest,
            api=PRIVATE_API,
        )
        request.addfinalizer(lambda: private_grpc.delete_disk_image(disk_image_id=image_id, api=PRIVATE_API))

    response = jwt_grpc_tenant1.call(
        service=f"{PUBLIC_API}.BareMetalInstances/Create",
        data={
            "object": {
                "metadata": {"name": unique_name("e2e-bmi-direct-template")},
                "spec": {
                    "template": {"name": bmi_template, "tenant": "shared"},
                    "instance_type": {"name": bmi_instance_type, "tenant": "shared"},
                    "disk_image": {"name": bmi_disk_image, "tenant": "shared"},
                    "ssh_key": {"name": ssh_key_secret},
                    "run_strategy": "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS",
                },
            }
        },
    )
    bmi_id = response["object"]["id"]
    bmi_cr_name = ""
    host: HostRef | None = None
    try:
        wait_for_bmi_running(grpc=jwt_grpc_tenant1, bmi_id=bmi_id)
        spec = jwt_grpc_tenant1.get_baremetal_instance(bmi_id=bmi_id)["object"]["spec"]
        assert spec.get("instance_type", spec.get("instanceType", {})).get("name") == bmi_instance_type
        bmi_cr_name, host = assert_bmi_lifecycle_on_running(
            grpc=jwt_grpc_tenant1,
            k8s=k8s_hub_client,
            inventory=inventory_backend,
            bmi_id=bmi_id,
            expected_image_url=source_ref,
            power_cycle=False,
        )
        if sha256_digest is not None:
            bmh = k8s_hub_client.get_json(resource="baremetalhost", name=host.name, namespace=host.namespace)
            image = bmh["spec"]["image"]
            assert image["checksum"] == sha256_digest
            assert image["checksumType"] == "sha256"
    finally:
        bmi_cr_name = bmi_cr_name or k8s_hub_client.get_baremetal_instance_name(uuid=bmi_id, checked=False)
        jwt_grpc_tenant1.delete_baremetal_instance(bmi_id=bmi_id)
        if bmi_cr_name:
            wait_for_bmi_deletion(k8s=k8s_hub_client, name=bmi_cr_name)
        wait_for_bmi_grpc_removal(grpc=jwt_grpc_tenant1, uuid=bmi_id)
        if host is not None:
            inventory_backend.wait_for_released(host=host)


@pytest.mark.parametrize("request_path", ["cli", "public", "private"])
def test_architecture_mismatch_has_no_side_effects(
    request_path: str,
    request: pytest.FixtureRequest,
    bmi_instance_type: str,
    bmi_template: str,
    catalog_item: str,
    jwt_cli_user: OsacCLI,
    jwt_grpc_tenant1: GRPCClient,
    private_grpc: GRPCClient,
    inventory_backend: InventoryBackend,
    ssh_key_secret: str,
) -> None:
    image_name = unique_name("e2e-bmi-arm64-image")
    try:
        image_id = private_grpc.create_disk_image(
            name=image_name, source_ref=BMI_DISK_IMAGE_SOURCE_REF, architecture=["ARCHITECTURE_ARM64"], api=PRIVATE_API
        )
    except Exception:
        raise RuntimeError("Mismatching DiskImage creation failed") from None

    def cleanup_image() -> None:
        try:
            private_grpc.delete_disk_image(disk_image_id=image_id, api=PRIVATE_API)
        except Exception:
            raise RuntimeError("Mismatching DiskImage cleanup failed") from None

    request.addfinalizer(cleanup_image)
    name = unique_name("e2e-bmi-architecture-rejected")
    before = inventory_backend.snapshot_inventory()
    try:
        if request_path == "cli":
            with pytest.raises(subprocess.CalledProcessError) as rejected:
                jwt_cli_user.create_baremetal_instance(
                    name=name,
                    catalog_item=catalog_item,
                    disk_image=image_name,
                    disk_image_tenant="shared",
                    ssh_key=ssh_key_secret,
                )
            output = (rejected.value.stdout or "") + (rejected.value.stderr or "")
        else:
            spec: dict[str, Any] = {
                "disk_image": {"id": image_id, "tenant": "shared"},
                "instance_type": {"name": bmi_instance_type, "tenant": "shared"},
                "ssh_key": {"name": ssh_key_secret},
                "run_strategy": "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS",
            }
            metadata = {"name": name}
            client, api = jwt_grpc_tenant1, PUBLIC_API
            if request_path == "private":
                client, api = private_grpc, PRIVATE_API
                metadata["tenant"] = "tenant1"
                spec["template"] = {"name": bmi_template, "tenant": "shared"}
            else:
                spec["catalog_item"] = {"id": catalog_item}
            try:
                output, code = client.call_unchecked(
                    service=f"{api}.BareMetalInstances/Create", data={"object": {"metadata": metadata, "spec": spec}}
                )
            except Exception:
                raise RuntimeError("BareMetalInstance creation request failed") from None
            assert code != 0, "Mismatching request was admitted"

        assert "InvalidArgument" in output
        assert "INCOMPATIBLE_DISK_IMAGE_ARCHITECTURE" in output
        assert BMI_DISK_IMAGE_SOURCE_REF not in output
        assert not _instances_by_name(private_grpc, name)
        assert inventory_backend.snapshot_inventory() == before
    finally:
        for instance in _instances_by_name(private_grpc, name):
            try:
                private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstances/Delete", data={"id": instance["id"]})
                wait_for_bmi_grpc_removal(grpc=private_grpc, uuid=instance["id"])
            except Exception:
                raise RuntimeError("BareMetalInstance cleanup failed") from None
