"""Fixtures of the VM storage tests: the tenant's path to the storage network and the VMs that use it."""

from __future__ import annotations

import contextlib
from collections.abc import Iterator
from dataclasses import dataclass

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    registered_ssh_key_secret,
    wait_for_cr,
    wait_for_deletion,
    wait_for_external_ip_allocated,
    wait_for_external_ip_cr,
    wait_for_external_ip_deletion,
    wait_for_nat_gateway_deletion,
    wait_for_nat_gateway_ready,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.conftest import external_ip_pool_cidr, net_ssh_public_key, net_test_run_id  # noqa: F401
from tests.e2e.networking.vmaas import guest_ssh, stack
from tests.e2e.vmaas.conftest import (  # noqa: F401
    default_disk_image,
    default_instance_type,
    default_networking,
    test_run_id,
    vm_template,
)

IDENTITY = env("OSAC_BMI_SSH_IDENTITY", "/root/.ssh/id_rsa")
BOOT_DISK_GIB = 20


@dataclass(frozen=True)
class StorageEndpoint:
    """An NFS export that tenant guests can reach through their NAT gateway."""

    server: str
    export: str


@dataclass(frozen=True)
class StorageVM:
    """A running VM, its boot disk's tier and the namespace its VMI runs in."""

    cr: str
    namespace: str
    tier: str

    def run(self, command: str, *, timeout: int = 60) -> tuple[str, int]:
        """Run a command in the guest through the suite's helper Pod; return (output, status)."""
        return guest_ssh.ssh_guest_unchecked(
            vm_namespace=self.namespace, vm_name=self.cr, identity_file=IDENTITY, command=command, timeout=timeout
        )


@pytest.fixture(scope="session")
def storage_endpoint() -> StorageEndpoint:
    """Read the endpoint; skip when the deployment has none."""
    server = env("OSAC_STORAGE_NFS_SERVER", "")
    export = env("OSAC_STORAGE_NFS_EXPORT", "")
    if not server or not export:
        pytest.skip("no storage endpoint configured (OSAC_STORAGE_NFS_SERVER, OSAC_STORAGE_NFS_EXPORT)")
    return StorageEndpoint(server=server, export=export)


@pytest.fixture(scope="module")
def storage_nat(
    request: pytest.FixtureRequest, grpc: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient
) -> Iterator[dict[str, str]]:
    """A NATGateway on the test VirtualNetwork, i.e. the tenant's SNAT path to the storage network.

    The suite network is created by ``default_networking`` and has no NATGateway of
    its own; tenant default networking's gateway is bound to its own VirtualNetwork.
    Without this the guest has no route to the storage server, so mount and write
    would fail for a networking reason, not a storage one.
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
        yield network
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


@contextlib.contextmanager
def _running_vm(request: pytest.FixtureRequest, *, role: str, tier: str) -> Iterator[StorageVM]:
    """Boot a VM from `tier` on the suite network, wait for SSH, and delete it afterwards."""
    cli: OsacCLI = request.getfixturevalue("cli")
    k8s: K8sClient = request.getfixturevalue("k8s_hub_client")
    network: dict[str, str] = request.getfixturevalue("storage_nat")
    run_id: str = request.getfixturevalue("net_test_run_id")
    name = f"{role}-{run_id}"
    secret_name = f"e2e-{role}-key-{run_id}"
    with registered_ssh_key_secret(cli, request.getfixturevalue("net_ssh_public_key"), secret_name):
        ci_id = cli.create_compute_instance(
            template=request.getfixturevalue("vm_template"),
            name=name,
            network_attachments=[{"subnet": network["subnet_id"], "security_groups": [network["security_group_id"]]}],
            ssh_key=secret_name,
            instance_type=request.getfixturevalue("default_instance_type"),
            disk_image=request.getfixturevalue("default_disk_image"),
            boot_disk_size=BOOT_DISK_GIB,
            boot_disk_storage_tier=tier,
        )
        # Clean up from the ID as soon as it exists: a failed CR discovery must not
        # leak the instance, and the outer context removes its SSH-key Secret.
        cr = ""
        snapshot = {"name": name, "cr": "", "vm_namespace": ""}
        try:
            stack.register_guest_snapshot(role, [snapshot], IDENTITY)
            cr = wait_for_cr(k8s=k8s, uuid=ci_id)
            snapshot["cr"] = cr
            # Importing the image onto a block volume took 12 to 16 minutes on the lab's
            # nested array, so the default 15 minutes is not enough. There is no wait for
            # Provisioned: it turns False again while the disk is imported.
            wait_for_running(k8s=k8s, name=cr, retries=180)
            snapshot["vm_namespace"] = poll_until(
                fn=lambda: k8s.get_compute_instance_vm_namespace(name=cr),
                until=bool,
                retries=60,
                delay=5,
                description=f"VMI namespace for {cr}",
                resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
                resource_id=cr,
            )
            guest_ssh.wait_for_guest_ssh(snapshot["vm_namespace"], cr, IDENTITY)
            yield StorageVM(cr=cr, namespace=snapshot["vm_namespace"], tier=tier)
        finally:
            stack.unregister_guest_snapshot(role)
            try:
                cli.delete_compute_instance(uuid=ci_id)
                if cr:
                    wait_for_deletion(k8s=k8s, name=cr)
            finally:
                # The SSH helper Pod sits in the VM's namespace with a secondary
                # attachment to the suite subnet. Left behind, it keeps the
                # NetworkAttachmentDefinition "in use", so the subnet never finishes
                # deleting: the next run's default_networking fixture then waits on a
                # Subnet stuck in DELETING and fails in setup.
                if snapshot["vm_namespace"]:
                    with contextlib.suppress(Exception):
                        guest_ssh.remove_helper(snapshot["vm_namespace"])


@pytest.fixture(scope="module")
def storage_vm(request: pytest.FixtureRequest, default_storage_tier: str) -> Iterator[StorageVM]:
    """A VM booted from the default storage tier."""
    with _running_vm(request, role="storage-vm", tier=default_storage_tier) as vm:
        yield vm


@pytest.fixture(scope="module")
def second_storage_vm(
    request: pytest.FixtureRequest, default_storage_tier: str, default_storage_block_tier: str
) -> Iterator[StorageVM]:
    """A second VM: the independent client of the export, on the block tier when there is one."""
    with _running_vm(request, role="second-storage-vm", tier=default_storage_block_tier or default_storage_tier) as vm:
        yield vm
