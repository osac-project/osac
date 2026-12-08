"""WFFC storage — TC-REQ4-03: CREATING while the PVC waits, AVAILABLE on
DataVolume Succeeded.

Preconditions (testplan TC-REQ4-03):

- The deployed CDI has ``HonorWaitForFirstConsumer`` enabled — without it
  CDI schedules the import worker for a Pending WFFC PVC and the wait
  window is not observable. The test skips with an explicit reason when it
  is not.
- The boot disk's StorageClass runs with ``volumeBindingMode:
  WaitForFirstConsumer`` for the duration of the test. The test patches the
  tenant-resolved StorageClass of the boot tier in place and restores the
  original binding mode on teardown — the tier mapping itself is untouched,
  so the operator's tier resolution is unchanged.
- The AAP provision job template is suspended (disabled) while the wait is
  observed: the job will not execute, the VM is not created, and nothing
  consumes the PVC. The template is re-enabled before teardown so the
  instance can provision and be cleaned up.

Both CDI observation paths are accepted: the legacy import path reports the
DataVolume phase ``WaitForFirstConsumer``; the populator path (CSI-
provisioned WFFC StorageClass without ``cdi.kubevirt.io/storage.
usePopulator: "false"``) reports ``PendingPopulation``. The expected volume
state is identical — both map to CREATING (the latter through the fallback
row with the phase name in ``status.message``).

The AAP Controller API access follows the pattern of
``test_native_csi_driver_install.py`` (kubectl port-forward to the osac-aap
service with the API token Secret). Suspending the template uses the job
template ``enabled`` flag — the deployed AAP must support it.
"""

from __future__ import annotations

import base64
import json
import logging
import select
import subprocess
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Iterator
from contextlib import contextmanager
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name, wait_for_cr, wait_for_deletion, wait_for_provision, wait_for_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, managed_process, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = [pytest.mark.regression, pytest.mark.requires_vmaas]

_LOGGER = logging.getLogger(__name__)
_CONTROLLER_API_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

# The DataVolume phases that mean "the PVC waits for its consumer" on the
# legacy and populator import paths respectively.
_DV_WAITING_PHASES = ("WaitForFirstConsumer", "PendingPopulation")

# Provisioning a VM and importing its boot image both take minutes; the
# bounds match the suite's other long waits.
_DV_WAIT_RETRIES = 120
_DV_WAIT_DELAY = 5
_VOLUME_STATE_RETRIES = 120
_VOLUME_STATE_DELAY = 5


@contextmanager
def _controller_api_proxy(k8s: K8sClient) -> Iterator[str]:
    """Provide AAP access through kubectl's authenticated local port-forward
    (the pattern of test_native_csi_driver_install.py)."""
    with managed_process(
        *k8s._base(),
        "port-forward",
        "--address=127.0.0.1",
        "-n",
        k8s.namespace,
        "service/osac-aap",
        ":80",
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    ) as port_forward:
        output_buffer = bytearray()

        def _read_local_port() -> int | None:
            if select.select([port_forward.stdout], [], [], 0)[0]:
                chunk = port_forward.stdout.read1(4096)
                if chunk:
                    output_buffer.extend(chunk)
            for line in output_buffer.decode("utf-8", errors="replace").splitlines():
                # Forwarding from 127.0.0.1:43123 -> 80
                if "Forwarding from 127.0.0.1:" in line:
                    return int(line.split("127.0.0.1:")[1].split(" ")[0])
            return None

        local_port = poll_until(
            fn=_read_local_port,
            until=lambda port: port is not None,
            retries=30,
            delay=1,
            description="AAP Controller port-forward",
            resource_kind=WaitResourceKind.SERVICE,
            resource_id=f"{k8s.namespace}/osac-aap",
        )
        yield f"http://127.0.0.1:{local_port}/api/controller/v2"


def _controller_request(
    *, controller_url: str, token: str, path: str, payload: dict[str, Any] | None = None, method: str | None = None
) -> dict[str, Any]:
    body = json.dumps(payload).encode("utf-8") if payload is not None else None
    request = urllib.request.Request(
        f"{controller_url}/{path}",
        data=body,
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
        method=method or ("POST" if body is not None else "GET"),
    )
    with _CONTROLLER_API_OPENER.open(request, timeout=30) as response:
        response_body = response.read()
        return json.loads(response_body) if response_body else {}


def _aap_api_token(k8s_hub_client: K8sClient) -> str:
    secret = k8s_hub_client.get_json(resource="secret", name="osac-aap-api-token")
    encoded_token = secret.get("data", {}).get("token", "")
    assert encoded_token, "AAP API token Secret has no token key"
    return base64.b64decode(encoded_token).decode("utf-8")


