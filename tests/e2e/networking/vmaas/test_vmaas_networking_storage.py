"""Storage over the tenant SNAT path, exercised from a VM guest.

Opt-in: this module is run explicitly (``make test-vmaas-storage``), never as
part of the default VMaaS suite, which names ``test_vmaas_networking.py``. It
needs the lab storage endpoint (``OSAC_STORAGE_*`` in ``.env.infra``) and skips
when that is absent, so a plain ``test-vmaas`` run on a lab without storage is
unaffected.

Checked here:

- the VM's root disk is bound on the storage tier's StorageClass, so the tier is
  wired through the API, the tenant's class and CDI;
- the guest reaches the tenant VIP on 2049, mounts the export through its NAT
  gateway, writes a file, and that file is visible on the storage server;
- the mounted size matches the requested boot disk, so the server-side quota
  comes from the request rather than being a default.

The write also covers the non-root case: the lab view policy disables root
squash for the tenant NAT slice, which is what KubeVirt needs to ``chown`` a
disk image.
"""

from __future__ import annotations

import contextlib
import shlex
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
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import guest_ssh, stack

# Registers the default-network fixture for this module. It is fetched by name
# below rather than named as a parameter: the parameter would shadow the import.
from tests.e2e.vmaas.conftest import default_networking  # noqa: F401

MOUNTPOINT = "/mnt/osac-storage"
IDENTITY = env("OSAC_BMI_SSH_IDENTITY", "/root/.ssh/id_rsa")
BOOT_DISK_GIB = 20  # OsacCLI.create_compute_instance default


@dataclass(frozen=True)
class StorageEndpoint:
    """The lab endpoint the backend publishes to ``.env.infra``."""

    server: str
    export: str
    ssh_host: str
    ssh_identity: str


@pytest.fixture(scope="session")
def storage_endpoint() -> StorageEndpoint:
    """Read the endpoint; skip the whole module when it is not deployed."""
    values = {
        "OSAC_STORAGE_NFS_SERVER": env("OSAC_STORAGE_NFS_SERVER", ""),
        "OSAC_STORAGE_NFS_EXPORT": env("OSAC_STORAGE_NFS_EXPORT", ""),
        "OSAC_STORAGE_SSH_HOST": env("OSAC_STORAGE_SSH_HOST", ""),
        "OSAC_STORAGE_SSH_IDENTITY": env("OSAC_STORAGE_SSH_IDENTITY", ""),
    }
    missing = [name for name, value in values.items() if not value]
    if missing:
        pytest.skip(f"lab storage endpoint not configured (missing {', '.join(missing)})")
    return StorageEndpoint(
        server=values["OSAC_STORAGE_NFS_SERVER"],
        export=values["OSAC_STORAGE_NFS_EXPORT"],
        ssh_host=values["OSAC_STORAGE_SSH_HOST"],
        ssh_identity=values["OSAC_STORAGE_SSH_IDENTITY"],
    )


@pytest.fixture(scope="module")
def storage_nat(
    request: pytest.FixtureRequest,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    external_ip_pool_cidr: str,
    net_test_run_id: str,
) -> Iterator[dict[str, str]]:
    """A NATGateway on the test VirtualNetwork, i.e. the tenant's SNAT path to the VIP.

    The suite network is created by ``default_networking`` and has no NATGateway of
    its own; tenant default networking's gateway is bound to its own VirtualNetwork.
    Without this the guest has no route to the storage server, so mount and write
    would fail for a networking reason, not a storage one.
    """
    network: dict[str, str] = request.getfixturevalue("default_networking")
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
            name=f"storage-nat-pool-{net_test_run_id}",
            cidr=external_ip_pool_cidr,
        )
        eip_id = grpc.create_external_ip(name=f"storage-nat-eip-{net_test_run_id}", pool=pool["id"])
        eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr)
        # The server accepts a NATGateway only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, eip_id)
        nat_id = grpc.create_nat_gateway(
            name=f"storage-nat-{net_test_run_id}",
            virtual_network_id=network["virtual_network_id"],
            external_ip_id=eip_id,
        )
        nat_cr = poll_until(
            fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=nat_id, checked=False),
            until=lambda name: name != "",
            retries=30,
            delay=5,
            description=f"NATGateway CR for storage-nat-{net_test_run_id}",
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


