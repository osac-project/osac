from __future__ import annotations

import subprocess
import tempfile
import uuid
from collections.abc import Generator, Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import bmi_instance_type_for_tests, registered_ssh_key_secret
from tests.e2e.core.inventory import InventoryBackend, make_inventory_backend
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env
from tests.e2e.networking.setup import ensure_shared_bmi_instance_type

BMI_DISK_IMAGE_SOURCE_REF = "oci://quay.io/osac-project/fedora-cloud-bmi:44"

# key=value label of the hosts that only the inventory exhaustion test may use. The lab sets it when it
# labeled such hosts. The other tests then keep their hosts and can run at the same time.
EXHAUSTION_HOST_LABEL_ENV = "OSAC_BMI_EXHAUSTION_HOST_LABEL"


@dataclass(frozen=True)
class ExhaustionPool:
    """The hosts the inventory exhaustion test uses up, and the catalog item that allocates only from them."""

    catalog_item: str
    host_selector: dict[str, str] | None  # None: every host of the inventory


@pytest.hookimpl(trylast=True)
def pytest_collection_modifyitems(config: pytest.Config, items: list[pytest.Item]) -> None:
    """Order the tests for parallel workers when the exhaustion test has hosts of its own.

    ``--dist load`` gives every worker two tests at the start, and the second one stays behind the first. So the
    exhaustion test, by far the longest, comes first, and the second test of its worker is one that needs no host
    and takes seconds. xdist deals out pairs, or one test at a time in turns when there are too few for pairs.
    """
    if not env(EXHAUSTION_HOST_LABEL_ENV, "").strip():
        return

    def uses(item: pytest.Item, fixture: str) -> bool:
        return fixture in getattr(item, "fixturenames", [])

    longest = [item for item in items if uses(item, "exhaustion_pool")]
    if not longest:
        return
    quick = [item for item in items if not uses(item, "inventory_hosts")]
    ordered = longest + [item for item in items if item not in longest and item not in quick]
    workers = int(getattr(config, "workerinput", {}).get("workercount", 1))
    second = 1 if len(items) >= 2 * workers else workers
    items[:] = ordered[:second] + quick + ordered[second:]


@pytest.fixture(scope="session")
def bmi_template() -> str:
    return env("OSAC_BMI_TEMPLATE", "bm-host-provisioning")


@pytest.fixture(scope="session")
def bmi_instance_type(
    private_grpc: GRPCClient,
    bmi_template: str,
    inventory_backend: InventoryBackend,
    shared_bmi_instance_type: str | None,
) -> Generator[str, None, None]:
    yield from bmi_instance_type_for_tests(
        private_grpc,
        template_name=bmi_template,
        configured=shared_bmi_instance_type or env("OSAC_BMI_INSTANCE_TYPE", "").strip(),
        host_selector=inventory_backend.default_host_selector(),
    )


@pytest.fixture(scope="session")
def inventory_backend(k8s_hub_client: K8sClient, namespace: str) -> Generator[InventoryBackend, None, None]:
    """Inventory backend selected by OSAC_INVENTORY_BACKEND (default metal3).

    On netbox:
    - connection settings come from the deployed BMF configuration (Secrets
      in the OSAC namespace),
    - ``OSAC_NETBOX_*`` env vars are debug overrides only.
    """
    backend = make_inventory_backend(k8s=k8s_hub_client, namespace=namespace)
    yield backend
    backend.close()


@pytest.fixture(scope="session")
def inventory_hosts(inventory_backend: InventoryBackend) -> Iterator[None]:
    """Assert the pre-staged inventory has an available host.

    Both backends stage their inventory before the suite starts — never
    the tests or the OSAC operators:
    - metal3: BMHs enrolled by the lab/CI infrastructure (the netris
      Ansible backend) or the platform admin.
    - netbox: devices staged by the provider reconcile
      (setup-virtual-netbox-devices.sh).
    """
    inventory_backend.ensure_available_hosts()
    yield


@pytest.fixture(scope="session")
def test_run_id() -> str:
    return str(uuid.uuid4())[:8]


@pytest.fixture(scope="session")
def bmi_ssh_identity() -> Iterator[Path]:
    with tempfile.TemporaryDirectory() as tmpdir:
        key_path = Path(tmpdir) / "bmi-test-key"
        subprocess.run(
            ["ssh-keygen", "-t", "ed25519", "-f", str(key_path), "-N", "", "-C", "bmi-e2e-test"],
            capture_output=True,
            check=True,
        )
        yield key_path


