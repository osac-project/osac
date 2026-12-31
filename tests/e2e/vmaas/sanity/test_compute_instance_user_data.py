"""A tenant boots a ComputeInstance and sees its first-boot configuration inside the guest."""

from __future__ import annotations

import json
import os
import time
from collections.abc import Callable, Iterator
from contextlib import closing
from pathlib import Path

import pytest

from tests.e2e.core import failure_snapshot
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import unique_name, wait_for_cr, wait_for_deletion, wait_for_grpc_removal, wait_for_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas.stack import ready_nat_gateway
from tests.e2e.vmaas.sanity.test_console import _create_ticket, _ws_connect, _ws_recv, _ws_url

pytestmark = pytest.mark.sanity


def cloud_config(banner: str) -> str:
    return f"#cloud-config\nwrite_files:\n  - path: /etc/issue\n    content: |\n      {banner}\n"


def ignition_config(banner: str) -> str:
    issue = {"path": "/etc/issue", "overwrite": True, "mode": 0o644, "contents": {"source": f"data:,{banner}%0A"}}
    return json.dumps({"ignition": {"version": "3.4.0"}, "storage": {"files": [issue]}})


def _wait_for_first_boot_banner(
    *,
    grpc: GRPCClient,
    fulfillment_address: str,
    instance: str,
    expected_banner: str,
    source_ref: str,
    request: pytest.FixtureRequest,
) -> None:
    """Wait for the guest to print the banner supplied in its first-boot data."""
    tail = "\n"
    failure_snapshot.SOURCES.register(
        instance, lambda directory, _window: failure_snapshot.write_text(directory, "guest-console.txt", tail)
    )
    request.addfinalizer(lambda: failure_snapshot.SOURCES.unregister(instance))
    url = _ws_url(fulfillment_address)
    with closing(_ws_connect(url, _create_ticket(grpc, instance)["ticket"])) as console:
        next_redisplay = time.monotonic()
        deadline = next_redisplay + 300
        while (remaining := deadline - time.monotonic()) > 0:
            # Redisplay /etc/issue if it was printed before we connected. agetty prints
            # it only once: Ctrl-D ends agetty and systemd restarts it. Until a login prompt
            # shows, send Enter: any key stops GRUB's countdown, and only Enter then boots.
            if time.monotonic() >= next_redisplay:
                console.send_binary(b"\x04" if " login: " in tail else b"\r")
                next_redisplay = time.monotonic() + 15
            chunk = _ws_recv(console, min(5, remaining))
            if chunk == "" or not console.connected:
                break
            if chunk is not None:
                tail += chunk.replace("\r", "")
                if f"\n{expected_banner}\n" in tail:
                    return
                tail = tail[-8192:]
    raise E2EFailure(
        Kind.STUCK_STATE,
        f"{source_ref}: guest did not display the supplied login banner",
        ids={"compute_instance": instance},
    )


@pytest.fixture
def internet_access(
    request: pytest.FixtureRequest, grpc: GRPCClient, k8s_hub_client: K8sClient, networking_provisioning_enabled: bool
) -> Iterator[None]:
    """Give the shared test network a NATGateway when provider networking is enabled.

    CDI downloads an HTTP image from a pod in the VM namespace. With provider networking that
    pod is on the tenant network, which has no way out without a NATGateway.
    """
    if not networking_provisioning_enabled:
        yield
        return
    pool: str | None = request.getfixturevalue("shared_external_ip_pool")
    if pool is None:
        pytest.skip("an HTTP image needs a NATGateway, and OSAC_EXTERNAL_IP_POOL_CIDR is not set")
    network: dict[str, str] = request.getfixturevalue("default_networking")
    with ready_nat_gateway(
        grpc=grpc,
        k8s=k8s_hub_client,
        name=unique_name("e2e-image-nat"),
        pool_id=pool,
        virtual_network_id=network["virtual_network_id"],
    ):
        yield


# Follow upstream updates within each guest's release series or stream.
IMAGES = [
    pytest.param("quay.io/containerdisks/ubuntu:24.04", cloud_config, None, id="ubuntu-24.04-cloud-init"),
    pytest.param("quay.io/containerdisks/debian:12", cloud_config, None, id="debian-12-cloud-init"),
    pytest.param("quay.io/containerdisks/almalinux:9", cloud_config, None, id="almalinux-9-cloud-init"),
    pytest.param("quay.io/containerdisks/opensuse-leap:16.0", cloud_config, None, id="opensuse-leap-16-cloud-init"),
    pytest.param("quay.io/fedora/fedora-coreos-kubevirt:stable", ignition_config, None, id="fedora-coreos-ignition"),
    pytest.param(
        "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Cloud/x86_64/images/"
        "Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
        cloud_config,
        "50bdc5e70f6a24f540932d15411c1c6ae9fcfa40fb990d876d83c5cc823b2ad0",
        id="fedora-45-https-qcow2",
    ),
]
if rhcos := os.environ.get("OSAC_E2E_RHCOS_IMAGE"):
    IMAGES.append(pytest.param(rhcos, ignition_config, None, id="rhcos-ignition"))


@pytest.mark.parametrize(("source_ref", "config", "sha256_digest"), IMAGES)
def test_compute_instance_applies_user_data(
    source_ref: str,
    config: Callable[[str], str],
    sha256_digest: str | None,
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
    fulfillment_address: str,
    tmp_path: Path,
    request: pytest.FixtureRequest,
) -> None:
    is_http = sha256_digest is not None
    if is_http:
        request.getfixturevalue("internet_access")
    image = unique_name("e2e-image")
    image_id = grpc.create_disk_image(
        name=image,
        source_type="SOURCE_TYPE_HTTP_URL" if is_http else "SOURCE_TYPE_REGISTRY",
        source_ref=source_ref,
        sha256_digest=sha256_digest,
    )
    request.addfinalizer(lambda: grpc.delete_disk_image(disk_image_id=image_id))

    banner = unique_name("osac-first-boot")
    userdata = tmp_path / "userdata"
    userdata.write_text(config(banner))
    secret = unique_name("e2e-userdata")
    cli.create_secret(name=secret, secret_type="user-data", from_files={"userdata": str(userdata)})
    request.addfinalizer(lambda: cli.delete_secret(name=secret))

    instance = cli.create_compute_instance(
        name=unique_name("e2e-ci"),
        template=vm_template,
        disk_image=image,
        user_data_secret_ref=secret,
        network_attachments=[default_network_attachment],
    )
    cr: str | None = None

    def delete_instance() -> None:
        cli.delete_compute_instance(uuid=instance)
        if cr is not None:
            wait_for_deletion(k8s=k8s_hub_client, name=cr)
        wait_for_grpc_removal(grpc=grpc, uuid=instance)

    request.addfinalizer(delete_instance)
    cr = wait_for_cr(k8s=k8s_hub_client, uuid=instance)
    # The download took 4 to 10 minutes on Netris. CDI starts it again when the connection breaks.
    wait_for_running(k8s=k8s_hub_client, name=cr, retries=150 if is_http else 90)
    # The console resolver reads Fulfillment state, which can lag the hub CR.
    poll_until(
        fn=lambda: grpc.get_compute_instance(ci_id=instance)["object"].get("status", {}).get("state"),
        until=lambda state: state == "COMPUTE_INSTANCE_STATE_RUNNING",
        description=f"ComputeInstance {instance} Running in Fulfillment for console access",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=instance,
    )

    _wait_for_first_boot_banner(
        grpc=grpc,
        fulfillment_address=fulfillment_address,
        instance=instance,
        expected_banner=banner,
        source_ref=source_ref,
        request=request,
    )