@pytest.fixture(scope="module")
def storage_vm(
    storage_endpoint: StorageEndpoint,
    storage_nat: dict[str, str],
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
    vm_template: str,
    net_ssh_public_key: str,
    net_test_run_id: str,
) -> Iterator[dict[str, str]]:
    """One ComputeInstance on the SNAT-capable default network, booted from the storage tier."""
    secret_name = f"e2e-storage-key-{net_test_run_id}"
    with registered_ssh_key_secret(cli, net_ssh_public_key, secret_name):
        ci_id = cli.create_compute_instance(
            template=vm_template,
            name=f"storage-vm-{net_test_run_id}",
            network_attachments=[
                {"subnet": storage_nat["subnet_id"], "security_groups": [storage_nat["security_group_id"]]}
            ],
            ssh_key=secret_name,
            instance_type=default_instance_type,
            disk_image=default_disk_image,
            boot_disk_storage_tier=default_storage_tier,
        )
        # Clean up from the ID as soon as it exists: a failed CR discovery must not
        # leak the instance, and the outer context removes its SSH-key Secret.
        cr_name = ""
        vm = {"id": ci_id, "name": f"storage-vm-{net_test_run_id}", "cr": "", "vm_namespace": ""}
        try:
            stack.register_guest_snapshot("storage-vm", [vm], IDENTITY)
            cr_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
            vm["cr"] = cr_name
            wait_for_provision(k8s=k8s_hub_client, name=cr_name)
            wait_for_running(k8s=k8s_hub_client, name=cr_name)
            vm["vm_namespace"] = poll_until(
                fn=lambda: k8s_hub_client.get_compute_instance_vm_namespace(name=cr_name),
                until=bool,
                retries=60,
                delay=5,
                description=f"VMI namespace for {cr_name}",
                resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
                resource_id=cr_name,
            )
            # The VMI reports Running before sshd answers and the guest network
            # is configured; the first probe would otherwise fail on the SSH
            # transport rather than on the path under test.
            poll_until(
                fn=lambda: _guest(vm, "true", timeout=20)[1] == 0,
                until=bool,
                retries=30,
                delay=10,
                description=f"SSH to {cr_name}",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=ci_id,
            )
            yield vm
        finally:
            stack.unregister_guest_snapshot("storage-vm")
            cli.delete_compute_instance(uuid=ci_id)
            if cr_name:
                wait_for_deletion(k8s=k8s_hub_client, name=cr_name)
            # The SSH helper Pod sits in the VM's namespace with a secondary
            # attachment to the suite subnet. Left behind, it keeps the
            # NetworkAttachmentDefinition "in use", so the subnet never finishes
            # deleting: the next run's default_networking fixture then waits on a
            # Subnet stuck in DELETING and fails in setup.
            if vm["vm_namespace"]:
                with contextlib.suppress(Exception):
                    guest_ssh.remove_helper(vm["vm_namespace"])


def _guest(vm: dict[str, str], command: str, *, timeout: int = 60) -> tuple[str, int]:
    """Run a command inside the guest through the suite's helper Pod."""
    return guest_ssh.ssh_guest_unchecked(
        vm_namespace=vm["vm_namespace"], vm_name=vm["cr"], identity_file=IDENTITY, command=command, timeout=timeout
    )


def _server_has_file(endpoint: StorageEndpoint, name: str) -> bool:
    """Ask the storage server whether a file of that name is on the export.

    The lab appliance mounts its own export read-only at the export path, so
    this reads the server's view of the data, not the guest's.
    """
    remote = f"sudo test -f {shlex.quote(name)} && echo PRESENT || echo MISSING"
    output = run(
        "ssh",
        "-i",
        endpoint.ssh_identity,
        "-o",
        "StrictHostKeyChecking=no",
        "-o",
        "UserKnownHostsFile=/dev/null",
        "-o",
        "ConnectTimeout=10",
        endpoint.ssh_host,
        remote,
        timeout=60,
    )
    return "PRESENT" in output


