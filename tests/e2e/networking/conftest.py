from __future__ import annotations

import os
import uuid
from collections.abc import Generator, Iterator
from pathlib import Path

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient, host_quota_dimension
from tests.e2e.core.helpers import registered_ssh_key_secret
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.lab_setup import ensure_bmi_catalog_item, ensure_lab_bmi_instance_type, wait_for_bmi_template
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env
from tests.e2e.networking.bmaas import bmi_ssh


@pytest.fixture(scope="session")
def external_ip_pool_name() -> str:
    return env("OSAC_EXTERNAL_IP_POOL", "tenant-external-pool")


@pytest.fixture(scope="session")
def external_ip_pool_cidr() -> str:
    return env("OSAC_EXTERNAL_IP_POOL_CIDR", "198.51.100.24/29")


@pytest.fixture(scope="session")
def _bmi_template_published(private_grpc: GRPCClient, bmi_template: str) -> None:
    """Wait once per session for AAP to publish the BareMetalInstance template."""
    wait_for_bmi_template(private_grpc, template=bmi_template)


@pytest.fixture(scope="session")
def auto_eip_catalog_item_name(private_grpc: GRPCClient, bmi_template: str, _bmi_template_published: None) -> str:
    name = env("OSAC_BMI_AUTO_EIP_CATALOG_ITEM", "ci-bm-auto-eip")
    ensure_bmi_catalog_item(private_grpc, name=name, template=bmi_template, auto_external_ip=True)
    return name


@pytest.fixture(scope="session")
def mgmt_cluster_ip() -> str:
    return env("OSAC_MGMT_CLUSTER_IP", "192.168.40.2")


@pytest.fixture(scope="session")
def net_test_run_id() -> str:
    return uuid.uuid4().hex[:8]


@pytest.fixture(scope="session")
def bmi_network_interface() -> str:
    """Configured guest-visible interface name for BareMetalInstance networking."""
    return env("OSAC_BMI_NETWORK_INTERFACE")


@pytest.fixture(scope="session")
def k8s_virt_client(namespace: str) -> K8sClient:
    """Kubernetes client for VMIs in the workload cluster used by networking E2Es."""
    vm_kubeconfig = os.environ.get("OSAC_VM_KUBECONFIG", "").strip()
    if not vm_kubeconfig:
        raise RuntimeError("OSAC_VM_KUBECONFIG must identify the VM cluster kubeconfig")
    return K8sClient(namespace=namespace, kubeconfig=vm_kubeconfig)


@pytest.fixture(scope="session")
def vm_template() -> str:
    """ComputeInstance template for VMaaS networking E2Es."""
    return env("OSAC_VM_TEMPLATE", "ocp-virt-vm")


@pytest.fixture(scope="session")
def bmi_disk_image(private_grpc: GRPCClient, net_test_run_id: str) -> Generator[str, None, None]:
    """Create the temporary BMaaS disk image shared by Netris connectivity tests."""
    disk_image_name = f"e2e-netris-bmi-di-{net_test_run_id}"
    disk_image_id = private_grpc.create_disk_image(
        name=disk_image_name, source_ref="oci://quay.io/osac-project/fedora-cloud-bmi:44", api=PRIVATE_API
    )

    yield disk_image_name

    try:
        private_grpc.delete_disk_image(disk_image_id=disk_image_id, api=PRIVATE_API)
    except Exception as exc:
        print(f"WARNING: Failed to delete DiskImage {disk_image_id}: {exc}")


@pytest.fixture(scope="session")
def bmi_template() -> str:
    return env("OSAC_BMI_TEMPLATE", "bm-host-provisioning")


@pytest.fixture(scope="session")
def bmh_namespace() -> str:
    return env("OSAC_BMH_NAMESPACE", "host-inventory")


@pytest.fixture(scope="session")
def bmh_ssh_hosts() -> dict[str, str]:
    return bmi_ssh.parse_ssh_hosts(env("OSAC_BMH_SSH_HOSTS"))


