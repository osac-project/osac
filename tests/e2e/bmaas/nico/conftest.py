from __future__ import annotations

import logging
from collections.abc import Iterator
from contextlib import ExitStack
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import Any

import pytest

from tests.e2e.bmaas.nico.setup import Offering, Site, check_aap, check_operator
from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient, host_quota_dimension
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env, run


@pytest.fixture(scope="module")
def nico_site(k8s_hub_client: K8sClient, networking_provisioning_enabled: bool) -> Site:
    assert not networking_provisioning_enabled
    site = Site.expected()
    image = check_operator(k8s_hub_client, site)
    check_aap(site)
    logging.info("NICo candidate BMF image %s", image)
    return site


def _image_spec() -> dict[str, Any]:
    boot = {"format": "DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG"}
    if version := env("OSAC_NICO_IGNITION_VERSION", ""):
        boot = {"format": "DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION", "version": version}
    return {
        "source_type": "SOURCE_TYPE_HTTP_URL",
        "source_ref": env("OSAC_NICO_IMAGE_URL"),
        "sha256_digest": env("OSAC_NICO_IMAGE_SHA256").lower(),
        "architecture": ["ARCHITECTURE_" + env("OSAC_NICO_ARCH", "amd64").upper()],
        "first_boot": boot,
    }


def _remove_quota(client: GRPCClient, name: str) -> None:
    limit = client.get_quota_default(dimension=host_quota_dimension(name))
    if limit:
        client.delete_quota_default(default_id=limit["id"])


@pytest.fixture
def offering(nico_site: Site, private_grpc: GRPCClient, bmi_template: str) -> Iterator[Offering]:
    name = unique_name("nico")
    image_spec = _image_spec()
    with ExitStack() as cleanup:
        image = private_grpc.create_resource(
            "DiskImage",
            api=PRIVATE_API,
            data={"object": {"metadata": {"name": name, "tenant": "shared"}, "spec": image_spec}},
        )
        cleanup.callback(private_grpc.delete_disk_image, disk_image_id=image, api=PRIVATE_API)
        assert private_grpc.get_quota_default(dimension=host_quota_dimension(name)) is None
        host_type = private_grpc.create_bare_metal_instance_type(
            name=name,
            architecture=env("OSAC_NICO_ARCH", "amd64"),
            host_label_selector={"instanceTypeId": nico_site.type_id},
        )
        cleanup.callback(_remove_quota, private_grpc, name)
        cleanup.callback(private_grpc.delete_baremetal_instance_type, type_id=host_type)
        item = private_grpc.create_resource(
            "BareMetalInstanceCatalogItem",
            api=PRIVATE_API,
            data={
                "object": {
                    "metadata": {"name": name, "tenant": "shared"},
                    "title": "NICo test host",
                    "description": "Temporary NICo test offering",
                    "published": True,
                    "template": {"name": bmi_template, "tenant": "shared"},
                    "fields": {
                        "disk_image": {"locked": {"id": image}},
                        "instance_type": {"locked": {"id": host_type}},
                        "user_data_source": {"editable": {}},
                        "ssh_key": {"editable": {}},
                        "run_strategy": {"editable": {}},
                    },
                }
            },
        )
        cleanup.callback(private_grpc.delete_baremetal_instance_catalog_item, item_id=item, api=PRIVATE_API)
        yield Offering(item, host_type, image, image_spec["source_ref"], image_spec["sha256_digest"])


@pytest.fixture
def guest_key(monkeypatch: pytest.MonkeyPatch) -> Iterator[str]:
    monkeypatch.delenv("OSAC_BMI_SSH_PASSWORD", raising=False)
    monkeypatch.delenv("SSH_AUTH_SOCK", raising=False)
    with TemporaryDirectory() as directory:
        key = Path(directory) / "guest"
        run("ssh-keygen", "-q", "-t", "ed25519", "-f", str(key), "-N", "")
        monkeypatch.setenv("OSAC_BMI_SSH_IDENTITY", str(key))
        yield key.with_suffix(".pub").read_text().strip()