@pytest.mark.requires_vmaas
def test_vm_disk_is_bound_on_the_tier(
    storage_vm: dict[str, str], k8s_hub_client: K8sClient, default_storage_tier: str
) -> None:
    """The root DataVolume is bound on the StorageClass of the requested tier."""
    pvc = k8s_hub_client.get_json(
        resource="pvc", name=f"{storage_vm['cr']}-root-disk", namespace=storage_vm["vm_namespace"]
    )
    phase = pvc.get("status", {}).get("phase")
    storage_class = pvc.get("spec", {}).get("storageClassName", "")
    volume_mode = pvc.get("spec", {}).get("volumeMode", "Filesystem")
    # A Bound PVC on any local class would pass a mere presence check, so resolve the
    # class the requested tier maps to for this tenant and compare names.
    ci = k8s_hub_client.get_json(resource="computeinstance", name=storage_vm["cr"])
    tenant = ci.get("status", {}).get("tenantReference", {}).get("name", "") or ci.get("metadata", {}).get(
        "annotations", {}
    ).get("osac.openshift.io/tenant", "")
    assert tenant, f"ComputeInstance {storage_vm['cr']} has no tenant reference"
    expected_class = k8s_hub_client.get_storage_class_for_tier(tier_name=default_storage_tier, tenant_name=tenant)
    assert phase == "Bound", f"root disk {storage_vm['cr']}-root-disk is {phase!r}"
    assert storage_class == expected_class, (
        f"root disk is on StorageClass {storage_class!r}, expected {expected_class!r} for tier {default_storage_tier!r}"
    )
    assert volume_mode in {"Filesystem", "Block"}, f"unexpected volume mode {volume_mode!r}"


@pytest.mark.requires_vmaas
def test_guest_mounts_the_export_through_the_nat(
    storage_vm: dict[str, str], storage_endpoint: StorageEndpoint, net_test_run_id: str
) -> None:
    """The guest reaches VIP:2049, mounts the export and the server sees its file."""
    marker = f"osac-storage-{net_test_run_id}.txt"
    guest_path = f"{MOUNTPOINT}/{marker}"
    server_path = f"{storage_endpoint.export.rstrip('/')}/{marker}"

    # Probe the data port first: that separates a broken tenant path from a slow
    # NFS client, so a failure names the network rather than the package.
    probe, _ = _guest(
        storage_vm,
        f"timeout 8 bash -c 'cat </dev/null >/dev/tcp/{storage_endpoint.server}/2049' "
        "&& echo NFS_PORT_OK || echo NFS_PORT_FAIL",
        timeout=30,
    )
    assert "NFS_PORT_OK" in probe, (
        # The endpoint stays out of the message: this runs in public CI logs, and the
        # address is lab-internal. The probe result names the failure either way.
        f"tenant path to the storage NFS port 2049 failed from {storage_vm['cr']}; probe={probe!r}"
    )

    # The fedora containerdisk ships no NFS client, so `mount -t nfs` falls
    # through to a bare syscall and fails with "NFS: mount program didn't pass
    # remote address". A guest without an NFS client cannot mount the export.
    install, _ = _guest(
        storage_vm,
        "command -v mount.nfs >/dev/null && echo NFS_CLIENT_PRESENT || "
        "(sudo dnf -y install nfs-utils >/dev/null 2>&1 && echo NFS_CLIENT_INSTALLED) || echo NFS_CLIENT_MISSING",
        timeout=300,
    )
    assert "NFS_CLIENT_MISSING" not in install, (
        f"the guest has no NFS client and could not install nfs-utils: {install!r}"
    )

    mount, status = _guest(
        storage_vm,
        f"sudo mkdir -p {MOUNTPOINT}; sudo umount {MOUNTPOINT} 2>/dev/null || true; "
        f"sudo mount -t nfs -o vers=4.1,noresvport {storage_endpoint.server}:{storage_endpoint.export} {MOUNTPOINT} "
        f"&& echo {shlex.quote(marker)} | sudo tee {guest_path} >/dev/null && sync && echo MOUNTED_AND_WRITTEN",
        timeout=180,
    )
    assert status == 0 and "MOUNTED_AND_WRITTEN" in mount, f"mount/write failed on the guest: {mount!r}"

    try:
        poll_until(
            fn=lambda: _server_has_file(storage_endpoint, server_path),
            until=bool,
            retries=12,
            delay=5,
            description=f"{marker} to appear on {storage_endpoint.export}",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=server_path,
        )
    finally:
        _guest(storage_vm, f"sudo umount {MOUNTPOINT} || true", timeout=60)


