from __future__ import annotations

import logging
import re
import subprocess

import pytest

from tests.e2e.bmaas.conftest import BMI_DISK_IMAGE_SOURCE_REF, ExhaustionPool
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    assert_bmi_does_not_become_running,
    wait_for_bmi_cr,
    wait_for_bmi_deletion,
    wait_for_bmi_grpc_removal,
    wait_for_bmi_running,
    wait_for_bmi_running_after_recovery,
)
from tests.e2e.core.inventory import InventoryBackend, assert_bmi_lifecycle_on_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = [pytest.mark.regression, pytest.mark.requires_bmaas]

logger = logging.getLogger(__name__)

_NOT_FOUND_RE = re.compile(r"Code:\s*NotFound|baremetalinstance\b.*\bnot found", re.IGNORECASE)


def _is_not_found(exc: subprocess.CalledProcessError) -> bool:
    """Return True when delete failed because the BareMetalInstance is already gone."""
    combined = (exc.stderr or "") + (exc.stdout or "")
    return bool(_NOT_FOUND_RE.search(combined))


def _cleanup_bmi(*, cli: OsacCLI, grpc: GRPCClient, k8s: K8sClient, bmi_id: str) -> None:
    """Delete a BareMetalInstance and wait for CR/gRPC removal.

    Only a NotFound response from delete is treated as success (already gone).
    Deletion/removal timeouts and other errors are raised.
    """
    bmi_cr: str = k8s.get_baremetal_instance_name(uuid=bmi_id, checked=False)
    if not bmi_cr and bmi_id not in grpc.list_baremetal_instance_ids():
        return

    try:
        cli.delete_baremetal_instance(uuid=bmi_id)
    except subprocess.CalledProcessError as exc:
        if not _is_not_found(exc):
            raise

    if bmi_cr and k8s.is_present(resource="baremetalinstance", name=bmi_cr):
        wait_for_bmi_deletion(k8s=k8s, name=bmi_cr)
    wait_for_bmi_grpc_removal(grpc=grpc, uuid=bmi_id)


def test_baremetal_instance_inventory_exhausted(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    exhaustion_pool: ExhaustionPool,
    inventory_backend: InventoryBackend,
    inventory_hosts: None,
    test_run_id: str,
    ssh_key_secret: str,
) -> None:
    """Exhaust host inventory, assert overflow stalls/fails, then recover after free capacity.

    Portable across labs/CI and inventory backends (e.g. 2 virtual hosts →
    BMI #1, #2, then #3 overflow; BMHs on metal3, pre-staged devices on
    netbox). When the lab labeled hosts for this test (exhaustion_pool), N counts only those, and the
    other tests keep their hosts:
    1. Create N BMIs up front so cluster-side provisioning can overlap
    2. Wait for all N to reach RUNNING, then run full lifecycle checks on BMI #1
    3. Create BMI N+1 and assert it does not reach RUNNING (no free host)
    4. Delete one claimed BMI to free a host
    5. Assert the overflow BMI recovers to RUNNING
    6. Cleanup remaining instances
    """
    available_count: int = inventory_backend.count_available(host_selector=exhaustion_pool.host_selector)
    assert available_count >= 1, (
        f"Need at least 1 available host to exercise inventory exhaustion; found {available_count}"
    )

    bmi_ids: list[str] = []
    try:
        # Kick off all claim BMIs first so provisioning can proceed in parallel.
        for idx in range(1, available_count + 1):
            bmi_id, _ = cli.create_baremetal_instance(
                name=f"e2e-bmi-inv-{test_run_id}-{idx}",
                catalog_item=exhaustion_pool.catalog_item,
                ssh_key=ssh_key_secret,
            )
            bmi_ids.append(bmi_id)

        for bmi_id in bmi_ids:
            wait_for_bmi_cr(k8s=k8s_hub_client, uuid=bmi_id)
            wait_for_bmi_running(grpc=grpc, bmi_id=bmi_id)

        # Lifecycle checks after all claim BMIs are up (not interleaved with creates).
        assert_bmi_lifecycle_on_running(
            grpc=grpc,
            k8s=k8s_hub_client,
            inventory=inventory_backend,
            bmi_id=bmi_ids[0],
            expected_image_url=BMI_DISK_IMAGE_SOURCE_REF,
        )

        available_after_claim: int = inventory_backend.count_available(host_selector=exhaustion_pool.host_selector)
        assert available_after_claim == 0, (
            f"Expected 0 available hosts after claiming {available_count}; found {available_after_claim}"
        )

        overflow_idx = available_count + 1
        overflow_id, _ = cli.create_baremetal_instance(
            name=f"e2e-bmi-inv-{test_run_id}-{overflow_idx}",
            catalog_item=exhaustion_pool.catalog_item,
            ssh_key=ssh_key_secret,
        )
        bmi_ids.append(overflow_id)
        assert overflow_id in grpc.list_baremetal_instance_ids()
        wait_for_bmi_cr(k8s=k8s_hub_client, uuid=overflow_id)

        overflow_state: str = assert_bmi_does_not_become_running(grpc=grpc, bmi_id=overflow_id)
        assert overflow_state != "BARE_METAL_INSTANCE_STATE_RUNNING"

        available_during_overflow: int = inventory_backend.count_available(host_selector=exhaustion_pool.host_selector)
        assert available_during_overflow == 0, (
            f"Overflow BMI must not claim a host; available count={available_during_overflow}"
        )

        # Free one host so the overflow instance can be scheduled.
        released_id: str = bmi_ids[0]
        _cleanup_bmi(cli=cli, grpc=grpc, k8s=k8s_hub_client, bmi_id=released_id)
        bmi_ids.remove(released_id)

        # Do not wait for the freed host to show as available: the overflow
        # instance can claim it before the first look.
        wait_for_bmi_running_after_recovery(grpc=grpc, bmi_id=overflow_id)
    finally:
        cleanup_errors: list[Exception] = []
        for bmi_id in reversed(bmi_ids):
            try:
                _cleanup_bmi(cli=cli, grpc=grpc, k8s=k8s_hub_client, bmi_id=bmi_id)
            except Exception as exc:
                logger.exception("Failed to clean up BMI %s", bmi_id)
                cleanup_errors.append(exc)
        if cleanup_errors:
            raise RuntimeError(
                f"{len(cleanup_errors)} BMI cleanup failure(s); see log for details"
            ) from cleanup_errors[0]
