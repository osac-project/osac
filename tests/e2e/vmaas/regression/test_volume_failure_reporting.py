"""Import-failure reporting through the public API — TC-REQ4-02 (e2e layer).

Layered coverage (testplan Amendment 1): this is the full-chain proof with a
real CDI and runs in the regression selection only. The failure-message
contract is additionally covered in every standard run by the operator
envtest state mapping (OSAC-8041 — DataVolume ``Failed`` → Volume CR
``Failed`` → the feedback update call) and TC-REQ4-06 (fulfillment-service
IT — that update call persisted in real PostgreSQL and read back verbatim
through the public API).

CDI retry caveat (testplan TC-REQ4-02): CDI may keep retrying the import
(importer pod in CrashLoopBackOff with the DataVolume remaining in
``ImportInProgress``) without ever setting ``Failed``. The DataVolume poll
below is bounded; when the bound expires with the import still in progress,
the test accepts ``CREATING`` — exactly what the state-mapping table says
for ``ImportInProgress`` — and records the CDI version and the timeout
outcome for investigation instead of failing. The FAILED assertion applies
only when the DataVolume reaches ``Failed`` within the bound.
"""

from __future__ import annotations

import logging
import subprocess
import time
from typing import Any

import pytest

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name, wait_for_cr, wait_for_deletion
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = [pytest.mark.regression, pytest.mark.requires_vmaas]

_LOGGER = logging.getLogger(__name__)

# A registry host under the .invalid TLD never resolves — a fast-failing
# DNS error rather than a long connection timeout.
_UNREACHABLE_REGISTRY_SOURCE_REF = "registry.invalid/osac-e2e/unreachable-boot:latest"

# The generic message REQ-4 exists to replace: the real DataVolume failure
# reason must reach the tenant, not this string.
_GENERIC_FAILURE_MESSAGE = "volume provisioning failed"

# Five minutes for real CDI to give up on the unreachable registry.
_DV_FAILED_RETRIES = 60
_DV_FAILED_DELAY = 5
# The feedback update is asynchronous; the volume may briefly lag the
# DataVolume on both the CREATING and the FAILED observation.
_VOLUME_STATE_RETRIES = 60
_VOLUME_STATE_DELAY = 5

_DV_WAITING_PHASES = ("WaitForFirstConsumer", "Pending", "ImportScheduled", "ImportInProgress", "PVCBound")


def _datavolume(k8s_virt_client: K8sClient, *, name: str, namespace: str) -> dict[str, Any] | None:
    """The DataVolume if it exists yet; the operator creates it
    asynchronously after the volume record."""
    try:
        return k8s_virt_client.get_json(resource="datavolume", name=name, namespace=namespace)
    except subprocess.CalledProcessError:
        return None


def _datavolume_condition(dv: dict[str, Any]) -> dict[str, Any]:
    conditions = (dv.get("status") or {}).get("conditions") or []
    assert conditions, f"DataVolume carries no conditions: {dv.get('status')!r}"
    return conditions[0]


def _cdi_version(k8s_virt_client: K8sClient) -> str:
    """Best-effort CDI version recording for the retry-timeout outcome."""
    try:
        cdi = k8s_virt_client.get_json(resource="cdi", name="cdi")
        return str((cdi.get("status") or {}).get("desiredVersion") or "unknown")
    except (subprocess.CalledProcessError, KeyError):
        return "unknown"


def _poll_volume_state(grpc: GRPCClient, *, volume_id: str, until: tuple[str, ...]) -> dict[str, Any]:
    """Poll the volume's public status until its state is one of ``until``."""
    for _ in range(_VOLUME_STATE_RETRIES):
        volume = grpc.call(service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id})["object"]
        state = (volume.get("status") or {}).get("state") or ""
        if state in until:
            return volume
        time.sleep(_VOLUME_STATE_DELAY)
    raise E2EFailure(
        Kind.STUCK_STATE,
        f"volume {volume_id} did not reach any of {until} within {_VOLUME_STATE_RETRIES * _VOLUME_STATE_DELAY}s",
        ids={"volume": volume_id},
    )