@pytest.fixture(scope="session")
def catalog_item_name(private_grpc: GRPCClient, bmi_template: str, _bmi_template_published: None) -> str:
    name = env("OSAC_BMI_CATALOG_ITEM", "ci-bm-default")
    ensure_bmi_catalog_item(private_grpc, name=name, template=bmi_template, auto_external_ip=False)
    return name


@pytest.fixture(scope="session")
def configured_bmi_disk_image() -> str:
    """Disk image name from the environment. Empty when OSAC_BMI_DISK_IMAGE is unset."""
    return env("OSAC_BMI_DISK_IMAGE", "").strip()


@pytest.fixture(scope="session")
def bmi_instance_type(private_grpc: GRPCClient) -> str:
    """Send spec.instance_type only when that BareMetalInstanceType exists.

    Labs often export OSAC_BMI_INSTANCE_TYPE=default even when no types are cataloged.

    A resolved type also gets its dimension's quota default: a BMI of the type
    counts against bare_metal.instances.<name>, and when quota enforcement is
    enabled the tenant's first BMI of the type is refused without it.
    """
    requested = os.environ.get("OSAC_BMI_INSTANCE_TYPE", "").strip() or os.environ.get("OSAC_BM_HOST_TYPE", "").strip()
    if not requested:
        return ""
    items = private_grpc.call(service="osac.private.v1.BareMetalInstanceTypes/List").get("items") or []
    names = {str((item.get("metadata") or {}).get("name") or "") for item in items}
    if requested not in names:
        host_label = os.environ.get("OSAC_BMI_INSTANCE_TYPE_HOST_LABEL", "").strip()
        if not host_label:
            return ""
        ensure_lab_bmi_instance_type(
            private_grpc,
            name=requested,
            host_label=host_label,
            cores=int(env("OSAC_BMI_INSTANCE_TYPE_CORES", "4")),
            memory_gb=int(env("OSAC_BMI_INSTANCE_TYPE_MEMORY_GB", "8")),
            network_interface=env("OSAC_BMI_NETWORK_INTERFACE"),
        )
    private_grpc.set_quota_default(dimension=host_quota_dimension(requested))
    return requested


@pytest.fixture(scope="session")
def bmi_user_data() -> str:
    path = os.environ.get("OSAC_BMI_USER_DATA_FILE", "").strip()
    if path:
        return Path(path).read_text()
    inline = os.environ.get("OSAC_BMI_USER_DATA", "").strip()
    if inline:
        return inline
    return "#cloud-config\nmanage_etc_hosts: false\n"


@pytest.fixture(scope="session")
def net_ssh_public_key() -> str:
    """Pubkey injected into the BMI must match OSAC_BMI_SSH_IDENTITY used by guest_ssh.

    OSAC_BMI_SSH_PUBLIC_KEY may be a file path or the key material (ssh-ed25519 …).
    """
    explicit = os.environ.get("OSAC_BMI_SSH_PUBLIC_KEY", "").strip()
    if explicit:
        if explicit.startswith(("ssh-", "ecdsa-", "sk-")):
            return explicit
        return Path(explicit).read_text().strip()
    identity = os.environ.get("OSAC_BMI_SSH_IDENTITY", "/root/.ssh/id_rsa")
    pub = Path(identity + ".pub")
    if pub.is_file():
        return pub.read_text().strip()
    return Path(env("OSAC_BMI_SSH_PUBLIC_KEY", "/root/.ssh/id_rsa.pub")).read_text().strip()


@pytest.fixture(scope="session")
def net_ssh_key_secret(cli: OsacCLI, net_ssh_public_key: str, net_test_run_id: str) -> Iterator[str]:
    """Register the public key as the tenant Secret referenced by the suite's BMIs.

    The CLI --ssh-key flag takes a registered SSH public-key Secret name.
    """
    with registered_ssh_key_secret(cli, net_ssh_public_key, f"e2e-bmaas-net-key-{net_test_run_id}") as name:
        yield name