@pytest.mark.requires_vmaas
def test_provisioned_size_matches_the_disk_request(storage_vm: dict[str, str], k8s_hub_client: K8sClient) -> None:
    """The volume carries the requested size, so the array, not Kubernetes alone, sized it."""
    pvc = k8s_hub_client.get_json(
        resource="pvc", name=f"{storage_vm['cr']}-root-disk", namespace=storage_vm["vm_namespace"]
    )
    capacity = pvc.get("status", {}).get("capacity", {}).get("storage", "")
    assert capacity == f"{BOOT_DISK_GIB}Gi", (
        f"root disk capacity is {capacity!r}, expected the {BOOT_DISK_GIB}Gi request"
    )


@pytest.mark.requires_vmaas
def test_block_tier_boot_disk_attaches(
    storage_nat: dict[str, str],
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_block_tier: str,
    vm_template: str,
    net_ssh_public_key: str,
    net_test_run_id: str,
) -> None:
    """A boot disk on the block tier binds as Block and attaches to a running VM.

    The NFS tier proves provisioning and the data path; this covers what it does not: a
    ``volumeMode: Block`` volume on the other StorageClass, which is what makes KubeVirt
    call ControllerPublishVolume and resolve the tenant's VIP pool on the block driver.
    """
    if not default_storage_block_tier:
        pytest.skip("no block storage tier configured (OSAC_STORAGE_BLOCK_TIER)")
    tier = default_storage_block_tier
    secret_name = f"e2e-block-key-{net_test_run_id}"
    with registered_ssh_key_secret(cli, net_ssh_public_key, secret_name):
        ci_id = cli.create_compute_instance(
            template=vm_template,
            name=f"block-vm-{net_test_run_id}",
            network_attachments=[
                {"subnet": storage_nat["subnet_id"], "security_groups": [storage_nat["security_group_id"]]}
            ],
            ssh_key=secret_name,
            instance_type=default_instance_type,
            disk_image=default_disk_image,
            boot_disk_storage_tier=tier,
        )
        cr_name = ""
        namespace = ""
        vm = {"name": f"block-vm-{net_test_run_id}", "cr": "", "vm_namespace": ""}
        try:
            stack.register_guest_snapshot("block-vm", [vm], IDENTITY)
            cr_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
            vm["cr"] = cr_name
            wait_for_provision(k8s=k8s_hub_client, name=cr_name)
            wait_for_running(k8s=k8s_hub_client, name=cr_name)
            namespace = poll_until(
                fn=lambda: k8s_hub_client.get_compute_instance_vm_namespace(name=cr_name),
                until=bool,
                retries=60,
                delay=5,
                description=f"VMI namespace for {cr_name}",
                resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
                resource_id=cr_name,
            )
            vm["vm_namespace"] = namespace
            pvc = k8s_hub_client.get_json(resource="pvc", name=f"{cr_name}-root-disk", namespace=namespace)
            ci = k8s_hub_client.get_json(resource="computeinstance", name=cr_name)
            tenant = ci.get("status", {}).get("tenantReference", {}).get("name", "") or ci.get("metadata", {}).get(
                "annotations", {}
            ).get("osac.openshift.io/tenant", "")
            assert tenant, f"ComputeInstance {cr_name} has no tenant reference"
            expected_class = k8s_hub_client.get_storage_class_for_tier(tier_name=tier, tenant_name=tenant)
            phase = pvc.get("status", {}).get("phase")
            storage_class = pvc.get("spec", {}).get("storageClassName", "")
            volume_mode = pvc.get("spec", {}).get("volumeMode", "Filesystem")
            assert storage_class == expected_class, (
                f"boot disk is on StorageClass {storage_class!r}, expected {expected_class!r} for tier {tier!r}"
            )
            assert volume_mode == "Block", f"block tier boot disk is {volume_mode!r}, expected 'Block'"
            assert phase == "Bound", f"boot disk {cr_name}-root-disk is {phase!r}"
        finally:
            stack.unregister_guest_snapshot("block-vm")
            cli.delete_compute_instance(uuid=ci_id)
            if cr_name:
                wait_for_deletion(k8s=k8s_hub_client, name=cr_name)
            if namespace:
                with contextlib.suppress(Exception):
                    guest_ssh.remove_helper(namespace)