def _set_provision_template_enabled(*, controller_url: str, token: str, enabled: bool) -> None:
    """Suspend (enabled=False) or resume (enabled=True) the AAP provision job
    template — a disabled template cannot be launched, so the operator's job
    launch retries with backoff while the volumes keep provisioning."""
    prefix = env("OSAC_AAP_TEMPLATE_PREFIX", "osac")
    template_name = f"{prefix}-create-compute-instance"
    templates = _controller_request(
        controller_url=controller_url,
        token=token,
        path=f"job_templates/?{urllib.parse.urlencode({'name': template_name})}",
    ).get("results", [])
    matching = [item for item in templates if item.get("name") == template_name]
    assert len(matching) == 1, f"Expected exactly one AAP template named {template_name}"
    _controller_request(
        controller_url=controller_url,
        token=token,
        path=f"job_templates/{matching[0]['id']}/",
        payload={"enabled": enabled},
        method="PATCH",
    )


def _resume_provision_template(k8s_hub_client: K8sClient, token: str) -> None:
    """Best-effort cleanup-path resume: the original test failure (if any)
    is the one the test reports, but the template must not stay disabled."""
    try:
        with _controller_api_proxy(k8s_hub_client) as controller_url:
            _set_provision_template_enabled(controller_url=controller_url, token=token, enabled=True)
    except Exception as exc:
        _LOGGER.warning("Could not resume the AAP provision template during cleanup: %s", exc)


def _datavolume_phase(k8s_virt_client: K8sClient, *, name: str, namespace: str) -> str:
    try:
        dv = k8s_virt_client.get_json(resource="datavolume", name=name, namespace=namespace)
    except subprocess.CalledProcessError:
        return ""
    return ((dv or {}).get("status") or {}).get("phase") or ""


def _boot_volume_id(grpc: GRPCClient, *, boot_dv_name: str) -> str:
    response: dict[str, Any] = grpc.call(
        service=f"{PUBLIC_API}.Volumes/List", data={"filter": f'this.metadata.name == "{boot_dv_name}"'}
    )
    items = response.get("items") or []
    return items[0]["id"] if items else ""


def _volume_object(grpc: GRPCClient, *, volume_id: str) -> dict[str, Any]:
    return grpc.call(service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id})["object"]


