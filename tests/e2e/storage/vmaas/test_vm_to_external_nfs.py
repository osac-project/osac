"""External NFS access: guests reach an NFS server outside OSAC through their tenant's NATGateway.

This is a networking scenario on the storage network. The export exists before the test and OSAC does
not provision it; ``test_vm_storage.py`` covers the storage that OSAC provisions.

- ``OSAC_STORAGE_NFS_SERVER``, ``OSAC_STORAGE_NFS_EXPORT``: an export the guests may mount; skips without them.
"""

from __future__ import annotations

import contextlib
import shlex
from collections.abc import Iterator
from dataclasses import dataclass

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    wait_for_external_ip_allocated,
    wait_for_external_ip_cr,
    wait_for_external_ip_deletion,
    wait_for_nat_gateway_deletion,
    wait_for_nat_gateway_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack
from tests.e2e.storage.vmaas.conftest import StorageVM

MOUNTPOINT = "/mnt/osac-storage"


@dataclass(frozen=True)
class NFSEndpoint:
    """An NFS export that tenant guests can reach through their NAT gateway."""

    server: str
    export: str


@pytest.fixture(scope="session")
def nfs_endpoint() -> NFSEndpoint:
    """Read the endpoint; skip when the deployment has none."""
    server = env("OSAC_STORAGE_NFS_SERVER", "")
    export = env("OSAC_STORAGE_NFS_EXPORT", "")
    if not server or not export:
        pytest.skip("no storage endpoint configured (OSAC_STORAGE_NFS_SERVER, OSAC_STORAGE_NFS_EXPORT)")
    return NFSEndpoint(server=server, export=export)


@pytest.fixture(scope="module")
def nat_gateway(
    request: pytest.FixtureRequest, grpc: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient
) -> Iterator[None]:
    """A NATGateway on the test VirtualNetwork: the guests' only way out to the NFS server.

    ``default_networking`` creates the network without one.
    """
    network: dict[str, str] = request.getfixturevalue("default_networking")
    run_id: str = request.getfixturevalue("net_test_run_id")
    pool: dict[str, object] = {}
    eip_id = ""
    eip_cr = ""
    nat_id = ""
    nat_cr = ""
    # Cleanup covers every resource as soon as it can exist: the pool resolution
    # can create a pool, and the CR discovery can fail after the ExternalIP was
    # allocated. Each step then leaks only what it had not recorded yet.
    try:
        pool = stack.resolve_external_ip_pool(
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            name=f"storage-nat-pool-{run_id}",
            cidr=request.getfixturevalue("external_ip_pool_cidr"),
        )
        eip_id = grpc.create_external_ip(name=f"storage-nat-eip-{run_id}", pool=pool["id"])
        eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr)
        # The server accepts a NATGateway only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, eip_id)
        nat_id = grpc.create_nat_gateway(
            name=f"storage-nat-{run_id}", virtual_network_id=network["virtual_network_id"], external_ip_id=eip_id
        )
        nat_cr = poll_until(
            fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=nat_id, checked=False),
            until=lambda name: name != "",
            retries=30,
            delay=5,
            description=f"NATGateway CR for storage-nat-{run_id}",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )
        wait_for_nat_gateway_ready(k8s=k8s_hub_client, name=nat_cr)
        yield
    finally:
        if nat_id:
            with contextlib.suppress(Exception):
                grpc.delete_nat_gateway(nat_gateway_id=nat_id)
                if nat_cr:
                    wait_for_nat_gateway_deletion(k8s=k8s_hub_client, name=nat_cr)
        if eip_id:
            with contextlib.suppress(Exception):
                grpc.delete_external_ip(external_ip_id=eip_id)
                if eip_cr:
                    wait_for_external_ip_deletion(k8s=k8s_hub_client, name=eip_cr)
        if pool.get("owned"):
            with contextlib.suppress(Exception):
                private_grpc.delete_external_ip_pool(pool_id=pool["id"])


def _mount(vm: StorageVM, endpoint: NFSEndpoint, options: str) -> None:
    """Mount the export in the guest, naming the network, the client or the mount when it fails."""
    # Probe the data port first: that separates a broken tenant path from a slow NFS client.
    # Retry for a minute, because the NATGateway was created after the guest booted.
    # The endpoint stays out of the message: these logs are public and its address is internal.
    probe, _ = vm.run(
        f"for _ in 1 2 3 4 5 6; do timeout 8 bash -c 'cat </dev/null >/dev/tcp/{endpoint.server}/2049' 2>/dev/null "
        "&& echo NFS_PORT_OK && exit 0; sleep 3; done; echo NFS_PORT_FAIL",
        timeout=90,
    )
    assert "NFS_PORT_OK" in probe, f"{vm.cr} cannot reach the storage NFS port 2049; probe={probe!r}"

    # The Fedora container disk ships no NFS client, and without one `mount -t nfs` cannot work.
    install, _ = vm.run(
        "command -v mount.nfs >/dev/null && echo NFS_CLIENT_PRESENT || "
        "(sudo dnf -y install nfs-utils >/dev/null 2>&1 && echo NFS_CLIENT_INSTALLED) || echo NFS_CLIENT_MISSING",
        timeout=300,
    )
    assert "NFS_CLIENT_MISSING" not in install, f"{vm.cr} has no NFS client and could not install nfs-utils"

    output, status = vm.run(
        f"sudo mkdir -p {MOUNTPOINT}; sudo umount {MOUNTPOINT} 2>/dev/null || true; "
        f"sudo mount -t nfs -o {options} {shlex.quote(f'{endpoint.server}:{endpoint.export}')} {MOUNTPOINT}",
        timeout=180,
    )
    assert status == 0, f"mounting the export on {vm.cr} failed (status {status})" + (
        "" if endpoint.server in output else f": {output!r}"
    )


@pytest.mark.requires_vmaas
def test_guests_share_a_file_through_the_nat(
    nfs_endpoint: NFSEndpoint,
    storage_vm: StorageVM,
    second_storage_vm: StorageVM,
    nat_gateway: None,
    net_test_run_id: str,
) -> None:
    """A file one guest writes to the export is read back by another, so the server holds it."""
    path = f"{MOUNTPOINT}/osac-storage-{net_test_run_id}.txt"
    content = f"osac-storage-{net_test_run_id}"
    try:
        _mount(storage_vm, nfs_endpoint, "vers=4.1,noresvport")
        output, status = storage_vm.run(f"echo {content} | sudo tee {path} >/dev/null && sync {path}", timeout=120)
        assert status == 0, f"writing to the export failed on {storage_vm.cr}: {output!r}"

        _mount(second_storage_vm, nfs_endpoint, "vers=4.1,noresvport,ro")
        output, status = second_storage_vm.run(f"sudo cat {path}", timeout=60)
        assert status == 0 and content in output, f"{second_storage_vm.cr} did not read the file back: {output!r}"
    finally:
        second_storage_vm.run(f"sudo umount {MOUNTPOINT} || true", timeout=60)
        storage_vm.run(f"sudo rm -f {path}; sudo umount {MOUNTPOINT} || true", timeout=60)