@pytest.fixture(scope="session")
def ssh_public_key(bmi_ssh_identity: Path) -> str:
    return bmi_ssh_identity.with_suffix(".pub").read_text().strip()


@pytest.fixture(scope="session")
def bmi_disk_image(private_grpc: GRPCClient, test_run_id: str) -> Generator[str, None, None]:
    """Create a default DiskImage for BMaaS E2E tests and clean it up afterward."""
    di_name = f"e2e-bmi-di-{test_run_id}"
    di_id = private_grpc.create_disk_image(
        name=di_name,
        source_ref=BMI_DISK_IMAGE_SOURCE_REF,
        architecture=["ARCHITECTURE_AMD64", "ARCHITECTURE_ARM64"],
        api=PRIVATE_API,
    )

    yield di_name

    try:
        private_grpc.delete_disk_image(disk_image_id=di_id, api=PRIVATE_API)
    except Exception as e:
        print(f"WARNING: Failed to delete disk image {di_id}: {e}")


@pytest.fixture(scope="session")
def ssh_key_secret(jwt_cli_user: OsacCLI, ssh_public_key: str, test_run_id: str) -> Iterator[str]:
    """Register the generated public key as the tenant Secret used by BMaaS tests."""
    with registered_ssh_key_secret(jwt_cli_user, ssh_public_key, f"e2e-bmaas-key-{test_run_id}") as name:
        yield name


@pytest.fixture(scope="session")
def catalog_item(
    grpc: GRPCClient,
    bmi_template: str,
    bmi_instance_type: str,
    test_run_id: str,
    bmi_disk_image: str,
    ssh_key_secret: str,
) -> Generator[str, None, None]:
    with _temporary_catalog_item(
        grpc,
        name=f"e2e-bmaas-{test_run_id}",
        template=bmi_template,
        instance_type=bmi_instance_type,
        disk_image=bmi_disk_image,
        ssh_key=ssh_key_secret,
    ) as item:
        yield item


@pytest.fixture(scope="session")
def exhaustion_pool(
    request: pytest.FixtureRequest,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    bmi_template: str,
    test_run_id: str,
    bmi_disk_image: str,
    ssh_key_secret: str,
) -> Generator[ExhaustionPool, None, None]:
    """The hosts labeled for the exhaustion test when the lab has them, otherwise the whole inventory."""
    host_label = env(EXHAUSTION_HOST_LABEL_ENV, "").strip()
    if not host_label:
        yield ExhaustionPool(catalog_item=request.getfixturevalue("catalog_item"), host_selector=None)
        return
    key, _, instance_type = host_label.partition("=")
    ensure_shared_bmi_instance_type(
        private_grpc,
        name=instance_type,
        host_label=host_label,
        cores=int(env("OSAC_BMI_INSTANCE_TYPE_CORES", "4")),
        memory_gb=int(env("OSAC_BMI_INSTANCE_TYPE_MEMORY_GB", "8")),
        network_interface=env("OSAC_BMI_NETWORK_INTERFACE"),
    )
    with _temporary_catalog_item(
        grpc,
        name=f"e2e-bmaas-exhaustion-{test_run_id}",
        template=bmi_template,
        instance_type=instance_type,
        disk_image=bmi_disk_image,
        ssh_key=ssh_key_secret,
    ) as item:
        yield ExhaustionPool(catalog_item=item, host_selector={key: instance_type})


@contextmanager
def _temporary_catalog_item(
    grpc: GRPCClient, *, name: str, template: str, instance_type: str, disk_image: str, ssh_key: str
) -> Generator[str, None, None]:
    print(f"\nCreating BareMetalInstanceCatalogItem: {name}")
    item_id: str = grpc.create_baremetal_instance_catalog_item(
        name=name,
        title=f"E2E BMaaS Test ({name})",
        description="Temporary catalog item for BMaaS E2E tests",
        template=template,
        fields={
            "ssh_key": {"editable": {"default_value": {"name": ssh_key}}},
            "disk_image": {"editable": {"default_value": {"name": disk_image}}},
            "instance_type": {"editable": {"default_value": {"name": instance_type, "shared": True}}},
        },
    )
    print(f"CatalogItem created: {item_id}")

    yield item_id

    try:
        print(f"\nDeleting BareMetalInstanceCatalogItem {item_id}...")
        grpc.delete_baremetal_instance_catalog_item(item_id=item_id)
        print(f"CatalogItem {item_id} deleted")
    except Exception as e:
        print(f"WARNING: Failed to delete catalog item {item_id}: {e}")