def test_wffc_storage_creating_while_pvc_waits_then_available(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
    default_storage_tier: str,
    default_instance_type: str,
    jwt_tenant: str,
) -> None:
    """TC-REQ4-03: on WFFC storage the volume reports CREATING while the
    DataVolume's PVC waits for its consumer, and AVAILABLE once the import
    completes — the state definition tracks data readiness, not PVC
    binding."""
    cdi = k8s_virt_client.get_json(resource="cdi", name="cdi")
    if not (cdi.get("spec", {}).get("config", {}).get("honorWaitForFirstConsumer")):
        pytest.skip(
            "CDI HonorWaitForFirstConsumer is not enabled on the target cluster; "
            "the WFFC wait window is not observable (testplan TC-REQ4-03 precondition)"
        )

    # The boot tier's tenant-resolved StorageClass, patched to WFFC for the
    # duration of the test; the original binding mode is restored on
    # teardown. The tier mapping is untouched, so the operator's resolution
    # is unchanged.
    sc_name = k8s_hub_client.get_storage_class_for_tier(
        tier_name=default_storage_tier, tenant_name=jwt_tenant, storage_class_client=k8s_virt_client
    )
    storage_class = k8s_virt_client.get_json(resource="storageclass", name=sc_name)
    original_binding_mode = storage_class.get("volumeBindingMode", "Immediate")
    k8s_virt_client.patch(
        resource="storageclass", name=sc_name, patch=json.dumps({"volumeBindingMode": "WaitForFirstConsumer"})
    )

    ci_name: str | None = None
    ci_id = ""
    template_suspended = False
    token = _aap_api_token(k8s_hub_client)
    boot_volume_id = ""
    try:
        with _controller_api_proxy(k8s_hub_client) as controller_url:
            # 1. Suspend the provision template: the job will not execute,
            #    the VM is not created, and the PVC is not consumed.
            _set_provision_template_enabled(controller_url=controller_url, token=token, enabled=False)
            template_suspended = True

            name = unique_name("e2e-ci-wffc")
            ci_id = cli.create_compute_instance(
                name=name,
                template=vm_template,
                instance_type=default_instance_type,
                network_attachments=[default_network_attachment],
                boot_disk_storage_tier=default_storage_tier,
            )

            ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
            vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=ci_name)
            assert vm_namespace, f"ComputeInstance {ci_name} has no VM namespace"
            boot_dv_name = f"ci-{ci_id}-boot"

            # 2. The DataVolume waits for its consumer — the legacy path
            #    reports WaitForFirstConsumer, the populator path
            #    PendingPopulation — and its PVC stays Pending.
            dv_phase = poll_until(
                fn=lambda: _datavolume_phase(k8s_virt_client, name=boot_dv_name, namespace=vm_namespace),
                until=lambda phase: phase in _DV_WAITING_PHASES,
                retries=_DV_WAIT_RETRIES,
                delay=_DV_WAIT_DELAY,
                description=f"{boot_dv_name} WFFC wait phase",
                resource_kind=WaitResourceKind.VOLUME,
                resource_id=boot_dv_name,
            )
            pvc = k8s_virt_client.get_json(resource="pvc", name=boot_dv_name, namespace=vm_namespace)
            assert (pvc.get("status") or {}).get("phase") == "Pending", (
                f"PVC {boot_dv_name} is not Pending while the DataVolume waits: {pvc.get('status')!r}"
            )

            # 3. The volume reports CREATING — waiting, not stuck and not
            #    failed. PENDING may briefly precede it (the feedback update
            #    is asynchronous), so this is a bounded poll.
            boot_volume_id = poll_until(
                fn=lambda: _boot_volume_id(grpc, boot_dv_name=boot_dv_name),
                until=lambda volume_id: bool(volume_id),
                retries=_VOLUME_STATE_RETRIES,
                delay=_VOLUME_STATE_DELAY,
                description=f"{boot_dv_name} volume appears in the public list",
                resource_kind=WaitResourceKind.VOLUME,
                resource_id=boot_dv_name,
            )
            volume = poll_until(
                fn=lambda: _volume_object(grpc, volume_id=boot_volume_id),
                until=lambda vol: (
                    (vol.get("status") or {}).get("state") in ("VOLUME_STATE_CREATING", "VOLUME_STATE_AVAILABLE")
                ),
                retries=_VOLUME_STATE_RETRIES,
                delay=_VOLUME_STATE_DELAY,
                description=f"{boot_dv_name} volume CREATING while the PVC waits",
                resource_kind=WaitResourceKind.VOLUME,
                resource_id=boot_volume_id,
            )
            assert (volume.get("status") or {}).get("state") == "VOLUME_STATE_CREATING", (
                f"volume reports {(volume.get('status') or {}).get('state')!r} while the DataVolume "
                f"waits for its consumer (phase {dv_phase!r}) — per the state mapping it must be CREATING"
            )

            # 4. Resume the AAP provision job template: the operator's
            #    launch retry creates the VM, the virt-launcher pod consumes
            #    and binds the PVC, the import runs, and the DataVolume
            #    reaches Succeeded.
            _set_provision_template_enabled(controller_url=controller_url, token=token, enabled=True)
            template_suspended = False

        wait_for_provision(k8s=k8s_hub_client, name=ci_name)
        wait_for_running(k8s=k8s_hub_client, name=ci_name)

        poll_until(
            fn=lambda: _datavolume_phase(k8s_virt_client, name=boot_dv_name, namespace=vm_namespace),
            until=lambda phase: phase == "Succeeded",
            retries=_DV_WAIT_RETRIES,
            delay=_DV_WAIT_DELAY,
            description=f"{boot_dv_name} DataVolume Succeeded",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=boot_dv_name,
        )

        # 5. The volume reports AVAILABLE, driven by the DataVolume reaching
        #    Succeeded — data readiness, not PVC binding.
        volume = poll_until(
            fn=lambda: _volume_object(grpc, volume_id=boot_volume_id),
            until=lambda vol: (vol.get("status") or {}).get("state") == "VOLUME_STATE_AVAILABLE",
            retries=_VOLUME_STATE_RETRIES,
            delay=_VOLUME_STATE_DELAY,
            description=f"{boot_dv_name} volume AVAILABLE",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=boot_volume_id,
        )
        assert not ((volume.get("status") or {}).get("message") or ""), (
            f"AVAILABLE volume carries a message: {(volume.get('status') or {}).get('message')!r}"
        )
    finally:
        if template_suspended:
            # Restore the template before cleanup so the instance can
            # provision and be deleted (deletion is rejected while the
            # instance is still STARTING).
            _resume_provision_template(k8s_hub_client, token)
        if ci_id:
            try:
                wait_for_provision(k8s=k8s_hub_client, name=ci_name)
            except Exception as exc:
                _LOGGER.warning("ComputeInstance %s did not provision before cleanup: %s", ci_name, exc)
            grpc.delete_compute_instance(ci_id=ci_id)
        if ci_name is not None:
            wait_for_deletion(k8s=k8s_hub_client, name=ci_name)
        # Restore the StorageClass's original binding mode.
        k8s_virt_client.patch(
            resource="storageclass", name=sc_name, patch=json.dumps({"volumeBindingMode": original_binding_mode})
        )
