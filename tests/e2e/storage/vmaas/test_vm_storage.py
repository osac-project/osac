"""VM disks on the storage tiers.

The tests name no storage product: the deployment says which tiers to use.

- ``OSAC_STORAGE_TIER``: the tier of the first VM's boot disk.
- ``OSAC_STORAGE_BLOCK_TIER``: a block tier; its test skips without one.

Run serially: the VMs are shared by the tests of the package.
"""

from __future__ import annotations

import pytest

from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.storage.vmaas.conftest import BOOT_DISK_GIB, StorageVM


def _assert_boot_disk_on_tier(k8s: K8sClient, vm: StorageVM) -> str:
    """Check the boot disk is bound, on the tier's StorageClass and of the requested size; return its volume mode."""
    pvc = k8s.get_json(resource="pvc", name=f"{vm.cr}-root-disk", namespace=vm.namespace)
    ci = k8s.get_json(resource="computeinstance", name=vm.cr)
    tenant = ci.get("status", {}).get("tenantReference", {}).get("name", "") or ci.get("metadata", {}).get(
        "annotations", {}
    ).get("osac.openshift.io/tenant", "")
    assert tenant, f"ComputeInstance {vm.cr} has no tenant reference"
    # A bound PVC on any class would pass a mere presence check, so resolve the class
    # the requested tier maps to for this tenant and compare names.
    expected_class = k8s.get_storage_class_for_tier(tier_name=vm.tier, tenant_name=tenant)
    storage_class = pvc.get("spec", {}).get("storageClassName", "")
    phase = pvc.get("status", {}).get("phase")
    capacity = pvc.get("status", {}).get("capacity", {}).get("storage", "")
    assert phase == "Bound", f"boot disk of {vm.cr} is {phase!r}"
    assert storage_class == expected_class, (
        f"boot disk is on StorageClass {storage_class!r}, expected {expected_class!r} for tier {vm.tier!r}"
    )
    assert capacity == f"{BOOT_DISK_GIB}Gi", f"boot disk capacity is {capacity!r}, expected {BOOT_DISK_GIB}Gi"
    return str(pvc.get("spec", {}).get("volumeMode", "Filesystem"))


@pytest.mark.requires_vmaas
def test_boot_disk_is_on_the_default_tier(storage_vm: StorageVM, k8s_hub_client: K8sClient) -> None:
    """The first VM runs from a bound disk of the requested size on the default tier's StorageClass."""
    assert _assert_boot_disk_on_tier(k8s_hub_client, storage_vm) in {"Filesystem", "Block"}


@pytest.mark.requires_vmaas
def test_block_tier_boot_disk(
    default_storage_block_tier: str, request: pytest.FixtureRequest, k8s_hub_client: K8sClient, net_test_run_id: str
) -> None:
    """A VM runs from a raw block volume: the guest sees the whole disk, and written data survives a cache drop."""
    if not default_storage_block_tier:
        pytest.skip("no block storage tier configured (OSAC_STORAGE_BLOCK_TIER)")
    vm: StorageVM = request.getfixturevalue("second_storage_vm")
    assert _assert_boot_disk_on_tier(k8s_hub_client, vm) == "Block", "the block tier's boot disk is not a block volume"

    output, status = vm.run("lsblk -bdnro SIZE,TYPE")
    assert status == 0, f"lsblk failed on {vm.cr}: {output!r}"
    sizes = [int(size) for size, kind in (line.split() for line in output.splitlines() if line.endswith(" disk"))]
    assert max(sizes, default=0) >= BOOT_DISK_GIB * 1024**3, f"no {BOOT_DISK_GIB} GiB disk in {vm.cr}: {output!r}"

    path = f"/var/tmp/osac-storage-{net_test_run_id}"
    output, status = vm.run(
        f"set -e; dd if=/dev/urandom of={path} bs=1M count=64 status=none; sync {path}; "
        f"before=$(sha256sum < {path}); echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null; "
        f'after=$(sha256sum < {path}); rm -f {path}; test "$before" = "$after" && echo DATA_OK',
        timeout=180,
    )
    assert status == 0 and "DATA_OK" in output, f"data written to {vm.cr}'s boot disk did not read back: {output!r}"
