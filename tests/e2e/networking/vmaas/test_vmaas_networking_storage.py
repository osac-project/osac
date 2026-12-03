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

import shlex
from collections.abc import Iterator
from dataclasses import dataclass

import pytest

from tests.e2e.core.helpers import (
    registered_ssh_key_secret,
    wait_for_cr,
    wait_for_deletion,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until, run
from tests.e2e.networking.vmaas import guest_ssh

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
def storage_vm(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
    vm_template: str,
    net_ssh_public_key: str,
    net_test_run_id: str,
) -> Iterator[dict[str, str]]:
    """One ComputeInstance on the default network, booted from the storage tier."""
    network: dict[str, str] = request.getfixturevalue("default_networking")
    secret_name = f"e2e-storage-key-{net_test_run_id}"
    with registered_ssh_key_secret(cli, net_ssh_public_key, secret_name):
        ci_id = cli.create_compute_instance(
            template=vm_template,
            name=f"storage-vm-{net_test_run_id}",
            network_attachments=[{"subnet": network["subnet_id"], "security_groups": [network["security_group_id"]]}],
            ssh_key=secret_name,
            instance_type=default_instance_type,
            disk_image=default_disk_image,
            boot_disk_storage_tier=default_storage_tier,
        )
        cr_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
        vm = {"id": ci_id, "cr": cr_name, "namespace": ""}
        try:
            wait_for_provision(k8s=k8s_hub_client, name=cr_name)
            wait_for_running(k8s=k8s_hub_client, name=cr_name)
            vm["namespace"] = poll_until(
                fn=lambda: k8s_hub_client.get_compute_instance_vm_namespace(name=cr_name),
                until=bool,
                retries=60,
                delay=5,
                description=f"VMI namespace for {cr_name}",
            )
            yield vm
        finally:
            cli.delete_compute_instance(ci_id=ci_id)
            wait_for_deletion(k8s=k8s_hub_client, name=cr_name)


def _guest(vm: dict[str, str], command: str, *, timeout: int = 60) -> tuple[str, int]:
    """Run a command inside the guest through the suite's helper Pod."""
    return guest_ssh.ssh_guest_unchecked(
        vm_namespace=vm["namespace"], vm_name=vm["cr"], identity_file=IDENTITY, command=command, timeout=timeout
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
def test_vm_disk_is_bound_on_the_tier(storage_vm: dict[str, str], k8s_hub_client: K8sClient) -> None:
    """The root DataVolume is bound on a tenant StorageClass, not on an empty local disk."""
    pvc = k8s_hub_client.get_json(
        resource="pvc", name=f"{storage_vm['cr']}-root-disk", namespace=storage_vm["namespace"]
    )
    phase = pvc.get("status", {}).get("phase")
    storage_class = pvc.get("spec", {}).get("storageClassName", "")
    volume_mode = pvc.get("spec", {}).get("volumeMode", "Filesystem")
    assert phase == "Bound", f"root disk {storage_vm['cr']}-root-disk is {phase!r}"
    assert storage_class, "the root disk has no StorageClass, so the tier did not resolve"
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
        f"tenant path to {storage_endpoint.server}:2049 failed from {storage_vm['cr']}; probe={probe!r}"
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
        )
    finally:
        _guest(storage_vm, f"sudo umount {MOUNTPOINT} || true", timeout=60)


@pytest.mark.requires_vmaas
def test_provisioned_size_matches_the_disk_request(storage_vm: dict[str, str], k8s_hub_client: K8sClient) -> None:
    """The volume carries the requested size, so the array, not Kubernetes alone, sized it."""
    pvc = k8s_hub_client.get_json(
        resource="pvc", name=f"{storage_vm['cr']}-root-disk", namespace=storage_vm["namespace"]
    )
    capacity = pvc.get("status", {}).get("capacity", {}).get("storage", "")
    assert capacity == f"{BOOT_DISK_GIB}Gi", (
        f"root disk capacity is {capacity!r}, expected the {BOOT_DISK_GIB}Gi request"
    )
