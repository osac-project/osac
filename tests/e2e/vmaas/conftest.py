from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import uuid
from collections.abc import Callable, Iterator
from pathlib import Path

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    delete_instance_type_if_present,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
    wait_for_tenant_condition,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env
from tests.e2e.vmaas.networking_lifecycle_helpers import (
    create_and_wait_for_subnet,
    create_and_wait_for_virtual_network,
    delete_and_wait_for_security_group,
    delete_and_wait_for_subnet,
    delete_and_wait_for_virtual_network,
)

DEFAULT_IT_VCPUS: int = 2
DEFAULT_IT_MEMORY_GIB: int = 4

# Shared DiskImage source for CLI-based ComputeInstance scaffolding. Pinned (not
# :latest) to match the source_ref the gRPC AC tests provision and for CI stability.
DEFAULT_DISK_IMAGE_SOURCE_REF: str = "quay.io/containerdisks/fedora:41"


@pytest.fixture
def compute_instance_spec_editor(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> Callable[[dict[str, object]], None]:
    """Set spec fields for the next CLI edit without changing the other fields."""
    editor = tmp_path / "edit-compute-instance.py"
    editor.write_text(
        f"#!{sys.executable}\n"
        "import json, os, sys\n"
        "from pathlib import Path\n"
        "path = Path(sys.argv[1])\n"
        "instance = json.loads(path.read_text())\n"
        "instance['spec'].update(json.loads(os.environ['OSAC_E2E_COMPUTE_INSTANCE_SPEC']))\n"
        "path.write_text(json.dumps(instance))\n",
        encoding="utf-8",
    )
    editor.chmod(0o700)
    monkeypatch.setenv("EDITOR", str(editor))

    def set_fields(fields: dict[str, object]) -> None:
        monkeypatch.setenv("OSAC_E2E_COMPUTE_INSTANCE_SPEC", json.dumps(fields))

    return set_fields


@pytest.fixture(scope="session")
def k8s_virt_client(namespace: str) -> K8sClient:
    """Kubernetes client for the cluster where VirtualMachines actually land.

    OSAC_VM_KUBECONFIG identifies it explicitly; in a vcluster run the hub is
    the vcluster and the VMs land on the outer cluster, so this is the outer
    kubeconfig while OSAC_HUB_KUBECONFIG (or KUBECONFIG) is the vcluster one.
    """
    vm_kubeconfig: str = os.environ["OSAC_VM_KUBECONFIG"]
    return K8sClient(namespace=namespace, kubeconfig=vm_kubeconfig)


@pytest.fixture(scope="session")
def vm_template() -> str:
    return env("OSAC_VM_TEMPLATE", "ocp-virt-vm")


@pytest.fixture(scope="session")
def test_run_id() -> str:
    """Unique ID for this test run to avoid resource name conflicts."""
    return str(uuid.uuid4())[:8]


@pytest.fixture(scope="session")
def default_networking(grpc: GRPCClient, k8s_hub_client: K8sClient, test_run_id: str) -> dict[str, str]:
    """
    Create default networking resources (VirtualNetwork + Subnet) for VM tests.

    Uses unique names per test run to avoid conflicts with leftover resources
    from interrupted previous runs.

    Returns:
        dict with keys: 'virtual_network_id', 'subnet_id'
    """
    # Track created resources for cleanup on setup failure
    vn_id: str | None = None
    vn_cr_name: str | None = None
    security_group_id: str | None = None
    security_group_cr_name: str | None = None
    subnet_id: str | None = None
    subnet_cr_name: str | None = None

    try:
        # Create virtual network with unique name
        vn_name = f"test-vn-{test_run_id}"
        print("\nCreating VirtualNetwork")
        vn_id, vn_cr_name = create_and_wait_for_virtual_network(grpc, k8s_hub_client, vn_name, "172.19.0.0/16")
        print("VirtualNetwork is Ready")

        # Create subnet with unique name
        print("Creating Subnet")
        subnet_id, subnet_cr_name = create_and_wait_for_subnet(
            grpc, k8s_hub_client, vn_id, "172.19.100.0/24", name_prefix=f"test-subnet-{test_run_id}"
        )
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)
        print("Subnet is Ready")

        # Keep the shared test network permissive like the pre-SecurityGroup setup.
        security_group_id = grpc.create_security_group_with_rules(
            name=f"test-sg-{test_run_id}",
            virtual_network=vn_id,
            ingress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
        )
        security_group_cr_name = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=security_group_id)
        wait_for_security_group_ready(k8s=k8s_hub_client, name=security_group_cr_name)
        # Close the CR-Ready-versus-database-PENDING race for the first VM
        # created after this session fixture: the feedback loop can lag the CR
        # status, and ComputeInstances/Create rejects a PENDING security group.
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=security_group_id)
        print("SecurityGroup is Ready")

        yield {
            "virtual_network_id": vn_id,
            "virtual_network_cr_name": vn_cr_name,
            "security_group_id": security_group_id,
            "security_group_cr_name": security_group_cr_name,
            "subnet_id": subnet_id,
            "subnet_cr_name": subnet_cr_name,
        }
    finally:
        print("\nCleaning up test networking resources")
        if security_group_id:
            try:
                print("Deleting SecurityGroup...")
                delete_and_wait_for_security_group(grpc, k8s_hub_client, security_group_id, security_group_cr_name)
                print("SecurityGroup deleted")
            except Exception:
                print("WARNING: Failed to delete security group")
        if subnet_id and subnet_cr_name:
            try:
                print("Deleting Subnet...")
                delete_and_wait_for_subnet(grpc, k8s_hub_client, subnet_id, subnet_cr_name)
                print("Subnet deleted")
            except Exception:
                print("WARNING: Failed to delete subnet")
        if vn_id and vn_cr_name:
            try:
                print("Deleting VirtualNetwork...")
                delete_and_wait_for_virtual_network(grpc, k8s_hub_client, vn_id, vn_cr_name)
                print("VirtualNetwork deleted")
            except Exception:
                print("WARNING: Failed to delete virtual network")