def test_import_failure_reports_failed_with_datavolume_reason(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
    default_storage_tier: str,
    default_instance_type: str,
) -> None:
    """TC-REQ4-02: an import failure reports FAILED with the DataVolume's
    failure reason in status.message — not the generic message."""
    disk_image_name = unique_name("e2e-unreachable-di")
    disk_image_id = grpc.create_disk_image(
        name=disk_image_name,
        source_ref=_UNREACHABLE_REGISTRY_SOURCE_REF,
        guest_os_family="GUEST_OS_FAMILY_LINUX",
        architecture=["ARCHITECTURE_AMD64"],
    )

    ci_name: str | None = None
    ci_id = ""
    try:
        name = unique_name("e2e-ci-import-fail")
        ci_id = cli.create_compute_instance(
            name=name,
            template=vm_template,
            instance_type=default_instance_type,
            network_attachments=[default_network_attachment],
            disk_image=disk_image_name,
            boot_disk_storage_tier=default_storage_tier,
        )

        ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
        vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=ci_name)
        assert vm_namespace, f"ComputeInstance {ci_name} has no VM namespace"

        # The boot disk's DataVolume is named after the volume's own record
        # name (design §4.1, Amendment 1): ci-<ci-id>-boot, built by the CI
        # controller over the bare record id (OSAC-8047).
        boot_dv_name = f"ci-{ci_id}-boot"

        # 1. Poll (with a bound) for the DataVolume to reach Failed.
        dv: dict[str, Any] | None = None
        dv_failed = False
        for _ in range(_DV_FAILED_RETRIES):
            dv = _datavolume(k8s_virt_client, name=boot_dv_name, namespace=vm_namespace)
            phase = ((dv or {}).get("status") or {}).get("phase") or ""
            if phase == "Failed":
                dv_failed = True
                break
            if phase and phase not in _DV_WAITING_PHASES:
                _LOGGER.info("DataVolume %s in phase %s while waiting for Failed", boot_dv_name, phase)
            time.sleep(_DV_FAILED_DELAY)

        # The boot volume's id, discovered through the public API.
        boot_volume_id = ""
        for _ in range(_VOLUME_STATE_RETRIES):
            response: dict[str, Any] = grpc.call(
                service=f"{PUBLIC_API}.Volumes/List", data={"filter": f'this.metadata.name == "{boot_dv_name}"'}
            )
            items = response.get("items") or []
            if items:
                boot_volume_id = items[0]["id"]
                break
            time.sleep(_VOLUME_STATE_DELAY)
        assert boot_volume_id, f"boot volume {boot_dv_name} never appeared in the public volume list"

        if dv_failed:
            # 2. The DataVolume reached Failed: the volume must follow with
            #    FAILED and the DataVolume condition's reason and message.
            condition = _datavolume_condition(dv or {})
            volume = _poll_volume_state(grpc, volume_id=boot_volume_id, until=("VOLUME_STATE_FAILED",))
            status = volume.get("status") or {}
            message = status.get("message") or ""
            assert status.get("state") == "VOLUME_STATE_FAILED"
            assert message, "FAILED volume carries no status.message"
            assert _GENERIC_FAILURE_MESSAGE not in message, f"volume reports the generic failure message {message!r}"
            for fragment in (condition.get("reason"), condition.get("message")):
                if fragment:
                    assert fragment in message, (
                        f"volume message {message!r} does not carry the DataVolume condition fragment {fragment!r}"
                    )
        else:
            # 3. CDI keeps retrying (importer in CrashLoopBackOff, DataVolume
            #    still ImportInProgress): the volume reports CREATING per the
            #    state-mapping table. Record the CDI version and the timeout
            #    outcome for investigation — not a failure.
            phase = ((dv or {}).get("status") or {}).get("phase") or "<no DataVolume yet>"
            volume = _poll_volume_state(
                grpc, volume_id=boot_volume_id, until=("VOLUME_STATE_CREATING", "VOLUME_STATE_FAILED")
            )
            state = (volume.get("status") or {}).get("state")
            _LOGGER.info(
                "TC-REQ4-02 retry-timeout outcome: CDI %s kept the DataVolume in phase %s "
                "for %ss; the volume reports %s with message %r",
                _cdi_version(k8s_virt_client),
                phase,
                _DV_FAILED_RETRIES * _DV_FAILED_DELAY,
                state,
                (volume.get("status") or {}).get("message"),
            )
            assert state == "VOLUME_STATE_CREATING", (
                f"volume reports {state!r} while the DataVolume is still importing "
                f"(phase {phase!r}) — per the state mapping it must be CREATING"
            )
    finally:
        if ci_id:
            grpc.delete_compute_instance(ci_id=ci_id)
        if ci_name is not None:
            wait_for_deletion(k8s=k8s_hub_client, name=ci_name)
        try:
            grpc.delete_disk_image(disk_image_id=disk_image_id)
        except subprocess.CalledProcessError as exc:
            output = ((exc.stdout or "") + (exc.stderr or "")).lower()
            # Tolerate only an already-deleted DiskImage; surface in-use
            # (a leaked ComputeInstance still referencing it).
            if "not found" not in output:
                raise