@pytest.fixture(scope="session")
def default_subnet(default_networking: dict[str, str]) -> str:
    """Convenience fixture that returns just the subnet ID (for CLI/gRPC API usage)."""
    return default_networking["subnet_id"]


@pytest.fixture(scope="session")
def default_subnet_ref(default_networking: dict[str, str]) -> str:
    """Convenience fixture that returns the subnet CR name (for K8s API usage)."""
    return default_networking["subnet_cr_name"]


@pytest.fixture(scope="session")
def default_security_group(default_networking: dict[str, str]) -> str:
    """Convenience fixture that returns the shared VM test SecurityGroup ID."""
    return default_networking["security_group_id"]


@pytest.fixture(scope="session")
def default_network_attachment(default_subnet: str, default_security_group: str) -> dict[str, object]:
    """Return a permissive explicit network attachment for VM creation tests."""
    return {"subnet": default_subnet, "security_groups": [default_security_group]}


@pytest.fixture(scope="session")
def default_instance_type(private_grpc: GRPCClient, test_run_id: str) -> Iterator[str]:
    """Create a default ACTIVE instance type for VM tests; clean up after."""
    it_name = f"e2e-default-it-{test_run_id}"
    private_grpc.create_instance_type(
        name=it_name, vcpus=DEFAULT_IT_VCPUS, memory_gib=DEFAULT_IT_MEMORY_GIB, description="Default E2E instance type"
    )
    yield it_name
    delete_instance_type_if_present(grpc=private_grpc, name=it_name)


@pytest.fixture(scope="session")
def default_disk_image(grpc: GRPCClient, test_run_id: str) -> Iterator[str]:
    """Create a default AVAILABLE Linux DiskImage for CLI-based VM tests; clean up after.

    Mirrors ``default_instance_type`` but diverges in two API-driven ways:
    DiskImages/Create is a PUBLIC API (uses ``grpc``, not ``private_grpc``), and a
    DiskImage carries its own UUID distinct from its name — so we capture the id
    returned at create and delete by id, while yielding the name the CLI's
    ``--disk-image`` flag needs.
    """
    di_name = f"e2e-default-di-{test_run_id}"
    di_id = grpc.create_disk_image(
        name=di_name,
        source_ref=DEFAULT_DISK_IMAGE_SOURCE_REF,
        guest_os_family="GUEST_OS_FAMILY_LINUX",
        architecture=["ARCHITECTURE_AMD64"],
    )
    yield di_name
    try:
        grpc.delete_disk_image(disk_image_id=di_id)
    except subprocess.CalledProcessError as e:
        output = ((e.stdout or "") + (e.stderr or "")).lower()
        # Tolerate only an already-deleted DiskImage; surface in-use/failedprecondition (leaked CI).
        if "not found" not in output:
            raise


@pytest.fixture(scope="session")
def additional_storage_tiers(private_grpc: GRPCClient, test_run_id: str) -> Iterator[dict[str, dict[str, str]]]:
    """
    Create additional storage tiers on the real backend for multi-tier tests.

    Uses the installer-provided "local" backend (real LVMS infrastructure).
    """
    # Get the real backend ID from the "local" tier
    local_tier = private_grpc.get_storage_tier(name="local")
    real_backend_id = local_tier["spec"]["backends"][0]["backendId"]

    created_tiers: dict[str, dict[str, str]] = {}

    try:
        # Create fast tier on REAL backend
        fast_name = f"e2e-tier-fast-{test_run_id}"
        fast_id = private_grpc.create_storage_tier(name=fast_name, backend_id=real_backend_id)
        created_tiers["fast"] = {"name": fast_name, "id": fast_id}

        # Create archive tier on REAL backend
        archive_name = f"e2e-tier-archive-{test_run_id}"
        archive_id = private_grpc.create_storage_tier(name=archive_name, backend_id=real_backend_id)
        created_tiers["archive"] = {"name": archive_name, "id": archive_id}

        yield created_tiers
    finally:
        # Cleanup tiers (but NOT the backend - it's real infrastructure)
        for tier_info in created_tiers.values():
            try:
                private_grpc.delete_storage_tier(tier_id=tier_info["id"])
            except subprocess.CalledProcessError as e:
                output = ((e.stdout or "") + (e.stderr or "")).lower()
                if "not found" not in output:
                    raise


@pytest.fixture(scope="session", autouse=True)
def _wait_for_tenant_storage_ready(cluster_tenants: None, k8s_hub_client: K8sClient, namespace: str) -> None:
    """Wait for ClusterStorageReady=True before any VMaaS tests if storage is configured.

    When storageFulfillment is enabled, the storage controller triggers AAP jobs to
    create per-tenant StorageClasses. Those jobs consume AAP executor slots. Compute
    instance provisioning jobs that run while storage jobs are still queued time out
    after 600s waiting for an executor. This fixture waits for storage setup to
    complete before tests begin, eliminating the queue contention.

    Polls for up to 30s to detect whether the ClusterStorageReady condition exists;
    if it never appears the environment has no storage configured and we skip the wait.
    """
    condition: str = ""
    for attempt in range(6):  # 6 x 5s sleeps, 7 reads total
        condition = k8s_hub_client.get_tenant_condition_status(
            name=namespace, condition_type="ClusterStorageReady", checked=False
        )
        if condition:
            break
        if attempt < 5:
            time.sleep(5)
    else:
        # Final read after the last sleep — avoids missing the condition
        # if it appears during the delay after the 6th check.
        time.sleep(5)
        condition = k8s_hub_client.get_tenant_condition_status(
            name=namespace, condition_type="ClusterStorageReady", checked=False
        )

    if not condition or condition == "True":
        return

    wait_for_tenant_condition(k8s=k8s_hub_client, name=namespace, condition_type="ClusterStorageReady")


@pytest.fixture(scope="session", autouse=True)
def _set_cli_default_instance_type(cli: OsacCLI, default_instance_type: str) -> None:
    """Wire the session-scoped default instance type into the shared CLI fixture."""
    cli.default_instance_type = default_instance_type


@pytest.fixture(scope="session", autouse=True)
def _set_cli_default_disk_image(cli: OsacCLI, default_disk_image: str) -> None:
    """Wire the session-scoped default disk image into the shared CLI fixture."""
    cli.default_disk_image = default_disk_image


@pytest.fixture(scope="session", autouse=True)
def _set_cli_default_storage_tier(cli: OsacCLI, default_storage_tier: str) -> None:
    """Wire the session-scoped default storage tier into the shared CLI fixture."""
    cli.default_storage_tier = default_storage_tier
